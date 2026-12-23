package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// namedRepositoryVersion is the migration that gives events.github_deliveries the repository each
// row names (named_repository) and makes events.github_deliveries_public keep a row by it.
const namedRepositoryVersion = 20261222123001

// mainGithubDeliveriesPublic is events.github_deliveries_public as main's migration
// 20261217065554_events_store made it: a row is kept by its repository alone, so a row whose
// repository is empty passes the private filter.
const mainGithubDeliveriesPublic = `CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)`

// githubLaneRows are envelopes of GitHub's lane as the rows of events.bus_in the reader inserts,
// in JSONEachRow.
func githubLaneRows(t *testing.T, envelopes ...contracts.Envelope) string {
	t.Helper()
	var rows strings.Builder
	for _, envelope := range envelopes {
		if envelope.Topic == "" || envelope.Payload == "" {
			t.Fatalf("the envelope %q has no topic or no payload, so the listener would publish nothing", envelope.EventID)
		}
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": envelope.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	return rows.String()
}

// ciCopyOf is the copy GitHub's lane carries of a CI delivery of event from the repository named
// fullName (contracts.GithubCICopy), GitHub's body whole, with delivery and event id id; with
// marked, the marker that stands for that copy past the hub's max payload
// (contracts.GithubCICopyMarker) in its place.
func ciCopyOf(t *testing.T, event, fullName, id string, marked bool) contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(fullName, "/")
	body := map[string]any{
		"action":     "requested",
		"repository": map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		event:        map[string]any{"id": float64(41), "status": "queued", "head_sha": "SENTINEL_" + id},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: id, EventID: id, Body: body}
	copied, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatalf("GitHub's lane carries no copy of a %s delivery", event)
	}
	if marked {
		return contracts.GithubCICopyMarker(copied, input, 2<<20, "too large to publish whole")
	}
	return copied
}

// pullRequestOf is the listener's envelope of a pull request #7 opened in the repository named
// fullName, with delivery and event id id.
func pullRequestOf(fullName, id string) contracts.Envelope {
	owner, name, _ := strings.Cut(fullName, "/")
	return contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, Body: map[string]any{
		"action":       "opened",
		"repository":   map[string]any{"name": name, "full_name": fullName, "owner": map[string]any{"login": owner}},
		"pull_request": map[string]any{"number": float64(7), "title": "a pull request", "state": "open"},
	}})
}

// legion_reader reads no GitHub row of a private project's repository through
// events.github_deliveries_public, a CI delivery's copy and the marker that stands for one among
// them, and no GitHub row that names no repository. A copy is GitHub's body whole and a marker
// names its repository as a string, so neither has the listener's repo, and
// events.github_deliveries holds each with an empty repository. PV, private, names Acme/Private,
// which GitHub writes in its own case; PB, public, names acme/public. The store is first migrated
// as main was before the fix (telemetry.MigrateBefore), with events.github_deliveries_public as
// main made it, and holds: a check suite's copy and a check run's copy marker of each repository,
// a pull request of each from the listener, and an installation's event, which names no
// repository. Control on that schema: legion_reader reads the private repository's copy and
// marker, and the installation's event, and not its pull request.
// After the fix's migration the same rows, written before it, and a copy and a marker of each
// repository written after it, read as: each row's named_repository is its repository, from the
// payload where the row has none, in lower case; legion_reader reads the public repository's rows
// alone.
func TestLegionReaderReadsNoCICopyOfAPrivateRepository(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	applied, err := telemetry.MigrateBefore(ctx, store.Client(telemetrytest.Schema), namedRepositoryVersion)
	if err != nil {
		t.Fatalf("apply the migrations before %d: %v", namedRepositoryVersion, err)
	}
	t.Logf("the store before the fix: migrations %v", applied)
	store.GrantReaders(t)
	// The view as main's 20261217065554_events_store made it. A migration below the fix's version
	// that makes the view as the fix does (20261222101353_github_repository_ids) is in the set on a
	// branch that holds both, so the control sets main's view itself.
	if err := store.Client(telemetrytest.Admin).Exec(ctx, mainGithubDeliveriesPublic); err != nil {
		t.Fatalf("control: make events.github_deliveries_public as main made it: %v", err)
	}
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PV and PB: %v", err)
	}
	installation := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "installation", Delivery: "installation", EventID: "installation", Body: map[string]any{
		"action":       "deleted",
		"installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}},
		"repositories": []any{map[string]any{"id": float64(5), "full_name": "Acme/Private"}},
	}})
	// insert writes envelopes into events.bus_in, the table the reader inserts into, as login: the
	// admin before the fix, since the reader's login is made when the store's reader starts
	// (store.Migrate), and the reader's own login after it.
	insert := func(login telemetry.Login, envelopes ...contracts.Envelope) {
		t.Helper()
		if err := store.Client(login).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+githubLaneRows(t, envelopes...)); err != nil {
			t.Fatalf("insert the rows as %s: %v", login.User, err)
		}
	}
	insert(telemetrytest.Admin, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker", true),
		pullRequestOf("Acme/Private", "private-pr"),
		ciCopyOf(t, "check_suite", "acme/public", "public-copy", false), ciCopyOf(t, "check_run", "acme/public", "public-marker", true),
		pullRequestOf("acme/public", "public-pr"), installation)
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries_public")
	}

	before := seen()
	for _, leaked := range []string{"'private-copy'", "'private-marker'", "'installation'"} {
		if !strings.Contains(before, leaked) {
			t.Errorf("control: before the fix legion_reader reads %s, without %s, so the check cannot fail", before, leaked)
		}
	}
	if strings.Contains(before, "'private-pr'") {
		t.Errorf("control: before the fix legion_reader reads the private repository's pull request: %s", before)
	}
	t.Logf("control: before the fix legion_reader reads %s", before)

	if applied := store.Migrate(t); len(applied) == 0 || applied[0] != namedRepositoryVersion {
		t.Fatalf("the fix's run applied %v, want %d first", applied, namedRepositoryVersion)
	}
	insert(telemetrytest.Connect, ciCopyOf(t, "check_suite", "Acme/Private", "private-copy-after", false), ciCopyOf(t, "check_run", "Acme/Private", "private-marker-after", true),
		ciCopyOf(t, "check_suite", "acme/public", "public-copy-after", false), ciCopyOf(t, "check_run", "acme/public", "public-marker-after", true))

	named := store.Query(t, telemetrytest.Admin, "SELECT event_id, repository, named_repository FROM events.github_deliveries FINAL ORDER BY event_id")
	want := strings.Join([]string{
		"installation\t\t",
		"private-copy\t\tacme/private", "private-copy-after\t\tacme/private",
		"private-marker\t\tacme/private", "private-marker-after\t\tacme/private",
		"private-pr\tacme/private\tacme/private",
		"public-copy\t\tacme/public", "public-copy-after\t\tacme/public",
		"public-marker\t\tacme/public", "public-marker-after\t\tacme/public",
		"public-pr\tacme/public\tacme/public",
	}, "\n")
	if named != want {
		t.Errorf("events.github_deliveries holds (event, repository, named_repository):\n%s\nwant:\n%s", named, want)
	}
	if after, want := seen(), "['public-copy','public-copy-after','public-marker','public-marker-after','public-pr']"; after != want {
		t.Errorf("after the fix legion_reader reads %s, want the public repository's rows alone, %s", after, want)
	}
}
