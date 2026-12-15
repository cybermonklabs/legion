// Package childstep holds the rules an architect's operations on one child of its tree follow,
// as pure steps: a state the caller read gives the effects the caller applies, or a refusal. No
// step reads a database, a clock or the network, so the caller reads the state in its own
// transaction, calls the step, and makes the writes the effects name.
package childstep

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Member is one issue the daemon records, as these rules read it: its tree, its recorded parent,
// its phase and its lifecycle status.
type Member struct {
	Key    string
	Tree   string
	Parent string
	Phase  phase.Phase
	Status string
}

// closed says whether m stands out of the workflow at done, which no other status out of the
// workflow is: backlog, icebox and triage park an issue, they do not close it.
func (m Member) closed() bool {
	return m.Phase == phase.Done && m.Status == doneStatus
}

// doneStatus is the one Dispatch status that closes an issue (record.DoneStatus).
const doneStatus = "done"

// Reading is the child as the request read it from Dispatch.
type Reading struct {
	Key    string
	Status string
}

// TodoState is what set_child_todo decides on: the grant's issue and tree, the child as Dispatch
// shows it, the child's Dispatch ancestors under the tree root, nearest first (none for a child of
// the root itself), every record of the tree, and the child's own record, in whatever tree it is.
type TodoState struct {
	GrantIssue string
	Tree       string
	Child      Reading
	Below      []string
	Members    []Member
	Record     *Member
}

// Effects is what the caller of Todo does, in this order: adopt the child out of the tree it is
// recorded in, write it todo in Dispatch at the reading's sequence and record that write, or
// record Dispatch's view of a child already todo that the daemon holds no record of.
type Effects struct {
	Adopt   bool
	Write   bool
	Observe bool
}

// Refusal is an answer that writes nothing: the HTTP status, the code and the sentence.
type Refusal struct {
	Status  int
	Code    string
	Message string
}

// Todo is set_child_todo's decision. A sub-architect owns only the issues under its own issue,
// as a Dispatch chain shows them, and the tree root is no child. A done child runs again only by
// rerun_child. Nothing enters the workflow under a closed ancestor, nor under a parent the daemon
// has not recorded in the tree, since the workflow records a child only under a recorded parent of
// a live tree. A triage, backlog or icebox child is written todo; a child already todo or running
// is written nothing, so a repeated call starts no second run.
func Todo(s TodoState) (Effects, *Refusal) {
	key := s.Child.Key
	if s.GrantIssue != s.Tree && !slices.Contains(s.Below, s.GrantIssue) {
		return Effects{}, &Refusal{http.StatusForbidden, "ISSUE_NOT_OWNED",
			fmt.Sprintf("set_child_todo of %s is refused: the architect of %s takes it only on an issue under %s", key, s.GrantIssue, s.GrantIssue)}
	}
	if key == s.Tree {
		return Effects{}, &Refusal{http.StatusForbidden, "CHILD_REQUIRED", fmt.Sprintf("%s is the tree root. set_child_todo takes a child of it.", key)}
	}
	if s.Child.Status == doneStatus {
		return Effects{}, &Refusal{http.StatusConflict, "CHILD_DONE",
			fmt.Sprintf("%s is done. set_child_todo takes a triage, backlog or icebox child; rerun_child runs a done child again.", key)}
	}
	chain := append(slices.Clone(s.Below), s.Tree)
	if refusal := closedAncestor(s.Members, key, chain, "set_child_todo"); refusal != nil {
		return Effects{}, refusal
	}
	for _, member := range s.Members {
		if member.Key == s.Tree && member.Phase == phase.Done {
			return Effects{}, &Refusal{http.StatusConflict, "TREE_LEFT_WORKFLOW",
				fmt.Sprintf("the tree %s left the workflow, so %s cannot start in it", s.Tree, key)}
		}
	}
	parent := chain[0]
	if !slices.ContainsFunc(s.Members, func(m Member) bool { return m.Key == parent && m.Tree == s.Tree }) {
		return Effects{}, &Refusal{http.StatusConflict, "PARENT_NOT_RECORDED",
			fmt.Sprintf("%s is under %s, which the daemon has not recorded in the tree %s, and the daemon records a child only under a recorded parent. Call set_child_todo on %s first, then on %s.",
				key, parent, s.Tree, parent, key)}
	}
	effects := Effects{Adopt: s.Record != nil && s.Record.Tree != s.Tree}
	switch s.Child.Status {
	case "triage", "backlog", "icebox":
		effects.Write = true
	case "todo":
		effects.Observe = s.Record == nil
	}
	return effects, nil
}

// UnderClosedParent refuses op on key, a recorded child, where an ancestor of it on the records'
// parent chain stands out of the workflow at done, naming the nearest such ancestor: a child that
// ran under a closed parent would reopen work its parent's close ended.
func UnderClosedParent(members []Member, key, op string) *Refusal {
	byKey := make(map[string]Member, len(members))
	for _, m := range members {
		byKey[m.Key] = m
	}
	var chain []string
	for at, held := byKey[key]; held && at.Parent != "" && at.Parent != key && !slices.Contains(chain, at.Parent); at, held = byKey[at.Parent] {
		chain = append(chain, at.Parent)
	}
	return closedAncestor(members, key, chain, op)
}

// closedAncestor is the PARENT_CLOSED refusal of op on key for the first issue of chain, its
// ancestors nearest first, that members record as closed, and nil where none is.
func closedAncestor(members []Member, key string, chain []string, op string) *Refusal {
	for _, ancestor := range chain {
		at := slices.IndexFunc(members, func(m Member) bool { return m.Key == ancestor })
		if at >= 0 && members[at].closed() {
			return &Refusal{http.StatusConflict, "PARENT_CLOSED",
				fmt.Sprintf("%s is under %s, which is done, so %s is refused: no child runs under a closed parent. A person or the controller reopens %s first.",
					key, ancestor, op, ancestor)}
		}
	}
	return nil
}

// Why is the projection's answer for an issue that is not working now (api.WhyView).
type Why struct {
	State  string
	Reason string
}

// Unlisted is the state word of an issue that stands in neither the line nor the work
// (api.WhyUnlisted), which a child the daemon has not taken the todo of reads.
const Unlisted = "unlisted"

// View is the child as the state projects it after the request: whether the daemon records it, its
// phase, and the projection's answer for an issue not working now.
type View struct {
	Recorded bool
	Phase    phase.Phase
	Why      *Why
}

// Answer is set_child_todo's answer: the child, its Dispatch status, whether it runs a phase now,
// and why it cannot start when it does not.
type Answer struct {
	Issue   string
	Status  string
	Running bool
	Why     *Why
}

// TodoAnswer answers for key at status, its Dispatch status, from view. The projection gives no
// answer for an issue that works now, so a recorded child past admitted and short of done with no
// answer runs a phase. A child with no record, or whose record has not taken its todo yet, has no
// projection to say why, so it is told what the daemon waits for.
func TodoAnswer(key, status string, view View) Answer {
	answer := Answer{Issue: key, Status: status, Why: view.Why}
	if view.Why != nil {
		return answer
	}
	if view.Recorded && view.Phase != phase.Admitted && view.Phase != phase.Done {
		answer.Running = true
		return answer
	}
	answer.Why = &Why{State: Unlisted, Reason: fmt.Sprintf(
		"The daemon has not taken %[1]s's todo yet: it records the child from the todo event of its Dispatch write, and read_record %[1]s shows the child once it does.", key)}
	return answer
}
