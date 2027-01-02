package agentrun

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A message with this in its key says that a launch waits for the agent. The issue, the attempt and the number of
// the launch follow.
const waitingKey = "legion-task-waiting/"

// The ID of a question begins with this.
const questionKey = "task-open/"

const startQuestion = "/start"

const acceptanceRole = "acceptance"

var errUnread = errors.New("a saved request cannot be read now")

func waitingLaunch(m acphub.Message) (journal.Launch, bool) {
	_, rest, found := strings.Cut(m.Key, waitingKey)
	parts := strings.Split(rest, "/")
	if !found || m.Actor != legionacp.ActorLegion || len(parts) < 3 {
		return journal.Launch{}, false
	}
	number, err := strconv.ParseUint(parts[2], 10, 64)
	return journal.Launch{Issue: parts[0], Attempt: parts[1], Number: number}, err == nil && parts[1] != "" && number > 0
}

// hears keeps the newest launch of each attempt: an earlier one of the same attempt is over.
func (r *runner) hears(m acphub.Message) {
	if launch, waits := waitingLaunch(m); waits {
		r.waitsFor(launch)
	}
}

func (r *runner) waitsFor(launch journal.Launch) {
	if r.over(launch) {
		return
	}
	if at := slices.IndexFunc(r.waiting, func(known journal.Launch) bool { return known.Attempt == launch.Attempt }); at >= 0 {
		launch.Role = cmp.Or(launch.Role, r.waiting[at].Role)
		r.waiting = slices.Delete(r.waiting, at, at+1)
	}
	r.waiting = append(r.waiting, launch)
	r.newest[launch.Attempt] = launch.Number
}

func (r *runner) over(launch journal.Launch) bool { return launch.Number < r.newest[launch.Attempt] }

func (r *runner) taskState() (launcherwire.TaskState, error) {
	data, err := readSaved(r.settings.Saved, launcherwire.TaskFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return launcherwire.DecodeTaskState(data)
}

// taskLaunch gives the launch that the file names, and whether the agent still has it.
func taskLaunch(state launcherwire.TaskState) (launch journal.Launch, started bool) {
	switch task := state.(type) {
	case launcherwire.TaskStarted:
		return journal.Launch{Issue: task.Issue, Task: task.TaskKey, Role: task.Role, Attempt: task.Attempt, Number: task.Launch, BindingID: task.BindingID}, true
	case launcherwire.TaskFailed:
		return journal.Launch{Issue: task.Issue, Task: task.TaskKey, Attempt: task.Attempt, Number: task.Launch, BindingID: task.BindingID}, false
	}
	return journal.Launch{}, false
}

// judge adds to the end of a turn what the agent worked on, and the launch of which it said nothing although the
// launcher had asked it. It gives the question to ask now, or nil, and the launches that still wait for the agent. A
// question that still waits for its turn stands until the agent ends a turn by itself, and then goes with that turn's
// verdict. An error says that a file is out of reach now, so the turn is to be judged later.
func (r *runner) judge(t *turn, ending *journal.Ending) (question *item, waiting []journal.Launch, err error) {
	requests, all := r.savedRequests()
	state, err := r.taskState()
	if OutOfReach(err) || !all {
		return nil, nil, fmt.Errorf("the requests and the task of the agent are out of reach: %w", cmp.Or(err, errUnread))
	}
	saved := slices.DeleteFunc(slices.Clone(requests), func(request savedRequest) bool {
		return !slices.Contains(t.keys, request.key) || r.journal.Given(request.key)
	})
	task, started := taskLaunch(state)
	ending.Launches = launches(saved, task)
	if last, _ := r.journal.LastEnd(); slices.ContainsFunc(r.items, r.asksLater) && !r.reported() {
		ending.Question, ending.About = last.Question, last.About
	}
	if err != nil {
		r.log.Error("nobody knows which task the agent has", "file", launcherwire.TaskFile, "error", err)
		return nil, r.waiting, nil
	}
	said := func(launch journal.Launch) bool { return said(launch, requests) }
	waiting = slices.DeleteFunc(slices.Clone(r.waiting), func(launch journal.Launch) bool {
		return launch.Attempt == task.Attempt && launch.Number <= task.Number || said(launch)
	})
	waits := func(request savedRequest) bool { return waitFor(task, request) && request.over == "" }
	if !r.endsItself(t, *ending, requests) {
		return nil, waiting, nil
	}
	ending.Question, ending.About = "", journal.Launch{}
	if started && slices.ContainsFunc(saved, waits) {
		return nil, waiting, nil
	}
	open, text, starts, done := r.left, startPrompt, true, said(r.left) || r.over(r.left)
	if done {
		open = journal.Launch{}
	}
	next := slices.IndexFunc(waiting, r.asksAbout)
	switch {
	case started && !said(task) && !r.over(task):
		open, text, starts = task, silentPrompt(task, r.running, r.hearsSilence()), false
	case next >= 0:
		open = waiting[next]
	case started, state == nil && (!r.anew || done), state != nil && task.Attempt != "":
		return nil, waiting, nil
	}
	if !r.asksAbout(open) {
		return nil, waiting, nil
	}
	id := r.questionID(t, open, requests)
	if starts && r.architect() && r.unasked(id) {
		id += startQuestion
	}
	question = &item{id: id, blocks: []acp.ContentBlock{acp.TextBlock(text)}}
	if r.unasked(question.id) {
		ending.Question, ending.About = question.id, open
		return question, waiting, nil
	}
	if open.Attempt != "" || t.message == question.id {
		ending.Silent = &open
	}
	return nil, slices.DeleteFunc(waiting, func(launch journal.Launch) bool { return same(launch, open) }), nil
}

func (r *runner) architect() bool { return r.settings.Agent.Role == string(claim.RoleArchitect) }

func (r *runner) asksAbout(launch journal.Launch) bool {
	return !r.architect() || launch.Role == acceptanceRole || launch.Role == string(claim.RoleRetro)
}

func (r *runner) hearsSilence() string {
	if r.architect() {
		return "the project's controller"
	}
	return "your architect"
}

func (r *runner) unasked(question string) bool {
	asked := r.journal.Message(question)
	return asked.State == journal.MessageUnknown && asked.Turn == ""
}

func (r *runner) asksLater(it *item) bool {
	return strings.HasPrefix(it.id, questionKey) && r.unasked(it.id)
}

// reported says that the worker has saved the report that the waiting question asks for.
func (r *runner) reported() bool {
	last, _ := r.journal.LastEnd()
	requests, _ := r.savedRequests()
	return said(last.About, requests)
}

// said says that the agent reported what came of the launch, and that Dispatch did not refuse the report.
func said(launch journal.Launch, requests []savedRequest) bool {
	return slices.ContainsFunc(requests, func(request savedRequest) bool {
		return request.report() && request.of(launch) && !request.refused && (request.answered || !request.earlier)
	})
}

func same(a, b journal.Launch) bool { return a.Attempt == b.Attempt && a.Number == b.Number }

// questionID is another one after each wait that the agent declared for the launch and that Dispatch did not refuse. So
// the agent is asked again only after a new wait. A wait that it was asked about counts also when the refusal came later.
func (r *runner) questionID(t *turn, open journal.Launch, requests []savedRequest) string {
	switch {
	case open.Attempt == "" && strings.HasPrefix(t.message, questionKey):
		return t.message
	case open.Attempt == "":
		return questionKey + r.settings.Run
	}
	id := fmt.Sprintf("%s%s/%d", questionKey, open.Attempt, open.Number)
	for _, request := range slices.Backward(requests) {
		after := id + "/" + request.key
		if waitFor(open, request) || !r.unasked(after) {
			return after
		}
	}
	return id
}

func launches(saved []savedRequest, task journal.Launch) (worked []journal.Launch) {
	if task.BindingID != "" {
		worked = append(worked, task)
	}
	for _, request := range saved {
		report, is := request.request.(launcherwire.SavedReport)
		launch := journal.Launch{Issue: report.Issue, Attempt: report.Attempt, Number: report.Launch, BindingID: report.BindingID}
		if is && !slices.ContainsFunc(worked, func(known journal.Launch) bool { return same(known, launch) }) {
			worked = append(worked, launch)
		}
	}
	return worked
}

// waitFor says that the request declares a wait for the launch, and that Dispatch did not refuse it.
func waitFor(launch journal.Launch, request savedRequest) bool {
	return request.wait() && request.of(launch) && !request.refused
}

// endsItself says that an agent of an issue ended this turn of itself, and that nothing else starts its next one.
func (r *runner) endsItself(t *turn, ending journal.Ending, requests []savedRequest) bool {
	open, _ := r.journal.OpenTurn()
	_, owes := r.journal.Owed()
	switch {
	case r.settings.Agent.Issue == "":
		return false
	case ending.Reason != launcherwire.EndReasonCompleted, t.reason == acp.StopReasonRefusal, t.stopped, !t.asked:
		// A turn that asked the model nothing, such as a command that the program answers itself, is no work of the agent.
		return false
	case t.kind == journal.KindCompact, t.kind == journal.KindProgram && owes:
		return false
	case r.session == nil, len(r.queue) > 0, t.busy, len(open.Busy) > 0:
		return false
	case slices.ContainsFunc(r.running, func(job journal.Held) bool { return job.State != journal.HeldRuns }):
		return false
	case slices.ContainsFunc(refusals(requests), func(request savedRequest) bool {
		return refusalMessage(request.key) != t.message && r.tells(request)
	}):
		return false
	}
	return !slices.ContainsFunc(r.items, func(it *item) bool {
		return !it.quiet && !it.told && !it.sought && it.id != t.message && !r.asksLater(it)
	})
}

// askQuestion starts the turn of the question right after the turn that ended, so nothing comes between them. When that
// fails, or turn admission is closed, insert starts it.
func (r *runner) askQuestion(question *item) {
	r.items = append(r.items, question)
	if err := r.begin(journal.KindWork, question.id, question.blocks); err != nil && !errors.Is(err, ErrAdmissionClosed) {
		r.log.Error("the question about a task that the agent left open did not start", "message", question.id, "error", err)
	}
}
