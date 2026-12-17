/**
 * The draft a model aid writes, read as it is written: Dispatch's draft streams (`GET
 * /api/v1/asks/{id}/rewrites/stream`) send the whole draft so far as each `draft` event's data, and
 * one `end` event once the run stops.
 */

import { useEffect, useState } from "react";

import { readEventStream } from "./event-stream";

/** Reads the draft stream at `path`, handing each draft to `onDraft` as it arrives. Resolves as
 *  `readEventStream` does. */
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

/** The newest draft of the stream at `path` while it is read, and none for a null path. A stream
 *  that goes before its end leaves no draft, so the page shows what its own read of the row holds
 *  rather than a draft as if it were the final text. */
export function useModelDraft<T>(path: string | null): T | undefined {
  const [held, setHeld] = useState<{ readonly path: string; readonly draft: T }>();
  useEffect(() => {
    if (path === null) return undefined;
    const reading = new AbortController();
    void streamDraft<T>(path, (draft) => setHeld({ draft, path }), reading.signal)
      .catch(() => "gone" as const)
      .then((ended) => {
        if (ended === "gone" && !reading.signal.aborted) setHeld(undefined);
      });
    return () => reading.abort();
  }, [path]);
  return held !== undefined && held.path === path ? held.draft : undefined;
}
