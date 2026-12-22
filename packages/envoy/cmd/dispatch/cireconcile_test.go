package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The process reads the listener's CI record bucket through two readers that main wires over its
// one publisher client (ciRecordReaders): the merge window reconcile's, which reads the one key a
// head's identity builds as it always has, and the check states settler's (api.Deps.CIRecords),
// which reads a head under every case spelling of its repository's name. Each row writes one
// record, as the listener's webhook route writes it, under a name that differs from the one the
// head is asked under, and reads it through both readers over a client built as main builds its
// publisher, on a NATS of its own: the settler's reader answers the record, and the merge window's
// answers no record, with no error. A process that wired one reader for both fails a row here.
func TestWiredCIRecordReadersSeparateTheSettlersLookupFromMergeWindow(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	window, settler := ciRecordReaders(client)
	for _, row := range []struct {
		name                    string
		storedOwner, storedRepo string
		askedOwner, askedRepo   string
		number                  string
	}{
		// The webhook keys the record under GitHub's case, and Dispatch stores the repository
		// lower-cased.
		{name: "a spelling that differs in case alone", storedOwner: "Acme", storedRepo: "Widgets", askedOwner: "acme", askedRepo: "widgets", number: "70"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sha := fmt.Sprintf("%040s", row.number)
			if err := listener.Record(testnats.Context(t), contracts.CIObservation{
				Owner: row.storedOwner, Repo: row.storedRepo, Number: row.number, SHA: sha, CheckName: "acme-unit",
				CheckRunID: 901, URL: "https://github.com/" + row.storedOwner + "/" + row.storedRepo + "/runs/901",
				Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339),
			}); err != nil {
				t.Fatalf("record acme-unit's run under %s/%s#%s as the webhook does: %v", row.storedOwner, row.storedRepo, row.number, err)
			}
			state, held, err := settler.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha)
			check, ran := state.Checks["acme-unit"]
			if err != nil || !held || !ran || check.Status != "completed" || check.Conclusion != "success" {
				t.Fatalf("the settler's reader asked under %s/%s#%s answered held %t, acme-unit %+v (ran %t), error %v; "+
					"want the success recorded under %s/%s", row.askedOwner, row.askedRepo, row.number, held, check, ran, err,
					row.storedOwner, row.storedRepo)
			}
			if _, held, err := window.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha); held || err != nil {
				t.Fatalf("the merge window's reader asked under %s/%s#%s answered held %t, error %v; want no record, as it "+
					"reads the one key that name builds", row.askedOwner, row.askedRepo, row.number, held, err)
			}
		})
	}
}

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
	documents := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: broker, Identity: identity})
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
	closeWatch, ok := startup.buildAppContext()
	if !ok {
		t.Fatal("application setup stopped before wiring the event reader")
	}
	t.Cleanup(closeWatch)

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
	if err := listener.Record(ctx, contracts.CIObservation{
		Owner: owner, Repo: repo, Number: "7", SHA: sha, CheckName: "ci-ok", CheckRunID: 901,
		URL: "https://github.com/acme/widgets/runs/901", Status: "completed", Conclusion: "success", ObservedAt: completedAt,
	}); err != nil {
		t.Fatal(err)
	}
	want, err := time.Parse(time.RFC3339, completedAt)
	if err != nil {
		t.Fatal(err)
	}

	gate := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, cistore.Key(owner, repo, "7", sha))
	t.Cleanup(gate.Release)
	readCtx, cancel := context.WithTimeout(ctx, 3*bus.RequestTimeout)
	defer cancel()
	journalled := make(chan error, 1)
	go func() {
		journalled <- delivery.RecordWindowEvents(readCtx, database.Pool, nil, startup.windowRecords, []string{fullRepo},
			map[string]string{"kind": "checks", "repo": fullRepo, "number": "7", "sha": sha},
			map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"ci-ok","id":901,"conclusion":"success"}]`)}, "")
	}()
	testwait.Receive(t, "the intake's CI lookup to reach the proxy", gate.Held())
	// The bounded lookup starts after the journal's request. Its timeout proves the
	// journal's request was held past a full reconcile attempt before the proxy lets it through.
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
