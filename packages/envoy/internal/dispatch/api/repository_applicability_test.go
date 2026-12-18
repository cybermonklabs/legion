package api

const (
	applicabilityPrimary = "acme/widgets"
	applicabilitySource  = "acme/legion"
	applicabilityHead    = "9191919191919191919191919191919191919191"
	applicabilityOther   = "9292929292929292929292929292929292929292"
	applicabilityMerge   = "9393939393939393939393939393939393939393"
	applicabilityLive    = "9494949494949494949494949494949494949494"
)

func applicabilityBranchGitHub() *linkedGitHub {
	return &linkedGitHub{
		held: map[string][]string{
			applicabilityPrimary: {headCommit, baseMergeCommit, applicabilityLive},
			applicabilitySource:  {applicabilityHead, applicabilityMerge, applicabilityOther, applicabilityLive},
		},
		pulls: map[string]string{applicabilitySource + "#9": "merged"},
		branches: map[string][]string{
			applicabilityPrimary + ":main":                {baseMergeCommit, applicabilityLive},
			applicabilitySource + ":source-release":       {applicabilityMerge},
			applicabilitySource + ":main":                 {applicabilityLive, applicabilityOther},
			applicabilitySource + ":" + applicabilityLive: {applicabilityMerge, applicabilityOther},
		},
	}
}
