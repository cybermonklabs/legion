import { type ReactNode, useEffect, useState, useSyncExternalStore } from "react";

import { usePageWords, useTooltips } from "../tooltips";
import { compactAgeWords, relativeTimeLabel } from "./relative-time";

export const TICK_INTERVAL_MS = 30_000;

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

function noTick(): () => void {
  return () => {};
}

const FORM_BREAK = "\n";

function wordsAt(date: Date, reading: number, short: boolean): string {
  const long = relativeTimeLabel(date, reading) ?? "";
  return short ? `${long}${FORM_BREAK}${relativeTimeLabel(date, reading, "short") ?? ""}` : long;
}

export function resetTimestampTick(): void {
  clearTimeout(pendingTick);
  pendingTick = undefined;
}

export function useRelativeTimeTick(enabled = true): void {
  const [, forceUpdate] = useState(0);
  useEffect(() => {
    if (!enabled) {
      return;
    }
    return subscribe(() => forceUpdate((count) => count + 1));
  }, [enabled]);
}

export function useTickedReading<Reading extends string | boolean | undefined>(
  read: (now: number) => Reading,
  ticking = true
): Reading {
  const snapshot = () => read(Date.now());
  return useSyncExternalStore(ticking ? subscribe : noTick, snapshot, snapshot);
}

class DrawnInstant {
  #held: number | undefined;

  at(now: number, words: (at: number) => string): number {
    if (this.#held === undefined || words(this.#held) !== words(now)) {
      this.#held = now;
    }
    return this.#held;
  }
}

export function useDrawnInstant(words: (now: number) => string, ticking = true): number {
  const [instant] = useState(() => new DrawnInstant());
  const snapshot = () => instant.at(Date.now(), words);
  return useSyncExternalStore(ticking ? subscribe : noTick, snapshot, snapshot);
}

export function exactTimeLabel(at: Date): string {
  return at.toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" });
}

export function timeTitle(at: Date): string {
  return at.toLocaleString();
}

const SHORT_FORM_UNDER = {
  "ask-body": {
    long: "@max-[32rem]/ask-body:hidden",
    short: "hidden @max-[32rem]/ask-body:inline",
  },
} as const;

export interface TimestampProps {
  at: string;
  className?: string;
  elementTiming?: string | undefined;
  exact?: boolean;
  now?: number;
  shortUnder?: keyof typeof SHORT_FORM_UNDER | undefined;
}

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
  const words = useSyncExternalStore(now === undefined ? subscribe : noTick, readWords, readWords);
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

export function CompactAge({
  at,
  className,
  elementTiming,
  words,
}: {
  at: string;
  className?: string;
  elementTiming?: string;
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
