package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type DefinitionRecovery struct {
	DefinitionID string `json:"definition_id"`
}

var (
	DefinedDocumentQuery = `
		select a.kind, a.session_id is not null,
			coalesce((select i.project_key from issues i where i.key = a.issue_key), a.project_key, ''),
			v.number, coalesce(v.text, ''), a.slug, a.name, ad.deleted_at, ad.deleted_by
		from artifacts a
		left join lateral (
			select av.number, ` + versions.TextOf("av") + ` as text from artifact_versions av
			where av.artifact_id = a.id and ($2::int is null or av.number = $2)
			order by av.number desc limit 1
		) v on true
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1::uuid`
	SeenDefinedDocumentQuery = DefinedDocumentQuery + ` and ` + access.DocumentClause("a", "$3")
)
