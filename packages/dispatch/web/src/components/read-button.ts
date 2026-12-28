import type { FetchStatus, UseInfiniteQueryResult } from "@tanstack/react-query";
import { type MouseEvent, type RefCallback, useCallback, useEffect, useRef, useState } from "react";

import { isReadRefusal } from "../api/client";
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

const NO_ANSWER = new Error("no answer");

/** The state of a read that a place keeps by itself. `failed`: its last ending was no answer. */
export function ownRead(out: boolean, failed: boolean): ButtonRead {
  return { error: failed ? NO_ANSWER : undefined, fetchStatus: out ? "fetching" : "idle" };
}

/** The read of a list's next page. A refresh of the pages that are drawn holds no button. */
export function nextPageRead(
  list: Pick<UseInfiniteQueryResult, "error" | "fetchStatus" | "isFetchingNextPage" | "isPaused">
): ButtonRead {
  const { error, fetchStatus, isFetchingNextPage, isPaused } = list;
  return { error, fetchStatus: isFetchingNextPage || isPaused ? fetchStatus : "idle" };
}

/** A read that waits for the network is out too. */
export function readOut(read: Pick<ButtonRead, "fetchStatus">): boolean {
  return read.fetchStatus !== "idle";
}

/**
 * A button that starts a read. It is held, with its busy words, while one of `reads` is out, and its
 * press lasts until each has answered, or until its place goes. A read that got no answer keeps the
 * press for `ACTION_BOUND_MS` more, since a read that the page starts by itself can bring the answer.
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
  const unanswered = reads.some(({ error }) => error != null && !isReadRefusal(error));
  const [presses, setPresses] = useState(0);
  const press = useRef<{ readonly end: () => void; readonly of: WritePress } | null>(null);
  const end = useCallback(() => {
    press.current?.end();
    press.current = null;
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `presses` is the trigger, not a read
  useEffect(() => {
    if (out) return;
    if (!unanswered) {
      end();
      return;
    }
    const bound = setTimeout(end, ACTION_BOUND_MS);
    return () => clearTimeout(bound);
  }, [end, out, presses, unanswered]);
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
        press.current = { end: pressWriteOut(of), of };
        setPresses((count) => count + 1);
        start();
      }),
      ref,
    },
  };
}
