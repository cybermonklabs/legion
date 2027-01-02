package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/verification", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOpenOnlyForAPI,
		Resource: "verification", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "Dispatch verification's decision for the pull request number of repo (owner/name, read in lower case). " +
			"With no revision, the answer is the newest decision the verification writer stored of the pull request (the highest revision, at whatever head it was decided), " +
			"as stored, with its revision and the head it was decided at; where the writer stored none, it is a decision made for this read at the head Dispatch stores for the pull request, with revision 0. " +
			"revision=<r> answers the stored decision of that revision whatever the pull request's state is now, closed included, and 404 NOT_FOUND only where no stored decision of this pull request has that revision. " +
			"live=true answers a decision made for this read, with revision 0, whatever the writer stored; revision beside live=true returns 400 INVALID_QUERY. " +
			"The pull request's issue is the one its stored head row names, else the least issue key that links it from another repository, where that row was not read through another repository. " +
			"The pull request is a Legion pull request (legion_pr) where its head branch is its issue's Legion branch, a proven Legion daemon session's step record names it, " +
			"or a task run of the issue names it: a launch placed on it, or a report, in any state, whose result names it, in any plan generation and whether or not the run has ended. " +
			"The answer gives repo, number, head, issue, revision (a stored decision's revision, or 0 for a decision made for this read), pass and legion_pr. " +
			"counted lists each record the decision counted, with its kind, id, commit, source and detail: a check's result with its recording session, role or CI job; " +
			"an attestation record with its task, step and session; the acceptance step record with its writer and the session it acted through; and, on a Legion pull request, the open design gate. " +
			"Under a task plan the decision reads the task evidence the merge gate reads: it counts a testing or review task's report at the head, or carried to it, as an attestation " +
			"and an acceptance task's report at the head, or carried to it, as the acceptance, each with its session, attempt and report. " +
			"It counts a report only where the merge gate counts it. " +
			"A checking task's report other than an acceptance is missing where its attempt was made for another role or type than its task has now, where the attempt did not have as attested inputs the work its task attests now, " +
			"or where the report or its launch names another pull request, except a testing or review task's report where each pull request that it and its launch name is this one or the own pull request of each task it attests, where each is an input of the work that binds this pull request (a task that work needs); " +
			"only a testing or review task's report counts as an attestation, and any other checking task's report that passes counts as a check. " +
			"An acceptance task's report counts only where its attempt was made for its task's role and type, neither it nor its launch names another pull request, and it or its launch names this pull request or, where neither names one, its attempt took an attempt of the task whose attempt binds this pull request as an input, directly or through the attempts it took, when it was made (a later attempt of that task, such as a CI fix, keeps it). " +
			"Each other acceptance report the merge gate counts is missing, whether or not another counts. " +
			"An acceptance report that counts is counted also where the merge gate's acceptance fails; where the merge gate decided the work and its acceptance fails, the decision reports that an acceptance pass the merge gate needs is missing, whether or not an acceptance counts. " +
			"A work task that no testing or review task of the plan attests is missing, and a Legion pull request needs an acceptance task's report at the head or carried to it. " +
			"Under a plan of steps an attestation record that names another pull request counts only for a task that this pull request's own tasks need, that is none of them, and that a daemon run names on that pull request: the needed task's own pull request. " +
			"An attestation record whose attesting step names a pull request other than this one and that own pull request counts nothing. " +
			"Of one attester's records that count, the newest pass at the head or carried to it counts, past a newer pass that does not reach the head, and a newer record that is not a pass is missing as that record. " +
			"A check result an agent recorded at the head as carried from an earlier commit names that commit in carried.from and agent in carried.answer. " +
			"An attestation or acceptance at an earlier commit counts at the head only where the conflict worker answers, in one read for every such range, that only merges of the base lead from that commit to the head: " +
			"forward_merge_only for clean merges, or base_merges_only where a merge resolved a conflict, which carried.answer names beside the earlier commit in carried.from. " +
			"The base is the repository's default branch at the commit Dispatch holds for it (the merge window's base_sha, unless a newer pushed tip of that branch is kept), " +
			"or, for a pull request on another branch, the stored head of the one open pull request of the same repository whose head branch that is and whose head repository Dispatch has proven, where no newer push of that branch is kept; " +
			"where no such pull request is open, the base is the commit Dispatch holds for that branch: its newest kept push, as for the default branch, or, where no push is kept, the base commit that the pull request's own row read at its current head, base branch and event. " +
			"A base branch that two events of one second named differently, or whose newest kept push holds no commit, is unread until GitHub is read again. " +
			"A joined input's report counts only where the worker's answer carries it to the head: the decision reads no joined head or merge candidate from GitHub, and it names no missing merge candidate content, which the merge gate reads from that tree. " +
			"A carry the worker refuses, leaves unanswered or cannot read, or against a base Dispatch cannot read, counts nothing, and the missing item names why. " +
			"Where a decision that misses an item asked a carry that a read which failed for now left unread (the contents token, the worker's call, an answer with an error or for another range, a range left out, or a base branch unread until GitHub is read again), the route still names the items, and the verification writer stores and posts nothing and keeps its mark to decide again later. " +
			"missing lists each item the decision found missing, with its kind and a detail that names it. pass is true when missing is empty. " +
			"Any other record at another commit than the head counts nothing. " +
			"Each read of a decision made for the read is its own statement, so one answer can join records read at two moments, and the route stores nothing of it. " +
			"The verification writer takes no lock on the evidence: it decides each pull request at a head twice, in two separate reads, and where the two decisions differ it stores and posts nothing at that head and keeps its marks to try again later. " +
			"To a caller who cannot see the project of the decision's issue (a stored decision's own issue), issue is null, and each counted or missing item gives its kind alone, and a counted item its commit; " +
			"a decision that fails to read answers that caller 500 INTERNAL and no detail. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY, and a missing number, or one below 1 or above 2147483647, a revision below 1, or revision beside live=true returns 400 INVALID_QUERY. " +
			"Then, while DISPATCH_VERIFICATION is off, the route returns 404 FEATURE_OFF and reads no pull request, check or workflow record. " +
			"A read with no revision of a pull request with no open or merged stored head, or that no issue owns, returns 404 NOT_FOUND, with or without a stored decision. " +
			"The stored head row, open or merged, places the pull request among its issue's heads for the check read, with no merge bot claim filter. " +
			"Its check read is read-only, as a read-only credential's results read is: it refreshes no stored head. " +
			"It reads Dispatch's stored records and the conflict worker's answers, and asks GitHub only for the contents token the worker's read takes and where the check read needs a fact the records lack.",
		Handler:  (&server{Server: s}).getVerification,
		Query:    verificationQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: verificationV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals: verificationRefusals,
	}
})
