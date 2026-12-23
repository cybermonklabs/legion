import type { TmuxPlace, TmuxPlaceReading } from "./tmux-place";

export type TmuxPlaceCacheOptions = {
  readonly read: () => Promise<TmuxPlaceReading>;
  readonly lifetimeMs: () => number;
  readonly now?: () => number;
  readonly every?: (ms: number, callback: () => void) => () => void;
  readonly onFailure?: (error: unknown) => void;
};

export type TmuxPlaceCache = {
  readonly place: () => TmuxPlace | undefined;
  readonly shutDown: () => void;
};

export function createTmuxPlaceCache(options: TmuxPlaceCacheOptions): TmuxPlaceCache {
  const now = options.now ?? Date.now;
  const repeat = options.every ?? every;
  let held: TmuxPlace | undefined;
  let readAt: number | undefined;
  let reading = false;
  let shuttingDown = false;
  let stopRefreshing: (() => void) | undefined;

  const startReading = (): void => {
    if (reading || shuttingDown) return;
    reading = true;
    void (async () => {
      try {
        const answer = await options.read();
        if (shuttingDown) return;
        if (answer.kind === "place") held = answer.place;
        else if (answer.kind === "refused") held = undefined;
        readAt = now();
      } catch (error) {
        if (shuttingDown) return;
        options.onFailure?.(error);
        readAt = now();
      } finally {
        reading = false;
      }
    })().catch(() => undefined);
  };

  const keepFresh = (): void => {
    if (stopRefreshing !== undefined || shuttingDown) return;
    stopRefreshing = repeat(options.lifetimeMs(), startReading);
  };

  return {
    place: () => {
      keepFresh();
      if (readAt === undefined || now() - readAt >= options.lifetimeMs()) startReading();
      return held;
    },
    shutDown: () => {
      shuttingDown = true;
      stopRefreshing?.();
      stopRefreshing = undefined;
    },
  };
}

function every(ms: number, callback: () => void): () => void {
  const timer = setInterval(callback, ms);
  timer.unref?.();
  return () => clearInterval(timer);
}
