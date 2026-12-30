package daemon

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func privateTokenHub(t *testing.T, subjects ...string) (*testnatscallout.Hub, jetstream.JetStream) {
	t.Helper()
	hub := testnatscallout.Start(t, tokenServices, readServiceToken)
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: subjects}); err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	return hub, js
}

func unexpectedTokenRefusals(refusals, project string) string {
	expected := regexp.MustCompile(regexp.QuoteMeta("$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-"+project+"-dispatch-server") + `([^A-Za-z0-9_-]|$)`)
	lines := slices.DeleteFunc(strings.Split(refusals, "\n"), func(line string) bool {
		return line == "" || expected.MatchString(line)
	})
	return strings.Join(lines, "\n")
}

type countedPositions struct {
	reader positionReader
	reads  atomic.Int64
}

func (c *countedPositions) DispatchPosition(ctx context.Context) (intake.DispatchConsumerPosition, error) {
	position, err := c.reader.DispatchPosition(ctx)
	c.reads.Add(1)
	return position, err
}

func TestAnAdmissionHoldOnTheServiceTokenEndsOnlyOnceTheStoredEventsAreApplied(t *testing.T) {
	t.Parallel()
	for _, form := range []struct{ name, prefix string }{{"stored in the public form", ""}, {"stored in the project's private form", "private.LEGION."}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			hub, admin := privateTokenHub(t, "notifications.>", "private.>")
			logged := &syncBuffer{}
			log := slog.New(slog.NewTextHandler(logged, nil))
			token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
			conn, err := natsauth.ConnectService([]string{hub.URL()}, tokenFile(t, token), natsauth.ServiceTokenFileKey, t.Name(),
				nats.Timeout(10*time.Second), natsauth.LogEvents(log), natsauth.ReconnectForever())
			if err != nil {
				t.Fatalf("connect the daemon through the auth service: %v\nthe auth service's log:\n%s", err, hub.ServiceLog())
			}
			t.Cleanup(conn.Close)
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open JetStream on the daemon's connection: %v", err)
			}
			var events shelvedEvents
			consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
				Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: time.Second, Logger: log,
				NakDelay: 10 * time.Millisecond, ReadDispatchEvent: events.Read,
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the held root's consumers"),
			})
			if err != nil {
				t.Fatalf("OpenConsumers with the daemon's token: %v", err)
			}

			const root = "LEGION-300"
			engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(record.NewStore(), engine, 1, "LEGION", log)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{
					Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: "held", Tree: root, Phase: phase.Admitted,
					Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
				})
			}); err != nil {
				t.Fatalf("seed the held root: %v", err)
			}
			repo := "acme/widgets"
			subject := form.prefix + "notifications.dispatch.issue.LEGION." + root + ".issue.updated"
			stored, err := admin.Publish(ctx, subject, events.shelve(t, retainedIssueEnvelope(t, root, 401, 2, "todo", map[string]string{"kind": "user", "id": "a-person"}, &repo)))
			if err != nil {
				t.Fatalf("publish the root's stored event: %v", err)
			}
			reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
				{Key: root, ResolvedRepo: repo, Title: "held", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
			}, int64(stored.Sequence), intake.DispatchConsumerPosition{})
			drainFixtureRank(t, pool, admission, &outboxDispatch{}, engine, admission)
			if !admission.Held() {
				t.Fatal("Held() = false over a record behind Dispatch, want it held")
			}

			entered, open := make(chan struct{}), make(chan struct{})
			var once, opened sync.Once
			release := func() { opened.Do(func() { close(open) }) }
			t.Cleanup(release)
			gated := applyFunc(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
				if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == root {
					once.Do(func() { close(entered) })
					select {
					case <-open:
					case <-ctx.Done():
						return intake.Result{}, ctx.Err()
					}
				}
				return engine.Apply(ctx, tx, fact)
			})
			run, cancel := context.WithCancel(ctx)
			consumed, polled := make(chan error, 1), make(chan struct{})
			go func() { consumed <- consumers.Run(run, gated, admission) }()
			positions := &countedPositions{reader: consumers}
			w := &workflowRuntime{pool: pool, admission: admission, handlers: []intake.Handler{gated, admission},
				dispatchProject: "LEGION", bootID: "test-boot", log: log, holdPollInterval: 20 * time.Millisecond, consumers: consumers}
			go func() { w.pollHoldReleaseWith(run, positions); close(polled) }()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the hold-release poll to return after its cancel", polled)
				if err := testwait.Receive(t, "the consumers' run to return after its cancel", consumed); err != nil {
					t.Errorf("Run: %v", err)
				}
			})
			applied := func() bool {
				var found bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = 'dispatch' and event_id = 'dispatch-401')`).Scan(&found); err != nil {
					t.Fatalf("read whether the stored event is applied: %v", err)
				}
				return found
			}

			reached := func() bool {
				select {
				case <-entered:
					return true
				default:
					return false
				}
			}
			testwait.Eventually(t, "the stored event reaching its handler, or the hold's end", func() bool { return reached() || !admission.Held() })
			if !reached() {
				t.Fatalf("the hold ended and the event stored on %s never reached the daemon", subject)
			}
			before := positions.reads.Load()
			testwait.Eventually(t, "five more reads of the consumer's position while the stored event waits for its handler", func() bool {
				return positions.reads.Load() >= before+5
			})
			if !admission.Held() || applied() {
				t.Fatalf("while the stored event waits for its handler, Held() = %t and applied = %t, want the hold kept and nothing applied", admission.Held(), applied())
			}
			if slotted := tickSlotted(t, pool); len(slotted) != 0 {
				t.Fatalf("slots while the stored event waits = %v, want none", slotted)
			}
			release()
			testwait.Eventually(t, "the hold's end once the stored event is applied", func() bool { return !admission.Held() })
			if !applied() {
				t.Fatal("the hold ended before the stored event was applied")
			}
			testwait.Eventually(t, "the root taking its slot after the hold", func() bool { return slices.Contains(tickSlotted(t, pool), root) })
			if refusals := unexpectedTokenRefusals(tokenPermissionRefusals(logged, hub), "LEGION"); refusals != "" {
				t.Errorf("the daemon's token was refused a permission beside the delete of the earlier consumer:\n%s", refusals)
			}
		})
	}
}

type wakeBridge struct {
	mu     sync.Mutex
	prefix string
	sent   map[string]int
}

func (b *wakeBridge) setPrefix(prefix string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prefix = prefix
}

func (b *wakeBridge) counts() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	counts := map[string]int{}
	for subject, n := range b.sent {
		counts[subject] = n
	}
	return counts
}

func bridgeWakes(t *testing.T, listenerURL string, hub jetstream.JetStream) *wakeBridge {
	t.Helper()
	bridge := &wakeBridge{sent: map[string]int{}}
	conn := testnats.Connect(t, listenerURL)
	subscription, err := conn.Subscribe("notifications.legion.wake", func(message *nats.Msg) {
		bridge.mu.Lock()
		subject := bridge.prefix + message.Subject
		bridge.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := hub.Publish(ctx, subject, message.Data); err != nil {
			t.Errorf("send the listener's wake report on %s: %v", subject, err)
			return
		}
		bridge.mu.Lock()
		bridge.sent[subject]++
		bridge.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("subscribe to the listener's wake reports: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Drain() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to the listener's wake reports: %v", err)
	}
	return bridge
}

func TestADaemonOnTheServiceTokenStartsAndTasksTheRolesOfItsProject(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name           string
		private        bool
		stored, stores []string
		closes         *keptCloses
	}{
		{"a public project", false, []string{"notifications.>", "private.>"}, nil, nil},
		{"a private project", true, []string{"notifications.>", "private.>"}, nil, nil},
		{"a project made private after its daemon started on a hub that stores no private subject", true, []string{"notifications.>"}, []string{"notifications.>", "private.>"}, nil},
		{"a private project whose outbox holds closes with comment ids past int4", true, []string{"notifications.>", "private.>"}, nil, &keptCloses{asked: map[int][]string{}}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			hub, admin := privateTokenHub(t, form.stored...)
			file := tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour)))
			var bridge *wakeBridge
			const messaged, commented = "messaged", "commented"
			implementer := []claim.Role{claim.RoleImplementer}
			rig := newIdleRigWith(t, idleRigOptions{parallelStarts: true, outboxSweep: idleRigTick,
				configure: func(cfg *config.Config) {
					cfg.NatsURLs = []string{hub.URL()}
					cfg.NatsDaemonServiceTokenFile = file
				},
				BeforeBoot: func(rig *idleWakeRig) {
					rig.js = admin
					rig.agents.natsURL = rig.natsURL
					bridge = bridgeWakes(t, rig.natsURL, admin)
					if form.closes != nil {
						rig.options.answerGitHub = form.closes.answer
						form.closes.seed(t, rig, rig.issue(messaged), rig.issue(commented))
					}
				},
			}, idleRigSeed{name: messaged, roles: implementer}, idleRigSeed{name: commented, roles: implementer})
			byMessage, byComment := rig.issue(messaged), rig.issue(commented)
			topic := "notifications.dispatch.issue." + rig.cfg.Project + "." + byComment.key + ".comment.created"
			rig.agents.setPlan(byComment.key, string(byComment.role), idleRigPlan{TakeTurn: true, Topics: []string{topic}})
			rig.launchIssues(rig.issues...)
			rig.awaitReleased(byMessage, byComment)
			if form.closes != nil {
				form.closes.requireParked(t, rig, "before the private events")
			}

			fresh := idleRigIssue{name: "fresh", key: rig.cfg.Project + "-" + strconv.Itoa(len(rig.issues)+1), role: claim.RoleArchitect, roles: []claim.Role{claim.RoleArchitect}}
			fresh.tree = fresh.key
			fresh.pod = sandbox.SandboxName(rig.token(fresh))
			rig.issues = append(rig.issues, fresh)

			if form.stores != nil {
				if _, err := admin.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: form.stores}); err != nil {
					t.Fatalf("make the stream store private subjects while the daemon runs: %v", err)
				}
			}
			prefix := ""
			if form.private {
				prefix = "private." + rig.cfg.Project + "."
			}
			bridge.setPrefix(prefix)
			sentBefore := bridge.counts()

			role := string(rig.token(byMessage))
			status, body := rig.listener.publish(map[string]any{
				"topic": notify.RoleTopicPrefix + role, "message": "a message to a stopped role",
				"source": "agent", "source_session": idleRigSender, "idempotency_key": "private-role-1",
			})
			idleRigKept(t, status, body, idleRigRoleLapsed)

			comment := map[string]any{
				"issue_key": byComment.key, "project": rig.cfg.Project, "seq": 7, "type": "comment.created",
				"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"payload": map[string]any{"id": "comment-1", "body": "a comment on a stopped role's issue"},
			}
			event, eventID := rig.board.storeNext(comment)
			rig.publish(prefix+topic, "dispatch", eventID, string(event))
			publishEnvelopeOn(t, workflowJetStream(t, rig.natsURL), topic, "dispatch", eventID, string(event))

			rig.board.place(fresh.key, "todo", "", true)
			rig.publishDispatch(prefix+"notifications.dispatch.issue."+rig.cfg.Project+"."+fresh.key+".issue.updated", map[string]any{
				"issue_key": fresh.key, "project": rig.cfg.Project, "seq": 1, "type": "issue.updated",
				"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"payload": map[string]any{
					"key": fresh.key, "status": "todo", "title": "A root a person starts", "parent": nil, "rank": "A",
					"labels": liveDispatchLabels(true), "last_seq": 1, "project": rig.cfg.Project, "resolved_repo": liveRepo,
				},
			})

			started := func(issue idleRigIssue, registrations int) bool {
				return rig.agents.role(issue.key, string(issue.role)).Registered >= registrations
			}
			tasked := func(issue idleRigIssue, words ...string) bool {
				return slices.ContainsFunc(rig.agents.prompts(issue.key, string(issue.role)), func(prompt idleRigMessage) bool {
					return !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(prompt.Text, word) })
				})
			}
			wants := []struct {
				what  string
				holds func() bool
			}{
				{"a message to its role starts a stopped agent, and its task says that a message came to its role", func() bool {
					return started(byMessage, 2) && tasked(byMessage, "The wake is a message somebody published to your role topic ("+role+")")
				}},
				{"a comment on its issue starts a stopped agent, and its task names the topic", func() bool {
					return started(byComment, 2) && tasked(byComment, "The wake is a message published on a topic your session follows", topic)
				}},
				{"a person's todo starts the root's architect, and its task names the root", func() bool {
					return started(fresh, 1) && tasked(fresh, fresh.key)
				}},
			}
			testwait.Holds(90*time.Second, idleRigPoll, func() bool {
				return !slices.ContainsFunc(wants, func(want struct {
					what  string
					holds func() bool
				}) bool {
					return !want.holds()
				})
			})
			for _, want := range wants {
				if want.holds() {
					t.Logf("shown: %s", want.what)
				} else {
					t.Errorf("not within 90 s: %s", want.what)
				}
			}
			worker, listened := notify.WorkerTopic(rig.project), workflowJetStream(t, rig.natsURL)
			var reports []string
			if !testwait.Holds(time.Minute, idleRigPoll, func() bool {
				reports = storedReports(t, listened, worker)
				return strings.Contains(strings.Join(reports, "\n"), "wake followed_topic")
			}) {
				t.Errorf("no report on %s names the wake of the comment within a minute", worker)
			}
			t.Logf("%d reports on %s", len(reports), worker)
			for _, report := range reports {
				if strings.Contains(report, topic) {
					t.Errorf("a report on %s holds the topic of the comment: %s", worker, report)
				}
			}
			if form.closes != nil {
				form.closes.requireParked(t, rig, "after the private events were handled")
			}
			wakes := bridge.counts()
			subject := prefix + "notifications.legion.wake"
			if wakes[subject] < sentBefore[subject]+2 {
				t.Errorf("the listener's reports sent on %s went from %d to %d, want at least the role message's and the comment's", subject, sentBefore[subject], wakes[subject])
			}
			if refusals := unexpectedTokenRefusals(tokenPermissionRefusals(rig.logs, hub), rig.cfg.Project); refusals != "" {
				t.Errorf("the daemon's token was refused a permission beside the delete of the earlier consumer:\n%s", refusals)
			}
			if t.Failed() {
				t.Log(rig.diagnose())
				t.Logf("the tasks of the new root's architect: %q", idleRigTexts(rig.agents.prompts(fresh.key, string(fresh.role))))
			}
		})
	}
}
