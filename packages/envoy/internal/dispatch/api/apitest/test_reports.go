//go:build testhooks

package apitest

import (
	"crypto/sha1" //nolint:gosec // A Git object ID is a SHA-1 digest; the fixture names blobs as Git does.
	"encoding/hex"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
)

// The repository settings and token claims of the fixtures of POST /api/v2/results' kind test_report:
// SpecResultsRepository, under its GitHub IDs, whose ci.yaml calls its publisher test-report.yaml
// at main, and whose merge-queue.yaml also reports merge group runs.
const (
	TestReportRepositoryID       = 4242
	TestReportRepositoryOwnerID  = 4241
	TestReportPublisher          = ".github/workflows/test-report.yaml"
	TestReportProducer           = ".github/workflows/ci.yaml"
	TestReportMergeGroupProducer = ".github/workflows/merge-queue.yaml"
	TestReportDefaultBranch      = "main"
	// TestReportTree is the Git tree that a fixture report's declaration list was read from.
	TestReportTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// TestReportSettings are DISPATCH_REPOSITORY_SETTINGS naming SpecResultsRepository.
func TestReportSettings() reposettings.Settings {
	return reposettings.Settings{SpecResultsRepository: {
		Name: SpecResultsRepository, ID: TestReportRepositoryID, DefaultBranch: TestReportDefaultBranch, Publisher: TestReportPublisher,
		Producers: []reposettings.Producer{
			{Workflow: TestReportProducer, Timeout: 3 * time.Hour},
			{Workflow: TestReportMergeGroupProducer, Timeout: time.Hour, MergeGroup: true},
		},
	}}
}

// TestReportToken is the results token of the publisher job of a push of commit to main, called by
// ci.yaml, scoped to project: run 7, attempt 1, check run SpecResultsCheckRun.
func TestReportToken(jkt, project, commit string) ciphertoken.Introspection {
	token := ResultsOnlyToken(jkt, project)
	token.Session = "ci-results:" + SpecResultsRepository + "/" + TestReportPublisher
	ref := "refs/heads/" + TestReportDefaultBranch
	token.CI = &cipheroauth.CIRun{
		Repository: SpecResultsRepository, RepositoryID: "4242", RepositoryOwnerID: "4241",
		CallingWorkflowRef: SpecResultsRepository + "/" + TestReportProducer + "@" + ref,
		WorkflowRef:        SpecResultsRepository + "/" + TestReportPublisher + "@refs/heads/" + TestReportDefaultBranch,
		JobWorkflowSHA:     SpecResultsCommit, Ref: ref, SHA: commit, EventName: "push",
		RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
	}
	return token
}

// TestReportOn moves a TestReportToken's run to ref and event, with the calling workflow taken at
// that ref, as GitHub's workflow_ref claim names it.
func TestReportOn(token *ciphertoken.Introspection, event, ref, calling string) {
	token.CI.EventName, token.CI.Ref = event, ref
	token.CI.CallingWorkflowRef = SpecResultsRepository + "/" + calling + "@" + ref
}

// TestReportDeclared is one declaration of a fixture report: a test, the file that declares it, the
// check it names and the outcome the report gives it ("" gives none).
type TestReportDeclared struct {
	TestID, File, Issue, Block string
	Revision                   int
	Outcome                    string
}

// TestReportBlob is the Git blob ID a fixture report gives a declaring file.
func TestReportBlob(path string) string {
	digest := sha1.Sum([]byte("blob " + path)) //nolint:gosec // see the import.
	return hex.EncodeToString(digest[:])
}

// TestReportBody is a complete report of run 7 attempt 1 at commit, of kind test_report and for
// project SpecResultsProject: its declaration list holds each declaration and each file they name,
// and its outcomes give each declared outcome.
func TestReportBody(commit, kind, event string, parents []string, declared ...TestReportDeclared) map[string]any {
	type check struct {
		Issue    string `json:"issue"`
		Block    string `json:"block"`
		Revision int    `json:"revision"`
	}
	type declaration struct {
		TestID string  `json:"test_id"`
		File   string  `json:"file"`
		Checks []check `json:"checks"`
	}
	declarations := []declaration{}
	files := []map[string]string{}
	outcomes := []map[string]string{}
	var paths []string
	count := 0
	for _, d := range declared {
		index := slices.IndexFunc(declarations, func(each declaration) bool { return each.TestID == d.TestID })
		if index < 0 {
			declarations = append(declarations, declaration{TestID: d.TestID, File: d.File})
			index = len(declarations) - 1
			if d.Outcome != "" {
				outcomes = append(outcomes, map[string]string{"test_id": d.TestID, "outcome": d.Outcome})
			}
		}
		declarations[index].Checks = append(declarations[index].Checks, check{Issue: d.Issue, Block: d.Block, Revision: d.Revision})
		count++
		if !slices.Contains(paths, d.File) {
			paths = append(paths, d.File)
			files = append(files, map[string]string{"path": d.File, "blob": TestReportBlob(d.File)})
		}
	}
	body := map[string]any{
		"kind": "test_report", "project": SpecResultsProject,
		"repository": SpecResultsRepository, "commit": commit, "run_id": 7, "run_attempt": 1, "run_kind": kind, "event": event,
		"inventory": map[string]any{
			"tree": TestReportTree, "file_count": len(files), "declaration_count": count, "files": files, "declarations": declarations,
		},
		"outcomes": outcomes,
	}
	if parents != nil {
		body["parents"] = parents
	}
	return body
}
