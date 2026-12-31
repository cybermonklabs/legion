import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import type { Named } from "./mailbox-order-names";
import type { Hold } from "./mailbox-order-rest";
import { type MailService, SESSION } from "./mailbox-order-service";
import type { Duty, LiveGate, ReadDemand, ReadGate, Statement } from "./mailbox-order-statements";
import type { Words } from "./mailbox-order-unseen";

export interface Facts {
  readonly store: string | undefined;
  readonly number: bigint | undefined;
  readonly reach: bigint;
  readonly top: bigint;
  readonly isMore: boolean;
  readonly isRecovering: boolean;
  readonly named: Named;
  readonly hold: Hold;
  readonly isHeldByOther: boolean;
  readonly words: Words;
}

export interface Dropped {
  readonly id: string;
  readonly seq: bigint;
  readonly canBePassed: boolean;
}

interface Healed {
  readonly service: MailService;
  readonly phase: number;
  readonly since: bigint;
  readonly isAtRest: boolean;
  readonly firstOpen: bigint | undefined;
  readonly firstHeld: bigint | undefined;
  readonly dropped: readonly Dropped[];
  readonly isFinished: (id: string) => boolean;
}

function isPast(number: bigint | undefined, seq: bigint | undefined): boolean {
  return number !== undefined && seq !== undefined && seq <= number;
}

export function owesStart({ number, named, words }: Facts): boolean {
  return (
    number === undefined || named === "new" || named === "left" || isPast(number, words.unseen)
  );
}

function readDuty(facts: Facts, gate: ReadGate): Duty {
  const { number, reach, top, isMore, isRecovering, named, hold, isHeldByOther } = facts;
  const { unseen, doubtful, ahead } = facts.words;
  const { now, hasWaiting, isFree, gaps, until, listDue } = gate;
  if (listDue) return "must not";
  if (named === "new") return "must";
  const isDoubtful = named === "perhaps" && !(hold === "yes" && isHeldByOther);
  const held = isDoubtful || isPast(number, doubtful) ? "may" : "must not";
  if (hold === "yes") return held;
  const owed = hold === "perhaps" ? "may" : "must";
  if (isRecovering || named === "left") return owed;
  if (number === undefined) return now < until ? held : owed;
  if (isPast(number, unseen)) return owed;
  if (hasWaiting || !isFree) return held;
  if (reach > number || ahead === "must" || gaps || isMore) return owed;
  return top > number || ahead === "may" || hold === "perhaps" ? "may" : held;
}

function* demandFaults(
  { store, number, reach, top, named, words: { unseen, doubtful, missed } }: Facts,
  demand: ReadDemand
): Generator<readonly [Statement, string]> {
  const after = demand.after.get(SESSION);
  const { reach: asked = 0n } = demand;
  const isBare = after === undefined && asked === 0n;
  if (named === "none" || (named === "perhaps" && !isBare)) {
    if (isPast(number, unseen)) {
      if (after !== undefined) yield ["unseen", `a read after ${after} goes past ${unseen}`];
    } else if (after !== number && !(after === undefined && isPast(number, doubtful)))
      yield ["number", `a read after ${after}, not ${number}`];
    const first = missed(number ?? -1n);
    if (asked < reach) yield ["reach", `${asked} for ${reach}`];
    else if (asked < first)
      yield ["reach", `${asked} for ${first}, which only a dropped copy has shown`];
  } else if (!isBare) yield ["number", "another mailbox was named, and the read has a number"];
  if (asked > top) yield ["reach", `${asked} was never heard of here`];
  if (!isBare && demand.mailbox_id !== store) yield ["reach", "a number without its mailbox"];
}

export function* readFaults(
  facts: Facts,
  gate: ReadGate,
  demand: ReadDemand | undefined
): Generator<readonly [Statement, string]> {
  const duty = readDuty(facts, gate);
  if (demand === undefined) {
    const isUnseen = isPast(facts.number, facts.words.unseen) || facts.words.ahead === "must";
    const statement = facts.isRecovering ? "owed" : isUnseen ? "unseen" : "read";
    if (duty === "must") yield [statement, "none goes"];
    return;
  }
  if (duty === "must not") yield [facts.hold === "yes" ? "wait" : "early", "one goes"];
  yield* demandFaults(facts, demand);
}

export function liveDuty(facts: Facts, copy: SessionMailCopy, gate: LiveGate): Duty {
  const { number, isMore, named, hold } = facts;
  if (copy.before === undefined || copy.before !== number) return "must not";
  if (!gate.isFree || gate.hasWaiting || !gate.isOfList) return "must not";
  if (isMore || hold === "yes") return "must not";
  return hold === "perhaps" || named !== "none" ? "may" : "must";
}

export function* debtsAfter(facts: Facts, healed: Healed): Generator<string> {
  const { service, phase, since, isAtRest, firstOpen, firstHeld, dropped, isFinished } = healed;
  if (!isAtRest) yield "it goes on and on";
  if (facts.isRecovering) yield "the recovery has no page";
  const isHeld = isPast(facts.number, firstHeld) || facts.words.ahead === "must";
  if (firstOpen !== undefined || isHeld) yield "one is unfinished";
  if (facts.reach > (facts.number ?? 0n)) yield "a number is not reached";
  const visible = new Set(service.visible.map(({ seq }) => seq));
  const isPresent = facts.store === service.store;
  for (const { id, seq, canBePassed } of dropped)
    if (isPresent && visible.has(seq) && !isFinished(id) && !(canBePassed && seq <= service.place))
      yield `${id} came live and is not given`;
  if (phase === 0) return;
  for (const { message_id: id, seq } of service.visible)
    if (seq > since && !isFinished(id)) yield `${id} is not given`;
  if (service.showsFall(phase === 2) && service.place < service.last)
    yield "the place stays behind";
  if (service.gaps.length > 0) yield "a gap stays open";
}
