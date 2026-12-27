//go:build aws_scenario

package aws_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	roleServiceName  = rendering.RoleServiceContainerName
	listenerEntry    = "webhook-listener/" + scenarioMachine
	dispatchEntry    = "dispatch/" + scenarioMachine
	roleServiceEntry = "role-service/" + roleServiceRoleArn
	strangerRoleArn  = "arn:aws:iam::000000000000:role/envoy/example-stranger"
	hiddenProject    = "HIDDEN"
)

// TestAwsRenderedRoleSend runs, under Docker beside PostgreSQL, the containers that envoy-infra render prints for the
// AWS components, and sends role messages through them as sessions and Dispatch do.
// scripts/e2e/docs/aws-rendered-role-send.md says what each case holds and where the run differs from ECS.
func TestAwsRenderedRoleSend(t *testing.T) {
	testbridge.RequireReaperOff(t)
	envoyImage, natsImage, postgresImage := scenarioImages(t)
	r := newScenarioRig(t, envoyImage, natsImage)
	defer func() {
		if t.Failed() && !r.broughtUp {
			r.describe(t)
		}
	}()

	brokerChildren, err := runDefaultBroker(t, natsBrokerArgs())
	require.NoError(t, err)
	r.brokerDatabase = onHost(t, renderedTaskOf(t, brokerChildren, "agent-secrets-broker-task").env(brokerName)["BROKER_DATABASE_URL"], scenarioPGHost)
	r.startPostgres(t, postgresImage)
	r.bootstrap(t, containerDefinitions(t, brokerChildren, "agent-secrets-db-bootstrap-task")[0])
	r.setPasswords(t)
	r.sts = r.startFakeSTS(t, scenarioSTSHost)
	r.startSessionIssuer(t)
	r.startSetup(t, scenarioHubStore)
	r.broughtUp = true
	r.reportStopped(t)
	sender, dispatch := r.newSession(t, "ses-aws-sender"), r.dispatchCaller()
	short := r.mint(t, r.sts, roleServiceRoleArn, scenarioAudience, time.Minute)
	require.True(t, r.admits(t, roleServiceOptions(short)...), "the hub admits the token of a minute that aws-identity presents once it has ended")

	r.run(t, "live-holder", func(t *testing.T) {
		holder, other := r.newHolder(t, "ses-aws-holder"), r.newHolder(t, "ses-aws-other")
		holder.claim(t, "live-role")
		other.claim(t, "other-role")
		m := r.message(t, "live-role")
		answer := sender.send(t, m)
		require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome)
		require.NotNil(t, answer.Holder)
		require.Equal(t, "ses-aws-holder", answer.Holder.Session)
		holder.requireOnce(t, sender, "live-role", m.text())
		other.requireOnce(t, sender, "other-role")
	})

	r.run(t, "no-holder", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			caller *roleCaller
			m      roleMessage
		}{
			{"message", &sender.roleCaller, r.message(t, "waits-message")},
			{"comment", dispatch, r.message(t, "waits-comment").comment()},
			{"event", dispatch, r.message(t, "waits-event").event()},
		} {
			require.Equal(t, native.RoleSendOutcomeStored, row.caller.send(t, row.m).Outcome, row.name)
			next := r.newHolder(t, "ses-aws-next-"+row.name)
			require.Equal(t, 1, r.copies(t, row.m, next.session.identity), "%s: it waits, and a session that does not hold the role has no copy", row.name)
			next.claim(t, row.m.role)
			next.requireOnce(t, sender, row.m.role, row.m.text())
		}
	})

	r.run(t, "same-id", func(t *testing.T) {
		waiting := r.message(t, "same-id")
		first, second := sender.send(t, waiting), sender.send(t, waiting)
		require.Equal(t, native.RoleSendOutcomeStored, first.Outcome)
		require.Equal(t, [2]string{first.Outcome, first.EventID}, [2]string{second.Outcome, second.EventID})
		require.Equal(t, 1, r.copies(t, waiting))
		require.Equal(t, native.RoleSendOutcomeStored, sender.send(t, r.message(t, "same-id")).Outcome)
		require.Equal(t, 2, r.copies(t, waiting), "another id is another message")

		holder := r.newHolder(t, "ses-aws-same-id")
		holder.claim(t, "same-id-held")
		m := r.message(t, "same-id-held")
		first, second = sender.send(t, m), sender.send(t, m)
		require.Equal(t, native.RoleSendOutcomeDelivered, first.Outcome)
		require.Equal(t, [2]string{first.Outcome, first.EventID}, [2]string{second.Outcome, second.EventID})
		require.Equal(t, 1, r.copies(t, m, holder.session.identity))
		holder.requireOnce(t, sender, m.role, m.text())
	})

	r.run(t, "both-routes", func(t *testing.T) {
		through := func(caller *roleCaller) func(*testing.T, roleMessage) string {
			return func(t *testing.T, m roleMessage) string {
				answer := caller.send(t, m)
				require.Equal(t, native.RoleSendOutcomeStored, answer.Outcome)
				return answer.EventID
			}
		}
		route := func(caller *roleCaller) func(*testing.T, roleMessage) string {
			return func(t *testing.T, m roleMessage) string { return r.publish(t, caller, m) }
		}
		for _, row := range []struct {
			name          string
			m             func(roleMessage) roleMessage
			first, second func(*testing.T, roleMessage) string
		}{
			{"message-route-first", roleMessage.itself, route(&sender.roleCaller), through(&sender.roleCaller)},
			{"message-service-first", roleMessage.itself, through(&sender.roleCaller), route(&sender.roleCaller)},
			{"comment", roleMessage.comment, route(dispatch), through(dispatch)},
			{"event", roleMessage.event, func(t *testing.T, m roleMessage) string { return r.keepAsDispatch(t, dispatch, m) }, through(dispatch)},
		} {
			m := row.m(r.message(t, row.name))
			stored := row.first(t, m)
			require.Equal(t, 1, r.copies(t, m), row.name)
			require.NotEmpty(t, stored, row.name)
			require.Equal(t, stored, row.second(t, m), "%s: the second answer names the stored message", row.name)
			require.Equal(t, 1, r.copies(t, m), "%s: the same id on the other route stores nothing", row.name)
			row.second(t, row.m(r.message(t, row.name)))
			require.Equal(t, 2, r.copies(t, m), "%s: another id is another message", row.name)
		}
	})

	r.run(t, "no-listener", func(t *testing.T) {
		r.stopTask(t, r.listener)
		m := r.message(t, "no-listener")
		began := time.Now()
		answer := sender.send(t, m)
		require.Equal(t, native.RoleSendOutcomeUnavailable, answer.Outcome)
		require.Empty(t, answer.Reason, "no listener took it, so it is stored nowhere")
		require.Less(t, time.Since(began), native.RolePassWait, "the service waits for no answer where no listener is subscribed")
		require.Zero(t, r.copies(t, m))
		r.startListener(t, "")
		r.awaitStored(t, sender, m)
	})

	r.run(t, "private-project", func(t *testing.T) {
		r.awaitHealthy(t, r.dispatch, dispatchName, 3*time.Minute)
		r.superuserSQL(t, "dispatch", "INSERT INTO projects(key,name,default_assignee,visibility) VALUES"+
			" ('"+scenarioProject+"','named by the token','proof@example.com','private'),"+
			" ('"+hiddenProject+"','not named','proof@example.com','private'), ('OPEN','not named','proof@example.com','public')")
		to := func(project string) roleMessage { return r.messageTo(t, project, "private-role") }
		answer := within(t, 2*time.Minute, "the listener holding the private projects Dispatch lists", func() (native.RoleSendAnswer, bool) {
			answer := sender.send(t, to(hiddenProject))
			return answer, answer.Outcome == native.RoleSendOutcomeRefused
		})
		require.Equal(t, native.RoleSendRefusalForbiddenCaller, answer.Reason)
		hidden := to(hiddenProject)
		held := r.copies(t, hidden)
		require.Equal(t, native.RoleSendOutcomeRefused, sender.send(t, hidden).Outcome)
		require.Equal(t, held, r.copies(t, hidden), "a refused send stores nothing")
		require.Equal(t, native.RoleSendOutcomeStored, dispatch.send(t, to(hiddenProject).comment()).Outcome, "Dispatch sends to every project")
		require.Equal(t, held+1, r.copies(t, hidden))
		for _, project := range []string{scenarioProject, "OPEN"} {
			m := to(project)
			require.Equal(t, native.RoleSendOutcomeStored, sender.send(t, m).Outcome, "a private project that the token names, and a public one that it does not: %s", project)
			require.Equal(t, 1, r.copies(t, m), project)
		}
	})

	r.run(t, "forged-hand-over", func(t *testing.T) { r.forgedHandOver(t, sender, dispatch) })

	r.run(t, "running-hub", func(t *testing.T) {
		code, written := execIn(t, r.hub, nil, "cat", scenarioHubConfig)
		require.Zero(t, code, written)
		require.Equal(t, rendered(t, "nats-config", "--authorization-file", r.authorization), written,
			"the hub runs the configuration envoy-infra render nats-config prints for its authorization")
		require.True(t, r.syncsEveryWrite(t, r.hub), "the running hub's /varz reports JetStream's sync on every write")
		plain := r.start(t, "plain-hub", testcontainers.ContainerRequest{Image: natsImage, Cmd: append([]string{"nats-server"}, envoyaws.DefaultNatsServerArgs...)})
		defer r.terminate(t, plain)
		require.False(t, r.syncsEveryWrite(t, plain), "a hub without the rendered configuration does not")
	})

	r.run(t, "aws-identity", func(t *testing.T) {
		for _, s := range r.services() {
			r.awaitAdmitted(t, s.task, s.name, s.entry, time.Time{}, 3*time.Minute)
		}
		stranger := r.startFakeSTS(t, "other-sts")
		right := r.mint(t, r.sts, roleServiceRoleArn, scenarioAudience, 5*time.Minute)
		require.True(t, r.admits(t, roleServiceOptions(right)...), "the right token")
		require.False(t, r.admits(t), "no credential")
		for what, token := range map[string]string{
			"another issuer":                r.mint(t, stranger, roleServiceRoleArn, scenarioAudience, 5*time.Minute),
			"another audience":              r.mint(t, r.sts, roleServiceRoleArn, "another-audience", 5*time.Minute),
			"a role that no setting names":  r.mint(t, r.sts, strangerRoleArn, scenarioAudience, 5*time.Minute),
			"the role of another service":   r.token(t, r.listener),
			"a signature that does not fit": right[:len(right)-8] + strings.Repeat("A", 8),
		} {
			require.False(t, r.admits(t, roleServiceOptions(token)...), what)
		}
		within(t, 3*time.Minute, "the hub refusing a token past its end", func() (bool, bool) {
			admitted := r.admits(t, roleServiceOptions(short)...)
			return admitted, !admitted
		})
		require.True(t, time.Now().After(claimTime(t, tokenClaims(t, short), "exp")), "the token was refused before it ended")
	})

	r.run(t, "aws-webhook", func(t *testing.T) {
		subject, status := r.deliverWebhook(t, 1)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, 1, r.stored(t, subject))

		r.stopTask(t, r.listener)
		r.stopTask(t, r.broker)
		r.startBroker(t, "listener/"+scenarioMachine)
		r.startListener(t, "")
		r.awaitAdmitted(t, r.listener, rendering.ListenerContainerName, "listener/"+scenarioMachine, time.Time{}, 3*time.Minute)
		subject, status = r.deliverWebhook(t, 2)
		require.GreaterOrEqual(t, status, http.StatusInternalServerError, "a listener signed in as one without webhooks answers GitHub that it stored nothing")
		require.Zero(t, r.stored(t, subject))

		r.stopTask(t, r.listener)
		r.stopTask(t, r.broker)
		r.startBroker(t, listenerEntry)
		r.startListener(t, "")
		subject, status = r.deliverWebhook(t, 3)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, 1, r.stored(t, subject))
	})

	r.run(t, "container-restart", func(t *testing.T) {
		outlives := func(store string) (roleMessage, bool) {
			m := r.message(t, "restart-role")
			r.awaitStored(t, sender, m)
			server := r.serverID(t)
			r.removeSetup(t)
			r.startSetup(t, store)
			require.NotEqual(t, server, r.serverID(t), "another hub runs")
			r.awaitStored(t, sender, r.message(t, "after-restart"))
			return m, r.copies(t, m) == 1
		}
		m, kept := outlives(scenarioHubStore)
		require.True(t, kept, "the message that waited is in the hub's volume")
		holder := r.newHolder(t, "ses-aws-restart")
		holder.claim(t, m.role)
		holder.requireOnce(t, sender, m.role, m.text())

		r.removeSetup(t)
		r.startSetup(t, scenarioOtherStore)
		_, kept = outlives(scenarioOtherStore)
		require.False(t, kept, "a hub whose store is outside its volume keeps no message once its container is made again")
		r.removeSetup(t)
		r.startSetup(t, scenarioHubStore)
	})

	r.run(t, "renewal", func(t *testing.T) {
		for _, task := range []*ecsTask{r.dispatch, r.listener, r.roleService} {
			r.stopTask(t, task)
		}
		r.startServices(t, scenarioLifetime)
		firstEnds := map[string]time.Time{}
		for _, s := range r.services() {
			claims := tokenClaims(t, r.token(t, s.task))
			issued, ends := claimTime(t, claims, "iat"), claimTime(t, claims, "exp")
			require.Equal(t, time.Minute, ends.Sub(issued), "%s's writer asked the fake STS for a token of %s", s.name, scenarioLifetime)
			firstEnds[s.name] = ends
		}
		r.awaitStored(t, sender, r.message(t, "renewal-role"))
		for _, s := range r.services() {
			ended := firstEnds[s.name]
			r.awaitAdmitted(t, s.task, s.name, s.entry, ended, time.Until(ended)+2*time.Minute)
			require.True(t, claimTime(t, tokenClaims(t, r.token(t, s.task)), "exp").After(ended), "%s's writer replaced its first token", s.name)
		}
		within(t, 3*time.Minute, "Dispatch's /healthz reporting its publisher connected", func() (string, bool) {
			health := r.dispatchHealth(t, r.dispatch)
			return health, strings.Contains(health, `"nats":true`)
		})
		r.awaitHealthy(t, r.roleService, roleServiceName, 2*time.Minute)
		r.awaitStored(t, sender, r.message(t, "renewal-role"))
	})
}

type runningService struct {
	task        *ecsTask
	name, entry string
}

func (r *scenarioRig) services() []runningService {
	return []runningService{
		{r.listener, rendering.ListenerContainerName, listenerEntry},
		{r.dispatch, dispatchName, dispatchEntry},
		{r.roleService, roleServiceName, roleServiceEntry},
	}
}

func (r *scenarioRig) startSetup(t *testing.T, store string) {
	t.Helper()
	r.startHub(t, store)
	r.startBroker(t, listenerEntry)
	r.provision(t)
	r.startServices(t, "")
}

func (r *scenarioRig) removeSetup(t *testing.T) {
	t.Helper()
	for _, task := range []*ecsTask{r.dispatch, r.listener, r.roleService, r.broker} {
		r.stopTask(t, task)
	}
	r.terminate(t, r.hub)
}

func (r *scenarioRig) startBroker(t *testing.T, listener string) {
	t.Helper()
	r.broker = r.runTask(t, r.brokerTask(t, listener))
	r.awaitHealthy(t, r.broker, brokerName, 3*time.Minute)
}

func (r *scenarioRig) startListener(t *testing.T, lifetime string) {
	t.Helper()
	r.listener = r.runTask(t, r.listenerTask(t, lifetime))
	r.awaitHealthy(t, r.listener, rendering.ListenerContainerName, 3*time.Minute)
}

func (r *scenarioRig) startServices(t *testing.T, lifetime string) {
	t.Helper()
	r.roleService = r.runTask(t, r.roleServiceTask(t, lifetime))
	r.dispatch = r.runTask(t, r.dispatchTask(t, lifetime))
	r.startListener(t, lifetime)
	r.awaitHealthy(t, r.roleService, roleServiceName, 3*time.Minute)
}

func (r *scenarioRig) awaitStored(t *testing.T, sender *roleSession, m roleMessage) {
	t.Helper()
	within(t, time.Minute, "the setup storing "+m.envelope.DedupeKey, func() (native.RoleSendAnswer, bool) {
		answer := sender.send(t, m)
		return answer, answer.Outcome == native.RoleSendOutcomeStored
	})
}

func (r *scenarioRig) serverID(t *testing.T) string {
	t.Helper()
	var varz struct {
		ServerID string `json:"server_id"`
	}
	r.monitor(t, "/varz", &varz)
	require.NotEmpty(t, varz.ServerID)
	return varz.ServerID
}

func (r *scenarioRig) syncsEveryWrite(t *testing.T, hub testcontainers.Container) bool {
	t.Helper()
	var varz struct {
		JetStream struct {
			Config *struct {
				SyncAlways bool `json:"sync_always"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	text := within(t, time.Minute, "the hub's /varz", func() (string, bool) {
		code, out := execIn(t, hub, nil, "wget", "-qO-", "http://127.0.0.1:8222/varz")
		return out, code == 0
	})
	require.NoError(t, json.Unmarshal([]byte(text), &varz))
	require.NotNil(t, varz.JetStream.Config, text)
	return varz.JetStream.Config.SyncAlways
}

func (r *scenarioRig) forgedHandOver(t *testing.T, sender *roleSession, dispatch *roleCaller) {
	t.Helper()
	holder := r.newHolder(t, "ses-aws-forged")
	holder.claim(t, "forged-role")
	handOver := func(m roleMessage) []byte {
		request := dispatch.request(t, m)
		body, err := native.EncodeRolePassRequest(native.RolePassRequest{
			PublicationID: request.PublicationID, Envelope: request.Envelope, DeliveryMode: request.DeliveryMode,
			Caller: native.VerifiedDelegatedCaller{Kind: dispatch.kind, Identity: dispatch.identity, Scope: dispatch.scope},
		})
		require.NoError(t, err)
		return body
	}
	forged := r.message(t, "forged-role").comment()
	forge := func(c *nats.Conn) error {
		return c.PublishRequest(native.RolePassSubject, natsgrant.RoleServiceInbox+".forged", handOver(forged))
	}
	receive := func(c *nats.Conn) error {
		_, err := c.SubscribeSync(native.RolePassSubject)
		return err
	}
	receiveInTheQueue := func(c *nats.Conn) error {
		_, err := c.QueueSubscribeSync(native.RolePassSubject, native.RolePassQueue)
		return err
	}
	session, listener := sender.options(t), r.serviceOptions(t, r.listener)
	for _, row := range []struct {
		what    string
		options []nats.Option
		act     func(*nats.Conn) error
	}{
		{"a session forges a hand-over", session, forge},
		{"the listener forges a hand-over", listener, forge},
		{"Dispatch forges a hand-over", dispatch.options(t), forge},
		{"the buckets user forges a hand-over", r.bucketsUser(t), forge},
		{"a session receives hand-overs", session, receive},
		{"a session receives hand-overs in the listeners' queue", session, receiveInTheQueue},
		{"the listener receives hand-overs outside the queue", listener, receive},
	} {
		require.True(t, r.refuses(t, row.options, row.act), row.what)
	}
	require.Zero(t, r.copies(t, forged, holder.session.identity), "a refused hand-over stores nothing")
	require.False(t, r.refuses(t, listener, receiveInTheQueue), "the listener receives hand-overs in the queue")

	own := r.message(t, "forged-role").comment()
	reply, err := r.connect(t, roleServiceOptions(r.token(t, r.roleService))...).Request(native.RolePassSubject, handOver(own), native.RolePassWait)
	require.NoError(t, err, "the listener's answer to the same hand-over from the role service's own identity")
	passed, err := native.DecodeRolePassAnswer(reply.Data)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, passed.Status, string(passed.Body))
	holder.requireOnce(t, sender, "forged-role", own.text())
}
