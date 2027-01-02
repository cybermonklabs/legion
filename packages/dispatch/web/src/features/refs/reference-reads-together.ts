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
  api,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
  retryAfterDelayMs,
} from "../../api/client";
import { type ReadContext, readContext, readingAs, sharedRead } from "../../api/read-purpose";
import { buildIssuePath, parseIssuePath } from "./page-routes";

type ReadSeveralPage = Awaited<ReturnType<typeof api.getReferenceReads>>;

export type ReadSeveralAnswer = Pick<ReadSeveralPage, "items">;

export type ReadMember = NonNullable<ReadSeveralPage["items"]>[number];

type ReadSeveral = (reads: readonly string[]) => Promise<ReadSeveralAnswer>;

export interface RowList<Row> {
  readonly route: string;
  readonly filter: string;
  readonly most: number;
  readonly read: (ids: readonly string[]) => Promise<ReadonlyMap<string, Row>>;
}

interface Waiting {
  readonly resolve: (answer: unknown) => void;
  readonly reject: (error: unknown) => void;
}

interface Pending {
  readonly address: string;
  readonly list: RowList<unknown> | undefined;
  readonly name: string;
  readonly length: number;
  enables: boolean;
  refresh: boolean;
  readonly waiting: Waiting[];
  context: ReadContext;
}

type Outcome = { readonly answer: unknown } | { readonly error: unknown };

function parameter(name: string, value: string): string {
  return new URLSearchParams({ [name]: value }).toString();
}

export function rowAddress(list: RowList<unknown>, id: string): string {
  return `${list.route}?${parameter(list.filter, id)}`;
}

function rowNotFound(): ApiError {
  return new ApiError(404, { code: "NOT_FOUND", error: "not found" });
}

export async function readRow<Row>(list: RowList<Row>, id: string): Promise<Row> {
  const row = (await list.read([id])).get(id);
  if (row === undefined) throw rowNotFound();
  return row;
}

async function rowOutcomes(
  list: RowList<unknown>,
  ids: readonly string[]
): Promise<readonly Outcome[]> {
  const rows = await list.read(ids);
  return ids.map((id) => {
    const answer = rows.get(id);
    return answer === undefined ? { error: rowNotFound() } : { answer };
  });
}

export function fullBatches<T>(items: readonly T[], pathOf: (item: T) => string): T[][] {
  return packBatches(
    items,
    (item) => parameter("read", pathOf(item)).length,
    REFERENCE_TARGETS_MAX
  );
}

function packBatches<T>(items: readonly T[], lengthOf: (item: T) => number, most: number): T[][] {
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
        (batch.length < most && written + added <= REFERENCE_TARGETS_MAX_QUERY_CHARS);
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

const ISSUE_DOCUMENTS = /^(\/api\/v2\/issues\/[^/?]+\/artifacts)\?(slug=[^&]+)$/;

function documentsInOneRead(paths: readonly string[]): string[] {
  const named = paths.map((path) => ISSUE_DOCUMENTS.exec(path));
  const slugs = new Map<string, string[]>();
  for (const [, list = "", slug = ""] of named.filter((found) => found !== null)) {
    slugs.set(list, [...(slugs.get(list) ?? []), slug]);
  }
  return paths.map((path, index) => {
    const list = named[index]?.[1];
    return list === undefined ? path : `${list}?${(slugs.get(list) ?? []).join("&")}&limit=200`;
  });
}

function releasedOnce(release: () => void): () => void {
  let released = false;
  return () => {
    if (released) return;
    released = true;
    release();
  };
}

function memberError(member: ReadMember): ApiError {
  const payload = typeof member.body === "object" && member.body !== null ? member.body : {};
  return new ApiError(
    member.status,
    payload as ConstructorParameters<typeof ApiError>[1],
    retryAfterDelayMs(member.retry_after)
  );
}

export const OPENING_PAUSE_MS = 5_000;

export class ReadsTogether {
  readonly #readSeveral: ReadSeveral;
  readonly #pending = new Map<string, Pending>();
  #opened = false;
  #closed = false;
  #holds = 0;
  readonly #leads = new Map<string, number>();
  #pause: { count: number; timer: ReturnType<typeof setTimeout> } | undefined;
  // How many open threads hold the interactive mode, which ends when the last one unmounts.
  #interactive = 0;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #refreshScheduled = false;

  constructor(readSeveral: ReadSeveral = (reads) => api.getReferenceReads(reads)) {
    this.#readSeveral = readSeveral;
  }

  read(path: string, enables = false, refresh = false): Promise<unknown> {
    const length = parameter("read", path).length;
    return this.#ask({ address: path, length, list: undefined, name: path }, enables, refresh);
  }

  readRow<Row>(list: RowList<Row>, id: string, refresh = false): Promise<Row> {
    const length = parameter(list.filter, id).length;
    const named = { address: rowAddress(list, id), length, list, name: id };
    return this.#ask(named, false, refresh) as Promise<Row>;
  }

  #ask(
    named: Pick<Pending, "address" | "length" | "list" | "name">,
    enables: boolean,
    refresh: boolean
  ): Promise<unknown> {
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const context = readContext();
    const pending = this.#pending.get(named.address);
    if (pending === undefined) {
      this.#pending.set(named.address, {
        ...named,
        context,
        enables: enables || this.#leads.has(named.address),
        refresh,
        waiting: [{ reject, resolve }],
      });
    } else {
      pending.context = sharedRead([pending.context, context]);
      pending.refresh ||= refresh;
      pending.waiting.push({ reject, resolve });
    }
    if (refresh) {
      this.#scheduleRefresh();
    } else {
      this.#schedule();
    }
    return promise;
  }

  open(): void {
    if (this.#opened) return;
    this.#opened = true;
    this.#schedule();
  }

  pause(): () => void {
    if (this.#interactive > 0) return () => {};
    this.#pause ??= {
      count: 0,
      timer: setTimeout(() => {
        this.#pause = undefined;
        this.#flush();
      }, OPENING_PAUSE_MS),
    };
    const pause = this.#pause;
    pause.count += 1;
    return releasedOnce(() => {
      if (this.#pause !== pause || --pause.count > 0) return;
      clearTimeout(pause.timer);
      this.#pause = undefined;
      this.#schedule();
    });
  }

  beginInteractiveReads(): () => void {
    this.#interactive += 1;
    if (this.#pause !== undefined) {
      clearTimeout(this.#pause.timer);
      this.#pause = undefined;
    }
    this.#schedule();
    return releasedOnce(() => {
      this.#interactive -= 1;
    });
  }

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

  close(): void {
    this.#closed = true;
    this.#schedule();
  }

  resume(): void {
    this.#closed = false;
  }

  #schedule(): void {
    if (this.#timer !== undefined) return;
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      this.#flush();
    }, 0);
  }

  #scheduleRefresh(): void {
    if (this.#refreshScheduled) return;
    this.#refreshScheduled = true;
    queueMicrotask(() => {
      this.#refreshScheduled = false;
      this.#flush();
    });
  }

  #flush(): void {
    if (
      this.#pending.size === 0 ||
      (!this.#closed && (!this.#opened || this.#pause !== undefined))
    ) {
      return;
    }
    const held = this.#holds > 0 && !this.#closed && this.#interactive === 0;
    const waiting = [...this.#pending.values()];
    const awaited = waiting.some((read) => read.enables);
    for (const list of new Set(waiting.map((read) => read.list))) {
      const reads = waiting.filter((read) => read.list === list);
      const ordered = [
        ...reads.filter((read) => read.enables),
        ...reads.filter((read) => !read.enables),
      ];
      const most = list?.most ?? REFERENCE_TARGETS_MAX;
      const batches = packBatches(ordered, (read) => read.length, most);
      batches.forEach((batch, index) => {
        const goes =
          !held ||
          index < batches.length - 1 ||
          batch.some((read) => read.enables) ||
          (list !== undefined && awaited);
        const sent = goes ? batch : batch.filter((read) => read.refresh);
        if (sent.length > 0) this.#send(list, sent);
      });
    }
  }

  #send(list: RowList<unknown> | undefined, batch: readonly Pending[]): void {
    for (const read of batch) this.#pending.delete(read.address);
    void this.#answer(list, batch);
  }

  async #answer(list: RowList<unknown> | undefined, batch: readonly Pending[]): Promise<void> {
    let outcomes: readonly Outcome[];
    try {
      const names = batch.map((read) => read.name);
      const context = sharedRead(batch.map((read) => read.context));
      outcomes = await readingAs(context, () =>
        list === undefined ? this.#members(names) : rowOutcomes(list, names)
      );
    } catch (error) {
      outcomes = batch.map(() => ({ error }));
    }
    batch.forEach((read, index) => {
      const outcome = outcomes[index] as Outcome;
      for (const waiting of read.waiting) {
        if ("error" in outcome) waiting.reject(outcome.error);
        else waiting.resolve(outcome.answer);
      }
    });
  }

  async #members(paths: readonly string[]): Promise<readonly Outcome[]> {
    const reads = documentsInOneRead(paths);
    const sent = [...new Set(reads)];
    const members = (await this.#readSeveral(sent)).items ?? [];
    return reads.map((path): Outcome => {
      const member = members[sent.indexOf(path)];
      if (member === undefined || member.read !== path) {
        return { error: new Error(`the read of several records answered no member for ${path}`) };
      }
      return member.status >= 200 && member.status < 300
        ? { answer: member.body }
        : { error: memberError(member) };
    });
  }
}

export const ungatheredReads = new ReadsTogether();
ungatheredReads.open();

const ReadsTogetherContext = createContext<ReadsTogether | undefined>(undefined);

export function useReadsTogether(): ReadsTogether | undefined {
  return useContext(ReadsTogetherContext);
}

export function useHoldReadsTogether(holding: boolean, lead?: string): void {
  const together = useReadsTogether();
  useEffect(() => {
    if (together === undefined || !holding) return;
    return together.hold(lead);
  }, [holding, lead, together]);
}

const PageReadsTogetherContext = createContext<ReadsTogether | undefined>(undefined);

export function PageReadTogether({
  children,
  page,
}: {
  children: ReactNode;
  page: string;
}): ReactNode {
  // Every tab and record of one issue is one page: the margin beside them stays, so its readers
  // keep the reads they gathered instead of drawing again for a new set.
  const issue = parseIssuePath(page);
  const opened = issue === undefined ? page : buildIssuePath({ key: issue.key, kind: "issue" });
  const [current, setCurrent] = useState(() => ({
    page: opened,
    together: new ReadsTogether(),
  }));
  if (current.page !== opened) {
    setCurrent({ page: opened, together: new ReadsTogether() });
  }
  const { together } = current;
  useEffect(() => {
    together.resume();
    together.open();
    return () => together.close();
  }, [together]);
  return createElement(PageReadsTogetherContext.Provider, { value: together }, children);
}

export function usePageReadsPending(pending: boolean): void {
  const together = useContext(PageReadsTogetherContext);
  useLayoutEffect(() => {
    if (pending) return together?.pause();
  }, [pending, together]);
}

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

export function useFirstWaveMounted(): (() => void) | undefined {
  return useContext(FirstWaveMountedContext);
}

export function ReadTogether({
  children,
  interactive = false,
  waiting = true,
}: {
  children: ReactNode;
  interactive?: boolean;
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
    if (interactive) return together.beginInteractiveReads();
    if (!waiting || mounted.current === together) return;
    const unpause = together.pause();
    release.current = unpause;
    return () => {
      unpause();
      if (release.current === unpause) release.current = undefined;
    };
  }, [interactive, together, waiting]);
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

export function IndependentReadTogether({ children }: { children: ReactNode }): ReactNode {
  return createElement(
    PageReadsTogetherContext.Provider,
    { value: undefined },
    createElement(ReadTogether, { children, waiting: false })
  );
}
