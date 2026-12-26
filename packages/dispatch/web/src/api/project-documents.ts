import type { ArtifactPage } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, type QueryClient } from "@tanstack/react-query";

import { api } from "./client";

export const PROJECT_DOCUMENT_PAGE_ROWS = 50;

function readProjectDocuments(
  project: string,
  after: string,
  signal?: AbortSignal
): Promise<ArtifactPage> {
  return api.get(
    "/api/v2/projects/{key}/artifacts",
    { key: project },
    { issue: "none", limit: PROJECT_DOCUMENT_PAGE_ROWS, ...(after === "" ? {} : { after }) },
    { signal }
  );
}

// The paged list sits outside ["project", key, "artifacts"], which many writes invalidate whole:
// a blanket invalidation of an infinite query rereads every page the reader has loaded.
export function projectDocumentsKey(project: string) {
  return ["project-documents", project] as const;
}

// The server names the next page's cursor only when a row follows this one, from a row it read
// beyond the page. A count of the rows held cannot answer it: the count and the list's total come
// from two different reads, so a deletion between them can hide the last row.
export function documentCursorOf(page: { readonly after?: string }): string | undefined {
  return page.after === undefined || page.after === "" ? undefined : page.after;
}

export function projectDocumentsQuery(project: string) {
  return infiniteQueryOptions({
    queryKey: projectDocumentsKey(project),
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => readProjectDocuments(project, pageParam, signal),
    getNextPageParam: (last: ArtifactPage) => documentCursorOf(last),
  });
}

// A document's upload is told twice: by the event stream, which can arrive before the upload's
// own answer, and by that answer. Both ask for the list's first page, so without this the reader
// pays for two reads of the same change. A refresh already in flight is the same refresh: the
// second caller waits for it instead of starting another. A refresh asked for after that one
// settled is a later change, and reads again.
const refreshesInFlight = new WeakMap<QueryClient, Map<string, Promise<void>>>();

export function refreshProjectDocuments(queryClient: QueryClient, project: string): Promise<void> {
  let held = refreshesInFlight.get(queryClient);
  if (held === undefined) {
    held = new Map();
    refreshesInFlight.set(queryClient, held);
  }
  const running = held.get(project);
  if (running !== undefined) return running;
  const key = projectDocumentsKey(project);
  queryClient.setQueryData(
    key,
    (kept: { pages: readonly unknown[]; pageParams: readonly unknown[] } | undefined) =>
      kept === undefined
        ? kept
        : { pageParams: kept.pageParams.slice(0, 1), pages: kept.pages.slice(0, 1) }
  );
  const done = queryClient.invalidateQueries({ queryKey: key }).finally(() => {
    held.delete(project);
  });
  held.set(project, done);
  return done;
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
