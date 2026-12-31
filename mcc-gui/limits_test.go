package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// closeDialogs closes the message boxes a test left open.
func closeDialogs() {
	for _, w := range qt.QApplication_TopLevelWidgets() {
		if w.Inherits("QMessageBox") && w.IsVisible() {
			w.Close()
		}
	}
}

// The right-click menu, device bar and quick actions leave out what a
// device's agent can't do, and keep the rest.
func TestDeviceLimits(t *testing.T) {
	ui(t, func() {
		setConnected(true)
		setDevices([]meshcentral.Device{
			{Id: "ios", MeshID: "m", Group: "G", Name: "phone", Pwr: 1, Conn: 1, Agent: true, Caps: 5, BaseOS: "iOS"},
			{Id: "mac", MeshID: "m", Group: "G", Name: "mac", Pwr: 1, Conn: 1, Agent: true, Caps: 7, BaseOS: "macOS"},
			{Id: "pc", MeshID: "m", Group: "G", Name: "pc", Pwr: 1, Conn: 1, Agent: true, Caps: 7, OS: "Windows", BaseOS: "Windows"},
			{Id: "ssh", MeshID: "m", Group: "G", Name: "ssh", Pwr: 1, Local: true, BaseOS: "Linux"},
		})
		phone := []string{"Shell", "Open", "Add route…", "Run command…", "Copy SSH config…", "Forget SSH host key…", "Wake up", "Sleep…", "Restart…", "Power off…"}
		for id, want := range map[string]struct{ off, bar []string }{
			"ios": {phone, []string{"shell", "consent", "run", "route"}},
			"mac": {[]string{"Sleep…"}, nil},
			"pc":  {nil, nil},
			"ssh": {nil, []string{"desktop", "files", "consent", "run"}},
		} {
			d := devices[deviceIdx[id]]
			m := qt.NewQMenu2()
			deviceMenu(m, d, nil)
			var off []string
			var walk func(*qt.QMenu)
			walk = func(m *qt.QMenu) {
				for _, a := range m.Actions() {
					sub := qt.QMenu_MenuInAction(a)
					if a.Text() == "User consent" {
						for _, c := range sub.Actions() {
							if on := c.IsSeparator() || c.IsEnabled(); on != (id != "ios") && !c.IsSeparator() {
								t.Errorf("%s: %s enabled: %v", id, c.Text(), on)
							}
						}
						continue
					}
					if !a.IsSeparator() && !a.IsEnabled() {
						off = append(off, a.Text())
					}
					if sub != nil {
						walk(sub)
					}
				}
			}
			walk(m)
			m.Delete()
			slices.Sort(off)
			slices.Sort(want.off)
			if !slices.Equal(off, want.off) {
				t.Errorf("%s: the menu has off %q, want %q", id, off, want.off)
			}

			selectedID = id
			updateDeviceBar()
			for key, a := range barActs {
				if want := !slices.Contains(want.bar, key); a.IsEnabled() != want {
					t.Errorf("%s: %s on the bar enabled: %v", id, key, !want)
				}
			}

			for _, r := range paletteActions(d) {
				if slices.Contains(want.off, r.title) || id == "ios" && strings.Contains(r.title, " route") {
					t.Errorf("%s: quick actions offer %q", id, r.title)
				}
			}
		}
		selectedID = ""
		updateDeviceBar()

		// Recent and links get there without the menus.
		n := len(routes)
		useRoute(&activeRoute{device: "phone", route: &meshcentral.Route{NodeID: "ios", RemotePort: 80}}, false)
		if len(routes) != n {
			t.Error("a route to an iOS device started")
		}
		closeDialogs()
	})
}

// On iOS, folders can be made and things renamed but at the top, and nothing
// is edited, cut or copied.
func TestFilesLimits(t *testing.T) {
	root := fakeFiles(t)
	os.Mkdir(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "a.txt"), []byte("a"), 0o644)
	var ft *filesTab
	ui(t, func() {
		setConnected(true)
		setDevices([]meshcentral.Device{{Id: "n", MeshID: "m", Group: "G", Name: "phone", Pwr: 1, BaseOS: "iOS"}})
		openFilesTab(devices[0], consent{})
		ft = filesTabs[0]
	})
	t.Cleanup(func() { mainthread.Wait(func() { closeDialogs(); ft.close() }) })
	waitFor(t, "the listing", func() bool { return slices.Equal(shownNames(ft), []string{"docs"}) })
	check := func(where string, on bool) {
		ft.list.SetCurrentItem(ft.list.TopLevelItem(0))
		if ft.mkdirBtn.IsEnabled() != on || ft.renameBtn.IsEnabled() != on {
			t.Errorf("%s: new folder %v, rename %v, want %v", where, ft.mkdirBtn.IsEnabled(), ft.renameBtn.IsEnabled(), on)
		}
		if !ft.upload.IsEnabled() || !ft.deleteBtn.IsEnabled() {
			t.Errorf("%s: upload or delete is off", where)
		}
	}
	mainthread.Wait(func() { check("top", false); ft.navigate("/docs") })
	waitFor(t, "the folder", func() bool { return slices.Equal(shownNames(ft), []string{"a.txt"}) })
	mainthread.Wait(func() {
		check("folder", true)
		fileClip.nodeID, fileClip.paths = "", nil
		ft.clip(ft.selected(), false)
		if ft.canPaste() || !strings.HasPrefix(ft.status.Text(), "Not available") {
			t.Errorf("copied, status %q", ft.status.Text())
		}
		ft.activate(ft.selected()[0])
		if len(editors) != 0 {
			t.Error("the editor opened")
		}
	})
}
