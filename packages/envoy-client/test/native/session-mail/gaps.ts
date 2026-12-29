import type { SessionMailGap, SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { SessionRecord } from "./types";

const MOST_GAPS = 32;

export function sameGap(a: SessionMailGap, b: SessionMailGap): boolean {
  return (
    a.kind === b.kind &&
    a.session === b.session &&
    a.mailbox_id === b.mailbox_id &&
    a.last_lost === b.last_lost &&
    a.since === b.since &&
    a.to === b.to
  );
}

function distinct(
  gap: SessionMailPageGap,
  others: readonly SessionMailGap[],
  step = 1
): SessionMailPageGap {
  while (others.some((other) => sameGap(other, gap))) gap = { ...gap, since: gap.since + step };
  return gap;
}

export interface Loss {
  readonly since: number;
  readonly open_start?: true;
  readonly last_lost?: bigint;
}

function higher(one: bigint | undefined, other: bigint | undefined): bigint | undefined {
  if (one === undefined || (other !== undefined && other > one)) return other;
  return one;
}

export function asOne(first: Loss, ...others: readonly Loss[]): Loss {
  return others.reduce((one, other) => {
    const last_lost = higher(one.last_lost, other.last_lost);
    return {
      since: Math.min(one.since, other.since),
      ...(one.open_start || other.open_start ? { open_start: true as const } : {}),
      ...(last_lost === undefined ? {} : { last_lost }),
    };
  }, first);
}

function newestLost(
  gaps: readonly SessionMailPageGap[],
  mailbox: string
): readonly SessionMailPageGap[] {
  return gaps.filter(({ kind, mailbox_id }) => kind === "lost" && mailbox_id === mailbox).slice(-2);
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

/** @internal A record holds 32 gaps. A further loss of this mailbox needs two lost ones of one mailbox to join. */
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
  ended: readonly SessionMailGap[]
): SessionMailPageGap {
  const { kind, session, mailbox_id } = older;
  const loss = asOne(older, newer);
  const others = record.gaps.filter((gap) => gap !== older && gap !== newer);
  const gap = distinct(
    { kind, session, mailbox_id, ...loss, since: loss.since - 1 },
    [...others, older, newer, ...ended],
    -1
  );
  record.gaps = [...others, gap];
  return gap;
}

/** @internal `ended` are the gaps that the same call has ended: a new one takes none of their names. */
export function noteGap(
  record: SessionRecord,
  gap: SessionMailPageGap,
  ended: readonly SessionMailGap[] = []
): SessionMailPageGap {
  const named = distinct(gap, [...record.gaps, ...ended]);
  const gaps = [...record.gaps, named];
  const pair = gaps.length > MOST_GAPS ? newestPair(gaps) : undefined;
  if (gaps.length > MOST_GAPS && pair === undefined) throw new Error("the record has no room");
  record.gaps = gaps;
  return pair === undefined ? named : join(record, pair, ended);
}

/** @internal A lost list joins an open `lost` gap of the same mailbox. */
export function noteLostList(
  record: SessionRecord,
  gap: SessionMailPageGap,
  ended: readonly SessionMailGap[] = []
): SessionMailPageGap {
  const open = newestLost(record.gaps, gap.mailbox_id).at(-1);
  return open === undefined ? noteGap(record, gap, ended) : join(record, [open, gap], ended);
}
