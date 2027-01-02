package architecture

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func (b *pushBus) publishGitHub(t *testing.T, event, delivery, id string, body map[string]any) {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: delivery, Body: body, EventID: "event-" + id, TraceID: "trace-" + id,
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("a %s delivery %s makes %d envelopes, want 1", event, delivery, len(items))
	}
	items[0].DedupeKey = "github." + id
	if err := items[0].Validate(); err != nil {
		t.Fatalf("the envelope of %s delivery %s: %v", event, delivery, err)
	}
	before := b.lastSequence(t)
	if err := b.publisher.Publish(items[0]); err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
	if after := b.lastSequence(t); after != before+1 {
		t.Fatalf("the stream's last sequence went from %d to %d after the publish of %s; want one more message", before, after, id)
	}
}

func (b *pushBus) lastSequence(t *testing.T) uint64 {
	t.Helper()
	stream, err := b.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream.State.LastSeq
}

func pushBody(t *testing.T, owner, name, ref string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(pushFixture)
	if err != nil {
		t.Fatalf("read the push fixture: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the push fixture: %v", err)
	}
	body["ref"] = ref
	body["repository"] = map[string]any{
		"name": name, "full_name": owner + "/" + name, "owner": map[string]any{"login": owner},
	}
	return body
}

func lastCommitOf(t *testing.T, database *store.Store, repo string) string {
	t.Helper()
	var commit string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(last_commit, 'never imported') from architecture_sources where project_key = 'CORE' and repo = $1
	`, repo).Scan(&commit); err != nil {
		t.Fatalf("read CORE's source %s: %v", repo, err)
	}
	return commit
}

func marked(t *testing.T, database *store.Store) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select read_owed_at is not null from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&marked); err != nil {
		t.Fatalf("read the mark of CORE's source: %v", err)
	}
	return marked
}

func TestAnEventThatEndsAccessDefersItsInstallationReadUntilFirstUse(t *testing.T) {
	t.Parallel()
	installation := map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}}
	arch := map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo, "private": true,
		"owner": map[string]any{"login": "legion"}}
	for _, row := range []struct {
		name, event string
		body        map[string]any
	}{
		{"an installation deleted", "installation", map[string]any{"action": "deleted", "installation": installation,
			"repositories": []any{arch}}},
		{"an installation suspended", "installation", map[string]any{"action": "suspend", "installation": installation,
			"repositories": []any{arch}}},
		{"the repository removed from the installation", "installation_repositories", map[string]any{"action": "removed",
			"installation": installation, "repositories_added": []any{}, "repositories_removed": []any{arch}}},
		{"the repository made private", "repository", map[string]any{"action": "privatized", "repository": arch,
			"installation": map[string]any{"id": float64(11)}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			var total, installationReads atomic.Int64
			upstream := fake.handler()
			importer.github = newGitHubClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				total.Add(1)
				if r.Header.Get("Authorization") == "Bearer ghs_fake_source" {
					installationReads.Add(1)
				}
				upstream.ServeHTTP(w, r)
			}))
			if answer := syncCore(context.Background(), importer); answer.err != nil {
				t.Fatalf("import the source: %+v", answer)
			}
			fake.installationStatus = http.StatusNotFound
			pushes := startPushBus(t, importer, database)
			before := total.Load()
			pushes.publishGitHub(t, row.event, "end-1", "end-1", row.body)
			pushes.awaitHandedOver(t)
			waitForPushWorkers(t, importer)
			if got := total.Load() - before; got != 0 {
				t.Fatalf("the access event reached GitHub %d times, want zero", got)
			}
			var invalidations int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'github_repository.invalidated'`).Scan(&invalidations); err != nil || invalidations != 1 {
				t.Fatalf("the access event published %d invalidations, want one: %v", invalidations, err)
			}
			t.Log("AUTHORITY_RECEIVES event charged=0 total=0")
			beforeInstallation := installationReads.Load()
			beforeLookups, _ := fake.lookups()
			if answer := syncCore(t.Context(), importer); answer.err == nil {
				t.Fatalf("first use after the event answered %+v, want a refusal", answer)
			}
			lookups, _ := fake.lookups()
			if got := total.Load() - before; got != 1 || lookups-beforeLookups != 1 || installationReads.Load() != beforeInstallation {
				t.Fatalf("first use received %d requests, %d installation lookups and %d installation-token requests, want 1, 1 and 0",
					got, lookups-beforeLookups, installationReads.Load()-beforeInstallation)
			}
			t.Log("AUTHORITY_RECEIVES first_use charged=0 total=1")
			if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
				t.Fatalf("after first use the source records %s; want GitHub's refusal of its read", recorded)
			}
		})
	}
}

func TestAGrantMarksSourcesOnItsInstallationOrAccount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		installation int64
		account      string
		marked       bool
	}{
		{"a grant on the source's installation", 11, "", true},
		{"a grant on another installation of the repository's owner", 12, "Legion", true},
		{"a grant on another installation of another account", 12, "acme", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if answer := syncCore(ctx, importer); answer.err != nil {
				t.Fatalf("import the source: %+v", answer)
			}
			fake.commit = commitTwo
			before := countsOf(fake)
			grantReaches(t, importer, database, row.installation, row.account)
			if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
				t.Fatalf("the grant made %+v GitHub calls; want zero", made)
			}
			if marked := grantMarked(t, database, archRepo); marked != row.marked {
				t.Fatalf("the source has a pending grant mark: %t, want %t", marked, row.marked)
			}
			if got := lastCommitOf(t, database, archRepo); got != commitOne {
				t.Fatalf("after the grant the source holds %s; want %s", got, commitOne)
			}
		})
	}
}

func TestAGrantStoresItsMarkForTheNextProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	importer.Close()
	grantReaches(t, importer, database, 11, "legion")
	if marked(t, database) || !grantMarked(t, database, archRepo) {
		t.Fatal("the grant did not leave only a deferred grant mark")
	}
	fake.commit = commitTwo
	next := restartedImporter(t, importer)
	drainOwed(t, next)
	if got := lastCommitOf(t, database, archRepo); got != commitOne || !grantMarked(t, database, archRepo) {
		t.Fatalf("the next process read before the source was due: commit %s", got)
	}
	ageSync(t, database, "25 hours")
	startReads(t, next)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo || grantMarked(t, database, archRepo) {
		t.Fatalf("the backstop read stored %s and left a grant mark: %t", got, grantMarked(t, database, archRepo))
	}
}

func grantMarked(t *testing.T, database *store.Store, repo string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(t.Context(), `select grant_owed_at is not null
		from architecture_sources where project_key = 'CORE' and repo = $1`, repo).Scan(&marked); err != nil {
		t.Fatalf("read the grant mark of %s: %v", repo, err)
	}
	return marked
}

// The start mark reads a source no answer reached for a day, so a push that never reached the
// importer leaves its source stale a day at most; it reads no source an answer reached within the
// day.
func TestTheStartMarkReadsASourceNoAnswerReachedForADay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	for _, repo := range []string{archRepo, infraRepo} {
		if _, err := importer.Sync(ctx, "CORE", repo); err != nil {
			t.Fatalf("import %s: %v", repo, err)
		}
	}
	importer.Close()
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = last_sync_at - case when repo = $1 then interval '25 hours' else interval '23 hours' end,
		    answered_at = answered_at - case when repo = $1 then interval '25 hours' else interval '23 hours' end
	`, infraRepo); err != nil {
		t.Fatalf("age the sources' reads: %v", err)
	}
	fake.commit = commitTwo
	fake.repos[infraRepo].commit = commitInfraTwo
	before := countsOf(fake)
	startReads(t, restartedImporter(t, importer))
	if got := lastCommitOf(t, database, infraRepo); got != commitInfraTwo {
		t.Fatalf("after the start mark %s, read 25 hours ago, holds %s; want its moved head %s", infraRepo, got, commitInfraTwo)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("after the start mark %s, read 23 hours ago, holds %s; want %s, which no mark read again", archRepo, got, commitOne)
	}
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the start mark made %+v GitHub calls; want the one head lookup of the source read 25 hours ago", made)
	}
}

// A push's read that GitHub fails with a 5xx leaves the source owed, so a process that stops before
// the retry time leaves the source to the next process, which reads it once that time comes.
func TestAReadGitHubFailedLeavesItsSourceOwedToTheNextProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit, fake.treeStatus = commitTwo, http.StatusBadGateway
	pushImport(t, importer)
	importer.Close()
	if !marked(t, database) {
		t.Fatalf("after a read GitHub failed the source records %s and is owed no read; want it owed, so the next process reads it",
			recordedImport(t, database))
	}
	fake.treeStatus = 0
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, restartedImporter(t, importer))
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the next process's read the source holds %s; want the pushed %s", got, commitTwo)
	}
}

// A running process marks each hour, by the database's clock, a source no answer reached for a
// day, and reads only such a source; its own clock does not move here.
func TestARunningProcessReadsEachHourASourceNoAnswerReachedForADay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	hours := clocktest.New(time.Now())
	importer.Clock = hours
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, importer)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	hour := func(what string) {
		t.Helper()
		next := hours.Now().Add(time.Hour)
		testwait.Until(t, what+": the hourly check to arm", func() (string, bool) {
			select {
			case <-done:
				t.Fatalf("%s: Run returned after its start mark; want it to mark each hour until its context ends", what)
			default:
			}
			return "", slices.Contains(hours.Armed(), next)
		})
		hours.Advance(time.Hour)
		hours.AwaitArmedAt(t, what+": the mark to end and arm the next", next.Add(time.Hour))
		waitForPushWorkers(t, importer)
	}
	ageSync(t, database, "23 hours")
	fake.commit = commitTwo
	before := countsOf(fake)
	hour("a source read 23 hours ago")
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the check over a source read 23 hours ago made %+v GitHub calls; want none", made)
	}
	ageSync(t, database, "2 hours")
	hour("a source read 25 hours ago")
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the check over a source read 25 hours ago made %+v GitHub calls; want its one head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the check the source holds %s; want its moved head %s", got, commitTwo)
	}
	hour("a source read within the hour")
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the check after the read made %+v GitHub calls in all; want no more than the read's", made)
	}
}

// One GitHub delivery of a push is imported once, however many times the intake receives it.
func TestADeliveryOfAPushReceivedTwiceIsImportedOnce(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	pushes := startPushBus(t, importer, database)
	body := pushBody(t, "legion", "arch", "refs/heads/main")
	pushes.publishGitHub(t, "push", "push-once", "push-once-1", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after the push the source records %s; want an import of %s", recorded, commitOne)
	}
	before := countsOf(fake)
	pushes.publishGitHub(t, "push", "push-once", "push-once-2", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the second receipt of the push's delivery made %+v GitHub calls; want none", made)
	}
}

// A push's read whose installation token GitHub fails to mint with a 5xx leaves the source owed,
// and the read at its retry time mints again and imports it.
func TestAReadWhoseTokenMintGitHubFailedWithA5xxIsReadAgainAtItsRetry(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), mintStatus: http.StatusBadGateway, mintFailures: 1}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if !marked(t, database) {
		t.Fatalf("after the mint GitHub failed the source records %s and is owed no read; want it owed", recordedImport(t, database))
	}
	if _, err := database.Pool.Exec(context.Background(), `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after the read at the retry time the source records %s; want an import of %s", recorded, commitOne)
	}
	if mints := fake.mintCount(); mints != 2 {
		t.Fatalf("the reads asked GitHub for %d tokens; want 2, the failed mint and the one at the retry time", mints)
	}
}

func TestAnAddedRepositoryWaitsForItsNextArchitectureRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	for _, repo := range []string{archRepo, infraRepo} {
		if _, err := importer.Sync(ctx, "CORE", repo); err != nil {
			t.Fatalf("import %s: %v", repo, err)
		}
	}
	pushes := startPushBus(t, importer, database)
	before := countsOf(fake)
	body := map[string]any{
		"action": "added", "installation": map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}},
		"repositories_added":   []any{map[string]any{"id": float64(7), "full_name": strings.ToUpper(archRepo)}},
		"repositories_removed": []any{map[string]any{"id": float64(8), "full_name": infraRepo}},
	}
	pushes.publishGitHub(t, "installation_repositories", "grant-1", "grant-1", body)
	pushes.awaitHandedOver(t)
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the grant caused eager GitHub reads: %+v", made)
	}
	if !grantMarked(t, database, archRepo) || grantMarked(t, database, infraRepo) {
		t.Fatalf("the grant did not mark only its named repository %s", archRepo)
	}
	fake.commit = commitTwo
	pushImport(t, importer)
	if result := lastCommitOf(t, database, archRepo); result != commitTwo || grantMarked(t, database, archRepo) {
		t.Fatalf("the next push read stored %s and left the grant owed: %t", result, grantMarked(t, database, archRepo))
	}
	if result := lastCommitOf(t, database, infraRepo); result != commitInfraOne || grantMarked(t, database, infraRepo) {
		t.Fatalf("the other repository stored %s and is owed from the grant: %t", result, grantMarked(t, database, infraRepo))
	}
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant and push made %+v GitHub calls; want the push's one branch-head read", made)
	}
}
