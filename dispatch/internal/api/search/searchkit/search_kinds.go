package searchkit

import (
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func joinKeywordSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string, extra ...string) string {
	selected := make([]string, 0, len(arms))
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			selected = append(selected, arm)
		}
	}
	sql := strings.Join(selected, "\n  union all")
	if kinds&1 == 0 {
		return sql
	}
	columns := "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,\n" +
		"                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"
	for _, name := range extra {
		columns += ", " + name
	}
	return `select * from (` + sql + `
) keyword_arms(` + columns + `)`
}

func searchKindsCTE(arms, exclude, shown string, seen int) string {
	visibleEnd := refs.VisibleEndGated
	if shown != "" {
		visibleEnd = refs.VisibleEnd
	}
	visible := visibleEnd(SearchRowKinds, `case arms.kind when 'document' then 'artifact' else arms.kind end`, `arms.id::text`, false, searchParam(seen))
	if exclude != "" {
		visible = `not (` + exclude + `) and ` + visible
	}
	return `kinds as (select * from (` + arms + `
) arms where ` + visible + `
),
`
}

const (
	searchIssueKind = iota
	searchDocumentKind
	searchCommentKind
	searchAskKind
	searchMessageKind
)

var SearchIndexedKinds = [...]string{
	searchIssueKind:    "issue",
	searchDocumentKind: "document",
	searchCommentKind:  "comment",
	searchAskKind:      "ask",
	searchMessageKind:  "message",
}

type SearchKinds uint8

const SearchNoKind = SearchKinds(1<<len(SearchIndexedKinds) - 1)

func (k SearchKinds) exclusion() string {
	if k == 0 {
		return ""
	}
	left := make([]string, 0, len(SearchIndexedKinds))
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return "kind in (" + strings.Join(left, ", ") + ")"
}

func (k SearchKinds) versionsOn(column string) string {
	k &^= 1 << searchDocumentKind
	switch read := (k | 1<<searchDocumentKind).ranked(); {
	case k == 0:
		return "true"
	case len(read) == 0:
		return "false"
	case k&(1<<searchCommentKind) == 0:
		return column + " not " + strings.TrimPrefix(k.exclusion(), "kind ")
	default:
		return column + " in ('" + strings.Join(read, "', '") + "')"
	}
}

func (k SearchKinds) candidateKinds() SearchKinds {
	if k == SearchNoKind {
		return 0
	}
	return k
}

const searchMeaningUnindexedKinds = SearchKinds(1<<searchDocumentKind | 1<<searchCommentKind)

func (k SearchKinds) hasMeaningArm() bool {
	return k|searchMeaningUnindexedKinds != SearchNoKind
}

func (k SearchKinds) ranked() []string {
	if k == 0 {
		return nil
	}
	var kinds []string
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) == 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}
