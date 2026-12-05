import { type UseQueryResult, useQuery } from "@tanstack/react-query";

import { readerOf } from "../../api/read-purpose";
import type { Artifact } from "../../api/types";
import type { ProjectDocumentRoute } from "../refs/page-routes";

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
    queryKey: ["artifact-ref", `${route?.project}/${route?.slug}`],
    queryFn: (context) => {
      if (route === undefined) {
        throw new Error("Project document query requires a document route.");
      }
      return readerOf(context).getProjectArtifact(route.project, route.slug);
    },
  });
}
