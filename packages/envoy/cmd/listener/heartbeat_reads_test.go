package main

// The JetStream API requests and key-value publishes an unchanged heartbeat sends, read off the
// wire by subject.

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnUnchangedHeartbeatReadsNoConsumerAndNoStream reads, off the wire, every JetStream API
// request and every key-value publish of each unchanged heartbeat a row sends: an account-wide
// $JS.API.> subscription, as watchTakeoverWire makes it, and a $KV.> one beside it, since the
// entry's update and a renewal's write are publishes on $KV.<bucket>.<key> and no $JS.API request.
// Every relay, consumer and stream a heartbeat could name exists, so neither subscription answers
// for one that does not. The listener's own background reads are held off for the row, each
// session's relay has pulled from its consumer before any counted heartbeat, and each window opens
// and closes at a mark published on every connection that sends such a request
// (causeWire.syncRig), so what a heartbeat's window holds is all of that heartbeat's and nothing
// else, but for a pull request of the session's own consumer, which its relay sends at each pull's
// expiry and which is counted apart.
//
// Each heartbeat must take the unchanged path and send exactly the update of the session's entry,
// the two leader reads of its known-session record (the admission's and the fence's), and a read
// and a write of the claim of each role it holds (its renewal): no CONSUMER.INFO, no STREAM.INFO,
// and nothing else. The rows: a session holding one role; one following a GitHub repository whose
// unwired warning the listener's cache holds fresh, which is still warned with no stream read; one
// following a topic no subject the listener holds captures, which is still warned with no read of
// the deployed subjects; and a session holding the controller roles of two projects and following
// both their notice lanes, which its request and its stored row both name, whose planning from the
// cache adds one leader read of each lane's claim from the role bucket (store.Registry's
// ReadLaneHolders) and no read of any other role. Each role-bucket leader read names its key only
// in its body, so that row decodes each one's last_by_subj and counts it by key: a heartbeat that
// read one lane twice and the other not at all would show two reads on the subject as surely as
// the right two. The last row is a session whose resume point names the stream the listener
// holds, whose first sequence a presence cycle read above that point plus 1 before the window:
// the heartbeat tells that gap from the held value, with no read of the stream.
func TestAnUnchangedHeartbeatReadsNoConsumerAndNoStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a session holding a role", readsRowRole},
		{"a repository whose warning the cache holds fresh", readsRowRepository},
		{"a topic the held subjects do not capture", readsRowUncaptured},
		{"the notice lanes of two controller roles", readsRowControllerLanes},
		{"a resume point the held first sequence passed", readsRowHeldGap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// newQuietCauseCase is newCauseCase on a listener that, once built, sends no request of its own
// within backgroundReadsHeld, as newQuietKnownSessionRig holds its listener: each cache watcher
// on its connection reads its bucket's stream no sooner than that after each read, the role claim
// watcher makes no scheduled read of its bucket, and the bus client's keeper and its read of the
// deployed subjects wait as long, so a heartbeat's window on the wire holds what the heartbeat
// sent. The listener takes its machine's durable binding once its watchers are replaced, and the
// case's wire follows every JetStream API request and every key-value publish of the account.
//
// Each registration's wire marks (causeWire.syncRig) fence the listener's main connection, which
// its session, interest, role claim and known-session stores share; its session-consumer
// connection, which makes its consumer calls and its relay's pulls; and the test's view of the
// session consumers, which awaitPulled reads through. So each window a registration opens and
// closes (registerOnWire) holds every request those connections sent between its two marks: none
// sent before the first is counted as the registration's, and none the registration sent arrives
// after the second.
func newQuietCauseCase(t *testing.T, cfg causeRigConfig) *causeCase {
	t.Helper()
	url := testnats.URL(t)
	cfg.clientOptions = append([]bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld)}, cfg.clientOptions...)
	rig := newCauseRig(t, url, false, cfg)
	held := kvwatch.WithStreamProbeInterval(backgroundReadsHeld)
	replaceWatcher(t, rig.harness.registry, "watcher", "interest registry", unwrappedKV, held)
	replaceWatcher(t, rig.harness.registry, "roleWatcher", "role claims", unwrappedKV, held)
	replaceWatcher(t, rig.harness.sessions, "watcher", "session registry", unwrappedKV, held)
	replaceWatcher(t, rig.known, "watcher", "known session store", unwrappedKV, held)
	testwait.Eventually(t, "every cache on the listener's connection to complete its first read", func() bool {
		return rig.harness.registry.Servable() == nil && rig.harness.registry.RoleViewErr() == nil &&
			rig.harness.sessions.Servable() == nil && rig.known.Opened()
	})
	rig.relays.setOwned(true)
	wire := watchCauseWire(t, url, "$JS.API.>", "$KV.>")
	return &causeCase{url: url, a: rig, wire: wire}
}

// heartbeatRequests is what wire carried from from to the end of its log, by kind: each
// key-value publish by its subject, each leader read of a bucket's stream (STREAM.MSG.GET) and each
// direct get by the key subject it names, and every other request by its own subject. A pull
// request of consumer is the session relay's and is counted apart, in pulls.
func heartbeatRequests(t *testing.T, wire *causeWire, from int, consumer string) (requests map[string]int, pulls int) {
	t.Helper()
	named := func(data []byte) string {
		var read struct {
			Last string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(data, &read); err != nil || read.Last == "" {
			return fmt.Sprintf("(body %q)", data)
		}
		return read.Last
	}
	requests = map[string]int{}
	for index := from; index < len(wire.log); index++ {
		subject, data := wire.log[index], wire.data[index]
		switch {
		case subject == causePullSubject(consumer):
			pulls++
		case strings.HasPrefix(subject, "$KV."):
			requests["write "+subject]++
		case strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET."):
			requests["leader read "+named(data)]++
		case strings.HasPrefix(subject, "$JS.API.DIRECT.GET."):
			// A direct get of a subject's last message names it after the stream
			// ($JS.API.DIRECT.GET.<stream>.<subject>), and any other in its body.
			if _, last, found := strings.Cut(strings.TrimPrefix(subject, "$JS.API.DIRECT.GET."), "."); found {
				requests["direct get "+last]++
			} else {
				requests["direct get "+named(data)]++
			}
		default:
			requests[subject]++
		}
	}
	return requests, pulls
}

// unchangedHeartbeatRequests is what one unchanged heartbeat of sessionID sends: the update of its
// entry, the two leader reads of its known-session record, a direct get and a conditional write of
// the claim of each of renewed (store.Registry.RenewRoleClaims), and a leader read of the claim of
// each of lanes, the controller roles of the notice lanes it follows (store.Registry.ReadLaneHolders).
func unchangedHeartbeatRequests(sessionID string, renewed, lanes []string) map[string]int {
	want := map[string]int{
		"write " + testnats.KVSubject(bus.SessionBucket, sessionID):            1,
		"leader read " + testnats.KVSubject(bus.KnownSessionBucket, sessionID): 2,
	}
	for _, role := range renewed {
		key := testnats.KVSubject(bus.RoleClaimBucket, store.RoleClaimKeyOf(role))
		want["direct get "+key]++
		want["write "+key]++
	}
	for _, role := range lanes {
		want["leader read "+testnats.KVSubject(bus.RoleClaimBucket, role)]++
	}
	return want
}

// requireHeartbeatRequests sends s's heartbeat, which must take the unchanged path, and requires
// its window on the wire to hold no CONSUMER.INFO, no STREAM.INFO, and exactly want; it answers
// the heartbeat's answer and what the window held.
func requireHeartbeatRequests(t *testing.T, c *causeCase, s *causeSession, what string, want map[string]int) (subscribeAnswer, map[string]int) {
	t.Helper()
	answer := c.register(t, s, what, wantUnchangedPath)
	got, pulls := heartbeatRequests(t, c.wire, c.lastFrom, s.consumer)
	t.Logf("%s sent %v, beside %d pull requests of its relay", what, got, pulls)
	infos, streams := 0, 0
	for request, n := range got {
		if strings.HasPrefix(request, "$JS.API.CONSUMER.INFO.") {
			infos += n
		}
		if strings.HasPrefix(request, "$JS.API.STREAM.INFO.") {
			streams += n
		}
	}
	if infos != 0 {
		t.Errorf("%s sent %d CONSUMER.INFO requests, want none: an unchanged heartbeat reads no consumer state", what, infos)
	}
	if streams != 0 {
		t.Errorf("%s sent %d STREAM.INFO requests, want none: an unchanged heartbeat reads no stream state", what, streams)
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s sent %v, want exactly %v: the entry's update, the two leader reads of the known-session record, the read and the write of each held role's claim, and one leader read of each followed controller lane's claim",
			what, got, want)
	}
	return answer, got
}

// readsRowRole is the row of a session holding one role: its claim is taken, the next
// registration stores the role's lane on the row, and each heartbeat after renews the claim.
func readsRowRole(t *testing.T) {
	const role = "heartbeat-reads-role"
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "reads_role", "notifications.team.reads")
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	causeClaim(t, c.a, s, role)
	c.register(t, s, "the registration after the session's claim of "+role, wantFullPath)
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	want := unchangedHeartbeatRequests(s.id, []string{role}, nil)
	for heartbeat := range 2 {
		requireHeartbeatRequests(t, c, s, fmt.Sprintf("unchanged heartbeat %d of a session holding %s", heartbeat+1, role), want)
	}
}

// readsRowRepository is the row of a session following a GitHub repository no event of which the
// stream holds: the first registration's lookup (unwiredRepositoryWarning) is kept by the
// listener's cache (repositoryWarningCache), whose answer each heartbeat after it is warned from.
func readsRowRepository(t *testing.T) {
	const topic = "notifications.github.acme.reads.pr.>"
	const warning = "no GitHub event for acme/reads"
	c := newQuietCauseCase(t, causeRigConfig{})
	c.a.deps.repositoryWarnings = &repositoryWarningCache{}
	s := newCauseSession(t, "reads_repository", topic)
	warned := func(answer subscribeAnswer) bool {
		return slices.ContainsFunc(answer.Warnings, func(got string) bool { return strings.HasPrefix(got, warning) })
	}
	if first := c.register(t, s, "the first registration", wantFullPath); !warned(first) {
		t.Fatalf("the plant did not take: the first registration of %s was not warned %q (warnings %v)", s.id, warning, first.Warnings)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	want := unchangedHeartbeatRequests(s.id, nil, nil)
	for heartbeat := range 2 {
		answer, _ := requireHeartbeatRequests(t, c, s, fmt.Sprintf("unchanged heartbeat %d of a session following %s", heartbeat+1, topic), want)
		if !warned(answer) {
			t.Errorf("unchanged heartbeat %d of %s was not warned %q from the cache's fresh answer (warnings %v)", heartbeat+1, s.id, warning, answer.Warnings)
		}
	}
}

// readsRowUncaptured is the row of a session following a topic no subject the listener holds
// captures (rollTopic, which this build compiles no subject for): the full path reads the deployed
// subjects again before it warns of it, and each unchanged heartbeat warns of it from the held
// subjects with no read.
func readsRowUncaptured(t *testing.T) {
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no subject the listener holds captures", rollTopic)
	}
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "reads_uncaptured", rollTopic)
	requireCauseUncapturedWarning(t, c.register(t, s, "the first registration", wantFullPath), s, rollTopic, true)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	want := unchangedHeartbeatRequests(s.id, nil, nil)
	for heartbeat := range 2 {
		answer, _ := requireHeartbeatRequests(t, c, s, fmt.Sprintf("unchanged heartbeat %d of a session following %s", heartbeat+1, rollTopic), want)
		requireCauseUncapturedWarning(t, answer, s, rollTopic, true)
	}
}

// readsRowControllerLanes is the row of a session that holds the controller roles of two projects
// and follows both their notice lanes, which its request names and, once it holds both claims, its
// stored row too. Each heartbeat renews both claims and reads each lane's claim from the role
// bucket's leader once, for the request and the row together.
func readsRowControllerLanes(t *testing.T) {
	roles := []string{contracts.ControllerRoleToken("hbreadsa"), contracts.ControllerRoleToken("hbreadsb")}
	lanes := make([]string, 0, len(roles))
	for _, role := range roles {
		lane, ok := bus.ControllerNoticeLane(role)
		if !ok {
			t.Fatalf("%s names no controller notice lane", role)
		}
		lanes = append(lanes, lane)
	}
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "reads_lanes", append([]string{"notifications.team.reads"}, lanes...)...)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	for _, role := range roles {
		causeClaim(t, c.a, s, role)
	}
	answer := c.register(t, s, "the registration after the session's claims of both controller roles", wantFullPath)
	row := bucketInterestRow(t, c.a.harness.client, s.id)
	for _, lane := range lanes {
		if !slices.Contains(row.Topics, lane) || slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, lane+" was not registered") }) {
			t.Fatalf("the plant did not take: after both claims the stored row of %s is %v and its answer warns %v; want the row to name %s and no warning to drop it", s.id, row.Topics, answer.Warnings, lane)
		}
	}
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	want := unchangedHeartbeatRequests(s.id, roles, roles)
	laneReads := make(map[string]string, len(roles))
	for _, role := range roles {
		laneReads["leader read "+testnats.KVSubject(bus.RoleClaimBucket, role)] = role
	}
	for heartbeat := range 2 {
		what := fmt.Sprintf("unchanged heartbeat %d of a session following the notice lanes of %v", heartbeat+1, roles)
		_, got := requireHeartbeatRequests(t, c, s, what, want)
		for read, role := range laneReads {
			if got[read] != 1 {
				t.Errorf("%s read the claim of %s from the role bucket's leader %d times, want once: each lane it names is read once, and a second read of the other lane does not stand for it", what, role, got[read])
			}
		}
		for read, n := range got {
			if _, lane := laneReads[read]; !lane && strings.HasPrefix(read, "leader read "+testnats.KVSubject(bus.RoleClaimBucket, "")) {
				t.Errorf("%s made %d leader reads of %s, a role whose notice lane the session does not follow", what, n, strings.TrimPrefix(read, "leader read "))
			}
		}
	}
}

// readsRowHeldGap is the row of a session whose resume point names the stream the listener holds
// and lies below the first sequence a presence cycle read, with no registration, before the
// window: the unchanged heartbeat tells that gap from the held first sequence
// (sessionDelivery.heldResumeGap), answered gap true, and sends exactly what every unchanged
// heartbeat sends, no read of the stream or of the consumer among it.
func readsRowHeldGap(t *testing.T) {
	const other = "notifications.team.reads-held-other"
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "reads_held_gap", "notifications.team.reads")
	first := c.register(t, s, "the first registration", wantFullPath)
	if first.Delivery == nil || first.Delivery.StreamID == "" {
		t.Fatalf("the first registration of %s answered no stream id: %s", s.id, first.raw)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	resume := c.a.store(t, other)
	c.a.store(t, other)
	kept := c.a.store(t, other)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	if held := readPresenceOnce(t, c.a); held.streamID != first.Delivery.StreamID || held.firstSeq != kept {
		t.Fatalf("the plant did not take: a presence cycle left the listener holding %+v, want stream %s at first sequence %d", held, first.Delivery.StreamID, kept)
	}
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": first.Delivery.StreamID, "seq": resume}})
	answer, _ := requireHeartbeatRequests(t, c, s, "the unchanged heartbeat whose resume point the held first sequence passed", unchangedHeartbeatRequests(s.id, nil, nil))
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Errorf("the unchanged heartbeat whose resume point %d the held first sequence %d passed was answered %s, want gap true", resume, kept, answer.raw)
	}
}
