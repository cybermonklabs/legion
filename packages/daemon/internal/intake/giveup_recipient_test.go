package intake

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// failedEventCase is one event whose handling fails: where it came from and what the intake decoded.
type failedEventCase struct {
	name, consumer, subject string
	data                    []byte
	decoded                 decodedMessage
}

// A wake report, a hand-off and a stored notice are each for one agent: the claim that holds the role
// or the session it names. Where no claim holds it, no agent can act on it, so the daemon drops it at
// its first failure, as it drops an event that no Legion issue owns: it terminates it, keeps no
// record, queues no notice and logs the dropped warning. An open failure of one that the sweep gives
// up is dropped the same way.
//
// The controls. Where the architect of CAPTURE-3 holds the role or the session, the same failure keeps
// an open failure and is retried, and its give-up, at the bound or by the sweep, keeps its record and
// is told to that architect. That holds on the project's own wake subject too. A project event and the
// rank event of a watched issue of another project name no agent and no issue: the project owns them,
// so their failure keeps its record and is retried, and their give-up keeps its record.
func TestAFailedEventForAnAgentNoClaimHoldsIsDroppedAtOnce(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	roleWake := envelopeJSON(t, "envoy-wake-role", "envoy",
		fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, architectClaim, first.UnixMilli()))
	sessionWake := envelopeJSON(t, "envoy-wake-session", "envoy",
		fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, architectSession, first.UnixMilli()))
	ownWakeSubject, err := listenerwire.ProjectWakeSubject("CAPTURE", false)
	if err != nil {
		t.Fatal(err)
	}
	const noticeID = "a-stored-notice-of-row-41"
	keptSubject := keptNoticePrefix + "CAPTURE." + architectClaim
	keptBody := []byte(`{"original_topic":"notifications.role.CAPTURE.` + architectClaim + `","event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21041",` +
		`"reason":"expired","payload_summary":"design-approved on CAPTURE-3","payload":"{\"kind\":\"design-approved\",\"version\":3}",` +
		`"dedupe_key":"legion-outbox:41","source":"agent","source_session":""}`)
	kept, err := decodeKeptNotice(keptSubject, "CAPTURE", noticeID, keptBody)
	if _, ok := kept.Fact.(KeptNotice); err != nil || !ok {
		t.Fatalf("UNKNOWN: the stored notice decodes to %+v (%v), no stored notice, so no case tests one", kept, err)
	}
	wake := func(subject string, data []byte) decodedMessage {
		t.Helper()
		decoded, err := decodeMessage(subject, "CAPTURE", data, nil)
		if _, ok := decoded.Fact.(ListenerWake); err != nil || !ok {
			t.Fatalf("UNKNOWN: the wake report on %s decodes to %+v (%v), no wake, so no case tests one", subject, decoded, err)
		}
		return decoded
	}
	for _, tc := range []failedEventCase{
		{name: "wake report for a role", consumer: wakeConsumerName("CAPTURE"), subject: legionWakeSubject, data: roleWake,
			decoded: wake(legionWakeSubject, roleWake)},
		{name: "wake report for a session", consumer: wakeConsumerName("CAPTURE"), subject: legionWakeSubject, data: sessionWake,
			decoded: wake(legionWakeSubject, sessionWake)},
		{name: "wake report on the project's own wake subject", consumer: consumernames.DaemonConsumerName("CAPTURE", consumernames.DaemonProjectWake),
			subject: ownWakeSubject, data: roleWake, decoded: wake(ownWakeSubject, roleWake)},
		{name: "hand-off", consumer: handoffConsumerName(captureToken), subject: listenerwire.LegionHandoffSubject(captureToken, architectSession),
			data: handoffJSON(t, captureToken, architectSession), decoded: decodedMessage{Source: "agent", EventID: "evt-1"}},
		{name: "stored notice", consumer: keptConsumerName("CAPTURE"), subject: keptSubject, data: keptBody, decoded: kept},
	} {
		for _, way := range []struct {
			name                string
			owned, bound, swept bool
		}{
			{name: "no owner"},
			{name: "no owner, swept", swept: true},
			{name: "owned (control)", owned: true},
			{name: "owned, at the bound (control)", owned: true, bound: true},
			{name: "owned, swept (control)", owned: true, swept: true},
		} {
			t.Run(tc.name+", "+way.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				if way.owned {
					seedArchitect(t, pool)
				}
				logs := &lockedBuffer{}
				delivery, queued := failEvent(t, pool, logs, tc, first, way.bound, way.swept)
				acks, terms, naks := delivery.asked()
				switch {
				case !way.owned:
					if !way.swept && (acks != 0 || terms != 1 || len(naks) != 0) {
						t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at its first failure and no retry:\n%s", acks, terms, naks, logs)
					}
					requireNothingKept(t, pool, queued)
					requireLogLine(t, logs, "level=WARN", droppedFailedEventLine, "subject="+tc.subject)
				case !way.bound && !way.swept:
					requireRetried(t, pool, logs, tc, delivery, queued)
				default:
					reason := record.GiveUpBound
					if way.swept {
						reason = record.GiveUpConsumerMovedPast
					} else if acks != 0 || terms != 1 || len(naks) != 0 {
						t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at the bound:\n%s", acks, terms, naks, logs)
					}
					if given, found := intakeRecordOf(t, pool, tc.consumer, 90); !found || !given.GivenUp() || given.GiveUpReason != reason {
						t.Fatalf("the event's record = %+v (found %t), want it kept, given up as %q:\n%s", given, found, reason, logs)
					}
					var notices int
					var issue, claimed string
					if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(issue), ''), coalesce(max(payload->>'claim'), '')
						from outbox where kind = 'notice' and payload->>'kind' = 'event-given-up'`).Scan(&notices, &issue, &claimed); err != nil {
						t.Fatal(err)
					}
					if rows := outboxRows(t, pool); notices != 1 || issue != "CAPTURE-3" || claimed != architectClaim || rows != queued+1 {
						t.Errorf("the give-up queued %d outbox rows, %d give-up notices, to %q by claim %q; want one notice, to CAPTURE-3's architect, claim %s",
							rows-queued, notices, issue, claimed, architectClaim)
					}
				}
			})
		}
	}
	for _, tc := range []failedEventCase{
		{name: "project.updated", consumer: consumernames.DaemonConsumerName("CAPTURE", consumernames.DaemonProject),
			subject: projectEventSubject("CAPTURE", "project.updated"), data: envelopeJSON(t, "dispatch-5", "dispatch", `{}`),
			decoded: decodedMessage{Source: "dispatch", EventID: rankEventID("CAPTURE", "dispatch-5")}},
		{name: "project.access_changed", consumer: consumernames.DaemonConsumerName("CAPTURE", consumernames.DaemonProjectAccess),
			subject: projectEventSubject("CAPTURE", "project.access_changed"), data: envelopeJSON(t, "dispatch-6", "dispatch", `{}`),
			decoded: decodedMessage{Source: "dispatch", EventID: rankEventID("CAPTURE", "dispatch-6")}},
		{name: "rank event of a watched issue of another project", consumer: dispatchConsumerName("CAPTURE"),
			subject: "notifications.dispatch.issue.OTHER-1.issue.updated", data: envelopeJSON(t, "dispatch-9", "dispatch", `{}`),
			decoded: decodedMessage{Source: "dispatch", EventID: rankEventID("CAPTURE", "dispatch-9"), Fact: ForeignIssue{Key: "OTHER-1", Seq: 9}, IssueKey: "OTHER-1"}},
	} {
		for _, bound := range []bool{false, true} {
			name := tc.name + ", no issue (control)"
			if bound {
				name = tc.name + ", no issue, at the bound (control)"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				logs := &lockedBuffer{}
				delivery, queued := failEvent(t, pool, logs, tc, first, bound, false)
				if !bound {
					requireRetried(t, pool, logs, tc, delivery, queued)
					return
				}
				if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
					t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at the bound:\n%s", acks, terms, naks, logs)
				}
				if given, found := intakeRecordOf(t, pool, tc.consumer, 90); !found || !given.GivenUp() || given.GiveUpReason != record.GiveUpBound {
					t.Errorf("the event's record = %+v (found %t), want it kept, given up at the bound:\n%s", given, found, logs)
				}
				if rows := outboxRows(t, pool); rows != queued {
					t.Errorf("the give-up queued %d outbox rows, want none: no agent and no issue owns the event", rows-queued)
				}
				if line := logLine(logs.String(), droppedFailedEventLine); line != "" {
					t.Errorf("the project's event was dropped: %s", line)
				}
			})
		}
	}
}

// failEvent fails the handling of tc's event, delivered as stream message 90: once, where bound gives
// up at the first failure, or where swept gives up by the sweep an open failure of it. It returns the
// delivery and the count of outbox rows queued before the failure.
func failEvent(t *testing.T, pool *pgxpool.Pool, logs *lockedBuffer, tc failedEventCase, first time.Time, bound, swept bool) (*fakeDelivery, int) {
	t.Helper()
	now := first
	if swept {
		now = first.Add(time.Minute)
	}
	run := productionRun(t, pool, logs, clocktest.New(now))
	if bound {
		run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 1, 0
	}
	delivery := newDelivery(t, tc.consumer, tc.subject, tc.data, 90, first)
	queued := outboxRows(t, pool)
	if !swept {
		run.failed(t.Context(), delivery, &delivery.metadata, tc.decoded, nakOutcome("apply the event", "nak the event", errAlwaysFails))
		return delivery, queued
	}
	open := seedOpenFailure(t, pool, run.intakeMessage(delivery, &delivery.metadata, tc.decoded.Source, tc.decoded.EventID), first)
	if err := (&failureSweep{spec: run.spec, pool: run.pool}).giveUpPassed(t.Context(), []int64{open.ID}, first.Add(time.Second), 90); err != nil {
		t.Fatalf("the sweep of the open failure: %v", err)
	}
	return delivery, queued
}

// requireRetried fails unless the event's first failure was naked for a retry and kept as an open
// failure, with nothing queued and no drop.
func requireRetried(t *testing.T, pool *pgxpool.Pool, logs *lockedBuffer, tc failedEventCase, delivery *fakeDelivery, queued int) {
	t.Helper()
	if acks, terms, naks := delivery.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
		t.Errorf("the event asked %d acks, %d terms and naks %v, want one nak and a retry:\n%s", acks, terms, naks, logs)
	}
	if failure, found := intakeRecordOf(t, pool, tc.consumer, 90); !found || failure.GivenUp() || failure.Deliveries != 1 {
		t.Errorf("the event's record = %+v (found %t), want the open failure of its first delivery:\n%s", failure, found, logs)
	}
	if rows := outboxRows(t, pool); rows != queued {
		t.Errorf("the failure queued %d outbox rows, want none before a give-up", rows-queued)
	}
}

// seedClaimOf adds a working claim of issue as role, in session, under the token the daemon gives it:
// legion-<project token>-<issue>-<role>. The claim holds that role and that session, so a failed wake
// report, hand-off or stored notice for either keeps its record (failedEventClaim). It records no
// issue.
func seedClaimOf(t testing.TB, pool *pgxpool.Pool, issue, role, session string) {
	t.Helper()
	project, err := claim.ProjectToken(claim.ProjectOfKey(issue))
	if err != nil {
		t.Fatal(err)
	}
	token := "legion-" + project + "-" + strings.ToLower(issue) + "-" + role
	if _, err := pool.Exec(context.Background(), `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, serving_generation,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, $4, 1, $5, $6, 'working', 1, 0, 0, 0, 0)`,
		token, project, issue, role, session, "/sessions/"+token+".jsonl"); err != nil {
		t.Fatalf("seed the claim %s in session %s: %v", token, session, err)
	}
}

// The project's controller holds no issue. A wake report, a hand-off or a stored notice for it is for
// the agent that can act on it: the controller claim the daemon launched, or the controller an operator
// launched, which holds no claim and whose registered session the project's controllers row names. Its
// failure keeps its record and is retried. Its give-up, at the bound or by the sweep, keeps its record
// and tells nobody, since the give-up notice goes to an issue's agent and the controller has no issue.
//
// The control: a controllers row that no controller registered with names no session, so no agent can
// act on the event, and the daemon drops it at its first failure, with no record and the dropped warning.
func TestAFailedEventForTheControllerKeepsItsRecordAndTellsNobody(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	controller := string(claim.ControllerToken(captureToken))
	const controllerSession = "ses-controller"
	roleWake := envelopeJSON(t, "envoy-wake-controller-role", "envoy",
		fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, controller, first.UnixMilli()))
	sessionWake := envelopeJSON(t, "envoy-wake-controller-session", "envoy",
		fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, controllerSession, first.UnixMilli()))
	const noticeID = "a-stored-notice-of-row-42"
	keptSubject := keptNoticePrefix + "CAPTURE." + controller
	keptBody := []byte(`{"original_topic":"notifications.role.CAPTURE.` + controller + `","event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21042",` +
		`"reason":"expired","payload_summary":"triage","payload":"{\"kind\":\"triage\"}",` +
		`"dedupe_key":"legion-outbox:42","source":"agent","source_session":""}`)
	kept, err := decodeKeptNotice(keptSubject, "CAPTURE", noticeID, keptBody)
	if _, ok := kept.Fact.(KeptNotice); err != nil || !ok {
		t.Fatalf("UNKNOWN: the stored notice decodes to %+v (%v), no stored notice, so no case tests one", kept, err)
	}
	wake := func(data []byte) decodedMessage {
		t.Helper()
		decoded, err := decodeMessage(legionWakeSubject, "CAPTURE", data, nil)
		if _, ok := decoded.Fact.(ListenerWake); err != nil || !ok {
			t.Fatalf("UNKNOWN: the wake report %s decodes to %+v (%v), no wake, so no case tests one", data, decoded, err)
		}
		return decoded
	}
	events := []failedEventCase{
		{name: "wake report for the controller's role", consumer: wakeConsumerName("CAPTURE"), subject: legionWakeSubject, data: roleWake,
			decoded: wake(roleWake)},
		{name: "wake report for the controller's session", consumer: wakeConsumerName("CAPTURE"), subject: legionWakeSubject, data: sessionWake,
			decoded: wake(sessionWake)},
		{name: "hand-off to the controller's session", consumer: handoffConsumerName(captureToken),
			subject: listenerwire.LegionHandoffSubject(captureToken, controllerSession), data: handoffJSON(t, captureToken, controllerSession),
			decoded: decodedMessage{Source: "agent", EventID: "evt-1"}},
		{name: "stored notice for the controller's role", consumer: keptConsumerName("CAPTURE"), subject: keptSubject, data: keptBody, decoded: kept},
	}
	for _, holder := range []struct {
		name  string
		seed  func(*testing.T, *pgxpool.Pool)
		owned bool
	}{
		{name: "the controller claim the daemon launched", seed: func(t *testing.T, pool *pgxpool.Pool) {
			t.Helper()
			if _, err := pool.Exec(t.Context(), `insert into claims
				(token, project, tree, issue, role, generation, session, session_file, state, serving_generation,
				 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, '', '', 'controller', 1, $3, '/sessions/controller.jsonl', 'working', 1, 0, 0, 0, 0)`,
				controller, captureToken, controllerSession); err != nil {
				t.Fatalf("seed the controller claim: %v", err)
			}
		}, owned: true},
		{name: "the controller an operator launched", seed: registerCaptureController, owned: true},
		{name: "a controller no one registered (control)", seed: func(t *testing.T, pool *pgxpool.Pool) {
			t.Helper()
			if _, err := pool.Exec(t.Context(), `insert into controllers (project, capability_hash, generation) values ($1, $2, 1)`,
				captureToken, []byte("capability")); err != nil {
				t.Fatalf("mint CAPTURE's controller capability: %v", err)
			}
		}},
	} {
		for _, tc := range events {
			for _, way := range []struct {
				name         string
				bound, swept bool
			}{
				{name: "first failure"},
				{name: "at the bound", bound: true},
				{name: "swept", swept: true},
			} {
				if !holder.owned && way.bound {
					continue
				}
				t.Run(holder.name+", "+tc.name+", "+way.name, func(t *testing.T) {
					t.Parallel()
					pool := migratedPool(t)
					holder.seed(t, pool)
					logs := &lockedBuffer{}
					delivery, queued := failEvent(t, pool, logs, tc, first, way.bound, way.swept)
					acks, terms, naks := delivery.asked()
					switch {
					case !holder.owned:
						if !way.swept && (acks != 0 || terms != 1 || len(naks) != 0) {
							t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at its first failure and no retry:\n%s", acks, terms, naks, logs)
						}
						requireNothingKept(t, pool, queued)
						requireLogLine(t, logs, "level=WARN", droppedFailedEventLine, "subject="+tc.subject)
					case !way.bound && !way.swept:
						requireRetried(t, pool, logs, tc, delivery, queued)
					default:
						reason := record.GiveUpBound
						if way.swept {
							reason = record.GiveUpConsumerMovedPast
						} else if acks != 0 || terms != 1 || len(naks) != 0 {
							t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at the bound:\n%s", acks, terms, naks, logs)
						}
						if given, found := intakeRecordOf(t, pool, tc.consumer, 90); !found || !given.GivenUp() || given.GiveUpReason != reason {
							t.Errorf("the event's record = %+v (found %t), want it kept, given up as %q:\n%s", given, found, reason, logs)
						}
						if rows := outboxRows(t, pool); rows != queued {
							t.Errorf("the give-up queued %d outbox rows, want none: the controller holds no issue whose agent is told", rows-queued)
						}
						if line := logLine(logs.String(), droppedFailedEventLine); line != "" {
							t.Errorf("the controller's event was dropped: %s", line)
						}
					}
				})
			}
		}
	}
}

// A failed event whose subject names no issue and is no wake report, hand-off, stored notice or project
// event has no owner: no Legion issue owns it, no claim holds it, and it is none of the project's
// events. The daemon drops it at its first failure, as it drops every event that no one owns: it
// terminates it, keeps no record, queues no notice and logs the dropped warning. An open failure of one
// that the sweep gives up is dropped the same way. The controls, a project event and the rank event of
// a watched issue of another project, which keep their record, are in
// TestAFailedEventForAnAgentNoClaimHoldsIsDroppedAtOnce.
func TestAFailedEventThatNamesNoIssueAgentOrProjectEventIsDroppedAtOnce(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []failedEventCase{
		{name: "a Dispatch server event of the retired consumer", consumer: "legion-go-CAPTURE-dispatch-server",
			subject: "notifications.dispatch.server.started", data: envelopeJSON(t, "dispatch-server-started-1", "dispatch", `{}`),
			decoded: decodedMessage{Source: "dispatch", EventID: "dispatch-server-started-1"}},
		{name: "a Legion subject of the project that is no wake subject", consumer: wakeConsumerName("CAPTURE"),
			subject: "notifications.legion.capture.status", data: envelopeJSON(t, "envoy-status-1", "envoy", `{}`),
			decoded: decodedMessage{Source: "envoy", EventID: "envoy-status-1"}},
	} {
		for _, swept := range []bool{false, true} {
			name := tc.name
			if swept {
				name += ", swept"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				seedArchitect(t, pool)
				logs := &lockedBuffer{}
				delivery, queued := failEvent(t, pool, logs, tc, first, false, swept)
				if acks, terms, naks := delivery.asked(); !swept && (acks != 0 || terms != 1 || len(naks) != 0) {
					t.Errorf("the event asked %d acks, %d terms and naks %v, want one term at its first failure and no retry:\n%s", acks, terms, naks, logs)
				}
				requireNothingKept(t, pool, queued)
				requireLogLine(t, logs, "level=WARN", droppedFailedEventLine, "subject="+tc.subject)
			})
		}
	}
}
