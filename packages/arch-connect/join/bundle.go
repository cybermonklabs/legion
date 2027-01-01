package join

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

func isBundleStart(r *Row, v Via) bool {
	return v.Medium == "process" && v.Role == "start" && r.Resolved && r.To[0].Line == 0
}

func (j *joiner) bundleStartedByCode(r *Row, v Via) {
	bundle := r.To[0].File
	id := j.pl.byOutput[bundle]
	if id == "" {
		return
	}
	end := r.From[0]
	pl := j.pl.placeEnd(end)
	if pl.why != nil || len(pl.programs) == 0 {
		return
	}
	var names []string
	for _, p := range pl.programs {
		names = append(names, ProgramName(p))
	}
	site := Evidence{File: end.File, Line: end.Line, Why: fmt.Sprintf("%s in %s starts %s", ShortSymbol(end.Symbol), strings.Join(names, ", "), bundle)}
	prog := j.pl.Program(id)
	prev := prog.Production
	if prev != nil && prev.StartedBy == "code" {
		same := func(e Evidence) bool { return e.File == site.File && e.Line == site.Line }
		if !(prev.File == site.File && prev.Line == site.Line) && !slices.ContainsFunc(prev.Also, same) {
			prev.Also = append(prev.Also, site)
		}
		return
	}
	np := &Production{StartedBy: "code", Why: site.Why, File: site.File, Line: site.Line}
	if prev != nil {
		why := prev.Why
		if prev.StartedBy != "" {
			why = prev.StartedBy + ": " + why
		}
		np.Note = prev.Note
		np.Also = append([]Evidence{{File: prev.File, Line: prev.Line, Why: why}}, prev.Also...)
	}
	prog.Production = np
}

func (j *joiner) bundleLine(it *item) {
	r, v := it.row, it.via
	bundle := r.To[0].File
	it.placed = j.pl.placeEnd(it.end)
	j.citeAll(it, "producer")
	id := j.pl.byOutput[bundle]
	if id == "" {
		j.note(r, 2, held{heldOpen, "no TypeScript entry lists " + bundle + " in its outputs"})
		return
	}
	if it.placed.why != nil {
		j.note(r, 1, *it.placed.why)
		return
	}
	prog := j.pl.Program(id)
	entry := &Cite{File: prog.Entry.File, Line: prog.Entry.Line, Symbol: prog.Entry.Symbol, Side: "consumer", Program: id, Node: id, PlacedBy: "placement",
		Via: Via{Medium: "process", Role: "runs", Name: bundle, How: "the TypeScript entry the release bundles as " + bundle}}
	for _, a := range it.placed.programs {
		j.addLine("process", cmp.Or(v.Name, bundle), a, id, j.cite(it, a, "producer"), entry, "", "the start names "+bundle+", the bundle of "+prog.Entry.File)
	}
}
