package core

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func parseDeliveryLiveView(view DeliveryLiveView) (deliveryLiveSpec, *dispatchwire.LiveError) {
	classes, known := DeliveryLiveKinds[view.Kind]
	if !known {
		return deliveryLiveSpec{}, invalidLiveView(apicode.InvalidFrame, "view.kind must be timeline, measures, pipeline, legion or legion_issue")
	}
	if view.Project != nil && classes.reads != viewReadsLegion {
		return deliveryLiveSpec{}, invalidLiveView(apicode.InvalidFrame, "only a legion view names a project")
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

func parseDeliveryWindowView(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError {
	if view.At != nil {
		return invalidLiveView(apicode.InvalidFrame, "a "+view.Kind+" view names a window, not an at")
	}
	if view.Window == nil {
		return invalidLiveView(apicode.InvalidFrame, "a "+view.Kind+" view names its window")
	}
	spec.query = url.Values{}
	if view.Query != nil {
		query, err := url.ParseQuery(*view.Query)
		if err != nil {
			return invalidLiveView(apicode.InvalidQuery, "query does not parse: "+err.Error())
		}
		spec.query = query
	}
	spec.query.Del("from")
	spec.query.Del("to")
	named, refusal := spec.readWindow(view.Window)
	if refusal != nil {
		return refusal
	}
	spec.key = view.Kind + "|" + named + "|" + spec.query.Encode()
	return nil
}

func parsePipelineLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError {
	if view.Window != nil || view.Query != nil {
		return invalidLiveView(apicode.InvalidFrame, "a pipeline view names at most an at")
	}
	spec.key = "pipeline|now|"
	if view.At != nil {
		at, err := ParseOptionalRFC3339(url.Values{"at": {*view.At}}, "at", time.Time{})
		if err != nil {
			return invalidLiveView(apicode.InvalidQuery, err.Error())
		}
		at = at.UTC()
		spec.at = &at
		spec.key = "pipeline|" + at.Format(time.RFC3339Nano) + "|"
	}
	return nil
}

func parseLegionLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError {
	if view.Window != nil || view.At != nil || view.Query != nil {
		return invalidLiveView(apicode.InvalidFrame, "a legion view names a project, not a window, an at or a query")
	}
	if view.Project == nil {
		return invalidLiveView(apicode.InvalidFrame, "a legion view names its project")
	}
	project := strings.TrimSpace(*view.Project)
	if !ProjectKeyPattern.MatchString(project) {
		return invalidLiveView(apicode.InvalidProject, ProjectKeyProblem("project", project))
	}
	spec.project = project
	spec.key = LegionBoardView + "|" + project + "|"
	return nil
}

func parseLegionIssueLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError {
	if view.Project != nil || view.Window != nil || view.At != nil || view.Query != nil {
		return invalidLiveView(apicode.InvalidFrame, "a legion_issue view names an issue, not a project, a window, an at or a query")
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

func (spec *deliveryLiveSpec) readWindow(window *DeliveryLiveWindow) (string, *dispatchwire.LiveError) {
	refuse := func(code apicode.Code, message string) (string, *dispatchwire.LiveError) {
		refusal := LiveRefusal("", code, message)
		return "", &refusal
	}
	switch {
	case window.Preset != nil && window.From == nil && window.To == nil:
		if !slices.Contains(deliveryLivePresets, *window.Preset) {
			return refuse(apicode.InvalidFrame, "window.preset must be 7, 14, 28 or 84")
		}
		spec.preset = *window.Preset
		return "preset:" + strconv.Itoa(spec.preset), nil
	case window.Preset == nil && window.From != nil && window.To != nil:
		from, to, err := parseDeliveryWindow(url.Values{"from": {*window.From}, "to": {*window.To}})
		if err != nil {
			return refuse(apicode.InvalidQuery, err.Error())
		}
		spec.from, spec.to = from.UTC(), to.UTC()
		return spec.from.Format(time.RFC3339Nano) + "," + spec.to.Format(time.RFC3339Nano), nil
	default:
		return refuse(apicode.InvalidFrame, "a window is a preset or a from and to")
	}
}
