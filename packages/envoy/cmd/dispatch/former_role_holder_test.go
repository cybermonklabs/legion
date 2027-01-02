package main

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/envoybus/roleservicetest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const formerHolder, laterHolder = "ses_former", "ses_later"

type takeRole func(t *testing.T, session, role string)

func (p *rolePrograms) refusesAFormerHoldersAnswer(t *testing.T, kind string, take takeRole) {
	t.Helper()
	issue := p.issue(t)
	take(t, formerHolder, issue.role)
	first, second := p.sendToRole(t, kind, issue), p.sendToRole(t, kind, issue)
	p.awaitSent(t, first, formerHolder)
	p.awaitSent(t, second, formerHolder)
	take(t, laterHolder, issue.role)
	p.requireReply(t, first, laterHolder, http.StatusCreated, "")
	before := p.written(t)
	p.requireReply(t, second, formerHolder, http.StatusConflict, "ROLE_HOLDER_SUPERSEDED")
	if after := p.written(t); after != before {
		t.Errorf("a refused answer left %s, want %s as before it", after, before)
	}
	if kind != "message" {
		return
	}
	taken := p.dispatch.send(t, http.MethodPost, "/api/v1/messages/"+second.id+"/deliveries/1/accept",
		`{"actor":{"kind":"session","id":"`+formerHolder+`"},"accepted_as":"user_turn"}`, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if taken.status != http.StatusConflict || !bytes.Contains(taken.body, []byte(`"ACCEPT_NOT_DIRECT"`)) {
		t.Errorf("a session takes a message to a role as its own turn and gets %s, want 409 ACCEPT_NOT_DIRECT", taken)
	}
}

func (p *rolePrograms) recordsALateAnswer(t *testing.T, take takeRole) {
	t.Helper()
	issue := p.issue(t)
	take(t, formerHolder, issue.role)
	p.route(t, issue.key, issue.role)
	p.awaitRecorded(t, issue.key)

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
	late := p.answers.Withhold("", `"session":"`+formerHolder+`"},"outcome":"delivered"`)
	p.post(t, "comment", issue, map[string]any{"body": "News for whoever holds the role."})
	testwait.Receive(t, "the role service's answer about the event", late.Held())
	take(t, laterHolder, issue.role)
	other := p.issue(t)
	p.route(t, other.key, issue.role)
	p.post(t, "comment", other, map[string]any{"body": "News for the later holder."})
	p.awaitRecorded(t, other.key)
	late.Release()
	p.awaitRecorded(t, issue.key)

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
	if len(holders) != 1 || holders[0].ToID != laterHolder {
		t.Errorf("Dispatch shows %+v as the holders of %s, want %s alone", holders, issue.role, laterHolder)
	}
}

func TestAFormerHoldersEffectIsRefused(t *testing.T) {
	t.Parallel()
	sides := []struct {
		side roleservicetest.Side
		take func(p *rolePrograms) takeRole
	}{
		{side: roleservicetest.ByService, take: func(p *rolePrograms) takeRole {
			return func(t *testing.T, session, role string) { p.take(t, session, "process-1", role) }
		}},
		{side: roleservicetest.ByListener, take: func(p *rolePrograms) takeRole { return p.hold }},
	}
	dispatchSlots.reserve(t, len(sides))
	for _, served := range sides {
		t.Run("roles at the "+string(served.side), func(t *testing.T) {
			t.Parallel()
			p := startRolePrograms(t, served.side, deliveryListener)
			p.list(t, formerHolder, laterHolder)
			take := served.take(p)
			for _, kind := range []string{"comment", "message"} {
				t.Run("a "+kind+" that a former holder answers", func(t *testing.T) {
					p.refusesAFormerHoldersAnswer(t, kind, take)
				})
				if served.side == roleservicetest.ByService {
					p.takesAnswersFromBefore(t, kind)
				}
			}
			t.Run("an event whose answer comes late", func(t *testing.T) {
				p.recordsALateAnswer(t, take)
			})
			p.requireNoRoleRequest(t)
		})
	}
}

func (p *rolePrograms) takesAnswersFromBefore(t *testing.T, kind string) {
	t.Run("a "+kind+" that an older build sent", func(t *testing.T) {
		issue := p.issue(t)
		p.take(t, formerHolder, "process-1", issue.role)
		old, present := p.sendToRole(t, kind, issue), p.sendToRole(t, kind, issue)
		p.awaitSent(t, old, formerHolder)
		p.awaitSent(t, present, formerHolder)
		if _, err := p.database.Pool.Exec(t.Context(), `update `+kind+`_deliveries set holder_epoch = null where `+kind+`_id = $1`, old.id); err != nil {
			t.Fatalf("take the epoch from the attempt: %v", err)
		}
		p.take(t, laterHolder, "process-1", issue.role)
		p.requireReply(t, present, laterHolder, http.StatusCreated, "")
		p.requireReply(t, old, formerHolder, http.StatusCreated, "")
	})

	t.Run("a "+kind+" from before its holder's restart", func(t *testing.T) {
		issue := p.issue(t)
		p.take(t, laterHolder, "process-1", issue.role)
		older := p.sendToRole(t, kind, issue)
		p.awaitSent(t, older, laterHolder)
		p.take(t, laterHolder, "process-2", issue.role)
		newer := p.sendToRole(t, kind, issue)
		p.awaitSent(t, newer, laterHolder)
		p.requireReply(t, newer, laterHolder, http.StatusCreated, "")
		p.requireReply(t, older, laterHolder, http.StatusCreated, "")
	})
}
