import { spyOn } from "bun:test";

export interface HeldDeadlines {
  readonly held: readonly AbortController[];
  end(): void;
  restore(): void;
}

export function holdDeadlines(ms: number): HeldDeadlines {
  const real = AbortSignal.timeout.bind(AbortSignal);
  const held: AbortController[] = [];
  const spy = spyOn(AbortSignal, "timeout").mockImplementation((delay: number) => {
    if (delay !== ms) return real(delay);
    const controller = new AbortController();
    held.push(controller);
    return controller.signal;
  });
  const end = (): void => {
    for (const controller of held) {
      if (!controller.signal.aborted) {
        controller.abort(new DOMException("The operation timed out.", "TimeoutError"));
      }
    }
  };
  return {
    held,
    end,
    restore: () => spy.mockRestore(),
  };
}
