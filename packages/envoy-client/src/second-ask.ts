export const READ_SILENCE_MS = 10_000;

export interface Ask {
  readonly signal: AbortSignal;
  readonly moved: () => void;
}

export function firstWholeAnswer<T>(options: {
  readonly ask: (ask: Ask) => Promise<T>;
  readonly broke: (error: unknown) => boolean;
  readonly cancelled: (error: unknown) => boolean;
  readonly takeSecond: () => boolean;
  readonly final: (answer: T) => boolean;
  readonly armSilence: (ms: number, silent: () => void) => () => void;
}): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const running = new Set<AbortController>();
  let sent = 0;
  let kept: { readonly answer: T } | undefined;
  let disarm = (): void => {};

  const sendSecond = (): boolean => {
    if (sent !== 1 || !options.takeSecond()) return false;
    send();
    return true;
  };
  const moved = (): void => {
    if (sent !== 1) return;
    disarm();
    disarm = options.armSilence(READ_SILENCE_MS, sendSecond);
  };
  function send(): void {
    disarm();
    const own = new AbortController();
    running.add(own);
    sent += 1;
    options.ask({ signal: own.signal, moved }).then(
      (answer) => {
        running.delete(own);
        if (running.size > 0 && !options.final(answer)) {
          kept = { answer };
          return;
        }
        disarm();
        resolve(answer);
        for (const other of running) other.abort();
      },
      (error: unknown) => {
        running.delete(own);
        disarm();
        if (options.broke(error) && sendSecond()) return;
        if (running.size > 0) return;
        if (kept === undefined || options.cancelled(error)) reject(error);
        else resolve(kept.answer);
      }
    );
  }
  send();
  return promise;
}
