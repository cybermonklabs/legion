import type { Line, Typed } from "./tree-lines";
import { type HeldLock, type TabLife, WATCHER_SETTLE_MS } from "./tree-tab-life";

export interface PasteTurns {
  readonly isOurs: (line: Line) => boolean;
  readonly maySend: (line: Line) => boolean;
  readonly take: (paste: string) => void;
  readonly letGo: () => void;
}

interface Turn {
  readonly lock: HeldLock | undefined;
  readonly ours: boolean;
}

function lockName(paste: string): string {
  return `paste:${paste}`;
}

export function pasteTurns(
  { hold }: Pick<TabLife, "hold">,
  { isShown, onTurn }: { readonly isShown: () => boolean; readonly onTurn: (paste: string) => void }
): PasteTurns {
  const turns = new Map<string, Turn>();
  const isOurs = ({ pasted }: Line) => pasted !== undefined && turns.get(pasted)?.ours === true;
  return {
    isOurs,
    letGo: () => {
      for (const { lock } of turns.values()) lock?.release();
      turns.clear();
    },
    maySend: (line) => {
      const { pasted, stored } = line;
      if (pasted === undefined || stored !== undefined) return true;
      if (!isShown()) return false;
      if (isOurs(line)) return true;
      if (turns.has(pasted)) return false;
      const lock = hold(lockName(pasted), () => {
        window.setTimeout(() => {
          if (lock === undefined || turns.get(pasted)?.lock !== lock) return;
          turns.set(pasted, { lock, ours: true });
          onTurn(pasted);
        }, WATCHER_SETTLE_MS);
      });
      if (lock === undefined) return true;
      turns.set(pasted, { lock, ours: false });
      void lock.asked.catch(() => {
        if (turns.get(pasted)?.lock === lock) turns.delete(pasted);
      });
      return false;
    },
    take: (paste) => {
      turns.set(paste, { lock: hold(lockName(paste)), ours: true });
    },
  };
}

export function asPasted(lines: readonly Line[], typed: Typed): readonly Line[] {
  const pasted = lines[0]?.key;
  return lines.map((line) => ({ ...line, pasted, typed }));
}

export function isToBeSent({ create, failed, pasted, stored }: Line): boolean {
  if (stored !== undefined) return false;
  return create !== undefined || (pasted !== undefined && failed === undefined);
}
