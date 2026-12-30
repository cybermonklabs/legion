import type { SessionList, SessionTopicRefusal } from "@legion/contracts/envoy-native";
import type { ListAt, TopicChange } from "../client";
import type { RunEvent, Save } from "../events";
import type { Facts } from "./facts";
import type { Known } from "./known";
import { atOf, changeOf } from "./known-list";
import { LONGER } from "./lanes";
import { same } from "./told";

const AGAIN_MS = 5_000;
const ELSEWHERE = "changed_elsewhere";

export interface Removal {
  savedAt: number | undefined;
}

export interface TakenIn {
  readonly list: SessionList;
  readonly refused: readonly SessionTopicRefusal[];
  /** The host has to name its topics before this list is saved. */
  needsHost: boolean;
  isSaved: boolean;
}

/** What waits for the host's disk: lists, removals, and what no `list` may overtake. */
export class SaveState {
  readonly #facts: Facts;
  readonly taken = new Map<string, TakenIn>();
  readonly told = new Map<string, Removal>();
  readonly owedRemovals = new Map<string, string>();
  /**
   * Removals that a heartbeat named before the first list of the start, or that a later answer names no more. A library
   * may tell them once.
   */
  readonly mayTell = new Set<string>();
  readonly #adds = new Map<number, readonly string[]>();
  #before: readonly string[] | undefined;
  isAsking = false;
  /** Topics of the host that the last taken list lacks, and that come back with its save. */
  restored: readonly string[] = [];
  hasRestored = false;
  open: Save | undefined;
  failed: Save | undefined;
  failedAt = 0;

  constructor(facts: Facts) {
    this.#facts = facts;
  }

  static keyOf({ logId, listSeq }: ListAt): string {
    return `${logId} ${listSeq}`;
  }

  get failedMost(): number {
    return this.failed === undefined ? 0 : this.failedAt + AGAIN_MS * LONGER;
  }

  /** A save that says the mark, that all follows are gone, or that a topic comes back goes before each `list`. */
  get isHolding(): boolean {
    const save = this.open ?? this.failed;
    if (save === undefined) return this.restored.length > 0;
    const { news } = save;
    const isBack = news.takenOn.some(({ topic }) => news.list?.topics.includes(topic) === false);
    return (
      isBack || news.listWasAsked === true || news.followsGone === true || this.restored.length > 0
    );
  }

  isRemovalOpen(topic: string): boolean {
    const removal = this.told.get(topic);
    const unsaved = (this.open ?? this.failed)?.news.takenOff ?? [];
    return (
      this.owedRemovals.has(topic) ||
      (removal !== undefined && removal.savedAt === undefined) ||
      unsaved.some((one) => one.topic === topic && one.reason !== ELSEWHERE)
    );
  }

  take(event: RunEvent): void {
    if (event.kind === "start") this.#begin();
    const { known } = this.#facts;
    if (known === undefined) return;
    switch (event.kind) {
      case "ask":
        this.isAsking = true;
        return;
      case "topics":
        this.isAsking = false;
        this.#takeTopics(known, event.topics === "not-known" ? [] : event.topics);
        return;
      case "save": {
        const isRepeat = this.failed !== undefined && same(this.failed.news, event.save.news);
        this.open = event.save;
        for (const { topic, reason } of event.save.news.takenOff) {
          if (reason === ELSEWHERE) continue;
          this.owedRemovals.delete(topic);
          this.mayTell.delete(topic);
          if (!isRepeat && !this.told.has(topic)) this.told.set(topic, { savedAt: undefined });
        }
        return;
      }
      case "saved":
        this.open = undefined;
        this.failed = event.isSaved ? undefined : event.save;
        this.failedAt = this.#facts.now();
        if (event.isSaved) this.#takeSaved(event.save);
        return;
      case "call":
        if (event.call.verb !== "list") return;
        this.#adds.set(event.call.id, changeOf(event.call)?.add ?? []);
        return;
      case "answer":
        this.#takeAnswer(known, event);
        return;
      default:
        return;
    }
  }

  #begin(): void {
    for (const one of [this.taken, this.told, this.owedRemovals, this.mayTell]) one.clear();
    this.isAsking = false;
    this.restored = [];
    this.hasRestored = false;
    this.open = undefined;
    this.failed = undefined;
  }

  #takeSaved({ news }: Save): void {
    for (const { topic, reason } of news.takenOff) {
      const removal = this.told.get(topic);
      if (reason !== ELSEWHERE && removal !== undefined) removal.savedAt = this.#facts.now();
    }
    if (news.list === undefined) return;
    const taken = this.taken.get(SaveState.keyOf(news.list.at));
    if (taken !== undefined) taken.isSaved = true;
    this.hasRestored = this.restored.length > 0;
    this.restored = [];
  }

  #takeTopics({ list }: Known, topics: readonly TopicChange[]): void {
    const last = [...this.taken.values()].at(-1);
    if (last === undefined || !last.needsHost) return;
    last.needsHost = false;
    this.#restore(last.list, topics, this.#before ?? list.topics ?? []);
  }

  #restore(got: SessionList, topics: readonly TopicChange[], before: readonly string[]): void {
    const off = new Set([...got.taken_off.values()].flat());
    this.restored = topics
      .filter(
        ({ topic, kind }) => kind === "follow" && !got.topics.includes(topic) && !off.has(topic)
      )
      .filter(({ topic, wasFollowed }) => wasFollowed || before.includes(topic))
      .map(({ topic }) => topic);
  }

  #takeAnswer(known: Known, event: Extract<RunEvent, { readonly kind: "answer" }>): void {
    const { call, answered } = event;
    if (known.heard.has(call.id) || answered === undefined) return;
    const { list } = known;
    const isCurrent = known.lanes.heartbeat.open?.id === call.id;
    if (answered.verb === "heartbeat" && "result" in answered.answer && isCurrent) {
      const { mail } = answered.answer.result;
      if (mail?.state !== "known") return;
      if (list.lastAnswerAt === 0) {
        for (const topic of [...mail.taken_off.values()].flat()) this.mayTell.add(topic);
        return;
      }
      if (call.at < list.lastAnswerAt) return;
      const asked = new Set([...list.tries.keys()].flatMap((id) => this.#adds.get(id) ?? []));
      this.#hearRemovals(mail.taken_off, call.at, asked);
      return;
    }
    if (answered.verb !== "list" || call.verb !== "list" || !list.tries.has(call.id)) return;
    const request = changeOf(call);
    if (request === undefined) return;
    if ("refusal" in answered.answer) return;
    const { result } = answered.answer;
    if (result.status === "ended") return;
    if (result.status === "no_list") {
      this.restored = [];
      return;
    }
    const at = atOf(result.list);
    if (result.status === "stored") {
      for (const topic of request.add) {
        if (!result.list.topics.includes(topic)) continue;
        this.told.delete(topic);
        this.owedRemovals.delete(topic);
      }
    }
    for (const topic of result.list.topics) {
      const base = list.at;
      const isNewer = base === undefined || (base.logId === at.logId && at.listSeq > base.listSeq);
      if (isNewer) this.told.delete(topic);
    }
    this.#hearRemovals(result.list.taken_off, call.at, new Set());
    const needsHost = result.status === "changed" && this.#needsHost(request, at);
    const refused = result.status === "stored" ? result.refused : [];
    this.taken.set(SaveState.keyOf(at), { list: result.list, refused, needsHost, isSaved: false });
    this.#before = list.topics;
    this.restored = [];
    const isFromHost = request.whole && list.recovery?.base === undefined;
    if (!needsHost || !isFromHost) return;
    const topics = request.add.flatMap((topic) => {
      const wish = list.wishes.filter(({ change }) => change.topic === topic).at(-1);
      return wish === undefined ? [] : [wish.change];
    });
    this.taken.set(SaveState.keyOf(at), {
      list: result.list,
      refused,
      needsHost: false,
      isSaved: false,
    });
    this.#restore(result.list, topics, list.topics ?? []);
  }

  #needsHost(request: NonNullable<ReturnType<typeof changeOf>>, at: ListAt): boolean {
    const { base } = request;
    const isSameLog = base !== null && base.log_id === at.logId;
    const isLower = isSameLog && at.listSeq < base.list_seq;
    const isMarked = request.start && this.#facts.truth.host.listWasAsked;
    return isLower || ((request.whole || isMarked) && !isSameLog);
  }

  #hearRemovals(
    named: ReadonlyMap<string, readonly string[]>,
    sentAt: number,
    asked: ReadonlySet<string>
  ): void {
    const all = new Map(
      [...named].flatMap(([reason, topics]) => topics.map((one) => [one, reason]))
    );
    for (const [topic, reason] of all) {
      if (!this.told.has(topic) && !asked.has(topic)) this.owedRemovals.set(topic, reason);
    }
    for (const [topic, { savedAt }] of this.told) {
      if (!all.has(topic) && savedAt !== undefined && sentAt >= savedAt) this.told.delete(topic);
    }
    for (const topic of this.owedRemovals.keys()) {
      if (all.has(topic)) continue;
      this.owedRemovals.delete(topic);
      this.mayTell.add(topic);
    }
  }
}
