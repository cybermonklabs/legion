import type { PendingState } from "@legion/proof-editor/transport";

interface Wait {
  readonly artifactId: string;
  answer(): void;
}

export interface PendingWaiter {
  report(artifactId: string, state: PendingState): void;
  whenSent(artifactId: string, timeoutMs: number): Promise<void>;
}

export function createPendingWaiter(): PendingWaiter {
  const waiting = new Set<Wait>();
  return {
    report(artifactId, state) {
      if (state.count !== 0 || state.readOnly) return;
      for (const wait of waiting) {
        if (wait.artifactId === artifactId) wait.answer();
      }
    },
    whenSent: (artifactId, timeoutMs) =>
      new Promise<void>((resolve) => {
        const wait: Wait = {
          artifactId,
          answer: () => {
            waiting.delete(wait);
            clearTimeout(bound);
            resolve();
          },
        };
        const bound = setTimeout(() => {
          waiting.delete(wait);
          resolve();
        }, timeoutMs);
        waiting.add(wait);
      }),
  };
}
