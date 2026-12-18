/**
 * The draft a model aid writes, read as it is written: Dispatch's draft streams (`GET
 * /api/v1/asks/{id}/rewrites/stream`) send the whole draft so far as each `draft` event's data, and
 * one `end` event once the run stops.
 */

import { useEffect, useRef, useState } from "react";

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

/** The newest draft of the stream at `path` while it is read, and none for a null path. The
 *  stream's end leaves no draft, whether it ends with its end frame or goes before it: the page
 *  shows what its own read of the row holds rather than a draft as if it were the final text, and
 *  a draft never outlives its run while that read still says the run goes on. A null path drops
 *  the draft held, so a later read of the same path, the next run of the same aid, starts with
 *  none of the run before's. `onEnd` is called when the stream ends with its end frame: the run
 *  no longer runs, and its caller reads how it ended, since a run whose process stopped sends no
 *  event of its own. */
export function useModelDraft<T>(path: string | null, onEnd?: () => void): T | undefined {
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
      .then((how) => {
        if (reading.signal.aborted) return;
        setHeld(undefined);
        if (how === "end") ended.current?.();
      });
    return () => reading.abort();
  }, [path]);
  return held !== undefined && held.path === path ? held.draft : undefined;
}
