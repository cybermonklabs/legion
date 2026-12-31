package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARolePublishRetriedOnItsOtherTopicFormStoresOneCopy(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-infra-infra-7347-reviewer"
		agent    = "ses_retry_role_forms"
		oldTopic = "notifications.role." + role
		newTopic = "notifications.role.INFRA." + role
		key      = "retry-role-forms"
	)
	for _, mode := range []struct {
		name    string
		handoff bool
		status  int
	}{
		{name: "handoff", handoff: true, status: http.StatusOK},
		{name: "kept", status: http.StatusAccepted},
	} {
		for _, direction := range []struct {
			name  string
			first string
			retry string
		}{
			{name: "old_to_new", first: oldTopic, retry: newTopic},
			{name: "new_to_old", first: newTopic, retry: oldTopic},
		} {
			t.Run(mode.name+"/"+direction.name, func(t *testing.T) {
				t.Parallel()
				d, client := keptRoleDeps(t)
				useDispatchPrincipal(d, rigDispatchPrincipal)
				agents := withLegionAgent(t, d, legionAgentEntry(agent, "INFRA-7347", "reviewer"))
				stateAnswering(t, agents, "infra", mode.handoff)
				if holder, err := d.registry.RoleHolder(role); err != nil || holder != "" {
					t.Fatalf("role %s is held by %q (%v), want nobody", role, holder, err)
				}
				issuer := newClusterIssuer(t)
				listener := messageRoutesMux(t, d, issuer, nil)
				authorize := "Bearer " + issuer.token(t, rigDispatchPrincipal)
				request := dispatchRolePublish(role)
				publish := func(topic, idempotencyKey string) listenerwire.PublishResponse {
					t.Helper()
					request.Topic, request.IdempotencyKey = topic, idempotencyKey
					body, err := json.Marshal(request)
					if err != nil {
						t.Fatalf("encode the publish on %s: %v", topic, err)
					}
					response := publishAs(listener, body, authorize)
					var answer listenerwire.PublishResponse
					if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != mode.status ||
						answer.EventID == "" || answer.Kept != !mode.handoff {
						t.Fatalf("publish on %s under %s: status %d body %s (%v), want %d and kept %t",
							topic, idempotencyKey, response.Code, response.Body.String(), err, mode.status, !mode.handoff)
					}
					if mode.handoff && answer.Recipient != agent {
						t.Fatalf("publish on %s reached %q, want stopped agent %s", topic, answer.Recipient, agent)
					}
					if !mode.handoff && answer.KeptUntil == 0 {
						t.Fatalf("publish on %s has no kept deadline: %+v", topic, answer)
					}
					return answer
				}
				subject := bus.KeptRoleSubject(role)
				if mode.handoff {
					subject = listenerwire.LegionHandoffSubject("infra", agent)
				}
				read := func(want int) (bus.StoredMessage, contracts.Envelope) {
					t.Helper()
					copies, err := readStored(testwait.Context(t), client, subject)
					if err != nil || len(copies) != want {
						t.Fatalf("the stream holds %d copies on %s (%v), want %d", len(copies), subject, err, want)
					}
					last := copies[len(copies)-1]
					data := last.Data
					var originalTopic string
					if mode.handoff {
						handed := decodeHandoff(t, data)
						if handed.Project != "infra" || handed.RoleToken != role || handed.TargetSession != agent {
							t.Fatalf("the hand-off is %+v, want role %s handed to %s under infra", handed, role, agent)
						}
						data = handed.Envelope
						originalTopic = handed.OriginalTopic
						assertNothingKept(t, client, role)
					} else if count, _ := handoffs(t, client, agent); count != 0 {
						t.Fatalf("the stream holds %d hand-offs, want only kept copies", count)
					}
					var item contracts.Envelope
					if err := json.Unmarshal(data, &item); err != nil {
						t.Fatalf("decode the stored envelope on %s: %v", subject, err)
					}
					if item.Source != "dispatch" || item.SourceEventID != bus.DispatchPostEventID(deliveredPost) ||
						item.PayloadSummary != request.Message || item.Payload != *request.Payload {
						t.Fatalf("the stored envelope is %+v, want the original Dispatch post and message", item)
					}
					if mode.handoff && originalTopic != item.Topic {
						t.Fatalf("the hand-off's original topic differs from its envelope topic %s", item.Topic)
					}
					return last, item
				}

				first := publish(direction.first, key)
				firstStored, original := read(1)
				if first.Duplicate || original.EventID != first.EventID || original.Topic != direction.first ||
					original.DedupeKey != "publish."+key {
					t.Fatalf("first publish answered %+v and stored %+v, want a new envelope on %s under publish.%s",
						first, original, direction.first, key)
				}
				retry := publish(direction.retry, key)
				retriedStored, repeated := read(1)
				if !retry.Duplicate || retry.DedupeKey != original.DedupeKey ||
					retriedStored.Sequence != firstStored.Sequence || !bytes.Equal(retriedStored.Data, firstStored.Data) {
					t.Fatalf("retry on %s answered %+v and stored %+v, want the unchanged first envelope %+v at sequence %d",
						direction.retry, retry, repeated, original, firstStored.Sequence)
				}
				control := publish(direction.retry, key+"-control")
				controlStored, distinct := read(2)
				if control.Duplicate || control.EventID == original.EventID || distinct.EventID != control.EventID ||
					distinct.Topic != direction.retry || distinct.DedupeKey != "publish."+key+"-control" ||
					controlStored.Sequence <= firstStored.Sequence {
					t.Fatalf("different-key control answered %+v and stored %+v, want a second envelope on %s under publish.%s-control",
						control, distinct, direction.retry, key)
				}
			})
		}
	}
}
