package workflow

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/jjrevset"
)

func pullRequestAtAnotherHeadWords(issue, commit string, pr PullRequest, implementer string) string {
	return fmt.Sprintf("%s's implementer completed at %s, and its pull request #%d on %s %s is open at %s as the daemon records it, so %s stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. "+
		"Tell its implementer (envoy_publish to `%s%s`): if %s holds %s, to stand on it (`jj -R %s git fetch`, then, if it succeeds, `jj -R %s new %s`), and complete again with a report whose `head` is %s; "+
		"if %s is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`. "+
		"The daemon moves %s to the next step of its task once the pull request's head is the commit its completion reports. "+
		"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
		issue, commit, pr.Number, pr.Repo, pr.Branch, pr.Head, issue, core.RoleTopicPrefix, implementer,
		pr.Head, commit, pr.WorkingCopy, pr.WorkingCopy, jjrevset.OneOriginShell(pr.Branch), pr.Head, commit, pr.WorkingCopy, issue, issue, issue)
}
