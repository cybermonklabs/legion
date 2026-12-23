package leancopy

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// factsGen draws record.CloseFacts from one seed. Its values are few, so that two fields compare
// equal often: repositories that differ only in case, in a `.git` suffix, in blanks or in a Kelvin
// sign that folds to k; commits that differ only in case; times around one entry into verifying.
// Half the facts start from a coherent issue whose close waits for nothing and change up to three
// of its terms, so that the comparison reaches done waits and each term that holds one. Every Go
// field the copy does not carry is drawn too, so a read of one would show as a disagreement.
type factsGen struct{ r *rand.Rand }

func newFactsGen(seed uint64) *factsGen { return &factsGen{r: rand.New(rand.NewPCG(seed, 6532))} }

func pick[T any](g *factsGen, xs ...T) T { return xs[g.r.IntN(len(xs))] }

func (g *factsGen) chance(n int) bool { return g.r.IntN(n) == 0 }

func some[T any](g *factsGen, most int, draw func() T) []T {
	n := g.r.IntN(most + 1)
	if n == 0 && g.chance(2) {
		return nil
	}
	xs := make([]T, n)
	for i := range xs {
		xs[i] = draw()
	}
	return xs
}

var (
	genRepos    = []string{"o/r", "O/R", "o/r", "o/r.git", " o/r ", "\u212Ao/r", "ko/r", "x/y", "n/r", "N/R", "", "o/r2"}
	genScopes   = []string{"", "", "", " \t", "o/r", " O/R.git ", "x/y", "n/r", "\u00a0o/r", "\u212Ao/r", "o/r/x", "-o/r", "o/..", "o/r.git.git", "bad"}
	genCommits  = []string{"m1", "M1", "m2", "h1", "H1", "h2", "", "\u212A1", "k1"}
	genBranches = []string{"main", "main", "Main", "dev", ""}
	genWhens    = []string{dispatch.CheckBeforeMerge, dispatch.CheckAfterMerge, dispatch.CheckDefaultBranch, "", "later"}
	genAnswers  = []string{dispatch.PassStandsYes, dispatch.PassStandsYes, dispatch.PassStandsNo, dispatch.PassStandsUnknown, ""}
	genReasons  = []string{"", dispatch.PassStandsReasonFail, dispatch.PassStandsReasonNoResult, dispatch.PassStandsReasonPassAndFail,
		dispatch.PassStandsReasonNotPlaced, dispatch.PassStandsReasonReadFailed, dispatch.PassStandsReasonProgramNotNamed,
		dispatch.PassStandsReasonNoDeploy, dispatch.PassStandsReasonDeployNotMerged, dispatch.PassStandsReasonNoResultFromDeploy,
		dispatch.PassStandsReasonNotYetDue, dispatch.PassStandsReasonNoPullRequestOnBranches, "other"}
	genKinds  = []string{dispatch.CheckBasisBranch, dispatch.CheckBasisBranch, dispatch.CheckBasisNamed, dispatch.CheckBasisPullRequest, ""}
	genBlocks = []string{"c1", "c2", "c3"}
	genTexts  = []string{"", "check", "é", "日本"}
)

func (g *factsGen) time() time.Time {
	return pick(g, time.Time{}, time.Unix(0, 0), time.Unix(1, 0), time.Unix(1, 5), time.Unix(5, 0), time.Unix(5, 999999999),
		time.Unix(9, 0), time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC))
}

func (g *factsGen) timePtr() *time.Time {
	if g.chance(2) {
		return nil
	}
	t := g.time()
	return &t
}

func (g *factsGen) num() int { return pick(g, 0, 1, 1, 2, 3, -1, math.MaxInt64) }

func (g *factsGen) merge() record.Merge {
	return record.Merge{Number: g.num(), Head: pick(g, genCommits...), SHA: pick(g, genCommits...),
		Base: pick(g, genBranches...), Repo: pick(g, genRepos...), MergedAt: g.time()}
}

func (g *factsGen) basis() dispatch.CheckBasis {
	b := dispatch.CheckBasis{Kind: pick(g, genKinds...), Repo: pick(g, "", "", genRepos[g.r.IntN(len(genRepos))]),
		Commit: pick(g, genCommits...), Branch: pick(g, genBranches...), MergeCommit: pick(g, genCommits...), Merged: g.chance(2)}
	if g.chance(3) {
		n := g.num()
		b.PullRequest = &n
	}
	return b
}

func (g *factsGen) passStands() dispatch.PassStands {
	s := dispatch.PassStands{Answer: pick(g, genAnswers...), Reason: pick(g, genReasons...),
		Subjects: some(g, 3, func() dispatch.PassStandsSubject {
			return dispatch.PassStandsSubject{Basis: g.basis(), Answer: pick(g, genAnswers...), Reason: pick(g, genReasons...),
				Results: some(g, 2, func() string { return pick(g, "r1", "r2") })}
		}),
		Results: some(g, 2, func() string { return pick(g, "r1", "r2", "") }), Commit: pick(g, genCommits...)}
	if g.chance(4) {
		s.Deploy = &dispatch.CheckDeploy{Program: pick(g, genTexts...), Commit: pick(g, genCommits...), DeployedAt: g.time()}
	}
	return s
}

func (g *factsGen) check(when string) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: pick(g, genBlocks...), ArtifactID: pick(g, genTexts...), When: when,
		Branches: some(g, 2, func() string { return pick(g, "feat", "main", "o/r:feat") }), CICheck: pick(g, genTexts...),
		CIRepo: pick(g, genScopes...), Subject: pick(g, genTexts...), Program: pick(g, genTexts...),
		ComparedWith: some(g, 3, g.basis), ComparedNothing: pick(g, genTexts...), PassStands: g.passStands()}
}

func (g *factsGen) block() dispatch.DocumentBlock {
	attributes := map[string]string{}
	for range g.r.IntN(4) {
		attributes[pick(g, "when", "subject", "program", "x")] = pick(g, "a", "b")
	}
	if g.chance(3) {
		attributes = nil
	}
	return dispatch.DocumentBlock{ID: pick(g, "c1", "c2", "c3", "t1"), Type: pick(g, record.CheckBlockType, record.CheckBlockType, "plan_task"),
		Attributes: attributes, Text: pick(g, "t", "u")}
}

func (g *factsGen) approval() *record.CheckApproval {
	if g.chance(3) {
		return nil
	}
	a := &record.CheckApproval{Version: pick(g, 0, 1, 2), Approved: some(g, 3, g.block), Current: some(g, 3, g.block)}
	if g.chance(2) {
		a.Current = append([]dispatch.DocumentBlock(nil), a.Approved...)
	}
	return a
}

func (g *factsGen) answer() record.CheckReadAnswer {
	a := record.CheckReadAnswer{
		Results: dispatch.IssueResults{Issue: pick(g, genTexts...), VerificationArtifactID: pick(g, genTexts...),
			Checks: some(g, 3, func() dispatch.CheckBlock { return g.check(pick(g, genWhens...)) })},
		Children: some(g, 2, func() dispatch.IssueChild { return dispatch.IssueChild{Key: "C-1", Status: pick(g, "done", "todo")} }),
		Approval: g.approval(),
		MergeAncestry: some(g, 2, func() record.MergeAncestry {
			return record.MergeAncestry{Repo: pick(g, genRepos...), Base: pick(g, genBranches...),
				RecordedMerge: pick(g, genCommits...), BasisMerge: pick(g, genCommits...)}
		}),
	}
	if g.chance(2) {
		a.AtMergeHead = &dispatch.IssueResults{Checks: some(g, 3, func() dispatch.CheckBlock { return g.check(pick(g, genWhens...)) })}
	}
	return a
}

func (g *factsGen) stored(a record.CheckReadAnswer) json.RawMessage {
	switch g.r.IntN(20) {
	case 0:
		return nil
	case 1:
		return json.RawMessage("null")
	case 2:
		return json.RawMessage("{")
	case 3:
		return json.RawMessage(`{"results":{"checks":7}}`)
	}
	b, err := json.Marshal(a)
	if err != nil {
		panic(err)
	}
	return b
}

func (g *factsGen) renames() ghrepo.Renames {
	switch g.r.IntN(3) {
	case 0:
		return ghrepo.Renames{}
	case 1:
		return ghrepo.MustRenames(ghrepo.MustRename("o/r", "n/r"))
	}
	return ghrepo.MustRenames(ghrepo.MustRename("N/R", "O/R2"), ghrepo.MustRename("x/y", "z/y"))
}

func (g *factsGen) production(generation uint64) record.ProductionCheck {
	return record.ProductionCheck{Issue: "LEG-1", Project: "p", Tree: "LEG-1", Repo: pick(g, genRepos...), Number: g.num(),
		MergeSHA: pick(g, genCommits...), OpenedAt: g.time(), BoundAt: g.time(), Role: claim.Role(pick(g, genTexts...)),
		Looks: g.num(), LookOpen: g.chance(2), LookWakeAt: g.timePtr(), LastWakeKind: pick(g, genTexts...), ClosedAt: g.timePtr(),
		Outcome: record.CheckOutcome(pick(g, string(record.CheckRecorded), string(record.CheckRecorded), string(record.CheckDefect),
			string(record.CheckNotRun), "")),
		Generation: pick(g, 0, generation, generation, generation+1), Task: pick(g, genTexts...), RelookSeq: int64(pick(g, 0, 0, 1, 9))}
}

func (g *factsGen) defect() record.Defect {
	return record.Defect{ID: int64(pick(g, 1, 2, -3, math.MaxInt64, math.MinInt64)), Issue: "LEG-1", Generation: uint64(g.r.IntN(3)),
		Kind:  record.DefectKind(pick(g, string(record.DefectKindCheck), string(record.DefectKindProduction), string(record.DefectKindDefect), string(record.DefectKindRequest), "")),
		Check: pick(g, "", "c1", "c2", "c3", "c9"),
		Text:  pick(g, genTexts...), Person: pick(g, "", "user-1"), ReportedAt: g.time(), MergedAt: g.timePtr(), WithdrawnAt: g.timePtr(),
		CarriedTask: pick(g, genTexts...)}
}

// told is a told mark of up to two block ids.
func (g *factsGen) told() []string {
	return some(g, 2, func() string { return pick(g, "c1", "c2", "c3", "c9") })
}

// facts draws one CloseFacts: anything the types hold, or a coherent issue with up to three terms
// changed.
func (g *factsGen) facts() record.CloseFacts {
	if g.chance(2) {
		return g.coherent()
	}
	generation := uint64(g.r.IntN(3))
	f := record.CloseFacts{Repo: pick(g, genRepos...), Merge: g.merge(), Merges: some(g, 3, g.merge), Renames: g.renames(),
		Entered: g.time(), EnteredGeneration: pick(g, 0, generation, generation, generation+1), Beneath: some(g, 1, func() string { return "LEG-2" }),
		OpenChildren: some(g, 1, func() string { return "LEG-3" }),
		PullRequests: some(g, 1, func() record.HeldPullRequest {
			return record.HeldPullRequest{Repo: pick(g, genRepos...), Number: g.num(), Hold: record.PullRequestHoldOpen}
		}),
		Generation: generation, Production: some(g, 3, func() record.ProductionCheck { return g.production(generation) }),
		ProductionOn: g.chance(2), Defects: some(g, 3, g.defect), OpenChange: g.chance(4),
		NextChangeFollows: pick(g, 0, 0, 1, 2), NextChangeFollowsRepo: pick(g, genRepos...), Told: g.told()}
	if !g.chance(8) {
		f.Read = &record.CheckRead{Issue: "LEG-1", Generation: pick(g, generation, generation, generation+1), ReadAt: g.time(),
			Failure: pick(g, "", "", "", "timeout"), Answer: g.stored(g.answer()), RecordedAt: g.time()}
	}
	return f
}

// coherent is an issue merged as m1 (head h1) into main of o/r, whose newest read after its entry
// passes an after_merge, a default_branch and a before_merge check, whose approved checks stand,
// and whose production check of the newest merge closed as recorded, with up to three terms
// changed.
func (g *factsGen) coherent() record.CloseFacts {
	merge := record.Merge{Number: 1, Head: "h1", SHA: "m1", Base: "main", Repo: "o/r", MergedAt: time.Unix(1, 0)}
	yes := dispatch.PassStands{Answer: dispatch.PassStandsYes, Results: []string{"r1"}, Commit: "m1"}
	branch := dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m1"}
	checks := []dispatch.CheckBlock{
		{BlockID: "c1", When: dispatch.CheckAfterMerge, ComparedWith: []dispatch.CheckBasis{branch}, PassStands: yes},
		{BlockID: "c2", When: dispatch.CheckDefaultBranch, ComparedWith: []dispatch.CheckBasis{branch}, PassStands: yes},
		{BlockID: "c3", When: dispatch.CheckBeforeMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes,
			Subjects: []dispatch.PassStandsSubject{{Basis: dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: "h1", Merged: true},
				Answer: dispatch.PassStandsYes, Results: []string{"r3"}}}}},
	}
	blocks := []dispatch.DocumentBlock{{ID: "c1", Type: record.CheckBlockType, Text: "t"}, {ID: "c2", Type: record.CheckBlockType, Text: "t"},
		{ID: "c3", Type: record.CheckBlockType, Attributes: map[string]string{"when": "before_merge"}, Text: "t"}}
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: "LEG-1", Checks: checks},
		Approval: &record.CheckApproval{Version: 1, Approved: blocks, Current: blocks}}
	closed := time.Unix(6, 0)
	f := record.CloseFacts{Repo: "o/r", Merge: merge, Renames: g.renames(), Entered: time.Unix(1, 0), EnteredGeneration: 2, Generation: 2,
		Production:   []record.ProductionCheck{{Repo: "o/r", Number: 1, MergeSHA: "m1", ClosedAt: &closed, Outcome: record.CheckRecorded, Generation: 2}},
		ProductionOn: g.chance(2)}
	readGeneration := uint64(2)
	for range g.r.IntN(4) {
		switch g.r.IntN(22) {
		case 0:
			f.Merge = g.merge()
		case 1:
			f.Entered = g.time()
		case 2:
			f.Beneath = []string{"LEG-2"}
		case 3:
			f.Defects = some(g, 2, g.defect)
		case 4:
			f.Production = some(g, 2, func() record.ProductionCheck { return g.production(f.Generation) })
		case 5:
			f.OpenChange = true
		case 6:
			answer.Approval = g.approval()
		case 7:
			answer.Results.Checks = append(answer.Results.Checks, g.check(pick(g, genWhens...)))
		case 8:
			i := g.r.IntN(len(answer.Results.Checks))
			answer.Results.Checks[i].PassStands = g.passStands()
		case 9:
			i := g.r.IntN(len(answer.Results.Checks))
			answer.Results.Checks[i].ComparedWith = some(g, 2, g.basis)
		case 10:
			i := g.r.IntN(len(answer.Results.Checks))
			answer.Results.Checks[i].CIRepo = pick(g, genScopes...)
			f.Merges = some(g, 3, g.merge)
		case 11:
			answer.MergeAncestry = []record.MergeAncestry{{Repo: pick(g, genRepos...), Base: "main", RecordedMerge: "m1", BasisMerge: pick(g, genCommits...)}}
			answer.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main",
				MergeCommit: pick(g, genCommits...)}}
		case 12:
			answer.Results.Checks[2].Branches = []string{"feat"}
			answer.Results.Checks[2].PassStands.Subjects = some(g, 2, func() dispatch.PassStandsSubject {
				return dispatch.PassStandsSubject{Basis: g.basis(), Answer: pick(g, genAnswers...), Reason: pick(g, genReasons...)}
			})
		case 13:
			answer.Results.Checks[2].PassStands.Subjects = nil
			answer.Results.Checks[2].ComparedWith = []dispatch.CheckBasis{
				{Kind: dispatch.CheckBasisPullRequest, Commit: "h1", Merged: true},
			}
			answer.AtMergeHead = &dispatch.IssueResults{Checks: []dispatch.CheckBlock{{BlockID: "c3", When: dispatch.CheckBeforeMerge,
				ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisNamed, Commit: pick(g, "h1", "H1", "h2")}},
				PassStands:   dispatch.PassStands{Answer: pick(g, genAnswers...), Reason: pick(g, genReasons...)}}}}
		case 14:
			f.Merge.Repo, f.Repo = pick(g, genRepos...), pick(g, genRepos...)
		case 15:
			f.Generation = uint64(g.r.IntN(3))
			readGeneration = f.Generation
		case 16:
			f.EnteredGeneration = uint64(g.r.IntN(3))
		case 17:
			readGeneration = uint64(g.r.IntN(3))
		case 18:
			// An approved check Dispatch's answer leaves out, the owner told of it or not: the listed
			// c1 is renamed to a block no version holds.
			answer.Results.Checks[0].BlockID = "c0"
			f.Told = pick(g, nil, []string{"c1"}, []string{"c2"})
		case 19:
			// A next change followed pull request 1, and pull request 2 merged since: its result-triggered
			// assessment of 1 is replaced, unless it names another repository or no relook.
			f.Merge = record.Merge{Number: 2, Head: "h2", SHA: "m2", Base: "main", Repo: "o/r", MergedAt: time.Unix(1, 0)}
			f.NextChangeFollows, f.NextChangeFollowsRepo = 1, pick(g, "o/r", "O/R", "x/y")
			for i := range answer.Results.Checks[:2] {
				answer.Results.Checks[i].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "m2"}}
				answer.Results.Checks[i].PassStands.Commit = "m2"
			}
			if subjects := answer.Results.Checks[2].PassStands.Subjects; len(subjects) > 0 {
				subjects[0].Basis.Commit = "h2"
			}
			f.Production = []record.ProductionCheck{{Repo: "o/r", Number: 2, MergeSHA: "m2", ClosedAt: &closed, Outcome: record.CheckRecorded, Generation: 2},
				{Repo: pick(g, "o/r", "x/y"), Number: 1, MergeSHA: "m1", Generation: 2, RelookSeq: int64(pick(g, 0, 1))}}
		case 20:
			// An open check reason of a check the read lists and passes, or of one it does not list.
			f.Defects = []record.Defect{{ID: 5, Kind: record.DefectKindCheck, Check: pick(g, "c1", "c9")}}
		case 21:
			basis := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: "h9", Merged: g.chance(2)}
			check := &answer.Results.Checks[2]
			check.Branches, check.CIRepo = nil, ""
			check.ComparedWith = []dispatch.CheckBasis{basis}
			check.PassStands = dispatch.PassStands{Answer: dispatch.PassStandsYes, Subjects: []dispatch.PassStandsSubject{
				{Basis: basis, Answer: dispatch.PassStandsYes},
			}}
		}
	}
	f.Read = &record.CheckRead{Issue: "LEG-1", Generation: readGeneration, ReadAt: time.Unix(5, 0), Answer: g.stored(answer)}
	if g.chance(8) {
		f.Read.ReadAt = g.time()
	}
	// A task's passed head that no merged head holds (LEGION 2026-12-18 15:49Z), drawn last so every
	// earlier draw of a seed is as it was.
	if g.chance(4) {
		f.Unmerged = []record.UnmergedHead{{Task: "t", Head: pick(g, "h1", "h2")}}
	}
	return f
}
