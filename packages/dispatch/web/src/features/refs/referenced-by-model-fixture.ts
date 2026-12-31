import { jest } from "bun:test";
import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { markCorrectedPost } from "../../api/corrected-post";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, GraphEdge } from "../../api/types";
import {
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
  | { readonly kind: "add-first" }
  | { readonly kind: "add-last" }
  | { readonly kind: "close" }
  | { readonly kind: "count-refresh" }
  | { readonly kind: "edit" }
  | { readonly kind: "evict" }
  | { readonly kind: "mount" }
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
  "add-first",
  "add-last",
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

  added(): number {
    this.#next += 1;
    return this.#next;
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
  return pages !== undefined && (pages.seqs.length * ROWS >= window || !pages.follows);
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
  readonly seqBefore: number;
  readonly acted: number | undefined;
}

interface Failure {
  readonly seq: number;
  readonly restart: number;
  readonly again: boolean;
  readonly refresh: boolean;
  readonly target: number;
}

export class Model {
  readonly driver: Driver;
  readonly setup: Setup;
  readonly server: Server;
  checking = false;
  #window = ROWS;
  #latestCount: { readonly seq: number; readonly value: number } | undefined;
  readonly #countAnswers = new Map<number, number>();
  #countFailed: number | undefined;
  readonly #latestPage = new Map<number, number>();
  #failure: Failure | undefined;
  #refreshWalk: number | undefined;
  #joinedWalk: number | undefined;
  #upTo: number | undefined;
  #refetch: { readonly seq: number; next: number; readonly extent: number } | undefined;
  #walkOffsets = new Set<number>();
  #press: Press | undefined;
  #again: Again | undefined;
  #end: End | undefined;
  #lifted = false;
  #acted: number | undefined;
  #owePage: number | undefined;
  #oweCount: number | undefined;
  #stale: number | undefined;
  #sinceClose = { answered: false, refreshed: false };
  #lastRefresh = 0;
  #edits = 0;
  #reader = 0;
  #margins = 0;

  constructor(driver: Driver, setup: Setup, rows: number) {
    this.driver = driver;
    this.setup = setup;
    this.server = new Server(rows);
  }

  get window(): number {
    return this.#window;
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
    const latest = this.#latestCount;
    if (latest === undefined) return undefined;
    return first === undefined || latest.seq > first ? latest.value : undefined;
  }

  enabled(): ModelEvent[] {
    const { observed, pages, pending } = this.snapshot();
    const events: ModelEvent[] = [];
    if (observed.mounted && !observed.open) events.push({ kind: "open" });
    if (observed.open) events.push({ kind: "close" });
    events.push({ kind: observed.mounted ? "unmount" : "mount" });
    const idle = this.#press === undefined;
    if (observed.open && observed.more !== undefined && !observed.more.disabled && idle) {
      events.push({ kind: "press" });
    }
    if (observed.open && observed.retry !== undefined && !observed.retry.busy && idle) {
      events.push({ kind: "retry" });
    }
    events.push({ kind: "add-first" }, { kind: "add-last" });
    if (this.server.list.length > 1) events.push({ kind: "remove-first" });
    events.push({ kind: "count-refresh" });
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
        this.server.list.unshift(this.server.added());
        await this.driver.run(refresh);
        break;
      case "add-last":
        this.server.list.push(this.server.added());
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
    this.#update(event, before, this.snapshot());
  }

  #update(event: ModelEvent, before: Snapshot, after: Snapshot): void {
    const check = this.checking;
    const details = this.setup.form === DETAILS;
    const fresh = after.sent.slice(before.sent.length);
    const settledRead =
      event.kind === "answer" || event.kind === "fail" ? this.#sentAt(after, event.seq) : undefined;
    const refreshWalkBefore = this.#refreshWalk;
    const latestCountBefore = this.#latestCount;
    const latestPageBefore =
      event.kind === "answer" && settledRead?.kind === "page"
        ? (this.#latestPage.get(settledRead.offset ?? 0) ?? 0)
        : 0;
    const pressBefore = this.#press;
    const replaced = event.kind === "edit";
    if (event.kind === "sign-out") this.#signedOut(before.sent.length);

    if (REFRESHES.includes(event.kind) || replaced) {
      this.#owePage = before.sent.length;
      this.#stale ??= before.sent.length;
      this.#lastRefresh = before.sent.length;
      this.#sinceClose.refreshed = true;
    }
    if (REFRESHES.includes(event.kind) || event.kind === "count-refresh") {
      this.#oweCount = before.sent.length;
      this.#sinceClose.refreshed = true;
    }
    if (event.kind === "close" || event.kind === "unmount") {
      this.#sinceClose = { answered: false, refreshed: false };
      this.#joinedWalk = undefined;
      this.#upTo = undefined;
    }
    if ((event.kind === "close" || event.kind === "unmount") && this.#press !== undefined) {
      this.#press.gone = true;
    }
    if (event.kind === "mount") this.#margins += 1;
    if (event.kind === "mount" && details) this.#window = ROWS;
    if (event.kind === "open" && !details) this.#window = ROWS;
    if ((event.kind === "press" || event.kind === "retry") && pressBefore === undefined) {
      const press = this.#pressOf(event.kind, before);
      this.#press = press;
      if (press.again) {
        if (!press.retry) this.#acted = this.answered(before.pages);
        this.#again = {
          acted: this.#acted,
          rowsBefore: press.rowsBefore,
          seqBefore: press.seqBefore,
        };
      }
    }

    if (event.kind === "evict") {
      this.#refetch = undefined;
      this.#walkOffsets = new Set();
      this.#again = undefined;
      if (this.#failure?.refresh === true) this.#failure = undefined;
      else if (this.#failure !== undefined) this.#failure = { ...this.#failure, restart: 0 };
    }
    for (const read of pageReads(before.pending)) {
      if (this.#sentAt(after, read.seq).outcome !== "aborted") continue;
      if (this.#refetch !== undefined && read.seq >= this.#refetch.seq) this.#refetch = undefined;
      if (this.#refreshWalk !== undefined && read.seq >= this.#refreshWalk) {
        this.#refreshWalk = undefined;
      }
      this.#walkOffsets = new Set();
    }

    let countAnswer: { readonly seq: number; readonly value: number } | undefined;
    if (settledRead !== undefined && settledRead.seq > this.#reader) {
      const read = settledRead;
      this.#sinceClose.answered ||= event.kind === "answer";
      if (read.kind === "count" && event.kind === "answer") {
        countAnswer = { seq: read.seq, value: this.server.count() };
        this.#countAnswers.set(read.seq, countAnswer.value);
        if (this.#latestCount === undefined || read.seq > this.#latestCount.seq) {
          this.#latestCount = countAnswer;
        }
        if (this.#countFailed !== undefined && read.seq > this.#countFailed) {
          this.#countFailed = undefined;
        }
      }
      if (read.kind === "count" && event.kind === "fail") {
        if ((this.#latestCount?.seq ?? 0) < read.seq) {
          this.#countFailed = Math.max(this.#countFailed ?? 0, read.seq);
        }
      }
      if (read.kind === "count" && this.#end !== undefined && this.#end.countSeq === read.seq) {
        this.#end.count = event.kind === "answer" ? this.server.count() : this.#end.acted;
      }
      if (read.kind === "page" && event.kind === "answer") {
        const offset = read.offset ?? 0;
        this.#latestPage.set(offset, Math.max(this.#latestPage.get(offset) ?? 0, read.seq));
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
    const held = this.#end;
    if (
      held?.count === "pending" &&
      typeof held.countSeq === "number" &&
      this.#sentAt(after, held.countSeq).outcome === "aborted"
    ) {
      held.count = held.acted;
    }
    this.#liftOnCount();

    this.#resolvePress(event, before, after, committed, check);
    if (this.#refreshWalk === undefined) this.#joinedWalk = undefined;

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
    const pressOut =
      pressBefore !== undefined || (this.#joinedWalk !== undefined && read.seq >= this.#joinedWalk);
    const openWaiting = before.observed.open && !covers(before.pages, this.#window);
    const silent = refreshRead && !pressOut && !openWaiting;
    if (check && silent && !sameList(before.observed.rows, after.observed.rows)) {
      fail(
        "I3",
        `a refresh's failed ${readName(read)} over held pages moved the rows drawn from [${before.observed.rows.join(",")}] to [${after.observed.rows.join(",")}]`
      );
    }
    const inWalk = this.#refetch !== undefined && read.seq >= this.#refetch.seq;
    const loud = this.#failure !== undefined && !this.#failure.refresh;
    this.#upTo = undefined;
    const restart = refreshRead || inWalk || read.offset === 0 ? 0 : (read.offset ?? 0);
    this.#failure = {
      again: this.#again !== undefined,
      refresh: silent && !loud,
      restart,
      seq: read.seq,
      target:
        restart === 0
          ? Math.max(
              this.#window,
              pressOut ? (pressBefore?.target ?? 0) : 0,
              this.#failure?.target ?? 0
            )
          : restart + ROWS,
    };
    this.#refetch = undefined;
    this.#walkOffsets = new Set();
    this.#again = undefined;
    if (this.#refreshWalk === refreshWalkBefore) this.#refreshWalk = undefined;
  }

  #took(pages: HeldPages, sent: readonly SentRead[]): void {
    const newest = Math.max(...pages.seqs.map((seq) => seq ?? 0));
    const failure = this.#failure;
    if (failure !== undefined && newest > failure.seq) {
      this.#failure = undefined;
      this.#upTo = failure.target;
    }
    if (this.#upTo !== undefined && covers(pages, this.#upTo)) this.#upTo = undefined;
    const first = pages.seqs[0] ?? 0;
    if (this.#refreshWalk !== undefined && first >= this.#refreshWalk) {
      this.#refreshWalk = undefined;
    }
    if (this.#refetch !== undefined && first >= this.#refetch.seq) this.#refetch = undefined;
    if (this.#stale !== undefined && first > this.#stale) this.#stale = undefined;
    const end = this.#end;
    if (
      end !== undefined &&
      first > end.first &&
      (pages.follows || !sameList(pages.rows, end.rows))
    ) {
      this.#end = undefined;
      this.#lifted = true;
    }
    const again = this.#again;
    this.#again = undefined;
    if (
      again !== undefined &&
      this.#failure === undefined &&
      !pages.follows &&
      pages.rows.length <= again.rowsBefore
    ) {
      const counted = sent.find((read) => read.kind === "count" && read.seq > first);
      this.#lifted = false;
      this.#end = {
        acted: again.acted,
        boundary: Math.max(newest, counted?.seq ?? 0),
        count:
          counted === undefined || counted.outcome === "pending"
            ? "pending"
            : (this.#countAnswers.get(counted.seq) ?? again.acted),
        countSeq: counted?.seq ?? "next",
        first,
        rows: pages.rows,
      };
    }
  }

  #liftOnCount(): void {
    const end = this.#end;
    if (end === undefined || typeof end.count !== "number") return;
    for (const [seq, value] of this.#countAnswers) {
      if (seq > end.first && seq !== end.countSeq && value !== end.count) {
        this.#end = undefined;
        this.#lifted = true;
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
    const press = this.#press;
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
    if (made && took && sentNone && (press.joined || !pending)) {
      if (press.joined && pending) this.#joinedWalk = this.#refreshWalk;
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
        this.#press = undefined;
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
    this.#press = undefined;
    if (press.gone) {
      if (
        answered &&
        this.setup.form === DETAILS &&
        after.observed.open &&
        press.margin === this.#margins
      ) {
        this.#window = Math.max(this.#window, press.target);
      }
      return;
    }
    if (answered) this.#window = Math.max(this.#window, press.target);
    if (check) this.#checkPress(press, after);
  }

  #signedOut(reader: number): void {
    this.#reader = reader;
    this.#window = ROWS;
    this.#latestCount = undefined;
    this.#countAnswers.clear();
    this.#countFailed = undefined;
    this.#latestPage.clear();
    this.#failure = undefined;
    this.#refreshWalk = undefined;
    this.#joinedWalk = undefined;
    this.#upTo = undefined;
    this.#refetch = undefined;
    this.#walkOffsets = new Set();
    this.#press = undefined;
    this.#again = undefined;
    this.#end = undefined;
    this.#lifted = false;
    this.#acted = undefined;
    this.#owePage = undefined;
    this.#oweCount = undefined;
    this.#stale = undefined;
    this.#sinceClose = { answered: false, refreshed: false };
    this.#lastRefresh = 0;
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
        ? this.#failure?.again === true
        : this.setup.form === DETAILS &&
          before.pages !== undefined &&
          !before.pages.follows &&
          before.pages.rows.length === rows &&
          answered !== undefined &&
          answered > rows;
    return {
      again,
      gone: false,
      joined: this.#refreshWalk !== undefined,
      margin: this.#margins,
      retry: kind === "retry",
      rowsBefore: rows,
      seqBefore: before.sent.length,
      stays: kind === "press" || before.observed.failedAt === "footer",
      target: kind === "retry" ? (this.#failure?.target ?? this.#window) : this.#window + ROWS,
    };
  }

  #firstPageCalled(event: ModelEvent, before: Snapshot): boolean {
    if (this.#owePage !== undefined) return true;
    if (before.pages === undefined) return true;
    const opened = event.kind === "open";
    const pressed = event.kind === "press" || event.kind === "retry";
    if (opened && (this.#stale !== undefined || this.#sinceClose.answered)) return true;
    if ((opened || pressed) && this.#failure !== undefined && this.#failure.restart === 0) {
      return true;
    }
    if (pressed && this.#press?.again === true) return true;
    if (event.kind === "press" && this.#failure?.refresh === true) return true;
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
    const owedPage = this.#owePage !== undefined;
    const owed = owedPage || this.#stale !== undefined;
    for (const read of countsSent) {
      if (this.#oweCount !== undefined && read.seq > this.#oweCount) this.#oweCount = undefined;
      if (this.#end?.countSeq === "next") {
        this.#end.countSeq = read.seq;
        this.#end.boundary = Math.max(this.#end.boundary, read.seq);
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
        const held = after.pages ?? before.pages;
        const byRefresh =
          this.#owePage !== undefined || (event.kind === "open" && this.#stale !== undefined);
        this.#refreshWalk = byRefresh && held !== undefined ? read.seq : undefined;
        this.#refetch =
          held === undefined
            ? undefined
            : {
                extent: after.observed.open ? held.seqs.length * ROWS : ROWS,
                next: ROWS,
                seq: read.seq,
              };
        this.#walkOffsets = new Set([0]);
        if (this.#owePage !== undefined && read.seq > this.#owePage) this.#owePage = undefined;
        continue;
      }
      if (check && this.#walkOffsets.has(offset)) {
        fail("I2", `offset ${offset} was read twice in one walk (${readName(read)})`);
      }
      this.#walkOffsets.add(offset);
      const walk = this.#refetch;
      if (walk !== undefined) {
        if (check && (offset !== walk.next || offset >= walk.extent)) {
          fail(
            "I2",
            `${readName(read)} is not the next page of the read of the ${walk.extent / ROWS} pages held (expected offset ${walk.next})`
          );
        }
        walk.next = offset + ROWS;
        continue;
      }
      if (!check) continue;
      const next = (after.pages?.seqs.length ?? 0) * ROWS;
      if (offset !== next) {
        fail("I2", `${readName(read)} is not the page after the ${next / ROWS} pages held`);
      }
      const press = this.#press;
      const bound = Math.max(
        after.observed.open ? Math.max(this.#window, this.#upTo ?? 0) : 0,
        press !== undefined && (!press.gone || after.observed.open) ? press.target : 0,
        this.#failure === undefined ? 0 : this.#failure.restart + ROWS
      );
      if (offset >= bound) {
        fail("I2", `${readName(read)} reads past the window (it reads up to ${bound} rows)`);
      }
    }

    if (!check) return;

    if (event.kind === "open") this.#checkOpen(before, pagesSent, countsSent, owed);

    const failure = this.#failure;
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
        read.seq > this.#lastRefresh &&
        pagesSent.length > 0
      ) {
        fail(
          "I9",
          `after the failed ${readName(read)} the list read ${pagesSent.map(readName).join(", ")} on its own`
        );
      }
    }

    if (event.kind === "mount" && this.#latestCount !== undefined && this.#stale === undefined) {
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
    const failure = this.#failure;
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
    if (!covers(before.pages, this.#window)) {
      if (pagesSent.length === 0) {
        fail("I9", "an open with the window not covered and nothing in flight sent no page read");
      }
      return;
    }
    if (this.#sinceClose.answered || this.#sinceClose.refreshed) return;
    if (pagesSent.length > 0) {
      fail(
        "I9",
        `an open with the window covered, nothing in flight, no failure and no new answer sent ${pagesSent.map(readName).join(", ")}`
      );
    }
    const counts = this.#countFailed === undefined ? 0 : 1;
    if (countsSent.length !== counts) {
      fail(
        "I9",
        `an open with the window covered, nothing in flight and ${counts === 0 ? "no count failure standing" : "a count failure standing"} sent ${countsSent.length} count reads, not ${counts}`
      );
    }
  }

  #silent(): boolean {
    return this.#failure?.refresh === true && this.setup.form === DETAILS;
  }

  #checkPress(press: Press, after: Snapshot): void {
    const { observed, pages } = after;
    const drew = observed.rows.length > press.rowsBefore;
    const failed = this.#failure !== undefined && !this.#silent() && observed.retry !== undefined;
    const cleared = press.retry && this.#failure === undefined && observed.retry === undefined;
    const exhausted =
      this.#failure === undefined &&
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
    const failure = this.#failure !== undefined;
    const loud = failure && !this.#silent();
    const end = this.#end !== undefined;
    const details = this.setup.form === DETAILS;
    const control = details ? "the margin" : "the header's control";
    const press = this.#press?.gone === true ? undefined : this.#press;
    const pressing = press !== undefined;
    const retrying = press?.stays === true && press.retry;

    if (this.driver.wholeReadTouched()) {
      fail("R8", "the whole read's query cache entry was written");
    }

    if (observed.open || (details && observed.mounted)) {
      if (observed.window !== this.#window) {
        fail(
          "press",
          `the window is ${observed.window} where the presses and Retries answered so far set it to ${this.#window}`
        );
      }
    }

    if (observed.open) {
      const drawn = (pages?.rows ?? []).slice(0, this.#window);
      if (!sameList(observed.rows, drawn)) {
        fail(
          "rows",
          `the rows drawn are [${observed.rows.join(",")}], not the first ${drawn.length} held rows [${drawn.join(",")}] (window ${this.#window})`
        );
      }
    }

    if (observed.open && pending.length === 0 && !failure) {
      const expected = this.server.list.slice(0, Math.min(this.#window, this.server.list.length));
      if (!sameList(observed.rows, expected)) {
        fail(
          "I1",
          `with nothing in flight and no failure the rows drawn are [${observed.rows.join(",")}], not the first ${expected.length} of the server's list [${expected.join(",")}] (window ${this.#window})`
        );
      }
    }

    if (observed.open && press?.stays === true) {
      const held = retrying
        ? observed.failedAt === "footer" && observed.retry?.busy === true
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
      const place = this.#failure?.refresh === true ? "line" : "footer";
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
      observed.open && pages === undefined && pageReads(pending).length > 0 && !failure;
    if (observed.loading !== loading) {
      fail(
        "loading",
        `the list ${observed.loading ? "draws" : "does not draw"} "Loading references…" (${loading ? "no pages held, a page read out and no failure standing" : observed.open && failure ? "a failure standing" : "nothing loading"})`
      );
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

    if (details && observed.open && pages !== undefined && !end && !loud && !retrying) {
      if (answered !== undefined && answered > rows) {
        if (observed.more?.left !== answered - rows) {
          fail(
            this.#lifted ? "I10" : "I4",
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

    const firstPage = this.#latestPage.get(0) ?? 0;
    if (firstPage > lastCountOf(after.sent)) {
      const waiting = pending.some((read) => read.kind === "count" && read.seq < firstPage);
      if (!waiting)
        fail("I8", `the answered first-page read #${firstPage} is followed by no count read`);
    }

    if (
      details &&
      observed.open &&
      end &&
      pages !== undefined &&
      rows >= pages.rows.length &&
      observed.more !== undefined
    ) {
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

    if (details && observed.open && pages !== undefined && !end && !loud && !retrying) {
      const follows = pages.rows.length > rows || pages.follows;
      if (follows && (answered === undefined || answered <= rows)) {
        if (observed.more === undefined) {
          fail(
            "I11",
            `the held pages say a row follows the ${rows} rows drawn, and no Show more stands`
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
      if (this.#owePage !== undefined) fail("I12", "a refresh's first-page read was never sent");
      if (this.#oweCount !== undefined) fail("I12", "a refresh's count read was never sent");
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
    const end = this.#end;
    for (const value of [
      this.#latestCount?.seq,
      this.#countFailed,
      this.#failure?.seq,
      this.#refreshWalk,
      this.#joinedWalk,
      this.#refetch?.seq,
      this.#press?.seqBefore,
      this.#again?.seqBefore,
      typeof end?.countSeq === "number" ? end.countSeq : undefined,
      end?.boundary,
      end?.first,
      this.#owePage,
      this.#oweCount,
      this.#stale,
      this.#lastRefresh,
      this.#reader,
      lastCountOf(sent),
      sent.length,
      ...this.#latestPage.values(),
      ...[...this.#countAnswers.keys()].filter((seq) => end !== undefined && seq > end.first),
    ]) {
      mark(value);
    }
    const ordered = [...marks].sort((a, b) => a - b);
    const rank = (value: number | undefined) =>
      value === undefined ? null : ordered.indexOf(value);
    const press = this.#press;
    return JSON.stringify([
      observed,
      pages === undefined ? null : [pages.rows, pages.follows, pages.seqs.map(rank)],
      pending.map((read) => [read.kind, read.offset ?? null, rank(read.seq)]),
      this.server.list,
      this.server.skew,
      this.#window,
      this.#latestCount === undefined
        ? null
        : [this.#latestCount.value, rank(this.#latestCount.seq)],
      rank(this.#countFailed),
      this.#failure === undefined
        ? null
        : [
            rank(this.#failure.seq),
            this.#failure.again,
            this.#failure.refresh,
            this.#failure.restart,
            this.#failure.target,
          ],
      rank(this.#refreshWalk),
      rank(this.#joinedWalk),
      this.#upTo ?? null,
      this.#refetch === undefined
        ? null
        : [rank(this.#refetch.seq), this.#refetch.next, this.#refetch.extent],
      [...this.#walkOffsets].sort((a, b) => a - b),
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
            [...this.#countAnswers]
              .filter(([seq]) => seq > end.first)
              .map(([seq, value]) => [rank(seq), value]),
          ],
      [rank(this.#owePage), rank(this.#oweCount), rank(this.#stale), rank(this.#lastRefresh)],
      rank(this.#reader),
      [rank(lastCountOf(sent)), rank(sent.length)],
      [...this.#latestPage.entries()]
        .sort(([a], [b]) => a - b)
        .map(([offset, seq]) => [offset, rank(seq)]),
      this.#sinceClose,
      this.#lifted,
      this.#acted ?? null,
      this.#again === undefined ? null : [this.#again.rowsBefore, rank(this.#again.seqBefore)],
    ]);
  }
}
