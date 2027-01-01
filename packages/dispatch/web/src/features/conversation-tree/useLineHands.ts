import { type KeyboardEvent, type RefObject, useMemo, useRef } from "react";

import type { AssembledTree } from "./assemble";
import type { LineHands } from "./TreeLine";
import {
  type DrawnItem,
  holdsNoWords,
  kindsReachable,
  kindsTyped,
  type Line,
  type LineKind,
  placeOfKind,
  readKindTag,
  storedRowId,
} from "./tree-lines";
import type { TreeLines } from "./useTreeLines";
import type { WordsCut } from "./useWordsCut";

/** What the hands of the lines being written read: the tree's drawn items and lines, and the acts
 *  they hand on to. */
export interface LineGround {
  readonly cut: WordsCut;
  readonly focusRowSoon: (id: string) => void;
  readonly itemOf: ReadonlyMap<string, DrawnItem>;
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly lineOf: ReadonlyMap<string, Line>;
  readonly lines: TreeLines;
  readonly moveNow: RefObject<(id: string, way: "indent" | "outdent") => void>;
  readonly setSelected: (id: string | null) => void;
  readonly shown: readonly string[];
  readonly treeNow: RefObject<AssembledTree>;
  readonly zoom: string | null;
}

/** The hands of the lines being written: their keys, their words and the kind a `#` word picks. */
export function useLineHands({
  cut,
  focusRowSoon,
  itemOf,
  kindsAt,
  lineOf,
  lines,
  moveNow,
  setSelected,
  shown,
  treeNow,
  zoom,
}: LineGround): LineHands {
  const linesNow = useRef({ itemOf, kindsAt, lineOf, lines, shown, zoom });
  linesNow.current = { itemOf, kindsAt, lineOf, lines, shown, zoom };

  return useMemo<LineHands>(() => {
    const previousOf = (key: string): string | undefined => {
      const { shown: order } = linesNow.current;
      const at = order.indexOf(key);
      return at > 0 ? order[at - 1] : undefined;
    };
    const parentOf = (id: string): string | null | undefined =>
      linesNow.current.itemOf.get(id)?.parent;
    const pick = (key: string, kind: LineKind, rest: string) => {
      const { kindsAt: kinds, lines: held } = linesNow.current;
      const place = placeOfKind(key, kind, parentOf, kinds);
      if (place === undefined) return;
      held.setKind(key, kind, rest, place === "here" ? undefined : place);
    };
    const reachable = (key: string) => kindsReachable(key, parentOf, linesNow.current.kindsAt);
    const closeTo = (target: string | undefined) => {
      if (target === undefined) return;
      setSelected(target);
      focusRowSoon(target);
    };
    return {
      keyDown: (key: string, event: KeyboardEvent<HTMLTextAreaElement>) => {
        if (event.defaultPrevented || event.nativeEvent.isComposing) return;
        const { itemOf: items, kindsAt: kinds, lineOf: byKey, lines: held } = linesNow.current;
        const line = byKey.get(key);
        const item = items.get(key);
        if (line === undefined || item === undefined) return;
        const typed = line.stored === undefined ? kindsTyped(line.text, reachable(key)) : [];
        if ((event.key === "Enter" || event.key === "Tab") && typed[0] !== undefined) {
          event.preventDefault();
          pick(key, typed[0], "");
          return;
        }
        if (cut.keyDown(event)) return;
        if (event.key === "Enter" && !event.shiftKey) {
          event.preventDefault();
          if (line.text.trim() === "") return;
          const after = kinds(item.parent);
          const nextKind: LineKind = after.includes("post") ? "post" : (after[0] ?? "post");
          const next = held.open({ after: key, parent: item.parent }, nextKind);
          held.leave(key);
          setSelected(next);
          return;
        }
        if (event.key === "Tab") {
          event.preventDefault();
          if (line.stored !== undefined) {
            const saved = treeNow.current.rows.get(storedRowId(line.stored));
            if (saved !== undefined)
              moveNow.current(saved.id, event.shiftKey ? "outdent" : "indent");
            return;
          }
          if (line.create !== undefined) return;
          if (event.shiftKey) {
            if (item.parent === null || item.parent === linesNow.current.zoom) return;
            const up = items.get(item.parent);
            held.move(key, { after: item.parent, parent: up?.parent ?? null });
            return;
          }
          const before = previousOf(key);
          const sibling = before === undefined ? undefined : items.get(before);
          if (sibling === undefined) return;
          let target: string | undefined = before;
          let cursor = sibling;
          while (cursor.depth > item.depth) {
            const up = cursor.parent === null ? undefined : items.get(cursor.parent);
            if (up === undefined) break;
            target = up.id;
            cursor = up;
          }
          if (target === undefined || cursor.depth !== item.depth || target === item.parent) return;
          if (!kinds(target).includes(line.kind)) return;
          const last = [...items.values()].filter(
            (each) => each.parent === target && each.id !== key
          );
          held.move(key, { after: last.at(-1)?.id ?? null, parent: target });
          return;
        }
        if (event.key === "Escape") {
          event.preventDefault();
          if (holdsNoWords(line) && line.stored === undefined) {
            const back = previousOf(key);
            held.remove(key);
            closeTo(back);
            return;
          }
          held.leave(key);
          closeTo(key);
          return;
        }
        if (
          event.key === "Backspace" &&
          line.text === "" &&
          holdsNoWords(line) &&
          line.stored === undefined &&
          line.create === undefined
        ) {
          event.preventDefault();
          const back = previousOf(key);
          held.remove(key);
          closeTo(back);
        }
      },
      leave: (key: string) => linesNow.current.lines.leave(key),
      holdDatePicker: (key, open) => linesNow.current.lines.holdDatePicker(key, open),
      typeNegative: (key: string, text: string) => linesNow.current.lines.setNegative(key, text),
      pickKind: (key: string, kind: LineKind) => pick(key, kind, ""),
      type: (key: string, text: string) => {
        const { lines: held } = linesNow.current;
        const tag = readKindTag(text, reachable(key));
        if (tag !== undefined) pick(key, tag.kind, tag.rest);
        else held.type(key, text.replace(/^\s+/u, ""));
      },
    };
  }, [cut, focusRowSoon, moveNow, setSelected, treeNow]);
}
