import type { IssueAskRow } from "@legion/contracts";
import { type RefObject, useCallback, useEffect, useRef } from "react";
import type { AssembledTree } from "./assemble";
import { rowLineKey } from "./kept-lines";
import { linesOfPaste, type PastedAsk, type PastedRow, pastedRows } from "./paste-rows";
import { ROW_ATTRIBUTE } from "./row-name";
import type { MadeRow } from "./take-back";
import type { LinePlace } from "./tree-line-store";
import {
  holdsNoWords,
  type Line,
  type LineKind,
  newLineKey,
  rowOfLineKey,
  type StoredNode,
  storedRowId,
} from "./tree-lines";
import type { NodeActs } from "./tree-node-acts";
import type { TreeLines } from "./useTreeLines";

interface Paste {
  readonly keys: readonly string[];
  readonly made: MadeRow[];
}

interface Pastes {
  readonly madeFrom: Map<string, string>;
  readonly of: Map<string, Paste>;
  readonly written: Set<string>;
}

interface PastePlace {
  readonly kinds: readonly LineKind[];
  readonly leaves?: string;
  readonly leftKey: string;
  readonly over?: Line;
  readonly place: LinePlace;
}

type Made = (key: string, stored: StoredNode) => void;

export interface PasteSteps {
  add(keys: readonly string[], leaves: string | undefined): void;
  madeOr(other: Made): Made;
}

interface Page {
  readonly asks: readonly IssueAskRow[] | undefined;
  readonly focusRowSoon: (id: string) => void;
  readonly itemOf: ReadonlyMap<string, { readonly parent: string | null }>;
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly lines: Pick<TreeLines, "leave" | "paste" | "store">;
  readonly list: HTMLElement | null;
  readonly setSelected: (id: string) => void;
  readonly steps: PasteSteps;
  readonly treeNow: RefObject<AssembledTree>;
}

function writtenOn(pastes: Pastes, lines: readonly Line[]): void {
  for (const { key, pasted, typed } of lines) {
    if (pasted === undefined && pastes.of.has(key)) pastes.written.add(key);
    const row = typed === undefined ? undefined : rowOfLineKey(key);
    const made = row === undefined ? undefined : pastes.madeFrom.get(row);
    if (made !== undefined) pastes.written.add(made);
  }
}

export function usePasteSteps(page: {
  readonly acts: Pick<NodeActs, "remember" | "takeBackAll">;
  readonly lines: Pick<TreeLines, "store" | "takeOut">;
}): PasteSteps {
  const now = useRef(page);
  now.current = page;
  const pastes = useRef<Pastes>({ madeFrom: new Map(), of: new Map(), written: new Set() }).current;
  const { store } = page.lines;
  useEffect(
    () => store.subscribe(() => writtenOn(pastes, store.snapshot().lines)),
    [pastes, store]
  );
  return useRef<PasteSteps>({
    add: (keys, leaves) => {
      const paste: Paste = { keys, made: [] };
      for (const key of keys) pastes.of.set(key, paste);
      now.current.acts.remember({
        addresses: [],
        back: () => {
          const { acts, lines } = now.current;
          writtenOn(pastes, lines.store.snapshot().lines);
          lines.takeOut(paste.keys);
          acts.takeBackAll(paste.made.filter(({ line }) => !pastes.written.has(line)));
          return true;
        },
        kind: "paste",
        rows: [],
        ...(leaves === undefined ? {} : { leaves }),
      });
    },
    madeOr: (other) => (key, stored) => {
      const { acts, lines } = now.current;
      const made = { ...stored, line: key };
      const shown = lines.store.snapshot().lines;
      if (shown.some((each) => each.key === key && each.undone === true)) {
        acts.takeBackAll([made]);
        return;
      }
      writtenOn(pastes, shown);
      const paste = pastes.of.get(key);
      if (paste === undefined || pastes.written.has(key)) {
        other(key, stored);
        return;
      }
      paste.made.push(made);
      pastes.madeFrom.set(storedRowId(stored), key);
    },
  }).current;
}

function placeIn(
  box: HTMLTextAreaElement,
  { itemOf, kindsAt, lines, treeNow }: Page
): PastePlace | undefined {
  const row = treeNow.current.rows.get(box.dataset.treeEditor ?? "");
  const key = box.closest("[data-tree-line]")?.getAttribute(ROW_ATTRIBUTE);
  const line = lines.store.snapshot().lines.find((each) => each.key === key);
  if ((row?.kind ?? line?.kind) !== "post") return undefined;
  if (row !== undefined) {
    return {
      kinds: kindsAt(row.parent),
      leftKey: rowLineKey(row.id),
      place: { after: row.id, parent: row.parent },
      ...(box.value.trim() === row.text.trim() ? {} : { leaves: row.id }),
    };
  }
  if (line === undefined) return undefined;
  const isBlank = holdsNoWords(line) && line.stored === undefined && line.create === undefined;
  return {
    kinds: kindsAt(itemOf.get(line.key)?.parent ?? null),
    leftKey: line.key,
    place: { after: isBlank ? line.after : line.key, parent: line.parent },
    ...(isBlank ? { over: line } : { leaves: line.key }),
  };
}

function answerIn(asks: Page["asks"], { answeredAt, answeredBy, id }: PastedAsk) {
  const answer = asks?.find(
    (ask) =>
      ask.block_id === id &&
      ask.answer?.user === answeredBy &&
      Date.parse(ask.answer?.at ?? "") === Date.parse(answeredAt ?? "")
  )?.answer;
  const words = [(answer?.selected ?? []).join(", "), answer?.text ?? ""];
  return words.filter((each) => each !== "").join("\n\n") || undefined;
}

export function useTreeLinePaste(page: Page): void {
  const now = useRef(page);
  now.current = page;
  const { list } = page;
  const asText = useRef(false);
  const onKeyDown = useCallback((event: KeyboardEvent) => {
    asText.current =
      event.key.toLowerCase() === "v" && event.shiftKey && (event.ctrlKey || event.metaKey);
  }, []);
  const onPaste = useCallback((event: ClipboardEvent) => {
    const isText = asText.current;
    asText.current = false;
    const box = event.target;
    if (isText || !(box instanceof HTMLTextAreaElement)) return;
    const at = placeIn(box, now.current);
    if (at === undefined) return;
    const { asks, focusRowSoon, lines, setSelected, steps } = now.current;
    const rows = pastedRows(event.clipboardData?.getData("text/plain") ?? "", at.kinds, (ask) =>
      answerIn(asks, ask)
    );
    if (rows === undefined) return;
    const { leaves, over, place } = at;
    const words = over?.text.trim() ?? "";
    const kept: PastedRow[] = words === "" ? [] : [{ children: [], kind: "post", text: words }];
    const [first, ...rest] = linesOfPaste([...kept, ...rows], place, newLineKey);
    if (first === undefined) return;
    event.preventDefault();
    const pasted = [
      over?.respondsTo === undefined ? first : { ...first, respondsTo: over.respondsTo },
      ...rest,
    ];
    steps.add(
      pasted.slice(kept.length).map(({ key }) => key),
      kept.length === 0 ? leaves : first.key
    );
    lines.paste(pasted, over?.key);
    if (over === undefined) lines.leave(at.leftKey);
    const last = pasted.filter(({ parent }) => parent === place.parent).at(-1) ?? first;
    setSelected(last.key);
    focusRowSoon(last.key);
  }, []);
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
