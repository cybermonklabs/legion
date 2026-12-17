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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

// pendingNote is what a file of the sign-in's pending directory (renewalPendingDir) says about the
// request its name names: what the request asked for, where a command of this machine made it, or
// an ask the broker refused REQUEST_PENDING over it. A file holding neither, which an agent-secrets
// of an earlier release writes, is the request's id alone, which blocks and serves no ask.
type pendingNote struct {
	// Names and Locations are what the request asked for: its names and its target's locations,
	// each sorted.
	Names     []string `json:"names,omitempty"`
	Locations []string `json:"locations,omitempty"`
	// Blocked is the names of an ask the broker refused REQUEST_PENDING over the request, sorted.
	// The request holds one of them at least, and which is not known.
	Blocked []string `json:"blocked,omitempty"`
}

// askedNote is the note of a request that asked for names and locations.
func askedNote(names, locations []string) pendingNote {
	return pendingNote{Names: sortedSet(names), Locations: sortedSet(locations)}
}

// blockedNote is the note of a request the broker refused an ask for names over.
func blockedNote(names []string) pendingNote {
	return pendingNote{Blocked: sortedSet(names)}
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
// of asking: its id, its status when the command found it, and whether it asks what the command
// asks (joined), so that its decision is the command's.
type pendingRequest struct {
	id     string
	status RequestStatus
	joined bool
}

// result is the request as the use form reads its own request's answer.
func (p pendingRequest) result() RequestResult {
	return RequestResult{
		RequestID: p.id, State: p.status.State, GrantID: p.status.GrantID, RecordID: p.status.RecordID, Approver: p.status.Approver,
		Detail: p.status.Detail, ApproveURL: p.status.ApproveURL, JudgeDeciding: p.status.JudgeDeciding,
	}
}

// recordedPending is a request of signer's sign-in that this machine noted and the broker still
// reads as pending, which holds one of names: one that asked for exactly names and locations
// first, joined. Each note of a request the broker reads as decided, or will not read for this
// caller (403, 404), is removed, as the sign-in's renewer removes it; a read that fails otherwise
// passes the note over, and the command asks as it would with no note.
func recordedPending(ctx context.Context, c *client, signer Signer, names, locations []string) (pendingRequest, bool) {
	dir, ok := pendingDir(signer)
	if !ok {
		return pendingRequest{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return pendingRequest{}, false
	}
	// A request that asks for exactly what the command asks is read first: its decision is the
	// command's.
	var serving, blocking []string
	for _, entry := range entries {
		note, ok := readPendingNote(filepath.Join(dir, entry.Name()))
		switch {
		case !ok || !note.blocks(names):
		case note.serves(names, locations):
			serving = append(serving, entry.Name())
		default:
			blocking = append(blocking, entry.Name())
		}
	}
	for i, id := range append(serving, blocking...) {
		status, _, err := c.GetRequest(ctx, signer, id, 0)
		var refused *apiError
		switch {
		case err == nil && status.State == "pending":
			return pendingRequest{id: id, status: status, joined: i < len(serving)}, true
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

// refusedOver is request id, which the broker refused an ask for names and locations over, as the
// use form waits on it: joined where this machine noted it asking for exactly those, and noted as
// one that ask was refused over where it noted nothing of what it asked. It answers false where the
// request cannot be read.
func refusedOver(ctx context.Context, c *client, signer Signer, id string, names, locations []string, stderr io.Writer) (pendingRequest, bool) {
	status, _, err := c.GetRequest(ctx, signer, id, 0)
	if err != nil {
		return pendingRequest{}, false
	}
	var note pendingNote
	if dir, ok := pendingDir(signer); ok {
		note, _ = readPendingNote(filepath.Join(dir, id))
	}
	joined := note.serves(names, locations)
	if status.State == "pending" && !joined {
		keepPending(signer, id, blockedNote(names), stderr)
	}
	return pendingRequest{id: id, status: status, joined: joined}, true
}

// askOrWait answers the request the use form waits on for names and locations, and whether the
// command joined it: a request already pending that asks for exactly them, which it joins and asks
// nothing; else the broker's answer to the command's own POST /v1/requests. While a request that
// holds one of names but is not known to ask for exactly them and locations waits for a decision,
// the command asks nothing and waits for that decision first (waitBehind), then asks. Its last
// answer is the status the command exits with, the refusal said, or -1 to go on with the request.
func askOrWait(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, w *waitClock, src func() source, stderr io.Writer) (RequestResult, bool, int) {
	// waited is each request the command has waited out: a refusal that names one of them again
	// is refused as it came, so a broker that answers otherwise than the requests it reads never
	// keeps the command asking.
	var waited []string
	for {
		blocker, found := recordedPending(ctx, c, signer, names, locations)
		if !found {
			asked, _, err := c.CreateRequest(ctx, signer, names, reason, ttl, requestSessionID(), locations)
			if err == nil {
				return asked, false, -1
			}
			id, pending := pendingRequestOf(err)
			if pending && !slices.Contains(waited, id) {
				blocker, found = refusedOver(ctx, c, signer, id, names, locations, stderr)
			}
			if !found {
				refuse(stderr, "agent-secrets", src(), err)
				return RequestResult{}, false, 1
			}
		}
		if blocker.joined {
			return blocker.result(), true, -1
		}
		waited = append(waited, blocker.id)
		if exit := waitBehind(ctx, c, signer, blocker, w, src, stderr); exit >= 0 {
			return RequestResult{}, false, exit
		}
	}
}

// waitBehind waits for the decision of blocker, a request that holds one of the command's names
// and is not known to ask for exactly what the command asks: its grant may release other names or
// another target, and its denial may be of another name, so its decision is not the command's. The
// command asks nothing meanwhile, and says so. It answers -1 once the request is decided, for the
// command to ask for its own; else the status the command exits with, where --wait ran out first or
// a read was refused.
func waitBehind(ctx context.Context, c *client, signer Signer, blocker pendingRequest, w *waitClock, src func() source, stderr io.Writer) int {
	shownID := idWords(c.baseURL, blocker.id)
	status := blocker.status
	var pollErr error
	if status.State == "pending" {
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s holds one or more of these secrets and is waiting for approval; this command asks for them once it is decided, waiting up to %s\n", shownID, src(), w.wait)
		fmt.Fprintf(stderr, "agent-secrets: %s\n", waitingOn(c.baseURL, status.Approver, status.ApproveURL, status.JudgeDeciding))
		stopWatch := watchRenewer(signer)
		var err error
		status, pollErr, err = awaitDecision(ctx, c, signer, blocker.id, shownID, status.JudgeDeciding, w.deadline(), src, stderr)
		stopWatch()
		if err != nil {
			refuse(stderr, "agent-secrets", src(), err)
			return 1
		}
	}
	if status.State == "pending" {
		if pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; nothing was asked and nothing was run. %s\n", shownID, src(), pollErr, statusHint(c.baseURL, blocker.id))
			return exitPending
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s, which holds one or more of these secrets, is still waiting for approval; nothing was asked and nothing was run. %s\n", shownID, src(), statusHint(c.baseURL, blocker.id))
		return exitPending
	}
	fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s; asking for these secrets now\n", shownID, src(), c.baseURL.Words(status.State))
	return -1
}
