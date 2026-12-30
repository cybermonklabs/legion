import type {
  HeartbeatMail,
  SessionList,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native-swallow/follows";

export const T = "t";
export const U = "u";
export const TOPICS = [T, U] as const;
export const CLOSED = "private_project";
const MOST_AHEAD = 1_000_000n;

export type Answer = SessionListResult | "list_too_large";
export type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;

interface Stored {
  readonly seq: bigint;
  readonly topics: readonly string[];
  readonly off: readonly string[];
}

/** The service with its list log, which can lose, repeat and restore, and the other programs of the session. */
export class ListService {
  log = "l1";
  list: Stored | undefined = { seq: 2_000_010n, topics: [T], off: [] };
  #wantsReplaces = false;
  #isNarrow = false;
  readonly #closed = new Set<string>();
  readonly #unjudged = new Set<string>();
  #before: Stored[] = [{ seq: 2_000_000n, topics: [U], off: [] }];
  #highest = 2_000_010n;
  #wantsAll = false;

  recovers(): void {
    this.#isNarrow = false;
    this.#unjudged.clear();
  }

  hasRoomForOne(isNarrow: boolean): boolean {
    const isChanged = this.#isNarrow !== isNarrow;
    this.#isNarrow = isNarrow;
    return isChanged;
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
    this.list = undefined;
    this.#before = [];
    return true;
  }

  goesBack(): boolean {
    if (this.#before.length === 0) return false;
    this.list = this.#before.pop();
    return true;
  }

  goesFarBack(): boolean {
    if (this.#highest <= MOST_AHEAD) return false;
    this.#highest = 9n;
    this.list = { seq: 9n, topics: [], off: [] };
    this.#before = [];
    return true;
  }

  isRenamed(isRestored: boolean): boolean {
    if (isRestored) this.list = this.#before.pop();
    this.#wantsAll ||= isRestored;
    this.log = `l${Number(this.log.slice(1)) + 1}`;
    this.#highest = 8n;
    if (this.list !== undefined) this.list = { ...this.list, seq: 8n };
    this.#before = [];
    return true;
  }

  anotherSignsIn(): boolean {
    return this.#writes(this.list?.topics ?? [], this.list?.off ?? []);
  }

  anotherChanges(topic: string, isFollowed: boolean): boolean {
    const { topics = [], off = [] } = this.list ?? {};
    if (topics.includes(topic) === isFollowed || (isFollowed && this.#closed.has(topic)))
      return false;
    return this.#writes(
      isFollowed ? [...topics, topic] : topics.filter((one) => one !== topic),
      off.filter((one) => one !== topic)
    );
  }

  takesOff(topic: string): boolean {
    if (!this.list?.topics.includes(topic)) return false;
    this.#closed.add(topic);
    const { topics, off } = this.list;
    return this.#writes(
      topics.filter((one) => one !== topic),
      [...off, topic]
    );
  }

  judges({ base, start, whole, add, remove, saved }: ListCall): Answer {
    const own =
      base?.log_id === this.log && base.list_seq <= this.#highest + MOST_AHEAD
        ? base.list_seq
        : undefined;
    const isLost =
      this.list === undefined || (own === undefined ? this.#wantsAll : own > this.list.seq);
    if (isLost && !whole) return { status: "no_list" };
    if (!isLost && (whole || own !== this.list?.seq))
      return { status: "changed", list: this.#shows(), context_id: "rights" };
    const before = whole ? [] : (this.list?.topics ?? []);
    const refused: SessionTopicRefusal[] = add
      .filter((topic) => this.#closed.has(topic))
      .map((topic) => ({ topic, reason: CLOSED, instead: `${topic}.open` }));
    const later = add.filter(
      (topic) => this.#unjudged.has(topic) && !this.#closed.has(topic) && !before.includes(topic)
    );
    const topics = [...new Set([...before, ...add])].filter(
      (topic) => !remove.includes(topic) && !this.#closed.has(topic) && !later.includes(topic)
    );
    if (this.#isNarrow && topics.length > 1 && topics.length > before.length) {
      if (!whole) return "list_too_large";
      refused.push(...topics.splice(1).map((topic) => ({ topic, reason: "list_full" })));
    }
    const named = [...saved, ...add, ...remove];
    const off = [
      ...new Set([...(this.list?.off ?? []), ...before.filter((topic) => this.#closed.has(topic))]),
    ];
    this.#writes(topics, whole ? [] : off.filter((one) => !named.includes(one)));
    if (start) this.#wantsReplaces = false;
    return {
      status: "stored",
      list: this.#shows(),
      added: [],
      refused,
      ...(later.length > 0 ? { later: { topics: later, retry_after_ms: 1_000 } } : {}),
    };
  }

  beats(): KnownMail {
    return {
      state: "known",
      mailbox_id: "m1",
      log_id: this.log,
      list_seq: this.list?.seq ?? null,
      list_read: true,
      newest: new Map([["s", 0n]]),
      taken_off: this.#off(this.list?.off ?? []),
      gaps: false,
      given_again: false,
      replaces_wanted: this.#wantsReplaces,
    };
  }

  #writes(topics: readonly string[], off: readonly string[]): boolean {
    if (this.list !== undefined) this.#before.push(this.list);
    this.#highest += 1n;
    this.list = { seq: this.#highest, topics, off };
    this.#wantsAll = false;
    return true;
  }

  #shows(): SessionList {
    const { seq, topics, off } = this.list ?? { seq: 0n, topics: [], off: [] };
    return {
      log_id: this.log,
      list_seq: seq,
      list_id: `${this.log}.${seq}`,
      topics,
      leaves_out: topics.map((topic) => ({ topic, what: ["checks"] })),
      taken_off: this.#off(off),
    };
  }

  #off(topics: readonly string[]): ReadonlyMap<string, readonly string[]> {
    return new Map(topics.length > 0 ? [[CLOSED, topics]] : []);
  }
}
