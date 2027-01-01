import { queryOptions, type UseQueryResult, useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { ShownArtifact } from "../../api/types";
import type { ProjectDocumentRoute } from "../refs/page-routes";

export const projectArtifactQuery = (route: ProjectDocumentRoute | undefined) =>
  queryOptions({
    enabled: route !== undefined,
    queryKey: ["artifact-ref", `${route?.project}/${route?.slug}`],
    queryFn: (): Promise<ShownArtifact> => {
      if (route === undefined) {
        throw new Error("Project document query requires a document route.");
      }
      return api.getProjectArtifact(route.project, route.slug);
    },
  });

export function useProjectArtifact(
  route: ProjectDocumentRoute | undefined
): UseQueryResult<ShownArtifact> {
  return useQuery(projectArtifactQuery(route));
}
