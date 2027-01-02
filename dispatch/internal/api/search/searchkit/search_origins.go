package searchkit

import (
	"context"
	"time"

	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
)

const searchSnippetOriginMissEvent = "dispatch: a search snippet's source could not be traced"

func searchOriginLateral(seen int) string {
	sources, cut := searchParam(seen+2)+"::boolean", searchParam(seen+3)+"::timestamptz"
	return `  left join lateral (select r.id as id, case when r.kind = 'ask' then r.id::uuid end as ask_id offset 0) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select origin_ask.found_pieces from ` + askrows.Judged(askrows.ID, askrows.FoundPieces) + ` origin_ask where origin_ask.id = origin_hit.ask_id) end as pieces
     where ` + sources + `
       and r.kind not in ('comment', 'message')
       and strpos(src.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or ` + cut + ` is null then true
                else not exists (` + asof.AsksWordingUnknownSQL("array[origin_hit.id]::text[]", cut) + `) end
  ) origin on true
`
}

func appendSearchOrigins(ctx context.Context, arguments []any, trees bool) []any {
	var cut *time.Time
	if at, held := asof.CutFrom(ctx); held {
		instant := at.Time()
		cut = &instant
	}
	return append(arguments, trees, cut)
}
