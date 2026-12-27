package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type receiptLog struct {
	Log
	mu   sync.Mutex
	head int64
}

func (l *receiptLog) Head(context.Context, uuid.UUID) (sessionlog.Head, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sessionlog.Head{HeadSeq: l.head}, nil
}

func TestReceiptOrdersPromptAndStop(t *testing.T) {
	t.Parallel()
	log := &receiptLog{}
	g := &Gateway{log: log}
	c := newConn(context.Background(), g, nil, event.Person("owner@example.com"))
	defer c.close()
	sid := uuid.NewString()
	first := c.arrive(acp.AgentMethodSessionPrompt, sid, "1")
	mark, err := c.receipt(first)
	if err != nil || mark != 0 {
		t.Fatalf("first prompt mark = %d, %v; want zero", mark, err)
	}
	stop := c.arrive(legionacp.MethodStop, sid, "2")
	arrived := make(chan int64, 1)
	go func() { arrived <- c.arrive(acp.AgentMethodSessionPrompt, sid, "3") }()
	select {
	case <-arrived:
		t.Fatal("prompt read past the uncommitted stop")
	case <-time.After(50 * time.Millisecond):
	}
	log.mu.Lock()
	log.head = 2
	log.mu.Unlock()
	c.stopSettled(sid, stop)
	select {
	case next := <-arrived:
		mark, err := c.receipt(next)
		if err != nil || mark != 2 {
			t.Fatalf("post-stop prompt mark = %d, %v; want 2", mark, err)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt stayed blocked after the stop committed")
	}
}

func TestUnmappedStopResponseReleasesReceipt(t *testing.T) {
	t.Parallel()
	log := &receiptLog{}
	c := newConn(context.Background(), &Gateway{log: log}, nil, event.Person("owner@example.com"))
	defer c.close()
	sid := uuid.NewString()
	c.arrive(acp.AgentMethodSessionClose, sid, `"close-id"`)
	done := make(chan int64, 1)
	go func() { done <- c.arrive(acp.AgentMethodSessionPrompt, sid, `"prompt-id"`) }()
	select {
	case <-done:
		t.Fatal("prompt passed a stop with no response")
	case <-time.After(50 * time.Millisecond):
	}
	c.responded(`"close-id"`)
	select {
	case arrival := <-done:
		if mark, err := c.receipt(arrival); err != nil || mark != 0 {
			t.Fatalf("prompt mark = %d, %v; want zero", mark, err)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt did not resume after the SDK refused close")
	}
}
