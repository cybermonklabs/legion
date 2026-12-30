package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueReferenceCounts struct {
	ReferencesCount   int  `json:"references_count"`
	ReferencedByCount int  `json:"referenced_by_count"`
	Truncated         bool `json:"truncated"`
}

type referenceDisclosureRow struct {
	Row            core.ReferenceLinkRead `json:"row"`
	AlsoReferences bool                   `json:"also_references"`
}

func referenceDisclosureKey(node model.GraphNode) string {
	if node.Ref != "" {
		return node.Ref
	}
	return node.Kind + " " + node.ID
}

func (s *server) readReferenceDisclosure(w http.ResponseWriter, r *http.Request, who model.Actor, latestOnly bool, shape core.ReadShape) bool {
	q := r.URL.Query()
	if !q.Has("counts") && !q.Has("direction") {
		return false
	}
	direction, counts := q.Get("direction"), q.Has("counts")
	limit, offset := 50, 0
	if counts {
		if len(q["counts"]) != 1 || q.Get("counts") != "only" || q.Has("direction") || q.Has("limit") || q.Has("offset") {
			core.WriteError(w, r, apicode.InvalidQuery, "counts must be only and cannot be combined with direction, limit or offset")
			return true
		}
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "counts", Value: "only"})
	} else {
		if len(q["direction"]) != 1 || (direction != "out" && direction != "in") {
			core.WriteError(w, r, apicode.InvalidQuery, "direction must be out or in")
			return true
		}
		if n, present, valid := apiform.QueryInt(q, "limit", 1, 200); present {
			if !valid {
				core.WriteError(w, r, apicode.InvalidQuery, "limit must be an integer from 1 to 200")
				return true
			}
			limit = n
		}
		if n, present, valid := apiform.QueryInt(q, "offset", 0, 1<<31-1); present {
			if !valid {
				core.WriteError(w, r, apicode.InvalidQuery, "offset must be a non-negative 32-bit integer")
				return true
			}
			offset = n
		}
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "direction", Value: direction},
			core.ReadShapeMember{Name: "limit", Value: strconv.Itoa(limit)}, core.ReadShapeMember{Name: "offset", Value: strconv.Itoa(offset)})
	}
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return true
	}
	read, err := s.issueClosure(r.Context(), who, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	trees := texttrees.Wanted(r)
	var answer any
	if counts {
		_, total := incomingReferenceDisclosure(read, 0, 0)
		answer = issueReferenceCounts{ReferencesCount: len(read.Links), ReferencedByCount: total}
	} else {
		if core.ViewerHidesRows(r.Context()) {
			read.Links, read.LinkedFrom = slices.Clone(read.Links), slices.Clone(read.LinkedFrom)
			for _, links := range [][]model.ReferenceLink{read.Links, read.LinkedFrom} {
				if err := core.ProjectApprovalReferenceLinks(r.Context(), s.Deps.Store.Pool, links); err != nil {
					s.WriteHandlerError(w, r, err)
					return true
				}
			}
		}
		answer = referenceDisclosurePage(read, direction, limit, offset, trees)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if !core.AnswerNotModified(w, r, core.SightedTag(r.Context(), s.referencesETag(encoded, latestOnly, trees))) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}
	return true
}

func incomingReferenceDisclosure(read refs.References, limit, offset int) ([]model.ReferenceLink, int) {
	outgoing := make(map[string]struct{}, len(read.Links))
	for _, row := range read.Links {
		outgoing[referenceDisclosureKey(row.Node)] = struct{}{}
	}
	var selected []model.ReferenceLink
	if limit > 0 {
		selected = make([]model.ReferenceLink, 0, min(limit, len(read.LinkedFrom)))
	}
	total := 0
	for _, row := range read.LinkedFrom {
		if _, alsoOutgoing := outgoing[referenceDisclosureKey(row.Node)]; alsoOutgoing {
			continue
		}
		if total >= offset && len(selected) < limit {
			selected = append(selected, row)
		}
		total++
	}
	return selected, total
}

func referenceDisclosurePage(read refs.References, direction string, limit, offset int, trees bool) core.Page[referenceDisclosureRow] {
	var links []model.ReferenceLink
	var total int
	var alsoReferences map[string]bool
	if direction == "in" {
		links, total = incomingReferenceDisclosure(read, limit, offset)
	} else {
		total = len(read.Links)
		links = read.Links[min(offset, total):min(offset+limit, total)]
		alsoReferences = make(map[string]bool, len(links))
		for _, row := range links {
			alsoReferences[referenceDisclosureKey(row.Node)] = false
		}
		for _, row := range read.LinkedFrom {
			key := referenceDisclosureKey(row.Node)
			if _, selected := alsoReferences[key]; selected {
				alsoReferences[key] = true
			}
		}
	}
	items := make([]referenceDisclosureRow, len(links))
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index, link := range links {
			row := &items[index].Row
			*row = core.ReferenceLinkRead{Node: link.Node, Name: link.Name, Kinds: link.Kinds, Via: link.Via}
			items[index].AlsoReferences = alsoReferences[referenceDisclosureKey(link.Node)]
			core.RegisterGraphText(reader, link.Node, "", &row.NameTree, link.Name, core.BlockTreeSource{})
		}
	})
	return core.Page[referenceDisclosureRow]{Items: items, Total: total, Limit: limit, Offset: offset}
}
