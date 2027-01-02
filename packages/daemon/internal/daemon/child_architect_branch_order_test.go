package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	gh := newBranchGitHub(t, nil, branchExists)
	rig.runner.githubAPI = gh.url
	admitChildBeforeTheTreeStops(rig)
	wantFirstStartHeldByLinger(rig)
	if architectStartAttempts(rig) == 0 {
		t.Fatal("the outbox did not try the child's architect start while the tree was stopped")
	}
	if launches := launchesSince(rig.rt, token, 0); len(launches) != 0 {
		t.Fatalf("the held first start launched the child's architect %+v, want nothing launched while the root's stop holds the child", launches)
	}
	called := len(rig.rt.Calls())
	reopenTheRoot(rig, token)
	resumeTheChild(rig)
	wantAdmittedChild(rig)
	wantSlot(rig, doorChild, true)
	todo := wantTheCommittedReadmission(rig)
	if launches, shown := launchesSince(rig.rt, token, called), rig.board.statusOf(doorChild); len(launches) != 0 || shown != "todo" {
		t.Fatalf("before the outbox ran after the person's todo at %d, the child's architect had the launches %+v and Dispatch showed the child %s; want no launch and the person's todo",
			todo, launches, shown)
	}
	wantOneStartOfTheChildsRun(rig)
	wantTheStartOfTheReadmission(rig, todo)
	wantTheWaitingStartToAct(rig, token, called)
	if !slices.ContainsFunc(rig.board.decoded(doorChild), func(event childArchitectBoardEvent) bool {
		return event.Seq > todo && event.Actor.Kind == "session" && event.Actor.ID == dispatch.DaemonSession(doorChild) && event.Payload.Status == "in_progress"
	}) {
		t.Fatalf("Dispatch holds no admission of the child written after the person's todo at %d: %+v", todo, rig.board.decoded(doorChild))
	}

	if got := gh.created(); len(got) != 0 {
		t.Fatalf("GitHub saw ref creation requests %+v, want none during re-admission", got)
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.refReads != 0 {
		t.Fatalf("GitHub saw %d ref reads, want none during re-admission", gh.refReads)
	}
}

func wantTheCommittedReadmission(rig *childArchitectRig) int64 {
	rig.t.Helper()
	var todo int64
	for _, event := range rig.board.decoded(doorChild) {
		if event.Type == "issue.updated" && event.Payload.Status == "todo" && event.Actor.Kind == "user" && event.Actor.ID == "a-person" {
			todo = max(todo, event.Seq)
		}
	}
	child := readIssue(rig.t, rig.pool, doorChild)
	if todo == 0 || child.ReadmittedSeq != todo || child.ReadmittedGeneration != child.Generation || child.LastDispatchSeq < todo {
		rig.t.Fatalf("after the person's todo at %d in Dispatch the child stands at generation %d, re-admitted in generation %d at %d, cursor %d; want its generation re-admitted on that todo",
			todo, child.Generation, child.ReadmittedGeneration, child.ReadmittedSeq, child.LastDispatchSeq)
	}
	return todo
}

func wantTheStartOfTheReadmission(rig *childArchitectRig, todo int64) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	want := record.Readmission{Issue: doorChild, Seq: todo}
	for _, start := range roleStartRows(rig.t, rig.pool, doorChild, claim.RoleArchitect) {
		if start.request.Generation == child.Generation && (start.request.Readmission == nil || *start.request.Readmission != want) {
			rig.t.Fatalf("the start of the child's architect at its generation %d names the re-admission %+v, want %+v", child.Generation, start.request.Readmission, want)
		}
	}
}
