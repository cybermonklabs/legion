package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ciMapWriter is a pool or a transaction, either of which the architecture importer writes a CI
// checks map through.
type ciMapWriter interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// importCIChecksMap stores the version of repo's .dispatch/ci-checks.yaml whose blob is blob and
// whose status creator is creator (none where nil), and points repo's map head at it with the next
// read order of ci_check_map_read_seq, as the architecture importer's write does in the
// transaction that ends a sync of commit.
func importCIChecksMap(t *testing.T, w ciMapWriter, repo, blob, commit string, creator *cichecks.StatusCreator) {
	t.Helper()
	ctx := context.Background()
	var login *string
	var id *int64
	if creator != nil {
		login, id = &creator.Login, &creator.ID
	}
	var mapID int64
	if err := w.QueryRow(ctx, `
		insert into ci_check_maps (repo, commit_sha, blob_sha, apps, status_creator_login, status_creator_id)
		values ($1, $2, $3, '{}', $4, $5)
		returning id`, repo, commit, blob, login, id).Scan(&mapID); err != nil {
		t.Fatalf("store the CI checks map %s of %s: %v", blob, repo, err)
	}
	if _, err := w.Exec(ctx, `
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		values ($1, $2, $3, nextval('ci_check_map_read_seq'))
		on conflict (repo) do update
		set map_id = excluded.map_id, commit_sha = excluded.commit_sha, read_seq = excluded.read_seq, updated_at = now()
		where ci_check_map_heads.read_seq <= excluded.read_seq`,
		repo, mapID, commit); err != nil {
		t.Fatalf("point the CI checks map head of %s at %s: %v", repo, blob, err)
	}
}

// A change of a repository's CI checks map head is a write a state is computed from: with a trusted
// success of k3's context standing at an open head of the repository, an import of a map that names
// its creator publishes k3 yes from the status, a rolled-back import of a map that drops the
// creator marks nothing and publishes nothing, and the committed import of that map publishes k3 no
// for no_result, the status absent, with no other write between them.
func TestAnImportedCIChecksMapRedecidesTheStatesOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	creator := &cichecks.StatusCreator{Login: "acme-ci", ID: 4242}
	status, ok := contracts.NormalizeStatusObservation(contracts.StatusObservation{Owner: owner, Repo: name, Number: "70",
		SHA: eachHeadH1, Context: checkStatesJob, State: "success", CreatedAt: ciRunCompletedAt,
		URL: "https://ci.example.com/" + checkStatesJob, CreatorLogin: creator.Login, CreatorID: creator.ID})
	if !ok {
		t.Fatal("the trusted success maps to no observation")
	}
	if _, err := rig.ci.writer().RecordStatusRead(testnats.Context(t), contracts.CIHead{Owner: owner, Repo: name, Number: "70", SHA: eachHeadH1},
		[]contracts.StatusObservation{status}, 0); err != nil {
		t.Fatalf("record the trusted success of %s: %v", checkStatesJob, err)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "k3 under no map", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "no_result"})

	importCIChecksMap(t, rig.database.Pool, ciJobRepository, "blob-trusting", eachHeadH1, creator)
	wantEvents(t, "k3 under a map that trusts the status's creator", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "yes", ""})

	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	importCIChecksMap(t, tx, ciJobRepository, "blob-rolled-back", eachHeadH2, nil)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the import: %v", err)
	}
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("the rolled-back import left %d marks of %s, want none", marks, rig.issue)
	}
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the rolled-back import published %v, want nothing", eventLines(events))
	}

	importCIChecksMap(t, rig.database.Pool, ciJobRepository, "blob-without-creator", eachHeadH2, nil)
	wantEvents(t, "k3 under a map that names no creator", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "no_result"})
	if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); row.ciCase != "absent" {
		t.Fatalf("k3 at H1 has ci_case %q, want absent", row.ciCase)
	}
}
