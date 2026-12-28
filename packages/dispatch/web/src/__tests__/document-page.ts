import type { api } from "../api/client";
import type { Artifact } from "../api/types";

/** The one page that a project's document list answers with where it holds these `documents`. */
export function documentPage(
  documents: readonly Artifact[]
): Awaited<ReturnType<typeof api.listProjectArtifacts>> {
  return {
    items: documents.map(({ versions, ...document }) => {
      const latest = versions?.at(-1);
      return {
        ...document,
        latest_version: latest?.number ?? null,
        latest_version_at: latest?.created_at ?? null,
        latest_version_size: latest?.size ?? null,
        unsettled: null,
        version_count: versions?.length ?? 0,
      };
    }),
    limit: 200,
    offset: 0,
    total: documents.length,
  };
}
