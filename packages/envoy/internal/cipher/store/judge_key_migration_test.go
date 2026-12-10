package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestJudgeKeyRowsAreMigratedAndBackfilled(t *testing.T) {
	ctx := context.Background()
	tx, apply := migrationSchema(t, "judge_key_upgrade", 60)
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	now = now.UTC().Truncate(time.Second)
	credential, enrollment := uuid.NewString(), uuid.NewString()
	if _, err := tx.Exec(ctx, `insert into launcher_credentials (id,operator,host,key_thumbprint,public_jwk,expires_at)
		values ($1,'owner@example.com','example-host','launcher-key','{}',now()+interval '1 day')`, credential); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into enrollments (id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at)
		values ($1,'pod','pod-uid','requester-key',$2,now()+interval '1 day')`, enrollment, credential); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		id             string
		body           record.Body
		name, approver string
	}
	seed := func(state, approver, actor, judged, name string, held *time.Time, automatic bool, target record.Target) fixture {
		t.Helper()
		at := now.Add(-10 * time.Minute)
		if held != nil && held.After(now) {
			at = now.Add(-time.Minute)
		}
		names := []string{name}
		if automatic {
			names = append(names, "AUTO_TOKEN")
		}
		signed, err := record.Sign(key, "https://secrets.test", record.SecretDetails(names, target.Locations()), "read approved data", "", new(600), at)
		if err != nil {
			t.Fatal(err)
		}
		body := record.Body{Request: signed, Approver: approver, Enrollment: record.Enrollment{Kind: "pod", RuntimeID: "pod-uid"}, LifetimeSeconds: new(600), RulesVersion: "frozen-version", ExpiresAt: at.Add(12 * time.Hour)}
		id := uuid.NewString()
		if _, err := tx.Exec(ctx, `insert into credential_requests (id,body,kind,approver,enrollment_id,created_at,expires_at,notify)
			values ($1,$2,'agent_secret',$3,$4,$5,$6,'responsible@example.com')`, body.ID(), body.Canonical(), approver, enrollment, at, body.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into requests (id,enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,pending_expires_at,record_id,created_at,judge_until,decided_at,decided_by)
			values ($1,$2,'read approved data',$3,$4,'frozen-version',600,$5,$6,$7,$8,case when $3<>'pending' then $7::timestamptz+interval '5 minutes' end,$9)`, id, enrollment, state, approver, body.ExpiresAt, body.ID(), at, held, nullableString(actor)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into request_secrets (request_id,name,decision,source,airlock_digest,airlock_kind,target_account,target_repositories)
			values ($1,$2,'approval',$3,$4,'{"hosts":["api.example.com"],"headers":["Authorization"]}',$5,$6)`, id, name, "mint:github-app:memory:"+name, strings.Repeat("a", 64), nullableString(target.Account), target.Repositories); err != nil {
			t.Fatal(err)
		}
		if automatic {
			if _, err := tx.Exec(ctx, `insert into request_secrets (request_id,name,decision,source,airlock_digest,airlock_kind)
			values ($1,'AUTO_TOKEN','automatic','memory:AUTO_TOKEN',$2,'{"hosts":["auto.example.com"],"headers":["Authorization"]}')`, id, strings.Repeat("b", 64)); err != nil {
				t.Fatal(err)
			}
		}
		if state == "granted" || state == "denied" {
			event := "approved"
			if state == "denied" {
				event = "denied"
			}
			var login *string
			if strings.HasPrefix(actor, "human:") {
				v := strings.TrimPrefix(actor, "human:")
				login = &v
			}
			if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id,event,login,actor,at) values ($1,$2,$3,$4,$5)`, body.ID(), event, login, actor, at.Add(5*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if state == "granted" {
			if _, err := tx.Exec(ctx, `insert into grants (id,request_id,enrollment_id,approver,created_at,expires_at)
			values ($1,$2,$3,$4,$5,$6)`, uuid.NewString(), id, enrollment, approver, at.Add(5*time.Minute), now.Add(5*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if judged != "" {
			detail := map[string]any{"model": "test-model", "asked": true, "verdict": judged, "reason": "whole-request reasoning", "calls": []map[string]any{{"key": name, "verdict": "granted", "reason": "key reasoning"}}}
			if judged == "refused" {
				detail["calls"] = []map[string]any{{"key": name, "verdict": "denied", "reason": "key refusal"}}
			}
			if judged == "handed to the person" {
				detail["calls"] = []map[string]any{{"key": name, "verdict": "failed", "reason": "no verdict", "error": "model timeout"}}
			}
			if _, err := tx.Exec(ctx, `insert into audit (kind,enrollment_id,request_id,actor,detail,at) values ('request.judged',$1,$2,$3,$4,$5)`, enrollment, id, record.JudgeActor("test-model"), detail, at.Add(30*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		return fixture{id: id, body: body, name: name, approver: approver}
	}
	future, past := now.Add(time.Minute), now.Add(-8*time.Minute)
	held := seed("pending", "owner@example.com", "", "", "HELD_KEY", &future, true, record.Target{})
	passed := seed("pending", "group:owners@example.com", "", "", "PASSED_KEY", &past, false, record.Target{})
	handover := seed("pending", record.AnyoneApprover, "", "handed to the person", "SHARED_KEY", nil, true, record.Target{})
	completed := seed("granted", record.AnyoneApprover, record.HumanActor("decider@example.com"), "handed to the person", "COMPLETED_KEY", nil, true, record.Target{})
	granted := seed("granted", "owner@example.com", record.JudgeActor("test-model"), "granted", "GITHUB_READ", &past, false, record.Target{Account: "example", Repositories: []string{"repository"}})
	denied := seed("denied", "owner@example.com", record.JudgeActor("test-model"), "refused", "DENIED_KEY", &past, false, record.Target{})
	ordinary := seed("granted", "owner@example.com", record.HumanActor("owner@example.com"), "", "ORDINARY_KEY", nil, true, record.Target{})
	ordinaryPending := seed("pending", "owner@example.com", "", "", "PERSON_KEY", nil, false, record.Target{})
	// Machine.denyUndecidable uses SignInOffActor even before a judge result.
	// applyDecisionAttempt also records policy vetoes and a person's refusal
	// after handover, keeping the deciding login beside a policy-denial actor.
	handoverAt := now.Add(-10*time.Minute + 30*time.Second)
	denialCases := []struct {
		name, actor, login, judged, controller, handoverReason string
		hold, moved                                            *time.Time
		fixture                                                fixture
	}{
		{name: "SIGNIN_OFF_HELD", actor: "broker:signin-off", controller: "judge", hold: &future},
		{name: "SIGNIN_OFF_PASSED", actor: "broker:signin-off", controller: "person", hold: &past, moved: &past, handoverReason: "hold-expired"},
		{name: "SIGNIN_OFF_HANDED_OVER", actor: "broker:signin-off", judged: "handed to the person", controller: "person", moved: &handoverAt, handoverReason: "legacy-runner"},
		{name: "POLICY_DENIED_HELD", actor: "broker:policy", judged: "granted", controller: "judge", hold: &future},
		{name: "POLICY_DENIED_HANDED_OVER", actor: "broker:policy", login: "decider@example.com", judged: "handed to the person", controller: "person", moved: &handoverAt, handoverReason: "legacy-runner"},
		{name: "PERSON_DENIED_HANDED_OVER", actor: record.HumanActor("decider@example.com"), login: "decider@example.com", judged: "handed to the person", controller: "person", moved: &handoverAt, handoverReason: "legacy-runner"},
	}
	for i := range denialCases {
		c := &denialCases[i]
		judged := c.judged
		if judged == "granted" {
			judged = ""
		}
		c.fixture = seed("pending", record.AnyoneApprover, "", judged, c.name, c.hold, true, record.Target{})
		if c.actor == "broker:signin-off" {
			// Historical sign-in-off writer: explicit fixture SQL, not a second
			// production pending-record writer or an import cycle into requests.
			detail := "a person must approve it, and this broker signs nobody in (BROKER_SIGNIN=off)"
			if _, err := tx.Exec(ctx, `update requests set state='denied',decided_by=$2,decided_at=$3,decision_detail=$4 where id=$1`, c.fixture.id, c.actor, now, detail); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into credential_request_events(record_id,event,actor,at,detail) values($1,'denied',$2,$3,$4)`, c.fixture.body.ID(), c.actor, now, detail); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into audit(kind,enrollment_id,request_id,actor,detail) values('request.denied',$1,$2,$3,$4)`, enrollment, c.fixture.id, c.actor, map[string]any{"record_id": c.fixture.body.ID(), "detail": detail}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		decidedBy := c.actor
		if strings.HasPrefix(c.actor, "human:") {
			decidedBy = c.login
		}
		if _, err := tx.Exec(ctx, `update requests set state='denied',decided_by=$2,decided_at=now() where id=$1`, c.fixture.id, decidedBy); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id,event,login,actor) values ($1,'denied',$2,$3)`, c.fixture.body.ID(), nullableString(c.login), c.actor); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into audit (kind,enrollment_id,request_id,actor,detail) values ('request.denied',$1,$2,$3,$4)`, enrollment, c.fixture.id, c.actor, map[string]any{"record_id": c.fixture.body.ID()}); err != nil {
			t.Fatal(err)
		}
		if c.judged == "granted" {
			// A judge's approval vetoed by policy keeps its granted call, but the old writer's
			// request.judged row records the parent as refused and applied=false.
			detail := map[string]any{"model": "test-model", "asked": true, "verdict": "refused", "applied": false, "reason": "whole-request reasoning", "calls": []map[string]any{{"key": c.name, "verdict": "granted", "reason": "key reasoning"}}}
			if _, err := tx.Exec(ctx, `insert into audit (kind,enrollment_id,request_id,actor,detail) values ('request.judged',$1,$2,$3,$4)`, enrollment, c.fixture.id, record.JudgeActor("test-model"), detail); err != nil {
				t.Fatal(err)
			}
		}
	}
	legacyChain := &record.ChainVerifier{Kind: record.KindAgentSecret, Audience: "https://secrets.test", Skew: time.Minute,
		FetchRecord: func(ctx context.Context, id string) (string, time.Time, bool, error) {
			var body string
			var at time.Time
			err := tx.QueryRow(ctx, `select body,created_at from credential_requests where id=$1 and kind='agent_secret'`, id).Scan(&body, &at)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", time.Time{}, false, nil
			}
			return body, at, err == nil, err
		},
		FetchDecisions: func(ctx context.Context, id string) ([]record.TerminalEvent, error) {
			rows, err := tx.Query(ctx, `select event,coalesce(login,'') as login,actor from credential_request_events where record_id=$1 and event in ('approved','denied','expired','cancelled') order by id`, id)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowToStructByName[record.TerminalEvent])
		},
		JudgeSeconds: func(string) (uint32, bool) { return 900, true },
	}
	checkLegacyGrants := func() {
		t.Helper()
		for _, f := range []fixture{granted, ordinary, completed} {
			if body, err := legacyChain.Verify(ctx, f.body.ID()); err != nil || body.Canonical() != f.body.Canonical() {
				t.Fatalf("legacy granted chain changed: %v", err)
			}
		}
	}
	checkLegacyGrants()

	// Compare all old facts, including canonical bytes, signatures, expiries,
	// profile/target/kind authority and audits, not just the request's state.
	snapshot := func() string {
		t.Helper()
		var raw string
		err := tx.QueryRow(ctx, `select jsonb_build_object(
			'requests',(select jsonb_agg(to_jsonb(r)-array['decision_mode','aggregate_record_id'] order by r.id) from requests r),
			'secrets',(select jsonb_agg(to_jsonb(s)-array['key_approver','key_lifetime_seconds','key_controller','key_result','model_attempt','model_attempt_id','model_attempted_at','model_scope_digest','model_policy_revision','key_scope_digest','key_policy_revision','key_actor','key_decided_at','judge_purpose','judge_model','judge_verdict','judge_reason','judge_error','decision_record_id','key_notify','handed_over_at','handover_reason','key_revoked_at','key_revoked_by','key_dismissed_at','key_dismissed_by'] order by s.request_id,s.name) from request_secrets s),
			'records',(select jsonb_agg(to_jsonb(cr) order by cr.id) from credential_requests cr),
			'events',(select jsonb_agg(to_jsonb(ev) order by ev.id) from credential_request_events ev),
			'grants',(select jsonb_agg(to_jsonb(g) order by g.id) from grants g),
			'audit',(select jsonb_agg(to_jsonb(a) order by a.id) from audit a))::text`).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := snapshot()
	apply("0060_judge_key_records.up.sql")
	if after := snapshot(); after != before {
		t.Fatal("migration changed existing authority or history")
	}
	checkLegacyGrants()
	var invented int
	if err := tx.QueryRow(ctx, `select count(*) from request_secrets where model_scope_digest is not null or model_policy_revision is not null or key_scope_digest is not null or key_policy_revision is not null`).Scan(&invented); err != nil || invented != 0 {
		t.Fatalf("migration invented historical scope or revision evidence: %d,%v", invented, err)
	}
	type projected struct {
		Approver                                                             string
		Lifetime                                                             int
		Controller, Result, Attempt                                          string
		Actor, Model, Verdict, Reason, Error, Record, Notify, HandoverReason *string
		Moved                                                                *time.Time
	}
	read := func(f fixture) projected {
		t.Helper()
		var row projected
		err := tx.QueryRow(ctx, `select key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt,key_actor,judge_model,judge_verdict,judge_reason,judge_error,decision_record_id,key_notify,handed_over_at,handover_reason from request_secrets where request_id=$1 and name=$2`, f.id, f.name).
			Scan(&row.Approver, &row.Lifetime, &row.Controller, &row.Result, &row.Attempt, &row.Actor, &row.Model, &row.Verdict, &row.Reason, &row.Error, &row.Record, &row.Notify, &row.Moved, &row.HandoverReason)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	projectedFixtures := []fixture{held, passed, handover, completed, granted, denied}
	automaticFixtures := []fixture{held, handover, completed, ordinary}
	for _, c := range denialCases {
		projectedFixtures = append(projectedFixtures, c.fixture)
		automaticFixtures = append(automaticFixtures, c.fixture)
	}
	for _, f := range projectedFixtures {
		row := read(f)
		if row.Approver != f.approver || row.Lifetime != 600 || row.Attempt != "unknown" {
			t.Fatalf("projection lost frozen approver/lifetime/attempt: %+v", row)
		}
		var mode string
		var aggregate *string
		if err := tx.QueryRow(ctx, `select decision_mode,aggregate_record_id from requests where id=$1`, f.id).Scan(&mode, &aggregate); err != nil || mode != "legacy" || aggregate != nil {
			t.Fatalf("projection became new authority: %q %v %v", mode, aggregate, err)
		}
	}
	if got := read(held); got.Controller != "judge" || got.Result != "pending" || got.Actor != nil || got.Model != nil || got.Moved != nil {
		t.Fatalf("held unknown attempt = %+v", got)
	}
	if got := read(passed); got.Controller != "person" || got.Moved == nil || !got.Moved.Equal(past) || got.HandoverReason == nil || *got.HandoverReason != "hold-expired" {
		t.Fatalf("passed original hold = %+v", got)
	}
	if got := read(handover); got.Controller != "person" || got.Result != "pending" || got.Actor != nil || got.Model == nil || *got.Model != "test-model" || got.Verdict == nil || *got.Verdict != "none" || got.Error == nil || *got.Error != "model timeout" || got.Notify == nil || *got.Notify != "responsible@example.com" || got.Moved == nil {
		t.Fatalf("partial legacy handover = %+v", got)
	}
	if got := read(completed); got.Controller != "person" || got.Result != "granted" || got.Actor == nil || *got.Actor != record.HumanActor("decider@example.com") || got.Record == nil || *got.Record != completed.body.ID() || got.Moved == nil || got.HandoverReason == nil || *got.HandoverReason != "legacy-runner" {
		t.Fatalf("completed handover lost origin = %+v", got)
	}
	if got := read(granted); got.Controller != "judge" || got.Result != "granted" || got.Actor == nil || *got.Actor != record.JudgeActor("test-model") || got.Record == nil || *got.Record != granted.body.ID() || got.Moved != nil {
		t.Fatalf("granted judged authority = %+v", got)
	}
	if got := read(denied); got.Result != "denied" || got.Verdict == nil || *got.Verdict != "deny" {
		t.Fatalf("judged refusal = %+v", got)
	}
	for _, c := range denialCases {
		t.Run(c.name, func(t *testing.T) {
			got := read(c.fixture)
			if got.Controller != c.controller || got.Result != "denied" || got.Actor == nil || *got.Actor != c.actor || got.Record == nil || *got.Record != c.fixture.body.ID() || got.Notify == nil || *got.Notify != "responsible@example.com" {
				t.Fatalf("terminal denial lost provenance: %+v", got)
			}
			if c.moved == nil {
				if got.Moved != nil || got.HandoverReason != nil {
					t.Fatalf("held denial invented a handover: %+v", got)
				}
			} else if got.Moved == nil || !got.Moved.Equal(*c.moved) || got.HandoverReason == nil || *got.HandoverReason != c.handoverReason {
				t.Fatalf("denial changed prior handover: %+v", got)
			}
			if c.judged == "" {
				if got.Model != nil || got.Verdict != nil || got.Reason != nil || got.Error != nil {
					t.Fatalf("denial before a result invented judge output: %+v", got)
				}
			} else {
				verdict, reason := "grant", "key reasoning"
				var callError *string
				if c.judged == "handed to the person" {
					verdict, reason, callError = "none", "no verdict", new("model timeout")
				}
				if got.Model == nil || *got.Model != "test-model" || got.Verdict == nil || *got.Verdict != verdict || got.Reason == nil || *got.Reason != reason || (callError == nil) != (got.Error == nil) || callError != nil && *got.Error != *callError {
					t.Fatalf("denial changed earlier judge output: %+v", got)
				}
			}
			var provenance bool
			if err := tx.QueryRow(ctx, `select s.key_decided_at=ev.at and coalesce(ev.login,'')=$3
				and not exists (select 1 from grants g where g.request_id=r.id)
				from requests r join request_secrets s on s.request_id=r.id
				join credential_request_events ev on ev.record_id=r.record_id and ev.event='denied'
				where r.id=$1 and s.name=$2`, c.fixture.id, c.name, c.login).Scan(&provenance); err != nil || !provenance {
				t.Fatalf("denial time/login or lack of grant changed: %v, %v", provenance, err)
			}
			if _, err := legacyChain.Verify(ctx, c.fixture.body.ID()); !errors.Is(err, record.ErrChainBroken) {
				t.Fatalf("legacy denial became positive grant authority: %v", err)
			}
		})
	}
	for _, f := range automaticFixtures {
		var empty bool
		if err := tx.QueryRow(ctx, `select num_nonnulls(key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt,model_attempt_id,model_attempted_at,model_scope_digest,model_policy_revision,key_scope_digest,key_policy_revision,key_actor,key_decided_at,judge_purpose,judge_model,judge_verdict,judge_reason,judge_error,decision_record_id,key_notify,handed_over_at,handover_reason,key_revoked_at,key_revoked_by)=0 from request_secrets where request_id=$1 and name='AUTO_TOKEN'`, f.id).Scan(&empty); err != nil || !empty {
			t.Fatalf("automatic companion gained approval fields: %v %v", empty, err)
		}
	}
	for _, f := range []fixture{ordinary, ordinaryPending} {
		var untouched bool
		if err := tx.QueryRow(ctx, `select key_approver is null and key_result is null and model_attempt is null from request_secrets where request_id=$1 and name=$2`, f.id, f.name).Scan(&untouched); err != nil || !untouched {
			t.Fatalf("ordinary person request was projected: %v %v", untouched, err)
		}
	}
	t.Run("unknown-prior-attempt", func(t *testing.T) {
		tag, err := tx.Exec(ctx, `update request_secrets set model_attempt='claimed',model_attempt_id=$2,model_attempted_at=now() where request_id=$1 and name='HELD_KEY' and model_attempt is null`, held.id, uuid.NewString())
		if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("unknown prior attempt was eligible again: %v %v", tag, err)
		}
	})
	t.Run("old-writer", func(t *testing.T) {
		old := seed("pending", "owner@example.com", "", "", "OLD_WRITER_KEY", &future, true, record.Target{})
		if _, err := tx.Exec(ctx, `update requests set judge_until=null where id=$1`, old.id); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update request_secrets set airlock_digest=$2,airlock_kind=null where request_id=$1`, old.id, strings.Repeat("c", 64)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id,event,login,actor) values ($1,'approved','owner@example.com','human:owner@example.com')`, old.body.ID()); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update requests set state='granted',decided_by='owner@example.com',decided_at=now() where id=$1`, old.id); err != nil {
			t.Fatal(err)
		}
		var legacy bool
		if err := tx.QueryRow(ctx, `select r.decision_mode='legacy' and r.aggregate_record_id is null and s.key_approver is null and s.key_result is null and s.model_attempt is null from requests r join request_secrets s on s.request_id=r.id where r.id=$1 and s.name=$2`, old.id, old.name).Scan(&legacy); err != nil || !legacy {
			t.Fatalf("old write was inferred into keyed authority: %v %v", legacy, err)
		}
		if parsed, err := record.VerifyBodyReproducesID(old.body.Canonical(), old.body.ID()); err != nil || parsed.Approver != old.approver {
			t.Fatalf("old writer record unreadable: %v", err)
		}
		if _, err := legacyChain.Verify(ctx, old.body.ID()); err != nil {
			t.Fatalf("old writer whole-request chain refused: %v", err)
		}
	})
	t.Run("guards", func(t *testing.T) {
		attempt := func(sql string, args ...any) error {
			t.Helper()
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, err = sp.Exec(ctx, sql, args...)
			if rollback := sp.Rollback(ctx); rollback != nil {
				t.Fatal(rollback)
			}
			return err
		}
		// A key's dismissal is a one-way fact too: once written, no update clears or rewrites it.
		if _, err := tx.Exec(ctx, `update request_secrets set key_dismissed_at=now(),key_dismissed_by='owner@example.com' where request_id=$1 and name='PASSED_KEY'`, passed.id); err != nil {
			t.Fatalf("a first dismissal of a pending key was refused: %v", err)
		}
		for _, c := range []struct {
			name, sql string
			args      []any
		}{
			{"automatic-person", `update request_secrets set key_approver='invented@example.com' where request_id=$1 and name='AUTO_TOKEN'`, []any{held.id}},
			{"reclaim-unknown", `update request_secrets set model_attempt='claimed',model_attempt_id=$2,model_attempted_at=now() where request_id=$1 and name='HELD_KEY'`, []any{held.id, uuid.NewString()}},
			{"clear-attempt", `update request_secrets set model_attempt=null where request_id=$1 and name='HELD_KEY'`, []any{held.id}},
			{"change-approver", `update request_secrets set key_approver='another@example.com' where request_id=$1 and name='HELD_KEY'`, []any{held.id}},
			{"change-accepted-lifetime", `update request_secrets set key_lifetime_seconds=601 where request_id=$1 and name='HELD_KEY'`, []any{held.id}},
			{"reactivate-judge", `update request_secrets set key_controller='judge' where request_id=$1 and name='PASSED_KEY'`, []any{passed.id}},
			{"change-terminal-digest", `update request_secrets set airlock_digest='different' where request_id=$1 and name='GITHUB_READ'`, []any{granted.id}},
			{"legacy-mode-flip", `update requests set decision_mode='per-key' where id=$1`, []any{held.id}},
			{"legacy-aggregate", `update requests set aggregate_record_id=$2 where id=$1`, []any{granted.id, granted.body.ID()}},
			{"clear-dismissal", `update request_secrets set key_dismissed_at=null,key_dismissed_by=null where request_id=$1 and name='PASSED_KEY'`, []any{passed.id}},
			{"change-dismisser", `update request_secrets set key_dismissed_by='another@example.com' where request_id=$1 and name='PASSED_KEY'`, []any{passed.id}},
		} {
			var pgErr *pgconn.PgError
			if err := attempt(c.sql, c.args...); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Errorf("%s: %v, want check_violation", c.name, err)
			}
		}
		for _, c := range []struct {
			name, sql, constraint string
			args                  []any
		}{
			{"automatic-approval-fields", `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result) values ($1,'AUTO_HAS_APPROVER','automatic','memory:auto','invented@example.com',600,'judge','pending')`, "request_secrets_key_applicable", []any{held.id}},
			{"aggregate-is-not-owner", `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result) values ($1,'FAKE_OWNER','approval','memory:key','broker:per-key',600,'judge','pending')`, "request_secrets_key_applicable", []any{held.id}},
			{"orphan-attempt-id", `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt_id,model_attempted_at) values ($1,'ORPHAN_ATTEMPT','approval','memory:key','owner@example.com',600,'judge','pending',$2,now())`, "request_secrets_key_attempt", []any{held.id, uuid.NewString()}},
			{"orphan-model-scope", `insert into request_secrets(request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,model_scope_digest) values($1,'ORPHAN_SCOPE','approval','memory:key','owner@example.com',600,'judge','pending',$2)`, "request_secrets_model_scope", []any{held.id, strings.Repeat("0", 64)}},
			{"unfenced-decision-scope", `insert into request_secrets(request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,key_scope_digest) values($1,'UNFENCED_SCOPE','approval','memory:key','owner@example.com',600,'judge','pending',$2)`, "request_secrets_decision_scope", []any{held.id, strings.Repeat("0", 64)}},
			{"reserved-purpose-grants-nothing", `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt,model_attempt_id,model_attempted_at,key_actor,key_decided_at,decision_record_id,judge_model,judge_verdict,judge_purpose) values ($1,'RESERVED','approval','memory:key','owner@example.com',600,'judge','granted','claimed',$2,now(),'judge:model',now(),$3,'model','grant','seed-approval')`, "request_secrets_judge_grant", []any{held.id, uuid.NewString(), granted.body.ID()}},
			{"automatic-dismissal", `insert into request_secrets (request_id,name,decision,source,key_dismissed_at,key_dismissed_by) values ($1,'AUTO_DISMISSED','automatic','memory:auto',now(),'owner@example.com')`, "request_secrets_key_applicable", []any{held.id}},
			{"dismissal-names-nobody", `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,key_dismissed_at) values ($1,'NOBODY_DISMISSED','approval','memory:key','owner@example.com',600,'judge','pending',now())`, "request_secrets_key_dismissal", []any{held.id}},
		} {
			var pgErr *pgconn.PgError
			if err := attempt(c.sql, c.args...); !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != c.constraint {
				t.Errorf("%s: %v, want %s check_violation", c.name, err, c.constraint)
			}
		}
		for _, actor := range []string{"broker:signin-off", "broker:policy"} {
			for _, controller := range []string{"judge", "person"} {
				t.Run(actor+"/"+controller, func(t *testing.T) {
					const insert = `insert into request_secrets (request_id,name,decision,source,key_approver,key_lifetime_seconds,key_controller,key_result,key_actor,key_decided_at,decision_record_id)
						values ($1,'BROKER_DENIAL','approval','memory:key','owner@example.com',600,$2,$3,$4,now(),$5)`
					if err := attempt(insert, held.id, controller, "denied", actor, denied.body.ID()); err != nil {
						t.Fatalf("legitimate broker denial refused: %v", err)
					}
					var pgErr *pgconn.PgError
					if err := attempt(insert, held.id, controller, "granted", actor, granted.body.ID()); !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "request_secrets_scoped_actor" {
						t.Fatalf("broker denial actor became a grant: %v, want request_secrets_scoped_actor check_violation", err)
					}
				})
			}
		}
	})
	t.Run("append-and-read-v2", testKeyRecordStore)
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func testKeyRecordStore(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := st.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	now = now.UTC().Truncate(time.Second)
	enrollment, credential, requestID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := st.Pool.Exec(ctx, `insert into launcher_credentials (id,operator,host,key_thumbprint,public_jwk,expires_at) values ($1,'owner@example.com','host','key','{}',now()+interval '1 day');`, credential); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into enrollments (id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at) values ($1,'pod','pod-uid','requester',$2,now()+interval '1 day')`, enrollment, credential); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := record.Sign(key, "https://secrets.test", record.SecretDetails([]string{"JUDGE_KEY"}, nil), "read data", "", new(600), now)
	if err != nil {
		t.Fatal(err)
	}
	authority := record.FrozenAuthority{Source: "memory:JUDGE_KEY", ProfileDigest: strings.Repeat("a", 64)}
	parent := record.KeyRequest{Request: signed, Approver: record.AggregateApprover, Enrollment: record.Enrollment{Kind: "pod", RuntimeID: "pod-uid"}, LifetimeSeconds: 600, RulesVersion: "version", ExpiresAt: now.Add(12 * time.Hour), Keys: []record.KeyBinding{{Name: "JUDGE_KEY", Decision: "approval", Approver: "owner@example.com", Authority: authority}}}
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	parentID := insertKeyedMigrationRecord(t, tx, record.KeyedBody{Mode: "request", Request: &parent}, enrollment, now, parent.ExpiresAt, parent.Approver, nil)
	if _, err := tx.Exec(ctx, `insert into requests (id,enrollment_id,reason,state,rules_version,lifetime_seconds,record_id,decision_mode,pending_expires_at) values ($1,$2,'read data','pending','version',600,$3,'per-key',$4)`, requestID, enrollment, parentID, parent.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	scoped := record.ScopedKey{Request: signed, Parent: parentID, Name: "JUDGE_KEY", Approver: "owner@example.com", LifetimeSeconds: 600, Authority: authority}
	childID := insertKeyedMigrationRecord(t, tx, record.KeyedBody{Mode: "scoped-key", Scoped: &scoped}, enrollment, now.Add(6*time.Hour), parent.ExpiresAt, scoped.Approver, &record.TerminalEvent{Event: "approved", Actor: record.JudgeActor("model")})
	if _, err := tx.Exec(ctx, `insert into request_secrets (request_id,name,decision,source,airlock_digest,key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt,model_attempt_id,model_attempted_at,key_actor,key_decided_at,judge_purpose,judge_model,judge_verdict,judge_reason,decision_record_id)
		values ($1,'JUDGE_KEY','approval',$2,$3,'owner@example.com',600,'judge','granted','claimed',$4,$5,'judge:model',$6,'ordinary','model','grant','safe request',$7)`, requestID, authority.Source, authority.ProfileDigest, uuid.NewString(), now, now.Add(6*time.Hour), childID); err != nil {
		t.Fatal(err)
	}
	aggregate := record.Aggregate{Request: signed, Parent: parentID, Approver: record.AggregateApprover, LifetimeSeconds: 600, Keys: []record.ScopedReference{{Name: "JUDGE_KEY", RecordID: childID}}}
	aggregateID := insertKeyedMigrationRecord(t, tx, record.KeyedBody{Mode: "aggregate", Aggregate: &aggregate}, enrollment, now.Add(6*time.Hour+time.Minute), parent.ExpiresAt, aggregate.Approver, &record.TerminalEvent{Event: "approved", Actor: record.AggregateActor})
	if _, err := tx.Exec(ctx, `update requests set state='granted',aggregate_record_id=$2 where id=$1`, requestID, aggregateID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	verifier := st.ChainVerifier(record.KindAgentSecret, "https://secrets.test", time.Minute)
	verifier.JudgeSeconds = func(name string) (uint32, bool) { return 900, name == "JUDGE_KEY" }
	if got, err := verifier.VerifyAggregate(ctx, aggregateID); err != nil || len(got.Keys) != 1 || got.Keys[0].Event.Actor != "judge:model" {
		t.Fatalf("stored aggregate = %+v, %v", got, err)
	}
	for _, id := range []string{parentID, childID, aggregateID} {
		if _, err := verifier.Verify(ctx, id); !errors.Is(err, record.ErrChainBroken) {
			t.Fatalf("v1 path admitted v2: %v", err)
		}
	}
	if _, err := st.Pool.Exec(ctx, `insert into credential_request_events (record_id,event,login,actor) values ($1,'revoked','owner@example.com','human:owner@example.com')`, childID); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.VerifyAggregate(ctx, aggregateID); !errors.Is(err, record.ErrChainBroken) {
		t.Fatalf("revoked scoped record still authorizes: %v", err)
	}
	var immutable bool
	if err := st.Pool.QueryRow(ctx, `select body=$2 from credential_requests where id=$1`, childID, mustKeyedCanonical(t, record.KeyedBody{Mode: "scoped-key", Scoped: &scoped})).Scan(&immutable); err != nil || !immutable {
		t.Fatalf("revocation rewrote immutable decision: %v %v", immutable, err)
	}
}

func mustKeyedCanonical(t *testing.T, body record.KeyedBody) string {
	t.Helper()
	raw, err := body.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// These are stored-record fixtures, not another production record writer.
func insertKeyedMigrationRecord(t *testing.T, tx pgx.Tx, body record.KeyedBody, enrollment string, at, expiry time.Time, approver string, decision *record.TerminalEvent) string {
	t.Helper()
	raw := mustKeyedCanonical(t, body)
	digest := sha256.Sum256([]byte(raw))
	id := hex.EncodeToString(digest[:])
	if _, err := tx.Exec(t.Context(), `insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at) values($1,$2,'agent_secret',$3,$4,$5,$6)`, id, raw, approver, enrollment, at, expiry); err != nil {
		t.Fatal(err)
	}
	if decision != nil {
		if _, err := tx.Exec(t.Context(), `insert into credential_request_events(record_id,event,login,actor,at) values($1,$2,$3,$4,$5)`, id, decision.Event, nullableString(decision.Login), decision.Actor, at); err != nil {
			t.Fatal(err)
		}
	}
	return id
}
