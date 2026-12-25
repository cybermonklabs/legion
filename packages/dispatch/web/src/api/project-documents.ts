import type { PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, type QueryClient } from "@tanstack/react-query";

import { api } from "./client";

export const PROJECT_DOCUMENT_PAGE_ROWS = 50;

function readProjectDocuments(
  project: string,
  after: string,
  signal?: AbortSignal
): Promise<PageOfArtifactV2> {
  return api.get(
    "/api/v2/projects/{key}/artifacts",
    { key: project },
    { issue: "none", limit: PROJECT_DOCUMENT_PAGE_ROWS, ...(after === "" ? {} : { after }) },
    { signal }
  );
}

export function projectDocumentsKey(project: string) {
  return ["project", project, "artifacts", "own", "pages"] as const;
}

export function documentCursorOf(page: PageOfArtifactV2): string | undefined {
  const rows = page.items ?? [];
  const last = rows.at(-1);
  if (last === undefined || rows.length < PROJECT_DOCUMENT_PAGE_ROWS) return undefined;
  return `${last.created_at},${last.id}`;
}

export function projectDocumentsQuery(project: string) {
  return infiniteQueryOptions({
    queryKey: projectDocumentsKey(project),
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => readProjectDocuments(project, pageParam, signal),
    getNextPageParam: (last: PageOfArtifactV2) => documentCursorOf(last),
  });
}

export function refreshProjectDocuments(queryClient: QueryClient, project: string): Promise<void> {
  const key = projectDocumentsKey(project);
  queryClient.setQueryData(
    key,
    (held: { pages: readonly unknown[]; pageParams: readonly unknown[] } | undefined) =>
      held === undefined
        ? held
        : { pageParams: held.pageParams.slice(0, 1), pages: held.pages.slice(0, 1) }
  );
  return queryClient.invalidateQueries({ queryKey: key });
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
