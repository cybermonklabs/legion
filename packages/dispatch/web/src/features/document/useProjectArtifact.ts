import { type QueryKey, type UseQueryResult, useQuery } from "@tanstack/react-query";

import { readerOf } from "../../api/read-purpose";
import type { Artifact } from "../../api/types";
import type { ProjectDocumentRoute } from "../refs/page-routes";

/** The key of the project document a route names (`useProjectArtifact`). */
export function projectArtifactKey(route: ProjectDocumentRoute | undefined): QueryKey {
  return ["artifact-ref", `${route?.project}/${route?.slug}`];
}

/**
 * The project document a route names, by `project/slug`. The `["artifact-ref", …]` key is the
 * one the live socket's event feed invalidates when a document changes, so every caller shares
 * one cache entry.
 */
export function useProjectArtifact(
  route: ProjectDocumentRoute | undefined
): UseQueryResult<Artifact> {
  return useQuery({
    enabled: route !== undefined,
    queryKey: projectArtifactKey(route),
    queryFn: (context) => {
      if (route === undefined) {
        throw new Error("Project document query requires a document route.");
      }
      return readerOf(context).getProjectArtifact(route.project, route.slug);
    },
  });
}
