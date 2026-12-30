package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func definitionDocumentLive(id string) string {
	return `not exists (select 1 from artifact_deletions tombstone
		where tombstone.artifact_id = ` + id + ` and tombstone.deleted_at is not null)`
}

func DefinitionVisible(alias, viewer string) string {
	return DefinitionSourceVisible(alias, viewer) + ` and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from asks a where a.id = ` + alias + `.ask_id and ` +
		definitionDocumentLive(reviewer.AskDocumentIDSQL+"::uuid") + `)
		else ` + definitionDocumentLive(alias+".artifact_id") + ` end)`
}

func DefinitionSourceVisible(alias, viewer string) string {
	return `(` + alias + `.project is null or ` + access.ProjectClause(alias+".project", viewer) + `) and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from asks a where a.id = ` + alias + `.ask_id and ` +
		access.ItemOwnerClause("a.issue_key", "a.artifact_id", viewer) + `)
		else exists (
			select 1 from artifacts a where a.id = ` + alias + `.artifact_id and ` +
		access.ItemOwnerClause("a.issue_key", "a.id", viewer) + `) end)`
}
