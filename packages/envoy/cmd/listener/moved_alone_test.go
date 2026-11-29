package main

// moved_alone_test.go is check c-infra-6179-listener-moved-alone of dispatch://INFRA-6179: a
// listener of this release, deployed alone beside a hub, Dispatch and broker that still run main.
// The listener is this build's binary, started as main.go starts it, on a hub whose listener user
// holds main's listener grant, natsgrant.Listener, which this change does not alter (it is the
// clustered hub's session listener's grant, core.ListenerPermissions); the hub refuses
// envoy_private_projects; and the stream stands as main's generation configured it.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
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

// A listener of this release moved alone, with every other program as main runs it and no project
// private, delivers as main does:
//
//   - mains_grant_and_stream: the hub holds the listener to natsgrant.Listener, main's grant,
//     refuses envoy_private_projects, and ENVOY_NOTIFICATIONS stands as main's generation 5
//     configured it. The listener starts and /readyz answers 200; its stream update only adds the
//     private form of each of main's subjects and keeps every one of them; each request the grant
//     refuses (the private role lane's subscribe, the bucket's watch, and any other line of the run
//     that reports a refusal) is logged at WARN, at most once over a run shorter than a minute; and
//     a Dispatch event, a role message and its forward over the core role lane, a send, a publish
//     and the two wakes, each published as main publishes it, reach each session that follows it on
//     main's subject with main's Envoy-Subject, and nothing names private. anywhere.
//   - stream_update_refused: the same, but the hub refuses the listener's stream update itself:
//     a stream of its own holds every private name (movedAloneOverlap), so the server refuses the
//     update that adds the private forms as overlapping it. Under main's grant, which holds the
//     stream's update, a refusal can only be the server's answer, and the start reads that answer
//     whatever the server's reason. The listener still starts, serves and delivers as above; the
//     stream keeps main's configuration whole; the refusal is logged at WARN once over the run; and
//     a client of the listener's own stream options, whose keeper's clock the row moves, asks again
//     each period but logs the refusal again only once a minute has passed since its last line.
//
// The negative controls: a role lane whose start fails on the private subscribe's refusal, a view
// that holds a frame or answers 503 while the bucket is refused, a start that fails on the refused
// update, a stream update that removes or changes a subject main deployed, and a changed public
// subject or Envoy-Subject each fail a row.
func TestAListenerOfThisReleaseMovedAloneDeliversAsMain(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, hub := range []struct {
		name          string
		refusesUpdate bool
	}{
		{name: "mains_grant_and_stream"},
		{name: "stream_update_refused", refusesUpdate: true},
	} {
		t.Run(hub.name, func(t *testing.T) {
			_, uri := testnats.StartConfig(t, privateRigConfig(natsgrant.Listener(privateRigMachine)), []string{"-js"}, false)
			adminURL, listenerURL := privateRigUser(t, uri, "admin"), privateRigUser(t, uri, "listener")
			admin := testnats.Connect(t, adminURL)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream as the hub's own user: %v", err)
			}
			deployed := mainsStream()
			if _, err := js.AddStream(&deployed); err != nil {
				t.Fatalf("create the stream as main's start created it: %v", err)
			}
			if hub.refusesUpdate {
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
			listener := startListenerProcess(t, binary, listenerURL, privateRigMachine)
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
			requireMainsSubjectsKept(t, info.Config.Subjects, hub.refusesUpdate)
			if hub.refusesUpdate {
				if got := info.Config.Metadata["dispatch.stream-generation"]; got != "5" || !slices.Equal(info.Config.Subjects, mains.Config.Subjects) {
					t.Fatalf("the stream the hub refused to update stands at generation %q with %v, want main's generation 5 with %v", got, info.Config.Subjects, mains.Config.Subjects)
				}
			}

			movedAloneDeliveries(t, listener, js, adminURL, admin)

			wants := []string{movedAloneRoleLaneRefused, movedAloneBucketRefused}
			if hub.refusesUpdate {
				wants = append(wants, movedAloneUpdateRefused)
			}
			requireRefusalsWarnedOnceAMinute(t, listener, time.Since(began), wants...)

			if hub.refusesUpdate {
				requireKeeperWarnsOnceAMinute(t, listenerURL)
			}
		})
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
func movedAloneDeliveries(t *testing.T, listener *listenerProcess, js natsgo.JetStreamContext, adminURL string, admin *natsgo.Conn) {
	t.Helper()
	// The rig's readers of the stream (lastSeq, storedSince, awaitStored, subjectsOf) read through
	// the hub's own user alone.
	stream := &privateRig{adminJS: js}
	first := stream.lastSeq(t)
	session := func(sessionID string, topics ...string) *privateSession {
		standIn := startSessionStandIn(t, adminURL, sessionID, answerDone)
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
	dispatch := connectPublisher(t, adminURL)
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
// (listenerStreamOptions) as the listener's user, on a hub that refuses the stream's update, its
// keeper on a clock the row moves, and fails the test unless its start logs the refusal at WARN
// once, the keeper's pass one period later, within a minute of that line, logs nothing more, and
// its pass two periods later, a minute on, logs it again.
func requireKeeperWarnsOnceAMinute(t *testing.T, listenerURL string) {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	started := time.Now()
	keepClock := clocktest.New(started)
	options := append(listenerStreamOptions(config.Service{NATSReplicas: 1}),
		bus.WithName("moved-alone-keeper"),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithKeepInterval(movedAloneKeepEvery),
		bus.WithKeepClock(keepClock))
	client, err := bus.ConnectOwningStream([]string{listenerURL}, options...)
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
