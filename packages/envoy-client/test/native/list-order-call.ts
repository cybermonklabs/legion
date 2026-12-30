import type { ListCall } from "../../src/native/follows";
import type { Debts, LostList } from "./list-order-debts";
import type { Fault, Outside } from "./list-order-facts";
import type { MarkJudge } from "./list-order-marks";
import { TOPICS } from "./list-order-service";
import type { TopicJudge } from "./list-order-topics";

const partsOf = ({ add, remove, saved }: ListCall): number =>
  add.length + remove.length + saved.length;

/** Only a follow that is too long by itself is refused. Beside anything else it goes out once more. */
export const isFollowAlone = (call: ListCall): boolean =>
  !call.whole && call.add.length === 1 && partsOf(call) === 1;

/** The `list` that the library would send now: one goes where one is owed, and it says what is owed and no more. */
export class CallJudge {
  readonly #fault: Fault;
  readonly #topics: TopicJudge;
  readonly #debts: Debts;
  readonly #marks: MarkJudge;

  constructor(topics: TopicJudge, debts: Debts, marks: MarkJudge, fault: Fault) {
    this.#topics = topics;
    this.#debts = debts;
    this.#marks = marks;
    this.#fault = fault;
  }

  goes({ canSend, next, last, isOut, saves }: Outside): void {
    const isAsking = this.#debts.question !== undefined;
    this.#debts.sees(last);
    if (this.#debts.lost !== undefined && !isAsking) this.#keeps(this.#debts.lost, last);
    if (!canSend) return;
    if (next === undefined) {
      const isHeld = isAsking || this.#marks.holding.length > 0 || this.#marks.lacksMark(saves);
      this.#debts.isStartLeft = !isHeld;
      if (isHeld) return;
      const owed = this.#debts.owed(this.#topics);
      if (owed !== undefined) this.#fault(owed);
      return;
    }
    this.#debts.isStartLeft = !next.start;
    for (const what of this.#marks.holding)
      this.#fault(`rule 7: a list goes before the save of ${what}`);
    if (isAsking) this.#fault("rule 7: a list goes before the host has given its own");
    if (this.#marks.lacksMark(saves)) this.#fault("rule 9: a list goes before the mark is saved");
    if (next.new_session !== this.#debts.isOfNew)
      this.#fault("rule 7: new_session is not said until the first stored alone");
    if (next.saved.some((topic) => !this.#topics.removals.hasWord(topic)))
      this.#fault('rule 10: "saved" names a topic that the host has not saved');
    if (this.#debts.lost !== undefined) this.#goesWhole(next, this.#debts.lost);
    else this.#goesInPart(next, last, isOut);
  }

  /** Until its removal is saved a topic can still stand in the whole list, and each later try may repeat that. A
   * remembered list that first goes out after that save lacks the topic. */
  #keeps(lost: LostList, last: ListCall | undefined): void {
    lost.isSent ||= last?.whole === true;
    const { wishes, removals } = this.#topics;
    for (const topic of TOPICS)
      if (wishes.isRemovalUnsaved(topic) && removals.isTold(topic)) lost.unsaved.add(topic);
      else if (lost.base !== null && !lost.isSent && lost.unsaved.delete(topic))
        lost.topics = lost.topics.filter((one) => one !== topic);
  }

  #goesWhole(call: ListCall, { base, topics, unsaved }: LostList): void {
    if (!call.whole) {
      this.#fault("rule 7: after no_list something else goes than the list");
      return;
    }
    if (!call.start) this.#fault("rule 13: a whole list goes without start");
    if (call.base?.log_id !== base?.log_id || call.base?.list_seq !== base?.list_seq)
      this.#fault("rule 7: a whole list goes on another base");
    if (call.remove.length > 0)
      this.#fault("rule 7: a whole list carries a change of the host beside its topics");
    if (topics.some((topic) => !call.add.includes(topic) && !unsaved.has(topic)))
      this.#fault("rule 7: a whole list lacks a topic");
    const isRemembered = (topic: string): boolean => base !== null && unsaved.has(topic);
    if (call.add.some((topic) => !topics.includes(topic) && !isRemembered(topic)))
      this.#fault("rule 7: a whole list has a topic too many");
  }

  /** What was too long together goes out in parts for as long as the same words of the host wait. */
  #goesInPieces(call: ListCall): void {
    const { open } = this.#topics.wishes;
    for (const { call: long, wishes } of this.#debts.tooLong) {
      if (partsOf(long) === 1) continue;
      const isAgain = (topic: string, topics: readonly string[]): boolean =>
        topics.includes(topic) && open.some((wish) => wish.topic === topic && wishes.has(wish.id));
      if (partsOf(call) > 1 && long.add.some((topic) => isAgain(topic, call.add)))
        this.#fault("rule 7: a follow of a call that was too long does not go alone");
      if (
        long.add.length === 0 &&
        long.remove.length > 0 &&
        long.remove.every((topic) => isAgain(topic, call.remove)) &&
        long.saved.every((topic) => call.saved.includes(topic))
      )
        this.#fault("rule 7: the ends of a call that was too long go out together again");
    }
  }

  /** A topic whose time in `later` is over can also go alone. */
  #carriesAll({ add, remove }: ListCall): void {
    const { wishes } = this.#topics;
    for (const { topic } of wishes.open) {
      const isEnd = wishes.newest(topic)?.kind === "unfollow";
      const isHeld = !isEnd && (wishes.hasWait(topic) || wishes.isRemovalUnsaved(topic));
      const isBesideOther = add.some((other) => wishes.hasWait(other));
      if (!isHeld && !isBesideOther && !(isEnd ? remove : add).includes(topic))
        this.#fault("rule 13: a list goes without a change of the host that waits");
    }
  }

  #goesInPart(call: ListCall, last: ListCall | undefined, isOut: boolean): void {
    if (call.whole) {
      this.#fault("rule 7: a whole list goes without no_list");
      return;
    }
    this.#goesInPieces(call);
    const { add, remove, base } = call;
    if (!isOut && !call.start && !this.#debts.rights && this.#debts.tooLong.length === 0)
      this.#carriesAll(call);
    const hasChange = add.length + remove.length > 0;
    const known = this.#topics.known;
    if (this.#debts.rights && hasChange)
      this.#fault("rule 6: a change goes before the list under the new rights");
    if ((this.#debts.start === "yes" || call.start) && hasChange)
      this.#fault("rule 7: a change goes before the sign-in");
    if (this.#debts.start === "yes" && !call.start)
      this.#fault("rule 7: a sign-in goes without start");
    if (this.#debts.start === "no" && call.start)
      this.#fault("rule 7: a start goes that nobody owes");
    if (add.some((topic) => this.#topics.wishes.isRemovalUnsaved(topic)))
      this.#fault("rule 10: a follow goes before the save that tells of its removal");
    else if (
      add.some(
        (topic) =>
          this.#topics.wishes.newest(topic)?.kind !== "follow" && !last?.add.includes(topic)
      )
    )
      this.#fault("rule 7: a topic is added that the host does not wish now");
    if (
      remove.some(
        (topic) =>
          this.#topics.wishes.newest(topic)?.kind !== "unfollow" && !last?.remove.includes(topic)
      )
    )
      this.#fault("rule 7: a topic is ended that the host does not end now");
    const isKnown = base !== null && base.log_id === known?.log && base.list_seq === known.seq;
    const isNull =
      base === null && (known === undefined || (call.start && this.#debts.nullBase !== "no"));
    if (this.#debts.nullBase === "yes" ? !isNull : !isKnown && !isNull)
      this.#fault("rule 7: a list goes on another base than the last list taken in");
    const isOwed =
      this.#debts.owed(this.#topics) !== undefined ||
      (this.#debts.start === "may" && call.start) ||
      this.#debts.query === "may" ||
      this.#topics.wishes.mayGo;
    if (!isOwed && !this.#topics.removals.hasWord() && !isOut)
      this.#fault("rule 7: a list goes that nobody owes");
  }
}
