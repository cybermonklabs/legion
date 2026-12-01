/**
 * The relative form of a time, "4 minutes ago" or "just now", as text.
 *
 * WHY A MODULE OF ITS OWN. The state mark of a session says when the session was last seen, as
 * text (`SessionName.tsx`). `<Timestamp>` (`Timestamp.tsx`) draws the same form with its shared
 * tick. The rule is here, apart from that component, so that a reader that needs only the text
 * imports this rule and not that module.
 */

/** Made on the first age a page words, not as the module loads: the module is in the page's entry,
 *  and the first screen of the Evals tab draws no timestamp. */
let relativeFormatter: Intl.RelativeTimeFormat | undefined;

const RELATIVE_UNITS: Array<{ ms: number; unit: Intl.RelativeTimeFormatUnit }> = [
  { ms: 365 * 24 * 60 * 60 * 1000, unit: "year" },
  { ms: 30 * 24 * 60 * 60 * 1000, unit: "month" },
  { ms: 7 * 24 * 60 * 60 * 1000, unit: "week" },
  { ms: 24 * 60 * 60 * 1000, unit: "day" },
  { ms: 60 * 60 * 1000, unit: "hour" },
  { ms: 60 * 1000, unit: "minute" },
];

/** "4 minutes ago", "just now": the relative form every `<Timestamp>` shows, for a caller that
 *  needs it as text (an attribute). */
export function relativeTimeLabel(at: Date, now: number): string | undefined {
  const deltaMs = at.getTime() - now;
  if (Math.abs(deltaMs) < 60_000) {
    return "just now";
  }
  for (const { ms, unit } of RELATIVE_UNITS) {
    if (Math.abs(deltaMs) >= ms) {
      relativeFormatter ??= new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
      return relativeFormatter.format(Math.round(deltaMs / ms), unit);
    }
  }
}
