import { type RefObject, useEffect, useRef, useState } from "react";

import { readEventStream } from "./event-stream";
import { backgroundRead, readingAs } from "./read-purpose";

const ASK_REWRITE_BOUND_MS = 300_000;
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

type Held = { readonly draft: unknown } | undefined;
type DraftEnd = "end" | "gone";
type DraftEnder = (() => PromiseLike<unknown>) | undefined;
type DraftEnders = Readonly<Record<DraftEnd, DraftEnder>>;

interface SharedStream {
  readonly readers: Set<(held: Held) => void>;
  readonly enders: Set<RefObject<DraftEnders>>;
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
  const tell = (how: DraftEnd) =>
    Promise.resolve()
      .then(() => {
        const [first] = stream.enders;
        return readingAs(backgroundRead(), () => first?.current[how]?.());
      })
      .catch(() => undefined);
  let backoff = 1_000;
  const read = async (): Promise<DraftEnd> => {
    let quiet = setInterval(tell, STREAM_QUIET_MS, "gone");
    try {
      return await streamDraft<unknown>(
        path,
        (draft) => {
          backoff = 1_000;
          clearInterval(quiet);
          quiet = setInterval(tell, STREAM_QUIET_MS, "gone");
          showHeld(stream, { draft });
        },
        following
      );
    } catch {
      return "gone";
    } finally {
      clearInterval(quiet);
    }
  };
  let reading: Promise<DraftEnd> = read();
  for (;;) {
    const how = await reading;
    if (signal.aborted) break;
    if (how === "gone") showHeld(stream, undefined);
    const last = how === "end" || over.signal.aborted;
    await tell(how);
    if (last) break;
    await pauseUntilAbort(following, backoff);
    if (signal.aborted) break;
    backoff = Math.min(backoff * 2, 5_000);
    reading = over.signal.aborted ? Promise.resolve("gone") : readingAs(backgroundRead(), read);
  }
  clearTimeout(bound);
}

function readShared(
  key: string,
  path: string,
  reader: (held: Held) => void,
  ender: RefObject<DraftEnders>
): () => void {
  let stream = openStreams.get(key);
  if (stream === undefined) {
    const opened: SharedStream = {
      enders: new Set(),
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
  joined.enders.add(ender);
  if (joined.latest !== undefined) reader(joined.latest);
  return () => {
    joined.readers.delete(reader);
    joined.enders.delete(ender);
    if (joined.readers.size > 0) return;
    joined.reading.abort();
    if (openStreams.get(key) === joined) openStreams.delete(key);
  };
}

export function useModelDraft<T>(
  path: string | null,
  onEnd?: DraftEnder,
  run?: string,
  onGone?: DraftEnder
): T | undefined {
  const key = path === null ? null : `${run ?? ""}\u0000${path}`;
  const [held, setHeld] = useState<{ readonly key: string; readonly draft: T }>();
  const ended = useRef<DraftEnders>({ end: onEnd, gone: onGone });
  ended.current = { end: onEnd, gone: onGone };
  useEffect(() => {
    if (path === null || key === null) {
      setHeld(undefined);
      return undefined;
    }
    return readShared(
      key,
      path,
      (next) => setHeld(next === undefined ? undefined : { draft: next.draft as T, key }),
      ended
    );
  }, [key, path]);
  return held !== undefined && held.key === key ? held.draft : undefined;
}
