/**
 * The relative form of a time, "4 minutes ago" or "just now", as text.
 *
 * WHY A MODULE OF ITS OWN. The state mark of a session says when the session was last seen, as
 * text (`SessionName.tsx`). `<Timestamp>` (`Timestamp.tsx`) draws the same form with its shared
 * tick. The rule is here, apart from that component, so that a reader that needs only the text
 * imports this rule and not that module.
 */

const relativeFormatter = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
/** The short form's formatter: the reader's locale's own narrow words, a number and a unit for
 *  every unit alike ("45m ago", "1d ago", "1w ago", "1mo ago") - `numeric: "always"`, so no unit
 *  turns into a word of its own ("yesterday", "last month") that is wider than its number. */
const shortRelativeFormatter = new Intl.RelativeTimeFormat(undefined, {
  numeric: "always",
  style: "narrow",
});

const RELATIVE_UNITS: Array<{ ms: number; unit: Intl.RelativeTimeFormatUnit }> = [
  { ms: 365 * 24 * 60 * 60 * 1000, unit: "year" },
  { ms: 30 * 24 * 60 * 60 * 1000, unit: "month" },
  { ms: 7 * 24 * 60 * 60 * 1000, unit: "week" },
  { ms: 24 * 60 * 60 * 1000, unit: "day" },
  { ms: 60 * 60 * 1000, unit: "hour" },
  { ms: 60 * 1000, unit: "minute" },
];

/** Which words a relative time is said in: the long form's whole words ("45 minutes ago"), or
 *  the short form's narrow ones ("45m ago") for a line too narrow for them. */
export type RelativeTimeForm = "long" | "short";

/** "4 minutes ago", "just now": the relative form every `<Timestamp>` shows, for a caller that
 *  needs it as text (an attribute). `short` says it in the locale's narrow words with a number
 *  for every unit ("4m ago", "1d ago"), and under a minute both forms say "just now". */
export function relativeTimeLabel(
  at: Date,
  now: number,
  form: RelativeTimeForm = "long"
): string | undefined {
  const deltaMs = at.getTime() - now;
  if (Math.abs(deltaMs) < 60_000) {
    return "just now";
  }
  const formatter = form === "short" ? shortRelativeFormatter : relativeFormatter;
  for (const { ms, unit } of RELATIVE_UNITS) {
    if (Math.abs(deltaMs) >= ms) {
      return formatter.format(Math.round(deltaMs / ms), unit);
    }
  }
  return undefined;
}
