package main

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

func roleRecipient(t *testing.T, sent rolePost, role string) (state, session string) {
	t.Helper()
	for _, recipient := range sent.recipients {
		if recipient.Kind == model.RecipientKindRole && recipient.ID == role {
			if recipient.SessionID != nil {
				session = *recipient.SessionID
			}
			return recipient.State, session
		}
	}
	t.Fatalf("the write names the recipients %+v, want the role %s among them", sent.recipients, role)
	return "", ""
}

func TestTheRoleServiceAloneSaysWhoHoldsARole(t *testing.T) {
	t.Parallel()
	const present, startsAtOnce = "ses_present", 4
	deliveries := []string{deliveryListener, sessionDeliveryEnvoy}
	dispatchSlots.reserve(t, len(deliveries)+startsAtOnce)
	starts := make(chan struct{}, startsAtOnce)
	for _, delivery := range deliveries {
		t.Run("sessions through "+delivery, func(t *testing.T) {
			t.Parallel()
			p := startRolePrograms(t, roles.GroupService, delivery)
			p.list(t, formerHolder, present)
			issue := p.issue(t)
			p.hold(t, formerHolder, issue.role)
			p.take(t, present, "process-1", issue.role)
			p.route(t, issue.key, issue.role)
			sent := p.sendToRole(t, "comment", issue)

			t.Run("the listener's record names a former holder", func(t *testing.T) {
				if state, session := roleRecipient(t, sent, issue.role); state != "routed" || session != present {
					t.Errorf("the write names %q (%s) as the role's session, want %q", session, state, present)
				}
				p.awaitSent(t, sent, present)
				p.requireReply(t, sent, formerHolder, http.StatusForbidden, "REPLY_FORBIDDEN")
				p.requireReply(t, sent, present, http.StatusCreated, "")
				want := map[string][]string{formerHolder: {}, present: {issue.role}}
				testwait.Until(t, "the Agents page to give the role to its holder alone", func() (map[string][]string, bool) {
					held := p.rolesOfAgents(t)
					return held, maps.EqualFunc(held, want, slices.Equal)
				})
				testwait.Until(t, "the issue to be routed to the holder", func() (string, bool) {
					answer := string(p.dispatch.call(t, http.MethodGet, "/api/v1/issues/"+issue.key, "", http.StatusOK))
					return answer, strings.Contains(answer, `"route_status":"live"`) && strings.Contains(answer, `"route_holder":"`+present+`"`)
				})
			})

			t.Run("a former holder moves an issue under the role's", func(t *testing.T) {
				child := p.issue(t).key
				answer := p.dispatch.send(t, http.MethodPatch, "/api/v1/issues/"+child,
					`{"actor":{"kind":"session","id":"`+formerHolder+`"},"parent":"`+issue.key+`"}`, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
				if answer.status != http.StatusOK {
					t.Fatalf("the former holder moves %s and gets %s, want 200", child, answer)
				}
				p.awaitRecorded(t, issue.key)
				holder := roleservicetest.NewSession(t, p.connect, present, "process-1", servedProject)
				holder.Take(t, issue.role)
				if copies := holder.Waiting(t, issue.role); !slices.ContainsFunc(copies, func(waiting native.RoleMailCopy) bool {
					return strings.Contains(waiting.Body, contracts.DispatchChildAdded) && strings.Contains(waiting.Body, child)
				}) {
					t.Errorf("%d messages wait for the role's holder, and none of them says that %s is a child now", len(copies), child)
				}
			})

			t.Run("the role service is unavailable", func(t *testing.T) {
				waiting := p.sendToRole(t, "message", issue)
				p.awaitSent(t, waiting, present)
				roleservicetest.Give(t, p.admin, roles.GroupMoving)
				testwait.Until(t, "a write to name its recipient as unknown", func() (string, bool) {
					state, session := roleRecipient(t, p.sendToRole(t, "comment", issue), issue.role)
					if state != "unknown" && (state != "routed" || session != present) {
						t.Fatalf("while the group moves a write names the role as %s with the session %q", state, session)
					}
					return state, state == "unknown"
				})
				p.requireReply(t, waiting, formerHolder, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			})

			t.Run("each side serves one group", func(t *testing.T) {
				moved, kept := p.issue(t), p.issue(t)
				p.hold(t, formerHolder, moved.role)
				p.hold(t, formerHolder, kept.role)
				rolestoretest.Serve(t, p.admin, roles.Group{Side: roles.GroupService, Roles: []string{moved.role}}, roles.Group{Side: roles.GroupListener})
				p.take(t, present, "process-1", moved.role)
				testwait.Until(t, "the Agents page to show the roles of both sides", func() (map[string][]string, bool) {
					held := p.rolesOfAgents(t)
					return held, slices.Equal(held[present], []string{moved.role}) && slices.Contains(held[formerHolder], kept.role) && !slices.Contains(held[formerHolder], moved.role)
				})
			})
			p.requireNoRoleRequest(t)
		})
	}
	asksWhoServes := lineWant{what: "a line about who serves roles", holds: func(line dispatchlog.Line) bool {
		return strings.Contains(line.Message, "who serves roles") || strings.Contains(line.Message, "no role service")
	}}

	for _, row := range []struct {
		name, machine, roles string
		side                 roles.GroupSide
		noService            bool
		refused              bool
		waits                time.Duration
		says                 string
	}{
		{name: "api where the listener serves every role", machine: servedMachine, roles: "api", side: roles.GroupListener},
		{name: "worker where the listener serves every role", machine: servedMachine, roles: "worker", side: roles.GroupListener},
		{name: "api after a move", machine: servedMachine, roles: "api", side: roles.GroupService, refused: true},
		{name: "worker after a move", machine: servedMachine, roles: "worker", side: roles.GroupService, refused: true},
		{name: "worker from the start of a move", machine: servedMachine, roles: "worker", side: roles.GroupMoving, refused: true},
		{name: "worker with a dot in its id after a move", machine: "example.dispatch", roles: "worker", side: roles.GroupService, refused: true},
		{name: "rooms after a move", machine: servedMachine, roles: "rooms", side: roles.GroupService},
		{name: "worker while the service is unavailable", machine: servedMachine, roles: "worker", side: "", waits: roleCheckWait, says: "ERROR"},
		{name: "worker with no role service", machine: servedMachine, roles: "worker", noService: true, says: "INFO"},
		{name: "worker with no id", roles: "worker", side: roles.GroupService, says: "INFO"},
	} {
		t.Run("a start at listener: "+row.name, func(t *testing.T) {
			t.Parallel()
			starts <- struct{}{}
			t.Cleanup(func() { <-starts })
			entry := row.machine
			if entry == "" {
				entry = servedMachine
			}
			token, file := testnatscallout.ServiceToken(t, servedAccount, time.Now().Truncate(time.Second))
			hub := testnatscallout.Start(t, "dispatch/"+entry+"/*="+servedAccount, func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
				now := time.Now()
				return servedAccount, false, now, now.Add(50 * time.Minute), requireToken(raw, token)
			})
			provisionHub(t, hub.Admin(t))
			if !row.noService {
				roleservicetest.Start(t, hub.Admin, row.side)
			}
			began := time.Now()
			process := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{
				NATSURL: hub.URL(), SkipProvision: true,
				Env: map[string]string{natscred.ServiceTokenFileEnvVar: file, "DISPATCH_ROLES": row.roles, machineIDSetting: row.machine},
			})
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("%s\n%s", dispatchOutputHeading, process.Output)
				}
			})
			if row.refused {
				process.WaitExit(t, "the check of who serves roles")
				refusal := logLine("dispatch: refusing the start").holding("error", roleDeliverySetting).at("ERROR")
				if code := process.Cmd.ProcessState.ExitCode(); code != 1 || len(process.linesMatching(refusal)) != 1 {
					t.Errorf("the server exited %d, want 1 with one line of %s", code, refusal)
				}
				return
			}
			process.waitHealthy(t)
			if waited := time.Since(began); waited < row.waits {
				t.Errorf("the server served after %s, want it to ask for %s first", waited, row.waits)
			}
			lines := process.linesMatching(asksWhoServes)
			if row.says == "" && len(lines) != 0 || row.says != "" && (len(lines) != 1 || lines[0].Level != row.says) {
				t.Errorf("the start wrote %q, want one %q line where it could not learn who serves roles", rawLines(lines), row.says)
			}
		})
	}
}
