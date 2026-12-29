package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	referenceClassDeliberate = "deliberate"
	referenceClassMentions   = "mentions"
	referenceOrderNewest     = "newest"
	summaryMentionRows       = 50
)

type referenceDisclosureSummary struct {
	Form string               `json:"form" enum:"summary"`
	Out  referenceSummarySide `json:"out"`
	In   referenceSummarySide `json:"in"`
}

type referenceSummarySide struct {
	Deliberate []referenceDisclosureRow     `json:"deliberate"`
	Mentions   page[referenceDisclosureRow] `json:"mentions"`
}

type referenceDisclosureClassPage struct {
	page[referenceDisclosureRow]
	KindClass string `json:"kind_class,omitempty" enum:"deliberate,mentions"`
	Order     string `json:"order,omitempty" enum:"newest"`
}

func linkDirection(direction string) refs.Directions {
	if direction == "in" {
		return refs.LinksIn
	}
	return refs.LinksOut
}

func disclosureLinks(read refs.UnnamedReferences, direction string) []model.ReferenceLink {
	if direction == "in" {
		links, _ := incomingReferenceDisclosure(read, len(read.LinkedFrom), 0)
		return links
	}
	return read.Links
}

func deliberateLink(link model.ReferenceLink) bool {
	return slices.ContainsFunc(link.Kinds, func(kind string) bool { return kind != referenceClassMentions })
}

func deliberateReferenceNodes(read refs.UnnamedReferences) map[string]bool {
	deliberate := map[string]bool{}
	for _, links := range [][]model.ReferenceLink{read.Links, read.LinkedFrom} {
		for _, link := range links {
			if deliberateLink(link) {
				deliberate[referenceDisclosureKey(link.Node)] = true
			}
		}
	}
	return deliberate
}

func referenceSummaryOf(read refs.NewestReferences, name func([]model.ReferenceLink), trees bool) referenceDisclosureSummary {
	summary := referenceDisclosureSummary{Form: "summary"}
	deliberateNodes := deliberateReferenceNodes(read.UnnamedReferences)
	for _, side := range []struct {
		direction string
		into      *referenceSummarySide
	}{{"out", &summary.Out}, {"in", &summary.In}} {
		deliberate, mentions := []model.ReferenceLink{}, []model.ReferenceLink{}
		for _, link := range disclosureLinks(read.UnnamedReferences, side.direction) {
			if deliberateNodes[referenceDisclosureKey(link.Node)] {
				deliberate = append(deliberate, link)
			} else {
				mentions = append(mentions, link)
			}
		}
		read.NewestFirst(linkDirection(side.direction), mentions)
		newest := mentions[:min(summaryMentionRows, len(mentions))]
		name(deliberate)
		name(newest)
		side.into.Deliberate = referenceDisclosureRows(read.UnnamedReferences, side.direction, deliberate, trees)
		side.into.Mentions = page[referenceDisclosureRow]{
			Items: referenceDisclosureRows(read.UnnamedReferences, side.direction, newest, trees),
			Total: len(mentions), Limit: summaryMentionRows, Offset: 0,
		}
	}
	return summary
}

func referenceClassPage(read refs.UnnamedReferences, newestFirst func([]model.ReferenceLink), direction, class, order string,
	limit, offset int, trees bool) referenceDisclosureClassPage {
	var deliberateNodes map[string]bool
	if class != "" {
		deliberateNodes = deliberateReferenceNodes(read)
	}
	var links []model.ReferenceLink
	if direction == "in" {
		links, _ = incomingReferenceDisclosure(read, len(read.LinkedFrom), 0)
	} else {
		links = slices.Clone(read.Links)
	}
	if class != "" {
		links = slices.DeleteFunc(links, func(link model.ReferenceLink) bool {
			return deliberateNodes[referenceDisclosureKey(link.Node)] != (class == referenceClassDeliberate)
		})
	}
	if newestFirst != nil {
		newestFirst(links)
	}
	total := len(links)
	window := links[min(offset, total):min(offset+limit, total)]
	read.Name(window)
	return referenceDisclosureClassPage{
		page:      page[referenceDisclosureRow]{Items: referenceDisclosureRows(read, direction, window, trees), Total: total, Limit: limit, Offset: offset},
		KindClass: class,
		Order:     order,
	}
}
