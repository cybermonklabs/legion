package executor

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// evidenceless is a Commander whose EndProcesses has no lifecycle behind it: the shape a stub
// takes. It stands in for an executor that cannot collect evidence.
type evidenceless struct{ Commander }

func (evidenceless) EndProcesses(context.Context, EndProcesses) ([]IncarnationOutcome, error) {
	return nil, ErrNoEvidence
}

// An executor that cannot collect evidence for a stop request must say so. A nil result with a
// nil error reads to the driver as "no incarnation owes evidence", which would settle a stop
// whose processes were never examined.
func TestEndProcessesRefusesWithoutEvidence(t *testing.T) {
	t.Parallel()
	e := &Executor{cfg: Config{Logf: t.Logf}}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	t.Cleanup(e.cancel)
	out, err := e.EndProcesses(context.Background(), EndProcesses{Session: uuid.New(), RequestSeq: 7})
	if !errors.Is(err, ErrNoEvidence) {
		t.Fatalf("EndProcesses answered %+v, %v; want ErrNoEvidence", out, err)
	}
	if out != nil {
		t.Fatalf("EndProcesses answered outcomes %+v with its refusal; want none", out)
	}
}

// The same refusal must cross the executor protocol: a client must not read a transport's empty
// body as an answer that no incarnation owes evidence.
func TestEndProcessesRefusalCrossesTheWire(t *testing.T) {
	t.Parallel()
	handler, err := Handler(evidenceless{}, "the-executor's-token")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "the-executor's-token", server.Client())
	out, err := client.EndProcesses(context.Background(), EndProcesses{Session: uuid.New(), RequestSeq: 7})
	if !errors.Is(err, ErrNoEvidence) {
		t.Fatalf("the client answered %+v, %v; want ErrNoEvidence", out, err)
	}
	if len(out) != 0 {
		t.Fatalf("the client answered outcomes %+v with its refusal; want none", out)
	}
}
