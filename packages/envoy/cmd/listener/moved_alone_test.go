package main

// moved_alone_test.go checks a listener of this release deployed alone beside a hub, Dispatch
// and broker that still run main, and beside this release's auth service.
// The listener is this build's binary, started as main.go starts it. Main's listener grant,
// natsgrant.Listener, admits either the configured nkey user or a service token through a stand-in
// for main's auth service. It names no envoy_private_projects and no private role lane. A separate
// row uses this release's natscallout, which answers natsgrant.ListenerAnswer and grants both.
// Every row starts with the stream as main's generation configured it and no private project.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
)

// mainsStreamSubjects are the subjects main's stream carries: the pinned row of generation 5, the
// generation before this change's (internal/bus/stream_config_test.go, streamGenerations), written
// out here rather than read from this build, which carries generation 6.
var mainsStreamSubjects = []string{
	"notifications.agent.>",
	"notifications.dispatch.>",
	"notifications.github.>",
	"notifications.slack.>",
	"notifications.legion.>",
	"notifications.ghostwispr.>",
	"notifications.whatsapp.>",
	"notifications.team.>",
	"notifications.envoy.exceptions.notifications.agent.>",
	"notifications.envoy.exceptions.notifications.team.>",
	"notifications.envoy.kept.>",
	"notifications.envoy.resume.>",
	"notifications.envoy.takeover.>",
}

// mainsStream is the stream as main's start creates it, one copy and no byte limit set (the
// listener's ENVOY_NATS_REPLICAS and ENVOY_STREAM_MAX_BYTES unset): generation 5's subjects, age and
// duplicate window (72 hours), main's consumer cap (24000), discard new, file storage, and its
// metadata, a stream id and generation 5 under main's key.
func mainsStream() natsgo.StreamConfig {
	return natsgo.StreamConfig{
		Name:         bus.Stream,
		Subjects:     slices.Clone(mainsStreamSubjects),
		Retention:    natsgo.LimitsPolicy,
		MaxConsumers: 24000,
		MaxAge:       72 * time.Hour,
		Duplicates:   72 * time.Hour,
		Discard:      natsgo.DiscardNew,
		Storage:      natsgo.FileStorage,
		Replicas:     1,
		Metadata:     map[string]string{bus.StreamIDMetadataKey: id.New(), "dispatch.stream-generation": "5"},
	}
}

// The words of the listener's lines that report a request its grant refuses: the private role
// lane's subscribe (bus.ConnectRoleLane), the bucket (the view's settle) and, where the hub refuses
// it, the stream update that adds this release's private forms (the bus client's start and keeper).
const (
	movedAloneRoleLaneRefused = "may not subscribe to the private role lanes"
	movedAloneBucketRefused   = "the hub refuses the bucket"
	movedAloneUpdateRefused   = "refused the update that adds this release's private forms"
)

// movedAloneRefusalLineSpan is how long a row waits, past the hub's log of a refusal, before it
// counts the listener's lines: the listener writes its own line for a refusal once it reads the
// refusal the hub sent, which on the rig's local connection takes milliseconds.
const movedAloneRefusalLineSpan = 2 * time.Second

// movedAloneRefusalMarks are the words a line carries when it reports something the hub refused:
// the server's refusal of a subscription or a publish as nats.go reports it, the bus's reading of a
// refused request (bus.ErrPublishDenied), and the server's refusal of the stream update
// stream_update_refused draws.
var movedAloneRefusalMarks = []string{"Permissions Violation", bus.ErrPublishDenied.Error(), movedAloneOverlapRefusal}

// movedAloneOverlapRefusal is nats-server's words for its refusal of a stream whose subjects overlap
// another stream's (JSStreamSubjectOverlapErr, 10065).
const movedAloneOverlapRefusal = "subjects overlap with an existing stream"

// movedAloneOverlap is the stream of the hub's own that stream_update_refused adds before the
// listener starts, holding every private name, so the hub refuses the listener's update of
// ENVOY_NOTIFICATIONS that adds the private forms as overlapping it.
var movedAloneOverlap = natsgo.StreamConfig{Name: "MOVED_ALONE_PRIVATE", Subjects: []string{"private.>"}, Storage: natsgo.MemoryStorage}

// A listener of this release with no project private delivers as main does under either of main's
// admission paths, and under this release's auth service:
//
//   - mains_grant_and_stream_by_seed: the hub's own configuration stores the listener's nkey seed,
//     as today's static-user hubs do, and holds its user to natsgrant.Listener, main's grant, and
//     ENVOY_NOTIFICATIONS stands as main's generation 5 configured it. A hub that stores a client's
//     seed holds no private project, so the
//     listener asks it neither for envoy_private_projects nor for the private role lanes: the
//     hub's log holds no refusal of either (movedAloneHub.privateRequestsRefused), and the listener
//     says so in one INFO line (privateProjectsBySeedLine). The listener starts and /readyz answers
//     200; its stream update only adds the private form of each of main's subjects and keeps every
//     one of them; any line of the run that reports a refusal is a WARN, at most once over a run
//     shorter than a minute; and a Dispatch event, a role message and its forward over the core
//     role lane, a send, a publish and the two wakes, each published as main publishes it, reach
//     each session that follows it on main's subject with main's Envoy-Subject, and nothing names
//     private. anywhere.
//   - mains_grant_and_stream_by_service_token: the same, but the listener presents a service's
//     token, which the stand-in for main's auth service admits with natsgrant.Listener, as main's
//     auth service answers a listener's entry. The listener asks for the bucket and subscribes the
//     private role lanes, the hub refuses both (its log holds each refusal), and the listener logs
//     each refusal at WARN, at most once over the run, and delivers as above, holding nothing. Its
//     self-health probe asks for the private role lanes again within the minute, the hub refuses
//     that ask too, and the listener logs no second line of it.
//   - this_releases_auth_service_by_service_token: this tree's natscallout admits the listener's
//     service token with natsgrant.ListenerAnswer. The hub refuses neither the bucket read nor the
//     private role subscription, and the listener logs no refusal of either. The listener logs
//     once at INFO that the bucket does not exist (no Dispatch here created it), and the hub's
//     monitoring lists its role-lane connection's private subscription. It delivers as above,
//     keeping the same once-a-minute WARN rule for any refusal.
//   - stream_update_refused: by seed, as the first row, but the hub refuses the listener's stream
//     update itself: a stream of its own holds every private name (movedAloneOverlap), so the
//     server refuses the update that adds the private forms as overlapping it. Under main's grant,
//     which holds the stream's update, a refusal can only be the server's answer, and the start
//     reads that answer whatever the server's reason. The listener still starts, serves and
//     delivers as above; the stream keeps main's configuration whole; the refusal is logged at WARN
//     once over the run; and a client of the listener's own stream options, whose keeper's clock
//     the row moves, asks again each period but logs the refusal again only once a minute has
//     passed since its last line.
//
// The negative controls: a listener that asks a seed's hub for the bucket or the private role
// lanes, a role lane whose start fails on the private subscribe's refusal, a view that holds a
// frame or answers 503 while the bucket is refused, a start that fails on the refused update, a
// stream update that removes or changes a subject main deployed, and a changed public subject or
// Envoy-Subject each fail a row.
func TestAListenerOfThisReleaseMovedAloneDeliversAsMain(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, row := range []struct {
		name          string
		admission     movedAloneAdmission
		refusesUpdate bool
	}{
		{name: "mains_grant_and_stream_by_seed", admission: movedAloneBySeed},
		{name: "mains_grant_and_stream_by_service_token", admission: movedAloneByServiceToken},
		{name: "this_releases_auth_service_by_service_token", admission: movedAloneByThisReleaseServiceToken},
		{name: "stream_update_refused", admission: movedAloneBySeed, refusesUpdate: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			hub := startMovedAloneHub(t, row.admission)
			admin := hub.admin(t)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream as the hub's own user: %v", err)
			}
			deployed := mainsStream()
			if _, err := js.AddStream(&deployed); err != nil {
				t.Fatalf("create the stream as main's start created it: %v", err)
			}
			if row.refusesUpdate {
				overlap := movedAloneOverlap
				if _, err := js.AddStream(&overlap); err != nil {
					t.Fatalf("create the hub's own stream of every private name: %v", err)
				}
			}
			mains, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read main's stream: %v", err)
			}

			began := time.Now()
			listener := startListenerProcess(t, binary, hub.url, privateRigMachine, hub.env...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the listener's output:\n%s", listener.Output.String())
				}
			})
			awaitReadyz(t, listener)

			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the stream once the listener serves: %v", err)
			}
			requireMainsSubjectsKept(t, info.Config.Subjects, row.refusesUpdate)
			if row.refusesUpdate {
				if got := info.Config.Metadata["dispatch.stream-generation"]; got != "5" || !slices.Equal(info.Config.Subjects, mains.Config.Subjects) {
					t.Fatalf("the stream the hub refused to update stands at generation %q with %v, want main's generation 5 with %v", got, info.Config.Subjects, mains.Config.Subjects)
				}
			}

			movedAloneDeliveries(t, listener, js, hub, admin)

			// Every request of the run has reached the hub by now: the view's first answer opens
			// /readyz, and the role lane forwarded a role message only after its subscribes.
			bucket, lanes := hub.privateRequestsRefused()
			var wants []string
			switch row.admission {
			case movedAloneBySeed:
				if len(bucket) > 0 || len(lanes) > 0 {
					t.Errorf("a listener that connects by its seed asked the hub for what such a hub can only refuse; the hub refused the bucket %q and the private role lanes %q", bucket, lanes)
				}
				requireLoggedOnceAtInfo(t, listener, privateProjectsBySeedLine)
			case movedAloneByServiceToken:
				if len(bucket) == 0 || len(lanes) == 0 {
					t.Errorf("the hub refused the bucket %q and the private role lanes %q, want both asked for and refused under main's grant", bucket, lanes)
				}
				wants = append(wants, movedAloneRoleLaneRefused, movedAloneBucketRefused)
				// The role lane asks for the private role lanes again at each self-health probe
				// (checkRoleLane), the first one half a minute after the start, and the hub refuses
				// that ask as it refused the first: the run then holds a refusal asked again
				// within the minute of the first one's line, which the listener logs no line for
				// (the bus's refusalThrottle). The hub logs the refusal before the listener reads
				// it, so the count below waits a span past the hub's line, in which the listener's
				// own line for it, were it to write one, reaches its output.
				refusedAgain := testwait.Until(t, "the hub to refuse the private role lanes again, at the listener's self-health probe", func() ([]string, bool) {
					_, again := hub.privateRequestsRefused()
					return again, len(again) > len(lanes)
				})
				if took := time.Since(began); took >= time.Minute-movedAloneRefusalLineSpan {
					t.Fatalf("UNKNOWN: the hub refused the private role lanes again (%q) %s after the listener started, too near the minute the listener logs a refusal once in for the span its line is waited for, so the row tests nothing of that once", refusedAgain, took.Round(time.Second))
				}
				testwait.Span(t, movedAloneRefusalLineSpan, "the listener is another process, and a refusal its throttle holds back leaves nothing in its output or the hub's state that shows it read the refusal, so only a span lets its line for the refusal, were it written, reach the output before the count")
			case movedAloneByThisReleaseServiceToken:
				if len(bucket) > 0 || len(lanes) > 0 {
					t.Errorf("the hub refused the bucket %q and the private role lanes %q under this release's grant, want neither refused", bucket, lanes)
				}
				for line := range strings.Lines(listener.Output.String()) {
					if strings.Contains(line, movedAloneBucketRefused) || strings.Contains(line, movedAloneRoleLaneRefused) {
						t.Errorf("the listener logged a private bucket or role-lane refusal under this release's grant: %s", line)
					}
				}
				requireLoggedOnceAtInfo(t, listener, "private projects: the bucket does not exist, so no project is closing or private and no person is limited; asking again every "+privatebucket.ProbeEvery.String())
				hub.requirePrivateRoleSubscription(t)
			}
			if row.refusesUpdate {
				wants = append(wants, movedAloneUpdateRefused)
			}
			requireRefusalsWarnedOnceAMinute(t, listener, time.Since(began), wants...)

			if row.refusesUpdate {
				requireKeeperWarnsOnceAMinute(t, hub)
			}
		})
	}
}

// movedAloneAdmission chooses the listener's credential and the hub's grant: main's static nkey
// user or auth-service answer, or this release's auth-service answer.
type movedAloneAdmission int

const (
	// movedAloneBySeed is a hub whose own configuration lists the listener's nkey user, as today's
	// static-user hubs do; the listener presents its seed (NATS_NKEY_SEED).
	movedAloneBySeed movedAloneAdmission = iota
	// movedAloneByServiceToken presents a service token (NATS_SERVICE_TOKEN_FILE) to a stand-in for
	// main's auth service, which answers natsgrant.Listener.
	movedAloneByServiceToken
	// movedAloneByThisReleaseServiceToken presents the same credential to this tree's natscallout,
	// which answers a listener's BROKER_NATS_SERVICES entry with natsgrant.ListenerAnswer.
	movedAloneByThisReleaseServiceToken
)

// movedAloneAccount is the platform account the listener's service token names, and the hub's auth
// service lists under a listener's entry for the rig's machine.
const movedAloneAccount = "system:serviceaccount:example-ns:example-listener"

// movedAloneTokenLife is how long the listener's service token lives from its issue: under the
// hour the auth service allows a token, and past any run, so the token's keeper never renews it.
const movedAloneTokenLife = 50 * time.Minute

// movedAloneHub is a row's hub: its server, its client URL, which names no user, the listener's
// credential as the listener's environment names it (env) and as a connect of the test's reads it
// (environment), and the seed of the hub's own user, which holds every subject both ways.
type movedAloneHub struct {
	server      *testnats.Server
	url         string
	env         []string
	environment func(string) (string, bool)
	adminSeed   string
}

// startMovedAloneHub starts the hub admission names, with JetStream and the hub's own static nkey
// user. By seed, the configuration holds the listener to natsgrant.Listener (testnats.StartGranted,
// including its denies). By service token, testnats.StartWithCalloutServer sends unlisted clients
// to either the stand-in for main's auth service (startMovedAloneMainsAuth, natsgrant.Listener), or
// this tree's natscallout (natsgrant.ListenerAnswer). Each admits only the listener's token, and the
// listener's environment names its file. This tree's auth service lists the token's account under
// a listener entry for the rig's machine and verifies that one token in the broker's place.
func startMovedAloneHub(t *testing.T, admission movedAloneAdmission) *movedAloneHub {
	t.Helper()
	adminSeed, adminPublic := testnats.User(t)
	everything := []string{">"}
	if admission == movedAloneBySeed {
		seed, public := testnats.User(t)
		grant := natsgrant.Listener(privateRigMachine)
		granted := testnats.StartGranted(t,
			testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}},
			testnats.GrantedUser{Public: adminPublic, Grant: testnats.Grant{
				Publish: testnats.GrantRules{Allow: everything}, Subscribe: testnats.GrantRules{Allow: everything},
			}})
		return &movedAloneHub{server: granted.Server, url: granted.URL(), env: []string{bus.NkeySeedEnvVar + "=" + seed},
			environment: testnats.SeedOnly(seed), adminSeed: adminSeed}
	}

	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminPublic, Publish: everything, Subscribe: everything})
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}
	issued := time.Now()
	token := movedAloneToken(issued)
	if admission == movedAloneByServiceToken {
		startMovedAloneMainsAuth(t, url, keys, token, issued.Add(movedAloneTokenLife))
	} else {
		services, err := cipherconfig.ParseNATSServices("listener/" + privateRigMachine + "/*=" + movedAloneAccount)
		if err != nil {
			t.Fatalf("read the auth service's listener entry: %v", err)
		}
		service, err := natscallout.Start(t.Context(), natscallout.Settings{
			URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed),
			IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services,
		}, natscallout.Deps{
			ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
				if raw != token {
					return identity.Caller{}, errors.New("not the listener's token")
				}
				// The account as the listener's entry was listed, kind and all.
				account := identity.Account{Kind: services[0].Account.Kind, Address: movedAloneAccount}
				return identity.Caller{Account: account, IssuedAt: issued, Expiry: issued.Add(movedAloneTokenLife)}, nil
			},
			Log: slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("start the auth service: %v", err)
		}
		t.Cleanup(service.Close)
		if err := service.Ready(testwait.Context(t)); err != nil {
			t.Fatalf("the auth service's subscription to reach the hub: %v", err)
		}
	}
	tokenFile := write("listener.token", token)
	return &movedAloneHub{server: server, url: url, env: []string{bus.ServiceTokenFileEnvVar + "=" + tokenFile},
		environment: func(name string) (string, bool) {
			if name == bus.ServiceTokenFileEnvVar {
				return tokenFile, true
			}
			return "", false
		}, adminSeed: adminSeed}
}

// movedAloneToken is a platform token of movedAloneAccount issued at issued, unsigned: the hub's
// verifier takes it by its bytes, and the listener's keeper of its service credential reads its
// expiry ('exp') unverified, as natscred reads every platform token's.
func movedAloneToken(issued time.Time) string {
	part := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return part(map[string]string{"alg": "none"}) + "." +
		part(map[string]any{"sub": movedAloneAccount, "iat": issued.Unix(), "exp": issued.Add(movedAloneTokenLife).Unix()}) + ".unsigned"
}

// admin connects to the hub as its own user, for what the test does beside the listener: making
// the streams, reading what the listener stored, a session's relay stand-in, a core publish.
func (h *movedAloneHub) admin(t *testing.T) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, h.url, h.adminSeed)
	if err != nil {
		t.Fatalf("connect as the hub's own user: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// publisher is a bus client of the hub's own user, which publishes as main's Dispatch does.
func (h *movedAloneHub) publisher(t *testing.T) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{h.url}, bus.WithName("listener-test-publisher"), bus.WithEnvironment(testnats.SeedOnly(h.adminSeed)))
	if err != nil {
		t.Fatalf("connect the publisher as the hub's own user: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// privateRequestsRefused is each line of the hub's log that reports its refusal of a request for
// the private projects' bucket (a JetStream API publish naming its stream, KV_envoy_private_projects)
// and of a subscription to the private role lanes (private.*.notifications.role.>). Main's
// listener grant names neither, so the hub refuses every such request that reaches it, and
// nats-server logs each refusal as a "Publish Violation" or a "Subscription Violation".
func (h *movedAloneHub) privateRequestsRefused() (bucket, lanes []string) {
	privateLanes := strconv.Quote(contracts.PrivateSubject("*", contracts.RoleTopicPrefix+">"))
	for line := range strings.Lines(h.server.Log()) {
		switch {
		case strings.Contains(line, "Publish Violation") && strings.Contains(line, "KV_"+privatebucket.Bucket):
			bucket = append(bucket, strings.TrimSpace(line))
		case strings.Contains(line, "Subscription Violation") && strings.Contains(line, privateLanes):
			lanes = append(lanes, strings.TrimSpace(line))
		}
	}
	return bucket, lanes
}

// requirePrivateRoleSubscription reads the hub's own connection monitoring, so the absence of a
// refusal cannot pass merely because the listener never asked for the private role lanes.
func (h *movedAloneHub) requirePrivateRoleSubscription(t *testing.T) {
	t.Helper()
	client := http.Client{Timeout: bus.RequestTimeout}
	response, err := client.Get(h.server.MonitorURL() + "/connz?subs=detail")
	if err != nil {
		t.Fatalf("read the hub's connections and subscriptions: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("read the hub's connections and subscriptions: %s", response.Status)
	}
	var connections struct {
		Conns []struct {
			CID           uint64 `json:"cid"`
			Name          string `json:"name"`
			Subscriptions []struct {
				Subject string `json:"subject"`
			} `json:"subscriptions_list_detail"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connections); err != nil {
		t.Fatalf("decode the hub's connections and subscriptions: %v", err)
	}
	privateLanes := contracts.PrivateSubject("*", contracts.RoleTopicPrefix+">")
	for _, connection := range connections.Conns {
		if connection.Name != "envoy-role-lane" {
			continue
		}
		for _, subscription := range connection.Subscriptions {
			if subscription.Subject == privateLanes {
				t.Logf("the hub lists connection %d (%s) subscribed to %s", connection.CID, connection.Name, privateLanes)
				return
			}
		}
	}
	t.Errorf("the hub lists no listener role-lane connection subscribed to %s: %+v", privateLanes, connections.Conns)
}

// requireLoggedOnceAtInfo fails the test unless the listener's log holds message exactly once, as
// an INFO record's msg.
func requireLoggedOnceAtInfo(t *testing.T, listener *listenerProcess, message string) {
	t.Helper()
	count := 0
	for line := range strings.Lines(listener.Output.String()) {
		level, named, ok := movedAloneLogLine(line)
		if !ok || named != message {
			continue
		}
		if level != "INFO" {
			t.Errorf("the listener logged %q at %s, want INFO", message, level)
		}
		count++
	}
	if count != 1 {
		t.Errorf("the listener logged %q %d times, want once", message, count)
	}
}

// awaitReadyz waits for listener's /readyz to answer 200, failing at once when the listener exits
// first, as a start that failed does.
func awaitReadyz(t *testing.T, listener *listenerProcess) {
	t.Helper()
	testwait.Until(t, "the listener's /readyz to answer 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited before /readyz answered 200:\n%s", listener.Output.String())
		default:
		}
		status, body := callListener(t, listener.port, http.MethodGet, "/readyz", "")
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(body)), status == http.StatusOK
	})
}

// requireMainsSubjectsKept fails the test unless subjects, the stream's once the listener serves,
// hold every subject main deployed, and add nothing but the private form (private.*.<S>) of one of
// main's subjects S: each of those forms where the hub took the listener's update, none where it
// refused it.
func requireMainsSubjectsKept(t *testing.T, subjects []string, refused bool) {
	t.Helper()
	for _, subject := range mainsStreamSubjects {
		if !slices.Contains(subjects, subject) {
			t.Fatalf("the stream lost main's subject %s: it carries %v", subject, subjects)
		}
	}
	added := 0
	for _, subject := range subjects {
		if slices.Contains(mainsStreamSubjects, subject) {
			continue
		}
		public, private := strings.CutPrefix(subject, contracts.PrivateSubject("*", ""))
		if !private || !slices.Contains(mainsStreamSubjects, public) {
			t.Fatalf("the stream carries %s, which is neither a subject main deployed nor its private form: %v", subject, subjects)
		}
		added++
	}
	want := len(mainsStreamSubjects)
	if refused {
		want = 0
	}
	if added != want {
		t.Fatalf("the stream carries %d private forms of main's subjects, want %d (the hub refused the listener's update: %t): %v", added, want, refused, subjects)
	}
}

// movedAloneDeliveries sends each kind of message as main's programs send it and requires each on
// main's subject, in a frame naming main's Envoy-Subject to each session that follows it: two
// sessions registered through the listener as the client registers them, a holder of a role and a
// follower of a team topic, a Slack channel and an issue (allPublicTopics), each with its relay
// stand-in on the hub's own user. Nothing the listener stores, and no frame, names private.
func movedAloneDeliveries(t *testing.T, listener *listenerProcess, js natsgo.JetStreamContext, hub *movedAloneHub, admin *natsgo.Conn) {
	t.Helper()
	// The rig's readers of the stream (lastSeq, storedSince, awaitStored, subjectsOf) read through
	// the hub's own user alone.
	stream := &privateRig{adminJS: js}
	first := stream.lastSeq(t)
	session := func(sessionID string, topics ...string) *privateSession {
		standIn := startSessionStandInOn(t, hub.admin(t), sessionID, answerDone)
		registerAsTheClientDoes(t, listener.port, consumerRegistration(sessionID, "epoch-1", topics...))
		return &privateSession{id: sessionID, standIn: standIn}
	}
	holder := session(allPublicHolder)
	follower := session(allPublicFollower, allPublicTopics...)
	postListener(t, listener.port, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, allPublicHolder, allPublicHeldRole))

	for _, publish := range []struct {
		what, topic, stored string
		session             *privateSession
	}{
		{"a team publish", "notifications.team.pub-alpha", "notifications.team.pub-alpha", follower},
		{"a role message", contracts.RoleTopicPrefix + allPublicHeldRole, "notifications.agent." + allPublicHolder, holder},
	} {
		before := stream.lastSeq(t)
		answer := movedAlonePost(t, listener, "/v1/messages/publish", publishFields(allPublicSender, publish.topic, publish.what))
		requireStatus(t, answer, http.StatusOK, publish.what)
		requireStoredOnce(t, stream, before, publish.what, eventOf(t, answer), publish.stored)
		requireEnvoySubject(t, publish.session, publish.what, eventOf(t, answer), publish.stored)
	}

	// A Dispatch issue event, published as main's Dispatch publishes one, through the bus, by the
	// hub's own user.
	dispatch := hub.publisher(t)
	before := stream.lastSeq(t)
	issue := newEnvelope("dispatch", "notifications.dispatch.issue.PUB.PUB-1.comment.created", "a Dispatch event")
	publish(t, dispatch, issue)
	requireStoredOnce(t, stream, before, "a Dispatch event", issue.EventID, issue.Topic)
	requireEnvoySubject(t, follower, "a Dispatch event", issue.EventID, issue.Topic)

	// A role message over the core role lane, as main's Dispatch and sessions send one, which the
	// role lane forwards to its holder.
	before = stream.lastSeq(t)
	role := publishRoleMessage(t, admin, allPublicHeldRole, "on the core role lane")
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the core publish on %s: %v", role.Topic, err)
	}
	forward := stream.awaitStored(t, before, "the role lane's forward stored", func(message privateRigStored) bool { return message.item.EventID == role.EventID })
	if want := "notifications.agent." + allPublicHolder; forward.subject != want {
		t.Fatalf("the role lane forwarded the core role message on %s, want %s", forward.subject, want)
	}
	requireEnvoySubject(t, holder, "the role lane's forward", role.EventID, "notifications.agent."+allPublicHolder)

	before = stream.lastSeq(t)
	send := movedAlonePost(t, listener, "/v1/messages/send", sendFields(allPublicSender, allPublicHolder, "a send", ""))
	requireStatus(t, send, http.StatusOK, "a send to "+allPublicHolder)
	requireStoredOnce(t, stream, before, "a send", eventOf(t, send), "notifications.agent."+allPublicHolder)
	requireEnvoySubject(t, holder, "a send", eventOf(t, send), "notifications.agent."+allPublicHolder)

	before = stream.lastSeq(t)
	kept := movedAlonePost(t, listener, "/v1/messages/publish", publishFields(allPublicSender, contracts.RoleTopicPrefix+allPublicUnheldRole, "a role message nobody holds"))
	requireStatus(t, kept, http.StatusAccepted, "a role message to "+allPublicUnheldRole+", which no session holds")
	requireStoredOnce(t, stream, before, "the kept copy of a role message nobody holds", eventOf(t, kept), "notifications.envoy.kept.role."+allPublicUnheldRole)
	requireWakeStoredOnce(t, stream, before, "a role wake", `"kind":"role_message","role":"`+allPublicUnheldRole+`"`, "notifications.legion.wake")

	before = stream.lastSeq(t)
	gone := movedAlonePost(t, listener, "/v1/messages/send", sendFields(allPublicSender, allPublicGone, "a send to a session with no record", ""))
	requireStatus(t, gone, http.StatusNotFound, "a send to "+allPublicGone+", which has no record")
	requireWakeStoredOnce(t, stream, before, "an agent wake", `"kind":"agent_message","session":"`+allPublicGone+`"`, "notifications.legion.wake")

	for _, message := range stream.storedSince(t, first) {
		if _, _, private := contracts.SplitPrivate(message.subject); private {
			t.Fatalf("the listener stored message %d (event %s) on %s, a private form, with no project private", message.seq, message.item.EventID, message.subject)
		}
	}
	for _, took := range []*privateSession{holder, follower} {
		took.mu.Lock()
		for _, frame := range took.frames {
			if _, _, private := contracts.SplitPrivate(envoySubject(frame)); private {
				t.Errorf("%s took the frame of event %s naming %s %s, a private form, with no project private", took.id, frame.item.EventID, relayHeaderSubject, envoySubject(frame))
			}
		}
		took.mu.Unlock()
	}
}

// movedAlonePost posts fields to the listener's path as the test's shared-token caller and returns
// the answer as a recorder, which the rig's readers of an answer (requireStatus, eventOf) read.
func movedAlonePost(t *testing.T, listener *listenerProcess, path string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", path, err)
	}
	status, answer := callListener(t, listener.port, http.MethodPost, path, string(body))
	recorder := httptest.NewRecorder()
	recorder.WriteHeader(status)
	_, _ = recorder.WriteString(answer)
	return recorder
}

// movedAloneTextLine is a line of Go's text log format, which internal/bus writes through the
// default logger (TestListenerLogsFromOtherPackagesKeepTheirHandlers): its time, its level, and the
// message with its attributes.
var movedAloneTextLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} ([A-Z]+) (.*)$`)

// movedAloneLogLine reads line of the listener's output, a JSON record or a line of Go's text
// format, as its level and what names it: a record's msg, or a text line's message and attributes,
// which a line written again repeats. ok is false for a line of neither.
func movedAloneLogLine(line string) (level, named string, ok bool) {
	var record map[string]any
	if json.Unmarshal([]byte(line), &record) == nil {
		level, _ = record["level"].(string)
		named, _ = record["msg"].(string)
		return level, named, true
	}
	match := movedAloneTextLine.FindStringSubmatch(strings.TrimSpace(line))
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// requireRefusalsWarnedOnceAMinute fails the test unless the listener's log, its JSON records and
// the bus's text lines, over a run that took took, holds a line naming each of wants, and every
// line that reports a refusal (wants, movedAloneRefusalMarks) is a WARN that came at most once a
// minute: once, and once more for each whole minute the run took.
func requireRefusalsWarnedOnceAMinute(t *testing.T, listener *listenerProcess, took time.Duration, wants ...string) {
	t.Helper()
	allowed := 1 + int(took/time.Minute)
	marks := slices.Concat(wants, movedAloneRefusalMarks)
	counts := map[string]int{}
	for line := range strings.Lines(listener.Output.String()) {
		level, named, ok := movedAloneLogLine(line)
		if !ok || !slices.ContainsFunc(marks, func(mark string) bool { return strings.Contains(line, mark) }) {
			continue
		}
		if level != "WARN" {
			t.Errorf("the listener logged a refusal at %s, want WARN: %s", level, strings.TrimSpace(line))
		}
		counts[named]++
	}
	logged := slices.Collect(maps.Keys(counts))
	for _, want := range wants {
		if !slices.ContainsFunc(logged, func(msg string) bool { return strings.Contains(msg, want) }) {
			t.Errorf("the listener logged no line %q reporting the refusal", want)
		}
	}
	for msg, count := range counts {
		if count > allowed {
			t.Errorf("the listener logged %q %d times over a run of %s, want at most %d: once a minute", msg, count, took.Round(time.Second), allowed)
		}
	}
	t.Logf("the refusals the listener logged over %s: %v", took.Round(time.Millisecond), counts)
}

// movedAloneKeepEvery is the keeper's period of a deployed listener (bus's defaultKeepInterval),
// set by name on the client requireKeeperWarnsOnceAMinute starts so the row's arithmetic is its own.
const movedAloneKeepEvery = 30 * time.Second

// requireKeeperWarnsOnceAMinute starts a client with the listener's own stream options
// (listenerStreamOptions) as the listener's user, by the listener's credential, on hub, which
// refuses the stream's update, its keeper on a clock the row moves, and fails the test unless its
// start logs the refusal at WARN once, the keeper's pass one period later, within a minute of that
// line, logs nothing more, and its pass two periods later, a minute on, logs it again.
func requireKeeperWarnsOnceAMinute(t *testing.T, hub *movedAloneHub) {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	started := time.Now()
	keepClock := clocktest.New(started)
	options := append(listenerStreamOptions(config.Service{NATSReplicas: 1}),
		bus.WithName("moved-alone-keeper"),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithKeepInterval(movedAloneKeepEvery),
		bus.WithKeepClock(keepClock),
		bus.WithEnvironment(hub.environment))
	client, err := bus.ConnectOwningStream([]string{hub.url}, options...)
	if err != nil {
		t.Fatalf("the start of a client with the listener's stream options, on a hub that refuses the stream's update: %v", err)
	}
	t.Cleanup(client.Close)
	warned := func() int {
		count := 0
		for line := range strings.Lines(logs.String()) {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "WARN" && strings.Contains(fmt.Sprint(record["msg"]), movedAloneUpdateRefused) {
				count++
			}
		}
		return count
	}
	if got := warned(); got != 1 {
		t.Fatalf("the client's start logged the refused update %d times at WARN, want once:\n%s", got, logs.String())
	}
	for period, want := range []int{1, 2} {
		at := started.Add(time.Duration(period+1) * movedAloneKeepEvery)
		keepClock.AwaitArmedAt(t, "the keeper's period", at)
		keepClock.Set(at)
		keepClock.AwaitArmedAt(t, "the keeper's period after its pass", at.Add(movedAloneKeepEvery))
		if got := warned(); got != want {
			t.Fatalf("after the keeper's pass %s after the start, the refused update is logged %d times at WARN, want %d:\n%s", at.Sub(started), got, want, logs.String())
		}
	}
}
