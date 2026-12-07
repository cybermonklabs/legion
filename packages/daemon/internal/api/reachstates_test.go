package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// What the two recoveries reach, checked against the predicates that decide it rather than
// against a copy of the sentences. The other two ways this package pins a refusal are each
// blind to half of that: a want constant copied off a route by hand sees a sentence change and
// not a sentence that was never true (wantFreshSessionReaches), and an expectation composed
// from the very constants the route splices sees neither, which is how 377 cases asserted a
// broken sentence against itself (heldSuspensionRefusal, round 25's controllerKeeperName).
// Both faults the suite shipped were of this kind: a reach clause short by `registered`, and a
// clause spliced mid-sentence.
//
// So nothing here is copied from a route. The states are the supervise package's own list
// (supervise.States), the words for them are built from agentRunning, startsAgain and the
// machine's own onCompact rows (supervise.TakesCompaction), and the refusals are held to those
// words.

// statesTaken is every state a predicate admits, in the order the states are declared, which
// is the order a refusal spells them in.
func statesTaken(all []supervise.ClaimState, takes func(supervise.ClaimState) bool) []supervise.ClaimState {
	var taken []supervise.ClaimState
	for _, state := range all {
		if takes(state) {
			taken = append(taken, state)
		}
	}
	return taken
}

// stateWords is a set of states in the words a refusal gives them: the words `legion claims
// list` prints, joined as "a, b or c".
func stateWords(states []supervise.ClaimState) string {
	words := make([]string, 0, len(states))
	for _, state := range states {
		words = append(words, string(state))
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// statesNamed is every state the text spells as a word of its own, in the order the states are
// declared. The match is on word boundaries, so "already" names no state.
func statesNamed(text string, all []supervise.ClaimState) []supervise.ClaimState {
	var named []supervise.ClaimState
	for _, state := range all {
		if regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(string(state)) + `(\W|$)`).MatchString(text) {
			named = append(named, state)
		}
	}
	return named
}

// sentenceNaming is the one sentence of a refusal that names the needle, which is how the
// clause under test is found without reading the rest of the wording.
func sentenceNaming(t *testing.T, refusal, needle string) string {
	t.Helper()
	var found []string
	for _, sentence := range strings.Split(refusal, ". ") {
		if strings.Contains(sentence, needle) {
			found = append(found, sentence)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sentences of %q name %q, want exactly one", len(found), refusal, needle)
	}
	return found[0]
}

// reachDoor is one of the two recoveries as the sentences are checked against it: the words it
// writes, and the predicates that decide what it reaches. live is the agent it acts on where
// one runs — three states for the fresh session, which suspends a registered agent too, and
// the machine's own two for the compaction, which has no session to ask until the agent is
// ready (agentRunning, supervise.TakesCompaction). stopped is the claim it starts where no
// process runs, which only the fresh session reaches (startsAgain). overADeadProcess is the
// state a door reaches by reading the claim's process at the request rather than from the
// record alone: a claim stored working that no process stands behind, which the fresh session
// suspends where the request arrives and starts again, and which the compaction refuses, since
// it has no agent to ask for a compaction at all.
type reachDoor struct {
	op               agentAction
	live             func(supervise.ClaimState) bool
	stopped          func(supervise.ClaimState) bool
	overADeadProcess func(supervise.ClaimState) bool
}

func reachDoors() []reachDoor {
	return []reachDoor{
		{op: freshSessionOp, live: agentRunning, stopped: startsAgain, overADeadProcess: storedWorking},
		{op: compactOp, live: supervise.TakesCompaction},
	}
}

// reaches is every state a door reaches: an agent that runs, a stopped claim it starts, and one
// stored working whose process it reads and finds gone.
func (d reachDoor) reaches(state supervise.ClaimState) bool {
	return d.live(state) || (d.stopped != nil && d.stopped(state)) ||
		(d.overADeadProcess != nil && d.overADeadProcess(state))
}

// Each door's words for the states it reaches are the states its own predicates admit, over
// every state a claim can be in: the sentence every refusal that ends in askAgainLater carries
// (agentAction.reaches), and the live half the held suspension's refusal writes its own
// sentence around (agentAction.liveStates). A door that named the other door's set, or a set
// that had gone stale against the predicate, fails here whatever the surrounding wording is.
func TestEachDoorNamesTheStatesItsOwnPredicatesReach(t *testing.T) {
	all := supervise.States()
	for _, door := range reachDoors() {
		t.Run(door.op.name, func(t *testing.T) {
			live := statesTaken(all, door.live)
			if door.op.liveStates != stateWords(live) {
				t.Errorf("liveStates = %q, want %q, the states %s reaches while an agent runs",
					door.op.liveStates, stateWords(live), door.op.name)
			}
			if clause := "an agent that is " + stateWords(live); !strings.Contains(door.op.reaches, clause) {
				t.Errorf("reaches = %q, want it to carry %q", door.op.reaches, clause)
			}
			if door.stopped != nil {
				if clause := "one that is " + stateWords(statesTaken(all, door.stopped)); !strings.Contains(door.op.reaches, clause) {
					t.Errorf("reaches = %q, want it to carry %q", door.op.reaches, clause)
				}
			}
			want := statesTaken(all, door.reaches)
			if named := statesNamed(door.op.reaches, all); !slices.Equal(named, want) {
				t.Errorf("reaches names %v, want %v: %q", named, want, door.op.reaches)
			}
		})
	}
}

// The refusal of a claim a suspension is held over names the asking door's own live states,
// over every state the hold can find the claim in. The fresh session's are three and the
// compaction's two, so one sentence shared by both doors is short by `registered` at one of
// them, which is the fault this test exists to catch (refuseHeldSuspension). The states are
// read off the rendered sentence by clause, so the check holds whatever the wording around
// them is, and the code each state takes is asserted with them, since the sentence changed and
// the code did not.
func TestTheHeldSuspensionRefusalNamesEachDoorsOwnLiveStates(t *testing.T) {
	all := supervise.States()
	stopped := statesTaken(all, startsAgain)
	for _, door := range reachDoors() {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleController} {
			// The fresh session refuses the project's own controller at its door, so no
			// controller claim ever reads its held-suspension refusal (freshSession's
			// NOT_THE_CONTROLLER).
			if role == claim.RoleController && door.op.name == freshSessionOp.name {
				continue
			}
			live := statesTaken(all, door.live)
			token := claim.Token("LEGION-209-" + string(role))
			for _, state := range all {
				t.Run(door.op.name+" over a "+string(role)+" that is "+string(state), func(t *testing.T) {
					recorder := httptest.NewRecorder()
					if refusalServer().refuseHeldSuspension(recorder, refusalRequest(), token, state, role, door.op, nil) {
						t.Fatal("the refusal reported true, want the false every caller returns as its own answer")
					}
					wantCode := claimUnsettled
					if state == supervise.StateWorking {
						wantCode = claimInATurn
					}
					message := refused(t, recorder, http.StatusConflict, wantCode)

					clauses := strings.SplitN(sentenceNaming(t, message, startsAgainName(role)), ", and ", 2)
					if len(clauses) != 2 {
						t.Fatalf("the sentence of what reaches the claim is %q, want a clause for each of the two", clauses[0])
					}
					if named := statesNamed(clauses[0], all); !slices.Equal(named, stopped) {
						t.Errorf("%s reaches %v in the refusal, want %v: %q", startsAgainName(role), named, stopped, message)
					}
					if !strings.Contains(clauses[1], door.op.name) {
						t.Errorf("the second clause is %q, want it to name %s", clauses[1], door.op.name)
					}
					if named := statesNamed(clauses[1], all); !slices.Equal(named, live) {
						t.Errorf("%s reaches %v in the refusal, want %v: %q", door.op.name, named, live, message)
					}
					want := slices.Concat(stopped, live)
					slices.SortFunc(want, func(a, b supervise.ClaimState) int {
						return slices.Index(all, a) - slices.Index(all, b)
					})
					if named := statesNamed(message, all); !slices.Equal(named, want) {
						t.Errorf("the refusal names %v, want %v: %q", named, want, message)
					}
				})
			}
		}
	}
}

// refusalServer and refusalRequest are what a refusal written on its own needs: a server that
// places no caller in a pod and a request that states no contract, so the answer takes this
// daemon's own shape and the refusal's own sentence is all there is to read (contractsFor).
func refusalServer() *server {
	return &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func refusalRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/legion/v1/claims/compact", nil)
}
