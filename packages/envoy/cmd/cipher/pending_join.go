// packages/envoy/cmd/cipher/pending_join.go
//
// The use form's wait on a request already pending for one of its names. The broker keeps at most
// one pending request for each name of an enrollment, and every session of one person's sign-in on
// a machine signs with that sign-in's one enrollment, so while one session's request waits for its
// person, the broker refuses another session's ask for the same name REQUEST_PENDING unless the ask
// is identical, --ttl included. Asking again changes nothing until that request is decided, so the
// use form asks nothing while it waits: it finds the request in the note this machine keeps of it,
// or in the broker's refusal, and waits for its decision.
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
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

// pendingNote is what a file of the sign-in's pending directory (renewalPendingDir) says about the
// request its name names: what the request asked for, where a command of this machine made it, or
// an ask the broker refused REQUEST_PENDING over it, and where it was asked (noteSource). A file
// holding neither, which an agent-secrets of an earlier release writes, is the request's id alone,
// which blocks and serves no ask.
type pendingNote struct {
	noteSource
	// Names and Locations are what the request asked for: its names and its target's locations,
	// each sorted.
	Names     []string `json:"names,omitempty"`
	Locations []string `json:"locations,omitempty"`
	// Blocked is the names of an ask the broker refused REQUEST_PENDING over the request, sorted.
	// The request holds one of them at least, and which is not known.
	Blocked []string `json:"blocked,omitempty"`
}

// noteSource is where a noted request was asked: the enrollment the command signed as, and the
// SHA-256 of the broker's address as configured (AGENT_SECRETS_URL), never the address itself,
// which can carry a credential. A command reads only the notes of its own source. A new sign-in
// of the same person signs as another enrollment, whose grant a request of the old one does not
// release to it; and a request asked at another broker address reads as pending at this one until
// the broker ends it, which it does only when a new ask comes (requests.Machine.Create).
type noteSource struct {
	Enrollment string `json:"enrollment,omitempty"`
	Broker     string `json:"broker,omitempty"`
}

// sourceOf is the source of a command that asks c's broker as signer: the enrollment signer signs
// as now, empty for a signer that keeps no notes.
func sourceOf(c *client, signer Signer) noteSource {
	var enrollment string
	if f, ok := signer.(*fileSigner); ok {
		enrollment = f.enrollmentID
	}
	sum := sha256.Sum256([]byte(c.baseURL.Raw()))
	return noteSource{Enrollment: enrollment, Broker: hex.EncodeToString(sum[:])}
}

// askedNote is the note of a request asked at source for names and locations.
func askedNote(source noteSource, names, locations []string) pendingNote {
	return pendingNote{noteSource: source, Names: sortedSet(names), Locations: sortedSet(locations)}
}

// blockedNote is the note of a request the broker at source refused an ask for names over.
func blockedNote(source noteSource, names []string) pendingNote {
	return pendingNote{noteSource: source, Blocked: sortedSet(names)}
}

// sortedSet is values sorted, each once; nil for none.
func sortedSet(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return slices.Compact(slices.Sorted(slices.Values(values)))
}

// asked reports whether the note says what its request asked for.
func (n pendingNote) asked() bool { return len(n.Names) > 0 }

// blocks reports whether, while the note's request waits for a decision, the broker refuses an ask
// for names REQUEST_PENDING or joins it to that request: the request holds one of names. A request
// the note says only an ask was refused over holds one of that ask's names, so it holds one of
// names wherever names holds every name of that ask.
func (n pendingNote) blocks(names []string) bool {
	if n.asked() {
		return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(n.Names, name) })
	}
	return len(n.Blocked) > 0 && !slices.ContainsFunc(n.Blocked, func(name string) bool { return !slices.Contains(names, name) })
}

// serves reports whether the note's request asked for exactly names and exactly locations, so that
// its grant releases what a grant of an ask for them would, under the lifetime it asked for: the
// broker's own test for joining an ask to a pending request (requests.Machine.Create), less the
// lifetime.
func (n pendingNote) serves(names, locations []string) bool {
	return n.asked() && slices.Equal(n.Names, sortedSet(names)) && slices.Equal(n.Locations, sortedSet(locations))
}

// readPendingNote reads the note at path, and answers false for a file it cannot read or that says
// nothing.
func readPendingNote(path string) (pendingNote, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pendingNote{}, false
	}
	var note pendingNote
	if err := json.Unmarshal(raw, &note); err != nil {
		return pendingNote{}, false
	}
	return note, note.asked() || len(note.Blocked) > 0
}

// pendingDir is the pending directory of signer's sign-in, and false for a signer that is no
// sign-in's: only a sign-in's commands note their requests (keepPending).
func pendingDir(signer Signer) (string, bool) {
	person, ok := signInPerson(signer)
	if !ok {
		return "", false
	}
	return renewalOf(person).path(renewalPendingDir), true
}

// pendingRequest is a request already waiting for a decision that the use form waits on instead
// of asking: its id, and the id held as the words of the broker's answer to GET /v1/requests/{id}
// (said), its status when the command found it, and whether it asks what the command asks
// (joined), so that its decision is the command's.
type pendingRequest struct {
	id     string
	said   redact.RemoteText
	status RequestStatus
	joined bool
}

// result is the request as the use form reads its own request's answer. Its id is the one this
// machine noted or read in the broker's refusal (pendingRequestOf), held with the record of the
// status read that found it.
func (p pendingRequest) result() RequestResult {
	return RequestResult{
		RequestID: p.said, State: p.status.State, GrantID: p.status.GrantID, RecordID: p.status.RecordID, Approver: p.status.Approver,
		Detail: p.status.Detail, ApproveURL: p.status.ApproveURL, JudgeDeciding: p.status.JudgeDeciding,
	}
}

// recordedPending is a request of signer's sign-in that this machine noted at the command's own
// source (noteSource) and the broker still reads as pending, which holds one of names: one that
// asked for exactly names and locations first, joined. Each note of a request the broker reads as
// decided, or will not read for this caller (403, 404), is removed, as the sign-in's renewer
// removes it; a read that fails otherwise passes the note over, and the command asks as it would
// with no note.
func recordedPending(ctx context.Context, c *client, signer Signer, names, locations []string) (pendingRequest, bool) {
	dir, ok := pendingDir(signer)
	if !ok {
		return pendingRequest{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return pendingRequest{}, false
	}
	source := sourceOf(c, signer)
	// A request that asks for exactly what the command asks is read first: its decision is the
	// command's.
	var serving, blocking []string
	for _, entry := range entries {
		note, ok := readPendingNote(filepath.Join(dir, entry.Name()))
		switch {
		case !ok || note.noteSource != source || !note.blocks(names):
		case note.serves(names, locations):
			serving = append(serving, entry.Name())
		default:
			blocking = append(blocking, entry.Name())
		}
	}
	for i, id := range append(serving, blocking...) {
		status, answer, err := c.GetRequest(ctx, signer, id, 0)
		var refused *apiError
		switch {
		case err == nil && status.State.Equal("pending"):
			return pendingRequest{id: id, said: answer.Said(id), status: status, joined: i < len(serving)}, true
		case err == nil, errors.As(err, &refused) && (refused.Status == http.StatusForbidden || refused.Status == http.StatusNotFound):
			_ = os.Remove(filepath.Join(dir, id))
		}
	}
	return pendingRequest{}, false
}

// pendingRequestWords is how the broker's REQUEST_PENDING names the pending request in its
// sentence (requests.Machine.Create), the one place its answer names it; the id is a request id of
// the broker's shape (brokerIDShape).
var pendingRequestWords = regexp.MustCompile(`\brequest ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) is still pending\b`)

// pendingRequestOf is the id of the request err, an answer to POST /v1/requests, names as the
// pending request it was refused over (409 REQUEST_PENDING), and false for any other answer and for
// a refusal whose sentence names none. The sentence is the broker's, read only as
// RemoteText.SendBack answers it: where the rule prints it as it came.
func pendingRequestOf(err error) (string, bool) {
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || !refusal.hasCode("REQUEST_PENDING") {
		return "", false
	}
	said, sent := refusal.said.SendBack()
	if !sent {
		return "", false
	}
	match := pendingRequestWords.FindStringSubmatch(said)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// refusedOver is request id, which the broker refused an ask for names and locations over, as the
// use form waits on it: joined where this machine noted it at the command's own source asking for
// exactly those, and noted as one that ask was refused over where it noted nothing of what it
// asked there. It answers false where the request cannot be read.
func refusedOver(ctx context.Context, c *client, signer Signer, id string, names, locations []string, stderr io.Writer) (pendingRequest, bool) {
	status, answer, err := c.GetRequest(ctx, signer, id, 0)
	if err != nil {
		return pendingRequest{}, false
	}
	source := sourceOf(c, signer)
	var note pendingNote
	if dir, ok := pendingDir(signer); ok {
		if read, ok := readPendingNote(filepath.Join(dir, id)); ok && read.noteSource == source {
			note = read
		}
	}
	joined := note.serves(names, locations)
	if status.State.Equal("pending") && !joined {
		keepPending(signer, id, blockedNote(source, names), stderr)
	}
	return pendingRequest{id: id, said: answer.Said(id), status: status, joined: joined}, true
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
// id as the lines print it (idWordsOf), its state, grant and broker's detail, each the broker's
// text, and the last status poll's failure where the reads were failing when --wait ran out
// (awaitDecision).
type waited struct {
	requestID, state redact.RemoteText
	shownID          string
	grantID, detail  *redact.RemoteText
	pollErr          error
}

// askAndWait asks for names and locations, or joins a request already pending that asks for them
// (askOrWait), and waits up to wait for its decision. A joined request that comes back expired or
// cancelled was no person's answer to it: a pending request past its deadline still reads as
// pending until the sweep expires it, and its session may cancel it. The command then asks once
// for its own request, under the same --wait.
func askAndWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, wait time.Duration, src func() source, stderr io.Writer) (waited, askEnd) {
	w := &waitClock{wait: wait}
	for retried := false; ; retried = true {
		result, joined, end := askOrWait(ctx, c, signer, names, locations, reason, ttl, w, src, stderr)
		if end != askGoesOn {
			return waited{}, end
		}
		// A request the command joined was made by an earlier call, for the lifetime that call
		// asked: its grant lasts as long as that, and this call's --ttl is no check of it.
		if !joined {
			if err := grantedLifetime(ctx, c, signer, result, ttl); err != nil {
				fmt.Fprintf(stderr, "agent-secrets: %s; nothing was run\n", refusalText(src(), err))
				return waited{}, askRefused
			}
		}
		got := waited{requestID: result.RequestID, shownID: idWordsOf(c.baseURL, result.RequestID), state: result.State, grantID: result.GrantID, detail: result.Detail}
		if got.state.Equal("pending") {
			if joined {
				fmt.Fprintf(stderr, "agent-secrets: request %s to %s, made earlier on this sign-in, already asks for these secrets, so this command waits on it and asks nothing again; its grant lasts as long as that request asked\n", got.shownID, src())
			}
			reportPending(stderr, c.baseURL, got.shownID, result.Approver, result.ApproveURL, result.JudgeDeciding, wait, src())
			// The polls ask after the id as RemoteText.SendBack answers it, and nothing where the
			// rule does not print it as it came, which no poll sends: the request stays pending,
			// as the line after the wait says, with the command that reads it again where its id
			// prints.
			pollID, polled := got.requestID.SendBack()
			if !polled {
				fmt.Fprintf(stderr, "agent-secrets: request %s to %s is not read again: %s\n", got.shownID, src(), notSentBack)
				return got, askGoesOn
			}
			keepPending(signer, pollID, askedNote(sourceOf(c, signer), names, locations), stderr)
			// A renewer killed while the command waits is started again within a second: the
			// request waits on the enrollment, which nothing else renews while no other command
			// runs.
			stopWatch := watchRenewer(signer)
			status, failed, err := awaitDecision(ctx, c, signer, pollID, got.shownID, result.JudgeDeciding, w.deadline(), src, stderr)
			stopWatch()
			if err != nil {
				refuse(stderr, "agent-secrets", src(), err)
				return waited{}, askRefused
			}
			got.state, got.grantID, got.detail, got.pollErr = status.State, status.GrantID, status.Detail, failed
		}
		if !joined || retried || (!got.state.Equal("expired") && !got.state.Equal("cancelled")) {
			return got, askGoesOn
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", got.shownID, src(), stateOf(got.state))
	}
}

// askOrWait answers the request the use form waits on for names and locations, and whether the
// command joined it: a request already pending that asks for exactly them, which it joins and asks
// nothing; else the broker's answer to the command's own POST /v1/requests. While a request that
// holds one of names but is not known to ask for exactly them and locations waits for a decision,
// the command asks nothing and waits for that decision first (waitBehind), then asks.
func askOrWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, w *waitClock, src func() source, stderr io.Writer) (RequestResult, bool, askEnd) {
	// waitedOut is each request the command has waited out: a refusal that names one of them
	// again is refused as it came, so a broker that answers otherwise than the requests it reads
	// never keeps the command asking.
	var waitedOut []string
	for {
		blocker, found := recordedPending(ctx, c, signer, names, locations)
		if !found {
			asked, _, err := c.CreateRequest(ctx, signer, names, reason, ttl, requestSessionID(), locations)
			if err == nil {
				return asked, false, askGoesOn
			}
			id, pending := pendingRequestOf(err)
			if pending && !slices.Contains(waitedOut, id) {
				blocker, found = refusedOver(ctx, c, signer, id, names, locations, stderr)
			}
			if !found {
				refuse(stderr, "agent-secrets", src(), err)
				return RequestResult{}, false, askRefused
			}
		}
		if blocker.joined {
			return blocker.result(), true, askGoesOn
		}
		waitedOut = append(waitedOut, blocker.id)
		if end := waitBehind(ctx, c, signer, blocker, w, src, stderr); end != askGoesOn {
			return RequestResult{}, false, end
		}
	}
}

// waitBehind waits for the decision of blocker, a request that holds one of the command's names
// and is not known to ask for exactly what the command asks: its grant may release other names or
// another target, and its denial may be of another name, so its decision is not the command's. The
// command asks nothing meanwhile, and says so. It answers askGoesOn once the request is decided,
// for the command to ask for its own; else how the command ends, where --wait ran out first or a
// read was refused.
func waitBehind(ctx context.Context, c *client, signer Signer, blocker pendingRequest, w *waitClock, src func() source, stderr io.Writer) askEnd {
	shownID := idWords(c.baseURL, blocker.id)
	status := blocker.status
	var pollErr error
	if status.State.Equal("pending") {
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s holds one or more of these secrets and is waiting for approval; this command asks for them once it is decided, waiting up to %s\n", shownID, src(), w.wait)
		fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(c.baseURL, status.Approver, status.ApproveURL, status.JudgeDeciding))
		stopWatch := watchRenewer(signer)
		var err error
		status, pollErr, err = awaitDecision(ctx, c, signer, blocker.id, shownID, status.JudgeDeciding, w.deadline(), src, stderr)
		stopWatch()
		if err != nil {
			refuse(stderr, "agent-secrets", src(), err)
			return askRefused
		}
	}
	if status.State.Equal("pending") {
		if pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; nothing was asked and nothing was run. %s\n", shownID, src(), pollErr, statusHint(c.baseURL, blocker.said))
			return askStillWaiting
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; nothing was asked and nothing was run. %s\n", shownID, src(), statusHint(c.baseURL, blocker.said))
		return askStillWaiting
	}
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", shownID, src(), c.baseURL.WordsOf(status.State))
	return askGoesOn
}
