import type { SessionList } from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { SessionNews } from "../../src/native/session-news";
import {
  type Due,
  type Fault,
  mayTell,
  mustTell,
  nothingDue,
  type Owed,
  type Place,
} from "./list-order-facts";
import { ELSEWHERE, type ListHost } from "./list-order-host";
import type { RemovalJudge } from "./list-order-removals";
import { OWN, TOPICS } from "./list-order-service";
import { isMarkedFollow, type WishJudge } from "./list-order-wishes";

/** Each list that is taken in, beside the one that the host has saved: each difference is told once, with its cause. */
export class SavedListJudge {
  readonly #fault: Fault;
  readonly #host: ListHost;
  readonly #wishes: WishJudge;
  readonly #removals: RemovalJudge;
  #due = nothingDue();
  #known?: Place & { readonly topics: readonly string[] };
  readonly #restoring = new Set<string>();
  readonly #unproved = new Set<string>();
  #tries: readonly ListCall[] = [];
  #isEndedBefore = new Set<string>();
  #isForgotten = false;

  constructor(host: ListHost, wishes: WishJudge, removals: RemovalJudge, fault: Fault) {
    this.#host = host;
    this.#wishes = wishes;
    this.#removals = removals;
    this.#fault = fault;
  }

  begins(due: Due): void {
    this.#due = due;
  }

  starts(): void {
    const { savedList } = this.#host.disk;
    this.#restoring.clear();
    this.#tries = [];
    this.#isEndedBefore = new Set(
      this.#wishes.open.filter(({ kind }) => kind === "unfollow").map(({ topic }) => topic)
    );
    this.#known =
      savedList === undefined
        ? undefined
        : { log: savedList.at.logId, seq: savedList.at.listSeq, topics: savedList.topics };
    this.#isForgotten = false;
  }

  get known(): (Place & { readonly topics: readonly string[] }) | undefined {
    return this.#known;
  }

  forgetsAll(): void {
    if (this.#known !== undefined) this.#known = { ...this.#known, topics: [] };
    this.#isForgotten = true;
  }

  proves(topic: string): void {
    this.#unproved.delete(topic);
  }

  loses(topic: string): void {
    if (this.#known !== undefined)
      this.#known = { ...this.#known, topics: this.#known.topics.filter((one) => one !== topic) };
  }

  #had(topic: string): boolean | undefined {
    return this.#known?.topics.includes(topic);
  }

  tries(call: ListCall): void {
    this.#tries = [...this.#tries, call];
  }

  isAnswered(call: ListCall): void {
    this.#tries = this.#tries.filter((other) => other !== call);
  }

  /** By rule 10 an older end explains a missing topic only by a try on the present base that has no answer. A program that
   * starts cannot know whether one was out. What else such a try can have brought needs no word. */
  #explains(topic: string, holds: boolean, isAnswered: boolean): Owed {
    const isOlder = this.#wishes.open.some(
      (wish) => wish.topic === topic && (wish.kind === "follow") === holds
    );
    const isTried =
      !isAnswered && this.#tries.some(({ add, remove }) => (holds ? add : remove).includes(topic));
    if (!holds && isOlder && isTried) return "yes";
    return isTried || (isOlder && (holds || this.#isEndedBefore.has(topic))) ? "may" : "no";
  }

  has(topic: string): boolean {
    return this.#had(topic) === true;
  }

  comesBack(topic: string, isUnknown: boolean): void {
    if (isUnknown || this.#restoring.has(topic)) return;
    if (this.#wishes.newest(topic)?.kind !== "follow") return;
    const had = this.#had(topic);
    const isMarked = this.#wishes.open.some((wish) => wish.topic === topic && isMarkedFollow(wish));
    if (!isMarked && had !== true) return;
    this.#due.restored.add(topic);
  }

  compares(
    topic: string,
    how: {
      readonly holds: boolean;
      readonly isExplained: boolean;
      readonly isAnswered: boolean;
      readonly isTold: boolean;
      readonly isNews: Owed;
    }
  ): void {
    const { holds, isExplained, isAnswered, isTold, isNews } = how;
    const due = this.#due;
    const had = this.#had(topic);
    if (isExplained || due.restored.has(topic) || this.#restoring.has(topic)) return;
    const kind = holds ? "follow" : "unfollow";
    if (this.#wishes.newest(topic)?.kind === kind) return;
    const isHeardGone = isTold || this.#isForgotten;
    if (had === undefined && !isHeardGone) return;
    const isExplainedByTry = this.#explains(topic, holds, isAnswered);
    if (isExplainedByTry === "may" && had !== holds) (holds ? due.mayAdd : due.mayLeave).add(topic);
    if (isExplainedByTry !== "no") return;
    if (!holds && had) due.left.add(topic);
    if (!holds || isNews === "no" || had) return;
    if (had === undefined) due.mayAdd.add(topic);
    else (isNews === "may" ? due.addedIfSaved : due.added).add(topic);
  }

  adopts(list: SessionList): void {
    this.#tries = [];
    this.#isEndedBefore.clear();
    if (this.#known === undefined)
      for (const topic of TOPICS)
        if (
          list.topics.includes(topic) !== this.#host.follows.has(topic) &&
          this.#wishes.newest(topic) === undefined
        )
          this.#unproved.add(topic);
    this.#known = {
      log: list.log_id,
      seq: list.list_seq,
      topics: list.topics.filter((topic) => !this.#due.older.has(topic)),
    };
  }

  comparesList(
    saved: NonNullable<SessionNews["list"]>,
    list: SessionList,
    on: readonly string[]
  ): void {
    const due = this.#due;
    for (const topic of TOPICS) {
      const isSaved = saved.topics.includes(topic);
      if (isSaved && !list.topics.includes(topic))
        this.#fault("rule 7: a list is saved with a topic that it lacks");
      if (isSaved && due.older.has(topic))
        this.#fault("rule 10: an older list is saved with a topic whose removal is told");
      const isLeftOut = due.older.has(topic) || due.mayBeOlder.has(topic);
      if (!isSaved && list.topics.includes(topic) && !isLeftOut)
        this.#fault("rule 7: a list is saved without a topic that it has");
      if (due.addedIfSaved.has(topic) && isSaved !== on.includes(topic))
        this.#fault(
          "rule 10: a topic is back in the saved list without a word, or told without it"
        );
      if (isSaved !== saved.leavesOut.some((gap) => gap.topic === topic))
        this.#fault("rule 10: what a topic leaves out is not saved with the topic");
      this.#removals.settlesDoubt(topic, isSaved);
    }
    if (this.#known !== undefined) this.#known = { ...this.#known, topics: saved.topics };
  }

  comparesTopics(on: readonly string[], words: readonly SessionNews[]): void {
    const due = this.#due;
    const off = words.flatMap(({ takenOff }) => takenOff);
    const moved = words.flatMap(({ takenOn }) =>
      takenOn.filter(({ reason }) => reason === "move").map(({ topic }) => topic)
    );
    mustTell(this.#fault, "rule 25: a topic added after a move is", moved, due.moved);
    mayTell(this.#fault, "rule 25: a topic is told as added after a move", moved, [
      ...due.moved,
      ...due.mayMove,
    ]);
    if (
      words.some(({ takenOn }) =>
        takenOn.some(({ reason }) => reason !== "move" && reason !== ELSEWHERE)
      )
    )
      this.#fault("rule 10: a topic is told as followed with another reason than its own");
    if ([...on, ...off.map(({ topic }) => topic)].includes(OWN))
      this.#fault("rule 10: a name of the session itself is told as taken on or off");
    const left = off.filter(({ reason }) => reason === ELSEWHERE).map(({ topic }) => topic);
    const removed = off.filter(({ reason }) => reason !== ELSEWHERE).map(({ topic }) => topic);
    if (on.some((topic) => this.#restoring.has(topic)))
      this.#fault("rule 10: a restored topic is told twice for one loss");
    mustTell(this.#fault, "rule 10: a restored topic is", on, due.restored);
    mustTell(this.#fault, "rule 10: a topic that another program added is", on, due.added);
    mayTell(this.#fault, "rule 10: a topic is told as followed", on, [
      ...due.moved,
      ...due.mayMove,
      ...due.restored,
      ...due.added,
      ...due.mayRestore,
      ...due.mayAdd,
      ...due.addedIfSaved,
    ]);
    mustTell(this.#fault, "rule 10: a topic that another program ended is", left, due.left);
    mayTell(this.#fault, "rule 10: a topic that another program ended is told", left, [
      ...due.left,
      ...due.mayLeave,
    ]);
    mustTell(this.#fault, "rule 10: a removal by the service is", removed, due.removed);
    mayTell(this.#fault, "rule 10: a removal by the service is told", removed, [
      ...due.removed,
      ...due.mayRemove,
    ]);
    if (
      words.some(({ takenOn, takenOff }) =>
        takenOn.some(({ topic }) => takenOff.some((other) => other.topic === topic))
      )
    )
      this.#fault("rule 10: one save tells a topic as back and as gone");
  }

  restores(on: readonly string[]): boolean {
    const { restored, mayRestore } = this.#due;
    const back = on.filter((topic) => restored.has(topic) || mayRestore.has(topic));
    for (const topic of back) this.#restoring.add(topic);
    return back.length > 0;
  }

  saved(back: readonly string[]): void {
    for (const topic of back) this.#restoring.delete(topic);
  }

  /** In the end the host knows the list in force, and the service waits for no word of it. */
  agrees(
    inForce: { readonly topics: readonly string[]; readonly off: readonly string[] },
    when: string
  ): void {
    const { follows, disk } = this.#host;
    for (const topic of TOPICS) {
      if (disk.savedList?.topics.includes(topic) !== inForce.topics.includes(topic))
        this.#fault(`rule 10: the saved list has other topics than the list in force ${when}`);
      if (this.#unproved.has(topic)) continue;
      if (follows.has(topic) && !inForce.topics.includes(topic))
        this.#fault(`rule 7: a topic of the host is gone without a word ${when}`);
      if (!follows.has(topic) && inForce.topics.includes(topic))
        this.#fault(`rule 10: a topic is followed without the host's knowledge ${when}`);
    }
    if (inForce.off.length > 0) this.#fault(`rule 10: the service still waits for "saved" ${when}`);
  }
}
