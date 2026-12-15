package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/ci/heads/{owner}/{repo}/{sha}", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "What Dispatch's copy of intake's CI evidence holds of one commit of a repository, read from the copy alone: " +
			"Dispatch asks GitHub and intake nothing, writes nothing, and enrolls no head. " +
			"repo is owner/name in lower case and sha the commit, as the copy keys the head. " +
			"held says whether a revision of the head has been applied. A head that is not held is unread, never a pass: " +
			"unread is absent where the copy holds no record of the head, and not_held where it holds the head's record and no revision of it; " +
			"revision, settled, complete and checks are then null. A held head's unread is null; revision is its newest applied revision; " +
			"settled says every check had finished at that revision; complete says a whole read of GitHub made it, so a head that is " +
			"not complete is a partial view, which may lack a run GitHub has and proves no check passed. " +
			"checks are every check run the copy holds of the head, by name, app_id and check_run_id: check_run_id is GitHub's id of " +
			"the run, which a re-run of the check replaces with a higher one, so the highest check_run_id of a name and App is its " +
			"newest attempt; app_id and app_slug name the App that made it; check_suite_id is GitHub's id of its check suite, " +
			"which names no workflow; status, conclusion (null until it concludes), started_at, completed_at, url and workflow_event " +
			"are each null where GitHub gave none; unresolved says two completed observations of the run differ and no read of " +
			"GitHub has settled them, which never passes; revision is the revision that wrote the run. The run's output text is " +
			"not answered. 400 INVALID_REPOSITORY when the path's owner or name has a character GitHub does not allow or the name " +
			"is . or .. or empty or longer than 100 characters (a trailing .git trimmed); 400 INVALID_COMMIT when sha is not 40 " +
			"lowercase hex characters.",
		Handler:  s.getCIHead,
		Resource: "heads", Kind: kindItem, Key: "{owner}/{repo}/{sha}",
		Shape: routeShape{Status: http.StatusOK, Response: ciHeadV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, repositoryPathInvalidRefusal,
			{Condition: apicode.CommitPathInvalid, Code: apicode.InvalidCommit}},
	}
})
