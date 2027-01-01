import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { SessionRecord } from "./types";

const MOST_GAPS = 32;

export interface Loss {
  readonly since: number;
  readonly open_start?: true;
  readonly last_lost?: bigint;
}

/** @internal What a gap says, where that is not a loss in the mailbox of the record's own session. */
export interface GapWords extends Partial<Loss> {
  readonly kind?: string;
  readonly session?: string;
  readonly to?: string;
}

export function asOne(first: Loss, ...others: readonly Loss[]): Loss {
  return others.reduce((one, other) => {
    const last_lost =
      one.last_lost === undefined ||
      (other.last_lost !== undefined && other.last_lost > one.last_lost)
        ? other.last_lost
        : one.last_lost;
    return {
      since: Math.min(one.since, other.since),
      ...(one.open_start || other.open_start ? { open_start: true as const } : {}),
      ...(last_lost === undefined ? {} : { last_lost }),
    };
  }, first);
}

type Gaps = Pick<SessionRecord, "gaps">;
type LostPlace = Pick<SessionMailPageGap, "kind" | "session" | "mailbox_id">;
type Pair = readonly [SessionMailPageGap, SessionMailPageGap];

function newestLost(gaps: readonly SessionMailPageGap[], { session, mailbox_id }: LostPlace) {
  return gaps
    .filter(
      (gap) => gap.kind === "lost" && gap.session === session && gap.mailbox_id === mailbox_id
    )
    .at(-1);
}

function newestPair(gaps: readonly SessionMailPageGap[]): Pair | undefined {
  for (let index = gaps.length - 1; index > 0; index -= 1) {
    const newer = gaps[index];
    const older = newer?.kind === "lost" ? newestLost(gaps.slice(0, index), newer) : undefined;
    if (older !== undefined && newer !== undefined) return [older, newer];
  }
  return undefined;
}

/** @internal Whether the record can take this gap, alone or joined, or once two others are joined for it. */
export function hasRoom({ gaps }: Gaps, gap: LostPlace): boolean {
  return (
    gaps.length < MOST_GAPS ||
    (gap.kind === "lost" && newestLost(gaps, gap) !== undefined) ||
    newestPair(gaps) !== undefined
  );
}

function join(record: Gaps, [older, newer]: Pair, id: () => string): SessionMailPageGap {
  const { kind, session, mailbox_id } = older;
  const joined = { gap_id: id(), kind, session, mailbox_id, ...asOne(older, newer) };
  record.gaps = record.gaps
    .filter((gap) => gap !== older)
    .map((gap) => (gap === newer ? joined : gap));
  return joined;
}

export function noteGap(
  record: Gaps,
  gap: SessionMailPageGap,
  id: () => string
): SessionMailPageGap {
  const gaps = [...record.gaps, gap];
  const pair = gaps.length > MOST_GAPS ? newestPair(gaps) : undefined;
  if (gaps.length > MOST_GAPS && pair === undefined) throw new Error("the record has no room");
  record.gaps = gaps;
  if (pair === undefined) return gap;
  const joined = join(record, pair, id);
  return pair.includes(gap) ? joined : gap;
}

export function noteLostList(
  record: Gaps,
  gap: SessionMailPageGap,
  id: () => string
): SessionMailPageGap {
  const open = newestLost(record.gaps, gap);
  if (open === undefined) return noteGap(record, gap, id);
  record.gaps = [...record.gaps, gap];
  return join(record, [open, gap], id);
}
