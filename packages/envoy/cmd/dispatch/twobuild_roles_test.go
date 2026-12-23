//go:build twobuild

package main

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoBuildsResumeEachOwedDeliveryOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	previousListener, currentListener := newHandoverListener(t), newHandoverListener(t)
	const previousTag, currentTag = "resume-previous", "resume-current"
	const session, total = "twobuild-resume-session", 16
	ctx := testwait.Context(t)

	old := builds.options(map[string]string{
		"ENVOY_URL": previousListener.url, "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "2s",
	})
	old.Binary, old.WebDist = builds.build.path("envoy-dispatch"), builds.build.path("web")
	old.Without = []string{"DISPATCH_ROLES"}
	builds.a = startDispatchProcessWith(t, testdb.WithApplicationName(t, builds.databaseURL(t), previousTag), old)
	builds.a.waitHealthy(t)
	builds.a.createProject(t, "RESUME", "Resume across builds")
	issue, _ := builds.a.createIssueIn(t, "RESUME", "A shared delivery backlog", "Both builds resume deliveries for this issue.")
	rows, err := builds.database.Pool.Query(ctx, `
		with made as (
			insert into messages (issue_key, author, body, target)
			select $1, '{"kind":"user","id":"alice"}'::jsonb, 'Rolled delivery ' || n, 'session:' || $2
			from generate_series(1, $3) as n
			returning id, author
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		select id, 1, 'steer', $2, 'pending', author from made returning message_id::text
	`, issue, session, total)
	if err != nil {
		t.Fatalf("plant the shared owed deliveries: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != total {
		t.Fatalf("planted %d deliveries, want %d: %v", len(ids), total, err)
	}
	backDatePendingAttempts(t, builds.database)

	previousListener.awaitSends(t, builds.a, 1)
	resumeHolders := func() (previousMaintenance, previousResume, currentResume bool) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(ctx, `
			select coalesce(bool_or(l.objid = hashtext('suggestion-outcomes')::oid
			           and a.application_name in ($1, $1 || '/dispatch-leases', 'dispatch-leases')), false),
			       coalesce(bool_or(l.objid = hashtext($3)::oid
			           and a.application_name = $1 || '/dispatch-leases'), false),
			       coalesce(bool_or(l.objid = hashtext($3)::oid
			           and a.application_name = $2 || '/dispatch-leases'), false)
			from pg_locks l join pg_stat_activity a using (pid)
			where a.datname = current_database() and l.locktype = 'advisory' and l.granted
			  and l.objsubid = 2 and l.classid = $4::int::oid
		`, previousTag, currentTag, api.DeliveryResumeLease, duty.LeaseNamespace).Scan(&previousMaintenance, &previousResume, &currentResume); err != nil {
			t.Fatalf("read the resume lease holders from pg_locks: %v", err)
		}
		return
	}
	previousMaintenance, previousResume, _ := resumeHolders()
	if !previousMaintenance && !previousResume {
		t.Fatal("the first build sent an owed delivery without holding suggestion-outcomes or delivery-resume")
	}
	// Start the worker only after the first build has claimed part of the backlog.
	// On the same build both processes need delivery-resume; an earlier release sends
	// under suggestion-outcomes and leaves delivery-resume free for the new worker.
	current := builds.options(map[string]string{
		"ENVOY_URL": currentListener.url, "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "2s", "DISPATCH_ROLES": "worker",
	})
	current.Binary = builds.executable.path
	builds.b = startDispatchProcessWith(t, testdb.WithApplicationName(t, builds.databaseURL(t), currentTag), current)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s:\n%s\n%s:\n%s", builds.previousName(), builds.a.Output.String(), builds.currentName(), builds.b.Output.String())
		}
	})
	if previousResume {
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the current worker to skip the held delivery-resume lease", func() bool {
			select {
			case <-currentListener.arrived:
				t.Fatal("the current worker sent an owed delivery while the first worker's sends were held")
			case <-builds.b.Exited:
				t.Fatalf("the current worker exited before trying the lease:\n%s", builds.b.Output.String())
			default:
			}
			return builds.b.logged(`msg="dispatch duty: leased pass skipped"`, "lease="+api.DeliveryResumeLease)
		})
		if _, first, second := resumeHolders(); !first || second {
			t.Fatalf("with the first build's sends held: first holds delivery-resume=%t, second holds it=%t; want only the first", first, second)
		}
	} else {
		currentListener.awaitSends(t, builds.b, 1)
		if first, _, second := resumeHolders(); !first || !second {
			t.Fatalf("while both builds were sending: first holds suggestion-outcomes=%t, second holds delivery-resume=%t; want both", first, second)
		}
	}
	previousListener.letAnswer()
	currentListener.letAnswer()
	builds.b.waitHealthy(t)

	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "both builds to send all the shared owed deliveries", func() bool {
		var sent int
		if err := builds.database.Pool.QueryRow(ctx, `
			select count(*) from message_deliveries where message_id = any($1::uuid[]) and attempt = 1 and state = 'sent'
		`, ids).Scan(&sent); err != nil {
			t.Fatalf("read the shared sent attempts: %v", err)
		}
		return sent == total
	})
	handed := previousListener.handedComments()
	for receipt, count := range currentListener.handedComments() {
		handed[receipt] += count
	}
	for _, id := range ids {
		var attempts, sent, receipts int
		if err := builds.database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where attempt = 1 and state = 'sent'),
			       (select count(*) from events where type = 'message.delivery' and payload->>'message_id' = $1::text)
			from message_deliveries where message_id = $1::text::uuid
		`, id).Scan(&attempts, &sent, &receipts); err != nil {
			t.Fatalf("read attempts and receipts for %s: %v", id, err)
		}
		receipt := receipt{comment: id, session: session}
		if attempts != 1 || sent != 1 || receipts != 1 || handed[receipt] != 1 {
			t.Errorf("message %s: attempts=%d, sent attempt 1=%d, receipts=%d, deliveries handed to the session=%d; want one of each",
				id, attempts, sent, receipts, handed[receipt])
		}
		delete(handed, receipt)
	}
	if len(handed) > 0 {
		t.Errorf("listeners handed unexpected deliveries to the session: %v", handed)
	}
}
