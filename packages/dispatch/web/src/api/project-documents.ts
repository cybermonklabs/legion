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
// and by that answer. Neither a clock nor the page the reader holds can tell one write told
// twice from two real writes: this list is OLDEST FIRST, so a new document is on the last page,
// never page one. The skip is decided by the write's own identity, which both tellers carry --
// the artifact and the version number -- and only a read that COMPLETED SUCCESSFULLY records it.
export interface DocumentWrite {
  readonly artifact: string;
  readonly version?: number;
}

// A write with no version is a rename, a removal, a restore or a membership change. Those never
// arrive as a duplicate pair, and no page can show that one happened, so they are never skipped.
function writeMark(write: DocumentWrite | undefined): string | undefined {
  return write === undefined || write.version === undefined
    ? undefined
    : `${write.artifact}#v${write.version}`;
}

const REMEMBERED_WRITES = 32;

interface RefreshRecord {
  /** Writes a read has already carried to the reader, newest last. */
  readonly done: string[];
  /** A read asked for and not yet settled, by the write that asked for it. */
  readonly running: Map<string, Promise<void>>;
}

// The record belongs to the cache that holds the rows, so it dies with that cache: a different
// account, or a cache thrown away and rebuilt, remembers nothing of this one's reads.
const refreshRecords = new WeakMap<QueryClient, Map<string, RefreshRecord>>();

function recordOf(queryClient: QueryClient, project: string): RefreshRecord {
  let perProject = refreshRecords.get(queryClient);
  if (perProject === undefined) {
    perProject = new Map();
    refreshRecords.set(queryClient, perProject);
  }
  let record = perProject.get(project);
  if (record === undefined) {
    record = { done: [], running: new Map() };
    perProject.set(project, record);
  }
  return record;
}

export function refreshProjectDocuments(
  queryClient: QueryClient,
  project: string,
  write?: DocumentWrite
): Promise<void> {
  const mark = writeMark(write);
  const record = recordOf(queryClient, project);
  if (mark !== undefined) {
    // A read that already carried this write to the reader answers this teller too.
    if (record.done.includes(mark)) return Promise.resolve();
    // The same write asked for twice before its read settles waits for that read, rather than
    // asking again. A DIFFERENT write never waits here: its own read is queued below.
    const running = record.running.get(mark);
    if (running !== undefined) return running;
  }
  const key = projectDocumentsKey(project);
  // The proof that this write was carried is the IDENTITY of a fetch that ran for this exact
  // query and resolved well. A timestamp cannot prove it: setQueryData advances the same clock
  // and two operations can share a millisecond. A manual success -- which is what the trim
  // below and any other cache write produce -- is not a fetch and never counts.
  const cache = queryClient.getQueryCache();
  let fetched = false;
  let fetchRan = false;
  const watching = cache.subscribe((event) => {
    if (event.query.queryHash !== JSON.stringify(key)) return;
    const action = (event as { action?: { type?: string; manual?: boolean } }).action;
    if (action?.type === "fetch") {
      fetchRan = true;
      return;
    }
    if (action?.type === "success" && action.manual !== true && fetchRan) fetched = true;
    if (action?.type === "error") fetchRan = false;
  });
  queryClient.setQueryData(
    key,
    (kept: { pages: readonly unknown[]; pageParams: readonly unknown[] } | undefined) =>
      kept === undefined
        ? kept
        : { pageParams: kept.pageParams.slice(0, 1), pages: kept.pages.slice(0, 1) }
  );
  const done = queryClient
    .invalidateQueries({ queryKey: key })
    .then(() => {
      watching();
      if (mark !== undefined && fetched && !record.done.includes(mark)) {
        record.done.push(mark);
        if (record.done.length > REMEMBERED_WRITES) record.done.shift();
      }
    })
    .finally(() => {
      watching();
      if (mark !== undefined) record.running.delete(mark);
    });
  if (mark !== undefined) record.running.set(mark, done);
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
