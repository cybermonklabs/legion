//go:build recipientorder && testhooks

// This file also needs the tags multiprocess and twobuild. The build line leaves them out, because
// //tools/tagged-tests refuses a line that names its tag beside any tag but testhooks.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const recipientOrderPrevious = "aa4eb952116edd592e90481a8c79e8a7d04e64ee"

func TestThePreviousPublisherDeliversHeadEventsWithRecipientsAtCommitUnset(t *testing.T) {
	t.Parallel()
	builds := recipientOrderBuilds(t)
	run := newRecipientOrderRun(t, builds)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	run.process("previous-holder", previous)
	recipientOrderPublisher(t, builds.database, previous)
	current := builds.launchCurrent(t, builds.databaseURL(t), map[string]string{"DISPATCH_ROLES": "api"})
	waitTwoBuildHealthy(t, current)
	run.process("head-writer", current)
	recipientOrderSetting(t, current, "")
	run.facts["recipients_at_commit"] = "unset"

	const routeA = "recipient-order-route-a"
	const routeB = "recipient-order-route-b"
	const follower = "recipient-order-follower"
	project := uniqueProjectKey(t, "ROU")
	current.createProject(t, project, "Recipients with the setting unset")
	issue, _ := current.createIssueIn(t, project, "An old publisher reads the new writer's events", "The writer is a person.")
	run.route(current, issue, "session:"+routeA)
	ask := run.postID(current, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Keep the drafts?",
		"options": []map[string]string{
			{"label": "Keep them", "description": "Keep the drafts."},
			{"label": "Drop them", "description": "Drop the drafts."},
		},
	})
	run.follow(current, ask, follower, true)
	controlID := run.postID(current, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The old holder can deliver the stable route."})
	control := recipientOrderEventOf(t, builds.database, "comment.created", controlID)
	waitForEveryEventPublished(t, builds.database)
	run.facts["positive_control"] = control
	controlStorage := run.stored()
	run.subjects(controlStorage, control, contracts.LegacyAgentSubject(routeA))
	if copies := run.copies(controlStorage, control, contracts.LegacyAgentSubject(routeA)); len(copies) != 1 {
		run.productFatalf("positive control: old publisher stored %d route-A copies for %s, want exactly one", len(copies), routeA)
	}
	recipientOrderPublisher(t, builds.database, previous)
	defer func() { _ = previous.Cmd.Process.Signal(syscall.SIGCONT) }()
	recipientOrderStopProcess(t, previous)

	firstID := run.postID(current, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The first comment with the setting unset."})
	first := recipientOrderEventOf(t, builds.database, "comment.created", firstID)
	secondID := run.postID(current, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The second comment with the setting unset."})
	second := recipientOrderEventOf(t, builds.database, "comment.created", secondID)
	run.send(current, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Keep them"}, "text": "Keep the drafts.", "expected_edited_at": nil,
	}, http.StatusOK)
	answer := recipientOrderEventOf(t, builds.database, "ask.answered", ask)
	events := []recipientOrderEvent{first, second, answer}
	run.facts["target_events"] = events
	if first.Issue != issue || second.Issue != issue || answer.Issue != issue || first.ID >= second.ID || second.ID >= answer.ID || first.Seq >= second.Seq || second.Seq >= answer.Seq {
		t.Fatalf("schedule: target events are not in one owner's order: %+v", events)
	}
	recipientOrderRequireUnrecorded(t, builds.database, first.ID, second.ID, answer.ID)
	run.requireUnmarked(builds.database, control.ID, first.ID, second.ID, answer.ID)
	run.requireNoRecipientRows(builds.database, first.ID, second.ID, answer.ID)
	run.requireNoCommitRows(builds.database, control.ID, first.ID, second.ID, answer.ID)
	before := run.stored()
	for _, event := range events {
		if copies := run.copies(before, event, ""); len(copies) != 0 {
			t.Fatalf("schedule: stopped holder already stored event %d: %+v", event.ID, copies)
		}
	}
	run.route(current, issue, "session:"+routeB)
	if got := recipientOrderRoute(t, builds.database, issue); got != "session:"+routeB {
		t.Fatalf("schedule: moved route = %q, want session:%s", got, routeB)
	}
	run.facts["route_move"] = map[string]string{"from": routeA, "to": routeB}
	recipientOrderRequireUnrecorded(t, builds.database, first.ID, second.ID, answer.ID)
	previous.signal(t, syscall.SIGCONT)
	waitForEveryEventPublished(t, builds.database)
	stop(t, previous, current)
	recipientOrderConnectionsClosed(t, builds)
	stored := run.stored()
	run.subjects(stored, control, contracts.LegacyAgentSubject(routeA))
	run.subjects(stored, first, contracts.LegacyAgentSubject(routeB))
	run.subjects(stored, second, contracts.LegacyAgentSubject(routeB))
	run.subjects(stored, answer, contracts.LegacyAgentSubject(routeB), contracts.LegacyAgentSubject(follower))
	run.topics(stored, control, first, second, answer)
	var last uint64
	for _, event := range events {
		copies := run.copies(stored, event, contracts.LegacyAgentSubject(routeB))
		if len(copies) != 1 {
			continue
		}
		if copies[0].Sequence <= last {
			run.productErrorf("destination order: event %d owner sequence %d reached %s at %d after stream sequence %d", event.ID, event.Seq, routeB, copies[0].Sequence, last)
		}
		last = copies[0].Sequence
	}
	run.requireUnmarked(builds.database, control.ID, first.ID, second.ID, answer.ID)
	run.requireNoCommitRows(builds.database, control.ID, first.ID, second.ID, answer.ID)
	run.facts["assertions_reached"] = true
}

func TestThePreviousPublisherKeepsAHeadCommittedRouteAfterItMoves(t *testing.T) {
	t.Parallel()
	recipientOrderCommittedCopy(t, "route")
}

func TestThePreviousPublisherKeepsAHeadCommittedFollowerAfterItLeaves(t *testing.T) {
	t.Parallel()
	recipientOrderCommittedCopy(t, "follower")
}

func recipientOrderCommittedCopy(t *testing.T, reason string) {
	t.Helper()
	builds := recipientOrderBuilds(t)
	run := newRecipientOrderRun(t, builds)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	run.process("previous-holder", previous)
	recipientOrderPublisher(t, builds.database, previous)
	current := builds.launchCurrent(t, builds.databaseURL(t), map[string]string{
		"DISPATCH_ROLES": "api", "DISPATCH_RECIPIENTS_AT_COMMIT": "on",
	})
	waitTwoBuildHealthy(t, current)
	run.process("head-writer", current)
	recipientOrderSetting(t, current, "on")
	run.facts["recipients_at_commit"], run.facts["recipient_reason"] = "on", reason

	const session = "recipient-order-committed"
	controlSession := session
	if reason == "follower" {
		controlSession = "recipient-order-route-control"
	}
	project := uniqueProjectKey(t, "ROM")
	current.createProject(t, project, "Committed recipients")
	issue, _ := current.createIssueIn(t, project, "An old publisher owes the committed session", "The writer is a person.")
	run.route(current, issue, "session:"+controlSession)
	var ask string
	if reason == "follower" {
		ask = run.postID(current, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Keep the drafts?",
			"options": []map[string]string{
				{"label": "Keep them", "description": "Keep the drafts."},
				{"label": "Drop them", "description": "Drop the drafts."},
			},
		})
		run.follow(current, ask, session, true)
	}
	controlID := run.postID(current, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The old publisher delivers a stable route."})
	control := recipientOrderEventOf(t, builds.database, "comment.created", controlID)
	controls := []recipientOrderEvent{control}
	if reason == "follower" {
		controlAsk := run.postID(current, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Keep the control drafts?",
			"options": []map[string]string{
				{"label": "Keep them", "description": "Keep the drafts."},
				{"label": "Drop them", "description": "Drop the drafts."},
			},
		})
		run.follow(current, controlAsk, session, true)
		run.send(current, http.MethodPost, "/api/v1/asks/"+controlAsk+"/answer", map[string]any{
			"selected": []string{"Keep them"}, "text": "The old publisher delivers a stable follow.", "expected_edited_at": nil,
		}, http.StatusOK)
		controls = append(controls, recipientOrderEventOf(t, builds.database, "ask.answered", controlAsk))
		run.facts["follower_positive_control"] = controls[1]
	}
	waitForEveryEventPublished(t, builds.database)
	run.facts["positive_control"] = control
	controlStorage := run.stored()
	run.subjects(controlStorage, control, contracts.LegacyAgentSubject(controlSession))
	if copies := run.copies(controlStorage, control, contracts.LegacyAgentSubject(controlSession)); len(copies) != 1 {
		run.productFatalf("positive control: old publisher stored %d route copies for %s, want exactly one", len(copies), controlSession)
	}
	if reason == "follower" {
		run.subjects(controlStorage, controls[1], contracts.LegacyAgentSubject(controlSession), contracts.LegacyAgentSubject(session))
		if copies := run.copies(controlStorage, controls[1], contracts.LegacyAgentSubject(session)); len(copies) != 1 {
			run.productFatalf("positive control: old publisher stored %d answer copies for follower %s, want exactly one", len(copies), session)
		}
	}
	recipientOrderPublisher(t, builds.database, previous)
	defer func() { _ = previous.Cmd.Process.Signal(syscall.SIGCONT) }()
	recipientOrderStopProcess(t, previous)

	var event recipientOrderEvent
	if reason == "route" {
		comment := run.postID(current, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The committed route is still owed."})
		event = recipientOrderEventOf(t, builds.database, "comment.created", comment)
	} else {
		run.send(current, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
			"selected": []string{"Keep them"}, "text": "The committed follower is still owed.", "expected_edited_at": nil,
		}, http.StatusOK)
		event = recipientOrderEventOf(t, builds.database, "ask.answered", ask)
	}
	run.facts["committed_event"] = event
	var marked bool
	var rows int
	if err := builds.database.Pool.QueryRow(run.ctx, `
		select exists (select from event_recipients_written where event_id = $1),
		       (select count(*) from event_recipients where event_id = $1
		        and addressee_kind = 'session' and addressee = $2 and reason = $3 and at_commit)
	`, event.ID, session, reason).Scan(&marked, &rows); err != nil {
		t.Fatalf("schedule: read committed mark and recipient of head event %d: %v", event.ID, err)
	}
	if !marked || rows != 1 {
		run.productFatalf("committed recipient: head event %d has mark %t and %d %s rows for %s; want a mark and one row", event.ID, marked, rows, reason, session)
	}
	run.facts["committed_recipient"] = map[string]any{
		"event": event.ID, "session": session, "marked": marked, "at_commit_rows": rows, "reason": reason,
	}
	if reason == "route" {
		run.route(current, issue, "")
		if got := recipientOrderRoute(t, builds.database, issue); got != "" {
			t.Fatalf("schedule: route after removal = %q, want empty", got)
		}
	} else {
		run.follow(current, ask, session, false)
		var follows bool
		if err := builds.database.Pool.QueryRow(run.ctx, `select exists (select from ask_followers where ask_id = $1 and session_id = $2)`, ask, session).Scan(&follows); err != nil || follows {
			t.Fatalf("schedule: session %s still follows ask %s: %t (%v), want removed", session, ask, follows, err)
		}
	}
	recipientOrderRequireUnrecorded(t, builds.database, event.ID)
	if copies := run.copies(run.stored(), event, ""); len(copies) != 0 {
		t.Fatalf("schedule: stopped publisher already stored the target event: %+v", copies)
	}
	previous.signal(t, syscall.SIGCONT)
	waitForEveryEventPublished(t, builds.database)
	stop(t, previous, current)
	recipientOrderConnectionsClosed(t, builds)
	stored := run.stored()
	run.subjects(stored, control, contracts.LegacyAgentSubject(controlSession))
	recipients := []string{contracts.LegacyAgentSubject(session)}
	if reason == "follower" {
		run.subjects(stored, controls[1], contracts.LegacyAgentSubject(controlSession), contracts.LegacyAgentSubject(session))
		recipients = append(recipients, contracts.LegacyAgentSubject(controlSession))
	}
	run.subjects(stored, event, recipients...)
	run.topics(stored, append(controls, event)...)
	if copies := run.copies(stored, event, contracts.LegacyAgentSubject(session)); len(copies) != 1 {
		run.productErrorf("committed recipient lost: previous publisher stored event %d owner sequence %d for %s %d times; want exactly once despite the later %s removal", event.ID, event.Seq, session, len(copies), reason)
	}
	run.facts["assertions_reached"] = true
}

func TestTheHeadPublisherOrdersPreviousEventsWithRecipientsAtCommitUnset(t *testing.T) {
	t.Parallel()
	builds := recipientOrderBuilds(t)
	run := newRecipientOrderRun(t, builds)
	dispatchSlots.reserve(t, 2)
	holder := builds.launchCurrent(t, builds.databaseURL(t), nil)
	waitTwoBuildHealthy(t, holder)
	run.process("head-holder", holder)
	recipientOrderSetting(t, holder, "")
	recipientOrderPublisher(t, builds.database, holder)
	writer := builds.startPrevious(t, map[string]string{"DISPATCH_ROLES": "api"})
	run.process("previous-writer", writer)
	const session = "recipient-order-old-writes"
	project := uniqueProjectKey(t, "ROO")
	writer.createProject(t, project, "Previous writes under the new holder")
	issue, _ := writer.createIssueIn(t, project, "The destination keeps owner order", "The previous release writes.")
	run.route(writer, issue, "session:"+session)
	controlID := run.postID(writer, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The head holder delivers a stable route."})
	control := recipientOrderEventOf(t, builds.database, "comment.created", controlID)
	waitForEveryEventPublished(t, builds.database)
	controlStorage := run.stored()
	run.facts["positive_control"] = control
	run.subjects(controlStorage, control, contracts.LegacyAgentSubject(session))
	if copies := run.copies(controlStorage, control, contracts.LegacyAgentSubject(session)); len(copies) != 1 {
		run.productFatalf("positive control: head stored %d route copies for %s, want exactly one", len(copies), session)
	}
	recipientOrderPublisher(t, builds.database, holder)
	defer func() { _ = holder.Cmd.Process.Signal(syscall.SIGCONT) }()
	recipientOrderStopProcess(t, holder)
	firstID := run.postID(writer, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The previous release's first comment."})
	first := recipientOrderEventOf(t, builds.database, "comment.created", firstID)
	secondID := run.postID(writer, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The previous release's second comment."})
	second := recipientOrderEventOf(t, builds.database, "comment.created", secondID)
	if first.Issue != issue || second.Issue != issue || first.ID >= second.ID || first.Seq >= second.Seq {
		t.Fatalf("schedule: previous events are not in one owner's order: %+v and %+v", first, second)
	}
	recipientOrderRequireUnrecorded(t, builds.database, first.ID, second.ID)
	run.requireUnmarked(builds.database, control.ID, first.ID, second.ID)
	run.requireNoCommitRows(builds.database, control.ID, first.ID, second.ID)
	run.facts["earlier_event"], run.facts["later_event"] = first, second
	run.facts["recipients_at_commit"] = "unset"
	holder.signal(t, syscall.SIGCONT)
	waitForEveryEventPublished(t, builds.database)
	stop(t, holder, writer)
	recipientOrderConnectionsClosed(t, builds)
	stored := run.stored()
	run.topics(stored, control, first, second)
	var last uint64
	for _, event := range []recipientOrderEvent{control, first, second} {
		run.subjects(stored, event, contracts.LegacyAgentSubject(session))
		copies := run.copies(stored, event, contracts.LegacyAgentSubject(session))
		if len(copies) != 1 {
			continue
		}
		if copies[0].Sequence <= last {
			run.productErrorf("destination order: event %d owner sequence %d reached %s at %d after stream sequence %d", event.ID, event.Seq, session, copies[0].Sequence, last)
		}
		last = copies[0].Sequence
	}
	run.requireUnmarked(builds.database, control.ID, first.ID, second.ID)
	run.requireNoCommitRows(builds.database, control.ID, first.ID, second.ID)
	run.facts["assertions_reached"] = true
}

func TestAHeadSuccessorKeepsCommittedRecipientsAfterALostRecord(t *testing.T) {
	t.Parallel()
	builds := recipientOrderBuilds(t)
	run := newRecipientOrderRun(t, builds)
	dispatchSlots.reserve(t, 2)
	const application = "recipient-order-first-head"
	holder := builds.launchCurrent(t, releaseDSN(t, builds.databaseURL(t), "application_name", application), nil)
	waitTwoBuildHealthy(t, holder)
	run.process("first-head-holder", holder)
	// The setting decides what a write records. A publisher obeys a mark without it.
	recipientOrderSetting(t, holder, "")
	recipientOrderPublisher(t, builds.database, holder)
	writer := builds.launchCurrent(t, builds.databaseURL(t), map[string]string{
		"DISPATCH_ROLES": "api", "DISPATCH_RECIPIENTS_AT_COMMIT": "on",
	})
	waitTwoBuildHealthy(t, writer)
	run.process("head-writer", writer)
	recipientOrderSetting(t, writer, "on")
	const session = "recipient-order-live-party"
	const follower = "recipient-order-left-follower"
	project := uniqueProjectKey(t, "ROL")
	writer.createProject(t, project, "Committed recipients after a lost record")
	issue, _ := writer.createIssueIn(t, project, "The earlier copy cannot arrive after the later copy", "No session authored this spec.")
	ask := run.postID(writer, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Keep the drafts?",
		"options": []map[string]string{
			{"label": "Keep them", "description": "Keep the drafts."},
			{"label": "Drop them", "description": "Drop the drafts."},
		},
	})
	run.follow(writer, ask, follower, true)
	waitForEveryEventPublished(t, builds.database)
	recipientOrderPublisher(t, builds.database, holder)
	defer func() { _ = holder.Cmd.Process.Signal(syscall.SIGCONT) }()
	recipientOrderStopProcess(t, holder)
	comment := run.postID(writer, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "An ordinary notifying issue comment."})
	earlier := recipientOrderEventOf(t, builds.database, "comment.created", comment)
	run.send(writer, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected":           []string{"Keep them"},
		"text":               "Keep them. [@Party](dispatch://agent/" + session + ") takes the answer.",
		"expected_edited_at": nil,
	}, http.StatusOK)
	later := recipientOrderEventOf(t, builds.database, "ask.answered", ask)
	run.facts["earlier_event"], run.facts["later_event"] = earlier, later
	run.facts["recipients_at_commit"] = "on"
	if earlier.Issue != later.Issue || earlier.Issue != issue || earlier.ID >= later.ID || earlier.Seq >= later.Seq || !earlier.Notify {
		t.Fatalf("schedule: need notifying e1 then e2 on the same issue; got %+v and %+v", earlier, later)
	}
	var named bool
	if err := builds.database.Pool.QueryRow(run.ctx, `select payload->'named_targets' @> jsonb_build_array($2::text) from events where id = $1`,
		later.ID, "session:"+session).Scan(&named); err != nil || !named {
		t.Fatalf("schedule: e2 names session %t (%v), want the exact answer party", named, err)
	}
	if got := recipientOrderRoute(t, builds.database, issue); got != "" {
		t.Fatalf("schedule: first-read route = %q, want none", got)
	}
	recipientOrderRequireUnrecorded(t, builds.database, earlier.ID, later.ID)
	owed := []string{"session " + follower + " follower", "session " + session + " answer-party"}
	run.requireCommitRecipients(builds.database, earlier)
	run.requireCommitRecipients(builds.database, later, owed...)
	// Only e2's mark owes this follower a copy once it has left, so its copy shows that the first
	// holder sent by the mark.
	run.follow(writer, ask, follower, false)
	var follows bool
	if err := builds.database.Pool.QueryRow(run.ctx, `select exists (select from ask_followers where ask_id = $1 and session_id = $2)`, ask, follower).Scan(&follows); err != nil || follows {
		t.Fatalf("schedule: session %s still follows ask %s: %t (%v), want removed", follower, ask, follows, err)
	}

	gate, err := builds.database.Pool.Begin(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer recipientOrderReleaseGate(t, builds.database, gate, application, &holder)
	var locked []int64
	if err := gate.QueryRow(run.ctx, `
		select array_agg(id order by id) from (
			select id from events where id = any($1::bigint[]) order by id for no key update
		) held
	`, []int64{earlier.ID, later.ID}).Scan(&locked); err != nil || !slices.Equal(locked, []int64{earlier.ID, later.ID}) {
		t.Fatalf("schedule: locked event rows %v (%v), want e1/e2", locked, err)
	}
	var blocker int32
	if err := gate.QueryRow(run.ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil || blocker == 0 {
		t.Fatalf("schedule: event-row gate has no blocker backend: pid=%d error=%v", blocker, err)
	}
	holder.signal(t, syscall.SIGCONT)
	instance := recipientOrderPublisher(t, builds.database, holder)
	var backend int32
	testwait.Until(t, "schedule: candidate's first record statement to wait on the exact event-row gate backend", func() (string, bool) {
		var waiting []int32
		err := builds.database.Pool.QueryRow(run.ctx, `
			select coalesce(array_agg(pid order by pid), '{}') from pg_stat_activity
			where datname = current_database() and split_part(application_name, '/', 1) = $1
			  and query like '%select from events where id = any($1::bigint[]) order by id for no key update%'
			  and $2 = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("transactionid"), application, blocker).Scan(&waiting)
		if err == nil && len(waiting) == 1 {
			backend = waiting[0]
			return fmt.Sprintf("record backend=%d blocker=%d", backend, blocker), true
		}
		return fmt.Sprintf("record backends=%v blocker=%d error=%v", waiting, blocker, err), false
	})
	var acknowledged recipientOrderStored
	testwait.Until(t, "schedule: exact session e2 stored while the identified candidate record backend waits under its valid hold", func() (string, bool) {
		var valid, waiting bool
		err := builds.database.Pool.QueryRow(run.ctx, `
			select exists (select from duty_holds where name = 'dispatch-outbox'
				and holder::text = $1 and expires_at > clock_timestamp()),
			       exists (select from pg_stat_activity where pid = $2 and datname = current_database()
				and split_part(application_name, '/', 1) = $3
				and query like '%select from events where id = any($1::bigint[]) order by id for no key update%'
				and $4 = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("transactionid")+`)`,
			instance, backend, application, blocker).Scan(&valid, &waiting)
		if err != nil || !valid || !waiting {
			return fmt.Sprintf("holder=%s valid=%t backend=%d waiting=%t blocker=%d error=%v", instance, valid, backend, waiting, blocker, err), false
		}
		stored, err := recipientOrderReadStream(run.ctx, run.js)
		if err != nil {
			return err.Error(), false
		}
		for _, message := range stored {
			var envelope contracts.Envelope
			if message.Subject == contracts.LegacyAgentSubject(session) && json.Unmarshal(message.Data, &envelope) == nil && envelope.SourceEventID == strconv.FormatInt(later.ID, 10) {
				acknowledged = message
				return fmt.Sprintf("backend=%d storage sequence=%d subject=%s source_event_id=%s", backend, message.Sequence, message.Subject, envelope.SourceEventID), true
			}
		}
		return fmt.Sprintf("backend=%d, %d stored messages, no exact session e2", backend, len(stored)), false
	})
	before := run.stored()
	run.facts["pre_kill_storage"], run.facts["record_backend"] = before, backend
	run.facts["gate_backend"], run.facts["holder_instance"] = blocker, instance
	run.facts["acknowledged_session_e2"] = acknowledged
	run.topics(before, earlier, later)
	run.subjects(before, earlier)
	run.subjects(before, later, contracts.LegacyAgentSubject(session), contracts.LegacyAgentSubject(follower))
	left := run.copies(before, later, contracts.LegacyAgentSubject(follower))
	if len(left) != 1 {
		run.productFatalf("committed recipient: first holder stored e2 %d times for %s, which its mark owes and the ask's followers no longer name; want exactly once", len(left), follower)
	}
	if copies := run.copies(before, earlier, contracts.LegacyAgentSubject(session)); len(copies) != 0 {
		run.productFatalf("illicit recipient: first holder selected session %s for e1 before the route existed: %+v", session, copies)
	}
	if copies := run.copies(before, later, contracts.LegacyAgentSubject(session)); len(copies) != 1 || copies[0].Sequence != acknowledged.Sequence {
		run.productFatalf("stored later copy: e2 storage proof does not identify one exact session copy: %+v; observed %+v", copies, acknowledged)
	}
	for _, subject := range []string{
		contracts.LegacyDispatchIssueSubject(earlier.Issue, earlier.Type),
		contracts.DispatchIssueSubject(earlier.Project, earlier.Issue, earlier.Type),
	} {
		topics := run.copies(before, earlier, subject)
		if len(topics) != 1 {
			run.productFatalf("topic count: e1 has %d copies on %s before the kill, want exactly one", len(topics), subject)
		}
		if topic, first := topics[0], min(acknowledged.Sequence, left[0].Sequence); topic.Sequence >= first {
			run.productFatalf("destination order: e1 topic on %s stored at %d, want before the first session copy of e2 at %d", subject, topic.Sequence, first)
		}
	}
	recipientOrderRequireUnrecorded(t, builds.database, earlier.ID, later.ID)
	run.requireCommitRecipients(builds.database, earlier)
	run.requireCommitRecipients(builds.database, later, owed...)
	holder.kill(t)
	recipientOrderEndBackends(t, builds.database, application, backend)
	recipientOrderRequireUnrecorded(t, builds.database, earlier.ID, later.ID)
	if err := gate.Rollback(run.ctx); err != nil {
		t.Fatal(err)
	}

	run.route(writer, issue, "session:"+session)
	if got := recipientOrderRoute(t, builds.database, issue); got != "session:"+session {
		t.Fatalf("schedule: successor route = %q, want session:%s before its process starts", got, session)
	}
	recipientOrderRequireUnrecorded(t, builds.database, earlier.ID, later.ID)
	successor := builds.launchCurrent(t, builds.databaseURL(t), nil)
	waitTwoBuildHealthy(t, successor)
	run.process("head-successor", successor)
	recipientOrderSetting(t, successor, "")
	recipientOrderPublisher(t, builds.database, successor)
	waitForEveryEventPublished(t, builds.database)
	stop(t, writer, successor)
	recipientOrderConnectionsClosed(t, builds)
	after := run.stored()
	run.topics(after, earlier, later)
	run.subjects(after, earlier)
	run.subjects(after, later, contracts.LegacyAgentSubject(session), contracts.LegacyAgentSubject(follower))
	for _, event := range []recipientOrderEvent{earlier, later} {
		first, now := recipientOrderSequences(run.copies(before, event, "")), recipientOrderSequences(run.copies(after, event, ""))
		if !slices.Equal(first, now) {
			run.productErrorf("stored copies: event %d owner sequence %d is at stream sequences %v after the successor, want only the first holder's %v", event.ID, event.Seq, now, first)
		}
	}
	if copies := run.copies(after, earlier, contracts.LegacyAgentSubject(session)); len(copies) != 0 {
		run.productErrorf("destination order: e1 event %d owner sequence %d reached %s at stream sequences %v, though its mark owes it to no session; e2 event %d owner sequence %d was stored at %d", earlier.ID, earlier.Seq, session, recipientOrderSequences(copies), later.ID, later.Seq, acknowledged.Sequence)
	}
	run.requireCommitRecipients(builds.database, earlier)
	run.requireCommitRecipients(builds.database, later, owed...)
	run.facts["assertions_reached"] = true
}

type recipientOrderEvent struct {
	ID      int64
	Seq     int
	Issue   string
	Project string
	Type    string
	Notify  bool
}

type recipientOrderStored struct {
	Sequence uint64
	Subject  string
	Header   natsgo.Header
	Time     time.Time
	Data     []byte
}

type recipientOrderRun struct {
	t         *testing.T
	ctx       context.Context
	js        natsgo.JetStreamContext
	facts     map[string]any
	storage   []recipientOrderStored
	requests  []map[string]any
	processes map[string]*dispatchProcess
}

func recipientOrderBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Fatal("schedule: recipient-order cases require Linux process stop witnesses")
	}
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("schedule: %s is unset; the exact previous build %s is required", previousBuildVariable, recipientOrderPrevious)
	}
	return newTwoBuildsOf(t, openPinnedBuild(t, previousBuildVariable, recipientOrderPrevious, "recipient-order previous release", "dedicated recipient-order fixture"))
}

func newRecipientOrderRun(t *testing.T, builds *twoBuilds) *recipientOrderRun {
	t.Helper()
	conn := testnats.Connect(t, builds.nats)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	run := &recipientOrderRun{t: t, ctx: testwait.ReadingContext(t), js: js,
		facts: map[string]any{"assertions_reached": false}, processes: map[string]*dispatchProcess{}}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stored, err := recipientOrderReadStream(ctx, js)
		if err == nil || len(stored) > len(run.storage) {
			run.storage = stored
		}
		outputs := map[string]string{}
		for name, process := range run.processes {
			outputs[name] = process.Output.String()
		}
		receipt := map[string]any{"test": t.Name(), "previous_commit": builds.build.commit,
			"head_stamp": builds.executable.stamp, "failed": t.Failed(), "facts": run.facts, "requests": run.requests,
			"stream": run.storage, "stream_error": fmt.Sprint(err), "outputs": outputs}
		data, err := json.MarshalIndent(receipt, "", "  ")
		if err != nil {
			t.Error(err)
			return
		}
		data = append(data, '\n')
		root, err := twoBuildEvidenceRoot()
		if err != nil {
			t.Error(err)
			return
		}
		name := "recipient-order-" + t.Name() + "-" + twoBuildConsumptionRun + ".json"
		if root != "" {
			writeTwoBuildEvidence(t, filepath.Join(root, name), data)
		}
		t.Log(twoBuildEvidenceLine(name, data, root != ""))
	})
	return run
}

func (r *recipientOrderRun) process(name string, process *dispatchProcess) {
	r.processes[name] = process
}

func (r *recipientOrderRun) productErrorf(format string, args ...any) {
	r.t.Helper()
	r.facts["assertions_reached"] = true
	r.t.Errorf("PRODUCT "+format, args...)
}

func (r *recipientOrderRun) productFatalf(format string, args ...any) {
	r.t.Helper()
	r.facts["assertions_reached"] = true
	r.t.Fatalf("PRODUCT "+format, args...)
}

func (r *recipientOrderRun) send(process *dispatchProcess, method, path string, body map[string]any, status int) []byte {
	r.t.Helper()
	return r.sendAs(process, method, path, body, status, asUser(dispatchTestLogin))
}

func (r *recipientOrderRun) sendAs(process *dispatchProcess, method, path string, body map[string]any, status int, header http.Header) []byte {
	r.t.Helper()
	encoded := jsonBody(r.t, body)
	request := map[string]any{"method": method, "path": path, "body": encoded, "pid": process.Cmd.Process.Pid}
	r.requests = append(r.requests, request)
	answer := process.send(r.t, method, path, encoded, header)
	request["status"], request["response"] = answer.status, string(answer.body)
	if answer.status != status {
		r.t.Fatalf("schedule: %s %s: %s, want status %d", method, path, answer, status)
	}
	return answer.body
}

func (r *recipientOrderRun) postID(process *dispatchProcess, path string, body map[string]any) string {
	r.t.Helper()
	answer := r.send(process, http.MethodPost, path, body, http.StatusCreated)
	var posted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &posted); err != nil || posted.ID == "" {
		r.t.Fatalf("schedule: POST %s returned no id: %s (%v)", path, answer, err)
	}
	return posted.ID
}

func (r *recipientOrderRun) route(process *dispatchProcess, issue, route string) {
	r.t.Helper()
	r.send(process, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"route": route}, http.StatusOK)
}

func (r *recipientOrderRun) follow(process *dispatchProcess, ask, session string, follow bool) {
	r.t.Helper()
	method := http.MethodPut
	if !follow {
		method = http.MethodDelete
	}
	r.sendAs(process, method, "/api/v1/asks/"+ask+"/followers/"+session,
		map[string]any{"actor": map[string]string{"kind": "session", "id": session}}, http.StatusNoContent, agentBearer())
}

func (r *recipientOrderRun) stored() []recipientOrderStored {
	r.t.Helper()
	stored, err := recipientOrderReadStream(r.ctx, r.js)
	if err == nil || len(stored) > len(r.storage) {
		r.storage = stored
	}
	if err != nil {
		r.t.Fatalf("schedule: read actual JetStream storage: %v", err)
	}
	return stored
}

func recipientOrderSetting(t *testing.T, process *dispatchProcess, want string) {
	t.Helper()
	const key = "DISPATCH_RECIPIENTS_AT_COMMIT="
	var values []string
	for _, value := range process.Cmd.Env {
		if strings.HasPrefix(value, key) {
			values = append(values, strings.TrimPrefix(value, key))
		}
	}
	if want == "" && len(values) != 0 || want != "" && (len(values) != 1 || values[0] != want) {
		t.Fatalf("schedule: writer's DISPATCH_RECIPIENTS_AT_COMMIT values = %q, want %q (empty means absent)", values, want)
	}
}

func recipientOrderEventOf(t *testing.T, database *store.Store, kind, id string) recipientOrderEvent {
	t.Helper()
	var event recipientOrderEvent
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select e.id, e.seq, e.issue_key, i.project_key, e.type, e.notify
		from events e join issues i on i.key = e.issue_key where e.type = $1 and e.payload->>'id' = $2
	`, kind, id).Scan(&event.ID, &event.Seq, &event.Issue, &event.Project, &event.Type, &event.Notify); err != nil {
		t.Fatalf("schedule: read %s event of %s: %v", kind, id, err)
	}
	return event
}

func recipientOrderRoute(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	var route string
	if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(route, '') from issues where key = $1`, issue).Scan(&route); err != nil {
		t.Fatal(err)
	}
	return route
}

func recipientOrderPublisher(t *testing.T, database *store.Store, process *dispatchProcess) string {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	var instance string
	testwait.Until(t, "schedule: measured process's logged publisher instance and PID to own the valid database hold", func() (string, bool) {
		var token string
		err := database.Pool.QueryRow(ctx, `select holder::text, token from duty_holds
			where name = 'dispatch-outbox' and expires_at > clock_timestamp()`).Scan(&instance, &token)
		if err != nil {
			return fmt.Sprintf("hold: %v", err), false
		}
		logged := false
		for _, line := range process.outboxLines(t) {
			logged = logged || line.message == tookHold && line.instance == instance
		}
		return fmt.Sprintf("holder=%s token=%s logged=%t", instance, token, logged), logged && strings.HasSuffix(token, "/"+strconv.Itoa(process.Cmd.Process.Pid))
	})
	return instance
}

func recipientOrderStopProcess(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.signal(t, syscall.SIGSTOP)
	testwait.Until(t, "schedule: publisher process to be stopped in the kernel before the writer commits", func() (string, bool) {
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", process.Cmd.Process.Pid))
		if err != nil {
			return err.Error(), false
		}
		for line := range strings.Lines(string(status)) {
			if strings.HasPrefix(line, "State:") {
				fields := strings.Fields(line)
				return line, len(fields) > 1 && fields[1] == "T"
			}
		}
		return "no State field", false
	})
}

func recipientOrderRequireUnrecorded(t *testing.T, database *store.Store, ids ...int64) {
	t.Helper()
	var untouched int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from events
		where id = any($1::bigint[]) and published_at is null and cardinality(published_destinations) = 0
		  and owed_seq is null and owed_keys is null`, ids).Scan(&untouched); err != nil || untouched != len(ids) {
		t.Fatalf("schedule: %d of %d events remain without an owner record (%v), want all: %v", untouched, len(ids), err, ids)
	}
}

func (r *recipientOrderRun) requireUnmarked(database *store.Store, ids ...int64) {
	r.t.Helper()
	var marked int
	if err := database.Pool.QueryRow(r.ctx, `select count(*) from event_recipients_written where event_id = any($1::bigint[])`, ids).Scan(&marked); err != nil {
		r.t.Fatalf("schedule: read marks of events %v: %v", ids, err)
	}
	if marked != 0 {
		r.productErrorf("recipient marking: %d marks on events %v with the setting unset, want none", marked, ids)
	}
}

func (r *recipientOrderRun) requireNoRecipientRows(database *store.Store, ids ...int64) {
	r.t.Helper()
	var rows int
	if err := database.Pool.QueryRow(r.ctx, `select count(*) from event_recipients where event_id = any($1::bigint[])`, ids).Scan(&rows); err != nil {
		r.t.Fatalf("schedule: read recipient rows of events %v: %v", ids, err)
	}
	if rows != 0 {
		r.productErrorf("recipient rows: unset writer stored %d rows for events %v before publishing, want none", rows, ids)
	}
}

func (r *recipientOrderRun) requireNoCommitRows(database *store.Store, ids ...int64) {
	r.t.Helper()
	var rows int
	if err := database.Pool.QueryRow(r.ctx, `select count(*) from event_recipients where event_id = any($1::bigint[]) and at_commit`, ids).Scan(&rows); err != nil {
		r.t.Fatalf("schedule: read commit recipient rows of events %v: %v", ids, err)
	}
	if rows != 0 {
		r.productErrorf("recipient rows: %d commit rows on events %v with the setting unset, want none", rows, ids)
	}
}

// requireCommitRecipients requires event's mark and exactly the recipient rows of want, each
// "<kind> <addressee> <reason>", in their places.
func (r *recipientOrderRun) requireCommitRecipients(database *store.Store, event recipientOrderEvent, want ...string) {
	r.t.Helper()
	var marked bool
	var got []string
	if err := database.Pool.QueryRow(r.ctx, `
		select exists (select from event_recipients_written where event_id = $1),
		       (select coalesce(array_agg(addressee_kind || ' ' || addressee || ' ' || reason ||
		                                  case when at_commit then '' else ' (not at the commit)' end order by place), '{}')
		        from event_recipients where event_id = $1)
	`, event.ID).Scan(&marked, &got); err != nil {
		r.t.Fatalf("schedule: read the mark and the recipient rows of event %d: %v", event.ID, err)
	}
	if !marked || !slices.Equal(got, want) {
		r.productFatalf("committed recipients: event %d has mark %t and rows %q, want a mark and exactly %q", event.ID, marked, got, want)
	}
}

func recipientOrderEndBackends(t *testing.T, database *store.Store, application string, recorder int32) {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	if _, err := database.Pool.Exec(testwait.Context(t), `select pg_terminate_backend(pid) from pg_stat_activity
		where datname = current_database() and (split_part(application_name, '/', 1) = $1 or pid = $2)`, application, recorder); err != nil {
		t.Fatalf("schedule: terminate killed holder's backends before releasing its record gate: %v", err)
	}
	testwait.Until(t, "schedule: killed holder's backends to be gone before the record gate is released", func() (string, bool) {
		var remaining []int32
		err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(pid), '{}') from pg_stat_activity
			where datname = current_database() and (split_part(application_name, '/', 1) = $1 or pid = $2)`, application, recorder).Scan(&remaining)
		return fmt.Sprintf("remaining=%v error=%v", remaining, err), err == nil && len(remaining) == 0
	})
}

func recipientOrderReleaseGate(t *testing.T, database *store.Store, gate pgx.Tx, application string, holder **dispatchProcess) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if *holder != nil {
		select {
		case <-(*holder).Exited:
		default:
			_ = (*holder).Cmd.Process.Kill()
			select {
			case <-(*holder).Exited:
			case <-ctx.Done():
				t.Error("schedule cleanup: killed holder did not exit before releasing the record gate")
			}
		}
	}
	var ended bool
	if err := database.Pool.QueryRow(ctx, `select coalesce(bool_and(pg_terminate_backend(pid, 1000)), true) from pg_stat_activity
		where datname = current_database() and split_part(application_name, '/', 1) = $1`, application).Scan(&ended); err != nil || !ended {
		t.Errorf("schedule cleanup: terminate holder backends before gate rollback: ended=%t error=%v", ended, err)
	}
	if err := gate.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("schedule cleanup: roll back event-row gate: %v", err)
	}
}

func recipientOrderReadStream(ctx context.Context, js natsgo.JetStreamContext) ([]recipientOrderStored, error) {
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return nil, err
	}
	var stored []recipientOrderStored
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		message, err := js.GetMsg(bus.Stream, seq, natsgo.Context(ctx))
		if err != nil {
			return stored, fmt.Errorf("read stored sequence %d: %w", seq, err)
		}
		stored = append(stored, recipientOrderStored{Sequence: message.Sequence, Subject: message.Subject,
			Header: message.Header, Time: message.Time, Data: message.Data})
	}
	return stored, nil
}

func (r *recipientOrderRun) copies(stored []recipientOrderStored, event recipientOrderEvent, subject string) []recipientOrderStored {
	r.t.Helper()
	var copies []recipientOrderStored
	for _, message := range stored {
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			r.productFatalf("stored envelope: subject=%s stream=%d is not an envelope: %v", message.Subject, message.Sequence, err)
		}
		var payload struct {
			ID      int64  `json:"id"`
			Seq     int    `json:"seq"`
			Issue   string `json:"issue_key"`
			Project string `json:"project"`
			Type    string `json:"type"`
		}
		err := json.Unmarshal([]byte(envelope.Payload), &payload)
		if envelope.SourceEventID != strconv.FormatInt(event.ID, 10) && envelope.EventID != "dispatch-"+strconv.FormatInt(event.ID, 10) && payload.ID != event.ID {
			continue
		}
		if subject != "" && message.Subject != subject {
			continue
		}
		if err != nil || payload.ID != event.ID || payload.Seq != event.Seq || payload.Issue != event.Issue || payload.Project != event.Project || payload.Type != event.Type || envelope.EventID != "dispatch-"+strconv.FormatInt(event.ID, 10) || envelope.Source != "dispatch" || envelope.SourceEventID != strconv.FormatInt(event.ID, 10) || envelope.Topic != message.Subject {
			r.productFatalf("stored envelope: changed source event, topic or owner sequence: subject=%s stream=%d envelope=%+v payload=%+v expected=%+v error=%v", message.Subject, message.Sequence, envelope, payload, event, err)
		}
		copies = append(copies, message)
	}
	return copies
}

func (r *recipientOrderRun) subjects(stored []recipientOrderStored, event recipientOrderEvent, recipients ...string) {
	r.t.Helper()
	want := append([]string{
		contracts.LegacyDispatchIssueSubject(event.Issue, event.Type),
		contracts.DispatchIssueSubject(event.Project, event.Issue, event.Type),
	}, recipients...)
	var got []string
	for _, copy := range r.copies(stored, event, "") {
		got = append(got, copy.Subject)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		r.productErrorf("subject multiset: event %d owner sequence %d stored on %q, want exactly %q", event.ID, event.Seq, got, want)
	}
}

func (r *recipientOrderRun) topics(stored []recipientOrderStored, events ...recipientOrderEvent) {
	r.t.Helper()
	for _, projectForm := range []bool{false, true} {
		var previous uint64
		for _, event := range events {
			subject := contracts.LegacyDispatchIssueSubject(event.Issue, event.Type)
			if projectForm {
				subject = contracts.DispatchIssueSubject(event.Project, event.Issue, event.Type)
			}
			copies := r.copies(stored, event, subject)
			if len(copies) != 1 {
				r.productErrorf("topic count: event %d has %d actual copies on %s, want one", event.ID, len(copies), subject)
				continue
			}
			if copies[0].Sequence <= previous {
				r.productErrorf("topic order: event %d owner sequence %d stored at %d after %d on project form %t", event.ID, event.Seq, copies[0].Sequence, previous, projectForm)
			}
			previous = copies[0].Sequence
		}
	}
}

func recipientOrderSequences(stored []recipientOrderStored) []uint64 {
	sequences := make([]uint64, len(stored))
	for i := range stored {
		sequences[i] = stored[i].Sequence
	}
	return sequences
}

func recipientOrderConnectionsClosed(t *testing.T, builds *twoBuilds) {
	t.Helper()
	testwait.Until(t, "all stopped Dispatch publishers' NATS connections to close before counting stored copies", func() (string, bool) {
		publishers, open := 0, 0
		for _, connection := range builds.natsServer.Connections(t) {
			if connection.Name == "dispatch" {
				publishers++
				if connection.Stop == nil {
					open++
				}
			}
		}
		return fmt.Sprintf("publisher connections=%d open=%d", publishers, open), publishers > 0 && open == 0
	})
}
