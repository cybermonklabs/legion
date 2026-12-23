package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The results of an issue's checks at a cut (decision 11). The read runs its present statements
// under the cut, which the store binds to the shadows: the Verification document, the results
// and the retractions are the rows at the cut. The checks come from the document's newest version
// at the cut, which the read parses as the present read parses the live text
// (checkBlocksAtTheCut). Where a result's commit stands, what a check compared its results with
// and what CI's run said are GitHub reads now. So the read at a cut makes no read of GitHub and
// reads no pull request head and no branch commit. It also writes none of what the present read
// writes (pull_request_heads, branch_commits and the event issue.pull_request_attribution_changed).
// It leaves those fields out (checksAtTheCut).

// refuseResultsCommitAtCut refuses a read of the results at a cut that names a commit (?at=,
// refuseParameterAtCut): the read compares a result with the commit through GitHub now, and a
// read at a cut makes no GitHub read. It reports whether it answered.
func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseParameterAtCut(w, r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now")
}

// checkBlocksAtTheCut is checkBlocksOf at the cut ctx carries: every check block of the newest
// version at the cut of artifact, the Verification document (checkBlocksOfTree), read back as
// every read of a stored version that can refuse it reads one (docs.ReadStoredVersion: admitted
// by the schema version it declares, then parsed as the present read parses the live text), with
// its issue and its reference (addressChecks). A version a newer build wrote - it declares a
// schema version this build does not read, or holds an element it does not know - is refused 409
// DOC_NEWER_CONTENT, as every read of a document refuses it; any other refusal is the parser's
// own error, which the route answers as it always has. The text of a check's tree is the text
// that the index recorded, as the present read takes it from the live text. It reads and fills in
// no check's version or digest (reason E). The block index of a version can be written after the
// version is saved: a write defers it (docs' IndexDocumentReferences), and the reconciliation
// re-indexes a version in place. No record gives the time of that write, so no record gives what
// the index held at the cut, and the answer leaves both out (checksAtTheCut). One batch reads the
// version and what the index recorded of its blocks, and nothing is read from the live document.
func (s *server) checkBlocksAtTheCut(ctx context.Context, artifact model.Artifact, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	stored, _, recorded, err := s.versionAtTheCut(ctx, artifact.ID, true)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s at the cut: %w", artifact.ID, err)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, fmt.Errorf("read the check blocks of document %s: %w", artifact.ID, err)
	}
	checks := checkBlocksOfTree(artifact.ID, tree, recorded, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	addressChecks(checks, artifact)
	return checks, nil
}

// checkBlocksOfRendering is checkBlocksOfTree of markdown, a live rendering of document
// artifactID, parsed as every read of the live text parses it (parseTypedBlocks).
func checkBlocksOfRendering(artifactID, markdown string, texts map[string]string, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	tree, err := parseTypedBlocks(artifactID, "check", markdown)
	if err != nil {
		return nil, err
	}
	return checkBlocksOfTree(artifactID, tree, texts, trees), nil
}

// checkBlocksOfTree is checkBlocksIn of tree, the parse of a rendering of document artifactID,
// with texts the text the block index stores for each block, by id (visitTypedBlocks).
func checkBlocksOfTree(artifactID string, tree *pmdoc.Node, texts map[string]string, trees *displayTreeReader) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	var typedTrees []typedBlockTree
	visitTypedBlocks(tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree typedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, blockWords(node), []displaymodel.CheckResult{}
		checks = append(checks, check)
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	for index, tree := range typedTrees {
		registerBlockTree(trees, pmdoc.DisplayLatest, &checks[index].TextTree, tree.markdown, tree.source)
	}
	return checks
}

// checksAtTheCut completes checks, the checks of a read of the results at the cut ctx carries,
// each at /checks/<index> of the answer with the results that the read loaded. A read at a cut
// makes no GitHub read, so the answer leaves out what the present read takes from GitHub (reason
// H): of each check, what it compared its results with, why it compared them with nothing, and
// whether a pass of it stands; of a check that CI proves, what CI's run said (ci), and the result
// that the present read derives from that run, which the read at a cut does not make; and of each
// result, where its commit stands and the currency that older clients print. Of each result of a
// check that the present read compares with the program's current deploy (readsTheLiveDeploy), it
// leaves out not_counted, which the present read writes from that deploy now (markNotCounted).
// It also leaves out, for reason E, each check's version and digest, which no record gives at
// the cut (checkBlocksAtTheCut), whether the words of the check moved after each result, which
// compares them, and each check's repo, the repository its issue resolves to, which the read at a
// cut does not resolve (it makes no comparisonReader) and which no record gives at every cut: a
// migration filled each project's default repository with no event.
func checksAtTheCut(ctx context.Context, checks []displaymodel.CheckBlock) {
	at := elementsOf("/checks")
	for index := range checks {
		check := &checks[index]
		place := at(index)
		leaveOut(ctx, place+"/version", place+"/sha256")
		leaveOut(ctx, place+"/compared_with", place+"/compared_nothing", place+"/pass_stands")
		leaveOut(ctx, place+"/repo")
		if validCICheck(*check, len(check.Results) > 0) {
			leaveOut(ctx, place+"/ci")
		}
		resultAt := elementsOf(place + "/results")
		live := readsTheLiveDeploy(*check)
		for number := range check.Results {
			result := resultAt(number)
			leaveOut(ctx, result+"/commit_stands", result+"/currency", result+"/check_words_moved")
			if live {
				leaveOut(ctx, result+"/not_counted")
			}
		}
	}
}
