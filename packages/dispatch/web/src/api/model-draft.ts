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

type Held = { readonly draft: unknown } | undefined;

interface SharedStream {
  readonly readers: Set<(held: Held) => void>;
  readonly enders: Set<RefObject<(() => PromiseLike<unknown>) | undefined>>;
  readonly reading: AbortController;
  latest: Held;
}

const openStreams = new Map<string, SharedStream>();

function readShared(
  path: string,
  reader: (held: Held) => void,
  ender: RefObject<(() => PromiseLike<unknown>) | undefined>
): () => void {
  let stream = openStreams.get(path);
  if (stream === undefined) {
    const opened: SharedStream = {
      enders: new Set(),
      latest: undefined,
      readers: new Set(),
      reading: new AbortController(),
    };
    openStreams.set(path, opened);
    const { signal } = opened.reading;
    void streamDraft<unknown>(
      path,
      (draft) => {
        opened.latest = { draft };
        for (const each of opened.readers) each(opened.latest);
      },
      signal
    )
      .catch(() => "gone" as const)
      .then(async (how) => {
        if (signal.aborted) return;
        if (how === "end") {
          const [first] = opened.enders;
          await Promise.resolve(first?.current?.()).catch(() => undefined);
        }
        if (openStreams.get(path) === opened) openStreams.delete(path);
        if (!signal.aborted) for (const each of opened.readers) each(undefined);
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
    if (openStreams.get(path) === joined) openStreams.delete(path);
  };
}

export function useModelDraft<T>(
  path: string | null,
  onEnd?: () => PromiseLike<unknown>
): T | undefined {
  const [held, setHeld] = useState<{ readonly path: string; readonly draft: T }>();
  const ended = useRef(onEnd);
  ended.current = onEnd;
  useEffect(() => {
    if (path === null) {
      setHeld(undefined);
      return undefined;
    }
    return readShared(
      path,
      (next) => setHeld(next === undefined ? undefined : { draft: next.draft as T, path }),
      ended
    );
  }, [path]);
  return held !== undefined && held.path === path ? held.draft : undefined;
}
