import { Time, Tooltip } from "@legion/design";
import { RowBody } from "@legion/design/components/Row";
import { useTooltips } from "@legion/design/components/surface";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { usePageWords } from "../../components/tooltips";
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
 * relative time as text of its own - the tooltip over a reference picker row's detail line, which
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

export function fullTimeLabel(at: Date): string {
  return at.toLocaleString();
}

export function TimestampFact({
  at,
  id,
}: {
  at: string | null | undefined;
  id: string;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  if (tooltips || at === null || at === undefined) return null;
  const date = new Date(at);
  if (Number.isNaN(date.getTime())) return null;
  const full = fullTimeLabel(date);
  return (
    <RowBody className="min-w-0 basis-full">
      <dl
        className="flex min-w-0 flex-wrap items-baseline gap-x-2 type-body"
        data-timestamp-fact={at}
        id={id}
      >
        <dt className="text-text-muted" {...page?.pageChrome}>
          {page?.PROPERTY_LABELS.time ?? "Time"}
        </dt>{" "}
        <dd className="min-w-0 max-w-full [overflow-wrap:anywhere]">
          <Time
            focusableWhenNoTooltips={false}
            value={{
              dateTime: at,
              full,
              relative: full,
              ...(page === null ? {} : { dataAttributes: page.authorText }),
            }}
          />
        </dd>
      </dl>
    </RowBody>
  );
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
  /** The ordinary visible full-time fact on this tooltip-free host. */
  describedBy?: string;
  /** Chromium attributes the text paint to the time, not to a wrapping element. */
  elementTiming?: string;
  /** Inside `NoTooltips`, draws the instant itself in brackets after the relative age, for a
   *  time whose clock time a reader weighs (a claim's age decides whether it is stale). Where a
   *  tooltip carries the instant it is not drawn as well: the two say the same thing, and the
   *  drawn one would widen a chip a narrow host - a Board card, a List row - has no room for. */
  exact?: boolean;
  /** The host's existing focus target, where it is not a native ancestor control. */
  keyboardOwner?: HTMLElement | RefObject<HTMLElement | null> | null;
  /** A recorded ordinary-flow host may opt its live tooltip into a stop of its own.
   *  Existing controls and composites retain their own focus route. */
  ownStop?: boolean;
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

/** Relative time follows the shared clock; a tooltip carries the full instant.
 *  On tooltip-free surfaces, `exact` also draws that instant in words. */
export function Timestamp({
  at,
  describedBy,
  elementTiming,
  className,
  exact = false,
  keyboardOwner,
  now,
  ownStop = false,
  shortUnder,
}: TimestampProps): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const trigger = useRef<HTMLTimeElement>(null);
  // The stop depends on the controls drawn around the time. Writing it onto the element, rather
  // than holding it in state, keeps each commit from scheduling a second render of the time.
  useLayoutEffect(() => {
    const element = trigger.current;
    if (element === null) return;
    const stop =
      tooltips &&
      ownStop &&
      keyboardOwner === undefined &&
      element.parentElement?.closest(
        'a[href], button, input, textarea, select, summary, [role="button"], [role="link"], [role="tree"], [role="treeitem"], [role="listbox"], [role="option"], [role="menu"], [role="menuitem"], [role="tablist"], [role="tab"], [role="combobox"], [contenteditable="true"]'
      ) == null;
    if (!stop) element.removeAttribute("tabindex");
    else if (element.getAttribute("tabindex") !== "0") element.setAttribute("tabindex", "0");
  });
  useRelativeTimeTick(now === undefined);
  // Inside `NoTooltips` an instant is a value the page draws whole, so it keeps `max-w-full` and
  // breaks anywhere, as every value there does; outside it keeps the host's class alone.
  const shownClassName =
    page === null
      ? className
      : `${className === undefined ? "" : `${className} `}max-w-full [overflow-wrap:anywhere]`;

  const date = new Date(at);
  if (Number.isNaN(date.getTime())) {
    return (
      <time className={shownClassName} {...{ elementtiming: elementTiming }} {...page?.authorText}>
        {at}
      </time>
    );
  }
  const reading = now ?? Date.now();
  const long = relativeTimeLabel(date, reading);
  const short = shortUnder === undefined ? long : relativeTimeLabel(date, reading, "short");
  return (
    <Tooltip
      content={fullTimeLabel(date)}
      contributorId="features/refs/Timestamp.tsx::Timestamp"
      keepTrigger
      keyboardOwner={keyboardOwner}
    >
      <time
        className={shownClassName}
        aria-describedby={tooltips ? undefined : describedBy}
        dateTime={at}
        {...{ elementtiming: elementTiming }}
        ref={trigger}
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
    </Tooltip>
  );
}
