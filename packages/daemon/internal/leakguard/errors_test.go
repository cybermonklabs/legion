package leakguard

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// The write's name and a setup failure's text are written as a refusal's lines are: the name can
// hold a remote's URL or a local path, which git hands the pre-push hook and the push's author
// chose, and a setup failure carries what git wrote on its standard error, which can quote such a
// path. An escape sequence and a byte 0x7f in the name, in the reason and in the failure beneath
// are each escaped (termsafe.Escaped); the failure beneath keeps its own line breaks, each of its
// lines escaped.
func TestAWritesNameAndASetupFailureWriteNoControlByteRaw(t *testing.T) {
	const name = "the push to /tmp/a\x1b[2Kb.git"
	written := map[string]string{
		"a refusal": (&Refusal{What: name, By: bySharedCheck, Lines: []string{"LEAK CHECK: refusing a line"}}).Error(),
		"a setup failure": (&SetupFailure{
			What: name,
			Why:  "the source ref could not be reread\x7f",
			Err:  errors.New("git for-each-ref exited 128: warning: one\nfatal: bad path 'x\x1b]0;title\x07y'"),
		}).Error(),
	}
	wants := map[string][]string{
		"a refusal": {"LEAK CHECK: refusing the push to /tmp/a\\x1b[2Kb.git: "},
		"a setup failure": {
			"LEAK CHECK SETUP ERROR: the push to /tmp/a\\x1b[2Kb.git: the source ref could not be reread\\x7f: ",
			"git for-each-ref exited 128: warning: one\nfatal: bad path 'x\\x1b]0;title\\x07y'",
		},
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

// A push to a URL rather than to a named remote has git hand its hook that URL as the remote's
// name too, so the push's name (PushName) can hold a credential, in the URL's userinfo or in its
// query; and a setup failure's reason, a failure underneath or a refusal's line can quote such a
// URL. No answer's Error(), which is what every consumer prints, holds the credential, and each
// still names the push by its URL with no credential: the authority of one with userinfo as the
// URL rule's mark (redact.URLWithCredentials), a query left out. A remote's name that is no URL
// reads as written.
func TestNoAnswerPrintsACredentialThePushsNameCarries(t *testing.T) {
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
			&SetupFailure{What: what, Why: "the source " + tc.remote + " could not be reread", Err: errors.New("fatal: unable to access '" + tc.remote + "/'")},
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

// A part of an answer that holds both a credential in a URL and a control byte is written with
// neither: the URL rule runs on the text as it is, writing the URL's userinfo as its mark, and the
// escaping after it.
func TestAnAnswerWritesNeitherACredentialNorAControlByte(t *testing.T) {
	const token = "FAKEtok3nZQ9x"
	what := PushName("https://x-access-token:" + token + "@github.com/acme/wid\x1b[2Kgets.git")
	for _, answer := range []error{
		&Refusal{What: what, By: bySharedCheck, Lines: []string{"LEAK CHECK: refusing a line"}},
		&SetupFailure{What: what, Why: "the read failed", Err: errors.New("fatal: unable to access 'https://u:" + token + "@github.com/x\x07y/'")},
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
