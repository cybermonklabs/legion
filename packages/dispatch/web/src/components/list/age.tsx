import { type ReactNode, useEffect, useState, useSyncExternalStore } from "react";

import { usePageWords, useTooltips } from "../tooltips";
import { compactAgeWords, relativeTimeLabel } from "./relative-time";

export const TICK_INTERVAL_MS = 30_000;

// Every mounted <Timestamp> - or, for one handed its clock reading (`now`), the host that handed
// it - subscribes to one shared tick instead of running its own setInterval, so a page with
// hundreds of timestamps (a long log, a comment thread) still pays for exactly one timer. A tick
// draws again only the timestamps whose words it moves (`Timestamp`'s `words`).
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

/** No tick: for a `<Timestamp>` handed its clock reading, which its host keeps current. */
function noTick(): () => void {
  return () => {};
}

/** The line between the long and the short form in `wordsAt`'s one string; neither form holds
 *  one. */
const FORM_BREAK = "\n";

/** What a timestamp at `date` says at the clock reading `reading`: its long form, and with
 *  `short` its short form after `FORM_BREAK`. One string, so a tick that moves none of the words
 *  hands React a snapshot equal to the last, and draws nothing (`useSyncExternalStore`). An
 *  unreadable date says nothing here. */
function wordsAt(date: Date, reading: number, short: boolean): string {
  const long = relativeTimeLabel(date, reading) ?? "";
  return short ? `${long}${FORM_BREAK}${relativeTimeLabel(date, reading, "short") ?? ""}` : long;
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

/** The instant whole, as the tooltip of a time the page draws in words ("4 minutes ago") shows
 *  it: its full date and time in the reader's locale. */
export function timeTitle(at: Date): string {
  return at.toLocaleString();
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
  /** The Element Timing name of the `<time>` when its paint is a view's first screen
   *  (`components/turn-first-screen.ts`), including the Inbox's short row. */
  elementTiming?: string | undefined;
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
 * it carries no `title`, and with `exact` it says the instant in words instead. Its words are read
 * at each tick and it draws again only when they move: the instant, its `title` and its
 * `datetime` stand at every tick, and a long thread holds over a thousand timestamps. */
export function Timestamp({
  at,
  className,
  elementTiming,
  exact = false,
  now,
  shortUnder,
}: TimestampProps): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const date = new Date(at);
  const readWords = () => wordsAt(date, now ?? Date.now(), shortUnder !== undefined);
  // The same words stand for a server render, which reads a snapshot before any tick.
  const words = useSyncExternalStore(now === undefined ? subscribe : noTick, readWords, readWords);
  // Inside `NoTooltips` an instant is a value the page draws whole, so it keeps `max-w-full` and
  // breaks anywhere, as every value there does; outside it keeps the host's class alone.
  const shownClassName =
    page === null
      ? className
      : `${className === undefined ? "" : `${className} `}max-w-full [overflow-wrap:anywhere]`;

  if (Number.isNaN(date.getTime())) {
    return (
      <time
        className={shownClassName}
        data-list-part="age"
        data-list-form="relative"
        {...{ elementtiming: elementTiming }}
        {...page?.authorText}
      >
        {at}
      </time>
    );
  }
  const [long, short = long] = words.split(FORM_BREAK);
  return (
    <time
      className={shownClassName}
      data-list-part="age"
      data-list-form="relative"
      dateTime={at}
      {...{ elementtiming: elementTiming }}
      title={tooltips ? timeTitle(date) : undefined}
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

/** The ask row's compact age: one native time, with the host's classes and no tick or title. */
export function CompactAge({
  at,
  className,
  elementTiming,
  words,
}: {
  at: string;
  className?: string;
  /** The Element Timing name of the `<time>` (`TimestampProps`'s `elementTiming`). */
  elementTiming?: string;
  /** The compact words already calculated by a host that shares one clock reading across rows. */
  words?: string;
}): ReactNode {
  return (
    <time
      className={className}
      data-list-part="age"
      data-list-form="compact"
      dateTime={at}
      {...{ elementtiming: elementTiming }}
    >
      {words ?? compactAgeWords(at)}
    </time>
  );
}

/** A time with supplied text, such as an absolute date or the words an agent wrote. */
export function FixedTimestamp({
  at,
  children,
  className,
  title,
}: {
  at: string;
  children: ReactNode;
  className?: string;
  title?: string | undefined;
}): ReactNode {
  return (
    <time className={className} dateTime={at} title={title}>
      {children}
    </time>
  );
}
