// packages/envoy/cmd/cipher/replaces_test.go
//
// A grant the run form runs its command under, as the real broker (ciphertest's rig, its handlers
// on a real Postgres) and this binary answer it: the command is told the grant's id and end, and
// --replaces asks for a successor of a grant, on the run form and on the request form. Every
// session here is the rig operator's, enrolled straight into the rig's store, so its agent-tier
// secrets are granted at once.
package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// successorTTL is the lifetime every grant a successor is asked for here lasts: a successor
// request signs the lifetime of the grant it replaces, or the broker refuses it REQUEST_INVALID.
const successorTTL = "1h"

// rigSession is the key dir of a new live session of the rig operator's.
func rigSession(t *testing.T, rig *ciphertest.Rig) string {
	t.Helper()
	enrollmentID, key := rig.NewSession(t, rig.Operator)
	return writeKeyDir(t, key, enrollmentID)
}

// runUnderGrant runs agent-secrets words -- env against the rig as the session of keyDir, with
// parent after the environment runAgentSecrets gives it, and answers the command's environment,
// failing t at once unless the command ran.
func runUnderGrant(t *testing.T, binary string, rig *ciphertest.Rig, keyDir string, parent []string, words ...string) []string {
	t.Helper()
	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, parent, slices.Concat(words, []string{"--", "env"})...)
	child := envEntries(stdout)
	if exit != 0 || child == nil {
		t.Fatalf("%q: exit %d, stderr %q; want exit 0 and the command run", words, exit, stderr)
	}
	return child
}

// grantOf is the one CIPHER_GRANT_ID child holds, failing t at once unless it holds one.
func grantOf(t *testing.T, child []string) string {
	t.Helper()
	ids := childValues(child, "CIPHER_GRANT_ID")
	if len(ids) != 1 || ids[0] == "" {
		t.Fatalf("the command's CIPHER_GRANT_ID: %s; want one grant id", shownValues(ids))
	}
	return ids[0]
}

// liveGrants is each live grant of the session of keyDir, by id, with its end, nil for a grant
// that lasts until the session ends, as `agent-secrets self --json` reads them from the broker.
func liveGrants(t *testing.T, binary string, rig *ciphertest.Rig, keyDir string) map[string]*time.Time {
	t.Helper()
	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "self", "--json")
	if exit != 0 {
		t.Fatalf("self --json: exit %d, stderr %q; want exit 0", exit, stderr)
	}
	var self SelfResult
	if err := json.Unmarshal([]byte(stdout), &self); err != nil {
		t.Fatalf("self --json printed %q: %v", stdout, err)
	}
	grants := make(map[string]*time.Time, len(self.Grants))
	for _, grant := range self.Grants {
		grants[grant.GrantID] = grant.ExpiresAt
	}
	return grants
}

// putUntilTheSessionEnds puts SESSION_AUTO_SECRET in the rig's store and has the broker read it: an
// agent-tier secret of the rig operator's tagged default-grant=session, whose grant, asked for with
// no --ttl, lasts until its session ends.
func putUntilTheSessionEnds(t *testing.T, rig *ciphertest.Rig) {
	t.Helper()
	secret := policytest.Secret("SESSION_AUTO_SECRET", rig.Operator, policy.TierAgent, "session-auto-secret-v1")
	secret.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	rig.Secrets.Put(secret)
	if status, body := rig.Reread(t, "SESSION_AUTO_SECRET"); status != http.StatusOK {
		t.Fatalf("reread SESSION_AUTO_SECRET = %d %s", status, body)
	}
}

// brokerRefusal is the one line a form whose refusals start with prefix exits 1 with when the
// broker refuses its request with code: the broker's words, its code, the answer id where the
// broker records one, and where the run asked.
func brokerRefusal(prefix, code string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `: .+ \(` + code + `\)( \(answer [^)]+\))?; asked the broker AGENT_SECRETS_URL names( \([^)]+\))?\n$`)
}

// TestReplacesAsksForASuccessor: --replaces sends the grant it names as the request's replaces, so
// the broker hands back a successor, a grant other than the one named that ends later, where a
// request of the same names and lifetime without it gets the live grant back. The run form runs
// its command under the successor, and the request form answers it; the replaced grant stays live.
// Each successor the broker refuses exits 1 with the broker's line, runs nothing and writes no
// grant: another session's grant (NOT_FOUND, by both forms; the session that holds it gets its
// successor), another lifetime (REQUEST_INVALID), a grant that lasts until its session ends
// (GRANT_NEVER_ENDS), and a grant that already ends after any successor would (SUCCESSOR_NOT_LATER).
// An empty --replaces names no grant, and both forms exit 2 before they ask anything.
func TestReplacesAsksForASuccessor(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	putUntilTheSessionEnds(t, rig)
	binary := buildAgentSecrets(t)
	keyDir := rigSession(t, rig)

	first := grantOf(t, runUnderGrant(t, binary, rig, keyDir, nil, "TEST_AUTO_SECRET", "--ttl", successorTTL))
	second := grantOf(t, runUnderGrant(t, binary, rig, keyDir, nil, "TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", first))
	stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "request", "TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", second, "--json")
	var answer RequestResult
	if exit != 0 || json.Unmarshal([]byte(stdout), &answer) != nil || answer.State != "granted" || answer.GrantID == nil {
		t.Fatalf("request --replaces %s: exit %d, stdout %q, stderr %q; want exit 0 and a granted answer naming its grant", second, exit, stdout, stderr)
	}
	third := *answer.GrantID

	ends := liveGrants(t, binary, rig, keyDir)
	for _, step := range []struct{ form, replaced, successor string }{
		{"the run form", first, second},
		{"the request form", second, third},
	} {
		if step.successor == step.replaced {
			t.Errorf("%s: --replaces %s answered that grant itself, want a successor", step.form, step.replaced)
			continue
		}
		replacedEnd, successorEnd := ends[step.replaced], ends[step.successor]
		if replacedEnd == nil || successorEnd == nil || !successorEnd.After(*replacedEnd) {
			t.Errorf("%s: the replaced grant %s ends %v and its successor %s %v; want both live, the successor ending later", step.form, step.replaced, replacedEnd, step.successor, successorEnd)
		}
	}

	otherKeyDir := rigSession(t, rig)
	foreign := grantOf(t, runUnderGrant(t, binary, rig, otherKeyDir, nil, "TEST_AUTO_SECRET", "--ttl", successorTTL))
	// grantOfItsOwn is a row's replaced: the grant a run of words gives the row's own session.
	grantOfItsOwn := func(words ...string) func(t *testing.T, keyDir string) string {
		return func(t *testing.T, keyDir string) string {
			return grantOf(t, runUnderGrant(t, binary, rig, keyDir, nil, words...))
		}
	}
	// Each row runs as a session of its own, and GRANT in its words stands for what its replaced
	// answers for that session.
	for _, row := range []struct {
		name     string
		replaced func(t *testing.T, keyDir string) string
		words    []string
		exit     int
		line     *regexp.Regexp
	}{
		{"another session's grant", func(*testing.T, string) string { return foreign },
			[]string{"TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", "GRANT", "--", "env"}, 1, brokerRefusal("agent-secrets", "NOT_FOUND")},
		{"another session's grant, asked for by the request form", func(*testing.T, string) string { return foreign },
			[]string{"request", "TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", "GRANT"}, 1, brokerRefusal("agent-secrets request", "NOT_FOUND")},
		{"another lifetime", grantOfItsOwn("TEST_AUTO_SECRET", "--ttl", successorTTL),
			[]string{"TEST_AUTO_SECRET", "--ttl", "2h", "--replaces", "GRANT", "--", "env"}, 1, brokerRefusal("agent-secrets", "REQUEST_INVALID")},
		{"a grant that lasts until its session ends", grantOfItsOwn("SESSION_AUTO_SECRET"),
			[]string{"SESSION_AUTO_SECRET", "--replaces", "GRANT", "--", "env"}, 1, brokerRefusal("agent-secrets", "GRANT_NEVER_ENDS")},
		{"a grant that ends after any successor would", func(t *testing.T, keyDir string) string {
			grant := grantOfItsOwn("TEST_AUTO_SECRET", "--ttl", successorTTL)(t, keyDir)
			tag, err := rig.Store.Pool.Exec(testwait.Context(t), `update grants set expires_at = now() + interval '2 hours' where id = $1`, grant)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("move the end of grant %s two hours out: %v (%d rows)", grant, err, tag.RowsAffected())
			}
			return grant
		}, []string{"TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", "GRANT", "--", "env"}, 1, brokerRefusal("agent-secrets", "SUCCESSOR_NOT_LATER")},
		{"an empty --replaces", func(*testing.T, string) string { return "" },
			[]string{"TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", "GRANT", "--", "env"}, exitUsageError, regexp.MustCompile(`^agent-secrets: --replaces names no grant\n$`)},
		{"an empty --replaces on the request form", func(*testing.T, string) string { return "" },
			[]string{"request", "TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", "GRANT"}, exitUsageError, regexp.MustCompile(`^agent-secrets request: --replaces names no grant\n$`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			keyDir := rigSession(t, rig)
			grant := row.replaced(t, keyDir)
			words := slices.Clone(row.words)
			words[slices.Index(words, "GRANT")] = grant
			before := slices.Sorted(maps.Keys(liveGrants(t, binary, rig, keyDir)))
			stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, words...)
			if exit != row.exit || stdout != "" || !row.line.MatchString(stderr) {
				t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit %d, nothing run, and one line matching %s", words, exit, stdout, stderr, row.exit, row.line)
			}
			if after := slices.Sorted(maps.Keys(liveGrants(t, binary, rig, keyDir))); !slices.Equal(after, before) {
				t.Errorf("%q: the session held grants %q and holds %q after it, want no grant written", words, before, after)
			}
		})
	}
	if own := grantOf(t, runUnderGrant(t, binary, rig, otherKeyDir, nil, "TEST_AUTO_SECRET", "--ttl", successorTTL, "--replaces", foreign)); own == foreign {
		t.Errorf("--replaces %s from the session that holds it answered that grant itself, want a successor", foreign)
	}
}

// TestTheChildIsToldItsGrantAndItsEnd: the run form's command holds CIPHER_GRANT_ID, the id of the
// grant it runs under, and CIPHER_GRANT_EXPIRES_AT, that grant's end in RFC 3339 as `self` prints
// it, or empty for a grant that lasts until its session ends; each once, in place of what the
// command would inherit from a run around it. The truth is the session's one live grant as the
// broker lists it. NAME=CIPHER_GRANT_ID is refused before anything is asked, exit 2.
func TestTheChildIsToldItsGrantAndItsEnd(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	putUntilTheSessionEnds(t, rig)
	binary := buildAgentSecrets(t)
	outer := []string{"CIPHER_GRANT_ID=0f3b6c2e-5a1d-4e7f-9b80-2c4d6e8f0a1b", "CIPHER_GRANT_EXPIRES_AT=2000-01-01T00:00:00Z"}

	for _, row := range []struct {
		name  string
		words []string
		ends  bool
	}{
		{"a grant with an end", []string{"TEST_AUTO_SECRET", "--ttl", "1h"}, true},
		{"a grant that lasts until its session ends", []string{"SESSION_AUTO_SECRET"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keyDir := rigSession(t, rig)
			child := runUnderGrant(t, binary, rig, keyDir, outer, row.words...)
			grants := liveGrants(t, binary, rig, keyDir)
			if len(grants) != 1 {
				t.Fatalf("the session holds grants %v, want the run's one", grants)
			}
			for id, end := range grants {
				if row.ends != (end != nil) {
					t.Fatalf("the run's grant %s ends %v; want an end: %t", id, end, row.ends)
				}
				want := ""
				if end != nil {
					want = end.Format(time.RFC3339)
				}
				requireChildValue(t, child, "CIPHER_GRANT_ID", id)
				requireChildValue(t, child, "CIPHER_GRANT_EXPIRES_AT", want)
			}
		})
	}
	t.Run("NAME=CIPHER_GRANT_ID", func(t *testing.T) {
		t.Parallel()
		keyDir := rigSession(t, rig)
		stdout, stderr, exit := runAgentSecrets(t, binary, rig.URL, keyDir, nil, "TEST_AUTO_SECRET=CIPHER_GRANT_ID", "--", "env")
		const want = "agent-secrets: TEST_AUTO_SECRET=CIPHER_GRANT_ID names CIPHER_GRANT_ID, which the run writes itself with its grant's id; nothing was asked\n"
		if exit != exitUsageError || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, nothing run, and stderr %q", exit, stdout, stderr, exitUsageError, want)
		}
		if grants := liveGrants(t, binary, rig, keyDir); len(grants) != 0 {
			t.Errorf("the session holds grants %v, want none: nothing was to be asked", grants)
		}
	})
}
