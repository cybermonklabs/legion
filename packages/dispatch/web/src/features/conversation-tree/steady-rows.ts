import { useRef, useState } from "react";

import { descendantOf } from "./analyses/descendant-checks";
import { type AssembledTree, firstLineIn, type TreeRow } from "./assemble";
import type { ServedRow } from "./TreeRow";
import type { DrawnItem } from "./tree-lines";

type Hands<Of> = { readonly [Name in keyof Of]: (...args: never[]) => unknown };

export function useSteadyHands<Of extends Hands<Of>>(hands: Of): Of {
  const latest = useRef(hands);
  latest.current = hands;
  const [steady] = useState(() => {
    const forward: Partial<Record<keyof Of, unknown>> = {};
    for (const name of Object.keys(hands) as (keyof Of)[]) {
      forward[name] = (...args: never[]) => latest.current[name](...args);
    }
    return forward as Of;
  });
  return steady;
}

function sameItems(before: readonly DrawnItem[], after: readonly DrawnItem[]): boolean {
  return (
    before.length === after.length &&
    before.every((item, at) => {
      const other = after[at];
      return (
        other !== undefined &&
        other.id === item.id &&
        other.depth === item.depth &&
        other.parent === item.parent
      );
    })
  );
}

export function useSameItems(items: readonly DrawnItem[]): readonly DrawnItem[] {
  const held = useRef(items);
  if (held.current !== items && !sameItems(held.current, items)) held.current = items;
  return held.current;
}

export function servedRowsOf(tree: AssembledTree): ReadonlyMap<string, readonly ServedRow[]> {
  const served = new Map<string, readonly ServedRow[]>();
  for (const row of tree.rows.values()) {
    if (row.kind !== "check") continue;
    const below = descendantOf(row.node);
    served.set(
      row.id,
      (below?.others ?? row.node.serves ?? []).flatMap((address): ServedRow[] => {
        const id = tree.byAddress.get(address);
        const target = id === undefined ? undefined : tree.rows.get(id);
        if (target === undefined) {
          const said = below?.named[address];
          if (below === undefined) return [];
          return [{ address, words: address, ...(said === undefined ? {} : { said }) }];
        }
        if (target.id === row.parent) return [];
        return [{ id: target.id, words: firstLineIn(tree, target, 60) }];
      })
    );
  }
  return served;
}

export function keptRows(): (row: TreeRow, text: string) => TreeRow {
  const kept = new WeakMap<TreeRow, TreeRow>();
  return (row, text) => {
    const held = kept.get(row);
    if (held?.text === text) return held;
    const made = { ...row, text, tree: undefined };
    kept.set(row, made);
    return made;
  };
}

export function sameLists<Each>(): (key: string, list: readonly Each[]) => readonly Each[] {
  const held = new Map<string, readonly Each[]>();
  return (key, list) => {
    const before = held.get(key);
    if (before?.length === list.length && before.every((each, at) => each === list[at])) {
      return before;
    }
    held.set(key, list);
    return list;
  };
}
