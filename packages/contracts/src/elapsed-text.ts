const MINUTE_MS = 60 * 1000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;

export function durationText(minutes: number): string {
  if (minutes < 10) return `${minutes.toFixed(1)}m`;
  if (minutes < 60) return `${Math.round(minutes)}m`;
  if (minutes < 1440) return `${(minutes / 60).toFixed(1)}h`;
  return `${(minutes / 1440).toFixed(1)}d`;
}

export type AgeStyle = "long" | "narrow" | "short" | "seconds";

const RELATIVE_UNITS: ReadonlyArray<{ ms: number; unit: Intl.RelativeTimeFormatUnit }> = [
  { ms: 365 * DAY_MS, unit: "year" },
  { ms: 30 * DAY_MS, unit: "month" },
  { ms: 7 * DAY_MS, unit: "week" },
  { ms: DAY_MS, unit: "day" },
  { ms: HOUR_MS, unit: "hour" },
  { ms: MINUTE_MS, unit: "minute" },
];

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
