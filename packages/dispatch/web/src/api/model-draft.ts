import { useEffect, useRef, useState } from "react";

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
    const reading = new AbortController();
    void streamDraft<T>(path, (draft) => setHeld({ draft, path }), reading.signal)
      .catch(() => "gone" as const)
      .then(async (how) => {
        if (reading.signal.aborted) return;
        if (how === "end") await Promise.resolve(ended.current?.()).catch(() => undefined);
        if (!reading.signal.aborted) setHeld(undefined);
      });
    return () => reading.abort();
  }, [path]);
  return held !== undefined && held.path === path ? held.draft : undefined;
}
