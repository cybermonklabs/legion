// packages/envoy/cmd/cipher/pending_join.go
//
// The use form's ask beside a request already pending for one of its names. The broker keeps at
// most one pending request for each name of an enrollment, and every session of one person's
// sign-in on a machine signs with that sign-in's one enrollment. The use form asks the broker
// before it waits on any request, and the broker answers in this order (requests.Machine.Create):
// a live grant of the same names and target that answers the lifetime (the --ttl given, or with
// none one covering the default); else the pending request of the same names, target and lifetime,
// which it joins the ask to; else, while a pending request holds one of the names, a
// REQUEST_PENDING refusal naming it. So a live grant serves the command before any pending request
// does, and a request of another lifetime never decides the command. On that refusal the use form
// asks nothing more until the request it names is decided, and then asks for its own; and a later
// run of the same ask waits a little longer after each such refusal before it asks again
// (askBackoff), so a session that reruns it in a loop cannot spin on the broker.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

// pendingRequestWords is how the broker's REQUEST_PENDING names the pending request in its
// sentence (requests.Machine.Create), the one place its answer names it; the id is a request id of
// the broker's shape (brokerIDShape).
var pendingRequestWords = regexp.MustCompile(`\brequest ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) is still pending\b`)

// pendingRequestOf is the id of the request err, an answer to POST /v1/requests, names as the
// pending request it was refused over (409 REQUEST_PENDING), and false for any other answer and for
// a refusal whose sentence names none.
func pendingRequestOf(err error) (string, bool) {
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.said == nil {
		return "", false
	}
	match := pendingRequestWords.FindStringSubmatch(*refusal.said)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// askEnd is how the use form's ask ended: with a request to go on with, or said and over, the
// command to exit 1 or exitPending.
type askEnd int

const (
	askGoesOn askEnd = iota
	askRefused
	askStillWaiting
)

// waited is the request the use form's ask and wait ended on, as cmdExec reads it: its id and the
// id as the lines print it (idWords), its state, grant and broker's detail, and the last status
// poll's failure where the reads were failing when --wait ran out (awaitDecision).
type waited struct {
	requestID, shownID, state string
	grantID, detail           *string
	pollErr                   error
}

// askAndWait asks for names and locations (askOrWait), and waits up to wait for the decision of
// the request the broker answered with: the command's own, or the pending request of the same
// names, target and lifetime that the broker joined the ask to. A joined request that comes back
// expired or cancelled was no person's answer to it: a pending request past its deadline still
// reads as pending until the sweep expires it, and its session may cancel it. The command then
// asks once for its own request, under the same --wait.
func askAndWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, wait time.Duration, src func() source, stderr io.Writer) (waited, askEnd) {
	w := &waitClock{wait: wait}
	for retried := false; ; retried = true {
		result, end := askOrWait(ctx, c, signer, names, locations, reason, ttl, w, src, stderr)
		if end != askGoesOn {
			return waited{}, end
		}
		if err := grantedLifetime(ctx, c, signer, result, ttl); err != nil {
			fmt.Fprintf(stderr, "agent-secrets: %s; nothing was run\n", refusalText(src(), err))
			return waited{}, askRefused
		}
		joined := result.Coalesced
		got := waited{requestID: result.RequestID, shownID: idWords(c.baseURL, result.RequestID), state: result.State, grantID: result.GrantID, detail: result.Detail}
		if got.state == "pending" {
			if joined {
				fmt.Fprintf(stderr, "agent-secrets: request %s to %s, made earlier under this broker identity, asks for the same secrets, --target and --ttl, so the broker joined this command to it\n", got.shownID, src())
			}
			reportPending(stderr, c.baseURL, got.shownID, result.Approver, result.ApproveURL, result.JudgeDeciding, wait, src())
			keepPending(signer, got.requestID, stderr)
			// A renewer killed while the command waits is started again within a second: the
			// request waits on the enrollment, which nothing else renews while no other command
			// runs.
			stopWatch := watchRenewer(signer)
			status, failed, err := awaitDecision(ctx, c, signer, got.requestID, got.shownID, result.JudgeDeciding, w.deadline(), src, stderr)
			stopWatch()
			if err != nil {
				refuse(stderr, "agent-secrets", src(), err)
				return waited{}, askRefused
			}
			got.state, got.grantID, got.detail, got.pollErr = status.State, status.GrantID, status.Detail, failed
		}
		if !joined || retried || (got.state != "expired" && got.state != "cancelled") {
			return got, askGoesOn
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", got.shownID, src(), got.state)
	}
}

// askOrWait answers the broker's answer to the command's POST /v1/requests for names and
// locations: a live grant, the command's own request, or the pending request the broker joined the
// ask to. While a request that holds one of names and asks for anything else waits for a
// decision, the broker refuses the ask REQUEST_PENDING naming it; the command then asks nothing
// more until that request is decided (waitBehind), and asks again. Before its first ask it waits
// out the backoff an earlier refusal of the same ask left (holdOff), and it records each such
// refusal for the next run (askBackoff.refused).
func askOrWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, w *waitClock, src func() source, stderr io.Writer) (RequestResult, askEnd) {
	backoff := askBackoffOf(c, names, locations, ttl)
	if end := holdOff(ctx, c, signer, backoff, w, src, stderr); end != askGoesOn {
		return RequestResult{}, end
	}
	// waitedOut is each request the command has waited out: a refusal that names one of them
	// again is refused as it came, so a broker that answers otherwise than the requests it reads
	// never keeps the command asking.
	var waitedOut []string
	for {
		asked, _, err := c.CreateRequest(ctx, signer, names, reason, ttl, requestSessionID(), locations)
		if err == nil {
			backoff.clear()
			return asked, askGoesOn
		}
		id, pending := pendingRequestOf(err)
		if !pending {
			backoff.clear()
		} else {
			backoff.refused(id, stderr)
		}
		if !pending || slices.Contains(waitedOut, id) {
			refuse(stderr, "agent-secrets", src(), err)
			return RequestResult{}, askRefused
		}
		waitedOut = append(waitedOut, id)
		end, read := waitBehind(ctx, c, signer, id, w, src, stderr)
		if !read {
			refuse(stderr, "agent-secrets", src(), err)
			return RequestResult{}, askRefused
		}
		if end != askGoesOn {
			return RequestResult{}, end
		}
	}
}

// askBackoffFirst and askBackoffMost bound the wait askBackoff puts before a run's next ask: the
// first refusal over a request asks for askBackoffFirst, and each later one over the same request
// doubles it, up to askBackoffMost. A session that reruns one ask in a loop while another request
// for one of its names waits so sends the broker at most one ask a minute, where it sent one a run.
const (
	askBackoffFirst = time.Second
	askBackoffMost  = time.Minute
)

// askBackoff is the file in which a use command remembers that the broker refused its exact ask
// REQUEST_PENDING, and when the same ask may be sent again: ${XDG_STATE_HOME:-$HOME/.local/state}/
// agent-secrets/backoff/<key>, beside the machine cache (machineCacheDir), whose key is the SHA-256
// of the broker's address as configured, this session's id (requestSessionID), the sorted names, the
// sorted locations and the --ttl seconds, or none. Another broker, session, set of names, target or
// lifetime is another ask, with a file of its own, so a refusal never delays an ask a live grant
// answers. Its path is "" where no directory names it, and then the command keeps no backoff.
type askBackoff struct {
	path string
}

// backoffRecord is the content of an askBackoff file: the request the last ask was refused over,
// the wait that refusal asked for, and the time from which the ask may be sent again.
type backoffRecord struct {
	Request string        `json:"request"`
	Delay   time.Duration `json:"delay"`
	Next    time.Time     `json:"next"`
}

// askBackoffOf is the backoff of the ask for names and locations under ttl to c's broker.
func askBackoffOf(c *client, names, locations []string, ttl *int) askBackoff {
	cache := machineCacheDir()
	if cache == "" {
		return askBackoff{}
	}
	lifetime := "none"
	if ttl != nil {
		lifetime = strconv.Itoa(*ttl)
	}
	ask, err := json.Marshal([]any{c.baseURL.Raw(), requestSessionID(), sortedOnce(names), sortedOnce(locations), lifetime})
	if err != nil {
		return askBackoff{}
	}
	sum := sha256.Sum256(ask)
	return askBackoff{path: filepath.Join(filepath.Dir(cache), "backoff", hex.EncodeToString(sum[:]))}
}

// sortedOnce is values sorted, each once.
func sortedOnce(values []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(values)))
}

// read is the backoff's record, and false where it has none it can read.
func (b askBackoff) read() (backoffRecord, bool) {
	if b.path == "" {
		return backoffRecord{}, false
	}
	data, err := os.ReadFile(b.path)
	if err != nil {
		return backoffRecord{}, false
	}
	var r backoffRecord
	if json.Unmarshal(data, &r) != nil || pathID("a request id", r.Request) != nil || r.Delay <= 0 {
		return backoffRecord{}, false
	}
	return r, true
}

// refused records that the broker refused this ask over request id now: the next run waits
// askBackoffFirst before it asks, or twice the last wait, up to askBackoffMost, where the last
// refusal was over the same request. A record it cannot write is said on stderr, and the command
// goes on: its next run asks at once.
func (b askBackoff) refused(id string, stderr io.Writer) {
	if b.path == "" {
		return
	}
	delay := askBackoffFirst
	if last, ok := b.read(); ok && last.Request == id {
		delay = min(max(2*last.Delay, askBackoffFirst), askBackoffMost)
	}
	data, err := json.Marshal(backoffRecord{Request: id, Delay: delay, Next: pollNow().Add(delay)})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(b.path), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(b.path, data)
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: the wait before this ask is sent again was not recorded (%v), so the next run asks at once\n", redact.File(err))
	}
}

// clear removes the backoff: the broker answered this ask with something other than REQUEST_PENDING.
func (b askBackoff) clear() {
	if b.path != "" {
		_ = os.Remove(b.path)
	}
}

// holdOff waits out the backoff b before the run's first ask. Where the last ask was refused over a
// request that still waits for a decision and the time to ask again has not come, the command asks
// the broker nothing until then, within --wait, and says so; where --wait runs out first it says
// that request still waits and answers askStillWaiting. A request decided, or one it cannot read,
// ends the wait at once, since the broker's answer to a new ask then says what holds.
func holdOff(ctx context.Context, c *client, signer Signer, b askBackoff, w *waitClock, src func() source, stderr io.Writer) askEnd {
	last, ok := b.read()
	if !ok || !pollNow().Before(last.Next) {
		return askGoesOn
	}
	status, _, err := c.GetRequest(ctx, signer, last.Request, 0)
	if err != nil || status.State != "pending" {
		return askGoesOn
	}
	shownID := idWords(c.baseURL, last.Request)
	if w.deadline().Before(last.Next) {
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run. This command asks the broker for them again from %s, %s after it was last refused over that request. %s\n",
			shownID, src(), last.Next.UTC().Format(time.RFC3339), last.Delay, statusHint(c.baseURL, last.Request))
		return askStillWaiting
	}
	wait := last.Next.Sub(pollNow())
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; this command asks the broker for them again in %s\n", shownID, src(), wait.Round(time.Millisecond))
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	return askGoesOn
}

// waitBehind waits for the decision of request id, which the broker refused the command's ask
// over: it holds one of the command's names and asks for other names, another target or another
// lifetime, so its grant is not one the command may run on and its denial may be of another name.
// A request still pending is recorded for the sign-in's renewer (keepPending), and the command
// asks nothing while it waits, and says so. It answers askGoesOn once the request is decided, for
// the command to ask for its own; else how the command ends, where --wait ran out first or a poll
// was refused; and false where the request cannot be read at all, for the command to refuse as
// the broker's refusal came.
func waitBehind(ctx context.Context, c *client, signer Signer, id string, w *waitClock, src func() source, stderr io.Writer) (askEnd, bool) {
	status, _, err := c.GetRequest(ctx, signer, id, 0)
	if err != nil {
		return askRefused, false
	}
	shownID := idWords(c.baseURL, id)
	var pollErr error
	if status.State == "pending" {
		keepPending(signer, id, stderr)
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s holds one or more of these secrets, asks for other secrets, another --target or another --ttl, and is waiting for approval; this command asks for its own once it is decided, waiting up to %s\n", shownID, src(), w.wait)
		fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(c.baseURL, status.Approver, status.ApproveURL, status.JudgeDeciding))
		stopWatch := watchRenewer(signer)
		status, pollErr, err = awaitDecision(ctx, c, signer, id, shownID, status.JudgeDeciding, w.deadline(), src, stderr)
		stopWatch()
		if err != nil {
			refuse(stderr, "agent-secrets", src(), err)
			return askRefused, true
		}
	}
	if status.State == "pending" {
		if pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; no new request was made and nothing was run. %s\n", shownID, src(), pollErr, statusHint(c.baseURL, id))
			return askStillWaiting, true
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; no new request was made and nothing was run. %s\n", shownID, src(), statusHint(c.baseURL, id))
		return askStillWaiting, true
	}
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", shownID, src(), c.baseURL.Words(status.State))
	return askGoesOn, true
}
