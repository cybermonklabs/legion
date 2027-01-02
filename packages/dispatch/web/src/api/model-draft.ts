import { type RefObject, useEffect, useRef, useState } from "react";

import { readEventStream } from "./event-stream";
import { backgroundRead, readingAs } from "./read-purpose";

const LONGEST_REWRITE_MS = 300_000;
const DEAD_REWRITE_READS_RUNNING_MS = 15_000;
const LAST_TRY_MARGIN_MS = 5_000;
const ASK_REWRITE_BOUND_MS =
  LONGEST_REWRITE_MS + DEAD_REWRITE_READS_RUNNING_MS + LAST_TRY_MARGIN_MS;
const STREAM_QUIET_MS = 15_000;

export function streamDraft<T>(
  path: string,
  onDraft: (draft: T) => void,
  signal: AbortSignal
): Promise<"end" | "gone"> {
  return readEventStream(
    path,
    (event) => {
      if (event.name === "draft") onDraft(JSON.parse(event.data) as T);
    },
    signal
  );
}

export async function pauseUntilAbort(signal: AbortSignal, ms: number): Promise<void> {
  if (signal.aborted) return;
  const next = Promise.withResolvers<void>();
  const wake = () => next.resolve();
  const timer = setTimeout(wake, ms);
  signal.addEventListener("abort", wake, { once: true });
  await next.promise;
  signal.removeEventListener("abort", wake);
  clearTimeout(timer);
}

export async function followStream(
  signal: AbortSignal,
  read: (heard: () => void) => Promise<"end" | "gone">,
  onGone: () => void
): Promise<void> {
  let backoff = 1_000;
  const heard = () => {
    backoff = 1_000;
  };
  while (!signal.aborted) {
    const how = await read(heard).catch(() => "gone" as const);
    if (how === "end" || signal.aborted) return;
    onGone();
    await pauseUntilAbort(signal, backoff);
    backoff = Math.min(backoff * 2, 5_000);
  }
}

type Held = { readonly draft: unknown } | undefined;
type ReadAgain = ((last: boolean) => PromiseLike<unknown>) | undefined;

interface SharedStream {
  readonly readers: Set<(held: Held) => void>;
  readonly callers: Set<RefObject<ReadAgain>>;
  readonly reading: AbortController;
  latest: Held;
}

const openStreams = new Map<string, SharedStream>();

function showHeld(stream: SharedStream, held: Held): void {
  stream.latest = held;
  for (const reader of stream.readers) reader(held);
}

async function followRun(stream: SharedStream, path: string): Promise<void> {
  const { signal } = stream.reading;
  const over = new AbortController();
  const bound = setTimeout(() => over.abort(), ASK_REWRITE_BOUND_MS);
  const following = AbortSignal.any([signal, over.signal]);
  const readAgain = async (last: boolean) => {
    const [first] = stream.callers;
    await readingAs(backgroundRead(), async () => first?.current?.(last)).catch(() => undefined);
  };
  let opened = false;
  await followStream(
    following,
    async (heard) => {
      let quiet = setInterval(readAgain, STREAM_QUIET_MS, false);
      const open = () =>
        streamDraft<unknown>(
          path,
          (draft) => {
            heard();
            clearInterval(quiet);
            quiet = setInterval(readAgain, STREAM_QUIET_MS, false);
            showHeld(stream, { draft });
          },
          following
        );
      const reading = opened ? readingAs(backgroundRead(), open) : open();
      opened = true;
      return reading.finally(() => clearInterval(quiet));
    },
    () => {
      showHeld(stream, undefined);
      void readAgain(false);
    }
  );
  clearTimeout(bound);
  if (!signal.aborted) await readAgain(true);
}

function readShared(
  key: string,
  path: string,
  reader: (held: Held) => void,
  caller: RefObject<ReadAgain>
): () => void {
  let stream = openStreams.get(key);
  if (stream === undefined) {
    const opened: SharedStream = {
      callers: new Set(),
      latest: undefined,
      readers: new Set(),
      reading: new AbortController(),
    };
    openStreams.set(key, opened);
    void followRun(opened, path).then(() => {
      if (openStreams.get(key) === opened) openStreams.delete(key);
      if (!opened.reading.signal.aborted) showHeld(opened, undefined);
    });
    stream = opened;
  }
  const joined = stream;
  joined.readers.add(reader);
  joined.callers.add(caller);
  if (joined.latest !== undefined) reader(joined.latest);
  return () => {
    joined.readers.delete(reader);
    joined.callers.delete(caller);
    if (joined.readers.size > 0) return;
    joined.reading.abort();
    if (openStreams.get(key) === joined) openStreams.delete(key);
  };
}

export function useModelDraft<T>(
  path: string | null,
  readAgain?: ReadAgain,
  run?: string
): T | undefined {
  const key = path === null ? null : `${run ?? ""}\u0000${path}`;
  const [held, setHeld] = useState<{ readonly key: string; readonly draft: T }>();
  const caller = useRef(readAgain);
  caller.current = readAgain;
  useEffect(() => {
    if (path === null || key === null) {
      setHeld(undefined);
      return undefined;
    }
    return readShared(
      key,
      path,
      (next) => setHeld(next === undefined ? undefined : { draft: next.draft as T, key }),
      caller
    );
  }, [key, path]);
  return held !== undefined && held.key === key ? held.draft : undefined;
}
