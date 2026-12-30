package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/pterm/pterm"
	"github.com/spf13/cobra"

	"github.com/smartekIT/mesh-central-client-go/internal/config"
	"github.com/smartekIT/mesh-central-client-go/internal/meshcentral"
)

var passwordCmd = &cobra.Command{
	Use:   "password",
	Short: "Protect the saved logins with an app password",
	Long: `Sets or changes the app password, which encrypts the saved logins in the
system keyring. The desktop app asks for it when it opens, mcc each time it
logs in. It can't be recovered: --forget deletes the saved logins with it.`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if forget, _ := cmd.Flags().GetBool("forget"); forget {
			ok, _ := pterm.DefaultInteractiveConfirm.Show("Delete the saved logins of every profile, and the app password?")
			if !ok {
				return
			}
			pExit("Failed to delete the saved logins:", config.ForgetLogins())
			pterm.Info.Println("Deleted the saved logins, the profiles are still there")
			return
		}
		set, err := config.HasAppPassword()
		pExit("Failed to read the system keyring:", err)
		remove, _ := cmd.Flags().GetBool("remove")
		if remove && !set {
			pterm.Info.Println("There is no app password")
			return
		}
		ask := func(prompt string) string {
			s, err := meshcentral.ReadConsoleSecret(prompt)
			pExit("Failed to read the password:", err)
			return s
		}
		current := ""
		if set {
			current = ask("Current app password: ")
		}
		if remove {
			pExit("Failed to remove the app password:", config.RemoveAppPassword(current))
			pterm.Info.Println("Removed the app password")
			return
		}
		pterm.Info.Println(config.PasswordTips)
		password := ask("New app password: ")
		if strength, text := config.PasswordStrength(password); strength == config.Weak {
			pterm.Warning.Println("Strength: " + text + ". Ctrl+C to stop and choose another.")
		} else if strength != config.NoPassword {
			pterm.Info.Println("Strength: " + text)
		}
		if ask("Repeat it: ") != password {
			pExit("Failed to set the app password:", errors.New("the passwords don't match"))
		}
		if err := config.SetAppPassword(current, password); errors.Is(err, config.ErrUnfinished) {
			pterm.Warning.Println(err)
			return
		} else {
			pExit("Failed to set the app password:", err)
		}
		pterm.Info.Println("Set the app password")
	},
}

func init() {
	rootCmd.AddCommand(passwordCmd)
	passwordCmd.Flags().Bool("remove", false, "Remove the app password, the saved logins stay")
	passwordCmd.Flags().Bool("forget", false, "Delete the saved logins and the app password, for a forgotten one")
	passwordCmd.MarkFlagsMutuallyExclusive("remove", "forget")
}

// askAppPassword unlocks the saved logins, or exits: going on without them
// would try to log in with an empty password. Errors go to stderr since
// stdout is the SSH stream in proxy mode.
func askAppPassword() error {
	var err error
	for range 3 {
		var password string
		if password, err = meshcentral.ReadConsoleSecret("App password: "); err != nil {
			err = fmt.Errorf("the saved logins need the app password, but there's no terminal to ask on: %w", err)
			break
		}
		if err = config.Unlock(password); err == nil {
			if err := config.SealLeftovers(); err != nil {
				fmt.Fprintln(os.Stderr, "Warning:", err)
			}
			return nil
		} else if !errors.Is(err, config.ErrWrongPassword) {
			break
		}
		fmt.Fprintln(os.Stderr, "Wrong app password.")
	}
	if !errors.Is(err, config.ErrWrongPassword) {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(1)
	return err
}
