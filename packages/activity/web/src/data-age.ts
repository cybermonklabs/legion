import type { Receipt } from "../../shared/contract";

/**
 * The age at `now` of data that ends at `from`, against the limit the server states for its
 * generation (`limitSeconds`, what normal running gives). Age and limit are whole minutes, both
 * rounded up, and the data is old only once its age passes the limit as shown, so the two never
 * contradict each other.
 */
export function ageAgainstLimit(
  from: string,
  limitSeconds: number,
  now: number
): { ageMinutes: number; limitMinutes: number; old: boolean } {
  const limitMinutes = Math.max(1, Math.ceil(limitSeconds / 60));
  const ageMinutes = Math.ceil(Math.max(0, now - Date.parse(from)) / 60_000);
  return { ageMinutes, limitMinutes, old: ageMinutes > limitMinutes };
}

/**
 * The data's age at `now` against the limit the server states for its generation, in the words
 * the page shows (`ageAgainstLimit`); null when the receipt states no limit. The age counts from
 * the data's end (`dataThrough`, the refresh's cut; `publishedAt` from a server that does not
 * state it). When a surface page shows data older than the generation (`surfaceData.reason`),
 * the age counts from that data; a page with no data yet states no age.
 */
export function dataAge(receipt: Receipt, now: number): { old: boolean; text: string } | null {
  const limit = receipt.ageLimitSeconds;
  if (limit === undefined) return null;
  const surface = receipt.surfaceData;
  const from = surface?.reason ? surface.dataFrom : (receipt.dataThrough ?? receipt.publishedAt);
  if (from === null || from === undefined) return null;
  const { ageMinutes, limitMinutes, old } = ageAgainstLimit(from, limit, now);
  return {
    old,
    text: old
      ? `Old data: ${span(ageMinutes)} old, normally under ${span(limitMinutes)}`
      : `${span(ageMinutes)} old`,
  };
}

/** Whole minutes as the page writes a span: minutes below an hour, hours below two days, then days. */
export function span(minutes: number) {
  if (minutes < 60) return `${minutes} min`;
  if (minutes < 48 * 60) return `${Math.floor(minutes / 60)} h`;
  return `${Math.floor(minutes / (24 * 60))} days`;
}
