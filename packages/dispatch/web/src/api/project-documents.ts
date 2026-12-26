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

// A write is told twice: by the event stream, which can arrive before the upload's own answer,
// and by that answer. Both ask for the list's first page, so the reader can pay twice for one
// change. A clock cannot tell the two apart from two real writes, so the skip is decided by the
// write itself: each caller names the write it heard about, and a refresh is skipped only when
// the page the reader holds ALREADY SHOWS that write. A second, newer version of the same
// document is a different write and is never skipped, and a signal that lags the first page's
// read still reads again unless that page carries its write.
export interface DocumentWrite {
  readonly artifact: string;
  readonly version?: number;
}

function pageShowsWrite(
  queryClient: QueryClient,
  project: string,
  write: DocumentWrite | undefined
): boolean {
  if (write === undefined) return false;
  const held = queryClient.getQueryData<{ readonly pages: readonly ArtifactPage[] }>(
    projectDocumentsKey(project)
  );
  const first = held?.pages[0];
  if (first === undefined) return false;
  const row = first.items?.find((item) => item.id === write.artifact);
  if (row === undefined) return false;
  // The row names the version the list holds. A newer version is a later write and reads again.
  if (write.version === undefined) return true;
  const shown = row.latest_version ?? row.version ?? 0;
  return shown >= write.version;
}

export function refreshProjectDocuments(
  queryClient: QueryClient,
  project: string,
  write?: DocumentWrite
): Promise<void> {
  if (pageShowsWrite(queryClient, project, write)) return Promise.resolve();
  const key = projectDocumentsKey(project);
  queryClient.setQueryData(
    key,
    (kept: { pages: readonly unknown[]; pageParams: readonly unknown[] } | undefined) =>
      kept === undefined
        ? kept
        : { pageParams: kept.pageParams.slice(0, 1), pages: kept.pages.slice(0, 1) }
  );
  // Two callers that name the same write race only until one read starts: react-query holds one
  // fetch per key, so the second joins it rather than asking the server again.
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
