package daemon

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) ciFixBrief(ctx context.Context, issue string, fix *record.CIFixStart) string {
	if r.dispatch == nil || fix == nil {
		return ""
	}
	results, err := r.dispatch.IssueResultsAt(ctx, issue, fix.Head)
	if err != nil {
		r.log.Warn("outbox: failed to read the CI job for a fix", "issue", issue, "head", fix.Head, "error", err)
		return "\n\nDispatch could not read the CI job at this commit. Use the check names and commit above to find the job logs."
	}
	var text strings.Builder
	for _, check := range fix.Checks {
		for _, block := range results.Checks {
			if block.BlockID != check || block.CICheck == "" {
				continue
			}
			fmt.Fprintf(&text, "\n\nCheck %q at %s: CI job %q.", check, fix.Head, block.CICheck)
			ci := block.CI
			if ci == nil || ci.Commit != fix.Head || !strings.EqualFold(ci.Repo, fix.Repo) || ci.Result == "" {
				break
			}
			for _, result := range block.Results {
				if result.ID != ci.Result || result.Commit != fix.Head {
					continue
				}
				if u, err := url.Parse(ci.URL); err == nil && u.Scheme == "https" && u.Host != "" {
					fmt.Fprintf(&text, " Job page: %s", ci.URL)
				}
				break
			}
			break
		}
	}
	return text.String()
}
