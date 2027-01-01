package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// redeliveryCountedOrigin is the origin the replayed calls name, also a call to another origin
// (bus.RedeliveryCall.OtherOrigin), whose URL the report does not carry; the counter reads only a
// call's path, to leave GitHub's free /rate_limit uncounted, and no host.
const redeliveryCountedOrigin = "https://api.github.com"

// redeliveryCallCounter counts on Dispatch's GitHub rate counter what the listener's webhook
// redelivery sweep reports it sent (bus.RedeliveryCalls), under the caller kind
// githubreads.WebhookRedelivery and the App's JWT, as main's Dispatch counted the sweep it ran on
// the same counter (main's webhookSweeper: githubapp.WithRateCounter and ReportCallerHold). It
// replays each call through the counter's transport (githubrate.Counter.Transport) over an answer
// made of the call's status and rate headers, which sends nothing: so the counter records the call,
// its duration, the App JWT count, the per-caller totals and the native receipt as it recorded the
// call the sweep sent on main; a call GitHub did not answer fails as the listener's request ended,
// a timeout, a cancellation or a transport failure (bus.RedeliveryCall.Unanswered), so the receipt
// names the outcome main's receipt named. A call the sweep's client sent to another origin, a
// redirect's target, or with no App bearer (bus.RedeliveryCall.OtherOrigin, NoAppBearer) is
// replayed with neither the App nor its JWT, so the counter counts no App JWT charge for it and its
// receipt names the credential none, as main's counter counted such a trip. A call the sweep's
// client refused under a held limit is counted as refused (githubrate.Counter.Refused), and a hold
// of the sweep's own is reported as a hold on the caller's calls alone
// (githubapp.Client.ReportCallerHold).
//
// A request the sweep sends again, after an answer that did not reach it, counts once whichever
// Dispatch process of the service's queue group takes it. Before it counts a request that names a
// batch (bus.DispatchRedeliveryRequest.Batch), the counter claims the batch's key counted.<batch>
// in the webhook redelivery bucket open opens: it creates the key holding "claimed <token> <ms>",
// a token drawn for this attempt and the time of the claim, and once it has counted it marks the
// key "counted" by compare-and-set over the claim's revision (confirm). An attempt that finds the
// key counted counts nothing. A create that fails, or finds the key, is followed by a read of the
// key (readClaim): where the key holds this attempt's token, the create committed and only its
// reply was lost, so the attempt counts; where it holds another attempt's claim made less than
// redeliveryClaimTimeout ago, which may be counting now, the attempt counts nothing and answers an
// error; where that claim is older, its attempt died or stalled before it marked the key, so the
// attempt takes the claim over by compare-and-set and counts. Right before it counts, the attempt
// checks that it still holds the claim (holdClaim): it writes the claim again, with its token and
// the time then, by compare-and-set over the claim's revision, so that the claim's minute runs from
// the check, and counts nothing where another attempt took the claim over while it stalled, or
// the key is counted. Where that write fails and the read after it finds the attempt's own claim,
// whose time may be that of the write before, the attempt writes the claim's time again by
// compare-and-set over the revision read, and counts only once that write lands. Where the bucket
// cannot be opened, or a write and the read after it both fail, or that write again fails, the
// counter counts nothing, logs it and answers the error (fail-closed): Dispatch answers the request
// not OK, and the listener keeps it and sends it again, to this process or another. So no single
// NATS failure, and no crash, loses a count. The claim, its check, the count and the mark run on a
// context of their own, detached from the request's and bounded by bus.RequestTimeout, the mark on
// one more bound of its own (confirm), so an attempt whose request ended (the service bounds it by
// 3 s) still counts, or counts nothing, and ends. On the ordinary path an attempt that counts
// makes 3 NATS writes, the claim, its check and the mark. A create that fails adds a read of the
// key and, where the read finds another attempt's claim to take over, a write; a check that fails
// adds a read and, where the read finds the attempt's own claim or one to take over, a write: at
// most 5 writes and 2 reads an attempt, each before the retries of the bus's own (bus.KeyValue).
// The bucket's TTL removes the key 72 hours after its last write; the listener drops a request it
// has kept for 71 hours (redeliver's maxReportAge), so it sends none again once its key may be
// gone. The counter also remembers the last redeliveryBatchesKept batches it counted or found
// counted, which count nothing in this process with no read or write; and it answers a batch an
// attempt of this process is counting now with errRedeliveryClaimPending, with no read or write
// (take), so Dispatch answers the request not OK and the listener sends it again.
//
// Named limit, a reporting limit, the residual of the claims: a batch's count is exact except that
// a report is counted once more (never lost) for each Dispatch process that stalls past the 60 s
// takeover between its claim check and its mark, and once more after two NATS failures in a row
// in one request (the mark does not land, then Dispatch's answer does not reach the listener);
// 0 GitHub requests on any credential. The stall: the listener's request ends at 3 s
// (bus.RequestDispatchRedelivery) and the listener sends the report again, to another process or
// to this one, which answers it not OK while the stalled attempt is counting it
// (TestAReportSentAgainToAProcessStillCountingItWaitsForThatCount); once the stalled attempt's
// check is redeliveryClaimTimeout old, the attempt that finds it takes the claim over and counts,
// and the stalled one, resuming, counts too where it stalled before its count, with nothing left
// to check, or counted already where it stalled after it, and its mark fails
// (TestAStalledClaimOwnerCountsOnceMoreOnlyAfterItsCheck). Its check is the last write of its
// claim, made right before its count: after a failed check whose read finds its own claim, the
// write of the claim's time again, so the minute never runs from a write before the check
// (TestAClaimReadBackAfterAFailedCheckIsWrittenAgainBeforeTheCount). A process that dies between
// its count and its mark counts the report once more the same way (the crash limit: main's
// Dispatch lost the counts its memory held on a crash). The failures: the listener sends the report
// again, and the attempt that finds the claim, never marked, once it is redeliveryClaimTimeout old
// takes it over and counts the batch a second time, of at most bus.DispatchRedeliveryRequestBytes
// of calls, about 55 (TestAReportCountsTwiceOnlyWhenItsMarkAndItsAnswerAreBothLost). A lost create
// reply followed by a lost mark reply, both writes landing, counts once: the read-back finds the
// attempt's own claim, and the mark stands. A count made once more costs 0 GitHub requests on any
// credential: record replays the calls over redeliveryAnswers, which sends nothing, githubrate's
// transports send only through the transport they wrap, and the holds it adds again are the ones
// the first count added, with the same starts and ends; it raises only the counted totals and
// receipts of that one batch. It cannot be zero here: the count is made in this process's memory
// and the claim in the bucket, and no write commits both, so after a failure or a stall between
// them no attempt can tell whether the count was made. Zero needs the count itself to be
// idempotent where it lands, each call recorded under its batch and index and deduplicated there,
// in githubrate's counter.
type redeliveryCallCounter struct {
	counter *githubrate.Counter
	// app is the App's name on the counter, as githubapp.New names it: its ID where configured,
	// else its client ID.
	app string
	// token stands for the App's JWT, registered as the App's credential so that the receipts
	// name the credential as the sweep's JWT named it.
	token string
	// claims opens the webhook redelivery bucket that holds the batches claimed and counted; nil
	// keeps them in this process alone.
	claims func(context.Context) (redeliveryClaims, error)
	// now reads the clock a claim's time and age are read on; time.Now outside tests.
	now func() time.Time

	mu sync.Mutex
	// counted holds the batches this process counted or found counted, at most
	// redeliveryBatchesKept, the oldest first in order; pending holds those an attempt of this
	// process is counting now (take, settle).
	counted map[string]bool
	order   []string
	pending map[string]bool
}

// redeliveryBatchesKept bounds the batches the counter remembers having counted: a sweep sends a
// request again at its next batch or sweep, long before this many later requests.
const redeliveryBatchesKept = 1024

// redeliveryClaimTimeout is how long a batch's claim stands unconfirmed before another attempt may
// take it over and count the batch: far longer than the count it guards, which is made in memory
// in milliseconds.
const redeliveryClaimTimeout = time.Minute

// redeliveryCounted is the value of a batch's key once its count is made (confirm).
const redeliveryCounted = "counted"

// errRedeliveryClaimPending is a batch another attempt claimed less than redeliveryClaimTimeout
// ago, or an attempt of this process is counting now, and has not marked counted: it may be
// counting the batch now.
var errRedeliveryClaimPending = errors.New("another attempt claimed the batch and has not marked it counted; it claimed it")

// redeliveryClaims is what the counter does with the webhook redelivery bucket (bus.KeyValue); a
// test stands in for it to lose a write's reply.
type redeliveryClaims interface {
	CreateWithin(ctx context.Context, key string, value []byte) (uint64, error)
	GetWithin(ctx context.Context, key string) (natsgo.KeyValueEntry, error)
	UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error)
}

// redeliveryClaim is a batch's key an attempt holds claimed: the bucket it was written in, the key,
// the attempt's token and the claim's revision, over which the attempt checks the claim and marks
// the key counted. The zero claim, of a counter that keeps its batches in this process alone or of
// a batch a sweep names none for, checks and marks nothing.
type redeliveryClaim struct {
	kv       redeliveryClaims
	key      string
	token    string
	revision uint64
}

func newRedeliveryCallCounter(counter *githubrate.Counter, app *auth.AppConfig, open func(context.Context) (bus.KeyValue, error)) *redeliveryCallCounter {
	if counter == nil || app == nil {
		return nil
	}
	name := app.ClientID
	if app.ID > 0 {
		name = strconv.FormatInt(app.ID, 10)
	}
	c := &redeliveryCallCounter{counter: counter, app: name, token: rand.Text(), now: time.Now, counted: map[string]bool{}, pending: map[string]bool{}}
	if open != nil {
		c.claims = func(ctx context.Context) (redeliveryClaims, error) {
			kv, err := open(ctx)
			return kv, err
		}
	}
	return c
}

// take reports whether this process counted batch, or found it counted, already: then the request
// counts nothing, with no read or write. Otherwise it marks batch pending, an attempt of this
// process counting it now, until settle; it answers an error that wraps errRedeliveryClaimPending,
// and marks nothing, where batch is pending already, so that Dispatch answers a request sent again
// while an attempt of this process still counts it not OK, and the listener keeps it. An empty
// batch, from a sweep that names none, is always counted.
func (c *redeliveryCallCounter) take(batch string) (bool, error) {
	if batch == "" {
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.counted[batch]:
		return true, nil
	case c.pending[batch]:
		return false, fmt.Errorf("%w in this process, which is counting it now", errRedeliveryClaimPending)
	}
	c.pending[batch] = true
	return false, nil
}

// settle ends this process's attempt at batch (take): it remembers batch where the attempt counted
// it or found it counted, and otherwise leaves it to be claimed again by the next request that
// names it.
func (c *redeliveryCallCounter) settle(batch string, counted bool) {
	if batch == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, batch)
	if counted {
		c.remember(batch)
	}
}

// remember records batch as counted in this process, forgetting the oldest past
// redeliveryBatchesKept. The caller holds c.mu.
func (c *redeliveryCallCounter) remember(batch string) {
	if c.counted[batch] {
		return
	}
	if len(c.order) >= redeliveryBatchesKept {
		delete(c.counted, c.order[0])
		c.order = c.order[1:]
	}
	c.counted[batch] = true
	c.order = append(c.order, batch)
}

// firstCount reports whether this attempt is to count batch, and answers the claim it marks once
// it has: it claims batch's key in the bucket (claimBatch). An empty batch, from a sweep that
// names none, and a batch of a counter that keeps its batches in this process alone (take), need
// no claim. Where the batch cannot be claimed it logs it and answers the error, so the request
// counts nothing here and the listener sends it again.
func (c *redeliveryCallCounter) firstCount(ctx context.Context, hook, batch string) (redeliveryClaim, bool, error) {
	if batch == "" || c.claims == nil {
		return redeliveryClaim{}, true, nil
	}
	claim, first, err := c.claimBatch(ctx, hook, batch)
	if err != nil {
		slog.Warn("dispatch: webhook redelivery call report not counted: its batch could not be claimed in the redelivery bucket, so the listener sends it again",
			"hook", hook, "batch", batch, "error", err)
		return redeliveryClaim{}, false, fmt.Errorf("claim webhook redelivery call report %s: %w", batch, err)
	}
	return claim, first, nil
}

// claimBatch claims batch's key for this attempt, under a token drawn for it, and reports whether
// the attempt is to count the batch: true where its create wrote the key, and otherwise as
// readClaim finds the key.
func (c *redeliveryCallCounter) claimBatch(ctx context.Context, hook, batch string) (redeliveryClaim, bool, error) {
	kv, err := c.claims(ctx)
	if err != nil {
		return redeliveryClaim{}, false, err
	}
	key := "counted." + batch
	if hook != "" {
		key = hook + "." + key
	}
	token := rand.Text()
	revision, err := kv.CreateWithin(ctx, key, redeliveryClaimValue(token, c.now()))
	if err == nil {
		return redeliveryClaim{kv: kv, key: key, token: token, revision: revision}, true, nil
	}
	return readClaim(ctx, kv, key, token, c.now(), false, err)
}

// readClaim reads key after this attempt's write of it, under token, answered created, an error:
// it answers the claim this attempt holds and true where the key holds token, the write having
// committed with its reply lost or not landed; with renew, only once it has written the claim's
// time again, now, by compare-and-set over the revision read, since where the write did not land
// the claim's time is that of the write before, and an error where that write fails. It answers
// false where the key is counted; an error where another attempt's claim stands, made less than
// redeliveryClaimTimeout before now; and, where that claim is older, the claim it takes over by
// compare-and-set, and true. Where the key holds nothing, or cannot be read, it answers created.
func readClaim(ctx context.Context, kv redeliveryClaims, key, token string, now time.Time, renew bool, created error) (redeliveryClaim, bool, error) {
	entry, err := kv.GetWithin(ctx, key)
	switch {
	case errors.Is(err, natsgo.ErrKeyNotFound):
		return redeliveryClaim{}, false, created
	case err != nil:
		return redeliveryClaim{}, false, fmt.Errorf("%w; read back: %w", created, err)
	}
	holder, claimedAt, claimed := parseRedeliveryClaim(entry.Value())
	age := now.Sub(claimedAt)
	switch {
	case !claimed:
		return redeliveryClaim{}, false, nil
	case holder == token && !renew:
		return redeliveryClaim{kv: kv, key: key, token: token, revision: entry.Revision()}, true, nil
	case holder == token:
		revision, err := kv.UpdateWithin(ctx, key, redeliveryClaimValue(token, now), entry.Revision())
		if err != nil {
			return redeliveryClaim{}, false, fmt.Errorf("%w; write the claim's time again over the revision read back: %w", created, err)
		}
		return redeliveryClaim{kv: kv, key: key, token: token, revision: revision}, true, nil
	case age < redeliveryClaimTimeout:
		return redeliveryClaim{}, false, fmt.Errorf("%w %s ago", errRedeliveryClaimPending, age.Round(time.Millisecond))
	}
	revision, err := kv.UpdateWithin(ctx, key, redeliveryClaimValue(token, now), entry.Revision())
	if err != nil {
		return redeliveryClaim{}, false, fmt.Errorf("take over the claim another attempt made %s ago: %w", age.Round(time.Second), err)
	}
	return redeliveryClaim{kv: kv, key: key, token: token, revision: revision}, true, nil
}

// holdClaim checks, right before the count, that this attempt still holds claim: it writes the
// claim again, with the attempt's token and the time now, by compare-and-set over the claim's
// revision, and answers the claim at the revision written, so that the claim's minute runs from
// the check. Where that write fails, it reads the key as a failed create does (readClaim, with
// renew): the attempt counts where the key holds its token, the write having landed or not, once
// it has written the claim's time again over the revision read; counts nothing and answers OK
// where the key is counted; and counts nothing and answers errRedeliveryClaimPending where another
// attempt took the claim over while this one stalled, since that attempt counts the batch. Where
// it cannot tell, or that write again fails, it counts nothing, logs it and answers the error, so
// the listener sends the report again. A claim no bucket holds, of a counter that keeps its
// batches in this process alone or of a batch a sweep names none for, needs no check.
func (c *redeliveryCallCounter) holdClaim(ctx context.Context, hook, batch string, claim redeliveryClaim) (redeliveryClaim, bool, error) {
	if claim.kv == nil {
		return claim, true, nil
	}
	now := c.now()
	revision, err := claim.kv.UpdateWithin(ctx, claim.key, redeliveryClaimValue(claim.token, now), claim.revision)
	if err == nil {
		claim.revision = revision
		return claim, true, nil
	}
	held, first, err := readClaim(ctx, claim.kv, claim.key, claim.token, now, true, err)
	if err != nil {
		slog.Warn("dispatch: webhook redelivery call report not counted: right before the count its claim was another attempt's or could not be read or written again in the redelivery bucket, so the listener sends it again",
			"hook", hook, "batch", batch, "error", err)
		return redeliveryClaim{}, false, fmt.Errorf("check the claim of webhook redelivery call report %s: %w", batch, err)
	}
	return held, first, nil
}

// confirm marks claim's key counted, by compare-and-set over the claim's revision, once its batch
// is counted, so that no later attempt takes the claim over and counts the batch again. A mark
// that fails is logged; the count stands, and the request is answered OK (the named limit above).
func (c *redeliveryCallCounter) confirm(ctx context.Context, hook, batch string, claim redeliveryClaim) {
	if claim.kv == nil {
		return
	}
	marking, cancel := context.WithTimeout(context.WithoutCancel(ctx), bus.RequestTimeout)
	defer cancel()
	if _, err := claim.kv.UpdateWithin(marking, claim.key, []byte(redeliveryCounted), claim.revision); err != nil {
		slog.Warn("dispatch: webhook redelivery call report counted, but its batch was not marked counted in the redelivery bucket: sent again, it is counted again once its claim is older than a minute",
			"hook", hook, "batch", batch, "error", err)
	}
}

func redeliveryClaimValue(token string, at time.Time) []byte {
	return []byte("claimed " + token + " " + strconv.FormatInt(at.UnixMilli(), 10))
}

// parseRedeliveryClaim reads the token and the time of a claim, and reports false for any other
// value: redeliveryCounted, or "1", which a counter wrote before the claims once it had counted.
func parseRedeliveryClaim(value []byte) (token string, at time.Time, claimed bool) {
	fields := strings.Fields(string(value))
	if len(fields) != 3 || fields[0] != "claimed" {
		return "", time.Time{}, false
	}
	millis, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return fields[1], time.UnixMilli(millis), true
}

type redeliveryCallKey struct{}

var (
	errRedeliveryCallUnanswered = errors.New("the listener's request got no answer from GitHub")
	errRedeliveryCallTimedOut   = fmt.Errorf("the listener's request to GitHub timed out: %w", context.DeadlineExceeded)
	errRedeliveryCallCanceled   = fmt.Errorf("the listener stopped its request to GitHub: %w", context.Canceled)
)

// redeliveryAnswers answers a replayed call with the status and rate headers GitHub gave the
// listener, and a call GitHub did not answer with an error of the outcome the listener's request
// had (githubrate.UnansweredOutcome reads it back).
type redeliveryAnswers struct{}

func (redeliveryAnswers) RoundTrip(request *http.Request) (*http.Response, error) {
	call, _ := request.Context().Value(redeliveryCallKey{}).(bus.RedeliveryCall)
	if call.Status == 0 {
		switch call.Unanswered {
		case "timeout":
			return nil, errRedeliveryCallTimedOut
		case "canceled":
			return nil, errRedeliveryCallCanceled
		}
		return nil, errRedeliveryCallUnanswered
	}
	header := http.Header{}
	if call.Resource != "" {
		header.Set("X-RateLimit-Resource", call.Resource)
	}
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"X-RateLimit-Limit", call.Limit}, {"X-RateLimit-Remaining", call.Remaining},
		{"X-RateLimit-Used", call.Used}, {"X-RateLimit-Reset", call.Reset},
	} {
		if field.value != nil {
			header.Set(field.name, strconv.FormatInt(*field.value, 10))
		}
	}
	return &http.Response{StatusCode: call.Status, Status: strconv.Itoa(call.Status) + " " + http.StatusText(call.Status),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: header, Body: http.NoBody, Request: request}, nil
}

// count counts request's holds and calls, once for each batch; nil counts nothing. It sends no
// request anywhere. A batch this process counted already counts nothing, and one an attempt of
// this process is counting now answers errRedeliveryClaimPending (take). Where it cannot claim the
// batch it counts nothing and answers the error (firstCount); right before it counts it checks
// that it still holds the claim (holdClaim); once it has counted it marks the batch counted
// (confirm). These run on a context detached from ctx, the request's, so that an attempt whose
// request ended still finishes, bounded by bus.RequestTimeout of its own. The batch is remembered
// as counted only once the attempt has counted it or found it counted (settle).
func (c *redeliveryCallCounter) count(ctx context.Context, hook string, request bus.DispatchRedeliveryRequest) (err error) {
	if c == nil {
		return nil
	}
	if taken, refused := c.take(request.Batch); taken || refused != nil {
		return refused
	}
	defer func() { c.settle(request.Batch, err == nil) }()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bus.RequestTimeout)
	defer cancel()
	claim, first, err := c.firstCount(ctx, hook, request.Batch)
	if err != nil || !first {
		return err
	}
	claim, first, err = c.holdClaim(ctx, hook, request.Batch, claim)
	if err != nil || !first {
		return err
	}
	c.record(ctx, hook, request)
	c.confirm(ctx, hook, request.Batch, claim)
	return nil
}

// record counts request's holds and calls on the counter. It replays a call of the App's, sent to
// GitHub's API with the App's bearer, with the App's context (githubrate.WithApp) and bearer, and
// any other call, to another origin or with no App bearer (bus.RedeliveryCall.OtherOrigin,
// NoAppBearer), with neither, as main's client counted each trip: it added the App to a trip's
// context only at GitHub's API origin with the App's bearer in the App's scope, and stripped the
// bearer off another origin (main's githubapp/rest.go:192-205). So such a call counts no App JWT
// charge (githubrate.Counter.AppJWT), is recorded under no installation (githubrate.None), and its
// native receipt names the credential none, as main counted a trip to another origin, which
// carries no bearer; the sweep's client sends GitHub's API no call but the App's. A refused call
// is counted under the App, as main's client counted every refused call of the App's scope
// (githubapp.Client.countRefused).
func (c *redeliveryCallCounter) record(ctx context.Context, hook string, request bus.DispatchRedeliveryRequest) {
	caller := githubrate.WithCaller(context.WithoutCancel(ctx), string(githubreads.WebhookRedelivery))
	ctx = githubrate.WithApp(caller, c.app)
	if holds := c.counter.Accumulator(); holds != nil {
		held := limitstate.Held{Key: githubrate.AppKey(c.app), Kind: githubrate.ScopeApp, ID: c.app,
			Stops: githubrate.StopsCaller, StopsName: string(githubreads.WebhookRedelivery)}
		for _, hold := range request.Holds {
			if hold.Until.IsZero() || hold.StartedAt.IsZero() {
				continue
			}
			limit := limitstate.Limit{Scope: ratelimit.RedeliveryScope(hook), StartedAt: hold.StartedAt, Until: hold.Until,
				Cause: githubrate.Cause(hold.Cause)}
			holds.AddHold(held.Key, limitstate.HoldOf(limit, held, hold.Struck))
		}
	}
	if len(request.Calls) == 0 {
		return
	}
	authorization := "Bearer " + c.token
	c.counter.RegisterApp(c.token)
	transport := c.counter.Transport(redeliveryCountedOrigin, redeliveryAnswers{})
	for _, call := range request.Calls {
		if call.Refused {
			c.counter.Refused(ctx, authorization, call.Resource)
			continue
		}
		app := !call.OtherOrigin && !call.NoAppBearer
		callCtx := caller
		if app {
			callCtx = ctx
		}
		callCtx = context.WithValue(callCtx, redeliveryCallKey{}, call)
		if call.TookMicros > 0 {
			callCtx = githubrate.WithDuration(callCtx, time.Duration(call.TookMicros)*time.Microsecond)
		}
		replayed, err := http.NewRequestWithContext(callCtx, call.Method, redeliveryCountedOrigin+call.Path, http.NoBody)
		if err != nil {
			continue
		}
		if app {
			replayed.Header.Set("Authorization", authorization)
		}
		if response, err := transport.RoundTrip(replayed); err == nil {
			_ = response.Body.Close()
		}
	}
}
