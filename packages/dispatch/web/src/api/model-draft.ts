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
        const [first] = opened.enders;
        const refreshed = Promise.resolve()
          .then(() => first?.current[how]?.())
          .catch(() => undefined);
        if (how === "end") await refreshed;
        if (openStreams.get(key) === opened) openStreams.delete(key);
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
