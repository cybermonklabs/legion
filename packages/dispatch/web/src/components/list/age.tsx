import { Time } from "@legion/design/forms";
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

type AgeForm = "compact" | "relative";

function ageAttributes(form: AgeForm) {
  return { "data-list-part": "age", "data-list-form": form } as const;
}

interface CompactRowTimeOptions {
  dataAttributes: Readonly<Record<`data-${string}`, string>>;
  tabIndex: number;
}

function CompactRowTime({
  at,
  className,
  elementTiming,
  form,
  options,
  words,
}: {
  at: string;
  className: string | undefined;
  elementTiming: string | undefined;
  form: AgeForm;
  options: CompactRowTimeOptions;
  words: string;
}): ReactNode {
  return (
    <Time
      className={className}
      tabIndex={options.tabIndex}
      {...{ elementtiming: elementTiming }}
      value={{
        dataAttributes: { ...options.dataAttributes, ...ageAttributes(form) },
        dateTime: at,
        full: timeTitle(new Date(at)),
        relative: words,
      }}
    />
  );
}

export interface TimestampProps {
  at: string;
  className?: string;
  compactRow?: CompactRowTimeOptions;
  elementTiming?: string | undefined;
  exact?: boolean;
  now?: number;
  shortUnder?: keyof typeof SHORT_FORM_UNDER;
}

export function Timestamp({
  at,
  className,
  compactRow,
  elementTiming,
  exact = false,
  now,
  shortUnder,
}: TimestampProps): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const date = new Date(at);
  const readWords = () =>
    compactRow === undefined
      ? wordsAt(date, now ?? Date.now(), shortUnder !== undefined)
      : compactAgeWords(at, now ?? Date.now());
  const words = useSyncExternalStore(now === undefined ? subscribe : noTick, readWords, readWords);
  if (compactRow !== undefined) {
    return (
      <CompactRowTime
        at={at}
        className={className}
        elementTiming={elementTiming}
        form="relative"
        options={compactRow}
        words={words}
      />
    );
  }
  const shownClassName =
    page === null
      ? className
      : `${className === undefined ? "" : `${className} `}max-w-full [overflow-wrap:anywhere]`;

  if (Number.isNaN(date.getTime())) {
    return (
      <time
        className={shownClassName}
        {...ageAttributes("relative")}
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
      {...ageAttributes("relative")}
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
  compactRow,
  elementTiming,
  words,
}: {
  at: string;
  className?: string;
  compactRow?: CompactRowTimeOptions;
  elementTiming?: string;
  words?: string | undefined;
}): ReactNode {
  const label = words ?? compactAgeWords(at);
  if (compactRow !== undefined) {
    return (
      <CompactRowTime
        at={at}
        className={className}
        elementTiming={elementTiming}
        form="compact"
        options={compactRow}
        words={label}
      />
    );
  }
  return (
    <time
      className={className}
      {...ageAttributes("compact")}
      dateTime={at}
      {...{ elementtiming: elementTiming }}
    >
      {label}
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
