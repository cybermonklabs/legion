package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type askedRoleService struct{ body []byte }

func (s *askedRoleService) MaxPayload() int64 { return 0 }

func (s *askedRoleService) Request(_ context.Context, body []byte, _ func() bool) (envoybus.RoleServiceAnswer, error) {
	s.body = body
	return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
}

func TestThePassTakesEachRequestOfDispatchsSender(t *testing.T) {
	t.Parallel()
	const role = "INFRA.reviewer"
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := dispatchenvoy.NewRoleCaller(passDispatch().Identity)
	if err != nil {
		t.Fatal(err)
	}
	post, event := passPost(role), passEvent(role)
	small := event
	small.Payload = `{"payload_omitted":true}`
	misnumbered, unnumbered := event, event
	misnumbered.SourceEventID, unnumbered.SourceEventID = "not-a-number", ""
	send := func(t *testing.T, item contracts.Envelope, publicationID string) (rolesend.Answer, []byte) {
		t.Helper()
		asked := &askedRoleService{}
		answer := dispatchenvoy.NewRoleSender(caller, asked, clock.Real(), slog.New(slog.DiscardHandler)).Send(testwait.Context(t), rolesend.Request{
			Role: role, Envelope: item, PublicationID: publicationID, Projects: []string{"INFRA"},
		})
		return answer, asked.body
	}
	for _, row := range []struct {
		name          string
		item          contracts.Envelope
		publicationID string
		attempt       int
	}{
		{"a post", post, post.DedupeKey, 1},
		{"an event", event, event.DedupeKey, 1},
		{"an event's small copy", small, small.DedupeKey, 1},
		{"an event that is kept again", event, bus.KeptAttemptMsgID(event.DedupeKey, claim.Key, 2), 2},
		{"a post that is kept again", post, bus.KeptAttemptMsgID(post.DedupeKey, claim.Key, 3), 3},
		{"the control: an event whose origin is no number", misnumbered, misnumbered.DedupeKey, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, body := send(t, row.item, row.publicationID)
			request, err := native.DecodeRoleSendRequest(body)
			if err != nil {
				t.Fatalf("the role service cannot read %q: %v", body, err)
			}
			pass := native.RolePassRequest{
				PublicationID: request.PublicationID, Envelope: request.Envelope, DeliveryMode: request.DeliveryMode, Caller: passDispatch(),
			}
			envelope, lane, err := readPassedEnvelope(pass)
			if err != nil {
				t.Fatalf("the listener cannot read the envelope that Dispatch sends: %v", err)
			}
			_, vouched, err := readPassedSend(pass, envelope, lane)
			if row.attempt == 0 {
				if err == nil || !strings.Contains(err.Error(), "nor an event of an issue") {
					t.Fatalf("the listener answered %v, want a refusal of an event whose origin is no number", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the listener refuses what Dispatch sends: %v", err)
			}
			if vouched == nil || vouched.attempt != row.attempt {
				t.Fatalf("the listener reads %+v, want attempt %d", vouched, row.attempt)
			}
		})
	}
	t.Run("an event without its number never leaves", func(t *testing.T) {
		t.Parallel()
		answer, body := send(t, unnumbered, unnumbered.DedupeKey)
		if want := (rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}); answer != want {
			t.Errorf("Dispatch's sender answers %+v, want %+v", answer, want)
		}
		if body != nil {
			t.Errorf("Dispatch sent %s, want nothing", body)
		}
	})
}
