package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type handoffActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type stepHandoff struct {
	ID       string       `json:"id"`
	IssueKey string       `json:"issue_key"`
	Phase    string       `json:"phase"`
	Version  int          `json:"version"`
	Author   handoffActor `json:"author"`
	Body     string       `json:"body"`
}

func TestNoMoveSendsPhaseFinishedAndOwnerStepStartsTheAcceptance(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	// This stand-in supplies the completion facts. Preservation is checked against real Dispatch
	// in TestOwnerStepsLive; the workflow engine itself has no HTTP connection to this server.
	var mu sync.Mutex
	stored := map[string][]stepHandoff{}
	prefix := "/api/v1/issues/" + root.Key + "/handoffs/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, prefix)
		if name == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost && !strings.Contains(name, "/") {
			var input struct {
				Actor handoffActor `json:"actor"`
				Body  string       `json:"body"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Actor.Kind != "session" || input.Actor.ID == "" || !json.Valid([]byte(input.Body)) {
				http.Error(w, "invalid handoff", http.StatusBadRequest)
				return
			}
			records := stored[name]
			handoff := stepHandoff{ID: uuid.NewString(), IssueKey: root.Key, Phase: name, Version: len(records) + 1, Author: input.Actor, Body: input.Body}
			stored[name] = append(records, handoff)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(handoff)
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(name, "/latest") {
			name = strings.TrimSuffix(name, "/latest")
			records := stored[name]
			if len(records) == 0 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(records[len(records)-1])
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	writeHandoff := func(word string) stepHandoff {
		t.Helper()
		body, err := json.Marshal(map[string]any{"actor": handoffActor{Kind: "session", ID: "session-" + word}, "body": `{"summary":"completed"}`})
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.Post(server.URL+prefix+word, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		var written stepHandoff
		if response.StatusCode != http.StatusCreated || json.NewDecoder(response.Body).Decode(&written) != nil {
			t.Fatalf("write %s handoff: %s", word, response.Status)
		}
		read, err := http.Get(server.URL + prefix + word + "/latest")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = read.Body.Close() }()
		var got stepHandoff
		if read.StatusCode != http.StatusOK || json.NewDecoder(read.Body).Decode(&got) != nil || got != written {
			t.Fatalf("read %s handoff = %+v, want %+v", word, got, written)
		}
		return written
	}
	// The stand-in records are read back after the moves. This checks only the stand-in's
	// retention, not the daemon's Dispatch traffic (TestOwnerStepsLive checks real Dispatch).
	writtenByPhase := map[string]stepHandoff{}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	for i, step := range []struct {
		from, to      claim.Role
		word, verdict string
		rejected      bool
	}{
		{claim.RolePlanner, claim.RoleImplementer, "plan", "", false},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleImplementer, "test", "fail", false},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleReviewer, "test", "pass", false},
		{claim.RoleReviewer, claim.RoleImplementer, "review", "", true},
		{claim.RoleImplementer, claim.RoleTester, "implement", "", false},
		{claim.RoleTester, claim.RoleReviewer, "test", "pass", false},
	} {
		handoff := writeHandoff(step.word)
		writtenByPhase[step.word] = handoff
		fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Role: step.from, Claim: wakeTokenOf(t, root.Key, step.from), Summary: "completed", Commit: "head", Verdict: step.verdict, HandoffRecord: handoff.ID, HandoffVersion: handoff.Version}
		if result := applyFacts(t, pool, engine)(fmt.Sprintf("completion-%d", i), fact); result.Refusal != nil {
			t.Fatalf("completion of %s: %+v", step.from, result.Refusal)
		}
		if i == 0 {
			mu.Lock()
			delete(stored, step.word)
			mu.Unlock()
		}
		if step.rejected {
			reviewRequestsChanges(t, pool, engine, root.Key)
		}
		starts := roleStartsOf(t, pool, root.Key, step.to)
		want := fmt.Sprintf("Handoff: %s version %d", step.word, handoff.Version)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, want) {
			t.Fatalf("start of %s = %+v, want %q", step.to, starts, want)
		}
	}
	final := writeHandoff("review")
	writtenByPhase["review"] = final
	fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Role: claim.RoleReviewer, Claim: wakeTokenOf(t, root.Key, claim.RoleReviewer), Summary: "approved", Commit: "head", HandoffRecord: final.ID, HandoffVersion: final.Version}
	if result := applyFacts(t, pool, engine)("final-review", fact); result.Refusal != nil {
		t.Fatalf("review completion: %+v", result.Refusal)
	}
	before := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice)))
	beforeController := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindControllerNotice)))
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer))
	after := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice))
	if len(after)-before != 1 {
		t.Fatalf("the move into accepting wrote %d notices, want one owner-step", len(after)-before)
	}
	if count := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindControllerNotice))); count != beforeController {
		t.Fatalf("the move into accepting wrote %d controller notices", count-beforeController)
	}
	owners := noticesOf(t, pool, root.Key, record.OwnerStepNotice)
	if len(owners) != 1 {
		t.Fatalf("UNKNOWN: acceptance wrote %d owner-step notices, want one", len(owners))
	}
	if owners[0].Role != "acceptance" || owners[0].Phase != phase.Accepting {
		t.Errorf("owner-step = %+v, want the owner's acceptance", owners[0])
	}
	if want := pullRequestLabel + ": " + prName("sjawhar/legion", 42) + " at head"; !strings.Contains(owners[0].Reason, want) {
		t.Errorf("owner-step reason %q does not contain %q", owners[0].Reason, want)
	}
	move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
	retro := stepRootOf(t, pool, "LEGION-209", phase.Retro)
	implementer := wakeTokenOf(t, retro.Key, claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: retro.Key, Role: claim.RoleImplementer, Claim: implementer})
	if got := issueOf(t, pool, engine, retro.Key).Phase; got != phase.Retro {
		t.Fatalf("%s stands in %s, want retro before its implementer's request", retro.Key, got)
	}
	back := intake.BackwardMove{Issue: retro.Key, Generation: retro.Generation, Requester: claim.RoleImplementer,
		By: implementer, To: phase.Implementing, Reason: "the retro found a defect"}
	if result := applyFacts(t, pool, engine)("retro-backward", back); result.Refusal != nil {
		t.Fatalf("the implementer's backward move was refused: %+v", result.Refusal)
	}
	if got := issueOf(t, pool, engine, retro.Key).Phase; got != phase.Implementing {
		t.Fatalf("%s stands in %s after the backward move, want implementing", retro.Key, got)
	}
	starts := roleStartsOf(t, pool, retro.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].Phase != phase.Implementing || !strings.Contains(starts[0].Task, back.Reason) {
		t.Fatalf("the backward move's implementer starts = %+v, want one for implementing with the reason", starts)
	}
	for _, key := range []string{root.Key, retro.Key} {
		if got := noticesOf(t, pool, key, "phase-finished"); len(got) != 0 {
			t.Errorf("%s's moves wrote phase-finished notices: %+v", key, got)
		}
	}
	for _, word := range []string{"plan", "implement", "test", "review"} {
		response, err := http.Get(server.URL + prefix + word + "/latest")
		if err != nil {
			t.Fatalf("read the stand-in's %s handoff after the walk: %v", word, err)
		}
		var got stepHandoff
		decodeErr := json.NewDecoder(response.Body).Decode(&got)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || decodeErr != nil || got != writtenByPhase[word] {
			t.Fatalf("the stand-in's %s handoff after the walk = %+v, %s, %v; want %+v",
				word, got, response.Status, decodeErr, writtenByPhase[word])
		}
	}
}
