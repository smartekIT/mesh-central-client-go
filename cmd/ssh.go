package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

var sshCmd = &cobra.Command{
	Use:   "ssh [user][@target]",
	Short: "Shortcut to ssh into a node",
	Long: `Opens SSH connection with the OpenSSH Client to a node via the local proxy.

A device without an agent ("Local devices" groups) is reached by the server's
own SSH client instead, with the login the server keeps for you or one it asks
for. --save has the server keep it. Ctrl-] ends that session.`,
	Run: func(cmd *cobra.Command, args []string) {

		user := "root"
		givenUser := ""
		target := ""

		if len(args) == 1 {
			// parse user@target
			parts := strings.Split(args[0], "@")
			if parts[0] != "" {
				user, givenUser = parts[0], parts[0]
			}
			if len(parts) == 2 {
				target = parts[1]
			}
		}

		remoteport, _ := cmd.Flags().GetInt("port")

		nodeID, _ := cmd.Flags().GetString("nodeid")
		debug, _ := cmd.Flags().GetBool("debug")
		proxyMode, _ := cmd.Flags().GetBool("proxy")
		insecure, _ := cmd.Flags().GetBool("insecure")
		newKey, _ := cmd.Flags().GetBool("new-host-key")

		device := resolveDevice(nodeID, insecure, debug)
		if device.Local {
			keyFile, _ := cmd.Flags().GetString("key")
			save, _ := cmd.Flags().GetBool("save")
			switch {
			case proxyMode || target != "":
				fmt.Fprintln(os.Stderr, "This device has no agent: the server logs in to it itself, so --proxy and @target aren't available.")
				os.Exit(1)
			case newKey:
				fmt.Fprintln(os.Stderr, "This device has no agent: the server logs in to it itself, --new-host-key is ignored.")
			case cmd.Flags().Changed("port"):
				fmt.Fprintln(os.Stderr, "This device has no agent: the server uses the SSH port set on the device in the web UI, -p is ignored.")
			}
			err := meshcentral.StartWebSSH(meshcentral.WebSSH{
				NodeID:   device.Id,
				AskLogin: givenUser != "" || keyFile != "" || save,
				Login:    promptSSHLogin(givenUser, keyFile, save),
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "\r\n%v\r\n", err)
				os.Exit(1)
			}
			return
		}

		need(device, meshcentral.FeatRoute, "SSH")

		aliasPort := 0 // the one the user picked
		if cmd.Flags().Changed("port") {
			aliasPort = remoteport
		}
		if device.Ports.SSH != 0 && target == "" && !cmd.Flags().Changed("port") {
			remoteport = device.Ports.SSH
		}
		route := meshcentral.Route{
			NodeID:     device.Id,
			Target:     target,
			RemotePort: remoteport,
		}

		if proxyMode {
			// Proxy mode: pipe stdin/stdout directly through WebSocket
			meshcentral.StartProxyRouter(&route)
		} else {
			// Interactive mode: start proxy on a random local port and launch SSH client
			if err := route.Start(); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
			alias := meshcentral.HostKeyAlias(device.Id, target, aliasPort)
			if newKey {
				if found, err := meshcentral.ForgetHostKey(alias); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				} else if !found {
					fmt.Println("No SSH host key was remembered for it.")
				}
			}
			sshPort := route.LocalPort
			fmt.Printf("SSH into %s:%d via 127.0.0.1:%d\n", target, remoteport, sshPort)
			sshCmd := exec.Command("ssh", "-o", "ServerAliveInterval=60",
				"-o", "ServerAliveCountMax=3",
				// The device's key is remembered under its node ID, the
				// server relays the connection and could answer itself.
				"-o", "StrictHostKeyChecking=accept-new",
				"-o", "HostKeyAlias="+alias,
				fmt.Sprintf("-p%d", sshPort), fmt.Sprintf("%s@127.0.0.1", user),
			)
			sshCmd.Stdout = os.Stdout
			changed := &watcher{want: "HOST IDENTIFICATION HAS CHANGED"}
			sshCmd.Stderr = io.MultiWriter(os.Stderr, changed)
			sshCmd.WaitDelay = time.Second // a ControlPersist master keeps stderr open
			sshCmd.Stdin = os.Stdin
			err := sshCmd.Run()
			if changed.seen {
				fmt.Fprintln(os.Stderr, "\nThe SSH host key has changed. That's expected if the device was reinstalled or its SSH keys were replaced.\nOtherwise someone may be intercepting the connection.\nTo accept the new key, run the same command again with --new-host-key.")
			} else if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
				fmt.Printf("Unable to start SSH client: %v\n", err)
			}
		}
	},
}

// watcher passes nothing on, it says whether want was written.
type watcher struct {
	want, tail string
	seen       bool
}

func (w *watcher) Write(p []byte) (int, error) {
	s := w.tail + string(p)
	w.seen = w.seen || strings.Contains(s, w.want)
	w.tail = s[max(0, len(s)-len(w.want)):]
	return len(p), nil
}

// promptSSHLogin asks on the terminal for the login the server's SSH client
// uses: user if not given, and the password, or keyFile's passphrase.
func promptSSHLogin(user, keyFile string, save bool) func(meshcentral.SSHPrompt) (meshcentral.SSHLogin, bool) {
	return func(p meshcentral.SSHPrompt) (meshcentral.SSHLogin, bool) {
		if p.Passphrase {
			pass, ok := readSecret("Passphrase of the key the server keeps: ")
			return meshcentral.SSHLogin{Password: pass}, ok
		}
		l := meshcentral.SSHLogin{User: user, Save: save}
		if l.User == "" {
			fmt.Fprint(os.Stderr, "SSH user: ")
			if l.User = readLine(); l.User == "" {
				return l, false
			}
		}
		ok := false
		if keyFile != "" {
			key, err := os.ReadFile(keyFile)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return l, false
			}
			l.Key = string(key)
			l.Password, ok = readSecret("Key passphrase (empty for none): ")
		} else {
			l.Password, ok = readSecret(l.User + "'s password: ")
		}
		return l, ok
	}
}

// readLine reads a line of the terminal a byte at a time, leaving what
// follows it for the session.
func readLine() string {
	var b []byte
	c := make([]byte, 1)
	for {
		if n, err := os.Stdin.Read(c); n == 0 || err != nil || c[0] == '\n' {
			return strings.TrimSpace(string(b))
		}
		b = append(b, c[0])
	}
}

func readSecret(prompt string) (string, bool) {
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err == nil
}

func init() {
	rootCmd.AddCommand(sshCmd)

	sshCmd.Flags().StringP("nodeid", "i", "", "Mesh Central Node ID")
	sshCmd.Flags().IntP("port", "p", 22, "Define the remote ssh port, by default the one set on the device in the web UI")
	sshCmd.Flags().BoolP("insecure", "k", false, "Skip TLS certificate verification (insecure, for testing only)")
	sshCmd.Flags().BoolP("debug", "", false, "Enable debug logging")
	sshCmd.Flags().BoolP("proxy", "", false, "Proxy mode for SSH ProxyCommand")
	sshCmd.Flags().Bool("new-host-key", false, "Forget the device's old SSH host key and accept its new one, after a reinstall")
	sshCmd.MarkFlagsMutuallyExclusive("proxy", "new-host-key")
	sshCmd.Flags().String("key", "", "Device without an agent: log in with this private key file")
	sshCmd.Flags().Bool("save", false, "Device without an agent: the server keeps the login for your next sessions")
}
