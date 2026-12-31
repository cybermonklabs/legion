package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStartedServerDoesTheWorkOfItsKeptEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, succeeded_at)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}', now());
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since) values
		('a-push', 'notifications.github.acme.arch.push', '{"kind":"push","repo":"acme/arch","ref":"refs/heads/main","after":"cafef00d"}', 'push', '', now()),
		('a-bad-settlement', 'notifications.github.acme.arch.pr.x.checks', '{"kind":"checks","repo":"acme/arch","number":"x"}', 'checks', '', now()),
		('an-old-push', 'notifications.github.acme.arch.push', '{"kind":"push","repo":"acme/arch","ref":"refs/heads/main"}', 'push', '', now() - interval '28 days 1 minute')`); err != nil {
		t.Fatal(err)
	}
	_, natsURL := testnats.Start(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"Service Unavailable"}`)
	}})
	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	process.awaitLoggedLine(t, logLineStarting("dispatch delivery: delivery is not configured"))

	var kept, due int
	if err := database.Pool.QueryRow(testwait.Context(t), `select (select count(*) from delivery_owed_envelopes),
		(select count(*) from architecture_sources where project_key = 'ARCH' and repo = 'acme/arch'
		 and branch = 'main' and read_owed_at is not null and read_marks = 1)`).Scan(&kept, &due); err != nil {
		t.Fatal(err)
	}
	if kept != 0 || due != 1 {
		t.Errorf("after the first pass %d events are kept and %d architecture sources are due, want none and the one that the push names", kept, due)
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
