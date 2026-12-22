package daemon

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) ciFixBrief(ctx context.Context, issue string, fix *record.CIFixStart) string {
	if r.dispatch == nil || fix == nil {
		return ""
	}
	results, err := r.dispatch.IssueResultsAt(ctx, issue, fix.Head)
	if err != nil {
		r.log.Warn("outbox: failed to read the CI job for a fix", "issue", issue, "head", fix.Head, "error", err)
		return r.ciFixBriefFromVerification(ctx, issue, fix)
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

// If the exact-head result cannot be read, the Verification document still
// supplies the check's job name. Only the exact-head result can supply a page.
func (r *outbox) ciFixBriefFromVerification(ctx context.Context, issue string, fix *record.CIFixStart) string {
	const unread = "\n\nDispatch could not read the CI result at this commit. Find the job logs using the check and commit above."
	artifacts, err := r.dispatch.Artifacts(ctx, issue)
	if err != nil {
		return unread
	}
	var verification dispatch.Artifact
	for _, artifact := range artifacts {
		if !artifact.Document() {
			continue
		}
		if artifact.Role == dispatch.ArtifactRoleVerification {
			verification = artifact
			break
		}
		if artifact.Role == "" && artifact.Slug == dispatch.VerificationSlug {
			verification = artifact
		}
	}
	if verification.ID == "" || verification.LatestVersion <= 0 {
		return unread
	}
	document, err := r.dispatch.PlanDocument(ctx, verification.ID, verification.LatestVersion)
	if err != nil || document.IssueKey != issue {
		return unread
	}
	var text strings.Builder
	text.WriteString(unread)
	for _, check := range fix.Checks {
		for _, block := range document.Blocks {
			if block.ID != check || block.Type != "check" {
				continue
			}
			if job := strings.TrimSpace(block.Attributes["ci_check"]); job != "" {
				fmt.Fprintf(&text, "\n\nCheck %q at %s: CI job %q.", check, fix.Head, job)
			}
			break
		}
	}
	return text.String()
}
