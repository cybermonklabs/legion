import { type ReactNode, useEffect, useState } from "react";

import { usePageWords, useTooltips } from "../../components/tooltips";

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

export const TICK_INTERVAL_MS = 30_000;

// Every mounted <Timestamp> subscribes to one shared tick instead of running its own
// setInterval, so a page with hundreds of timestamps (a long log, a comment thread) still
// pays for exactly one timer.
const listeners = new Set<() => void>();
let pendingTick: ReturnType<typeof setTimeout> | undefined;

function scheduleTick(): void {
  pendingTick = setTimeout(() => {
    if (listeners.size === 0) {
      pendingTick = undefined;
      return;
    }
    for (const listener of listeners) {
      listener();
    }
    scheduleTick();
  }, TICK_INTERVAL_MS);
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (pendingTick === undefined) {
    scheduleTick();
  }
  return () => {
    listeners.delete(listener);
  };
}

/** Calls off the shared tick, so the next `<Timestamp>` to mount arms a fresh one. The unit-test
 *  preload calls it after each test, since the tick outlives the test that armed it: it would
 *  fire inside whichever later test has a `<Timestamp>` mounted then, and one armed on a fake clock
 *  that test put back never fires, so no later `<Timestamp>` would tick at all. */
export function resetTimestampTick(): void {
  clearTimeout(pendingTick);
  pendingTick = undefined;
}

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
}

/** The instant as words, its date and its time in the reader's locale, for a surface with no
 *  tooltip to carry it (the new issue page). */
export function exactTimeLabel(at: Date): string {
  return at.toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" });
}

/** The containers a `<Timestamp>` can draw its short form under (`TimestampProps.shortUnder`),
 *  each with the classes that show one form and take the other out of the page - `hidden` is
 *  `display: none`, so a screen reader reads the drawn form alone. Written whole, since Tailwind
 *  generates only the class strings it finds in the source. */
const SHORT_FORM_UNDER = {
  /** An ask body under 32rem (`@container/ask-body`, `AskHeader.tsx`'s `CardAskHeader`). */
  "ask-body": {
    long: "@max-[32rem]/ask-body:hidden",
    short: "hidden @max-[32rem]/ask-body:inline",
  },
} as const;

export interface TimestampProps {
  at: string;
  className?: string;
  /** Inside `NoTooltips`, draws the instant itself in brackets after the relative age, for a
   *  time whose clock time a reader weighs (a claim's age decides whether it is stale). Where a
   *  tooltip carries the instant it is not drawn as well: the two say the same thing, and the
   *  drawn one would widen a chip a narrow host - a Board card, a List row - has no room for. */
  exact?: boolean;
  /** Draws the relative age in its short form (`relativeTimeLabel`'s `short`) where the named
   *  container is narrow, and in its long form elsewhere: both forms are in the one `<time>`,
   *  and the container query shows one of them, so the shared tick keeps both current. Under a
   *  minute, where both forms say "just now", it is drawn once. */
  shortUnder?: keyof typeof SHORT_FORM_UNDER;
}

/** Renders a relative time ("4 minutes ago") that keeps itself current, with the absolute
 * value available on hover (`title`) and to assistive tech (`datetime`). Inside `NoTooltips`
 * (`components/tooltips.tsx`, the new issue page) it carries no `title`, and with `exact` it
 * says the instant in words instead. */
export function Timestamp({ at, className, exact = false, shortUnder }: TimestampProps): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const [, forceUpdate] = useState(0);
  useEffect(() => subscribe(() => forceUpdate((count) => count + 1)), []);
  // Inside `NoTooltips` an instant is a value the page draws whole, so it keeps `max-w-full` and
  // breaks anywhere, as every value there does; outside it keeps the host's class alone.
  const shownClassName =
    page === null
      ? className
      : `${className === undefined ? "" : `${className} `}max-w-full [overflow-wrap:anywhere]`;

  const date = new Date(at);
  if (Number.isNaN(date.getTime())) {
    return (
      <time className={shownClassName} {...page?.authorText}>
        {at}
      </time>
    );
  }
  const now = Date.now();
  const long = relativeTimeLabel(date, now);
  const short = shortUnder === undefined ? long : relativeTimeLabel(date, now, "short");
  return (
    <time
      className={shownClassName}
      dateTime={at}
      title={tooltips ? date.toLocaleString() : undefined}
      {...page?.authorText}
    >
      {shortUnder === undefined || short === long ? (
        long
      ) : (
        <>
          <span className={SHORT_FORM_UNDER[shortUnder].long} data-time-form="long">
            {long}
          </span>
          <span className={SHORT_FORM_UNDER[shortUnder].short} data-time-form="short">
            {short}
          </span>
        </>
      )}
      {exact && !tooltips ? ` (${exactTimeLabel(date)})` : null}
    </time>
  );
}
