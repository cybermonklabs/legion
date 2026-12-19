import {
  createContext,
  createElement,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import {
  ApiError,
  type DispatchApiClient,
  MissingReadContextError,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
  retryAfterDelayMs,
} from "../../api/client";
import { type HeldRead, held, sharedRead, urgency } from "../../api/shared-read";

/**
 * The reads a page draws its references by, sent together: a document view that links a hundred
 * comments, asks and issues, and the margin's open-ask cards, send each record's single read
 * inside reads of several records (`GET /api/v1/reference-reads`). Each member is what that
 * record's own route answers, rather than one request per record. Each record stays under its own
 * query key (`reference-target.ts`), so the hover card, the Conversation and every event refresh
 * rule share it; under a page that gathers its reads (`ReadTogether`) only the request that
 * fetches it differs. A read is named by the path and query its single read is
 * sent at (`meta.referenceRead`, which each query builder writes), and is answered with that
 * single read's body, or rejected with the `ApiError` its refusal is. A query of such a page
 * that is read again - an event's refresh, a window focus after it failed, a window focus once a
 * record no event announces is stale (`readTogetherOptions`), the whole-cache refresh after a gap
 * in the live feed, a retry - is read through the page's reads again, so it goes in a read of
 * several too, never alone.
 *
 * Requests. A flush packs what is waiting into requests that each keep both bounds the names read
 * keeps (`referenceTargetBatches` in `api/queries.ts`): at most `REFERENCE_TARGETS_MAX` reads and
 * `REFERENCE_TARGETS_MAX_QUERY_CHARS` characters of query string, each read written
 * `read=<encoded path>` and joined by `&`. A request is closed only once no read still waiting
 * fits it, so every request but the last of a flush is full (`fullBatches`). Every request is a
 * read of several, one of a single read included, so no record a page gathers is read on its own.
 *
 * Waves and holds. A page's reads arrive in waves, and when the next wave comes is the page's to
 * say, never a guess of how long an answer or a render takes. The shell opens its loader at
 * mount (`PageReadTogether`), paused while its document or margin lists still load. A document
 * releases its pause once its editor has built and every link title has mounted
 * (`DocumentReferences`), so its ask blocks, link titles and margin cards go in one flush.
 * A later wave is made by an answer: a question map names the ask each `#id` reads, the graph read
 * of a link written with a shortened id names the record it is read under, a block of a comment or a
 * message that its graph read answers is gone reads that post, a document's summary that does not
 * list the document a link names reads its names read, and a rendered body draws the
 * links of what those answer only once it has painted them. Each reader that waits on such an
 * answer holds the page's reads while it waits, and releases them in the commit that mounts the
 * reads the answer made (`useHoldReadsTogether`): `useTextReferences` while its question map or a
 * prefix's graph read is out, `useWholeRouteRead` while its graph read is, `useReferenceData`
 * while the graph read of a post's block is or the summary of a linked document is, and
 * `MarkdownBody` until it has drawn the links of its current references. A hold may name the read
 * it waits on, as a linked document's reader names that summary: that read then leads the request
 * it goes in, as a read a reader may hold for does (below), so the hold never keeps back the
 * answer it waits for. A summary nothing holds for is a record like any other.
 *
 * Every request is one kind, a read of several records, whatever it holds. A flush packs the reads
 * a reader may hold for that go through the page's reads - a question map, a block's graph read -
 * first, then the records, in the order they came, so the first request carries those reads and
 * is filled with records. Every request of a flush but its last goes at once. The last, full or
 * not, goes once no reader holds, so the reads of every later wave join it and only the page's
 * last request is not full - unless it carries a read a reader holds for, which goes at once with
 * whatever else that request holds: a reader waits on its answer, so holding it would hold the
 * page for ever, and a page whose every read fits one request then sends the reads its answers
 * make in one more. A refresh of a query that already holds data - an event's, the one after a
 * gap in the feed - is no read of a wave: no reader waits on it to draw, so it goes once the page
 * has let its first wave go, whatever holds, in a request of the refreshes alone where the rest of
 * that request is held. It flushes in a microtask at the end of the synchronous turn that asked
 * it, not on a later task, so every refresh one event batch makes (`refreshQueries` in
 * `api/query-refresh.ts`) shares one request, which leaves in the same task as that batch's other
 * refreshes rather than after whatever tasks were queued before it, a render's among them. A page
 * that unmounts sends whatever it still holds, so no query waits on a page that is gone.
 *
 * Purposes. Each read carries the client its query fetch was bound to and what it reads for
 * (`HeldRead`). A request goes for the most urgent read still held, under an owner of its own over
 * theirs (`sharedRead` in `api/shared-read.ts`): a person's read or the page's first load sends it
 * at once, and only a request of background reads alone waits for the budget of background starts.
 * A request withdrawn before transport is asked again for the reads still held.
 */

/** What a read of several records answers, as the client reads `GET /api/v1/reference-reads`. */
type ReadSeveralPage = Awaited<ReturnType<DispatchApiClient["getReferenceReads"]>>;

/** What the loader reads of a read of several records: its members, in the order asked. */
export type ReadSeveralAnswer = Pick<ReadSeveralPage, "items">;

/** One member of a read of several records: the read as asked, and the status and the JSON body
 *  its single read's own route answers. */
export type ReadMember = NonNullable<ReadSeveralPage["items"]>[number];

/** The read of several records a page sends, through the client the request goes for (`#answer`),
 *  undefined where no read named one. */
type ReadSeveral = (
  reads: readonly string[],
  reader: DispatchApiClient | undefined
) => Promise<ReadSeveralAnswer>;

interface Waiting {
  readonly resolve: (answer: unknown) => void;
  readonly reject: (error: unknown) => void;
  /** The query fetch that asked, through the client it was bound to and what it reads for. */
  readonly bound: HeldRead | undefined;
}

/** One read waiting to be sent: its path, and how long it is in a request's query string
 *  (`readLength`), measured once as it arrives; whether a reader may hold the page's reads until it
 *  answers (a question map, a block's graph read) or a hold names it as the read it waits on
 *  (`hold`), which leads the requests and is never held; whether it refreshes a query that already
 *  holds data, which no hold keeps back either; and every query waiting on it: two queries never
 *  share a key, but two keys can name one read. */
interface Pending {
  readonly path: string;
  readonly length: number;
  enables: boolean;
  refresh: boolean;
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
  return packBatches(items, (item) => readLength(pathOf(item)));
}

/** `fullBatches` of items whose length in a query string (`readLength`) is `lengthOf`'s. */
function packBatches<T>(items: readonly T[], lengthOf: (item: T) => number): T[][] {
  const batches: T[][] = [];
  let rest = items.map((item) => ({ item, length: lengthOf(item) }));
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

/** `release`, run by the first call of the answer alone: releasing twice releases once. */
function releasedOnce(release: () => void): () => void {
  let released = false;
  return () => {
    if (released) return;
    released = true;
    release();
  };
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
  /** Whether the page's provider has mounted (`open`): no read goes before it. */
  #opened = false;
  /** Whether the page is gone (`close`), so whatever still waits goes, holds or not. */
  #closed = false;
  /** How many readers hold the page's last request, the one that may not be full (`hold`). */
  #holds = 0;
  /** How many of those holds name each read as the one they wait on (`hold`'s lead). */
  readonly #leads = new Map<string, number>();
  /** Views still mounting their first wave, including the page's loading view (`pause`). */
  #pauses = 0;
  #timer: ReturnType<typeof setTimeout> | undefined;
  /** Whether a refresh's flush is queued as a microtask (`#scheduleRefresh`). */
  #refreshScheduled = false;

  constructor(
    readSeveral: ReadSeveral = (reads, reader) =>
      reader === undefined
        ? Promise.reject(new MissingReadContextError("/api/v1/reference-reads"))
        : reader.getReferenceReads(reads)
  ) {
    this.#readSeveral = readSeveral;
  }

  read(path: string, enables = false, refresh = false, bound?: HeldRead): Promise<unknown> {
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const pending = this.#pending.get(path);
    if (pending === undefined) {
      this.#pending.set(path, {
        enables: enables || this.#leads.has(path),
        length: readLength(path),
        path,
        refresh,
        waiting: [{ bound, reject, resolve }],
      });
    } else {
      pending.refresh ||= refresh;
      pending.waiting.push({ bound, reject, resolve });
    }
    if (refresh) {
      this.#scheduleRefresh();
    } else {
      this.#schedule();
    }
    return promise;
  }

  /** Lets the reads go: the page's provider has mounted (`PageReadTogether`, or `ReadTogether`'s
   *  own loader). From then the reads go as they arrive, by the rules above, while no view keeps
   *  its first wave together (`pause`). */
  open(): void {
    if (this.#opened) return;
    this.#opened = true;
    this.#schedule();
  }

  /** Keeps the first wave together while a document or its loading view mounts. Unlike a hold,
   *  this keeps even a full request back. Cleanup releases it too, so a failed or unmounted view
   *  cannot strand reads belonging to the margin. Releasing twice releases once. */
  pause(): () => void {
    this.#pauses += 1;
    return releasedOnce(() => {
      this.#pauses -= 1;
      this.#schedule();
    });
  }

  /** Holds the page's last request, the one that may not be full, until the answer it returns is
   *  called: a reader that waits on an answer that makes more reads holds it while it waits, and
   *  releases it once the reads that answer made have been asked. Releasing twice releases once.
   *  `lead` is the read the reader waits on, where it names one: while the hold stands, that read
   *  leads the request it goes in and is never held, whether it waits now or arrives later, so the
   *  hold never keeps back the answer it waits for. A read already sent is left as it went. */
  hold(lead?: string): () => void {
    this.#holds += 1;
    if (lead !== undefined) {
      this.#leads.set(lead, (this.#leads.get(lead) ?? 0) + 1);
      const waiting = this.#pending.get(lead);
      if (waiting !== undefined && !waiting.enables) {
        waiting.enables = true;
        this.#schedule();
      }
    }
    return releasedOnce(() => {
      this.#holds -= 1;
      if (lead !== undefined) {
        const leads = (this.#leads.get(lead) ?? 1) - 1;
        if (leads === 0) {
          this.#leads.delete(lead);
        } else {
          this.#leads.set(lead, leads);
        }
      }
      this.#schedule();
    });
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

  /** Flushes in a microtask, once for every refresh asked in the same synchronous turn, so an
   *  event batch's refreshes go in one request from the task that asked them. A page not yet
   *  open, or paused, sends nothing then; `open` and the pause's release each schedule a flush. */
  #scheduleRefresh(): void {
    if (this.#refreshScheduled) return;
    this.#refreshScheduled = true;
    queueMicrotask(() => {
      this.#refreshScheduled = false;
      this.#flush();
    });
  }

  #flush(): void {
    if (this.#pending.size === 0 || (!this.#closed && (!this.#opened || this.#pauses > 0))) return;
    const held = this.#holds > 0 && !this.#closed;
    const waiting = [...this.#pending.values()];
    const ordered = [
      ...waiting.filter((read) => read.enables),
      ...waiting.filter((read) => !read.enables),
    ];
    const batches = packBatches(ordered, (read) => read.length);
    batches.forEach((batch, index) => {
      if (held && index === batches.length - 1 && !batch.some((read) => read.enables)) {
        const refreshes = batch.filter((read) => read.refresh);
        if (refreshes.length > 0) this.#send(refreshes);
        return;
      }
      this.#send(batch);
    });
  }

  #send(batch: readonly Pending[]): void {
    for (const read of batch) this.#pending.delete(read.path);
    void this.#answer(batch);
  }

  async #answer(batch: readonly Pending[]): Promise<void> {
    const waiting = batch.flatMap((read) => read.waiting);
    const bound = waiting.flatMap((each) => (each.bound === undefined ? [] : [each.bound]));
    const live = bound.filter(held);
    if (bound.length > 0 && live.length === 0) {
      // Every query that asked has left the cache or ended its fetch: nothing is sent.
      for (const each of waiting) {
        const owner = each.bound?.read.query;
        each.reject(owner?.released.aborted === true ? owner.released.reason : owner?.ended.reason);
      }
      return;
    }
    const most =
      live.length === 0
        ? undefined
        : live.reduce((top, each) => (urgency(each.read) > urgency(top.read) ? each : top));
    const shared = most === undefined ? undefined : sharedRead(live, most.read);
    const reader =
      most === undefined || shared === undefined ? undefined : most.reader.reading(shared.context);
    let members: readonly ReadMember[];
    try {
      members =
        (
          await this.#readSeveral(
            batch.map((read) => read.path),
            reader
          )
        ).items ?? [];
    } catch (error) {
      shared?.end();
      if (shared?.withdrawn(error) === true) {
        this.#requeue(batch);
        return;
      }
      for (const each of waiting) each.reject(error);
      return;
    }
    shared?.end();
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

  /** Puts the reads of a request withdrawn before transport back to wait, beside any asked for
   *  since, so the next flush asks again for the reads still held, by what they are now. */
  #requeue(batch: readonly Pending[]): void {
    for (const read of batch) {
      const pending = this.#pending.get(read.path);
      if (pending === undefined) {
        this.#pending.set(read.path, read);
      } else {
        pending.enables ||= read.enables;
        pending.refresh ||= read.refresh;
        pending.waiting.push(...read.waiting);
      }
    }
    this.#schedule();
  }
}

/** The reads of the page this is drawn on, gathered (`ReadTogether`); undefined on a page that
 *  sends each read alone. */
const ReadsTogetherContext = createContext<ReadsTogether | undefined>(undefined);

/** The reads the calling surface's page gathers, or undefined where it gathers none. */
export function useReadsTogether(): ReadsTogether | undefined {
  return useContext(ReadsTogetherContext);
}

/**
 * Holds the last request of the page's reads, the one that may not be full, while `holding`, on a
 * page that gathers them (`ReadsTogether.hold`): a reader passes true while it waits on an answer
 * that makes more reads, and false from the render that mounts those reads. The hold is released
 * in that commit's effects, which ask the reads it mounted in the same pass, and the page's reads
 * flush on a later task, so those reads join the request the hold kept back. `lead`, the single
 * read the reader waits on where it names one, leads the request it goes in while the hold stands.
 */
export function useHoldReadsTogether(holding: boolean, lead?: string): void {
  const together = useReadsTogether();
  useEffect(() => {
    if (together === undefined || !holding) return;
    return together.hold(lead);
  }, [holding, lead, together]);
}

/** A loader shared by the page's document views and its margin's open asks. It is separate from
 *  `ReadsTogetherContext`: Conversation, the Inbox drawer and hover cards keep their own reads. */
const PageReadsTogetherContext = createContext<ReadsTogether | undefined>(undefined);

/** Owns one loader per address without remounting the page or the margin's composers when the
 *  address changes. Closing the old loader sends every read it still holds. A page with no
 *  document view opens at mount; a document or a loading view pauses it before effects ask any
 *  reads, and releases that pause when its first wave mounts, it fails, or it unmounts. */
export function PageReadTogether({
  children,
  page,
}: {
  children: ReactNode;
  page: string;
}): ReactNode {
  const [current, setCurrent] = useState(() => ({ page, together: new ReadsTogether() }));
  if (current.page !== page) {
    setCurrent({ page, together: new ReadsTogether() });
  }
  const { together } = current;
  useEffect(() => {
    together.resume();
    together.open();
    return () => together.close();
  }, [together]);
  return createElement(PageReadsTogetherContext.Provider, { value: together }, children);
}

/** Keeps the page's opening reads together while a loading view can still mount a document or
 *  the margin's open-ask cards. An error or empty view passes false, and unmounting releases its
 *  pause. Layout effects run before reads subscribe, and no flush runs before the commit ends, so
 *  replacing a loading view hands the pause over without sending the reads in between. */
export function usePageReadsPending(pending: boolean): void {
  const together = useContext(PageReadsTogetherContext);
  useLayoutEffect(() => {
    if (pending) return together?.pause();
  }, [pending, together]);
}

/** Includes only the margin's open-ask cards in the page's loader: `gathered` is true for them.
 *  Other margin records keep their existing reads. Without the shell provider a bare margin keeps
 *  those reads too. */
export function MarginReadTogether({
  children,
  gathered,
}: {
  children: ReactNode;
  gathered: boolean;
}): ReactNode {
  const together = useContext(PageReadsTogetherContext);
  return createElement(
    ReadsTogetherContext.Provider,
    { value: gathered ? together : undefined },
    children
  );
}

const FirstWaveMountedContext = createContext<(() => void) | undefined>(undefined);

/** What a document view calls once the reads of its first wave have mounted: it releases the
 *  pause its `ReadTogether` keeps on the page's loader. Undefined outside a `ReadTogether`. */
export function useFirstWaveMounted(): (() => void) | undefined {
  return useContext(FirstWaveMountedContext);
}

/** Gathers a document view's reference reads, sharing the page's loader with the margin where
 *  the shell provides one. `waiting` is false when no editor can arrive (an error or an
 *  unloadable body). A standalone view owns its loader and closes it when it unmounts. */
export function ReadTogether({
  children,
  waiting = true,
}: {
  children: ReactNode;
  waiting?: boolean;
}): ReactNode {
  const page = useContext(PageReadsTogetherContext);
  const [own] = useState(() => page ?? new ReadsTogether());
  const together = page ?? own;
  const mounted = useRef<ReadsTogether | undefined>(undefined);
  const release = useRef<(() => void) | undefined>(undefined);
  const firstWaveMounted = useCallback(() => {
    mounted.current = together;
    release.current?.();
    release.current = undefined;
  }, [together]);
  useLayoutEffect(() => {
    if (!waiting || mounted.current === together) return;
    const unpause = together.pause();
    release.current = unpause;
    return () => {
      unpause();
      if (release.current === unpause) release.current = undefined;
    };
  }, [together, waiting]);
  useEffect(() => {
    if (page !== undefined) return;
    own.resume();
    own.open();
    return () => own.close();
  }, [own, page]);
  return createElement(
    ReadsTogetherContext.Provider,
    { value: together },
    createElement(FirstWaveMountedContext.Provider, { value: firstWaveMounted }, children)
  );
}
