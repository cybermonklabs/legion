package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestAStartedServerDoesTheWorkOfItsKeptEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by,
			last_commit, last_sync_at, succeeded_at, answered_at)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}',
			repeat('1', 40), now(), now(), now());
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since) values
		('a-push', 'notifications.github.acme.arch.push', '{"kind":"push","repo":"acme/arch","ref":"refs/heads/main","after":"cafef00d"}', 'push', '', now()),
		('a-bad-settlement', 'notifications.github.acme.arch.pr.x.checks', '{"kind":"checks","repo":"acme/arch","number":"x"}', 'checks', '', now()),
		('an-old-push', 'notifications.github.acme.arch.push', '{"kind":"push","repo":"acme/arch","ref":"refs/heads/main"}', 'push', '', now() - interval '28 days 1 minute')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into duty_holds (name, holder, expires_at)
		values ($1, gen_random_uuid(), now() + interval '1 day')
	`, delivery.PushIntakeHold()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by,
			last_commit, last_sync_at, succeeded_at, answered_at, failed_tree_at, failed_tree_kind)
		values
			('ARCH', 'acme/stale', 'main', 1, '{"kind":"session","id":"test"}',
				repeat('2', 40), now() - interval '2 days', now() - interval '2 days',
				now() - interval '2 days', null, null),
			('ARCH', 'acme/refused', 'main', 1, '{"kind":"session","id":"test"}',
				repeat('3', 40), now() - interval '2 days', '-infinity',
				now() - interval '2 days', now() - interval '2 days', 'parse')
	`); err != nil {
		t.Fatal(err)
	}
	_, natsURL := testnats.Start(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"Service Unavailable"}`)
	}})
	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	process.awaitLoggedLine(t, logLineStarting("dispatch delivery: delivery is not configured"))

	var kept int
	var owed bool
	var marks int64
	if err := database.Pool.QueryRow(testwait.Context(t), `select
		(select count(*) from delivery_owed_envelopes), read_owed_at is not null, read_marks
		from architecture_sources where project_key = 'ARCH' and repo = 'acme/arch' and branch = 'main'`,
	).Scan(&kept, &owed, &marks); err != nil {
		t.Fatal(err)
	}
	if kept != 0 || !owed || marks != 1 {
		t.Errorf("after the first pass: kept=%d owed=%t marks=%d, want no kept events and one read mark for ARCH/acme/arch@main", kept, owed, marks)
	}
	process.awaitLoggedLine(t, logLineStarting("dispatch architecture: marked each source no answer of GitHub reached for a day"))
	var stale, refused int64
	if err := database.Pool.QueryRow(testwait.Context(t), `select
		(select read_marks from architecture_sources where project_key = 'ARCH' and repo = 'acme/stale'),
		(select read_marks from architecture_sources where project_key = 'ARCH' and repo = 'acme/refused')
	`).Scan(&stale, &refused); err != nil {
		t.Fatal(err)
	}
	if stale != 1 {
		t.Fatalf("the startup backstop marked the stale source %d times, want once", stale)
	}
	if refused != 0 {
		t.Fatalf("the startup backstop marked the refused source %d times while the push intake held its durable, want none", refused)
	}
	var unapplied []string
	printed := map[string]bool{}
	for line := range strings.Lines(string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))) {
		series, value, _ := strings.Cut(strings.TrimSpace(line), "} ")
		if !strings.HasPrefix(series, "envoy_dispatch_delivery_unapplied_total{") {
			continue
		}
		if printed[series] {
			t.Errorf("the server prints %s} twice, want one counter for the intake and the reconcile", series)
		}
		printed[series] = true
		if value != "0" {
			unapplied = append(unapplied, series+"} "+value)
		}
	}
	slices.Sort(unapplied)
	want := []string{
		`envoy_dispatch_delivery_unapplied_total{part="checks",outcome="gave_up"} 1`,
		`envoy_dispatch_delivery_unapplied_total{part="push",outcome="too_old"} 1`,
	}
	if !slices.Equal(unapplied, want) {
		t.Errorf("the server counts %q as not applied, want %q", unapplied, want)
	}
}
