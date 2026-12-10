import { type ReactNode, useEffect, useState } from "react";

import { useTextLeaf } from "../../components/kept";
import { type PageWords, usePageWords, useTooltips } from "../../components/tooltips";
import { relativeTimeLabel } from "./relative-time";

export const TICK_INTERVAL_MS = 30_000;

// Every mounted <Timestamp> - or, for one handed its clock reading (`now`), the host that handed
// it - subscribes to one shared tick instead of running its own setInterval, so a page with
// hundreds of timestamps (a long log, a comment thread) still pays for exactly one timer.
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

/**
 * Re-renders the caller on the one tick every `<Timestamp>` follows, so a surface that draws a
 * relative time as text of its own - the `title` over a reference picker row's detail line, which
 * a `<Timestamp>` is part of (`RefPickerList.tsx`'s `RefRowDetail`) - says what the line says for
 * as long as it is on the screen. Such a surface hands the `<Timestamp>` the clock reading its own
 * text is measured from (`TimestampProps.now`), so the two read one clock on one subscription.
 *
 * `enabled` is false where that text is not drawn, so a surface subscribes only while it shows
 * one.
 */
export function useRelativeTimeTick(enabled = true): void {
  const [, forceUpdate] = useState(0);
  useEffect(() => {
    if (!enabled) {
      return;
    }
    return subscribe(() => forceUpdate((count) => count + 1));
  }, [enabled]);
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
  /** The clock reading the relative words are measured from, for a host that draws the same
   *  relative time as text of its own beside them (`RefPickerList.tsx`'s `RefRowDetail`): the
   *  host follows the tick (`useRelativeTimeTick`) and hands each render's reading to both, so the
   *  two say the same thing. Absent, the timestamp follows the tick and reads the clock itself. */
  now?: number;
  /** Draws the relative age in its short form (`relativeTimeLabel`'s `short`) where the named
   *  container is narrow, and in its long form elsewhere: both forms are in the one `<time>`,
   *  and the container query shows one of them, so the shared tick keeps both current. Under a
   *  minute, where both forms say "just now", it is drawn once. */
  shortUnder?: keyof typeof SHORT_FORM_UNDER;
}

/** Renders a relative time ("4 minutes ago") that keeps itself current - or, handed `now`, that
 * the host handing it keeps current - with the absolute value available on hover (`title`) and to
 * assistive tech (`datetime`). Inside `NoTooltips` (`components/tooltips.tsx`, the new issue page)
 * it carries no `title`, and with `exact` it says the instant in words instead. */
export function Timestamp({
  at,
  className,
  exact = false,
  now,
  shortUnder,
}: TimestampProps): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  useRelativeTimeTick(now === undefined);
  const shownClassName = timeClassName(className, page);

  const date = new Date(at);
  if (Number.isNaN(date.getTime())) {
    return (
      <time className={shownClassName} {...page?.authorText}>
        {at}
      </time>
    );
  }
  const reading = now ?? Date.now();
  const long = relativeTimeLabel(date, reading);
  const short = shortUnder === undefined ? long : relativeTimeLabel(date, reading, "short");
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

/** The class a `<time>` takes: inside `NoTooltips` an instant is a value the page draws whole, so
 *  it keeps `max-w-full` and breaks anywhere, as every value there does; outside it keeps the
 *  host's class alone. */
function timeClassName(className: string | undefined, page: PageWords | null): string | undefined {
  return page === null
    ? className
    : `${className === undefined ? "" : `${className} `}max-w-full [overflow-wrap:anywhere]`;
}

/**
 * `Timestamp` for a host that removes no node from the page (`components/kept.tsx`), a reference
 * picker row's detail line: the same `<time>`, relative words, `datetime`, `title` and page words,
 * with its words one Text node it keeps (`useTextLeaf`), so a new instant, an instant the browser
 * cannot read, or none changes words and attributes alone. With no `at` it draws no words and no
 * instant, for a row that has no time to show, and its host hides it. It draws the long form
 * alone, the one a picker row draws, measured from the host's clock reading, as the host's own
 * text of the same time is: the host follows the tick (`useRelativeTimeTick`).
 */
export function KeptTimestamp({
  at,
  now,
}: {
  readonly at: string | undefined;
  /** The clock reading the words are measured from (`TimestampProps.now`). */
  readonly now: number;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const date = at === undefined ? undefined : new Date(at);
  // An instant the browser cannot read has no relative words, and draws as written.
  const relative = date === undefined ? undefined : relativeTimeLabel(date, now);
  const instant = relative === undefined ? undefined : date;
  const words = at === undefined ? "" : (relative ?? at);
  const leaf = useTextLeaf<HTMLTimeElement>(words);
  return (
    <time
      className={timeClassName(undefined, page)}
      dateTime={instant === undefined ? undefined : at}
      ref={leaf}
      title={tooltips ? instant?.toLocaleString() : undefined}
      {...(at === undefined ? undefined : page?.authorText)}
    />
  );
}
