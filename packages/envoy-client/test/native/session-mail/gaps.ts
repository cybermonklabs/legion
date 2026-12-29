import type { SessionMailGap, SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { SessionRecord } from "./types";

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
  others: readonly SessionMailPageGap[],
  step = 1
): SessionMailPageGap {
  while (others.some((other) => sameGap(other, gap))) gap = { ...gap, since: gap.since + step };
  return gap;
}

function pair(gaps: readonly SessionMailPageGap[]): readonly [number, number] {
  for (let newer = gaps.length - 1; newer >= 0; newer -= 1) {
    const first = gaps[newer];
    if (first?.kind !== "lost") continue;
    for (let older = newer - 1; older >= 0; older -= 1) {
      const second = gaps[older];
      if (second?.kind === "lost" && first.mailbox_id === second.mailbox_id) return [older, newer];
    }
  }
  throw new Error("32 gaps without two lost names to join");
}

export function noteGap(record: SessionRecord, gap: SessionMailPageGap): SessionMailPageGap {
  gap = distinct(gap, record.gaps);
  record.gaps.push(gap);
  if (record.gaps.length <= 32) return gap;
  const [older, newer] = pair(record.gaps);
  const first = record.gaps[older];
  const second = record.gaps[newer];
  if (first === undefined || second === undefined) throw new Error("missing gap to join");
  const last =
    first.last_lost === undefined
      ? second.last_lost
      : second.last_lost === undefined
        ? first.last_lost
        : first.last_lost > second.last_lost
          ? first.last_lost
          : second.last_lost;
  const open = first.open_start === true || second.open_start === true;
  record.gaps.splice(newer, 1);
  record.gaps.splice(older, 1);
  gap = distinct(
    {
      kind: "lost",
      session: first.session,
      mailbox_id: first.mailbox_id,
      since: Math.min(first.since, second.since) - 1,
      ...(open ? { open_start: true as const } : {}),
      ...(last === undefined ? {} : { last_lost: last }),
    },
    [...record.gaps, first, second],
    -1
  );
  record.gaps.push(gap);
  return gap;
}
