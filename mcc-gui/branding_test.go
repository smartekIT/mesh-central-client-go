package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"testing"

	qt "github.com/mappu/miqt/qt6"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

func TestBranding(t *testing.T) {
	// 450x66 with r drawn, the rest transparent.
	logo := func(r image.Rectangle, c color.Color) []byte {
		img := image.NewNRGBA(image.Rect(0, 0, 450, 66))
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
		var b bytes.Buffer
		png.Encode(&b, img)
		return b.Bytes()
	}
	ui(t, func() {
		win = qt.NewQMainWindow2()
		defer func() { win = nil }()
		show := func(br meshcentral.Branding) {
			branding = br
			applyBranding()
		}
		applyBranding() // the window is newer than the UI
		if startBrand.w.IsHidden() || !topBrand.w.IsHidden() || win.WindowTitle() != appName {
			t.Errorf("before connecting: window %q", win.WindowTitle())
		}
		setConnected(true)
		// The app's icon and MeshCentral in the top bar.
		stock := func() bool {
			return !topBrand.w.IsHidden() && !topBrand.logo.IsHidden() && topBrand.logo.StyleSheet() == "" &&
				!topBrand.title.IsHidden() && topBrand.title.Text() == "MeshCentral" && win.WindowTitle() == appName
		}
		if !startBrand.w.IsHidden() || !stock() {
			t.Errorf("connected, not branded: %q, window %q", topBrand.title.Text(), win.WindowTitle())
		}
		show(meshcentral.Branding{Title: "Example IT"})
		if topBrand.w.IsHidden() || topBrand.title.Text() != "Example IT" || win.WindowTitle() != "Example IT · "+appName {
			t.Errorf("title only: %q, window %q", topBrand.title.Text(), win.WindowTitle())
		}

		// Dark and white logos both read, on a tile where the window hides them.
		for _, c := range []struct {
			drawn image.Rectangle
			c     color.Color
			dark  bool
			tile  string // "" for none
			title bool
		}{
			{image.Rect(10, 20, 110, 46), color.White, false, mastheadBlue, false},
			{image.Rect(10, 20, 110, 46), color.White, true, "", false},
			{image.Rect(10, 20, 110, 46), color.Black, false, "", false},
			{image.Rect(10, 20, 110, 46), color.Black, true, "#ffffff", false},
			{image.Rect(10, 20, 36, 46), color.Black, false, "", true}, // a symbol
			{image.Rect(0, 0, 450, 66), color.White, false, "", false}, // a banner
		} {
			setPref("theme", map[bool]string{true: "dark", false: "light"}[c.dark])
			applyTheme()
			show(meshcentral.Branding{Title: "Example IT", Logo: logo(c.drawn, c.c)})
			b := topBrand
			size, sheet := b.logo.SizeHint(), b.logo.StyleSheet()
			if b.logo.IsHidden() || b.title.IsHidden() == c.title || (sheet == "") != (c.tile == "") || !strings.Contains(sheet, c.tile) || size.Width() > b.width || size.Height() > b.height {
				t.Errorf("%v in %v, dark %v: hidden %v, title hidden %v, %dx%d, %q", c.c, c.drawn, c.dark, b.logo.IsHidden(), b.title.IsHidden(), size.Width(), size.Height(), sheet)
			}
		}
		// The tile is the server's header, unless that hides the logo too.
		setPref("theme", "light")
		applyTheme()
		for header, want := range map[string]string{"#09090b": "#09090b", "#fafafa": mastheadBlue} {
			show(meshcentral.Branding{Logo: logo(image.Rect(10, 20, 110, 46), color.White), Headers: []string{header}})
			if sheet := topBrand.logo.StyleSheet(); !strings.Contains(sheet, want) {
				t.Errorf("header %s: %q", header, sheet)
			}
		}
		// Cut to 450x10, too wide to read.
		show(meshcentral.Branding{Title: "Example IT", Logo: logo(image.Rect(0, 20, 450, 30), color.Black)})
		if !topBrand.logo.IsHidden() || topBrand.title.IsHidden() {
			t.Error("a tiny logo shown instead of the title")
		}
		show(meshcentral.Branding{Title: "MeshCentral - Example", Logo: logo(image.Rectangle{}, color.White)})
		if !topBrand.logo.IsHidden() || topBrand.title.IsHidden() || win.WindowTitle() != "MeshCentral - Example" {
			t.Errorf("an empty logo: window title %q", win.WindowTitle())
		}

		// Off, or disconnected, it's the app's own.
		setPref("branding", "off")
		applyBranding()
		if !stock() {
			t.Error("branding shown while off")
		}
		setPref("branding", "")
		applyBranding()
		setConnected(false)
		if startBrand.w.IsHidden() || !topBrand.w.IsHidden() || win.WindowTitle() != appName {
			t.Errorf("disconnected: window %q", win.WindowTitle())
		}
	})
}
