import type { FetchStatus, UseInfiniteQueryResult } from "@tanstack/react-query";
import { type MouseEvent, type RefCallback, useCallback, useEffect, useRef, useState } from "react";

import { isReadRefusal } from "../api/client";
import { FRAME_WAIT_MS } from "./after-components";
import {
  ACTION_BOUND_MS,
  handFocusOn,
  pressOfWrite,
  pressWriteOut,
  type WritePress,
} from "./focus-place";
import { heldPress } from "./held-press";

/** A read as its button sees it: a query's result, or a page's read. */
export interface ButtonRead {
  readonly error?: unknown;
  /** How the read itself ended last, where `error` is an older refusal that still stands. */
  readonly ended?: { readonly error: unknown };
  readonly fetchStatus: FetchStatus;
}

export interface ReadButton {
  readonly label: string;
  readonly out: boolean;
  readonly props: {
    readonly "aria-disabled": true | undefined;
    readonly onClick: (event: MouseEvent<HTMLElement>) => void;
    readonly ref: RefCallback<HTMLElement>;
  };
}

/** The state of a read that a place keeps by itself. `error`: how it ended last. */
export function ownRead(out: boolean, error?: unknown): ButtonRead {
  return { error, fetchStatus: out ? "fetching" : "idle" };
}

/** The read of a list's next page. A refresh of the pages that are drawn holds no button. */
export function nextPageRead(
  list: Pick<UseInfiniteQueryResult, "error" | "fetchStatus" | "isFetchingNextPage" | "isPaused">
): ButtonRead {
  const { error, fetchStatus, isFetchingNextPage, isPaused } = list;
  return { error, fetchStatus: isFetchingNextPage || isPaused ? fetchStatus : "idle" };
}

/** Reads again what failed last in a list: its next page, or the pages that are drawn. */
export function retryPages<R>(
  list: Pick<UseInfiniteQueryResult, "isFetchNextPageError"> & {
    readonly fetchNextPage: () => R;
    readonly refetch: () => R;
  }
): () => R {
  return () => (list.isFetchNextPageError ? list.fetchNextPage() : list.refetch());
}

/** A read that waits for the network is out too. */
export function readOut(read: Pick<ButtonRead, "fetchStatus">): boolean {
  return read.fetchStatus !== "idle";
}

function unanswered({ ended, error }: ButtonRead): boolean {
  const last = ended === undefined ? error : ended.error;
  return last != null && !isReadRefusal(last);
}

/** The error of the one of `reads` that got no answer, else of the first that failed. */
export function errorOf(reads: readonly ButtonRead[]): unknown {
  return (reads.find(unanswered) ?? reads.find(({ error }) => error != null))?.error;
}

/**
 * A button that starts a read. It is held, with its busy words, while one of `reads` is out, and its
 * press lasts until each has answered, or until its place goes:
 *
 * - The press waits `FRAME_WAIT_MS` for its read to begin, since the button hears of the read only
 *   after the click.
 * - Once its read has ended with no answer, the press lasts `ACTION_BOUND_MS` more, since a read that
 *   the page starts by itself can bring the answer. Such a read neither stops nor renews that time.
 *
 * The place that draws the button has to stay drawn while a read is out. So a place that shows an
 * error draws it from `usePageRead` or `readFailed`: `isError` is false as soon as a first read is
 * asked again.
 */
export function useReadButton({
  held = false,
  landing,
  reads,
  start,
  words,
}: {
  /** Another reason to hold the button, such as a refusal. */
  readonly held?: boolean;
  /** Where the focus goes when the press takes the button away, where only the place knows it. */
  readonly landing?: () => HTMLElement | null | undefined;
  readonly reads: readonly ButtonRead[];
  readonly start: () => void;
  readonly words: { readonly busy: string; readonly idle: string };
}): ReadButton {
  const out = reads.some(readOut);
  const waits = reads.some(unanswered);
  const [presses, setPresses] = useState(0);
  const press = useRef<{
    begun: boolean;
    readonly end: () => void;
    limit?: ReturnType<typeof setTimeout>;
    readonly of: WritePress;
  } | null>(null);
  const end = useCallback(() => {
    clearTimeout(press.current?.limit);
    press.current?.end();
    press.current = null;
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `presses` is the trigger, not a read
  useEffect(() => {
    const own = press.current;
    if (own === null) return;
    if (out) {
      own.begun = true;
      return;
    }
    if (!own.begun) {
      const wait = setTimeout(end, FRAME_WAIT_MS);
      return () => clearTimeout(wait);
    }
    if (waits) own.limit ??= setTimeout(end, ACTION_BOUND_MS);
    else end();
  }, [end, out, presses, waits]);
  useEffect(() => end, [end]);
  const latest = useRef(landing);
  latest.current = landing;
  const ref = useCallback(
    (control: HTMLElement | null) => {
      if (control === null) return undefined;
      return () => {
        const to = latest.current;
        if (to !== undefined && press.current !== null) handFocusOn(control, press.current.of, to);
        end();
      };
    },
    [end]
  );
  return {
    label: out ? words.busy : words.idle,
    out,
    props: {
      ...heldPress(out || held, () => {
        end();
        const of = pressOfWrite();
        press.current = { begun: false, end: pressWriteOut(of), of };
        setPresses((count) => count + 1);
        start();
      }),
      ref,
    },
  };
}
