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
 * A whole number of minutes as the page shows an age or limit: "7 min" under an hour, else whole
 * hours and the minutes left, such as "30 h 44 min" or "2 h". Nothing is rounded, so an age and
 * its limit compare as their minutes do.
 */
export function minutesText(minutes: number): string {
  if (minutes < 60) return `${minutes} min`;
  const rest = minutes % 60;
  return `${Math.floor(minutes / 60)} h${rest === 0 ? "" : ` ${rest} min`}`;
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
  const normal = `In normal running, at most ${minutesText(limitMinutes)} old.`;
  return { old, text: old ? `Old data: ${minutesText(ageMinutes)} old. ${normal}` : normal };
}
