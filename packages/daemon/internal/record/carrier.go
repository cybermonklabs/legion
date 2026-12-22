package record

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// CarrierProof proves that Carrier, the merge commit of pull request Number of Repo into a base that
// is no other issue's branch, holds Merge, the merge commit of an issue's own merge into another
// issue's branch: GitHub's directed comparison of the two answered ahead or identical, which the
// daemon's close read collected (readCarriers, CheckReadAnswer.Carriers). A later merge time, or a
// pull request recorded on the branch, proves nothing (R28).
type CarrierProof struct {
	Repo    string `json:"repo"`
	Merge   string `json:"merge"`
	Number  int    `json:"number"`
	Carrier string `json:"carrier"`
}

// Proves says whether p shows that carrier, a merged pull request, holds the merge commit merge.
func (p CarrierProof) Proves(renames ghrepo.Renames, merge string, carrier PullRequest) bool {
	return renames.Same(p.Repo, carrier.Repo) && p.Number == carrier.Number &&
		sameCommit(p.Merge, merge) && sameCommit(p.Carrier, carrier.MergeSHA)
}

// CarrierCandidates is each merge the record holds that could carry merge, a merge into another
// issue's branch, out of other issues' branches: each merged pull request of merge's repository,
// under either name of a rename pair, whose branch is merge's base and that merged into no other
// issue's branch (PullRequest.MergedIntoIssueBase: the default branch or a base of the project's
// own), and through each such pull request that merged into another issue's branch, the merges of
// its base in turn, each branch once. The order is GitHub's merge time, then the number, so the
// earliest carrier a proof names is the one the close reads; GitHub's comparison, not this order,
// decides which candidate holds the merge (ProvenCarrier).
func CarrierCandidates(ctx context.Context, records Store, renames ghrepo.Renames, tx pgx.Tx, merge Merge) ([]PullRequest, error) {
	if merge.Repo == "" || merge.Base == "" {
		return nil, nil
	}
	repos := []string{merge.Repo}
	if partner, paired := renames.Partner(merge.Repo); paired {
		repos = append(repos, partner.String())
	}
	seen := map[string]bool{merge.Base: true}
	var candidates []PullRequest
	for frontier := []string{merge.Base}; len(frontier) > 0; {
		branch := frontier[0]
		frontier = frontier[1:]
		for _, repo := range repos {
			rows, err := records.PullRequestRowsOnBranch(ctx, tx, repo, branch)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				switch {
				case row.State != PullRequestMerged || row.MergeSHA == "" || row.Base == "":
				case !row.MergedIntoIssueBase:
					candidates = append(candidates, row)
				case !seen[row.Base]:
					seen[row.Base] = true
					frontier = append(frontier, row.Base)
				}
			}
		}
	}
	slices.SortStableFunc(candidates, func(a, b PullRequest) int {
		return cmp.Or(a.MergedAt.Compare(b.MergedAt), cmp.Compare(a.Number, b.Number))
	})
	return candidates, nil
}

// ProvenCarrier is the earliest of candidates (CarrierCandidates) that a proof of proofs shows holds
// mergeSHA, nil for none. A candidate with no proof is no carrier, whatever its merge time.
func ProvenCarrier(renames ghrepo.Renames, mergeSHA string, candidates []PullRequest, proofs []CarrierProof) *PullRequest {
	for at := range candidates {
		for _, proof := range proofs {
			if proof.Proves(renames, mergeSHA, candidates[at]) {
				return &candidates[at]
			}
		}
	}
	return nil
}
