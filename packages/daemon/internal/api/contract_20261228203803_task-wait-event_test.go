package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: taskWaitEventContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/wait":      reflect.TypeFor[WaitRequest](),
			"POST /legion/v1/claims/wait-news": reflect.TypeFor[WaitNewsRequest](),
		},
		states: func(*testing.T) []State {
			workflow, check := taskWaitEventContractView(), taskWaitCheckContractView()
			return []State{{
				Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1,
					FirstBootAt: workflow.DeclaredAt, StartedAt: workflow.DeclaredAt},
				Issues: map[string]Issue{
					workflow.Issue: {Key: workflow.Issue, Tree: workflow.Issue, Generation: workflow.Generation,
						Phase: phase.Testing, Status: "testing", Waits: []*WaitView{workflow, check}},
				},
			}}
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			workflow, check := taskWaitEventContractView(), taskWaitCheckContractView()
			return map[AnswerID]answerFixture{
				AnswerWait: {roots: typesOf(WaitResponse{}), bodies: []any{
					WaitResponse{Wait: workflow}, WaitResponse{Wait: check},
				}},
				AnswerOwed: {roots: typesOf(OwedResponse{}), bodies: []any{
					OwedResponse{Owes: true, Work: "task checks of LEGION-208", Wait: workflow},
					OwedResponse{Owes: true, Work: "task verify of LEGION-208", Wait: check},
				}},
			}
		},
	})
}

func taskWaitEventContractView() *WaitView {
	wait := waitContractView()
	wait.Kind = "task"
	wait.Task = "checks"
	wait.TaskAttempt = "209db86a-35ed-4f17-a283-25dc38cccd76"
	wait.TaskLaunch = 2
	wait.WakeOn = &report.TaskWaitSignal{
		Topic: "notifications.github.acme.widgets.workflow.ci_yaml.completed", RunID: 18, RunAttempt: 2,
	}
	return wait
}

func taskWaitCheckContractView() *WaitView {
	wait := taskWaitEventContractView()
	wait.ID, wait.Task, wait.TaskAttempt = "wait-b", "verify", "aeed1edd-0d50-418b-b07c-ac3761e41fe3"
	wait.WakeOn = &report.TaskWaitSignal{
		Topic: "notifications.github.acme.widgets.checks", SHA: "8f0ecfb8a1ee42b3e6378561532842befd2946a3",
	}
	return wait
}

func TestNativeTaskWaitAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "task-wait.json", WaitResponse{Wait: taskWaitEventContractView()})
}
