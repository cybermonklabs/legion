//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/nettimeout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestWindowJournalKeepsCompletionTimePastReconcileReadDeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	proxy := testnats.StartProxy(t, natsURL)
	client := connectDispatchPublisher(t, natsURL, proxy.URL())
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	boot := bootConfig{IdentityHeader: "X-Test-Identity"}
	identity := requestIdentityFor(boot, testSigningKey, people, nil, nil, nil)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: identity})
	t.Cleanup(func() {
		if err := documents.Shutdown(ctx); err != nil {
			t.Errorf("shut down documents: %v", err)
		}
	})
	startup := startupState{
		ctx: ctx, boot: boot, database: database, natsClient: client, broker: broker, documentService: documents,
		built: routes.AppContextOptions{
			Store: database, People: people, SigningKey: testSigningKey, Identity: identity,
			Events: broker, Docs: documents, ServerURL: "https://dispatch.example",
		},
	}
	if !startup.buildAppContext() {
		t.Fatal("application setup stopped before wiring the event reader")
	}

	const (
		owner       = "acme"
		repo        = "widgets"
		fullRepo    = owner + "/" + repo
		sha         = "0123456789abcdef0123456789abcdef01234567"
		completedAt = "2026-01-01T00:20:00Z"
	)
	for _, statement := range []string{
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		 values ($1, 'main', $2, '{ci-ok}', now())`,
		`insert into pull_request_heads (repo, number, head_sha, state)
		 values ($1, 7, $2, 'open')`,
		`insert into pull_request_window_facts (repo, number, head_sha)
		 values ($1, 7, $2)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, fullRepo, sha); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := listener.Record(ctx, contracts.CIObservation{
		Owner: owner, Repo: repo, Number: "7", SHA: sha, CheckName: "ci-ok", CheckRunID: 901,
		URL: "https://github.com/acme/widgets/runs/901", Status: "completed", Conclusion: "success", ObservedAt: completedAt,
	}); err != nil {
		t.Fatal(err)
	}
	want, err := time.Parse(time.RFC3339, completedAt)
	if err != nil {
		t.Fatal(err)
	}

	gate := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+cievidence.BucketName, cirecord.Key(owner, repo, "7", sha))
	t.Cleanup(gate.Release)
	readCtx, cancel := context.WithTimeout(ctx, 3*envoybustest.RequestTimeout)
	defer cancel()
	journalled := make(chan error, 1)
	go func() {
		journalled <- delivery.RecordWindowEvents(readCtx, database.Pool, nil, []string{fullRepo},
			map[string]string{"kind": "checks", "repo": fullRepo, "number": "7", "sha": sha},
			map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"ci-ok","id":901,"conclusion":"success"}]`)}, "", startup.windowRecords)
	}()
	testwait.Receive(t, "the intake's CI lookup to reach the proxy", gate.Held())
	if _, found, err := startup.windowReconcileRecords.Head(readCtx, owner, repo, "7", sha); found || !nettimeout.InChain(err) || readCtx.Err() != nil {
		t.Fatalf("bounded CI lookup: found %t, error %v, parent error %v; want only the lookup to time out", found, err, readCtx.Err())
	}
	gate.Release()
	eventErr := testwait.Receive(t, "the check run journal to finish", journalled)
	var got time.Time
	if err := database.Pool.QueryRow(ctx, `select event_at from merge_window_events
		where repo = $1 and number = 7 and kind = 'check_run' and source_id = '901'`, fullRepo).Scan(&got); err != nil {
		t.Fatalf("read the journal: %v; writing it returned %v", err, eventErr)
	}
	if eventErr != nil || !got.Equal(want) {
		t.Fatalf("journal kept %s, write returned %v; want GitHub's completion time %s", got, eventErr, want)
	}
}
