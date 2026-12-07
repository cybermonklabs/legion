package main

//ci:reads packages/envoy/scripts/fixtures/github/pull-request-fork-opened.json TestAForkPullRequestReachesItsForkLaneAndNothingElseDoes posts it (forkLaneFixture)
//ci:reads packages/envoy/scripts/fixtures/github/pull-request-fork-deleted.json TestAForkPullRequestReachesItsForkLaneAndNothingElseDoes posts it (forkLaneFixture)
//ci:reads packages/envoy/scripts/fixtures/github/pull-request-opened.json TestAForkPullRequestReachesItsForkLaneAndNothingElseDoes posts it as the same-repository control (forkLaneFixture)

// A pull request whose head is not a branch of the repository itself is published on its fork
// lane, notifications.github.<owner>.<repo>.fork.pr.<n>, first, and then on its pr.<n> topic, under
// one event id and one dedupe key (contracts.GithubEnvelopes). This file drives that through the
// built binary, as rename_fanout_test.go drives a rename: one envoy-listener over a real
// nats-server with its /webhook/github route mounted, signed deliveries of the captured fixtures,
// and core-NATS subscribers shaped as a client's subscriptions are shaped. What it asserts is read
// off the stream in stream order and off those subscribers.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const forkLaneSecret = "fork-lane-fanout-secret"

// The topics the three deliveries are published on. Every subscription below names any owner and
// repository (`*.*`), so the same-repository control could reach a fork-lane subscriber whichever
// repository it names.
var (
	forkLaneSameRepoPR = contracts.GithubSubject("example-org", "example-repo", "pr.42")
	forkLaneFork       = contracts.GithubForkPullRequestSubject("cybermonklabs", "legion", "7169")
	forkLanePR         = contracts.GithubSubject("cybermonklabs", "legion", "pr.7169")
)

// A same-repository pull request reaches no fork-lane subscriber; a fork's pull request, open and
// again once its fork is deleted, reaches the fork-lane subscriber on its fork lane alone and the
// pull request subscriber on pr.<n> alone; and a subscriber of both lanes gets two frames for each
// fork delivery, the fork lane's first, carrying one event id, which is what lets a client show
// the event once.
func TestAForkPullRequestReachesItsForkLaneAndNothingElseDoes(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	// A client following the lane subscribes `….fork.pr.*`, as the controller does; these name any
	// owner and repository too. A literal, since the builders write a `*` owner or name as `_`.
	forkLane := "notifications.github.*.*.fork.pr.*"
	pullRequests := "notifications.github.*.*.pr.*"
	fork := subscribeRename(t, client, "F (the fork lane)", forkLane)
	own := subscribeRename(t, client, "P (pull requests' own topics)", pullRequests)
	both := subscribeRename(t, client, "B (both lanes)", forkLane, pullRequests)

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "fork-lane",
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+forkLaneSecret,
		"ENVOY_REVIEWER_APP_ID=1",
	)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)

	// Each delivery reaches the stream whole before the next is posted, so the stream's order is
	// one delivery at a time.
	postForkLaneWebhook(t, listener, "d-fork-lane-same-repository", forkLaneFixture(t, "pull-request-opened"))
	awaitForkLaneStream(t, client, 1)
	postForkLaneWebhook(t, listener, "d-fork-lane-fork", forkLaneFixture(t, "pull-request-fork-opened"))
	awaitForkLaneStream(t, client, 3)
	postForkLaneWebhook(t, listener, "d-fork-lane-deleted-fork", forkLaneFixture(t, "pull-request-fork-deleted"))
	frames := awaitForkLaneStream(t, client, 5)

	assertRenameSubjects(t, listener, "the stream", renameStoredSubjects(frames), []string{
		forkLaneSameRepoPR,
		forkLaneFork, forkLanePR,
		forkLaneFork, forkLanePR,
	})
	// The copy is the pull request's envelope with its topic changed and nothing else.
	assertRenameCopy(t, listener, "the fork's pull request", frames[2], frames[1])
	assertRenameCopy(t, listener, "the deleted fork's pull request", frames[4], frames[3])

	assertRenameSubjects(t, listener, "F (the fork lane)", renameMsgSubjects(fork.take(t, 2)), []string{forkLaneFork, forkLaneFork})
	assertRenameSubjects(t, listener, "P (pull requests' own topics)", renameMsgSubjects(own.take(t, 3)), []string{
		forkLaneSameRepoPR, forkLanePR, forkLanePR,
	})
	taken := both.take(t, 5)
	assertRenameSubjects(t, listener, "B (both lanes)", renameMsgSubjects(taken), []string{
		forkLaneSameRepoPR,
		forkLaneFork, forkLanePR,
		forkLaneFork, forkLanePR,
	})
	for _, pair := range [][2]int{{1, 2}, {3, 4}} {
		lane := renameDecode(t, listener, taken[pair[0]].Subject, taken[pair[0]].Data)
		pr := renameDecode(t, listener, taken[pair[1]].Subject, taken[pair[1]].Data)
		if lane.EventID == "" || lane.EventID != pr.EventID || lane.DedupeKey != pr.DedupeKey {
			t.Fatalf("B (both lanes): the frames on %s and %s carry event ids %q and %q and dedupe keys %q and %q, want one of each: a client subscribed to both lanes dedupes by them and would show this event twice\n%s",
				taken[pair[0]].Subject, taken[pair[1]].Subject, lane.EventID, pr.EventID, lane.DedupeKey, pr.DedupeKey, listener.Output.String())
		}
	}

	// Read the state, not a quiet window: the listener published every envelope of each delivery
	// before it answered the delivery's 200, and NATS hands the subscribers' connection each
	// message ahead of its answer to a later flush, so after the flush anything more for a
	// subscriber, the same-repository pull request on a fork lane above all, is already waiting.
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscribers' connection: %v", err)
	}
	for _, sub := range []*renameSub{fork, own, both} {
		select {
		case message := <-sub.msgs:
			t.Fatalf("%s received %q beyond the frames above, want nothing more\n%s", sub.name, message.Subject, listener.Output.String())
		default:
		}
	}
}

// forkLaneFixture is a GitHub delivery body of packages/envoy/scripts/fixtures/github, as GitHub
// sends it.
func forkLaneFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name+".json"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return body
}

// postForkLaneWebhook posts one signed pull_request delivery to the listener's /webhook/github
// route and requires the 200 that says every envelope of it was published.
func postForkLaneWebhook(t *testing.T, listener *listenerProcess, delivery string, body []byte) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(forkLaneSecret))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build the delivery %s: %v", delivery, err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	if status, answer := do(t, request); status != http.StatusOK {
		t.Fatalf("the delivery %s: status %d %q, want 200\n%s", delivery, status, answer, listener.Output.String())
	}
}

// awaitForkLaneStream waits for the stream to hold count messages on notifications.github.> and
// returns them in stream order.
func awaitForkLaneStream(t *testing.T, client *bus.Client, count int) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var frames []bus.StoredMessage
	testwait.Until(t, "the stream to hold "+strconv.Itoa(count)+" messages on notifications.github.>", func() ([]string, bool) {
		frames = renameStreamFrames(t, ctx, client)
		return renameStoredSubjects(frames), len(frames) >= count
	})
	return frames
}
