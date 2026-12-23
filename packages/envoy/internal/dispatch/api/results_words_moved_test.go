package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

const wordsMovedBranch = ` branches="` + partRef + `"`

func TestAResultCountsAfterOnlyItsChecksBranchesChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, before, after string
		missing, deferred   bool
	}{
		{name: "add", after: wordsMovedBranch},
		{name: "change", before: ` branches="` + partRef + ` ` + wholeIssueRef + `"`, after: wordsMovedBranch},
		{name: "remove", before: wordsMovedBranch},
		{name: "missing recorded text", after: wordsMovedBranch, missing: true},
		{name: "texts recorded by later indexing", after: wordsMovedBranch, deferred: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const id = "words"
			block := func(branches string) string {
				return checkStatesBlock(id, `surface="cli" run="go test ./..."`+branches, "The server builds.")
			}
			seed := row.before
			if row.missing {
				// An earlier block with the same words must not stand in for the missing version.
				seed = wordsMovedBranch
			}
			rig := newCheckStatesRig(t, block(seed))
			if row.missing {
				rig.upload(t, rig.issue, block(row.before))
			}
			route, _ := newRouteServer(t, rig)
			writeBranchCheckHead(t, headRuleRig{database: rig.database, issue: rig.issue}, 1, partRef, ciJobCommit, nil)
			pass := recordStored(t, rig.handler, rig.issue, id, ciJobCommit)
			assertWordsMoved(t, "before edit", checkOf(t, readResults(t, route, rig.issue), id), pass, false)
			rig.upload(t, rig.issue, block(row.after))
			if row.missing {
				deleted, err := rig.database.Pool.Exec(t.Context(), `delete from document_block_texts
					where artifact_id = $1 and block_id = $2 and version = $3`, rig.verification, id, pass.CheckVersion)
				if err != nil || deleted.RowsAffected() != 1 {
					t.Fatalf("delete the recorded block: %d rows (%v)", deleted.RowsAffected(), err)
				}
			}
			check := checkOf(t, readResults(t, route, rig.issue), id)
			if check.SHA256 == pass.CheckSHA256 || check.Version <= pass.CheckVersion {
				t.Fatalf("edit did not move both index stamps: version %d -> %d, digest %s -> %s",
					pass.CheckVersion, check.Version, pass.CheckSHA256, check.SHA256)
			}
			if row.deferred {
				// A later indexing pass can date a block's text to an earlier version without
				// recording that it indexed that whole version.
				deleted, err := rig.database.Pool.Exec(t.Context(), `delete from document_indexed_versions
					where artifact_id = $1 and version in ($2, $3)`, rig.verification, pass.CheckVersion, check.Version)
				if err != nil || deleted.RowsAffected() != 2 {
					t.Fatalf("delete the indexed-version markers: %d rows (%v)", deleted.RowsAffected(), err)
				}
				check = checkOf(t, readResults(t, route, rig.issue), id)
			}
			assertWordsMoved(t, "v1 results", check, pass, row.missing)
			v2 := "/api/v2/issues/" + rig.issue + "/checks"
			for _, path := range []string{v2, v2 + "?at=" + ciJobCommit} {
				response := dispatchRequest(t, route, http.MethodGet, path, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d: %s", path, response.Code, response.Body.String())
				}
				read := decodeBody[issueChecksV2](t, response)
				if len(read.Items) != 1 || read.Items[0].BlockID != id {
					t.Fatalf("GET %s: want only %s, got %+v", path, id, read.Items)
				}
				assertWordsMoved(t, path, read.Items[0].CheckBlock, pass, row.missing)
			}
			settleOwed(t, rig)
			want := stateAt{state: "yes"}
			if pass.Role != "" {
				want.roles = []string{pass.Role}
			}
			if row.missing {
				want = routeNoResult
			}
			wantPublished(t, "after edit", rig, id, ciJobRepository, ciJobCommit, want)
		})
	}
}

func TestAnyOtherChangeOfACheckMovesItsWords(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	owner := "/api/v1/issues/" + rig.issue
	uploadDocument(t, rig.handler, owner, "spec.md", twoRequirements)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	const body = "Read the [report](https://example.com/before)."
	var before, after strings.Builder
	var ciRows []string
	var ids []string
	for _, row := range []struct{ name, oldAttr, newAttr, newBody string }{
		{name: "text", newBody: "Read the [report](https://example.com/after)."},
		{name: "serves", oldAttr: ` serves="dispatch://` + rig.issue + `/spec#b-r1"`, newAttr: ` serves="dispatch://` + rig.issue + `/spec#b-r2"`},
		{name: "surface", oldAttr: ` surface="cli"`, newAttr: ` surface="api"`},
		{name: "run", oldAttr: ` run="go test ./..."`, newAttr: ` run="go test ./api"`},
		{name: "when", oldAttr: ` when="before_merge"`, newAttr: ` when="default_branch"`},
		{name: "negative_control", oldAttr: ` negative_control="Break the route."`, newAttr: ` negative_control="Break the reader."`},
		{name: "ci_check"},
		{name: "subject", oldAttr: ` subject="code"`, newAttr: ` subject="graph"`},
		{name: "program", oldAttr: ` program="dispatch"`, newAttr: ` program="envoy"`},
		{name: "ci_repo", newAttr: ` ci_repo="` + ciJobRepository + `"`},
	} {
		for _, together := range []bool{false, true} {
			id := strings.ReplaceAll(row.name, "_", "-")
			branches := wordsMovedBranch
			if together {
				id += "-with-branches"
				branches = ` branches="` + partRef + ` ` + wholeIssueRef + `"`
			}
			oldAttr, newAttr := row.oldAttr, row.newAttr
			words := row.newBody
			if words == "" {
				words = body
			}
			if row.name == "ci_check" {
				oldAttr = ` negative_control="Break the job."`
				newAttr = oldAttr
				ciRows = append(ciRows, id)
			}
			ids = append(ids, id)
			before.WriteString(checkStatesBlock(id, strings.TrimSpace(oldAttr+wordsMovedBranch), body) + "\n")
			after.WriteString(checkStatesBlock(id, strings.TrimSpace(newAttr+branches), words) + "\n")
		}
	}
	write := func(markdown string) uploadedArtifact {
		return uploadDocument(t, rig.handler, owner, "verification.md", markdown)
	}
	write(before.String())
	passes := make(map[string]displaymodel.CheckResult, len(ids))
	for _, id := range ids {
		passes[id] = recordStored(t, rig.handler, rig.issue, id, ciJobCommit)
	}
	prior := readResults(t, rig.handler, rig.issue)
	for _, id := range ids {
		assertWordsMoved(t, "before edit", checkOf(t, prior, id), passes[id], false)
	}
	version := write(after.String())
	addRecordedFixtureCIChecks(t, rig, version.Artifact.ID, version.Version.Number, ciRows)
	read := readResults(t, rig.handler, rig.issue)
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			check := checkOf(t, read, id)
			pass := passes[id]
			if check.Version <= pass.CheckVersion || check.SHA256 == pass.CheckSHA256 {
				t.Errorf("edit did not move both index stamps: version %d -> %d, digest %s -> %s",
					pass.CheckVersion, check.Version, pass.CheckSHA256, check.SHA256)
			}
			assertWordsMoved(t, "v1 results", check, pass, true)
		})
	}
}

func TestEachResultOfACheckIsJudgedAgainstItsOwnVersion(t *testing.T) {
	t.Parallel()
	const id = "words"
	block := func(run, branches string) string {
		return checkStatesBlock(id, `surface="cli" run="`+run+`"`+branches, "The server builds.")
	}
	rig := newCheckStatesRig(t, block("go test ./...", ""))
	route, _ := newRouteServer(t, rig)
	writeBranchCheckHead(t, headRuleRig{database: rig.database, issue: rig.issue}, 1, partRef, ciJobCommit, nil)
	older := recordStored(t, rig.handler, rig.issue, id, ciJobCommit)
	rig.upload(t, rig.issue, block("go test ./api", ""))
	newer := recordStored(t, rig.handler, rig.issue, id, ciJobCommit)
	rig.upload(t, rig.issue, block("go test ./api", wordsMovedBranch))

	read := readResults(t, route, rig.issue)
	check := checkOf(t, read, id)
	if older.CheckVersion >= newer.CheckVersion || newer.CheckVersion >= check.Version ||
		check.SHA256 == older.CheckSHA256 || check.SHA256 == newer.CheckSHA256 {
		t.Fatalf("expected three versions and both result digests to differ from the current digest: versions %d, %d, %d",
			older.CheckVersion, newer.CheckVersion, check.Version)
	}
	assertWordsMoved(t, "v1 results", check, newer, false)
	moved := resultRead(t, read, id, older.ID).CheckWordsMoved
	if moved == nil {
		t.Fatal("the older result did not answer check_words_moved")
	}
	if !*moved {
		t.Errorf("check_words_moved = false for result %s at version %d; want true", older.ID, older.CheckVersion)
	}
}

func TestARecordedCheckTextReadErrorDoesNotPublishAState(t *testing.T) {
	t.Parallel()
	const id = "words"
	block := func(branches string) string {
		return checkStatesBlock(id, `surface="cli" run="go test ./..."`+branches, "The server builds.")
	}
	rig := newCheckStatesRig(t, block(""))
	route, _ := newRouteServer(t, rig)
	writeBranchCheckHead(t, headRuleRig{database: rig.database, issue: rig.issue}, 1, partRef, ciJobCommit, nil)
	pass := recordStored(t, rig.handler, rig.issue, id, ciJobCommit)
	settleOwed(t, rig)
	want := stateAt{state: "yes", roles: []string{pass.Role}}
	wantPublished(t, "before edit", rig, id, ciJobRepository, ciJobCommit, want)
	rig.upload(t, rig.issue, block(wordsMovedBranch))
	after := lastEventID(t, rig.database)
	ctx := poolguard.WithTransactionTracking(t.Context())
	marks, _, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
	if err != nil || len(marks) == 0 {
		t.Fatalf("the edit left no due mark: %v (%v)", marks, err)
	}

	// This leaves the block index and other read inputs in place; only the text lookup fails. The
	// lookup reads the view document_block_history, which names its table by its oid, so the view
	// is what goes.
	rig.exec(t, `alter view document_block_history rename to unavailable_block_history`)
	response := dispatchRequest(t, route, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results", nil, "alice")
	if response.Code != http.StatusInternalServerError {
		t.Errorf("results status = %d, want %d: %s", response.Code, http.StatusInternalServerError, response.Body)
	}
	ran, failed, owed := rig.settler.settle(ctx, rig.issue)
	if !ran || !failed || owed {
		t.Errorf("settle = (%t, %t, %t), want it to fail and retry", ran, failed, owed)
	}
	rig.exec(t, `alter view unavailable_block_history rename to document_block_history`)
	left, _, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
	if err != nil || !slices.Equal(left, marks) {
		t.Errorf("failed settle left marks %v (%v), want %v", left, err, marks)
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Errorf("failed read published check states: %v", events)
	}
	wantPublished(t, "after failed read", rig, id, ciJobRepository, ciJobCommit, want)
	settleOwed(t, rig)
	wantPublished(t, "after retry", rig, id, ciJobRepository, ciJobCommit, want)
}

// A document write cannot add ci_check to a block with a recorded result. Install just that
// attribute in the stored version and its index, without changing the result or write validation.
func addRecordedFixtureCIChecks(t *testing.T, rig headRuleRig, artifact string, version int, ids []string) {
	t.Helper()
	var markdown string
	ctx := t.Context()
	if err := rig.database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifact, version).Scan(&markdown); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		read, err := refs.BlockTextAt(ctx, rig.database.Pool, artifact, id, version)
		if err != nil || read.Text == nil || strings.Count(markdown, *read.Text) != 1 {
			t.Fatalf("expected one indexed block %s in the current version: %+v (%v)", id, read, err)
		}
		open, rest, ok := strings.Cut(*read.Text, "}\n")
		if !ok {
			t.Fatalf("check %s has no opening line: %q", id, *read.Text)
		}
		block := open + ` ci_check="test job"}` + "\n" + rest
		markdown = strings.Replace(markdown, *read.Text, block, 1)
		_, err = rig.database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
			values ($1, $2, $3, $4) on conflict (artifact_id, block_id, version) do update set text = excluded.text`, artifact, id, version, block)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := rig.database.Pool.Exec(ctx, `update document_blocks set changed_version = $3, text_sha256 = $4
			where artifact_id = $1 and block_id = $2`, artifact, id, version, refs.BlockTextSum(block))
		if err != nil || updated.RowsAffected() != 1 {
			t.Fatalf("index the edit to %s: %d rows (%v)", id, updated.RowsAffected(), err)
		}
	}
	stamp := pmdoc.RendererVersion
	storeVersionAs(t, rig.database, artifact, version, markdown, &stamp)
}

func assertWordsMoved(t *testing.T, surface string, check displaymodel.CheckBlock, pass displaymodel.CheckResult, moved bool) {
	t.Helper()
	var read *displaymodel.CheckResult
	for i := range check.Results {
		if check.Results[i].ID == pass.ID {
			read = &check.Results[i]
			break
		}
	}
	if read == nil || read.CheckVersion != pass.CheckVersion || read.CheckSHA256 != pass.CheckSHA256 {
		t.Fatalf("%s: check %s did not return the pre-edit result %s intact", surface, check.BlockID, pass.ID)
	}
	if read.CheckWordsMoved == nil {
		t.Errorf("%s: check %s has no check_words_moved for result %s", surface, check.BlockID, pass.ID)
	} else if *read.CheckWordsMoved != moved {
		t.Errorf("%s: check %s check_words_moved = %t, want %t", surface, check.BlockID, *read.CheckWordsMoved, moved)
	}
	standing := check.PassStands
	resultIDs := standing.Results
	for _, subject := range standing.Subjects {
		if subject.Basis.Commit == ciJobCommit {
			resultIDs = subject.Results
		}
	}
	if moved {
		if standing.Answer == model.PassStandsYes || slices.Contains(resultIDs, pass.ID) {
			t.Errorf("%s: check %s pass_stands = %+v, want result %s not standing", surface, check.BlockID, standing, pass.ID)
		}
	} else if standing.Answer != model.PassStandsYes || !slices.Equal(resultIDs, []string{pass.ID}) {
		t.Errorf("%s: check %s pass_stands = %+v, want yes from %s alone", surface, check.BlockID, standing, pass.ID)
	}
}
