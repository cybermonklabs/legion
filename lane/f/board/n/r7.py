import sys,re; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,H
E='packages/envoy/'
C=E+'internal/dispatch/api/core/'
res(C+'BUILD.bazel',['        "large_bodies.go",\n'])
f=C+'bridge_delivery_testhooks.go'; res(f,['']); 
put(f,'''type DeliveryViewFieldsForTest struct {
	Issues map[string]struct{}
	Spec   deliveryLiveSpec
}

func DeliveryViewIssuesForTest(v *deliveryView) map[string]struct{} { return v.issues }

var DeliveryViewTouchedByForTest = (*deliveryView).touchedBy

''','')
put(f,'''func NewDeliveryViewForTest(f DeliveryViewFieldsForTest) *deliveryView {
	return &deliveryView{issues: f.Issues, spec: f.Spec}
}

''','')
s=rd(f); wr(f,s.replace('\n\n\n','\n\n'))
f=C+'bridge_legion_testhooks.go'; res(f,['']); s=rd(f); wr(f,s.replace('\n\n\n','\n\n'))
f=C+'bridge_shared_testhooks.go'; res(f,['','type LegionIssueReadForTest = legionIssueRead\n\n']); s=rd(f); wr(f,s.replace('\n\n\n','\n\n'))
res(C+'server.go',['''	// reader of those records counts them on. Nil, which every deployment leaves it, is
'''])
f=E+'internal/dispatch/api/access/live_subscriptions.go'; res(f,[''])
put(f,'	case "timeline", "measures", "pipeline":\n','	case "timeline", "measures", "pipeline", "legion":\n')
res(E+'dispatchwire/live/frames.go',['''// DeliveryLiveView is one view a page shows of what Dispatch recorded of Legion. A legion_issue view
// names its Issue and nothing else, which is all GET /api/v1/issues/{key}/legion reads. No view names
// a Project: a view that carries one is refused.
'''])
res(E+'dispatchwire/live_error.go',['''// (one issue's NOT_FOUND), the socket's own (INVALID_FRAME, UNKNOWN_VIEW, TOO_MANY_SUBSCRIPTIONS) or
// an agent view's (OAUTH_SCOPE_REQUIRED, SESSION_ID_INPUT, STREAM_UNAVAILABLE). Sub names the
// subscription it refuses, and is empty for a frame Dispatch
'''])
f=C+'live_frames.go'
put(f,'''const (
	LegionBoardView = "legion"
	legionIssueView = "legion_issue"
)
''','''const legionIssueView = "legion_issue"
''')
put(f,'	"github.com/sjawhar/envoy/internal/dispatch/legion"\n','')
put(f,'''	LegionBoardView: {
		Body: reflect.TypeFor[LegionBoardResponse](),
		whole: map[string][]string{
			"project": nil, "header": nil, "columns": nil, "telemetry": {"window"}, "settings": nil,
		},
		out:   []string{"computed_at"},
		parse: parseLegionLiveView,
		read:  (*DeliveryHub).readLegionBoardView,
	},
''','')
put(f,'''	whole map[string][]string
	out   []string
''','''	whole []string
''')
put(f,'spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any','spec deliveryLiveSpec) (any')
put(f,'''		Body: reflect.TypeFor[LegionIssueResponse](),
		whole: map[string][]string{
			"issue": nil, "project": nil, "configured": nil, "state": nil, "read": nil, "runs_revision": nil,
		},
''','''		Body:  reflect.TypeFor[LegionIssueResponse](),
		whole: []string{"issue", "project", "configured", "state", "read", "runs_revision"},
''')
f=C+'delivery_live_diff.go'
put(f,'''	for name, excluded := range classes.whole {''','''	for _, name := range classes.whole {''')
put(f,'''		rev, err := deliveryLiveRevisionWithout(value, excluded)
		revising += time.Since(started)
		if err != nil {
			return deliveryLiveEncoded{}, revising, fmt.Errorf("delivery live: %s.%s: %w", kind, name, err)
		}
''','''		rev := deliveryLiveRevision(value)
		revising += time.Since(started)
''')
s=rd(f); i=s.index('func deliveryLiveRevisionWithout'); j=s.index('func (e deliveryLiveEncoded) snapshot'); wr(f,s[:i]+s[j:])
