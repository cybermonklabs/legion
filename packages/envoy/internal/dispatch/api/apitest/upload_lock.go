//go:build testhooks

package apitest

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type PendingRequest struct {
	Done     chan struct{}
	Response *httptest.ResponseRecorder
}

func StartRequest(send func() *httptest.ResponseRecorder) *PendingRequest {
	request := &PendingRequest{Done: make(chan struct{})}
	go func() {
		request.Response = send()
		close(request.Done)
	}()
	return request
}

func (r *PendingRequest) Finished() bool {
	select {
	case <-r.Done:
		return true
	default:
		return false
	}
}

func (r *PendingRequest) String() string {
	if !r.Finished() {
		return "still running"
	}
	return fmt.Sprintf("status=%d body=%s", r.Response.Code, strings.TrimSpace(r.Response.Body.String()))
}

// inboxBlockAsks reads alice's Inbox once and answers every ask it lists that stands on a block,
// keyed by the block's id: the reading of a wait that moves the document clock until the blocks
// it names are listed. Where two asks stand on blocks of one id, it keeps the first the Inbox
// lists.
func InboxBlockAsks(t *testing.T, handler http.Handler) BlockAsks {
	t.Helper()
	inbox := DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read alice's Inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	listed := BlockAsks{}
	for _, ask := range DecodeBody[[]model.Ask](t, inbox) {
		if ask.BlockID == nil {
			continue
		}
		if _, kept := listed[*ask.BlockID]; !kept {
			listed[*ask.BlockID] = ask
		}
	}
	return listed
}

// blockAsks is what inboxBlockAsks read: each ask the Inbox lists that stands on a block, by the
// block's id. A wait's give-up prints it as the block ids it holds, sorted.
type BlockAsks map[string]model.Ask

func (asks BlockAsks) String() string {
	return fmt.Sprint(slices.Sorted(maps.Keys(asks)))
}

// requireOpen fails the test unless the ask asks holds on block blockID is open, stands on
// artifactID and asks question, printing that ask.
func (asks BlockAsks) RequireOpen(t *testing.T, artifactID, blockID, question string) {
	t.Helper()
	ask := asks[blockID]
	if ask.Question != question || ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != artifactID {
		t.Fatalf("the Inbox's ask on block %q = %#v, want it open on %s asking %q", blockID, ask, artifactID, question)
	}
}
