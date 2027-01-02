import type {
  FetchStatus,
  QueryClient,
  QueryKey,
  UseInfiniteQueryResult,
} from "@tanstack/react-query";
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
import { failedRead } from "../api/query-client";
import { FRAME_WAIT_MS } from "../components/after-components";
import {
  ACTION_BOUND_MS,
  giveFocusBack,
  handFocusOn,
  pressOfWrite,
  pressWriteOut,
  type WritePress,
} from "../components/focus-place";
import { armHeldClick, heldPress } from "../components/held-press";

export interface ButtonRead {
  readonly error?: unknown;
  readonly ended?: { readonly error: unknown };
  readonly fetchStatus: FetchStatus;
  readonly queued?: boolean;
  readonly stateNow?: (() => Pick<ReadState, "kind">) | undefined;
}

export interface ReadRetry {
  readonly onRetry: () => void;
  readonly reads: readonly ButtonRead[];
}

export interface ReadButton {
  readonly label: string;
  readonly out: boolean;
  readonly props: {
    readonly "aria-disabled": true | undefined;
    readonly "data-acts-at-once": undefined;
    readonly onClick: (event: MouseEvent<HTMLElement>) => void;
    readonly onClickCapture: (event: MouseEvent<HTMLElement>) => void;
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
  const own = isFetchingNextPage || isPaused;
  return {
    error,
    fetchStatus: own ? fetchStatus : "idle",
    queued: !own && fetchStatus !== "idle",
  };
}

export function retryPages<R>(
  list: {
    readonly fetchNextPage: () => R;
    readonly refetch: () => R;
  },
  client: QueryClient,
  queryKey: QueryKey
): () => R {
  return () =>
    failedRead(client, queryKey)?.nextPage === true ? list.fetchNextPage() : list.refetch();
}

export function readOut(read: Pick<ButtonRead, "fetchStatus">): boolean {
  return read.fetchStatus !== "idle";
}

export function lastErrorOf({ ended, error }: ButtonRead): unknown {
  return ended?.error ?? error;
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

interface PressOfRead {
  readonly begin: (of: WritePress, end: () => void) => void;
  readonly end: () => void;
  readonly pressed: () => WritePress | undefined;
}

export function usePressOfRead(reads: readonly ButtonRead[]): PressOfRead {
  const out = reads.some(readOut);
  const queued = reads.some((read) => read.queued === true);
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
      if (queued) return;
      const wait = setTimeout(end, FRAME_WAIT_MS);
      return () => clearTimeout(wait);
    }
    if (waits) own.limit ??= setTimeout(end, ACTION_BOUND_MS);
    else if (own.limit === undefined) end();
  }, [end, out, presses, queued, waits]);
  useEffect(() => end, [end]);
  const begin = useCallback(
    (of: WritePress, ends: () => void) => {
      end();
      press.current = { begun: false, end: ends, of };
      setPresses((count) => count + 1);
    },
    [end]
  );
  const pressed = useCallback(() => press.current?.of, []);
  return { begin, end, pressed };
}

export function useReadButton({
  held = false,
  landing,
  reads,
  ref: outer,
  start,
  words,
}: {
  readonly held?: boolean;
  readonly landing?: () => HTMLElement | null | undefined;
  readonly reads: readonly ButtonRead[];
  readonly ref?: Ref<HTMLButtonElement> | undefined;
  readonly start: () => void;
  readonly words: {
    readonly busy: string;
    readonly idle: string;
    readonly onlyPressed?: boolean;
  };
}): ReadButton {
  const out = reads.some(readOut);
  const [own, setOwn] = useState(false);
  const { begin, end, pressed } = usePressOfRead(reads);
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
      return () => {
        detach();
        const to = latest.current;
        const of = pressed();
        if (to !== undefined && of !== undefined) handFocusOn(control, of, to);
        giveFocusBack(
          control,
          () => latestReads.current.length > 0 && latestReads.current.every(answered)
        );
        end();
      };
    },
    [end, pressed]
  );
  const follow = (started: boolean) => {
    end();
    const of = pressOfWrite();
    const written = pressWriteOut(of);
    begin(of, () => {
      written();
      setOwn(false);
    });
    setOwn(started);
  };
  return {
    label: out && (own || words.onlyPressed !== true) ? words.busy : words.idle,
    out,
    props: {
      ...heldPress(out || held, () => {
        follow(true);
        start();
      }),
      onClickCapture: (event) => {
        if (!out) return;
        armHeldClick(event);
        follow(own);
      },
      "data-acts-at-once": undefined,
      ref,
    },
  };
}
