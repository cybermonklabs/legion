package daemon

import (
	"cmp"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestTheReportOfAWakeNamesItsKindAlone(t *testing.T) {
	t.Parallel()
	const marker = "marked-words"
	details := map[string]string{
		pods.WakeChecks:        "head1 failed " + marker + " and the status ci/" + marker,
		pods.WakeFollowedTopic: "notifications.dispatch.document." + marker + ".>",
	}
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), worker)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(worker.Token))

	want := map[string]string{}
	for _, kind := range wakeKindsOfPods(t) {
		detail, reason := cmp.Or(details[kind], marker+" of "+kind), "wake "+kind
		if kind == pods.WakeWaitTime {
			reason = "wait due: next-look"
			run, declared := r.runOf(issue, worker.Token), r.clock.Now().UTC().Add(-time.Minute)
			r.applyFact("api", "wait-declared:next-look", intake.WaitDeclared{Run: run.Ref, Claim: worker.Token, Session: worker.Session,
				ID: "next-look", WaitingOn: detail, At: declared, WakeAt: declared.Add(time.Minute), TakenEntry: run.Entry.Entry})
		} else {
			wake := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1,
				Task: "Go on, because of " + detail, WakeKind: kind, WakeDetail: detail}
			if kind == pods.WakePause {
				wake.Pause = 1
			}
			r.enqueue(issue, wake)
		}
		prompt := sh.prompt()
		if !strings.Contains(prompt.Message, detail) {
			t.Fatalf("the agent was prompted %q for the wake %s, want its task with %q", prompt.Message, kind, detail)
		}
		want[prompt.DeliveryID] = reason
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{})
		sh.send(shimwire.AgentEnd{})
		sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	}

	workerTopic, stateTopic := notify.WorkerTopic(r.project), notify.StateTopic(r.project)
	r.eventually("the reports of each wake's prompt and of its answer, and the end of each queued report", func() bool {
		reports := strings.Join(r.envoy.payloadsOn(workerTopic), "\n")
		for delivery := range want {
			if strings.Count(reports, `"delivery":"`+delivery+`"`) < 2 {
				return false
			}
		}
		return r.count(`select count(*) from outbox where kind = 'worker_event' or kind like 'state%'`) == 0
	})
	got := map[string]string{}
	for _, report := range r.envoy.payloadsOn(workerTopic) {
		var published record.WorkerEvent
		if err := json.Unmarshal([]byte(report), &published); err != nil {
			t.Fatalf("read the worker report %s: %v", report, err)
		}
		for _, event := range published.Events {
			if event.Kind == workerevent.Prompt {
				got[event.Delivery] = event.Reason
			}
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the reported reasons of the prompts are %v, want %v", got, want)
	}
	for _, topic := range []string{workerTopic, stateTopic} {
		reports := r.envoy.payloadsOn(topic)
		if len(reports) == 0 {
			t.Errorf("the daemon published no report on %s, so this check proves nothing", topic)
		}
		for _, report := range reports {
			if strings.Contains(report, marker) {
				t.Errorf("a report on %s holds a wake's detail: %s", topic, report)
			}
		}
	}
}

func wakeKindsOfPods(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "pods", "pods.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("read the kinds of wake that package pods declares: %v", err)
	}
	var kinds []string
	for _, decl := range file.Decls {
		declared, ok := decl.(*ast.GenDecl)
		if !ok || declared.Tok != token.CONST {
			continue
		}
		for _, spec := range declared.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range value.Names {
				if !strings.HasPrefix(name.Name, "Wake") || i >= len(value.Values) {
					continue
				}
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				kind, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatalf("read %s of package pods: %v", name.Name, err)
				}
				kinds = append(kinds, kind)
			}
		}
	}
	for _, known := range []string{pods.WakeDelivery, pods.WakeWaitTime} {
		if !slices.Contains(kinds, known) {
			t.Fatalf("the kinds read from package pods are %v, without %s", kinds, known)
		}
	}
	return kinds
}
