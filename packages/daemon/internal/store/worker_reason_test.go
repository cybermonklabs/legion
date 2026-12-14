package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestWorkerPromptReasonSurvivesDeliveryPersistence(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if err := s.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	d := supervise.Delivery{ID: "delivery-1", Task: "continue", QueuedAt: at(1)}
	field := reflect.ValueOf(&d).Elem().FieldByName("Reason")
	if !field.IsValid() {
		t.Fatal("delivery cannot preserve its prompt reason")
	}
	field.SetString("wake role_message: role-1")
	if err := s.PutDelivery(context.Background(), c.Token, d); err != nil {
		t.Fatal(err)
	}
	got := onlyClaim(t, s).Pending
	if got == nil {
		t.Fatal("pending delivery not found")
	}
	reason := reflect.ValueOf(*got).FieldByName("Reason").String()
	if reason != "wake role_message: role-1" {
		t.Fatalf("reason = %q, want wake cause", reason)
	}
}
