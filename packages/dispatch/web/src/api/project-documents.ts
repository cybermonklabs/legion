import { retryNoRoute } from "@legion/contracts/dispatch-api-constants";
import type { ArtifactPage } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, type Query, type QueryClient } from "@tanstack/react-query";

import { ApiError, api, notOfferedYetError } from "./client";
import { type RefreshTarget, refreshQueries } from "./query-refresh";

export const PROJECT_DOCUMENT_PAGE_ROWS = 50;

interface LegacyPlace {
  readonly after: string;
  readonly id: string;
  readonly offset: number;
}

type DocumentPlace = string | LegacyPlace;

interface DocumentPage extends ArtifactPage {
  readonly legacyNext?: LegacyPlace;
}

function refusedKey(error: unknown, key: string): boolean {
  return (
    error instanceof ApiError &&
    error.status === 400 &&
    error.code === "QUERY_KEY_UNKNOWN" &&
    error.body.key === key
  );
}

export function documentPlaceKey(place: DocumentPlace): string {
  return typeof place === "string" ? place : place.after;
}

async function readProjectDocuments(
  project: string,
  place: DocumentPlace,
  signal?: AbortSignal
): Promise<DocumentPage> {
  const path = "/api/v2/projects/{key}/artifacts";
  const after = documentPlaceKey(place);
  const read = () =>
    api.get(
      path,
      { key: project },
      { after, issue: "none", limit: PROJECT_DOCUMENT_PAGE_ROWS },
      { signal }
    );
  const refused = (error: unknown) => refusedKey(error, "after");
  // A server-issued cursor must survive a rolling release, even if the next read
  // reaches a server that only understands offsets. Retry the same cursor there.
  if (typeof place === "string" && place !== "") {
    return retryNoRoute(read, refused, { exhausted: notOfferedYetError, signal });
  }
  try {
    // An empty cursor distinguishes an old server from a current last page. On later
    // legacy pages try the last row's creation time and ID in case rollout finished.
    return await read();
  } catch (error) {
    if (!refused(error)) throw error;
  }

  // Old servers only. Read the preceding page and the next rows in a single response.
  // A deletion can move the boundary. Never append until we find the actual last row.
  const size = PROJECT_DOCUMENT_PAGE_ROWS;
  const previous = typeof place === "string" ? undefined : place;
  const offset = previous === undefined ? 0 : Math.max(0, previous.offset - size);
  const page = await api.get(
    path,
    { key: project },
    { issue: "none", limit: previous === undefined ? size + 1 : 2 * size + 1, offset },
    { signal }
  );
  const rows = page.items ?? [];
  const start = previous === undefined ? 0 : rows.findIndex((row) => row.id === previous.id) + 1;
  if (previous !== undefined && (start === 0 || start > size)) throw notOfferedYetError();
  const items = rows.slice(start, start + size);
  const last = items.at(-1);
  const legacyNext =
    last !== undefined && rows.length > start + size
      ? { after: `${last.created_at},${last.id}`, id: last.id, offset: offset + start + size }
      : undefined;
  return { ...page, after: undefined, items, legacyNext };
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
    initialPageParam: "" as DocumentPlace,
    queryFn: ({ pageParam, signal }) => readProjectDocuments(project, pageParam, signal),
    getNextPageParam: (last: DocumentPage) => documentCursorOf(last) ?? last.legacyNext,
  });
}

// A write is told twice: by the event stream, which can arrive before the upload's own answer,
// and by that answer. Neither a clock nor the page the reader holds can tell one write told
// twice from two real writes: this list is OLDEST FIRST, so a new document is on the last page,
// never page one. The skip is decided by the write's own identity, which both tellers carry --
// the artifact and the version number -- and only a read of the list that LANDED after the
// write's trim carries it.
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

interface ListReads {
  /** Full reads of the list begun so far; each read's number is its place in this count. */
  begun: number;
  /** The number of the last full read that landed. */
  landed: number;
  /** The full read out now, and the data count it started from. */
  out: { readonly read: number; readonly from: number } | undefined;
  /** For each write the reader was told of, how many full reads had begun at its trim. */
  readonly trims: Map<string, number>;
}

// Counted from the cache's own actions, per cache, so another account or a rebuilt cache knows
// none of this one's reads. A next page's read is not a read of the list the reader holds, and a
// cache write (a manual success, such as the trim below) is no read at all.
const listReads = new WeakMap<QueryClient, Map<string, ListReads>>();

function readsOf(queryClient: QueryClient, hash: string): ListReads {
  let lists = listReads.get(queryClient);
  if (lists === undefined) {
    const kept = new Map<string, ListReads>();
    lists = kept;
    listReads.set(queryClient, kept);
    queryClient.getQueryCache().subscribe((event) => {
      if (event.type === "removed") kept.delete(event.query.queryHash);
      if (event.type !== "updated") return;
      const reads = kept.get(event.query.queryHash);
      if (reads === undefined) return;
      const { action } = event;
      if (action.type === "fetch") {
        reads.out =
          action.meta?.fetchMore === undefined
            ? { from: event.query.state.dataUpdateCount, read: ++reads.begun }
            : undefined;
      } else if (action.type === "success" && action.manual !== true) {
        if (reads.out !== undefined) reads.landed = reads.out.read;
        reads.out = undefined;
      } else if (action.type === "error" || action.type === "setState") {
        // A read that failed, or one cancelled with its state put back, landed nothing.
        reads.out = undefined;
      }
    });
  }
  let reads = lists.get(hash);
  if (reads === undefined) {
    reads = { begun: 0, landed: 0, out: undefined, trims: new Map() };
    lists.set(hash, reads);
  }
  return reads;
}

// The last full read that landed. The scheduler can judge a check inside the notification of the
// success that settles a read, before the count above has seen it: that read landed when the
// query now holds a success from a later data count than the read started from. A read cancelled
// with its state reverted holds the count it started from, so it never passes.
function lastLanded(reads: ListReads, query: Query): number {
  const { out } = reads;
  const { dataUpdateCount, fetchStatus, status } = query.state;
  return out !== undefined &&
    fetchStatus === "idle" &&
    status === "success" &&
    dataUpdateCount > out.from
    ? out.read
    : reads.landed;
}

function trimToFirstPage(queryClient: QueryClient, project: string): void {
  queryClient.setQueryData(
    projectDocumentsKey(project),
    (kept: { pages: readonly unknown[]; pageParams: readonly unknown[] } | undefined) =>
      kept === undefined || kept.pages.length <= 1
        ? kept
        : { pageParams: kept.pageParams.slice(0, 1), pages: kept.pages.slice(0, 1) }
  );
}

// The document list's refresh, for both tellers. The scheduler judges it at once when no read of
// the list is out, else when the read out settles, so the trim never races a page that is still
// arriving. Its read then comes under the scheduler's rules: none while the page is hidden, none
// sooner than a second after the last, none that cancels a read, and none for a list that nothing
// renders, which reads on its own when it is shown again.
export function projectDocumentsTarget(project: string, write?: DocumentWrite): RefreshTarget {
  const mark = writeMark(write);
  return {
    exact: true,
    queryKey: projectDocumentsKey(project),
    when: (_data, query, client) => {
      if (client === undefined) return false;
      const reads = readsOf(client, query.queryHash);
      if (mark !== undefined) {
        const trimmed = reads.trims.get(mark);
        if (trimmed !== undefined && lastLanded(reads, query) > trimmed) return false;
      }
      trimToFirstPage(client, project);
      if (mark !== undefined) {
        reads.trims.delete(mark);
        reads.trims.set(mark, reads.begun);
        if (reads.trims.size > REMEMBERED_WRITES) {
          const oldest = reads.trims.keys().next().value;
          if (oldest !== undefined) reads.trims.delete(oldest);
        }
      }
      return true;
    },
  };
}

export function refreshProjectDocuments(
  queryClient: QueryClient,
  project: string,
  write?: DocumentWrite
): void {
  refreshQueries(queryClient, [projectDocumentsTarget(project, write)]);
}

export async function projectArtifactHolding(
  project: string,
  title: string
): Promise<
  | { readonly id: string; readonly kind: string; readonly name: string; readonly slug: string }
  | undefined
> {
  for (const filter of [{ slug: title }, { name: title }]) {
    const path = "/api/v2/projects/{key}/artifacts";
    try {
      const page = await api.get(path, { key: project }, { issue: "none", limit: 1, ...filter });
      const held = page.items?.[0];
      if (held !== undefined) return held;
    } catch (error) {
      if (filter.name === undefined || !refusedKey(error, "name")) throw error;
      // The old reference filter includes the ID as well as the name and slug. At most
      // one matching ID can precede a real holder, and an ID alone never takes a title.
      const page = await api.get(
        path,
        { key: project },
        { issue: "none", limit: 2, reference: title }
      );
      return page.items?.find((row) => row.name === title || row.slug === title);
    }
  }
  return undefined;
}
