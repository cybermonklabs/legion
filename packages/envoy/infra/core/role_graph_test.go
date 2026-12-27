package core_test

import (
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

func roleGraphUser(name, account string, grant natsgrant.Permissions) *rigStatic {
	return &rigStatic{name: name, account: account, grant: grant}
}

func roleGraphAccount(l natslayout.Layout, account string) string {
	if l.Step == natslayout.StepNone {
		return ""
	}
	return account
}

func roleGraphText(t *testing.T, h *rigHub, l natslayout.Layout) string {
	t.Helper()
	return h.text(t, l)
}

func roleGraphConnect(t *testing.T, s *rigServer, u *rigStatic, inbox string) *rigClient {
	t.Helper()
	return static(t, s.url, u.name, u.seed, natsgo.CustomInboxPrefix(inbox))
}

func TestRoleGraphRPCRequestsAcrossRenderedAccounts(t *testing.T) {
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			rpcUser := roleGraphUser("role-rpc", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}), natsgrant.RoleRPC())
			type caller struct {
				user     *rigStatic
				inbox    string
				subjects []string
			}
			var callers []caller
			added := []*rigStatic{rpcUser}
			contextID := strings.Repeat("a", 64)
			for _, kind := range []string{"session", "listener", "dispatch", "daemon", "operator"} {
				identity, ctx := kind+"-one", ""
				if kind == "session" {
					identity, ctx = "ses_graph", contextID
				} else if kind == "listener" {
					ctx = contextID
				}
				read, err := native.RoleReadSubject(kind, identity, ctx)
				require.NoError(t, err)
				send, err := native.RoleSendSubject(kind, identity, ctx)
				require.NoError(t, err)
				inbox, err := native.RoleServiceReplyPrefix(kind, identity, ctx)
				require.NoError(t, err)
				grant := natsgrant.Permissions{Publish: []string{read, send}, Subscribe: []string{inbox + ".>"}}
				if kind == "session" {
					grant, err = natsgrant.RoleSession(identity, ctx)
					require.NoError(t, err)
				}
				subjects := []string{read, send}
				if kind == "listener" {
					complete, err := native.RoleCompletionSubject(identity, ctx)
					require.NoError(t, err)
					grant.Publish = append(grant.Publish, complete)
					grant.Publish = append(grant.Publish,
						"envoy.roles.v1.claim.listener."+identity+"."+ctx,
						"envoy.roles.v1.release.listener."+identity+"."+ctx,
					)
					subjects = append(subjects, complete,
						"envoy.roles.v1.claim.listener."+identity+"."+ctx,
						"envoy.roles.v1.release.listener."+identity+"."+ctx,
					)
				}
				u := roleGraphUser("caller-"+kind, roleGraphAccount(l, "CLIENTS"), grant)
				added = append(added, u)
				callers = append(callers, caller{u, inbox, subjects})
			}
			const directSubject = "envoy.roles.v1.read.dispatch.direct-one"
			const directInbox = "_INBOX_envoy.dispatch.direct-one"
			direct := roleGraphUser("direct-caller", roleGraphAccount(l, "SERVING"), natsgrant.Permissions{
				Publish: []string{directSubject}, Subscribe: []string{directInbox + ".>"},
			})
			probeUser := roleGraphUser("rpc-graph-probe", roleGraphAccount(l, "CLIENTS"), natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.graph-rpc-probe.>"}})
			added = append(added, direct, probeUser)
			s := startRigServer(t, "role-rpc-graph", "", withStatic(t, roleGraphText(t, h, l), added...))
			rpc := roleGraphConnect(t, s, rpcUser, natsgrant.RoleRPCInbox)
			type seenRequest struct {
				subject, reply string
				err            error
			}
			seen := make(chan seenRequest, 16)
			for _, subject := range []string{"envoy.roles.v1.read.>", "envoy.roles.v1.send.>", "envoy.roles.v1.complete.listener.>", "envoy.roles.v1.claim.listener.*.*", "envoy.roles.v1.release.listener.*.*"} {
				_, err := rpc.Subscribe(subject, func(msg *natsgo.Msg) {
					err := msg.Respond([]byte(msg.Subject))
					seen <- seenRequest{msg.Subject, msg.Reply, err}
				})
				require.NoError(t, err)
			}
			require.NoError(t, rpc.Flush())
			for _, row := range callers {
				c := roleGraphConnect(t, s, row.user, row.inbox)
				for _, subject := range row.subjects {
					answer, err := c.RequestWithContext(rigContext(t), subject, nil)
					require.NoError(t, err, "%s", subject)
					require.Equal(t, subject, string(answer.Data))
					request := <-seen
					require.NoError(t, request.err)
					require.Equal(t, subject, request.subject)
					if step == natslayout.StepNone {
						require.True(t, strings.HasPrefix(request.reply, row.inbox+"."))
					} else {
						require.True(t, strings.HasPrefix(request.reply, "_R_."), "%s", request.reply)
					}
				}
				wrong := "envoy.roles.v1.read.dispatch.someone-else"
				requireRefusedPublish(t, c, wrong, c.NewInbox(), nil)
				if row.user.name == "caller-session" {
					wrongContext := "envoy.roles.v1.send.session.ses_graph." + strings.Repeat("b", 64)
					requireRefusedPublish(t, c, wrongContext, c.NewInbox(), nil)
				}
			}
			c := roleGraphConnect(t, s, direct, directInbox)
			answer, err := c.RequestWithContext(rigContext(t), directSubject, nil)
			require.NoError(t, err)
			require.Equal(t, directSubject, string(answer.Data))
			request := <-seen
			require.NoError(t, request.err)
			require.True(t, strings.HasPrefix(request.reply, directInbox+"."))
			if step != natslayout.StepNone {
				probe := roleGraphConnect(t, s, probeUser, "_INBOX_envoy.graph-rpc-probe")
				for _, subject := range []string{
					"envoy.roles.v1.read.unknown.someone", "envoy.roles.v1.send.host.host-one",
					"envoy.roles.v1.complete.session.ses_graph." + contextID,
					"envoy.roles.v1.catchup.session.ses_graph." + contextID,
					"envoy.roles.v1.claim.session.ses_graph." + contextID,
					"envoy.roles.v1.release.dispatch.dispatch-one",
					"envoy.roles.v1.claim.listener.listener-one",
					"envoy.roles.v1.release.listener.listener-one." + contextID + ".extra",
					"envoy.roles.v1.read.session.ses_graph",
				} {
					requireNoRespondersTo(t, probe.Conn, subject, nil)
				}
			}
			require.Empty(t, rpc.errs.String())
		})
	}
}

func TestRoleGraphExecuteCompletionTransport(t *testing.T) {
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			storageUser := roleGraphUser("role-storage", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}), natsgrant.RoleStorage())
			rpcUser := roleGraphUser("role-rpc", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}), natsgrant.RoleRPC())
			executorGrant, err := natsgrant.ListenerExecutor("listener-graph")
			require.NoError(t, err)
			listenerUser := roleGraphUser("listener-executor", roleGraphAccount(l, "CLIENTS"), executorGrant)
			s := startRigServer(t, "role-execute-graph", "", withStatic(t, roleGraphText(t, h, l), storageUser, rpcUser, listenerUser))
			storage := roleGraphConnect(t, s, storageUser, natsgrant.RoleStorageInbox)
			rpc := roleGraphConnect(t, s, rpcUser, natsgrant.RoleRPCInbox)
			contextID, err := native.ListenerContextID("listener-graph", native.CanonicalScope{Scope: "all"})
			require.NoError(t, err)
			listenerInbox, err := native.RoleServiceReplyPrefix("listener", "listener-graph", contextID)
			require.NoError(t, err)
			listener := roleGraphConnect(t, s, listenerUser, listenerInbox)
			executions, err := listener.QueueSubscribeSync(native.RoleExecuteSubject, native.RoleExecuteQueue)
			require.NoError(t, err)
			complete, err := native.RoleCompletionSubject("listener-graph", contextID)
			require.NoError(t, err)
			completions, err := rpc.SubscribeSync(complete)
			require.NoError(t, err)
			require.NoError(t, listener.Flush())
			require.NoError(t, rpc.Flush())
			inbox := storage.NewInbox()
			answers, err := storage.SubscribeSync(inbox)
			require.NoError(t, err)
			require.NoError(t, storage.PublishRequest(native.RoleExecuteSubject, inbox, []byte("execute")))
			execution, err := executions.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "execute", string(execution.Data))
			require.Equal(t, inbox, execution.Reply)
			requireRefusedPublish(t, listener, "_R_.untrusted", "", []byte("not-authorized"))
			completionInbox := listener.NewInbox()
			completionAnswers, err := listener.SubscribeSync(completionInbox)
			require.NoError(t, err)
			require.NoError(t, listener.PublishRequest(complete, completionInbox, []byte("complete")))
			completion, err := completions.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "complete", string(completion.Data))
			require.NoError(t, completion.Respond([]byte("accepted")))
			answer, err := completionAnswers.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "accepted", string(answer.Data))
			require.NoError(t, execution.Respond([]byte("executed")))
			answer, err = answers.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "executed", string(answer.Data))
			unsolicited := storage.NewInbox()
			direct, err := storage.SubscribeSync(unsolicited)
			require.NoError(t, err)
			require.NoError(t, storage.Flush())
			require.NoError(t, listener.Publish(unsolicited, []byte("static-reply-crossing")))
			answer, err = direct.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "static-reply-crossing", string(answer.Data))
			require.Empty(t, storage.errs.String())
			require.Empty(t, rpc.errs.String())
		})
	}
}

func TestRoleGraphStorageAndAuthorityRefusals(t *testing.T) {
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			streams := []string{
				"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_sender_budget", "KV_envoy_roles",
				"KV_envoy_sessions", "KV_envoy_known_sessions", "KV_envoy_interests", "KV_envoy_private_projects",
				"KV_envoy_presence", "ENVOY_MAILBOXES", "ENVOY_NOTIFICATIONS", "KV_envoy_fanout", "KV_envoy_session_marks",
			}
			var sides map[string]*rigStatic
			var added []*rigStatic
			if step == natslayout.StepNone {
				admin := adminIn("")
				sides = make(map[string]*rigStatic, len(streams))
				for _, stream := range streams {
					sides[stream] = admin
				}
				added = append(added, admin)
			} else {
				sides, added = storeSides(t, l, streams...)
			}
			storageUser := roleGraphUser("role-storage", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}), natsgrant.RoleStorage())
			rpcUser := roleGraphUser("role-rpc", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}), natsgrant.RoleRPC())
			probeUser := roleGraphUser("role-graph-probe", roleGraphAccount(l, "ROLE"), natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.graph-probe.>"}})
			servingProbeUser := roleGraphUser("serving-graph-probe", roleGraphAccount(l, "SERVING"), natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.graph-serving.>"}})
			added = append(added, storageUser, rpcUser, probeUser, servingProbeUser)
			s := startRigServer(t, "role-storage-graph", "", withStatic(t, roleGraphText(t, h, l), added...))
			storage := roleGraphConnect(t, s, storageUser, natsgrant.RoleStorageInbox)
			rpc := roleGraphConnect(t, s, rpcUser, natsgrant.RoleRPCInbox)
			probe := roleGraphConnect(t, s, probeUser, "_INBOX_envoy.graph-probe")
			servingProbe := roleGraphConnect(t, s, servingProbeUser, "_INBOX_envoy.graph-serving")
			stores := make(map[string]jetstream.Stream, len(streams))
			for _, stream := range streams {
				side := connectStatic(t, s.url, sides[stream])
				family := "$KV." + strings.TrimPrefix(stream, "KV_") + ".>"
				if stream == "ENVOY_MAILBOXES" {
					family = "notifications.envoy.mailbox.>"
				} else if stream == "ENVOY_NOTIFICATIONS" {
					stores[stream] = createIn(t, side.Conn, stream, "notifications.envoy.kept.>", "notifications.envoy.deadletter.r.*.*", "notifications.legion.wake", "notifications.envoy.ownerwake.>")
					continue
				}
				stores[stream] = createIn(t, side.Conn, stream, family)
			}
			var exercised []reviewed.SupportedOperation
			record := func(operation, subject string, crosses bool) {
				exercised = append(exercised, reviewed.SupportedOperation{
					Kind: natsgrant.KindRoleStorage, Operation: operation, Subject: subject, Crosses: crosses,
				})
			}
			request := func(subject string, body []byte) *natsgo.Msg {
				answer := requireAPIAnswer(t, storage.Conn, subject, body)
				record(reviewed.OperationRequest, subject, true)
				return answer
			}
			accountInfo := request("$JS.API.INFO", nil)
			var account struct {
				Streams int `json:"streams"`
			}
			require.NoError(t, json.Unmarshal(accountInfo.Data, &account))
			require.Positive(t, account.Streams)
			for _, row := range []struct {
				operation, subject, stream string
			}{
				{reviewed.OperationKVPut, "$KV.envoy_role_leases.adm.1.oracle", "KV_envoy_role_leases"},
				{reviewed.OperationKVPut, "$KV.envoy_role_succession.link.oracle", "KV_envoy_role_succession"},
				{reviewed.OperationKVPut, "$KV.envoy_sender_budget.ses_oracle", "KV_envoy_sender_budget"},
				{reviewed.OperationStoredPublish, "notifications.envoy.mailbox.role.INFRA.worker", "ENVOY_MAILBOXES"},
				{reviewed.OperationStoredPublish, "notifications.envoy.kept.session.INFRA.ses_oracle", "ENVOY_NOTIFICATIONS"},
				{reviewed.OperationStoredPublish, "notifications.envoy.kept.daemon.INFRA.oracle", "ENVOY_NOTIFICATIONS"},
				{reviewed.OperationStoredPublish, "notifications.envoy.kept.fence.oracle", "ENVOY_NOTIFICATIONS"},
				{reviewed.OperationStoredPublish, "notifications.envoy.kept.expired.oracle", "ENVOY_NOTIFICATIONS"},
				{reviewed.OperationStoredPublish, "notifications.envoy.deadletter.r.INFRA.worker", "ENVOY_NOTIFICATIONS"},
				{reviewed.OperationStoredPublish, "notifications.envoy.ownerwake.owner", "ENVOY_NOTIFICATIONS"},
			} {
				before := streamMsgs(t, stores[row.stream])
				ack, err := rigJetStream(t, storage.Conn).Publish(rigContext(t), row.subject, []byte("role-value"))
				require.NoError(t, err, "%s was not stored", row.subject)
				require.Equal(t, row.stream, ack.Stream)
				require.Equal(t, before+1, streamMsgs(t, stores[row.stream]))
				stored, err := stores[row.stream].GetMsg(rigContext(t), ack.Sequence)
				require.NoError(t, err)
				require.Equal(t, row.subject, stored.Subject)
				require.Equal(t, []byte("role-value"), stored.Data)
				record(row.operation, row.subject, true)
				requireRefusedPublish(t, rpc, row.subject, "", []byte("rpc-must-not-store"))
			}
			for _, subject := range []string{"$KV.envoy_role_leases.accounts.moved", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.dropped.rebuilt.1"} {
				requireRefusedPublish(t, storage, subject, "", []byte("forbidden"))
			}
			for _, stream := range streams {
				if stream == "KV_envoy_fanout" {
					continue
				}
				side := connectStatic(t, s.url, sides[stream])
				subject := "$KV." + strings.TrimPrefix(stream, "KV_") + ".guard"
				if stream == "ENVOY_MAILBOXES" {
					subject = "notifications.envoy.mailbox.role.INFRA.guard"
				} else if stream == "ENVOY_NOTIFICATIONS" {
					subject = "notifications.envoy.kept.fence.guard"
				}
				storeOn(t, side.Conn, subject, "guard-value")
				info := request("$JS.API.STREAM.INFO."+stream, nil)
				var streamInfo jetstream.StreamInfo
				require.NoError(t, json.Unmarshal(info.Data, &streamInfo))
				require.Equal(t, stream, streamInfo.Config.Name)
				body, err := json.Marshal(map[string]string{"last_by_subj": subject})
				require.NoError(t, err)
				answer := request("$JS.API.STREAM.MSG.GET."+stream, body)
				var got struct {
					Message struct {
						Subject string `json:"subject"`
						Data    []byte `json:"data"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(answer.Data, &got))
				require.Equal(t, subject, got.Message.Subject)
				require.Equal(t, []byte("guard-value"), got.Message.Data)
				if strings.HasPrefix(stream, "KV_") && stream != "KV_envoy_role_leases" && stream != "KV_envoy_role_succession" && stream != "KV_envoy_sender_budget" {
					requireRefusedPublish(t, storage, subject, "", []byte("not-writable"))
				}
			}
			for _, subject := range []string{
				"$JS.API.STREAM.CREATE.KV_envoy_role_leases", "$JS.API.STREAM.UPDATE.KV_envoy_role_leases",
				"$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS",
				"$JS.API.DIRECT.GET.KV_envoy_role_succession", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.rogue",
				"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0", "$KV.envoy_fanout.readiness",
				"$KV.envoy_sender_budget.ses_oracle.extra", "notifications.envoy.mailbox.session.ses_graph.ctx",
			} {
				requireRefusedPublish(t, storage, subject, "", []byte("forbidden"))
			}
			for _, subject := range []string{"envoy.roles.v1.read.session.ses_graph." + strings.Repeat("a", 64), "envoy.roles.v1.send.dispatch.dispatch-one", "envoy.roles.v1.complete.listener.listener-one." + strings.Repeat("a", 64)} {
				before := storage.LastError()
				_, err := storage.SubscribeSync(subject)
				require.NoError(t, err)
				requireNewViolation(t, storage, before, "Subscription", subject)
			}
			require.Equal(t, []byte("shared-wake"), storedWake(t, stores["ENVOY_NOTIFICATIONS"], storage.Conn, "notifications.legion.wake"))
			record(reviewed.OperationStoredPublish, "notifications.legion.wake", true)
			if step != natslayout.StepNone {
				for _, subject := range []string{
					"$KV.envoy_role_leases.no-crossing", "$KV.envoy_sender_budget.no-crossing",
					"notifications.envoy.mailbox.role.INFRA.unauthorized", "$JS.API.STREAM.INFO.KV_envoy_role_leases",
					"$KV.envoy_session_marks.roles-fence", "$JS.API.STREAM.INFO.KV_envoy_session_marks",
					"$JS.API.STREAM.MSG.GET.KV_envoy_session_marks", "$JS.API.DIRECT.GET.KV_envoy_session_marks",
					"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.marks-reconciled",
					"notifications.envoy.ownerwake.owner",
				} {
					requireNoRespondersTo(t, servingProbe.Conn, subject, []byte("not-stored"))
				}
				for _, subject := range []string{
					"$JS.API.STREAM.CREATE.KV_envoy_role_leases", "$JS.API.STREAM.UPDATE.KV_envoy_role_leases",
					"$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS",
					"$JS.API.DIRECT.GET.KV_envoy_role_succession", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.rogue",
					"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0", "$KV.envoy_fanout.readiness",
					"notifications.envoy.mailbox.session.ses_graph.ctx",
					"envoy.roles.v1.read.session.ses_graph." + strings.Repeat("a", 64),
				} {
					requireNoRespondersTo(t, probe.Conn, subject, []byte("undeclared"))
				}
			}
			leaseSide := connectStatic(t, s.url, sides["KV_envoy_role_leases"])
			for _, key := range []string{"$KV.envoy_role_leases.second", "$KV.envoy_role_leases.third"} {
				storeOn(t, leaseSide.Conn, key, "direct-value")
			}
			body := []byte(`{"multi_last":["$KV.envoy_role_leases.second","$KV.envoy_role_leases.third"]}`)
			inbox := storage.NewInbox()
			replies, err := storage.SubscribeSync(inbox)
			require.NoError(t, err)
			require.NoError(t, storage.PublishRequest("$JS.API.DIRECT.GET.KV_envoy_role_leases", inbox, body))
			var subjects []string
			for range 2 {
				msg, err := replies.NextMsgWithContext(rigContext(t))
				require.NoError(t, err)
				require.Equal(t, "direct-value", string(msg.Data))
				subjects = append(subjects, msg.Header.Get("Nats-Subject"))
			}
			require.ElementsMatch(t, []string{"$KV.envoy_role_leases.second", "$KV.envoy_role_leases.third"}, subjects)
			end, err := replies.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "204", end.Header.Get("Status"))
			record(reviewed.OperationRequest, "$JS.API.DIRECT.GET.KV_envoy_role_leases", true)
			fanoutSide := connectStatic(t, s.url, sides["KV_envoy_fanout"])
			storeOn(t, fanoutSide.Conn, "$KV.envoy_fanout.readiness", "ready")
			readiness := request("$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness", nil)
			require.Equal(t, "$KV.envoy_fanout.readiness", readiness.Header.Get("Nats-Subject"))
			require.Equal(t, "ready", string(readiness.Data))
			requireRefusedPublish(t, rpc, "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness", rpc.NewInbox(), nil)
			exerciseRoleMarks(t, roleMarksRig{
				storage: storage, rpc: rpc, probe: probe,
				fanout: fanoutSide, marks: connectStatic(t, s.url, sides["KV_envoy_session_marks"]),
				fanoutStream: stores["KV_envoy_fanout"], marksStream: stores["KV_envoy_session_marks"], notifications: stores["ENVOY_NOTIFICATIONS"],
				imported: step != natslayout.StepNone,
			}, record)
			mailboxSide := connectStatic(t, s.url, sides["ENVOY_MAILBOXES"])
			deleted := storeOn(t, mailboxSide.Conn, "notifications.envoy.mailbox.role.INFRA.deleted", "delete-value")
			deleteBody, err := json.Marshal(map[string]uint64{"seq": deleted})
			require.NoError(t, err)
			request("$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES", deleteBody)
			if step != natslayout.StepNone {
				requireNoRespondersTo(t, servingProbe.Conn, "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES", nil)
			}
			_, err = stores["ENVOY_MAILBOXES"].GetMsg(rigContext(t), deleted)
			require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
			for _, stream := range []string{"KV_envoy_role_leases", "KV_envoy_role_succession"} {
				config := jetstream.ConsumerConfig{Name: "role_markers_oracle", AckPolicy: jetstream.AckNonePolicy}
				body, err := json.Marshal(map[string]any{"stream_name": stream, "config": config})
				require.NoError(t, err)
				for _, row := range []struct {
					subject string
					body    []byte
				}{
					{"$JS.API.CONSUMER.CREATE." + stream + ".role_markers_oracle", body},
					{"$JS.API.CONSUMER.INFO." + stream + ".role_markers_oracle", nil},
				} {
					answer := request(row.subject, row.body)
					var info jetstream.ConsumerInfo
					require.NoError(t, json.Unmarshal(answer.Data, &info))
					require.Equal(t, stream, info.Stream)
					require.Equal(t, "role_markers_oracle", info.Name)
				}
				inbox := storage.NewInbox()
				pull, err := storage.SubscribeSync(inbox)
				require.NoError(t, err)
				next := "$JS.API.CONSUMER.MSG.NEXT." + stream + ".role_markers_oracle"
				require.NoError(t, storage.PublishRequest(next, inbox, []byte(`{"batch":2,"no_wait":true}`)))
				first, err := pull.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				require.Equal(t, "role-value", string(first.Data))
				second, err := pull.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				require.Equal(t, "guard-value", string(second.Data))
				record(reviewed.OperationRequest, next, true)
				request("$JS.API.CONSUMER.DELETE."+stream+".role_markers_oracle", nil)
				_, err = rigJetStream(t, connectStatic(t, s.url, sides[stream]).Conn).Consumer(rigContext(t), stream, "role_markers_oracle")
				require.ErrorIs(t, err, jetstream.ErrConsumerNotFound)
				purge := []byte(`{"filter":"$KV.` + strings.TrimPrefix(stream, "KV_") + `.guard"}`)
				request("$JS.API.STREAM.PURGE."+stream, purge)
				_, err = stores[stream].GetLastMsgForSubject(rigContext(t), "$KV."+strings.TrimPrefix(stream, "KV_")+".guard")
				require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
				retained, err := stores[stream].GetMsg(rigContext(t), 1)
				require.NoError(t, err)
				require.Equal(t, []byte("role-value"), retained.Data)
				if step != natslayout.StepNone {
					requireNoRespondersTo(t, servingProbe.Conn, "$JS.API.CONSUMER.CREATE."+stream+".rogue", body)
				}
			}
			var operations []reviewed.SupportedOperation
			for _, operation := range reviewed.SupportedOperations() {
				if operation.Kind == natsgrant.KindRoleStorage && operation.AppliesTo(string(step)) && (operation.Crosses || step != natslayout.StepNone) {
					operations = append(operations, operation)
				}
			}
			require.ElementsMatch(t, operations, exercised, "every reviewed role-storage operation needs real-store coverage")
		})
	}
}

type roleMarksRig struct {
	storage, rpc, probe, fanout, marks       *rigClient
	fanoutStream, marksStream, notifications jetstream.Stream
	imported                                 bool
}

func roleGraphAnswers(t *testing.T, conn *natsgo.Conn, subject string, body []byte, n int) []*natsgo.Msg {
	t.Helper()
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { require.NoError(t, replies.Unsubscribe()) }()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	answers := make([]*natsgo.Msg, 0, n)
	for range n {
		msg, err := replies.NextMsgWithContext(rigContext(t))
		require.NoError(t, err, "answer %d of %d to %s", len(answers)+1, n, subject)
		answers = append(answers, msg)
	}
	return answers
}

func exerciseRoleMarks(t *testing.T, r roleMarksRig, record func(operation, subject string, crosses bool)) {
	t.Helper()
	const (
		durableName = "envoy-roles-envoy_session_marks"
		reconciled  = "$KV.envoy_fanout.marks-reconciled"
		fence       = "$KV.envoy_session_marks.roles-fence"
	)
	keys := []string{"$KV.envoy_session_marks.mark.ses_a", "$KV.envoy_session_marks.mark.ses_b"}
	bodies := []string{"value of " + keys[0], "value of " + keys[1]}
	for i, key := range keys {
		storeOn(t, r.marks.Conn, key, bodies[i])
	}
	storeOn(t, r.fanout.Conn, reconciled, "reconciled")
	storeOn(t, r.fanout.Conn, "$KV.envoy_fanout.wake-key", "secret")
	durable, err := rigJetStream(t, r.marks.Conn).CreateConsumer(rigContext(t), "KV_envoy_session_marks", jetstream.ConsumerConfig{
		Durable: durableName, FilterSubject: "$KV.envoy_session_marks.mark.>", AckPolicy: jetstream.AckNonePolicy,
	})
	require.NoError(t, err)

	requireStored(t, r.storage.Conn, r.marksStream, fence)
	record(reviewed.OperationKVPut, fence, true)

	get := "$JS.API.DIRECT.GET.KV_envoy_fanout." + reconciled
	answer := requireAPIAnswer(t, r.storage.Conn, get, nil)
	require.Equal(t, reconciled, answer.Header.Get("Nats-Subject"))
	require.Equal(t, "reconciled", string(answer.Data))
	record(reviewed.OperationRequest, get, true)

	multi := "$JS.API.DIRECT.GET.KV_envoy_session_marks"
	body, err := json.Marshal(map[string][]string{"multi_last": keys})
	require.NoError(t, err)
	page := roleGraphAnswers(t, r.storage.Conn, multi, body, 3)
	for i, msg := range page[:2] {
		require.Equal(t, keys[i], msg.Header.Get("Nats-Subject"))
		require.Equal(t, bodies[i], string(msg.Data))
	}
	require.Equal(t, "204", page[2].Header.Get("Status"))
	record(reviewed.OperationRequest, multi, true)

	inspect := "$JS.API.CONSUMER.INFO.KV_envoy_session_marks." + durableName
	var info jetstream.ConsumerInfo
	require.NoError(t, json.Unmarshal(requireAPIAnswer(t, r.storage.Conn, inspect, nil).Data, &info))
	require.Equal(t, durableName, info.Name)
	require.EqualValues(t, 2, info.NumPending)
	record(reviewed.OperationRequest, inspect, true)

	next := "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks." + durableName
	for i, msg := range roleGraphAnswers(t, r.storage.Conn, next, []byte(`{"batch":2,"no_wait":true}`), 2) {
		require.Equal(t, bodies[i], string(msg.Data))
	}
	record(reviewed.OperationRequest, next, true)

	type state struct {
		marks, messages, fanout, notifications, delivered uint64
		consumers                                         int
	}
	read := func() state {
		marks, err := r.marksStream.Info(rigContext(t))
		require.NoError(t, err)
		fanout, err := r.fanoutStream.Info(rigContext(t))
		require.NoError(t, err)
		notifications, err := r.notifications.Info(rigContext(t))
		require.NoError(t, err)
		position, err := durable.Info(rigContext(t))
		require.NoError(t, err)
		return state{marks.State.LastSeq, marks.State.Msgs, fanout.State.LastSeq, notifications.State.LastSeq, position.Delivered.Consumer, marks.State.Consumers}
	}
	before := read()
	require.EqualValues(t, 2, before.delivered)
	for _, subject := range []string{fence, get, multi, inspect, next} {
		requireRefusedPublish(t, r.rpc, subject, r.rpc.NewInbox(), []byte("rpc"))
	}
	rogue := []byte(`{"stream_name":"KV_envoy_session_marks","config":{"name":"rogue","ack_policy":"none"}}`)
	for _, row := range []struct {
		subject string
		body    []byte
	}{
		{"$JS.API.STREAM.INFO.KV_envoy_fanout", nil},
		{"$JS.API.STREAM.MSG.GET.KV_envoy_fanout", []byte(`{"last_by_subj":"` + reconciled + `"}`)},
		{"$JS.API.DIRECT.GET.KV_envoy_fanout", []byte(`{"last_by_subj":"` + reconciled + `"}`)},
		{"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key", nil},
		{reconciled, []byte("forged")},
		{"$KV.envoy_session_marks.mark.ses_a", []byte("forged")},
		{"$KV.envoy_session_marks.reconcile-gen", []byte("forged")},
		{"$JS.API.CONSUMER.CREATE.KV_envoy_session_marks.rogue", rogue},
		{"$JS.API.CONSUMER.RESET.KV_envoy_session_marks." + durableName, []byte(`{"seq":1}`)},
		{"$JS.API.CONSUMER.DELETE.KV_envoy_session_marks." + durableName, nil},
		{"$JS.ACK.KV_envoy_session_marks." + durableName + ".1.1.1.1.0", []byte("+ACK")},
		{"$JS.API.STREAM.INFO.KV_envoy_session_ends", nil},
		{"$JS.API.STREAM.MSG.GET.KV_envoy_session_ends", []byte(`{"seq":1}`)},
		{"notifications.envoy.ownerwake.owner.extra", []byte("forged")},
	} {
		requireRefusedPublish(t, r.storage, row.subject, r.storage.NewInbox(), row.body)
		if r.imported {
			requireNoRespondersTo(t, r.probe.Conn, row.subject, row.body)
		}
	}
	require.Equal(t, before, read(), "a refused marks call changed a store")
}

func TestRoleGraphOwnerWakeCrossesFromROLEAlone(t *testing.T) {
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, "ENVOY_NOTIFICATIONS")
			storageUser := roleGraphUser("role-storage", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}), natsgrant.RoleStorage())
			added = append(added, storageUser)
			var others []*rigStatic
			for _, account := range l.Accounts {
				if account.JetStream == nil && account.Name != natslayout.RoleAccount && account.Name != natslayout.FanoutAccount {
					others = append(others, everythingIn(account.Name))
				}
			}
			s := startRigServer(t, "role-owner-wake-graph", "", withStatic(t, roleGraphText(t, h, l), append(added, others...)...))
			stream := createIn(t, connectStatic(t, s.url, sides["ENVOY_NOTIFICATIONS"]).Conn, "ENVOY_NOTIFICATIONS", "notifications.envoy.ownerwake.>")
			storage := roleGraphConnect(t, s, storageUser, natsgrant.RoleStorageInbox)
			requireStored(t, storage.Conn, stream, "notifications.envoy.ownerwake.owner")
			for _, u := range others {
				t.Run(u.account, func(t *testing.T) {
					requireNotStored(t, static(t, s.url, u.name, u.seed).Conn, stream, "notifications.envoy.ownerwake.owner")
				})
			}
			require.Empty(t, storage.errs.String())
		})
	}
}

func storedWake(t *testing.T, stream jetstream.Stream, conn *natsgo.Conn, subject string) []byte {
	t.Helper()
	seq := storeOn(t, conn, subject, "shared-wake")
	msg, err := stream.GetMsg(rigContext(t), seq)
	require.NoError(t, err)
	require.Equal(t, subject, msg.Subject)
	return msg.Data
}

func TestRoleGraphSharedWakeCrossing(t *testing.T) {
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, "ENVOY_NOTIFICATIONS")
			storageUser := roleGraphUser("role-storage", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleStorage, User: natscred.RoleStorageUser}), natsgrant.RoleStorage())
			roleProbeUser := roleGraphUser("role-wake-probe", natslayout.RoleAccount, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.wake-role.>"}})
			servingProbeUser := roleGraphUser("serving-wake-probe", natslayout.ServingAccount, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.wake-serving.>"}})
			fanoutProbeUser := roleGraphUser("fanout-wake-probe", natslayout.FanoutAccount, natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX_envoy.wake-fanout.>"}})
			added = append(added, storageUser, roleProbeUser, servingProbeUser, fanoutProbeUser)
			s := startRigServer(t, "role-wake-graph", "", withStatic(t, roleGraphText(t, h, l), added...))
			side := connectStatic(t, s.url, sides["ENVOY_NOTIFICATIONS"])
			stream := createIn(t, side.Conn, "ENVOY_NOTIFICATIONS", "notifications.legion.wake", "notifications.legion.*.wake", "private.*.notifications.legion.*.wake")
			storage := roleGraphConnect(t, s, storageUser, natsgrant.RoleStorageInbox)
			roleProbe := roleGraphConnect(t, s, roleProbeUser, "_INBOX_envoy.wake-role")
			servingProbe := roleGraphConnect(t, s, servingProbeUser, "_INBOX_envoy.wake-serving")
			fanoutProbe := roleGraphConnect(t, s, fanoutProbeUser, "_INBOX_envoy.wake-fanout")
			require.Equal(t, []byte("shared-wake"), storedWake(t, stream, storage.Conn, "notifications.legion.wake"))
			for _, subject := range []string{"notifications.legion.INFRA.wake", "private.INFRA.notifications.legion.INFRA.wake"} {
				requireNoRespondersTo(t, roleProbe.Conn, subject, []byte("project-wake-forbidden"))
			}
			requireNoRespondersTo(t, servingProbe.Conn, "notifications.legion.wake", []byte("serving-wake-forbidden"))
			requireNoRespondersTo(t, fanoutProbe.Conn, "notifications.legion.wake", []byte("fanout-wake-forbidden"))
			require.Empty(t, storage.errs.String())
		})
	}
}

func TestRoleGraphListenerClaimReleaseAcrossRenderedAccounts(t *testing.T) {
	const machine = "listener.a"
	contextID := strings.Repeat("a", 64)
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			edgeGrant, err := natsgrant.Edge(machine, []string{"PRIV"})
			require.NoError(t, err)
			rpcUser := roleGraphUser("role-rpc", l.Place(natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}), natsgrant.RoleRPC())
			rows := []struct {
				name, inbox string
				user        *rigStatic
				allowed     bool
			}{
				{"listener", "_INBOX", roleGraphUser("claim-listener", natslayout.ClientsAccount, natsgrant.Listener(machine)), true},
				{"listener-host", "_INBOX", roleGraphUser("claim-listener-host", natslayout.ClientsAccount, natsgrant.ListenerHost(machine)), true},
				{"webhook-listener", "_INBOX", roleGraphUser("claim-webhook", natslayout.ClientsAccount, natsgrant.WebhookListener(machine)), true},
				{"webhook-listener-host", "_INBOX", roleGraphUser("claim-webhook-host", natslayout.ClientsAccount, natsgrant.WebhookListenerHost(machine)), true},
				{"edge", natsgrant.EdgeInboxPrefix(machine), roleGraphUser("claim-edge", natslayout.ClientsAccount, edgeGrant), true},
				{"host", "_INBOX", roleGraphUser("claim-host", natslayout.ClientsAccount, natsgrant.Host(machine)), false},
				{"dispatch", "_INBOX", roleGraphUser("claim-dispatch", natslayout.ClientsAccount, natsgrant.Dispatch(machine)), false},
			}
			added := []*rigStatic{rpcUser}
			for _, row := range rows {
				added = append(added, row.user)
			}
			s := startRigServer(t, "role-claim-release-graph", "", withStatic(t, roleGraphText(t, h, l), added...))
			rpc := roleGraphConnect(t, s, rpcUser, natsgrant.RoleRPCInbox)
			seen := make(chan string, 16)
			for _, verb := range []string{"claim", "release"} {
				_, err := rpc.Subscribe("envoy.roles.v1."+verb+".listener.*.*", func(msg *natsgo.Msg) {
					require.True(t, strings.HasPrefix(msg.Reply, "_R_."), "%s", msg.Reply)
					require.NoError(t, msg.Respond([]byte(msg.Subject)))
					seen <- msg.Subject
				})
				require.NoError(t, err)
			}
			require.NoError(t, rpc.Flush())
			require.Empty(t, rpc.errs.String())
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					c := roleGraphConnect(t, s, row.user, row.inbox)
					for _, verb := range []string{"claim", "release"} {
						own := "envoy.roles.v1." + verb + ".listener.listener%2Ea." + contextID
						if row.allowed {
							answer, err := c.RequestWithContext(rigContext(t), own, nil)
							require.NoError(t, err, own)
							require.Equal(t, own, string(answer.Data))
							require.Equal(t, own, <-seen)
						} else {
							requireRefusedPublish(t, c, own, c.NewInbox(), nil)
						}
						wrong := "envoy.roles.v1." + verb + ".listener.other." + contextID
						requireRefusedPublish(t, c, wrong, c.NewInbox(), nil)
					}
				})
			}
			require.Empty(t, rpc.errs.String())
		})
	}
}

func TestRoleGraphStaticUserExecuteReplyDenies(t *testing.T) {
	const (
		executeSubject = "envoy.roles.v1.execute"
		replyPrefix    = "_INBOX_envoy.role-storage.service.>"
	)
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			pubAllow := []string{">"}
			var basePublishDeny []string
			if step == natslayout.StepFirstHold {
				basePublishDeny = append(core.RequiredDenySubjects(), natsgrant.RoleLeaseKeys()...)
			} else {
				pubAllow = []string{"envoy.roles.>", "_INBOX_envoy.>", "example.>"}
			}
			seed, key := testnats.User(t)
			makeAuth := func(pubDeny, subDeny []string) core.Authorization {
				a := h.auth
				a.Users = append(append([]core.User(nil), h.auth.Users...), core.User{
					Name:      "example-broad-static",
					NKey:      key,
					HasSeed:   true,
					Kind:      core.KindPermissions,
					Publish:   &core.Rules{Allow: pubAllow, Deny: pubDeny},
					Subscribe: &core.Rules{Allow: []string{">"}, Deny: subDeny},
				})
				return a
			}
			for _, missing := range []struct {
				name             string
				pubDeny, subDeny []string
			}{
				{"missing-pub-execute", append(append([]string(nil), basePublishDeny...), replyPrefix), []string{executeSubject, replyPrefix}},
				{"missing-pub-reply", append(append([]string(nil), basePublishDeny...), executeSubject), []string{executeSubject, replyPrefix}},
				{"missing-sub-execute", append(append([]string(nil), basePublishDeny...), executeSubject, replyPrefix), []string{replyPrefix}},
				{"missing-sub-reply", append(append([]string(nil), basePublishDeny...), executeSubject, replyPrefix), []string{executeSubject}},
			} {
				t.Run(missing.name, func(t *testing.T) {
					_, err := core.RenderLayout(makeAuth(missing.pubDeny, missing.subDeny), l)
					require.Error(t, err)
					require.ErrorContains(t, err, "role-execute-grant")
				})
			}
			fullPubDeny := append(append([]string(nil), basePublishDeny...), executeSubject, replyPrefix)
			fullSubDeny := []string{executeSubject, replyPrefix}
			text, err := core.RenderLayout(makeAuth(fullPubDeny, fullSubDeny), l)
			require.NoError(t, err)
			s := startRigServer(t, "role-static-deny-graph", "", text)
			broad := static(t, s.url, "example-broad-static", seed, natsgo.CustomInboxPrefix("_INBOX"))
			requireRefusedPublish(t, broad, executeSubject, "", []byte("forbidden"))
			requireRefusedPublish(t, broad, "_INBOX_envoy.role-storage.service.probe", "", []byte("forbidden"))
			for _, subSubject := range []string{executeSubject, "_INBOX_envoy.role-storage.service.probe"} {
				before := broad.LastError()
				sub, err := broad.SubscribeSync(subSubject)
				require.NoError(t, err)
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				requireNewViolation(t, broad, before, "Subscription", subSubject)
			}
			okSub, err := broad.SubscribeSync("example.allowed.probe")
			require.NoError(t, err)
			t.Cleanup(func() { _ = okSub.Unsubscribe() })
			require.NoError(t, broad.Flush())
			require.NoError(t, broad.Publish("example.allowed.probe", []byte("ok")))
			msg, err := okSub.NextMsgWithContext(rigContext(t))
			require.NoError(t, err)
			require.Equal(t, "ok", string(msg.Data))
		})
	}
}
