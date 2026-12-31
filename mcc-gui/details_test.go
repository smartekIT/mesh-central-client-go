package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// One Details tab per device, the device's text shown as text, closed with
// the session.
func TestDetailsTab(t *testing.T) {
	var dv *detailsTab
	ui(t, func() {
		setConnected(true)
		setDevices([]meshcentral.Device{{Id: "n", MeshID: "m", Group: "G", Name: "dev", Pwr: 1}})
		openDetails(devices[0])
		openDetails(devices[0])
		if len(detailsTabs) != 1 || tabs.Count() != 3 || tabs.TabText(2) != "dev · Details" {
			t.Errorf("%d details tabs, %d tabs", len(detailsTabs), tabs.Count())
			return
		}
		dv = detailsTabs[0]
	})
	// No server here, the load fails and says so.
	waitFor(t, "the failed load", func() bool { return dv.status.Text() != "Loading…" })
	mainthread.Wait(func() {
		if dv.status.StyleSheet() != errorStyle {
			t.Errorf("status %q isn't an error", dv.status.Text())
		}
		var node map[string]interface{}
		json.Unmarshal([]byte(`{"_id": "n", "name": "dev", "desc": "<b>rack 4</b>", "wsc": {"firewall": "BAD"}}`), &node)
		dv.info = &meshcentral.DeviceInfo{Node: node}
		dv.render()
		text := dv.view.ToPlainText()
		if !strings.Contains(text, "<b>rack 4</b>") || !strings.Contains(text, "Firewall - BAD") {
			t.Errorf("shown %q", text)
		}
		page := dv.view.ToHtml()
		if !strings.Contains(page, "#cf222e") {
			t.Error("the bad firewall isn't red")
		}
		if !strings.Contains(page, `src="icon:circle-info"`) || !strings.Contains(page, `src="icon:shield-halved"`) {
			t.Error("section titles without their icons")
		}
		disconnect()
		if len(detailsTabs) != 0 || tabs.Count() != 2 {
			t.Errorf("disconnect left %d details tabs", len(detailsTabs))
		}
	})
}

// The graph has a bar per state and day, short ones on top and wide enough
// to see, with the times in their tooltips.
func TestDetailsPower(t *testing.T) {
	ui(t, func() {
		setConnected(true)
		setDevices([]meshcentral.Device{{Id: "n", MeshID: "m", Group: "G", Name: "dev", Pwr: 1}})
		dv := &detailsTab{d: devices[0]}
		dv.build()
		detailsTabs = append(detailsTabs, dv)
		tabs.SetCurrentIndex(tabs.AddTab(dv.w, "details"))
		tabs.Window().Resize(1200, 500)
		tabs.Window().Show()
		defer tabs.Window().Hide()
		settle()
		dv.info = &meshcentral.DeviceInfo{Node: map[string]interface{}{"_id": "n", "name": "dev", "lastconnect": 1793000000000.0, "agent": map[string]interface{}{"id": 6.0}}}
		dv.render()
		// Where the values of a section before and one after the graph start.
		valuesAt := func() (x []int) {
			for _, s := range []string{"dev", "Linux 64bit"} {
				c := dv.view.Document().Find(s)
				c.SetPosition(c.SelectionStart())
				x = append(x, dv.view.CursorRect(c).X())
			}
			return x
		}
		columns := valuesAt()
		if strings.Contains(dv.view.ToPlainText(), "Power State") {
			t.Error("a graph without records")
		}

		now := time.Now()
		at := func(day, hour, min int) time.Time {
			return time.Date(now.Year(), now.Month(), now.Day()-day, hour, min, 0, 0, time.Local)
		}
		dv.power = []meshcentral.PowerChange{{}, {Time: at(3, 6, 0), State: 1}, {Time: at(2, 12, 0)}, {Time: at(2, 12, 1), State: 1}, {Time: at(1, 18, 0), State: 4}}
		dv.render()
		settle()
		if got := valuesAt(); !slices.Equal(got, columns) {
			t.Errorf("the graph moved the values from %v to %v", columns, got)
		}
		// What a day's bars show, from the longest.
		states := func(day int) (s []int) {
			barY := -1
			for _, b := range dv.powerBars {
				if barY < 0 {
					barY = b.y0
				}
				if (b.y0-barY)/(dv.view.FontMetrics().Height()*5/4) == day {
					s = append(s, b.state)
				}
			}
			return s
		}
		for day, want := range map[int][]int{0: {4}, 1: {1, 4}, 2: {1, 1, 0}, 3: {1, 0}, 6: {0}} {
			if got := states(day); !slices.Equal(got, want) {
				t.Errorf("day %d shows %v, want %v", day, got, want)
			}
		}

		// Each bar is found where it's drawn, its color in the view too.
		graph := -1
		for _, b := range dv.powerBars {
			if b.x1-b.x0 < 2 || b.x0 < 0 || b.x1 > dv.powerWidth {
				t.Errorf("bar %+v on a graph of %d", b, dv.powerWidth)
			}
		}
		view := dv.view.Viewport().Grab().ToImage()
		tipAt := func(x, y int) string {
			p := qt.NewQPoint2(x, y)
			defer p.Delete()
			text, _ := dv.powerTip(p)
			return text
		}
		left := dv.view.Viewport().Width()
		for y := range dv.view.Viewport().Height() { // where the graph is
			for x := 0; x < 200; x++ {
				if tipAt(x, y) != "" {
					if graph < 0 {
						graph = y
					}
					left = min(left, x)
				}
			}
			if graph >= 0 {
				break
			}
		}
		if graph < 0 {
			t.Fatal("no tooltip on the graph")
		}
		first := dv.powerBars[0]
		x0, y0 := left+1-first.x0, graph-first.y0
		accent := colorRGB(dv.view.Palette().ColorWithCr(qt.QPalette__Highlight))
		for _, c := range []struct {
			state    int
			from     time.Time
			tip, dur string
		}{
			{0, time.Time{}, "Offline", "Until " + at(3, 6, 0).Format("Mon 2 Jan 15:04")},
			{0, at(2, 12, 0), "Offline", "(1 min)"},
			{1, at(3, 6, 0), "Online", "(1 d 6 h)"},
			{4, at(1, 18, 0), "Deep sleep (S3)", "Since " + at(1, 18, 0).Format("Mon 2 Jan 15:04")},
		} {
			i := slices.IndexFunc(dv.powerBars, func(b powerBar) bool { return b.state == c.state && b.from.Equal(c.from) })
			if i < 0 {
				t.Errorf("no bar for %+v", c)
				continue
			}
			b := dv.powerBars[i]
			x, y := x0+(b.x0+b.x1)/2, y0+(b.y0+b.y1)/2
			if got := tipAt(x, y); !strings.Contains(got, c.tip) || !strings.Contains(got, c.dur) {
				t.Errorf("tooltip %q, want %q %q", got, c.tip, c.dur)
			}
			if got := colorRGB(qt.NewQColor4(uint(view.Pixel(x, y)))); (got == accent) != (c.state == 1) {
				t.Errorf("%s drawn in %06x, the accent is %06x", c.tip, got, accent)
			}
		}
		// Exactly where it's drawn, not just near.
		y := y0 + (first.y0+first.y1)/2
		if view.Pixel(x0+first.x0, y) != view.Pixel(x0+first.x0+3, y) || view.Pixel(x0+first.x0-1, y) == view.Pixel(x0+first.x0, y) {
			t.Error("the tooltips are off the bars")
		}
		if got := tipAt(x0+2, y0+first.y0+2); got != "" {
			t.Errorf("a tooltip on the day: %q", got)
		}

		tabs.Window().Resize(900, 500)
	})
	waitFor(t, "a narrower graph", func() bool {
		return detailsTabs[0].powerWidth == detailsTabs[0].graphWidth() && detailsTabs[0].powerWidth < 700
	})
	mainthread.Wait(disconnect)
}

// Events about the device read its details again, quietly, and keep what's
// selected.
func TestDetailsLive(t *testing.T) {
	ui(t, func() {
		setConnected(true)
		setDevices([]meshcentral.Device{{Id: "n", MeshID: "m", Group: "G", Name: "dev", Pwr: 1}, {Id: "o", MeshID: "m", Group: "G", Name: "other", Pwr: 1}})
		defer disconnect()
		dv := &detailsTab{d: devices[0]}
		dv.build()
		detailsTabs = append(detailsTabs, dv)
		for _, c := range []struct {
			action, id string
			loads      int
		}{{"nodeconnect", "n", 1}, {"sysinfohash", "n", 1}, {"ifchange", "n", 1}, {"changenode", "n", 1}, {"devicesessions", "n", 0}, {"sysinfohash", "o", 0}} {
			before := dv.loads
			event(c.action, c.id, 1)
			if got := dv.loads - before; got != c.loads {
				t.Errorf("%s of %s read the details %d times, want %d", c.action, c.id, got, c.loads)
			}
			if c.action == "ifchange" && reloadTimer != nil {
				t.Error("new details reload the device list")
			}
		}
		if dv.status.Text() == "Loading…" {
			t.Error("a live update shows as loading")
		}
		before := dv.loads
		syncDetails() // a reloaded list, as after a reconnect
		if dv.loads != before+1 {
			t.Error("a reloaded device list doesn't read the details")
		}

		node := map[string]interface{}{"_id": "n", "name": "dev", "desc": "rack 4"}
		dv.info = &meshcentral.DeviceInfo{Node: node}
		dv.render()
		dv.view.SetTextCursor(dv.view.Document().Find("rack 4"))
		node["tags"] = []interface{}{"lab"} // after it
		dv.render()
		if got := dv.view.TextCursor().SelectedText(); got != "rack 4" {
			t.Errorf("selected %q after an update", got)
		}
		node["desc"] = "rack 5"
		dv.render()
		if got := dv.view.TextCursor().SelectedText(); got != "" {
			t.Errorf("selected %q, which changed", got)
		}
	})
}
