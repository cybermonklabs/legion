package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func recordSessionTitles(t *testing.T, database *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	ctx := t.Context()
	pool := database.Pool
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ACME-900', 'ACME', 900, 'Titles', 'todo', '{"kind":"system","id":"test"}', 'Z')
			on conflict do nothing`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed titles issue: %v", err)
		}
	}
	sessions := make([]string, 0, len(titles))
	for session := range titles {
		sessions = append(sessions, session)
	}
	slices.Sort(sessions)
	for _, session := range sessions {
		if _, err := pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'ACME-900', coalesce(max(seq), 0) + 1, 'message.created',
				jsonb_build_object('kind', 'session', 'id', $1::text, 'origin', jsonb_build_object('session_title', $2::text)),
				'{}', false, $3
			from events where issue_key = 'ACME-900'
		`, session, titles[session], at); err != nil {
			t.Fatalf("seed title of %s: %v", session, err)
		}
	}
}

func seedSessionTitles(t *testing.T, database *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	recordSessionTitles(t, database, at, titles)
	for session := range titles {
		var number int
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(number), 0) + 1 from delivery_pull_requests where repo = 'acme/titles'`).Scan(&number); err != nil {
			t.Fatalf("next titles PR number: %v", err)
		}
		merged := at
		if err := delivery.UpsertPullRequest(t.Context(), database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/titles", Number: number, Title: "work by " + session, URL: "https://github.com/acme/titles/pull/" + strconv.Itoa(number),
			Author: "octocat", MergedAt: &merged, CreatedAt: &merged, Sessions: []string{session},
		}); err != nil {
			t.Fatalf("seed PR naming %s: %v", session, err)
		}
	}
}

type sessionGroupBody struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Sessions  []string `json:"sessions"`
	CreatedBy struct {
		ID string `json:"id"`
	} `json:"created_by"`
	UpdatedBy struct {
		ID string `json:"id"`
	} `json:"updated_by"`
}

type apiErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func createSessionGroup(t *testing.T, database *store.Store, name string, sessions ...string) delivery.SessionGroup {
	t.Helper()
	group := delivery.SessionGroup{Name: name, Sessions: sessions}
	if err := database.Pool.QueryRow(t.Context(), `
		with created as (
			insert into delivery_session_groups (name, created_by, updated_by)
			values ($1, '{"kind":"user","id":"alice"}', '{"kind":"user","id":"alice"}') returning id
		), members as (
			insert into delivery_session_group_members (session_id, group_id)
			select named.session_id, created.id from created cross join unnest($2::text[]) named(session_id)
		)
		select id::text from created`, name, sessions).Scan(&group.ID); err != nil {
		t.Fatalf("seed group %q %v: %v", name, sessions, err)
	}
	return group
}

func expectRefusal(t *testing.T, label string, response interface {
	Result() *http.Response
}, status int, code string, names ...string) {
	t.Helper()
	result := response.Result()
	defer result.Body.Close()
	var body apiErrorBody
	if err := json.NewDecoder(result.Body).Decode(&body); err != nil {
		t.Fatalf("%s: decode refusal (status %d): %v", label, result.StatusCode, err)
	}
	if result.StatusCode != status || body.Code != code {
		t.Fatalf("%s: status = %d code = %q (%s), want %d %s", label, result.StatusCode, body.Code, body.Error, status, code)
	}
	for _, name := range names {
		if !strings.Contains(body.Error, name) {
			t.Errorf("%s: message %q does not name %q", label, body.Error, name)
		}
	}
}
