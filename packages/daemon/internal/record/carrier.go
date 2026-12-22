package record

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// StackedOwnMerge is the merged own pull request of the task of issue that merges
// (Store.MergePullRequestRow, read by issue key, so neither name of a renamed repository decides
// it), where issue is a child of its tree and that pull request merged into another issue's branch
// (MergedIntoIssueBranch): the child's own merge, whose close waits for a merge that carries it on
// (PullRequestHoldUncarried, R28). It is the one reader of that merge, for the workflow's close and
// the daemon's close read alike, and it reads the row whatever the merge snapshot names, so a later
// merge of the issue's set into the default branch, which becomes the snapshot, drops no wait. nil
// for a root, whose merge into another issue's branch is no merge of its own, and where the
// issue's own merge went elsewhere or has not happened.
func StackedOwnMerge(ctx context.Context, records Store, tx pgx.Tx, issue Issue) (*PullRequest, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil, nil
	}
	pr, err := records.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil || pr == nil || pr.Issue != issue.Key || !MergedIntoIssueBranch(pr) {
		return nil, err
	}
	return pr, nil
}

// CarrierProof proves that Carrier, the merge commit of pull request Number of Repo into a base that
// is no other issue's branch, carries Merge, the merge commit of an issue's own merge into another
// issue's branch, on: along a path of recorded merges (CarrierPath), the final head of each pull
// request holds the merge commit before it, the issue's own merge first, by GitHub's directed
// comparison, which the daemon's close read collected (readCarriers, CheckReadAnswer.Carriers). A
// final head is compared, not a merge commit, since a squash or a rebase lands a new commit that
// descends from no commit of the branch it lands. A later merge time, or a pull request recorded on
// the branch, proves nothing (R28).
type CarrierProof struct {
	Repo    string `json:"repo"`
	Merge   string `json:"merge"`
	Number  int    `json:"number"`
	Carrier string `json:"carrier"`
}

// Proves says whether p shows that carrier, a merged pull request, carries the merge commit merge on.
func (p CarrierProof) Proves(renames ghrepo.Renames, merge string, carrier PullRequest) bool {
	return renames.Same(p.Repo, carrier.Repo) && p.Number == carrier.Number &&
		sameCommit(p.Merge, merge) && sameCommit(p.Carrier, carrier.MergeSHA)
}

// CarrierPath is a chain of recorded merges that can carry an issue's own merge into another
// issue's branch out of other issues' branches: its first pull request merged from that branch, or
// from the branch its join branch is made of (claim.JoinedBranch), each next one from the branch
// the one before merged into, or from that branch's joined branch, and the last into a base that
// is no other issue's branch, the carrier. A join branch's change reaches its joined branch by the
// daemon's join run, which records no pull request, so the path holds no hop for it.
type CarrierPath []PullRequest

// Carrier is the last pull request of p, which merged out of other issues' branches.
func (p CarrierPath) Carrier() PullRequest {
	return p[len(p)-1]
}

// CarrierPaths is each path of recorded merges that could carry merge, an issue's own merge into
// another issue's branch, on (CarrierPath): the merged pull requests of merge's repository, under
// either name of a rename pair (PullRequestRowsOnBranchUnder), walked through the bases they
// merged into. Different merges into one base can carry different work, so a path may not rule
// out another path to the same branch before GitHub compares their commits.
// The order is the carrier's merge time, then its number, so the earliest carrier a proof names is
// the one the close reads; GitHub's comparisons, not this order, decide which path carries the
// merge (ProvenCarrier).
func CarrierPaths(ctx context.Context, records Store, renames ghrepo.Renames, tx pgx.Tx, merge Merge) ([]CarrierPath, error) {
	if merge.Repo == "" || merge.Base == "" {
		return nil, nil
	}
	type arrival struct {
		branch string
		merge  string
	}
	active := make(map[arrival]bool)
	rowsByBranch := make(map[string][]PullRequest)
	var path CarrierPath
	var paths []CarrierPath
	var walk func(arrival) error
	walk = func(at arrival) error {
		if active[at] {
			return nil
		}
		active[at] = true
		defer delete(active, at)

		if joined := claim.JoinedBranch(at.branch); joined != at.branch {
			if err := walk(arrival{branch: joined, merge: at.merge}); err != nil {
				return err
			}
		}
		rows, cached := rowsByBranch[at.branch]
		if !cached {
			var err error
			rows, err = PullRequestRowsOnBranchUnder(ctx, records, renames, tx, merge.Repo, at.branch)
			if err != nil {
				return err
			}
			rowsByBranch[at.branch] = rows
		}
		for _, row := range rows {
			if row.State != PullRequestMerged || row.MergeSHA == "" || row.Base == "" {
				continue
			}
			path = append(path, row)
			if row.MergedIntoIssueBase {
				if err := walk(arrival{branch: row.Base, merge: row.MergeSHA}); err != nil {
					return err
				}
			} else {
				paths = append(paths, slices.Clone(path))
			}
			path = path[:len(path)-1]
		}
		return nil
	}
	if err := walk(arrival{branch: merge.Base, merge: merge.SHA}); err != nil {
		return nil, err
	}
	slices.SortStableFunc(paths, func(a, b CarrierPath) int {
		return cmp.Or(a.Carrier().MergedAt.Compare(b.Carrier().MergedAt), cmp.Compare(a.Carrier().Number, b.Carrier().Number))
	})
	return paths, nil
}

// ProvenCarrier is the carrier of the earliest of paths (CarrierPaths) that a proof of proofs shows
// carries mergeSHA on, nil for none. A path with no proof carries nothing, whatever its merge times.
func ProvenCarrier(renames ghrepo.Renames, mergeSHA string, paths []CarrierPath, proofs []CarrierProof) *PullRequest {
	for _, path := range paths {
		carrier := path.Carrier()
		for _, proof := range proofs {
			if proof.Proves(renames, mergeSHA, carrier) {
				return &carrier
			}
		}
	}
	return nil
}

// PullRequestRowsOnBranchUnder is each pull request row of repo's branch under both names of its
// configured rename pair (Store.PullRequestRowsOnBranch), not the first name that answers
// (ghrepo.Under): an issue that keeps the old name and one that took the new name can each hold a
// pull request on one branch, and a walk of another issue's branch must see both. The rows of the
// two names merge in the store's order: open ones first, then the newest merge first, then by
// number.
func PullRequestRowsOnBranchUnder(ctx context.Context, records Store, renames ghrepo.Renames, tx pgx.Tx, repo, branch string) ([]PullRequest, error) {
	rows, err := records.PullRequestRowsOnBranch(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	partner, paired := renames.Partner(repo)
	if !paired {
		return rows, nil
	}
	also, err := records.PullRequestRowsOnBranch(ctx, tx, partner.String(), branch)
	if err != nil {
		return nil, err
	}
	rows = append(rows, also...)
	slices.SortStableFunc(rows, func(a, b PullRequest) int {
		if aOpen, bOpen := a.State == PullRequestOpen, b.State == PullRequestOpen; aOpen != bOpen {
			if aOpen {
				return -1
			}
			return 1
		}
		if aNone, bNone := a.MergedAt.IsZero(), b.MergedAt.IsZero(); aNone != bNone {
			if bNone {
				return -1
			}
			return 1
		}
		return cmp.Or(b.MergedAt.Compare(a.MergedAt), cmp.Compare(a.Number, b.Number))
	})
	return rows, nil
}
