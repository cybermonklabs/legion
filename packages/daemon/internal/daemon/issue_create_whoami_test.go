package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type issueCreateIdentity struct {
	Scopes  []string `json:"scopes"`
	Project string   `json:"project"`
	Session string   `json:"session"`
}

// issueCreateWhoami checks the identity printed by `dispatch api --path /api/v1/whoami` against
// the launch the daemon recorded. A missing scopes array is not evidence of an unscoped session.
func issueCreateWhoami(output, session string) (issueCreateIdentity, error) {
	var caller issueCreateIdentity
	start, end := strings.Index(output, "{"), strings.LastIndex(output, "}")
	if start < 0 || end < start {
		return caller, fmt.Errorf("the call printed no JSON object")
	}
	if err := json.Unmarshal([]byte(output[start:end+1]), &caller); err != nil {
		return caller, err
	}
	if caller.Scopes == nil {
		return caller, fmt.Errorf("the answer holds no scopes array")
	}
	if session == "" || caller.Session != session {
		return caller, fmt.Errorf("whoami named session %q, want the daemon's recorded session %q", caller.Session, session)
	}
	return caller, nil
}

func TestIssueCreateWhoamiRequiresTheRecordedSession(t *testing.T) {
	t.Parallel()
	const implementer = "01a29da0-932b-7931-9337-9677ba37f567"
	output := `{"project":"ICPROBE","scopes":[],"session":"` + implementer + `"}` + "\nEXIT=0\n"
	for _, row := range []struct {
		name, session string
		wantErr       bool
	}{
		{"architect with no registered session", "", true},
		{"architect registered under another session", "architect-session", true},
		{"implementer under its own session", implementer, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller, err := issueCreateWhoami(output, row.session)
			if caller.Project != "ICPROBE" || caller.Scopes == nil || len(caller.Scopes) != 0 || caller.Session != implementer {
				t.Fatalf("whoami decoded as %+v; want the unscoped implementer of ICPROBE", caller)
			}
			if (err != nil) != row.wantErr {
				t.Fatalf("whoami returned %v, want error: %t", err, row.wantErr)
			}
			if err != nil {
				t.Log(err)
			}
		})
	}
}
