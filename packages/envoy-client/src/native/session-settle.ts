import { giveUpRead, type Mailbox, type ReadCall } from "./mailbox";
import { answeredHere, heardElsewhere, type Naming } from "./session-elsewhere";
import { close, paced } from "./session-refusals";
import {
  type Attempt,
  drop,
  lane,
  outdate,
  remove,
  type SessionRequest,
  type Turn,
  update,
} from "./session-state";
import { answered, longer, opened, type Pace, unmoved } from "./session-waits";

export function paceOf(turn: Turn, attempt: Attempt): Pace {
  return attempt.kind === "refuse"
    ? (turn.state.refusals.pending.get(attempt.messageId) ?? {})
    : turn.state.lanes[attempt.kind];
}

export function paceTo(turn: Turn, attempt: Attempt, pace: Pace): void {
  if (attempt.kind !== "refuse") {
    lane(turn, attempt.kind, pace);
    return;
  }
  const { messageId } = attempt;
  const { refusals } = turn.state;
  if (refusals.pending.has(messageId))
    update(turn, { refusals: paced(refusals, (old, id) => (id === messageId ? pace : old)) });
  else if (pace.closedUntil !== undefined)
    update(turn, { refusals: close(refusals, messageId, pace.closedUntil) });
}

export function settle(
  turn: Turn,
  kind: "list" | "mail" | "receipt",
  call: number,
  canClear = true
): void {
  if (kind === "list") remove(turn, kind, call);
  else drop(turn, call);
  if (kind === "receipt")
    outdate(turn, (attempt) => attempt.kind === "receipt" && attempt.call < call);
  const pace = turn.state.lanes[kind];
  if (!canClear) return;
  const { wait } = pace;
  const newer = turn.state.attempts.filter((one) => one.kind === kind && one.call > call);
  const isPauseOver = wait?.call !== undefined && !newer.some((one) => one.call === wait.call);
  const isOfNewer = kind !== "mail" && isPauseOver && wait.call > call;
  if (!isOfNewer && (newer.length === 0 || isPauseOver)) lane(turn, kind, opened(pace, turn.now));
  else lane(turn, kind, answered(pace, turn.now));
}

export function settleRead(
  turn: Turn,
  { call, read }: Extract<Attempt, { kind: "mail" }>,
  isProgress: boolean
): void {
  const { lanes, mailbox } = turn.state;
  const isNewestSettled = mailbox.pagedFrom === mailbox.reads;
  settle(turn, "mail", call, !isPast(mailbox, read) || isNewestSettled);
  if (!isProgress) lane(turn, "mail", unmoved(lanes.mail, turn.state.lanes.mail, turn.now));
}

export function isPast(
  { reads, readsFrom }: Mailbox,
  { moment }: ReadCall,
  endedFrom = readsFrom
): boolean {
  return moment < reads && moment <= endedFrom;
}

export function defer(turn: Turn, attempt: Attempt, pace: Pace): void {
  drop(turn, attempt.call);
  if (attempt.kind === "mail")
    update(turn, { mailbox: giveUpRead(turn.state.mailbox, attempt.read) });
  paceTo(turn, attempt, attempt.isRepeated ? longer(paceOf(turn, attempt), pace) : pace);
}

export function hearElsewhere(
  turn: Turn,
  call: number,
  naming: Naming | undefined,
  other: string
): void {
  const { calls, elsewhere } = turn.state;
  if (naming === undefined || naming.store === other) return;
  update(turn, {
    elsewhere: heardElsewhere(elsewhere, naming, call, calls, turn.now, turn.random),
  });
}

export function hearHere(turn: Turn, naming: Naming): void {
  update(turn, { elsewhere: answeredHere(turn.state.elsewhere, naming) });
}

export function tellUnfit(turn: Turn, call: SessionRequest["verb"]): void {
  if (!turn.state.unfit.has(call))
    turn.acts.push({ kind: "tell", notice: { kind: "call-unfit", call } });
  update(turn, { unfit: new Set([...turn.state.unfit, call]) });
}

export function fit(turn: Turn, verb: "list" | "mail" | "receipt" | "refuse"): void {
  const unfit = new Set(turn.state.unfit);
  unfit.delete(verb);
  update(turn, { unfit });
}
