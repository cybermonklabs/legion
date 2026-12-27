package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var experimentLabelMissingRefusal = apicode.Refusal{Condition: apicode.ExperimentLabelMissing, Code: apicode.NotFound}

var _ = declareRow(func(s *server) routeRow {
	member := func(fields ...string) string { return experimentMember(experimentActivityRead{}, fields...) }
	merge := func(field string) string { return experimentMember(experimentMergeRead{}, field) }
	role := func(field string) string { return experimentMember(experimentRoleRead{}, field) }
	source := func(field string) string { return experimentMember(experimentSourceRead{}, field) }
	noFact := make([]string, 0, len(experimentPartsWithNoFact))
	for _, field := range slices.Sorted(maps.Keys(experimentPartsWithNoFact)) {
		noFact = append(noFact, experimentMember(experimentPartsRead{}, field))
	}
	var grouping []string
	for _, state := range slices.Sorted(maps.Keys(experimentStateParts)) {
		var parts []string
		for _, part := range experimentStateParts[state] {
			parts = append(parts, experimentMember(experimentPartsRead{}, part))
		}
		grouping = append(grouping, state+" to "+strings.Join(parts, " and "))
	}
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/activity/experiments/{label}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "What one experiment of a project delivered in a window, and where its agents' time and money went. " +
			"The experiment is a label: " + member("Issues") + " names the project's issues that carry {label} and that the caller " +
			"may read, by their exact keys, and every number below is of those issues alone. " + member("Experiment") +
			" is the label's experiment ID, the text after " + experimentLabelPrefix + ", unchanged. The ID follows LINUX-3995's rule " +
			experimentIDRule + ", and a label that is not " + experimentLabelPrefix + "<id> with such an ID is refused with 400 " +
			"INVALID_QUERY naming the rule. from and to bound the window, " +
			"each an exact RFC3339 time, from included and to excluded; both are required and the window is at most " +
			experimentWindowDaysText + " (400 INVALID_QUERY for a missing bound, for from not before to, and for a longer " +
			"window). Every number below keeps a fact by its exact time inside the window: the store's experiment views take " +
			"the window's bounds and cut its edge hours themselves, and Dispatch keeps each merge, commit and graded run by its " +
			"own time. The store's scoped merge facts and grade reads take whole hours, at most " + experimentPieceHoursText +
			" a request, so Dispatch asks each for the whole hours that cover what it reads, from the start of the hour that " +
			"holds the start to the first whole hour at or after the end: the merge facts in one request, which the store " +
			"refuses for a window whose covering hours are longer, and the grade read in adjacent pieces of at most " +
			experimentPieceHoursText + ", one request each. " +
			member("Delivered") + " is the experiment's merges in the window. They come from the store's scoped merge facts read " +
			telemetry.ExperimentMergeFactsRead + " alone, for the project and the experiment ID, unchanged, over the window's covering hours; " +
			"Dispatch builds no repository and no run key from the ID. For each segment of the launch the ID is bound to (a " +
			"measure, its registration's version and a repository), the read answers one coverage row and the segment's merges " +
			"and commits. The merges are known only when every segment the read answers has one coverage row that is complete, " +
			"starts at or before the window's start and reaches the window's end, every row names the project, the experiment " +
			"and one launch, and every merge and " +
			"commit belongs to a covered segment's publication: otherwise, when the read answers no segment, and when the store " +
			"refuses the read, every count is null beside " +
			member("Delivered", "Reason") + ", never zero, and a covered window with no merge is 0. Until the store deploys " +
			"that read and grants it to Dispatch's reader, the merges are unknown beside the store's refusal. A pull request " +
			"counts once, at its merge time, however many segments link it. " + member("Delivered", "Repositories") +
			" names the segments' repositories, for display only. Each merge has one " +
			merge("Kind") + " by the verification framework's rule on its changed files: " + experimentMergeProof + " when it " +
			"lowers the placeholder count of a proof file (a " + experimentProofFile + " at any depth outside " +
			experimentProofExcluded + ") or adds one with none, once however many files; " + experimentMergeProofChange +
			" when it touches a proof file otherwise; " + experimentMergeOther + " for a complete diff of no proof file; and " +
			experimentMergeUnknown + " when the facts give it no single pull request and merge time, a proof file of it no " +
			"count, or files that are not complete or do not fit together. " + merge("Number") + " is null when the facts " +
			"name two pull requests for the merge. A count of a kind (" + member("Delivered", "Proofs") + ", " +
			member("Delivered", "ProofChanges") + ", and each day's) is null while a merge it would hold is " +
			experimentMergeUnknown + " or a commit whose pull request is not resolved touches a proof file, or may; " +
			member("Delivered", "Reason") + " counts each such gap. " + member("Delivered", "Commits") + " lists each direct " +
			"push of the window that touches a proof file, with its kind by the same rule, and counts in no total. " +
			member("PerProof", "WorkMS") + " is " + member("Total", "Parts", "Work") + " and " + member("PerProof", "USD") + " is " +
			member("Cost", "USD") + ", each divided by " + member("PerProof", "Proofs") + ", the window's delivered proofs, the " +
			"work rounded down; each is null when its total or the count is unknown or the count is 0, and " +
			member("PerProof", "WorkMSReason") + " and " + member("PerProof", "USDReason") + " then say why (the total's reason, " +
			"the count's, or \"" + experimentNoProof + "\"); a reason is null while its number is known. " +
			member("Grades") + " comes from the store's scoped grade read " + telemetry.ExperimentGradeFactsRead + " alone, for the " +
			"project and the experiment ID, unchanged, read over the window's pieces and over the pieces of the " +
			countInWords(experimentGradesBeforeDays, "day") + " before it, keeping a run by its exact push time; Dispatch reads " +
			"no gate view and filters no branch. " +
			member("Grades", "Measures") + " has one item per measure, and no number is summed across measures. A measure's " +
			member("Grades", "Measures", "Coverage") + " lists its listing rows, and its " + member("Grades", "Measures", "Runs") +
			" each graded run of the window, ordered by push time, then grading time, workflow run and attempt. A run's fields " +
			"other than its counts are the read's, null included. Its counts are known only for a run in the state " +
			experimentGraded + " whose grade did not fail: the build counts are checked built.functions, built.proofs and " +
			"built.links with the build evidence " + experimentGradeEvidenceOK + ", the points are checked.points with the " +
			"collector evidence " + experimentGradeEvidenceOK + ", and " + member("Grades", "Measures", "Runs", "Totals") +
			" holds the denominators, never progress; a null count has the run's reason. " + member("Grades", "Measures", "Runs") +
			" is known, and an empty list when the listing finds no run, only when each piece has a listing of the measure " +
			"and every listing is complete and covers the part of the window its piece holds; otherwise it and " +
			member("Grades", "Measures", "Added") + " are null beside the " +
			"measure's reason. " + member("Grades", "Measures", "Before") + " is the measure's newest graded run in a complete " +
			"listing of the days before the window, or null beside the reason. " + member("Grades", "Measures", "Added") +
			" is the signed change, last minus first, of the build functions and of the points: the last end is the window's " +
			"newest graded run, and the first is " + member("Grades", "Measures", "Before") + ", or without it the window's " +
			"oldest graded run, with covers_window false; from and through are the two ends' push times. Each count is null " +
			"on its own when it is null at either end, and the measure's reason names it; " + member("Grades", "Measures", "Added") +
			" is null beside the reason with no graded run in the window, or with no " + member("Grades", "Measures", "Before") +
			" and fewer than two. No row, rows of another project or experiment, rows of more than one saved attempt or of " +
			"none, and a piece the store refuses each leave " + member("Grades", "Measures") + " empty beside " +
			member("Grades", "Reason") + ", never a measure with no run. Until the store deploys that read and grants it to " +
			"Dispatch's reader, the grades are unknown beside the store's refusal. " +
			member("Record") + " is the experiment's run in MLflow's experiment " + experimentMLflowExperiment + ": the one active " +
			"run whose tag experiment.id is the label's id, with its readings in the window of the keys " + member("Record", "Metrics") +
			" lists. Each (timestamp, step) pair of the keys' histories is one reading, in order of " +
			member("Record", "Readings", "At") + " and then " + member("Record", "Readings", "Step") + ", whose " +
			member("Record", "Readings", "Values") + " holds each key with a point at that pair and leaves out the rest; a recorded 0 " +
			"is 0. " + member("Record", "Repository") + " is the run's experiment.repo tag as <owner>/<name> when the tag is a " +
			"GitHub repository URL, and null otherwise. The record is unknown, with no reading and " + member("Record", "Reason") +
			" saying why, when MLflow refuses or fails a read, when no run or two runs match, when a value of the run's six keys " +
			"is not a finite number or one key has two values at one pair, or when no reading is in the window. It is null beside " +
			member("Sources", "Record", "Reason") + " while Dispatch's MLflow access (DISPATCH_MLFLOW_URL, DISPATCH_MLFLOW_AUDIENCE " +
			"and DISPATCH_MLFLOW_ACCOUNT) is not configured. " +
			member("Total") + ", " + member("Roles") + " and " + member("Cost") + " come from the store's two experiment views, which " +
			"Legion does not define: " + experimentTiesSource + " gives the sessions, their roles and their periods, and " +
			experimentHoursSource + " gives each hour's open time, its R6 states, its tool classes and its model cost, which " +
			"Dispatch has the store sum session by session. Dispatch groups the raw state names (" + strings.Join(grouping, "; ") +
			") and a state name the grouping does not know lands in " + experimentMember(experimentPartsRead{}, experimentUnknownPart) +
			" and is folded into no other part. A part the store measures no fact of (" + strings.Join(noFact, ", ") + ") is null " +
			"and named in " + member("Total", "PartsUnknown") + " beside the fact it waits on. " +
			member("Total", "Parts", "ModelWork") + " and " + member("Total", "Parts", "FailedRequestInModel") + " are null " +
			"in every parts object and named there beside \"" + experimentModelNetUnknown + "\": the hours give the model " +
			"state with its failed requests inside, and Dispatch never sends that raw total as model work. Where a session of a group has " +
			"no hour row, or an hour of it carries an empty state list, every part of the group's split is null and named there " +
			"too, and a session with no hour row leaves its group's open time null and its tools incomplete, which " +
			member("Total", "ToolsUnknown") + " and " + role("ToolsUnknown") + " say. Each item of a tools list is a tool " +
			"class with its open time ms and its starts as the hours give them, and its work_ms, the class's share of R6 tool " +
			"work, null in every item beside the list's tools_work_unknown (" + member("Total", "ToolsWorkUnknown") + ", " +
			role("ToolsWorkUnknown") + ", each session's and " + member("Others", "ToolsWorkUnknown") + "), \"" +
			experimentToolWorkUnknown + "\". " + member("Total", "PartsMayInclude") + ", each role's and each session's is " +
			"an empty list: Dispatch runs no rule whose unread input could have taken a known part's seconds. Each role's " +
			role("Top") + " is its " +
			countInWords(experimentTopSessions, "session") + " with the most " + member("Total", "Parts", "Work") + ", the most " +
			"first, a session whose work is unknown last, and the lower session id first between equals, each in the shape of a " +
			"row of " + member("Sessions") + ". A session with no hour in the window, with a model call the store has no price " +
			"for, or with tool calls and no model call in the window or the hour before it has no known cost, and makes its " +
			"group's cost unknown, not lower: " + role("USD") + " is null, " + role("USDUnknown") + " says why, and " +
			member("Cost", "Uncosted") + " counts those sessions. Every amount in US dollars is rounded to six decimal places, " +
			"half away from zero, before it is sent. " + member("Others") + " is the same hosts' work on the project's other issues. " +
			"include=" + experimentIncludeSessions + " adds " + member("Sessions") + ", one row per tied session with its own split, " +
			"tools and cost. " + member("Sources") + " gives each source's " + source("ObservedAt") + ", the time of " +
			"Dispatch's read of it (the record: when Dispatch began its MLflow read), its " +
			source("Version") + ", the newest publication read (the sessions and the calls: the newest publication of the hour " +
			"rows read; the merges: each segment's publication, joined by \", \"; the grades: the newest listing time of the " +
			"window's grade read; the record: the time of the window's newest " +
			"reading), and, " +
			"where it is behind or unknown, why, in " + source("Reason") + ". " +
			member("Total", "Unmeasured") + " and each role's " +
			role("Unmeasured") + " count the sessions whose work the store did not measure, a session with no hour row or with " +
			"an hour whose state list is empty. " +
			"The store is read page by page over the session ids, and before each page Dispatch selects the authorized issue " +
			"keys and the caller's projects again, so an issue that left the caller's reach while the read ran contributes no " +
			"session and no hour to a later page. A page the store refuses past the reader's read limit splits at the session " +
			"id at half its rank into two halves, each read again the same way, down to a page of one session, whose refusal " +
			"fails the read; " + member("Pages") + " reports every page read and the first session id of each. Every read of " +
			"the store is a constant statement whose values travel as bound parameters. " +
			member("Telemetry", "State") + " is " + telemetryConfigured + " when the store answered, " + telemetryNotConfigured +
			" when the deployment sets no telemetry reader, and " + telemetryFailed + " when a read failed, with the error in " +
			member("Telemetry", "Note") + "; each number a failed or absent read gives is then null beside that note, never " +
			"zero, also with status 200: " + member("Total", "Sessions") + ", " + member("Total", "Hours") + " and " +
			member("Total", "Unmeasured") + " beside " + member("Total", "SessionsUnknown") + " and " +
			member("Total", "HoursUnknown") + "; " + member("Cost", "ModelCalls") + ", " + member("Cost", "Unpriced") + " and " +
			member("Cost", "Uncosted") + " beside " + member("Cost", "CallsUnknown") + "; " + member("Others", "Sessions") +
			" beside " + member("Others", "SessionsUnknown") + "; and " + member("Roles") + " is empty. The rest of the " +
			"answer is served. " +
			"It writes nothing, and a read-only token may call it. 400 INVALID_PROJECT for a key that is not a project key, " +
			"404 PROJECT_NOT_FOUND for a project that does not exist or that the caller does not see, and 404 NOT_FOUND for a " +
			"label that no issue of the project the caller may read carries.",
		Handler:  s.getProjectExperimentActivity,
		Resource: "experiments", Kind: kindItem, Key: "{label}",
		Query: experimentActivityV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: experimentActivityRead{},
			NoETag: "Its sources' read times are the clock (experimentSourceReads).",
		},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, experimentLabelMissingRefusal},
	}
})
