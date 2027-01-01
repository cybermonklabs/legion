import { jest } from "bun:test";
import type { DispatchEvent, GraphEdge } from "@legion/contracts";
import type { InfiniteData, QueryClient } from "@tanstack/react-query";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import {
  ACCESS_CHANGE,
  CITATION,
  CREATED_AT,
  comment,
  countKey,
  DETAILS,
  fixtureReadOf,
  type HeldRead,
  ISSUE,
  pagesKey,
  REFERENCE,
  type Reads,
  type SentRead,
} from "./referenced-by-list-fixture";
import { Asked } from "./referenced-by-model-asked-fixture";
import type { Setup } from "./referenced-by-model-catalogue-fixture";

const ROWS = 20;

const WHOLE_READ_KEY = ["references", "to", REFERENCE] as const;

export async function turn(): Promise<void> {
  for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
  jest.advanceTimersByTime(1000);
  for (let microtask = 0; microtask < 50; microtask += 1) await Promise.resolve();
}

export async function settled(signature: () => string, next: () => Promise<void>): Promise<void> {
  let last = "";
  for (let round = 0, calm = 0; calm < 2; round += 1) {
    if (round === 200) throw new Error("the read state did not settle within 200 turns");
    await next();
    const now = signature();
    calm = now === last ? calm + 1 : 0;
    last = now;
  }
}

export function wholeReadWatch(client: QueryClient): { touched(): boolean; stop(): void } {
  let touched = false;
  const stop = client.getQueryCache().subscribe((event) => {
    const [first, second, third] = event.query.queryKey;
    if (
      first === WHOLE_READ_KEY[0] &&
      second === WHOLE_READ_KEY[1] &&
      third === WHOLE_READ_KEY[2]
    ) {
      touched = true;
    }
  });
  return { stop, touched: () => touched };
}

export interface Observed {
  readonly mounted: boolean;
  readonly open: boolean;
  readonly loading: boolean;
  readonly empty: boolean;
  readonly filling?: boolean;
  readonly rows: readonly number[];
  readonly window: number;
  readonly more: { readonly left: number | undefined; readonly disabled: boolean } | undefined;
  readonly retry: { readonly busy: boolean } | undefined;
  readonly retries: number;
  readonly unavailable: boolean;
  readonly failedAt: "line" | "footer" | undefined;
  readonly listed: number | undefined;
}

export const UNMOUNTED: Observed = {
  empty: false,
  failedAt: undefined,
  listed: undefined,
  loading: false,
  more: undefined,
  mounted: false,
  open: false,
  retries: 0,
  retry: undefined,
  rows: [],
  unavailable: false,
  window: 0,
};

export interface Driver {
  readonly client: QueryClient;
  readonly reads: Reads;
  observe(): Observed;
  run(change: () => void | Promise<void>): Promise<void>;
  open(): void;
  close(): void;
  unmount(): void;
  mount(): void;
  signOut(): void;
  press(): void | Promise<void>;
  retry(): void | Promise<void>;
  wholeReadTouched(): boolean;
  dispose(): Promise<void>;
}

export interface DriverMaker {
  readonly name: string;
  start(form: Setup["form"]): Promise<Driver>;
}

export type ModelEvent =
  | { readonly kind: "access" }
  | { readonly kind: "add-first" }
  | { readonly kind: "add-last" }
  | { readonly kind: "close" }
  | { readonly kind: "count-refresh" }
  | { readonly kind: "edit" }
  | { readonly kind: "evict" }
  | { readonly kind: "mount" }
  | { readonly kind: "move-last" }
  | { readonly kind: "open" }
  | { readonly kind: "press" }
  | { readonly kind: "remove-first" }
  | { readonly kind: "retry" }
  | { readonly kind: "refresh" }
  | { readonly kind: "sign-out" }
  | { readonly kind: "unmount" }
  | { readonly kind: "answer" | "fail"; readonly seq: number; readonly read: string };

export function rowNumber(edge: GraphEdge): number {
  return Number(edge.node.id.slice(-12));
}

export function eventName(event: ModelEvent): string {
  return event.kind === "answer" || event.kind === "fail"
    ? `${event.kind} ${event.read}`
    : event.kind;
}

export function readName(read: Pick<SentRead, "kind" | "offset" | "seq">): string {
  return read.kind === "page" ? `page@${read.offset}#${read.seq}` : `count#${read.seq}`;
}

const REFRESHES: readonly ModelEvent["kind"][] = [
  "access",
  "add-first",
  "add-last",
  "move-last",
  "remove-first",
  "refresh",
];

function lastCountOf(sent: readonly SentRead[]): number {
  return sent.reduce((last, read) => (read.kind === "count" ? read.seq : last), 0);
}

function editOf(row: number, edit: number): DispatchEvent {
  const editedAt = new Date(Date.parse(CREATED_AT) + edit * 1000).toISOString();
  return {
    actor: { id: "planner", kind: "session" },
    created_at: CREATED_AT,
    id: 13,
    issue_key: "CORE-2",
    notify: true,
    payload: { anchor: null, ask_id: null, edited_at: editedAt, id: comment(row).node.id },
    project: "CORE",
    seq: 5,
    type: "comment.edited",
  } as unknown as DispatchEvent;
}

class Server {
  list: number[];
  skew = 0;
  readonly addedAfter = new Map<number, number>();
  #next = 1000;

  constructor(rows: number) {
    this.list = Array.from({ length: rows }, (_, index) => index + 1);
  }

  edges(): GraphEdge[] {
    return this.list.map(comment);
  }

  count(): number {
    return this.list.length + this.skew;
  }

  added(sent: number): number {
    this.#next += 1;
    this.addedAfter.set(this.#next, sent);
    return this.#next;
  }

  listedSince(read: number): number[] {
    return this.list.filter((row) => (this.addedAfter.get(row) ?? 0) < read);
  }
}

interface HeldPages {
  readonly seqs: readonly (number | undefined)[];
  readonly rows: readonly number[];
  readonly follows: boolean;
}

interface Snapshot {
  readonly observed: Observed;
  readonly pages: HeldPages | undefined;
  readonly sent: readonly SentRead[];
  readonly pending: readonly HeldRead[];
}

function heldPages(client: QueryClient, form: Setup["form"]): HeldPages | undefined {
  const pages = client.getQueryData<InfiniteData<{ items?: GraphEdge[]; more: boolean }>>(
    pagesKey(form)
  );
  if (pages === undefined) return undefined;
  const seen = new Set<number>();
  for (const page of pages.pages) {
    for (const edge of page.items ?? []) seen.add(rowNumber(edge));
  }
  return {
    follows: pages.pages.at(-1)?.more === true,
    rows: [...seen],
    seqs: pages.pages.map(fixtureReadOf),
  };
}

function covers(pages: HeldPages | undefined, window: number): boolean {
  return pages !== undefined && (pages.rows.length >= window || !pages.follows);
}

export class ModelFailure extends Error {
  readonly check: string;

  constructor(check: string, message: string) {
    super(`${check}: ${message}`);
    this.check = check;
  }
}

export function fail(check: string, message: string): never {
  throw new ModelFailure(check, message);
}

const sameList = (a: readonly number[], b: readonly number[]) =>
  a.length === b.length && a.every((value, index) => value === b[index]);

const pageReads = <T extends Pick<SentRead, "kind">>(reads: readonly T[]) =>
  reads.filter((read) => read.kind === "page");

interface End {
  readonly rows: readonly number[];
  readonly first: number;
  count: number | undefined | "pending";
  countSeq: number | "next" | undefined;
  boundary: number;
  readonly acted: number | undefined;
}

interface Press {
  readonly retry: boolean;
  readonly stays: boolean;
  readonly rowsBefore: number;
  readonly target: number;
  readonly again: boolean;
  readonly seqBefore: number;
  readonly joined: boolean;
  readonly margin: number;
  gone: boolean;
}

interface Again {
  readonly rowsBefore: number;
  readonly acted: number | undefined;
}

interface Failure {
  readonly seq: number;
  readonly restart: number;
  readonly again: Again | undefined;
  readonly refresh: boolean;
  readonly target: number | undefined;
}

class ReaderModel {
  window = ROWS;
  latestCount: { readonly seq: number; readonly value: number } | undefined;
  readonly countAnswers = new Map<number, number>();
  countFailed: number | undefined;
  readonly latestPage = new Map<number, number>();
  failure: Failure | undefined;
  refreshWalk: number | undefined;
  openedWalk: number | undefined;
  neededWalk: number | undefined;
  upTo: number | undefined;
  readonly reach = new Map<number, number>();
  readonly asked = new Set<number>();
  refetch: { readonly seq: number; next: number; readonly extent: number } | undefined;
  walkOffsets = new Set<number>();
  press: Press | undefined;
  again: Again | undefined;
  end: End | undefined;
  lifted = false;
  owePage: number | undefined;
  oweCount: number | undefined;
  stale: number | undefined;
  sinceClose = { answered: false, refreshed: false };
  lastRefresh = 0;

  constructor(public since = 0) {}
}

export class Model {
  readonly driver: Driver;
  readonly setup: Setup;
  readonly server: Server;
  checking = false;
  readonly #asks = new Asked();
  #reader = new ReaderModel();
  #edits = 0;
  #margins = 0;

  constructor(driver: Driver, setup: Setup, rows: number) {
    this.driver = driver;
    this.setup = setup;
    this.server = new Server(rows);
  }

  get window(): number {
    return this.#reader.window;
  }

  snapshot(): Snapshot {
    return {
      observed: this.driver.observe(),
      pages: heldPages(this.driver.client, this.setup.form),
      pending: this.driver.reads.held(),
      sent: this.driver.reads.sent(),
    };
  }

  answered(pages: HeldPages | undefined): number | undefined {
    const first = pages?.seqs[0];
    const latest = this.#reader.latestCount;
    if (latest === undefined) return undefined;
    return first === undefined || latest.seq > first ? latest.value : undefined;
  }

  enabled(): ModelEvent[] {
    const { observed, pages, pending } = this.snapshot();
    const events: ModelEvent[] = [];
    if (observed.mounted && !observed.open) events.push({ kind: "open" });
    if (observed.open) events.push({ kind: "close" });
    events.push({ kind: observed.mounted ? "unmount" : "mount" });
    const idle = this.#reader.press === undefined;
    if (observed.open && observed.more !== undefined && !observed.more.disabled && idle) {
      events.push({ kind: "press" });
    }
    if (observed.open && observed.retry !== undefined && !observed.retry.busy && idle) {
      events.push({ kind: "retry" });
    }
    events.push({ kind: "add-first" }, { kind: "add-last" });
    if (this.server.list.length > 1) events.push({ kind: "remove-first" }, { kind: "move-last" });
    events.push({ kind: "count-refresh" }, { kind: "access" });
    if (pageReads(pending).length > 0 && pages?.rows[0] !== undefined) {
      events.push({ kind: "edit" });
    }
    if (!observed.open && pages !== undefined) events.push({ kind: "evict" });
    if (!observed.open) events.push({ kind: "sign-out" });
    for (const read of pending) {
      const name = readName(read);
      events.push({ kind: "answer", read: name, seq: read.seq });
      events.push({ kind: "fail", read: name, seq: read.seq });
    }
    return events;
  }

  async apply(event: ModelEvent): Promise<void> {
    const before = this.snapshot();
    const { client } = this.driver;
    const refresh = () => refreshQueries(client, eventRefreshTargets(CITATION, "alice"));
    switch (event.kind) {
      case "open":
        await this.driver.run(() => this.driver.open());
        break;
      case "close":
        await this.driver.run(() => this.driver.close());
        break;
      case "unmount":
        await this.driver.run(() => this.driver.unmount());
        break;
      case "mount":
        await this.driver.run(() => this.driver.mount());
        break;
      case "press":
        await this.driver.press();
        await this.driver.run(() => undefined);
        break;
      case "retry":
        await this.driver.retry();
        await this.driver.run(() => undefined);
        break;
      case "add-first":
        this.server.list.unshift(this.server.added(before.sent.length));
        await this.driver.run(refresh);
        break;
      case "add-last":
        this.server.list.push(this.server.added(before.sent.length));
        await this.driver.run(refresh);
        break;
      case "move-last":
        this.server.list = [
          this.server.added(before.sent.length),
          ...this.server.list.slice(-1),
          ...this.server.list.slice(0, -1),
        ];
        await this.driver.run(refresh);
        break;
      case "remove-first":
        this.server.list.shift();
        await this.driver.run(refresh);
        break;
      case "refresh":
        await this.driver.run(refresh);
        break;
      case "count-refresh":
        await this.driver.run(() =>
          refreshQueries(client, [{ exact: true, queryKey: countKey(this.setup.form) }])
        );
        break;
      case "edit": {
        const row = before.pages?.rows[0];
        if (row === undefined) fail("replay", "no held row is there to edit");
        this.#edits += 1;
        const edit = editOf(row, this.#edits);
        await this.driver.run(() => markCorrectedPost(client, edit));
        break;
      }
      case "access":
        await this.driver.run(() =>
          refreshQueries(client, eventRefreshTargets(ACCESS_CHANGE, "alice"))
        );
        break;
      case "sign-out":
        await this.driver.run(() => this.driver.signOut());
        break;
      case "evict":
        await this.driver.run(() =>
          client.removeQueries({ exact: true, queryKey: pagesKey(this.setup.form) })
        );
        break;
      case "answer":
      case "fail": {
        const read = this.driver.reads.held().find((held) => held.seq === event.seq);
        if (read === undefined) {
          const held = this.driver.reads.held().map(readName).join(", ");
          fail(
            "replay",
            `no read ${event.read} is pending to ${event.kind} (pending: ${held || "none"})`
          );
        }
        await this.driver.run(() => {
          if (event.kind === "fail") read.fail();
          else if (read.kind === "page") {
            read.answer(referencedByPageAt(ISSUE, this.server.edges(), read.offset));
          } else read.answer({ count: this.server.count() });
        });
        break;
      }
    }
    const after = this.snapshot();
    const broken = this.#asks.after(event, before, after);
    if (this.checking && broken !== undefined) fail(broken.check, broken.message);
    this.#update(event, before, after);
  }

  #update(event: ModelEvent, before: Snapshot, after: Snapshot): void {
    const check = this.checking;
    const details = this.setup.form === DETAILS;
    const fresh = after.sent.slice(before.sent.length);
    const settledRead =
      event.kind === "answer" || event.kind === "fail" ? this.#sentAt(after, event.seq) : undefined;
    const refreshWalkBefore = this.#reader.refreshWalk;
    const latestCountBefore = this.#reader.latestCount;
    const latestPageBefore =
      event.kind === "answer" && settledRead?.kind === "page"
        ? (this.#reader.latestPage.get(settledRead.offset ?? 0) ?? 0)
        : 0;
    const pressBefore = this.#reader.press;
    const replaced = event.kind === "edit";
    if (event.kind === "sign-out") this.#reader = new ReaderModel(before.sent.length);

    if (REFRESHES.includes(event.kind) || replaced) {
      this.#reader.owePage = before.sent.length;
      this.#reader.stale = before.sent.length;
      this.#reader.lastRefresh = before.sent.length;
      this.#reader.sinceClose.refreshed = true;
    }
    if (REFRESHES.includes(event.kind) || event.kind === "count-refresh") {
      this.#reader.oweCount = before.sent.length;
      this.#reader.sinceClose.refreshed = true;
    }
    if (event.kind === "close" || event.kind === "unmount") {
      this.#reader.sinceClose = { answered: false, refreshed: false };
      this.#reader.upTo = undefined;
    }
    if ((event.kind === "close" || event.kind === "unmount") && this.#reader.press !== undefined) {
      this.#reader.press.gone = true;
    }
    if (event.kind === "mount") this.#margins += 1;
    if (event.kind === "mount" && details) this.#reader.window = ROWS;
    if (event.kind === "open" && !details) this.#reader.window = ROWS;
    if (event.kind === "open" && this.#reader.failure?.target !== undefined) {
      this.#reader.upTo = Math.max(this.#reader.window, this.#reader.failure.target);
    }
    if ((event.kind === "press" || event.kind === "retry") && pressBefore === undefined) {
      const press = this.#pressOf(event.kind, before);
      this.#reader.press = press;
      if (press.again) {
        this.#reader.again = press.retry
          ? this.#reader.failure?.again
          : { acted: this.answered(before.pages), rowsBefore: press.rowsBefore };
      }
    }

    if (event.kind === "access") {
      this.#reader.since = before.sent.length;
      this.#reader.latestCount = undefined;
      this.#reader.countFailed = undefined;
      if (this.#reader.failure?.target === undefined) this.#reader.failure = undefined;
    }
    if (event.kind === "evict" || event.kind === "access") {
      this.#reader.refetch = undefined;
      this.#reader.walkOffsets = new Set();
      if (this.#reader.press?.gone !== false) this.#reader.again = undefined;
      if (this.#reader.failure?.refresh === true) this.#reader.failure = undefined;
      else if (this.#reader.failure !== undefined)
        this.#reader.failure = { ...this.#reader.failure, restart: 0 };
    }
    for (const read of pageReads(before.pending)) {
      if (this.#sentAt(after, read.seq).outcome !== "aborted") continue;
      if (this.#reader.refetch !== undefined && read.seq >= this.#reader.refetch.seq)
        this.#reader.refetch = undefined;
      if (this.#reader.refreshWalk !== undefined && read.seq >= this.#reader.refreshWalk) {
        this.#reader.refreshWalk = undefined;
        this.#reader.neededWalk = undefined;
      }
      this.#reader.walkOffsets = new Set();
      if (this.#reader.press?.gone === true && !after.observed.open) {
        this.#reader.press = undefined;
        this.#reader.again = undefined;
      }
    }

    let countAnswer: { readonly seq: number; readonly value: number } | undefined;
    if (settledRead !== undefined && settledRead.seq > this.#reader.since) {
      const read = settledRead;
      this.#reader.sinceClose.answered ||= event.kind === "answer";
      if (read.kind === "count" && event.kind === "answer") {
        countAnswer = { seq: read.seq, value: this.server.count() };
        this.#reader.countAnswers.set(read.seq, countAnswer.value);
        if (this.#reader.latestCount === undefined || read.seq > this.#reader.latestCount.seq) {
          this.#reader.latestCount = countAnswer;
        }
        if (this.#reader.countFailed !== undefined && read.seq > this.#reader.countFailed) {
          this.#reader.countFailed = undefined;
        }
      }
      if (read.kind === "count" && event.kind === "fail") {
        if ((this.#reader.latestCount?.seq ?? 0) < read.seq) {
          this.#reader.countFailed = Math.max(this.#reader.countFailed ?? 0, read.seq);
        }
      }
      if (
        read.kind === "count" &&
        this.#reader.end !== undefined &&
        this.#reader.end.countSeq === read.seq
      ) {
        this.#reader.end.count =
          event.kind === "answer" ? this.server.count() : this.#reader.end.acted;
      }
      if (read.kind === "page" && event.kind === "answer") {
        const offset = read.offset ?? 0;
        this.#reader.latestPage.set(
          offset,
          Math.max(this.#reader.latestPage.get(offset) ?? 0, read.seq)
        );
      }
      if (read.kind === "page" && event.kind === "fail") {
        this.#pageFailed(read, before, after, refreshWalkBefore, pressBefore, check);
      }
    }

    const committed =
      after.pages !== undefined &&
      (before.pages === undefined ||
        before.pages.seqs.length !== after.pages.seqs.length ||
        before.pages.seqs.some((seq, index) => seq !== after.pages?.seqs[index]));
    if (committed && after.pages !== undefined) this.#took(after.pages, after.sent);
    this.#sends(event, before, after, fresh, check);
    const held = this.#reader.end;
    if (
      held?.count === "pending" &&
      typeof held.countSeq === "number" &&
      this.#sentAt(after, held.countSeq).outcome === "aborted"
    ) {
      held.count = held.acted;
    }
    this.#liftOnCount();

    this.#resolvePress(event, before, after, committed, check);

    if (!check) return;
    this.#checkState(event, before, after, latestCountBefore, latestPageBefore, countAnswer);
  }

  #pageFailed(
    read: SentRead,
    before: Snapshot,
    after: Snapshot,
    refreshWalkBefore: number | undefined,
    pressBefore: Press | undefined,
    check: boolean
  ): void {
    const walk = refreshWalkBefore;
    const refreshRead = walk !== undefined && read.seq >= walk && before.pages !== undefined;
    const pressOut = pressBefore !== undefined;
    const openWaiting =
      (walk !== undefined && walk === this.#reader.neededWalk) ||
      (before.observed.open &&
        !covers(before.pages, Math.max(this.#reader.window, this.#reader.upTo ?? 0)) &&
        walk !== this.#reader.openedWalk);
    const silent = refreshRead && !pressOut && !openWaiting;
    if (check && silent && !sameList(before.observed.rows, after.observed.rows)) {
      fail(
        "I3",
        `a refresh's failed ${readName(read)} over held pages moved the rows drawn from [${before.observed.rows.join(",")}] to [${after.observed.rows.join(",")}]`
      );
    }
    const inWalk = this.#reader.refetch !== undefined && read.seq >= this.#reader.refetch.seq;
    const standing = this.#reader.failure?.refresh === false ? this.#reader.failure : undefined;
    const restart = refreshRead || inWalk || read.offset === 0 ? 0 : (read.offset ?? 0);
    const kept =
      standing?.target !== undefined
        ? standing
        : silent || (before.pages === undefined && !this.#reader.asked.has(read.seq))
          ? { again: undefined, target: undefined }
          : {
              again: this.#reader.again,
              target: Math.max(
                this.#reader.reach.get(read.seq) ?? 0,
                before.observed.open ? this.#reader.window : 0,
                this.#reader.upTo ?? 0,
                pressBefore?.target ?? 0
              ),
            };
    this.#reader.upTo = undefined;
    this.#reader.failure = {
      again: kept.again,
      refresh: silent && standing === undefined,
      restart,
      seq: read.seq,
      target: kept.target,
    };
    this.#reader.refetch = undefined;
    this.#reader.walkOffsets = new Set();
    this.#reader.again = undefined;
    if (this.#reader.refreshWalk === refreshWalkBefore) {
      this.#reader.refreshWalk = undefined;
      this.#reader.neededWalk = undefined;
    }
  }

  #took(pages: HeldPages, sent: readonly SentRead[]): void {
    const newest = Math.max(...pages.seqs.map((seq) => seq ?? 0));
    const failure = this.#reader.failure;
    if (failure !== undefined && newest > failure.seq) this.#reader.failure = undefined;
    if (this.#reader.upTo !== undefined && covers(pages, this.#reader.upTo))
      this.#reader.upTo = undefined;
    const first = pages.seqs[0] ?? 0;
    if (this.#reader.refreshWalk !== undefined && first >= this.#reader.refreshWalk) {
      this.#reader.refreshWalk = undefined;
      this.#reader.neededWalk = undefined;
    }
    if (this.#reader.refetch !== undefined && first >= this.#reader.refetch.seq)
      this.#reader.refetch = undefined;
    if (this.#reader.stale !== undefined && first > this.#reader.stale)
      this.#reader.stale = undefined;
    const end = this.#reader.end;
    if (
      end !== undefined &&
      first > end.first &&
      (pages.follows || !sameList(pages.rows, end.rows))
    ) {
      this.#reader.end = undefined;
      this.#reader.lifted = true;
    }
    const again = this.#reader.again;
    this.#reader.again = undefined;
    if (
      again !== undefined &&
      this.#reader.failure === undefined &&
      !pages.follows &&
      pages.rows.length <= again.rowsBefore
    ) {
      const counted = sent.find((read) => read.kind === "count" && read.seq > first);
      this.#reader.lifted = false;
      this.#reader.end = {
        acted: again.acted,
        boundary: Math.max(newest, counted?.seq ?? 0),
        count:
          counted === undefined || counted.outcome === "pending"
            ? "pending"
            : (this.#reader.countAnswers.get(counted.seq) ?? again.acted),
        countSeq: counted?.seq ?? "next",
        first,
        rows: pages.rows,
      };
    }
  }

  #liftOnCount(): void {
    const end = this.#reader.end;
    if (end === undefined || end.count === "pending") return;
    if (end.count === undefined) {
      this.#reader.end = undefined;
      return;
    }
    for (const [seq, value] of this.#reader.countAnswers) {
      if (seq > end.first && seq !== end.countSeq && value !== end.count) {
        this.#reader.end = undefined;
        this.#reader.lifted = true;
        return;
      }
    }
  }

  #resolvePress(
    event: ModelEvent,
    before: Snapshot,
    after: Snapshot,
    committed: boolean,
    check: boolean
  ): void {
    const press = this.#reader.press;
    if (press === undefined) return;
    const made = event.kind === "press" || event.kind === "retry";
    const pending = pageReads(after.pending).length > 0;
    const failed = event.kind === "fail" && this.#sentAt(after, event.seq).kind === "page" && !made;
    const first = after.pages?.seqs[0] ?? 0;
    const took =
      (committed || made) &&
      covers(after.pages, press.target) &&
      (!press.again || press.joined || first > press.seqBefore) &&
      (!made || !this.#needsRead(press, before));
    const sentNone = made && pageReads(after.sent.slice(before.sent.length)).length === 0;
    if (made && took && sentNone) {
      this.#done(press, after, true, check);
      return;
    }
    if (made && !press.joined && !pending && check) {
      fail(
        press.retry ? "I3" : "I6",
        `a ${press.retry ? "Retry" : "press"} that needs a read up to ${press.target} rows sent none`
      );
    }
    if (made) return;
    if (failed) {
      this.#done(press, after, false, check);
      return;
    }
    if (committed && took) {
      this.#done(press, after, true, check);
      return;
    }
    if (!pending) {
      if (press.gone) {
        this.#reader.press = undefined;
        return;
      }
      if (check) {
        fail(
          press.retry ? "I3" : "I6",
          `a ${press.retry ? "Retry" : "press"} waits for rows up to ${press.target}, and no page read is out`
        );
      }
    }
  }

  #needsRead(press: Press, before: Snapshot): boolean {
    return press.retry || press.again || !covers(before.pages, press.target);
  }

  #done(press: Press, after: Snapshot, answered: boolean, check: boolean): void {
    this.#reader.press = undefined;
    if (press.gone) {
      if (
        answered &&
        this.setup.form === DETAILS &&
        after.observed.open &&
        press.margin === this.#margins
      ) {
        this.#reader.window = Math.max(this.#reader.window, press.target);
      }
      return;
    }
    if (answered) this.#reader.window = Math.max(this.#reader.window, press.target);
    if (check) this.#checkPress(press, after);
  }

  #sentAt(snapshot: Snapshot, seq: number): SentRead {
    const read = snapshot.sent[seq - 1];
    if (read === undefined) throw new Error(`no read #${seq} was sent`);
    return read;
  }

  #pressOf(kind: "press" | "retry", before: Snapshot): Press {
    const rows = before.observed.rows.length;
    const answered = this.answered(before.pages);
    const again =
      kind === "retry"
        ? this.#reader.failure?.again !== undefined
        : this.setup.form === DETAILS &&
          before.pages !== undefined &&
          !before.pages.follows &&
          before.pages.rows.length === rows &&
          ((answered !== undefined && answered > rows) || this.#mayMissARow(before.pages));
    return {
      again,
      gone: false,
      joined:
        this.#reader.refreshWalk !== undefined ||
        this.#reader.refetch !== undefined ||
        (before.pages === undefined && pageReads(before.pending).length > 0),
      margin: this.#margins,
      retry: kind === "retry",
      rowsBefore: rows,
      seqBefore: before.sent.length,
      stays: kind === "press" || before.observed.failedAt === "footer",
      target:
        kind === "retry"
          ? (this.#reader.failure?.target ?? this.#reader.window)
          : this.#reader.window + ROWS,
    };
  }

  #reach({ observed }: Snapshot): number {
    const press = this.#reader.press;
    return Math.max(
      observed.open ? Math.max(this.#reader.window, this.#reader.upTo ?? 0) : 0,
      press !== undefined && (!press.gone || observed.open) ? press.target : 0
    );
  }

  #firstPageCalled(event: ModelEvent, before: Snapshot): boolean {
    if (this.#reader.owePage !== undefined) return true;
    if (before.pages === undefined) return true;
    const opened = event.kind === "open";
    const pressed = event.kind === "press" || event.kind === "retry";
    if (opened && (this.#reader.stale !== undefined || this.#reader.sinceClose.answered))
      return true;
    if (
      (opened || pressed) &&
      this.#reader.failure !== undefined &&
      this.#reader.failure.restart === 0
    ) {
      return true;
    }
    if (pressed && this.#reader.press?.again === true) return true;
    if (event.kind === "press" && this.#reader.failure?.refresh === true) return true;
    return false;
  }

  #sends(
    event: ModelEvent,
    before: Snapshot,
    after: Snapshot,
    fresh: readonly SentRead[],
    check: boolean
  ): void {
    const pagesSent = pageReads(fresh);
    const countsSent = fresh.filter((read) => read.kind === "count");
    const calledFirst = this.#firstPageCalled(event, before);
    const owedPage = this.#reader.owePage !== undefined;
    const owed = owedPage || this.#reader.stale !== undefined;
    for (const read of countsSent) {
      if (this.#reader.oweCount !== undefined && read.seq > this.#reader.oweCount)
        this.#reader.oweCount = undefined;
      if (this.#reader.end?.countSeq === "next") {
        this.#reader.end.countSeq = read.seq;
        this.#reader.end.boundary = Math.max(this.#reader.end.boundary, read.seq);
      }
    }
    for (const read of pagesSent) {
      const offset = read.offset ?? 0;
      if (offset === 0) {
        if (check && !calledFirst) {
          fail(
            "I2",
            `${readName(read)} reads the first page again where no refresh, open, press or Retry asks for it`
          );
        }
        const held = event.kind === "access" ? undefined : (after.pages ?? before.pages);
        const byRefresh =
          this.#reader.owePage !== undefined ||
          (event.kind === "open" && this.#reader.stale !== undefined);
        this.#reader.refreshWalk = byRefresh && held !== undefined ? read.seq : undefined;
        this.#reader.openedWalk =
          this.#reader.refreshWalk !== undefined && event.kind === "open" ? read.seq : undefined;
        this.#reader.neededWalk =
          this.#reader.refreshWalk !== undefined &&
          event.kind !== "open" &&
          before.observed.open &&
          !covers(held, Math.max(this.#reader.window, this.#reader.upTo ?? 0))
            ? read.seq
            : undefined;
        this.#reader.refetch =
          held === undefined
            ? undefined
            : {
                extent: after.observed.open ? held.seqs.length * ROWS : ROWS,
                next: ROWS,
                seq: read.seq,
              };
        this.#reader.walkOffsets = new Set([0]);
        this.#reader.reach.set(
          read.seq,
          this.#reader.openedWalk === read.seq ? 0 : this.#reach(after)
        );
        if (held === undefined && this.#reach(after) > this.#reader.window) {
          this.#reader.asked.add(read.seq);
        }
        if (this.#reader.owePage !== undefined && read.seq > this.#reader.owePage)
          this.#reader.owePage = undefined;
        continue;
      }
      if (check && this.#reader.walkOffsets.has(offset)) {
        fail("I2", `offset ${offset} was read twice in one walk (${readName(read)})`);
      }
      this.#reader.walkOffsets.add(offset);
      const walk = this.#reader.refetch;
      if (walk !== undefined) {
        if (check && (offset !== walk.next || offset >= walk.extent)) {
          fail(
            "I2",
            `${readName(read)} is not the next page of the read of the ${walk.extent / ROWS} pages held (expected offset ${walk.next})`
          );
        }
        walk.next = offset + ROWS;
        this.#reader.reach.set(read.seq, this.#reader.reach.get(walk.seq) ?? 0);
        continue;
      }
      const reach = this.#reach(after);
      this.#reader.reach.set(read.seq, reach);
      if (!check) continue;
      const next = (after.pages?.seqs.length ?? 0) * ROWS;
      if (offset !== next) {
        fail("I2", `${readName(read)} is not the page after the ${next / ROWS} pages held`);
      }
      if ((after.pages?.rows.length ?? 0) >= reach) {
        fail("I2", `${readName(read)} reads past the window (it reads up to ${reach} rows)`);
      }
    }

    if (!check) return;

    if (event.kind === "open") this.#checkOpen(before, pagesSent, countsSent, owed);

    const failure = this.#reader.failure;
    if (event.kind === "retry" && failure !== undefined && before.pending.length === 0 && !owed) {
      const first = pagesSent[0];
      if (first !== undefined && first.offset !== failure.restart) {
        fail(
          "I9",
          `a Retry with the failed page@${failure.restart} standing read ${readName(first)}, not the failed page`
        );
      }
    }

    if (event.kind === "fail") {
      const read = this.#sentAt(after, event.seq);
      if (
        read.kind === "page" &&
        !owedPage &&
        read.seq > this.#reader.lastRefresh &&
        pagesSent.length > 0
      ) {
        fail(
          "I9",
          `after the failed ${readName(read)} the list read ${pagesSent.map(readName).join(", ")} on its own`
        );
      }
    }

    if (
      event.kind === "mount" &&
      this.#reader.latestCount !== undefined &&
      this.#reader.stale === undefined
    ) {
      if (pagesSent.length > 0) {
        fail("I13", `a remount sent page reads ${pagesSent.map(readName).join(", ")}`);
      }
      const countPending = before.pending.some((read) => read.kind === "count");
      if (countsSent.length > 1 || (!countPending && countsSent.length !== 1)) {
        fail("I13", `a remount sent ${countsSent.length} count reads, not one`);
      }
    }
  }

  #checkOpen(
    before: Snapshot,
    pagesSent: readonly SentRead[],
    countsSent: readonly SentRead[],
    refreshOwed: boolean
  ): void {
    const idle = before.pending.length === 0;
    if (!idle) return;
    const failure = this.#reader.failure;
    if (failure !== undefined) {
      const first = pagesSent[0];
      if (first === undefined) {
        fail("I9", "an open with a failure standing and nothing in flight sent no page read");
      }
      if (first.offset !== failure.restart && !(refreshOwed && first.offset === 0)) {
        fail(
          "I9",
          `an open with the failed page@${failure.restart} standing read ${readName(first)}, not the failed page`
        );
      }
      return;
    }
    if (!covers(before.pages, this.#reader.window)) {
      if (pagesSent.length === 0) {
        fail("I9", "an open with the window not covered and nothing in flight sent no page read");
      }
      return;
    }
    if (refreshOwed || this.#reader.sinceClose.answered || this.#reader.sinceClose.refreshed)
      return;
    if (pagesSent.length > 0) {
      fail(
        "I9",
        `an open with the window covered, nothing in flight, no failure and no new answer sent ${pagesSent.map(readName).join(", ")}`
      );
    }
    const counts = this.#reader.countFailed === undefined ? 0 : 1;
    if (countsSent.length !== counts) {
      fail(
        "I9",
        `an open with the window covered, nothing in flight and ${counts === 0 ? "no count failure standing" : "a count failure standing"} sent ${countsSent.length} count reads, not ${counts}`
      );
    }
  }

  #silent(): boolean {
    return this.#reader.failure?.refresh === true && this.setup.form === DETAILS;
  }

  #mayMissARow(pages: HeldPages): boolean {
    return this.#silent() && pages.seqs.length > 1;
  }

  #checkPress(press: Press, after: Snapshot): void {
    const { observed, pages } = after;
    const drew = observed.rows.length > press.rowsBefore;
    const failed =
      this.#reader.failure !== undefined && !this.#silent() && observed.retry !== undefined;
    const cleared =
      press.retry && this.#reader.failure === undefined && observed.retry === undefined;
    const exhausted =
      this.#reader.failure === undefined &&
      pages !== undefined &&
      !pages.follows &&
      pages.rows.length <= press.rowsBefore;
    const ended = this.setup.form === DETAILS && observed.more === undefined;
    if (!drew && !failed && !cleared && !exhausted && !ended) {
      fail(
        "I6",
        `a press resolved with ${observed.rows.length} rows drawn as before, no Retry, and Show more ${observed.more === undefined ? "gone" : `still drawn (${observed.more.left ?? "no number"})`}`
      );
    }
  }

  #checkState(
    event: ModelEvent,
    before: Snapshot,
    after: Snapshot,
    latestCountBefore: { readonly seq: number; readonly value: number } | undefined,
    latestPageBefore: number,
    countAnswer: { readonly seq: number; readonly value: number } | undefined
  ): void {
    const { observed, pages, pending } = after;
    const rows = observed.rows.length;
    const answered = this.answered(pages);
    const failure = this.#reader.failure !== undefined;
    const loud = failure && !this.#silent();
    const formed = this.#reader.end !== undefined;
    const end = formed && this.#reader.failure?.restart !== 0;
    const ended = end && pages !== undefined && rows >= pages.rows.length;
    const details = this.setup.form === DETAILS;
    const control = details ? "the margin" : "the header's control";
    const press = this.#reader.press?.gone === true ? undefined : this.#reader.press;
    const pressing = press !== undefined;
    const retrying = press?.stays === true && press.retry;

    if (this.driver.wholeReadTouched()) {
      fail("R8", "the whole read's query cache entry was written");
    }

    if (observed.open || (details && observed.mounted)) {
      if (observed.window !== this.#reader.window) {
        fail(
          "press",
          `the window is ${observed.window} where the presses and Retries answered so far set it to ${this.#reader.window}`
        );
      }
    }

    if (observed.open) {
      const drawn = (pages?.rows ?? []).slice(0, this.#reader.window);
      if (!sameList(observed.rows, drawn)) {
        fail(
          "rows",
          `the rows drawn are [${observed.rows.join(",")}], not the first ${drawn.length} held rows [${drawn.join(",")}] (window ${this.#reader.window})`
        );
      }
    }

    if (observed.open && pending.length === 0 && !failure) {
      const expected = this.server.list.slice(
        0,
        Math.min(this.#reader.window, this.server.list.length)
      );
      if (!sameList(observed.rows, expected)) {
        fail(
          "I1",
          `with nothing in flight and no failure the rows drawn are [${observed.rows.join(",")}], not the first ${expected.length} of the server's list [${expected.join(",")}] (window ${this.#reader.window})`
        );
      }
    }

    const first = pages?.seqs[0];
    if (observed.open && first !== undefined && pageReads(pending).length === 0) {
      const missing = this.server.listedSince(first).filter((row) => !observed.rows.includes(row));
      if (missing.length > 0 && observed.more === undefined && observed.retry === undefined) {
        fail(
          "I14",
          `with no page read out the list does not draw [${missing.join(",")}], listed since the first held page was sent, and offers neither Show more nor Retry`
        );
      }
    }

    if (observed.open && press?.stays === true) {
      const held = retrying
        ? (observed.failedAt === "footer" || observed.rows.length === 0) &&
          observed.retry?.busy === true
        : observed.more?.disabled === true;
      if (!held) {
        fail(
          "held",
          `${retrying ? "Retry in Show more's place" : "Show more"} was pressed, its press is out, and it does not stand held`
        );
      }
    }

    if (observed.open && pageReads(pending).length === 0) {
      const standing =
        observed.more?.disabled === true
          ? "Show more"
          : observed.retry?.busy === true
            ? "Retry"
            : undefined;
      if (standing !== undefined) {
        fail("ends", `${standing} stands held, and no page read is out`);
      }
    }

    if (observed.open && loud && !(observed.unavailable && observed.retry !== undefined)) {
      fail(
        "I3",
        `a failed page read with no later page answer draws ${observed.unavailable ? "" : "no "}"Referenced by unavailable." and ${observed.retry === undefined ? "no " : ""}Retry`
      );
    }
    if (observed.open && this.#silent() && (observed.unavailable || observed.retry !== undefined)) {
      fail(
        "I3",
        `after a refresh's failed page read over held pages the list draws ${observed.unavailable ? '"Referenced by unavailable."' : "no line"} and ${observed.retry === undefined ? "no Retry" : "Retry"}, not the held rows alone`
      );
    }
    if (observed.open && observed.retries > 1) {
      fail("I3", `the list draws ${observed.retries} Retry controls for one failure`);
    }

    if (observed.open && loud && observed.retries === 1 && pages !== undefined) {
      const place = this.#reader.failure?.refresh === true ? "line" : "footer";
      if (observed.failedAt !== place) {
        const where = (at: Observed["failedAt"]) =>
          at === "line" ? "above the rows" : at === "footer" ? "in Show more's place" : "nowhere";
        fail(
          "I3",
          `the list draws "Referenced by unavailable." with Retry ${where(observed.failedAt)}, not ${where(place)} (${place === "line" ? "a refresh's failure" : "the list's own read failed over held pages"})`
        );
      }
    }

    const loading =
      observed.open &&
      pages === undefined &&
      pageReads(pending).length > 0 &&
      !failure &&
      !retrying;
    if (observed.loading !== loading) {
      fail(
        "loading",
        `the list ${observed.loading ? "draws" : "does not draw"} "Loading references…" (${loading ? "no pages held, a page read out and no failure standing" : observed.open && failure ? "a failure standing" : "nothing loading"})`
      );
    }
    if (observed.filling === true && pageReads(pending).length === 0) {
      fail("loading", "the list waits for its rows with no page read out");
    }
    if (observed.filling === false && pages === undefined && pageReads(pending).length > 0) {
      fail("loading", "the list does not wait for its rows with no pages held and a page read out");
    }
    const empty = observed.open && pages !== undefined && pages.rows.length === 0 && !pages.follows;
    if (observed.empty !== empty) {
      fail(
        "empty",
        `the list ${observed.empty ? "draws" : "does not draw"} "Nothing references this yet."`
      );
    }

    if (!details && observed.more?.left !== undefined) {
      fail("header", `the header's Show more names ${observed.more.left}`);
    }

    if (details && observed.open && pages !== undefined && !ended && !loud && !retrying) {
      if (answered !== undefined && answered > rows) {
        if (observed.more?.left !== answered - rows) {
          fail(
            (formed && !end) || this.#reader.lifted ? "I10" : "I4",
            `the answered count ${answered} less the ${rows} rows drawn is ${answered - rows}, and Show more ${observed.more === undefined ? "is not drawn" : `names ${observed.more.left ?? "no number"}`}`
          );
        }
      } else if (observed.more?.left !== undefined) {
        fail(
          "I4",
          `Show more names ${observed.more.left} where the answered count ${answered ?? "(none)"} is not above the ${rows} rows drawn`
        );
      }
    }

    if (observed.mounted && observed.listed !== answered) {
      fail(
        details ? "I5" : "header",
        `${control} names ${observed.listed ?? "no number"}, not the answered count ${answered ?? "(none)"}`
      );
    }
    if (
      details &&
      observed.more?.left !== undefined &&
      observed.more.left !== (answered ?? 0) - rows
    ) {
      fail(
        "I5",
        `Show more names ${observed.more.left}, not the answered count ${answered ?? "(none)"} less ${rows} rows`
      );
    }

    if (countAnswer !== undefined) {
      if (
        !sameList(before.observed.rows, observed.rows) ||
        before.observed.window !== observed.window
      ) {
        fail(
          "I7",
          `the count's arrival moved the rows drawn from [${before.observed.rows.join(",")}] to [${observed.rows.join(",")}]`
        );
      }
    }

    const firstPage = this.#reader.latestPage.get(0) ?? 0;
    if (firstPage > lastCountOf(after.sent)) {
      const waiting = pending.some((read) => read.kind === "count" && read.seq < firstPage);
      if (!waiting)
        fail("I8", `the answered first-page read #${firstPage} is followed by no count read`);
    }

    if (details && observed.open && ended && observed.more !== undefined) {
      fail(
        "I10",
        `after the read again ended the control, Show more stands again (${observed.more.left ?? "no number"}) with ${rows} rows drawn and no later answer that differs`
      );
    }

    if (observed.open && pages !== undefined && pages.rows.length > rows && !loud && !retrying) {
      if (observed.more === undefined) {
        fail(
          "I11",
          `the pages hold ${pages.rows.length} rows and ${rows} are drawn, and no Show more stands`
        );
      }
      if (observed.more.disabled && !pressing) {
        fail(
          "I11",
          `the pages hold ${pages.rows.length} rows and ${rows} are drawn, and Show more takes no press with no press out`
        );
      }
    }

    if (details && observed.open && pages !== undefined && !ended && !loud && !retrying) {
      const follows = pages.rows.length > rows || pages.follows;
      const again = this.#mayMissARow(pages);
      const above = answered !== undefined && answered > rows;
      if (!follows && !again && !above && observed.more !== undefined && press?.stays !== true) {
        fail(
          "I11",
          `Show more stands with all ${rows} held rows drawn, no page after them, no count above them and no failed refresh over more than one page`
        );
      }
      if ((follows || again) && !above) {
        if (observed.more === undefined) {
          fail(
            "I11",
            follows
              ? `the held pages say a row follows the ${rows} rows drawn, and no Show more stands`
              : `a failed refresh stands over the ${pages.seqs.length} pages held, and no Show more stands`
          );
        }
        if (observed.more.left !== undefined) {
          fail(
            "I11",
            `Show more names ${observed.more.left} where the answered count is ${answered ?? "none"}`
          );
        }
        if (observed.more.disabled && !pressing) {
          fail("I11", "Show more stands but takes no press with no press out");
        }
      }
    }

    if (observed.open && pending.length === 0 && !failure) {
      if (this.#reader.owePage !== undefined)
        fail("I12", "a refresh's first-page read was never sent");
      if (this.#reader.oweCount !== undefined) fail("I12", "a refresh's count read was never sent");
    }

    if (event.kind === "answer") {
      const read = this.#sentAt(after, event.seq);
      const newer =
        read.kind === "count"
          ? latestCountBefore !== undefined && latestCountBefore.seq > read.seq
          : latestPageBefore > read.seq;
      if (newer && JSON.stringify(before.observed) !== JSON.stringify(observed)) {
        fail(
          "sent later",
          `${readName(read)} answered after a later-sent read of its kind and changed what is drawn`
        );
      }
    }
  }

  key(): string {
    const { observed, pages, pending, sent } = this.snapshot();
    const marks = new Set<number>();
    const mark = (value: number | undefined) => {
      if (value !== undefined) marks.add(value);
    };
    for (const seq of pages?.seqs ?? []) mark(seq);
    for (const read of pending) mark(read.seq);
    const end = this.#reader.end;
    const walk =
      pageReads(pending).length > 0
        ? pageReads(sent)
            .filter((read) => read.offset === 0)
            .at(-1)?.seq
        : undefined;
    const paired =
      walk === undefined
        ? undefined
        : sent.find((read) => read.kind === "count" && read.seq > walk);
    const from = Math.min(end?.first ?? sent.length, walk ?? sent.length);
    const counts = [...this.#reader.countAnswers].filter(([seq]) => seq > from);
    for (const value of [
      this.#reader.latestCount?.seq,
      this.#reader.countFailed,
      this.#reader.failure?.seq,
      this.#reader.refreshWalk,
      this.#reader.openedWalk,
      this.#reader.neededWalk,
      this.#reader.refetch?.seq,
      this.#reader.press?.seqBefore,
      typeof end?.countSeq === "number" ? end.countSeq : undefined,
      end?.boundary,
      end?.first,
      this.#reader.owePage,
      this.#reader.oweCount,
      this.#reader.stale,
      this.#reader.lastRefresh,
      this.#reader.since,
      lastCountOf(sent),
      sent.length,
      ...this.#reader.latestPage.values(),
      walk,
      paired?.seq,
      ...counts.map(([seq]) => seq),
    ]) {
      mark(value);
    }
    const ordered = [...marks].sort((a, b) => a - b);
    const rank = (value: number | undefined) =>
      value === undefined ? null : ordered.indexOf(value);
    const press = this.#reader.press;
    return JSON.stringify([
      observed,
      pages === undefined ? null : [pages.rows, pages.follows, pages.seqs.map(rank)],
      pending.map((read) => [read.kind, read.offset ?? null, rank(read.seq)]),
      this.server.list,
      [pages?.seqs[0], walk].map((read) =>
        read === undefined ? null : this.server.list.length - this.server.listedSince(read).length
      ),
      this.server.skew,
      this.#reader.window,
      this.#reader.latestCount === undefined
        ? null
        : [this.#reader.latestCount.value, rank(this.#reader.latestCount.seq)],
      rank(this.#reader.countFailed),
      this.#reader.failure === undefined
        ? null
        : [
            rank(this.#reader.failure.seq),
            this.#reader.failure.again ?? null,
            this.#reader.failure.refresh,
            this.#reader.failure.restart,
            this.#reader.failure.target ?? null,
          ],
      rank(this.#reader.refreshWalk),
      rank(this.#reader.openedWalk),
      rank(this.#reader.neededWalk),
      this.#reader.upTo ?? null,
      pageReads(pending).map((read) => [
        this.#reader.reach.get(read.seq) ?? null,
        this.#reader.asked.has(read.seq),
      ]),
      this.#reader.refetch === undefined
        ? null
        : [rank(this.#reader.refetch.seq), this.#reader.refetch.next, this.#reader.refetch.extent],
      [...this.#reader.walkOffsets].sort((a, b) => a - b),
      press === undefined
        ? null
        : [
            press.retry,
            press.stays,
            press.rowsBefore,
            press.target,
            press.again,
            press.joined,
            press.gone,
            press.margin === this.#margins,
            rank(press.seqBefore),
          ],
      end === undefined
        ? null
        : [
            end.rows,
            end.count ?? null,
            end.acted ?? null,
            typeof end.countSeq === "number" ? rank(end.countSeq) : (end.countSeq ?? null),
            rank(end.boundary),
            rank(end.first),
          ],
      [rank(walk), rank(paired?.seq), paired?.outcome ?? null],
      counts.map(([seq, value]) => [rank(seq), value]),
      [
        rank(this.#reader.owePage),
        rank(this.#reader.oweCount),
        rank(this.#reader.stale),
        rank(this.#reader.lastRefresh),
      ],
      rank(this.#reader.since),
      [rank(lastCountOf(sent)), rank(sent.length)],
      [...this.#reader.latestPage.entries()]
        .sort(([a], [b]) => a - b)
        .map(([offset, seq]) => [offset, rank(seq)]),
      this.#reader.sinceClose,
      this.#reader.lifted,
      this.#reader.again ?? null,
      this.#asks.key(),
    ]);
  }
}
