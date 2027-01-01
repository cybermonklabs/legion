import type {
  CanonicalScope,
  SessionGivenCopy,
  SessionGivenId,
} from "@legion/contracts/envoy-native";
import { maySee } from "./copies";
import type { Ledger } from "./ledger";
import { RETAIN_MS } from "./recovery-view";
import type { CopyEntry, Entry, SessionRecord } from "./types";

type Given = Pick<SessionRecord, "given_again" | "late">;

/** @internal What the operator's call to give mail again is answered. */
export type GivenAgainAnswer =
  | {
      readonly status: "marked";
      readonly given_at: number;
      readonly from: bigint;
      readonly to: bigint;
      readonly ends_open: boolean;
    }
  | { readonly status: "nothing" };

const lateOf = ({ late = [] }: Given) => late;

export const isAnyGiven = (record: Given): boolean =>
  record.given_again !== undefined || lateOf(record).length > 0;

/** @internal Each time is later than all before it in the record, so that no receipt for one settles another. */
function nextGivenAt(record: SessionRecord, now: number): number {
  const given_at = Math.max(now, (record.last_given_at ?? 0) + 1);
  record.last_given_at = given_at;
  return given_at;
}

/** @internal Gives the handled copies of a mailbox again: of a replaced session only those that it had not handled itself. */
export function giveAgain(ledger: Ledger, session: string, since = 0): GivenAgainAnswer {
  ledger.settle(session);
  const record = ledger.record(session);
  const isReplaced = ledger.current(session)?.handover !== undefined;
  const from = isReplaced ? record.place.seq + 1n : 1n;
  const to = (isReplaced ? record.others_place : record.place)?.seq ?? 0n;
  if (to < from) return { status: "nothing" };
  const now = ledger.clock.now();
  const ends_open = record.given_again !== undefined;
  const given_at = nextGivenAt(record, now);
  record.given_again = { next: from, to, since: Math.max(since, now - RETAIN_MS), given_at };
  return { status: "marked", given_at, from, to, ends_open };
}

/** @internal A server brings a copy that the session was told to be lost. */
export function bringLate(ledger: Ledger, session: string, seq: bigint): number {
  const record = ledger.record(session);
  const given_at = nextGivenAt(record, ledger.clock.now());
  record.late = [...lateOf(record), { seq, given_at }];
  return given_at;
}

export function confirmGiven(
  record: SessionRecord,
  session: string,
  named: readonly SessionGivenId[]
): void {
  for (const { given_at, session: of, seq } of named) {
    if (of !== session) continue;
    const open = record.given_again;
    if (open?.given_at === given_at && seq >= open.next && seq <= open.to) open.next = seq + 1n;
    record.late = lateOf(record).filter((one) => one.seq !== seq || one.given_at !== given_at);
  }
  if (record.given_again !== undefined && record.given_again.next > record.given_again.to)
    delete record.given_again;
}


function judge(
  ledger: Ledger,
  scope: CanonicalScope,
  entry: Entry,
  since: number
): "skip" | "later" | "copy" {
  const { state } = ledger;
  if (entry.type === "gap" || ledger.gone(entry)) return "skip";
  const { message } = entry;
  if (message.kind === "project_removed" || message.isInstruction) return "skip";
  const isHeld = state.holds[`${state.mailboxes.id}/${entry.seq}`] !== undefined;
  if (isHeld || entry.hidden) return "later";
  return message.first_at < since || !maySee(entry.copy, scope) ? "skip" : "copy";
}

/** @internal What one mailbox gives again now, the lowest numbers first. The stretch goes on past each copy that it gives no more. */
export function givenOf(
  ledger: Ledger,
  session: string,
  scope: CanonicalScope
): readonly { readonly entry: CopyEntry; readonly given: SessionGivenCopy }[] {
  const record = ledger.record(session);
  const entries = ledger.entries(session);
  const all: { readonly entry: CopyEntry; readonly given: SessionGivenCopy }[] = [];
  const give = (entry: Entry, given_at: number): void => {
    if (entry.type === "copy") all.push({ entry, given: { ...entry.copy, given_at } });
  };
  const open = record.given_again;
  let isOver = open !== undefined;
  for (const entry of entries) {
    if (open === undefined || entry.seq < open.next || entry.seq > open.to) continue;
    const word = judge(ledger, scope, entry, open.since);
    if (word === "skip") {
      if (isOver) open.next = entry.seq + 1n;
      continue;
    }
    isOver = false;
    if (word === "later") break;
    give(entry, open.given_at);
  }
  if (isOver) delete record.given_again;
  const late = lateOf(record).flatMap((one) => {
    const entry = entries.find(({ seq }) => seq === one.seq);
    return entry === undefined || ledger.gone(entry) ? [] : [{ ...one, entry }];
  });
  if (late.length < lateOf(record).length)
    record.late = late.map(({ seq, given_at }) => ({ seq, given_at }));
  for (const { entry, given_at } of late)
    if (judge(ledger, scope, entry, 0) === "copy") give(entry, given_at);
  return all.sort((one, other) => Number(one.entry.seq - other.entry.seq));
}
