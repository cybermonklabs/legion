package documents

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// refuseSpecForm refuses, at its two call sites: the opening or hand-back of an approval request

func NewSpecForm(specRoots string, origins text.Origins, documents docs.API) (core.SpecForm, error) {
	roots, err := parseSpecRoots(specRoots)
	if err != nil {
		return core.SpecForm{}, err
	}
	form := core.SpecForm{Roots: roots, Origins: origins}
	documents.SetFormGate(form.CarryBreaksForm)
	return form, nil
}

func parseSpecRoots(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var roots []string
	for item := range strings.SplitSeq(raw, ",") {
		key := strings.TrimSpace(item)
		if !text.IsIssueKey(key) {
			return nil, fmt.Errorf("invalid DISPATCH_SPEC_ROOTS %q (expected issue keys separated by commas)", raw)
		}
		if !slices.Contains(roots, key) {
			roots = append(roots, key)
		}
	}
	return roots, nil
}
