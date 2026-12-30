package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWiredCIRecordReadersSeparateTheSettlersLookupFromMergeWindow(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	window, settler := ciRecordReaders(client, cirecord.WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	for _, row := range []struct {
		name                    string
		storedOwner, storedRepo string
		askedOwner, askedRepo   string
		number                  string
	}{
		{name: "a spelling that differs in case alone", storedOwner: "Acme", storedRepo: "Widgets", askedOwner: "acme", askedRepo: "widgets", number: "70"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sha := fmt.Sprintf("%040s", row.number)
			if _, err := listener.Record(testnats.Context(t), contracts.CIObservation{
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

func TestCIReconcileWriterKeepsTheWindowsAndTheBotsRunsOutOfTheOtherAppsRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	bucket := ciStateBucket(t, natsURL)
	_, pemText := githubtest.Key(t)
	const windowApp = 4242
	app := &auth.AppConfig{ID: windowApp, ClientID: "Iv1.cireconcile", PEM: pemText}
	reconciler, err := ciReconciler(client, database, app, "http://"+testport.Refused(t), ciReconcileVerdictApp, nil,
		time.Minute, &registeredInstance{}, nil, nil, newCIVerifyWatch(os.Stderr), clocktest.TimeoutsAtGiveUp(t, clock.Real()), os.Stderr)
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconciler: %v, %v", reconciler, err)
	}
	writer, err := reconciler.Open()
	if err != nil {
		t.Fatalf("bind the reconciler's CI record writer: %v", err)
	}
	completed := time.Now().UTC().Truncate(time.Second)
	for i, row := range []struct{ name, app string }{
		{checknames.MergeWindowCheck, strconv.Itoa(windowApp)},
		{checknames.MergeBotCheck, strconv.FormatInt(mergewindow.MergeBotApp, 10)},
	} {
		number := strconv.Itoa(i + 1)
		run := func(id uint64, app, conclusion string, at time.Time) contracts.CIObservation {
			return contracts.CIObservation{
				Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA,
				AppID: app, CheckName: row.name, CheckRunID: id, Status: "completed", Conclusion: conclusion,
				ObservedAt: at.Format(time.RFC3339), CompletedAt: at.Format(time.RFC3339),
			}
		}
		own := run(100, row.app, "failure", completed)
		foreign := run(101, "15368", "success", completed.Add(time.Minute))
		head := contracts.CIHead{Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA}
		if _, err := writer.RecordHeadRuns(t.Context(), head, []contracts.CIObservation{own, foreign}); err != nil {
			t.Fatalf("record App %s's %s run beside another App's newer run: %v", row.app, row.name, err)
		}
		entry, err := bucket.Get(cirecord.Key(ciReconcileOwner, ciReconcileName, number, ciReconcileHeadSHA))
		if err != nil {
			t.Fatalf("read the record of %s: %v", row.name, err)
		}
		var state cirecord.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode the record of %s: %v", row.name, err)
		}
		if primary := state.Checks[row.name]; uint64(primary.CheckRunID) != foreign.CheckRunID {
			t.Fatalf("the record's %s check is run %d, want the other App's newer run %d", row.name, primary.CheckRunID, foreign.CheckRunID)
		}
		for filed, held := range state.ChecksByApp[row.name] {
			if filed == row.app || uint64(held.CheckRunID) == own.CheckRunID {
				t.Errorf("the reconciler's writer filed App %s's own %s run %d among the other Apps' runs under App %s: %+v",
					row.app, row.name, own.CheckRunID, filed, state.ChecksByApp)
			}
		}
	}
}

// Boot hands ENVOY_VERIFICATION_APP_ID to the CI reconcile's record writer
// (cistore.WithWriterVerificationApps): a Dispatch verification run of a named App that only the
// reconcile finds is first-marked as Dispatch's own, and a run of that name from another App is
// dropped. Negative control: cireconcile.go passing no WithWriterVerificationApps leaves the first
// run unmarked and stores the second.
func TestTheCIReconcilerGetsTheVerificationApps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	bucket := ciStateBucket(t, natsURL)
	_, pemText := githubtest.Key(t)
	const verificationApp = "4343"
	boot := resolveWith(t, map[string]string{contracts.VerificationAppIDsSetting: " " + verificationApp + " "})
	app := &auth.AppConfig{ID: 4242, ClientID: "Iv1.cireconcile", PEM: pemText}
	reconciler, err := ciReconciler(client, database, app, "http://"+testport.Refused(t), ciReconcileVerdictApp, boot.VerificationAppIDs,
		time.Minute, &registeredInstance{}, nil, nil, newCIVerifyWatch(os.Stderr), clocktest.TimeoutsAtGiveUp(t, clock.Real()), os.Stderr)
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconciler: %v, %v", reconciler, err)
	}
	writer, err := reconciler.Open()
	if err != nil {
		t.Fatalf("bind the reconciler's CI record writer: %v", err)
	}
	at := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	for i, row := range []struct {
		app  string
		kept bool
	}{{app: verificationApp, kept: true}, {app: "15368"}} {
		number := strconv.Itoa(i + 1)
		head := contracts.CIHead{Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA}
		run := func(name, app string, id uint64, conclusion string) contracts.CIObservation {
			return contracts.CIObservation{
				Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA,
				AppID: app, CheckName: name, CheckRunID: id, Status: "completed", Conclusion: conclusion,
				ObservedAt: at, CompletedAt: at,
			}
		}
		runs := []contracts.CIObservation{run("ci-ok", "15368", 100, "success"), run(checknames.DispatchVerificationCheck, row.app, 101, "failure")}
		if _, err := writer.RecordHeadRuns(t.Context(), head, runs); err != nil {
			t.Fatalf("record App %s's Dispatch verification run: %v", row.app, err)
		}
		entry, err := bucket.Get(cirecord.Key(ciReconcileOwner, ciReconcileName, number, ciReconcileHeadSHA))
		if err != nil {
			t.Fatalf("read the record of App %s's run: %v", row.app, err)
		}
		var state cirecord.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode the record of App %s's run: %v", row.app, err)
		}
		got, held := state.Checks[checknames.DispatchVerificationCheck]
		if row.kept && (!held || !got.Verification) {
			t.Errorf("App %s's Dispatch verification run is %+v (held %t), want it marked as Dispatch's own", row.app, got, held)
		}
		if !row.kept && (held || len(state.ChecksByApp[checknames.DispatchVerificationCheck]) != 0) {
			t.Errorf("App %s's Dispatch verification run is in the record (%+v, by App %+v), want it dropped", row.app, got, state.ChecksByApp)
		}
		if state.Checks["ci-ok"].CheckRunID != 100 {
			t.Errorf("the record's ci-ok is %+v, want run 100", state.Checks["ci-ok"])
		}
	}
}
