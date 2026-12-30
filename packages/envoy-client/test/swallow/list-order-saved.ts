import type { SessionList } from "@legion/contracts/envoy-native";
import type { SessionNews } from "../../src/native-swallow/session-news";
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
import { TOPICS } from "./list-order-service";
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

  comesBack(topic: string, isUnknown: boolean): void {
    if (this.#wishes.newest(topic)?.kind !== "follow" || this.#restoring.has(topic)) return;
    const had = this.#had(topic);
    const isMarked = this.#wishes.open.some((wish) => wish.topic === topic && isMarkedFollow(wish));
    if (!isMarked && had !== true) return;
    if (isUnknown) {
      this.#due.mayRestore.add(topic);
      this.#due.mayLeave.add(topic);
    } else this.#due.restored.add(topic);
  }

  compares(
    topic: string,
    how: {
      readonly holds: boolean;
      readonly isExplained: boolean;
      readonly isTold: boolean;
      readonly isNews: Owed;
    }
  ): void {
    const { holds, isExplained, isTold, isNews } = how;
    const due = this.#due;
    const had = this.#had(topic);
    const wish = this.#wishes.newest(topic);
    if (wish !== undefined) {
      if (wish.kind === "unfollow" && holds && had !== true && isNews !== "no")
        due.mayAdd.add(topic);
      if (wish.kind === "follow" && !holds && had === true) due.mayLeave.add(topic);
      return;
    }
    const isHeardGone = isTold || this.#isForgotten;
    if (isExplained || (had === undefined && !isHeardGone)) return;
    if (!holds && had) due.left.add(topic);
    if (!holds || isNews === "no" || had) return;
    (isNews === "may" ? due.addedIfSaved : due.added).add(topic);
  }

  adopts(list: SessionList): void {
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
    const left = off.filter(({ reason }) => reason === ELSEWHERE).map(({ topic }) => topic);
    const removed = off.filter(({ reason }) => reason !== ELSEWHERE).map(({ topic }) => topic);
    if (on.some((topic) => this.#restoring.has(topic)))
      this.#fault("rule 10: a restored topic is told twice for one loss");
    mustTell(this.#fault, "rule 10: a restored topic is", on, due.restored);
    mustTell(this.#fault, "rule 10: a topic that another program added is", on, due.added);
    mayTell(this.#fault, "rule 10: a topic is told as followed", on, [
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
