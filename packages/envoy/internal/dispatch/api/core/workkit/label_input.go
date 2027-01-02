package workkit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// RepoLabelPrefix begins a label that names the repository an issue belongs to.
const RepoLabelPrefix = "repo:"

// LabelsInvalidRefusal is what NormalizeLabels and LabelFilter refuse.
var LabelsInvalidRefusal = apicode.Refusal{Condition: apicode.LabelsInvalid, Code: apicode.LabelsInput}

// LabelFilter is the labels that a list names, each repeated as label, folded for a read that keeps
// what carries every one of them whatever its case (labelfold).
func LabelFilter(values []string) (labelfold.Picks, error) {
	labels, err := NormalizeLabels(values, filterLabelLimit)
	if err != nil {
		return labelfold.Picks{}, err
	}
	return labelfold.Of(labels), nil
}

const maxRepoLabel16 = len(RepoLabelPrefix) + 39 + 1 + 100

func filterLabelLimit(key string) (int, bool) {
	if strings.HasPrefix(key, RepoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}

// LabelLimit is the most UTF-16 units a label may hold, by its folded key, and whether it counts
// toward the most labels an issue may carry.
type LabelLimit func(key string) (units int, counted bool)

// NormalizeLabels trims the labels, keeps the first of each folded key, and refuses an empty or
// too long label, or too many, as LABELS_INPUT.
func NormalizeLabels(values []string, limit LabelLimit) ([]string, error) {
	counted := 0
	for _, value := range values {
		if _, counts := limit(strings.ToLower(strings.TrimSpace(value))); counts {
			counted++
		}
	}
	if counted > contracts.MaxIssueLabels {
		return nil, apiform.CountExceeded(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		label := strings.TrimSpace(value)
		units, _ := limit(strings.ToLower(label))
		if length := text.Units16(label); length == 0 || (units > 0 && length > units) {
			return nil, wirekit.Errorf(apicode.LabelsInput, "each label must be 1 to %d characters", units)
		}
		key := labelfold.Key(label)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}
