package leakguard

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func TestAWritesNameAndASetupFailureWriteNoControlByteRaw(t *testing.T) {
	t.Parallel()
	const name = "the push to /tmp/a\x1b[2Kb.git"
	written := map[string]string{
		"a refusal": (&Refusal{What: name, By: byRules, Lines: []string{"notes.md: " + leakguardtest.RulesHostClass}}).Error(),
		"a setup failure": (&SetupFailure{
			What: name,
			Why:  "the push's commits could not be read\x7f",
			Err:  errors.New("git diff-tree exited 128: warning: one\nfatal: bad path 'x\x1b]0;title\x07y'"),
		}).Error(),
		"a not-found answer": (&NotFound{What: name, Repo: "invented-org/invented-repo"}).Error(),
	}
	wants := map[string][]string{
		"a refusal": {"LEAK CHECK: refusing the push to /tmp/a\\x1b[2Kb.git: "},
		"a setup failure": {
			"LEAK CHECK SETUP ERROR: the push to /tmp/a\\x1b[2Kb.git: the push's commits could not be read\\x7f: ",
			"git diff-tree exited 128: warning: one\nfatal: bad path 'x\\x1b]0;title\\x07y'",
		},
		"a not-found answer": {"the push to /tmp/a\\x1b[2Kb.git: GitHub answers 404 for "},
	}
	for kind, text := range written {
		for _, want := range wants[kind] {
			if !strings.Contains(text, want) {
				t.Errorf("%s is %q, want it to hold %q", kind, text, want)
			}
		}
		for _, r := range text {
			if r != '\n' && !unicode.IsPrint(r) {
				t.Errorf("%s writes %U raw: %q", kind, r, text)
			}
		}
	}
}

func TestNoAnswerPrintsACredentialThePushsNameCarries(t *testing.T) {
	t.Parallel()
	const token = "FAKEtok3nZQ9x"
	for _, tc := range []struct {
		name, remote, shown string
	}{
		{name: "in the userinfo", remote: "https://x-access-token:" + token + "@github.com/acme/widgets.git", shown: "the push to https://" + redact.URLWithCredentials + "/acme/widgets.git"},
		{name: "as the userinfo, with no password", remote: "https://" + token + "@github.com/acme/widgets.git", shown: "the push to https://" + redact.URLWithCredentials + "/acme/widgets.git"},
		{name: "in the query", remote: "https://github.com/acme/widgets.git?access_token=" + token, shown: "the push to https://github.com/acme/widgets.git"},
		{name: "a remote's name", remote: "origin", shown: "the push to origin"},
	} {
		what := PushName(tc.remote)
		for _, answer := range []error{
			&Refusal{What: what, By: bySharedCheck, Lines: []string{"the remote " + tc.remote + " refused"}},
			&SetupFailure{What: what, Why: "--body-file " + tc.remote + " could not be read", Err: errors.New("fatal: unable to access '" + tc.remote + "/'")},
			&NotFound{What: what, Repo: "acme/widgets"},
		} {
			t.Run(tc.name+": "+fmt.Sprintf("%T", answer), func(t *testing.T) {
				printed := answer.Error()
				if strings.Contains(printed, token) {
					t.Errorf("Error() holds the token: %s", strings.ReplaceAll(printed, token, "<the token>"))
				}
				if !strings.Contains(printed, tc.shown+": ") {
					t.Errorf("Error() = %q, want it to name %q and then its colon", strings.ReplaceAll(printed, token, "<the token>"), tc.shown)
				}
			})
		}
	}
}

func TestAnAnswerWritesNeitherACredentialNorAControlByte(t *testing.T) {
	t.Parallel()
	const token = "FAKEtok3nZQ9x"
	what := PushName("https://x-access-token:" + token + "@github.com/acme/wid\x1b[2Kgets.git")
	for _, answer := range []error{
		&Refusal{What: what, By: byRules, Lines: []string{"notes.md: " + leakguardtest.RulesHostClass}},
		&SetupFailure{What: what, Why: "the read failed", Err: errors.New("fatal: unable to access 'https://u:" + token + "@github.com/x\x07y/'")},
		&NotFound{What: what, Repo: "acme/widgets"},
	} {
		t.Run(fmt.Sprintf("%T", answer), func(t *testing.T) {
			printed := answer.Error()
			if strings.Contains(printed, token) {
				t.Errorf("Error() holds the token: %s", strings.ReplaceAll(printed, token, "<the token>"))
			}
			if want := "the push to https://" + redact.URLWithCredentials + "/acme/wid\\x1b[2Kgets.git: "; !strings.Contains(printed, want) {
				t.Errorf("Error() = %q, want the push named by its URL, its userinfo the mark and its control byte escaped", strings.ReplaceAll(printed, token, "<the token>"))
			}
			for _, r := range printed {
				if r != '\n' && !unicode.IsPrint(r) {
					t.Errorf("Error() writes %U raw", r)
				}
			}
		})
	}
}
