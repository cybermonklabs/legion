import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { GraphEdge } from "../../api/types";
import {
  CITATION,
  comment,
  DETAILS,
  type Form,
  fixtureReadOf,
  HEADER,
  type HeldRead,
  ISSUE,
  pagesKey,
  REFERENCE,
  type Reads,
  type SentRead,
} from "./referenced-by-list-fixture";

const ROWS = 20;

export const WHOLE_READ_KEY = ["references", "to", REFERENCE] as const;

export const countKey = (form: Form) => ["referenced-by-count", REFERENCE, form.surface];

/** Turns until the signature holds still twice; each turn runs the microtasks and moves fake time a second, so a refresh the scheduler holds back is sent inside the event that owes it. */
export async function settled(signature: () => string, turn: () => Promise<void>): Promise<void> {
  let last = "";
  for (let round = 0, calm = 0; calm < 2; round += 1) {
    if (round === 200) throw new Error("the read state did not settle within 200 turns");
    await turn();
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

export interface Setup {
  readonly name: string;
  readonly group: string;
  readonly form: Form;
  readonly rows: number;
  readonly counted: number;
  readonly skew: number;
  readonly window: number;
  readonly evicted: boolean;
}

const LISTS = [
  { counted: 20, group: "20", label: "20 rows", rows: 20, skew: 0 },
  { counted: 21, group: "21", label: "21 rows", rows: 21, skew: 0 },
  { counted: 40, group: "40", label: "40 rows", rows: 40, skew: 0 },
  {
    counted: 46,
    group: "45c46+",
    label: "45 rows counted 46, the server counting 46",
    rows: 45,
    skew: 1,
  },
  {
    counted: 46,
    group: "45c46=",
    label: "45 rows counted 46, the server counting 45",
    rows: 45,
    skew: 0,
  },
  { counted: 30, group: "45c30", label: "45 rows counted 30", rows: 45, skew: 0 },
  { counted: 53, group: "53", label: "53 rows", rows: 53, skew: 0 },
  { counted: 65, group: "65", label: "65 rows", rows: 65, skew: 0 },
] as const;

/** Details' setups, then the header's. */
export const SETUPS: readonly Setup[] = [DETAILS, HEADER].flatMap((form) =>
  LISTS.flatMap((list) =>
    [20, 40, 60].flatMap((window) =>
      [false, true].map((evicted) => ({
        counted: list.counted,
        evicted,
        form,
        group: list.group,
        name: `${form === DETAILS ? "Details" : "the header"}, ${list.label}, window ${window}, pages ${evicted ? "evicted" : "held"}`,
        rows: list.rows,
        skew: list.skew,
        window,
      }))
    )
  )
);

function setupNamed(name: string): Setup {
  const setup = SETUPS.find((each) => each.name === name);
  if (setup === undefined) throw new Error(`no setup is named "${name}"`);
  return setup;
}

export interface NamedCase {
  readonly name: string;
  /** The test file that runs the case. */
  readonly group: "read again" | "refill" | "refresh";
  readonly setup: Setup;
  /** Steps as `explore`'s prefix names them. */
  readonly prefix: readonly string[];
}

/** The cases the decision names, and each owner finding since, as fixed prefixes the enumeration starts from. */
export const NAMED_CASES: readonly NamedCase[] = [
  {
    group: "read again",
    name: "1a and 1b: the read again of 45 rows counted 46 ends Show more",
    prefix: ["press", "answer all"],
    setup: setupNamed("Details, 45 rows counted 46, the server counting 46, window 60, pages held"),
  },
  {
    group: "read again",
    name: "1c: the read again fails and its count read answers 45",
    prefix: ["press", "fail page@0"],
    setup: setupNamed("Details, 45 rows counted 46, the server counting 45, window 60, pages held"),
  },
  {
    group: "refill",
    name: "2: a press while the refill's offset-20 read is out",
    prefix: ["open", "answer page@0", "answer count"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "refill",
    name: "A.1: a reopen while the refill's offset-20 read is out",
    prefix: ["open", "answer page@0", "answer count"],
    setup: setupNamed("Details, 53 rows, window 60, pages evicted"),
  },
  {
    group: "refill",
    name: "A.2: the refill's offset-20 read fails",
    prefix: ["open", "answer page@0", "answer count", "fail page@20"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  ...[DETAILS, HEADER].map((form) => ({
    group: "refresh" as const,
    name: "a press that joins a refresh's read, which fails",
    prefix: ["add-first", "press", "fail page@0"],
    setup: setupNamed(
      `${form === DETAILS ? "Details" : "the header"}, 21 rows, window 20, pages held`
    ),
  })),
];

/**
 * The run's switches: `MODEL_DEPTH` (default 3), `MODEL_SETUPS` (`named` for the setups the named
 * cases start from, or a regular expression over setup names), `MODEL_SHARD` (`i/n`: the setups
 * whose place in `SETUPS` is i modulo n), so one deep run splits across processes, and
 * `MODEL_REPORT=1`, which prints each setup's sequences, states and failures.
 */
export const RUN = {
  depth: Number(process.env.MODEL_DEPTH ?? 3),
  report: process.env.MODEL_REPORT === "1",
};

export function selected(setups: readonly Setup[]): readonly Setup[] {
  const filter = process.env.MODEL_SETUPS;
  const shard = process.env.MODEL_SHARD?.split("/").map(Number);
  const named = new Set(NAMED_CASES.map((each) => each.setup));
  return setups.filter((setup) => {
    if (filter === "named" && !named.has(setup)) return false;
    if (filter !== undefined && filter !== "named" && !new RegExp(filter, "u").test(setup.name)) {
      return false;
    }
    if (shard !== undefined && SETUPS.indexOf(setup) % (shard[1] ?? 1) !== shard[0]) return false;
    return true;
  });
}

export interface Observed {
  readonly mounted: boolean;
  readonly open: boolean;
  readonly rows: readonly number[];
  readonly window: number;
  readonly more: { readonly left: number | undefined; readonly disabled: boolean } | undefined;
  readonly retry: boolean;
  readonly unavailable: boolean;
  readonly listed: number | undefined;
  readonly pressing: boolean;
}

export interface Driver {
  readonly client: QueryClient;
  readonly reads: Reads;
  observe(): Observed;
  run(change: () => void | Promise<void>): Promise<void>;
  open(): void;
  close(): void;
  unmount(): void;
  mount(): void;
  press(): void | Promise<void>;
  retry(): void | Promise<void>;
  wholeReadTouched(): boolean;
  /** Ends the driver; its client's late work must reach its own held stub, never the next driver's. */
  dispose(): Promise<void>;
}

export interface DriverMaker {
  readonly name: string;
  start(form: Form): Promise<Driver>;
}

export type ModelEvent =
  | { readonly kind: "add-first" }
  | { readonly kind: "add-last" }
  | { readonly kind: "close" }
  | { readonly kind: "count-refresh" }
  | { readonly kind: "evict" }
  | { readonly kind: "mount" }
  | { readonly kind: "open" }
  | { readonly kind: "press" }
  | { readonly kind: "remove-first" }
  | { readonly kind: "retry" }
  | { readonly kind: "refresh" }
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

const REFRESHES: readonly ModelEvent["kind"][] = [
  "add-first",
  "add-last",
  "remove-first",
  "refresh",
];

function lastCountOf(sent: readonly SentRead[]): number {
  return sent.reduce((last, read) => (read.kind === "count" ? read.seq : last), 0);
}

function readName(read: Pick<SentRead, "kind" | "offset" | "seq">): string {
  return read.kind === "page" ? `page@${read.offset}#${read.seq}` : `count#${read.seq}`;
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

function heldPages(client: QueryClient, form: Form): HeldPages | undefined {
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

export class ModelFailure extends Error {
  readonly check: string;

  constructor(check: string, message: string) {
    super(`${check}: ${message}`);
    this.check = check;
  }
}

function fail(check: string, message: string): never {
  throw new ModelFailure(check, message);
}

const sameList = (a: readonly number[], b: readonly number[]) =>
  a.length === b.length && a.every((value, index) => value === b[index]);

interface End {
  readonly rows: readonly number[];
  count: number | undefined | "pending";
  countSeq: number | "next" | undefined;
  boundary: number;
  readonly acted: number | undefined;
}

interface Press {
  readonly rowsBefore: number;
  readonly target: number;
  readonly again: boolean;
  readonly seqBefore: number;
  readonly retry: boolean;
}

interface Again {
  readonly rowsBefore: number;
  readonly seqBefore: number;
  readonly acted: number | undefined;
}

export class Model {
  readonly driver: Driver;
  readonly setup: Setup;
  readonly server: Server;
  checking = false;
  #latestCount: { readonly seq: number; readonly value: number } | undefined;
  readonly #latestPage = new Map<number, number>();
  /** `refresh`: a refresh's failed page read over held pages; the held rows stay, Details draws no line and the header draws its line with Retry. */
  #failure:
    | { readonly seq: number; readonly again: boolean; readonly refresh: boolean }
    | undefined;
  /** The first-page read of a refresh's read of every held page, until the pages query takes it. */
  #refreshWalk: number | undefined;
  #failedTarget: number | undefined;
  #press: Press | undefined;
  #again: Again | undefined;
  #reach = 0;
  #end: End | undefined;
  /** The end was lifted by a later answer that differs from its pair; I4 then applies as I10's last clause. */
  #lifted = false;
  /** The answered count the last read-again press acted on, which a Retry of its failed read keeps. */
  #acted: number | undefined;
  #walk: { offsets: Set<number>; extent: number } = { extent: 0, offsets: new Set() };
  #owePage: number | undefined;
  #oweCount: number | undefined;
  #stale: number | undefined;
  #sinceClose = { answered: false, refreshed: false };
  #lastRefresh = 0;

  constructor(driver: Driver, setup: Setup, rows: number) {
    this.driver = driver;
    this.setup = setup;
    this.server = new Server(rows);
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
    if (observed.open && observed.more !== undefined && !observed.pressing) {
      events.push({ kind: "press" });
    }
    if (observed.open && observed.retry && !observed.pressing) events.push({ kind: "retry" });
    events.push({ kind: "add-first" }, { kind: "add-last" });
    if (this.server.list.length > 1) events.push({ kind: "remove-first" });
    events.push({ kind: "count-refresh" });
    if (!observed.open && pages !== undefined) events.push({ kind: "evict" });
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
        await this.driver.run(() => this.driver.press());
        break;
      case "retry":
        await this.driver.run(() => this.driver.retry());
        break;
      case "add-first":
        this.server.list.unshift(this.server.added());
        await this.driver.run(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
        break;
      case "add-last":
        this.server.list.push(this.server.added());
        await this.driver.run(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
        break;
      case "remove-first":
        this.server.list.shift();
        await this.driver.run(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
        break;
      case "refresh":
        await this.driver.run(() => refreshQueries(client, eventRefreshTargets(CITATION, "alice")));
        break;
      case "count-refresh":
        await this.driver.run(() =>
          refreshQueries(client, [{ exact: true, queryKey: countKey(this.setup.form) }])
        );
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
    const fresh = after.sent.slice(before.sent.length);
    const refreshWalkBefore = this.#refreshWalk;
    const latestCountBefore = this.#latestCount;
    const latestPageBefore =
      event.kind === "answer"
        ? this.#latestPage.get(this.#sentAt(after, event.seq).offset ?? -1)
        : 0;
    const refresh = REFRESHES.includes(event.kind);

    if (refresh) {
      this.#owePage = before.sent.length;
      this.#oweCount = before.sent.length;
      this.#stale ??= before.sent.length;
      this.#lastRefresh = before.sent.length;
      this.#sinceClose.refreshed = true;
    }
    if (event.kind === "count-refresh") {
      this.#oweCount = before.sent.length;
      this.#sinceClose.refreshed = true;
    }
    if (event.kind === "close" || event.kind === "unmount") {
      this.#sinceClose = { answered: false, refreshed: false };
      this.#press = undefined;
    }
    if ((event.kind === "press" || event.kind === "retry") && !before.observed.pressing) {
      const press = this.#pressOf(event.kind, before);
      this.#press = press;
      this.#reach = Math.max(this.#reach, press.target);
      if (press.again) {
        if (!press.retry) this.#acted = this.answered(before.pages);
        this.#again = {
          acted: this.#acted,
          rowsBefore: press.rowsBefore,
          seqBefore: press.seqBefore,
        };
      }
    }

    if (check) this.#checkSends(event, before, after, fresh);

    for (const read of fresh) {
      if (read.kind === "page" && read.offset === 0) {
        if (this.#owePage !== undefined && read.seq > this.#owePage) this.#owePage = undefined;
        const byRefresh =
          REFRESHES.includes(event.kind) ||
          event.kind === "answer" ||
          event.kind === "fail" ||
          (event.kind === "open" && this.#stale !== undefined);
        this.#refreshWalk = byRefresh && before.pages !== undefined ? read.seq : undefined;
      }
      if (read.kind === "count") {
        if (this.#oweCount !== undefined && read.seq > this.#oweCount) this.#oweCount = undefined;
        if (this.#end?.countSeq === "next") {
          this.#end.countSeq = read.seq;
          this.#end.boundary = Math.max(this.#end.boundary, read.seq);
        }
      }
    }

    if (event.kind === "evict") {
      this.#walk = { extent: 0, offsets: new Set() };
      this.#again = undefined;
    }

    let countAnswer: { readonly seq: number; readonly value: number } | undefined;
    if (event.kind === "answer" || event.kind === "fail") {
      const read = this.#sentAt(after, event.seq);
      this.#sinceClose.answered ||= event.kind === "answer";
      if (read.kind === "count" && event.kind === "answer") {
        countAnswer = { seq: read.seq, value: this.server.count() };
        this.#countAnswers.set(read.seq, countAnswer.value);
        if (this.#latestCount === undefined || read.seq > this.#latestCount.seq) {
          this.#latestCount = countAnswer;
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
        const walk = refreshWalkBefore;
        const refresh =
          walk !== undefined && read.seq >= walk && this.#reach === 0 && before.pages !== undefined;
        if (check && refresh && !sameList(before.observed.rows, after.observed.rows)) {
          fail(
            "I3",
            `a refresh's failed ${readName(read)} over held pages moved the rows drawn from [${before.observed.rows.join(",")}] to [${after.observed.rows.join(",")}]`
          );
        }
        const loud = this.#failure !== undefined && !this.#failure.refresh;
        this.#failure = {
          again: this.#again !== undefined,
          refresh: refresh && !loud,
          seq: read.seq,
        };
        this.#failedTarget = Math.max(before.observed.window, this.#reach, this.#failedTarget ?? 0);
        this.#walk = { extent: 0, offsets: new Set() };
        this.#again = undefined;
        if (this.#refreshWalk === refreshWalkBefore) this.#refreshWalk = undefined;
      }
    }

    const committed =
      after.pages !== undefined &&
      (before.pages === undefined ||
        before.pages.seqs.length !== after.pages.seqs.length ||
        before.pages.seqs.some((seq, index) => seq !== after.pages?.seqs[index]));
    if (committed && after.pages !== undefined) {
      const newest = Math.max(...after.pages.seqs.map((seq) => seq ?? 0));
      if (this.#failure !== undefined && newest > this.#failure.seq) {
        this.#failure = undefined;
        this.#failedTarget = undefined;
      }
      const first = after.pages.seqs[0] ?? 0;
      if (this.#refreshWalk !== undefined && first >= this.#refreshWalk)
        this.#refreshWalk = undefined;
      if (this.#stale !== undefined && first > this.#stale) this.#stale = undefined;
      const end = this.#end;
      if (
        end !== undefined &&
        first > end.boundary &&
        (after.pages.follows || !sameList(after.pages.rows, end.rows))
      ) {
        this.#end = undefined;
        this.#lifted = true;
      }
      const again = this.#again;
      this.#again = undefined;
      if (
        again !== undefined &&
        this.#failure === undefined &&
        !after.pages.follows &&
        after.pages.rows.length <= again.rowsBefore
      ) {
        const p0 = first;
        const counted = after.sent.find((read) => read.kind === "count" && read.seq > p0);
        this.#lifted = false;
        this.#end = {
          acted: again.acted,
          boundary: Math.max(newest, counted?.seq ?? 0),
          count:
            counted === undefined || counted.outcome === "pending"
              ? "pending"
              : (this.#countAnswers.get(counted.seq) ?? again.acted),
          countSeq: counted?.seq ?? "next",
          rows: after.pages.rows,
        };
      }
    }
    const held = this.#end;
    if (
      held?.count === "pending" &&
      typeof held.countSeq === "number" &&
      this.#sentAt(after, held.countSeq).outcome === "aborted"
    ) {
      held.count = held.acted;
    }
    if (
      countAnswer !== undefined &&
      this.#end !== undefined &&
      this.#end.countSeq !== countAnswer.seq &&
      countAnswer.seq > this.#end.boundary &&
      this.#end.count !== "pending" &&
      countAnswer.value !== this.#end.count
    ) {
      this.#end = undefined;
      this.#lifted = true;
    }

    const press = this.#press;
    if (press !== undefined && after.observed.open && !after.observed.pressing) {
      this.#press = undefined;
      if (check) this.#checkPress(press, after);
    }
    const covered =
      committed &&
      after.pages !== undefined &&
      (after.pages.rows.length >= this.#reach || !after.pages.follows);
    if (covered || !after.pending.some((read) => read.kind === "page")) this.#reach = 0;

    if (!check) return;
    this.#checkState(event, before, after, latestCountBefore, latestPageBefore ?? 0);
  }

  readonly #countAnswers = new Map<number, number>();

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
        : before.pages !== undefined &&
          !before.pages.follows &&
          before.pages.rows.length === rows &&
          answered !== undefined &&
          answered > rows;
    return {
      again,
      retry: kind === "retry",
      rowsBefore: rows,
      seqBefore: before.sent.length,
      target:
        kind === "retry"
          ? (this.#failedTarget ?? before.observed.window)
          : before.observed.window + ROWS,
    };
  }

  #checkSends(
    event: ModelEvent,
    before: Snapshot,
    after: Snapshot,
    fresh: readonly SentRead[]
  ): void {
    const pagesSent = fresh.filter((read) => read.kind === "page");
    const countsSent = fresh.filter((read) => read.kind === "count");
    const walk = this.#walk;
    for (const read of pagesSent) {
      const offset = read.offset ?? 0;
      if (offset === 0) {
        walk.offsets = new Set([0]);
        walk.extent = before.pages === undefined ? 0 : before.pages.seqs.length * ROWS;
        continue;
      }
      if (walk.offsets.has(offset)) {
        fail("I2", `offset ${offset} was read twice in one walk (${readName(read)})`);
      }
      walk.offsets.add(offset);
      const bound = Math.max(
        before.observed.window,
        after.observed.window,
        this.#reach,
        this.#failedTarget ?? 0,
        walk.extent
      );
      if (offset >= bound) {
        fail("I2", `${readName(read)} reads past the window (it reads up to ${bound} rows)`);
      }
    }

    if (event.kind === "open") {
      const pages = before.pages;
      const covered =
        pages !== undefined && (pages.rows.length >= before.observed.window || !pages.follows);
      const idle = before.pending.length === 0;
      if (
        covered &&
        idle &&
        this.#failure === undefined &&
        !this.#sinceClose.answered &&
        !this.#sinceClose.refreshed &&
        fresh.length > 0
      ) {
        fail(
          "I9",
          `an open with the window covered, nothing in flight, no failure and no new answer sent ${fresh.map(readName).join(", ")}`
        );
      }
      if (!covered && idle && this.#failure === undefined && pagesSent.length === 0) {
        fail("I9", "an open with the window not covered and nothing in flight sent no page read");
      }
      if (this.#failure !== undefined && idle && pagesSent.length === 0) {
        fail("I9", "an open with a failure standing and nothing in flight sent no page read");
      }
    }

    if (event.kind === "press" && this.#failure?.refresh === true && before.pending.length === 0) {
      const covered = (before.pages?.rows.length ?? 0) >= before.observed.window + ROWS;
      if (!covered && pagesSent.length === 0) {
        fail(
          "I3",
          "a press after a refresh's failed page read, with nothing in flight, sent no page read"
        );
      }
    }

    if (event.kind === "fail") {
      const read = this.#sentAt(after, event.seq);
      const owed = this.#owePage !== undefined || read.seq <= this.#lastRefresh;
      if (read.kind === "page" && !owed && pagesSent.length > 0) {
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

  #silent(): boolean {
    return this.#failure?.refresh === true && this.setup.form === DETAILS;
  }

  #checkPress(press: Press, after: Snapshot): void {
    const { observed, pages } = after;
    const drew = observed.rows.length > press.rowsBefore;
    const failed = this.#failure !== undefined && !this.#silent() && observed.retry;
    const cleared = press.retry && this.#failure === undefined && !observed.retry;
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
    latestPageBefore: number
  ): void {
    const { observed, pages, pending } = after;
    const rows = observed.rows.length;
    const answered = this.answered(pages);
    const failure = this.#failure !== undefined;
    const loud = failure && !this.#silent();
    const end = this.#end !== undefined;
    const details = this.setup.form === DETAILS;
    const control = details ? "the margin" : "the header's control";

    if (this.driver.wholeReadTouched()) {
      fail("R8", "the whole read's query cache entry was written");
    }

    if (observed.open && pending.length === 0 && !failure) {
      const expected = this.server.list.slice(
        0,
        Math.min(observed.window, this.server.list.length)
      );
      if (!sameList(observed.rows, expected)) {
        fail(
          "I1",
          `with nothing in flight and no failure the rows drawn are [${observed.rows.join(",")}], not the first ${expected.length} of the server's list [${expected.join(",")}] (window ${observed.window})`
        );
      }
    }

    if (observed.open && loud && !(observed.unavailable && observed.retry)) {
      fail(
        "I3",
        `a failed page read with no later page answer draws ${observed.unavailable ? "" : "no "}"Referenced by unavailable." and ${observed.retry ? "" : "no "}Retry`
      );
    }
    if (observed.open && this.#silent() && (observed.unavailable || observed.retry)) {
      fail(
        "I3",
        `after a refresh's failed page read over held pages the list draws ${observed.unavailable ? '"Referenced by unavailable."' : "no line"} and ${observed.retry ? "Retry" : "no Retry"}, not the held rows alone`
      );
    }

    if (!details && observed.more?.left !== undefined) {
      fail("header", `the header's Show more names ${observed.more.left}`);
    }

    if (details && observed.open && pages !== undefined && !end && !loud) {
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
      answered !== undefined &&
      observed.more.left !== answered - rows
    ) {
      fail(
        "I5",
        `Show more names ${observed.more.left}, not the answered count ${answered} less ${rows} rows`
      );
    }

    if (event.kind === "answer" && this.#sentAt(after, event.seq).kind === "count") {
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

    if (observed.open && pages !== undefined && pages.rows.length > rows && !loud) {
      if (observed.more === undefined) {
        fail(
          "I11",
          `the pages hold ${pages.rows.length} rows and ${rows} are drawn, and no Show more stands`
        );
      }
      if (observed.more.disabled && !observed.pressing) {
        fail(
          "I11",
          `the pages hold ${pages.rows.length} rows and ${rows} are drawn, and Show more takes no press`
        );
      }
    }

    if (details && observed.open && pages !== undefined && !end && !loud) {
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
        if (observed.more.disabled && !observed.pressing) {
          fail("I11", "Show more stands but takes no press");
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
      return value;
    };
    for (const seq of pages?.seqs ?? []) mark(seq);
    for (const read of pending) mark(read.seq);
    const end = this.#end;
    const values = [
      this.#latestCount?.seq,
      this.#failure?.seq,
      this.#press?.seqBefore,
      this.#again?.seqBefore,
      typeof end?.countSeq === "number" ? end.countSeq : undefined,
      end?.boundary,
      this.#owePage,
      this.#oweCount,
      this.#stale,
      this.#lastRefresh,
      lastCountOf(sent),
      sent.length,
      ...this.#latestPage.values(),
    ];
    for (const value of values) mark(value);
    const ordered = [...marks].sort((a, b) => a - b);
    const rank = (value: number | undefined) =>
      value === undefined ? null : ordered.indexOf(value);
    return JSON.stringify([
      observed,
      pages === undefined ? null : [pages.rows, pages.follows, pages.seqs.map(rank)],
      pending.map((read) => [read.kind, read.offset ?? null, rank(read.seq)]),
      this.server.list,
      this.server.skew,
      this.#latestCount === undefined
        ? null
        : [this.#latestCount.value, rank(this.#latestCount.seq)],
      this.#failure === undefined
        ? null
        : [rank(this.#failure.seq), this.#failure.again, this.#failure.refresh],
      rank(this.#refreshWalk),
      this.#failedTarget ?? null,
      this.#press === undefined
        ? null
        : [
            this.#press.rowsBefore,
            this.#press.target,
            this.#press.again,
            rank(this.#press.seqBefore),
          ],
      end === undefined
        ? null
        : [
            end.rows,
            end.count ?? null,
            end.acted ?? null,
            typeof end.countSeq === "number" ? rank(end.countSeq) : (end.countSeq ?? null),
            rank(end.boundary),
          ],
      [[...this.#walk.offsets].sort((a, b) => a - b), this.#walk.extent],
      [rank(this.#owePage), rank(this.#oweCount), rank(this.#stale), rank(this.#lastRefresh)],
      [rank(lastCountOf(sent)), rank(sent.length)],
      [...this.#latestPage.entries()]
        .sort(([a], [b]) => a - b)
        .map(([offset, seq]) => [offset, rank(seq)]),
      this.#sinceClose,
      this.#reach,
      this.#lifted,
      this.#acted ?? null,
      this.#again === undefined ? null : [this.#again.rowsBefore, rank(this.#again.seqBefore)],
    ]);
  }
}

export interface Failure {
  readonly setup: string;
  readonly events: readonly string[];
  readonly check: string;
  readonly message: string;
}

export interface Report {
  readonly setup: string;
  readonly transitions: number;
  readonly states: number;
  readonly failures: readonly Failure[];
  /** The shortest failing sequence of each check, in the order the checks first failed. */
  readonly firsts: readonly Failure[];
  readonly failed: number;
}

async function answerEvery(model: Model): Promise<void> {
  for (
    let read = model.driver.reads.held()[0];
    read !== undefined;
    read = model.driver.reads.held()[0]
  ) {
    await model.apply({ kind: "answer", read: readName(read), seq: read.seq });
  }
}

export async function built(maker: DriverMaker, setup: Setup): Promise<Model> {
  const rows = Math.max(setup.rows, setup.window - ROWS + 1);
  const model = new Model(await maker.start(setup.form), setup, rows);
  try {
    model.server.skew = (rows === setup.rows ? setup.counted : rows) - rows;
    await answerEvery(model);
    for (let window = model.driver.observe().window; window < setup.window; ) {
      await model.apply({ kind: "press" });
      await answerEvery(model);
      const next = model.driver.observe().window;
      if (next <= window) {
        throw new Error(
          `${setup.name}: a press at window ${window} did not move the window while building`
        );
      }
      window = next;
    }
    if (rows !== setup.rows) {
      model.server.skew = 0;
      model.server.list = model.server.list.slice(0, setup.rows);
      await model.apply({ kind: "refresh" });
      await answerEvery(model);
    }
    model.server.skew = setup.skew;
    if (setup.evicted) {
      await model.apply({ kind: "close" });
      await model.apply({ kind: "evict" });
    }
  } catch (error) {
    await model.driver.dispose();
    throw error;
  }
  model.checking = true;
  return model;
}

async function replayed(maker: DriverMaker, setup: Setup, path: readonly ModelEvent[]) {
  const model = await built(maker, setup);
  try {
    for (const event of path) await model.apply(event);
  } catch (error) {
    await model.driver.dispose();
    throw error;
  }
  return model;
}

function failureOf(setup: Setup, events: readonly ModelEvent[], error: unknown): Failure {
  if (!(error instanceof ModelFailure)) throw error;
  return {
    check: error.check,
    events: events.map(eventName),
    message: error.message,
    setup: setup.name,
  };
}

function stepEvents(model: Model, step: string): ModelEvent[] {
  if (step === "answer all") {
    const read = model.driver.reads.held()[0];
    return read === undefined ? [] : [{ kind: "answer", read: readName(read), seq: read.seq }];
  }
  const event = model.enabled().find((each) => eventName(each).replace(/#\d+$/u, "") === step);
  if (event === undefined) {
    fail(
      "prefix",
      `the step "${step}" is not enabled (enabled: ${model.enabled().map(eventName).join(", ")})`
    );
  }
  return [event];
}

/** Every sequence of up to `depth` events after the setup and a fixed prefix of named events; each distinct state is expanded once, breadth first. */
export async function explore(
  maker: DriverMaker,
  setup: Setup,
  depth = RUN.depth,
  kept = 20,
  prefix: readonly string[] = []
): Promise<Report> {
  const failures: Failure[] = [];
  const firsts = new Map<string, Failure>();
  let failed = 0;
  let transitions = 0;
  const record = (steps: readonly ModelEvent[], error: unknown) => {
    failed += 1;
    const failure = failureOf(setup, steps, error);
    if (failures.length < kept) failures.push(failure);
    if (!firsts.has(failure.check)) firsts.set(failure.check, failure);
  };
  const root = await built(maker, setup);
  const start: ModelEvent[] = [];
  try {
    for (const step of prefix) {
      for (let events = stepEvents(root, step); events.length > 0; ) {
        const [event] = events as [ModelEvent];
        start.push(event);
        await root.apply(event);
        events = step === "answer all" ? stepEvents(root, step) : [];
      }
    }
  } catch (error) {
    await root.driver.dispose();
    record(start, error);
    return {
      failed,
      failures,
      firsts: [...firsts.values()],
      setup: setup.name,
      states: 1,
      transitions: start.length,
    };
  }
  const seen = new Set([root.key()]);
  await root.driver.dispose();
  let frontier: (readonly ModelEvent[])[] = [start];
  for (let level = 0; level < depth && frontier.length > 0; level += 1) {
    const next: (readonly ModelEvent[])[] = [];
    for (const path of frontier) {
      let model: Model | undefined;
      try {
        model = await replayed(maker, setup, path);
      } catch (error) {
        record(path, error);
        continue;
      }
      for (const event of model.enabled()) {
        const steps = [...path, event];
        transitions += 1;
        try {
          model ??= await replayed(maker, setup, path);
        } catch (error) {
          record(path, error);
          continue;
        }
        try {
          await model.apply(event);
          const key = model.key();
          if (!seen.has(key)) {
            seen.add(key);
            next.push(steps);
          }
        } catch (error) {
          await model.driver.dispose();
          model = undefined;
          record(steps, error);
          continue;
        }
        await model.driver.dispose();
        model = undefined;
      }
    }
    frontier = next;
  }
  return {
    failed,
    failures,
    firsts: [...firsts.values()],
    setup: setup.name,
    states: seen.size,
    transitions,
  };
}

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

export interface Walked {
  readonly steps: number;
  readonly walks: number;
  readonly failures: readonly Failure[];
}

export async function walk(
  maker: DriverMaker,
  setups: readonly Setup[],
  seed: number,
  walks: number,
  length: number
): Promise<Walked> {
  const pick = random(seed);
  const failures: Failure[] = [];
  let steps = 0;
  for (let index = 0; index < walks; index += 1) {
    const setup = setups[index % setups.length] as Setup;
    const model = await built(maker, setup);
    const path: ModelEvent[] = [];
    try {
      for (let step = 0; step < length; step += 1) {
        const events = model.enabled();
        const event = events[Math.floor(pick() * events.length)] as ModelEvent;
        path.push(event);
        steps += 1;
        await model.apply(event);
      }
    } catch (error) {
      failures.push(failureOf(setup, path, error));
    } finally {
      await model.driver.dispose();
    }
  }
  return { failures, steps, walks };
}

export function described(failures: readonly Failure[]): string {
  return failures
    .map((failure) => `${failure.setup}: ${failure.events.join(", ")}\n  ${failure.message}`)
    .join("\n");
}

function withFakeTime(): void {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(() => {
    jest.useRealTimers();
  });
}

function reported(maker: DriverMaker, report: Report): void {
  if (!RUN.report) return;
  console.info(
    `${maker.name}: ${report.setup}: ${report.transitions} sequences, ${report.states} states, ${report.failed} failed`
  );
}

/** Empty when every sequence held; else the failing count and the shortest failing sequence of each check. */
export function verdict(report: Report): string {
  if (report.failed === 0) return "";
  return `${report.failed} failing sequences; the shortest of each check:\n${described(report.firsts)}`;
}

/** One test per selected setup: every sequence of up to `RUN.depth` events holds the model's invariants. */
export function testEverySequence(maker: DriverMaker, setups: readonly Setup[]): void {
  withFakeTime();
  for (const setup of selected(setups)) {
    test(`every sequence of up to ${RUN.depth} events from ${setup.name} holds the model's invariants (${maker.name})`, async () => {
      const report = await explore(maker, setup);
      reported(maker, report);
      expect(verdict(report)).toBe("");
    });
  }
}

/** One test per named case of `group`: after its prefix, every sequence of up to `RUN.depth` events holds the model's invariants. */
export function testNamedCases(maker: DriverMaker, group: NamedCase["group"]): void {
  withFakeTime();
  for (const named of NAMED_CASES.filter((each) => each.group === group)) {
    test(`${named.name} (${named.setup.name}, then ${named.prefix.join(", ")}): every sequence of up to ${RUN.depth} more events holds the model's invariants (${maker.name})`, async () => {
      const report = await explore(maker, named.setup, RUN.depth, 20, named.prefix);
      reported(maker, report);
      expect(verdict(report)).toBe("");
    });
  }
}
