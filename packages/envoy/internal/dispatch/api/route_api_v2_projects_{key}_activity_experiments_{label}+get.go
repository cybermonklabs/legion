package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var (
	experimentLabelMissingRefusal     = apicode.Refusal{Condition: apicode.ExperimentLabelMissing, Code: apicode.NotFound}
	experimentProjectMalformedRefusal = apicode.Refusal{Condition: apicode.PathProjectMalformed, Code: apicode.InvalidProject}
	experimentWindowRefusal           = apicode.Refusal{Condition: apicode.ExperimentWindowInvalid, Code: apicode.InvalidQuery}
	experimentLabelNoIDRefusal        = apicode.Refusal{Condition: apicode.ExperimentLabelNamesNoID, Code: apicode.InvalidQuery}
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	member := func(fields ...string) string { return experimentMember(experimentActivityRead{}, fields...) }
	merge := func(field string) string { return experimentMember(experimentMergeRead{}, field) }
	role := func(field string) string { return experimentMember(experimentRoleRead{}, field) }
	source := func(field string) string { return experimentMember(experimentSourceRead{}, field) }
	waitCauses := make([]string, 0, len(experimentWaitCauseParts))
	for _, field := range slices.Sorted(maps.Keys(experimentWaitCauseParts)) {
		waitCauses = append(waitCauses, experimentMember(experimentPartsRead{}, field))
	}
	var grouping []string
	for _, state := range slices.Sorted(maps.Keys(experimentStateParts)) {
		var parts []string
		for _, part := range experimentStateParts[state] {
			parts = append(parts, experimentMember(experimentPartsRead{}, part))
		}
		grouping = append(grouping, state+" to "+strings.Join(parts, " and "))
	}
	handler := (&server{Server: s}).getProjectExperimentActivity
	if s != nil && s.ExperimentActivityHandler != nil {
		handler = s.ExperimentActivityHandler
	}
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/activity/experiments/{label}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "What one experiment of a project delivered in a window, and where its agents' time and money went. " +
			"The experiment is a label: " + member("Issues") + " names the project's issues that carry {label} and that the caller " +
			"may read, by their exact keys, and every number below is of those issues alone. " + member("Experiment") +
			" is the label's experiment ID, the text after " + experimentLabelPrefix + ", unchanged. The ID matches " +
			experimentIDRule + ", and a label that is not " + experimentLabelPrefix + "<id> with such an ID is refused with 400 " +
			"INVALID_QUERY naming the rule. from and to are required RFC3339 times exact to a nanosecond. Lowercase t and z are accepted. " +
			"A leap second returns 400 INVALID_QUERY with the reason leap seconds are not supported. The window includes from and excludes to. " +
			"from must precede to and the window must be at most " + experimentWindowDaysText + ", or the route returns 400 INVALID_QUERY. " +
			"A tie qualifies when its start is before to and its end is at or after from. The lower comparison uses its " +
			"start when its end is null. Dispatch keeps each merge, commit and graded run by its own time. " +
			"The store's scoped merge facts and grade reads take whole hours, at most " + experimentPieceHoursText +
			" a request, so Dispatch asks each for the whole hours that cover what it reads, from the start of the hour that " +
			"holds the start to the first whole hour at or after the end, in adjacent pieces of at most " +
			experimentPieceHoursText + ", one request each. " +
			member("Delivered") + " is the experiment's merges in the window. They come from the store's scoped merge facts read " +
			telemetry.ExperimentMergeFactsRead + " alone, for the project and the experiment ID, unchanged, over the window's pieces; " +
			"Dispatch builds no repository and no run key from the ID. For each segment of the launch the ID is bound to (a " +
			"measure, its registration's version and a repository), the read answers one coverage row and the segment's merges " +
			"and commits, all of one publication. An answer whose rows do not agree with each other (a row of another " +
			"project or experiment, or with no positive repository ID; rows of more than one launch, publication or " +
			"publication time; an empty launch or publication; two coverage rows of one segment) adds no merge, no repository " +
			"and no publication, and pieces that name more than one launch or publication leave the merges unknown. The " +
			"merges are known only when, in each piece, every segment the read answers has one coverage row that is " +
			"complete, starts at or before the later of the window's start and the piece's and reaches the earlier of the " +
			"window's end and the piece's, the rows name a launch, and every merge and commit belongs to a segment with a " +
			"coverage row: otherwise, when a piece answers no segment, and when the store refuses a piece, every count is " +
			"null beside " +
			member("Delivered", "Reason") + ", never zero, and a covered window with no merge is 0. Until the store deploys " +
			"that read and grants it to Dispatch's reader, the merges are unknown beside the store's refusal. A pull request " +
			"counts once, at its merge time, however many segments link it. If covered facts name the same pull request " +
			"for more than one revision in a repository and at least one revision falls in the requested window, " +
			"the merge and proof counts are null and the reason names that pull request. " + member("Delivered", "Repositories") +
			" names the segments' repositories, for display only. Each merge has one " +
			merge("Kind") + " by the verification framework's delivered-proof rule, version 5, on the proof declarations " +
			"of its changed Lean and Rocq files: " + experimentMergeProof + " when it lowers the placeholder count of a " +
			"proof declaration (of the kinds " + strings.Join(experimentProofKinds, ", ") + ") paired by full name across " +
			"its files, or adds a proof " +
			"declaration with no placeholders outside a move group. After that pairing, the deleted and added names that " +
			"share their last part, where a dot inside «» does not split a name, form a move group, which adds a proof when " +
			"its total placeholder count falls or it adds more names with no placeholders than it deletes. The counts are " +
			"of sorry and admit in Lean and admit and Admitted in Rocq, outside comments and strings, and a merge counts " +
			"once however many files it changes. " + experimentMergeProofChange + " when some changed file holds a proof " +
			"declaration on either side and it adds no proof; " + experimentMergeOther + " when none does, and when its evidence is " +
			experimentNoLeanOrRocqFile + " and it lists no file; and " + experimentMergeUnknown + " when the facts give it " +
			"no single pull request and merge time, evidence other than " + experimentDeclarationsComplete + ", " +
			experimentDeclarationsIncomplete + " or " + experimentNoLeanOrRocqFile + " (an earlier version's included), " +
			"an incomplete file list, a file with no declarations, a proof declaration with no name, a file with no " +
			"certain count, a file whose status, paths or declaration counts do not agree, or inconsistent evidence " +
			"within a registered segment. " + merge("ChangedPaths") +
			" lists the paths with a proof declaration or an incomplete count from segments whose evidence agrees. " +
			"Each path is listed once, with a null reason if the proof rule read it in any contributing segment. " +
			"An unread path gives the first nonempty fact reason in byte order, or \"" + experimentNoFileReason +
			"\" when they give none. The counts are evidence of a proof, not proof of a net rise in verified functions. " + merge("Number") +
			" is null when the facts name two pull requests for the merge. A count of a kind (" + member("Delivered", "Proofs") +
			", " + member("Delivered", "ProofChanges") + ", and each day's) is null while a merge it would hold is " +
			experimentMergeUnknown + " or a commit whose pull request is not resolved may touch a proof declaration; " +
			member("Delivered", "Reason") + " counts each such gap. " + member("Delivered", "Commits") + " lists each direct " +
			"push of the window that may touch a proof declaration, with its kind by the same rule, and counts in no total. " +
			member("PerProof", "WorkMS") + " is " + member("Total", "Parts", "Work") + " and " + member("PerProof", "USD") + " is " +
			member("Cost", "USD") + ", each divided by " + member("PerProof", "Proofs") + ", the window's delivered proofs, the " +
			"work rounded down; each is null when its total or the count is unknown or the count is 0, and " +
			member("PerProof", "WorkMSReason") + " and " + member("PerProof", "USDReason") + " then say why (the total's reason, " +
			"the count's, or \"" + experimentNoProof + "\"); a reason is null while its number is known. " +
			member("Grades") + " comes from the store's scoped grade read " + telemetry.ExperimentGradeFactsRead + " alone, for the " +
			"project and the experiment ID, unchanged, read over the window's pieces and over the pieces of the " +
			core.CountInWords(experimentGradesBeforeDays, "day") + " before it, keeping a run by its exact push time; Dispatch reads " +
			"no gate view and filters no branch. " +
			"Ordinary grades use the authorized grading job's saved result. A publication-only retry that reuses the " +
			"verified result keeps the grading job's original attempt and score. " +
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
			member("Record") + " gives the one active run whose experiment.id tag matches the label's ID in the MLflow experiment " +
			"selected by DISPATCH_MLFLOW_EXPERIMENT_NAME, with its readings in the window of the keys " + member("Record", "Metrics") +
			" lists. Each (timestamp, step) pair of the keys' histories is one reading, in order of " +
			member("Record", "Readings", "At") + " and then " + member("Record", "Readings", "Step") + ", whose " +
			member("Record", "Readings", "Values") + " holds each key with a point at that pair and leaves out the rest; a recorded 0 " +
			"is 0. " + member("Record", "Repository") + " is the run's experiment.repo tag as <owner>/<name> when the tag is a " +
			"GitHub repository URL, and null otherwise. The record is unknown, with no reading and " + member("Record", "Reason") +
			" saying why, when MLflow refuses or fails a read, when no run or two runs match, when a value of the run's six keys " +
			"is not a finite number or one key has two values at one pair, or when no reading is in the window. It is null beside " +
			member("Sources", "Record", "Reason") + " when any of DISPATCH_MLFLOW_URL, DISPATCH_MLFLOW_AUDIENCE, " +
			"DISPATCH_MLFLOW_ACCOUNT or DISPATCH_MLFLOW_EXPERIMENT_NAME is unset. " +
			"Until the Store proves membership complete through the window's end, the total, counts and split by role, " +
			"aggregate cost, other-issue summary and per-proof work and cost are unavailable with reasons. Each role's " +
			role("Top") + " is empty beside " + role("TopUnknown") + ". The other-issue summary keeps the observed hosts. " +
			"Published session rows, delivered output, grades and the record remain available with their own coverage. " +
			"With proved membership and a successful read of no tied sessions, " + member("Total", "Sessions") +
			", " + member("Total", "Hours") + " and " + member("Total", "Unmeasured") + " are zero with null " +
			member("Total", "SessionsUnknown") + " and " + member("Total", "HoursUnknown") + ". " +
			"Where the Store supplies credited measurements, a public label tie keeps its session and only time in an overlap " +
			"with an issue not proved to be in the project is left out of its measurements. The session counts once. " +
			"When open time is known, " + member("Total", "OpenMSUnknown") + " or the session row's open_ms_unknown says \"" +
			experimentUnattributedTime + "\". A session whose entire period is excluded has zero credited hours. " +
			member("Total") + ", " + member("Roles") + " and " + member("Cost") + " come from the transcript store. By default " +
			experimentTiesSource + " supplies session ties, roles and periods. " + experimentHoursSource +
			" supplies open time, activity states, tool classes and model cost, summed by the store for each session. " +
			"Dispatch groups the raw state names (" + strings.Join(grouping, "; ") +
			") and a state name the grouping does not know lands in " + experimentMember(experimentPartsRead{}, experimentUnknownPart) +
			" and is folded into no other part. The unavailable wait causes (" + strings.Join(waitCauses, ", ") + ") are null " +
			"and named in " + member("Total", "PartsUnknown") + " beside \"" + experimentWaitCauseUnknown + "\". " +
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
			"an empty list: Dispatch runs no rule whose unread input could have taken a known part's seconds. " +
			member("Roles") + " come by each role's " + experimentMember(experimentRoleRead{}, "Parts", "Work") + " as sent, in exact " +
			"nanoseconds, the most first, a role whose work is null after every known one, and roles of equal or null work by " +
			"name in UTF-8 byte order. Each role's " + role("Top") + " is its " +
			core.CountInWords(experimentTopSessions, "session") + " with the most " + member("Total", "Parts", "Work") + ", the most " +
			"first, a session whose work is unknown last, and the lower session id then host first between equals, each " +
			"in the shape of a row of " + member("Sessions") + ". The total, role and session " + role("Hours") +
			" fields count confirmed published hour rows for exact ties in the window, independently of measured work. " +
			"With DISPATCH_EXPERIMENT_EXACT_HOURS=on, the exact public tie and hour views establish membership, " +
			"published hours and session publication with nanosecond bounds. The legacy hours view supplies measured " +
			"values at millisecond precision. When those measurements cover an aligned slice, the Store clips them to " +
			"the requested slice and the publication cutoff. A committed hour counts even if the slice contains no observations. " +
			"The route checks the exact tie bindings again after reading measurements. " +
			"When the measurement window cannot establish a duration, the field is null with source_precision. " +
			"Independently known call counts and cost remain available. " +
			"A session with no hour in the window, with a model call the store has no price " +
			"for (a call with no cost, which unpriced counts, or a call whose cost is not a finite number, which the store " +
			"counts as priced and which makes its hour's priced_usd a NaN or an infinity and its priced_pusd null), or with tool calls and no model " +
			"call in the window or the hour before it has no known cost, and makes its " +
			"group's cost unknown, not lower: " + role("USD") + " is null, " + role("USDUnknown") + " says why, and " +
			member("Cost", "Uncosted") + " counts those sessions. Missing measurements or uncertainty about uncosted sessions " +
			"leaves all three aggregate counts null with calls_unknown. Role and session call counts have their own reasons. " +
			"A published zero is a known count. Every amount in US dollars " +
			"is rounded to six decimal places, half away from zero, before it is sent. A session's, a role's, the window's and " +
			"the other sessions' cost is each rounded once, from the exact sum of the whole pico-dollars of its hours, never " +
			"from rounded parts. An hour the store marks with pusd_overflow, whose model cost " +
			"is too large to count exactly, makes every amount that includes it unknown, never 0: its session's, its role's, " +
			member("Cost", "USD") + " and " + member("PerProof", "USD") + ", or " + member("Others", "USD") + " for another " +
			"issue's hour, are null, each beside a reason that says a model cost is too large to count exactly, and the " +
			"hour's calls, time and other figures stay known. " + member("Others") +
			" reads the project's other visible issues separately for each known experiment host and excludes sessions " +
			"already counted in the experiment. A missing host or incomplete experiment read leaves the summary unknown. " +
			"include=" + experimentIncludeSessions + " adds " + member("Sessions") + ", one row per tied session with its own split, " +
			"tools and cost. " + member("Sources") + " gives each source's " + source("ObservedAt") + ", the time of " +
			"Dispatch's read of it (the record: when Dispatch began its MLflow read), its " +
			source("Version") + ", the newest publication read (sessions: the newest hour publication; calls: the newest " +
			"publication of the measured rows in exact mode; merges: the newest publication the merge facts name; " +
			"grades: the newest listing time of the window's grade read; record: the time of the window's newest " +
			"reading), its " + source("PublishedAt") + ", the instant of that publication, from which a page ages the source " +
			"(the merges: the oldest run_at the answers name, so a page ages the merges by their oldest part; every other " +
			"source: the same instant as its " +
			source("Version") + "; null where the version is null), and, " +
			"where it is behind or unknown, why, in " + source("Reason") + ". " +
			"A failed other-issue read leaves a reason in the sessions and calls sources. " +
			member("Total", "Unmeasured") + " and each role's " +
			role("Unmeasured") + " count the sessions whose work the store did not measure, a session with no hour row or with " +
			"an hour whose state list is empty. " +
			"The store is read page by page over the session ids, and before each page Dispatch selects the authorized issue " +
			"keys and the caller's projects again. A refused Store read leaves affected figures unknown with a reason. " +
			"Each affected role has null " + role("Sessions") + " and an object in " +
			role("SessionsUnknown") + " with a reason and detail. A known role count has a null reason. " +
			member("Pages") + " counts successful tie page reads. It gives the empty " +
			"first marker and only starts the authorized page actually returned. On a store read-limit refusal, " +
			"Dispatch retries each half after reauthorizing the page. If the prior-hour cost lookup or exact scope check " +
			"still fails on a page that cannot be split, confirmed hour identities stay available under the rechecked access. " +
			"The affected figures carry the refusal reason. Every store read uses a constant statement with bound parameters. " +
			"Dispatch-Experiment-Cache is live when the primary session window uses the ordinary read path and hit when " +
			"it uses a process-local published result for the caller's current authorized issue keys and exact window. " +
			"Only a hit carries Dispatch-Experiment-Generation (the process's publication number) and Dispatch-Experiment-Cutoff " +
			"(the Dispatch clock's UTC timestamp at publication, separate from each source's observation time). " +
			"The cutoff identifies the Dispatch reading. The Store reads run at their ordinary observation times. " +
			"These headers describe the read path. The sources and their reasons report what the Store established. " +
			"The response uses Cache-Control: no-store. " +
			"If the required access proof for the primary session window cannot be established, Dispatch-Experiment-Cache is withheld " +
			"and affected figures give \"" + experimentCacheUnavailable + "\". Merge, grade and record reads have their own coverage. " +
			"With a configured access provider, other-issue figures without matching proof give the same reason. " +
			member("Telemetry", "State") + " is " + core.TelemetryConfigured + " when the store answered, " + core.TelemetryNotConfigured +
			" when the deployment sets no telemetry reader, and " + core.TelemetryFailed + " when a read failed, with the error in " +
			member("Telemetry", "Note") + ". These replies have status 200. A failed tie page leaves membership counts " +
			"null and keeps other authorized rows. If a held-mode query for the experiment's current hours returns ClickHouse " +
			"exception 307 and the refused page cannot split, the response marks telemetry failed and omits the window's " +
			"session and role rows. This applies to a one-session page and to a terminal refusal of an upper half after its lower half completed. " +
			"Other hours-page failures keep the known ties and leave the affected hours, durations and cost unknown. " +
			"A failure of the other-issue read leaves its affected figures unknown. " +
			"It writes nothing, and a read-only token may call it. " +
			"400 INVALID_PROJECT for a malformed project key that reaches the handler. " +
			"404 PROJECT_NOT_FOUND when the project is absent or the caller has no project access, including when Dispatch " +
			"learns of the loss before sending the response. The denial contains no experiment results. " +
			"404 NOT_FOUND for a label that no issue of the project the caller may read carries.",
		Handler:  handler,
		Resource: "experiments", Kind: core.KindItemForAPI, Key: "{label}",
		Query: experimentActivityV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: experimentActivityRead{},
			NoETag: "Its sources' read times are the clock (experimentSourceReads).",
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, experimentProjectMalformedRefusal, experimentLabelMissingRefusal,
			experimentWindowRefusal, experimentLabelNoIDRefusal},
	}
})
