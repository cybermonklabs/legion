import {
  type ClipboardEvent,
  type KeyboardEvent,
  type RefObject,
  useCallback,
  useRef,
} from "react";

import { type AssembledTree, isProposalKind } from "./assemble";
import { rowLineKey } from "./kept-lines";
import { linesOfPaste, pastedRows } from "./paste-rows";
import { ROW_ATTRIBUTE } from "./row-name";
import type { MadeRow } from "./take-back";
import type { LinePlace } from "./tree-line-store";
import {
  holdsNoWords,
  type Line,
  type LineKind,
  newLineKey,
  type StoredNode,
  storedAddress,
  storedRowId,
} from "./tree-lines";
import type { NodeActs } from "./useNodeActs";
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

interface LinesNow {
  readonly itemOf: ReadonlyMap<string, { readonly parent: string | null }>;
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly lineOf: ReadonlyMap<string, Line>;
  readonly lines: Pick<TreeLines, "leave" | "paste" | "takeOut">;
}

interface Page {
  readonly acts: Pick<NodeActs, "remember" | "takeBackAll">;
  readonly focusRowSoon: (id: string) => void;
  readonly issueKey: string;
  readonly setSelected: (id: string) => void;
  readonly treeNow: RefObject<AssembledTree>;
}

export interface TreePaste {
  readonly hands: {
    onKeyDownCapture(event: KeyboardEvent): void;
    onPasteCapture(event: ClipboardEvent): void;
  };
  made(key: string, stored: StoredNode): void;
  undo(id: string): void;
}

function placeIn(
  box: HTMLTextAreaElement,
  { itemOf, kindsAt, lineOf }: LinesNow,
  tree: AssembledTree
): PastePlace | undefined {
  const row = tree.rows.get(box.dataset.treeEditor ?? "");
  if (row !== undefined) {
    if (isProposalKind(row.kind)) return undefined;
    return {
      kinds: kindsAt(row.parent),
      leftKey: rowLineKey(row.id),
      place: { after: row.id, parent: row.parent },
      ...(box.value.trim() === row.text.trim() ? {} : { leaves: row.id }),
    };
  }
  const line = lineOf.get(box.closest("[data-tree-line]")?.getAttribute(ROW_ATTRIBUTE) ?? "");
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
  linesNow: RefObject<LinesNow>,
  page: RefObject<Page>,
  pastes: RefObject<Map<string, Paste>>
) {
  const asText = useRef(false);
  const onKeyDownCapture = useCallback((event: KeyboardEvent) => {
    asText.current =
      event.key.toLowerCase() === "v" && event.shiftKey && (event.ctrlKey || event.metaKey);
  }, []);
  const onPasteCapture = useCallback(
    (event: ClipboardEvent) => {
      const isText = asText.current;
      asText.current = false;
      const box = event.target;
      if (isText || !(box instanceof HTMLTextAreaElement)) return;
      const { acts, focusRowSoon, setSelected, treeNow } = page.current;
      const at = placeIn(box, linesNow.current, treeNow.current);
      if (at === undefined) return;
      const rows = pastedRows(event.clipboardData.getData("text/plain"), at.kinds);
      const [first, ...rest] = rows === undefined ? [] : linesOfPaste(rows, at.place, newLineKey);
      if (first === undefined) return;
      event.preventDefault();
      const { leaves, over, place } = at;
      const { lines } = linesNow.current;
      const pasted = [
        over?.respondsTo === undefined ? first : { ...first, respondsTo: over.respondsTo },
        ...rest,
      ];
      pastes.current.set(first.key, {
        isUndone: false,
        keys: pasted.map(({ key }) => key),
        made: [],
      });
      acts.remember({
        addresses: [],
        kind: "paste",
        paste: first.key,
        rows: [],
        ...(leaves === undefined ? {} : { leaves }),
      });
      lines.paste(pasted, over?.key);
      if (over === undefined) lines.leave(at.leftKey);
      const last = pasted.filter(({ parent }) => parent === place.parent).at(-1) ?? first;
      setSelected(last.key);
      focusRowSoon(last.key);
    },
    [linesNow, page, pastes]
  );
  return useRef({ onKeyDownCapture, onPasteCapture }).current;
}

export function useTreePaste(linesNow: RefObject<LinesNow>, page: Page): TreePaste {
  const now = useRef(page);
  now.current = page;
  const pastes = useRef(new Map<string, Paste>());
  const hands = useHands(linesNow, now, pastes);

  const made = useCallback((key: string, stored: StoredNode) => {
    const { acts, issueKey } = now.current;
    const created = { ...stored, line: key };
    const held = [...pastes.current.values()].find(({ keys }) => keys.includes(key));
    if (held?.isUndone === true) acts.takeBackAll([created]);
    else if (held !== undefined) held.made.push(created);
    else {
      acts.remember({
        addresses: [storedAddress(issueKey, stored)],
        created,
        kind: "create",
        rows: [storedRowId(stored)],
      });
    }
  }, []);

  const undo = useCallback(
    (id: string) => {
      const held = pastes.current.get(id);
      if (held === undefined || held.isUndone) return;
      held.isUndone = true;
      linesNow.current.lines.takeOut(held.keys);
      now.current.acts.takeBackAll(held.made);
    },
    [linesNow]
  );

  return useRef({ hands, made, undo }).current;
}
