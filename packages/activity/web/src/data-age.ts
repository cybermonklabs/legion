import type { Receipt } from "../../shared/contract";

const minutes = (seconds: number) => `${Math.max(1, Math.round(seconds / 60))} min`;

/**
 * The data's age at `now` against the limit the server states for its generation
 * (`ageLimitSeconds`), in the words the page shows; null when the receipt states no limit.
 */
export function dataAge(receipt: Receipt, now: number): { old: boolean; text: string } | null {
  const limit = receipt.ageLimitSeconds;
  if (limit === undefined) return null;
  const age = Math.max(0, now - Date.parse(receipt.publishedAt)) / 1_000;
  const normal = `In normal running, at most ${minutes(limit)} old.`;
  return age > limit
    ? { old: true, text: `Old data: ${Math.floor(age / 60)} min old. ${normal}` }
    : { old: false, text: normal };
}
