import { ageText } from "@legion/contracts/elapsed-text";

export type RelativeTimeForm = "long" | "short";

export function relativeTimeLabel(
  at: Date,
  now: number,
  form: RelativeTimeForm = "long"
): string | undefined {
  const atMs = at.getTime();
  if (Number.isNaN(atMs)) return undefined;
  return ageText(now - atMs, form === "short" ? "narrow" : "long");
}
