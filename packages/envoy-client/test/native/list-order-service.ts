import type {
  HeartbeatMail,
  SessionList,
  SessionListResult,
  SessionMailPageGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import { hexId } from "./hex-id";

export const T = "t";
export const U = "u";
export const TOPICS = [T, U] as const;
export const OWN = "notifications.agent.s";
export const CLOSED = "private_project";
export const FIRST_WRITE = hexId("first");
const MOST_AHEAD = 1_000_000n;

export type Answer = SessionListResult | "list_too_large";
export type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;

interface Stored {
  readonly seq: bigint;
  readonly write: string;
  readonly cameBy?: bigint;
  readonly topics: readonly string[];
  readonly off: readonly string[];
}

export class ListService {
  log = "l1";
  list: Stored | undefined = { seq: 2_000_010n, write: FIRST_WRITE, topics: [T], off: [] };
  #wantsReplaces = false;
  #isNarrow = false;
  #isNarrowForEnds = false;
  #isLossKnown = true;
  #refusesWhole = false;
  #waitMs = 30_000;
  readonly #added = new Set<string>();
  readonly #closed = new Set<string>();
  readonly #unjudged = new Set<string>();
  #before: Stored[] = [{ seq: 2_000_000n, write: hexId("before"), topics: [U], off: [] }];
  #highest = 2_000_010n;
  #lowest = 8n;
  #names = 1;
  #writeCount = 0;
  #stay?: bigint;
  #lastWrite: string | null = null;
  readonly #lostWrites = new Set<string>();
  #gap?: SessionMailPageGap;
  #gapCount = 0;
  logBefore?: string;
  #proven?: { readonly log: string; readonly seq: bigint };
  #wantsAll = false;

  recovers(): void {
    this.#isNarrow = false;
    this.#isNarrowForEnds = false;
    this.#unjudged.clear();
  }

  hasRoomForOne(isNarrow: boolean): boolean {
    const isChanged = this.#isNarrow !== isNarrow;
    this.#isNarrow = isNarrow;
    return isChanged;
  }

  hasRoomForOneEnd(isNarrow: boolean): boolean {
    const isChanged = this.#isNarrowForEnds !== isNarrow;
    this.#isNarrowForEnds = isNarrow;
    return isChanged;
  }

  waits(ms: number): boolean {
    const isChanged = this.#waitMs !== ms;
    this.#waitMs = ms;
    return isChanged;
  }

  refusesWhole(): boolean {
    const isNews = !this.#refusesWhole;
    this.#refusesWhole = true;
    return isNews;
  }

  opens(topic: string): boolean {
    return this.#closed.delete(topic);
  }

  canJudge(topic: string, isAble: boolean): boolean {
    if (isAble) return this.#unjudged.delete(topic);
    const isNews = !this.#unjudged.has(topic);
    this.#unjudged.add(topic);
    return isNews;
  }

  restoresRecords(): boolean {
    const isNews = !this.#wantsReplaces;
    this.#wantsReplaces = true;
    return isNews;
  }

  forgets(): boolean {
    if (this.list === undefined) return false;
    this.#loses([this.list, ...this.#before]);
    this.list = undefined;
    this.#lastWrite = null;
    this.#before = [];
    this.#isLossKnown = true;
    return true;
  }

  isEnded(): boolean {
    if (this.list === undefined) return false;
    this.list = undefined;
    this.#lastWrite = this.#newWrite();
    this.#before = [];
    this.#isLossKnown = true;
    return true;
  }

  comesBack(): boolean {
    this.isEnded();
    this.#stay = (this.#stay ?? 0n) + 1n;
    return true;
  }

  moves(topic: string): boolean {
    const hadList = this.isEnded();
    const isNews = !this.#added.has(topic);
    this.#added.add(topic);
    return hadList || isNews;
  }

  goesBack(): boolean {
    if (this.#before.length === 0) return false;
    this.#loses(this.list === undefined ? [] : [this.list]);
    this.list = this.#before.pop();
    this.#isLossKnown = true;
    return true;
  }

  goesBackToItsNumbers(): boolean {
    const lost = this.list;
    if (lost === undefined || !this.goesBack()) return false;
    this.#highest = lost.seq - 1n;
    return true;
  }

  goesBackUnnoticed(): boolean {
    if (!this.goesBack()) return false;
    this.#isLossKnown = false;
    return true;
  }

  goesFarBack(): boolean {
    if (this.#highest <= MOST_AHEAD) return false;
    this.#loses([...(this.list === undefined ? [] : [this.list]), ...this.#before]);
    this.#highest = 9n;
    this.list = { seq: 9n, write: this.#newWrite(), ...this.#stayed(), topics: [], off: [] };
    this.#before = [];
    this.#isLossKnown = true;
    return true;
  }

  isRenamed(isRestored: boolean): boolean {
    if (isRestored) {
      this.#loses(this.list === undefined ? [] : [this.list]);
      this.list = this.#before.pop();
    }
    this.#wantsAll ||= isRestored;
    this.#names += 1;
    this.#isNamed(`l${this.#names}`);
    return true;
  }

  isRenamedWithProof(): boolean {
    const { log, list } = this;
    if (list === undefined) return false;
    this.isRenamed(false);
    this.#proven = { log, seq: list.seq };
    return true;
  }

  isNamedBack(): boolean {
    if (this.log === "l1") return false;
    this.#isNamed(`l${Number(this.log.slice(1)) - 1}`);
    return true;
  }

  #isNamed(log: string): void {
    this.logBefore = this.log;
    this.log = log;
    this.#proven = undefined;
    this.#highest = this.#lowest;
    this.#lowest += 100n;
    if (this.list !== undefined) this.list = { ...this.list, seq: this.#highest };
    this.#before = [];
    this.#isLossKnown = true;
  }

  anotherSignsIn(): boolean {
    return this.#writes(this.list?.topics ?? this.#moved(), this.list?.off ?? []);
  }

  anotherChanges(topic: string, isFollowed: boolean): boolean {
    const { topics = this.#moved(), off = [] } = this.list ?? {};
    if (topics.includes(topic) === isFollowed || (isFollowed && this.#closed.has(topic)))
      return false;
    this.#added.delete(topic);
    return this.#writes(
      isFollowed ? [...topics, topic] : topics.filter((one) => one !== topic),
      off.filter((one) => one !== topic)
    );
  }

  takesOff(topic: string): boolean {
    if (!this.list?.topics.includes(topic)) return false;
    this.#closed.add(topic);
    this.#added.delete(topic);
    const { topics, off } = this.list;
    return this.#writes(
      topics.filter((one) => one !== topic),
      [...off, topic]
    );
  }

  judges({
    base,
    start,
    whole,
    add,
    remove,
    saved,
    last_write,
    came_by,
    new_session,
  }: ListCall): Answer {
    if (whole && this.#refusesWhole) {
      this.#refusesWhole = false;
      return this.#hasNoList();
    }
    const isOfThis = last_write === this.#standingWrite && came_by === (this.#stay ?? null);
    const isBaseLost = base !== null && this.#lostWrites.has(base.write);
    const isProven = base?.log_id === this.#proven?.log && base?.list_seq === this.#proven?.seq;
    const isOfLog = base?.log_id === this.log && base.list_seq <= this.#highest + MOST_AHEAD;
    const own = isOfLog ? base.list_seq : base !== null && isProven ? this.list?.seq : undefined;
    const isLost =
      this.list === undefined ||
      (own === undefined ? this.#wantsAll : this.#isLossKnown && own > this.list.seq);
    if (isLost && !(whole && isOfThis)) return this.#hasNoList();
    if (!isLost && (whole || own !== this.list?.seq || base?.write !== this.list?.write))
      return {
        status: "changed",
        list: this.#shows(),
        context_id: "rights",
        ...(isBaseLost && this.#isLossKnown ? this.#shownGap() : {}),
      };
    const gap = isBaseLost || (this.#wantsAll && !new_session) ? this.#shownGap() : {};
    const before = whole ? [] : (this.list?.topics ?? []);
    const asked = [...new Set([...add, ...(whole ? this.#added : [])])];
    const refused: SessionTopicRefusal[] = asked
      .filter((topic) => this.#closed.has(topic))
      .map((topic) => ({ topic, reason: CLOSED, instead: `${topic}.open` }));
    const later = asked.filter(
      (topic) => this.#unjudged.has(topic) && !this.#closed.has(topic) && !before.includes(topic)
    );
    const topics = [...new Set([...before, ...asked])].filter(
      (topic) => ![...remove, ...later, OWN].includes(topic) && !this.#closed.has(topic)
    );
    if (this.#isNarrowForEnds && !whole && remove.length > 1) return "list_too_large";
    if (this.#isNarrow && topics.length > 1 && topics.length > before.length) {
      if (!whole) return "list_too_large";
      const cut = topics.splice(1).filter((topic) => add.includes(topic));
      refused.push(...cut.map((topic) => ({ topic, reason: "list_full" })));
    }
    const named = [...saved, ...add, ...remove];
    const off = [
      ...new Set([...(this.list?.off ?? []), ...before.filter((topic) => this.#closed.has(topic))]),
    ];
    this.#writes(topics, whole ? [] : off.filter((one) => !named.includes(one)));
    if (start) this.#wantsReplaces = false;
    for (const topic of [...named, ...later, ...refused.map((one) => one.topic)])
      this.#added.delete(topic);
    return {
      status: "stored",
      list: this.#shows(),
      added: [...this.#added].filter((topic) => topics.includes(topic)),
      refused,
      ...gap,
      ...(later.length > 0 ? { later: { topics: later, retry_after_ms: this.#waitMs } } : {}),
    };
  }

  beats(): KnownMail {
    return {
      state: "known",
      mailbox_id: "m1",
      log_id: this.log,
      list_seq: this.list?.seq ?? null,
      list_write: this.list?.write ?? null,
      list_read: true,
      newest: new Map([["s", 0n]]),
      taken_off: this.#off(this.list?.off ?? []),
      gaps: false,
      given_again: false,
      replaces_wanted: this.#wantsReplaces,
    };
  }

  get #standingWrite(): string | null {
    return this.list?.write ?? this.#lastWrite;
  }

  #hasNoList(): Extract<SessionListResult, { readonly status: "no_list" }> {
    const came_by = this.#stay;
    const last_write = this.#standingWrite;
    return { status: "no_list", last_write, ...(came_by === undefined ? {} : { came_by }) };
  }

  #loses(lists: readonly Stored[]): void {
    if (lists.length === 0) return;
    for (const { write } of lists) this.#lostWrites.add(write);
    this.#gapCount += 1;
    this.#gap = {
      gap_id: hexId("gap", this.#gapCount),
      kind: "lost",
      session: "s",
      mailbox_id: "m1",
      since: 1,
    };
  }

  #shownGap(): { readonly gap?: SessionMailPageGap } {
    return this.#gap === undefined ? {} : { gap: this.#gap };
  }

  #stayed(): { readonly cameBy?: bigint } {
    return this.#stay === undefined ? {} : { cameBy: this.#stay };
  }

  #moved(): readonly string[] {
    return [...this.#added].filter((topic) => !this.#closed.has(topic));
  }

  #writes(topics: readonly string[], off: readonly string[]): boolean {
    if (this.list !== undefined) this.#before.push(this.list);
    this.#highest += 1n;
    this.list = { seq: this.#highest, write: this.#newWrite(), ...this.#stayed(), topics, off };
    this.#lastWrite = null;
    this.#wantsAll = false;
    this.#isLossKnown = true;
    this.#proven = undefined;
    return true;
  }

  #newWrite(): string {
    this.#writeCount += 1;
    return hexId("write", this.#writeCount);
  }

  #shows(): SessionList {
    const { seq, write, cameBy, topics, off } = this.list ?? {
      seq: 0n,
      write: hexId(),
      topics: [],
      off: [],
    };
    return {
      log_id: this.log,
      list_seq: seq,
      write,
      list_id: `${this.log}.${seq}`,
      topics,
      leaves_out: topics.map((topic) => ({ topic, what: ["checks"] })),
      taken_off: this.#off(off),
      ...(cameBy === undefined ? {} : { came_by: cameBy }),
    };
  }

  #off(topics: readonly string[]): ReadonlyMap<string, readonly string[]> {
    return new Map(topics.length > 0 ? [[CLOSED, topics]] : []);
  }
}
