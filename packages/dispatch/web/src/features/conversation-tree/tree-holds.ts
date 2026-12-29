import { useCallback, useState } from "react";

import type { HeldPlace } from "./assemble";

const HOLD_PREFIX = "dispatch.tree-holds.v1.";

function readHolds(issueKey: string): ReadonlyMap<string, HeldPlace> {
  try {
    const raw = window.sessionStorage.getItem(`${HOLD_PREFIX}${issueKey}`);
    if (raw === null) return new Map();
    const held: unknown = JSON.parse(raw);
    if (!Array.isArray(held)) return new Map();
    return new Map(
      held.flatMap((entry): [string, HeldPlace][] => {
        if (!Array.isArray(entry) || typeof entry[0] !== "string") return [];
        const after: unknown = entry[1]?.after;
        return after === null || typeof after === "string" ? [[entry[0], { after }]] : [];
      })
    );
  } catch {
    return new Map();
  }
}

function keepHolds(issueKey: string, holds: ReadonlyMap<string, HeldPlace>): void {
  try {
    window.sessionStorage.setItem(`${HOLD_PREFIX}${issueKey}`, JSON.stringify([...holds]));
  } catch {
    return;
  }
}

export function useHeldPlaces(
  issueKey: string
): readonly [ReadonlyMap<string, HeldPlace>, (places: ReadonlyMap<string, HeldPlace>) => void] {
  const [holds, setHolds] = useState(() => readHolds(issueKey));
  const hold = useCallback(
    (places: ReadonlyMap<string, HeldPlace>) => {
      if (places.size === 0) return;
      setHolds((before) => {
        const after = new Map(before);
        for (const [id, place] of places) {
          after.delete(id);
          after.set(id, place);
        }
        keepHolds(issueKey, after);
        return after;
      });
    },
    [issueKey]
  );
  return [holds, hold];
}
