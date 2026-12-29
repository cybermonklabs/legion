import type { FetchStatus, UseInfiniteQueryResult } from "@tanstack/react-query";
import {
  type MouseEvent,
  type Ref,
  type RefCallback,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { isReadRefusal } from "../api/client";
import type { ReadState } from "../api/page-error";
import { FRAME_WAIT_MS } from "./after-components";
import {
  ACTION_BOUND_MS,
  armHeldControl,
  giveFocusBack,
  handFocusOn,
  pressOfWrite,
  pressWriteOut,
  type WritePress,
} from "./focus-place";
import { heldPress } from "./held-press";

export interface ButtonRead {
  readonly error?: unknown;
  readonly ended?: { readonly error: unknown };
  readonly fetchStatus: FetchStatus;
  readonly stateNow?: (() => Pick<ReadState, "kind">) | undefined;
}

export interface ReadButton {
  readonly label: string;
  readonly out: boolean;
  readonly props: {
    readonly "aria-disabled": true | undefined;
    readonly "data-acts-at-once": undefined;
    readonly onClick: (event: MouseEvent<HTMLElement>) => void;
    readonly ref: RefCallback<HTMLElement>;
  };
}

export function ownRead(
  out: boolean,
  error?: unknown,
  stateNow?: ButtonRead["stateNow"]
): ButtonRead {
  return { error, fetchStatus: out ? "fetching" : "idle", stateNow };
}

export function nextPageRead(
  list: Pick<UseInfiniteQueryResult, "error" | "fetchStatus" | "isFetchingNextPage" | "isPaused">
): ButtonRead {
  const { error, fetchStatus, isFetchingNextPage, isPaused } = list;
  return { error, fetchStatus: isFetchingNextPage || isPaused ? fetchStatus : "idle" };
}

export function retryPages<R>(
  list: Pick<UseInfiniteQueryResult, "isFetchNextPageError"> & {
    readonly fetchNextPage: () => R;
    readonly refetch: () => R;
  }
): () => R {
  return () => (list.isFetchNextPageError ? list.fetchNextPage() : list.refetch());
}

export function readOut(read: Pick<ButtonRead, "fetchStatus">): boolean {
  return read.fetchStatus !== "idle";
}

function unanswered({ ended, error }: ButtonRead): boolean {
  const last = ended === undefined ? error : ended.error;
  return last != null && !isReadRefusal(last);
}

export function attach(ref: Ref<HTMLButtonElement> | undefined, control: HTMLElement): () => void {
  if (ref == null) return () => undefined;
  if (typeof ref === "function") {
    const detach = ref(control as HTMLButtonElement);
    return typeof detach === "function" ? detach : () => void ref(null);
  }
  ref.current = control as HTMLButtonElement;
  return () => {
    ref.current = null;
  };
}

function answered(read: ButtonRead): boolean {
  return read.stateNow === undefined ? readOut(read) : read.stateNow().kind === "current";
}

export function errorOf(reads: readonly ButtonRead[]): unknown {
  return (reads.find(unanswered) ?? reads.find(({ error }) => error != null))?.error;
}

export function useReadButton({
  held = false,
  landing,
  pageReads = false,
  reads,
  ref: outer,
  start,
  words,
}: {
  readonly held?: boolean;
  readonly landing?: () => HTMLElement | null | undefined;
  readonly pageReads?: boolean;
  readonly reads: readonly ButtonRead[];
  readonly ref?: Ref<HTMLButtonElement> | undefined;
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
    else if (own.limit === undefined) end();
  }, [end, out, presses, waits]);
  useEffect(() => end, [end]);
  const button = useRef<HTMLElement | null>(null);
  const reachable = pageReads && out;
  useEffect(() => {
    const control = button.current;
    if (!reachable || control === null) return;
    const arm = () => {
      if (press.current !== null) return;
      armHeldControl(control);
      const of = pressOfWrite();
      press.current = { begun: true, end: pressWriteOut(of), of };
    };
    if (document.activeElement === control) arm();
    control.addEventListener("focus", arm);
    return () => control.removeEventListener("focus", arm);
  }, [reachable]);
  const latest = useRef(landing);
  latest.current = landing;
  const latestReads = useRef(reads);
  useLayoutEffect(() => {
    latestReads.current = reads;
  });
  const latestOuter = useRef(outer);
  latestOuter.current = outer;
  const ref = useCallback(
    (control: HTMLElement | null) => {
      if (control === null) return undefined;
      const detach = attach(latestOuter.current, control);
      button.current = control;
      return () => {
        button.current = null;
        detach();
        const to = latest.current;
        if (to !== undefined && press.current !== null) handFocusOn(control, press.current.of, to);
        giveFocusBack(
          control,
          () => latestReads.current.length > 0 && latestReads.current.every(answered)
        );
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
      "data-acts-at-once": undefined,
      ref,
    },
  };
}
