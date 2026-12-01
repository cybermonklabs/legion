package requests

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/logtest"
)

// noLongerLeftOutLine is ProfilePermissionNoLongerLeftOutMessage's text, written out rather than
// read from the constant, as leftOutLine is: it is a text the operate page documents, so a change
// to the constant has to fail here.
const noLongerLeftOutLine = "broker: a profile's permission is no longer left out"

// askingProfile is the profiles file of APP_KEY, a github-app profile of acme and ada that asks
// for contents at write and members at read beside metadata, so a cut can leave either out.
var askingProfile = policytest.ProfilesFile(`{"name": "APP_KEY", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "write", "members": "read", "metadata": "read"}}}`)

// installationsOf is the installations object of a github-app release holding a token under each
// of logins, as GitHubApp.Mint encodes it.
func installationsOf(logins ...string) string {
	value := `{"installations": {`
	for i, login := range logins {
		if i > 0 {
			value += ", "
		}
		value += fmt.Sprintf(`%q: {"installation_id": %d, "token": "token-%s", "expires_at": "2026-12-01T13:00:00Z"}`, login, 41+i, login)
	}
	return value + "}}"
}

// newLines are the lines of capture with message past the first seen, each checked to be at level
// and to name APP_KEY and ada, as the permission each names.
func newLines(t *testing.T, capture *logtest.Recorder, message, level string, seen int) []string {
	t.Helper()
	var entries []string
	for _, line := range linesOf(capture, message)[seen:] {
		if line["level"] != level || line["name"] != "APP_KEY" || line["account"] != "ada" {
			t.Fatalf("a %q line = %v; want one at %s naming APP_KEY and ada", message, line, level)
		}
		entries = append(entries, line["permission"])
	}
	return entries
}

// TestAReleaseThatNoLongerLeavesAnEntryOutLogsThatOnce: once a release has logged an entry of a
// github-app profile's permissions as left out on an account (leftOutLine), a later release that
// mints for that account and no longer leaves the entry out writes one INFO line naming the
// profile, the account and the entry (noLongerLeftOutLine), and no left-out line; the entries it
// still leaves out stay logged. A release that minted nothing for the account, its
// secrets.Minted.Accounts naming another account alone, changes nothing of it. An entry so ended
// is logged as left out again by the next release that leaves it out. Every release's answer
// names what its own cut left out.
//
// The named revert: drop the line of an entry no longer left out, and the second release logs
// none.
func TestAReleaseThatNoLongerLeavesAnEntryOutLogsThatOnce(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	machine, enrollmentID, key, _ := newAppFixture(t)
	fixtureStore(machine).Put(requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	machine.Policy = policytest.ProfiledCurrent(t, fixtureStore(machine), askingProfile, fixtureService)
	var value string
	var accounts []string
	var leftOut map[string][]string
	machine.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub == nil {
				return secrets.Minted{}, fmt.Errorf("%w: no scope", secrets.ErrMintRefused)
			}
			return secrets.Minted{Value: value, Accounts: accounts, LeftOut: leftOut}, nil
		},
	}
	request, err := machine.Create(t.Context(), enrollmentID, signRequest(t, machine, key, "read", "APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant", request, err)
	}
	seenLeftOut, seenStopped := 0, 0
	for _, step := range []struct {
		release string
		value   string
		// accounts are the accounts the release minted for, as the minter names them.
		accounts []string
		leftOut  map[string][]string
		// started and stopped are the entries of ada the release logs as left out and as no
		// longer left out.
		started, stopped []string
	}{
		{"the first release", "token", []string{"ada"}, map[string][]string{"ada": {"contents:write", "members"}}, []string{"contents:write", "members"}, nil},
		{"a release over an installation that holds contents at write now", "token", []string{"ada"}, map[string][]string{"ada": {"members"}}, nil, []string{"contents:write"}},
		{"a release that minted for acme alone", installationsOf("acme"), []string{"acme"}, nil, nil, nil},
		{"a release over an installation on Ada that holds members now", installationsOf("Ada"), []string{"ada"}, nil, nil, []string{"members"}},
		{"a release that leaves members out again", "token", []string{"ada"}, map[string][]string{"ada": {"members"}}, []string{"members"}, nil},
	} {
		value, accounts, leftOut = step.value, step.accounts, step.leftOut
		got, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
		if err != nil || got.Values["APP_KEY"] != step.value {
			t.Fatalf("%s: Values = %v, %v; want APP_KEY's value", step.release, got.Values, err)
		}
		var answer map[string]map[string][]string
		if step.leftOut != nil {
			answer = map[string]map[string][]string{"APP_KEY": step.leftOut}
		}
		if !reflect.DeepEqual(got.GitHubLeftOut, answer) {
			t.Fatalf("%s: the answer's left-out entries = %v, want %v", step.release, got.GitHubLeftOut, answer)
		}
		if started := newLines(t, capture, leftOutLine, "WARN", seenLeftOut); !slices.Equal(started, step.started) {
			t.Fatalf("%s logged %v as left out, want %v", step.release, started, step.started)
		}
		if stopped := newLines(t, capture, noLongerLeftOutLine, "INFO", seenStopped); !slices.Equal(stopped, step.stopped) {
			t.Fatalf("%s logged %v as no longer left out, want %v", step.release, stopped, step.stopped)
		}
		seenLeftOut += len(step.started)
		seenStopped += len(step.stopped)
	}
}

// TestAReleaseThatAsksForLessThanItsProfileSaysNothingOfWhatItDidNotAsk: a read-only github_app
// field's release asks for less than its profile (narrowedServed), so a logged entry it did not
// ask for, which the profile still asks for, is no entry it stopped leaving out: it writes no
// line, and the profile's own release after it, which leaves the same entries out, writes none
// either, where the two would otherwise log the entries by turns. Once the profiles file stops
// asking for an entry, the profile's next release logs it as no longer left out.
//
// The named revert: judge a logged entry by the release's own LeftOut alone, and the read-only
// release logs both entries as no longer left out.
func TestAReleaseThatAsksForLessThanItsProfileSaysNothingOfWhatItDidNotAsk(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	local := memory.New(requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	machine := &Machine{Policy: policytest.ProfiledCurrent(t, local, askingProfile, fixtureService)}
	full := &secrets.GitHubScope{Accounts: []string{"ada"}, Permissions: map[string]string{"contents": "write", "members": "read", "metadata": "read"}, Value: githubname.ValueInstallations}
	readOnly := &secrets.GitHubScope{Accounts: []string{"ada"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueInstallations}
	both := secrets.Minted{Value: installationsOf("ada"), Accounts: []string{"ada"}, LeftOut: map[string][]string{"ada": {"contents:write", "members"}}}

	machine.noteLeftOut("APP_KEY", full, both)
	if started := newLines(t, capture, leftOutLine, "WARN", 0); !slices.Equal(started, []string{"contents:write", "members"}) {
		t.Fatalf("the profile's own release logged %v as left out, want contents:write and members", started)
	}
	machine.noteLeftOut("APP_KEY", readOnly, secrets.Minted{Value: installationsOf("ada"), Accounts: []string{"ada"}})
	machine.noteLeftOut("APP_KEY", full, both)
	if started, stopped := newLines(t, capture, leftOutLine, "WARN", 2), newLines(t, capture, noLongerLeftOutLine, "INFO", 0); len(started) != 0 || len(stopped) != 0 {
		t.Fatalf("a read-only release and the profile's own release after it logged %v as left out and %v as no longer left out, want neither", started, stopped)
	}

	machine.Policy = policytest.ProfiledCurrent(t, local, policytest.ProfilesFile(`{"name": "APP_KEY", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "write", "metadata": "read"}}}`), fixtureService)
	edited := &secrets.GitHubScope{Accounts: []string{"ada"}, Permissions: map[string]string{"contents": "write", "metadata": "read"}, Value: githubname.ValueInstallations}
	machine.noteLeftOut("APP_KEY", edited, secrets.Minted{Value: installationsOf("ada"), Accounts: []string{"ada"}, LeftOut: map[string][]string{"ada": {"contents:write"}}})
	if started, stopped := newLines(t, capture, leftOutLine, "WARN", 2), newLines(t, capture, noLongerLeftOutLine, "INFO", 0); len(started) != 0 || !slices.Equal(stopped, []string{"members"}) {
		t.Fatalf("the release after the profile stopped asking for members logged %v as left out and %v as no longer left out, want members as no longer left out alone", started, stopped)
	}
}
