package intake

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// headRepositoryActions are the pull-request actions on an issue's branch the decoder reads, and
// edited, which it makes no fact of.
var headRepositoryActions = []string{"opened", "reopened", "synchronize", "edited", "closed", "dequeued", "review_requested", "review_request_removed"}

// headRepositoryPayload is a pull-request event of repo on LEGION-208's branch for action, whose
// head_repo is head, or none when head is noHeadRepo.
func headRepositoryPayload(t *testing.T, repo, action string, head any) []byte {
	t.Helper()
	payload := map[string]any{"kind": "pr", "repo": repo, "number": "42", "action": action,
		"head_ref": "legion/LEGION-208", "head_sha": "head", "head_repo": head, "merged": "true", "merge_commit_sha": "merge"}
	if _, absent := head.(noHeadRepo); absent {
		delete(payload, "head_repo")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// noHeadRepo stands for a payload that carries no head_repo key at all.
type noHeadRepo struct{}

// A pull request's branch is a branch of its head repository, so a fork can name one as an issue's
// branch is named. A pull-request event of a heard repository is an issue's fact only when its
// head_repo is that same repository, compared without case: the event's repo and head_repo are the
// names GitHub holds both repositories under at that moment, so after a transfer a repository at
// the old name is another repository, even where the daemon hears both names of a configured
// rename. An event whose head_repo is another repository, or names none (GitHub sends null once a
// fork is deleted, and a listener before legion-envoy-v29.1.0 sent none), is no issue's fact,
// whatever its action: nothing of it reaches the workflow, which finds the issue by the branch
// name. Its pull request is a fork's, whatever its branch is named, so where it opens, reopens,
// moves or closes it is the sighting of that outside pull request at its head with Fork set, as on
// a branch of no issue; every other action is no fact.
func TestAPullRequestWithoutItsOwnHeadRepositoryIsAForksSighting(t *testing.T) {
	t.Parallel()
	transferred := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("cybermonklabs/legion")}
	sighted := []string{"opened", "reopened", "synchronize", "closed"}
	for _, head := range []struct {
		name  string
		repo  string
		value any
	}{
		{"fork", "sjawhar/legion", "contributor/legion"},
		{"empty", "sjawhar/legion", ""},
		{"deleted repository", "sjawhar/legion", nil},
		{"unreadable", "sjawhar/legion", 42},
		{"absent", "sjawhar/legion", noHeadRepo{}},
		{"the old name after a transfer", "cybermonklabs/legion", "sjawhar/legion"},
	} {
		for _, action := range headRepositoryActions {
			t.Run(head.name+"/"+action, func(t *testing.T) {
				subject := "notifications.github." + strings.ReplaceAll(head.repo, "/", ".") + ".pr.42"
				decoded, err := decodeMessage(subject, "CAPTURE", transferred,
					envelopeJSON(t, "head-repository", "github", string(headRepositoryPayload(t, head.repo, action, head.value))))
				var want Fact
				if slices.Contains(sighted, action) {
					want = OutsidePullRequest{Repo: head.repo, Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", Fork: true, Closed: action == "closed"}
				}
				if err != nil || !reflect.DeepEqual(decoded.Fact, want) {
					t.Fatalf("%s of %s with head repository %v decoded to %#v, %v; want %#v and no error", action, head.repo, head.value, decoded.Fact, err, want)
				}
			})
		}
	}
	// The control: the same events with the event's own repository as head_repo, in other
	// capitals, are the issue's facts, each but edited, and none an outside pull request's sighting.
	for _, action := range headRepositoryActions {
		t.Run("own repository/"+action, func(t *testing.T) {
			decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories,
				envelopeJSON(t, "head-repository", "github", string(headRepositoryPayload(t, "sjawhar/legion", action, "SJAWHAR/Legion"))))
			_, outside := decoded.Fact.(OutsidePullRequest)
			if err != nil || (decoded.Fact == nil) != (action == "edited") || outside {
				t.Fatalf("%s with the event's own repository as head decoded to %T, %v; want an issue's fact for every action but edited", action, decoded.Fact, err)
			}
		})
	}
}

// A pull request on a branch of no issue, a task's branch among them, is an outside pull request's
// sighting, and the same rule as an issue's branch's tells whether its head is a fork's: it is
// unless its head_repo names the event's repository. A head_repo that names none, as GitHub sends
// once a fork is deleted, is a fork's, as GitHub's REST answer (HeadInBase) and the sweep's listing
// (isCrossRepository) read such a pull request.
func TestAnOutsidePullRequestsSightingSaysWhetherItsHeadIsAForks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		head any
		fork bool
	}{
		{"a fork", "contributor/legion", true},
		{"the event's own repository", "SJAWHAR/Legion", false},
		{"absent", noHeadRepo{}, true},
		{"empty", "", true},
		{"deleted repository", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"kind": "pr", "repo": "sjawhar/legion", "number": "42", "action": "opened",
				"head_ref": "legion/LEGION-208.tests", "head_sha": "head", "head_repo": tc.head}
			if _, absent := tc.head.(noHeadRepo); absent {
				delete(payload, "head_repo")
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories,
				envelopeJSON(t, "outside-fork", "github", string(body)))
			sighting, ok := decoded.Fact.(OutsidePullRequest)
			if err != nil || !ok || sighting.Fork != tc.fork || sighting.Branch != "legion/LEGION-208.tests" {
				t.Fatalf("the pull request decoded to %+v, %v; want an outside pull request's sighting with Fork %v", decoded.Fact, err, tc.fork)
			}
		})
	}
}

// foreignHeadLine is the message of the consumer's line for a pull request on an issue's branch
// whose head is in another repository.
const foreignHeadLine = "intake: a pull request on an issue's branch is no issue's: its head is not in the event's repository"

// A pull request on an issue's branch whose head is in another repository is no issue's fact, and
// the consumer says so rather than leave the issue's workflow without it in silence: at INFO naming
// the other repository, and at WARN when the event names none, which is a deleted fork or a
// listener before legion-envoy-v29.1.0, of whose pull-request events no issue gets any. The event is
// the fork's sighting, which a repository no verdict entry names acknowledges with no transaction.
// A fork's pull request on any other branch logs no line, as every pull request on a branch of no
// issue does.
func TestAConsumedPullRequestWhoseHeadIsInAnotherRepositoryIsLogged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, level, headRepo string
		head                  any
	}{
		{name: "a fork", level: "level=INFO", head: "contributor/legion", headRepo: "head_repo=contributor/legion"},
		{name: "no head repository", level: "level=WARN", head: noHeadRepo{}, headRepo: `head_repo=""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			ctx, spec, names, dropped := dropConsumer(t, logs)
			var acks atomic.Int64
			message := deliveredMessage{unexpectedMessage: unexpectedMessage{t: t}, subject: "notifications.github.sjawhar.legion.pr.42",
				data: envelopeJSON(t, "dropped-head", "github", string(headRepositoryPayload(t, "sjawhar/legion", "opened", tc.head))), acks: &acks}
			decoded, err := decodeMessage(message.subject, "CAPTURE", capturedRepositories, message.data)
			if sighting, ok := decoded.Fact.(OutsidePullRequest); err != nil || !ok || !sighting.Fork {
				t.Fatalf("the pull request decoded to %#v, %v; want the fork's sighting to acknowledge and log", decoded.Fact, err)
			}
			if !consumeDropped(ctx, message, spec, nil, names, dropped) || acks.Load() != 1 {
				t.Fatalf("the pull request was not acknowledged once (%d); the consumer's log:\n%s", acks.Load(), logs)
			}
			requireLogLine(t, logs, tc.level, `msg="`+foreignHeadLine+`"`, "event_id=dropped-head", "branch=legion/LEGION-208", tc.headRepo)
		})
	}
	t.Run("a fork's pull request on a branch of no issue", func(t *testing.T) {
		t.Parallel()
		logs := &lockedBuffer{}
		ctx, spec, names, dropped := dropConsumer(t, logs)
		payload := map[string]any{"kind": "pr", "repo": "sjawhar/legion", "number": "42", "action": "opened",
			"head_ref": "contributor-change", "head_sha": "head", "head_repo": "contributor/legion"}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var acks atomic.Int64
		message := deliveredMessage{unexpectedMessage: unexpectedMessage{t: t}, subject: "notifications.github.sjawhar.legion.pr.42",
			data: envelopeJSON(t, "other-branch", "github", string(body)), acks: &acks}
		if !consumeDropped(ctx, message, spec, nil, names, dropped) || acks.Load() != 1 {
			t.Fatalf("the pull request was not acknowledged once (%d); the consumer's log:\n%s", acks.Load(), logs)
		}
		if strings.Contains(logs.String(), foreignHeadLine) {
			t.Fatalf("a pull request on a branch of no issue logged its head repository:\n%s", logs)
		}
	})
}
