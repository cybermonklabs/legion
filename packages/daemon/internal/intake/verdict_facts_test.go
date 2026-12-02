package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A pull request event on a branch that is no issue's decodes to the sighting of an outside pull
// request at its head, with GitHub's updated_at of the pull request, by which a sighting delivered
// late is ordered among the others: opened, reopened, moved by a push, or closed, merged or not,
// which the sighting says. Every other action of such a pull request, and one that names no head,
// is no fact. The decoder reads no verdict repository: the consumer acknowledges the sighting of a
// repository no verdict entry names with no transaction
// (TestLegionVerdictAnOutsidePullRequestIsAFactOnAVerdictRepositoryAlone).
func TestLegionVerdictAPullRequestOnNoIssueBranchDecodesAsOutside(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.pr.42"
	envelope := func(action, head string) []byte {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": action, "repo": "sjawhar/legion", "number": "42", "title": "a person's change",
			"author": "a-writer", "head_sha": head, "head_ref": "feature/faster-builds", "head_repo": "sjawhar/legion", "base_ref": "main",
			"merged": "false", "updated_at": "2026-11-22T18:04:05Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		return envelopeJSON(t, "outside-"+action, "github", string(payload))
	}
	outside := OutsidePullRequest{Repo: "sjawhar/legion", Number: 42, Branch: "feature/faster-builds", HeadSHA: "head-outside",
		UpdatedAt: time.Date(2026, 11, 22, 18, 4, 5, 0, time.UTC)}
	closed := outside
	closed.Closed = true
	for _, tc := range []struct {
		action, head string
		want         Fact
	}{
		{"opened", "head-outside", outside},
		{"reopened", "head-outside", outside},
		{"synchronize", "head-outside", outside},
		{"synchronize", "", nil},
		{"closed", "head-outside", closed},
		{"closed", "", nil},
		{"dequeued", "head-outside", nil},
		{"edited", "head-outside", nil},
	} {
		t.Run(tc.action+" at "+tc.head, func(t *testing.T) {
			got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, envelope(tc.action, tc.head))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !reflect.DeepEqual(got.Fact, tc.want) {
				t.Fatalf("fact = %#v, want %#v", got.Fact, tc.want)
			}
		})
	}
}

// reviewInState is the captured review envelope with its payload rewritten to carry a review id
// and state, as reviewRequestingChanges rewrites it.
func reviewInState(t *testing.T, id, state string) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(capturedGitHubEnvelope(t, "review.json"), &envelope); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	payload["review_id"], payload["state"] = id, state
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"], envelope["event_id"], envelope["dedupe_key"] = string(text), "review-"+id, "review-"+id
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// On a repository the daemon writes legion-verdict on (ConsumerSpec.VerdictRepositories), a pull
// request no recorded issue owns is a fact: its sighting, a fork's on an issue's branch among them,
// and each review of it, an approval's author read for write access as a request for changes' is,
// since a person's approval is that head's verdict. A checks settlement of it is still acknowledged
// with no transaction, as every pull request event of a repository no verdict entry names is.
func TestLegionVerdictAnOutsidePullRequestIsAFactOnAVerdictRepositoryAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = time.Minute
	var mu sync.Mutex
	var asked []string
	var applied []Fact
	spec.ReviewPermission = func(_ context.Context, review PullRequestReview) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, review.State)
		return true, nil
	}
	recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, fact)
		return Result{}, nil
	})
	onOtherBranch := func(name string) []byte {
		t.Helper()
		data := capturedGitHubEnvelope(t, name)
		other := bytes.ReplaceAll(data, []byte("legion/LEGION-208"), []byte("dependabot/go_modules/x"))
		if bytes.Equal(other, data) {
			t.Fatalf("%s names no issue branch to replace", name)
		}
		return other
	}
	// A fork's pull request on LEGION-208's branch: the captured event with another head_repo,
	// under an event id of its own, so it is no copy of the same event on another branch.
	forkOnIssueBranch := func(name string) []byte {
		t.Helper()
		data := capturedGitHubEnvelope(t, name)
		fork := bytes.ReplaceAll(data, []byte(`\"head_repo\":\"sjawhar/legion\"`), []byte(`\"head_repo\":\"contributor/legion\"`))
		if bytes.Equal(fork, data) {
			t.Fatalf("%s names no head repository to replace", name)
		}
		return bytes.ReplaceAll(fork, []byte("task315-"), []byte("fork-task315-"))
	}
	const (
		prSubject     = "notifications.github.sjawhar.legion.pr.42"
		reviewSubject = "notifications.github.sjawhar.legion.pr.42.review"
		checksSubject = "notifications.github.sjawhar.legion.pr.42.checks"
	)
	seen := func() ([]Fact, []string) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(applied), slices.Clone(asked)
	}

	t.Run("a repository no verdict entry names", func(t *testing.T) {
		stop := startConsume(t, js, spec, pool, recorder)
		defer stop()
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, prSubject, onOtherBranch("pr-opened.json")))
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, prSubject, forkOnIssueBranch("pr-opened.json")))
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, reviewSubject, reviewInState(t, "70", "approved")))
		if facts, reads := seen(); len(facts) != 0 || len(reads) != 0 {
			t.Fatalf("applied %#v and read the permission of %v, want nothing of an outside pull request there", facts, reads)
		}
	})

	t.Run("a verdict repository", func(t *testing.T) {
		withVerdicts := spec
		withVerdicts.VerdictRepositories = []ghrepo.Repository{ghrepo.MustParse("SJawhar/Legion")}
		stop := startConsume(t, js, withVerdicts, pool, recorder)
		defer stop()
		for _, event := range []struct {
			subject string
			body    []byte
		}{
			{prSubject, onOtherBranch("pr-synchronized.json")},
			{prSubject, forkOnIssueBranch("pr-synchronized.json")},
			{reviewSubject, reviewInState(t, "71", "approved")},
			{reviewSubject, reviewInState(t, "72", "changes_requested")},
			{reviewSubject, reviewInState(t, "73", "commented")},
			{checksSubject, capturedGitHubEnvelope(t, "checks.json")},
		} {
			assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, event.subject, event.body))
		}
		facts, reads := seen()
		if len(facts) != 5 {
			t.Fatalf("applied %#v, want the two sightings and the three reviews, and no checks settlement", facts)
		}
		if sighting, ok := facts[0].(OutsidePullRequest); !ok || sighting.Repo != "sjawhar/legion" || sighting.Number != 42 || sighting.Branch != "dependabot/go_modules/x" || sighting.HeadSHA == "" || sighting.Fork {
			t.Fatalf("the first fact = %#v, want the outside pull request at its head", facts[0])
		}
		if sighting, ok := facts[1].(OutsidePullRequest); !ok || sighting.Number != 42 || sighting.Branch != "legion/LEGION-208" || sighting.HeadSHA != "head-captured" || !sighting.Fork {
			t.Fatalf("the second fact = %#v, want the fork's pull request on the issue's branch at its head", facts[1])
		}
		for i, state := range []string{"approved", "changes_requested", "commented"} {
			review, ok := facts[i+2].(OutsideReview)
			if !ok || review.State != state || review.Number != 42 {
				t.Fatalf("fact %d = %#v, want the outside review in state %s", i+2, facts[i+2], state)
			}
			if want := state != "commented"; review.AuthorCanWrite != want {
				t.Fatalf("the %s review's AuthorCanWrite = %v, want %v", state, review.AuthorCanWrite, want)
			}
		}
		if !slices.Equal(reads, []string{"approved", "changes_requested"}) {
			t.Fatalf("the permission was read for %v, want the approval and the request for changes, and no comment", reads)
		}
	})
}

// dismissedReview is the captured review envelope as the listener publishes GitHub's dismissal of
// review id: the action dismissed and the state dismissed, with the commit the review read and its
// author as the captured review carries them, and no review id where id is empty.
func dismissedReview(t *testing.T, id string) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(reviewInState(t, id, "dismissed"), &envelope); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	payload["action"] = "dismissed"
	if id == "" {
		delete(payload, "review_id")
	}
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"], envelope["event_id"], envelope["dedupe_key"] = string(text), "dismissed-"+id, "dismissed-"+id
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// GitHub's dismissal of a review decodes to the dismissal of that review's id, with the commit it
// read and its author, for any pull request: a dismissed approval is no verdict. One that carries
// no review id names no review, and is no fact. Like a merge group, it is a fact only on a
// repository the daemon writes legion-verdict on, whoever's pull request it is, and the consumer
// acknowledges it with no transaction on every other repository.
func TestLegionVerdictADismissedReviewIsAFactOnAVerdictRepositoryAlone(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.pr.42.review"
	decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, dismissedReview(t, "74"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	dismissed, ok := decoded.Fact.(ReviewDismissed)
	if !ok || dismissed.Repo != "sjawhar/legion" || dismissed.Number != 42 || dismissed.ID != 74 || dismissed.CommitID == "" || dismissed.Author == "" {
		t.Fatalf("fact = %#v, want the dismissal of review 74 of pull request 42 with the commit it read and its author", decoded.Fact)
	}
	if decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, dismissedReview(t, "")); err != nil || decoded.Fact != nil {
		t.Fatalf("a dismissal with no review id decodes to %#v, %v; want no fact", decoded.Fact, err)
	}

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
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, subject, dismissedReview(t, "75")))
		if facts := seen(); len(facts) != 0 {
			t.Fatalf("applied %#v, want nothing of a dismissal there", facts)
		}
	})
	t.Run("a verdict repository", func(t *testing.T) {
		withVerdicts := spec
		withVerdicts.VerdictRepositories = []ghrepo.Repository{ghrepo.MustParse("SJawhar/Legion")}
		stop := startConsume(t, js, withVerdicts, pool, recorder)
		defer stop()
		assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), publish(t, js, subject, dismissedReview(t, "76")))
		facts := seen()
		if len(facts) != 1 {
			t.Fatalf("applied %#v, want the dismissal of review 76", facts)
		}
		if dismissed, ok := facts[0].(ReviewDismissed); !ok || dismissed.ID != 76 {
			t.Fatalf("applied %#v, want the dismissal of review 76", facts)
		}
	})
}
