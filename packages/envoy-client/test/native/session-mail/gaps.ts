import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { SessionRecord } from "./types";

const MOST_GAPS = 32;

export interface Loss {
  readonly since: number;
  readonly open_start?: true;
  readonly last_lost?: bigint;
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

function newestLost(gaps: readonly SessionMailPageGap[], mailbox: string) {
  return gaps.filter((gap) => gap.kind === "lost" && gap.mailbox_id === mailbox).slice(-2);
}

function newestPair(
  gaps: readonly SessionMailPageGap[]
): readonly [SessionMailPageGap, SessionMailPageGap] | undefined {
  for (const { mailbox_id } of [...gaps].reverse()) {
    const [older, newer] = newestLost(gaps, mailbox_id);
    if (older !== undefined && newer !== undefined) return [older, newer];
  }
  return undefined;
}

export function hasRoom({ gaps }: SessionRecord, mailbox: string): boolean {
  return (
    gaps.length < MOST_GAPS ||
    newestLost(gaps, mailbox).length > 0 ||
    newestPair(gaps) !== undefined
  );
}

function join(
  record: SessionRecord,
  [older, newer]: readonly [SessionMailPageGap, SessionMailPageGap],
  id: () => string
): SessionMailPageGap {
  const { kind, session, mailbox_id } = older;
  const gap = { gap_id: id(), kind, session, mailbox_id, ...asOne(older, newer) };
  record.gaps = [...record.gaps.filter((value) => value !== older && value !== newer), gap];
  return gap;
}

export function noteGap(
  record: SessionRecord,
  gap: SessionMailPageGap,
  id: () => string
): SessionMailPageGap {
  const gaps = [...record.gaps, gap];
  const pair = gaps.length > MOST_GAPS ? newestPair(gaps) : undefined;
  if (gaps.length > MOST_GAPS && pair === undefined) throw new Error("the record has no room");
  record.gaps = gaps;
  return pair === undefined ? gap : join(record, pair, id);
}

export function noteLostList(
  record: SessionRecord,
  gap: SessionMailPageGap,
  id: () => string
): SessionMailPageGap {
  const open = newestLost(record.gaps, gap.mailbox_id).at(-1);
  return open === undefined ? noteGap(record, gap, id) : join(record, [open, gap], id);
}
