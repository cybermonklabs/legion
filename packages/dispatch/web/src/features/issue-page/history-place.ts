import { compareTimestamps } from "../../lib/timestamps";

export interface HistoryPlace {
  readonly at: string;
  readonly id: string;
  readonly seq: number;
}

export function comparePlaces(one: HistoryPlace, other: HistoryPlace): number {
  return (
    compareTimestamps(one.at, other.at) ||
    one.seq - other.seq ||
    (one.id < other.id ? -1 : one.id > other.id ? 1 : 0)
  );
}
