import type { WriteRequest } from "../../api/client";
import { isLineKey, type Line, type Typed } from "./tree-lines";
import { WATCHER_SETTLE_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";

export interface PasteTurns {
  readonly end: () => void;
  readonly isOurs: (line: Line) => boolean;
  readonly maySend: (line: Line) => boolean;
  readonly take: (paste: string) => void;
}

function lockName(paste: string): string {
  return `dispatch-tree-paste:${paste}`;
}

export function pasteTurns(onTurn: (paste: string) => void): PasteTurns {
  const locks: LockManager | undefined = window.navigator.locks ?? undefined;
  const life = Promise.withResolvers<void>();
  const turns = new Map<string, "asked" | "ours">();
  const isOurs = ({ pasted }: Line) => pasted !== undefined && turns.get(pasted) === "ours";
  return {
    end: () => life.resolve(),
    isOurs,
    maySend: (line) => {
      const { pasted, stored } = line;
      if (pasted === undefined || stored !== undefined) return true;
      if (locks === undefined || isOurs(line)) return true;
      if (turns.has(pasted)) return false;
      turns.set(pasted, "asked");
      const begin = () => {
        turns.set(pasted, "ours");
        onTurn(pasted);
      };
      void locks
        .request(lockName(pasted), () => {
          window.setTimeout(begin, WATCHER_SETTLE_MS);
          return life.promise;
        })
        .catch(() => turns.delete(pasted));
      return false;
    },
    take: (paste) => {
      turns.set(paste, "ours");
      void locks?.request(lockName(paste), () => life.promise).catch(() => {});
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

export function freedByRefusal(
  key: string,
  lines: readonly Line[],
  isLive: (key: string) => boolean
): readonly Line[] {
  return lines.filter(
    (each) =>
      (each.parent === key || each.after === key) &&
      each.stored === undefined &&
      each.create === undefined &&
      each.failed === undefined &&
      !isLive(each.key)
  );
}

export function withPastedOptions(
  { kind, multiple, options }: Line,
  request: WriteRequest
): WriteRequest {
  if (kind !== "question" || (options === undefined && multiple !== true)) return request;
  return {
    ...request,
    body: {
      ...(request.body as object),
      ...(options === undefined ? {} : { options }),
      ...(multiple === true ? { multiple: true } : {}),
    },
  };
}

export function waitsForAbove({ after }: Line, lineOf: (key: string) => Line | undefined): boolean {
  for (let id = after; id !== null && isLineKey(id); ) {
    const above = lineOf(id);
    if (above === undefined || above.stored !== undefined) return false;
    if (above.failed === TREE_WORDS.notes.savedElsewhere) return false;
    if (above.failed === undefined || above.create !== undefined) return true;
    id = above.after;
  }
  return false;
}
