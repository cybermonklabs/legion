import type { ListCall } from "../../src/native-swallow/follows";
import type { Debts, LostList } from "./list-order-debts";
import type { Fault, Outside } from "./list-order-facts";
import type { MarkJudge } from "./list-order-marks";
import type { TopicJudge } from "./list-order-topics";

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

  goes({ next, last, isOut, saves }: Outside): void {
    const isAsking = this.#debts.question !== undefined;
    if (next === undefined) {
      if (isAsking || this.#marks.holding.length > 0 || this.#marks.lacksMark(saves)) return;
      const owed = this.#debts.owed(this.#topics);
      if (owed !== undefined) this.#fault(owed);
      this.#debts.dropsDoubtful();
      this.#topics.removals.dropsDoubtfulWords();
      return;
    }
    for (const what of this.#marks.holding)
      this.#fault(`rule 7: a list goes before the save of ${what}`);
    if (isAsking) this.#fault("rule 7: a list goes before the host has given its own");
    if (this.#marks.lacksMark(saves)) this.#fault("rule 9: a list goes before the mark is saved");
    if (next.new_session !== this.#debts.isOfNew)
      this.#fault("rule 7: new_session is not said until the first stored alone");
    if (this.#debts.lost !== undefined) this.#goesWhole(next, this.#debts.lost);
    else this.#goesInPart(next, last, isOut);
  }

  #goesWhole(call: ListCall, { base, topics }: LostList): void {
    if (!call.whole) {
      this.#fault("rule 7: after no_list something else goes than the list");
      return;
    }
    if (!call.start) this.#fault("rule 13: a whole list goes without start");
    if (call.base?.log_id !== base?.log_id || call.base?.list_seq !== base?.list_seq)
      this.#fault("rule 7: a whole list goes on another base");
    const wish = (topic: string) =>
      base === null ? this.#topics.wishes.newest(topic)?.kind : undefined;
    const isOpen = (topic: string): boolean => this.#topics.wishes.isRemovalUnsaved(topic);
    const isLeftOut = (topic: string): boolean => wish(topic) === "unfollow" || isOpen(topic);
    if (topics.some((topic) => !call.add.includes(topic) && !isLeftOut(topic)))
      this.#fault("rule 7: a whole list lacks a topic");
    const isIn = (topic: string): boolean => topics.includes(topic) || isOpen(topic);
    if (call.add.some((topic) => !isIn(topic) && wish(topic) !== "follow"))
      this.#fault("rule 7: a whole list has a topic too many");
  }

  #goesInPart(call: ListCall, last: ListCall | undefined, isOut: boolean): void {
    if (call.whole) {
      this.#fault("rule 7: a whole list goes without no_list");
      return;
    }
    const { add, remove, saved, base } = call;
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
    if (saved.some((topic) => !this.#topics.removals.hasWord(topic)))
      this.#fault('rule 10: "saved" names a topic that the host has not saved');
    const isKnown = base !== null && base.log_id === known?.log && base.list_seq === known.seq;
    const isNull = base === null && (known === undefined || this.#debts.nullBase !== "no");
    if (this.#debts.nullBase === "yes" ? !isNull : !isKnown && !isNull)
      this.#fault("rule 7: a list goes on another base than the last list taken in");
    const isOwed =
      this.#debts.owed(this.#topics) !== undefined ||
      this.#debts.start === "may" ||
      this.#debts.query === "may";
    if (!isOwed && !this.#topics.removals.hasWord() && !isOut)
      this.#fault("rule 7: a list goes that nobody owes");
  }
}
