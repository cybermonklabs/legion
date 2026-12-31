import { type RefObject, useEffect, useRef, useState } from "react";

import { readEventStream } from "./event-stream";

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
  let backoff = 1_000;
  for (;;) {
    const how = await streamDraft<unknown>(
      path,
      (draft) => {
        backoff = 1_000;
        showHeld(stream, { draft });
      },
      signal
    ).catch(() => "gone" as const);
    if (signal.aborted) return;
    if (how === "gone") showHeld(stream, undefined);
    const [first] = stream.enders;
    await Promise.resolve()
      .then(() => first?.current[how]?.())
      .catch(() => undefined);
    if (how === "end") return;
    await pauseUntilAbort(signal, backoff);
    if (signal.aborted) return;
    backoff = Math.min(backoff * 2, 5_000);
  }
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
