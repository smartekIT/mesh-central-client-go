package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// The line under a device's name has the fields picked, in their order,
// without those the device doesn't have.
func TestDeviceFields(t *testing.T) {
	ui(t, func() {
		d := meshcentral.Device{Id: "a", MeshID: "m", Group: "G", DisplayName: "Reception", Name: "pc-01", IP: "192.0.2.1", OS: "Windows 11", Conn: 5, Pwr: 1,
			Desc: "Front desk,\nsecond screen", Users: []string{`EXAMPLE\alice`, "bob"}, LockedUsers: []string{"bob"},
			Idle: 125 * time.Minute, WSC: &meshcentral.WSC{AV: "OK", Firewall: "PROBLEM"}}
		off := meshcentral.Device{Id: "b", MeshID: "m", Group: "G", Name: "b", Idle: time.Hour}
		setDevices([]meshcentral.Device{d, off})
		lastSeen["a"], lastSeen["b"] = time.Now(), time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local)
		for _, c := range []struct{ pref, on, off string }{
			{"", "pc-01 · 192.0.2.1 · Windows 11", "offline · b"},
			{noFields, "", "offline"},
			{"desc,user", "alice, bob (locked) · Front desk, second screen", "offline"},
			{"conn,idle,lastseen", "Agent + AMT · idle 2 h 5 min", "offline · last seen 2026-12-01 09:30"},
			{"av,update,firewall", "AV OK · Firewall BAD", "offline"},
		} {
			setPref("deviceFields", c.pref)
			if on, off := treeRowData("a").sub, treeRowData("b").sub; on != c.on || off != c.off {
				t.Errorf("%q: %q and %q, want %q and %q", c.pref, on, off, c.on, c.off)
			}
		}
	})
}

// Settings' boxes store the pick, and nothing for the default one.
func TestPickDeviceFields(t *testing.T) {
	ui(t, func() {
		openSettings()
		defer func() { settingsTab.close() }()
		box := func(label string) *qt.QCheckBox {
			for _, w := range qt.QApplication_AllWidgets() {
				if w.Inherits("QCheckBox") && settingsTab.w.IsAncestorOf(w) {
					if c := qt.UnsafeNewQCheckBox(w.UnsafePointer()); c.Text() == label {
						return c
					}
				}
			}
			t.Errorf("no box %q", label)
			return qt.NewQCheckBox2()
		}
		for _, c := range []struct{ label, want string }{
			{"Description", "host,ip,desc,os"},
			{"Description", ""},
			{"Operating system", "host,ip"},
			{"Hostname", "ip"},
			{"IP address", noFields},
			{"Logged in users", "user"},
		} {
			box(c.label).Click()
			if got := pref("deviceFields"); got != c.want {
				t.Errorf("after %s: %q, want %q", c.label, got, c.want)
			}
		}
		setPref("deviceFields", "")
		settingsTab.sync()
		if !box("Hostname").IsChecked() || box("Logged in users").IsChecked() {
			t.Error("another profile's fields aren't shown")
		}
	})
}

// A row too narrow for its line has it in its tooltip, escaped.
func TestDeviceTip(t *testing.T) {
	ui(t, func() {
		setPref("deviceFields", "desc")
		setDevices([]meshcentral.Device{{Id: "a", MeshID: "m", Name: "a", Pwr: 1, Desc: "<b>Front desk</b>",
			Sessions: []meshcentral.Session{{Kind: "Terminal", User: "user//bob", Count: 1}}}})
		if tip := deviceTip("a", 2000); tip != sessionsTip("a") {
			t.Errorf("wide: %q", tip)
		}
		if tip := deviceTip("a", 80); !strings.Contains(tip, "&lt;b&gt;Front desk") || !strings.Contains(tip, "Terminal: bob") {
			t.Errorf("narrow: %q", tip)
		}
		if tip := deviceTip("m", 10); tip != "" {
			t.Errorf("group: %q", tip)
		}
	})
}

// Every field has its own key, one that fits in the pref.
func TestDeviceFieldKeys(t *testing.T) {
	var keys []string
	for _, f := range deviceFields {
		if f.key == "" || f.key == noFields || strings.Contains(f.key, ",") || slices.Contains(keys, f.key) {
			t.Errorf("key %q", f.key)
		}
		keys = append(keys, f.key)
	}
}
