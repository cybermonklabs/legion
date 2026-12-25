import { infiniteQueryOptions } from "@tanstack/react-query";

import { api } from "./client";

export const PROJECT_DOCUMENT_PAGE_ROWS = 50;

export function projectDocumentsQuery(project: string) {
  return infiniteQueryOptions({
    queryKey: ["project", project, "artifacts", "own", "pages"] as const,
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      api.get(
        "/api/v2/projects/{key}/artifacts",
        { key: project },
        { issue: "none", limit: PROJECT_DOCUMENT_PAGE_ROWS, offset: pageParam },
        { signal }
      ),
    getNextPageParam: ({ limit, offset, total }) =>
      offset + limit < total ? offset + limit : undefined,
  });
}

export async function projectArtifactHolding(
  project: string,
  title: string
): Promise<
  | { readonly id: string; readonly kind: string; readonly name: string; readonly slug: string }
  | undefined
> {
  for (const filter of [{ slug: title }, { name: title }]) {
    const page = await api.get(
      "/api/v2/projects/{key}/artifacts",
      { key: project },
      { issue: "none", limit: 1, ...filter }
    );
    const held = page.items?.[0];
    if (held !== undefined) return held;
  }
  return undefined;
}
