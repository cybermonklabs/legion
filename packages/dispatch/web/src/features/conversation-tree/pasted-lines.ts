import type { Line, Typed } from "./tree-lines";
import { type TabLife, WATCHER_SETTLE_MS } from "./tree-tab-life";

export interface PasteTurns {
  readonly isOurs: (line: Line) => boolean;
  readonly maySend: (line: Line) => boolean;
  readonly take: (paste: string) => void;
}

function lockName(paste: string): string {
  return `paste:${paste}`;
}

export function pasteTurns(
  { holdToEnd }: Pick<TabLife, "holdToEnd">,
  onTurn: (paste: string) => void
): PasteTurns {
  const turns = new Map<string, "asked" | "ours">();
  const isOurs = ({ pasted }: Line) => pasted !== undefined && turns.get(pasted) === "ours";
  return {
    isOurs,
    maySend: (line) => {
      const { pasted, stored } = line;
      if (pasted === undefined || stored !== undefined || isOurs(line)) return true;
      if (turns.has(pasted)) return false;
      const begin = () => {
        turns.set(pasted, "ours");
        onTurn(pasted);
      };
      const asked = holdToEnd(lockName(pasted), () => {
        window.setTimeout(begin, WATCHER_SETTLE_MS);
      });
      if (asked === undefined) return true;
      turns.set(pasted, "asked");
      void asked.catch(() => turns.delete(pasted));
      return false;
    },
    take: (paste) => {
      turns.set(paste, "ours");
      void holdToEnd(lockName(paste))?.catch(() => {});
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
