package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

var renameCmd = &cobra.Command{
	Use:   "rename <new name>",
	Short: "Rename a node on the server",
	Long: `Changes the name the server shows for a node to everyone, its hostname stays. It needs the Manage Device Group Computers right.
In a group that syncs names with hostnames the server would undo it, so it's refused, unless the group allows other names until the node reconnects.`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		name := strings.TrimSpace(args[0])
		if name == "" || utf8.RuneCountInString(name) > meshcentral.MaxDeviceName {
			fmt.Fprintf(os.Stderr, "The name must have 1 to %d characters\n", meshcentral.MaxDeviceName)
			os.Exit(1)
		}
		nodeID, _ := cmd.Flags().GetString("nodeid")
		debug, _ := cmd.Flags().GetBool("debug")
		insecure, _ := cmd.Flags().GetBool("insecure")

		d := resolveDevice(nodeID, insecure, debug)
		g := meshcentral.GroupOf(d)
		err := errors.New("the group " + g.Name + " keeps names the same as hostnames, the new one would be lost when the node reconnects")
		if !g.NameSync || g.NameOverride {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err = meshcentral.RenameDevice(ctx, d.Id, name)
			cancel()
		}
		meshcentral.StopSocket()
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("the server didn't answer")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Rename:", err)
			os.Exit(1)
		}
		if g.NameSync {
			fmt.Fprintln(os.Stderr, "Note: the hostname replaces the name when the node reconnects.")
		}
		fmt.Printf("Renamed %s to %s\n", d.Id, name)
	},
}

func init() {
	rootCmd.AddCommand(renameCmd)

	renameCmd.Flags().StringP("nodeid", "i", "", "Mesh Central Node ID")
	renameCmd.Flags().BoolP("insecure", "k", false, "Skip TLS certificate verification (insecure, for testing only)")
	renameCmd.Flags().BoolP("debug", "", false, "Enable debug logging")
}
