package going

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// madeCalls is a Client that answers every call with nothing and counts the calls.
type madeCalls struct{ calls int }

func (c *madeCalls) Chat(context.Context, ChatRequest, func(string) error) ([]ToolCall, error) {
	c.calls++
	return nil, nil
}

// The answerer's paced client keeps each call's whole charge after the call ends, since its chat
// transport reads no usage to settle it with: on a quota of one call's charge, nothing is left.
func TestTheAnswerersCompletedCallKeepsItsCharge(t *testing.T) {
	request := ChatRequest{Messages: []Message{{Role: "user", Content: strings.Repeat("a question ", 400)}}}
	charge := modelpace.Charge(requestRunes(request), 0)
	fake := clocktest.New(time.Now())
	pacer := modelpace.New(modelpace.Config{Quotas: map[string]int{"chat": charge}, Now: fake.Now, Sleep: fake.Sleep})
	share := pacer.Join(modelpace.Share{Deployment: modelpace.Deployment{Kind: "azure", Host: "models.example", Name: "chat"}, TokensPerMinute: charge, StatesQuota: true})
	inner := &madeCalls{}
	client := &pacedClient{inner: inner, pace: share}
	if _, err := client.Chat(t.Context(), request, nil); err != nil || inner.calls != 1 {
		t.Fatalf("the answerer's call: %v after %d calls, want one call made", err, inner.calls)
	}
	// A deadline of the pacer's present refuses any call that would have to wait, and takes
	// nothing.
	ctx, cancel := context.WithDeadline(t.Context(), fake.Now())
	defer cancel()
	if _, err := share.Reserve(ctx, 0, 1); !errors.Is(err, modelpace.ErrPastDeadline) {
		t.Errorf("one more token after the answerer's completed call: %v, want ErrPastDeadline, since the call keeps its whole charge of %d", err, charge)
	}
}
