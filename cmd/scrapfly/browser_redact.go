package main

import (
	"os"
	"strconv"

	"github.com/spf13/cobra"
)

// redactEnv is the environment variable that turns --redact on.
const redactEnv = "SCRAPFLY_REDACT"

// An unrecognized nonempty value enables masking.
func redactRequested(flags *rootFlags) bool {
	if flags.redact {
		return true
	}
	value := os.Getenv(redactEnv)
	if value == "" {
		return false
	}
	on, err := strconv.ParseBool(value)
	return err != nil || on
}

// bindRedactFlag registers --redact on cmd.
func bindRedactFlag(cmd *cobra.Command, flags *rootFlags) {
	cmd.Flags().BoolVar(&flags.redact, "redact", false, "mask the credentials of the ws_url this command prints (also set by "+redactEnv+")")
}

// printedWSURL is wsURL as browser execute and browser status print it.
func printedWSURL(flags *rootFlags, wsURL string) string {
	if redactRequested(flags) {
		return redactWSURL(wsURL)
	}
	return wsURL
}
