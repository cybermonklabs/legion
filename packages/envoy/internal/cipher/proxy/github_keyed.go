// packages/envoy/internal/cipher/proxy/github_keyed.go
// Every write an agent's session sends to GitHub's API through the airlock carries a key. GitHub
// takes no idempotency key for a comment, a review, an issue, a rerun or a dispatch, and a write
// whose answer never reached gh cannot be told from one GitHub never took, so a gh that is run
// again after a lost answer would write twice. The proxy
// keys each write by what names it - the enrollment, the session, the account, the method, the
// target and the body the caller sent - and admits each attempt by a row in the broker's own
// Postgres (store.AdmitGitHubWrite) before anything is sent. While one attempt is open, an
// identical write joins it rather than sending again: it waits for the attempt that is being sent
// and is answered what GitHub answered it, and it is given the kept answer of an attempt GitHub
// answered whose answer never reached gh. An attempt whose outcome GitHub's answer does not say (a
// 5xx, a timeout, a connection lost after the send) is resolved by the next identical write, no
// earlier than keyedSettle after the attempt's last send, by its class's rule
// (github_keyed_class.go): a marker-class write is read for its marker and sent again under the
// same attempt only where the read finds none; a repeat_safe write is sent again; an unmarked
// write is read from its run where it has one, and is otherwise answered that its outcome is
// unknown, and not sent again until its window has passed. A read that fails, or that stops at
// its bound with pages left unread, finds nothing a resend can stand on: the write is answered
// unknown. Once GitHub's answer to an attempt has reached gh, the attempt is closed, and an
// identical write after it is a deliberate repeat, sent as a new attempt. An answer of no body (a
// dispatch's 204) is sent to gh before the attempt is settled (answerDelivered), so one that does
// not reach gh leaves the attempt undelivered.
package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/clock"
)

// WriteKeys is where the keys of GitHub writes live: the broker's Postgres, every pod's alike
// (store.Store). Options.WriteKeys gives it; a proxy given none keys nothing.
type WriteKeys interface {
	AdmitGitHubWrite(ctx context.Context, w store.GitHubWrite, at store.GitHubWriteTimes) (bool, store.GitHubWriteRow, error)
	ClaimGitHubWrite(ctx context.Context, attempt, holder string, at store.GitHubWriteTimes) (store.GitHubWriteRow, bool, error)
	ResendGitHubWrite(ctx context.Context, attempt, holder string, now time.Time) (bool, error)
	SettleGitHubWrite(ctx context.Context, attempt, holder string, outcome store.GitHubWriteOutcome) (bool, error)
	CloseGitHubWrite(ctx context.Context, attempt, state string) (bool, error)
	AwaitGitHubWrite(ctx context.Context, attempt string, c clock.Clock, bound, hold time.Duration) (store.GitHubWriteRow, error)
}

// The spans a keyed write runs by.
const (
	// keyedWindow is how long after an open attempt's last send an identical write joins it or
	// resolves it, rather than being a new attempt (the relay's ghKeyedWindow).
	keyedWindow = 15 * time.Minute
	// keyedAwait is how long an identical write waits for an attempt being sent, and keyedHold how
	// long a call may hold an attempt's row before the row is taken as held by a call that is gone.
	// A send's own bound, keyedSendBound, is under keyedHold, so a live holder of most writes
	// settles first. A workflow dispatch's first attempt reads its workflow before it sends
	// (keyedReadBound, then keyedSendBound), and so can be held past keyedHold by a live call: the
	// call that takes it then reads the dispatch's runs and sends nothing, so it is not sent twice.
	keyedAwait = 2 * time.Minute
	keyedHold  = 2 * time.Minute
	// keyedSettle is how long after an attempt's last send its outcome is first read: GitHub can
	// answer a request with its own timeout (10 s) and make the comment, or the run, after it
	// (the relay's ghKeyedSettle).
	keyedSettle = 15 * time.Second
	// keyedSkew is the margin a read of what an attempt made takes against GitHub's own clock.
	keyedSkew = time.Minute
	// keyedSendBound bounds one send of an attempt, its answer read whole.
	keyedSendBound = 90 * time.Second
	// keyedReadBound bounds the whole read of what an attempt made.
	keyedReadBound = 60 * time.Second
	// keyedRecordBound bounds the store's write once a call has GitHub's answer, which the
	// command's going away must not cut short.
	keyedRecordBound = 10 * time.Second
	// keyedBodyBound is the most of a write's body, and of an answer, the proxy holds: a larger
	// write is carried unkeyed, and a larger answer is kept as its status alone.
	keyedBodyBound = 1 << 20
	// keyedFlushBound is how long an HTTP/2 stream is held open after a keyed write's answer of
	// no body is flushed, for the connection's write of it to fail (answerDelivered).
	keyedFlushBound = time.Second
	// keyedAdmitTries bounds the admissions one write makes: once more after each open attempt
	// it found had closed with nothing made, or had lapsed, or was claimed by another call first.
	keyedAdmitTries = 4
)

// The outcomes of a keyed write, which its call's line names (write_outcome).
const (
	writeOutcomeSent        = "sent"
	writeOutcomeJoined      = "joined"
	writeOutcomeFound       = "found-marker"
	writeOutcomeResent      = "resent"
	writeOutcomeUnknown     = "unknown"
	writeOutcomeTooLarge    = "too-large-unkeyed"
	writeOutcomeUnkeyed     = "unkeyed"
	writeOutcomeCredential  = "credential-unkeyed"
	writeOutcomeUnavailable = "unavailable"
)

// The codes of the answers the keyed transport writes itself.
const (
	// codeGitHubWriteOutcomeUnknown: the write is identical to an attempt whose outcome no read
	// could tell, so it is not sent again inside the window, 409.
	codeGitHubWriteOutcomeUnknown = "GITHUB_WRITE_OUTCOME_UNKNOWN"
	// codeGitHubWriteKeysUnavailable: the broker could not read or write the write's key, so
	// nothing was sent, 503.
	codeGitHubWriteKeysUnavailable = "GITHUB_WRITE_KEYS_UNAVAILABLE"
)

// githubKeyedCall is who sends a write and on whose behalf: the enrollment and the session the
// key names, the account the write is served for, and whether the secret that serves it releases
// an App installation's token (marksWrites), which alone may mark a write.
type githubKeyedCall struct {
	enrollment, session, account string
	app                          bool
}

// githubKeyedTransport carries one write to GitHub's API under its key (the package doc). It
// is one call's own, made by serveBound, which calls finish once the answer has reached the
// command or failed to.
type githubKeyedTransport struct {
	keys  WriteKeys
	clock clock.Clock
	base  http.RoundTripper
	// reads is the transport the reads of what an attempt made go through: base's own, under the
	// transport that records the call's upstream status and rate limit, so a read leaves the
	// write's call line alone and writes a line of its own (keyedReadLines).
	reads  http.RoundTripper
	result *boundResult
	call   githubKeyedCall
	log    *slog.Logger
	// graphql is the call's one parse of a GraphQL request: serveBound's for the chooser
	// (readGitHubGraphQL), whose body is the request's, already read, or RoundTrip's own of a body
	// no chooser read; the zero value for every other request.
	graphql githubGraphQL

	write     *githubWrite
	holder    string
	attempt   string
	firstSent time.Time
	// held says this call holds the attempt's row, which finish settles unless the flow already
	// did (settled); unsent is the state it leaves a held row in where nothing was sent: refused
	// (closed) for an attempt this call admitted, unresolved for one it claimed.
	held, settled bool
	unsent        string
	// sent says the attempt was handed to the transport, and left that its request was written to
	// GitHub whole, after which GitHub may have acted on it.
	sent bool
	left atomic.Bool
	// answer is GitHub's answer to the send, as kept, and verdict what it says.
	answer  *keptAnswer
	verdict writeVerdict
	// delivering is an undelivered attempt whose kept answer this call gives the command, and
	// delivered the state finish closes it in once that answer has reached the command.
	delivering, delivered string
}

// keptAnswer is GitHub's answer to one send as the proxy keeps it: its status, its body where the
// whole of it was within keyedBodyBound (a body of no bytes, never nil, where the answer had none,
// which the store tells from a body too large to keep), and the object it names (its url member).
type keptAnswer struct {
	status    int
	body      []byte
	objectURL string
}

// randomID is 16 random lowercase hex digits: an attempt's id, or a holder's.
func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// times is now with the windows the proxy keys under.
func (t *githubKeyedTransport) times(now time.Time) store.GitHubWriteTimes {
	return store.GitHubWriteTimes{Now: now, Window: keyedWindow, Hold: keyedHold}
}

// RoundTrip carries out, a request to GitHub's API that is no GET or HEAD (serveBound): a read
// (a GraphQL query, a Markdown render) as it is; a write by its key. A GraphQL request's body is
// the one serveBound read for the chooser (t.graphql); any other body is read whole here, up to
// keyedBodyBound, and a larger one is carried as it is, unkeyed (too-large-unkeyed). A GraphQL
// body the chooser did not read - a call through a token of no serves - is parsed here, into
// t.graphql, so its query is a read, its mutation is classed whichever secret serves it, and the
// call's line names it from this parse (serveBound's logCarried).
func (t *githubKeyedTransport) RoundTrip(out *http.Request) (*http.Response, error) {
	body := t.graphql.body
	if body == nil {
		var rest io.Reader
		var err error
		if body, rest, err = readBounded(out.Body, keyedBodyBound); err != nil {
			return nil, err
		}
		if rest != nil {
			t.result.writeClass, t.result.writeOutcome = writeClassUnmarked, writeOutcomeTooLarge
			return t.base.RoundTrip(withBody(out, io.MultiReader(bytes.NewReader(body), rest), out.ContentLength))
		}
		if out.Method == http.MethodPost && out.URL.Path == githubGraphQLPath {
			t.graphql = parseGitHubGraphQL(body)
		}
	}
	t.write = classifyGitHubWrite(out.Method, out.URL.Path, body, t.graphql, t.call.app)
	if t.write == nil {
		return t.base.RoundTrip(withBody(out, bytes.NewReader(body), int64(len(body))))
	}
	if out.URL.RawQuery != "" {
		// The query is part of what the write names (gh cache delete's ?key=): two writes that
		// differ in it alone are two keys. The class table reads the path alone.
		t.write.target += "?" + out.URL.RawQuery
	}
	t.result.writeClass = t.write.class
	if t.write.credential {
		// GitHub answers it with a credential, which a kept answer would hold in the broker's
		// Postgres, and its backups, for a day.
		t.result.writeOutcome = writeOutcomeCredential
		return t.base.RoundTrip(withBody(out, bytes.NewReader(body), int64(len(body))))
	}
	if t.call.enrollment == "" {
		// A grant of no enrollment, a minted capability's, names nobody a key could be for.
		t.result.writeOutcome = writeOutcomeUnkeyed
		return t.base.RoundTrip(withBody(out, bytes.NewReader(body), int64(len(body))))
	}
	ctx := out.Context()
	key := writeKeyOf(t.call.enrollment, t.call.session, t.call.account, out.Method, t.write.target, body)
	t.holder = randomID()
	for range keyedAdmitTries {
		now := t.clock.Now()
		attempt := randomID()
		admitted, open, err := t.keys.AdmitGitHubWrite(ctx, store.GitHubWrite{
			Attempt: attempt, Key: key, EnrollmentID: t.call.enrollment, Session: t.call.session, Account: t.call.account,
			Method: out.Method, Target: t.write.target, Class: t.write.class, Holder: t.holder,
		}, t.times(now))
		if err != nil {
			return t.unavailable(out, err)
		}
		if admitted {
			t.attempt, t.firstSent, t.held, t.unsent = attempt, now, true, store.GitHubWriteRefused
			t.result.writeAttempt = attempt
			return t.send(out, writeOutcomeSent)
		}
		if open.State == store.GitHubWriteSending && !t.stale(open) {
			t.log.Info(keyedAwaitMessage, "attempt", open.Attempt)
			if open, err = t.keys.AwaitGitHubWrite(ctx, open.Attempt, t.clock, keyedAwait, keyedHold); err != nil {
				return t.unavailable(out, err)
			}
		}
		if (open.State == store.GitHubWriteDone || open.State == store.GitHubWriteRefused || open.State == store.GitHubWriteUndelivered) &&
			open.AnswerStatus != 0 && open.AnswerBody == nil {
			// GitHub's answer was larger than the broker keeps (keyedBodyBound): it is kept as its
			// status alone, which gh cannot read as GitHub's answer.
			return t.unknown(out, open, "GitHub's answer to the identical attempt "+open.Attempt+" was larger than the 1 MiB the broker keeps of an answer, so it cannot be given again")
		}
		switch open.State {
		case store.GitHubWriteDone, store.GitHubWriteRefused:
			if open.AnswerStatus == 0 {
				// Closed with no answer: its send never left the proxy, so it made nothing,
				// and this write is a new attempt.
				continue
			}
			return t.joined(out, open)
		case store.GitHubWriteUndelivered:
			t.delivering, t.delivered = open.Attempt, store.GitHubWriteRefused
			if t.write.verdictOf(open.AnswerStatus, open.AnswerBody) == verdictMade {
				t.delivered = store.GitHubWriteDone
			}
			return t.joined(out, open)
		case store.GitHubWriteLapsed:
			continue
		case store.GitHubWriteSending:
			if !t.stale(open) {
				return t.unknown(out, open, "an identical write, attempt "+open.Attempt+", is still being sent after "+keyedAwait.String())
			}
		}
		claimed, took, err := t.keys.ClaimGitHubWrite(ctx, open.Attempt, t.holder, t.times(t.clock.Now()))
		if err != nil {
			return t.unavailable(out, err)
		}
		if !took {
			continue
		}
		t.attempt, t.firstSent, t.held, t.unsent = claimed.Attempt, claimed.FirstSent, true, store.GitHubWriteUnresolved
		t.result.writeAttempt = claimed.Attempt
		return t.resolve(out, claimed)
	}
	return t.unknown(out, store.GitHubWriteRow{}, fmt.Sprintf("the write's key found an open attempt that closed, lapsed or was taken by another call under each of %d admissions", keyedAdmitTries))
}

// stale says whether row, a sending row, is held by a call that is gone: one that has held it
// keyedHold.
func (t *githubKeyedTransport) stale(row store.GitHubWriteRow) bool {
	return row.HeldAt.Before(t.clock.Now().Add(-keyedHold))
}

// resolve is the uncertain-outcome rule for row, an attempt whose outcome its send's answer did
// not say, which this call has claimed. An attempt sent as a write of another class than this
// one's is left unresolved and answered unknown at once: the key does not name the secret, so a
// comment a stored token sent unmarked can be claimed by the same comment through an App
// installation's token, whose read for a marker would find nothing and send it again. Otherwise,
// no earlier than keyedSettle after its last send, a marker-class write is read for its marker,
// answered with the object found where there is one and sent again under the same attempt where
// there is none; a repeat_safe write is sent again; and an unmarked write is read from its run
// where it has a look, and otherwise, or where that read finds nothing, answered that its outcome
// is unknown.
func (t *githubKeyedTransport) resolve(out *http.Request, row store.GitHubWriteRow) (*http.Response, error) {
	if row.Class != t.write.class {
		return t.unresolved(out, row, "attempt "+row.Attempt+" was sent as a write of class "+row.Class+" and this one is of class "+t.write.class+
			", served by another secret, so no read by this write's rule can say what that attempt made")
	}
	if wait := row.LastSent.Add(keyedSettle).Sub(t.clock.Now()); wait > 0 {
		if err := t.clock.Sleep(out.Context(), wait); err != nil {
			return nil, err
		}
	}
	switch t.write.class {
	case writeClassRepeatSafe:
		return t.resend(out)
	case writeClassMarker:
		found, err := t.look(out, row)
		if err != nil {
			return t.unresolved(out, row, "the read of what attempt "+row.Attempt+" made failed ("+err.Error()+"), so it was not sent again")
		}
		if found != nil {
			return t.found(out, found)
		}
		return t.resend(out)
	}
	if t.write.look != lookNone {
		found, err := t.look(out, row)
		if err != nil {
			return t.unresolved(out, row, "the read of what attempt "+row.Attempt+" made failed ("+err.Error()+")")
		}
		if found != nil {
			return t.found(out, found)
		}
		return t.unresolved(out, row, "no read found what attempt "+row.Attempt+" made")
	}
	return t.unresolved(out, row, "GitHub's answer to attempt "+row.Attempt+" was lost, and nothing it makes carries a mark that a read could find")
}

// resend sends the attempt this call claimed again, under the same id, once the row says so.
func (t *githubKeyedTransport) resend(out *http.Request) (*http.Response, error) {
	ok, err := t.keys.ResendGitHubWrite(out.Context(), t.attempt, t.holder, t.clock.Now())
	if err != nil {
		return t.unavailable(out, err)
	}
	if !ok {
		t.held = false
		return t.unknown(out, store.GitHubWriteRow{GitHubWrite: store.GitHubWrite{Attempt: t.attempt}, FirstSent: t.firstSent},
			"attempt "+t.attempt+" was taken by another call before it was sent again")
	}
	return t.send(out, writeOutcomeResent)
}

// send sends the attempt: the caller's body, its text ended with the attempt's marker for a
// marker-class write, a workflow dispatch's inputs naming the attempt where its workflow takes
// one. It reads GitHub's answer whole, up to keyedBodyBound, and keeps it, with what it says
// (verdictOf), for finish; the answer goes on to the command as it came.
func (t *githubKeyedTransport) send(out *http.Request, outcome string) (*http.Response, error) {
	body := t.write.body
	if t.write.mark != nil {
		marked, err := t.write.mark(t.attempt)
		if err != nil {
			return nil, err
		}
		body = marked
	}
	if t.write.look == lookDispatchRun && outcome == writeOutcomeSent {
		body = t.dispatchBody(out, body)
	}
	ctx, cancel := t.clock.WithTimeout(out.Context(), keyedSendBound)
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			t.left.Store(true)
		}
	}}
	request := withBody(out.WithContext(httptrace.WithClientTrace(ctx, trace)), bytes.NewReader(body), int64(len(body)))
	t.sent = true
	t.result.writeOutcome = outcome
	answer, err := t.base.RoundTrip(request)
	if err != nil {
		cancel()
		return nil, err
	}
	kept, rest, err := readBounded(answer.Body, keyedBodyBound)
	if err != nil {
		answer.Body.Close()
		cancel()
		return nil, err
	}
	t.answer = &keptAnswer{status: answer.StatusCode}
	if rest == nil {
		t.answer.body = kept
		t.answer.objectURL = objectURLOf(kept)
		t.verdict = t.write.verdictOf(answer.StatusCode, kept)
		answer.Body.Close()
		answer.Body = &cancelledBody{Reader: bytes.NewReader(kept), cancel: cancel}
		return answer, nil
	}
	t.verdict = t.write.verdictOf(answer.StatusCode, nil)
	answer.Body = &cancelledBody{Reader: io.MultiReader(bytes.NewReader(kept), rest), closer: answer.Body, cancel: cancel}
	return answer, nil
}

// cancelledBody is an answer's body whose close ends the context its send ran under.
type cancelledBody struct {
	io.Reader
	closer io.Closer
	cancel context.CancelFunc
}

func (b *cancelledBody) Close() error {
	defer b.cancel()
	if b.closer != nil {
		return b.closer.Close()
	}
	return nil
}

// finish settles the attempt this call holds, once its answer has reached the command (delivered)
// or failed to, on a context of its own that the command's going away does not end: an attempt
// sent with no answer, or whose answer does not say what GitHub did, unresolved, where its request
// may have reached GitHub, and else as nothing was sent; an attempt GitHub answered, undelivered
// where its answer did not reach the command, else done or refused by what the answer says. An
// undelivered attempt whose kept answer this call gave the command is closed. A store write that
// fails is logged: the row stays sending until its hold passes, when the next identical write
// claims it and reads what it made.
func (t *githubKeyedTransport) finish(delivered bool) {
	if t == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), keyedRecordBound)
	defer cancel()
	if t.delivering != "" && delivered {
		if _, err := t.keys.CloseGitHubWrite(ctx, t.delivering, t.delivered); err != nil {
			t.log.Error(keyedStoreFailedMessage, "attempt", t.delivering, "error", err.Error())
		}
	}
	if !t.held || t.settled {
		return
	}
	outcome := store.GitHubWriteOutcome{State: t.unsent}
	switch {
	case !t.sent:
	case t.answer == nil:
		if t.left.Load() {
			outcome.State = store.GitHubWriteUnresolved
		}
	default:
		outcome.Status, outcome.Body, outcome.ObjectURL = t.answer.status, t.answer.body, t.answer.objectURL
		switch {
		case t.verdict == verdictUnknown:
			outcome.State = store.GitHubWriteUnresolved
		case !delivered:
			outcome.State = store.GitHubWriteUndelivered
		case t.verdict == verdictMade:
			outcome.State = store.GitHubWriteDone
		default:
			outcome.State = store.GitHubWriteRefused
		}
	}
	t.settle(ctx, outcome)
}

// settle leaves the attempt this call holds where outcome says, on ctx. A store write that fails is
// logged: the row stays sending until its hold passes, when the next identical write claims it.
func (t *githubKeyedTransport) settle(ctx context.Context, outcome store.GitHubWriteOutcome) {
	if _, err := t.keys.SettleGitHubWrite(ctx, t.attempt, t.holder, outcome); err != nil {
		t.log.Error(keyedStoreFailedMessage, "attempt", t.attempt, "state", outcome.State, "error", err.Error())
	}
}

// settleClaimed settles the attempt this call claimed at once, on a context the command's going away
// does not end, and marks it settled, so finish leaves it as it stands.
func (t *githubKeyedTransport) settleClaimed(out *http.Request, outcome store.GitHubWriteOutcome) {
	t.settled = true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(out.Context()), keyedRecordBound)
	defer cancel()
	t.settle(ctx, outcome)
}

// keyedStoreFailedMessage is logged, at ERROR, when a keyed write's store write after its call
// failed, followed by attempt=, state= where it was a settle, and error=.
const keyedStoreFailedMessage = "airlock proxy: a GitHub write's key could not be settled"

// keyedAwaitMessage is logged, at INFO, when a keyed write waits for an identical attempt another
// call is sending, followed by attempt=.
const keyedAwaitMessage = "airlock proxy: a GitHub write waits for an identical attempt being sent"

// marksWrites says whether a write served by secret carries the marker: where secret releases an
// App installation's token - a github-app, github-app-kms or github-installations secret
// (policy.ServesGitHubTokens) whose github value is installations or token - and nowhere else. The
// App's own JSON Web Token (value app) is no installation's, and a stored token, the secret of the
// repositories outside the App's installations, has no github block.
func marksWrites(secret requests.AirlockSecret) bool {
	return policy.ServesGitHubTokens(secret.Type) && secret.GitHubValue != githubname.ValueApp
}

// joined answers the command with row's kept answer: the answer GitHub gave the attempt this
// write is identical to.
func (t *githubKeyedTransport) joined(out *http.Request, row store.GitHubWriteRow) (*http.Response, error) {
	t.result.writeOutcome, t.result.writeAttempt = writeOutcomeJoined, row.Attempt
	return keyedAnswer(out, row.AnswerStatus, row.AnswerBody), nil
}

// found answers the command with what a read found the attempt this call claimed made, as GitHub
// answers a write it made, and keeps it as that attempt's answer, made, for finish: done where it
// reaches the command, and undelivered where it does not, so the same write run again is given it.
func (t *githubKeyedTransport) found(out *http.Request, found *writeFound) (*http.Response, error) {
	t.result.writeOutcome = writeOutcomeFound
	t.sent = true
	t.answer = &keptAnswer{status: found.status, body: found.body, objectURL: found.objectURL}
	t.verdict = verdictMade
	return keyedAnswer(out, found.status, found.body), nil
}

// unresolved leaves the attempt this call claimed unresolved, as it found it, and answers the
// command that its outcome is unknown.
func (t *githubKeyedTransport) unresolved(out *http.Request, row store.GitHubWriteRow, why string) (*http.Response, error) {
	t.settleClaimed(out, store.GitHubWriteOutcome{State: store.GitHubWriteUnresolved})
	return t.unknown(out, row, why)
}

// unknown answers the command 409 GITHUB_WRITE_OUTCOME_UNKNOWN: why, the attempt and its first
// send, and what to do. Nothing of this write was sent.
func (t *githubKeyedTransport) unknown(out *http.Request, row store.GitHubWriteRow, why string) (*http.Response, error) {
	t.result.writeOutcome, t.result.own = writeOutcomeUnknown, codeGitHubWriteOutcomeUnknown
	message := "airlock: this GitHub write was not sent: " + why + ". Read the target to see whether the earlier attempt took effect before you write again; " +
		"the same write is sent as a new attempt " + keyedWindow.String() + " after the earlier attempt's last send."
	body, _ := jsonText(map[string]any{
		"message": message, "code": codeGitHubWriteOutcomeUnknown, "attempt": row.Attempt, "first_sent": formatSent(row.FirstSent),
	})
	return keyedAnswer(out, http.StatusConflict, body), nil
}

// formatSent is a send's moment as a line and an answer name it, or "" for none.
func formatSent(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// unavailable answers the command 503 GITHUB_WRITE_KEYS_UNAVAILABLE: the store could not admit,
// claim or read the write's key, so nothing was sent, since a write sent without its key could be
// made twice. The store's own words are logged, not answered.
func (t *githubKeyedTransport) unavailable(out *http.Request, err error) (*http.Response, error) {
	if ctxErr := out.Context().Err(); ctxErr != nil {
		return nil, ctxErr
	}
	t.log.Error(keyedStoreFailedMessage, "error", err.Error())
	t.result.writeOutcome, t.result.own = writeOutcomeUnavailable, codeGitHubWriteKeysUnavailable
	body, _ := jsonText(map[string]any{
		"message": "airlock: the broker could not read or write this GitHub write's key, so it was not sent; run it again",
		"code":    codeGitHubWriteKeysUnavailable,
	})
	return keyedAnswer(out, http.StatusServiceUnavailable, body), nil
}

// keyedAnswer is an answer the keyed transport gives in GitHub's place: status, and body as JSON.
func keyedAnswer(out *http.Request, status int, body []byte) *http.Response {
	header := http.Header{}
	if len(body) > 0 {
		header.Set("Content-Type", "application/json; charset=utf-8")
	}
	return &http.Response{
		Status: strconv.Itoa(status) + " " + http.StatusText(status), StatusCode: status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: out,
	}
}

// objectURLOf is the url member of a JSON object answer, the object a REST write made, or "".
func objectURLOf(body []byte) string {
	var object struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(body, &object) != nil {
		return ""
	}
	return object.URL
}

// readBounded reads r whole where it holds at most bound bytes, answering them and a nil rest; a
// longer r answers its first bound bytes and rest, the reader of what follows. A nil r is empty.
func readBounded(r io.Reader, bound int64) (head []byte, rest io.Reader, err error) {
	if r == nil {
		return nil, nil, nil
	}
	head, err = io.ReadAll(io.LimitReader(r, bound+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(head)) <= bound {
		return head, nil, nil
	}
	return head, r, nil
}

// withBody is out with body, of length n (-1 where unknown), in place of its own.
func withBody(out *http.Request, body io.Reader, n int64) *http.Request {
	request := out.Clone(out.Context())
	request.Body, request.ContentLength = io.NopCloser(body), n
	if n == 0 {
		request.Body = http.NoBody
	}
	request.GetBody = nil
	request.Header.Del("Content-Length")
	return request
}

// errKeyedRead is a read of what an attempt made that GitHub did not answer with what was asked.
var errKeyedRead = errors.New("GitHub's answer to the read could not be read")

// errKeyedBound is a read of what an attempt made that stopped at its bound, keyedPages pages,
// with pages it left unread: the object could be on one of them, so the read found nothing it can
// stand on, and the write is answered unknown rather than sent again.
var errKeyedBound = fmt.Errorf("the read stopped at its bound of %d pages of %d with pages left unread", keyedPages, keyedPage)

// answerDelivered sends an answer of no body (served.whole) to the command and says whether it
// reached the command's connection. Over HTTP/1.1 the flush writes it to the connection and
// returns that write's error. Over HTTP/2 the flush returns once the server has buffered the
// frame, and the server writes its buffer to the connection afterwards: a write that fails there
// closes the connection, which ends every stream on it and so the request's context. So the
// stream is held open, its END_STREAM unsent, for keyedFlushBound or until that context ends,
// whichever is first: a context that ends first is a connection that failed, or a command that
// reset the stream, before the answer was whole. The bound costs an HTTP/2 command that latency on
// each such answer, and HTTP/1.1, which gh speaks to the proxy, nothing.
func answerDelivered(served *statusWriter, r *http.Request) bool {
	if err := http.NewResponseController(served.ResponseWriter).Flush(); err != nil {
		return false
	}
	if r.ProtoMajor < 2 {
		return true
	}
	bound := time.NewTimer(keyedFlushBound)
	defer bound.Stop()
	select {
	case <-r.Context().Done():
		return false
	case <-bound.C:
		return true
	}
}
