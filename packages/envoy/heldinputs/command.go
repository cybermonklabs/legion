package heldinputs

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// Command implements the offline maintenance schema declaration, without opening a client.
func Command(args []string, stdout, stderr io.Writer) int {
	if !slices.Equal(args, []string{"--list-report-keys"}) {
		_, _ = fmt.Fprintln(stderr, "usage: envoy-infra maintenance --list-report-keys")
		return 2
	}
	if err := json.NewEncoder(stdout).Encode(ReportKeys()); err != nil {
		_, _ = fmt.Fprintln(stderr, "maintenance: cannot write report declaration")
		return 1
	}
	return 0
}
