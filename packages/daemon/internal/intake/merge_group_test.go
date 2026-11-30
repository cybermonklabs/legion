package intake

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// mergeGroupSubject is the subject Envoy's listener publishes a merge group of sjawhar/legion on.
const mergeGroupSubject = "notifications.github.sjawhar.legion.merge_group"

// mergeGroupPayload is a merge_group event's payload as Envoy's listener publishes it: its kind,
// GitHub's action, the repository, and the group's head and base, each as the event names it. It
// carries no pull request's number: the group's head_ref names it.
func mergeGroupPayload() map[string]string {
	return map[string]string{
		"kind": "merge_group", "action": "checks_requested", "repo": "sjawhar/legion",
		"head_sha": "9e1c7d2a4b6f8e0c1d3a5b7c9e1f2a4b6c8d0e2f", "head_ref": "refs/heads/gh-readonly-queue/main/pr-1050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d",
		"base_sha": "7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d", "base_ref": "refs/heads/main",
	}
}

// mergeGroupEnvelope is payload in an Envoy envelope of event id.
func mergeGroupEnvelope(t *testing.T, id string, payload map[string]string) []byte {
	t.Helper()
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return envelopeJSON(t, id, "github", string(text))
}

// A merge_group event, as Envoy's listener publishes it on the repository's merge_group subject,
// decodes to the MergeGroup of the pull request its head_ref names, gh-readonly-queue/<base>/
// pr-<number>-<sha>, whose base may itself hold slashes, at the group's own commit, with GitHub's
// action: checks_requested and destroyed alike, since the handler decides what each asks. One whose
// ref names no pull request, no action or no commit is no fact, and so is one of a repository the
// daemon does not hear. One that asks for its checks and whose ref names no pull request is the
// unnamed group the consumer warns of; a destroyed one is not, since nothing waits on it.
func TestLegionVerdictMergeGroupDecodesToThePullRequestItsRefNames(t *testing.T) {
	t.Parallel()
	with := func(key, value string) map[string]string {
		payload := mergeGroupPayload()
		if value == "" {
			delete(payload, key)
		} else {
			payload[key] = value
		}
		return payload
	}
	const unnamedRef = "refs/heads/gh-readonly-queue/main/entry-1050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d"
	requested := MergeGroup{Repo: "sjawhar/legion", Number: 1050, Action: "checks_requested", HeadSHA: "9e1c7d2a4b6f8e0c1d3a5b7c9e1f2a4b6c8d0e2f"}
	destroyed := requested
	destroyed.Action = "destroyed"
	onRelease := requested
	onRelease.Number = 7
	unnamed := &unnamedGroup{repo: "sjawhar/legion", ref: unnamedRef, sha: requested.HeadSHA}
	for _, tc := range []struct {
		name    string
		payload map[string]string
		want    Fact
		unnamed *unnamedGroup
	}{
		{"checks_requested", mergeGroupPayload(), requested, nil},
		{"destroyed", with("action", "destroyed"), destroyed, nil},
		{"a base that holds slashes", with("head_ref", "refs/heads/gh-readonly-queue/release/2.0/pr-7-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d"), onRelease, nil},
		{"a ref that names no pull request", with("head_ref", unnamedRef), nil, unnamed},
		{"a ref whose number begins with a zero", with("head_ref", "refs/heads/gh-readonly-queue/main/pr-01050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d"),
			nil, &unnamedGroup{repo: "sjawhar/legion", ref: "refs/heads/gh-readonly-queue/main/pr-01050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d", sha: requested.HeadSHA}},
		{"no ref at all", with("head_ref", ""), nil, &unnamedGroup{repo: "sjawhar/legion", sha: requested.HeadSHA}},
		{"a destroyed group whose ref names no pull request", func() map[string]string {
			payload := with("head_ref", unnamedRef)
			payload["action"] = "destroyed"
			return payload
		}(), nil, nil},
		{"no action", with("action", ""), nil, nil},
		{"no commit", with("head_sha", ""), nil, nil},
		{"a repository the daemon does not hear", with("repo", "acme/widgets"), nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeMessage(mergeGroupSubject, "CAPTURE", capturedRepositories, mergeGroupEnvelope(t, "merge-group", tc.payload))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !reflect.DeepEqual(got.Fact, tc.want) || !reflect.DeepEqual(got.UnnamedGroup, tc.unnamed) || len(got.Unread) != 0 {
				t.Fatalf("decoded %#v, unnamed %#v, unread %v; want %#v, unnamed %#v, nothing unread", got.Fact, got.UnnamedGroup, got.Unread, tc.want, tc.unnamed)
			}
		})
	}
}

// A merge group is a fact only on a repository the daemon writes legion-verdict on
// (ConsumerSpec.VerdictRepositories), as an outside pull request's sighting is: on every other
// heard repository nothing writes legion-verdict, so the consumer acknowledges it with no
// transaction under the fact lock (ApplyFact), rather than running every handler for a fact the
// merge group's handler then drops.
func TestLegionVerdictAMergeGroupIsAFactOnAVerdictRepositoryAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = time.Minute
	var mu sync.Mutex
	var applied []Fact
	recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, fact)
		return Result{}, nil
	})
	seen := func() []Fact {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(applied)
	}

	t.Run("a repository no verdict entry names", func(t *testing.T) {
		stop := startConsume(t, js, spec, pool, recorder)
		defer stop()
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project),
			publish(t, js, mergeGroupSubject, mergeGroupEnvelope(t, "merge-group-1", mergeGroupPayload())))
		if facts := seen(); len(facts) != 0 {
			t.Fatalf("applied %#v, want nothing of a merge group there", facts)
		}
	})

	t.Run("a verdict repository", func(t *testing.T) {
		withVerdicts := spec
		withVerdicts.VerdictRepositories = []ghrepo.Repository{ghrepo.MustParse("SJawhar/Legion")}
		stop := startConsume(t, js, withVerdicts, pool, recorder)
		defer stop()
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project),
			publish(t, js, mergeGroupSubject, mergeGroupEnvelope(t, "merge-group-2", mergeGroupPayload())))
		want := MergeGroup{Repo: "sjawhar/legion", Number: 1050, Action: "checks_requested", HeadSHA: "9e1c7d2a4b6f8e0c1d3a5b7c9e1f2a4b6c8d0e2f"}
		if facts := seen(); len(facts) != 1 || facts[0] != Fact(want) {
			t.Fatalf("applied %#v, want the merge group %#v", facts, want)
		}
	})
}

// unnamedGroupWarning is what the consumer logs of a merge group on a verdict repository whose
// head_ref names no pull request.
const unnamedGroupWarning = "intake: a merge group's head_ref names no pull request, so legion-verdict is not written on its commit"

// A merge group whose head_ref names no pull request asks for checks on a commit the daemon cannot
// decide, so it is no fact. On a verdict repository, where the queue then waits on legion-verdict
// until its timeout, the consumer warns of it, naming the ref and the commit; on any other
// repository nothing writes legion-verdict, and it says nothing.
func TestLegionVerdictAMergeGroupNamingNoPullRequestIsWarnedOf(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	const ref = "refs/heads/gh-readonly-queue/main/entry-1050-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d"
	payload := mergeGroupPayload()
	payload["head_ref"] = ref
	sha := payload["head_sha"]
	for _, tc := range []struct {
		name     string
		verdicts []ghrepo.Repository
		warned   bool
	}{
		{"a repository no verdict entry names", nil, false},
		{"a verdict repository", []ghrepo.Repository{ghrepo.MustParse("SJawhar/Legion")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.AckWait = time.Minute
			spec.VerdictRepositories = tc.verdicts
			var mu sync.Mutex
			var applied []Fact
			stop := startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				mu.Lock()
				defer mu.Unlock()
				applied = append(applied, fact)
				return Result{}, nil
			}))
			defer stop()
			assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, mergeGroupSubject,
				mergeGroupEnvelope(t, "merge-group-unnamed-"+strconv.FormatBool(tc.warned), maps.Clone(payload))))
			mu.Lock()
			facts := slices.Clone(applied)
			mu.Unlock()
			if len(facts) != 0 {
				t.Fatalf("applied %#v, want nothing of a merge group that names no pull request", facts)
			}
			var lines []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, unnamedGroupWarning) {
					lines = append(lines, line)
				}
			}
			if !tc.warned {
				if len(lines) != 0 {
					t.Fatalf("lines = %q, want none on a repository nothing writes legion-verdict on", lines)
				}
				return
			}
			if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "head_ref="+ref) ||
				!strings.Contains(lines[0], "head_sha="+sha) || !strings.Contains(lines[0], "repository=sjawhar/legion") {
				t.Fatalf("lines = %q, want one warning naming the ref %s, the commit %s and the repository", lines, ref, sha)
			}
		})
	}
}
