package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"slices"
	"strings"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// mastheadBlue is the web UI's header where the server's style sheets don't
// give it another color. Logos are made for it.
const mastheadBlue = "#003366"

// brandSpot is a place for the server's logo, or its title without one. The
// app keeps the system's look otherwise.
type brandSpot struct {
	w             *qt.QWidget
	logo, title   *qt.QLabel
	height, width int // the most the logo takes
}

// Only the connected server's branding shows, in the top bar and the window's
// title and icon. The top bar has the app's icon and "MeshCentral" for a server
// without any. Before connecting it's the app's own, on the empty Recent tab:
// picking through profiles doesn't change the app.
var (
	branding             meshcentral.Branding
	topBrand, startBrand *brandSpot
)

func newBrandSpot(height, width int) *brandSpot {
	b := &brandSpot{w: qt.NewQWidget2(), logo: qt.NewQLabel2(), title: qt.NewQLabel2(), height: height, width: width}
	b.title.SetTextFormat(qt.PlainText)
	f := b.title.Font()
	f.SetBold(true)
	f.SetPointSizeF(f.PointSizeF() * (1 + float64(height)/200)) // a little larger the larger the logo
	b.title.SetFont(f)
	b.w.SetLayout(hbox(false, b.logo.QWidget, b.title.QWidget).QLayout)
	return b
}

// set shows logo, or title where there's none, it's only a symbol or so wide
// that it would be tiny. As in the web UI, a logo usually has the name.
// Headers are colors to put a logo on that the window hides.
func (b *brandSpot) set(logo image.Image, banner bool, title string, headers ...string) {
	if logo != nil && title != "" && 5*b.width*logo.Bounds().Dy() < 2*b.height*logo.Bounds().Dx() {
		logo = nil // under 2/5 of the height
	}
	b.logo.Clear()
	b.logo.SetVisible(logo != nil)
	symbol := false
	if logo != nil {
		w, h := float64(logo.Bounds().Dx()), float64(logo.Bounds().Dy())
		symbol = w < 2*h
		// Hard to read on the window, it gets a tile it does read on.
		tile, pad, padX := "", 0, 0
		if !banner {
			lost := lostOn(logo, qt.QGuiApplication_Palette().ColorWithCr(qt.QPalette__Window))
			for _, c := range append(slices.Clone(headers), mastheadBlue, "#ffffff") {
				if lost <= 0.05 {
					break // reads well enough
				}
				if l := lostOn(logo, qt.NewQColor6(c)); l < lost {
					lost, tile, pad = l, c, b.height/8
					padX = 2 * pad
				}
			}
		}
		height := min(float64(b.height-2*pad), float64(b.width-2*padX)*h/w)
		ratio := b.w.DevicePixelRatioF()
		pm := pixmapPNG(logo).ScaledToHeight2(max(1, int(height*ratio)), qt.SmoothTransformation)
		pm.SetDevicePixelRatio(ratio)
		sheet := ""
		if tile != "" {
			sheet = fmt.Sprintf("background: %s; border-radius: %dpx; padding: %dpx %dpx", tile, pad+2, pad, padX)
		}
		b.logo.SetStyleSheet(sheet)
		b.logo.SetPixmap(pm)
	}
	b.title.SetText(b.title.FontMetrics().ElidedText(title, qt.ElideRight, b.width))
	b.title.SetVisible(title != "" && (logo == nil || symbol))
}

// updateBranding asks the server just connected to for its branding in the
// background.
func updateBranding(server string, insecure bool) {
	if pref("branding") == "off" {
		return
	}
	id := session.id
	go func() {
		br, err := meshcentral.FetchBranding(context.Background(), server, insecure)
		mainthread.Start(func() {
			if id != session.id {
				return
			}
			if err != nil {
				logf("Reading the server's branding failed: %v", err)
				return
			}
			branding = br
			applyBranding()
		})
	}()
}

// applyBranding shows the connected server's branding, or the app's own.
func applyBranding() {
	var br meshcentral.Branding
	if connected && pref("branding") != "off" {
		br = branding
	}
	logo, banner := logoImage(br.Logo)
	name := br.Title
	if logo == nil && name == "" {
		logo, _ = logoImage(appIconPNG)
		banner, name = true, "MeshCentral" // a banner has a background of its own
	}
	topBrand.set(logo, banner, name, br.Headers...)
	topBrand.w.SetVisible(connected)

	icon := appIcon()
	if img, _, err := image.Decode(bytes.NewReader(br.Icon)); err == nil {
		icon = qt.NewQIcon2(pixmapPNG(img))
	}
	qt.QGuiApplication_SetWindowIcon(icon)
	if win != nil {
		title := appName
		if strings.Contains(br.Title, "MeshCentral") {
			title = br.Title
		} else if br.Title != "" {
			title = br.Title + " · " + appName
		}
		win.SetWindowTitle(title)
	}
}

// logoImage decodes a server's logo, nil without one. By Go rather than Qt,
// static builds don't have its JPEG plugin. Logos come with any padding or
// none, so a transparent one is cut to what's drawn; one that starts opaque
// is a banner, whole as it is.
func logoImage(b []byte) (img image.Image, banner bool) {
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	r := src.Bounds()
	if _, _, _, a := src.At(r.Min.X, r.Min.Y).RGBA(); a == 0xffff {
		return src, true
	}
	var drawn image.Rectangle
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if _, _, _, a := src.At(x, y).RGBA(); a > 0x0fff { // not the faint end of a shadow
				drawn = drawn.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if drawn.Empty() {
		return nil, false
	}
	out := image.NewNRGBA(image.Rect(0, 0, drawn.Dx(), drawn.Dy()))
	draw.Draw(out, out.Rect, src, drawn.Min, draw.Src)
	return out, false
}

// lostOn is the share of what img draws that hardly shows on bg.
func lostOn(img image.Image, bg *qt.QColor) float64 {
	back := luminance(bg) + 0.05
	b := img.Bounds()
	drawn, lost := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A < 0x80 {
				continue
			}
			drawn++
			l := luminanceRGB(float64(c.R)/0xff, float64(c.G)/0xff, float64(c.B)/0xff) + 0.05
			if max(l, back)/min(l, back) < 2 {
				lost++
			}
		}
	}
	return float64(lost) / float64(max(drawn, 1))
}
