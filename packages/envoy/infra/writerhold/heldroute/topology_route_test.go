//go:build linux

package heldroute

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ciEventsStream is the CI events stream, topology.CIEventsStream. This package invents no row or
// limit for it: every case that needs its row reads it from topology.Declared() (declaredRow), and
// fails naming the stream when the table lacks it.
const ciEventsStream = topology.CIEventsStream

// listenerStateStream is the listener state bucket's stream, KV_envoy_listener.
const listenerStateStream = "KV_" + topology.ListenerStateBucket

// TestHeldTopologyRoute is storage-v-held-topology: after the cut, the operator's held
// `streams update` makes and raises every declared store, stamping each, and independent fixtures
// show the lowering guard, the second-hold and aborted-hold refusals, the released and prepare
// phases' refusals of every stream write, the topology identity's post-cut refusals beside its
// consumer make, the held operator's exact-name grant, and the refusal of a protected store that
// the server writes with no client (subject_delete_marker_ttl). Every fixture's hold ends by its
// valid path before any jsread readback or serving process start. It fails, never skips, when a
// resource or a declared row is missing.
func TestHeldTopologyRoute(t *testing.T) {
	t.Parallel()
	res := requireResources(t)

	// (1) Case M: two stores missing and the listener state bucket at one copy; the update without
	// --hold makes and raises them and stamps every store, a fixed-mode consumer apply then makes
	// the missing durable and no stream, the readbacks and every head serving process report the
	// route current, and an identical second route changes no declared store.
	t.Run("case_M_make_and_idempotence", func(t *testing.T) {
		t.Parallel()
		declaredRow(t, ciEventsStream)
		s := startStack(t, res, func(ctx context.Context, a *admin) {
			a.makeDeclared(ctx, topology.CIRevisionsStream, ciEventsStream)
			a.update(ctx, listenerStateStream, func(config *nats.StreamConfig) { config.Replicas = 1 })
		})
		names := declaredNames()
		before := s.jsreadStores(names)
		for _, missing := range []string{topology.CIRevisionsStream, ciEventsStream} {
			if before[missing].Present {
				t.Fatalf("the fixture holds %s, which case M leaves missing", missing)
			}
		}
		id := s.routeUpdate()
		s.requireHeldOperator(id)
		s.release(id, "case M's make and raise is done")
		code, changes, stderr := s.topologyApply()
		requireOnlyConsumersMade(t, code, changes, stderr, topology.DispatchCIRevisionsDurable)
		after := s.jsreadStores(names)
		requireDeclaredAndStamped(t, s.settings, after, before)
		if replicas := after[listenerStateStream].Config.Replicas; replicas != s.settings.Replicas {
			t.Fatalf("%s holds %d copies after the raise, want %d", listenerStateStream, replicas, s.settings.Replicas)
		}
		s.requireServingCurrent()

		second := s.streams("update")
		if second.code != 0 {
			t.Fatalf("the identical second update exited %d: %s", second.code, second.stderr)
		}
		for _, line := range strings.Split(second.stdout, "\n") {
			for _, name := range names {
				if strings.HasPrefix(line, "CHANGED "+name+":") {
					t.Fatalf("the identical second update changed a declared store: %s", line)
				}
			}
		}
		s.release(s.row().HoldID, "case M's second route is done")
		requireUnchanged(t, after, s.jsreadStores(names), "the identical second route")
		s.requireServingCurrent()
	})

	// (2) Case R: every store there, the CI stream below its declared byte limit holding a known set
	// of messages and the listener state bucket at one copy; the update raises both, keeps the
	// stored messages and their sequences, every stream id, and stamps every store.
	t.Run("case_R_raise", func(t *testing.T) {
		t.Parallel()
		ci := declaredRow(t, ciEventsStream)
		declared := ci.Config()
		if declared.MaxBytes <= 1 {
			t.Fatalf("%s declares no finite byte limit (%d) to raise toward", ciEventsStream, declared.MaxBytes)
		}
		var subject string
		s := startStack(t, res, func(ctx context.Context, a *admin) {
			a.makeDeclared(ctx)
			for _, consumer := range ci.Consumers {
				a.consumer(ctx, ciEventsStream, consumer.Config)
			}
			a.update(ctx, ciEventsStream, func(config *nats.StreamConfig) { config.MaxBytes = declared.MaxBytes / 2 })
			a.update(ctx, listenerStateStream, func(config *nats.StreamConfig) { config.Replicas = 1 })
			subject = literalSubject(declared.Subjects[0], "heldroute")
			for i := range 5 {
				a.publish(ctx, subject, []byte(fmt.Sprintf(`{"heldroute":"ci message %d"}`, i)))
			}
		})
		names := declaredNames()
		before := s.jsreadStores(names)
		if before[ciEventsStream].State.Msgs != 5 {
			t.Fatalf("%s holds %d messages before the route, want the 5 the fixture stored", ciEventsStream, before[ciEventsStream].State.Msgs)
		}
		ciSubjects := s.jsreadSubjects(ciEventsStream, ">")
		id := s.routeUpdate()
		s.requireHeldOperator(id)
		s.release(id, "case R's raise is done")
		after := s.jsreadStores(names)
		requireDeclaredAndStamped(t, s.settings, after, before)
		if got := after[ciEventsStream].Config.MaxBytes; got != declared.MaxBytes {
			t.Fatalf("%s's byte limit is %d after the raise, want its declared %d", ciEventsStream, got, declared.MaxBytes)
		}
		if got := s.jsreadSubjects(ciEventsStream, ">"); !mapsEqual(got, ciSubjects) {
			t.Fatalf("%s's stored messages per subject were %v and are %v", ciEventsStream, ciSubjects, got)
		}
		s.requireServingCurrent()
	})

	// (3) The lowering guard: the notification stream at no byte limit, its stored bytes fitting
	// the declared limit in one fixture and over it in another. The update refuses the lowering
	// before any store update, its stop records no change, the unchanged-stop release ends the hold,
	// and every store reads as it was.
	t.Run("case_3_lowering_guards", func(t *testing.T) {
		t.Parallel()
		for _, fixture := range []struct {
			name   string
			stored int
		}{{"fitting", 1}, {"overfull", 6}} {
			t.Run(fixture.name, func(t *testing.T) {
				t.Parallel()
				// The deployment's notification byte limit, ENVOY_STREAM_MAX_BYTES, is the route's
				// setting: 4 MiB here, so an overfull stream is a few messages.
				const limit = 4 << 20
				s := startStack(t, res, func(ctx context.Context, a *admin) {
					a.makeDeclared(ctx)
					a.update(ctx, bus.Stream, func(config *nats.StreamConfig) { config.MaxBytes = -1 })
					subject := literalSubject(declaredStream(t, a.settings, bus.Stream).Config.Subjects[0], "heldroute")
					for i := range fixture.stored {
						a.publish(ctx, subject, []byte(strings.Repeat(fmt.Sprint(i), 900<<10)))
					}
				})
				settings := s.settings
				settings.StreamMaxBytes = limit
				names := declaredNames()
				before := s.jsreadStores(names)
				r := s.streamsWith(settings, "update")
				if r.code != 1 || !strings.Contains(r.output(), bus.Stream) || !strings.Contains(r.output(), "max_bytes") {
					t.Fatalf("the update of the %s notification stream at no byte limit exited %d, want its lowering refused naming %s and max_bytes:\n%s",
						fixture.name, r.code, bus.Stream, r.output())
				}
				id := s.row().HoldID
				s.requireStopUnchanged(id, writerhold.CommandStreamsUpdate)
				s.release(id, "the refused update changed nothing")
				requireUnchanged(t, before, s.jsreadStores(names), "a refused update")
			})
		}
	})

	// (4) A prepared hold H, not set, with ENVOY_CI_REVISIONS missing so an admitted update would
	// have work: the update without --hold is refused by releasedRow as a second hold, prepares no
	// hold and changes neither H nor any store; H's prepare-phase abort releases the row and deletes
	// its cohort, its journal showing prepare and no done entry.
	t.Run("case_4_second_hold_refusal", func(t *testing.T) {
		t.Parallel()
		s := startStack(t, res, func(ctx context.Context, a *admin) { a.makeDeclared(ctx, topology.CIRevisionsStream) })
		names := declaredNames()
		before := s.jsreadStores(names)
		h := s.prepare(holdrecord.WorkflowStreamsUpdate, "case 4's prepared hold")
		row, journal := s.row(), s.journalCommands(h)
		t.Logf("hold %s: row gen %d phase %s, journal %v", h, row.Gen, row.Phase, journal)
		r := s.streams("update")
		if r.code != 1 || !strings.Contains(r.output(), "a second hold is refused") {
			t.Fatalf("the update beside prepared hold %s exited %d, want releasedRow's second-hold refusal:\n%s", h, r.code, r.output())
		}
		if now := s.row(); now != row {
			t.Fatalf("the refused update moved the row from %+v to %+v", row, now)
		}
		if now := s.journalCommands(h); !slices.Equal(now, journal) {
			t.Fatalf("the refused update wrote hold %s's journal: %v, then %v", h, journal, now)
		}
		s.abortFromPrepare(h, "case 4's hold ends from prepare")
		after := s.jsreadStores(names)
		requireUnchanged(t, before, after, "a refused second hold")
		if after[topology.CIRevisionsStream].Present {
			t.Fatalf("the refused update made %s", topology.CIRevisionsStream)
		}
	})

	// (5) H-old prepared and aborted from prepare, then H-new prepared with the listener state
	// bucket at one copy: `streams update --hold H-old` is refused by settableRow, and so is
	// `streams lower --hold H-old`, neither reopening H-old, changing H-new's row or any store;
	// H-new's abort from prepare ends the fixture.
	t.Run("case_5_aborted_hold_refusal", func(t *testing.T) {
		t.Parallel()
		s := startStack(t, res, func(ctx context.Context, a *admin) {
			a.makeDeclared(ctx)
			a.update(ctx, listenerStateStream, func(config *nats.StreamConfig) { config.Replicas = 1 })
		})
		names := declaredNames()
		before := s.jsreadStores(names)
		old := s.prepare(holdrecord.WorkflowStreamsUpdate, "case 5's first hold")
		s.abortFromPrepare(old, "case 5's first hold ends from prepare")
		oldJournal := s.journalCommands(old)
		fresh := s.prepare(holdrecord.WorkflowStreamsUpdate, "case 5's second hold")
		row := s.row()
		for _, word := range []string{"update", "lower"} {
			r := s.streams(word, "--hold", old)
			if r.code != 1 || !strings.Contains(r.output(), "not prepared or held under "+old) {
				t.Fatalf("streams %s --hold %s on the released hold exited %d, want settableRow's refusal:\n%s", word, old, r.code, r.output())
			}
			if now := s.row(); now != row {
				t.Fatalf("streams %s --hold %s moved the row from %+v to %+v", word, old, row, now)
			}
			if now := s.journalCommands(old); !slices.Equal(now, oldJournal) {
				t.Fatalf("streams %s --hold %s wrote the aborted hold's journal: %v, then %v", word, old, oldJournal, now)
			}
		}
		s.abortFromPrepare(fresh, "case 5's second hold ends from prepare")
		after := s.jsreadStores(names)
		requireUnchanged(t, before, after, "refusals on an aborted hold")
		if after[listenerStateStream].Config.Replicas != 1 {
			t.Fatalf("a refused command raised %s", listenerStateStream)
		}
	})

	// (6) The operator, admitted through the real callout in released and in prepare fixtures,
	// sends stream creates and updates with valid bodies: each is refused with a NATS permission
	// violation, and every target store reads unchanged or still absent. In the released fixture
	// the create targets are absent; in the prepare fixture ENVOY_CI_EVENTS is there.
	t.Run("case_6_operator_released_and_prepare_refusals", func(t *testing.T) {
		t.Parallel()
		ci := declaredRow(t, ciEventsStream)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
			t.Run(string(phase), func(t *testing.T) {
				t.Parallel()
				skip := []string{topology.CIRevisionsStream}
				if phase == natsgrant.OperatorPhaseReleased {
					skip = append(skip, ciEventsStream)
				}
				s := startStack(t, res, func(ctx context.Context, a *admin) { a.makeDeclared(ctx, skip...) })
				names := declaredNames()
				before := s.jsreadStores(names)
				requests := s.streamWrites(t, ci)
				var hold string
				if phase == natsgrant.OperatorPhasePrepare {
					hold = s.prepare(holdrecord.WorkflowStreamsUpdate, "case 6's prepared hold")
				}
				logGrant(t, "operator "+string(phase), natsgrant.Operator(phase))
				requireRefused(t, s.probeRequests(operatorAccount, natsgrant.OperatorInbox, requests), "the "+string(phase)+" operator")
				if hold != "" {
					s.abortFromPrepare(hold, "case 6's prepared hold ends")
				}
				requireUnchanged(t, before, s.jsreadStores(names), "the "+string(phase)+" operator's refused writes")
			})
		}
	})

	// (7) The topology identity with the cut on, in released and in prepare fixtures: admitted, its
	// declared STREAM.INFO answered, and each stream create or update refused with a NATS permission
	// violation; in the released fixture its fixed-mode consumer apply makes the missing
	// dispatch-ci-revisions and changes no stream. Every store but the absent CI stream is there,
	// carrying this head's stamps, so the apply has only the durable to make.
	t.Run("case_7_topology_identity_post_cut", func(t *testing.T) {
		t.Parallel()
		ci := declaredRow(t, ciEventsStream)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
			t.Run(string(phase), func(t *testing.T) {
				t.Parallel()
				s := startStack(t, res, func(ctx context.Context, a *admin) {
					a.makeDeclared(ctx)
					a.stampCurrent(ctx)
				})
				names := declaredNames()
				before := s.jsreadStores(names)
				var hold string
				if phase == natsgrant.OperatorPhasePrepare {
					hold = s.prepare(holdrecord.WorkflowStreamsUpdate, "case 7's prepared hold")
				}
				logGrant(t, "topology (answered through ForCallout)", natsgrant.ForCallout(natsgrant.Topology()))
				read := s.probeRequests(topologyAccount, natsgrant.TopologyInbox, map[string][]byte{"$JS.API.STREAM.INFO." + listenerStateStream: nil})
				requireAnswered(t, read, "the topology identity")
				requireRefused(t, s.probeRequests(topologyAccount, natsgrant.TopologyInbox, s.streamWrites(t, ci)), "the topology identity")
				if hold != "" {
					s.abortFromPrepare(hold, "case 7's prepared hold ends")
				}
				requireUnchanged(t, before, s.jsreadStores(names), "the topology identity's refused writes")
				if phase == natsgrant.OperatorPhaseReleased {
					code, changes, stderr := s.topologyApply()
					requireOnlyConsumersMade(t, code, changes, stderr, topology.DispatchCIRevisionsDurable)
					requireUnchanged(t, before, s.jsreadStores(names), "the fixed-mode consumer apply")
				}
			})
		}
	})

	// (8) The held operator's grant names the info, create and update of every concrete backing
	// stream of topology.Declared() by its exact name, ENVOY_CI_EVENTS, ENVOY_CI_REVISIONS and
	// KV_envoy_listener among them, with no wildcard stream entry for the three calls; and no other
	// identity's answered grant, nor the static user the rendered authorization keeps after the cut,
	// holds a stream create or update. Cases M and R read the same grant at their held callbacks and
	// show its info reads answered on the hub.
	t.Run("case_8_held_operator_exact_grant", func(t *testing.T) {
		t.Parallel()
		declaredRow(t, ciEventsStream)
		held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
		logGrant(t, "operator held", held)
		requireExactStoreGrant(t, held)
		for name, grant := range nonOperatorGrants(t) {
			requireNoStreamWrite(t, name, grant)
		}
	})

	// (9) A protected store with subject_delete_marker_ttl set: the ordinary hold workflow refuses
	// before any store mutation, naming the setting as server-originated writing; its hold ends by
	// its admitted path, and the store reads as it was. A marker TTL needs allow_msg_ttl, which
	// nats-server turns on with it and which the hold refuses first on a store whose row does not
	// declare it, so the case plants the marker TTL on the session consumers' bucket, whose row
	// declares a per-message TTL: the refusal it reads is the marker's.
	t.Run("case_9_subject_delete_marker_ttl_refusal", func(t *testing.T) {
		t.Parallel()
		sessions := "KV_" + topology.SessionConsumersBucket
		s := startStack(t, res, func(ctx context.Context, a *admin) {
			a.makeDeclared(ctx)
			a.update(ctx, sessions, func(config *nats.StreamConfig) { config.SubjectDeleteMarkerTTL = 30 * time.Second })
		})
		names := declaredNames()
		before := s.jsreadStores(names)
		if before[sessions].Config.SubjectDeleteMarkerTTL != 30*time.Second {
			t.Fatalf("the server kept no marker TTL on %s", sessions)
		}
		r := s.streams("update")
		if r.code == 0 || !strings.Contains(r.output(), sessions) || !strings.Contains(r.output(), "subject_delete_marker_ttl") {
			t.Fatalf("the hold over %s with subject_delete_marker_ttl exited %d, want a refusal naming the store and the setting:\n%s", sessions, r.code, r.output())
		}
		s.endRefusedHold(s.row().HoldID, "case 9's refused hold ends")
		requireUnchanged(t, before, s.jsreadStores(names), "a refused marker-enabled hold")
	})
}

// routeUpdate runs `streams update` without --hold, which prepares and sets its own streams-update
// hold, requires it done, the row held under that hold and the update's done entry in its journal,
// and returns the hold's id. The hold stays set.
func (s *stack) routeUpdate() string {
	s.t.Helper()
	r := s.streams("update")
	if r.code != 0 {
		s.t.Fatalf("streams update exited %d: %s", r.code, r.output())
	}
	row := s.row()
	if row.Phase != natsgrant.OperatorPhaseHeld {
		s.t.Fatalf("after the update the row is %s under %s, want held", row.Phase, row.HoldID)
	}
	if !strings.Contains(r.stdout, "streams update done in hold "+row.HoldID+": release it with envoy-infra hold release --hold "+row.HoldID) {
		s.t.Fatalf("the update names no release of hold %s as its next step:\n%s", row.HoldID, r.stdout)
	}
	if _, ok := s.journal(row.HoldID).Latest(writerhold.CommandStreamsUpdate, holdrecord.StateDone); !ok {
		s.t.Fatalf("hold %s's journal holds no done update: %v", row.HoldID, s.journalCommands(row.HoldID))
	}
	return row.HoldID
}

// requireHeldOperator is case 8's held operator callback, read while hold id is set after its
// update: the row held under id, the update admitted with its signed intent and done entry, the
// operator grant the auth service answers under held logged and checked by exact name
// (requireExactStoreGrant), and on the hub the operator's info read of every declared store
// answered, none refused.
func (s *stack) requireHeldOperator(id string) {
	s.t.Helper()
	row := s.row()
	if row.Phase != natsgrant.OperatorPhaseHeld || row.HoldID != id {
		s.t.Fatalf("at the held callback the row is %s under %s, want held under %s", row.Phase, row.HoldID, id)
	}
	journal := s.journal(id)
	intent, ok := journal.Latest(writerhold.CommandStreamsUpdate, holdrecord.StateIntent)
	if !ok || intent.Row == nil || intent.Row.Gen == 0 {
		s.t.Fatalf("hold %s's update has no intent written under a signed row: %v", id, s.journalCommands(id))
	}
	s.t.Logf("held callback: row gen %d phase %s hold %s; update admitted under row gen %d with inputs %v", row.Gen, row.Phase, id, intent.Row.Gen, intent.Inputs)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	logGrant(s.t, "operator held at the callback", held)
	requireExactStoreGrant(s.t, held)
	reads := map[string][]byte{}
	for _, name := range declaredNames() {
		reads["$JS.API.STREAM.INFO."+name] = nil
	}
	requireAnswered(s.t, s.probeRequests(operatorAccount, natsgrant.OperatorInbox, reads), "the held operator")
}

// requireExactStoreGrant requires grant to publish the info, create and update of every concrete
// backing stream of topology.Declared() by its exact name, with no deny over any of them, and no
// wildcard publish entry that reaches a stream info, create or update.
func requireExactStoreGrant(t *testing.T, grant natsgrant.Permissions) {
	t.Helper()
	calls := []string{"INFO", "CREATE", "UPDATE"}
	for _, name := range append(declaredNames(), topology.CIRevisionsStream, listenerStateStream) {
		for _, call := range calls {
			subject := "$JS.API.STREAM." + call + "." + name
			if !slices.Contains(grant.Publish, subject) {
				t.Fatalf("the held operator's grant names no %s by its exact name", subject)
			}
			if matches(grant.PublishDeny, subject) {
				t.Fatalf("the held operator's grant denies %s", subject)
			}
		}
	}
	for _, entry := range grant.Publish {
		if !strings.ContainsAny(entry, "*>") {
			continue
		}
		for _, call := range calls {
			if topology.SubjectsOverlap(entry, "$JS.API.STREAM."+call+".*") {
				t.Fatalf("the held operator's grant holds the wildcard stream entry %s, which reaches a stream %s", entry, strings.ToLower(call))
			}
		}
	}
}

// nonOperatorGrants are every grant the auth service answers an identity but the operator with,
// through ForCallout as it answers each once BROKER_NATS_STREAMS_OPERATOR_MADE is on, the
// operator's released and prepare grants, and the one static user the rendered authorization keeps
// after the cut, the auth service's own.
func nonOperatorGrants(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	edge, err := natsgrant.Edge(edgeMachine, []string{edgeProject})
	if err != nil {
		t.Fatalf("the edge listener's grant: %v", err)
	}
	return map[string]natsgrant.Permissions{
		"listener":                 natsgrant.ForCallout(natsgrant.Listener(listenerMachine)),
		"listener host":            natsgrant.ForCallout(natsgrant.ListenerHost(listenerMachine)),
		"webhook listener":         natsgrant.ForCallout(natsgrant.WebhookListener(githubMachine)),
		"webhook listener host":    natsgrant.ForCallout(natsgrant.WebhookListenerHost(githubMachine)),
		"edge listener":            natsgrant.ForCallout(edge),
		"dispatch":                 natsgrant.ForCallout(natsgrant.Dispatch(dispatchMachine)),
		"daemon":                   natsgrant.ForCallout(natsgrant.Daemon()),
		"host":                     natsgrant.ForCallout(natsgrant.Host(listenerMachine)),
		"measure":                  natsgrant.ForCallout(natsgrant.Measure()),
		"jsread":                   natsgrant.ForCallout(natsgrant.JSRead()),
		"stepdown":                 natsgrant.ForCallout(natsgrant.StepDown()),
		"ossv-find":                natsgrant.ForCallout(natsgrant.OSSVFind()),
		"ossv-find-consumers":      natsgrant.ForCallout(natsgrant.OSSVFindConsumers()),
		"topology":                 natsgrant.ForCallout(natsgrant.Topology()),
		"backup":                   natsgrant.ForCallout(natsgrant.Backup()),
		"hold probe":               natsgrant.ForCallout(natsgrant.HoldProbe()),
		"session":                  natsgrant.ForCallout(natsgrant.SessionPattern()),
		"operator released":        natsgrant.Operator(natsgrant.OperatorPhaseReleased),
		"operator prepare":         natsgrant.Operator(natsgrant.OperatorPhasePrepare),
		"auth service static user": {Publish: []string{core.CalloutReplyPrefix + ">"}, Subscribe: []string{core.CalloutRequestSubject}},
	}
}

// requireNoStreamWrite requires grant, name's, to admit no stream create or update of any declared
// backing stream: each wildcard allow is resolved against each subject, and a deny that covers it
// takes it away.
func requireNoStreamWrite(t *testing.T, name string, grant natsgrant.Permissions) {
	t.Helper()
	for _, stream := range append(declaredNames(), ciEventsStream) {
		for _, call := range []string{"CREATE", "UPDATE"} {
			subject := "$JS.API.STREAM." + call + "." + stream
			if matches(grant.Publish, subject) && !matches(grant.PublishDeny, subject) {
				t.Fatalf("the %s grant admits %s after the cut", name, subject)
			}
		}
	}
}

// matches reports whether some entry of entries, each a subject or pattern, matches subject.
func matches(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return topology.SubjectsOverlap(entry, subject) })
}

// logGrant logs grant as the answered grant of who.
func logGrant(t *testing.T, who string, grant natsgrant.Permissions) {
	t.Helper()
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatalf("encode the %s grant: %v", who, err)
	}
	t.Logf("answered grant of %s: %s", who, raw)
}

// requireAnswered requires every probe answered and none refused.
func requireAnswered(t *testing.T, probes []probe, who string) {
	t.Helper()
	for _, p := range probes {
		if p.Refused || !p.Answered {
			t.Fatalf("%s's read on %s was not answered: refused %t, %s", who, p.Subject, p.Refused, p.Detail)
		}
	}
}

// streamWrites are case 6's and case 7's requests, each with a valid body: the create of
// ENVOY_CI_REVISIONS and of the CI stream, and the update of the listener state bucket and of the
// CI stream, each at its declared configuration.
func (s *stack) streamWrites(t *testing.T, ci topology.Store) map[string][]byte {
	t.Helper()
	revisions := declaredStream(t, s.settings, topology.CIRevisionsStream).Config
	listener := declaredStream(t, s.settings, listenerStateStream).Config
	events := ci.Config()
	return map[string][]byte{
		"$JS.API.STREAM.CREATE." + topology.CIRevisionsStream: streamBody(t, revisions),
		"$JS.API.STREAM.UPDATE." + listenerStateStream:        streamBody(t, listener),
		"$JS.API.STREAM.CREATE." + ciEventsStream:             streamBody(t, events),
		"$JS.API.STREAM.UPDATE." + ciEventsStream:             streamBody(t, events),
	}
}

// requireStopUnchanged requires hold id's last journal entry to be command's stop recording no
// change (holdrecord.LeftUnchanged), and no done entry of command.
func (s *stack) requireStopUnchanged(id, command string) {
	s.t.Helper()
	ops := s.journal(id).Ops
	if len(ops) == 0 {
		s.t.Fatalf("hold %s's journal is empty", id)
	}
	last := ops[len(ops)-1]
	if last.Command != command || last.State != holdrecord.StateStop || last.Outputs["left"] != holdrecord.LeftUnchanged {
		s.t.Fatalf("hold %s's last entry is %s %s left %q, want %s's stop left %q", id, last.Command, last.State, last.Outputs["left"], command, holdrecord.LeftUnchanged)
	}
	if _, ok := s.journal(id).Latest(command, holdrecord.StateDone); ok {
		s.t.Fatalf("hold %s holds a done %s beside its refusal", id, command)
	}
}

// endRefusedHold ends hold id after a refusal by its admitted path: from prepare, its abort; held,
// its release over an unchanged stop, else its abort after the stop. Either way the row reads
// released under id.
func (s *stack) endRefusedHold(id, reason string) {
	s.t.Helper()
	switch row := s.row(); {
	case row.HoldID != id:
		s.t.Fatalf("the row is %s under %s, not under the refused hold %s", row.Phase, row.HoldID, id)
	case row.Phase == natsgrant.OperatorPhaseReleased:
		return
	case row.Phase == natsgrant.OperatorPhasePrepare:
		s.abortFromPrepare(id, reason)
	default:
		if r := s.hold("release", "--hold", id, "--reason", reason); r.code == 0 {
			s.requireReleased(id, holdrecord.CommandRelease)
			return
		}
		if r := s.hold("abort", "--hold", id, "--reason", reason); r.code != 0 {
			s.t.Fatalf("hold abort --hold %s exited %d: %s", id, r.code, r.stderr)
		}
		s.requireReleased(id, holdrecord.CommandAbort)
	}
}

// jsreadSubjects are the records each subject of stream that filter matches holds, read as jsread
// once the row is released.
func (s *stack) jsreadSubjects(stream, filter string) map[string]uint64 {
	s.t.Helper()
	if row := s.row(); row.Phase != natsgrant.OperatorPhaseReleased {
		s.t.Fatalf("a jsread readback while the row is %s", row.Phase)
	}
	nc := s.jsread()
	defer nc.Close()
	ctx, cancel := context.WithTimeout(s.t.Context(), time.Minute)
	defer cancel()
	return subjectCounts(s.t, ctx, nc, stream, filter)
}

// mapsEqual reports whether two subject counts are the same, an absent map the empty one.
func mapsEqual(a, b map[string]uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}

// stampCurrent stamps every declared store that is there with this head's topology stamps, as a
// completed route left them.
func (a *admin) stampCurrent(ctx context.Context) {
	a.t.Helper()
	version, inputs := appliedStamps()
	for _, stream := range streamset.Declared(a.settings) {
		if stream.Transient {
			continue
		}
		if _, err := a.legacy.StreamInfo(stream.Name, nats.Context(ctx)); err != nil {
			continue
		}
		a.update(ctx, stream.Name, func(config *nats.StreamConfig) {
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[topology.VersionMetadataKey] = version
			config.Metadata[topology.InputsMetadataKey] = inputs
		})
	}
}
