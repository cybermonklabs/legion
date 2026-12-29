package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	refsMeasureListFormAsks     = "list-form ask scopes"
	refsMeasureListFormMessages = "list-form message scopes"
	refsMeasureListed           = `(select $1::uuid[])::uuid[]`
)

type refsMeasureListFormTexts struct {
	askRow, messageRow, messageParent string
	askScopes, messageScopes          string
}

var refsMeasureListForm = sync.OnceValue(func() refsMeasureListFormTexts {
	gated := func(test string) string {
		return `case when (select reserved.held from refs_measure_scope_reserved reserved) then ` + test + ` else true end`
	}
	reserved := `refs_measure_scope_reserved (held) as (
			select exists(select 1 from graph_nodes hidden_node
				where hidden_node.kind in ('` + refs.StoredKindOf("artifact") + `', '` + refs.StoredKindOf("ask") + `', '` + refs.StoredKindOf("message") + `')
				  and hidden_node.visibility <> '` + graphstore.VisibilityProject + `')
		)`
	askScope := refs.AskScopeColumn("k", "ks")
	return refsMeasureListFormTexts{
		askRow:        refs.ScopeColumn("ask", "k.id", "$2"),
		messageRow:    refs.ScopeColumn("message", "m.id", "$2"),
		messageParent: `case when m.in_reply_to is not null then ` + refs.ScopeColumn("message", "m.in_reply_to", "$2") + ` end`,
		askScopes: reserved + `,
		refs_measure_ask_scopes as materialized (
			select k.id,
			       case when ` + gated(refs.VisibleKind("ask", "k.id::text", "$2")) + `
			             and ` + gated(refs.VisibleKind("artifact", "s.ref_key", "$2")) + `
			            then (` + askScope + `)::text end as scope
			from asks k ` + refs.AskScopeJoin("k", "ks") + `
			left join artifacts s on s.id = ` + askScope + `
			where k.id = any(` + refsMeasureListed + `)
		)`,
		messageScopes: reserved + `,
		refs_measure_message_scopes as materialized (
			select m.id,
			       case when ` + gated(refs.VisibleKind("message", "m.id::text", "$2")) + `
			             and ` + gated(refs.VisibleKind("artifact", "s.ref_key", "$2")) + `
			            then s.id::text end as scope
			from messages m ` + refs.AskScopeJoin("m", "s") + `
			where m.id = any(array(
				select listed.id from unnest(` + refsMeasureListed + `) listed (id)
				union
				select replied.in_reply_to from messages replied
				where replied.id = any(` + refsMeasureListed + `) and replied.in_reply_to is not null))
		)`,
	}
})

func refsMeasureScopedLoader(body string) string {
	if !strings.Contains(body, "scope_source") {
		return ""
	}
	switch {
	case strings.Contains(body, "from asks k") && strings.Contains(body, "where k.id = any("+refsMeasureListed+")"):
		return refsMeasureListFormAsks
	case strings.Contains(body, "from messages m") && strings.Contains(body, "where m.id = any("+refsMeasureListed+")"):
		return refsMeasureListFormMessages
	}
	return ""
}

func refsMeasureListFormOf(body string) (sent, loader string, rewritten bool) {
	loader = refsMeasureScopedLoader(body)
	texts := refsMeasureListForm()
	switch {
	case loader == refsMeasureListFormAsks && strings.Count(body, texts.askRow) == 1:
		body = strings.Replace(body, texts.askRow,
			`(select ask_scope.scope from refs_measure_ask_scopes ask_scope where ask_scope.id = k.id)`, 1)
		return refsMeasureWith(texts.askScopes, body), loader, true
	case loader == refsMeasureListFormMessages && strings.Count(body, texts.messageRow) == 1 && strings.Count(body, texts.messageParent) == 1:
		body = strings.Replace(body, texts.messageParent,
			`case when m.in_reply_to is not null then (select parent_scope.scope from refs_measure_message_scopes parent_scope where parent_scope.id = m.in_reply_to) end`, 1)
		body = strings.Replace(body, texts.messageRow,
			`(select message_scope.scope from refs_measure_message_scopes message_scope where message_scope.id = m.id)`, 1)
		return refsMeasureWith(texts.messageScopes, body), loader, true
	}
	return body, loader, false
}

func refsMeasureWith(ctes, body string) string {
	if rest, held := strings.CutPrefix(strings.TrimLeft(body, " \t\n"), "with "); held {
		return "with " + ctes + ",\n\t\t" + rest
	}
	return "with " + ctes + "\n\t\t" + body
}

func refsMeasureListFormName(body string) string {
	switch {
	case strings.Contains(body, "refs_measure_ask_scopes"):
		return refsMeasureListFormAsks
	case strings.Contains(body, "refs_measure_message_scopes"):
		return refsMeasureListFormMessages
	}
	return ""
}

func (read refsMeasureRead) unemulated() error {
	if len(read.unrewritten) == 0 {
		return nil
	}
	return fmt.Errorf("the read of %s as %s under the %s bound sent the loader of %s in a text the list-form emulation does not rewrite, "+
		"so this run would time today's loader under the emulation's name; write refsMeasureListForm again for that text",
		read.Key, read.Reader, read.Bound, strings.Join(slices.Sorted(maps.Keys(read.unrewritten)), " and of "))
}
