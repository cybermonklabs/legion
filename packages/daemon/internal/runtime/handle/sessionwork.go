package handle

import (
	"fmt"
	"strings"
)

func FirstTurn(work Work) string {
	var out strings.Builder
	fmt.Fprintf(&out, "## Your work\n\nIssue %s, session request %s, task %s", work.IssueKey, work.RequestID, work.TaskID)
	if work.WorkLabel != "" {
		fmt.Fprintf(&out, " (%s)", work.WorkLabel)
	}
	fmt.Fprintf(&out, ".\nCheckout: repository %s, ref %s", work.Checkout.Repo, work.Checkout.Ref)
	if work.Checkout.Commit != nil {
		fmt.Fprintf(&out, ", commit %s", *work.Checkout.Commit)
	}
	if work.Checkout.Base != nil {
		fmt.Fprintf(&out, ", base %s", *work.Checkout.Base)
	}
	out.WriteString(".\n\n")
	out.WriteString(work.Brief)
	if len(work.Inputs) > 0 {
		out.WriteString("\n\n### Inputs\n")
	}
	for _, input := range work.Inputs {
		fmt.Fprintf(&out, "\n- Report %s of request %s by session %s: %s", input.HandoffID, input.RequestID, input.Author, input.Outcome)
		if input.Evidence.Link != nil {
			fmt.Fprintf(&out, ", %s", *input.Evidence.Link)
		}
		if input.Evidence.EndCommit != nil {
			fmt.Fprintf(&out, ", end commit %s", *input.Evidence.EndCommit)
		}
		for _, pr := range input.Evidence.PullRequests {
			fmt.Fprintf(&out, ", %s#%d at %s", pr.Repo, pr.Number, pr.Head)
		}
	}
	return out.String()
}
