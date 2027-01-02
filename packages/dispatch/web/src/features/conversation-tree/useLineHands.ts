import { moveDirection } from "@legion/proof-editor/outliner-keys";
import { type KeyboardEvent, type RefObject, useMemo, useRef } from "react";

import type { AssembledTree } from "./assemble";
import { ROW_ATTRIBUTE } from "./row-name";
import type { BulletAct } from "./TreeBulletMenu";
import type { LineHands } from "./TreeLine";
import {
  kindsReachable,
  kindsTyped,
  optionTyped,
  placeOfKind,
  readKindTag,
  readOptionTag,
} from "./tree-line-kinds";
import { type DrawnItem, holdsNoWords, type Line, type LineKind, storedRowId } from "./tree-lines";
import { moveItems } from "./tree-move-items";
import type { MoveWay } from "./tree-move-places";
import type { OptionEdits } from "./tree-option-context";
import type { FieldThroughMove } from "./useFieldThroughMove";
import type { TreeLines } from "./useTreeLines";
import type { WordsCut } from "./useWordsCut";

interface LinePlace {
  readonly after: string | null;
  readonly parent: string | null;
}

export interface LineGround {
  readonly cut: WordsCut;
  readonly focusRowSoon: (id: string) => void;
  readonly itemOf: ReadonlyMap<string, DrawnItem>;
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly lineOf: ReadonlyMap<string, Line>;
  readonly lines: TreeLines;
  readonly mayMove: (id: string, way: MoveWay) => boolean;
  readonly menuRow: string | null;
  readonly moveNow: RefObject<(id: string, way: MoveWay) => void>;
  readonly options: Pick<OptionEdits, "into" | "make" | "takes">;
  readonly setMenuRow: (id: string | null) => void;
  readonly setSelected: (id: string | null) => void;
  readonly shown: readonly string[];
  readonly through: FieldThroughMove;
  readonly treeNow: RefObject<AssembledTree>;
  readonly zoom: string | null;
}

export function useLineHands({
  cut,
  focusRowSoon,
  itemOf,
  kindsAt,
  lineOf,
  lines,
  mayMove,
  menuRow,
  moveNow,
  options,
  setMenuRow,
  setSelected,
  shown,
  through,
  treeNow,
  zoom,
}: LineGround): LineHands {
  const linesNow = useRef({ itemOf, kindsAt, lineOf, lines, mayMove, menuRow, shown, zoom });
  linesNow.current = { itemOf, kindsAt, lineOf, lines, mayMove, menuRow, shown, zoom };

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
    const savedOf = (line: Line): string | undefined =>
      line.stored === undefined
        ? undefined
        : treeNow.current.rows.get(storedRowId(line.stored))?.id;
    const placeOfLine = (key: string, way: MoveWay): LinePlace | undefined => {
      const { itemOf: items, kindsAt: kinds, lineOf: byKey, zoom: zoomed } = linesNow.current;
      const line = byKey.get(key);
      const item = items.get(key);
      if (line === undefined || item === undefined || line.create !== undefined) return undefined;
      if (way === "up" || way === "down") return stepOfLine(key, item.parent, way, items, treeNow);
      if (way === "outdent") {
        if (item.parent === null || item.parent === zoomed) return undefined;
        return { after: item.parent, parent: items.get(item.parent)?.parent ?? null };
      }
      const before = previousOf(key);
      const sibling = before === undefined ? undefined : items.get(before);
      if (sibling === undefined) return undefined;
      let target: string | undefined = before;
      let cursor = sibling;
      while (cursor.depth > item.depth) {
        const up = cursor.parent === null ? undefined : items.get(cursor.parent);
        if (up === undefined) break;
        target = up.id;
        cursor = up;
      }
      if (target === undefined || cursor.depth !== item.depth || target === item.parent) {
        return undefined;
      }
      if (!kinds(target).includes(line.kind)) return undefined;
      const last = [...items.values()].filter((each) => each.parent === target && each.id !== key);
      return { after: last.at(-1)?.id ?? null, parent: target };
    };
    const mayMoveLine = (key: string, way: MoveWay): boolean => {
      const line = linesNow.current.lineOf.get(key);
      if (line === undefined) return false;
      const saved = savedOf(line);
      if (line.stored === undefined) return placeOfLine(key, way) !== undefined;
      return saved !== undefined && linesNow.current.mayMove(saved, way);
    };
    const moveLine = (key: string, way: MoveWay) => {
      const { lineOf: byKey, lines: held } = linesNow.current;
      const line = byKey.get(key);
      if (line === undefined) return;
      const saved = savedOf(line);
      if (
        line.stored !== undefined &&
        (saved === undefined || !linesNow.current.mayMove(saved, way))
      ) {
        if (saved !== undefined) moveNow.current(saved, way);
        return;
      }
      const place = placeOfLine(key, way);
      if (place === undefined && saved === undefined) return;
      through.hold(key);
      if (place !== undefined) held.move(key, place);
      if (saved !== undefined) moveNow.current(saved, way);
    };
    const fieldOf = (key: string) =>
      document.querySelector<HTMLTextAreaElement>(
        `[${ROW_ATTRIBUTE}="${CSS.escape(key)}"] textarea:not([data-tree-negative])`
      );
    const backFromMenu = (key: string) => {
      setMenuRow(null);
      requestAnimationFrame(() => {
        const field = fieldOf(key);
        if (field !== null) field.focus({ preventScroll: true });
        else focusRowSoon(key);
      });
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
        const before = line.stored === undefined ? optionTyped(line.text) : undefined;
        const asOption = event.key === "Tab" && !event.shiftKey ? line.text : before;
        const joins = event.key === "Enter" || event.key === "Tab";
        if (joins && !event.shiftKey && asOption !== undefined && options.make(key, asOption)) {
          event.preventDefault();
          return;
        }
        if (event.key === "ArrowDown" && line.kind === "question" && onLastLine(event)) {
          if (options.into(key)) {
            event.preventDefault();
            return;
          }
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
          moveLine(key, event.shiftKey ? "outdent" : "indent");
          return;
        }
        const way = moveDirection(event.nativeEvent);
        if (way !== undefined) {
          const step = way === -1 ? "up" : "down";
          if (!mayMoveLine(key, step)) return;
          event.preventDefault();
          moveLine(key, step);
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
      leave: (key: string) => {
        if (linesNow.current.menuRow !== key) linesNow.current.lines.leave(key);
      },
      menuItems: (key: string) => moveItems((way) => mayMoveLine(key, way)),
      menuAct: (key: string, act: BulletAct) => {
        backFromMenu(key);
        if (act === "up" || act === "down" || act === "indent" || act === "outdent") {
          moveLine(key, act);
        }
      },
      closeMenu: backFromMenu,
      holdDatePicker: (key, open) => linesNow.current.lines.holdDatePicker(key, open),
      typeNegative: (key: string, text: string) => linesNow.current.lines.setNegative(key, text),
      pickKind: (key: string, kind: LineKind) => pick(key, kind, ""),
      pickOption: (key: string) => {
        const line = linesNow.current.lineOf.get(key);
        if (line !== undefined) options.make(key, optionTyped(line.text) ?? line.text);
      },
      takesOption: (key: string) => options.takes(key),
      type: (key: string, text: string) => {
        const { lines: held } = linesNow.current;
        const words = readOptionTag(text);
        if (words !== undefined && options.make(key, words)) return;
        const tag = readKindTag(text, reachable(key));
        if (tag !== undefined) pick(key, tag.kind, tag.rest);
        else held.type(key, text.replace(/^\s+/u, ""));
      },
    };
  }, [cut, focusRowSoon, moveNow, options, setMenuRow, setSelected, through, treeNow]);
}

function stepOfLine(
  key: string,
  parent: string | null,
  way: "up" | "down",
  items: ReadonlyMap<string, DrawnItem>,
  treeNow: RefObject<AssembledTree>
): LinePlace | undefined {
  const beside = [...items.values()]
    .filter(
      (each) => each.parent === parent && treeNow.current.rows.get(each.id)?.kind !== "answer"
    )
    .map((each) => each.id);
  const at = beside.indexOf(key);
  if (at === -1 || (way === "up" ? at === 0 : at === beside.length - 1)) return undefined;
  return { after: way === "up" ? (beside[at - 2] ?? null) : (beside[at + 1] ?? null), parent };
}

function onLastLine(event: KeyboardEvent<HTMLTextAreaElement>): boolean {
  const box = event.currentTarget;
  if (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey) return false;
  return (
    box.selectionStart === box.selectionEnd && !box.value.slice(box.selectionEnd).includes("\n")
  );
}
