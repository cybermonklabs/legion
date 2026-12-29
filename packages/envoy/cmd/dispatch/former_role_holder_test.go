package main

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFormerHoldersEffectIsRefused(t *testing.T) {
	t.Parallel()
	const former, later = "ses_former", "ses_later"
	p := startRolePrograms(t)
	for _, kind := range []string{"comment", "message"} {
		t.Run("a "+kind+" that a former holder answers", func(t *testing.T) {
			issue := p.issue(t)
			p.take(t, former, "process-1", issue.role)
			first, second := p.sendToRole(t, kind, issue), p.sendToRole(t, kind, issue)
			p.awaitSent(t, first, former)
			p.awaitSent(t, second, former)
			p.take(t, later, "process-1", issue.role)
			p.requireReply(t, first, later, http.StatusCreated, "")
			before := p.written(t)
			p.requireReply(t, second, former, http.StatusConflict, "ROLE_HOLDER_SUPERSEDED")
			if after := p.written(t); after != before {
				t.Errorf("a refused answer left %s, want %s as before it", after, before)
			}
			if kind != "message" {
				return
			}
			taken := p.dispatch.send(t, http.MethodPost, "/api/v1/messages/"+second.id+"/deliveries/1/accept",
				`{"actor":{"kind":"session","id":"`+former+`"},"accepted_as":"user_turn"}`, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
			if taken.status != http.StatusConflict || !bytes.Contains(taken.body, []byte(`"ACCEPT_NOT_DIRECT"`)) {
				t.Errorf("a session takes a message to a role as its own turn and gets %s, want 409 ACCEPT_NOT_DIRECT", taken)
			}
		})

		t.Run("a "+kind+" that an older build sent", func(t *testing.T) {
			issue := p.issue(t)
			p.take(t, former, "process-1", issue.role)
			old, present := p.sendToRole(t, kind, issue), p.sendToRole(t, kind, issue)
			p.awaitSent(t, old, former)
			p.awaitSent(t, present, former)
			if _, err := p.database.Pool.Exec(t.Context(), `update `+kind+`_deliveries set holder_epoch = null where `+kind+`_id = $1`, old.id); err != nil {
				t.Fatalf("take the epoch from the attempt: %v", err)
			}
			p.take(t, later, "process-1", issue.role)
			p.requireReply(t, present, later, http.StatusCreated, "")
			p.requireReply(t, old, former, http.StatusCreated, "")
		})

		t.Run("a "+kind+" from before its holder's restart", func(t *testing.T) {
			issue := p.issue(t)
			p.take(t, later, "process-1", issue.role)
			older := p.sendToRole(t, kind, issue)
			p.awaitSent(t, older, later)
			p.take(t, later, "process-2", issue.role)
			newer := p.sendToRole(t, kind, issue)
			p.awaitSent(t, newer, later)
			p.requireReply(t, newer, later, http.StatusCreated, "")
			p.requireReply(t, older, later, http.StatusCreated, "")
		})
	}

	t.Run("an event whose answer comes late", func(t *testing.T) {
		issue := p.issue(t)
		p.take(t, former, "process-1", issue.role)
		earlier := p.sendToRole(t, "comment", issue)
		p.awaitSent(t, earlier, former)
		p.route(t, issue)
		p.awaitRecorded(t, issue)

		subject, err := native.RoleSendSubject(native.RoleCallerDispatch, servedMachine, "")
		if err != nil {
			t.Fatal(err)
		}
		asked, err := p.admin.SubscribeSync(subject)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		late := p.answers.Withhold("", `"outcome":"delivered"`)
		p.post(t, "comment", issue, map[string]any{"body": "News for whoever holds the role."})
		testwait.Receive(t, "the role service's answer about the event", late.Held())
		p.take(t, later, "process-1", issue.role)
		p.requireReply(t, earlier, later, http.StatusCreated, "")
		late.Release()
		p.awaitRecorded(t, issue)

		if err := p.admin.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		waiting, _, err := asked.Pending()
		if err != nil || waiting == 0 {
			t.Fatalf("the role service was asked for %d sends (%v), want the event's", waiting, err)
		}
		sends := map[string]int{}
		for range waiting {
			request, err := asked.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			sent, err := native.DecodeRoleSendRequest(request.Data)
			if err != nil {
				t.Fatal(err)
			}
			if sends[sent.PublicationID]++; sends[sent.PublicationID] > 1 {
				t.Errorf("%s was sent again after its answer came late", sent.PublicationID)
			}
		}
		holders, err := graphstore.CurrentOut(t.Context(), p.database.Pool, graphstore.KindRole, issue.role, []string{graphstore.TupleHeldBy})
		if err != nil {
			t.Fatalf("read who Dispatch shows as the holder: %v", err)
		}
		for _, holder := range holders {
			if holder.ToID == former {
				t.Errorf("Dispatch shows the former holder %s as the holder of %s", former, issue.role)
			}
		}
	})
	p.requireNoRoleRequest(t)
}
