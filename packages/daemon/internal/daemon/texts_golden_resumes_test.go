package daemon

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// rootResumes adds the resume of an answered root in each act that answers a wait.
func (b *goldenBuild) rootResumes(r goldenRendering) {
	key := r.key(10)
	version := 4 + r.n
	approved := version
	art := "artifact-" + r.id("gate")
	open := &record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: art, LatestVersion: version, ApprovedVersion: &approved}
	closed := &record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: art, LatestVersion: version}
	ask := func(label string) string { return r.id("resume/" + label) }
	spec := "dispatch://" + key + "/spec"
	still := record.RootAsk{Issue: key, Ask: ask("still"), Kind: record.AskQuestion, Open: true, WaitingOn: "human", ByTree: true, Seq: 6}
	yours := record.RootAsk{Issue: key, Ask: ask("yours"), Kind: record.AskQuestion, Open: true, WaitingOn: "agent", ByTree: true, Seq: 7}
	request := record.RootAsk{Issue: key, Ask: ask("request"), Kind: record.AskApproval, Artifact: art, Open: true, WaitingOn: "human", Seq: 5}
	person := "user:" + r.words("person", 8)
	words := func(label string, n int) *record.ActWords {
		return &record.ActWords{Text: r.words("resume/"+label, n) + " </answer " + goldenHostile[r.n-1][6], By: person, At: r.at(20)}
	}
	link := func(id string) string { return "dispatch://" + key + "/ask/" + id }
	base := func(want map[string]string, gate *record.DesignGate) map[string]string {
		want["issue"] = key
		if gate != nil {
			want["document"] = spec
			want["document_version"] = strconv.Itoa(gate.LatestVersion)
			want["gate_open"] = strconv.FormatBool(record.GateOpen(*gate))
			want["gate_armed"] = "true"
		}
		return want
	}
	at := r.at(15)
	gatesOf := func(gate *record.DesignGate) map[record.DesignStep]record.DesignGate {
		if gate == nil {
			return nil
		}
		return map[record.DesignStep]record.DesignGate{gate.Step: *gate}
	}
	add := func(variant string, waiting record.Awaiting, gate *record.DesignGate, asks []record.RootAsk, want map[string]string) {
		waiting.AnsweredAt = &at
		b.task(r, variant, claim.RoleArchitect, key, workflow.RootResume(key, waiting, record.DesignStepSpec, gatesOf(gate), asks, true),
			base(want, gate))
	}

	// A person's approval, with the gate open: the resume is the root's design-approved wake.
	add("approved", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByApproval,
		AnsweredDetail: fmt.Sprintf("version %d", version)}, open, []record.RootAsk{still},
		goldenWant("act", texts.ActApproved, "document", spec, "version", version, "with_person[0]", link(still.Ask)))
	// An ancestor's approval that opened the step and answered the wait, and the approval of
	// another ancestor that the step stands open on at the send, since a registration on another
	// basis came between the answer and the send: the act stays the opening (basis opened, with the
	// approval the answer names), and the basis the step stands on now is named in fields of its own.
	{
		opener, standing := r.key(11), r.key(12)
		moved := record.OpenOnBasis(record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: art, LatestVersion: version},
			record.GateBasis{Issue: standing, ArtifactID: "artifact-" + r.id("standing"), Version: 5 + r.n, Approval: record.EventMark{Seq: 41, At: r.at(6)},
				Approver: "user:" + r.words("standing/person", 3)})
		add("opened-then-moved", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByApproval,
			AnsweredDetail: fmt.Sprintf("version %d, opened on an ancestor's approval: a person's approval of the primary document of %s (dispatch://%s/spec) stands for its version %d",
				version, opener, opener, 3+r.n)}, &moved, nil,
			goldenWant("act", texts.ActApproved, "version", version, "basis", texts.BasisOpened, "basis_document", "dispatch://"+opener+"/spec",
				"basis_version", 3+r.n, "standing_document", "dispatch://"+standing+"/spec", "standing_version", 5+r.n))
	}
	// The forms of a step that stands on an ancestor's approval (workflow's resumeTask): open on
	// the approval that answered the wait (basis opened, the ancestor's document and the
	// version its approval stands for); open on an approval the act did not open (basis standing);
	// closed and waiting on the ancestor's open approval request (basis pending, with the request);
	// and the end of that wait on an ancestor's request, which answered the wait as a changes request
	// does (act basis_ended, with the words of the end).
	{
		opener, standing, pending := r.key(13), r.key(14), r.key(15)
		stood := record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: art, LatestVersion: version}
		basis := func(issue, label string, version int) record.GateBasis {
			return record.GateBasis{Issue: issue, ArtifactID: "artifact-" + r.id(label), Version: version, Approval: record.EventMark{Seq: 43, At: r.at(6)},
				Approver: "user:" + r.words(label+"/person", 3)}
		}
		opened := record.OpenOnBasis(stood, basis(opener, "opener", 3+r.n))
		add("opened", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByApproval,
			AnsweredDetail: fmt.Sprintf("version %d, opened on an ancestor's approval: a person's approval of the primary document of %s (dispatch://%s/spec) stands for its version %d",
				version, opener, opener, 3+r.n)}, &opened, nil,
			goldenWant("act", texts.ActApproved, "version", version, "basis", texts.BasisOpened, "basis_document", "dispatch://"+opener+"/spec", "basis_version", 3+r.n))
		onBasis := record.OpenOnBasis(stood, basis(standing, "standing-basis", 5+r.n))
		add("on-basis", record.Awaiting{Ask: ask("awaited"), AnsweredBy: record.AnsweredByTurn, AnsweredDetail: ask("turned")}, &onBasis, nil,
			goldenWant("act", texts.ActTurn, "ask", link(ask("turned")), "basis", texts.BasisStanding, "basis_document", "dispatch://"+standing+"/spec", "basis_version", 5+r.n))
		waits := record.PendOnBasis(stood, basis(pending, "pending-basis", 6+r.n), ask("basis"))
		add("pending", record.Awaiting{Ask: ask("awaited"), AnsweredBy: record.AnsweredByRetraction}, &waits, nil,
			goldenWant("act", texts.ActRetracted, "ask", link(ask("awaited")), "basis", texts.BasisPending, "basis_ask", "dispatch://"+pending+"/ask/"+ask("basis"),
				"basis_document", "dispatch://"+pending+"/spec", "basis_version", 6+r.n))
		ended := r.words("resume/ended", 9)
		add("ended", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByChanges,
			AnsweredDetail: "the wait on an ancestor's approval ended: " + ended}, closed, nil,
			goldenWant("act", texts.ActBasisEnded, "basis_ended", []string{ended}))
	}
	// An approval of a step with no gate row yet (the next gated step, which nobody has registered,
	// after the approval of the first answered the wait): no gate state but whether the design gate
	// is armed, which says whether a person approved, armed in the first rendering and off in the
	// second.
	{
		armed := r.n == 1
		waiting := record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByApproval,
			AnsweredDetail: fmt.Sprintf("version %d", version), AnsweredAt: &at}
		b.task(r, "approved-no-gate", claim.RoleArchitect, key, workflow.RootResume(key, waiting, record.DesignStepSpec, nil, nil, armed),
			goldenWant("issue", key, "act", texts.ActApproved, "document", spec, "version", version, "gate_armed", armed))
	}
	// A changes request, with its reason by the person who asked.
	{
		reason := r.words("resume/changes", 600) + " " + goldenHostile[r.n-1][4]
		gate := *closed
		gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesBy = &version, reason, person
		gate.ToldChangesMark = record.EventMark{Seq: 9, At: r.at(18)}
		add("changes-requested", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByChanges,
			AnsweredDetail: fmt.Sprintf("version %d: %q", version, reason), Since: record.EventMark{Seq: 3}}, &gate,
			[]record.RootAsk{request, yours},
			goldenWant("act", texts.ActChangesRequested, "document", spec, "version", version, "by", person, "at", r.at(18),
				"reason", reason, "approval_request", version, "request_open", true, "waiting_on_you[0]", link(yours.Ask)))
	}
	// A newer version that handed the approval request back.
	add("version", record.Awaiting{GateVersion: version, Artifact: art, AnsweredBy: record.AnsweredByVersion,
		AnsweredDetail: fmt.Sprintf("version %d", version+1)}, closed, []record.RootAsk{request},
		goldenWant("act", texts.ActVersion, "document", spec, "version", version+1, "approval_request", version))
	// An ask retracted with its decision block.
	add("retracted", record.Awaiting{Ask: ask("retracted"), AnsweredBy: record.AnsweredByRetraction}, open, nil,
		goldenWant("act", texts.ActRetracted, "ask", link(ask("retracted"))))
	// An ask closed by an agent.
	closer := "session:" + r.id("closer")
	add("closed", record.Awaiting{Ask: ask("closed"), AnsweredBy: record.AnsweredByClosed, AnsweredDetail: closer}, open, nil,
		goldenWant("act", texts.ActClosed, "ask", link(ask("closed")), "closed_by", closer))
	// A person's answer of the awaited ask, with the options it chose.
	{
		answer := words("answer", 700)
		answer.Options = []string{"option " + r.words("option/1", 6), "option " + r.words("option/2", 6)}
		row := record.RootAsk{Issue: key, Ask: ask("answered"), Kind: record.AskQuestion, Open: false, ByTree: true, Seq: 8,
			PersonAnswerSeq: 9, PersonAnswerWords: answer}
		add("ask", record.Awaiting{Ask: row.Ask, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: row.Ask}, open,
			[]record.RootAsk{row, still},
			goldenWant("act", texts.ActAsk, "ask", link(row.Ask), "by", person, "at", r.at(20), "options", answer.Options,
				"answer", answer.Text, "with_person[0]", link(still.Ask)))
	}
	// A person's answer past the bound of one act: the resume carries its first texts.OneAct
	// units, the count of the rest and the ask it is read whole in.
	{
		answer := &record.ActWords{Text: r.words("resume/answer-long", 4500), By: person, At: r.at(21)}
		row := record.RootAsk{Issue: key, Ask: ask("answered-long"), Kind: record.AskQuestion, Open: false, ByTree: true, Seq: 8,
			PersonAnswerSeq: 9, PersonAnswerWords: answer}
		head, _ := texts.Bound(answer.Text, texts.OneAct)
		add("ask-long", record.Awaiting{Ask: row.Ask, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: row.Ask}, open, []record.RootAsk{row},
			goldenWant("act", texts.ActAsk, "ask", link(row.Ask), "by", person, "at", r.at(21), "answer", head, "answer@whole", answer.Text))
	}
	// A person's reply in the thread of another ask.
	{
		reply := words("reply", 120)
		row := record.RootAsk{Issue: key, Ask: ask("replied"), Kind: record.AskQuestion, Open: true, WaitingOn: "agent", Seq: 8,
			PersonSeq: 11, PersonWords: reply}
		add("reply", record.Awaiting{Ask: ask("awaited"), AnsweredBy: record.AnsweredByReply, AnsweredDetail: row.Ask}, open,
			[]record.RootAsk{row},
			goldenWant("act", texts.ActReply, "ask", link(row.Ask), "by", person, "at", r.at(20), "reply", reply.Text))
	}
	// A session's reply that handed the question to the architect's turn.
	add("turn", record.Awaiting{Ask: ask("awaited"), AnsweredBy: record.AnsweredByTurn, AnsweredDetail: ask("turned")}, closed,
		[]record.RootAsk{yours},
		goldenWant("act", texts.ActTurn, "ask", link(ask("turned")), "waiting_on_you[0]", link(yours.Ask)))
	// A person's decline, with the sentences Dispatch wrote for the asking agent and their note.
	{
		note := words("note", 400)
		row := record.RootAsk{Issue: key, Ask: ask("declined"), Kind: record.AskQuestion, Open: false, Seq: 8,
			ClosedBy: record.ClosedByPerson, ClosedSeq: 12, PersonSeq: 12, PersonWords: note,
			Decline: &record.AskDecline{Note: note.Text, Words: goldenDeclineDispatchWords}}
		add("declined", record.Awaiting{Ask: ask("awaited"), AnsweredBy: record.AnsweredByDecline, AnsweredDetail: row.Ask}, closed,
			[]record.RootAsk{row},
			goldenWant("act", texts.ActDeclined, "ask", link(row.Ask), "by", person, "at", r.at(20), "dispatch_words", row.Decline.Words,
				"note", note.Text))
	}
}
