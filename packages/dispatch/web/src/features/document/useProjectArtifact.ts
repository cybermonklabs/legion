import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { queryOptions, type UseQueryResult, useQuery } from "@tanstack/react-query";
import { api } from "../../api/client";
import type { ProjectDocumentRoute } from "../refs/page-routes";

export const projectArtifactQuery = (route: ProjectDocumentRoute | undefined) =>
  queryOptions({
    enabled: route !== undefined,
    queryKey: ["artifact-ref", `${route?.project}/${route?.slug}`],
    queryFn: (): Promise<ArtifactV2> => {
      if (route === undefined) {
        throw new Error("Project document query requires a document route.");
      }
      return api.getProjectArtifact(route.project, route.slug);
    },
  });

export function useProjectArtifact(
  route: ProjectDocumentRoute | undefined
): UseQueryResult<ArtifactV2> {
  return useQuery(projectArtifactQuery(route));
}
