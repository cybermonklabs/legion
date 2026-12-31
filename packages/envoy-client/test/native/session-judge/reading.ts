import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";

/** @internal The furthest point any eligible observation permits, not the mandatory number in `had`. */
export function readingOf({ pageThrough, liveThrough }: Facts): SessionPlace | undefined {
  return pageThrough === undefined ||
    (liveThrough !== undefined && liveThrough.seq > pageThrough.seq)
    ? liveThrough
    : pageThrough;
}
