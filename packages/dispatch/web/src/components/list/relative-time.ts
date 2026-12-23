/**
 * The age part's words, as text: the relative form of a time, "4 minutes ago" or "just now"
 * (`relativeTimeLabel`); the shared elapsed-age words (`ageWords`); and an instant's age in
 * compact words, "35m" or "2d" (`compactAgeWords`).
 *
 * WHY A MODULE OF ITS OWN. The state mark of a session says when the session was last seen, as
 * text (`SessionName.tsx`). `<Timestamp>` (`age.tsx`) draws the same form with its shared
 * tick. This module is apart from that component, so that a reader that needs only the text
 * imports this and not that module. The age rule itself is `@legion/contracts/elapsed-text`'s:
 * `<Timestamp>`'s long form is its `long` style, its short form its `narrow` style, and the
 * compact words its `short` style.
 */

import { ageText } from "@legion/contracts/elapsed-text";

/** Which words a relative time is said in: the long form's whole words ("45 minutes ago"), or
 *  the short form's narrow ones ("45m ago") for a line too narrow for them. */
export type RelativeTimeForm = "long" | "short";

/** "4 minutes ago", "just now": the relative form every `<Timestamp>` shows, for a caller that
 *  needs it as text (an attribute). `short` says it in the locale's narrow words with a number
 *  for every unit ("4m ago", "1d ago"), and under a minute both forms say "just now". An
 *  unreadable timestamp has no label, so the caller decides what to show in its place. */
export function relativeTimeLabel(
  at: Date,
  now: number,
  form: RelativeTimeForm = "long"
): string | undefined {
  const atMs = at.getTime();
  if (Number.isNaN(atMs)) return undefined;
  return ageText(now - atMs, form === "short" ? "narrow" : "long");
}

/** The shared elapsed-age words, including the delivery page's seconds style. */
export const ageWords = ageText;

/** An instant's age in compact words ("35m", "1h", "2d"), at `now`. Text that is no readable
 *  instant is returned as it is. */
export function compactAgeWords(at: string, now = Date.now()): string {
  const atMs = Date.parse(at);
  if (Number.isNaN(atMs)) return at;

  return ageText(now - atMs, "short");
}
