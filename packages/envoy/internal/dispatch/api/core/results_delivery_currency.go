package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const AfterMergeCurrencyText = "When a complete read finds no default-branch landing, an after_merge result can have commit_stands at_basis " +
	"at the newest recorded merge or a descendant on that merge's base or the default branch. " +
	"A verified landing also keeps descendant placement on the recorded bases of its proven sources. " +
	"An inconclusive delivery or discovery read can still place an exact stored merge on its recorded non-default base, including after deletion or a squash. " +
	"That exact match supplies no descendant, comparison, or pass_stands evidence. A deleted base does not carry a new commit. "

type RecordedBase struct {
	Branch, Commit string `json:"-" dispatch:"private"`
	ExactOnly      bool   `json:"-" dispatch:"private"`
}

type RecordedBranchHead struct {
	Commit string `json:"-" dispatch:"private"`
	Read   bool   `json:"-" dispatch:"private"`
}

func AtRecordedBase(repo, branch, merge string) model.ResultCommitStands {
	return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &model.CheckBasis{
		Kind: model.CheckBasisBranch, Repo: repo, Branch: branch, MergeCommit: merge,
	}}
}
