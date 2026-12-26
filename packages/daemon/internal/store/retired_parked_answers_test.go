package store

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestEachProjectRetiresItsOwnStoredParkedAnswerCopies(t *testing.T) {
	t.Parallel()
	t.Run("upgrade", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := emptyStore(t)
		all, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		const seedThrough = 20261224053600
		base := slices.DeleteFunc(all, func(m migrations.Migration) bool {
			return m.Version > seedThrough
		})
		if _, err := st.migrate(ctx, base); err != nil {
			t.Fatal(err)
		}
		exec := func(sql string, args ...any) {
			t.Helper()
			if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		asJSON := func(value any) string {
			t.Helper()
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			return string(encoded)
		}
		queue := func(kind, issue, payload, first string) int64 {
			t.Helper()
			var id int64
			if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_publish)
				values ($1, $2, $3::jsonb, 1, now(), '', nullif($4, '')::jsonb) returning id`, kind, issue, payload, first).Scan(&id); err != nil {
				t.Fatalf("queue the %s row of %s: %v", kind, issue, err)
			}
			return id
		}
		const person = "user:sami@theorem.dev"
		answered := "While nobody in LEGION-301's tree could hear it, a person decided on the tree: " +
			"dispatch://LEGION-301/ask/ask-1 (ask-answered by " + person + "). Read each before you continue."
		answeredAlone := "While nobody in LEGION-303's tree could hear it, a person decided on the tree: " +
			"dispatch://LEGION-303/ask/ask-2 (ask-answered by " + person + "); dispatch://LEGION-303/spec (design-approved by " + person +
			"). Read each before you continue."
		approval := "A person approved version 2 of the spec, and the spec is now at version 3. " +
			"Request approval of version 3 with `dispatch request-approval`. " +
			"The other way is to write LEGION-301 as a view on an approved ancestor and register the step on that ancestor's approval."
		rest := "LEGION-301 ran at an earlier generation. Read what its tree holds now, then plan its work."
		ordinary := "LEGION-302 is yours. Plan its work."
		mark := func(issue, ref, decision string) map[string]any {
			return map[string]any{"ref": ref, "at": "2026-12-24T10:00:00Z", "issue": issue, "decision": decision, "actor": person}
		}
		keptApproval := map[string]any{"step": "spec", "artifact": "spec-301", "approved": 2, "latest": 3}
		keptBoth := map[string]any{"decisions": []any{mark("LEGION-301", "dispatch://LEGION-301/ask/ask-1", "ask-answered")},
			"step": "spec", "artifact": "spec-301", "approved": 2, "latest": 3}
		keptAlone := map[string]any{"decisions": []any{mark("LEGION-303", "dispatch://LEGION-303/ask/ask-2", "ask-answered"),
			mark("LEGION-303", "dispatch://LEGION-303/spec", "design-approved")}}
		catchUpOf := func(issue string, generation int, extra map[string]any) map[string]any {
			body := map[string]any{"generation": generation, "launch": 1, "gates": []any{}, "issues": []any{}}
			maps.Copy(body, extra)
			return map[string]any{"kind": "catch-up", "role": "architect", "reason": issue + " launched.", "catch_up": body}
		}
		startOf := func(issue string, generation, entry int, extra map[string]any) map[string]any {
			start := map[string]any{"op": "start", "tree": issue, "role": "architect", "generation": generation, "entry": entry}
			maps.Copy(start, extra)
			return start
		}
		firstPublishOf := func(notice map[string]any, key string) string {
			return asJSON(record.FirstPublish{Message: "architect catch-up", Payload: asJSON(notice), DedupeKey: key})
		}

		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-301', 'LEGION-301', 'LEGION', 'A root back from the backlog', 'admitted', 2, 'todo', 'A', 1),
			('LEGION-302', 'LEGION-302', 'LEGION', 'A root at work', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-303', 'LEGION-303', 'LEGION', 'A root back from the icebox', 'implementing', 1, 'in_progress', 'C', 1)`)
		exec(`insert into parked_decisions (issue, ref, decision, actor, at)
			values ('LEGION-301', 'dispatch://LEGION-301/ask/ask-1', 'ask-answered', $1, '2026-12-24T10:00:00Z')`, person)
		exec(`insert into readmitted_approvals (issue, approved_version, latest_version, artifact) values ('LEGION-301', 2, 3, 'spec-301')`)
		for _, issue := range []string{"LEGION-301", "LEGION-302", "LEGION-303"} {
			exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ('legion-legion-' || lower($1::text) || '-architect', 'legion', $1, $1, 'architect', 1, '', '', 'idle', 0, 0, 0, 0)`, issue)
		}
		deliver := func(issue, task, kept, news string) {
			t.Helper()
			exec(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, kept_decisions, design_news)
				values ('legion-legion-' || lower($1::text) || '-architect', 'outbox:' || $1::text, $2, now(), 1, $3::jsonb, nullif($4, '')::jsonb)`,
				issue, task, kept, news)
		}
		deliver("LEGION-301", answered+" "+approval+"\n\n"+rest, asJSON(keptBoth), asJSON(map[string]any{"task": answered + " " + approval + "\n\n" + rest}))
		deliver("LEGION-302", ordinary, `{}`, asJSON(map[string]any{"task": ordinary}))
		deliver("LEGION-303", answeredAlone, asJSON(keptAlone), "")
		exec(`insert into phases (issue, role, claim, handoff_commit, verdict, entry, entry_task) values
			('LEGION-301', 'architect', '', '', '', 1, $1), ('LEGION-302', 'architect', '', '', '', 1, $2)`,
			answered+" "+approval+"\n\n"+rest, ordinary)
		exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, given_task, branch, role)
			values ('LEGION-301', 2, 'default', 'step', 5, 1, 'legion-legion-legion-301-architect', now(), 'ended', 1, $1, $1,
				'legion/LEGION-301', 'architect')`, answered+"\n\n"+rest)

		parkedCopy := queue("controller_notice", "LEGION-301", asJSON(map[string]any{"kind": "parked-decision", "decision": "ask-answered",
			"root": "LEGION-301", "ref": "dispatch://LEGION-301/ask/ask-1", "actor": person}), "")
		nearby := queue("controller_notice", "LEGION-301", `{"kind": "workspace-kept", "reason": "the pod of LEGION-301 is kept"}`, "")
		start := queue("supervise", "LEGION-301", asJSON(startOf("LEGION-301", 2, 1,
			map[string]any{"task": answered + " " + approval + "\n\n" + rest, "kept": keptBoth})), "")
		startAlone := queue("supervise", "LEGION-303", asJSON(startOf("LEGION-303", 1, 2,
			map[string]any{"task": answeredAlone, "kept": keptAlone})), "")
		ordinaryStart := queue("supervise", "LEGION-302", asJSON(startOf("LEGION-302", 1, 1, map[string]any{"task": ordinary})), "")
		catchUp := queue("notice", "LEGION-301", asJSON(catchUpOf("LEGION-301", 2,
			map[string]any{"decided": answered + " " + approval, "kept": keptBoth})), "")
		catchUpAlone := queue("notice", "LEGION-303", asJSON(catchUpOf("LEGION-303", 1,
			map[string]any{"decided": answeredAlone, "kept": keptAlone})), "")
		queuedTree := map[string]any{
			"gates":  []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Artifact: "spec-301", Version: 3, Approved: 2}},
			"issues": []record.CatchUpIssue{{Key: "LEGION-301", Title: "Queued snapshot", Phase: "admitted", Status: "todo"}},
		}
		frozenTree := maps.Clone(queuedTree)
		frozenTree["issues"] = []record.CatchUpIssue{{Key: "LEGION-301", Title: "Recomposed before send", Phase: "planning", Status: "in_progress"}}
		mixedCatchUp := func(tree map[string]any, decided string, kept map[string]any) map[string]any {
			fields := maps.Clone(tree)
			fields["decided"], fields["kept"] = decided, kept
			return catchUpOf("LEGION-301", 2, fields)
		}
		const frozenKey = "legion-outbox:71"
		frozen := queue("notice", "LEGION-301", asJSON(mixedCatchUp(queuedTree, answered+" "+approval, keptBoth)),
			firstPublishOf(mixedCatchUp(frozenTree, answered+" "+approval, keptBoth), frozenKey))
		exec(`update readmitted_approvals set claimed_by = $1 where issue = 'LEGION-301'`, frozen)
		frozenOrdinaryNotice := catchUpOf("LEGION-302", 1, nil)
		frozenOrdinary := queue("notice", "LEGION-302", asJSON(frozenOrdinaryNotice), firstPublishOf(frozenOrdinaryNotice, "legion-outbox:72"))

		const untouched = `select id::text || ' ' || payload::text || ' ' || coalesce(first_publish::text, '') from outbox where id = any($1) order by id`
		standing := []int64{nearby, ordinaryStart, frozenOrdinary}
		before := rowsAsText(t, st, untouched, standing)
		const ordinaryRows = `select concat_ws(' | ', d.task, d.kept_decisions::text, d.design_news::text, p.entry_task)
			from pending_task_deliveries d join phases p on p.issue = 'LEGION-302' and p.role = 'architect'
			where d.claim_token = 'legion-legion-legion-302-architect'`
		ordinaryBefore := rowsAsText(t, st, ordinaryRows)

		const approvalWrite = `{"kind":"person-handover","status":"todo","observedStatus":"backlog"}`
		const triageWrite = `{"kind":"person-handover","status":"todo","observedStatus":"triage"}`
		parkedApproval := queue("dispatch_status", "LEGION-301", approvalWrite, "")
		triageLabel := queue("dispatch_status", "LEGION-301", triageWrite, "")
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('CIVIC-301', 'CIVIC-301', 'CIVIC', 'A separate project', 'admitted', 2, 'todo', 'A', 1)`)
		exec(`insert into outbox (issue, kind, payload, attempts, next_at, last_error, first_publish)
			select 'CIVIC-301', kind, payload, attempts, next_at, last_error, first_publish
			from outbox where id in ($1, $2, $3, $4, $5, $6)`, parkedCopy, nearby, start, frozen, parkedApproval, triageLabel)
		exec(`insert into parked_decisions (issue, ref, decision, actor, at)
			select 'CIVIC-301', ref, decision, actor, at from parked_decisions where issue = 'LEGION-301'`)
		const peerClaim = "legion-civic-civic-301-architect"
		exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'civic', 'CIVIC-301', 'CIVIC-301', 'architect', 1, '', '', 'idle', 0, 0, 0, 0)`, peerClaim)
		news := asJSON(map[string]any{"task": answered + " " + approval + "\n\n" + rest})
		exec(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, kept_decisions, design_news, carried_news, shim_record)
			select $1, delivery_id, task, queued_at, generation, kept_decisions, design_news, $2::text::jsonb,
				jsonb_build_object('news', encode(convert_to($2::text, 'UTF8'), 'base64'))
			from pending_task_deliveries where claim_token = 'legion-legion-legion-301-architect'`, peerClaim, news)
		exec(`insert into phases (issue, role, claim, handoff_commit, verdict, entry, entry_task, entry_given_task)
			select 'CIVIC-301', role, claim, handoff_commit, verdict, entry, entry_task, entry_task
			from phases where issue = 'LEGION-301'`)
		exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, given_task, branch, role)
			select 'CIVIC-301', generation, task, kind, place, starts, $1, started_at, run, entry, entry_task, given_task, branch, role
			from step_starts where issue = 'LEGION-301'`, peerClaim)
		const peerRows = `select (case when $1 then to_jsonb(o) - 'write_mark' else to_jsonb(o) end)::text
			from outbox o where project = 'CIVIC'
			union all select to_jsonb(d)::text from parked_decisions d where issue = 'CIVIC-301'
			union all select (case when $1 then jsonb_build_object('answered_failures', null) || to_jsonb(d) else to_jsonb(d) end)::text
			from pending_task_deliveries d where claim_token = 'legion-civic-civic-301-architect'
			union all select to_jsonb(p)::text from phases p where issue = 'CIVIC-301'
			union all select to_jsonb(s)::text from step_starts s where issue = 'CIVIC-301'
			order by 1`
		peerBefore := rowsAsText(t, st, peerRows, true)
		if len(peerBefore) != 10 {
			t.Fatalf("the other project has %d seeded rows, want 10", len(peerBefore))
		}
		if applied, err := st.Migrate(ctx); err != nil {
			t.Fatal(err)
		} else if applied == 0 {
			t.Fatal("schema upgrade applied no migrations")
		}
		if got := rowsAsText(t, st, peerRows, false); !slices.Equal(got, peerBefore) {
			t.Fatalf("schema upgrade changed the other project: got %q, want %q", got, peerBefore)
		}
		if err := st.RetireObsoleteWorkAtBoot(ctx, "LEGION"); err != nil {
			t.Fatal(err)
		}
		if got := rowsAsText(t, st, peerRows, false); !slices.Equal(got, peerBefore) {
			t.Errorf("first project's cutover changed the other project: got %q, want %q", got, peerBefore)
		}

		expect := func(what, query string, want []string, args ...any) {
			t.Helper()
			if got := rowsAsText(t, st, query, args...); !slices.Equal(got, want) {
				t.Errorf("%s = %q; want %q", what, got, want)
			}
		}
		expect("parked decisions of the upgraded project", `select ref from parked_decisions where issue = 'LEGION-301'`, nil)
		expect("the controller's copy and parked approval's todo", `select id::text from outbox where id = any($1)`, nil, []int64{parkedCopy, parkedApproval})
		expect("the triage label's todo", `select (payload = $2::jsonb)::text from outbox where id = $1`,
			[]string{"true"}, triageLabel, triageWrite)
		expect("the mixed catch-up frozen before send",
			`select (kind = 'notice' and issue = 'LEGION-301' and attempts = 1
				and payload = $2::jsonb and first_publish->>'message' = 'architect catch-up'
				and (first_publish->>'payload')::jsonb = $3::jsonb
				and first_publish->>'dedupe_key' = $4 and not first_publish ? 'notice_recorded')::text
			 from outbox where id = $1`,
			[]string{"true"}, frozen, asJSON(mixedCatchUp(queuedTree, approval, keptApproval)),
			asJSON(mixedCatchUp(frozenTree, approval, keptApproval)), frozenKey)
		expect("the approval claimed by that catch-up",
			`select (claimed_by is not distinct from $1)::text from readmitted_approvals where issue = 'LEGION-301'`, []string{"true"}, frozen)
		expect("the rows that copy no answer", untouched, before, standing)
		payloadIs := func(what string, id int64, want map[string]any) {
			t.Helper()
			if got := rowsAsText(t, st, `select (payload = $2::jsonb)::text from outbox where id = $1`, id, asJSON(want)); !slices.Equal(got, []string{"true"}) {
				t.Errorf("%s = %q; want %s", what, rowsAsText(t, st, `select payload::text from outbox where id = $1`, id), asJSON(want))
			}
		}
		payloadIs("the architect start that named the answer and the approval", start,
			startOf("LEGION-301", 2, 1, map[string]any{"task": approval + "\n\n" + rest, "kept": keptApproval}))
		payloadIs("the architect start whose task was the answer alone", startAlone, startOf("LEGION-303", 1, 2, nil))
		payloadIs("the catch-up that named the answer and the approval", catchUp,
			catchUpOf("LEGION-301", 2, map[string]any{"decided": approval, "kept": keptApproval}))
		payloadIs("the catch-up whose decided text was the answer alone", catchUpAlone, catchUpOf("LEGION-303", 1, nil))
		for _, id := range []int64{start, startAlone, catchUp, catchUpAlone} {
			var issue, kind string
			var payload []byte
			if err := st.Pool().QueryRow(ctx, `select issue, kind, payload from outbox where id = $1`, id).Scan(&issue, &kind, &payload); err != nil {
				t.Errorf("read outbox row %d after the upgrade: %v", id, err)
				continue
			}
			if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKind(kind), Issue: issue, Payload: payload}); err != nil {
				t.Errorf("decode outbox row %d after the upgrade: %v", id, err)
			}
		}

		expect("the delivery that named the answer and the approval",
			`select (task = $1 and kept_decisions = $2::jsonb and design_news = $3::jsonb)::text
				from pending_task_deliveries where claim_token = 'legion-legion-legion-301-architect'`, []string{"true"},
			approval+"\n\n"+rest, asJSON(keptApproval), asJSON(map[string]any{"task": approval + "\n\n" + rest}))
		expect("the unconfirmed delivery whose task was the answer alone, and its claim",
			`select concat_ws(' ', (select count(*) from pending_task_deliveries where claim_token = 'legion-legion-legion-303-architect'),
				(select count(*) from claims where token = 'legion-legion-legion-303-architect'))`, []string{"0 1"})
		expect("the delivery and the entry that copy no answer", ordinaryRows, ordinaryBefore)
		expect("the architect's entry that named the answer", `select entry_task from phases where issue = 'LEGION-301' and role = 'architect'`,
			[]string{approval + "\n\n" + rest})
		expect("the run that copied the architect's entry", `select entry_task || ' | ' || given_task from step_starts where issue = 'LEGION-301'`,
			[]string{rest + " | " + rest})
		expect("the readmitted approval", `select concat_ws(' ', issue, step, artifact, approved_version, latest_version) from readmitted_approvals`,
			[]string{"LEGION-301 spec spec-301 2 3"})
		if err := st.RetireObsoleteWorkAtBoot(ctx, "CIVIC"); err != nil {
			t.Fatal(err)
		}
		expect("the other project's retired controller and status writes after its own cutover",
			`select payload->>'kind' from outbox where project = 'CIVIC'
				and (payload->>'kind' = 'parked-decision' or payload->>'observedStatus' = 'backlog')`, nil)
		expect("the other project's retired stored answer after its own cutover",
			`select ref from parked_decisions where issue = 'CIVIC-301'`, nil)
		expect("the other project's ordinary controller notice and triage write",
			`select kind from outbox where project = 'CIVIC' and kind in ('controller_notice','dispatch_status') order by kind`,
			[]string{"controller_notice", "dispatch_status"})
	})
}
