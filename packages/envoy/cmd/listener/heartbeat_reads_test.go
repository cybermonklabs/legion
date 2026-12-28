package main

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

func TestARegistrationMakesNoMoreCallsAfterAWalkThanItLeavesTimeFor(t *testing.T) {
	t.Parallel()
	const counted = 8
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "calls_after_create", "notifications.team.reads")
	c.register(t, s, "the first registration", wantFullPath)
	sent := c.wire.log[c.lastFrom:]
	create := slices.IndexFunc(sent, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+s.consumer)
	})
	entry := slices.Index(sent, testnats.KVSubject(bus.SessionBucket, s.id))
	if create < 0 || entry < create {
		t.Fatalf("the first registration sent %q, want its consumer's create and then its entry's write", sent)
	}
	calls := sent[create : entry+1]
	t.Logf("%d requests from the create to the entry's write: %q", len(calls), calls)
	if len(calls) > counted {
		t.Errorf("the first registration sent %d requests from its create to its entry's write, %q, want at most %d: the walk of a session's records leaves a registration the time of %d calls and one to spare, so raise callsAfterARegistrationsWalk beside SessionConsumers.Prepare in internal/bus/session_consumers.go with this number", len(calls), calls, counted, counted)
	}
}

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
