// packages/envoy/cmd/cipher/airlock_vars_test.go
//
// The run form's variables after the release: each name the release hands over goes in the
// variables its name and its kind give it (releasedVariables), the command inherits no variable
// the release fills or names, and a release the rule cannot carry out exits 2 before any file is
// written or any command starts. Most rows run the built agent-secrets against the stand-in Cipher
// of airlock_run_test.go, which answers with what real brokers answered (testdata/broker-answers),
// and read the command's environment from `env`, one entry per line. The rows of the trust bundle
// run in this process, since the system store they change is a variable of this process. Nothing
// here holds a credential: a placeholder stands for one, and every capture is sanitized. A value
// the command holds that the release did not set is the test process's own and is never printed
// (shownChildValue).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// fillLine is the refusal of two names whose release puts both in variable.
func fillLine(first, second, variable string) string {
	return "agent-secrets: " + first + " and " + second + " both fill the variable " + variable + "; nothing was run\n"
}

// releasedKindLine is the refusal of two names behind the proxy whose entries name one set of
// variables, the first entry's variables, so that they are two secrets of one kind.
func releasedKindLine(first, second string, variables ...string) string {
	return "agent-secrets: " + first + " and " + second + " are two secrets of one kind, since the release names one set of variables for both (" +
		strings.Join(variables, ", ") + "), and a run takes one secret of a kind, whatever its variable; nothing was run\n"
}

// releasedSeveralLine is the refusal of word, NAME=VARIABLE, whose entry names variables, more
// than one.
func releasedSeveralLine(word, name string, variables ...string) string {
	return fmt.Sprintf("agent-secrets: %s: the release names %d variables for %s (%s), and =VARIABLE takes the place of a kind's one variable; nothing was run\n",
		word, len(variables), name, strings.Join(variables, ", "))
}

// awsVariableLine is the refusal of word, NAME=VARIABLE, for name, an AWS key pair.
func awsVariableLine(word, name string) string {
	return "agent-secrets: " + word + ": " + name + " is an AWS key pair, which goes in AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN from its own slots, so it takes no =VARIABLE; nothing was run\n"
}

// runSetsLine is the refusal of name, which would go in variable, one the run sets for the proxy.
func runSetsLine(name, variable string) string {
	return "agent-secrets: " + name + " would go in the variable " + variable + ", which the run sets itself for the airlock's proxy; nothing was run\n"
}

// sessionKeepsLine is the refusal of name, whose release would change variable, one of
// sessionIdentityVars the parent holds.
func sessionKeepsLine(name, variable string) string {
	return "agent-secrets: " + name + " would change the variable " + variable + ", which the command keeps as this session's own; nothing was run\n"
}

// gitSetsLine is the refusal of name, which would go in variable, one the run sets itself for git
// (gitProxyPairs): GIT_CONFIG_COUNT, or a pair below the count the run gives git.
func gitSetsLine(name, variable string) string {
	return "agent-secrets: " + name + " would go in the variable " + variable + ", which the run sets itself for git; nothing was run\n"
}

// gitKeepsLine is the refusal of name, whose release would change variable, a setting of git's
// the command keeps as the parent holds it: an inherited pair below the inherited count, any
// inherited GIT_CONFIG_* under a count git refuses, and GIT_CONFIG_PARAMETERS.
func gitKeepsLine(name, variable string) string {
	return "agent-secrets: " + name + " would change the variable " + variable + ", which the command keeps as git's own configuration; nothing was run\n"
}

// helperVariableLine is the refusal of name, whose release would fill or take away
// CIPHER_GIT_PLACEHOLDER, the variable the run writes itself for git's credential helper.
func helperVariableLine(name string) string {
	return "agent-secrets: " + name + " would change the variable CIPHER_GIT_PLACEHOLDER, which the run writes itself for git's credential helper; nothing was run\n"
}

// grantVariableLine is the refusal of name, whose release would fill or take away variable, one
// the run writes itself with what holds says: its grant's id or its grant's end.
func grantVariableLine(name, variable, holds string) string {
	return "agent-secrets: " + name + " would change the variable " + variable + ", which the run writes itself with " + holds + "; nothing was run\n"
}

// bundleClashText is the refusal of name, which would go in variable, one the trust bundle is
// named in, as prepareProxyTrustForCommand answers it.
func bundleClashText(name, variable string) string {
	return name + " would go in the variable " + variable + ", which the run points at the trust bundle it writes"
}

// servedRelease is the release s answers, as the client decodes it, for a row that calls the
// variable rule in this process.
func (s *cipherStandIn) servedRelease(t *testing.T) GrantValues {
	t.Helper()
	s.mu.Lock()
	body := s.release
	s.mu.Unlock()
	var values GrantValues
	if err := json.Unmarshal(body, &values); err != nil {
		t.Fatalf("decode the stand-in's release: %v", err)
	}
	return values
}

// requireNoValue fails t if any variable of child holds one of values, each a value the test
// itself put in the parent's environment.
func requireNoValue(t *testing.T, child []string, values ...string) {
	t.Helper()
	for _, value := range values {
		if keys := keysHolding(child, value); len(keys) != 0 {
			t.Errorf("the command's %s hold the parent's value %q, want it in no variable", strings.Join(keys, ", "), value)
		}
	}
}

// requireHeldBy fails t unless the variables of child that hold value are exactly keys.
func requireHeldBy(t *testing.T, child []string, value string, keys ...string) {
	t.Helper()
	want := slices.Sorted(slices.Values(keys))
	if got := keysHolding(child, value); !slices.Equal(got, want) {
		t.Errorf("the variables holding %s are %q, want %q", shownChildValue(value), got, want)
	}
}

// requireSigned fails t unless s took one POST /v1/requests, which signed exactly names.
func requireSigned(t *testing.T, s *cipherStandIn, names ...string) {
	t.Helper()
	if got := s.signedNames(); len(got) != 1 || !slices.Equal(got[0], names) {
		t.Errorf("the stand-in verified the signed names %q, want one request that signs %q", got, names)
	}
}

// grantExpires is what the expires file of the one grant directory under the airlock root of
// runtime holds.
func grantExpires(t *testing.T, runtime string) string {
	t.Helper()
	root := filepath.Join(runtime, "agent-secrets", "airlock")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read the airlock root %s: %v", root, err)
	}
	var dirs []string
	for _, entry := range entries {
		if _, grant := proxyTrustDirGrant(entry.Name()); grant {
			dirs = append(dirs, entry.Name())
		}
	}
	if len(dirs) != 1 {
		t.Fatalf("the airlock root %s holds the grant directories %q, want one", root, dirs)
	}
	expires, err := os.ReadFile(filepath.Join(root, dirs[0], "expires"))
	if err != nil {
		t.Fatalf("read the expires file of %s: %v", dirs[0], err)
	}
	return string(expires)
}

// TestAPlaceholderGoesInItsKindsVariablesAndItsOwnName: a name behind the proxy puts its
// placeholder in each variable its entry names and, where the name is a shell name, in the
// variable of its own name. A dotted name gets no variable of its own name, and the command
// inherits none of that name either; a dotted name of a kind that declares no variable fills
// none. A name whose entry's value is a document, as an Azure login is, fills its own variable
// with the whole document.
func TestAPlaceholderGoesInItsKindsVariablesAndItsOwnName(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	t.Run("UTEST fills U_TOKEN, U_KEY and UTEST", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-two-variables.json", map[string]string{"UTEST": "AIRLOCK_UTEST_TOKEN"})
		child := s.requireChild(t, binary, keyDir, nil, "UTEST")
		for _, key := range []string{"U_TOKEN", "U_KEY", "UTEST"} {
			requireChildValue(t, child, key, capturePlaceholder(1))
		}
	})
	t.Run("utest.owner fills U_TOKEN and U_KEY and no variable of its own name", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-two-variable-kind.json", http.StatusOK)
		s.answerReleaseCapture(t, "release-two-variables.json", map[string]string{"utest.owner": "AIRLOCK_UTEST_TOKEN"})
		child := s.requireChild(t, binary, keyDir, []string{"utest.owner=old"}, "utest.owner")
		requireHeldBy(t, child, capturePlaceholder(1), "U_TOKEN", "U_KEY")
		requireNoChildKey(t, child, "utest.owner")
	})
	t.Run("novars.owner, of a kind of no variable, fills none", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerKinds(t, SettingsKind{Name: "novars", Variables: []string{}})
		s.answerReleaseCapture(t, "release-empty-variables.json", map[string]string{"novars.owner": "AIRLOCK_DEMO_TOKEN"})
		child := s.requireChild(t, binary, keyDir, nil, "novars.owner")
		requireHeldBy(t, child, capturePlaceholder(4))
		requireNoChildKey(t, child, "novars.owner")
	})
	t.Run("AZLOGIN fills its own variable with the whole login document", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		captures := s.answerReleaseCapture(t, "release-azure-login.json", map[string]string{"AZLOGIN": "AIRLOCK_AZURE_LOGIN"})
		entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_AZURE_LOGIN"})
		if entry.Value == entry.Slots["azure-federated"] {
			t.Fatalf("the captured login's value is its slot's placeholder alone, so the row cannot tell the document from it")
		}
		child := s.requireChild(t, binary, keyDir, nil, "AZLOGIN")
		requireChildValue(t, child, "AZLOGIN", entry.Value)
	})
}

// TestAnAWSPairFillsItsThreeVariablesWhateverItsKind: an AWS key pair behind the proxy fills
// AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and, where it has the slot, AWS_SESSION_TOKEN from its
// slots, whatever variables its entry names, and the command inherits none of the three; the
// variable of its own name holds the entry's whole value, and each other variable the entry names
// does too. A pair named as one of the three fills it from the slot where it has one, and with
// its value where it has none. A pair with no session slot leaves AWS_SESSION_TOKEN unset, unless
// another name fills it. =VARIABLE is refused for a pair.
func TestAnAWSPairFillsItsThreeVariablesWhateverItsKind(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	const (
		staleKeyID   = "AKIAFAKEINHERITED"
		staleSecret  = "stale-secret-inherited"
		staleSession = "stale-session-inherited"
	)
	stale := []string{"AWS_ACCESS_KEY_ID=" + staleKeyID, "AWS_SECRET_ACCESS_KEY=" + staleSecret, "AWS_SESSION_TOKEN=" + staleSession}
	awsVariables := []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}
	// requireSlots fails t unless child holds each of the pair's two or three slot placeholders,
	// each distinct, once in its own variable, and no stale value; a pair of two slots leaves
	// AWS_SESSION_TOKEN to want, which is "" for none.
	requireSlots := func(t *testing.T, child []string, entry AirlockName, session string) {
		t.Helper()
		id, secret := entry.Slots[slotAWSAccessKeyID], entry.Slots[slotAWSSecretAccessKey]
		if id == "" || secret == "" || id == secret || session == id || session == secret {
			t.Fatalf("the served pair's slots are not distinct placeholders")
		}
		requireChildValue(t, child, "AWS_ACCESS_KEY_ID", id)
		requireChildValue(t, child, "AWS_SECRET_ACCESS_KEY", secret)
		if session == "" {
			requireNoChildKey(t, child, "AWS_SESSION_TOKEN")
		} else {
			requireChildValue(t, child, "AWS_SESSION_TOKEN", session)
		}
		requireNoValue(t, child, staleKeyID, staleSecret, staleSession)
	}
	for _, row := range []struct {
		name  string
		entry releaseEntry
		more  string // a variable of the entry beside the three, which holds its value
	}{
		{name: "an entry with no variables member", entry: releaseEntry{from: "AIRLOCK_AWS_KEY", noVariables: true}},
		{name: "an entry whose variables are []", entry: releaseEntry{from: "AIRLOCK_AWS_KEY"}},
		{name: "an entry that names the three", entry: releaseEntry{from: "AIRLOCK_AWS_KEY", variables: awsVariables}},
		{name: "an entry that names the three and U_AWS", entry: releaseEntry{from: "AIRLOCK_AWS_KEY", variables: append(slices.Clone(awsVariables), "U_AWS")}, more: "U_AWS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			captures := s.answerRelease(t, "release-empty-variables.json", map[string]releaseEntry{"AIRLOCK_AWS_PROBE": row.entry})
			entry := captures.servedEntry(t, row.entry)
			child := s.requireChild(t, binary, keyDir, stale, "AIRLOCK_AWS_PROBE")
			requireSlots(t, child, entry, entry.Slots[slotAWSSessionToken])
			requireChildValue(t, child, "AIRLOCK_AWS_PROBE", entry.Value)
			if row.more != "" {
				requireChildValue(t, child, row.more, entry.Value)
			}
		})
	}
	t.Run("AIRLOCK_AWS_PROBE=X is refused", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-empty-variables.json", map[string]string{"AIRLOCK_AWS_PROBE": "AIRLOCK_AWS_KEY"})
		requireRefusedAfterTheRelease(t, s, binary, keyDir, stale, awsVariableLine("AIRLOCK_AWS_PROBE=X", "AIRLOCK_AWS_PROBE"), "AIRLOCK_AWS_PROBE=X")
	})
	t.Run("a pair named AWS_ACCESS_KEY_ID fills it from its slot", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		captures := s.answerReleaseCapture(t, "release-empty-variables.json", map[string]string{"AWS_ACCESS_KEY_ID": "AIRLOCK_AWS_KEY"})
		entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_AWS_KEY"})
		child := s.requireChild(t, binary, keyDir, stale, "AWS_ACCESS_KEY_ID")
		requireSlots(t, child, entry, entry.Slots[slotAWSSessionToken])
	})
	t.Run("a pair of two slots named AWS_SESSION_TOKEN fills it with its value", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		captures := s.answerReleaseCapture(t, "release-aws-no-session.json", map[string]string{"AWS_SESSION_TOKEN": "AIRLOCK_AWS_TWO_SLOTS"})
		entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_AWS_TWO_SLOTS"})
		child := s.requireChild(t, binary, keyDir, stale, "AWS_SESSION_TOKEN")
		requireSlots(t, child, entry, entry.Value)
	})
	t.Run("a pair of two slots leaves AWS_SESSION_TOKEN unset", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		captures := s.answerReleaseCapture(t, "release-aws-no-session.json", map[string]string{"AIRLOCK_AWS_PROBE": "AIRLOCK_AWS_TWO_SLOTS"})
		entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_AWS_TWO_SLOTS"})
		child := s.requireChild(t, binary, keyDir, stale, "AIRLOCK_AWS_PROBE")
		requireSlots(t, child, entry, "")
		requireChildValue(t, child, "AIRLOCK_AWS_PROBE", entry.Value)
	})
	t.Run("a pair of two slots beside SESSIONTOK, whose kind declares AWS_SESSION_TOKEN", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		sessionTok := releaseEntry{file: "release-variables.json", from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"AWS_SESSION_TOKEN"}, shift: 10}
		captures := s.answerRelease(t, "release-aws-no-session.json", map[string]releaseEntry{
			"AIRLOCK_AWS_PROBE": {from: "AIRLOCK_AWS_TWO_SLOTS"},
			"SESSIONTOK":        sessionTok,
		})
		entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_AWS_TWO_SLOTS"})
		placeholder := captures.servedEntry(t, sessionTok).Value
		child := s.requireChild(t, binary, keyDir, stale, "AIRLOCK_AWS_PROBE", "SESSIONTOK")
		requireSlots(t, child, entry, placeholder)
		requireChildValue(t, child, "AIRLOCK_AWS_PROBE", entry.Value)
	})
	t.Run("a pair of two slots whose entry names the three leaves AWS_SESSION_TOKEN unset", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		named := releaseEntry{from: "AIRLOCK_AWS_TWO_SLOTS", variables: awsVariables}
		captures := s.answerRelease(t, "release-aws-no-session.json", map[string]releaseEntry{"AIRLOCK_AWS_PROBE": named})
		entry := captures.servedEntry(t, named)
		child := s.requireChild(t, binary, keyDir, stale, "AIRLOCK_AWS_PROBE")
		requireSlots(t, child, entry, "")
		requireChildValue(t, child, "AIRLOCK_AWS_PROBE", entry.Value)
	})
}

// TestTheChildInheritsNoValueOfAGrantedVariable: the command inherits no variable named as a
// granted name, whatever its form, none its entry names, none of an AWS pair's three and no
// VARIABLE of a name: each holds the release's own placeholder or is not there at all, and an
// inherited variable the release does not name stays. The control: a kind that does not declare
// GH_TOKEN leaves the parent's GH_TOKEN as it was.
func TestTheChildInheritsNoValueOfAGrantedVariable(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	const inherited, inherited2 = "ghs_FAKE-inherited", "ghs_FAKE-inherited-2"
	parent := []string{"GH_TOKEN=" + inherited, "GITHUB_READ=" + inherited2, "UNRELATED=keep"}
	t.Run("GITHUB_READ of a kind of GH_TOKEN and GITHUB_TOKEN", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-two-variables.json", map[string]releaseEntry{
			"GITHUB_READ": {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}},
		})
		child := s.requireChild(t, binary, keyDir, parent, "GITHUB_READ")
		for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GITHUB_READ"} {
			requireChildValue(t, child, key, capturePlaceholder(1))
		}
		requireNoValue(t, child, inherited, inherited2)
	})
	t.Run("GITHUB_READ=OTHER of a kind of GH_TOKEN", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-two-variables.json", map[string]releaseEntry{
			"GITHUB_READ": {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"GH_TOKEN"}},
		})
		child := s.requireChild(t, binary, keyDir, parent, "GITHUB_READ=OTHER")
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
		requireNoChildKey(t, child, "GH_TOKEN")
		requireNoChildKey(t, child, "GITHUB_READ")
		requireChildValue(t, child, "UNRELATED", "keep")
	})
	t.Run("four names, each in its own variables", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerKinds(t, SettingsKind{Name: "utwo", Variables: []string{"U_TWO"}})
		served := map[string]releaseEntry{
			"GITHUB_READ": {from: "AIRLOCK_DEMO_TOKEN", variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}, shift: 10},
			"UONE":        {from: "AIRLOCK_DEMO_TOKEN", variables: []string{"U_ONE"}, shift: 20},
			"utwo.owner":  {from: "AIRLOCK_DEMO_TOKEN", variables: []string{"U_TWO"}, shift: 30},
			"AWSPAIR":     {from: "AIRLOCK_AWS_KEY"},
		}
		captures := s.answerRelease(t, "release-empty-variables.json", served)
		var staleParent, staleValues []string
		for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GITHUB_READ", "U_ONE", "UONE", "MOVED", "U_TWO", "utwo.owner",
			"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWSPAIR"} {
			staleParent = append(staleParent, key+"=stale-"+key)
			staleValues = append(staleValues, "stale-"+key)
		}
		child := s.requireChild(t, binary, keyDir, append(staleParent, "UNRELATED=keep"), "GITHUB_READ", "UONE=MOVED", "utwo.owner", "AWSPAIR")
		entry := func(name string) AirlockName { return captures.servedEntry(t, served[name]) }
		github := entry("GITHUB_READ")
		for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GITHUB_READ"} {
			requireChildValue(t, child, key, github.Value)
		}
		requireChildValue(t, child, "MOVED", entry("UONE").Value)
		requireChildValue(t, child, "U_TWO", entry("utwo.owner").Value)
		pair := entry("AWSPAIR")
		requireChildValue(t, child, "AWS_ACCESS_KEY_ID", pair.Slots[slotAWSAccessKeyID])
		requireChildValue(t, child, "AWS_SECRET_ACCESS_KEY", pair.Slots[slotAWSSecretAccessKey])
		requireChildValue(t, child, "AWS_SESSION_TOKEN", pair.Slots[slotAWSSessionToken])
		requireChildValue(t, child, "AWSPAIR", pair.Value)
		for _, key := range []string{"U_ONE", "UONE", "utwo.owner"} {
			requireNoChildKey(t, child, key)
		}
		requireNoValue(t, child, staleValues...)
		requireChildValue(t, child, "UNRELATED", "keep")
	})
	t.Run("control: a kind that does not declare GH_TOKEN leaves it", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerRelease(t, "release-two-variables.json", map[string]releaseEntry{
			"GITHUB_READ": {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"GITHUB_TOKEN"}},
		})
		child := s.requireChild(t, binary, keyDir, parent, "GITHUB_READ")
		if got := childValues(child, "GH_TOKEN"); len(got) != 1 || got[0] != inherited {
			t.Errorf("the command's GH_TOKEN: %d entries; want the parent's %q once, byte for byte", len(got), inherited)
		}
	})
}

// frozenRelease is POST /v1/grants/{id}/values's answer as the decoder of cmd/cipher/client.go
// before AirlockName had a variables member decodes it: GrantValues, AirlockRelease and
// AirlockName of that client.go, written out here so a later change to client.go does not change
// them. Its AirlockName has no variables member, so a release that decodes into it is one an
// agent-secrets already installed reads.
type frozenRelease struct {
	Values        map[string]string              `json:"values"`
	ExpiresAt     *time.Time                     `json:"expires_at"`
	Locations     []string                       `json:"locations"`
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out"`
	Airlock       *struct {
		ProxyURL      string                       `json:"proxy_url"`
		CACertificate string                       `json:"ca_certificate"`
		ProxyPassword string                       `json:"proxy_password"`
		Names         map[string]frozenAirlockName `json:"names"`
	} `json:"airlock"`
}

type frozenAirlockName struct {
	Value string            `json:"value"`
	Slots map[string]string `json:"slots"`
	Hosts []string          `json:"hosts"`
}

// decodeBoth decodes the release capture file as this client does and as the frozen
// decoder (frozenRelease) does, failing t unless both read it and agree on every member the
// frozen copy has.
func decodeBoth(t *testing.T, file string) GrantValues {
	t.Helper()
	raw := readCapture(t, file)
	var now GrantValues
	if err := json.Unmarshal(raw, &now); err != nil {
		t.Fatalf("this client cannot decode %s: %v", file, err)
	}
	var base frozenRelease
	if err := json.Unmarshal(raw, &base); err != nil {
		t.Fatalf("the frozen decoder (frozenRelease) cannot decode %s: %v", file, err)
	}
	if !maps.Equal(now.Values, base.Values) || !slices.Equal(now.Locations, base.Locations) ||
		!expiresEqual(now.ExpiresAt, base.ExpiresAt) || len(now.GitHubLeftOut) != len(base.GitHubLeftOut) || (now.Airlock == nil) != (base.Airlock == nil) {
		t.Fatalf("%s decodes otherwise with the frozen decoder (frozenRelease)", file)
	}
	for name, accounts := range base.GitHubLeftOut {
		for account, cut := range accounts {
			if !slices.Equal(now.GitHubLeftOut[name][account], cut) {
				t.Errorf("%s: what %s left out for %s decodes otherwise with the frozen decoder (frozenRelease)", file, name, account)
			}
		}
	}
	if base.Airlock == nil {
		return now
	}
	if now.Airlock.ProxyURL != base.Airlock.ProxyURL {
		t.Errorf("%s: proxy_url decodes otherwise with the frozen decoder (frozenRelease)", file)
	}
	if now.Airlock.CACertificate != base.Airlock.CACertificate {
		t.Errorf("%s: ca_certificate decodes otherwise with the frozen decoder (frozenRelease)", file)
	}
	if now.Airlock.ProxyPassword != base.Airlock.ProxyPassword {
		t.Errorf("%s: proxy_password decodes otherwise with the frozen decoder (frozenRelease)", file)
	}
	if len(now.Airlock.Names) != len(base.Airlock.Names) {
		t.Fatalf("%s holds %d airlock names for this client and %d for the frozen decoder (frozenRelease)", file, len(now.Airlock.Names), len(base.Airlock.Names))
	}
	for name, old := range base.Airlock.Names {
		entry := now.Airlock.Names[name]
		if entry.Value != old.Value || !maps.Equal(entry.Slots, old.Slots) || !slices.Equal(entry.Hosts, old.Hosts) {
			t.Errorf("%s: the entry %s decodes otherwise with the frozen decoder (frozenRelease)", file, name)
		}
	}
	return now
}

// expiresEqual reports whether a and b are one expiry, or both none.
func expiresEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// TestAnAnswerWithNoVariablesSetsTheNameAlone: an entry with no variables member puts its
// placeholder in the variable of its own name alone; an entry whose variables are [] does too for
// a shell name and fills nothing for a dotted name; a list adds each variable it names. Each
// answer decodes with this client and with the frozen decoder (frozenRelease), and so do a release
// of a grant that lasts until its session ends, whose expires file is empty, and a release of a
// profile that left accounts out, which says so and runs.
func TestAnAnswerWithNoVariablesSetsTheNameAlone(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	t.Run("no variables member", func(t *testing.T) {
		t.Parallel()
		release := decodeBoth(t, "release-no-variables.json")
		if got := release.Airlock.Names["LEGION_SLACK_BOT_TOKEN"].Variables; got != nil {
			t.Errorf("an entry with no variables member decodes with Variables %q, want nil", got)
		}
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-no-variables.json", map[string]string{"LEGION_SLACK_BOT_TOKEN": "LEGION_SLACK_BOT_TOKEN"})
		child := s.requireChild(t, binary, keyDir, nil, "LEGION_SLACK_BOT_TOKEN")
		requireHeldBy(t, child, capturePlaceholder(1), "LEGION_SLACK_BOT_TOKEN")
	})
	t.Run("variables []", func(t *testing.T) {
		t.Parallel()
		release := decodeBoth(t, "release-empty-variables.json")
		for name, entry := range release.Airlock.Names {
			if entry.Variables == nil || len(entry.Variables) != 0 {
				t.Errorf("the entry %s, whose variables are [], decodes with Variables %q (nil %v), want an empty list", name, entry.Variables, entry.Variables == nil)
			}
		}
		if release.ExpiresAt == nil {
			t.Fatalf("release-empty-variables.json decodes with no expiry, want its expires_at")
		}
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-kinds.json", http.StatusOK)
		s.answerRelease(t, "release-empty-variables.json", map[string]releaseEntry{
			"AIRLOCK_DEMO_TOKEN": {from: "AIRLOCK_DEMO_TOKEN"},
			"stest.demo":         {from: "AIRLOCK_DEMO_TOKEN", shift: 10},
		})
		runtime := t.TempDir()
		child := s.requireChild(t, binary, keyDir, []string{"XDG_RUNTIME_DIR=" + runtime, "stest.demo=old"}, "AIRLOCK_DEMO_TOKEN", "stest.demo")
		requireHeldBy(t, child, capturePlaceholder(4), "AIRLOCK_DEMO_TOKEN")
		requireHeldBy(t, child, capturePlaceholder(14))
		requireNoChildKey(t, child, "stest.demo")
		if got, want := grantExpires(t, runtime), expiresText(release.ExpiresAt); got != want {
			t.Errorf("the grant directory's expires file holds %q, want %q", got, want)
		}
	})
	t.Run("a list of variables", func(t *testing.T) {
		t.Parallel()
		release := decodeBoth(t, "release-variables.json")
		if got := release.Airlock.Names["AIRLOCK_ANTHROPIC_KIND"].Variables; !slices.Equal(got, []string{"ANTHROPIC_ADMIN_TOKEN"}) {
			t.Errorf("the entry decodes with Variables %q, want [ANTHROPIC_ADMIN_TOKEN]", got)
		}
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-variables.json", map[string]string{"AIRLOCK_ANTHROPIC_KIND": "AIRLOCK_ANTHROPIC_KIND"})
		child := s.requireChild(t, binary, keyDir, nil, "AIRLOCK_ANTHROPIC_KIND")
		requireHeldBy(t, child, capturePlaceholder(1), "AIRLOCK_ANTHROPIC_KIND", "ANTHROPIC_ADMIN_TOKEN")
	})
	t.Run("a grant that lasts until its session ends", func(t *testing.T) {
		t.Parallel()
		capture, _, _, _ := captureRelease(t, "release-session.json")
		if got, ok := capture["expires_at"]; !ok || string(got) != "null" {
			t.Fatalf("release-session.json's expires_at is %s (present %v), want null", got, ok)
		}
		if release := decodeBoth(t, "release-session.json"); release.ExpiresAt != nil {
			t.Errorf("an expires_at of null decodes as %v, want none", release.ExpiresAt)
		}
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-session.json", map[string]string{"AIRLOCK_SESSION_TOKEN": "AIRLOCK_SESSION_TOKEN"})
		runtime := t.TempDir()
		child := s.requireChild(t, binary, keyDir, []string{"XDG_RUNTIME_DIR=" + runtime}, "AIRLOCK_SESSION_TOKEN")
		requireHeldBy(t, child, capturePlaceholder(1), "AIRLOCK_SESSION_TOKEN")
		if got := grantExpires(t, runtime); got != "" {
			t.Errorf("the grant directory's expires file holds %q, want it empty", got)
		}
	})
	t.Run("a profile that left accounts out", func(t *testing.T) {
		t.Parallel()
		release := decodeBoth(t, "release-left-out.json")
		if len(release.GitHubLeftOut["DEMO_GITHUB_APP"]) == 0 {
			t.Fatalf("release-left-out.json decodes with nothing left out")
		}
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-left-out.json", map[string]string{"DEMO_GITHUB_APP": "DEMO_GITHUB_APP"})
		child, stderr, exit := s.runChild(t, binary, keyDir, nil, "DEMO_GITHUB_APP")
		if exit != 0 || child == nil {
			t.Fatalf("exit %d, stderr %q; want the command run", exit, stderr)
		}
		requireChildValue(t, child, "DEMO_GITHUB_APP", captureValue(t, "release-left-out.json", "DEMO_GITHUB_APP"))
		for account, cut := range release.GitHubLeftOut["DEMO_GITHUB_APP"] {
			line := "agent-secrets: the profile DEMO_GITHUB_APP left out " + strings.Join(cut, ", ") + " for " + account + ", since the installation there does not hold them\n"
			if n := strings.Count(stderr, line); n != 1 {
				t.Errorf("stderr %q holds the line %q %d times, want once", stderr, line, n)
			}
		}
	})
}

// TestTwoPlaceholdersForOneVariableStopTheRun: two names whose release puts both in one variable
// exit 2 after the release, before any command, the line naming both and the variable: two
// uppercase names whose entries name one variable, a value moved to a variable another name's
// entry names, two names also of one kind, and two names of different kinds that share a
// variable.
func TestTwoPlaceholdersForOneVariableStopTheRun(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	for _, row := range []struct {
		name   string
		file   string
		served map[string]releaseEntry
		words  []string
		line   string
	}{
		{"two uppercase names whose entries name U_TOKEN and U_KEY", "release-two-variables.json", map[string]releaseEntry{
			"ONE": {from: "AIRLOCK_UTEST_TOKEN"},
			"TWO": {from: "AIRLOCK_UTEST_TOKEN", shift: 10},
		}, []string{"ONE", "TWO"}, fillLine("ONE", "TWO", "U_TOKEN")},
		{"a value moved to TOKEN beside a name whose entry names TOKEN", "release-mixed.json", map[string]releaseEntry{
			"PLAIN": {from: "AIRLOCK_PLAIN_GITHUB"},
			"HELD":  {from: "AIRLOCK_DEMO_TOKEN", variables: []string{"TOKEN"}},
		}, []string{"PLAIN=TOKEN", "HELD"}, fillLine("PLAIN", "HELD", "TOKEN")},
		{"two names whose entries each name TOKEN", "release-variables.json", map[string]releaseEntry{
			"FIRST":  {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN"}},
			"SECOND": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN"}, shift: 10},
		}, []string{"FIRST", "SECOND"}, fillLine("FIRST", "SECOND", "TOKEN")},
		{"two names whose different entries share TOKEN", "release-variables.json", map[string]releaseEntry{
			"FIRST":  {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN", "FIRST_KEY"}},
			"SECOND": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN", "SECOND_KEY"}, shift: 10},
		}, []string{"FIRST", "SECOND"}, fillLine("FIRST", "SECOND", "TOKEN")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerRelease(t, row.file, row.served)
			requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, row.line, row.words...)
		})
	}
}

// TestANameWithAVariableMovesItsCredential: NAME=VARIABLE of a name whose entry names one variable
// puts its placeholder in VARIABLE alone, set once, and in neither the kind's variable nor the
// variable named as the secret, unless VARIABLE is the kind's variable itself; a list that names
// one variable twice names one variable. The command inherits neither the name nor the kind's
// variable, and keeps an inherited variable that is neither. The request signs the name, never
// VARIABLE.
func TestANameWithAVariableMovesItsCredential(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	parent := []string{"uone.owner=old", "U_ONE=old", "UONE=old"}
	for _, row := range []struct {
		name      string
		kind      []string // the variables of the kind uone the stand-in's settings declare, nil for a run of no dotted name
		variables []string // the variables the release's entry names
		word      string
		signed    string
		into      string   // the variable that holds the placeholder
		absent    []string // the variables the command does not hold
		kept      []string // the variables the command keeps as the parent holds them
	}{
		{"uone.owner=OTHER", []string{"U_ONE"}, []string{"U_ONE"}, "uone.owner=OTHER", "uone.owner", "OTHER", []string{"uone.owner", "U_ONE"}, []string{"UONE"}},
		{"UONE=OTHER", nil, []string{"U_ONE"}, "UONE=OTHER", "UONE", "OTHER", []string{"UONE", "U_ONE"}, nil},
		{"uone.owner=U_ONE, the kind's own variable", []string{"U_ONE"}, []string{"U_ONE"}, "uone.owner=U_ONE", "uone.owner", "U_ONE", []string{"uone.owner"}, nil},
		{"uone.owner=OTHER, of a kind that lists U_ONE twice", []string{"U_ONE", "U_ONE"}, []string{"U_ONE", "U_ONE"}, "uone.owner=OTHER", "uone.owner", "OTHER", []string{"uone.owner", "U_ONE"}, nil},
		{"UONE=OTHER, whose entry lists U_ONE twice", nil, []string{"U_ONE", "U_ONE"}, "UONE=OTHER", "UONE", "OTHER", []string{"UONE", "U_ONE"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			if row.kind != nil {
				s.answerKinds(t, SettingsKind{Name: "uone", Variables: row.kind})
			}
			s.answerRelease(t, "release-variables.json", map[string]releaseEntry{
				row.signed: {from: "AIRLOCK_ANTHROPIC_KIND", variables: row.variables},
			})
			child := s.requireChild(t, binary, keyDir, parent, row.word)
			requireChildValue(t, child, row.into, capturePlaceholder(1))
			requireHeldBy(t, child, capturePlaceholder(1), row.into)
			for _, key := range row.absent {
				requireNoChildKey(t, child, key)
			}
			for _, key := range row.kept {
				requireChildValue(t, child, key, "old")
			}
			requireSigned(t, s, row.signed)
		})
	}
}

// TestAGitHubNamePutsItsPlaceholderInBothVariables: a GitHub name of a kind of GH_TOKEN and
// GITHUB_TOKEN puts its placeholder in both and in no other variable; the release hands over no
// value, so no variable holds one.
func TestAGitHubNamePutsItsPlaceholderInBothVariables(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	s := newCipherStandIn(t)
	s.answerKinds(t, SettingsKind{Name: "github", Variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}})
	s.answerRelease(t, "release-two-variables.json", map[string]releaseEntry{
		"github.legion.read": {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}},
	})
	if values := s.servedRelease(t).Values; len(values) != 0 {
		t.Fatalf("the stand-in's release hands over %d values, want none", len(values))
	}
	child := s.requireChild(t, binary, keyDir, nil, "github.legion.read")
	requireChildValue(t, child, "GH_TOKEN", capturePlaceholder(1))
	requireChildValue(t, child, "GITHUB_TOKEN", capturePlaceholder(1))
	requireHeldBy(t, child, capturePlaceholder(1), "GH_TOKEN", "GITHUB_TOKEN")
	requireNoChildKey(t, child, "github.legion.read")
}

// TestAVariableMovesTheValueOfANameWithNoKind: NAME=VARIABLE of a name the release hands over as a
// value puts the value in VARIABLE alone, byte for byte, for an uppercase name and for a dotted
// name of no kind, and the command inherits no variable named as the secret.
func TestAVariableMovesTheValueOfANameWithNoKind(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	value := captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB")
	parent := []string{"METADATA_READ=old", "ssh.sami.ossv=old"}
	for _, row := range []struct{ name, variable string }{
		{"METADATA_READ", "GCLOUD_READER_TOKEN"},
		{"ssh.sami.ossv", "OSSV_SHARED_SSH_KEY_B64"},
	} {
		t.Run(row.name+"="+row.variable, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerSettingsCapture(t, "settings-kinds.json", http.StatusOK)
			s.answerReleaseCapture(t, "release-value-only.json", map[string]string{row.name: "AIRLOCK_PLAIN_GITHUB"})
			child := s.requireChild(t, binary, keyDir, parent, row.name+"="+row.variable)
			requireChildValue(t, child, row.variable, value)
			requireHeldBy(t, child, value, row.variable)
			requireNoChildKey(t, child, row.name)
		})
	}
}

// TestAnUppercaseNameKeepsItsOwnVariable: an uppercase name the release hands over as a value,
// given with no =VARIABLE, puts its value in the variable of its own name.
func TestAnUppercaseNameKeepsItsOwnVariable(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	s := newCipherStandIn(t)
	s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"TYPESAFE_API_KEY": "AIRLOCK_PLAIN_GITHUB"})
	child := s.requireChild(t, binary, keyDir, nil, "TYPESAFE_API_KEY")
	requireChildValue(t, child, "TYPESAFE_API_KEY", captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB"))
}

// TestAnUppercaseVariableFormIsRefusedAtTheRelease: NAME=VARIABLE of an uppercase name whose entry
// names two variables cannot stand in for one, and only the release shows it: the run exits 2
// after the release and starts no command.
func TestAnUppercaseVariableFormIsRefusedAtTheRelease(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	s := newCipherStandIn(t)
	s.answerReleaseCapture(t, "release-two-variables.json", map[string]string{"UTEST": "AIRLOCK_UTEST_TOKEN"})
	requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, releasedSeveralLine("UTEST=X", "UTEST", "U_TOKEN", "U_KEY"), "UTEST=X")
}

// TestTwoUppercaseSecretsOfOneKindAreRefusedAtTheRelease: two names behind the proxy, one of them
// at least uppercase, whose entries name one set of variables are two secrets of one kind, and
// only the release shows it: the run exits 2 after the release, whatever their =VARIABLEs, the
// line naming both, and starts no command. The sets are compared, not the lists. Two dotted names
// of two kinds that declare one variable each run, each in its own =VARIABLE.
func TestTwoUppercaseSecretsOfOneKindAreRefusedAtTheRelease(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	uone := SettingsKind{Name: "uone", Variables: []string{"U_ONE"}}
	for _, row := range []struct {
		name   string
		kinds  []SettingsKind
		file   string
		served map[string]releaseEntry
		words  []string
		line   string
	}{
		{"entries that name U_TOKEN and U_KEY, each =VARIABLE refused on its own too", nil, "release-two-variables.json", map[string]releaseEntry{
			"UTEST":  {from: "AIRLOCK_UTEST_TOKEN"},
			"UTEST2": {from: "AIRLOCK_UTEST_TOKEN", shift: 10},
		}, []string{"UTEST=A", "UTEST2=B"}, releasedKindLine("UTEST", "UTEST2", "U_TOKEN", "U_KEY")},
		{"entries that each name U_ONE", nil, "release-variables.json", map[string]releaseEntry{
			"UTEST":  {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE"}},
			"UTEST2": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE"}, shift: 10},
		}, []string{"UTEST=A", "UTEST2=B"}, releasedKindLine("UTEST", "UTEST2", "U_ONE")},
		{"entries that list one set in two orders", nil, "release-two-variables.json", map[string]releaseEntry{
			"UTEST":  {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"U_TOKEN", "U_KEY"}},
			"UTEST2": {from: "AIRLOCK_UTEST_TOKEN", variables: []string{"U_KEY", "U_TOKEN"}, shift: 10},
		}, []string{"UTEST=A", "UTEST2=B"}, releasedKindLine("UTEST", "UTEST2", "U_TOKEN", "U_KEY")},
		{"entries that list U_ONE once and twice", nil, "release-variables.json", map[string]releaseEntry{
			"UTEST":  {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE"}},
			"UTEST2": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE", "U_ONE"}, shift: 10},
		}, []string{"UTEST=A", "UTEST2=B"}, releasedKindLine("UTEST", "UTEST2", "U_ONE")},
		{"a dotted name and an uppercase name", []SettingsKind{uone}, "release-variables.json", map[string]releaseEntry{
			"uone.owner": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE"}},
			"UONE2":      {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"U_ONE"}, shift: 10},
		}, []string{"uone.owner=A", "UONE2=B"}, releasedKindLine("uone.owner", "UONE2", "U_ONE")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			if row.kinds != nil {
				s.answerKinds(t, row.kinds...)
			}
			s.answerRelease(t, row.file, row.served)
			requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, row.line, row.words...)
		})
	}
	t.Run("two dotted names of two kinds that each declare TOKEN run", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerKinds(t, SettingsKind{Name: "alpha", Variables: []string{"TOKEN"}}, SettingsKind{Name: "beta", Variables: []string{"TOKEN"}})
		s.answerRelease(t, "release-variables.json", map[string]releaseEntry{
			"alpha.one": {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN"}},
			"beta.two":  {from: "AIRLOCK_ANTHROPIC_KIND", variables: []string{"TOKEN"}, shift: 10},
		})
		child := s.requireChild(t, binary, keyDir, nil, "alpha.one=A", "beta.two=B")
		requireChildValue(t, child, "A", capturePlaceholder(1))
		requireChildValue(t, child, "B", capturePlaceholder(11))
	})
}

// TestTwoUppercaseNamesWithNoVariablesRunTogether: an entry with no variables member or with [] names
// no kind, so two such names behind the proxy run together, and so do two whose entries name
// different sets: each placeholder goes in the variable of its own name.
func TestTwoUppercaseNamesWithNoVariablesRunTogether(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	for _, row := range []struct {
		name     string
		one, two releaseEntry
	}{
		{"one entry with no variables member and one with []",
			releaseEntry{from: "AIRLOCK_DEMO_TOKEN", noVariables: true}, releaseEntry{from: "AIRLOCK_DEMO_TOKEN", shift: 10}},
		{"two entries with []",
			releaseEntry{from: "AIRLOCK_DEMO_TOKEN"}, releaseEntry{from: "AIRLOCK_DEMO_TOKEN", shift: 10}},
		{"two entries with no variables member",
			releaseEntry{from: "AIRLOCK_DEMO_TOKEN", noVariables: true}, releaseEntry{from: "AIRLOCK_DEMO_TOKEN", noVariables: true, shift: 10}},
		{"two entries that name different sets",
			releaseEntry{from: "AIRLOCK_DEMO_TOKEN", variables: []string{"U_TOKEN"}}, releaseEntry{from: "AIRLOCK_DEMO_TOKEN", variables: []string{"U_KEY"}, shift: 10}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerRelease(t, "release-empty-variables.json", map[string]releaseEntry{"ONE": row.one, "TWO": row.two})
			child := s.requireChild(t, binary, keyDir, nil, "ONE", "TWO")
			requireChildValue(t, child, "ONE", capturePlaceholder(4))
			requireChildValue(t, child, "TWO", capturePlaceholder(14))
		})
	}
}

// TestATargetedReleaseFillsItsVariables: a run with --target takes a release that answers the
// target its request signed as its locations, and runs: the command's variable of the name holds
// the entry's whole value, the installations document, whose token for the targeted account is
// the entry's slot placeholder for that account.
func TestATargetedReleaseFillsItsVariables(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	release := decodeBoth(t, "release-targeted.json")
	signed, err := record.TargetLocations([]string{"AIRLOCK_GITHUB_APP"}, []string{"acme-org"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(release.Locations, signed) {
		t.Fatalf("release-targeted.json's locations are %q, want the target the request signs, %q", release.Locations, signed)
	}
	s := newCipherStandIn(t)
	captures := s.answerReleaseCapture(t, "release-targeted.json", map[string]string{"AIRLOCK_GITHUB_APP": "AIRLOCK_GITHUB_APP"})
	entry := captures.servedEntry(t, releaseEntry{from: "AIRLOCK_GITHUB_APP"})
	child := s.requireChild(t, binary, keyDir, nil, "--target", "acme-org", "AIRLOCK_GITHUB_APP")
	requireChildValue(t, child, "AIRLOCK_GITHUB_APP", entry.Value)
	var document struct {
		Installations map[string]struct {
			Token string `json:"token"`
		} `json:"installations"`
	}
	if err := json.Unmarshal([]byte(entry.Value), &document); err != nil {
		t.Fatalf("the entry's value is no installations document: %v", err)
	}
	if got, want := document.Installations["acme-org"].Token, entry.Slots["github:acme-org"]; want == "" || got != want {
		t.Errorf("the document's token for acme-org is %s, want the slot placeholder %s", shownChildValue(got), shownChildValue(want))
	}
}

// proxyRelease serves the one-variable capture under name with the given variables.
func proxyRelease(t *testing.T, name string, variables ...string) *cipherStandIn {
	t.Helper()
	s := newCipherStandIn(t)
	s.answerRelease(t, "release-variables.json", map[string]releaseEntry{name: {from: "AIRLOCK_ANTHROPIC_KIND", variables: variables}})
	return s
}

// TestAVariableTheRunWritesIsRefusedOnlyWhenItCollides checks the trust decision against the
// environment the command will get after the release. A trust variable collides only where the
// command needs the bundle. The airlock root still comes from the inherited environment.
func TestAVariableTheRunWritesIsRefusedOnlyWhenItCollides(t *testing.T) {
	// Not parallel: useSystemTrustFiles sets a package variable, and t.Chdir changes the working directory.

	// The rows in this process. root is a parseable root the release carries, held by rootFile,
	// which each of the eight trust file settings names.
	root := proxyTestRoot(t, "test proxy root of the variables a run writes")
	rootFile := writeLoginFile(t, "root.pem", root)
	trustRelease := func(t *testing.T, s *cipherStandIn) *AirlockRelease {
		t.Helper()
		release := s.servedRelease(t).Airlock
		release.CACertificate = root
		return release
	}
	for _, row := range []struct {
		name    string
		inStore bool
	}{
		{"CERTS=SSL_CERT_FILE where the system store holds the root", true},
		{"CERTS=SSL_CERT_FILE where the system store lacks the root", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			system := proxyTestRoot(t, "test system root")
			if row.inStore {
				system = root
			}
			useSystemTrustFiles(t, writeLoginFile(t, "ca-certificates.crt", system))
			runtime := t.TempDir()
			environ := append([]string{"XDG_RUNTIME_DIR=" + runtime}, withoutSetting(proxyStoreSettings(t, rootFile), "SSL_CERT_FILE")...)
			s := newCipherStandIn(t)
			s.answerReleaseCapture(t, "release-mixed.json", map[string]string{"CERTS": "AIRLOCK_PLAIN_GITHUB", "AIRLOCK_DEMO_TOKEN": "AIRLOCK_DEMO_TOKEN"})
			release := trustRelease(t, s)
			values := map[string]string{"CERTS": rootFile}
			released, err := releasedVariables(environ, []nameArg{{Name: "AIRLOCK_DEMO_TOKEN"}, {Name: "CERTS", Variable: "SSL_CERT_FILE", hasVariable: true}}, values, release)
			if err != nil {
				t.Fatalf("releasedVariables: %v", err)
			}
			var stderr strings.Builder
			files, err := prepareProxyTrustForCommand(environ, released, release, "grant-stand-in", nil, &stderr)
			if !row.inStore {
				var refused *releaseRefusal
				if !errors.As(err, &refused) || err.Error() != bundleClashText("CERTS", "SSL_CERT_FILE") {
					t.Errorf("prepareProxyTrustForCommand answered %v, want the refusal %q", err, bundleClashText("CERTS", "SSL_CERT_FILE"))
				}
				requireNothingInTheAirlockRoot(t, runtime)
				return
			}
			if err != nil || files.bundle != "" {
				t.Fatalf("prepareProxyTrustForCommand: files %+v, error %v; want no bundle and no error", files, err)
			}
			child, err := buildChildEnv(environ, released, release, files)
			if err != nil {
				t.Fatalf("buildChildEnv: %v", err)
			}
			requireChildValue(t, child, "SSL_CERT_FILE", rootFile)
			requireChildValue(t, child, "AIRLOCK_DEMO_TOKEN", capturePlaceholder(1))
		})
	}
	t.Run("UONE=XDG_RUNTIME_DIR, the bundle under the inherited one", func(t *testing.T) {
		inherited, start := t.TempDir(), t.TempDir()
		environ := []string{"XDG_RUNTIME_DIR=" + inherited}
		s := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN")
		release := s.servedRelease(t).Airlock
		// The capture is read by a path relative to the package, so the run moves to the directory
		// the command starts in only after it.
		t.Chdir(start)
		released, err := releasedVariables(environ, []nameArg{{Name: "UONE", Variable: "XDG_RUNTIME_DIR", hasVariable: true}}, nil, release)
		if err != nil {
			t.Fatalf("releasedVariables: %v", err)
		}
		var stderr strings.Builder
		files, err := prepareProxyTrustForCommand(environ, released, release, "grant-stand-in", nil, &stderr)
		if err != nil || files.bundle == "" {
			t.Fatalf("prepareProxyTrustForCommand: files %+v, error %v; want a bundle", files, err)
		}
		grantDirOf(t, filepath.Join(inherited, "agent-secrets", "airlock"), "grant-stand-in", files.bundle)
		child, err := buildChildEnv(environ, released, release, files)
		if err != nil {
			t.Fatalf("buildChildEnv: %v", err)
		}
		requireChildValue(t, child, "XDG_RUNTIME_DIR", capturePlaceholder(1))
		if entries, err := os.ReadDir(start); err != nil || len(entries) != 0 {
			t.Errorf("the directory the command starts in, under which its XDG_RUNTIME_DIR names a directory, holds %d entries (read error %v), want none", len(entries), err)
		}
	})
	t.Run("UONE=OTHER whose release names NODE_EXTRA_CA_CERTS, so the drop takes it from the decision", func(t *testing.T) {
		useSystemTrustFiles(t, writeLoginFile(t, "ca-certificates.crt", root))
		environ := append([]string{"XDG_RUNTIME_DIR=" + t.TempDir()}, proxyStoreSettings(t, rootFile)...)
		s := proxyRelease(t, "UONE", "NODE_EXTRA_CA_CERTS")
		release := trustRelease(t, s)
		released, err := releasedVariables(environ, []nameArg{{Name: "UONE", Variable: "OTHER", hasVariable: true}}, nil, release)
		if err != nil {
			t.Fatalf("releasedVariables: %v", err)
		}
		var stderr strings.Builder
		files, err := prepareProxyTrustForCommand(environ, released, release, "grant-stand-in", nil, &stderr)
		if err != nil || files.bundle == "" {
			t.Fatalf("prepareProxyTrustForCommand: files %+v, error %v; want a bundle, since the command's environment lacks NODE_EXTRA_CA_CERTS", files, err)
		}
		child, err := buildChildEnv(environ, released, release, files)
		if err != nil {
			t.Fatalf("buildChildEnv: %v", err)
		}
		requireChildValue(t, child, "NODE_EXTRA_CA_CERTS", files.bundle)
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
	})
}

// TestAVariableTheRunWritesIsRefusedOnlyWhenItCollidesInARun checks collisions with the
// session's own variables, the proxy variables, git's configuration, the variable git's
// credential helper prints and the variables of the run's grant in the built binary.
func TestAVariableTheRunWritesIsRefusedOnlyWhenItCollidesInARun(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)

	// The parent holds AGENT_SECRETS_URL unless a row says otherwise (runAgentSecrets).
	t.Run("UONE=OTHER whose release names AGENT_SECRETS_URL, which the parent holds", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "AGENT_SECRETS_URL")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, sessionKeepsLine("UONE", "AGENT_SECRETS_URL"), "UONE=OTHER")
	})
	t.Run("UONE=OTHER whose release names AGENT_SECRETS_URL, which the parent does not hold", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "AGENT_SECRETS_URL")
		child, stderr, exit := s.runChildFromTheSettingsFile(t, binary, keyDir, "UONE=OTHER")
		if exit != 0 || child == nil {
			t.Fatalf("exit %d, stderr %q; want the command run", exit, stderr)
		}
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
		requireNoChildKey(t, child, "AGENT_SECRETS_URL")
	})
	t.Run("a value requested as AGENT_SECRETS_URL=OTHER leaves the session's own", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"AGENT_SECRETS_URL": "AIRLOCK_PLAIN_GITHUB"})
		child := s.requireChild(t, binary, keyDir, nil, "AGENT_SECRETS_URL=OTHER")
		requireChildValue(t, child, "OTHER", captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB"))
		requireChildValue(t, child, "AGENT_SECRETS_URL", s.URL())
	})
	t.Run("a name behind the proxy requested as AGENT_SECRETS_URL=OTHER", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "AGENT_SECRETS_URL", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, sessionKeepsLine("AGENT_SECRETS_URL", "AGENT_SECRETS_URL"), "AGENT_SECRETS_URL=OTHER")
	})
	t.Run("METADATA_READ=HTTPS_PROXY on a value-only grant", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"METADATA_READ": "AIRLOCK_PLAIN_GITHUB"})
		child := s.requireChild(t, binary, keyDir, nil, "METADATA_READ=HTTPS_PROXY")
		requireChildValue(t, child, "HTTPS_PROXY", captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB"))
	})
	t.Run("UONE=HTTPS_PROXY on an airlock grant", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, runSetsLine("UONE", "HTTPS_PROXY"), "UONE=HTTPS_PROXY")
	})

	// git's configuration: an inherited GIT_CONFIG_COUNT of 1 with a whole pair at index 0,
	// which the run keeps, a count git refuses, under which the run keeps every GIT_CONFIG_* as it
	// is, and GIT_CONFIG_PARAMETERS, which the run never rewrites.
	inherited := pairEntries("1", inheritedPairs(1))
	t.Run("UONE=OTHER whose release names GIT_CONFIG_VALUE_0, an inherited pair's value", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "GIT_CONFIG_VALUE_0")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, inherited, gitKeepsLine("UONE", "GIT_CONFIG_VALUE_0"), "UONE=OTHER")
	})
	t.Run("a name behind the proxy requested as GIT_CONFIG_VALUE_0=OTHER, an inherited pair's value", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "GIT_CONFIG_VALUE_0", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, inherited, gitKeepsLine("GIT_CONFIG_VALUE_0", "GIT_CONFIG_VALUE_0"), "GIT_CONFIG_VALUE_0=OTHER")
	})
	t.Run("a name behind the proxy requested as GIT_CONFIG_COUNT=OTHER, a count the run raises", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "GIT_CONFIG_COUNT", "ANTHROPIC_ADMIN_TOKEN")
		child := s.requireChild(t, binary, keyDir, inherited, "GIT_CONFIG_COUNT=OTHER")
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
		requireGitPairs(t, child, inheritedPairs(1)[0], proxyPair("api.anthropic.com", proxyOf(t, child)))
	})
	t.Run("a value named GIT_CONFIG_VALUE_0, an inherited pair's value, beside a name behind the proxy", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-mixed.json", map[string]string{"GIT_CONFIG_VALUE_0": "AIRLOCK_PLAIN_GITHUB", "UONE": "AIRLOCK_DEMO_TOKEN"})
		requireRefusedAfterTheRelease(t, s, binary, keyDir, inherited, gitKeepsLine("GIT_CONFIG_VALUE_0", "GIT_CONFIG_VALUE_0"), "GIT_CONFIG_VALUE_0", "UONE")
	})
	t.Run("a value named GIT_CONFIG_VALUE_0, an inherited pair's value, granted alone", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"GIT_CONFIG_VALUE_0": "AIRLOCK_PLAIN_GITHUB"})
		child := s.requireChild(t, binary, keyDir, inherited, "GIT_CONFIG_VALUE_0")
		requireChildValue(t, child, "GIT_CONFIG_VALUE_0", captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB"))
	})
	t.Run("UONE=OTHER whose release names GIT_CONFIG_PARAMETERS, which the parent does not hold", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "GIT_CONFIG_PARAMETERS")
		child := s.requireChild(t, binary, keyDir, nil, "UONE=OTHER")
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
		requireNoChildKey(t, child, "GIT_CONFIG_PARAMETERS")
	})
	t.Run("UONE=OTHER whose release names GIT_CONFIG_COUNT, a count git takes", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "GIT_CONFIG_COUNT")
		child := s.requireChild(t, binary, keyDir, inherited, "UONE=OTHER")
		requireChildValue(t, child, "OTHER", capturePlaceholder(1))
		requireGitPairs(t, child, inheritedPairs(1)[0], proxyPair("api.anthropic.com", proxyOf(t, child)))
	})
	t.Run("UONE=OTHER whose release names GIT_CONFIG_COUNT, a count git refuses", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "GIT_CONFIG_COUNT")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, pairEntries("abc", nil), gitKeepsLine("UONE", "GIT_CONFIG_COUNT"), "UONE=OTHER")
	})
	t.Run("UONE=OTHER whose release names GIT_CONFIG_VALUE_0, under a count git refuses", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "GIT_CONFIG_VALUE_0")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, pairEntries("abc", inheritedPairs(1)), gitKeepsLine("UONE", "GIT_CONFIG_VALUE_0"), "UONE=OTHER")
	})
	t.Run("UONE=GIT_CONFIG_KEY_0 on an airlock grant, with GIT_CONFIG_COUNT unset", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, gitSetsLine("UONE", "GIT_CONFIG_KEY_0"), "UONE=GIT_CONFIG_KEY_0")
	})
	t.Run("UONE=GIT_CONFIG_VALUE_0 on an airlock grant, an inherited pair's value", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, inherited, gitKeepsLine("UONE", "GIT_CONFIG_VALUE_0"), "UONE=GIT_CONFIG_VALUE_0")
	})
	t.Run("UONE=GIT_CONFIG_PARAMETERS on an airlock grant, under an inherited GIT_CONFIG_PARAMETERS", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, []string{"GIT_CONFIG_PARAMETERS='core.unrelated'='kept'"}, gitKeepsLine("UONE", "GIT_CONFIG_PARAMETERS"), "UONE=GIT_CONFIG_PARAMETERS")
	})

	// The variable git's credential helper prints, which the run writes itself: no release may
	// fill it or take it away, whatever the release holds, through a name, its VARIABLE or its
	// entry's variables.
	t.Run("UONE=OTHER whose release names CIPHER_GIT_PLACEHOLDER", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "CIPHER_GIT_PLACEHOLDER")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, helperVariableLine("UONE"), "UONE=OTHER")
	})
	t.Run("a name behind the proxy requested as CIPHER_GIT_PLACEHOLDER=OTHER", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "CIPHER_GIT_PLACEHOLDER", "ANTHROPIC_ADMIN_TOKEN")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, helperVariableLine("CIPHER_GIT_PLACEHOLDER"), "CIPHER_GIT_PLACEHOLDER=OTHER")
	})
	t.Run("a value named CIPHER_GIT_PLACEHOLDER on a value-only grant, under an inherited one", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"CIPHER_GIT_PLACEHOLDER": "AIRLOCK_PLAIN_GITHUB"})
		requireRefusedAfterTheRelease(t, s, binary, keyDir, []string{"CIPHER_GIT_PLACEHOLDER=" + capturePlaceholder(1)}, helperVariableLine("CIPHER_GIT_PLACEHOLDER"), "CIPHER_GIT_PLACEHOLDER")
	})

	// The variables of the grant the run runs its command under, which every run writes itself:
	// no release may fill them or take them away either.
	t.Run("a value named CIPHER_GRANT_ID on a value-only grant", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"CIPHER_GRANT_ID": "AIRLOCK_PLAIN_GITHUB"})
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, grantVariableLine("CIPHER_GRANT_ID", "CIPHER_GRANT_ID", "its grant's id"), "CIPHER_GRANT_ID")
	})
	t.Run("UONE=OTHER whose release names CIPHER_GRANT_EXPIRES_AT", func(t *testing.T) {
		t.Parallel()
		s := proxyRelease(t, "UONE", "CIPHER_GRANT_EXPIRES_AT")
		requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, grantVariableLine("UONE", "CIPHER_GRANT_EXPIRES_AT", "its grant's end"), "UONE=OTHER")
	})
}
