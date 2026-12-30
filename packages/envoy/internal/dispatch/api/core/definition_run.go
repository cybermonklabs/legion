package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func definitionDocumentLive(id string) string {
	return `not exists (select 1 from (select ` + id + ` as id offset 0) document
		join artifact_deletions tombstone on tombstone.artifact_id = document.id
		where tombstone.deleted_at is not null)`
}

func definitionTargetsVisible(alias, viewer string) string {
	return `(` + access.ViewerFlag(viewer, "all") + ` or (` + access.OpenClause(viewer) + ` and not ` + access.ViewerFlag(viewer, "private") + `)
		or (case when ` + alias + `.target_project_keys is null then ` + access.OpenClause(viewer) + `
			else not exists (select 1 from unnest(` + alias + `.target_project_keys) target(project)
				where not ` + access.ProjectClause("target.project", viewer) + `) end
			and (` + access.OpenClause(viewer) + ` or coalesce(not ` + alias + `.target_owner_required
				or ` + alias + `.target_parties && array['person:' || (` + access.ViewerPerson(viewer) + `), 'session:' || (` + viewer + `::jsonb->>'session')], false))))`
}

// DefinitionVisible is the condition that the viewer reads a definition: its saved project, the present project of the
// words that it defines, and the projects of an agent's answer in it. The saved project counts too, since the subject of
// an old draft can have moved.
func DefinitionVisible(alias, viewer string) string {
	return `(` + alias + `.project is null or ` + access.ProjectClause(alias+".project", viewer) + `) and ` + definitionTargetsVisible(alias, viewer) + ` and
		(case when ` + alias + `.ask_id is not null then exists (
			select 1 from ` + askrows.Seen(viewer, askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor) + ` a where a.id = ` + alias + `.ask_id and ` +
		definitionDocumentLive(reviewer.AskDocumentIDSQL+"::uuid") + `)
		else exists (
			select 1 from artifacts a where a.id = ` + alias + `.artifact_id and ` +
		access.DocumentClause("a", viewer) + ` and ` +
		definitionDocumentLive("a.id") + `) end)`
}
