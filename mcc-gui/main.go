// mcc-gui is the Qt (miqt) desktop front end for the same core as the mcc
// CLI: log in with a CLI profile, pick devices, run several port routes and
// shells.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"
	"github.com/spf13/viper"

	"github.com/smartekIT/mesh-central-client-go/internal/config"
	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// Build details, set by the Makefile through -ldflags -X.
var version, commit, buildDate string

const appID = "com.github.smartekIT.mcc-gui"

type activeRoute struct {
	route  *meshcentral.Route
	device string
	user   string // ssh login for an SSH route, "" for ssh's default
	app    string // what it opens with, "" goes by the port, see opener
	temp   bool   // a link's, not reopened on the next connect
}

// UI state, only touched from the Qt thread (background work hands results
// back through mainthread.Start).
var (
	win       *qt.QMainWindow
	connected bool
	// The status bar text shown while connected, restored after a reconnect.
	connectedStatus string
	// What connect used, for the SSH config snippet. id changes on every
	// connect and disconnect, so late results from an older session are
	// dropped. loading is set until the first device list arrives.
	session struct {
		profile  string
		insecure bool
		id       int
		loading  bool
	}
	devices    []meshcentral.Device // everything the server returned, sorted by name (setDevices)
	deviceIdx  map[string]int       // device ID -> index in devices
	selectedID string               // selected device, "" if none
	// Tree view of the devices passing the search/offline filter, by group.
	groupOrder    []string            // mesh IDs sorted by group name
	groupChildren map[string][]string // mesh ID -> device IDs sorted by name
	groupLabels   map[string][2]string
	shown         []bool // by device index, in the tree
	routes        []*activeRoute
	logLines      []string
	logView       *qt.QPlainTextEdit
	statusLabel   *qt.QLabel
	profileSel    *qt.QComboBox
	profileBar    *qt.QWidget // hidden while connected, the status shows the server
	connectBtn    *qt.QPushButton
	insecureChk   *qt.QCheckBox
	insecureFor   string // the profile and server insecureChk was last shown for
	searchEntry   *qt.QLineEdit
	offlineChk    *qt.QCheckBox
	devicePane    *qt.QWidget     // search, tree and device buttons
	listSplit     *qt.QSplitter   // the device list beside the tabs
	listGrip      *qt.QToolButton // on listSplit's handle, folds the list away
	listHidden    bool
	listWidth     int // to come back at
	listFoot      *qt.QWidget
	foldBtn       *qt.QPushButton // expands or collapses every group
	disconnectBtn *qt.QPushButton
	logBtn        *qt.QPushButton // shows or hides the log
	deviceTree    *qt.QTreeWidget
	treeItems     = map[string]*qt.QTreeWidgetItem{} // group and device rows by ID
	collapsed     = map[string]bool{}                // groups the user closed
	treeOrder     []string
	treeChildren  = map[string][]string{}
	treeDirty     bool
	treeBuilding  bool // selection signals from a rebuild are ignored
	routeBox      *qt.QVBoxLayout
	routeHint     *qt.QLabel
	routeRows     []*routeRow
	routesTab     *qt.QWidget
	deviceBar     *qt.QToolBar // the selected device's actions
	reloadBtn     *qt.QPushButton
	addAgentBtn   *qt.QPushButton
	reloadTimer   *time.Timer // pending debounced device list reload
	// A reload is running, and another was asked for meanwhile. A large
	// server takes seconds to send the list, overlapping loads pile up.
	reloading, reloadAgain bool
	// Right panel tabs: Recent and Routes first (not closable), then one per
	// shell.
	tabs   *qt.QTabWidget
	shells []*shellTab
	// Icon setters of the main window's widgets, rerun when the palette
	// changes (dark mode switched).
	iconSetters []func()
)

func main() {
	link := routerLinkArg()
	if link != "" && forwardLink(link) {
		return
	}
	args := os.Args
	if link != "" {
		// A link launch comes from the browser, keep its text away from
		// Qt's own options (-platformpluginpath loads libraries).
		args = args[:1]
	}
	// Windows types AltGr as Ctrl+Alt, so its characters would go to the
	// terminal and the desktop as shortcuts; Qt can tell them apart. An
	// argument, Qt reads the C runtime's environment, which os.Setenv
	// doesn't change on Windows.
	if runtime.GOOS == "windows" && os.Getenv("QT_QPA_PLATFORM") == "" && !slices.Contains(args, "-platform") {
		args = append(slices.Clip(args), "-platform", "windows:altgr")
	}
	app := qt.NewQApplication(args)
	// macOS opens links in the running app with an event, not arguments.
	app.OnEvent(func(super func(*qt.QEvent) bool, e *qt.QEvent) bool {
		if e.Type() == qt.QEvent__FileOpen {
			if u := qt.UnsafeNewQFileOpenEvent(e.UnsafePointer()).Url(); u.Scheme() == "mcrouter" {
				handleRouterLink(string(u.ToEncoded()))
				return true
			}
		}
		return super(e)
	})
	qt.QGuiApplication_SetDesktopFileName(appID)
	qt.QGuiApplication_SetWindowIcon(appIcon())
	viper.SetConfigFile(config.DefaultConfigPath)
	loadPrefs(filepath.Join(filepath.Dir(config.DefaultConfigPath), "mcc-gui.json"))
	applyTheme()

	meshcentral.TokenPrompt = promptToken
	meshcentral.SSOPrompt = promptSSO
	meshcentral.OnNodeEvent = onNodeEvent
	meshcentral.OnConnectionLost = func(err error) {
		mainthread.Start(func() {
			logf("Connection lost: %v", err)
			disconnect()
			showError(err)
		})
	}
	meshcentral.OnStatus = func(msg string) { logf("%s", msg) }
	meshcentral.OnControlState = func(up bool) {
		mainthread.Start(func() { controlState(up) })
	}

	win = qt.NewQMainWindow2()
	win.SetWindowTitle(appName)
	win.SetCentralWidget(buildUI())
	win.Resize(1100, 700)
	// Checks when a day has passed since the last, the app may run for days.
	checkUpdates(false)
	updateTimer := qt.NewQTimer2(win.QObject)
	updateTimer.OnTimeout(func() { checkUpdates(false) })
	updateTimer.Start(int(time.Hour / time.Millisecond))
	win.OnCloseEvent(func(super func(*qt.QCloseEvent), e *qt.QCloseEvent) {
		if n := unsavedEditors(); n > 0 {
			b := qt.NewQMessageBox6(qt.QMessageBox__Question, "Unsaved changes",
				fmt.Sprintf("%d open files have unsaved changes. Quit and lose them?", n),
				qt.QMessageBox__Discard|qt.QMessageBox__Cancel, win.QWidget)
			if b.Exec() != int(qt.QMessageBox__Discard) {
				e.Ignore()
				return
			}
		}
		closeEditors()
		if connected {
			disconnect()
		}
		super(e)
	})
	win.OnShowEvent(func(super func(*qt.QShowEvent), e *qt.QShowEvent) {
		super(e)
		if treeDirty {
			rebuildTree()
		}
		refreshRows()
	})
	watchPalette(win)

	// Active-connection counts change without any UI event.
	timer := qt.NewQTimer2(win.QObject)
	timer.OnTimeout(refreshRows)
	timer.Start(1000)

	win.Show()
	listenLinks()
	whenUnlocked(func() {
		link = cmp.Or(lockedLink, link)
		lockedLink = ""
		if _, err := os.Stat(config.DefaultConfigPath); errors.Is(err, os.ErrNotExist) {
			if link == "" { // the link offers its own profile
				showProfileDialog(true, nil)
			}
		} else if err := config.LoadConfig(); err != nil {
			showError(fmt.Errorf("unable to read %s: %w", config.DefaultConfigPath, err))
		} else {
			if benchShells < 0 { // its password isn't for the keyring
				if err := config.MigratePasswords(); err != nil {
					logf("Unable to move the config file's passwords to the keyring: %v", err)
				}
			}
			refreshProfiles()
			benchStart()
			if link == "" { // a link logs in its own profile
				connectAtStart()
			}
		}
		if link != "" {
			handleRouterLink(link)
		}
	}, qt.QCoreApplication_Quit)
	qt.QApplication_Exec()
}

// connectAtStart logs in to the profile the app opened on, the last one
// connected, when Settings says to. Its routes from the last session open
// again with it.
func connectAtStart() {
	if pref("connectOnStart") != "" && profileSel.CurrentText() != "" {
		startRetry.until = time.Now().Add(startRetryFor)
		connect(insecureChk.IsChecked())
	}
}

// Opened at login, the app can start before the network is up: connecting at
// start retries while the server can't be reached, until Connect, another
// profile or startRetryFor ends it.
var (
	startRetryFor   = 2 * time.Minute
	startRetryEvery = 5 * time.Second
	startRetry      struct {
		until time.Time // zero when not retrying
		timer *time.Timer
	}
)

func stopStartRetry() {
	startRetry.until = time.Time{}
	if startRetry.timer != nil {
		startRetry.timer.Stop()
		startRetry.timer = nil
	}
}

// retryStart schedules another connect to name if err says the server
// couldn't be reached and the retry time isn't up.
func retryStart(name string, insecure bool, err error) bool {
	var opErr *net.OpError
	if startRetry.until.IsZero() || time.Now().After(startRetry.until) ||
		!errors.As(err, &opErr) || opErr.Op != "dial" { // DNS lookup, refused, unreachable, timeout
		stopStartRetry()
		return false
	}
	statusLabel.SetText("Waiting for the network to connect to " + name + "...")
	startRetry.timer = time.AfterFunc(startRetryEvery, func() {
		mainthread.Start(func() {
			if !startRetry.until.IsZero() && !connected && profileSel.CurrentText() == name {
				connect(insecure)
			}
		})
	})
	return true
}

// watchPalette tints the icons again when w's palette changes: a theme
// picked, a profile with another one, or the system's scheme switching.
func watchPalette(w *qt.QMainWindow) {
	w.OnChangeEvent(func(super func(*qt.QEvent), e *qt.QEvent) {
		super(e)
		if e.Type() == qt.QEvent__PaletteChange {
			resetIcons()
			highlightOK = nil
			for _, set := range iconSetters {
				set()
			}
			rebuildRoutes()
			rebuildRecent()
			applyBranding()
		}
	})
}

// themed runs set now and again after a palette change, for icons of
// widgets that live as long as the window.
func themed(set func()) {
	set()
	iconSetters = append(iconSetters, set)
}

func iconButton(text, iconName, tip string) *qt.QPushButton {
	b := qt.NewQPushButton3(text)
	themed(func() { b.SetIcon(icon(iconName)) })
	if tip != "" {
		b.SetToolTip(tip)
	}
	return b
}

func hbox(margins bool, ws ...*qt.QWidget) *qt.QHBoxLayout {
	l := qt.NewQHBoxLayout2()
	if !margins {
		l.SetContentsMargins(0, 0, 0, 0)
	}
	for _, w := range ws {
		l.AddWidget(w)
	}
	return l
}

// buildUI creates the widgets into the package state, split from main so
// tests can build it without a window.
func buildUI() *qt.QWidget {
	iconSetters = nil
	clear(treeItems)
	treeOrder = nil
	clear(treeChildren)
	treeDirty = false
	clear(collapsed)
	routeRows, recentRows, shells, filesTabs, desktopTabs, detailsTabs, settingsTab = nil, nil, nil, nil, nil, nil, nil
	quick = nil
	root := qt.NewQWidget2()

	statusLabel = newElidedLabel("Disconnected")
	statusLabel.SetAlignment(qt.AlignRight | qt.AlignVCenter)
	profileSel = qt.NewQComboBox2()
	profileSel.SetSizeAdjustPolicy(qt.QComboBox__AdjustToContents)
	profileSel.SetMinimumContentsLength(12)
	profileSel.OnCurrentIndexChanged(func(int) { applyProfilePrefs() })
	insecureChk = qt.NewQCheckBox3("Skip TLS verify")
	connectBtn = qt.NewQPushButton3("Connect")
	connectBtn.SetDefault(true)
	themed(func() { connectBtn.SetIcon(icon("right-to-bracket")) })
	connectBtn.OnClicked(func() {
		stopStartRetry()
		connect(insecureChk.IsChecked())
	})
	disconnectBtn = iconButton("", "right-from-bracket", "Disconnect")
	disconnectBtn.SetFlat(true)
	disconnectBtn.OnClicked(disconnect)
	addProfileBtn := iconButton("", "plus", "Add profile")
	addProfileBtn.OnClicked(func() {
		whenUnlocked(func() { showProfileDialog(false, nil) }, nil)
	})
	editProfileBtn := iconButton("", "pen-to-square", "Edit profile")
	editProfileBtn.OnClicked(func() {
		whenUnlocked(func() {
			p, ok := config.GetProfile(profileSel.CurrentText())
			if errors.Is(p.SecretsErr, config.ErrLockMissing) {
				offerForget(p.SecretsErr)
			} else if p.SecretsErr != nil && !errors.Is(p.SecretsErr, config.ErrDamaged) {
				showError(p.SecretsErr) // saving would drop what couldn't be read
			} else if ok {
				showProfileDialog(false, &p)
			}
		}, nil)
	})
	rmProfileBtn := iconButton("", "trash-can", "Remove profile")
	rmProfileBtn.OnClicked(func() {
		name := profileSel.CurrentText()
		if name == "" || connected {
			return
		}
		confirm("Remove profile", "Remove profile "+name+" and its stored password?", func() {
			if err := config.RemoveProfile(name); err != nil {
				showError(err)
			}
			removeProfilePrefs(name)
			refreshProfiles()
		})
	})
	profileBar = qt.NewQWidget2()
	profileBar.SetLayout(hbox(false, qt.NewQLabel3("Profile").QWidget, profileSel.QWidget, addProfileBtn.QWidget,
		editProfileBtn.QWidget, rmProfileBtn.QWidget, insecureChk.QWidget).QLayout)
	settingsBtn := iconButton("", "gear", "Settings")
	settingsBtn.SetFlat(true)
	settingsBtn.OnClicked(openSettings)
	updateBtn = iconButton("", "download", "Open the new release's page to download it")
	updateBtn.SetFlat(true)
	updateBtn.SetVisible(false)
	updateBtn.OnClicked(openLatestRelease)
	aboutBtn := iconButton("", "circle-info", "About")
	aboutBtn.SetFlat(true)
	aboutBtn.OnClicked(showAbout)
	topBrand = newBrandSpot(26, 160)
	topBrand.w.SetContentsMargins(0, 0, 6, 0)
	deviceBar = qt.NewQToolBar3()
	top := hbox(false, topBrand.w, profileBar, connectBtn.QWidget)
	// The status takes the room only while there are no device actions.
	top.AddWidget2(deviceBar.QWidget, 1000)
	top.AddWidget2(statusLabel.QWidget, 1)
	top.AddWidget(disconnectBtn.QWidget)
	logBtn = iconButton("", "rectangle-list", "Show the log (Ctrl+Shift+L)")
	logBtn.SetFlat(true)
	logBtn.SetCheckable(true)
	top.AddWidget(updateBtn.QWidget)
	top.AddWidget(logBtn.QWidget)
	top.AddWidget(settingsBtn.QWidget)
	top.AddWidget(aboutBtn.QWidget)

	searchEntry = qt.NewQLineEdit2()
	searchEntry.SetPlaceholderText("Search, or filter: u:alice and !g:lab")
	searchEntry.SetClearButtonEnabled(true)
	searchEntry.SetToolTip("Ctrl+K searches the devices and their actions from anywhere")
	passPaletteKey(searchEntry)
	searchAction := searchEntry.AddAction2(icon("magnifying-glass"), qt.QLineEdit__LeadingPosition)
	searchAction.SetToolTip("Search filters")
	themed(func() { searchAction.SetIcon(icon("magnifying-glass")) })
	searchAction.OnTriggered(showSearchFilters)
	// Typing opens the groups with a match. Only then, so a group collapsed
	// during a search stays collapsed through updates.
	searchEntry.OnTextChanged(func(q string) {
		if q == "" {
			applyFilter()
			return
		}
		filterDevices()
		clear(collapsed)
		rebuildTree()
	})
	offlineChk = qt.NewQCheckBox3("Show offline")
	offlineChk.SetChecked(pref("showOffline") != "")
	offlineChk.OnToggled(func(on bool) {
		setPref("showOffline", map[bool]string{true: "1"}[on])
		applyFilter()
	})
	foldBtn = qt.NewQPushButton2()
	foldBtn.SetFlat(true)
	foldBtn.OnClicked(func() { expandGroups(allFolded()) })
	themed(updateFold)
	reloadBtn = iconButton("", "rotate", "Reload the device list")
	reloadBtn.SetFlat(true)
	reloadBtn.OnClicked(refreshDevices)
	addAgentBtn = iconButton("", "plus", "Add a device: get its mesh agent or install command")
	addAgentBtn.SetFlat(true)
	addAgentBtn.OnClicked(func() { showAddAgent(selectedGroupID()) })
	addAgentBtn.SetAccessibleName("Add device")
	foot := hbox(false, offlineChk.QWidget)
	foot.AddStretch()
	foot.AddWidget(addAgentBtn.QWidget)
	foot.AddWidget(foldBtn.QWidget)
	foot.AddWidget(reloadBtn.QWidget)
	listFoot = qt.NewQWidget2()
	listFoot.SetLayout(foot.QLayout)
	listFoot.SetMinimumWidth(1) // "Add device" gives way, fitListFoot
	listFoot.OnResizeEvent(func(super func(*qt.QResizeEvent), e *qt.QResizeEvent) {
		super(e)
		fitListFoot()
	})
	buildTree()

	// The selected device's actions, named while the window is wide enough.
	// What doesn't fit moves to the ⋮ menu, with what is never on the bar.
	deviceBar.SetSizePolicy2(qt.QSizePolicy__Ignored, qt.QSizePolicy__Preferred)
	deviceBar.SetMinimumWidth(48)
	deviceBar.SetMovable(false)
	deviceBar.SetFloatable(false)
	size := deviceBar.Style().PixelMetric(qt.QStyle__PM_ButtonIconSize, nil, nil)
	deviceBar.SetIconSize(qt.NewQSize2(size, size))
	barActs = map[string]*qt.QAction{}
	action := func(key, text, iconName, tip string, f func()) *qt.QAction {
		a := deviceBar.AddActionWithText(text)
		themed(func() { a.SetIcon(icon(iconName)) })
		a.SetToolTip(tip)
		a.OnTriggered(f)
		if key != "" {
			barActs[key] = a
		}
		return a
	}
	popupFor := func(m *qt.QMenu, a *qt.QAction) { popupBelow(m, deviceBar.WidgetForAction(a)) }
	withDevice := func(f func(meshcentral.Device)) func() {
		return func() {
			if d, ok := selectedDevice(); ok {
				f(d)
			}
		}
	}
	var shellAct, consentAct *qt.QAction
	shellAct = action("shell", "Shell", "terminal", "Open a shell on the device", withDevice(func(d meshcentral.Device) {
		if menu := shellMenu(d); menu != nil {
			popupFor(menu, shellAct)
		} else {
			openShell(d, 1, consent{})
		}
	}))
	deskAct := action("desktop", "Desktop", "display", "Show and control the device's screen", withDevice(func(d meshcentral.Device) { openDesktop(d, consent{}) }))
	filesAct := action("files", "Files", "folder", "Browse, transfer and edit the device's files", withDevice(func(d meshcentral.Device) { openFilesTab(d, consent{}) }))
	consentAct = action("consent", "User consent", "user-check", "Open the desktop, a shell or files asking the device's user first, or with a privacy bar on its screen", withDevice(func(d meshcentral.Device) {
		if !noAgent(d) {
			popupFor(consentMenu(d, nil), consentAct)
		}
	}))
	capActs = []capAct{
		{shellAct, meshcentral.CapTerminal, 0, shellAct.ToolTip()},
		{deskAct, meshcentral.CapDesktop, 0, deskAct.ToolTip()},
		{filesAct, meshcentral.CapFiles, 0, filesAct.ToolTip()},
		{consentAct, 0, meshcentral.FeatConsent, consentAct.ToolTip()},
	}
	action("details", "Details", "circle-info", "Show the device's details: system, hardware and network", withDevice(openDetails))
	runAct := action("run", "Run command", "play", "Run a command on the device", showRunCommand)
	routeAct := action("route", "Add route", "network-wired", "Forward a local port to the device", showAddRoute)
	capActs = append(capActs, capAct{runAct, 0, meshcentral.FeatRun, runAct.ToolTip()},
		capAct{routeAct, 0, meshcentral.FeatRoute, routeAct.ToolTip()})
	var moreAct *qt.QAction
	moreAct = action("", "More", "ellipsis-vertical", "More actions for the device", func() {
		if m := moreMenu(); m != nil {
			popupFor(m, moreAct)
		}
	})
	// Names go beside the icons from the left as far as they fit, then the
	// actions themselves leave from the right, ⋮ stays.
	fitting := false
	deviceBar.OnResizeEvent(func(super func(*qt.QResizeEvent), e *qt.QResizeEvent) {
		super(e)
		if fitting {
			return
		}
		fitting = true
		acts := deviceBar.Actions()
		acts = acts[:len(acts)-1] // ⋮
		var btns []*qt.QToolButton
		for _, a := range acts {
			a.SetVisible(true)
			b := qt.UnsafeNewQToolButton(deviceBar.WidgetForAction(a).UnsafePointer())
			b.SetToolButtonStyle(qt.ToolButtonTextBesideIcon)
			btns = append(btns, b)
		}
		fits := func() bool { return deviceBar.SizeHint().Width() <= e.Size().Width() }
		for i := len(btns) - 1; i >= 0 && !fits(); i-- {
			btns[i].SetToolButtonStyle(qt.ToolButtonIconOnly)
		}
		for i := len(acts) - 1; i >= 0 && !fits(); i-- {
			acts[i].SetVisible(false)
		}
		fitting = false
	})

	left := qt.NewQWidget2()
	devicePane = left
	ll := qt.NewQVBoxLayout(left)
	ll.SetContentsMargins(0, 0, 0, 0)
	ll.AddWidget(searchEntry.QWidget)
	ll.AddWidget2(deviceTree.QWidget, 1)
	ll.AddWidget(listFoot)

	// The Routes tab, a column of route rows.
	routeHint = qt.NewQLabel3("No routes. Select a device and add one.")
	routeHint.SetForegroundRole(qt.QPalette__PlaceholderText)
	routeHint.SetAlignment(qt.AlignCenter)
	routePane := qt.NewQWidget2()
	routeBox = qt.NewQVBoxLayout(routePane)
	routeBox.AddWidget(routeHint.QWidget)
	routeBox.AddStretch()
	scroll := qt.NewQScrollArea2()
	scroll.SetWidgetResizable(true)
	scroll.SetWidget(routePane)
	scroll.SetFrameShape(qt.QFrame__NoFrame)
	routesTab = scroll.QWidget

	// The Recent tab, the same kind of rows.
	recentHint = qt.NewQLabel2()
	recentHint.SetForegroundRole(qt.QPalette__PlaceholderText)
	recentHint.SetAlignment(qt.AlignCenter)
	recentHint.SetWordWrap(true)
	recentPane := qt.NewQWidget2()
	recentBox = qt.NewQVBoxLayout(recentPane)
	startBrand = newBrandSpot(64, 320)
	own, _, _ := image.Decode(bytes.NewReader(appIconPNG))
	startBrand.set(own, true, appName)
	startBrand.w.SetContentsMargins(0, 24, 0, 12)
	recentBox.AddWidget3(startBrand.w, 0, qt.AlignHCenter)
	recentBox.AddWidget(recentHint.QWidget)
	recentBox.AddStretch()
	recentScroll := qt.NewQScrollArea2()
	recentScroll.SetWidgetResizable(true)
	recentScroll.SetWidget(recentPane)
	recentScroll.SetFrameShape(qt.QFrame__NoFrame)

	tabs = qt.NewQTabWidget2()
	tabs.OnCurrentChanged(func(int) {
		if fullscreenDesktop != nil && desktopAt(tabs.CurrentIndex()) != fullscreenDesktop {
			fullscreenDesktop.fullBtn.SetChecked(false)
		}
		for _, dt := range desktopTabs {
			if !dt.detached {
				dt.cancelClipboard()
			}
		}
	})
	tabs.SetTabsClosable(true)
	tabs.SetUsesScrollButtons(true)
	tabs.SetElideMode(qt.ElideRight)
	// Tabs reorder by dragging, so they're always found by their widget,
	// never by a fixed index.
	tabs.SetMovable(true)
	tabs.AddTab2(recentScroll.QWidget, icon("clock-rotate-left"), "Recent")
	tabs.AddTab2(scroll.QWidget, icon("network-wired"), "Routes")
	themed(func() {
		tabs.SetTabIcon(tabs.IndexOf(recentScroll.QWidget), icon("clock-rotate-left"))
		tabs.SetTabIcon(tabs.IndexOf(routesTab), icon("network-wired"))
		for _, st := range shells {
			tabs.SetTabIcon(tabs.IndexOf(st.t.w), icon("terminal"))
		}
		for _, ft := range filesTabs {
			tabs.SetTabIcon(tabs.IndexOf(ft.w), icon("folder"))
			ft.retheme()
		}
		for _, dt := range desktopTabs {
			if dt.detached {
				dt.w.SetWindowIcon(icon("display"))
			} else {
				tabs.SetTabIcon(tabs.IndexOf(dt.w), icon("display"))
			}
			dt.retheme()
		}
		for _, dv := range detailsTabs {
			tabs.SetTabIcon(tabs.IndexOf(dv.w), icon("circle-info"))
			dv.retheme()
		}
		if settingsTab != nil {
			tabs.SetTabIcon(tabs.IndexOf(settingsTab.w), icon("gear"))
			settingsTab.retheme()
		}
	})
	for i := range 2 {
		tabs.TabBar().SetTabButton(i, qt.QTabBar__RightSide, nil)
		tabs.TabBar().SetTabButton(i, qt.QTabBar__LeftSide, nil)
	}
	tabs.OnTabCloseRequested(func(i int) {
		if st := shellAt(i); st != nil {
			closeShell(st)
		} else if ft := filesAt(i); ft != nil {
			ft.requestClose()
		} else if dt := desktopAt(i); dt != nil {
			dt.close()
		} else if dv := detailsAt(i); dv != nil {
			dv.close()
		} else if sp := settingsAt(i); sp != nil {
			sp.close()
		}
	})

	logView = qt.NewQPlainTextEdit2()
	logView.SetReadOnly(true)
	logView.SetUndoRedoEnabled(false)
	logView.SetMaximumBlockCount(logMax)
	logView.SetLineWrapMode(qt.QPlainTextEdit__NoWrap)
	logView.SetFont(qt.QFontDatabase_SystemFont(qt.QFontDatabase__FixedFont))
	for _, l := range logLines {
		logView.AppendPlainText(l)
	}

	hsplit := qt.NewQSplitter3(qt.Horizontal)
	hsplit.AddWidget(left)
	hsplit.AddWidget(tabs.QWidget)
	hsplit.SetStretchFactor(1, 1)
	hsplit.SetSizes([]int{450, 650})
	hsplit.SetCollapsible(1, false)
	hsplit.SetHandleWidth(8)
	listSplit, listHidden, listWidth = hsplit, false, 450

	// The device list folds away for room, with the arrow on its border, by
	// dragging that to the edge or with Ctrl+Shift+B. Not in a desktop's
	// fullscreen, which puts it back as it was.
	listGrip = qt.NewQToolButton2()
	listGrip.SetFixedSize2(hsplit.HandleWidth(), 56)
	listGrip.SetFocusPolicy(qt.NoFocus)
	arrow := qt.NewQCursor2(qt.ArrowCursor) // the handle's is for dragging
	listGrip.SetCursor(arrow)
	arrow.Delete()
	// Drawn here, styles shrink an icon to the button's width.
	listGrip.OnPaintEvent(func(func(*qt.QPaintEvent), *qt.QPaintEvent) {
		p := qt.NewQPainter2(listGrip.QPaintDevice)
		defer p.Delete()
		pal, bg, name := listGrip.Palette(), qt.QPalette__Window, "angle-left"
		if listGrip.UnderMouse() {
			bg = qt.QPalette__Mid
		}
		if listHidden {
			name = "angle-right"
		}
		const size = 16
		p.FillRect6(listGrip.Rect(), pal.ColorWithCr(bg))
		p.DrawPixmap11((listGrip.Width()-size)/2, (listGrip.Height()-size)/2, size, size, tintedPixmap(name, size, pal.ColorWithCr(qt.QPalette__WindowText)))
	})
	hl := qt.NewQVBoxLayout(hsplit.Handle(1).QWidget)
	hl.SetContentsMargins(0, 0, 0, 0)
	hl.AddWidget3(listGrip.QWidget, 0, qt.AlignCenter)
	listGrip.OnClicked(func() { showDevices(listHidden) })
	hsplit.OnSplitterMoved(func(int, int) {
		w := hsplit.Sizes()[0]
		if w > 0 {
			listWidth = w
		}
		if listHidden != (w == 0) {
			listState(w > 0)
		}
	})
	qt.NewQShortcut2(qt.NewQKeySequence2("Ctrl+Shift+B"), root.QObject).OnActivated(func() {
		if fullscreenDesktop == nil {
			showDevices(listHidden)
		}
	})
	vsplit := qt.NewQSplitter3(qt.Vertical)
	vsplit.AddWidget(hsplit.QWidget)
	vsplit.AddWidget(logView.QWidget)
	vsplit.SetStretchFactor(0, 1)
	vsplit.SetSizes([]int{540, 140})
	vsplit.SetChildrenCollapsible(false)
	// The log hides for room the same way, from the top bar or Ctrl+Shift+L.
	logBtn.OnToggled(showLog)
	qt.NewQShortcut2(qt.NewQKeySequence2("Ctrl+Shift+L"), root.QObject).OnActivated(func() {
		if fullscreenDesktop == nil {
			showLog(logView.IsHidden())
		}
	})
	showDevices(pref("hideDevices") == "")
	showLog(pref("showLog") != "")
	paletteShortcuts(root)

	rl := qt.NewQVBoxLayout(root)
	topPane := qt.NewQWidget2()
	topPane.SetLayout(top.QLayout)
	rl.AddWidget(topPane)
	rl.AddWidget2(vsplit.QWidget, 1)
	desktopChrome = []*qt.QWidget{topPane, left, logView.QWidget, tabs.TabBar().QWidget}
	desktopMargins = rl.QLayout
	fullscreenDesktop = nil
	setConnected(false)
	recent = nil
	rebuildRecent()
	return root
}

// buildTree creates the device tree. Rows only carry their device or group
// ID, the delegate draws them from the device list, so updates that keep the
// tree's shape only repaint it.
func buildTree() {
	deviceTree = qt.NewQTreeWidget2()
	deviceTree.SetHeaderHidden(true)
	deviceTree.SetExpandsOnDoubleClick(false)
	deviceTree.SetAnimated(false)
	deviceTree.SetSelectionMode(qt.QAbstractItemView__SingleSelection)
	deviceTree.SetContextMenuPolicy(qt.CustomContextMenu)
	// The stock paint draws the background and selection, rows have no text
	// of their own.
	delegate := selectionDelegate(deviceTree.QAbstractItemView, func(p *qt.QPainter, opt *qt.QStyleOptionViewItem, idx *qt.QModelIndex, selected bool) {
		rd := treeRowData(itemID(idx))
		rd.selected = opt.State()&qt.QStyle__State_Selected != 0
		paintRow(p, opt.Rect(), opt.Palette(), selected, rd)
	})
	// Hovering a device shows what its row cuts off, and lists its sessions.
	delegate.OnHelpEvent(func(super func(*qt.QHelpEvent, *qt.QAbstractItemView, *qt.QStyleOptionViewItem, *qt.QModelIndex) bool, e *qt.QHelpEvent, view *qt.QAbstractItemView, opt *qt.QStyleOptionViewItem, idx *qt.QModelIndex) bool {
		if tip := deviceTip(itemID(idx), opt.Rect().Width()); tip != "" && e.Type() == qt.QEvent__ToolTip {
			qt.QToolTip_ShowText(e.GlobalPos(), tip)
			return true
		}
		return super(e, view, opt, idx)
	})
	deviceSize, groupSize := qt.NewQSize2(0, rowHeight(false)), qt.NewQSize2(0, rowHeight(true))
	delegate.OnSizeHint(func(_ func(*qt.QStyleOptionViewItem, *qt.QModelIndex) *qt.QSize, _ *qt.QStyleOptionViewItem, idx *qt.QModelIndex) *qt.QSize {
		if _, ok := groupChildren[itemID(idx)]; ok {
			return groupSize
		}
		return deviceSize
	})

	deviceTree.OnItemSelectionChanged(func() {
		if treeBuilding {
			return
		}
		selectedID = ""
		if sel := deviceTree.SelectedItems(); len(sel) > 0 {
			selectedID = sel[0].Data(0, int(qt.UserRole)).ToString()
		}
		updateDeviceBar()
	})
	// A group row isn't a device, clicking it folds the group instead.
	deviceTree.OnItemClicked(func(item *qt.QTreeWidgetItem, _ int) {
		if _, ok := groupChildren[item.Data(0, int(qt.UserRole)).ToString()]; ok {
			item.SetExpanded(!item.IsExpanded())
		}
	})
	deviceTree.OnItemDoubleClicked(func(item *qt.QTreeWidgetItem, _ int) {
		if d, ok := shownDevice(item.Data(0, int(qt.UserRole)).ToString()); ok {
			openDefault(d)
		}
	})
	deviceTree.OnItemExpanded(func(item *qt.QTreeWidgetItem) {
		if !treeBuilding {
			delete(collapsed, item.Data(0, int(qt.UserRole)).ToString())
			updateFold()
		}
	})
	deviceTree.OnItemCollapsed(func(item *qt.QTreeWidgetItem) {
		if !treeBuilding {
			collapsed[item.Data(0, int(qt.UserRole)).ToString()] = true
			updateFold()
		}
	})
	deviceTree.OnKeyPressEvent(func(super func(*qt.QKeyEvent), e *qt.QKeyEvent) {
		if k := e.Key(); (k == int(qt.Key_Return) || k == int(qt.Key_Enter)) && connected {
			if d, ok := shownDevice(selectedID); ok {
				openDefault(d)
				return
			}
		} else if k == int(qt.Key_F2) && connected {
			if d, ok := shownDevice(selectedID); ok {
				showRename(d)
				return
			}
		}
		super(e)
	})
	deviceTree.OnCustomContextMenuRequested(func(pos *qt.QPoint) {
		item := deviceTree.ItemAt(pos)
		if item == nil || !connected {
			return
		}
		id := item.Data(0, int(qt.UserRole)).ToString()
		l, group := groupLabels[id]
		d, device := shownDevice(id)
		if !group && !device {
			return
		}
		m := qt.NewQMenu(deviceTree.QWidget)
		m.SetAttribute(qt.WA_DeleteOnClose)
		gp := deviceTree.Viewport().MapToGlobalWithQPoint(pos)
		if group {
			if slices.ContainsFunc(meshcentral.KnownGroups(), func(g meshcentral.Group) bool { return g.ID == id && g.Type == meshcentral.GroupAgent }) {
				m.AddAction2(icon("plus"), "Add agent…").OnTriggered(func() { showAddAgent(id) })
			}
			m.AddAction2(icon("note-sticky"), "Notes…").OnTriggered(func() { showNotes(id, l[0], true) })
			m.Popup(gp)
			return
		}
		deviceTree.SetCurrentItem(item)
		deviceMenu(m, d, nil)
		m.Popup(gp)
	})
}

// deviceMenu fills m with what can be done to d, leaving out the device
// bar's actions onBar says are showing: shell, desktop, files, consent,
// details, run and route. nil leaves out none.
func deviceMenu(m *qt.QMenu, d meshcentral.Device, onBar func(key string) bool) {
	off := func(key string) bool { return key != "" && onBar != nil && onBar(key) }
	add := func(key, ic, text string, ok bool, f func()) {
		if !off(key) {
			a := m.AddAction2(icon(ic), text)
			a.SetEnabled(ok)
			a.OnTriggered(f)
		}
	}
	notes := func() { showNotes(d.Id, deviceName(d), false) }
	if d.Local { // no agent: SSH, routes, details, name and notes
		add("shell", "terminal", "SSH", true, func() { openWebSSH(d, false) })
		if d.SSHSaved {
			add("", "terminal", "SSH with another login…", true, func() { openWebSSH(d, true) })
			add("", "trash-can", "Forget SSH login…", true, func() { forgetSSHLogin(d) })
		}
		openMenu(m, d)
		add("details", "circle-info", "Details", true, func() { openDetails(d) })
		add("route", "network-wired", "Add route…", true, showAddRoute)
		add("", "pen", "Rename…", true, func() { showRename(d) })
		add("", "note-sticky", "Notes…", true, notes)
		m.AddSeparator()
		add("", "copy", "Copy node ID", true, copyNodeID)
		return
	}
	can := d.Can
	if strings.Contains(strings.ToLower(d.OS), "windows") {
		add("shell", "terminal", "Command prompt", can(meshcentral.CapTerminal), func() { openShell(d, 1, consent{}) })
		add("shell", "terminal", "PowerShell", can(meshcentral.CapTerminal), func() { openShell(d, 6, consent{}) })
	} else {
		add("shell", "terminal", "Shell", can(meshcentral.CapTerminal), func() { openShell(d, 1, consent{}) })
	}
	add("files", "folder", "Files", can(meshcentral.CapFiles), func() { openFilesTab(d, consent{}) })
	add("desktop", "display", "Desktop", can(meshcentral.CapDesktop), func() { openDesktop(d, consent{}) })
	if !off("consent") {
		consentMenu(d, m)
	}
	openMenu(m, d)
	add("details", "circle-info", "Details", true, func() { openDetails(d) })
	routes := d.Lacks(meshcentral.FeatRoute) == ""
	add("route", "network-wired", "Add route…", routes, showAddRoute)
	add("run", "play", "Run command…", d.Lacks(meshcentral.FeatRun) == "", showRunCommand)
	add("", "pen", "Rename…", true, func() { showRename(d) })
	add("", "note-sticky", "Notes…", true, notes)
	addPowerMenu(m, d)
	m.AddSeparator()
	add("", "copy", "Copy node ID", true, copyNodeID)
	add("", "file-code", "Copy SSH config…", routes, showSSHConfig)
	add("", "trash-can", "Forget SSH host key…", routes, func() {
		var aliases []string
		for _, port := range []int{0, 22, d.Ports.SSH} {
			aliases = append(aliases, meshcentral.HostKeyAlias(d.Id, "", port))
		}
		forgetHostKey(deviceName(d), aliases...)
	})
}

// moreMenu is the device bar's ⋮ menu: the selected device's right-click
// menu without what shows on the bar, deleted once closed. nil with no
// device selected.
func moreMenu() *qt.QMenu {
	d, ok := selectedDevice()
	if !ok {
		return nil
	}
	m := qt.NewQMenu(deviceBar.QWidget)
	m.SetAttribute(qt.WA_DeleteOnClose)
	deviceMenu(m, d, func(key string) bool { return barActs[key].IsVisible() })
	return m
}

// barActs are the device bar's actions by deviceMenu's keys.
var barActs map[string]*qt.QAction

// capAct is a device bar action the selected device's agent may not offer:
// what it opens, a meshcentral.Cap*, or 0 for any with an agent, and the
// feature it needs, 0 for none.
type capAct struct {
	a    *qt.QAction
	cap  int
	feat meshcentral.Feature
	tip  string
}

var capActs []capAct

// updateDeviceBar disables what the selected device's agent doesn't offer,
// its tooltip says why. With no device selected they stay on, to say so.
func updateDeviceBar() {
	d, ok := shownDevice(selectedID)
	for _, ca := range capActs {
		on, tip := true, ca.tip
		switch {
		case !ok:
		case d.Local:
			on = ca.cap == meshcentral.CapTerminal || ca.feat == meshcentral.FeatRoute // SSH and routes
			if !on {
				tip = "Not available: the device has no agent"
			}
		case ca.cap != 0 && !d.Can(ca.cap):
			on, tip = false, notAvailable(capNote(ca.cap))
		case d.Lacks(ca.feat) != "":
			on, tip = false, notAvailable(d.Lacks(ca.feat))
		}
		ca.a.SetEnabled(on)
		ca.a.SetToolTip(tip)
	}
}

func itemID(idx *qt.QModelIndex) string { return idx.DataWithRole(int(qt.UserRole)).ToString() }

// shellMenu offers the shells of a Windows device, nil for others, which
// have one, as do those without an agent (SSH).
func shellMenu(d meshcentral.Device) *qt.QMenu {
	if d.Local || !strings.Contains(strings.ToLower(d.OS), "windows") {
		return nil
	}
	m := qt.NewQMenu2()
	m.SetAttribute(qt.WA_DeleteOnClose)
	m.AddAction2(icon("terminal"), "Command prompt").OnTriggered(func() { openShell(d, 1, consent{}) })
	m.AddAction2(icon("terminal"), "PowerShell").OnTriggered(func() { openShell(d, 6, consent{}) })
	return m
}

func popupBelow(m *qt.QMenu, w *qt.QWidget) {
	p := qt.NewQPoint2(0, w.Height())
	defer p.Delete()
	m.Popup(w.MapToGlobalWithQPoint(p))
}

func copyNodeID() {
	if d, ok := selectedDevice(); ok {
		qt.QGuiApplication_Clipboard().SetText(d.Id)
		logf("Copied node ID of %s", deviceName(d))
	}
}

func connect(insecure bool) {
	if config.Locked() { // the CLI set an app password since the start
		whenUnlocked(func() { connect(insecure) }, func() {
			stopStartRetry()
			pendingLink, pendingDevice = "", ""
		})
		return
	}
	name := profileSel.CurrentText()
	if name == "" {
		showInfo("No profile", "Add a profile first.")
		return
	}
	connectBtn.SetEnabled(false)
	profileSel.SetEnabled(false)
	statusLabel.SetText("Connecting to " + name + "...")
	go func() {
		// Not through the default profile, that's the CLI's and would be
		// saved with the next profile edit.
		p, _ := config.GetProfile(name)
		meshcentral.ApplySettings(insecure, false)
		meshcentral.ApplyAuth("", false, false)
		err := meshcentral.StartSocketAs(p)
		var id int
		mainthread.Wait(func() {
			pendingLink = "" // unused when the profile still had a login token
			// Disabled only while connecting, once connected the profile bar is hidden.
			connectBtn.SetEnabled(true)
			profileSel.SetEnabled(true)
			if err != nil {
				logf("Unable to connect with profile %s: %v", name, err)
				if !retryStart(name, insecure, err) {
					pendingDevice = ""
					statusLabel.SetText("Disconnected")
					if errors.Is(err, config.ErrLockMissing) {
						offerForget(err)
					} else {
						showError(err)
					}
				}
				return
			}
			stopStartRetry()
			setConnected(true)
			session.id++
			id = session.id
			session.profile, session.insecure, session.loading = name, insecure, true
			setPref("lastProfile", name)
			user := cmp.Or(meshcentral.SignedInUser(), p.Username)
			as := "as " + user
			connectedStatus = user + " @ " + p.Server
			if user == "" {
				as, connectedStatus = "with single sign-on", p.Server
			} else if p.SSO {
				as += " with single sign-on"
			}
			showStatus(connectedStatus)
			setPlainToolTip(statusLabel.QWidget, fmt.Sprintf("Connected to %s %s (profile %s)", p.Server, as, name))
			logf("Connected to %s %s (profile %s), loading devices", p.Server, as, name)
			restoreRoutes()
			loadRecent()
			updateBranding(p.Server, insecure)
		})
		if err != nil {
			return
		}

		// Large servers take a while to send the list, the session is already
		// up (and reported) meanwhile.
		devs, err := meshcentral.QueryDevices()
		mainthread.Start(func() {
			if id != session.id { // disconnected while loading
				return
			}
			session.loading = false
			link := pendingDevice
			pendingDevice = ""
			if err != nil {
				logf("Device list failed: %v", err)
				showError(err)
				return
			}
			clear(collapsed)
			setDevices(devs)
			logf("Loaded %d devices", len(devs))
			benchLoaded()
			rememberServer()
			if link != "" {
				handleRouterLink(link)
			}
		})
	}()
}

func disconnect() {
	session.id++
	session.loading = false
	pendingDevice = ""
	reloading, reloadAgain = false, false
	if reloadTimer != nil {
		reloadTimer.Stop()
		reloadTimer = nil
	}
	for _, ar := range routes {
		ar.route.Close()
	}
	for _, st := range slices.Clone(shells) {
		closeShell(st)
	}
	for _, ft := range slices.Clone(filesTabs) {
		ft.close()
	}
	for _, dt := range slices.Clone(desktopTabs) {
		dt.close()
	}
	for _, dv := range slices.Clone(detailsTabs) {
		dv.close()
	}
	routes = nil
	rebuildRoutes()
	meshcentral.StopSocket()
	pendingEvents.Lock()
	pendingEvents.events = nil
	pendingEvents.Unlock()
	setDevices(nil)
	setConnected(false)
	connectedStatus = ""
	recent = nil
	rebuildRecent()
	showStatus("Disconnected")
	statusLabel.SetToolTip("")
	logf("Disconnected")
}

// showStatus sets the top bar's status. While connected it's as wide as its
// text, up to a limit, the device's actions have the rest.
func showStatus(text string) {
	statusLabel.SetText(text)
	w := 0
	if connected {
		w = min(statusLabel.FontMetrics().HorizontalAdvance(text)+2, 260)
	}
	statusLabel.SetMinimumWidth(w)
}

func setConnected(c bool) {
	connected = c
	profileBar.SetVisible(!c)
	connectBtn.SetVisible(!c)
	disconnectBtn.SetVisible(c)
	deviceBar.SetVisible(c)
	startBrand.w.SetVisible(!c)
	if !c {
		branding = meshcentral.Branding{}
	}
	applyBranding()
	deviceBar.SetEnabled(c)
	reloadBtn.SetEnabled(c)
	addAgentBtn.SetEnabled(c)
}

// controlState shows the control connection dropping and coming back. The
// events sent in between are lost, so the list is reloaded.
func controlState(up bool) {
	if !connected {
		return // user already disconnected
	}
	if !up {
		showStatus("Connection lost, reconnecting...")
		return
	}
	showStatus(connectedStatus)
	scheduleReload()
}

// refreshDevices reloads the list in the background. One load runs at a
// time, a request made during one reloads again once it's done.
func refreshDevices() {
	if session.loading { // the first list is on its way
		return
	}
	if reloading {
		reloadAgain = true
		return
	}
	reloading = true
	id := session.id
	go func() {
		devs, err := meshcentral.QueryDevices()
		mainthread.Start(func() {
			if !connected || id != session.id {
				return
			}
			reloading = false
			if err != nil {
				logf("Device refresh failed: %v", err)
				showError(err)
			} else {
				setDevices(devs)
				syncDetails()
			}
			if reloadAgain {
				reloadAgain = false
				refreshDevices()
			}
		})
	}()
}

// scheduleReload reloads the list once a burst of changes has settled.
func scheduleReload() {
	if reloadTimer != nil {
		return
	}
	id := session.id
	reloadTimer = time.AfterFunc(2*time.Second, func() {
		mainthread.Start(func() {
			// Stop cannot retract a callback already queued on the UI thread.
			if id != session.id {
				return
			}
			reloadTimer = nil
			if connected {
				refreshDevices()
			}
		})
	})
}

func refreshProfiles() {
	var names []string
	profiles := config.ListProfiles()
	for _, p := range profiles {
		names = append(names, p.Name)
	}
	migrateLegacyPrefs(names)
	// Picked without a switch per step, then the profile's preferences apply once.
	profileSel.BlockSignals(true)
	defer func() {
		profileSel.BlockSignals(false)
		applyProfilePrefs()
	}()
	profileSel.Clear()
	profileSel.AddItems(names)
	for i, p := range profiles {
		if p.Description != "" {
			profileSel.SetItemData2(i, qt.NewQVariant11(p.Description), int(qt.ToolTipRole))
		}
	}
	// The last one connected to, then the CLI's default.
	for _, n := range []string{pref("lastProfile"), config.GetDefaultProfileName()} {
		if i := slices.Index(names, n); i >= 0 {
			profileSel.SetCurrentIndex(i)
			return
		}
	}
	if len(names) > 0 {
		profileSel.SetCurrentIndex(0)
	}
}

// applyProfilePrefs puts the current profile's preferences in place, after
// another one was picked: theme, layout, Show offline, release check and
// Settings. Not in a desktop's fullscreen, which puts the layout back as it
// was.
func applyProfilePrefs() {
	profileSel.SetToolTip(profileSel.CurrentDataWithRole(int(qt.ToolTipRole)).ToString())
	// Meant for one server, another's password would go out unverified.
	picked := profileSel.CurrentText()
	for _, p := range config.ListProfiles() {
		if p.Name == picked {
			picked += "\n" + p.Server
			break
		}
	}
	if picked != insecureFor {
		insecureChk.SetChecked(false)
		insecureFor = picked
	}
	applyTheme()
	offlineChk.SetChecked(pref("showOffline") != "")
	if fullscreenDesktop == nil {
		showDevices(pref("hideDevices") == "")
		showLog(pref("showLog") != "")
	}
	checkUpdates(false)
	if settingsTab != nil {
		settingsTab.sync()
	}
}

// showDevices shows the device list as wide as it was, or folds it away. Its
// border stays, with the arrow to bring it back.
func showDevices(show bool) {
	rest := 650 // in proportion, before the window has a size
	if listSplit.IsVisible() {
		if w := listSplit.Sizes()[0]; w > 0 {
			listWidth = w
		}
		rest = listSplit.Width() - listSplit.HandleWidth() - listWidth
	}
	if show {
		listSplit.SetSizes([]int{listWidth, max(rest, 1)})
	} else {
		listSplit.SetSizes([]int{0, 1})
	}
	listState(show)
}

// listState follows the device list being shown or folded away.
func listState(show bool) {
	listHidden = !show
	devicePane.SetEnabled(show) // folded away, Tab still reaches what's enabled
	listGrip.SetToolTip(map[bool]string{true: "Hide the device list (Ctrl+Shift+B)", false: "Show the device list (Ctrl+Shift+B)"}[show])
	listGrip.Update()
	setPref("hideDevices", map[bool]string{false: "1"}[show])
}

// fitListFoot names the Add device button while there's room.
func fitListFoot() {
	addAgentBtn.SetText("Add device")
	if listFoot.Layout().MinimumSize().Width() > listFoot.Width() {
		addAgentBtn.SetText("")
	}
}

// showLog shows or hides the log, its top bar button pressed while shown.
func showLog(show bool) {
	logView.SetVisible(show)
	logBtn.SetChecked(show)
	setPref("showLog", map[bool]string{true: "1"}[show])
}

// routeRow is a route in the Routes tab.
type routeRow struct {
	ar   *activeRoute
	w    *qt.QWidget
	text *rowText
	open *qt.QPushButton // hidden for a route that opens nothing
}

// rebuildRoutes recreates the route rows after routes changed.
func rebuildRoutes() {
	for _, rr := range routeRows {
		rr.w.Hide()
		rr.w.DeleteLater()
	}
	routeRows = nil
	for i, ar := range routes {
		rr := &routeRow{ar: ar, w: qt.NewQWidget2(), text: newRowText(false)}
		open := qt.NewQPushButton4(icon("arrow-up-right-from-square"), "Open")
		cp := qt.NewQPushButton4(icon("copy"), "Copy")
		stop := qt.NewQPushButton4(icon("circle-stop"), "Stop")
		row := hbox(false, rr.text.w, open.QWidget, cp.QWidget, stop.QWidget)
		row.SetStretch(0, 1)
		rr.w.SetLayout(row.QLayout)
		rr.open = open
		r := ar.route
		open.OnClicked(func() {
			if err := ar.open(); err != nil {
				showError(err)
			}
		})
		cp.OnClicked(func() {
			s := ar.copyText()
			qt.QGuiApplication_Clipboard().SetText(s)
			logf("Copied %q", s)
		})
		stop.OnClicked(func() {
			r.Close()
			routes = slices.DeleteFunc(routes, func(x *activeRoute) bool { return x == ar })
			rebuildRoutes()
			saveRoutes()
			logf("%s: stopped %s", ar.device, localAddr(r))
		})
		rr.w.SetContextMenuPolicy(qt.CustomContextMenu)
		rr.w.OnCustomContextMenuRequested(func(pos *qt.QPoint) {
			if !asksUser(ar.opener().Open) {
				return
			}
			m := qt.NewQMenu(rr.w)
			m.SetAttribute(qt.WA_DeleteOnClose)
			m.AddAction2(icon("trash-can"), "Forget SSH host key…").OnTriggered(func() {
				forgetHostKey(cmp.Or(r.Target, ar.device), routeKeyAlias(r))
			})
			m.Popup(rr.w.MapToGlobalWithQPoint(pos))
		})
		routeBox.InsertWidget(i, rr.w)
		routeRows = append(routeRows, rr)
		bindRouteRow(rr)
	}
	routeHint.SetVisible(len(routes) == 0)
}

// refreshRows redraws the routes and recent actions, for connection
// counts, device state and ages.
func refreshRows() {
	for _, rr := range routeRows {
		bindRouteRow(rr)
	}
	refreshRecentRows()
}

func bindRouteRow(rr *routeRow) {
	ar := rr.ar
	r := ar.route
	target := r.Target
	if target == "" {
		target = "device"
	}
	rr.open.SetVisible(ar.opens()) // a preset's Open with may have changed
	svc, ic := routeService(r.NodeID, r.Target, r.RemotePort, r.UDP, ar.app)
	d := rowData{
		title: ar.device + " · " + svc,
		sub:   fmt.Sprintf("%s » %s:%s · %d active", localAddr(r), target, portLabel(r.RemotePort, r.UDP), r.Active()),
		icon:  ic,
	}
	if i, ok := deviceIdx[r.NodeID]; ok && devices[i].Pwr == 0 {
		d.iconOff = true
		d.sub += " · device offline"
	}
	if r.Recorded() {
		d.sub += " · recorded"
	}
	rr.text.set(d)
}

// service names a remote port and picks its icon, a preset's by its client.
func service(port int, udp bool) (name, icon string) {
	if p, ok := presetFor(port, udp); ok {
		if i := slices.IndexFunc(openKinds, func(c choice) bool { return c.value == p.Open }); i >= 0 {
			icon = openKinds[i].icon
		}
		return p.Name, icon
	}
	if udp {
		switch port {
		case 53:
			return "DNS", "network-wired"
		case 123:
			return "NTP", "network-wired"
		case 161:
			return "SNMP", "network-wired"
		case 514:
			return "Syslog", "network-wired"
		}
		return fmt.Sprintf("UDP %d", port), "network-wired"
	}
	switch port {
	case 22:
		return "SSH", "terminal"
	case 3389:
		return "RDP", "desktop"
	case 80, 8080:
		return "HTTP", "globe"
	case 443, 8443:
		return "HTTPS", "globe"
	case 9090:
		return "Cockpit", "globe"
	case 5900:
		return "VNC", "display"
	}
	return fmt.Sprintf("Port %d", port), "network-wired"
}

// Node events are queued by the control socket reader and applied together,
// since every tree update walks all devices and a large server sends many
// events per second.
var pendingEvents struct {
	sync.Mutex
	events []meshcentral.NodeEvent
	armed  bool // a flush is scheduled
}

const eventFlushDelay = time.Second

func onNodeEvent(e meshcentral.NodeEvent) {
	pendingEvents.Lock()
	defer pendingEvents.Unlock()
	pendingEvents.events = append(pendingEvents.events, e)
	if !pendingEvents.armed {
		pendingEvents.armed = true
		time.AfterFunc(eventFlushDelay, func() { mainthread.Start(flushNodeEvents) })
	}
}

// flushNodeEvents applies the queued events. The tree is only rebuilt when
// its shape changed, otherwise the rows are repainted.
func flushNodeEvents() {
	pendingEvents.Lock()
	events := pendingEvents.events
	pendingEvents.events, pendingEvents.armed = nil, false
	pendingEvents.Unlock()

	// Events arriving while the first list loads are already reflected in it,
	// and a reload then would only queue behind the load.
	if len(events) == 0 || !connected || session.loading {
		return
	}
	// resort: names changed or devices were added. refilter: the tree's
	// contents may change, otherwise only rows are redrawn.
	resort, refilter := false, searchEntry.Text() != ""
	changed := false
	stale := map[string]bool{} // devices whose details changed
	for _, e := range events {
		i, known := deviceIdx[e.NodeID]
		if e.Action != "devicesessions" { // it has them all
			stale[e.NodeID] = true
		}
		switch {
		case e.Action == "sysinfohash" || e.Action == "ifchange":
		case e.Action == "nodeconnect":
			if !known || devices[i].Local { // taken as on, nothing reports its state
				continue
			}
			d := &devices[i]
			if (d.Pwr == 0) != (e.Pwr == 0) {
				state := "online"
				if e.Pwr == 0 {
					state = "offline"
					lastSeen[d.Id] = time.Now()
				}
				logf("%s is %s", deviceName(*d), state)
				changed, refilter = true, true
			}
			d.Conn, d.Pwr = e.Conn, e.Pwr
			if d.Conn&1 == 0 && d.Sessions != nil { // the agent's sessions ended with it
				d.Sessions, changed = nil, true
				detailsSessions(d.Id, nil)
			}
		case e.Action == "devicesessions":
			if known {
				devices[i].Sessions, changed = e.Sessions, true
				detailsSessions(e.NodeID, e.Sessions)
			}
		case e.Action == "removenode" && known:
			devices = slices.Delete(devices, i, i+1)
			reindexDevices()
			changed, refilter = true, true
		case e.Device != nil: // addnode, changenode
			d := *e.Device
			if known { // the event's state isn't live, nodeconnect keeps it
				d.Conn, d.Pwr, d.Sessions = devices[i].Conn, devices[i].Pwr, devices[i].Sessions
				resort = resort || deviceName(d) != deviceName(devices[i])
				refilter = refilter || d.MeshID != devices[i].MeshID || d.Group != devices[i].Group
				devices[i] = d
			} else {
				deviceIdx[d.Id] = len(devices)
				devices = append(devices, d)
				resort = true
			}
			changed = true
		case e.Action != "removenode":
			// Group changes, or a device change without the device, reload
			// once the burst settles.
			scheduleReload()
		}
	}
	for _, dv := range detailsTabs {
		if stale[dv.d.Id] {
			dv.fetch()
		}
	}
	if resort {
		sortDevices()
		refilter = true
	}
	if !changed {
		return
	}
	if refilter && filterDevices() {
		rebuildTree()
	} else {
		deviceTree.Viewport().Update()
	}
	updateDeviceBar()
	refreshRows()
}

// setDevices replaces the device list and rebuilds the tree.
func setDevices(devs []meshcentral.Device) {
	devices = devs
	if len(devs) == 0 {
		clear(lastSeen)
	}
	sortDevices()
	applyFilter()
	updateDeviceBar()
	loadLastSeen()
}

// sortDevices sorts devices by name, the order the tree shows them in.
func sortDevices() {
	keys := make(map[string]string, len(devices))
	for _, d := range devices {
		keys[d.Id] = strings.ToLower(deviceName(d))
	}
	slices.SortFunc(devices, func(a, b meshcentral.Device) int {
		return cmp.Or(strings.Compare(keys[a.Id], keys[b.Id]), strings.Compare(a.Id, b.Id))
	})
	reindexDevices()
}

func reindexDevices() {
	deviceIdx = make(map[string]int, len(devices))
	for i, d := range devices {
		deviceIdx[d.Id] = i
	}
}

// shownDevice returns the device with id if the tree shows it.
func shownDevice(id string) (meshcentral.Device, bool) {
	i, ok := deviceIdx[id]
	if !ok || !shown[i] {
		return meshcentral.Device{}, false
	}
	return devices[i], true
}

// showSearchFilters lists the search prefixes, picking one adds it to the
// search's terms.
func showSearchFilters() {
	m := qt.NewQMenu(searchEntry.QWidget)
	m.SetAttribute(qt.WA_DeleteOnClose)
	for _, p := range meshcentral.SearchPrefixes {
		prefix := p.Names[0] + ":"
		m.AddActionWithText(p.Help + "\t" + strings.Join(p.Names, ": ") + ":").OnTriggered(func() {
			q := strings.TrimSpace(searchEntry.Text())
			if q != "" && !strings.HasSuffix(q, ",") && !strings.HasSuffix(q, " and") && !strings.HasSuffix(q, " or") {
				q += " and"
			}
			if q != "" {
				q += " "
			}
			searchEntry.SetText(q + prefix)
			searchEntry.SetFocus()
		})
	}
	m.AddSeparator()
	m.AddActionWithText("Join with \"and\", or with \",\" or \"or\" for either; !term excludes").SetEnabled(false)
	popupBelow(m, searchEntry.QWidget)
}

// applyFilter rebuilds the device tree from devices, keeping the selected
// device selected if it's still shown. Groups with no matching device are
// left out, the rest keep their open/closed state.
func applyFilter() {
	filterDevices()
	rebuildTree()
}

// groupAcc collects each group's counts and shown devices in filterDevices.
// children has one slice per treeBuf, so the previous shape stays intact for
// the comparison and both keep their storage.
type groupAcc struct {
	name          string
	online, total int
	children      [2][]string
}

var (
	groups  = map[string]*groupAcc{}
	treeBuf int // which children and order filterDevices fills
	orders  [2][]string
	kids    = [2]map[string][]string{{}, {}}
)

// filterDevices recomputes the tree's contents and reports whether its shape
// (the groups or the devices in them) changed.
func filterDevices() (reshaped bool) {
	oldOrder, oldChildren := groupOrder, groupChildren
	treeBuf ^= 1
	children := kids[treeBuf]
	clear(children)
	for _, g := range groups {
		g.online, g.total, g.children[treeBuf] = 0, 0, g.children[treeBuf][:0]
	}
	shown = slices.Grow(shown[:0], len(devices))[:len(devices)]
	clear(shown)

	offline := 0
	q := meshcentral.ParseSearch(searchEntry.Text())
	for i, d := range devices {
		g := groups[d.MeshID]
		if g == nil {
			g = &groupAcc{}
			groups[d.MeshID] = g
		}
		g.name = cmp.Or(d.Group, "Unnamed group")
		g.total++
		if d.Pwr != 0 {
			g.online++
		}
		if !q.Match(&devices[i]) {
			continue
		}
		if d.Pwr == 0 {
			offline++
			if !offlineChk.IsChecked() {
				continue
			}
		}
		g.children[treeBuf] = append(g.children[treeBuf], d.Id)
		shown[i] = true
	}

	// How many of those searched for, one not found may be offline.
	label := "Show offline"
	if offline > 0 {
		label = fmt.Sprintf("Show offline (%d)", offline)
	}
	if offlineChk.Text() != label {
		offlineChk.SetText(label)
		fitListFoot()
	}

	order := orders[treeBuf][:0]
	for id, g := range groups {
		if len(g.children[treeBuf]) > 0 {
			children[id] = g.children[treeBuf]
			order = append(order, id)
		}
	}
	slices.SortFunc(order, func(a, b string) int {
		// Same-named groups keep a stable order, map order changes every pass.
		return cmp.Or(strings.Compare(strings.ToLower(groups[a].name), strings.ToLower(groups[b].name)), strings.Compare(a, b))
	})
	orders[treeBuf] = order
	groupLabels = map[string][2]string{}
	for _, id := range order {
		g := groups[id]
		groupLabels[id] = [2]string{g.name, fmt.Sprintf("%d of %d online", g.online, g.total)}
	}
	groupOrder, groupChildren = order, children

	if _, ok := shownDevice(selectedID); selectedID != "" && !ok {
		selectedID = ""
		treeBuilding = true
		deviceTree.ClearSelection()
		treeBuilding = false
	}
	return !slices.Equal(oldOrder, groupOrder) || !maps.EqualFunc(oldChildren, groupChildren, slices.Equal)
}

// rebuildTree reconciles the visible rows, retaining unaffected Qt items.
// The Go order avoids crossing into Qt for every unchanged device.
func rebuildTree() {
	if win != nil && !win.IsVisible() {
		treeDirty = true
		return
	}
	treeDirty = false
	treeBuilding = true
	defer func() { treeBuilding = false }()
	sb := deviceTree.VerticalScrollBar()
	pos := sb.Value()
	deviceTree.SetUpdatesEnabled(false)

	// Detach moved devices before removing their old groups.
	for gid, ids := range treeChildren {
		g := treeItems[gid]
		for i := len(ids) - 1; i >= 0; i-- {
			d, visible := shownDevice(ids[i])
			if visible && d.MeshID == gid {
				continue
			}
			item := g.TakeChild(i)
			if !visible {
				item.Delete()
				delete(treeItems, ids[i])
			}
			ids = slices.Delete(ids, i, i+1)
		}
		treeChildren[gid] = ids
	}
	for i := len(treeOrder) - 1; i >= 0; i-- {
		gid := treeOrder[i]
		if _, keep := groupChildren[gid]; !keep {
			deviceTree.TakeTopLevelItem(i).Delete()
			delete(treeItems, gid)
			delete(treeChildren, gid)
			treeOrder = slices.Delete(treeOrder, i, i+1)
		}
	}
	for i, gid := range groupOrder {
		g := treeItems[gid]
		if g == nil {
			g = qt.NewQTreeWidgetItem()
			v := qt.NewQVariant11(gid)
			g.SetData(0, int(qt.UserRole), v)
			v.Delete()
			g.SetFlags(qt.ItemIsEnabled)
			treeItems[gid] = g
		}
		if i >= len(treeOrder) || treeOrder[i] != gid {
			if old := slices.Index(treeOrder, gid); old >= 0 {
				deviceTree.TakeTopLevelItem(old)
				treeOrder = slices.Delete(treeOrder, old, old+1)
			}
			deviceTree.InsertTopLevelItem(i, g)
			treeOrder = slices.Insert(treeOrder, i, gid)
		}
		ids := treeChildren[gid]
		for j, id := range groupChildren[gid] {
			if j < len(ids) && ids[j] == id {
				continue
			}
			item := treeItems[id]
			if item == nil {
				item = qt.NewQTreeWidgetItem()
				v := qt.NewQVariant11(id)
				item.SetData(0, int(qt.UserRole), v)
				v.Delete()
				treeItems[id] = item
			} else if old := slices.Index(ids, id); old >= 0 {
				g.TakeChild(old)
				ids = slices.Delete(ids, old, old+1)
			}
			g.InsertChild(j, item)
			ids = slices.Insert(ids, j, id)
		}
		treeChildren[gid] = ids
		g.SetExpanded(!collapsed[gid])
	}
	if sel := treeItems[selectedID]; sel != nil {
		deviceTree.SetCurrentItem(sel)
	} else {
		deviceTree.ClearSelection()
	}
	deviceTree.SetUpdatesEnabled(true)
	sb.SetValue(pos)
	deviceTree.Viewport().Update()
	updateFold()
}

// allFolded reports whether every group shown is collapsed.
func allFolded() bool {
	return len(groupOrder) > 0 && !slices.ContainsFunc(groupOrder, func(id string) bool { return !collapsed[id] })
}

// updateFold has the button do what there's left to do.
func updateFold() {
	name, tip := "angles-up", "Collapse all groups"
	if allFolded() {
		name, tip = "angles-down", "Expand all groups"
	}
	foldBtn.SetIcon(icon(name))
	foldBtn.SetToolTip(tip)
}

// expandGroups opens or closes every group. Closing covers the groups the
// filter hides too, so they don't reappear open.
func expandGroups(open bool) {
	clear(collapsed)
	if !open {
		for id := range groups {
			collapsed[id] = true
		}
	}
	rebuildTree()
	if !open {
		deviceTree.ScrollToTop()
	}
}

// selectDevice selects a device row, as a click would.
func selectDevice(id string) {
	if item, ok := treeItems[id]; ok {
		deviceTree.SetCurrentItem(item)
	}
}

// treeRowData is what a tree row shows, a group or a device.
func treeRowData(id string) rowData {
	if l, ok := groupLabels[id]; ok {
		return rowData{title: l[0], sub: "  " + l[1], inline: true}
	}
	i, ok := deviceIdx[id]
	if !ok {
		return rowData{}
	}
	d := devices[i]
	rd := rowData{
		title: deviceName(d),
		sub:   strings.Join(deviceTexts(&d), " · "),
		icon:  osIconName(d.OS, d.BaseOS),
	}
	if d.Pwr == 0 {
		rd.muted, rd.iconOff = true, true
	} else {
		rd.badge = strings.Join(meshcentral.SessionUsers(d.Sessions), ", ")
	}
	return rd
}

// deviceTip is the tooltip of a device row of that width: the line under the
// name if it's cut off, then the open sessions.
func deviceTip(id string, width int) string {
	tip := sessionsTip(id)
	rd := treeRowData(id)
	if rd.inline || !subElided(rd, width) {
		return tip
	}
	lines := strings.Split(html.EscapeString(rd.sub), " · ")
	if tip != "" {
		lines = append(lines, tip)
	}
	return "<p style='white-space:pre-wrap'>" + strings.Join(lines, "<br>") + "</p>"
}

// sessionsTip lists the sessions open on an online device, by kind, "" for
// none.
func sessionsTip(id string) string {
	i, ok := deviceIdx[id]
	if !ok || devices[i].Pwr == 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range meshcentral.SessionRows(devices[i].Sessions) {
		if b.Len() == 0 {
			b.WriteString("<b>Open sessions</b>")
		}
		b.WriteString("<br>" + html.EscapeString(r.Label) + ": " + html.EscapeString(r.Text()))
	}
	return b.String()
}

func deviceName(d meshcentral.Device) string {
	if d.DisplayName != "" {
		return d.DisplayName
	}
	return d.Name
}

// showRename asks for d's new name on the server. The list changes with the
// event that follows.
func showRename(d meshcentral.Device) {
	old := deviceName(d)
	g := meshcentral.GroupOf(d)
	if g.NameSync && !g.NameOverride {
		showInfo("Can't rename "+old, "The group "+g.Name+" keeps device names the same as their hostnames, a new name would be lost when the device reconnects. This is set in the group's features in the web UI.")
		return
	}
	f := newForm("Rename "+old, "Rename")
	name := f.entry("New name", old, "", func(s string) error {
		switch strings.TrimSpace(s) {
		case "":
			return errors.New("required")
		case old:
			return errors.New("unchanged")
		}
		return nil
	})
	name.SetMaxLength(max(meshcentral.MaxDeviceName, len(old)))
	name.SetMinimumWidth(260)
	name.SelectAll()
	if g.NameSync {
		note := qt.NewQLabel3("The device's hostname replaces the name when it reconnects.")
		note.SetWordWrap(true)
		f.add("", note.QWidget)
	}
	f.show(0, func() { renameDevice(d.Id, old, strings.TrimSpace(name.Text())) })
}

func renameDevice(id, old, name string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := meshcentral.RenameDevice(ctx, id, name)
		mainthread.Start(func() {
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				showError(fmt.Errorf("rename %s: the server didn't answer", old))
			case err != nil:
				showError(fmt.Errorf("rename %s: %w", old, err))
			default:
				logf("Renamed %s to %s", old, name)
			}
		})
	}()
}

func selectedDevice() (meshcentral.Device, bool) {
	d, ok := shownDevice(selectedID)
	if !ok {
		showInfo("No device", "Select a device first.")
	}
	return d, ok
}

// selectedGroupID is the group of the selected row, a group's or a
// device's, "" with none.
func selectedGroupID() string {
	if _, ok := groupLabels[selectedID]; ok {
		return selectedID
	}
	if d, ok := shownDevice(selectedID); ok {
		return d.MeshID
	}
	return ""
}

// shellTab is a shell in its own tab, closing the tab ends the session.
type shellTab struct {
	t        *term
	title    string
	recorded bool
}

// openShell opens a tab with a shell on d, protocol 1 is the device's
// default shell, 6 PowerShell. It asks d's user first as c says, also when
// it reconnects.
func openShell(d meshcentral.Device, protocol int, c consent) {
	if d.Local {
		openWebSSH(d, false)
		return
	}
	if lacks(d, meshcentral.CapTerminal, "shell") || c.unable(d) {
		return
	}
	name := deviceName(d)
	t := newTerm()
	resize := make(chan struct{}, 1)
	t.onResize = func() {
		select {
		case resize <- struct{}{}:
		default:
		}
	}
	title := name
	if protocol == 6 {
		title += " · PowerShell"
	}
	st := &shellTab{t: t, title: title}
	notices := &agentNotices{device: name, kind: "shell"}
	ev := meshcentral.SessionEvents{
		Recorded: func() {
			mainthread.Start(func() {
				if !st.recorded && !t.closed {
					st.recorded = true
					tabs.SetTabText(tabs.IndexOf(t.w), title+" · recorded")
					logf("%s: the server records this shell", name)
				}
			})
		},
		// In the terminal too, as the CLI shows them.
		Notice: func(msg string) {
			if msg != "" {
				t.Write([]byte("\r\n[" + msg + "]\r\n"))
			}
			mainthread.Start(func() { notices.log(msg) })
		},
	}
	go func() {
		shellEnded(st, name, "shell", meshcentral.RunShell(d.Id, protocol, c.Ask, t.in, t, t.Size, resize, ev))
	}()

	shells = append(shells, st)
	tabs.SetCurrentIndex(tabs.AddTab2(t.w, icon("terminal"), title))
	t.w.SetFocus()
	logf("%s: shell opened%s", name, c.suffix())
	recordRecent(recentAction{Kind: "shell", NodeID: d.Id, Device: name, Protocol: protocol, consent: c})
}

// shellEnded marks st's tab closed once its session ended, err set if it
// failed. Off the Qt thread.
func shellEnded(st *shellTab, name, kind string, err error) {
	t := st.t
	msg := "\r\n[session closed]\r\n"
	if err != nil {
		msg = fmt.Sprintf("\r\n[%v]\r\n", err)
	}
	t.Write([]byte(msg))
	t.finish()
	mainthread.Start(func() {
		if !t.closed {
			closedTitle := st.title
			if st.recorded {
				closedTitle += " · recorded"
			}
			tabs.SetTabText(tabs.IndexOf(t.w), closedTitle+" · closed")
		}
	})
	if err != nil {
		logf("%s: %s ended: %v", name, kind, err)
	} else {
		logf("%s: %s closed", name, kind)
	}
}

// agentNotices logs the agent's status messages on a session, and that
// access was allowed when it takes its message back. On the Qt thread.
type agentNotices struct {
	device, kind string
	waiting      bool
}

func (a *agentNotices) log(msg string) {
	switch {
	case msg != "":
		a.waiting = true
		logf("%s: %s: %s", a.device, a.kind, msg)
	case a.waiting:
		a.waiting = false
		logf("%s: %s: access allowed", a.device, a.kind)
	}
}

func shellAt(i int) *shellTab {
	w := tabs.Widget(i)
	if w == nil {
		return nil
	}
	for _, st := range shells {
		if st.t.w.UnsafePointer() == w.UnsafePointer() {
			return st
		}
	}
	return nil
}

func closeShell(st *shellTab) {
	if !slices.Contains(shells, st) {
		return
	}
	shells = slices.DeleteFunc(shells, func(x *shellTab) bool { return x == st })
	tabs.RemoveTab(tabs.IndexOf(st.t.w))
	st.t.close()
	st.t.w.DeleteLater()
}

func showAddRoute() {
	if d, ok := selectedDevice(); ok {
		showAddRouteFor(d)
	}
}

// showAddRouteFor asks for a route to d and starts it.
func showAddRouteFor(d meshcentral.Device) {
	if unable(d, meshcentral.FeatRoute, "A route") {
		return
	}
	name := deviceName(d)
	f := newForm("Route to "+name, "Start")
	choices := choicesFor(d)
	preset := qt.NewQComboBox2()
	for _, p := range choices {
		preset.AddItem(fmt.Sprintf("%s (%s)", p.Name, portLabel(p.Port, p.UDP)))
	}
	f.add("Preset", preset.QWidget)
	remotePort := f.entry("Remote port", "", "", portValidator(false))
	proto := protocolCombo(false)
	f.add("Protocol", proto.QWidget)
	isUDP := func() bool { return proto.CurrentIndex() == 1 }
	// app is the preset's while its port stands, another goes by the port.
	app := func() string {
		if c := choices[preset.CurrentIndex()]; remotePort.Text() == strconv.Itoa(c.Port) && isUDP() == c.UDP {
			return c.app
		}
		return ""
	}
	// User is only for routes that open with SSH or SFTP.
	isSSH := func() bool {
		p, err := strconv.Atoi(remotePort.Text())
		return err == nil && asksUser(opener(p, isUDP(), app()).Open)
	}
	// user@host, as mcc ssh takes it, would fail only once connecting.
	target := f.entry("Target host", "", "the device itself", func(s string) error {
		if !strings.Contains(s, "@") {
			return nil
		}
		if isSSH() {
			return errors.New("no @ here, put the SSH user in User")
		}
		return errors.New("a host name has no @")
	})
	user := f.entry("User", lastSSHUser(d.Id), "your local user", func(s string) error {
		if isSSH() {
			return sshUserValid(s)
		}
		return nil
	})
	showUser := func() {
		f.fl.SetRowVisible2(user.QWidget, isSSH())
		f.validate()
	}
	remotePort.OnTextChanged(func(string) { showUser() })
	proto.OnCurrentIndexChanged(func(int) { showUser() })
	localPort := f.entry("Local port", "", "auto", portValidator(true))
	pick := func(i int) {
		remotePort.SetText(strconv.Itoa(choices[i].Port))
		proto.SetCurrentIndex(0)
		if choices[i].UDP {
			proto.SetCurrentIndex(1)
		}
		target.SetText(choices[i].Target)
		localPort.SetText("")
		if p := choices[i].localPort; p != 0 {
			localPort.SetText(strconv.Itoa(p))
		}
		showUser() // two presets may share a port
	}
	preset.OnActivated(pick)
	// It opens on the preset of the last route started, by port and
	// protocol as the user's presets may have moved.
	last := max(0, slices.IndexFunc(choices, func(c routeChoice) bool { return c.key() == pref("routePreset") }))
	preset.SetCurrentIndex(last)
	pick(last)
	if d.Local { // see meshcentral.Route
		f.fl.SetRowVisible2(target.QWidget, false)
		f.fl.SetRowVisible2(proto.QWidget, d.Relay != "")
	}
	bind := f.entry("Bind address", "", "127.0.0.1", nil)
	// Open on start runs the route's Open action once it listens. The choice
	// is remembered.
	openNow := qt.NewQCheckBox3("Open on start")
	openNow.SetChecked(pref("openOnStart") != "")
	openNow.OnToggled(func(on bool) {
		v := ""
		if on {
			v = "1"
		}
		setPref("openOnStart", v)
	})
	f.addFooter(openNow.QWidget)
	f.show(0, func() {
		setPref("routePreset", choices[preset.CurrentIndex()].key())
		rp, _ := strconv.Atoi(remotePort.Text())
		lp, _ := strconv.Atoi(localPort.Text())
		t := strings.TrimSpace(target.Text())
		if t == "127.0.0.1" { // same as the device itself, matches the CLI
			t = ""
		}
		u := ""
		if isSSH() {
			u = strings.TrimSpace(user.Text())
		}
		useRoute(&activeRoute{device: name, user: u, app: app(), route: &meshcentral.Route{
			NodeID:      d.Id,
			BindAddress: strings.TrimSpace(bind.Text()),
			LocalPort:   lp,
			Target:      t,
			RemotePort:  rp,
			UDP:         isUDP(),
		}}, openNow.IsChecked())
		tabs.SetCurrentWidget(routesTab)
	})
}

// useRoute starts ar, or reuses a running route to the same place and
// client, records it in Recent and opens it if asked. A reused route takes
// ar's user, and stays for the next connect once asked for by more than a
// link.
func useRoute(ar *activeRoute, open bool) {
	r, link := ar.route, ar.temp || ar.app != ""
	if i, ok := deviceIdx[r.NodeID]; ok && unable(devices[i], meshcentral.FeatRoute, "A route") {
		return
	}
	a := recentAction{Kind: "route", NodeID: r.NodeID, Device: ar.device, BindAddress: r.BindAddress, LocalPort: r.LocalPort, Target: r.Target, RemotePort: r.RemotePort, UDP: r.UDP, User: ar.user, App: ar.app}
	i := slices.IndexFunc(routes, func(o *activeRoute) bool {
		x := o.route
		return x.NodeID == r.NodeID && x.BindAddress == r.BindAddress && x.Target == r.Target && x.RemotePort == r.RemotePort && x.UDP == r.UDP &&
			o.app == ar.app && (r.LocalPort == 0 || x.LocalPort == r.LocalPort)
	})
	if i >= 0 {
		running := routes[i]
		if running.user != ar.user || running.temp && !ar.temp {
			running.user, running.temp = ar.user, running.temp && ar.temp
			saveRoutes()
		}
		ar = running
	} else {
		if err := startRoute(ar); err != nil {
			showError(err)
			return
		}
		saveRoutes()
	}
	recordRecent(a)
	switch p := ar.opener(); {
	case !open:
	case p.Open != "none":
		if err := ar.open(); err != nil {
			showError(err)
		}
	case link && p.Name == "": // not a preset that says to open nothing
		showInfo("No client for this link", noClient(ar))
	}
}

// noClient says where a link's route listens when nothing here opens it.
func noClient(ar *activeRoute) string {
	r, preset := ar.route, "named "+ar.app
	what := fmt.Sprintf("Nothing here opens %q links.", ar.app)
	if ar.app == "" || ar.app == meshcentral.AppCustom {
		what, preset = "The link doesn't say what opens it.", "for port "+portLabel(r.RemotePort, r.UDP)
	}
	return fmt.Sprintf("%s The route to %s is running, connect your client to %s.\n\nTo open it from here, add a route preset %s in Settings.",
		what, ar.device, localAddr(r), preset)
}

func startRoute(ar *activeRoute) error {
	r := ar.route
	r.Out = logWriter(ar.device)
	if err := r.Start(); err != nil {
		return err
	}
	routes = append(routes, ar)
	rebuildRoutes()
	logf("%s: listening on %s for port %s", ar.device, localAddr(r), portLabel(r.RemotePort, r.UDP))
	return nil
}

// savedRoute is a route remembered per profile, reopened on the next connect.
// LocalPort is the one it got, so clients pointed at it keep working.
type savedRoute struct {
	Device, NodeID, BindAddress, Target string
	LocalPort, RemotePort               int
	UDP                                 bool   `json:",omitempty"`
	User                                string `json:",omitempty"`
	App                                 string `json:",omitempty"`
}

// saveRoutes remembers the running routes. Adding and stopping one saves,
// disconnecting doesn't, those are the routes to reopen.
func saveRoutes() {
	var saved []savedRoute
	for _, ar := range routes {
		if r := ar.route; !ar.temp {
			saved = append(saved, savedRoute{ar.device, r.NodeID, r.BindAddress, r.Target, r.LocalPort, r.RemotePort, r.UDP, ar.user, ar.app})
		}
	}
	if len(saved) == 0 {
		setProfilePref(session.profile, "routes", "")
		return
	}
	b, _ := json.Marshal(saved)
	setProfilePref(session.profile, "routes", string(b))
}

// restoreRoutes reopens the routes running at the last disconnect, one that
// can't bind its port any more is logged and forgotten.
func restoreRoutes() {
	var saved []savedRoute
	if json.Unmarshal([]byte(profilePref(session.profile, "routes")), &saved) != nil {
		return
	}
	for _, sr := range saved {
		err := startRoute(&activeRoute{device: sr.Device, user: sr.User, app: sr.App,
			route: &meshcentral.Route{NodeID: sr.NodeID, BindAddress: sr.BindAddress, LocalPort: sr.LocalPort, Target: sr.Target, RemotePort: sr.RemotePort, UDP: sr.UDP}})
		if err != nil {
			logf("%s: route for port %s not reopened, %v", sr.Device, portLabel(sr.RemotePort, sr.UDP), err)
		}
	}
	if len(routes) != len(saved) {
		saveRoutes()
	}
}

func showRunCommand() {
	if d, ok := selectedDevice(); ok {
		showRunCommandFor(d, "", false)
	}
}

// showRunCommandFor asks to run a command on d, filled in with command.
func showRunCommandFor(d meshcentral.Device, command string, runAsUser bool) {
	if noAgent(d) || unable(d, meshcentral.FeatRun, "Run command") {
		return
	}
	f := newForm("Run on "+deviceName(d), "Run")
	cmd := f.entry("Command", "", "e.g. systemctl restart myservice", func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("required")
		}
		return nil
	})
	cmd.SetMinimumWidth(320)
	cmd.SetText(command)
	asUser := qt.NewQCheckBox3("Run as the logged-in user instead of SYSTEM/root")
	asUser.SetChecked(runAsUser)
	f.add("", asUser.QWidget)
	f.show(0, func() {
		runAsUser := 0
		if asUser.IsChecked() {
			runAsUser = 1
		}
		if err := meshcentral.RunCommand(d.Id, cmd.Text(), runAsUser); err != nil {
			showError(err)
			return
		}
		logf("%s: sent %q (no output is returned)", deviceName(d), cmd.Text())
		recordRecent(recentAction{Kind: "command", NodeID: d.Id, Device: deviceName(d), Command: cmd.Text(), AsUser: asUser.IsChecked()})
	})
}

// showSSHConfig builds a ~/.ssh/config Host block that tunnels through
// "mcc ssh --proxy", the setup VSCode Remote-SSH and plain ssh use.
func showSSHConfig() {
	d, ok := selectedDevice()
	if !ok {
		return
	}
	// The node ID comes from the server and ssh runs ProxyCommand through
	// the shell, a quote would let it add commands, a newline config lines.
	if !sshConfigSafe(d.Id) {
		showError(fmt.Errorf("the server gave %s a device ID the SSH config can't hold safely: %q", deviceName(d), d.Id))
		return
	}
	if !sshConfigSafe(session.profile) {
		showError(fmt.Errorf("the profile name %q can't go in an SSH config, rename the profile without quotes, backslashes or %%", session.profile))
		return
	}
	f := newForm("SSH config for "+deviceName(d), "Copy")
	host := f.entry("Host alias", sshAlias(d), "", nil)
	// Same default as ssh itself: the local user. Windows reports DOMAIN\user.
	userName := "root"
	if u, err := osuser.Current(); err == nil {
		userName = u.Username[strings.LastIndex(u.Username, `\`)+1:]
	}
	user := f.entry("User", userName, "", nil)
	port := f.entry("SSH port", strconv.Itoa(cmp.Or(d.Ports.SSH, 22)), "", portValidator(false))
	mccPath := "mcc"
	if p, err := exec.LookPath("mcc"); err == nil {
		mccPath = p
	}
	mcc := f.entry("mcc path", mccPath, "", nil)
	preview := qt.NewQPlainTextEdit2()
	preview.SetReadOnly(true)
	preview.SetLineWrapMode(qt.QPlainTextEdit__NoWrap)
	preview.SetFont(qt.QFontDatabase_SystemFont(qt.QFontDatabase__FixedFont))
	preview.SetFixedHeight(preview.FontMetrics().Height()*5 + 12)
	f.add("", preview.QWidget)

	snippet := func() string {
		bin := mcc.Text()
		if strings.ContainsAny(bin, " \t") {
			bin = `"` + bin + `"`
		}
		// Single quotes keep $ in node IDs away from sh -c, mcc strips them
		// for launchers that pass them through (VSCodium). The profile is only
		// quoted when it has to be, mcc doesn't strip those.
		profile := session.profile
		if strings.Trim(profile, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") != "" {
			profile = "'" + profile + "'"
		}
		cmd := fmt.Sprintf("%s ssh -i '%s' -P %s", bin, d.Id, profile)
		if port.Text() != "22" || d.Ports.SSH != 0 { // mcc goes by the device's without -p
			cmd += " -p " + port.Text()
		}
		if session.insecure {
			cmd += " -k"
		}
		return fmt.Sprintf("Host %s\n  User %s\n  ProxyCommand %s --proxy\n", host.Text(), user.Text(), cmd)
	}
	update := func(string) { preview.SetPlainText(snippet()) }
	for _, e := range []*qt.QLineEdit{host, user, port, mcc} {
		e.OnTextChanged(update)
	}
	update("")
	f.show(640, func() {
		qt.QGuiApplication_Clipboard().SetText(snippet())
		logf("Copied SSH config for %s, paste it into ~/.ssh/config", deviceName(d))
	})
}

// sshConfigSafe is whether s can go in a ProxyCommand, quoted: no quotes or
// backslashes to end the quoting, no % for ssh to expand and no newlines or
// other control characters.
func sshConfigSafe(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return strings.ContainsRune(`'"\%`, r) || unicode.IsControl(r) })
}

// releaseTag is a release's version, as tagged.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

func showAbout() {
	d := qt.NewQDialog(parent())
	d.SetWindowTitle("About")
	d.SetAttribute(qt.WA_DeleteOnClose)
	v := qt.NewQVBoxLayout(d.QWidget)
	// The icon beside the name and version.
	logo := qt.NewQLabel2()
	size := qt.NewQSize2(64, 64)
	ic := appIcon()
	logo.SetPixmap(ic.Pixmap3(size, d.DevicePixelRatioF()))
	ic.Delete()
	size.Delete()
	logo.SetAlignment(qt.AlignTop)
	title := qt.NewQLabel3(appName)
	tf := title.Font()
	tf.SetBold(true)
	tf.SetPointSizeF(tf.PointSizeF() * 1.3)
	title.SetFont(tf)
	info := qt.NewQLabel3(fmt.Sprintf("Version %s\nCommit %s, built %s\n%s, Qt %s GUI",
		cmp.Or(version, "dev"), cmp.Or(commit, "unknown"), cmp.Or(buildDate, "unknown"), runtime.Version(), qt.QLibraryInfo_Version().ToString()))
	info.SetTextInteractionFlags(qt.TextSelectableByMouse)
	names := qt.NewQVBoxLayout2()
	names.SetSpacing(2)
	names.AddWidget(title.QWidget)
	names.AddWidget(info.QWidget)
	names.AddStretch()
	header := hbox(false, logo.QWidget)
	header.SetSpacing(16)
	header.AddLayout2(names.QLayout, 1)
	v.AddLayout(header.QLayout)
	// Release builds check for updates, here on demand too.
	if releaseTag.MatchString(version) {
		status := qt.NewQLabel2()
		status.SetTextFormat(qt.RichText) // errors have no tags to tell
		status.SetOpenExternalLinks(true)
		check := qt.NewQPushButton3("Check now")
		check.SetIcon(icon("rotate"))
		check.OnClicked(func() { checkUpdates(true) })
		aboutUpdate = func() {
			status.SetText(updateStatus())
			check.SetEnabled(!checking)
		}
		aboutUpdate()
		d.OnFinished(func(int) { aboutUpdate = nil })
		row := hbox(false, status.QWidget)
		row.AddStretch()
		row.AddWidget(check.QWidget)
		v.AddLayout(row.QLayout)
	}
	v.AddSpacing(8)

	desc := qt.NewQLabel3("Desktop client for MeshCentral: shells, files, remote desktop and port routes\nto your devices, sharing profiles and 2FA login with the mcc CLI.")
	// Release notes of this version when it's a release, the list otherwise.
	const repo = "https://github.com/smartekIT/mesh-central-client-go"
	notes := repo + "/releases"
	if releaseTag.MatchString(version) {
		notes += "/tag/" + version
	}
	link := qt.NewQLabel3(fmt.Sprintf(`<a href="%s">GitHub</a> · <a href="%s">Release notes</a> · <a href="%s/issues">Report an issue</a>`, repo, notes, repo))
	link.SetOpenExternalLinks(true)
	credits := qt.NewQLabel3("Apache License 2.0, parts under MIT. Icons by Font Awesome Free (CC BY 4.0), UI by Qt (LGPLv3) through miqt (MIT).")
	credits.SetForegroundRole(qt.QPalette__PlaceholderText)
	for _, w := range []*qt.QWidget{desc.QWidget, link.QWidget, credits.QWidget} {
		v.AddWidget(w)
	}
	box := qt.NewQDialogButtonBox4(qt.QDialogButtonBox__Close)
	// The app's icon, not the style's: only some styles (KDE's Breeze) put
	// icons on dialog buttons.
	box.Button(qt.QDialogButtonBox__Close).SetIcon(icon("xmark"))
	box.OnRejected(d.Reject)
	v.AddWidget(box.QWidget)
	d.Open()
}

// showProfileDialog adds a profile, or edits one when edit is set. The first
// run goes through CreateConfig, which writes the config file with this
// profile as its default.
func showProfileDialog(firstRun bool, edit *config.Profile) {
	title := "Set up MeshCentral server"
	switch {
	case edit != nil:
		title = "Edit profile"
	case !firstRun:
		title = "Add profile"
	}
	f := newForm(title, "Save")
	var existing []string
	for i := range profileSel.Count() {
		existing = append(existing, profileSel.ItemText(i))
	}
	name := f.entry("Name", "", "", func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("required")
		}
		if slices.Contains(existing, s) && (edit == nil || s != edit.Name) {
			return errors.New("already exists")
		}
		return nil
	})
	if firstRun {
		name.SetText("default")
	}
	description := f.entry("Description", "", "optional", nil)
	required := func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("required")
		}
		return nil
	}
	server := f.entry("Server", "", "mesh.example.com", required)
	sso := qt.NewQCheckBox3("Log in with single sign-on (OIDC) in the browser")
	f.add("", sso.QWidget)
	username := f.entry("Username", "", "", nil)
	// Saved secrets only stay with the server and user they're for, see
	// config.UpdateProfile, and aren't shown.
	otherServer := func() bool { return edit != nil && server.Text() != edit.Server }
	password := f.password("Password", func(s string) error {
		if s == "" && edit != nil && edit.Password != "" && !sso.IsChecked() && (otherServer() || username.Text() != edit.Username) {
			return errors.New("enter it again")
		}
		return nil
	})
	const keyHint = "only if the web UI's address needs ?key="
	loginKey := f.lineEdit("Login key", "", keyHint, nil)
	hideText(loginKey)
	keepKey := edit != nil && edit.LoginKey != ""
	rmKey := qt.NewQPushButton3("Remove")
	rmKey.SetToolTip("Remove the saved login key")
	rmKey.SetAutoDefault(false)
	keyRow := qt.NewQWidget2()
	keyRow.SetLayout(hbox(false, loginKey.QWidget, rmKey.QWidget).QLayout)
	f.add("Login key", keyRow)
	hints := func() {
		if edit == nil {
			rmKey.Hide()
			return
		}
		rmKey.SetVisible(keepKey && !otherServer())
		switch {
		case edit.Password == "" && edit.SecretsErr != nil:
			password.SetPlaceholderText("can't be read, enter it again")
		case edit.Password == "":
			password.SetPlaceholderText("none saved")
		case otherServer() || username.Text() != edit.Username:
			password.SetPlaceholderText("enter it again for another server or user")
		default:
			password.SetPlaceholderText("unchanged")
		}
		switch {
		case !keepKey:
			loginKey.SetPlaceholderText(keyHint)
		case otherServer():
			loginKey.SetPlaceholderText("enter it again if the new server needs it")
		default:
			loginKey.SetPlaceholderText("unchanged")
		}
	}
	rmKey.OnClicked(func() {
		keepKey = false
		loginKey.Clear()
		hints()
	})
	server.OnTextChanged(func(string) { hints() })
	username.OnTextChanged(func(string) { hints() })
	sso.OnToggled(func(on bool) {
		f.fl.SetRowVisible2(username.QWidget, !on)
		f.fl.SetRowVisible2(password.QWidget, !on)
		f.validate()
	})
	makeDefault := qt.NewQCheckBox3("Use as default profile")
	if !firstRun {
		f.add("", makeDefault.QWidget)
	}
	if edit != nil {
		name.SetText(edit.Name)
		description.SetText(edit.Description)
		server.SetText(edit.Server)
		username.SetText(edit.Username)
		sso.SetChecked(edit.SSO)
		makeDefault.SetChecked(config.GetDefaultProfileName() == edit.Name)
	}
	hints()
	f.show(460, func() {
		var err error
		if sso.IsChecked() { // logs in with a login token
			username.SetText("")
			password.SetText("")
		}
		p := config.Profile{Name: name.Text(), Server: server.Text(), Username: username.Text(), SSO: sso.IsChecked(),
			LoginKey: strings.TrimSpace(loginKey.Text()), Description: strings.TrimSpace(description.Text())}
		if p.LoginKey == "" && keepKey && !otherServer() {
			p.LoginKey = edit.LoginKey
		}
		if firstRun {
			if err = config.CreateConfig(p, password.Text()); err == nil {
				err = config.LoadConfig()
			}
		} else if edit != nil {
			if err = config.UpdateProfile(edit.Name, p, password.Text(), makeDefault.IsChecked()); err == nil && p.Name != edit.Name {
				// The GUI's own memory of the profile follows a rename.
				renameProfilePrefs(edit.Name, p.Name)
			}
		} else {
			_, err = config.AddProfile(p, password.Text(), makeDefault.IsChecked())
		}
		if err != nil {
			if edit != nil { // it may be saved but for the old one's secrets
				refreshProfiles()
			}
			if errors.Is(err, config.ErrLockMissing) {
				offerForget(err)
			} else {
				showError(err)
			}
			return
		}
		refreshProfiles()
		profileSel.SetCurrentIndex(profileSel.FindText(name.Text()))
	})
}

// promptToken runs on the StartSocket goroutine and blocks it until the user
// answers the dialog.
func promptToken(email2fa, sms2fa, emailSent bool) (string, bool) {
	type answer struct {
		token string
		ok    bool
	}
	ch := make(chan answer, 1)
	// ch holds one answer, so the dialog's own finish after a send button is dropped.
	reply := func(a answer) {
		select {
		case ch <- a:
		default:
		}
	}
	mainthread.Start(func() {
		msg := "Enter your 2FA token."
		if emailSent {
			msg = "A login token was sent by email. " + msg
		}
		d := qt.NewQDialog(parent())
		d.SetWindowTitle("Two-factor authentication")
		d.SetAttribute(qt.WA_DeleteOnClose)
		v := qt.NewQVBoxLayout(d.QWidget)
		v.AddWidget(qt.NewQLabel3(msg).QWidget)
		entry := qt.NewQLineEdit2()
		hideText(entry)
		v.AddWidget(entry.QWidget)
		for _, s := range []struct {
			on         bool
			text, kind string
		}{{email2fa, "Send token by email", "email"}, {sms2fa, "Send token by SMS", "sms"}} {
			if s.on {
				b := qt.NewQPushButton3(s.text)
				b.SetAutoDefault(false)
				b.OnClicked(func() { reply(answer{s.kind, true}); d.Accept() })
				v.AddWidget(b.QWidget)
			}
		}
		box := qt.NewQDialogButtonBox4(qt.QDialogButtonBox__Ok | qt.QDialogButtonBox__Cancel)
		box.Button(qt.QDialogButtonBox__Ok).SetText("Log in")
		box.OnAccepted(d.Accept)
		box.OnRejected(d.Reject)
		v.AddWidget(box.QWidget)
		d.OnFinished(func(r int) {
			token := strings.TrimSpace(entry.Text())
			reply(answer{token, r == int(qt.QDialog__Accepted) && token != ""})
		})
		d.Open()
		entry.SetFocus()
	})
	a := <-ch
	return a.token, a.ok
}

func portValidator(optional bool) func(string) error {
	return func(s string) error {
		if s == "" && optional {
			return nil
		}
		if p, err := strconv.Atoi(s); err != nil || p < 1 || p > 65535 {
			return errors.New("port 1-65535")
		}
		return nil
	}
}

// localAddr is where a local client should connect, which for a wildcard
// bind is loopback.
func localAddr(r *meshcentral.Route) string {
	host := r.BindAddress
	if host == "" {
		host = "127.0.0.1"
	} else if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip.To4() == nil {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(r.LocalPort))
}

// sshAlias names a device for ssh, the SSH config snippet's Host alias.
func sshAlias(d meshcentral.Device) string { return aliasSafe(cmp.Or(d.Name, deviceName(d))) }

func aliasSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' {
			return r
		}
		return '-'
	}, strings.ToLower(s))
}

// sshArgs is the ssh command for an SSH route, logging in as user unless
// "".
func sshArgs(r *meshcentral.Route, user string) []string {
	host, port, _ := net.SplitHostPort(localAddr(r))
	args := []string{"ssh", "-p", port}
	if user != "" { // -l, not user@host: the name can't pass as an option
		args = append(args, "-l", user)
	}
	return append(append(args, hostKeyArgs(r)...), host)
}

// sftpArgs is sshArgs for OpenSSH's sftp, which has no -l and takes IPv6
// addresses in brackets.
func sftpArgs(r *meshcentral.Route, user string) []string {
	host, port, _ := net.SplitHostPort(localAddr(r))
	args := []string{"sftp", "-P", port}
	if user != "" {
		args = append(args, "-o", "User="+user)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return append(append(args, hostKeyArgs(r)...), host)
}

// hostKeyArgs stores the host key under the device, not under 127.0.0.1:port,
// which later routes to other devices reuse. A host behind the device has its
// own. The same as mcc ssh's.
func hostKeyArgs(r *meshcentral.Route) []string {
	return []string{"-o", "HostKeyAlias=" + routeKeyAlias(r)}
}

func routeKeyAlias(r *meshcentral.Route) string {
	port, usual := r.RemotePort, 22
	if i, ok := deviceIdx[r.NodeID]; ok && r.Target == "" {
		usual = cmp.Or(devices[i].Ports.SSH, 22)
	}
	if port == usual {
		port = 0
	}
	return meshcentral.HostKeyAlias(r.NodeID, r.Target, port)
}

// forgetHostKey has OpenSSH forget what it remembers under the aliases, name's.
func forgetHostKey(name string, aliases ...string) {
	confirm("Forget SSH host key", "Forget the SSH host key of "+name+"? The next connection asks to trust the new one.\n\n"+
		"Only do this if it was reinstalled or its SSH keys were changed. Otherwise someone may be intercepting the connection.", func() {
		found, err := meshcentral.ForgetHostKey(aliases...)
		switch {
		case err != nil:
			showError(err)
		case !found:
			showInfo("Forget SSH host key", "No SSH host key is remembered for "+name+".")
		default:
			logf("%s: SSH host key forgotten", name)
		}
	})
}

// sshUserValid checks an SSH route's user, "" for ssh's default. Copy
// gives the command unquoted on Windows, so no quotes, backslashes or
// spaces, and nothing ssh would read as an option or expand.
func sshUserValid(s string) error {
	if s != "" && (!sshConfigSafe(s) || strings.HasPrefix(s, "-") || strings.ContainsFunc(s, unicode.IsSpace)) {
		return errors.New("no spaces, quotes, backslashes or %, and no leading -")
	}
	return nil
}

// lastSSHUser is the user of the device's last SSH route in Recent, for
// the next one.
func lastSSHUser(nodeID string) string {
	if a := lastLogin(nodeID, func(*recentAction) bool { return true }); a != nil {
		return a.User
	}
	return ""
}

// lastLogin is the device's last route in Recent with an SSH login that
// match takes, nil for none.
func lastLogin(nodeID string, match func(*recentAction) bool) *recentAction {
	var last *recentAction
	for _, a := range recent {
		if a.Kind == "route" && a.NodeID == nodeID && asksUser(opener(a.RemotePort, a.UDP, a.App).Open) && match(a) && (last == nil || a.Last > last.Last) {
			last = a
		}
	}
	return last
}

// opens says whether the route has an Open action, a UDP route only through
// a preset with a link or a program.
func (ar *activeRoute) opens() bool { return ar.opener().Open != "none" }

// copyText is what Copy gives: the command, link or address to connect with.
func (ar *activeRoute) copyText() string {
	switch p := ar.opener(); p.Open {
	case "ssh":
		return shellLine(sshArgs(ar.route, ar.user), runtime.GOOS)
	case "sftp":
		return shellLine(sftpArgs(ar.route, ar.user), runtime.GOOS)
	case "http", "https":
		return webURL(ar.route, p.Open).String()
	case "link":
		return linkURL(ar.route, p.Scheme).String()
	}
	return localAddr(ar.route)
}

// linkURL is scheme://address:port for a route.
func linkURL(r *meshcentral.Route, scheme string) *url.URL {
	return &url.URL{Scheme: scheme, Host: localAddr(r)}
}

// webURL is the browser link for a route, http unless open is "https".
func webURL(r *meshcentral.Route, open string) *url.URL {
	if open != "https" {
		open = "http"
	}
	return linkURL(r, open)
}

// sftpURL is the sftp:// link for a route, with its user.
func sftpURL(ar *activeRoute) *url.URL {
	u := linkURL(ar.route, "sftp")
	u.Path = "/"
	if ar.user != "" {
		u.User = url.User(ar.user)
	}
	return u
}

// open runs the route's Open action: a terminal for SSH, the RDP client for
// RDP, a link or program preset's client and the browser for any other port.
func (ar *activeRoute) open() error {
	r, p := ar.route, ar.opener()
	switch p.Open {
	case "none":
		return errors.New("this route opens nothing, Copy gives its address")
	case "ssh":
		return openTerminal(sshArgs(r, ar.user))
	case "sftp":
		return openSFTP(ar)
	case "rdp":
		return openRDP(ar)
	case "link":
		return openURL(linkURL(r, p.Scheme))
	case "program":
		device := ""
		if i, ok := deviceIdx[r.NodeID]; ok {
			device = deviceName(devices[i])
		}
		return openProgram(p, programCmd(p, r, device, runtime.GOOS))
	}
	return openURL(webURL(r, p.Open))
}

// rdpURL is the rdp:// link for a route: Microsoft's clients on macOS take
// their own form, the Linux ones (Remmina, KRDC, GNOME Connections) host:port.
func rdpURL(r *meshcentral.Route, goos string) *url.URL {
	if goos == "darwin" { // url.Parse rejects the %20 in the key
		return &url.URL{Scheme: "rdp", Opaque: "//full%20address=s:" + localAddr(r)}
	}
	return &url.URL{Scheme: "rdp", Host: localAddr(r)}
}

// logWriter tags a route's tunnel output with its device name.
type logWriter string

func (w logWriter) Write(p []byte) (int, error) {
	logf("%s: %s", string(w), strings.TrimSpace(string(p)))
	return len(p), nil
}

// Lines logged since the log view was last updated, a burst (devices going
// on/offline) updates it once.
var pendingLog struct {
	sync.Mutex
	lines []string
}

const logMax = 500

// logf is safe from any goroutine, the log view keeps the last logMax lines.
func logf(format string, args ...any) {
	line := time.Now().Format("15:04:05 ") + fmt.Sprintf(format, args...)
	pendingLog.Lock()
	pendingLog.lines = append(pendingLog.lines, line)
	first := len(pendingLog.lines) == 1
	pendingLog.Unlock()
	if first {
		mainthread.Start(flushLog)
	}
}

func flushLog() {
	pendingLog.Lock()
	lines := pendingLog.lines
	pendingLog.lines = nil
	pendingLog.Unlock()
	logLines = append(logLines, lines...)
	if len(logLines) > logMax {
		logLines = slices.Clone(logLines[len(logLines)-logMax:])
	}
	for _, l := range lines {
		logView.AppendPlainText(l)
	}
}
