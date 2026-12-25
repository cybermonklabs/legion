import type { Receipt } from "../../shared/contract";

/**
 * The data's age at `now` against the limit the server states for its generation
 * (`ageLimitSeconds`, what normal running gives), in the words the page shows; null when the
 * receipt states no limit. The age counts from the data's end (`dataThrough`, the refresh's cut;
 * `publishedAt` from a server that does not state it). Age and limit are whole minutes, both
 * rounded up, and the data is old only once its age passes the limit as shown, so the two never
 * contradict each other. When a surface page shows data older than the generation
 * (`surfaceData.reason`), the age counts from that data; a page with no data yet states no age.
 */
export function dataAge(receipt: Receipt, now: number): { old: boolean; text: string } | null {
  const limit = receipt.ageLimitSeconds;
  if (limit === undefined) return null;
  const surface = receipt.surfaceData;
  const from = surface?.reason ? surface.dataFrom : (receipt.dataThrough ?? receipt.publishedAt);
  if (from === null || from === undefined) return null;
  const limitMinutes = Math.max(1, Math.ceil(limit / 60));
  const age = Math.max(0, now - Date.parse(from)) / 1_000;
  const normal = `In normal running, at most ${limitMinutes} min old.`;
  return age > limitMinutes * 60
    ? { old: true, text: `Old data: ${Math.ceil(age / 60)} min old. ${normal}` }
    : { old: false, text: normal };
}
