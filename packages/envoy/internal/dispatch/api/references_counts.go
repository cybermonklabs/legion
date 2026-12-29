package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type issueReferenceCounts struct {
	ReferencesCount   int  `json:"references_count"`
	ReferencedByCount int  `json:"referenced_by_count"`
	Truncated         bool `json:"truncated"`
}

type referenceDisclosureRow struct {
	Row            referenceLinkRead `json:"row"`
	AlsoReferences bool              `json:"also_references"`
}

func referenceDisclosureKey(node model.GraphNode) string {
	if node.Ref != "" {
		return node.Ref
	}
	return node.Kind + " " + node.ID
}

func (s *server) readReferenceDisclosure(w http.ResponseWriter, r *http.Request, who model.Actor, latestOnly bool, shape readShape) bool {
	q := r.URL.Query()
	summary, newOptions := q.Has("form"), q.Has("kind_class") || q.Has("order")
	if !q.Has("counts") && !q.Has("direction") && !summary && !newOptions {
		return false
	}
	direction, counts := q.Get("direction"), q.Has("counts")
	limit, offset := 50, 0
	var class, order string
	switch {
	case summary:
		if len(q["form"]) != 1 || q.Get("form") != "summary" || counts || q.Has("direction") || q.Has("limit") || q.Has("offset") || newOptions {
			writeError(w, r, apicode.InvalidQuery, "form must be summary, given once and without counts, direction, kind_class, order, limit or offset")
			return true
		}
		shape.members = append(shape.members, readShapeMember{"form", "summary"})
	case newOptions && !q.Has("direction"):
		writeError(w, r, apicode.InvalidQuery, "kind_class and order are options of a direction page: give direction=out or in")
		return true
	case counts:
		if len(q["counts"]) != 1 || q.Get("counts") != "only" || q.Has("direction") || q.Has("limit") || q.Has("offset") {
			writeError(w, r, apicode.InvalidQuery, "counts must be only and cannot be combined with direction, limit or offset")
			return true
		}
		shape.members = append(shape.members, readShapeMember{"counts", "only"})
	default:
		if len(q["direction"]) != 1 || (direction != "out" && direction != "in") {
			writeError(w, r, apicode.InvalidQuery, "direction must be out or in")
			return true
		}
		if n, present, valid := parseQueryInt(q, "limit", 1, 200); present {
			if !valid {
				writeError(w, r, apicode.InvalidQuery, "limit must be an integer from 1 to 200")
				return true
			}
			limit = n
		}
		if n, present, valid := parseQueryInt(q, "offset", 0, 1<<31-1); present {
			if !valid {
				writeError(w, r, apicode.InvalidQuery, "offset must be a non-negative 32-bit integer")
				return true
			}
			offset = n
		}
		shape.members = append(shape.members, readShapeMember{"direction", direction},
			readShapeMember{"limit", strconv.Itoa(limit)}, readShapeMember{"offset", strconv.Itoa(offset)})
		if q.Has("kind_class") {
			class = q.Get("kind_class")
			if len(q["kind_class"]) != 1 || (class != referenceClassDeliberate && class != referenceClassMentions) {
				writeError(w, r, apicode.InvalidQuery, "kind_class must be deliberate or mentions, given once")
				return true
			}
			shape.members = append(shape.members, readShapeMember{"kind_class", class})
		}
		if q.Has("order") {
			order = q.Get("order")
			if len(q["order"]) != 1 || order != referenceOrderNewest {
				writeError(w, r, apicode.InvalidQuery, "order must be newest, given once")
				return true
			}
			shape.members = append(shape.members, readShapeMember{"order", order})
		}
	}
	noteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return true
	}
	var read refs.UnnamedReferences
	var newest refs.NewestReferences
	var err error
	if summary || order != "" {
		newest, err = s.issueNewestLinks(r.Context(), who, key)
		read = newest.UnnamedReferences
	} else {
		read, err = s.issueLinks(r.Context(), who, key)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	trees := wantsDisplayTrees(r)
	var answer any
	switch {
	case summary:
		answer = referenceSummaryOf(newest, newest.Name, trees)
	case counts:
		_, total := incomingReferenceDisclosure(read, 0, 0)
		answer = issueReferenceCounts{ReferencesCount: len(read.Links), ReferencedByCount: total}
	case class == "" && order == "":
		answer = s.referenceDisclosurePage(read, direction, limit, offset, trees)
	default:
		var newestFirst func([]model.ReferenceLink)
		if order != "" {
			newestFirst = func(links []model.ReferenceLink) { newest.NewestFirst(linkDirection(direction), links) }
		}
		answer = referenceClassPage(read, newestFirst, direction, class, order, limit, offset, trees)
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if !answerNotModified(w, r, s.referencesETag(encoded, latestOnly, trees)) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}
	return true
}

func incomingReferenceDisclosure(read refs.UnnamedReferences, limit, offset int) ([]model.ReferenceLink, int) {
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

func (s *server) referenceDisclosurePage(read refs.UnnamedReferences, direction string, limit, offset int, trees bool) page[referenceDisclosureRow] {
	var links []model.ReferenceLink
	var total int
	if direction == "in" {
		links, total = incomingReferenceDisclosure(read, limit, offset)
	} else {
		total = len(read.Links)
		links = read.Links[min(offset, total):min(offset+limit, total)]
	}
	read.Name(links)
	return page[referenceDisclosureRow]{Items: referenceDisclosureRows(read, direction, links, trees), Total: total, Limit: limit, Offset: offset}
}

func referenceDisclosureRows(read refs.UnnamedReferences, direction string, links []model.ReferenceLink, trees bool) []referenceDisclosureRow {
	var alsoReferences map[string]bool
	if direction == "out" {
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
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index, link := range links {
			row := &items[index].Row
			*row = referenceLinkRead{Node: link.Node, Name: link.Name, Kinds: link.Kinds, Via: link.Via}
			items[index].AlsoReferences = alsoReferences[referenceDisclosureKey(link.Node)]
			registerGraphText(reader, link.Node, "", &row.NameTree, link.Name, blockTreeSource{})
		}
	})
	return items
}
