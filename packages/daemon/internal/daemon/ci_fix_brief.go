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
		return ""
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
				observed := strings.TrimSpace(result.Observed)
				if i := strings.LastIndexByte(observed, '\n'); i >= 0 {
					page := strings.TrimSpace(observed[i+1:])
					if u, err := url.Parse(page); err == nil && u.Scheme == "https" && u.Host != "" {
						fmt.Fprintf(&text, " Job page: %s", page)
					}
				}
				break
			}
			break
		}
	}
	return text.String()
}
