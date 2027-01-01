package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// detailsTimeout bounds loading a device's details, the server ignores
// requests it can't make sense of.
const detailsTimeout = 15 * time.Second

// detailsTab shows what the web UI's General and Details tabs show of a
// device, read again when the server reports a change.
type detailsTab struct {
	d      meshcentral.Device
	name   string
	w      *qt.QWidget
	icons  []func() // set again on a palette change
	view   *qt.QTextBrowser
	status *qt.QLabel
	info   *meshcentral.DeviceInfo
	loads  int // loads started, only the latest is shown
	closed bool

	power      []meshcentral.PowerChange // nil until loaded, or without records
	powerBars  []powerBar                // as last drawn
	powerWidth int                       // the graph's, as last drawn
}

var detailsTabs []*detailsTab

// openDetails shows d's details in its tab, opening one if it has none and
// reloading it otherwise.
func openDetails(d meshcentral.Device) {
	for _, dv := range detailsTabs {
		if dv.d.Id == d.Id {
			tabs.SetCurrentWidget(dv.w)
			dv.load()
			return
		}
	}
	dv := &detailsTab{d: d, name: deviceName(d)}
	dv.build()
	detailsTabs = append(detailsTabs, dv)
	tabs.SetCurrentIndex(tabs.AddTab2(dv.w, icon("circle-info"), dv.name+" · Details"))
	dv.load()
}

func detailsAt(i int) *detailsTab {
	w := tabs.Widget(i)
	if w == nil {
		return nil
	}
	for _, dv := range detailsTabs {
		if dv.w.UnsafePointer() == w.UnsafePointer() {
			return dv
		}
	}
	return nil
}

func (dv *detailsTab) close() {
	if dv.closed {
		return
	}
	dv.closed = true
	detailsTabs = slices.DeleteFunc(detailsTabs, func(x *detailsTab) bool { return x == dv })
	tabs.RemoveTab(tabs.IndexOf(dv.w))
	dv.w.DeleteLater()
}

func (dv *detailsTab) build() {
	dv.w = qt.NewQWidget2()
	reload := tabButton(&dv.icons, "Refresh", "rotate", "Read the details again (F5)")
	reload.OnClicked(dv.load)
	f5 := qt.NewQShortcut2(qt.NewQKeySequence2("F5"), dv.w.QObject)
	f5.SetContext(qt.WidgetWithChildrenShortcut)
	f5.OnActivated(dv.load)
	dv.status = newElidedLabel("")
	bar := hbox(false, reload.QWidget)
	bar.AddWidget2(dv.status.QWidget, 1)
	dv.view = qt.NewQTextBrowser2()
	dv.view.SetOpenLinks(false)
	dv.view.SetFrameShape(qt.QFrame__NoFrame)
	dv.view.OnResizeEvent(func(super func(*qt.QResizeEvent), e *qt.QResizeEvent) {
		super(e)
		if dv.power == nil || dv.graphWidth() == dv.powerWidth {
			return
		}
		mainthread.Start(func() { // not from inside render, which may show the scroll bar
			if !dv.closed && dv.graphWidth() != dv.powerWidth {
				dv.render()
			}
		})
	})
	dv.view.OnViewportEvent(func(super func(*qt.QEvent) bool, e *qt.QEvent) bool {
		if e.Type() == qt.QEvent__ToolTip {
			help := qt.UnsafeNewQHelpEvent(e.UnsafePointer())
			if text, area := dv.powerTip(help.Pos()); text != "" {
				qt.QToolTip_ShowText3(help.GlobalPos(), text, dv.view.Viewport(), area)
				return true
			}
		}
		return super(e)
	})
	clock := qt.NewQTimer2(dv.w.QObject) // the graph goes up to now
	clock.OnTimeout(func() {
		if dv.power != nil && !dv.closed {
			dv.render()
		}
	})
	clock.Start(int(5 * time.Minute / time.Millisecond))
	l := qt.NewQVBoxLayout(dv.w)
	l.AddLayout(bar.QLayout)
	l.AddWidget2(dv.view.QWidget, 1)
}

func (dv *detailsTab) load() {
	setStatus(dv.status, "Loading…", false)
	dv.fetch()
}

// fetch reads the details, in the background of the ones shown.
func (dv *detailsTab) fetch() {
	dv.loads++
	n := dv.loads
	dv.loadPower()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), detailsTimeout)
		defer cancel()
		info, err := meshcentral.GetDeviceInfo(ctx, dv.d.Id)
		mainthread.Start(func() {
			if dv.closed || n != dv.loads {
				return
			}
			if err != nil {
				logf("%s: unable to read the details: %v", dv.name, err)
			}
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				setStatus(dv.status, "The server didn't answer, it may not support device details", true)
			case err != nil:
				setStatus(dv.status, err.Error(), true)
			default:
				dv.info = info
				dv.render()
				msg := "Read at " + time.Now().Format("15:04:05")
				if info.Sys == nil {
					msg += ". No hardware details: the agent sent none yet, or the account lacks the Device details right"
				}
				setStatus(dv.status, msg, false)
			}
		})
	}()
}

// loadPower reads the power states apart from the rest, the server may not
// answer. The graph is left out then.
func (dv *detailsTab) loadPower() {
	if dv.d.Local { // nothing reports its state
		return
	}
	n := dv.loads
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), detailsTimeout)
		defer cancel()
		power, err := meshcentral.PowerTimeline(ctx, dv.d.Id)
		mainthread.Start(func() {
			if err == nil && !dv.closed && n == dv.loads {
				dv.power = power
				dv.render()
			}
		})
	}()
}

// detailsSessions shows a device's new sessions in its details tab, if open.
func detailsSessions(id string, sessions []meshcentral.Session) {
	for _, dv := range detailsTabs {
		if dv.d.Id == id && dv.info != nil && !slices.Equal(dv.info.Sessions, sessions) {
			dv.info.Sessions = sessions
			dv.render()
		}
	}
}

// syncDetails brings the open details tabs up to date with a reloaded device
// list, after changes no event told about. The sessions came with it.
func syncDetails() {
	for _, dv := range detailsTabs {
		if i, ok := deviceIdx[dv.d.Id]; ok {
			detailsSessions(dv.d.Id, devices[i].Sessions)
			dv.fetch()
		}
	}
}

// sectionIcons go before the section titles. The operating system gets
// the device's, as in the device list.
var sectionIcons = map[string]string{
	"General": "circle-info", "Power State": "power-off", "Sessions": "user-check", "Security": "shield-halved", "Mesh Agent": "satellite-dish", "Networking": "network-wired",
	"BIOS": "gears", "Motherboard": "microchip", "System": "computer", "TPM": "key", "Battery": "battery-three-quarters",
	"Memory": "memory", "Storage": "hard-drive", "Storage Volumes": "database",
}

// render shows the details as rich text, labels muted like the device
// rows' second line. Rerun on a palette change.
func (dv *detailsTab) render() {
	if dv.info == nil {
		return
	}
	muted := dv.view.Palette().ColorWithCr(qt.QPalette__PlaceholderText).Name()
	esc := html.EscapeString
	// Status colors that read on a light or a dark base.
	colors := map[meshcentral.State]string{meshcentral.Good: "#1a7f37", meshcentral.Attention: "#9a6700", meshcentral.Bad: "#cf222e"}
	if isDark() {
		colors = map[meshcentral.State]string{meshcentral.Good: "#3fb950", meshcentral.Attention: "#d29922", meshcentral.Bad: "#f85149"}
	}
	// The section icons, as images of the document, tinted like the rest.
	doc, size := dv.view.Document(), dv.view.FontMetrics().Height()*5/4
	qsize := qt.NewQSize2(size, size)
	defer qsize.Delete()
	img := func(name string) string {
		u := qt.NewQUrl3("icon:" + name)
		defer u.Delete()
		doc.AddResource(int(qt.QTextDocument__ImageResource), u, icon(name).Pixmap3(qsize, dv.view.DevicePixelRatioF()).ToQVariant())
		return fmt.Sprintf(`<img src="icon:%s" width="%d" height="%d" style="vertical-align:middle">&nbsp;&nbsp;`, name, size, size)
	}
	// One table, so the values line up through all sections. The graph splits
	// it, inside it would widen the label column.
	const table = `<table cellspacing="0" cellpadding="2">`
	var b strings.Builder
	addHeading := func(title string) {
		name := sectionIcons[title]
		if title == "Operating System" {
			name = osIconName(meshcentral.NodeOS(dv.info.Node))
		}
		heading := esc(title)
		if name != "" {
			heading = img(name) + heading
		}
		b.WriteString(`<tr><td colspan="2" style="padding-top:14px; padding-bottom:4px; font-size:large; font-weight:bold">` + heading + `</td></tr>`)
	}
	// The label column's width, the same in both tables.
	sections, labelW := dv.info.Sections(), 0
	for _, s := range sections {
		for _, g := range s.Groups {
			for _, r := range g.Rows {
				w := dv.view.FontMetrics().HorizontalAdvance(r.Label) + 12 + 18 // the paddings
				if g.Title != "" {
					w += 12
				}
				labelW = max(labelW, w)
			}
		}
	}
	for _, s := range sections {
		addHeading(s.Title)
		for _, g := range s.Groups {
			indent := "12px"
			if g.Title != "" {
				b.WriteString(`<tr><td colspan="2" style="padding-top:8px; padding-left:12px; font-weight:bold">` + esc(g.Title) + `</td></tr>`)
				indent = "24px"
			}
			for _, r := range g.Rows {
				var value string
				for _, p := range r.Value {
					if c, ok := colors[p.State]; ok {
						value += `<span style="color:` + c + `">` + esc(p.Text) + `</span>`
					} else {
						value += esc(p.Text)
					}
				}
				b.WriteString(`<tr><td width="` + strconv.Itoa(labelW) + `" style="padding-left:` + indent + `; padding-right:18px; color:` + muted + `">` + esc(r.Label) + `</td><td>` + value + `</td></tr>`)
			}
		}
		if s.Title == "General" && dv.power != nil { // there in the web UI too
			addHeading("Power State")
			graph, height := dv.drawPower()
			u := qt.NewQUrl3(powerImage)
			doc.AddResource(int(qt.QTextDocument__ImageResource), u, graph.ToQVariant())
			u.Delete()
			fmt.Fprintf(&b, `</table>%s<tr><td style="padding-left:12px"><img src="%s" width="%d" height="%d"></td></tr></table>%s`,
				table, powerImage, dv.powerWidth, height, table)
		}
	}
	page := `<p style="color:` + muted + `">No information for this device.</p>`
	if b.Len() > 0 {
		page = table + b.String() + `</table>`
	}
	// Keep the place on a refresh, and the selection if it's still there.
	pos, sel := dv.view.VerticalScrollBar().Value(), dv.view.TextCursor()
	from, to, selected := sel.Anchor(), sel.Position(), sel.SelectedText()
	dv.view.SetHtml(page)
	if selected != "" && max(from, to) < doc.CharacterCount() {
		sel = dv.view.TextCursor()
		sel.SetPosition(from)
		sel.SetPosition2(to, qt.QTextCursor__KeepAnchor)
		if sel.SelectedText() == selected {
			dv.view.SetTextCursor(sel)
		}
	}
	dv.view.VerticalScrollBar().SetValue(pos)
}

const (
	powerImage = "power:graph" // the graph's name in the document
	powerDays  = 7
)

// powerBar is a time in one state on one day of the graph, in its pixels.
type powerBar struct {
	x0, x1, y0, y1 int
	state          int
	from, to       time.Time // of the whole state, from zero if unknown, to zero if it lasts
}

// powerKinds are the states the graph tells apart, tooltips name them all.
var powerKinds = []struct {
	name   string
	states []int
}{
	{"Online", []int{1}},
	{"Asleep", []int{2, 3, 4, 5}},
	{"Present", []int{7}},
	{"Offline", []int{0, 6, 8}},
}

var powerNames = []string{"Offline", "Online", "Asleep (S1)", "Asleep (S2)", "Deep sleep (S3)", "Hibernating (S4)", "Soft-off (S5)", "Present, power state unknown", "Off"}

// graphWidth fits the graph to the view, up to where it's easy to read.
func (dv *detailsTab) graphWidth() int {
	return min(max(dv.view.Viewport().Width()-32, 240), 900)
}

// drawPower draws a bar per day, today first, over the hours of the day. It
// returns the picture and its height.
func (dv *detailsTab) drawPower() (*qt.QPixmap, int) {
	now := time.Now()
	fm := dv.view.FontMetrics()
	lineH := fm.Height()
	rowH, barH := lineH*5/4, lineH*3/4
	day := func(i int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()-i, 0, 0, 0, 0, now.Location())
	}
	left := 0
	for i := range powerDays {
		left = max(left, fm.HorizontalAdvance(day(i).Format("Mon 2 Jan")))
	}
	left += lineH * 3 / 4
	width := dv.graphWidth()
	plot, axisY := width-left, powerDays*rowH
	height := axisY + lineH*5/2
	dv.powerWidth, dv.powerBars = width, nil

	ratio := dv.view.DevicePixelRatioF()
	pm := qt.NewQPixmap2(int(math.Ceil(float64(width)*ratio)), int(math.Ceil(float64(height)*ratio)))
	pm.SetDevicePixelRatio(ratio)
	pal := dv.view.Palette()
	base, muted := pal.ColorWithCr(qt.QPalette__Base), pal.ColorWithCr(qt.QPalette__PlaceholderText)
	pm.FillWithFillColor(base)
	// Online in the system's accent color, asleep a lighter one, the others
	// gray, so they go with any accent.
	bg, text := colorRGB(base), colorRGB(pal.ColorWithCr(qt.QPalette__Text))
	accentColor := pal.ColorWithCr(qt.QPalette__Highlight)
	if runtime.GOOS == "darwin" && qt.QLibraryInfo_Version().MinorVersion() >= 6 {
		// Highlight is a pale one there. QPalette::Accent came after the Qt
		// 6.4 the bindings are made for.
		accentColor = pal.ColorWithCr(qt.QPalette__ColorRole(21))
	}
	accent := colorRGB(readable(accentColor, pal))
	gray := blend(text, bg)
	colors := []*qt.QColor{}
	kindOf := map[int]int{}
	for i, c := range []uint32{accent, blend(accent, bg), gray, blend(blend(gray, bg), bg)} {
		colors = append(colors, qt.NewQColor3(int(c>>16), int(c>>8&0xff), int(c&0xff)))
		defer colors[i].Delete()
		for _, s := range powerKinds[i].states {
			kindOf[s] = i
		}
	}
	p := qt.NewQPainter2(pm.QPaintDevice)
	defer p.Delete()
	p.SetFont(dv.view.Font())
	p.SetPen(muted)

	seen := map[int]bool{}
	for i := range powerDays {
		start, end := day(i), day(i-1)
		y := i*rowH + (rowH-barH)/2
		p.DrawText3(0, i*rowH+(rowH-lineH)/2+fm.Ascent(), start.Format("Mon 2 Jan"))
		x := func(t time.Time) int { return left + int(float64(plot)*float64(t.Sub(start))/float64(end.Sub(start))) }
		var bars []powerBar
		for j, c := range dv.power {
			b := powerBar{y0: y, y1: y + barH, state: c.State, from: c.Time}
			from, to := c.Time, now
			if j+1 < len(dv.power) {
				b.to = dv.power[j+1].Time
				to = b.to
			}
			if from.Before(start) {
				from = start
			}
			if to.After(now) { // the server's clock may be ahead
				to = now
			}
			if to.After(end) {
				to = end
			}
			if !from.Before(to) {
				continue
			}
			// A short outage would vanish, a pixel is over two minutes.
			b.x0, b.x1 = x(from), x(to)
			if b.x1-b.x0 < 2 {
				b.x0 = min(b.x0, width-2)
				b.x1 = b.x0 + 2
			}
			bars = append(bars, b)
		}
		// The short ones over their neighbors.
		slices.SortStableFunc(bars, func(a, b powerBar) int { return (b.x1 - b.x0) - (a.x1 - a.x0) })
		for _, b := range bars {
			kind := kindOf[b.state]
			seen[kind] = true
			p.FillRect5(b.x0, b.y0, b.x1-b.x0, b.y1-b.y0, colors[kind])
		}
		dv.powerBars = append(dv.powerBars, bars...)
	}

	for h := 0; h <= 24; h += 6 {
		text := fmt.Sprintf("%02d:00", h)
		w := fm.HorizontalAdvance(text)
		p.DrawText3(min(max(left+plot*h/24-w/2, left), width-w), axisY+fm.Ascent(), text)
	}
	x, y := left, axisY+lineH*3/2
	for i, k := range powerKinds {
		if seen[i] {
			box := lineH * 5 / 8
			p.FillRect5(x, y+(lineH-box)/2, box, box, colors[i])
			x += box + lineH/3
			p.DrawText3(x, y+fm.Ascent(), k.name)
			x += fm.HorizontalAdvance(k.name) + lineH
		}
	}
	return pm, height
}

// powerTip is the tooltip for a point of the view on one of the graph's
// bars, and where it holds.
func (dv *detailsTab) powerTip(pos *qt.QPoint) (string, *qt.QRect) {
	dx, dy := dv.view.HorizontalScrollBar().Value(), dv.view.VerticalScrollBar().Value()
	at := qt.NewQPointF3(float64(pos.X()+dx), float64(pos.Y()+dy))
	defer at.Delete()
	layout := dv.view.Document().DocumentLayout()
	if layout.ImageAt(at) != powerImage {
		return "", nil
	}
	// The graph is alone in its block.
	r := layout.BlockBoundingRect(dv.view.CursorForPosition(pos).Block())
	x, y := int(at.X()-r.X()), int(at.Y()-r.Y())
	for _, b := range slices.Backward(dv.powerBars) { // the topmost
		if x < b.x0-1 || x > b.x1 || y < b.y0 || y >= b.y1 {
			continue
		}
		title := fmt.Sprintf("Power state %d", b.state)
		if b.state >= 0 && b.state < len(powerNames) {
			title = powerNames[b.state]
		}
		const layout = "Mon 2 Jan 15:04"
		var when string
		switch {
		case b.from.IsZero() && b.to.IsZero():
			when = "As far back as the server's records go"
		case b.from.IsZero():
			when = "Until " + b.to.Local().Format(layout)
		case b.to.IsZero():
			when = fmt.Sprintf("Since %s (%s)", b.from.Local().Format(layout), spanText(time.Since(b.from)))
		default:
			when = fmt.Sprintf("%s to %s (%s)", b.from.Local().Format(layout), b.to.Local().Format(layout), spanText(b.to.Sub(b.from)))
		}
		return tip(title, when), qt.NewQRect4(b.x0-1+int(r.X())-dx, b.y0+int(r.Y())-dy, b.x1-b.x0+2, b.y1-b.y0)
	}
	return "", nil
}

// spanText is a duration in its two largest units.
func spanText(d time.Duration) string {
	m := int(d.Minutes())
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m < 24*60:
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("%d d %d h", m/(24*60), m/60%24)
}

// retheme sets the tab's icons and label colors again after a palette
// change.
func (dv *detailsTab) retheme() {
	for _, set := range dv.icons {
		set()
	}
	dv.render()
}
