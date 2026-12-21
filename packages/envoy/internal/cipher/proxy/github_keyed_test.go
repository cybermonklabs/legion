// packages/envoy/internal/cipher/proxy/github_keyed_test.go
//
// The rows about the keys of GitHub writes (github_keyed.go) on the wire: each sends writes through
// the whole proxy to a stand-in of GitHub's write routes (githubWriteStand,
// github_keyed_stand_test.go), with the keys in a Postgres database of the row's own (storetest),
// and asserts what the stand-in was sent. A retry after an uncertain outcome writes once in every
// class: a marker-class write is found by its marker, a repeat_safe write is sent again, an
// unmarked write is read from its run or answered unknown. What a write is, which no row here sends,
// is github_keyed_class_test.go's.
package proxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keyedComments is the REST route of issue 7's comments in acme/a.
const keyedComments = "/repos/acme/a/issues/7/comments"

// keyedRig is a rig whose one name serves api.github.com, with the keys in a database of the row's
// own and the stand-in answering as GitHub's write routes. Where app is, the name is an App
// installation's: its grant holds one installation's slot, acme's (requests.GitHubSlot), so the
// chooser reads each call's account from the call (chooseGitHubAccount). Otherwise it is a stored
// token with no github block, as the secret of the repositories outside the App's installations is.
func keyedRig(t *testing.T, o Options, app bool, wrap ...func(net.Conn) net.Conn) (*rig, *store.Store, *githubWriteStand) {
	t.Helper()
	if app {
		return keyedRigOf(t, o, requests.GitHubSlot("acme"), requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueInstallations}, wrap...)
	}
	return keyedRigOf(t, o, requests.SlotValue, requests.AirlockSecret{}, wrap...)
}

// keyedRigOf is keyedRig whose name secret serves through slot, which holds workerValue. Its
// grant's enrollment is a UUID, as every enrollment's is.
func keyedRigOf(t *testing.T, o Options, slot string, secret requests.AirlockSecret, wrap ...func(net.Conn) net.Conn) (*rig, *store.Store, *githubWriteStand) {
	t.Helper()
	st := storetest.Open(t)
	o.WriteKeys = st
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind(workerKind, []string{conditionalHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, workerKind)},
	}
	r := newServedRig(t, []string{conditionalHost}, rules, o, wrap...)
	conn := testConnection()
	conn.EnrollmentID = uuid.NewString()
	if slot != requests.SlotValue {
		conn.Names = map[string]requests.AirlockGrantName{workerName: {Type: secret.Type, Slots: map[string]string{slot: workerPlaceholder}}}
	}
	secret.Slots = map[string]string{slot: workerValue}
	r.grants.setConnection(workerPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: secret})
	stand := newGitHubWriteStand(r.proxy.clock)
	r.answerWith(stand.answer)
	return r, st, stand
}

// keyedHeaders is the headers gh sends a write with: the worker's placeholder, and for a GraphQL
// call, which names its repository by node id alone, the Cipher-Repository header the chooser
// reads it by.
func keyedHeaders(path string) []string {
	headers := []string{"Authorization", "token " + workerPlaceholder, "Content-Type", "application/json"}
	if path == "/graphql" {
		headers = append(headers, "Cipher-Repository", "acme/a")
	}
	return headers
}

// keyedCall sends one write through the rig with the worker's placeholder, as gh sends it.
func keyedCall(r *rig, client *http.Client, method, path, body string) (*http.Response, string) {
	r.t.Helper()
	return r.do(client, method, "https://"+conditionalHost+path, body, keyedHeaders(path)...)
}

// keyedBackground is keyedCall on a goroutine of its own.
func keyedBackground(r *rig, client *http.Client, method, path, body string) <-chan called {
	return r.callInBackground(client, method, "https://"+conditionalHost+path, body, keyedHeaders(path)...)
}

// sentTo is every request the stand-in was sent with method on path.
func sentTo(r *rig, method, path string) []seenRequest {
	var sent []seenRequest
	for _, seen := range r.requests() {
		if seen.Method == method && seen.Path == path {
			sent = append(sent, seen)
		}
	}
	return sent
}

// writeLines is the call line of every keyed write, in order, read once there are n. The proxy logs
// a write's line after it settles the write's attempt, and the command can read the answer before
// that, so a row waits for the line before it sends the next identical write: sent in that moment,
// the write would join the attempt still open.
func writeLines(t *testing.T, r *rig, n int) []logLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the proxy to write %d call lines of keyed writes", n), func() ([]logLine, bool) {
		var lines []logLine
		for _, line := range r.logs.calls() {
			if line.fields["write_outcome"] != nil {
				lines = append(lines, line)
			}
		}
		return lines, len(lines) >= n
	})
}

// markerOf is the attempt id a body's text ends with the marker of, or "".
var markerOf = regexp.MustCompile(`<!-- cipher-key: ([0-9a-f]{16}) -->\s*$`)

func markedAttempt(text string) string {
	if match := markerOf.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return ""
}

// bodyText is a REST write's body member.
func bodyText(t *testing.T, body string) string {
	t.Helper()
	var request struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("the write's body %q does not parse: %v", body, err)
	}
	return request.Body
}

// TestConcurrentIdenticalCommentsPostOnce: two identical comments sent at once are one attempt.
// The second waits for the first, which the stand-in holds, and is answered what GitHub answered
// the first: the stand-in is sent one POST, both callers get 201 with the same comment, and the
// lines say sent and joined under one attempt. Where the second waits the proxy logs one line
// naming the first's attempt, which the local airlock's check waits on. An admission after the send
// in place of before it sends both.
func TestConcurrentIdenticalCommentsPostOnce(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.comments.HoldNextWrite()
	first := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	testwait.Until(t, "the stand-in to hold the first comment", func() (int, bool) {
		n := stand.comments.HeldWrites()
		return n, n == 1
	})
	second := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	awaitAt := fake.Now().Add(time.Second)
	testwait.Until(t, "the second comment to wait for the first's attempt, or to be sent", func() (bool, bool) {
		if len(sentTo(r, http.MethodPost, keyedComments)) > 1 {
			return false, true
		}
		for _, at := range fake.Armed() {
			if at.Equal(awaitAt) {
				return true, true
			}
		}
		return false, false
	})
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		stand.comments.ReleaseHold()
		t.Fatalf("the stand-in was sent %d POSTs of the same comment while the first was being sent, want 1", posts)
	}
	stand.comments.ReleaseHold()
	firstAnswer := testwait.Receive(t, "the first comment's answer", first)
	if firstAnswer.err != nil || firstAnswer.answer.StatusCode != http.StatusCreated {
		t.Fatalf("the first comment = %v %v, want 201", firstAnswer.answer, firstAnswer.err)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	secondAnswer := testwait.Receive(t, "the second comment's answer", second)
	if secondAnswer.err != nil || secondAnswer.answer.StatusCode != http.StatusCreated || secondAnswer.body != firstAnswer.body {
		t.Fatalf("the second comment = %v %q, %v; want 201 with the first's comment %q", secondAnswer.answer, secondAnswer.body, secondAnswer.err, firstAnswer.body)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		t.Errorf("the stand-in was sent %d POSTs of the same comment, want 1", posts)
	}
	attempt := markedAttempt(bodyText(t, sentTo(r, http.MethodPost, keyedComments)[0].Body))
	if waits := r.logs.lines(keyedAwaitMessage); len(waits) != 1 || waits[0].fields["attempt"] != attempt {
		t.Errorf("the proxy logged %v where the second comment waited, want one line naming the first's attempt %s", waits, attempt)
	}
	lines := writeLines(t, r, 2)
	if lines[0].fields["write_outcome"] != writeOutcomeSent || lines[1].fields["write_outcome"] != writeOutcomeJoined ||
		lines[0].fields["write_attempt"] != lines[1].fields["write_attempt"] || lines[0].fields["write_class"] != writeClassMarker {
		t.Errorf("the lines say %v and %v, want sent and joined under one attempt, class marker", lines[0].fields, lines[1].fields)
	}
}

// TestEachSessionOfAGrantKeysItsOwnWrites: the sessions of one box spend one enrollment's grant,
// and the proxy user names which session a call is for. The same comment from two sessions, the
// first held at the stand-in while the second arrives, is two writes, each sent; from one session
// in two gh invocations it is one write, the second joining the first. A key of the grant's session
// joins the two sessions' comments into one.
func TestEachSessionOfAGrantKeysItsOwnWrites(t *testing.T) {
	const machine = "devbox-1"
	for _, row := range []struct {
		name           string
		second         string
		posts          int
		secondOutcome  string
		secondSessions string
	}{
		{"another session", "b1c2d3e4-0000-4000-8000-000000000002", 2, writeOutcomeSent, "two"},
		{"control: the same session, another gh", "b1c2d3e4-0000-4000-8000-000000000001", 1, writeOutcomeJoined, "one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
			fake := r.fake(t)
			stand.comments.HoldNextWrite()
			as := func(session, invocation string) *http.Client {
				return r.clientAs(r.addr, cipheraddr.AirlockProxyUserFor(session, machine, invocation), workerPlaceholder)
			}
			first := keyedBackground(r, as("b1c2d3e4-0000-4000-8000-000000000001", "00000000000000a1"), http.MethodPost, keyedComments, `{"body":"looks good"}`)
			testwait.Until(t, "the stand-in to hold the first comment", func() (int, bool) {
				n := stand.comments.HeldWrites()
				return n, n == 1
			})
			second := keyedBackground(r, as(row.second, "00000000000000b2"), http.MethodPost, keyedComments, `{"body":"looks good"}`)
			awaitAt := fake.Now().Add(time.Second)
			testwait.Until(t, "the second comment to be sent, or to wait for the first's attempt", func() (bool, bool) {
				if len(sentTo(r, http.MethodPost, keyedComments)) > 1 {
					return true, true
				}
				for _, at := range fake.Armed() {
					if at.Equal(awaitAt) {
						return false, true
					}
				}
				return false, false
			})
			stand.comments.ReleaseHold()
			testwait.Receive(t, "the first comment's answer", first)
			writeLines(t, r, 1)
			fake.Advance(time.Second)
			if answer := testwait.Receive(t, "the second comment's answer", second); answer.err != nil || answer.answer.StatusCode != http.StatusCreated {
				t.Fatalf("the second comment = %v %q, %v; want 201", answer.answer, answer.body, answer.err)
			}
			if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != row.posts {
				t.Errorf("the stand-in was sent %d POSTs, want %d: the comment of %s session(s)", posts, row.posts, row.secondSessions)
			}
			lines := writeLines(t, r, 2)
			if outcome := lines[1].fields["write_outcome"]; outcome != row.secondOutcome {
				t.Errorf("the second comment's line says %v, want %s", lines[1].fields, row.secondOutcome)
			}
		})
	}
}

// TestLostAnswerResendFindsTheMarker: the stand-in drops the connection of a comment and makes the
// comment later; the same comment run again a second after waits until 15 s after the attempt's
// send, reads the issue's comments once, finds the one ending with the attempt's marker, and is
// answered 201 with it: the stand-in is sent one POST and one list read. A rerun that skips the
// read, or reads before the settle, sends the comment again. The rerun's line names no
// upstream_status: it sent no write upstream, and its read of the list is no answer of the write's.
// That read writes a call line of its own, marked write_lookup, naming the read's method, path,
// route, GitHub's 200 and the attempt it read for, since GitHub counts it against the installation
// as it counts any call; a read that wrote no line would leave it out of every count of the lines.
func TestLostAnswerResendFindsTheMarker(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	sentAt := fake.Now()
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, keyedComments, standDropLater) })
	lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	if lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the comment whose connection the stand-in dropped = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	posted := sentTo(r, http.MethodPost, keyedComments)
	attempt := markedAttempt(bodyText(t, posted[0].Body))
	if attempt == "" {
		t.Fatalf("the comment was sent without its marker: %q", posted[0].Body)
	}
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	settleAt := sentAt.Add(keyedSettle)
	testwait.Until(t, "the rerun to wait for the settle, or to read or send", func() (bool, bool) {
		if len(sentTo(r, http.MethodGet, keyedComments)) > 0 || len(sentTo(r, http.MethodPost, keyedComments)) > 1 {
			return false, true
		}
		for _, at := range fake.Armed() {
			if at.Equal(settleAt) {
				return true, true
			}
		}
		return false, false
	})
	if reads, posts := len(sentTo(r, http.MethodGet, keyedComments)), len(sentTo(r, http.MethodPost, keyedComments)); reads != 0 || posts != 1 {
		t.Fatalf("before 15 s after the send the rerun made %d list reads and %d POSTs, want none and the first", reads, posts)
	}
	made := stand.makeLater()
	fake.Advance(settleAt.Sub(fake.Now()))
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusCreated {
		t.Fatalf("the rerun = %v %v, want 201", answer.answer, answer.err)
	}
	var comment proxyrulestest.GitHubComment
	if err := json.Unmarshal([]byte(answer.body), &comment); err != nil || comment.ID != made.ID {
		t.Errorf("the rerun was answered %q, want the comment the lost send made, %d", answer.body, made.ID)
	}
	if reads, posts := len(sentTo(r, http.MethodGet, keyedComments)), len(sentTo(r, http.MethodPost, keyedComments)); reads != 1 || posts != 1 {
		t.Errorf("the stand-in was sent %d list reads and %d POSTs, want 1 and 1", reads, posts)
	}
	lines := writeLines(t, r, 2)
	if lines[1].fields["write_outcome"] != writeOutcomeFound || lines[1].fields["write_attempt"] != attempt {
		t.Errorf("the rerun's line says %v, want found-marker for attempt %s", lines[1].fields, attempt)
	}
	if status, read := lines[1].fields["upstream_status"]; read {
		t.Errorf("the rerun's line names upstream_status %v, the status of its read of the list; want none", status)
	}
	lookups := r.logs.writeLookups()
	if len(lookups) != 1 {
		t.Fatalf("the proxy wrote %d lines of reads of what the attempt made, want the one list read's: %v", len(lookups), lookups)
	}
	if read := lookups[0].fields; read["method"] != http.MethodGet || read["path"] != keyedComments || read["route"] != "/repos/{owner}/{repo}/issues/{id}/comments" ||
		read["status"] != int64(http.StatusOK) || read["upstream_status"] != int64(http.StatusOK) || read["write_attempt"] != attempt || read["write_outcome"] != nil {
		t.Errorf("the list read's line says %v, want GET %s, its route, status and upstream_status 200, write_attempt %s and no write_outcome", read, keyedComments, attempt)
	}
}

// TestLostAnswerWithNoCommentResendsUnderTheSameAttempt: the stand-in drops the connection of a
// comment before it makes it; the rerun reads the issue's comments, finds none with the marker, and
// sends the comment again under the same attempt, whose marker both POSTs carry.
func TestLostAnswerWithNoCommentResendsUnderTheSameAttempt(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, keyedComments, standDropBefore) })
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped comment = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusCreated {
		t.Fatalf("the rerun = %v %v, want 201", answer.answer, answer.err)
	}
	posted := sentTo(r, http.MethodPost, keyedComments)
	if len(posted) != 2 {
		t.Fatalf("the stand-in was sent %d POSTs, want the lost one and the resend", len(posted))
	}
	first, second := markedAttempt(bodyText(t, posted[0].Body)), markedAttempt(bodyText(t, posted[1].Body))
	if first == "" || first != second {
		t.Errorf("the two POSTs carry the attempts %q and %q, want one attempt", first, second)
	}
	if n := len(stand.comments.Of("acme/a#7")); n != 1 {
		t.Errorf("the issue holds %d comments, want 1", n)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeResent {
		t.Errorf("the rerun's line says %v, want resent", lines[1].fields)
	}
}

// TestUndeliveredAnswerIsReplayedToTheRerun: GitHub answers a comment 201, and the proxy's copy of
// that answer to gh fails; the same comment run again is answered the kept answer, and nothing is
// sent again. An attempt settled done in place of undelivered would make the rerun a new comment.
func TestUndeliveredAnswerIsReplayedToTheRerun(t *testing.T) {
	var armed atomic.Bool
	r, _, stand := keyedRig(t, Options{}, true, func(c net.Conn) net.Conn { return failingWrites{Conn: c, armed: &armed} })
	client := r.client(workerPlaceholder)
	if warm, _ := keyedCall(r, client, http.MethodGet, "/repos/acme/a", ""); warm.StatusCode != http.StatusOK {
		t.Fatalf("the warm-up read = %d, want 200", warm.StatusCode)
	}
	stand.set(func(s *githubWriteStand) {
		s.made = func(seen proxyrulestest.Request) {
			if seen.Method == http.MethodPost {
				armed.Store(true)
			}
		}
	})
	lost := testwait.Receive(t, "the comment whose answer the proxy could not copy", keyedBackground(r, client, http.MethodPost, keyedComments, `{"body":"looks good"}`))
	if lost.err == nil && lost.answer.StatusCode == http.StatusCreated {
		t.Fatalf("the comment's answer reached the command whole: %q", lost.body)
	}
	stand.set(func(s *githubWriteStand) { s.made = nil })
	writeLines(t, r, 1)
	rerun, body := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	if rerun.StatusCode != http.StatusCreated {
		t.Fatalf("the rerun = %d %q, want the kept 201", rerun.StatusCode, body)
	}
	comments := stand.comments.Of("acme/a#7")
	var comment proxyrulestest.GitHubComment
	if err := json.Unmarshal([]byte(body), &comment); err != nil || len(comments) != 1 || comment.ID != comments[0].ID {
		t.Errorf("the rerun was answered %q, want the one comment %v", body, comments)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		t.Errorf("the stand-in was sent %d POSTs, want 1", posts)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeJoined {
		t.Errorf("the rerun's line says %v, want joined", lines[1].fields)
	}
}

// TestBodylessAnswerIsReplayedNotResent: GitHub answers a workflow dispatch 204, with no body, and
// the proxy's copy of that answer to gh fails. net/http writes an answer of no body only once the
// handler returns, so the proxy sends it before it settles the attempt (answerDelivered): over
// HTTP/1.1 the flush's own error, over HTTP/2 the request's context ending while the stream is
// held, since there the flush returns once the frame is buffered and the connection's failed write
// comes after. Either leaves the attempt undelivered: the same dispatch run again inside the
// window is answered the kept 204, and GitHub sees one dispatch. Settled without that check, the
// attempt is done, and the dispatch run again is a second run.
func TestBodylessAnswerIsReplayedNotResent(t *testing.T) {
	const path, body = "/repos/acme/a/actions/workflows/ci.yml/dispatches", `{"ref":"main"}`
	var armed atomic.Bool
	r, _, stand := keyedRig(t, Options{}, true, func(c net.Conn) net.Conn { return failingWrites{Conn: c, armed: &armed} })
	client := r.client(workerPlaceholder)
	if warm, _ := keyedCall(r, client, http.MethodGet, "/repos/acme/a", ""); warm.StatusCode != http.StatusOK {
		t.Fatalf("the warm-up read = %d, want 200", warm.StatusCode)
	}
	stand.set(func(s *githubWriteStand) {
		s.made = func(seen proxyrulestest.Request) {
			if seen.Method == http.MethodPost {
				armed.Store(true)
			}
		}
	})
	lost := testwait.Receive(t, "the dispatch whose answer the proxy could not copy", keyedBackground(r, client, http.MethodPost, path, body))
	if lost.err == nil && lost.answer.StatusCode == http.StatusNoContent {
		t.Fatal("the dispatch's 204 reached the command")
	}
	stand.set(func(s *githubWriteStand) { s.made = nil })
	writeLines(t, r, 1)
	rerun, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body)
	if rerun.StatusCode != http.StatusNoContent {
		t.Fatalf("the dispatch run again = %d %q, want the kept 204", rerun.StatusCode, text)
	}
	if posts := len(sentTo(r, http.MethodPost, path)); posts != 1 {
		t.Errorf("the stand-in was sent %d dispatches, want 1", posts)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeJoined {
		t.Errorf("the rerun's line says %v, want joined", lines[1].fields)
	}
}

// TestABodylessWriteRepeatedIsSentAgain: a workflow dispatch GitHub answers 204, with no body, whose
// answer reached gh closes its attempt, so the same dispatch run again after it is a deliberate
// repeat: a new attempt, sent, a second run. A done row of no body that answered an identical write
// for the window would leave the second dispatch unsent while gh reports it succeeded.
func TestABodylessWriteRepeatedIsSentAgain(t *testing.T) {
	const path, body = "/repos/acme/a/actions/workflows/ci.yml/dispatches", `{"ref":"main"}`
	r, _, _ := keyedRig(t, Options{}, true)
	for i := range 2 {
		if answer, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body); answer.StatusCode != http.StatusNoContent {
			t.Fatalf("dispatch %d = %d %q, want 204", i+1, answer.StatusCode, text)
		}
		writeLines(t, r, i+1)
	}
	if posts := len(sentTo(r, http.MethodPost, path)); posts != 2 {
		t.Errorf("the stand-in was sent %d dispatches, want 2", posts)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeSent || lines[0].fields["write_attempt"] == lines[1].fields["write_attempt"] {
		t.Errorf("the lines say %v and %v, want the second sent as an attempt of its own", lines[0].fields, lines[1].fields)
	}
}

// TestAFoundAnswerThatNeverReachedGhIsReplayed: a comment whose answer the stand-in cut after making
// it is found by its marker when it is run again, and the proxy's copy of that found answer to gh
// fails: the attempt is undelivered, so the third run is given the found comment and GitHub sees
// one POST. An attempt settled done before its found answer reached gh makes the third run a new
// attempt: a second comment.
func TestAFoundAnswerThatNeverReachedGhIsReplayed(t *testing.T) {
	const body = `{"body":"looks good"}`
	var armed atomic.Bool
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true, func(c net.Conn) net.Conn { return failingWrites{Conn: c, armed: &armed} })
	fake := r.fake(t)
	stand.comments.DropNextWrite()
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped comment = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	stand.set(func(s *githubWriteStand) {
		s.hold = func(seen proxyrulestest.Request) {
			if seen.Method == http.MethodGet && seen.Path == keyedComments {
				armed.Store(true)
			}
		}
	})
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, body)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	if found := testwait.Receive(t, "the rerun whose found answer the proxy could not copy", rerun); found.err == nil && found.answer.StatusCode == http.StatusCreated {
		t.Fatalf("the found comment reached the command whole: %q", found.body)
	}
	stand.set(func(s *githubWriteStand) { s.hold = nil })
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeFound {
		t.Fatalf("the rerun's line says %v, want found-marker", lines[1].fields)
	}
	third, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, body)
	comments := stand.comments.Of("acme/a#7")
	var comment proxyrulestest.GitHubComment
	if third.StatusCode != http.StatusCreated || json.Unmarshal([]byte(text), &comment) != nil || len(comments) != 1 || comment.ID != comments[0].ID {
		t.Fatalf("the third run = %d %q and the issue holds %v; want 201 with the one comment", third.StatusCode, text, comments)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		t.Errorf("the stand-in was sent %d POSTs, want 1", posts)
	}
	if lines := writeLines(t, r, 3); lines[2].fields["write_outcome"] != writeOutcomeJoined {
		t.Errorf("the third run's line says %v, want joined", lines[2].fields)
	}
}

// TestWritesThatDifferOnlyInTheirQueryAreTwo: gh cache delete sends DELETE .../actions/caches?key=K
// with no body. Two such deletes of two keys sent at once, the first held at the stand-in, are two
// writes, each sent. A key of the path alone joins the second to the first, and the second cache is
// never deleted.
func TestWritesThatDifferOnlyInTheirQueryAreTwo(t *testing.T) {
	const caches = "/repos/acme/a/actions/caches"
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	release := make(chan struct{})
	stand.set(func(s *githubWriteStand) {
		s.hold = func(seen proxyrulestest.Request) {
			if seen.Method == http.MethodDelete && seen.Query == "key=a" {
				<-release
			}
		}
	})
	first := keyedBackground(r, r.client(workerPlaceholder), http.MethodDelete, caches+"?key=a", "")
	testwait.Until(t, "the stand-in to be sent the first delete", func() (int, bool) {
		n := len(sentTo(r, http.MethodDelete, caches))
		return n, n == 1
	})
	second := keyedBackground(r, r.client(workerPlaceholder), http.MethodDelete, caches+"?key=b", "")
	awaitAt := fake.Now().Add(time.Second)
	testwait.Until(t, "the second delete to be sent, or to wait for the first's attempt", func() (bool, bool) {
		if len(sentTo(r, http.MethodDelete, caches)) > 1 {
			return true, true
		}
		return false, slices.ContainsFunc(fake.Armed(), awaitAt.Equal)
	})
	close(release)
	testwait.Receive(t, "the first delete's answer", first)
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	testwait.Receive(t, "the second delete's answer", second)
	var queries []string
	for _, seen := range sentTo(r, http.MethodDelete, caches) {
		queries = append(queries, seen.Query)
	}
	slices.Sort(queries)
	if !slices.Equal(queries, []string{"key=a", "key=b"}) {
		t.Errorf("the stand-in was sent the deletes %v, want key=a and key=b", queries)
	}
}

// TestAnAnswerTooLargeToKeepIsNeverReplayed: GitHub's answer to a comment that is larger than the
// 1 MiB the broker keeps is kept as its status alone. The comment sent first is given GitHub's whole
// answer; an identical comment that joined its attempt while it was sent is answered 409
// GITHUB_WRITE_OUTCOME_UNKNOWN, never that status with no body, which gh cannot read.
func TestAnAnswerTooLargeToKeepIsNeverReplayed(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) { s.pad = keyedBodyBound })
	stand.comments.HoldNextWrite()
	first := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	testwait.Until(t, "the stand-in to hold the first comment", func() (int, bool) {
		n := stand.comments.HeldWrites()
		return n, n == 1
	})
	second := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	fake.AwaitArmedAt(t, "the second comment's wait for the first's attempt", fake.Now().Add(time.Second))
	stand.comments.ReleaseHold()
	if answer := testwait.Receive(t, "the first comment's answer", first); answer.err != nil || answer.answer.StatusCode != http.StatusCreated || len(answer.body) <= keyedBodyBound {
		t.Fatalf("the first comment = %v with a body of %d bytes, %v; want 201 with GitHub's whole answer", answer.answer, len(answer.body), answer.err)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	answer := testwait.Receive(t, "the joined comment's answer", second)
	if answer.err != nil || answer.answer.StatusCode != http.StatusConflict || answer.answer.Header.Get(codeHeader) != codeGitHubWriteOutcomeUnknown {
		t.Fatalf("the joined comment = %v %q, %v; want 409 %s", answer.answer, answer.body, answer.err, codeGitHubWriteOutcomeUnknown)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		t.Errorf("the stand-in was sent %d POSTs, want 1", posts)
	}
}

// TestAFullPageWithNoLastLinkIsTheBound: a list whose first page is full and names no last page may
// hold more. A comment whose send was lost after twenty other comments since it, run again where
// GitHub's first page of the issue's comments is those twenty and names no rel="last", is answered
// 409 GITHUB_WRITE_OUTCOME_UNKNOWN and not sent again. A read that takes that page for the whole
// list misses the comment on the next page and posts it a second time.
func TestAFullPageWithNoLastLinkIsTheBound(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	sentAt := fake.Now()
	stand.set(func(s *githubWriteStand) {
		s.linkless = true
		s.drop = dropFirst(r, keyedComments, standDropLater)
	})
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped comment = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	for i := range keyedPage {
		stand.place("acme/a#7", fmt.Sprint("another session's comment ", i), sentAt)
	}
	stand.makeLater()
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", sentAt.Add(keyedSettle))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusConflict || answer.answer.Header.Get(codeHeader) != codeGitHubWriteOutcomeUnknown {
		t.Fatalf("the rerun = %v %q, %v; want 409 %s", answer.answer, answer.body, answer.err, codeGitHubWriteOutcomeUnknown)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 1 {
		t.Errorf("the stand-in was sent %d POSTs, want 1", posts)
	}
}

// mutationsSent is how many requests to /graphql the stand-in was sent that run the mutation name.
func mutationsSent(r *rig, name string) int {
	n := 0
	for _, seen := range sentTo(r, http.MethodPost, "/graphql") {
		if strings.Contains(seen.Body, name+"(") {
			n++
		}
	}
	return n
}

// TestAReviewCommentPastTheThreadsReadIsUnknown: addPullRequestReviewComment given its pull request
// is read back through the pull request's review threads, each thread's last 20 comments. Where a
// thread has comments before those 20 and the oldest of the 20 is no older than the attempt's first
// send less keyedSkew, the attempt's comment could be among the earlier ones: its lost answer, run
// again, is answered 409 GITHUB_WRITE_OUTCOME_UNKNOWN, and nothing is sent again, where a read that
// took the 20 for the thread posts it a second time. Where the oldest of the 20 predates the send,
// no earlier comment can be the attempt's, and a comment the lost send never made is sent again.
func TestAReviewCommentPastTheThreadsReadIsUnknown(t *testing.T) {
	const body = `{"query":"mutation($input: AddPullRequestReviewCommentInput!) { addPullRequestReviewComment(input: $input) { comment { url } } }","variables":{"input":{"pullRequestId":"PR_1","body":"nit: rename it"}}}`
	for _, row := range []struct {
		name      string
		made      bool
		status    int
		outcome   string
		mutations int
	}{
		{"twenty-five replies after the made comment", true, http.StatusConflict, writeOutcomeUnknown, 1},
		{"control: twenty-five replies an hour before a send that made nothing", false, http.StatusOK, writeOutcomeResent, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
			fake := r.fake(t)
			sentAt := fake.Now()
			drop := standDropBefore
			if row.made {
				drop = standDropLater
			} else {
				for i := range 25 {
					stand.addReviewComment("PR_1", fmt.Sprint("an earlier reply ", i), sentAt.Add(-time.Hour))
				}
			}
			stand.set(func(s *githubWriteStand) {
				s.drop = func(proxyrulestest.Request) standDrop {
					if mutationsSent(r, "addPullRequestReviewComment") == 1 {
						return drop
					}
					return standAnswer
				}
			})
			if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", body); lost.StatusCode != http.StatusBadGateway {
				t.Fatalf("the dropped review comment = %d, want 502", lost.StatusCode)
			}
			writeLines(t, r, 1)
			if row.made {
				stand.makeLater()
				for i := range 25 {
					stand.addReviewComment("PR_1", fmt.Sprint("a reply after it ", i), sentAt)
				}
			}
			fake.Advance(time.Second)
			rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", body)
			fake.AwaitArmedAt(t, "the rerun's wait for the settle", sentAt.Add(keyedSettle))
			fake.Advance(keyedSettle)
			answer := testwait.Receive(t, "the rerun's answer", rerun)
			if answer.err != nil || answer.answer.StatusCode != row.status {
				t.Fatalf("the rerun = %v %q, %v; want %d", answer.answer, answer.body, answer.err, row.status)
			}
			if n := mutationsSent(r, "addPullRequestReviewComment"); n != row.mutations {
				t.Errorf("the stand-in was sent %d review comments, want %d", n, row.mutations)
			}
			if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != row.outcome {
				t.Errorf("the rerun's line says %v, want %s", lines[1].fields, row.outcome)
			}
		})
	}
}

// TestAReviewThreadByItsReviewIsFoundByItsMarker: addPullRequestReviewThread given its review
// (pullRequestReviewId) carries the marker and is read back through the review's pull request: its
// lost answer, run again, finds the thread whose first comment ends with the attempt's marker, and
// is answered the mutation's own shape rebuilt from that thread, with nothing sent again. A thread
// by review taken for an unmarked write answers that run 409.
func TestAReviewThreadByItsReviewIsFoundByItsMarker(t *testing.T) {
	const body = `{"query":"mutation($input: AddPullRequestReviewThreadInput!) { addPullRequestReviewThread(input: $input) { thread { id } } }","variables":{"input":{"pullRequestReviewId":"PRR_1","path":"a.go","line":3,"body":"nit: rename it"}}}`
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) {
		s.drop = func(proxyrulestest.Request) standDrop {
			if mutationsSent(r, "addPullRequestReviewThread") == 1 {
				return standDropAfter
			}
			return standAnswer
		}
	})
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped review thread = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	threads := stand.threadsOf("PR_1")
	if len(threads) != 1 || markedAttempt(threads[0].comments[0].Body) == "" {
		t.Fatalf("the pull request holds the threads %v, want one whose first comment ends with the marker", threads)
	}
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", body)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	want := `{"data":{"addPullRequestReviewThread":{"thread":{"id":"` + threads[0].id + `"}}}}`
	if answer.err != nil || answer.answer.StatusCode != http.StatusOK || answer.body != want {
		t.Fatalf("the rerun = %v %q, %v; want 200 %s", answer.answer, answer.body, answer.err, want)
	}
	if n := mutationsSent(r, "addPullRequestReviewThread"); n != 1 {
		t.Errorf("the stand-in was sent %d review threads, want 1", n)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeFound || lines[1].fields["write_class"] != writeClassMarker {
		t.Errorf("the rerun's line says %v, want found-marker, class marker", lines[1].fields)
	}
}

// TestAMarkerPastTheReadBoundIsUnknown: a comment whose send was lost before GitHub made it, on an
// issue where other comments made since fill more pages than the read of the attempt's marker
// reads (keyedPages pages of keyedPage), is answered 409 GITHUB_WRITE_OUTCOME_UNKNOWN when it is
// run again, and is not sent again: the pages the read left unread could hold the comment. A read
// that takes the bound for "none made" posts it a second time.
func TestAMarkerPastTheReadBoundIsUnknown(t *testing.T) {
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	sentAt := fake.Now()
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, keyedComments, standDropBefore) })
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped comment = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	for i := range (keyedPages + 5) * keyedPage {
		stand.place("acme/a#7", fmt.Sprint("another session's comment ", i), sentAt)
	}
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"looks good"}`)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", sentAt.Add(keyedSettle))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusConflict || answer.answer.Header.Get(codeHeader) != codeGitHubWriteOutcomeUnknown {
		t.Fatalf("the rerun = %v %q, %v; want 409 %s", answer.answer, answer.body, answer.err, codeGitHubWriteOutcomeUnknown)
	}
	if posts, reads := len(sentTo(r, http.MethodPost, keyedComments)), len(sentTo(r, http.MethodGet, keyedComments)); posts != 1 || reads != 1+keyedPages {
		t.Errorf("the stand-in was sent %d POSTs and %d list reads, want 1 and %d", posts, reads, 1+keyedPages)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeUnknown {
		t.Errorf("the rerun's line says %v, want unknown", lines[1].fields)
	}
}

// TestAddCommentGraphQLIsKeyedLikeREST: gh's own CommentCreate, its input a variable, and the same
// mutation with its input written in the document each carry the attempt's marker in the comment's
// text; a lost answer, run again, reads the subject's comments, finds the marker, and is answered
// the mutation's own shape rebuilt from the comment, with nothing sent again.
func TestAddCommentGraphQLIsKeyedLikeREST(t *testing.T) {
	for _, row := range []struct{ name, body string }{
		{"input in a variable", `{"query":"mutation CommentCreate($input: AddCommentInput!) { addComment(input: $input) { commentEdge { node { url } } } }","variables":{"input":{"subjectId":"I_kwDOacme7","body":"looks good"}}}`},
		{"input in the document", `{"query":"mutation { addComment(input: {subjectId: \"I_kwDOacme7\", body: \"looks good\"}) { commentEdge { node { url } } } }"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
			fake := r.fake(t)
			stand.comments.DropNextWrite()
			if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", row.body); lost.StatusCode != http.StatusBadGateway {
				t.Fatalf("the dropped mutation = %d, want 502", lost.StatusCode)
			}
			writeLines(t, r, 1)
			comments := stand.comments.Of("I_kwDOacme7")
			if len(comments) != 1 || markedAttempt(comments[0].Body) == "" || !strings.HasPrefix(comments[0].Body, "looks good") {
				t.Fatalf("the subject holds %v, want one comment whose text ends with the marker", comments)
			}
			fake.Advance(time.Second)
			rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", row.body)
			fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
			fake.Advance(keyedSettle)
			answer := testwait.Receive(t, "the rerun's answer", rerun)
			want := `{"data":{"addComment":{"commentEdge":{"node":{"url":"` + comments[0].URL + `"}}}}}`
			if answer.err != nil || answer.answer.StatusCode != http.StatusOK || answer.body != want {
				t.Fatalf("the rerun = %v %q, %v; want 200 %s", answer.answer, answer.body, answer.err, want)
			}
			if n, all := stand.mutations(), len(stand.comments.Of("I_kwDOacme7")); n != 1 || all != 1 {
				t.Errorf("the stand-in was sent %d mutations and holds %d comments, want 1 and 1", n, all)
			}
			if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeFound || lines[1].fields["write_class"] != writeClassMarker {
				t.Errorf("the rerun's line says %v, want found-marker, class marker", lines[1].fields)
			}
		})
	}
}

// TestGraphQLQueryIsNotKeyed: two identical GraphQL queries at once both reach GitHub, and no key
// row is written for either; a query whose answer is dropped, run again, is sent again, never
// answered unknown. A proxy that keyed a query would hold the second behind the first. The rows
// are an App installation's call, whose body the chooser reads, and a stored token's with no
// github block, which no chooser reads and the keyed transport parses itself: read as a body of
// no operation, the token's query would be an unmarked write.
func TestGraphQLQueryIsNotKeyed(t *testing.T) {
	for _, row := range []struct {
		name string
		app  bool
	}{{"an App installation", true}, {"a stored token with no github block", false}} {
		t.Run(row.name, func(t *testing.T) {
			r, st, stand := keyedRig(t, Options{}, row.app)
			const query = `{"query":"{ viewer { login } }"}`
			var arrived atomic.Int32
			var heldAlone atomic.Bool
			both := make(chan struct{})
			stand.set(func(s *githubWriteStand) {
				s.hold = func(proxyrulestest.Request) {
					if arrived.Add(1) == 2 {
						close(both)
					}
					select {
					case <-both:
					case <-time.After(3 * time.Second):
						heldAlone.Store(true)
					}
				}
			})
			first := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", query)
			second := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", query)
			for i, answer := range []called{testwait.Receive(t, "the first query", first), testwait.Receive(t, "the second query", second)} {
				if answer.err != nil || answer.answer.StatusCode != http.StatusOK {
					t.Fatalf("query %d = %v %v, want 200", i+1, answer.answer, answer.err)
				}
			}
			if n := arrived.Load(); n != 2 || heldAlone.Load() {
				t.Fatalf("the stand-in was sent %d queries, one of them held 3 s waiting for the other: %t; want both at once", n, heldAlone.Load())
			}
			stand.set(func(s *githubWriteStand) {
				s.hold, s.drop = nil, func(proxyrulestest.Request) standDrop { return standDropAfter }
			})
			if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", query); lost.StatusCode != http.StatusBadGateway {
				t.Fatalf("the dropped query = %d, want 502", lost.StatusCode)
			}
			stand.set(func(s *githubWriteStand) { s.drop = nil })
			again, body := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, "/graphql", query)
			if again.StatusCode != http.StatusOK || again.Header.Get(codeHeader) != "" {
				t.Fatalf("the query run again = %d %q, want 200 from GitHub", again.StatusCode, body)
			}
			if n := len(sentTo(r, http.MethodPost, "/graphql")); n != 4 {
				t.Errorf("the stand-in was sent %d queries, want 4", n)
			}
			var rows int
			if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_write_keys`).Scan(&rows); err != nil || rows != 0 {
				t.Errorf("the keys table holds %d rows (%v), want none", rows, err)
			}
		})
	}
}

// TestCommentMarkerDependsOnCredential: a comment on a repository a stored token with no github
// block serves (can1357/oh-my-pi, outside the App's installations) goes to GitHub byte for byte,
// class unmarked, by REST and by GraphQL's addComment; a comment served by an App installation's
// token carries the marker, whether that token comes from an installation's slot or is the bare
// token of a value-token github block (an access word's profile), by REST and by GraphQL alike.
// Marking only an installation's slot leaves the value-token comments unmarked, and marking a
// REST write whatever secret serves it marks the upstream comment.
func TestCommentMarkerDependsOnCredential(t *testing.T) {
	const rest = `{"body":"upstream note"}`
	const graphql = `{"query":"mutation CommentCreate($input: AddCommentInput!) { addComment(input: $input) { commentEdge { node { url } } } }","variables":{"input":{"subjectId":"I_kwDOacme7","body":"upstream note"}}}`
	for _, row := range []struct {
		name, path, body string
		status           int
		slot             string
		secret           requests.AirlockSecret
		class            string
		marked           bool
	}{
		{"a stored token with no github block", "/repos/can1357/oh-my-pi/issues/1/comments", rest, http.StatusCreated, requests.SlotValue, requests.AirlockSecret{}, writeClassUnmarked, false},
		{"a stored token with no github block, by GraphQL", "/graphql", graphql, http.StatusOK, requests.SlotValue, requests.AirlockSecret{}, writeClassUnmarked, false},
		{"a value-token App's one installation token", "/repos/acme/a/issues/1/comments", rest, http.StatusCreated, requests.SlotValue,
			requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueToken}, writeClassMarker, true},
		{"a value-token App's one installation token, by GraphQL", "/graphql", graphql, http.StatusOK, requests.SlotValue,
			requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueToken}, writeClassMarker, true},
		{"control: an App installation's slot", "/repos/acme/a/issues/1/comments", rest, http.StatusCreated, requests.GitHubSlot("acme"),
			requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueInstallations}, writeClassMarker, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, _ := keyedRigOf(t, Options{}, row.slot, row.secret)
			if answer, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, row.path, row.body); answer.StatusCode != row.status {
				t.Fatalf("the comment = %d %q, want %d", answer.StatusCode, text, row.status)
			}
			sent := sentTo(r, http.MethodPost, row.path)
			if len(sent) != 1 {
				t.Fatalf("the stand-in was sent %d POSTs, want 1", len(sent))
			}
			if marked := sent[0].Body != row.body; marked != row.marked {
				t.Errorf("the body sent was %q; want it changed: %t", sent[0].Body, row.marked)
			}
			if row.marked && markedAttempt(sentText(t, row.path, sent[0].Body)) == "" {
				t.Errorf("the installation's comment carries no marker: %q", sent[0].Body)
			}
			if lines := writeLines(t, r, 1); lines[0].fields["write_class"] != row.class {
				t.Errorf("the line says %v, want class %s", lines[0].fields, row.class)
			}
		})
	}
}

// sentText is the text of the comment a write sent: a REST write's body member, or a GraphQL
// addComment's input body.
func sentText(t *testing.T, path, body string) string {
	t.Helper()
	if path != "/graphql" {
		return bodyText(t, body)
	}
	var request struct {
		Variables struct {
			Input struct {
				Body string `json:"body"`
			} `json:"input"`
		} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("the mutation %q does not parse: %v", body, err)
	}
	return request.Variables.Input.Body
}

// keyedAppName is the second name of keyedTwoSecretRig's grant, a value-token App profile, and
// keyedAppPlaceholder the placeholder the grant holds for it.
const keyedAppName = "APP_TOKEN"

var keyedAppPlaceholder = placeholder.Prefix + "appappappappappappappappappapp01"

// keyedTwoSecretRig is keyedRigOf's rig of a stored token with no github block, its grant holding a
// second name on the same host: keyedAppName, a value-token App profile (an access word's), whose
// writes carry the marker. The chooser runs for neither, so the same write through either is one
// key.
func keyedTwoSecretRig(t *testing.T, o Options) (*rig, *githubWriteStand) {
	t.Helper()
	o.WriteKeys = storetest.Open(t)
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind(workerKind, []string{conditionalHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, workerKind), swapBinding(keyedAppName, workerKind)},
	}
	r := newServedRig(t, []string{conditionalHost}, rules, o)
	conn := testConnection()
	conn.EnrollmentID = uuid.NewString()
	conn.Names[keyedAppName] = requests.AirlockGrantName{Type: "github-app", Slots: map[string]string{requests.SlotValue: keyedAppPlaceholder}}
	r.grants.setConnection(workerPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName:   {Slots: map[string]string{requests.SlotValue: workerValue}},
		keyedAppName: {Type: "github-app", GitHubValue: githubname.ValueToken, Slots: map[string]string{requests.SlotValue: "ghs_the-real-app-token"}},
	})
	stand := newGitHubWriteStand(r.proxy.clock)
	r.answerWith(stand.answer)
	return r, stand
}

// TestARerunThroughASecretOfAnotherClassIsUnknown: the same comment through a stored token with no
// github block and through a value-token App profile of the same grant is one key, and only the
// App's carries the marker. A comment the stored token sent unmarked, which GitHub made and whose
// answer it cut, sent again through the App inside the window is answered 409
// GITHUB_WRITE_OUTCOME_UNKNOWN, and nothing is sent again: no read for a marker can find a comment
// that never carried one. Resolved by the rerun's class in place of the attempt's, the rerun reads
// the issue for a marker, finds none, and GitHub makes the comment a second time.
func TestARerunThroughASecretOfAnotherClassIsUnknown(t *testing.T) {
	const body = `{"body":"looks good"}`
	r, stand := keyedTwoSecretRig(t, Options{Clock: fakeClock()})
	fake := r.fake(t)
	sentAt := fake.Now()
	stand.comments.DropNextWrite()
	if lost, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the stored token's comment whose answer was cut = %d %q, want 502", lost.StatusCode, text)
	}
	writeLines(t, r, 1)
	if sent := sentTo(r, http.MethodPost, keyedComments); len(sent) != 1 || sent[0].Body != body {
		t.Fatalf("the stand-in was sent %v, want the stored token's comment byte for byte", sent)
	}
	fake.Advance(time.Second)
	rerun := r.callInBackground(r.client(workerPlaceholder), http.MethodPost, "https://"+conditionalHost+keyedComments, body,
		"Authorization", "token "+keyedAppPlaceholder, "Content-Type", "application/json")
	settleAt := sentAt.Add(keyedSettle)
	testwait.Until(t, "the rerun to be answered, or to wait for the settle", func() (bool, bool) {
		return true, len(rerun) == 1 || slices.ContainsFunc(fake.Armed(), settleAt.Equal)
	})
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusConflict || answer.answer.Header.Get(codeHeader) != codeGitHubWriteOutcomeUnknown {
		t.Fatalf("the comment run again through the App = %v %q, %v; want 409 %s", answer.answer, answer.body, answer.err, codeGitHubWriteOutcomeUnknown)
	}
	if posts, comments := len(sentTo(r, http.MethodPost, keyedComments)), len(stand.comments.Of("acme/a#7")); posts != 1 || comments != 1 {
		t.Errorf("the stand-in was sent %d POSTs and holds %d comments, want 1 and 1", posts, comments)
	}
	lines := writeLines(t, r, 2)
	if lines[0].fields["write_class"] != writeClassUnmarked || lines[1].fields["write_class"] != writeClassMarker ||
		lines[1].fields["write_outcome"] != writeOutcomeUnknown || lines[0].fields["write_attempt"] != lines[1].fields["write_attempt"] {
		t.Errorf("the lines say %v and %v, want the unmarked attempt, then the marker-class rerun of it answered unknown", lines[0].fields, lines[1].fields)
	}
}

// TestRerunOutcomeIsReadFromTheRun: a rerun whose answer is lost after GitHub restarted the run is
// read from its run when it is run again: the run started after the first send, so the rerun is
// answered 201 and nothing is sent again.
func TestRerunOutcomeIsReadFromTheRun(t *testing.T) {
	const path = "/repos/acme/a/actions/runs/9/rerun"
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, path, standDropAfter) })
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, ""); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped rerun = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, path, "")
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusCreated {
		t.Fatalf("the rerun run again = %v %q, %v; want 201", answer.answer, answer.body, answer.err)
	}
	if posts, reads := len(sentTo(r, http.MethodPost, path)), len(sentTo(r, http.MethodGet, "/repos/acme/a/actions/runs/9")); posts != 1 || reads != 1 {
		t.Errorf("the stand-in was sent %d reruns and %d run reads, want 1 and 1", posts, reads)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeFound || lines[1].fields["write_class"] != writeClassUnmarked {
		t.Errorf("the rerun's line says %v, want found-marker, class unmarked", lines[1].fields)
	}
}

// TestDispatchWithoutRequestIDIsNeverResent: a workflow dispatch whose workflow declares no
// request_id, whose answer is lost, is answered 409 GITHUB_WRITE_OUTCOME_UNKNOWN each time it is
// run again inside the window, and nothing is sent; once 15 minutes have passed since its send, the
// same dispatch is a new attempt, and is sent.
func TestDispatchWithoutRequestIDIsNeverResent(t *testing.T) {
	const path, body = "/repos/acme/a/actions/workflows/ci.yml/dispatches", `{"ref":"main","inputs":{"x":"1"}}`
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) {
		s.workflow = "on:\n  workflow_dispatch:\n    inputs:\n      x:\n        type: string\n"
		s.drop = dropFirst(r, path, standDropAfter)
	})
	sentAt := fake.Now()
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped dispatch = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	for _, after := range []time.Duration{time.Second, 5 * time.Minute} {
		fake.Set(sentAt.Add(after))
		rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, path, body)
		if after < keyedSettle {
			fake.AwaitArmedAt(t, "the rerun's wait for the settle", sentAt.Add(keyedSettle))
			fake.Advance(keyedSettle)
		}
		answer := testwait.Receive(t, "the dispatch run again", rerun)
		if answer.err != nil || answer.answer.StatusCode != http.StatusConflict || answer.answer.Header.Get(codeHeader) != codeGitHubWriteOutcomeUnknown ||
			answer.answer.Header.Get(forwardedHeader) != "false" || !strings.Contains(answer.body, codeGitHubWriteOutcomeUnknown) {
			t.Fatalf("the dispatch run again %s after its send = %v %q, %v; want 409 %s, not forwarded", after, answer.answer, answer.body, answer.err, codeGitHubWriteOutcomeUnknown)
		}
		if posts := len(sentTo(r, http.MethodPost, path)); posts != 1 {
			t.Fatalf("%s after the send the stand-in was sent %d dispatches, want the lost one alone", after, posts)
		}
	}
	fake.Set(sentAt.Add(keyedWindow + time.Second))
	again, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body)
	if again.StatusCode != http.StatusNoContent {
		t.Fatalf("the dispatch after the window = %d %q, want 204", again.StatusCode, text)
	}
	if posts := len(sentTo(r, http.MethodPost, path)); posts != 2 {
		t.Errorf("the stand-in was sent %d dispatches, want 2", posts)
	}
}

// TestDispatchWithRequestIDIsFoundByItsRun: a dispatch of a workflow that declares request_id as a
// string and carries it in its run-name is sent with request_id the attempt's id; its lost answer,
// run again, is found by the run whose title holds that id, and is answered 204 with nothing sent
// again.
func TestDispatchWithRequestIDIsFoundByItsRun(t *testing.T) {
	const path, body = "/repos/acme/a/actions/workflows/ci.yml/dispatches", `{"ref":"main","inputs":{"x":"1"}}`
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) {
		s.workflow = "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        type: string\n      x:\n        type: string\n"
		s.drop = dropFirst(r, path, standDropAfter)
	})
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped dispatch = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	var sent workflowDispatch
	if err := json.Unmarshal([]byte(sentTo(r, http.MethodPost, path)[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	var requestID string
	if err := json.Unmarshal(sent.Inputs["request_id"], &requestID); err != nil || len(requestID) != 16 || string(sent.Inputs["x"]) != `"1"` {
		t.Fatalf("the dispatch was sent with inputs %v, want x and request_id the attempt", sent.Inputs)
	}
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, path, body)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the dispatch run again", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusNoContent {
		t.Fatalf("the dispatch run again = %v %q, %v; want 204", answer.answer, answer.body, answer.err)
	}
	if posts := len(sentTo(r, http.MethodPost, path)); posts != 1 {
		t.Errorf("the stand-in was sent %d dispatches, want 1", posts)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeFound || lines[1].fields["write_attempt"] != requestID {
		t.Errorf("the rerun's line says %v, want found-marker for attempt %s", lines[1].fields, requestID)
	}
}

// TestLabelsResendAfterALostAnswer: labels added whose answer is lost are sent again when run
// again (repeat_safe), under the same attempt: GitHub takes labels it holds as a no-op.
func TestLabelsResendAfterALostAnswer(t *testing.T) {
	const path, body = "/repos/acme/a/issues/7/labels", `{"labels":["bug"]}`
	r, _, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, path, standDropAfter) })
	if lost, _ := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, body); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the dropped labels = %d, want 502", lost.StatusCode)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, path, body)
	fake.AwaitArmedAt(t, "the rerun's wait for the settle", fake.Now().Add(keyedSettle-time.Second))
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the labels run again", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusOK {
		t.Fatalf("the labels run again = %v %q, %v; want 200", answer.answer, answer.body, answer.err)
	}
	if posts := sentTo(r, http.MethodPost, path); len(posts) != 2 || posts[1].Body != body {
		t.Errorf("the stand-in was sent %v, want the labels twice, as written", posts)
	}
	if lines := writeLines(t, r, 2); lines[1].fields["write_outcome"] != writeOutcomeResent || lines[1].fields["write_class"] != writeClassRepeatSafe ||
		lines[0].fields["write_attempt"] != lines[1].fields["write_attempt"] {
		t.Errorf("the lines say %v and %v, want sent and resent under one attempt, class repeat_safe", lines[0].fields, lines[1].fields)
	}
}

// TestACredentialWriteIsNeverKept: GitHub answers a runner's registration-token POST with a
// credential, so the write is sent unkeyed and no answer of it is kept: no row is written, and one
// whose answer GitHub cut, run again, is sent again and answered GitHub's new token, never a kept
// one, never 409. Keyed, the write is an unmarked write whose lost answer, run again, is answered
// 409, and whose answer the broker keeps in its Postgres for a day.
func TestACredentialWriteIsNeverKept(t *testing.T) {
	const path = "/repos/acme/a/actions/runners/registration-token"
	r, st, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	stand.set(func(s *githubWriteStand) { s.drop = dropFirst(r, path, standDropAfter) })
	if lost, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, path, ""); lost.StatusCode != http.StatusBadGateway {
		t.Fatalf("the registration token whose answer was cut = %d %q, want 502", lost.StatusCode, text)
	}
	writeLines(t, r, 1)
	fake.Advance(time.Second)
	rerun := keyedBackground(r, r.client(workerPlaceholder), http.MethodPost, path, "")
	settleAt := fake.Now().Add(keyedSettle - time.Second)
	testwait.Until(t, "the rerun to be answered, or to wait for the settle", func() (bool, bool) {
		return true, len(rerun) == 1 || slices.ContainsFunc(fake.Armed(), settleAt.Equal)
	})
	fake.Advance(keyedSettle)
	answer := testwait.Receive(t, "the rerun's answer", rerun)
	if answer.err != nil || answer.answer.StatusCode != http.StatusCreated || !strings.Contains(answer.body, "runner-registration-token-2") {
		t.Fatalf("the registration token run again = %v %q, %v; want 201 with GitHub's second token", answer.answer, answer.body, answer.err)
	}
	if posts := len(sentTo(r, http.MethodPost, path)); posts != 2 {
		t.Errorf("the stand-in was sent %d POSTs, want 2", posts)
	}
	var rows int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_write_keys`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the keys table holds %d rows (%v), want none", rows, err)
	}
	for _, line := range writeLines(t, r, 2) {
		if line.fields["write_outcome"] != writeOutcomeCredential || line.fields["write_attempt"] != nil {
			t.Errorf("a registration token's line says %v, want write_outcome %s and no attempt", line.fields, writeOutcomeCredential)
		}
	}
}

// TestAWriteAfterAnAnsweredOneIsNew: a comment GitHub answered closes its attempt, so the same
// comment sent after it is a deliberate repeat: a new attempt, posted, a second comment.
func TestAWriteAfterAnAnsweredOneIsNew(t *testing.T) {
	r, _, stand := keyedRig(t, Options{}, true)
	for i := range 2 {
		if answer, body := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"again"}`); answer.StatusCode != http.StatusCreated {
			t.Fatalf("comment %d = %d %q, want 201", i+1, answer.StatusCode, body)
		}
		writeLines(t, r, i+1)
	}
	posted := sentTo(r, http.MethodPost, keyedComments)
	if len(posted) != 2 || len(stand.comments.Of("acme/a#7")) != 2 {
		t.Fatalf("the stand-in was sent %d POSTs and holds %d comments, want 2 and 2", len(posted), len(stand.comments.Of("acme/a#7")))
	}
	if first, second := markedAttempt(bodyText(t, posted[0].Body)), markedAttempt(bodyText(t, posted[1].Body)); first == "" || first == second {
		t.Errorf("the two comments carry the attempts %q and %q, want two attempts", first, second)
	}
}

// TestAnAttemptWhoseHolderIsGoneIsReadNotResent: an attempt still sending, whose holder took it
// past the hold (a pod that ended mid-send), is claimed by the same write sent again, which reads
// what it made rather than sending it again.
func TestAnAttemptWhoseHolderIsGoneIsReadNotResent(t *testing.T) {
	r, st, stand := keyedRig(t, Options{Clock: fakeClock()}, true)
	fake := r.fake(t)
	conn, err := r.grants.AirlockConnection(t.Context(), workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"body":"from a pod that ended"}`
	attempt, sentAt := "0123456789abcdef", fake.Now().Add(-5*time.Minute)
	if admitted, _, err := st.AdmitGitHubWrite(t.Context(), store.GitHubWrite{
		Attempt: attempt, Key: writeKeyOf(conn.EnrollmentID, conn.SessionID, "acme", http.MethodPost, keyedComments, []byte(body)),
		EnrollmentID: conn.EnrollmentID, Session: conn.SessionID, Account: "acme", Method: http.MethodPost, Target: keyedComments, Class: writeClassMarker, Holder: "a pod that ended",
	}, store.GitHubWriteTimes{Now: sentAt, Window: keyedWindow, Hold: keyedHold}); err != nil || !admitted {
		t.Fatalf("admit the ended pod's attempt = %t, %v", admitted, err)
	}
	made := stand.place("acme/a#7", "from a pod that ended"+writeMarker(attempt), sentAt)
	answer, text := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, body)
	if answer.StatusCode != http.StatusCreated || !strings.Contains(text, fmt.Sprintf(`"id":%d`, made.ID)) {
		t.Fatalf("the write sent again = %d %q, want 201 with comment %d", answer.StatusCode, text, made.ID)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 0 {
		t.Errorf("the stand-in was sent %d POSTs, want none", posts)
	}
}

// TestWriteKeysUnavailableSendsNothing: a write whose key the store cannot admit is answered 503
// GITHUB_WRITE_KEYS_UNAVAILABLE, and nothing reaches GitHub: a write sent without its key could be
// made twice.
func TestWriteKeysUnavailableSendsNothing(t *testing.T) {
	r, st, _ := keyedRig(t, Options{}, true)
	st.Pool.Close()
	answer, body := keyedCall(r, r.client(workerPlaceholder), http.MethodPost, keyedComments, `{"body":"x"}`)
	if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != codeGitHubWriteKeysUnavailable || strings.Contains(body, "closed") {
		t.Fatalf("the write = %d %q %q, want 503 %s naming no store words", answer.StatusCode, answer.Header.Get(codeHeader), body, codeGitHubWriteKeysUnavailable)
	}
	if posts := len(sentTo(r, http.MethodPost, keyedComments)); posts != 0 {
		t.Errorf("the stand-in was sent %d POSTs, want none", posts)
	}
}
