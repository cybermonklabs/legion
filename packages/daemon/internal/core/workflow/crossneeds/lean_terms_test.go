//go:build leancopy

package crossneeds

import (
	"strconv"
	"strings"
)

func lcCall(name string, args ...string) string {
	return "(" + name + " " + strings.Join(args, " ") + ")"
}

func lcText(s string) string { return strconv.Quote(s) }
func lcNat(n uint64) string  { return strconv.FormatUint(n, 10) }
func lcBool(b bool) string   { return strconv.FormatBool(b) }

func lcList[T any](rows []T, put func(T) string) string {
	items := make([]string, len(rows))
	for i, row := range rows {
		items[i] = put(row)
	}
	return "[" + strings.Join(items, ", ") + "]"
}

func lcOptional[T any](p *T, put func(T) string) string {
	if p == nil {
		return "none"
	}
	return lcCall("some", put(*p))
}

func lcResult[T any](value T, ok bool, put func(T) string) string {
	if !ok {
		return "none"
	}
	return lcCall("some", put(value))
}

func lcRef(ref TaskRef) string {
	return lcCall("TaskRef.mk", lcText(ref.OriginIssue), lcText(ref.OriginalBlock))
}

func lcSelected(ref SelectedRef) string {
	s := ref.Selection
	return lcCall("SelectedRef.mk", lcRef(ref.Task), lcCall("Selection.mk", lcText(s.Document), lcNat(s.Generation), lcNat(s.Version)))
}

func lcAvailability(a Availability) string {
	return [...]string{".active", ".inactive", ".inaccessible", ".otherDaemon"}[a]
}

func lcPass(p FinalPass) string {
	return lcCall("FinalPass.mk", lcText(p.Revision), lcNat(p.Attempt))
}

func lcMerge(m MainMerge) string {
	return lcCall("MainMerge.mk", lcText(m.ProofRevision), lcText(m.ContainingRevision))
}

func lcFact(row TaskFacts) string {
	return lcCall("TaskFacts.mk", lcSelected(row.Selected), lcAvailability(row.Availability), lcText(row.Repository),
		lcText(row.WorkRevision), lcNat(row.FinalAttempt), lcOptional(row.LastPass, lcPass), lcBool(row.OwnMerge), lcOptional(row.MainMerge, lcMerge))
}

func lcTask(row Task) string {
	return lcCall("Task.mk", lcSelected(row.Selected), lcText(row.Repository), lcList(row.Needs, lcSelected), lcList(row.Attests, lcRef))
}

func lcProof(p InputProof) string {
	evidence := lcCall("Evidence.lastPass", lcPass(p.Evidence.Pass))
	if p.Evidence.Milestone == OwnMain {
		evidence = lcCall("Evidence.ownMain", lcMerge(p.Evidence.Main))
	}
	return lcCall("InputProof.mk", lcSelected(p.Selected), lcText(p.Repository), evidence)
}

func lcInputs(proofs []InputProof) string { return lcList(proofs, lcProof) }

func lcGates(g LocalGates) string {
	return lcCall("LocalGates.mk", lcBool(g.EnqueueOpen), lcBool(g.FirstStartOpen))
}

func lcTicket(t Ticket) string {
	return lcCall("Ticket.mk", lcSelected(t.Subject), lcText(t.Repository), lcInputs(t.Inputs))
}

func lcReportRef(r ReportRef) string {
	return lcCall("ReportRef.mk", lcRef(r.Task), lcText(r.Report))
}

func lcReport(r Report) string {
	return lcCall("Report.mk", lcText(r.ID), lcList(r.Attests, lcRef))
}

func lcPlanTask(p PlanTask) string {
	return lcCall("PlanTask.mk", lcSelected(p.Selected), lcText(p.Repository), lcList(p.Needs, lcSelected),
		lcAvailability(p.Availability), lcList(p.Groups, func(g []Report) string { return lcList(g, lcReport) }),
		lcOptional(p.Parts, func(parts []TaskRef) string { return lcList(parts, lcRef) }), lcBool(p.ExplicitMerge))
}

func lcEvent(e Event) string {
	if e.Kind == EventReport {
		return lcCall("Event.report", lcReportRef(ReportRef{e.Task, e.Report}))
	}
	kind := [...]string{"start", "report", "lastPass", "finish", "ownMerge", "done"}[e.Kind]
	return lcCall("Event."+kind, lcRef(e.Task))
}

func lcWait(w Wait) string { return "(" + lcEvent(w.From) + ", " + lcEvent(w.To) + ")" }

func lcValidation(v Validation) string {
	switch v.Kind {
	case Accepted:
		return ".accepted"
	case Cycle:
		return lcCall("Validation.cycle", lcEvent(v.Root), lcList(v.Tail, lcEvent))
	case InvalidComposition:
		i := v.Invalid
		var invalid string
		switch i.Kind {
		case InvalidReference:
			invalid = lcCall("Invalid.reference", lcRef(i.Consumer), lcRef(i.Source))
		case InvalidNeed:
			invalid = lcCall("Invalid.need", lcRef(i.Consumer), lcSelected(i.Need))
		case InvalidAttestedWork:
			invalid = lcCall("Invalid.attestedWork", lcReportRef(i.Report), lcRef(i.Target))
		case DuplicateTask:
			invalid = lcCall("Invalid.duplicateTask", lcRef(i.Task))
		case InvalidTask:
			invalid = lcCall("Invalid.invalidTask", lcRef(i.Task))
		default:
			panic("unknown invalid kind")
		}
		return lcCall("Validation.invalid", invalid)
	default:
		panic("unknown validation kind")
	}
}

func lcStored(s StoredComposition) string {
	return lcCall("StoredComposition.mk", lcList(s.Selected, lcPlanTask), lcList(s.Starts, lcRef))
}
