import { type RefObject, useCallback, useEffect, useRef } from "react";

import { type AssembledTree, isProposalKind } from "./assemble";
import { rowLineKey } from "./kept-lines";
import { linesOfPaste, pastedRows } from "./paste-rows";
import { ROW_ATTRIBUTE } from "./row-name";
import type { MadeRow } from "./take-back";
import type { LinePlace } from "./tree-line-store";
import { holdsNoWords, type Line, type LineKind, newLineKey, type StoredNode } from "./tree-lines";
import type { NodeActs } from "./tree-node-acts";
import type { TreeLines } from "./useTreeLines";

interface Paste {
  readonly keys: readonly string[];
  readonly made: MadeRow[];
  isUndone: boolean;
}

interface PastePlace {
  readonly kinds: readonly LineKind[];
  readonly leaves?: string;
  readonly leftKey: string;
  readonly over?: Line;
  readonly place: LinePlace;
}

interface Page {
  readonly acts: Pick<NodeActs, "remember" | "takeBackAll">;
  readonly focusRowSoon: (id: string) => void;
  readonly itemOf: ReadonlyMap<string, { readonly parent: string | null }>;
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly lines: Pick<TreeLines, "leave" | "paste" | "store" | "takeOut">;
  readonly list: HTMLElement | null;
  readonly setSelected: (id: string) => void;
  readonly treeNow: RefObject<AssembledTree>;
}

type Made = (key: string, stored: StoredNode) => void;

export interface TreePaste {
  madeOr(other: Made): Made;
}

function placeIn(
  box: HTMLTextAreaElement,
  { itemOf, kindsAt, lines, treeNow }: Page
): PastePlace | undefined {
  const row = treeNow.current.rows.get(box.dataset.treeEditor ?? "");
  if (row !== undefined) {
    if (isProposalKind(row.kind)) return undefined;
    return {
      kinds: kindsAt(row.parent),
      leftKey: rowLineKey(row.id),
      place: { after: row.id, parent: row.parent },
      ...(box.value.trim() === row.text.trim() ? {} : { leaves: row.id }),
    };
  }
  const key = box.closest("[data-tree-line]")?.getAttribute(ROW_ATTRIBUTE);
  const line = lines.store.snapshot().lines.find((each) => each.key === key);
  if (line?.kind !== "post") return undefined;
  const isBlank = holdsNoWords(line) && line.stored === undefined && line.create === undefined;
  return {
    kinds: kindsAt(itemOf.get(line.key)?.parent ?? null),
    leftKey: line.key,
    place: { after: isBlank ? line.after : line.key, parent: line.parent },
    ...(isBlank ? { over: line } : { leaves: line.key }),
  };
}

function useHands(
  list: HTMLElement | null,
  page: RefObject<Page>,
  pastes: Map<string, Paste>,
  undo: (id: string) => boolean
): void {
  const asText = useRef(false);
  const onKeyDown = useCallback((event: KeyboardEvent) => {
    asText.current =
      event.key.toLowerCase() === "v" && event.shiftKey && (event.ctrlKey || event.metaKey);
  }, []);
  const onPaste = useCallback(
    (event: ClipboardEvent) => {
      const isText = asText.current;
      asText.current = false;
      const box = event.target;
      if (isText || !(box instanceof HTMLTextAreaElement)) return;
      const at = placeIn(box, page.current);
      if (at === undefined) return;
      const rows = pastedRows(event.clipboardData?.getData("text/plain") ?? "", at.kinds);
      const [first, ...rest] = rows === undefined ? [] : linesOfPaste(rows, at.place, newLineKey);
      if (first === undefined) return;
      event.preventDefault();
      const { acts, focusRowSoon, lines, setSelected } = page.current;
      const { leaves, over, place } = at;
      const pasted = [
        over?.respondsTo === undefined ? first : { ...first, respondsTo: over.respondsTo },
        ...rest,
      ];
      pastes.set(first.key, { isUndone: false, keys: pasted.map(({ key }) => key), made: [] });
      acts.remember({
        addresses: [],
        back: () => undo(first.key),
        kind: "paste",
        rows: [],
        ...(leaves === undefined ? {} : { leaves }),
      });
      lines.paste(pasted, over?.key);
      if (over === undefined) lines.leave(at.leftKey);
      const last = pasted.filter(({ parent }) => parent === place.parent).at(-1) ?? first;
      setSelected(last.key);
      focusRowSoon(last.key);
    },
    [page, pastes, undo]
  );
  useEffect(() => {
    if (list === null) return;
    list.addEventListener("keydown", onKeyDown, true);
    list.addEventListener("paste", onPaste, true);
    return () => {
      list.removeEventListener("keydown", onKeyDown, true);
      list.removeEventListener("paste", onPaste, true);
    };
  }, [list, onKeyDown, onPaste]);
}

export function useTreeLinePaste(page: Page): TreePaste {
  const now = useRef(page);
  now.current = page;
  const pastes = useRef(new Map<string, Paste>()).current;

  const undo = useCallback(
    (id: string) => {
      const held = pastes.get(id);
      if (held === undefined || held.isUndone) return true;
      held.isUndone = true;
      now.current.lines.takeOut(held.keys);
      now.current.acts.takeBackAll(held.made);
      return true;
    },
    [pastes]
  );

  useHands(page.list, now, pastes, undo);

  const madeOr = useCallback(
    (other: Made): Made =>
      (key, stored) => {
        const held = [...pastes.values()].find(({ keys }) => keys.includes(key));
        const created = { ...stored, line: key };
        if (held === undefined) other(key, stored);
        else if (held.isUndone) now.current.acts.takeBackAll([created]);
        else held.made.push(created);
      },
    [pastes]
  );

  return useRef({ madeOr }).current;
}
