package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// parseDeliveryLiveView resolves a subscribed view as the matching GET route reads its query, or
// answers the error frame refusing it: INVALID_FRAME for a view of no known shape, and for one the
// route would refuse, the code that route answers. What each kind reads of a view is its own
// entry's `parse` (live_frames.go), so the only things decided here are what every kind shares:
// that the kind is one of the five, and that only a kind that reads a project's daemon
// (viewReadsLegion) is given a project; a legion_issue view, the one such kind that names no
// project, refuses one itself (parseLegionIssueLiveView).
//
// An issue is refused by nothing here. The socket's decode (decodeSocketClientFrame, a plain
// json.Unmarshal, which type-checks every member its struct declares) accepts an `issue` member
// of any JSON type, since DeliveryLiveView holds it raw, and only legion_issue's parse reads it
// (parseLegionIssueLiveView). The timeline, measures, pipeline and legion kinds ignore it whatever
// its type, as they did before any kind read one, so a frame a deployed page sends with one is
// answered exactly as it was and never becomes INVALID_FRAME.
func parseDeliveryLiveView(view DeliveryLiveView) (deliveryLiveSpec, *LiveError) {
	classes, known := deliveryLiveKinds[view.Kind]
	if !known {
		return deliveryLiveSpec{}, invalidLiveView("INVALID_FRAME", "view.kind must be timeline, measures, pipeline, legion or legion_issue")
	}
	if view.Project != nil && classes.reads != viewReadsLegion {
		return deliveryLiveSpec{}, invalidLiveView("INVALID_FRAME", "only a legion view names a project")
	}
	spec := deliveryLiveSpec{kind: view.Kind}
	if refusal := classes.parse(&spec, view); refusal != nil {
		return deliveryLiveSpec{}, refusal
	}
	return spec, nil
}

// invalidLiveView is the error frame refusing a subscribed view.
func invalidLiveView(code, message string) *LiveError {
	refusal := liveRefusal("", code, message)
	return &refusal
}

// refusedToSight is the error frame refusing viewer a view of kind before the view is read, and nil
// for a view it may follow: a restricted member is refused a kind whose GET route serves no
// restricted member (deliveryLiveClasses.openOnly) in the code and the words that route refuses it
// with (holdToSight), named as /api/v2 names the route, the version that outlives /api/v1.
func refusedToSight(kind string, viewer *model.Viewer) *LiveError {
	route := deliveryLiveKinds[kind].openOnly
	if viewer == nil || !viewer.Restricted || route == "" {
		return nil
	}
	return invalidLiveView(apicode.RestrictedMember.V1Name(), servedToNoRestrictedMember(http.MethodGet+" "+versionPrefix(apiV2)+route))
}

// sighted is spec as its subscriber's viewer sees it. A viewer that does not see every row
// (viewerSeesEveryRow) has the view read under itself, and its sight keys the view
// (deliverySightKey), so subscribers share a view only where they see alike and each is sent only
// what its own sight passes. A viewer that sees every row, a subscription that names none, and a
// kind whose body names no row a viewer could be kept from (deliveryLiveClasses.shared) leave spec
// as every such subscriber shares it, so while no project is private and no member is restricted
// every view is shared, read and answered as it was before any could be.
func (spec deliveryLiveSpec) sighted(viewer *model.Viewer) deliveryLiveSpec {
	if viewer == nil || spec.classes().shared {
		return spec
	}
	if sight := deliverySightKey(*viewer); sight != "" {
		held := *viewer
		spec.viewer, spec.key = &held, spec.key+"|"+sight
	}
	return spec
}

// deliverySightKey is the part of a delivery view's key that its subscriber's sight decides: empty
// for a viewer that sees every row, which every such viewer shares, and otherwise a hash of the
// viewer as every clause binds it (access.VisibilityArgument). The view's read binds the viewer only
// through those clauses and the members of the argument, so two viewers whose arguments are one
// read one answer.
func deliverySightKey(viewer model.Viewer) string {
	if viewerSeesEveryRow(viewer) {
		return ""
	}
	digest := sha256.Sum256(access.VisibilityArgument(viewer))
	return "sight=" + hex.EncodeToString(digest[:])
}

// parseDeliveryWindowView reads a timeline or measures view: its window, and the query the
// matching GET route reads everything but the window from.
func parseDeliveryWindowView(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError {
	if view.At != nil {
		return invalidLiveView("INVALID_FRAME", "a "+view.Kind+" view names a window, not an at")
	}
	if view.Window == nil {
		return invalidLiveView("INVALID_FRAME", "a "+view.Kind+" view names its window")
	}
	spec.query = url.Values{}
	if view.Query != nil {
		query, err := url.ParseQuery(*view.Query)
		if err != nil {
			return invalidLiveView(apicode.InvalidQuery.V1Name(), "query does not parse: "+err.Error())
		}
		spec.query = query
	}
	// The window names from and to; the query is everything else the GET route reads.
	spec.query.Del("from")
	spec.query.Del("to")
	named, refusal := spec.readWindow(view.Window)
	if refusal != nil {
		return refusal
	}
	spec.key = view.Kind + "|" + named + "|" + spec.query.Encode()
	return nil
}

// parsePipelineLiveView reads a pipeline view: it names at most an at, which is the seven days
// ending on that day; with none it is the seven days ending at the present. It reads no window
// and no query, since the Pipeline page follows neither the timeline's window nor its facets.
func parsePipelineLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError {
	if view.Window != nil || view.Query != nil {
		return invalidLiveView("INVALID_FRAME", "a pipeline view names at most an at")
	}
	spec.key = "pipeline|now|"
	if view.At != nil {
		at, err := parseOptionalRFC3339(url.Values{"at": {*view.At}}, "at", time.Time{})
		if err != nil {
			return invalidLiveView(apicode.InvalidQuery.V1Name(), err.Error())
		}
		at = at.UTC()
		spec.at = &at
		spec.key = "pipeline|" + at.Format(time.RFC3339Nano) + "|"
	}
	return nil
}

// parseLegionLiveView reads a legion view: it names the project whose board it shows and nothing
// else, since the board has no window and the project is all GET
// /api/v1/projects/{key}/legion/board and GET /api/v2/projects/{key}/legion/board read.
func parseLegionLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError {
	if view.Window != nil || view.At != nil || view.Query != nil {
		return invalidLiveView("INVALID_FRAME", "a legion view names a project, not a window, an at or a query")
	}
	if view.Project == nil {
		return invalidLiveView("INVALID_FRAME", "a legion view names its project")
	}
	project := strings.TrimSpace(*view.Project)
	// A badly spelled key is refused with the code and the words the board route answers it with
	// (legionProject), which are every project route's (INVALID_PROJECT, projectKeyProblem), so a
	// person who meets the mistake at either door learns one name for it. A project that does not
	// exist is the read's to refuse, as the route's is (readLegionBoardView, loadProject).
	if !projectKeyPattern.MatchString(project) {
		return invalidLiveView(apicode.InvalidProject.V1Name(), projectKeyProblem("project", project))
	}
	spec.project = project
	spec.key = legionBoardView + "|" + project + "|"
	return nil
}

// parseLegionIssueLiveView reads a legion_issue view: it names the issue whose Legion state it
// shows and nothing else, since that state has no window and the key is all
// GET /api/v1/issues/{key}/legion reads. It is the one kind that reads an `issue` member, which
// the decode holds raw whatever its JSON type (DeliveryLiveView.Issue): it reads it as a string,
// and refuses one that is absent, null, empty or of another type INVALID_FRAME in this kind's own
// words, where every other kind ignores the member (parseDeliveryLiveView). It refuses a project
// itself too: the shared gate lets a project through to every kind that reads a project's daemon,
// this one included, and this view's project is its key's, never one the frame names.
//
// The view's project is the key's prefix before its first "-" (legionProjectOf, the rule
// legionDaemonSessionOf reads a key's project by): no route moves an issue to another project, so
// the prefix is the issue row's project_key, and a read of that project's daemon, or a write of
// its Legion setting, marks the view (dirtyLegionProject). The key is read as the route reads its
// path, unchecked: one Dispatch holds no issue of is the read's to refuse, NOT_FOUND in the
// route's words (readLegionIssueView).
func parseLegionIssueLiveView(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError {
	if view.Project != nil || view.Window != nil || view.At != nil || view.Query != nil {
		return invalidLiveView("INVALID_FRAME", "a legion_issue view names an issue, not a project, a window, an at or a query")
	}
	// A null member decodes as no string, and so as the empty key, which is refused with the rest.
	var issue string
	if len(view.Issue) == 0 || json.Unmarshal(view.Issue, &issue) != nil || issue == "" {
		return invalidLiveView("INVALID_FRAME", "a legion_issue view names its issue, a non-empty string")
	}
	spec.issue = issue
	spec.project = legionProjectOf(spec.issue)
	spec.key = legionIssueView + "|" + spec.issue + "|"
	return nil
}

// readWindow reads a view's window into spec, as the GET routes read from and to, and answers how
// the key names it: a preset by its days, whose end stays at the present, or a custom range by its
// exact ends.
func (spec *deliveryLiveSpec) readWindow(window *DeliveryLiveWindow) (string, *LiveError) {
	refuse := func(code, message string) (string, *LiveError) {
		refusal := liveRefusal("", code, message)
		return "", &refusal
	}
	switch {
	case window.Preset != nil && window.From == nil && window.To == nil:
		if !slices.Contains(deliveryLivePresets, *window.Preset) {
			return refuse("INVALID_FRAME", "window.preset must be 7, 14, 28 or 84")
		}
		spec.preset = *window.Preset
		return "preset:" + strconv.Itoa(spec.preset), nil
	case window.Preset == nil && window.From != nil && window.To != nil:
		from, to, err := parseDeliveryWindow(url.Values{"from": {*window.From}, "to": {*window.To}})
		if err != nil {
			return refuse(apicode.InvalidQuery.V1Name(), err.Error())
		}
		spec.from, spec.to = from.UTC(), to.UTC()
		return spec.from.Format(time.RFC3339Nano) + "," + spec.to.Format(time.RFC3339Nano), nil
	default:
		return refuse("INVALID_FRAME", "a window is a preset or a from and to")
	}
}
