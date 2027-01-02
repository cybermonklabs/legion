package core

import (
	"encoding/json"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func parseDeliveryLiveView(view DeliveryLiveView) (deliveryLiveSpec, *dispatchwire.LiveError) {
	classes, known := DeliveryLiveKinds[view.Kind]
	if !known {
		return deliveryLiveSpec{}, invalidLiveView(apicode.InvalidFrame, "view.kind must be legion_issue")
	}
	spec := deliveryLiveSpec{kind: view.Kind}
	if refusal := classes.parse(&spec, view); refusal != nil {
		return deliveryLiveSpec{}, refusal
	}
	return spec, nil
}

func invalidLiveView(code apicode.Code, message string) *dispatchwire.LiveError {
	refusal := LiveRefusal("", code, message)
	return &refusal
}

func parseLegionIssueLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError {
	if view.Project != nil {
		return invalidLiveView(apicode.InvalidFrame, "a legion_issue view names an issue, not a project")
	}
	var issue string
	if len(view.Issue) == 0 || json.Unmarshal(view.Issue, &issue) != nil || issue == "" {
		return invalidLiveView(apicode.InvalidFrame, "a legion_issue view names its issue, a non-empty string")
	}
	spec.issue = issue
	spec.project = LegionProjectOf(spec.issue)
	spec.key = legionIssueView + "|" + spec.issue + "|"
	return nil
}
