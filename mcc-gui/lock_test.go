package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/spf13/viper"
	"github.com/zalando/go-keyring"

	"github.com/smartekIT/mesh-central-client-go/internal/config"
	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// Settings sets, changes and removes the app password; the app asks for it
// before the saved logins are used, links wait for it.
func TestAppPassword(t *testing.T) {
	keyring.MockInit()
	config.LockAgain()
	viper.SetConfigFile(filepath.Join(t.TempDir(), "config.json"))
	t.Cleanup(func() { keyring.MockInit(); config.LockAgain(); viper.Reset() })
	if err := config.CreateConfig(config.Profile{Name: "work", Server: "mesh.example.com", Username: "alice"}, "pw1"); err != nil {
		t.Fatal(err)
	}
	ui(t, func() {
		refreshProfiles()
		openSettings()
		defer settingsTab.close()
		row := settingsTab.lock
		if row.remove.IsVisibleTo(row.w) || row.set.Text() != "Set…" {
			t.Error("offers to remove a password that isn't set")
		}
		row.set.Click()
		w, ok := visibleForm(t, "Set app password")
		if w == nil {
			return
		}
		e := formEdits(w)
		for _, c := range []struct {
			password, repeat string
			ok               bool
		}{{"", "", false}, {"short", "short", true}, {"correct horse", "correct hors", false}, {"correct horse", "correct horse", true}} {
			e[0].SetText(c.password)
			e[1].SetText(c.repeat)
			if ok.IsEnabled() != c.ok {
				t.Errorf("%q and %q: Save enabled %v", c.password, c.repeat, ok.IsEnabled())
			}
		}
		// The meter follows the new password.
		var bar *qt.QProgressBar
		for _, o := range descendants(w.QObject, "QProgressBar") {
			bar = qt.UnsafeNewQProgressBar(o.UnsafePointer())
		}
		for _, c := range []struct {
			password string
			want     config.Strength
		}{{"", config.NoPassword}, {"short", config.Weak}, {"Password123!", config.Weak}, {"correct horse battery staple", config.Strong}, {"correct horse", config.Fair}} {
			e[0].SetText(c.password)
			if bar.Value() != int(c.want) {
				t.Errorf("%q: strength %d, want %d", c.password, bar.Value(), c.want)
			}
		}
		for _, mode := range []qt.QLineEdit__EchoMode{qt.QLineEdit__Password, qt.QLineEdit__Normal, qt.QLineEdit__Password} {
			if e[0].EchoMode() != mode || e[1].EchoMode() != qt.QLineEdit__Password {
				t.Errorf("echo modes %d and %d, want %d and the other hidden", e[0].EchoMode(), e[1].EchoMode(), mode)
			}
			e[0].Actions()[0].Trigger() // the eye
		}
		ok.Click()
		if on, _ := config.HasAppPassword(); !on || !row.remove.IsVisibleTo(row.w) || row.set.Text() != "Change…" {
			t.Errorf("set %v, the button says %q", on, row.set.Text())
		}

		config.LockAgain() // as the next start
		runs, cancels := 0, 0
		ask := func() { whenUnlocked(func() { runs++ }, func() { cancels++ }) }
		ask()
		ask() // one dialog is enough
		f := lockDialog
		handleRouterLink("mcrouter://bad")
		if runs != 0 || f == nil || lockedLink == "" {
			t.Error("went on without the password")
			return
		}
		f.d.Reject()
		if runs != 0 || cancels != 1 || lockDialog != nil || lockedLink != "" {
			t.Errorf("cancelled: ran %d, cancelled %d, link %q", runs, cancels, lockedLink)
		}
		ask()
		f = lockDialog
		password := formEdits(f.d.QWidget)[0]
		password.SetText("wrong password")
		f.ok.Click()
		if lockDialog == nil || !strings.Contains(f.errLbl.Text(), "wrong") || !config.Locked() {
			t.Errorf("a wrong password: %q", f.errLbl.Text())
		}
		password.SetText("correct horse")
		f.ok.Click()
		if runs != 1 || lockDialog != nil || config.Locked() {
			t.Errorf("the right password: ran %d", runs)
		}
		ask()
		if p, _ := config.GetProfile("work"); runs != 2 || p.Password != "pw1" {
			t.Errorf("unlocked, ran %d, password %q", runs, p.Password)
		}

		row.remove.Click()
		if w, ok = visibleForm(t, "Remove app password"); w == nil {
			return
		}
		formEdits(w)[0].SetText("correct horse")
		ok.Click()
		if on, _ := config.HasAppPassword(); on || row.remove.IsVisibleTo(row.w) {
			t.Error("the password is still set")
		}
	})
}

// Forgot password deletes the saved logins after a yes and goes on without
// an app password. The profile's editor then says there's no password.
func TestForgotAppPassword(t *testing.T) {
	keyring.MockInit()
	config.LockAgain()
	viper.SetConfigFile(filepath.Join(t.TempDir(), "config.json"))
	t.Cleanup(func() { keyring.MockInit(); config.LockAgain(); viper.Reset() })
	if err := config.CreateConfig(config.Profile{Name: "work", Server: "mesh.example.com", Username: "alice"}, "pw1"); err != nil {
		t.Fatal(err)
	}
	if err := config.SetAppPassword("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	ui(t, func() {
		refreshProfiles()
		// editor is what the empty password field says.
		editor := func() string {
			p, _ := config.GetProfile("work")
			showProfileDialog(false, &p)
			w, _ := visibleForm(t, "Edit profile")
			if w == nil {
				return ""
			}
			defer qt.UnsafeNewQDialog(w.UnsafePointer()).Reject()
			for _, e := range formEdits(w) {
				if e.EchoMode() == qt.QLineEdit__Password {
					return e.PlaceholderText() // the first, the login key is after it
				}
			}
			return ""
		}
		if got := editor(); got != "unchanged" {
			t.Errorf("with a saved password the editor says %q", got)
		}

		config.LockAgain()
		runs := 0
		whenUnlocked(func() { runs++ }, nil)
		// answer opens Forgot password and clicks the button called text.
		answer := func(text string) {
			for _, o := range lockDialog.d.Children() {
				if o.Inherits("QPushButton") {
					qt.UnsafeNewQPushButton(o.UnsafePointer()).Click()
				}
			}
			for _, w := range qt.QApplication_TopLevelWidgets() {
				if !w.IsVisible() || w.WindowTitle() != "Forgot password" {
					continue
				}
				for _, b := range qt.UnsafeNewQMessageBox(w.UnsafePointer()).Buttons() {
					if strings.ReplaceAll(b.Text(), "&", "") == text {
						b.Click()
						return
					}
				}
			}
			t.Errorf("no %q to click", text)
		}
		answer("Cancel")
		if runs != 0 || lockDialog == nil || !config.Locked() {
			t.Error("cancelling went on")
			return
		}
		answer("Delete saved logins")
		if on, _ := config.HasAppPassword(); on || runs != 1 || lockDialog != nil {
			t.Errorf("deleted: app password %v, ran %d", on, runs)
		}
		if p, ok := config.GetProfile("work"); !ok || p.Password != "" {
			t.Errorf("left %+v", p)
		}
		if got := editor(); got != "none saved" {
			t.Errorf("without a saved password the editor says %q", got)
		}
	})
}

// Every dialog that asks for a password, key or token hides it, with an eye
// button to show it.
func TestHiddenFields(t *testing.T) {
	ui(t, func() {
		for _, c := range []struct {
			title  string
			open   func()
			hidden int
		}{
			{"Edit profile", func() {
				showProfileDialog(false, &config.Profile{Name: "work", Server: "mesh.example.com", Username: "alice", LoginKey: "key1"})
			}, 2},
			{"Two-factor authentication", func() { go promptToken(true, false, false) }, 1},
			{"SSH to switch", func() { go askSSHLogin("switch", "admin", meshcentral.SSHPrompt{}) }, 1},
			{"SSH to router", func() { go askSSHLogin("router", "admin", meshcentral.SSHPrompt{Passphrase: true}) }, 1},
		} {
			c.open()
			var d *qt.QWidget
			for end := time.Now().Add(5 * time.Second); d == nil && time.Now().Before(end); settle() {
				for _, w := range qt.QApplication_TopLevelWidgets() {
					if w.IsVisible() && w.WindowTitle() == c.title {
						d = w
					}
				}
			}
			if d == nil {
				t.Errorf("no dialog %q", c.title)
				continue
			}
			hidden := 0
			for _, o := range descendants(d.QObject, "QLineEdit") {
				e := qt.UnsafeNewQLineEdit(o.UnsafePointer())
				if e.EchoMode() != qt.QLineEdit__Password {
					continue
				}
				hidden++
				if len(e.Actions()) != 1 {
					t.Errorf("%s: a hidden field without an eye", c.title)
					continue
				}
				e.Actions()[0].Trigger()
				shown := e.EchoMode()
				e.Actions()[0].Trigger()
				if shown != qt.QLineEdit__Normal || e.EchoMode() != qt.QLineEdit__Password {
					t.Errorf("%s: the eye shows it as %d, then %d", c.title, shown, e.EchoMode())
				}
			}
			if hidden != c.hidden {
				t.Errorf("%s: %d hidden fields, want %d", c.title, hidden, c.hidden)
			}
			qt.UnsafeNewQDialog(d.UnsafePointer()).Reject()
		}
	})
}
