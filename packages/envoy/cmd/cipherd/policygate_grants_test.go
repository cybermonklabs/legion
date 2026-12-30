package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// gateDuration is the only thing that two runs over equal inputs may print differently.
var gateDuration = regexp.MustCompile(`"duration_(ms|ns)": ?\d+`)

// printed is everything that one run of the gate gives out, by where it goes, without its duration.
func (f gateFixture) printed(t *testing.T, want int, args ...string) map[string]string {
	t.Helper()
	report := filepath.Join(t.TempDir(), "report.json")
	args = append([]string{"gate", "github-apps"}, args...)
	if !slices.Contains(args, "--owners-only") {
		args = append(args, "--report", report)
	}
	var out, errs bytes.Buffer
	if code := runPolicyGate(t.Context(), args, &out, &errs, func(k string) string { return f.env[k] }, f.deps); code != want {
		t.Fatalf("%v: exit %d, want %d; stdout %s; stderr %s", args, code, want, &out, &errs)
	}
	streams := map[string]string{"standard output": out.String(), "standard error": errs.String()}
	for name, path := range map[string]string{"report": report, "termination message": f.deps.termination} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		streams[name] = string(data)
	}
	for name, text := range streams {
		streams[name] = gateDuration.ReplaceAllString(text, "")
	}
	return streams
}

// storedGrant is one grant of one name, held by its own session of person.
type storedGrant struct {
	person, name, source, digest, decision, decidedBy string
	target                                            record.Target
	narrowed                                          bool
	ended                                             string // "revoked" or "expired", and "" for a live grant
}

func (f gateFixture) grant(t *testing.T, n int, g storedGrant) {
	t.Helper()
	id := func(kind int) string { return fmt.Sprintf("00000000-0000-0000-%04d-%012d", kind, n) }
	label := fmt.Sprintf("fixture-%d", n)
	expires, revoked := "now() + interval '1 hour'", "null"
	switch g.ended {
	case "expired":
		expires = "now() - interval '1 hour'"
	case "revoked":
		revoked = "now()"
	}
	for _, stmt := range []struct {
		text string
		args []any
	}{
		{`insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at) values ($1, $2, $3, $3, '{}', now() + interval '1 day')`, []any{id(1), g.person, label}},
		{`insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at) values ($1, 'session', $2, $3, $2, $4, now() + interval '1 hour')`, []any{id(2), label, g.person, id(1)}},
		{`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, decided_by) values ($1, $2, 'fixture', 'granted', 'fixture', 60, nullif($3, ''))`, []any{id(3), id(2), g.decidedBy}},
		{`insert into request_secrets (request_id, name, decision, source, airlock_digest, github_app_field, github_app_read_only, target_account, target_repositories) values ($1, $2, $3, $4, $5, $6, case when $6 then true end, nullif($7, ''), $8)`, []any{id(3), g.name, g.decision, g.source, g.digest, g.narrowed, g.target.Account, g.target.Repositories}},
		{`insert into grants (id, request_id, enrollment_id, expires_at, revoked_at) values ($1, $2, $3, ` + expires + `, ` + revoked + `)`, []any{id(4), id(3), id(2)}},
	} {
		if _, err := f.db.Pool.Exec(t.Context(), stmt.text, stmt.args...); err != nil {
			t.Fatalf("%s: %v", stmt.text, err)
		}
	}
}

// served is WIDGETS_APP as the broker of this fixture serves it.
func (f gateFixture) served(t *testing.T) policy.Secret {
	t.Helper()
	loader := policytest.Loader(memory.New(policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))))
	loader.Profiles = f.profiles(t, 1)
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	served, ok := loader.ApplyProfiles(raw).Secrets["WIDGETS_APP"]
	if !ok {
		t.Fatal("today's broker does not serve WIDGETS_APP")
	}
	return served
}

// TestPolicyGateReadsEachLiveGrantOfAGitHubApp: the kind of a grant, its lifetime and who decided it are in
// the database alone.
func TestPolicyGateReadsEachLiveGrantOfAGitHubApp(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	source := policy.TypeSource(policy.TypeGitHubApp, "fixture-id")
	account, repositories := record.Target{Account: "acme"}, record.Target{Account: "acme", Repositories: []string{"gadgets", "widgets"}}
	for i, g := range []storedGrant{
		{person: "one@example.com", name: "AUTOMATIC", source: source, digest: "digest-1", decision: "automatic"},
		{person: "two@example.com", name: "PERSON", source: source, digest: "digest-2", decision: "approval", decidedBy: "ada@example.com", target: account},
		{person: "three@example.com", name: "JUDGE", source: source, digest: "digest-3", decision: "approval", decidedBy: "judge:fixture-model"},
		{person: "four@example.com", name: "NARROWED", source: source, digest: "digest-4", decision: "automatic", narrowed: true, target: repositories},
		{person: "five@example.com", name: "REVOKED", source: source, decision: "automatic", ended: "revoked"},
		{person: "six@example.com", name: "EXPIRED", source: source, decision: "automatic", ended: "expired"},
		{person: "seven@example.com", name: "ANOTHER_TYPE", source: "memory:fixture", decision: "automatic"},
	} {
		f.grant(t, i+1, g)
	}
	evidence := f.evidence(t)
	seconds, readOnly := 60, true
	want := []struct {
		person, kind string
		held         requests.HeldName
	}{
		{"one@example.com", "automatic", requests.HeldName{Name: "AUTOMATIC", Source: source, ProfileDigest: "digest-1", Decision: "automatic", Lifetime: &seconds}},
		{"two@example.com", "person", requests.HeldName{Name: "PERSON", Source: source, ProfileDigest: "digest-2", Decision: "approval", DecidedBy: "ada@example.com", Target: account, Lifetime: &seconds}},
		{"three@example.com", "judge", requests.HeldName{Name: "JUDGE", Source: source, ProfileDigest: "digest-3", Decision: "approval", DecidedBy: "judge:fixture-model", Lifetime: &seconds}},
		{"four@example.com", "automatic", requests.HeldName{Name: "NARROWED", Source: source, ProfileDigest: "digest-4", Decision: "automatic", GitHubAppField: true, GitHubAppReadOnly: &readOnly, Target: repositories, Lifetime: &seconds}},
	}
	// The grant of the other type is counted as read, so it leaves the run known.
	if evidence.heldUnread || len(evidence.held) != len(want) {
		t.Fatalf("read %d grants, some unread: %t; want %d and none: %+v", len(evidence.held), evidence.heldUnread, len(want), evidence.held)
	}
	for i, w := range want {
		got := evidence.held[i]
		if !got.Requester.Person || got.Requester.Operator != w.person || len(got.Names) != 1 || !reflect.DeepEqual(got.Names[0], w.held) || got.Names[0].DecisionKind() != w.kind {
			t.Errorf("read %+v, want %s's %s grant %+v", got, w.person, w.kind, w.held)
		}
	}
}

// The gate counts the live grants apart from their names. A grant that the read of the names leaves out would
// be compared with nothing, so the run is then unknown, and says so without the grant's holder or name.
func TestPolicyGateReportsALiveGrantItDoesNotRead(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	served := f.served(t)
	f.grant(t, 1, storedGrant{person: "ada@example.com", name: "WIDGETS_APP", source: served.Source, digest: served.ProfileDigest, decision: "automatic"})
	if whole := f.evidence(t); whole.heldUnread || len(whole.held) != 1 {
		t.Fatalf("read %d grants, some unread: %t; want the one and none", len(whole.held), whole.heldUnread)
	}
	for _, stmt := range []string{
		`alter table launcher_credentials rename to all_launcher_credentials`,
		`create view launcher_credentials as select * from all_launcher_credentials where false`,
	} {
		if _, err := f.db.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	if part := f.evidence(t); !part.heldUnread || len(part.held) != 0 {
		t.Fatalf("read %d grants, some unread: %t; want none and one", len(part.held), part.heldUnread)
	}
	if line := f.run(t, 3); !strings.Contains(line, `"the names of each live grant"`) || !strings.Contains(line, `"differences":0`) {
		t.Fatalf("the run does not say what it could not read: %s", line)
	}
}

// TestPolicyGatePrintsNoCountOfStoppedGrants: one live grant that the conversion would stop and five of
// them give the same bytes, and none gives others.
func TestPolicyGatePrintsNoCountOfStoppedGrants(t *testing.T) {
	t.Parallel()
	run := func(stopped int) map[string]string {
		t.Helper()
		f := policyGateFixture(t)
		f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
			change, err := cedarconvert.Convert(in)
			change.Put.Policies = slices.DeleteFunc(change.Put.Policies, func(p policyrev.PolicyRow) bool { return p.ID == "converted/WIDGETS_APP/use/WIDGETS_APP/3" })
			return change, err
		}
		served := f.served(t)
		for i := range 6 {
			// A person approved the first ones. No broker releases the others to somebody who is not the owner.
			decision := "automatic"
			if i < stopped {
				decision = "approval"
			}
			f.grant(t, i+1, storedGrant{person: fmt.Sprintf("person-%d@example.com", i+1), name: "WIDGETS_APP", source: served.Source, digest: served.ProfileDigest, decision: decision, decidedBy: "ada@example.com"})
		}
		return f.printed(t, 1)
	}
	none, one, five := run(0), run(1), run(5)
	if strings.Contains(none["report"], "held grant") || !strings.Contains(one["report"], "held grant") {
		t.Fatalf("a stopped grant does not show, so this compares nothing; without one: %s\nwith one: %s", none["report"], one["report"])
	}
	for name := range one {
		if one[name] != five[name] {
			t.Errorf("%s tells one stopped grant from five:\n%s\n%s", name, one[name], five[name])
		}
	}
}

// Whether a grant is live, ended or was never made shows nowhere while the conversion keeps it. The last of
// these databases records nothing at all.
func TestPolicyGatePrintsTheSameWithAndWithoutALiveGrant(t *testing.T) {
	t.Parallel()
	run := func(ended string) map[string]string {
		t.Helper()
		f := policyGateFixture(t)
		served := f.served(t)
		if ended != "never made" {
			f.grant(t, 1, storedGrant{person: "ada@example.com", name: "WIDGETS_APP", source: served.Source, digest: served.ProfileDigest, decision: "automatic", ended: ended})
		}
		if live := len(f.evidence(t).held) != 0; live != (ended == "") {
			t.Fatalf("the gate read a live grant: %t, of one that is %q", live, ended)
		}
		return f.printed(t, 0)
	}
	live := run("")
	for _, ended := range []string{"revoked", "expired", "never made"} {
		for name, text := range run(ended) {
			if text != live[name] {
				t.Errorf("%s tells a live grant from one that is %s:\n%s\n%s", name, ended, live[name], text)
			}
		}
	}
}

// TestPolicyGatePrintsNoQueryAndNoOwnerValue: an exact query and a mistaken owner can hold anything, so
// neither is in any output, whatever the run finds. The marker is small letters and digits alone, which no
// encoding changes.
func TestPolicyGatePrintsNoQueryAndNoOwnerValue(t *testing.T) {
	t.Parallel()
	const (
		marker  = "zqmarker7415"
		row     = `{"method":"POST","pathExact":"/graphql","queryExact":"` + marker + `"}`
		key     = `"` + marker + ` x"`
		listing = `[{"name":"WIDGETS_APP","type":"github-app","owner":"ada@example.com"}]`
	)
	anotherQuery := func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(in)
		for i, p := range change.Put.Profiles {
			change.Put.Profiles[i].PrivateKind = json.RawMessage(strings.ReplaceAll(string(p.PrivateKind), marker, "mode=read"))
		}
		return change, err
	}
	for _, tc := range []struct {
		name, host, row, owners, listing string
		narrowed                         bool // Whether the row is the profile's own, beside a kind of the file that admits no query.
		ownersOnly                       bool
		convert                          func(cedarconvert.Inputs) (policyrev.PolicyChange, error)
		exit                             int
		says                             string // the reason, which shows that the run came as far as the text
	}{
		{name: "a query that stays", row: row, exit: 0},
		{name: "a query that the conversion changes", row: row, convert: anotherQuery, exit: 1, says: "another exact query"},
		{name: "a query on a host that no case uses", host: "api.example.com", row: row, exit: 3, says: "none can meet allow[1]"},
		{name: "a query in a row that the file cannot hold", row: strings.Replace(row, "pathExact", "pathPrefix", 1), exit: 3, says: "can set queryExact only with pathExact"},
		{name: "a query outside the rows of the profile's kind", row: row, narrowed: true, exit: 3, says: policy.ReasonProfileAllowOutsideKind},
		{name: "an owner value", owners: `{"WIDGETS_APP":"` + marker + `"}`, exit: 3, says: "WIDGETS_APP"},
		{name: "a table key", owners: `{"WIDGETS_APP":"ada@example.com",` + key + `:"ada@example.com"}`, exit: 3, says: "omitted 14 bytes"},
		{name: "an owner value, checked by itself", owners: `{"WIDGETS_APP":"` + marker + `"}`, ownersOnly: true, exit: 2, says: "WIDGETS_APP"},
		{name: "a table key, checked by itself", owners: `{` + key + `:"shared"}`, ownersOnly: true, exit: 2, says: "omitted 14 bytes"},
		{name: "a table key twice, checked by itself", owners: `{` + key + `:"` + marker + `",` + key + `:"` + marker + `"}`, ownersOnly: true, exit: 2, says: "BROKER_POLICY_GATE_OWNERS"},
		{name: "an owner value, checked with a listing", owners: `{"WIDGETS_APP":"` + marker + `"}`, listing: listing, ownersOnly: true, exit: 3, says: "WIDGETS_APP"},
		{name: "a table key, checked with a listing", owners: `{"WIDGETS_APP":"ada@example.com",` + key + `:"ada@example.com"}`, listing: listing, ownersOnly: true, exit: 3, says: "omitted 14 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := policyGateFixture(t)
			f.deps.convert = tc.convert
			if tc.row != "" {
				host := tc.host
				if host == "" {
					host = "api.github.com"
				}
				const repos = `{"method":"GET","pathPrefix":"/repos"}`
				kinds, proxy := "", `{"hosts":["`+host+`"],"headers":["Authorization"],"allow":[`+repos+`,`+tc.row+`]}`
				if tc.narrowed {
					kinds, proxy = `"kinds":[{"name":"github","hosts":["`+host+`"],"ways":["mint"],"allow":[`+repos+`]}],`, `"github","allow":[`+tc.row+`]`
					secret := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
					secret.Tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
					f.secrets(t, secret)
				}
				text := `{"generation":1,` + kinds + `"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"},"value":"token"},"proxy":` + proxy + `}]}`
				if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.owners != "" {
				f.owners(t, tc.owners)
			}
			var args []string
			if tc.ownersOnly {
				args = append(args, "--owners-only")
			}
			if tc.listing != "" {
				path := filepath.Join(t.TempDir(), "listing.json")
				if err := os.WriteFile(path, []byte(tc.listing), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--listing", path)
			}
			said := false
			for name, text := range f.printed(t, tc.exit, args...) {
				said = said || strings.Contains(text, tc.says)
				if strings.Contains(text, marker) {
					t.Errorf("%s holds the marker: %s", name, text)
				}
			}
			if !said {
				t.Errorf("no output says %q", tc.says)
			}
		})
	}
}
