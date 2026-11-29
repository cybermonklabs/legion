package intake

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// daemonGrantAccount is the ServiceAccount whose projected token the held intake tests present to
// the hub's auth service.
const daemonGrantAccount = "system:serviceaccount:legion-example:legion-daemon"

// readDaemonGrantToken is the hub's verifier of the daemon's token in the broker's place
// (testnatscallout.Verifier): the account, issue and expiry the unsigned token names, read
// unverified, as natscred's rig reads a platform token (natscred/rig_test.go, readPlatformToken).
func readDaemonGrantToken(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false, time.Time{}, time.Time{}, errors.New("no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", false, time.Time{}, time.Time{}, fmt.Errorf("claims: %w", err)
	}
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

// daemonGrantTokenFile is a file of its own under t's temporary directory holding a token of
// daemonGrantAccount's that lives an hour, written as the kubelet writes a projected token: whole,
// to a file beside it, renamed into place.
func daemonGrantTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	next := path + ".next"
	if err := os.WriteFile(next, []byte(testnkeys.ServiceToken(daemonGrantAccount, time.Now().Add(time.Hour))+"\n"), 0o644); err != nil {
		t.Fatalf("write the token beside its file: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("rename the token into its file: %v", err)
	}
	return path
}

// daemonGrantRefusals joins the permission refusals in the daemon's log and the servers' logs.
// It excludes the delete of project's earlier consumer, which none of these daemon grants holds.
func daemonGrantRefusals(logs *lockedBuffer, project string, serverLogs ...string) string {
	earlierDelete := func(line string) bool {
		return slices.ContainsFunc(previousConsumerNames(project), func(name string) bool {
			subject := consumerDeleteSubject(name)
			return strings.Contains(line, "operation=publish subject="+subject+" ") ||
				strings.Contains(line, `Publish Violation - Subject "`+subject+`"`)
		})
	}
	var lines []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "NATS refused the daemon a permission") && !earlierDelete(line) {
			lines = append(lines, line)
		}
	}
	for _, serverLog := range serverLogs {
		for line := range strings.SplitSeq(serverLog, "\n") {
			if (strings.Contains(line, "Publish Violation") || strings.Contains(line, "Subscription Violation")) && !earlierDelete(line) {
				lines = append(lines, line)
			}
		}
	}
	return strings.Join(lines, "\n")
}
