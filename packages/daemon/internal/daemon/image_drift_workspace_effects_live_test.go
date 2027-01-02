//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const imageDriftWorkspaceEffectsQuery = `
	select source, coalesce(payload->>'kind', ''), coalesce(payload->'payload'->>'kind', ''), observed_at
	from image_drift_workspace_effects where issue = $1
`

func observeImageDriftWorkspaceEffects(t *testing.T, r *upgradeRun) {
	t.Helper()
	_, err := r.st.Pool().Exec(t.Context(), `
		create table image_drift_workspace_effects (
			issue text not null, source text not null, payload jsonb not null,
			observed_at timestamptz not null default clock_timestamp()
		);
		create function observe_image_drift_workspace_effects() returns trigger language plpgsql as $observe$
		begin
			insert into image_drift_workspace_effects(issue, source, payload) values (new.issue, tg_table_name, to_jsonb(new));
			return new;
		end;
		$observe$;
		create trigger image_drift_workspace_effects after insert on outbox
			for each row execute function observe_image_drift_workspace_effects();
		create trigger image_drift_workspace_effects after insert or update on idle_release_declines
			for each row execute function observe_image_drift_workspace_effects();
		create trigger image_drift_workspace_effects after insert or update on workspace_no_reader_observations
			for each row execute function observe_image_drift_workspace_effects();
		create trigger image_drift_workspace_effects after insert or update on workspace_release_confirmations
			for each row execute function observe_image_drift_workspace_effects();
	`)
	if err != nil {
		t.Fatalf("observe workspace side effects in the disposable daemon store: %v", err)
	}
	tx, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("start workspace observer control: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	_, err = tx.Exec(t.Context(), `
		insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('notice', $1, '{"kind":"workspace-kept"}', 0, now(), '', '')
	`, r.issue)
	if err != nil {
		t.Fatalf("write the workspace observer control: %v", err)
	}
	var source, action, notice string
	var at time.Time
	if err := tx.QueryRow(t.Context(), imageDriftWorkspaceEffectsQuery, r.issue).Scan(&source, &action, &notice, &at); err != nil ||
		source != "outbox" || action != "notice" || notice != "workspace-kept" || at.IsZero() {
		t.Fatalf("workspace observer control: got %q %q %q at %s (%v)", source, action, notice, at, err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("roll back the workspace observer control: %v", err)
	}
	t.Log("the workspace observer saw the planted notice before rollback")
}

func imageDriftNoWorkspaceEffects(s *upgradeStep, since time.Time) {
	r := s.r
	rows, err := r.st.Pool().Query(r.t.Context(), imageDriftWorkspaceEffectsQuery, r.issue)
	if err != nil {
		s.fail("read the installed daemon's workspace side effects: %v", err)
	}
	defer rows.Close()
	var seen int
	var bad []string
	for rows.Next() {
		var source, action, notice string
		var at time.Time
		if err := rows.Scan(&source, &action, &notice, &at); err != nil {
			s.fail("read a workspace effect: %v", err)
		}
		seen++
		workspaceNotice := notice == "workspace-kept" || notice == "workspace-taken" || notice == "workspace-no-reader"
		if !at.Before(since) && (source != "outbox" || workspaceNotice || action == "update_ask" || action == "issue_bundle") {
			bad = append(bad, fmt.Sprintf("%s %s %s at %s", source, action, notice, at))
		}
	}
	if err := rows.Err(); err != nil || seen == 0 {
		s.fail("the store observer read %d records for %s, with error %v", seen, r.issue, err)
	}
	for _, write := range r.board.writes() {
		if write.Issue != r.issue {
			continue
		}
		for _, marker := range releaseConsentWords {
			if strings.Contains(write.Body, marker) {
				bad = append(bad, "Dispatch message containing "+marker)
			}
		}
	}
	if len(bad) != 0 {
		s.fail("the lifecycle action recorded a workspace notice, request or preservation: %v", bad)
	}
	s.note("the store observer read %d writes for %s, with no workspace check, consent request, alert or preserved-pod record during the lifecycle action", seen, r.issue)
}

func imageDriftWorkspaceNotice(body string) string {
	for _, marker := range releaseConsentWords {
		if strings.Contains(body, marker) {
			return marker
		}
	}
	for _, marker := range []string{"workspace-kept", "workspace-taken", "workspace-no-reader"} {
		if strings.Contains(body, marker) {
			return marker
		}
	}
	return ""
}

func (p *nativeImageDrift) controlWorkspaceNotice(s *upgradeStep) {
	const control = `{"kind":"workspace-kept"}`
	path := "/api/v2/issues/" + p.run.issue + "/fixture-workspace-notice"
	req, err := http.NewRequestWithContext(p.run.t.Context(), http.MethodPost, p.transport.url+path, strings.NewReader(control))
	if err != nil {
		s.fail("construct the workspace notice observer control: %v", err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		s.fail("send the workspace notice observer control: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode < 400 {
		s.fail("the unrecognized workspace notice control returned HTTP %d", response.StatusCode)
	}
	for _, call := range p.transport.callsOf("") {
		if call.Method == req.Method && call.Path == path && call.Status == response.StatusCode && imageDriftWorkspaceNotice(call.Body) == "workspace-kept" {
			s.note("the live Dispatch observer recorded the planted workspace notice at %s", call.At.Format(time.RFC3339Nano))
			return
		}
	}
	s.fail("the live Dispatch observer missed the planted workspace notice")
}

func (p *nativeImageDrift) noDispatchWorkspaceNotice(s *upgradeStep, since time.Time) {
	var writes int
	for _, call := range p.transport.callsOf("") {
		if call.At.Before(since) {
			continue
		}
		writes++
		if marker := imageDriftWorkspaceNotice(call.Body); marker != "" {
			s.fail("the lifecycle action sent a workspace effect to live Dispatch: %s %s contained %q", call.Method, call.Path, marker)
		}
	}
	s.note("the live Dispatch observer found no workspace effect in %d mutation requests during the release", writes)
}
