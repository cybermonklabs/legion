package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
)

const goingConversations = "/api/v2/going-conversations"

func (w commandWitness) parkProposal(t *testing.T, words string, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	return w.parkProposalOf(t, goingRunInput{Words: words,
		Context: &goingContextInput{Path: "/issues/" + commandWitnessProject + "-1", Project: commandWitnessProject}}, changes...)
}

func (w commandWitness) parkProposalOf(t *testing.T, input goingRunInput, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	words := input.Words
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, request := e4Lease(t, w.server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("store the proposal: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: request.LeaseToken, State: agentwire.StateWaiting}); err != nil {
		t.Fatalf("park the run for review: %v", err)
	}
	return id, client
}

func listGoingConversations(t *testing.T, handler http.Handler, query string) page[goingConversation] {
	t.Helper()
	res := dispatchRequest(t, handler, http.MethodGet, goingConversations+query, nil, "")
	requireCommandStatus(t, "GET "+goingConversations, res, http.StatusOK)
	return decodeBody[page[goingConversation]](t, res)
}

func readGoingConversation(t *testing.T, handler http.Handler, id string) goingConversationRead {
	t.Helper()
	res := dispatchRequest(t, handler, http.MethodGet, goingConversations+"/"+id, nil, "")
	requireCommandStatus(t, "GET "+goingConversations+"/{id}", res, http.StatusOK)
	return decodeBody[goingConversationRead](t, res)
}

func TestCommandBarConversationsAnswerOnlyTheirPerson(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Dock timetable")
	id, client := w.parkProposal(t, "Rename the dock timetable\nIt is published now.", e4Rename(t, issue, "Published timetable"))

	listed := listGoingConversations(t, w.alice, "")
	if listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("alice's conversations = %+v; want her one", listed)
	}
	waiting := listed.Items[0]
	if waiting.ID != id || waiting.Title != "Rename the dock timetable" || waiting.State != "waiting" || waiting.Latest != id ||
		waiting.TurnCount != 1 || waiting.Context == nil || waiting.Context.Project != commandWitnessProject ||
		waiting.Plan == nil || waiting.Plan.Changes != 1 || waiting.Plan.Waiting != 1 || waiting.Plan.State != "waiting" ||
		!waiting.KeptUntil.Equal(waiting.At.Add(7*24*time.Hour)) {
		t.Fatalf("the waiting conversation = %+v", waiting)
	}
	read := readGoingConversation(t, w.alice, id)
	if len(read.Turns) != 1 || read.Turns[0].Plan == nil || len(read.Turns[0].Plan.Rows) != 1 || read.Turns[0].Undoable ||
		read.Turns[0].Context == nil || read.Turns[0].Words != "Rename the dock timetable\nIt is published now." {
		t.Fatalf("the waiting conversation's turns = %+v", read.Turns)
	}

	if theirs := listGoingConversations(t, w.bob, ""); theirs.Total != 0 || len(theirs.Items) != 0 {
		t.Fatalf("bob lists alice's conversations: %+v", theirs)
	}
	requireCommandStatus(t, "bob reads alice's conversation",
		dispatchRequest(t, w.bob, http.MethodGet, goingConversations+"/"+id, nil, ""), http.StatusNotFound)

	plan := w.readPlan(t, commandBarRuns+"/"+id)
	requireCommandStatus(t, "approve", w.review(t, commandBarRuns+"/"+id, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, id, []int{0})
	read = readGoingConversation(t, w.alice, id)
	if read.State != "done" || read.Plan == nil || read.Plan.State != "done" || !read.Turns[0].Undoable ||
		read.Turns[0].Plan.Rows[0].State != "done" || len(read.Turns[0].Steps) == 0 || len(read.Turns[0].Frames) == 0 {
		t.Fatalf("the done conversation = %+v", read)
	}
	for _, frame := range read.Turns[0].Frames {
		if !json.Valid(frame.Data) {
			t.Fatalf("frame %d is not JSON: %s", frame.Sequence, frame.Data)
		}
	}

	followed := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "Now close it", Continues: id}, "")
	requireCommandStatus(t, "follow up", followed, http.StatusCreated)
	followUp := decodeBody[struct{ ID string }](t, followed).ID
	other := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "What is open on the ferry?"}, "")
	requireCommandStatus(t, "start another conversation", other, http.StatusCreated)
	second := decodeBody[struct{ ID string }](t, other).ID
	if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set created_at = created_at - interval '1 minute' where id = $1`, second); err != nil {
		t.Fatal(err)
	}
	listed = listGoingConversations(t, w.alice, "")
	if listed.Total != 2 || listed.Items[0].ID != id || listed.Items[0].Latest != followUp || listed.Items[0].TurnCount != 2 ||
		listed.Items[0].State != "working" || listed.Items[1].ID != second {
		t.Fatalf("alice's conversations after a follow-up = %+v; want the followed one first, working", listed)
	}
	if paged := listGoingConversations(t, w.alice, "?limit=1&offset=1"); paged.Total != 2 || len(paged.Items) != 1 || paged.Items[0].ID != second {
		t.Fatalf("the second page = %+v", paged)
	}
	res := dispatchRequest(t, w.alice, http.MethodGet, goingConversations+"/"+followUp, nil, "")
	requireCommandStatus(t, "read a later run's ID as a conversation", res, http.StatusNotFound)
}

func TestACommandBarConversationAndItsUndoLastSevenDaysFromItsLastTurn(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Crew rota")
	id, client := w.parkProposal(t, "Rename the crew rota", e4Rename(t, issue, "Summer rota"))
	plan := w.readPlan(t, commandBarRuns+"/"+id)
	requireCommandStatus(t, "approve", w.review(t, commandBarRuns+"/"+id, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, id, []int{0})
	age := func(created, finished string) {
		t.Helper()
		if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set created_at = now() - $2::interval,
			finished_at = now() - $3::interval where id = $1`, id, created, finished); err != nil {
			t.Fatal(err)
		}
	}

	age("8 days", "6 days")
	if listed := listGoingConversations(t, w.alice, ""); listed.Total != 1 {
		t.Fatalf("a conversation whose result was saved six days ago is not listed: %+v", listed)
	}
	if read := readGoingConversation(t, w.alice, id); !read.Turns[0].Undoable {
		t.Fatalf("Undo is not offered six days after the last turn: %+v", read.Turns[0])
	}

	age("9 days", "7 days 1 minute")
	if listed := listGoingConversations(t, w.alice, ""); listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("an expired conversation is listed: %+v", listed)
	}
	requireCommandStatus(t, "read an expired conversation",
		dispatchRequest(t, w.alice, http.MethodGet, goingConversations+"/"+id, nil, ""), http.StatusNotFound)
	requireCommandStatus(t, "undo an expired conversation", reverseCommand(w.alice, commandBarRuns+"/"+id), http.StatusNotFound)
	e4IssueTitle(t, w.alice, issue, "", "Summer rota")
}

func TestAFollowUpKeepsTheEarlierTurnsWithTheirPlanAndTheirUndo(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Harbour rota")
	first, client := w.parkProposal(t, "Rename the harbour rota\nIt is the summer one now.",
		e4Rename(t, issue, "Summer harbour rota"))
	plan := w.readPlan(t, commandBarRuns+"/"+first)
	requireCommandStatus(t, "approve the first turn",
		w.review(t, commandBarRuns+"/"+first, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, first, []int{0})

	second, _ := w.parkProposalOf(t, goingRunInput{Words: "Now call it the autumn one", Continues: first,
		Context: &goingContextInput{Path: "/issues/" + issue, Project: commandWitnessProject}},
		e4Rename(t, issue, "Autumn harbour rota"))

	read := readGoingConversation(t, w.alice, first)
	if read.ID != first || read.TurnCount != 2 || read.Latest != second || len(read.Turns) != 2 {
		t.Fatalf("the conversation after a follow-up = %+v with %d turns", read.goingConversation, len(read.Turns))
	}
	if read.Turns[0].ID != first || read.Turns[1].ID != second {
		t.Fatalf("the turns are %s then %s; want the oldest, %s, first", read.Turns[0].ID, read.Turns[1].ID, first)
	}
	earlier := read.Turns[0]
	if earlier.Words != "Rename the harbour rota\nIt is the summer one now." || earlier.State != "done" ||
		earlier.Plan == nil || len(earlier.Plan.Rows) != 1 || earlier.Plan.Rows[0].State != "done" || !earlier.Undoable {
		t.Fatalf("the earlier turn lost its words, its plan or its Undo: %+v", earlier)
	}
	if later := read.Turns[1]; later.Words != "Now call it the autumn one" || later.State != "waiting" ||
		later.Plan == nil || len(later.Plan.Rows) != 1 || later.Undoable {
		t.Fatalf("the follow-up turn = %+v", later)
	}
	if read.Title != "Rename the harbour rota" || read.LatestTitle != "Now call it the autumn one" {
		t.Fatalf("the conversation is named %q with the newest words %q", read.Title, read.LatestTitle)
	}

	requireCommandStatus(t, "undo the earlier turn from History",
		reverseCommand(w.alice, commandBarRuns+"/"+first), http.StatusOK)
	e4IssueTitle(t, w.alice, issue, "", "Harbour rota")
	undone := readGoingConversation(t, w.alice, first)
	if len(undone.Turns) != 2 || undone.Turns[0].ID != first || undone.Turns[1].ID != second {
		t.Fatalf("Undo of the earlier turn lost a turn of its conversation: %+v", undone.Turns)
	}
	if undone.Turns[0].Undoable || undone.Turns[0].Plan == nil || len(undone.Turns[0].Plan.Rows) != 1 {
		t.Fatalf("the undone turn is offered Undo again, or lost its plan: %+v", undone.Turns[0])
	}
}
