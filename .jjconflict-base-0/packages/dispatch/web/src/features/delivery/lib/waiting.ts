import type { DeliveryPR, DeliveryWaitingPR } from "../../../api/types";

export interface WaitingPoint {
  at: string;
  count: number;
}

export type WaitingMerge = Pick<DeliveryPR, "merged_at" | "deployed_at"> | DeliveryWaitingPR;

interface WaitingEvent {
  at: number;
  atIso: string;
  delta: 1 | -1;
}

export function waitingSeries(
  merges: readonly WaitingMerge[],
  window: { start: string; end: string }
): WaitingPoint[] {
  const startMs = new Date(window.start).getTime();
  const endMs = new Date(window.end).getTime();

  const events: WaitingEvent[] = [];
  for (const merge of merges) {
    if (merge.merged_at === null) continue;
    const mergedMs = new Date(merge.merged_at).getTime();
    if (mergedMs <= endMs) events.push({ at: mergedMs, atIso: merge.merged_at, delta: 1 });
    if (merge.deployed_at !== null) {
      const deployedMs = new Date(merge.deployed_at).getTime();
      if (deployedMs <= endMs) events.push({ at: deployedMs, atIso: merge.deployed_at, delta: -1 });
    }
  }
  events.sort((a, b) => a.at - b.at);

  const points: WaitingPoint[] = [{ at: window.start, count: 0 }];
  let lastMs = startMs;
  let count = 0;
  for (const event of events) {
    count += event.delta;
    if (event.at < startMs) {
      points[0] = { at: window.start, count: Math.max(count, 0) };
      continue;
    }
    points.push({ at: event.atIso, count });
    lastMs = event.at;
  }

  if (points.length === 1 || lastMs !== endMs) points.push({ at: window.end, count });
  return points;
}
