import {
  createContext,
  createElement,
  type ReactNode,
  useContext,
  useEffect,
  useState,
} from "react";

import {
  ApiError,
  api,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
  retryAfterDelayMs,
} from "../../api/client";

/**
 * The reads a page draws its references by, sent together: a document view that links a hundred
 * comments, asks and issues reads each record's single read inside one read of several records
 * (`GET /api/v1/reference-reads`), which answers each member as that record's own route answers
 * it, rather than sending a hundred requests. The record each link reads stays under its own
 * query key (`reference-target.ts`), so the hover card, the Conversation and every event refresh
 * rule share it as before; only the request that fetches it changes, and only under a page that
 * gathers its reads (`ReadTogether`). A read is named by the path and query its single read is
 * sent at (`meta.referenceRead`, which each query builder writes), and is answered with that
 * single read's body, or rejected with the `ApiError` its refusal is. A query of such a page
 * that is read again - an event's refresh, a window focus after it failed, the whole-cache
 * refresh after a gap in the live feed, a retry - is read through the page's reads again, so it
 * goes in a read of several too, never alone.
 *
 * Requests. A flush packs what is waiting into requests that each keep both bounds the names read
 * keeps (`referenceTargetBatches` in `api/queries.ts`): at most `REFERENCE_TARGETS_MAX` reads and
 * `REFERENCE_TARGETS_MAX_QUERY_CHARS` characters of query string, each read written
 * `read=<encoded path>` and joined by `&`. A request is closed only once no read still waiting
 * fits it, so every request but the last of a flush is full (`fullBatches`). Every request is a
 * read of several, one of a single read included, so no record a page gathers is read on its own.
 *
 * Waves and holds. A page's reads arrive in waves, and when the next wave comes is the page's to
 * say, never a guess of how long an answer or a render takes. The first wave is everything the
 * page mounts before it says so (`open`): a document view opens once its editor has built and
 * every link title of the text it built has mounted (`DocumentReferences`), so the reads of the
 * ask blocks drawn while the editor built and the link titles go in one flush. A later wave is
 * made by an answer: a question map names the ask each `#id` reads, the graph read of a link
 * written with a shortened id names the record it is read under, a block of a comment or a
 * message that its graph read answers is gone reads that post, and a rendered body draws the
 * links of what those answer only once it has painted them. Each reader that waits on such an
 * answer holds the page's reads while it waits, and releases them in the commit that mounts the
 * reads the answer made (`useHoldReadsTogether`): `useTextReferences` while its question map or a
 * prefix's graph read is out, `useWholeRouteRead` while its graph read is, `useReferenceData`
 * while the graph read of a post's block is, and `MarkdownBody` until it has drawn the links of
 * its current references.
 *
 * Every request is one kind, a read of several records, whatever it holds. A flush packs the reads
 * a reader may hold for that go through the page's reads - a question map, a block's graph read -
 * first, then the records, in the order they came, so the first request carries those reads and
 * is filled with records. Every full request goes at once. The last request, the one that may not
 * be full, goes once no reader holds, so the reads of every later wave join it and only the
 * page's last request is not full - unless it carries a read a reader holds for, which goes at
 * once with whatever else that request holds: a reader waits on its answer, so holding it would
 * hold the page for ever, and a page whose every read fits one request then sends the reads its
 * answers make in one more. A page that unmounts sends whatever it still holds, so no query waits
 * on a page that is gone.
 */

/** What a read of several records answers, as the client reads `GET /api/v1/reference-reads`. */
type ReadSeveralPage = Awaited<ReturnType<typeof api.getReferenceReads>>;

/** What the loader reads of a read of several records: its members, in the order asked. */
export type ReadSeveralAnswer = Pick<ReadSeveralPage, "items">;

/** One member of a read of several records: the read as asked, and the status and the JSON body
 *  its single read's own route answers. */
export type ReadMember = NonNullable<ReadSeveralPage["items"]>[number];

/** The read of several records a page sends. */
export type ReadSeveral = (reads: readonly string[]) => Promise<ReadSeveralAnswer>;

interface Waiting {
  readonly resolve: (answer: unknown) => void;
  readonly reject: (error: unknown) => void;
}

/** One read waiting to be sent: its path, whether a reader may hold the page's reads until it
 *  answers (a question map, a block's graph read), which leads the requests and is never held,
 *  and every query waiting on it: two queries never share a key, but two keys can name one read. */
interface Pending {
  readonly path: string;
  readonly enables: boolean;
  readonly waiting: Waiting[];
}

/** How long `read=<path>` is in a query string, as `URLSearchParams` writes it. */
function readLength(path: string): number {
  return new URLSearchParams({ read: path }).toString().length;
}

/**
 * `items` packed into requests that keep both bounds, in the order they came, each read by its
 * path (`pathOf`): each request takes every item that still fits it, in order, and is closed only
 * once none of those left does, so every request but the last is full - one more of these items
 * would pass `REFERENCE_TARGETS_MAX` reads or `REFERENCE_TARGETS_MAX_QUERY_CHARS` characters of
 * query string. An item longer than the whole budget goes alone: a request of none names nothing.
 */
export function fullBatches<T>(items: readonly T[], pathOf: (item: T) => string): T[][] {
  const batches: T[][] = [];
  let rest = items.map((item) => ({ item, length: readLength(pathOf(item)) }));
  while (rest.length > 0) {
    const batch: T[] = [];
    const left: typeof rest = [];
    let written = 0;
    for (const entry of rest) {
      const added = (batch.length > 0 ? 1 : 0) + entry.length;
      const fits =
        batch.length === 0 ||
        (batch.length < REFERENCE_TARGETS_MAX &&
          written + added <= REFERENCE_TARGETS_MAX_QUERY_CHARS);
      if (fits) {
        batch.push(entry.item);
        written += added;
      } else {
        left.push(entry);
      }
    }
    batches.push(batch);
    rest = left;
  }
  return batches;
}

/** The failure a member's status answers, as the client makes one of a refused single read
 *  (`errorFrom` in `api/client.ts`): its status, its body, and the wait the `Retry-After` its
 *  single read's route wrote names (`retry_after`), so a member refused for a busy moment is
 *  read again after the wait Dispatch asked for, as the single read would be (`queryRetryDelay`). */
function memberError(member: ReadMember): ApiError {
  const payload = typeof member.body === "object" && member.body !== null ? member.body : {};
  return new ApiError(
    member.status,
    payload as ConstructorParameters<typeof ApiError>[1],
    retryAfterDelayMs(member.retry_after)
  );
}

/** One page's reads, gathered and sent together. */
export class ReadsTogether {
  readonly #readSeveral: ReadSeveral;
  readonly #pending = new Map<string, Pending>();
  /** Whether the page has mounted every read of its first wave (`open`). */
  #opened = false;
  /** Whether the page is gone (`close`), so whatever still waits goes, holds or not. */
  #closed = false;
  /** How many readers hold the page's last request, the one that may not be full (`hold`). */
  #holds = 0;
  #timer: ReturnType<typeof setTimeout> | undefined;

  constructor(readSeveral: ReadSeveral = (reads) => api.getReferenceReads(reads)) {
    this.#readSeveral = readSeveral;
  }

  /** The answer of the single read at `path`, sent in a read of several with the other reads
   *  waiting: the member's body, or the `ApiError` of its refusal. `enables` says a reader may
   *  hold the page's reads until it answers (a question map, a block's graph read), so it leads
   *  the next request and goes whatever holds. */
  read(path: string, enables = false): Promise<unknown> {
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const pending = this.#pending.get(path);
    if (pending === undefined) {
      this.#pending.set(path, { enables, path, waiting: [{ reject, resolve }] });
    } else {
      pending.waiting.push({ reject, resolve });
    }
    this.#schedule();
    return promise;
  }

  /** Lets the reads go: the page has mounted every read of its first wave. Once open, the reads
   *  go as they arrive, by the rules above. */
  open(): void {
    if (this.#opened) return;
    this.#opened = true;
    this.#schedule();
  }

  /** Holds the page's last request, the one that may not be full, until the answer it returns is
   *  called: a reader that waits on an answer that makes more reads holds it while it waits, and
   *  releases it once the reads that answer made have been asked. Releasing twice releases once. */
  hold(): () => void {
    this.#holds += 1;
    let held = true;
    return () => {
      if (!held) return;
      held = false;
      this.#holds -= 1;
      this.#schedule();
    };
  }

  /** Sends whatever still waits, held or not, and every read after it as it comes: the page is
   *  gone. */
  close(): void {
    this.#closed = true;
    this.#schedule();
  }

  /** The page is back after `close`: React runs a provider's effect again after its cleanup in
   *  development (`StrictMode` in `main.tsx`), and the reads keep their rules from then. */
  resume(): void {
    this.#closed = false;
  }

  /** Flushes on the next task, once for every call made before it, so the reads a commit's
   *  effects ask all reach the same flush. */
  #schedule(): void {
    if (this.#timer !== undefined) return;
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      this.#flush();
    }, 0);
  }

  #flush(): void {
    if ((!this.#opened && !this.#closed) || this.#pending.size === 0) return;
    const held = this.#holds > 0 && !this.#closed;
    const waiting = [...this.#pending.values()];
    const ordered = [
      ...waiting.filter((read) => read.enables),
      ...waiting.filter((read) => !read.enables),
    ];
    const batches = fullBatches(ordered, (read) => read.path);
    batches.forEach((batch, index) => {
      // The last request waits while a reader holds, unless a reader waits on a read it
      // carries: it is looked at again as each hold is released.
      if (held && index === batches.length - 1 && !batch.some((read) => read.enables)) return;
      for (const read of batch) this.#pending.delete(read.path);
      void this.#answer(batch);
    });
  }

  async #answer(batch: readonly Pending[]): Promise<void> {
    let members: readonly ReadMember[];
    try {
      members = (await this.#readSeveral(batch.map((read) => read.path))).items ?? [];
    } catch (error) {
      for (const read of batch) {
        for (const waiting of read.waiting) waiting.reject(error);
      }
      return;
    }
    batch.forEach((read, index) => {
      const member = members[index];
      for (const waiting of read.waiting) {
        if (member === undefined || member.read !== read.path) {
          waiting.reject(
            new Error(`the read of several records answered no member for ${read.path}`)
          );
        } else if (member.status >= 200 && member.status < 300) {
          waiting.resolve(member.body);
        } else {
          waiting.reject(memberError(member));
        }
      }
    });
  }
}

/** The reads of the page this is drawn on, gathered (`ReadTogether`); undefined on a page that
 *  sends each read alone. */
export const ReadsTogetherContext = createContext<ReadsTogether | undefined>(undefined);

/** The reads the calling surface's page gathers, or undefined where it gathers none. */
export function useReadsTogether(): ReadsTogether | undefined {
  return useContext(ReadsTogetherContext);
}

/**
 * Holds the last request of the page's reads, the one that may not be full, while `holding`, on a
 * page that gathers them (`ReadsTogether.hold`): a reader passes true while it waits on an answer
 * that makes more reads, and false from the render that mounts those reads. The hold is released
 * in that commit's effects, which ask the reads it mounted in the same pass, and the page's reads
 * flush on a later task, so those reads join the request the hold kept back.
 */
export function useHoldReadsTogether(holding: boolean): void {
  const together = useReadsTogether();
  useEffect(() => {
    if (together === undefined || !holding) return;
    return together.hold();
  }, [holding, together]);
}

/** Gathers the reference reads of everything under it into reads of several records
 *  (`ReadsTogether`), held until the page opens them, and sends what it still holds when it
 *  unmounts. */
export function ReadTogether({ children }: { children: ReactNode }): ReactNode {
  const [together] = useState(() => new ReadsTogether());
  useEffect(() => {
    together.resume();
    return () => together.close();
  }, [together]);
  return createElement(ReadsTogetherContext.Provider, { value: together }, children);
}
