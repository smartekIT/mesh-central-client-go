package main

import (
	"errors"

	qt "github.com/mappu/miqt/qt6"

	"github.com/smartekIT/mesh-central-client-go/internal/config"
)

// The optional app password, see internal/config/lock.go. The app asks for it
// once, when it opens.

var (
	lockDialog *form  // open while asking for it
	lockedLink string // a Router link that arrived meanwhile
)

// whenUnlocked runs then once the saved logins can be read, asking for the
// app password if it takes one. cancelled (may be nil) runs when it isn't given.
func whenUnlocked(then, cancelled func()) {
	if lockDialog != nil {
		return
	}
	if !config.Locked() {
		then()
		return
	}
	f := newForm("App password", "Unlock")
	lockDialog = f
	f.addText("The saved logins are locked with the app password.")
	password := f.password("App password", nil)
	f.try = func() error {
		err := config.Unlock(password.Text())
		if err == nil {
			if err := config.SealLeftovers(); err != nil {
				logf("%v", err)
				showError(err)
			}
		}
		if err != nil {
			password.SelectAll()
			password.SetFocus()
		}
		return err
	}
	forgot := qt.NewQPushButton3("Forgot password…")
	forgot.SetAutoDefault(false)
	forgot.OnClicked(func() {
		askForget(f.d.QWidget, "The saved logins can't be read without the app password.", f.d.Accept)
	})
	f.addFooter(forgot.QWidget)
	if !connected && profileSel.Count() == 0 { // at the start
		f.cancel.SetText("Quit")
	}
	f.d.OnFinished(func(r int) {
		lockDialog = nil
		if r != int(qt.QDialog__Accepted) {
			lockedLink = ""
			if cancelled != nil {
				cancelled()
			}
			return
		}
		refreshLockRow()
		then()
		if link := lockedLink; link != "" {
			lockedLink = ""
			handleRouterLink(link)
		}
	})
	f.show(420, func() {})
	password.SetFocus()
}

// askForget offers to delete the saved logins, why saying what's wrong with
// them.
func askForget(over *qt.QWidget, why string, done func()) {
	b := qt.NewQMessageBox6(qt.QMessageBox__Warning, "Forgot password",
		why+"\n\nDelete the saved logins and the app password? The profiles stay, edit them to enter their passwords again.",
		qt.QMessageBox__Cancel, over)
	b.SetTextFormat(qt.PlainText)
	b.SetAttribute(qt.WA_DeleteOnClose)
	b.AddButton2("Delete saved logins", qt.QMessageBox__DestructiveRole).OnClicked(func() {
		if err := config.ForgetLogins(); err != nil {
			showError(err)
			return
		}
		logf("Deleted the saved logins and the app password")
		done()
	})
	b.Open()
}

// offerForget is for logins that can't be read anymore.
func offerForget(err error) { askForget(parent(), err.Error(), refreshLockRow) }

// lockRow is the app password in Settings.
type lockRow struct {
	w           *qt.QWidget
	status      *qt.QLabel
	set, remove *qt.QPushButton
	on          bool
	lost        error // the saved logins can only be deleted
}

func (sp *settingsPage) newLockRow() *lockRow {
	r := &lockRow{w: qt.NewQWidget2(), status: newElidedLabel("")}
	r.set = tabButton(&sp.icons, "Set…", "lock", "Encrypts the saved logins with a password, asked for when the app opens")
	r.remove = tabButton(&sp.icons, "Remove…", "trash-can", "Saved logins open with your system login again")
	r.set.OnClicked(r.change)
	r.remove.OnClicked(r.drop)
	l := hbox(false)
	l.AddWidget2(r.status.QWidget, 1)
	l.AddWidget(r.set.QWidget)
	l.AddWidget(r.remove.QWidget)
	r.w.SetLayout(l.QLayout)
	r.refresh()
	return r
}

func (r *lockRow) refresh() {
	on, err := config.HasAppPassword()
	r.on, r.lost = on, nil
	if errors.Is(err, config.ErrLockMissing) {
		r.lost = err
	}
	text, action := "Not set, anyone using your system account can connect", "Set…"
	if on {
		text, action = "Asked for when the app opens", "Change…"
	} else if r.lost != nil {
		text, action = "Its keyring entry is gone, the saved logins can't be read", "Delete saved logins…"
	} else if err != nil {
		text = "Not available: " + err.Error()
	}
	setStatus(r.status, text, err != nil)
	r.set.SetText(action)
	r.set.SetAccessibleName(action)
	r.set.SetEnabled(err == nil || r.lost != nil)
	r.remove.SetVisible(on)
}

// change sets the app password, or changes it.
func (r *lockRow) change() {
	r.refresh() // the CLI may have changed it
	if r.lost != nil {
		offerForget(r.lost)
		return
	}
	title := "Set app password"
	if r.on {
		title = "Change app password"
	}
	f := newForm(title, "Save")
	f.addText("The app asks for it when it opens, mcc each time it logs in. It can't be recovered: " +
		"without it the saved logins have to be deleted and entered again.")
	f.addText(config.PasswordTips)
	var current *qt.QLineEdit
	if r.on {
		current = f.password("Current password", nil)
	}
	password := f.password("New password", func(s string) error {
		if s == "" {
			return errors.New("required")
		}
		return nil
	})
	bar := qt.NewQProgressBar2()
	bar.SetRange(0, int(config.Strong))
	bar.SetTextVisible(false)
	bar.SetFixedWidth(120)
	bar.SetAccessibleName("Password strength")
	rating := newElidedLabel("")
	rate := func(s string) {
		strength, text := config.PasswordStrength(s)
		bar.SetValue(int(strength))
		setStatus(rating, text, strength == config.Weak)
	}
	rate("")
	password.OnTextChanged(rate)
	strength := hbox(false, bar.QWidget)
	strength.AddWidget2(rating.QWidget, 1)
	row := qt.NewQWidget2()
	row.SetLayout(strength.QLayout)
	f.add("Strength", row)
	f.password("Repeat it", func(s string) error {
		if s != password.Text() {
			return errors.New("doesn't match")
		}
		return nil
	})
	var unfinished error
	f.try = func() error {
		cur := ""
		if current != nil {
			cur = current.Text()
		}
		err := config.SetAppPassword(cur, password.Text())
		if errors.Is(err, config.ErrUnfinished) { // it's set
			unfinished, err = err, nil
		}
		return err
	}
	f.show(460, func() {
		logf("App password set")
		refreshLockRow()
		if unfinished != nil {
			showError(unfinished)
		}
	})
}

func (r *lockRow) drop() {
	f := newForm("Remove app password", "Remove")
	current := f.password("Current password", nil)
	f.try = func() error { return config.RemoveAppPassword(current.Text()) }
	f.show(420, func() {
		logf("App password removed")
		refreshLockRow()
	})
}

// refreshLockRow is for after a dialog, which can outlive the tab.
func refreshLockRow() {
	if settingsTab != nil {
		settingsTab.lock.refresh()
	}
}
