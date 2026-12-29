#!/usr/bin/env python3
"""INFRA-3663 #13415 mutants: scratch runner, not for merge.

Runs each test pattern unmutated first (the control: each must pass), then applies each mutant
alone (exact-string replacements, each anchor found exactly once), runs its tests, expects a
failure, and restores the tree with git checkout. Prints one RESULT line per step and exits 0
only when every control passes and every mutant is caught.
"""
import os
import subprocess
import sys

ROOT = subprocess.run(["git", "-C", os.path.dirname(os.path.abspath(__file__)), "rev-parse", "--show-toplevel"],
                      stdout=subprocess.PIPE, text=True, check=True).stdout.strip()
ENVOY = os.path.join(ROOT, "packages/envoy")
D = "internal/dispatch/"
HEADS = D + "delivery/pull_request_heads.go"
PARENT = D + "delivery/parent_pull_requests.go"
RECONCILE = D + "delivery/reconcile.go"
PAGES = D + "delivery/github_pages.go"
GRANT = D + "store/migrations/20261229023500_pull_request_heads_head_repo.up.sql"
CMP = D + "api/results_comparison.go"
BASES = D + "api/results_head_bases.go"
STANDS = D + "api/results_pass_stands.go"
CI = D + "api/results_ci.go"
CHECKS_CI = D + "api/check_states_ci.go"
CIRECONCILE_PASS = D + "cireconcile/pass.go"
ABSENCE = D + "api/results_ci_absence.go"
CHECKS = D + "api/check_states.go"

DELIVERY = ("./" + D + "delivery/", "Parent|Fork|HeadIdentity|RuleRaise|Renamed|HeadRepository|Independent|StoredPass|Writer|ReadThrough|CIRecordOfAHead|CIHeadFor|HeadNamesEither|Move|NameChange|Overtaken")
API = ("./" + D + "api/", "ParentPullRequest|ParentCI|ParentCommitRepo|Matrix|Independent|GatesCommit|GatesEvidence|ParentScopedCheck")
STORE = ("./" + D + "store/", "^TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema$")
CIRECONCILE = "./" + D + "cireconcile/"
WHOLE_READ_RUNS = [(CIRECONCILE, "^TestACIReconcileAnswersAnInstalledParentsWholeReadFromItsFork$"),
                   (API[0], "^TestAResultsReadsWholeReadAtAnInstalledParentsHeadIsAnsweredFromTheFork$")]
B2A = "TestAParentScopedFallbackAtAnInstalledParentsHeadIsVerifiedInAndSupersededByTheParentsRecord"
B2B = "TestAParentScopedFallbackRecordedAsTheParentsBeforeTheRollKeepsItsKeyAndStanding"
A1 = "TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollKeepsItsKeyWhereTheCheckReadsTheParentsRecord"
A2 = "TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollStandsNowhereWhereTheCheckReadsTheForksRecord"
A3 = "TestAFallbackOfACheckWithNoCIRepoAtAnInstalledParentsHeadIsVerifiedInTheRecordTheCheckReads"
BL = "TestTheResultsRouteFindsAFallbackSupersededUnderTheParentsKeyThroughItsLookup"
ROWS = D + "api/results_rows.go"
ROUTE_CARRY = "carryCIAbsence(p.check, preRollCIAbsenceRepo(head.CommitRepo(), record.CommitRepo()), head.CommitRepo(), head.HeadSHA)"
WRITER_RECORD = "repo := ciRecordHead(delivery.NewestHead{Repo: subject.repo, HeadSHA: subject.head}, scope, candidates, current, hasFact).Repo"
NAMED_FALLBACK = "TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead"
NAMED_CI = "TestAParentScopedCIResultStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead"
LINKED = D + "api/results_linked.go"
LINKED_PASS = "TestAnOrdinaryPassTheWriterRecordsAtALinkedInstalledParentsHeadStandsAtEveryReader"
LINKED_GATE = "TestAnUnlinkedParentRowOrAThirdRepositoryAtTheLinkedHeadTakesNoPassAtTheGate"
EVERY_READER = "TestEveryReaderAgreesAtAParentPullRequestsHead"
NO_REPO_SCOPE = "TestAParentScopedCheckAtAParentsHeadTakesOnlyTheParentsCIWhereTheIssueNamesNoRepository"
R2_TESTS = ("TestAnUnscopedCheckReadsTheInstalledParentsListenerRecordAtItsPullRequestsHead",
            "TestAnUnscopedChecksFallbackIsVerifiedInAndSupersededByTheInstalledParentsListenerRecord",
            "TestEveryReaderTakesTheInstalledParentsListenerRecordForAnUnscopedCheckBeforeTheSwitch", A1)
W2_TESTS = ("TestAnUnscopedChecksFallbackIsVerifiedInAndSupersededByTheInstalledParentsListenerRecord", A3)
F3_TESTS = ("TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadWhereTheParentsListenerRecordProvesTheJobAbsent",
            "TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadAsAtTheHead")
NO_FACT = "func(string) (bool, error) { _ = candidates; return false, nil }"
LINKED_FORMER = "TestAnOrdinaryLinkedPassKeepsItsStandingAtTheFormerHeadOfTheLinkedParentsPullRequest"
UNSCOPED_FORMER = "TestAnUnscopedFallbackAtAFormerHeadIsVerifiedInTheParentsRetainedListenerRecord"
MISSING_REC = "TestAnUnscopedCheckReadsTheInstalledParentsListenerKeyWhereTheListenerHoldsNoRecordOfIt"
MISSING_WRITE = "TestAnUnscopedChecksFallbackIsRefusedWhereTheListenerHoldsNoRecordOfTheInstalledParent"
PARTIAL_SETTLER = "TestAnIncompleteParentListenerRecordAsksAWholeReadOfTheParentsPullRequest"
PARTIAL_RECONCILE = "TestACIReconcileCompletesAnInstalledParentsPartialRecordUnderItsKey"
MISSING_FACTS = "TestACIReconcileCompletesAnInstalledParentsRecordMissingSuiteFactsUnderItsKey"
SECOND_SETTLE = "TestASecondSettleKeepsAStandingWholeReadRequestOfAnIncompleteParentRecord"
FORMER_PUBLISHED = "TestAForksOwnPullRequestAtTheSameCommitKeepsTheLinkedParentsFormerPassPublished"
FORMER_FALLBACK_SHARED = "TestAForksOwnPullRequestAtTheSameCommitKeepsTheVerifiedFormerParentFallback"
SHARED_SUBJECT_LIMIT = "TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds"


def absence_runs(*names):
    return [(API[0], "^(" + "|".join(names) + ")$")]


MUTANTS = [
    ("M-NamedReadDropsFallback", absence_runs(NAMED_FALLBACK), [
        (CMP, "if !derived && !result.CIAbsent {", "if !derived {"),
    ]),
    ("M-NamedReadStandsARecordedPass", absence_runs(NAMED_FALLBACK, NAMED_CI), [
        (CMP, "if !derived && !result.CIAbsent {", "if !derived && !result.CIAbsent && false {"),
    ]),
    ("M-NamedReadDropsCIResult", absence_runs(NAMED_CI), [
        (CMP, "derived := strings.HasPrefix(result.ID, ciResultIDPrefix)", "derived := false"),
    ]),
    ("M-InstalledForkKey", [DELIVERY], [
        (HEADS, '\treturn parent, "", token, false, nil\n', '\treturn repoFull, "", token, false, nil\n'),
    ]),
    ("M-MoveSettles", [DELIVERY], [
        (PARENT, "\t\tparent, payload, err := r.guardParentRow(guarded, row, forkParents, installed)\n",
         "\t\tif installed {\n\t\t\tr.settleMove(ctx, row)\n\t\t\tcontinue\n\t\t}\n\t\tparent, payload, err := r.guardParentRow(guarded, row, forkParents, installed)\n"),
    ]),
    ("M-NoHeadRepoWrite", [DELIVERY], [
        (HEADS, '"case when " + hasHeadRepo + " then excluded.head_repo else stored.head_repo end",', '"stored.head_repo",'),
        (HEADS, "\tnullif($20::text, ''), case when $20::text", "\tnull::text, case when $20::text"),
    ]),
    ("M-IdentityAlwaysSame", [DELIVERY], [
        (HEADS, "func headIdentity(in identityIn) identityOut {\n",
         "func headIdentity(in identityIn) identityOut {\n\tout := headIdentityReal(in)\n\tout.answer = identitySame\n\treturn out\n}\n\nfunc headIdentityReal(in identityIn) identityOut {\n"),
    ]),
    ("M-SettleIgnoresURL", [DELIVERY], [
        (HEADS, "\t\t\t\tand pull_request_heads_moves_to(s.repo, s.number, s.url, s.read_via) is null\n", "\t\t\t\tand true\n"),
    ]),
    ("M-NoBudget", [DELIVERY], [
        (RECONCILE, "\t\tmeter := budget.meter(headRefreshCalls)\n", "\t\tmeter := newCallBudget(1 << 30).meter(headRefreshCalls)\n"),
    ]),
    ("M-ReaderRowRepo", [API, (DELIVERY[0], "^TestTheCIRecordOfAHeadIsThePullRequestsWhereItHoldsAFact$")], [
        (HEADS, "func (h NewestHead) CIRecordRepo(hasFact func(repo string) (bool, error)) string {\n",
         "func (h NewestHead) CIRecordRepo(hasFact func(repo string) (bool, error)) string { return h.Repo }\n\nfunc (h NewestHead) ciRecordRepoReal(hasFact func(repo string) (bool, error)) string {\n"),
    ]),
    ("M-GrantDrop", [STORE], [
        (GRANT, "grant select (head_repo, head_repo_id) on public.pull_request_heads to dispatch_reader;",
         "grant select (head_repo) on public.pull_request_heads to dispatch_reader;"),
    ]),
    ("M-GateEvidence", [API], [
        (CMP, "\tif c.gateHeads == nil {\n\t\treturn basis, nil, nil\n", "\tif c.gateHeads == nil || true {\n\t\treturn basis, nil, nil\n"),
    ]),
    ("M-FailedRepo", [API], [
        (CMP, "\tif !answered {\n\t\treturn false, false\n\t}\n", "\tif !answered {\n\t\treturn true, true\n\t}\n"),
    ]),
    ("M-GateLink", [API], [
        (BASES, "\t\t\trow.LinkedRepo = broad[at].LinkedRepo\n", "\t\t\t_ = broad[at].LinkedRepo\n"),
    ]),
    ("M-DerivedScope", [API], [
        (CMP, "if !strings.EqualFold(scope, repo) && !derivedForScope(compared, result, repo, scope) &&\n",
         "if !strings.EqualFold(scope, repo) && true &&\n"),
    ]),
    ("M-GateAnyHeadCI", [API], [
        (STANDS, "(compared.namedKey == nil || head == *compared.namedKey)", "true"),
    ]),
    ("M-GateDisplayedCI", [API], [
        (CI, "\tif held, found := atHead[*gateKey]; found {\n\t\treturn held\n\t}\n",
         "\tif held, found := atHead[*gateKey]; found {\n\t\t_ = held\n\t}\n"),
    ]),
    ("M-UnreadIsAbsence", [API], [
        (STANDS, "\t\treturn result.CommitSHA == basis.Commit && standingCommit(result) == model.CommitUnknown &&\n",
         "\t\treturn false && result.CommitSHA == basis.Commit && standingCommit(result) == model.CommitUnknown &&\n"),
    ]),
    ("M-HeadsFallback", [API], [
        (CMP, "\tif err != nil {\n\t\treturn basis, nil, err\n\t}\n", "\tif err != nil {\n\t\treturn basis, nil, nil\n\t}\n"),
    ]),
    ("M-ParentScopeRecorded", [API], [
        (CMP, "\t\tif scope != \"\" && !strings.EqualFold(scope, named.HeadRepo) {\n",
         "\t\tif false && scope != \"\" && !strings.EqualFold(scope, named.HeadRepo) {\n"),
    ]),
    ("M-GateRowIgnored", [(API[0], "^(TestAForksOwnPullRequestsGateReadsItsOwnCIRecordBesideAParentsAtItsCommit|TestEachParentsGateReadsItsOwnCIRecordAtAForkCommitTheyShare)$")], [
        (CI, "\tif row, found := r.gateRow(head); found {\n", "\tif row, found := r.gateRow(head); found && false {\n"),
    ]),
    ("M-ParentListedAtGitHub", [(API[0], "^TestAPreSwitchResultsReadOfAParentsHeadListsTheForksCheckRunsAlone$")], [
        (CI, "\t\t\tcomparedHeads[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] = true\n", "\t\t\tcomparedHeads[key] = true\n"),
    ]),
    ("M-RouteSkipsTheParentsRecord", [API], [
        (CI, "\t\t\ts.readListenerCIAt(ctx, &atHeads[index], head, attributed, asked, ciMaps, bridgeSubjects, nil)\n",
         "\t\t\t_ = bridgeSubjects\n"),
    ]),
    ("M-SettlerReadsTheForksRecordAlone", [API], [
        (CHECKS_CI, "\trepos, byRepo := checkStatesRecordRepos(head, checkStatesReadOf(head), listenerCIFacts(ctx, head.resultStore, candidates))\n",
         "\t_ = candidates\n\trepos, byRepo := []string(nil), map[string][]displaymodel.CheckBlock(nil)\n"),
    ]),
    ("M-ParentRowOfAnyIssue", [(DELIVERY[0], "^(TestAParentRowIsStoredAtItsHeadRepositorysCommit|TestAParentRowIsStoredAtItsHeadRepositorysCommitForNoIssue)$"),
                               (API[0], "^(TestAParentRowOfAnotherIssueHoldsNoReadOfTheForksCommitOff|TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff)$")], [
        (HEADS, "select count(*) filter (where lower(repo) = lower($1)) > 0,", "select count(*) > 0,"),
    ]),
    ("M-OwnRowOnlyForItsIssue", [(DELIVERY[0], "^(TestAParentRowIsStoredAtItsHeadRepositorysCommitForNoIssue|TestHeadStoredAtFindsARowWrittenUnderGitHubsOwnSpelling)$")], [
        (HEADS, "filter (where lower(repo) = lower($1)) > 0", "filter (where lower(repo) = lower($1) and issue_key = $3::text) > 0"),
    ]),
    ("M-ParentRowOfItsIssue", [(DELIVERY[0], "^TestAParentRowIsStoredAtItsHeadRepositorysCommitForNoIssue$"),
                               (API[0], "^TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff$")], [
        (HEADS, "select count(*) filter (where lower(repo) = lower($1)) > 0,",
         "select count(*) filter (where lower(repo) = lower($1) or issue_key = $3::text) > 0,"),
    ]),
    ("M-PrefetchPastABasis", [(API[0], "^(TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff|TestAPassAtAParentPullRequestsHeadStands)$")], [
        (CMP, "\t\t\tif c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {\n\t\t\t\tcontinue\n\t\t\t}\n\t\t\twalk := ",
         "\t\t\tif c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil && false {\n\t\t\t\tcontinue\n\t\t\t}\n\t\t\twalk := "),
    ]),
    ("M-ReadThroughPastABasis", [(API[0], "^(TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff|TestAPassAtAParentPullRequestsHeadStands)$")], [
        (CMP, "\t\t\tif c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {\n\t\t\t\tcontinue\n\t\t\t}\n\t\t\tkey := ",
         "\t\t\tif c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil && false {\n\t\t\t\tcontinue\n\t\t\t}\n\t\t\tkey := "),
    ]),
    ("M-WholeReadViaReadViaAlone", WHOLE_READ_RUNS, [
        (CIRECONCILE_PASS, "lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)) <> lower(h.repo))",
         "h.read_via is not null and lower(h.read_via) <> lower(h.repo))"),
    ]),
    ("M-WholeReadListsReadVia", WHOLE_READ_RUNS, [
        (CIRECONCILE_PASS, "then pull_request_head_repository(h.repo, h.head_repo, h.read_via) else",
         "then coalesce(h.read_via, '') else"),
    ]),
    ("M-AbsenceWriteRefusesParentScope", absence_runs(B2A), [
        (ABSENCE, "return ciScopedRowRepo(subject, scope) != \"\"", "return ciScopedRowRepo(subject, scope) != \"\" && false"),
    ]),
    ("M-AbsenceVerifiedInTestedRecord", absence_runs(B2A, A3), [
        (ABSENCE, "if err := s.requireCIAbsence(ctx, check, record, event); err != nil {",
         "if err := s.requireCIAbsence(ctx, check, tested, event); err != nil {"),
    ]),
    ("M-PreRollAbsenceNotCarried", absence_runs(A1, B2B), [
        (ABSENCE, "if fallbackAt(result, repo, sha) {", "if fallbackAt(result, repo, sha) && false {"),
    ]),
    ("M-SettlerRecordKeyNotCarried", absence_runs(A1, B2B), [
        (CHECKS, "preRollCIAbsenceRepo(subject.repo, read.record)", "preRollCIAbsenceRepo(read.record, read.record)"),
    ]),
    ("M-SettlerCarriesByThePullRequest", absence_runs(A2), [
        (CHECKS_CI, "if repo := preRollCIAbsenceRepo(head.repo, record); repo != \"\" {",
         "if repo := preRollCIAbsenceRepo(head.repo, head.pullRequests[0].rowRepo); repo != \"\" {"),
    ]),
    ("M-RoutePreRollKeyFork", absence_runs(A1, B2B), [
        (CI, ROUTE_CARRY, "carryCIAbsence(p.check, preRollCIAbsenceRepo(head.CommitRepo(), head.CommitRepo()), head.CommitRepo(), head.HeadSHA)"),
    ]),
    ("M-RouteCarriesOnlyUnderAScope", absence_runs(A1), [
        (CI, ROUTE_CARRY, "if p.scope != \"\" {\n\t\t\t\t" + ROUTE_CARRY + "\n\t\t\t}"),
    ]),
    ("M-RouteCarriesByThePullRequest", absence_runs(A2), [
        (CI, ROUTE_CARRY, "carryCIAbsence(p.check, preRollCIAbsenceRepo(head.CommitRepo(), head.Repo), head.CommitRepo(), head.HeadSHA)"),
    ]),
    ("M-ScopeGateDropsAbsence", absence_runs(B2A, B2B), [
        (CMP, "ciResultIDPrefix) && !result.CIAbsent {", "ciResultIDPrefix) {"),
    ]),
    ("M-GateBasisDropsAbsence", absence_runs(B2A, B2B), [
        (CMP, "result.CIAbsent || ci != nil", "false || ci != nil"),
    ]),
    ("M-SettlerFallbackOutOfScope", absence_runs(B2A, B2B), [
        (CHECKS, "fallback = result.CIAbsent && p.fallbackInScope(*result, scope, resultRepo, former)",
         "fallback = result.CIAbsent && p.fallbackInScope(*result, scope, resultRepo, former) && false"),
    ]),
    ("M-BridgeReadsForkRecord", absence_runs(B2A, B2B), [
        (CI, "subject = subject.recordAt(record.CommitRepo())", "subject = subject.recordAt(subject.repo)"),
    ]),
    ("M-SupersessionForkKeyOnly", absence_runs(A1, BL, B2B), [
        (ABSENCE, "if repo := preRollCIAbsenceRepo(commitRepo, record); repo != \"\" {",
         "if repo := preRollCIAbsenceRepo(commitRepo, record); repo != \"\" && false {"),
    ]),
    ("M-WriterAsksNoParentForAFact", absence_runs(A3), [
        (ABSENCE, "return recorded.Known || err != nil, err", "return recorded.Known && false, err"),
    ]),
    ("M-WriterReadsTheCommitRecord", absence_runs(A3, B2A), [
        (ABSENCE, WRITER_RECORD, WRITER_RECORD.replace(", candidates, current,", ", candidates[:0], current,")),
    ]),
    ("M-LookupAsksTheForkAlone", absence_runs(BL), [
        (ROWS, "ciAbsenceRepos(head.CommitRepo(), p.records[index].CommitRepo())",
         "ciAbsenceRepos(head.CommitRepo(), p.records[index].CommitRepo())[:1]"),
    ]),
    ("M-EventReadsForkCommits", [DELIVERY], [
        (HEADS, "storedOnly: out.fork,", "storedOnly: false,"),
    ]),
    ("M-EventIgnoresStoredOnly", [DELIVERY], [
        (HEADS, "\tif read.storedOnly {\n", "\tif false {\n"),
    ]),
    ("M-RetryUncharged", [DELIVERY], [
        (PAGES, "\t\tif err := chargeGitHubCall(ctx); err != nil {\n", "\t\tif attempt > 1 {\n\t\t} else if err := chargeGitHubCall(ctx); err != nil {\n"),
    ]),
    ("M-RuleRaiseConcurrent", [DELIVERY], [
        (RECONCILE, "boundedFanOut(ctx, 1, rejudged,", "boundedFanOut(ctx, reconcilePartialConcurrency, rejudged,"),
    ]),
    ("M-SpentReadLeavesRowUnread", [DELIVERY], [
        (HEADS, "\t\tif errors.Is(readErr, errCallBudgetSpent) {\n", "\t\tif false {\n"),
    ]),
    ("M-MoveUnmetered", [DELIVERY], [
        (PARENT, "\t\t\tguarded = withCallMeter(ctx, meter)\n", "\t\t\tguarded = ctx\n"),
    ]),
    ("M-MoveBudgetNotShared", [DELIVERY], [
        (RECONCILE, "r.ReadParentPullRequests(raise, now)", "r.ReadParentPullRequests(ctx, now)"),
    ]),
    ("M-LinkedRouteDrops", absence_runs(LINKED_PASS, EVERY_READER), [
        (CMP, " || c.linkedParentBasis(ctx, issueKey, basis, result)", ""),
    ]),
    ("M-LinkedSettlerDrops", absence_runs(LINKED_PASS, EVERY_READER), [
        (CHECKS, "}), p.linkedParentRecorded(*result):", "}):"),
    ]),
    ("M-LinkedGateDrops", absence_runs(LINKED_PASS, LINKED_GATE), [
        (CMP, "if c.namedLinkedRecorded(ctx, check.IssueKey, result) {", "if false {"),
    ]),
    ("M-LinkedAnyRow", absence_runs(LINKED_GATE, NO_REPO_SCOPE), [
        (LINKED, 'head.LinkedRepo == "" || !strings.EqualFold(head.LinkedRepo, head.Repo) || ', ""),
    ]),
    ("M-LinkedAnyCommitRepo", absence_runs(LINKED_PASS, LINKED_GATE), [
        (LINKED, "strings.EqualFold(*result.CommitRepo, head.Repo)", "true"),
    ]),
    ("M-RouteListenerFactUnread", absence_runs(*R2_TESTS), [
        (CI, "records.listener = true", "records.listener = false"),
    ]),
    ("M-SettlerListenerFactUnread", absence_runs(*R2_TESTS), [
        (CHECKS_CI, "checkStatesRecordRepos(head, checkStatesReadOf(head), listenerCIFacts(ctx, head.resultStore, candidates))",
         "checkStatesRecordRepos(head, checkStatesReadOf(head), listenerCIFacts(ctx, nil, candidates))"),
    ]),
    ("M-WriterListenerFactUnread", absence_runs(*W2_TESTS), [
        (ABSENCE, "hasFact = listenerCIFacts(ctx, s.deps.Store.Pool, candidates)", "hasFact = listenerCIFacts(ctx, nil, candidates)"),
    ]),
    ("M-FormerHeadUnadmitted", absence_runs(*F3_TESTS), [
        (CI, "ciScopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {",
         "ciScopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found && false {"),
    ]),
    ("M-FormerHeadLegacyKeyUnread", absence_runs(*F3_TESTS), [
        (ABSENCE, "if strings.EqualFold(pr.rowRepo, scope) &&\n\t\t\t(hasCIAbsenceAt(check, subject.repo, subject.sha) || hasCIAbsenceAt(check, pr.rowRepo, subject.sha))",
         "if strings.EqualFold(pr.rowRepo, scope) &&\n\t\t\t(hasCIAbsenceAt(check, subject.repo, subject.sha) || false)"),
    ]),
    ("M-FormerHeadStandsNowhere", absence_runs(*F3_TESTS), [
        (CMP, "if _, admitted := compared.ci[ciHeadKeyOf(repo, named.Commit)]; admitted {",
         "if _, admitted := compared.ci[ciHeadKeyOf(repo, named.Commit)]; admitted && false {"),
    ]),
    ("M-LinkedFormerDrops", absence_runs(LINKED_FORMER), [
        (CHECKS, "p.linkedParentFormerRecorded(*result, former) {", "false {"),
    ]),
    ("M-FormerUnscopedBareFork", absence_runs(UNSCOPED_FORMER), [
        (CI, "if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {",
         "if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); false && found {"),
    ]),
    ("M-FormerRowNoFact", absence_runs(UNSCOPED_FORMER), [
        (CI, "\t\tif strings.EqualFold(head.CommitRepo(), head.Repo) {\n\t\t\treturn ciRecordHead(head, scope, []delivery.NewestHead{head}",
         "\t\tif true {\n\t\t\treturn ciRecordHead(head, scope, []delivery.NewestHead{head}"),
    ]),
    ("M-FormerUnscopedLegacyKeyUnread", absence_runs(UNSCOPED_FORMER), [
        (ABSENCE, "if pr.rowRepo != \"\" && !strings.EqualFold(pr.rowRepo, subject.repo) &&\n\t\t\t(hasCIAbsenceAt(check, subject.repo, subject.sha) || hasCIAbsenceAt(check, pr.rowRepo, subject.sha))",
         "if pr.rowRepo != \"\" && !strings.EqualFold(pr.rowRepo, subject.repo) &&\n\t\t\t(hasCIAbsenceAt(check, subject.repo, subject.sha) || false)"),
    ]),
    ("M-ParentFactFromTheRecord", absence_runs(MISSING_REC, MISSING_WRITE), [
        (CHECKS_CI, "and number = any($2) and read_via is null)", "and number = any($2) and false)"),
    ]),
    ("M-GateRouteInstalledFactUnread", absence_runs(MISSING_REC), [
        (CI, "listenerCIFacts(ctx, r.reader.server.deps.Store.Pool, candidates)(repo)", "listenerCIFacts(ctx, nil, candidates)(repo)"),
    ]),
    ("M-SettlerKeepsOnlyTheCommitRepositorysAsks", absence_runs(PARTIAL_SETTLER), [
        (CHECKS_CI, "whole = whole.with(groupWhole)", "whole = whole.with(ciWholeReads{})"),
    ]),
    ("M-ParentPartialRecordReadUnderItsKey", [(CIRECONCILE, "^(" + PARTIAL_RECONCILE + ")$")], [
        (CIRECONCILE_PASS, "if head.via != \"\" && !r.ownRecordPartial(writer, head) {", "if head.via != \"\" {"),
    ]),
    ("M-ListenerBranchSkipsTheRepair", absence_runs("TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord"), [
        (CI, "ciRecordPartialAt(ctx, s.deps.CIRecords, head.CommitRepo(), open.Number, head.HeadSHA) {", "false {"),
    ]),
    ("M-ResultsReadIgnoresMissingSuiteFacts", absence_runs("TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord"), [
        (CI, "return !held.RunsWhole || !held.HoldsEverySuite()", "return !held.RunsWhole || false"),
    ]),
    ("M-ParentWholeListMissingFacts", [(CIRECONCILE, "^(" + MISSING_FACTS + ")$")], [
        (CIRECONCILE_PASS, "(!record.RunsWhole() || !record.HoldsEverySuite())", "!record.RunsWhole()"),
    ]),
    ("M-ClearOverStandingRequest", absence_runs(SECOND_SETTLE), [
        (CHECKS_CI, "slices.Contains(whole.ask, row) || slices.Contains(whole.keep, row)", "slices.Contains(whole.ask, row)"),
    ]),
    ("M-FormerSubjectMaskedByCurrent", absence_runs(FORMER_PUBLISHED), [
        (CHECKS, "return subject.current && p.linkedParentFormerRecorded(result, &subject)", "return false"),
    ]),
    ("M-FormerRowMaskedByCurrent", absence_runs(FORMER_FALLBACK_SHARED, SHARED_SUBJECT_LIMIT), [
        (CI, "if !strings.EqualFold(head.CommitRepo(), head.Repo) && head.Number != 0 &&", "if false &&"),
    ]),
    ("M-FormerHeadDedupedByCommitRepo", absence_runs(FORMER_FALLBACK_SHARED), [
        (CI, "if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {\n\t\t\t\t\tp.heads = withCIRowHead(p.heads, head)",
         "if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {\n\t\t\t\t\tp.heads = withCIHead(p.heads, head)"),
    ]),
    ("M-FallbackRowAnswerOverwritten", absence_runs(FORMER_FALLBACK_SHARED, SHARED_SUBJECT_LIMIT), [
        (CI, "ciFallbackRowLast(p.check, p.heads)", "p.heads"),
    ]),
    ("M-ResultsReadSchedulesNoParentRepair", absence_runs("TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord"), [
        (CI, "ciRowRecordPartial(ctx, s.deps.CIRecords, open, head) {", "ciRowRecordPartial(ctx, s.deps.CIRecords, open, head) && false {"),
    ]),
]


def go_test(pkg, pattern, label):
    env = dict(os.environ)
    env.setdefault("DISPATCH_TEST_DATABASE_URL", env.get("LEGION_TEST_PG_DSN", ""))
    cmd = ["go", "test", "-count=1", "-v", "-timeout", "40m", "-run", pattern, pkg]
    proc = subprocess.run(cmd, cwd=ENVOY, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    out = proc.stdout
    lines = out.splitlines()
    fails = [l for l in lines if l.lstrip().startswith("--- FAIL")]
    passes = sum(1 for l in lines if l.startswith("--- PASS"))
    skips = [l for l in lines if l.startswith("--- SKIP")]
    ran = "no tests to run" not in out and passes + len(fails) > 0
    print(f"--- {label}: go test -run '{pattern}' {pkg}: exit {proc.returncode}; top-level PASS {passes}; "
          f"top-level SKIP {len(skips)}; {len(fails)} FAIL lines; ran tests: {ran}")
    for l in skips[:8] + fails[:12]:
        print("    " + l.strip())
    if proc.returncode != 0 and not fails:
        print("\n".join("    | " + l for l in lines[-25:]))
    return proc.returncode, fails, ran, passes, skips


def apply(edits):
    for path, old, new in edits:
        full = os.path.join(ENVOY, path)
        with open(full) as f:
            text = f.read()
        n = text.count(old)
        if n != 1:
            raise SystemExit(f"anchor found {n} times in {path}: {old!r}")
        with open(full, "w") as f:
            f.write(text.replace(old, new))


def restore():
    subprocess.run(["git", "-C", ROOT, "checkout", "--", "packages/envoy"], check=True)
    dirty = subprocess.run(["git", "-C", ROOT, "status", "--porcelain", "--", "packages/envoy"], stdout=subprocess.PIPE, text=True, check=True).stdout
    if dirty.strip():
        raise SystemExit("tree not clean after restore:\n" + dirty)


ok = True
print("RESULT head " + subprocess.run(["git", "-C", ROOT, "rev-parse", "HEAD"], stdout=subprocess.PIPE, text=True).stdout.strip())
controls = {run for _name, runs, _edits in MUTANTS for run in runs}
for pkg, pattern in sorted(controls):
    rc, fails, ran, passes, skips = go_test(pkg, pattern, "control")
    good = rc == 0 and ran and passes > 0 and not skips
    ok &= good
    print(f"RESULT control {pkg} {pattern}: {'PASS' if good else 'FAIL'}; top-level PASS {passes}, SKIP {len(skips)}")
for name, runs, edits in MUTANTS:
    apply(edits)
    caught = False
    for pkg, pattern in runs:
        rc, fails, ran, _, _ = go_test(pkg, pattern, name)
        if rc != 0 and fails:
            caught = True
    restore()
    ok &= caught
    print(f"RESULT {name}: {'CAUGHT' if caught else 'SURVIVED'}")
print("RESULT all: " + ("PASS" if ok else "FAIL"))
sys.exit(0 if ok else 1)
