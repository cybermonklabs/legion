package issuekit

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/labelfold"
	"github.com/cybermonklabs/legion/internal/contracts"
)

var githubIssueLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

func ownRepoLabel(labels []string, links []model.ExternalLink) string {
	for _, label := range labels {
		key := strings.ToLower(label)
		repo, isRepoLabel := strings.CutPrefix(key, core.RepoLabelPrefix)
		if !isRepoLabel {
			continue
		}
		for _, link := range links {
			if match := githubIssueLink.FindStringSubmatch(link.URL); match != nil && strings.ToLower(match[1]) == repo {
				return key
			}
		}
	}
	return ""
}

const labelsQuery = `select labels from issues where key = $1`

func heldOwnRepoLabel(ctx context.Context, q core.Queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, labelsQuery, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rows, err := q.Query(ctx, IssueExternalLinksStatement, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	links, err := ScanExternalLinks(rows)
	if err != nil {
		return "", err
	}
	return ownRepoLabel(labels, links), nil
}

func replacementLabelLimit(own string) core.LabelLimit {
	return func(key string) (int, bool) {
		if own != "" && key == own {
			return 0, false
		}
		return contracts.IssueLabelMax, true
	}
}

func PatchLabelsOf(call core.IssueWriteCall, read core.IssueWriteRead, before model.Issue) (labels []string, after *[]string, merged, err error) {
	input := call.Fields
	own := ownRepoLabel(before.Labels, before.ExternalLinks)
	labels = read.Labels
	if input.LabelsAdd != nil {
		labels, merged = mergeIssueLabels(before.Labels, read.LabelsAdd, own)
	}
	if input.Labels != nil {
		if labels, err = core.NormalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return nil, nil, nil, err
		}
	}
	if input.Labels != nil || (input.LabelsAdd != nil && merged == nil) {
		after = &labels
	}
	return labels, after, merged, nil
}

func mergeIssueLabels(existing, added []string, own string) ([]string, error) {
	counted := len(existing) + len(added)
	if own != "" {
		counted--
	}
	if counted > contracts.MaxIssueLabels {
		return nil, apiform.CountExceeded(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := append(make([]string, 0, len(existing)+len(added)), existing...)
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, label := range existing {
		seen[labelfold.Key(label)] = struct{}{}
	}
	for _, label := range added {
		key := labelfold.Key(label)
		if _, held := seen[key]; held {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}
