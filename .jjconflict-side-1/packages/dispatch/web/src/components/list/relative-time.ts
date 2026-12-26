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

export const ageWords = ageText;

export function compactAgeWords(at: string, now = Date.now()): string {
  const atMs = Date.parse(at);
  if (Number.isNaN(atMs)) return at;

  return ageText(now - atMs, "short");
}
