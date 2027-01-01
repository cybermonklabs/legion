import type { SessionPlace } from "@legion/contracts/envoy-native";
import { passedFor } from "./fanout-log";
import { isAnyGiven } from "./given-again";
import { newestSeen, readFrom } from "./recovery-view";
import type { ServiceState, SessionRecord, StoredList } from "./types";
import { listInForce } from "./view";

/** @internal A session counts as gone after this time without a heartbeat. */
export const GONE_MS = 300_000;

/** @internal How long the own mail waits for what fan-out still owes a replaced session. */
const INHERITED_WAIT_MS = 60_000;

/** @internal The way that the direct mail of a session takes. */
export interface Way {
  /** @internal Who gets it. Absent where it goes into the session's own mailbox. */
  readonly end?: string;
  readonly handovers: readonly StoredList[];
}

/** @internal A handover leads on only to a later one, so no way closes to a circle. */
export function follow(session: string, entryOf: (session: string) => StoredList | undefined): Way {
  const handovers: StoredList[] = [];
  for (let at = session; ; ) {
    const entry = entryOf(at);
    if (entry === undefined) return { handovers };
    if (entry.handover === undefined)
      return handovers.length === 0 ? { handovers } : { end: at, handovers };
    const before = handovers.at(-1);
    if (before !== undefined && entry.since <= before.since) return { handovers };
    handovers.push(entry);
    at = entry.handover.to;
  }
}

export function wayOf(state: ServiceState, session: string, now: number): Way {
  return follow(session, (at) =>
    state.back.has(at) ? undefined : listInForce(state, at, now).current
  );
}

/** @internal The mailbox of a replaced session that is not finished. */
export interface Inherited {
  readonly session: string;
  readonly from: SessionPlace;
  readonly newest: bigint;
  readonly hasGaps: boolean;
  readonly isGivenAgain: boolean;
  /** @internal Fan-out has passed each handover on the way, so nothing more comes into this mailbox. */
  readonly isPassed: boolean;
  readonly takenAt: number;
  /** @internal Until then the reader's own mail waits for what is still to come here. */
  readonly awaitedUntil: number;
}

/** @internal The sessions whose mail leads to `reader`, the newest first. */
export function ledTo(state: ServiceState, reader: string, now: number): string[] {
  return (state.records.names.get(reader)?.sessions ?? [])
    .map(({ session }) => session)
    .filter((session) => wayOf(state, session, now).end === reader);
}

function isSettled(
  { log, records, mailboxes, fanout }: ServiceState,
  { log_id, records_id, mailbox_id, fanout_id }: SessionRecord
): boolean {
  return (
    log_id === log.id &&
    records_id === records.id &&
    mailbox_id === mailboxes.id &&
    fanout_id === fanout.id
  );
}

/** @internal The replaced sessions whose mailboxes `reader` reads, the newest first. */
export function inheritedBy(state: ServiceState, reader: string, now: number): Inherited[] {
  const { log, records, mailboxes, fanout, settings } = state;
  const own = listInForce(state, reader, now).current;
  return ledTo(state, reader, now).flatMap((session) => {
    const record = records.sessions.get(session);
    if (record === undefined) return [];
    const { handovers } = wayOf(state, session, now);
    const passed = passedFor(fanout, log, session);
    const hasPassed = (entry: StoredList | undefined) =>
      entry?.list.log_id === log.id && entry.log_seq <= passed;
    const from = readFrom(record, handovers[0]);
    const newest = newestSeen(mailboxes.entries.get(session) ?? [], settings.seesUpTo)?.seq ?? 0n;
    const isPassed = handovers.every(hasPassed);
    if (
      isSettled(state, record) &&
      isPassed &&
      hasPassed(own) &&
      record.gaps.length === 0 &&
      !isAnyGiven(record) &&
      from.seq >= newest
    )
      return [];
    const takenAt = Math.max(...handovers.map(({ handover }) => handover?.storedAt ?? 0));
    return [
      {
        session,
        from,
        newest,
        hasGaps: record.gaps.length > 0,
        isGivenAgain: isAnyGiven(record),
        isPassed,
        takenAt,
        awaitedUntil: takenAt + INHERITED_WAIT_MS,
      },
    ];
  });
}
