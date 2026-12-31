package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

// deviceField is something the line under a device's name can show. text is
// "" where the device doesn't have it.
type deviceField struct {
	key, label string
	def        bool // shown until the user picks
	text       func(d *meshcentral.Device) string
}

// deviceFields are the columns the web UI's device list offers but for its
// Router links, and the hostname. They show in this order, long ones that
// tend to be cut off later.
var deviceFields = []deviceField{
	{"host", "Hostname", true, func(d *meshcentral.Device) string { return d.Name }},
	{"user", "Logged in users", false, usersText},
	{"ip", "IP address", true, func(d *meshcentral.Device) string { return d.IP }},
	{"desc", "Description", false, func(d *meshcentral.Device) string { return d.Desc }},
	{"tags", "Tags", false, func(d *meshcentral.Device) string { return strings.Join(d.Tags, ", ") }},
	{"os", "Operating system", true, func(d *meshcentral.Device) string { return d.OS }},
	{"conn", "Connectivity", false, connText},
	{"lastseen", "Last seen", false, lastSeenText},
	{"boot", "Last boot time", false, func(d *meshcentral.Device) string { return prefixed("booted ", d.Boot) }},
	{"idle", "Idle time", false, idleText},
	{"av", "Windows antivirus", false, wscText("AV ", func(w *meshcentral.WSC) string { return w.AV })},
	{"update", "Windows Update", false, wscText("Update ", func(w *meshcentral.WSC) string { return w.Update })},
	{"firewall", "Windows firewall", false, wscText("Firewall ", func(w *meshcentral.WSC) string { return w.Firewall })},
	{"agent", "Agent type", false, func(d *meshcentral.Device) string { return d.AgentType }},
	{"agentver", "Agent version", false, func(d *meshcentral.Device) string { return d.AgentVer }},
	{"amthost", "Intel AMT hostname", false, func(d *meshcentral.Device) string { return prefixed("AMT ", d.AMTHost) }},
	{"amtstate", "Intel AMT state", false, func(d *meshcentral.Device) string { return prefixed("AMT ", d.AMTMode) }},
}

// noFields is the "deviceFields" pref with every field off, "" is the default.
const noFields = "none"

// shownFields are the keys of the fields picked, by the "deviceFields" pref.
func shownFields() []string {
	if p := pref("deviceFields"); p != "" {
		return strings.Split(p, ",")
	}
	return defaultFields()
}

func defaultFields() (keys []string) {
	for _, f := range deviceFields {
		if f.def {
			keys = append(keys, f.key)
		}
	}
	return keys
}

// showField adds a field to the device list or removes it.
func showField(key string, on bool) {
	was := shownFields()
	var keys []string
	for _, f := range deviceFields {
		if f.key == key && on || f.key != key && slices.Contains(was, f.key) {
			keys = append(keys, f.key)
		}
	}
	p := strings.Join(keys, ",")
	switch {
	case len(keys) == 0:
		p = noFields
	case slices.Equal(keys, defaultFields()):
		p = ""
	}
	setPref("deviceFields", p)
	if key == "lastseen" && on {
		loadLastSeen()
	}
	deviceTree.Viewport().Update()
}

// deviceTexts are the picked fields d has, and whether it's offline or has
// no agent.
func deviceTexts(d *meshcentral.Device) (texts []string) {
	if d.Pwr == 0 {
		texts = append(texts, "offline")
	}
	shown := shownFields()
	for _, f := range deviceFields {
		if !slices.Contains(shown, f.key) {
			continue
		}
		// On one line, a description may have several.
		if s := strings.Join(strings.Fields(f.text(d)), " "); s != "" {
			texts = append(texts, s)
		}
	}
	if d.Local {
		texts = append(texts, "no agent")
	}
	return texts
}

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// usersText is who is logged in, without their domains.
func usersText(d *meshcentral.Device) string {
	var names []string
	for _, u := range d.Users {
		name := u[strings.LastIndex(u, `\`)+1:]
		if slices.Contains(d.LockedUsers, u) {
			name += " (locked)"
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// connText is how the server reaches d, in the web UI's words.
func connText(d *meshcentral.Device) string {
	var s []string
	add := func(on bool, name string) {
		if on {
			s = append(s, name)
		}
	}
	add(d.Conn&1 != 0, "Agent")
	add(d.Conn&2 != 0, "CIRA")
	add(d.Conn&6 == 4, "AMT")
	add(d.Conn&8 != 0 || d.Local && d.Relay != "", "Relay")
	add(d.Conn&16 != 0, "MQTT")
	add(d.Local && d.Relay == "", "Local")
	return strings.Join(s, " + ")
}

// idleText leaves out offline devices, theirs is from before.
func idleText(d *meshcentral.Device) string {
	m := int(d.Idle.Minutes())
	switch {
	case d.Pwr == 0 || m == 0:
		return ""
	case m < 60:
		return fmt.Sprintf("idle %d min", m)
	case m < 24*60:
		return fmt.Sprintf("idle %d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("idle %d d %d h", m/(24*60), m/60%24)
}

// wscText is one of the Windows Security Center's states, OK or BAD as the
// web UI has them.
func wscText(prefix string, state func(*meshcentral.WSC) string) func(*meshcentral.Device) string {
	return func(d *meshcentral.Device) string {
		if d.WSC == nil || state(d.WSC) == "" {
			return ""
		}
		if state(d.WSC) == "OK" {
			return prefix + "OK"
		}
		return prefix + "BAD"
	}
}

// lastSeen is when devices last connected or disconnected, by ID. The server
// sends it apart from the list, it's only asked for while shown.
var lastSeen = map[string]time.Time{}

func lastSeenText(d *meshcentral.Device) string {
	t, ok := lastSeen[d.Id]
	if !ok || d.Pwr != 0 {
		return ""
	}
	return "last seen " + t.Local().Format("2006-01-02 15:04")
}

// loadLastSeen fetches lastSeen in the background, if it's shown.
func loadLastSeen() {
	if !connected || len(devices) == 0 || !slices.Contains(shownFields(), "lastseen") {
		return
	}
	id := session.id
	go func() {
		seen, err := meshcentral.LastSeen()
		mainthread.Start(func() {
			if !connected || id != session.id {
				return
			}
			if err != nil {
				logf("%v", err)
				return
			}
			lastSeen = seen
			deviceTree.Viewport().Update()
		})
	}()
}
