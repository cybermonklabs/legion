/**
 * How long something took and how long ago it happened, as text: one rule for a number of minutes
 * and one module for an elapsed age, in named styles, so the same duration or age reads the same
 * on every surface that draws it in one style.
 *
 * Imported as `@legion/contracts/elapsed-text`, never from the package's root: the root brings
 * its schemas and zod with it.
 */

const MINUTE_MS = 60 * 1000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;

/**
 * Minutes as a short duration: one decimal under ten minutes ("4.6m"), whole minutes under an
 * hour ("45m"), one-decimal hours under a day ("3.5h"), one-decimal days under ten days ("2.1d"),
 * then whole days ("14d"). The tenth of a minute keeps a CI job's few minutes apart; the hours and
 * days keep a lead time short, and from ten days on a tenth of a day is noise, as a tenth of a
 * minute is from ten minutes on.
 */
export function durationText(minutes: number): string {
  if (minutes < 10) return `${minutes.toFixed(1)}m`;
  if (minutes < 60) return `${Math.round(minutes)}m`;
  if (minutes < 1440) return `${(minutes / 60).toFixed(1)}h`;
  const days = minutes / 1440;
  return days < 10 ? `${days.toFixed(1)}d` : `${Math.round(days)}d`;
}

/**
 * The words an age is written in:
 * - `long`: the reader's locale's own words, "4 minutes ago", "yesterday", "in 3 days", and
 *   "just now" under a minute (`Intl.RelativeTimeFormat`, `numeric: "auto"`);
 * - `narrow`: the same units in the locale's narrow words with a number for every unit, "4m ago",
 *   "1d ago", for a line too narrow for the long words;
 * - `short`: a count and a unit letter, "35m", "47h", "2d", for a column of ages beside other
 *   text (an ask's age in the Inbox);
 * - `seconds`: "12 s ago", "5 min ago", "47 h ago", "2 d ago", for a source whose seconds count,
 *   checked every few minutes.
 */
export type AgeStyle = "long" | "narrow" | "short" | "seconds";

/** The units `long` and `narrow` say an age in, each from its first whole span, rounded. */
const RELATIVE_UNITS: ReadonlyArray<{ ms: number; unit: Intl.RelativeTimeFormatUnit }> = [
  { ms: 365 * DAY_MS, unit: "year" },
  { ms: 30 * DAY_MS, unit: "month" },
  { ms: 7 * DAY_MS, unit: "week" },
  { ms: DAY_MS, unit: "day" },
  { ms: HOUR_MS, unit: "hour" },
  { ms: MINUTE_MS, unit: "minute" },
];

/** The units `short` and `seconds` count an age in, floored, each below its limit: hours run on
 *  to two days, since a person blocked for 47 hours reads that better than "1d". */
const COUNTED_UNITS: ReadonlyArray<{ below: number; ms: number; short: string; seconds: string }> =
  [
    { below: HOUR_MS, ms: MINUTE_MS, short: "m", seconds: "min" },
    { below: 2 * DAY_MS, ms: HOUR_MS, short: "h", seconds: "h" },
    { below: Number.POSITIVE_INFINITY, ms: DAY_MS, short: "d", seconds: "d" },
  ];

const relativeFormatters = {
  long: new Map<string | undefined, Intl.RelativeTimeFormat>(),
  narrow: new Map<string | undefined, Intl.RelativeTimeFormat>(),
};

function relativeFormatter(style: "long" | "narrow", locale: string | undefined) {
  const cache = relativeFormatters[style];
  let formatter = cache.get(locale);
  if (formatter === undefined) {
    formatter = new Intl.RelativeTimeFormat(
      locale,
      style === "long" ? { numeric: "auto" } : { numeric: "always", style: "narrow" }
    );
    cache.set(locale, formatter);
  }
  return formatter;
}

/**
 * An age of `elapsedMs` (now less the moment, so a moment in the future is negative) in `style`.
 * `long` and `narrow` say a future moment as one ("in 3 days"); `short` and `seconds` count no
 * time before now, so a future moment reads as no time at all ("0m", "0 s ago"). `locale` is the
 * locale of `long` and `narrow`, the reader's own where it is undefined.
 */
export function ageText(elapsedMs: number, style: AgeStyle, locale?: string): string {
  if (style === "long" || style === "narrow") {
    const deltaMs = -elapsedMs;
    const absoluteMs = Math.abs(deltaMs);
    for (const { ms, unit } of RELATIVE_UNITS) {
      if (absoluteMs >= ms) {
        return relativeFormatter(style, locale).format(Math.round(deltaMs / ms), unit);
      }
    }
    return "just now";
  }

  const elapsed = Math.max(0, elapsedMs);
  if (style === "seconds" && elapsed < MINUTE_MS) return `${Math.floor(elapsed / 1000)} s ago`;
  const unit = COUNTED_UNITS.find(({ below }) => elapsed < below) ?? COUNTED_UNITS[2];
  const count = Math.floor(elapsed / unit.ms);
  return style === "short" ? `${count}${unit.short}` : `${count} ${unit.seconds} ago`;
}
