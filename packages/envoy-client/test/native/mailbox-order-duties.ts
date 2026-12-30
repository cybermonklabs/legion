import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import type { Named } from "./mailbox-order-names";
import type { Hold } from "./mailbox-order-rest";
import { type MailService, SESSION } from "./mailbox-order-service";
import type {
  Duty,
  LiveGate,
  ReadDemand,
  ReadGate,
  Statement,
} from "./mailbox-order-statements";

export interface Facts {
  readonly store: string | undefined;
  readonly number: bigint | undefined;
  readonly reach: bigint;
  readonly top: bigint;
  readonly isMore: boolean;
  readonly isRecovering: boolean;
  readonly named: Named;
  readonly hold: Hold;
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
  readonly dropped: readonly Dropped[];
  readonly isFinished: (id: string) => boolean;
}

export function owesStart({ number, named }: Facts): boolean {
  return number === undefined || named === "new" || named === "left";
}

export function readDuty(facts: Facts, gate: ReadGate): Duty {
  const { number, reach, top, isMore, isRecovering, named, hold } = facts;
  const { now, hasWaiting, isFree, gaps, until, listDue } = gate;
  if (listDue) return "must not";
  if (named === "new") return "must";
  const held = named === "perhaps" ? "may" : "must not";
  if (hold === "yes") return held;
  const owed = hold === "perhaps" ? "may" : "must";
  if (isRecovering || named === "left") return owed;
  if (number === undefined) return now < until ? held : owed;
  if (hasWaiting || !isFree) return held;
  if (reach > number || gaps || isMore) return owed;
  return top > number || hold === "perhaps" ? "may" : held;
}

export function* demandFaults(
  { store, number, reach, top, named }: Facts,
  demand: ReadDemand
): Generator<readonly [Statement, string]> {
  const after = demand.after.get(SESSION);
  const { reach: asked = 0n } = demand;
  const isBare = after === undefined && asked === 0n;
  if (named === "none" || (named === "perhaps" && !isBare)) {
    if (after !== number) yield ["number", `a read after ${after}, not ${number}`];
    if (asked < reach) yield ["reach", `${asked} for ${reach}`];
  } else if (!isBare) yield ["number", "another mailbox was named, and the read has a number"];
  if (asked > top) yield ["reach", `${asked} was never heard of here`];
  if (!isBare && demand.mailbox_id !== store) yield ["reach", "a number without its mailbox"];
}

export function liveDuty(facts: Facts, copy: SessionMailCopy, gate: LiveGate): Duty {
  const { number, isMore, named, hold } = facts;
  if (copy.before === undefined || copy.before !== number) return "must not";
  if (!gate.isFree || gate.hasWaiting || !gate.isOfList) return "must not";
  if (isMore || hold === "yes") return "must not";
  return hold === "perhaps" || named !== "none" ? "may" : "must";
}

export function* debtsAfter(facts: Facts, healed: Healed): Generator<string> {
  const { service, phase, since, isAtRest, firstOpen, dropped, isFinished } = healed;
  if (!isAtRest) yield "it goes on and on";
  if (facts.isRecovering) yield "the recovery has no page";
  if (firstOpen !== undefined) yield "one is unfinished";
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
