package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// selection is the existing relations a migration touches, which are the ones that get sessions.
// Whether a release uses one is not asked: a release builds table names at run time, so no reading
// of its source can rule a table out.
type selection struct {
	Kept    []relationInfo
	Created []string
	Lines   []string
}

func (s selection) names() map[string]bool {
	names := map[string]bool{}
	for _, kept := range s.Kept {
		names[kept.Name] = true
	}
	return names
}

// selectRelations keeps each existing relation that the typed reader finds in statements or that the
// discovery run was seen to lock, a lock on an index, a TOAST table or an owned sequence read as one
// on its table.
func selectRelations(statements []pgmigrate.StatementLock, observed map[string]bool, cat catalog) selection {
	created := map[string]bool{}
	for _, s := range statements {
		for _, name := range s.CreatedRelations {
			created[strings.TrimPrefix(name, "public.")] = true
		}
		for _, r := range s.Requests {
			if r.Created {
				created[strings.TrimPrefix(r.Relation, "public.")] = true
			}
		}
	}
	touched := map[string][]string{}
	outside := map[string]bool{}
	add := func(name, source string) {
		name = strings.TrimPrefix(name, "public.")
		if created[name] {
			return
		}
		owner, ok := cat.ownerByName(name)
		if !ok {
			outside[name] = true
			return
		}
		if !slices.Contains(touched[owner.Name], source) {
			touched[owner.Name] = append(touched[owner.Name], source)
		}
	}
	reasons := map[string]bool{}
	for _, s := range statements {
		for _, r := range s.Requests {
			if !r.Created {
				add(r.Relation, "typed reader")
			}
		}
		for _, name := range slices.Concat(s.Reads, s.Writes, s.RowLocks) {
			add(name, "typed reader")
		}
		for _, reason := range s.Reasons {
			reasons[reason] = true
		}
	}
	for name := range observed {
		add(name, "observed lock")
	}
	var s selection
	s.Created = slices.Sorted(maps.Keys(created))
	for _, reason := range slices.Sorted(maps.Keys(reasons)) {
		s.Lines = append(s.Lines, "every existing table is touched, since the typed reader cannot resolve the migration: "+reason)
	}
	for _, name := range slices.Sorted(maps.Keys(touched)) {
		info, sources := cat.byName[name], strings.Join(touched[name], ", ")
		if !info.holdable() {
			s.Lines = append(s.Lines, fmt.Sprintf("no sessions on %s: a %s, which no session holds (touched: %s)", name, info.kindName(), sources))
			continue
		}
		s.Kept = append(s.Kept, info)
		s.Lines = append(s.Lines, fmt.Sprintf("sessions on %s: a %s (touched: %s)", name, info.kindName(), sources))
	}
	for _, name := range s.Created {
		s.Lines = append(s.Lines, fmt.Sprintf("no sessions on %s: the migration creates it", name))
	}
	for _, name := range slices.Sorted(maps.Keys(outside)) {
		s.Lines = append(s.Lines, fmt.Sprintf("no sessions on %s: no relation of the schema's own before the migration", name))
	}
	return s
}
