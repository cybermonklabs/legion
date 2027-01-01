import {
  type KeyboardEvent as ReactKeyboardEvent,
  type RefObject,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { type AssembledTree, isRemoved, type TreeRow } from "./assemble";
import { nodeAddress, nodeOperationsRequest } from "./conversation-wire";
import { keptLinesEntry, madeRowOf, rowLineKey } from "./kept-lines";
import { ROW_ATTRIBUTE } from "./row-name";
import { withAnswered } from "./tree-answered";
import { enterCut, joinWords, mayGoUp, placeAbove, withoutRows } from "./tree-cut";
import { RETRY_MS } from "./tree-line-store";
import {
  asSaved,
  type DrawnItem,
  isAtRest,
  isLineKey,
  type Line,
  type LineKind,
  newLineKey,
  refusalWords,
  rowLine,
  rowOfLineKey,
  type StoredNode,
  storedRowId,
} from "./tree-lines";
import type { NodeActs } from "./tree-node-acts";
import { landedBefore, refusedOutright } from "./tree-refusals";
import { TREE_WORDS } from "./tree-words";
import type { LinePlace, TreeLines } from "./useTreeLines";

/** What the page lends the cuts, read when a key acts: the rows drawn in their order, where rows
 *  may stand, who may change which row, and how the page opens, leaves and selects a row. */
export interface CutPage {
  readonly items: readonly DrawnItem[];
  readonly kindsAt: (parent: string | null) => readonly LineKind[];
  readonly mayEdit: (row: TreeRow) => boolean;
  readonly mayDelete: (row: TreeRow) => boolean;
  readonly startEdit: (row: TreeRow) => void;
  readonly leaveRow: (id: string) => void;
  readonly select: (id: string) => void;
  readonly cameBack: (id: string) => void;
  readonly acts: Pick<NodeActs, "remember" | "say">;
}

/** A key as a words field or the keymap hands it on. */
export type CutKey = KeyboardEvent | ReactKeyboardEvent;

export interface WordsCut {
  /** Where the page lends what the cuts read; set on each render. */
  readonly page: { current: CutPage | undefined };
  /** Rows whose words went up into the row above: drawn no more while the server removes them. */
  readonly gone: ReadonlySet<string>;
  /** Enter or Backspace in the live row's words: true when the cut acted and took the key. */
  readonly keyDown: (event: CutKey) => boolean;
  /** A row the server made: true when it is the second half of a cut, whose one step of Undo the
   *  cut keeps, so the row takes no step of its own. */
  readonly made: (key: string) => boolean;
  /** Whether a landed edit of this line belongs to a cut, once: such an edit takes no step. */
  readonly quiet: (key: string) => boolean;
}

/** A row that gave its words to the row above and goes once that row's words are saved. `into`
 *  names the line that took them, `was` its words before; `key` is the key the removal is sent
 *  under, every time. */
interface Drop {
  readonly key: string;
  readonly row: string;
  readonly node: StoredNode;
  readonly into: string;
  readonly was: string;
  readonly sent?: true;
}

/** Whether the line that took a row's words holds them on the server: it is put away or at rest,
 *  or a save since it took them has landed and nothing more is on its way. */
function tookThem(line: Line | undefined, was: string): boolean {
  if (line === undefined || isAtRest(line)) return true;
  if (line.stored === undefined || line.failed !== undefined || line.edit !== undefined)
    return false;
  return asSaved(line).text.trim() !== was.trim();
}

/** A cut row, for its Undo: the line that kept the first half and the line of the second half,
 *  the words each took, the space the cut took out, and the words as they were. */
interface Split {
  readonly first: string;
  readonly second: string;
  readonly firstWords: string;
  readonly secondWords: string;
  readonly joint: string;
  readonly was: string;
}

/** Two joined rows, for their Undo: the line that took the words, its words before, and the kind
 *  and place of the row that went. */
interface Join {
  readonly into: string;
  readonly was: string;
  readonly kind: LineKind;
  readonly place: LinePlace;
}

function readDrops(entry: string): readonly Drop[] {
  try {
    const held: unknown = JSON.parse(window.localStorage.getItem(entry) ?? "[]");
    return Array.isArray(held) ? (held as Drop[]) : [];
  } catch {
    return [];
  }
}

function keepDrops(entry: string, drops: readonly Drop[]): void {
  try {
    if (drops.length === 0) window.localStorage.removeItem(entry);
    else window.localStorage.setItem(entry, JSON.stringify(drops));
  } catch {
    return;
  }
}

function dropRequest(issueKey: string, { node }: Drop, row: TreeRow): WriteRequest {
  if (node.kind === "comment") return deleteCommentRequest(node.id);
  const revision = row.node.revision;
  return nodeOperationsRequest(issueKey, [
    { node: nodeAddress(node), op: "delete", ...(revision === undefined ? {} : { revision }) },
  ]);
}

function caretAt(id: string, at: number): void {
  const box = document.querySelector(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"] textarea`);
  if (!(box instanceof HTMLTextAreaElement)) return;
  box.focus({ preventScroll: true });
  box.setSelectionRange(at, at);
}

/** Enter in a row's words cuts them in two at the caret; Backspace at their start gives them to the
 *  row above. Of the two writes, the one that adds words goes first and the one that takes words
 *  away waits for it, so a failure between them leaves the words twice, never nowhere: a cut's
 *  first half waits in the line store for its second half to be stored, and a row that gave its
 *  words up waits here, kept in the browser, for the row that took them to be saved. */
export function useWordsCut({
  issueKey,
  lines,
  reader,
  readAgain,
  readAt,
  treeNow,
}: {
  readonly issueKey: string;
  readonly lines: TreeLines;
  readonly reader: string;
  readonly readAgain: () => void;
  readonly readAt: number;
  readonly treeNow: RefObject<AssembledTree>;
}): WordsCut {
  const entry = `${keptLinesEntry(reader, issueKey)}:drops`;
  const [drops, setDrops] = useState<readonly Drop[]>(() => readDrops(entry));
  const [tries, setTries] = useState(0);
  const page = useRef<CutPage | undefined>(undefined);
  const now = useRef({ entry, issueKey, lines, readAgain, reader });
  now.current = { entry, issueKey, lines, readAgain, reader };
  const gone = useMemo(() => new Set(drops.map((drop) => drop.row)), [drops]);
  const goneNow = useRef(gone);
  goneNow.current = gone;
  const quietKeys = useRef(new Set<string>());
  const splits = useRef(new Map<string, Split>());
  const sending = useRef(new Set<string>());

  const held = () => now.current.lines;
  const lineOf = (key: string) => held().lines.find((line) => line.key === key);
  const changeDrops = (change: (before: readonly Drop[]) => readonly Drop[]) => {
    const { entry: name } = now.current;
    const after = change(readDrops(name));
    keepDrops(name, after);
    setDrops(after);
  };
  const rowOf = (key: string): string | undefined => {
    const stored = lineOf(key)?.stored ?? madeRowOf(now.current.reader, now.current.issueKey, key);
    return rowOfLineKey(key) ?? (stored === undefined ? undefined : storedRowId(stored));
  };

  const cuts = useRef<Omit<WordsCut, "gone" | "page"> | null>(null);
  cuts.current ??= (() => {
    const drawnTree = () =>
      withoutRows(withAnswered(treeNow.current, held().answered), goneNow.current);
    const textOf = (key: string, tree: AssembledTree): string => {
      const row = rowOf(key);
      return lineOf(key)?.text ?? (row === undefined ? "" : (tree.rows.get(row)?.text ?? ""));
    };
    const setWords = (key: string, text: string, tree: AssembledTree) => {
      const row = lineOf(key) === undefined ? rowOfLineKey(key) : undefined;
      const drawn = row === undefined ? undefined : tree.rows.get(row);
      const opened = drawn === undefined ? undefined : rowLine(drawn);
      if (opened === undefined) held().type(key, text);
      else held().write(opened, text);
    };
    const drop = (row: TreeRow, node: StoredNode, into: string, was: string) =>
      changeDrops((before) => [
        ...before,
        { into, key: crypto.randomUUID(), node, row: row.id, was },
      ]);

    const unsplit = (split: Split): boolean => {
      const at = page.current;
      const tree = drawnTree();
      const goesId = rowOf(split.second);
      const staysId = rowOf(split.first);
      const goes = goesId === undefined ? undefined : tree.rows.get(goesId);
      const stays = staysId === undefined ? undefined : tree.rows.get(staysId);
      const node = goes === undefined ? undefined : rowLine(goes)?.stored;
      if (at === undefined || goes === undefined || stays === undefined || node === undefined) {
        return false;
      }
      if (!mayGoUp(tree, goes, at.mayDelete(goes)) || !at.mayEdit(stays)) return false;
      const into = lineOf(split.first) === undefined ? rowLineKey(stays.id) : split.first;
      const firstNow = textOf(into, tree);
      const secondNow = lineOf(split.second)?.text ?? goes.text;
      const same =
        firstNow.trim() === split.firstWords.trim() &&
        secondNow.trim() === split.secondWords.trim();
      const text = same ? split.was : `${firstNow.trimEnd()}${split.joint}${secondNow.trimStart()}`;
      setWords(into, text, tree);
      if (held().live !== into) held().leave(into);
      drop(goes, node, into, firstNow);
      held().remove(split.second);
      quietKeys.current.add(into);
      at.cameBack(stays.id);
      return true;
    };

    const unjoin = (join: Join): boolean => {
      const at = page.current;
      const tree = drawnTree();
      const rowId = rowOf(join.into);
      const row = rowId === undefined ? undefined : tree.rows.get(rowId);
      const key = lineOf(join.into) === undefined ? row && rowLineKey(row.id) : join.into;
      if (at === undefined || key === undefined || (row !== undefined && !at.mayEdit(row))) {
        return false;
      }
      const words = textOf(key, tree);
      const head = join.was.trimEnd();
      const rest = words.startsWith(head) ? words.slice(head.length).trimStart() : "";
      const standing = (id: string | null) =>
        id === null || !isLineKey(id) || lineOf(id) !== undefined ? id : (rowOf(id) ?? id);
      const place = { after: standing(join.place.after), parent: standing(join.place.parent) };
      if (rest === "" || !at.kindsAt(place.parent).includes(join.kind)) return false;
      const line = lineOf(key);
      const saved = row !== undefined || line?.stored !== undefined || line?.create !== undefined;
      const back: Line = {
        ...place,
        key: newLineKey(),
        kind: join.kind,
        text: rest,
        ...(saved ? { takenFrom: key } : {}),
      };
      held().write(back, rest);
      setWords(key, head, tree);
      if (held().live !== key) held().leave(key);
      held().leave(back.key);
      quietKeys.current.add(key);
      at.cameBack(row?.id ?? key);
      return true;
    };

    const enter = (key: string, box: HTMLTextAreaElement, at: CutPage): boolean => {
      const tree = drawnTree();
      const row = rowOfLineKey(key);
      const id = row ?? key;
      const item = at.items.find((each) => each.id === id);
      if (item === undefined) return false;
      const cut = enterCut(box.value, box.selectionStart, box.selectionEnd);
      if (cut.at === "end") {
        if (cut.text === box.value) return false;
        setWords(key, cut.text, tree);
        return cut.text.trim() === "";
      }
      const kinds = at.kindsAt(item.parent);
      const kind = kinds.includes("post") ? "post" : kinds[0];
      if (kind === undefined) return true;
      if (cut.at === "start") {
        flushSync(() => {
          if (cut.text !== box.value) setWords(key, cut.text, tree);
          const above = { after: placeAbove(at.items, id), parent: item.parent };
          held().write({ ...above, key: newLineKey(), kind, text: "" }, "");
        });
        caretAt(id, 0);
        return true;
      }
      const line = lineOf(key);
      const saved = row !== undefined || line?.stored !== undefined || line?.create !== undefined;
      const next: Line = {
        after: id,
        key: newLineKey(),
        kind,
        parent: item.parent,
        text: cut.second,
        ...(saved ? { takenFrom: key } : {}),
      };
      flushSync(() => {
        held().write(next, cut.second);
        setWords(key, cut.first, tree);
        if (row === undefined) held().leave(key);
        else at.leaveRow(row);
        if (saved) held().leave(next.key);
        held().reopen(next.key);
        at.select(next.key);
      });
      caretAt(next.key, 0);
      if (!saved) return true;
      quietKeys.current.add(key);
      splits.current.set(next.key, {
        first: key,
        firstWords: cut.first,
        joint: cut.joint,
        second: next.key,
        secondWords: cut.second,
        was: box.value,
      });
      return true;
    };

    const backspace = (key: string, box: HTMLTextAreaElement, at: CutPage): boolean => {
      if (box.selectionStart !== 0 || box.selectionEnd !== 0 || box.value.trim() === "") {
        return false;
      }
      const tree = drawnTree();
      const row = rowOfLineKey(key);
      const id = row ?? key;
      const index = at.items.findIndex((each) => each.id === id);
      const item = at.items[index];
      const above = index > 0 ? at.items[index - 1] : undefined;
      if (item === undefined || above === undefined) return false;
      const line = lineOf(key);
      const goesId = row ?? (line?.stored === undefined ? undefined : storedRowId(line.stored));
      const goes = goesId === undefined ? undefined : tree.rows.get(goesId);
      if (goesId === undefined) {
        if (line === undefined || line.create !== undefined) return false;
      } else if (goes === undefined || !mayGoUp(tree, goes, at.mayDelete(goes))) return false;
      const node = goes === undefined ? undefined : (line?.stored ?? rowLine(goes)?.stored);
      if ((line?.negative ?? "").trim() !== "" || held().sending.has(key)) return false;
      if (held().lines.some((each) => each.parent === id || each.parent === goesId)) return false;
      const upper = isLineKey(above.id) ? lineOf(above.id) : undefined;
      const upperRow = upper === undefined ? tree.rows.get(above.id) : undefined;
      if (
        upper === undefined &&
        (upperRow === undefined ||
          upperRow.kind === "answer" ||
          !at.mayEdit(upperRow) ||
          rowLine(upperRow) === undefined)
      ) {
        return false;
      }
      const into = upper?.key ?? rowLineKey(above.id);
      const joined = joinWords(textOf(into, tree), box.value);
      const join: Join = {
        into,
        kind: line?.kind ?? (goes === undefined ? undefined : rowLine(goes)?.kind) ?? "post",
        place: { after: placeAbove(at.items, id), parent: item.parent },
        was: textOf(into, tree),
      };
      flushSync(() => {
        setWords(into, joined.text, tree);
        held().leave(into);
        if (goes !== undefined && node !== undefined) drop(goes, node, into, join.was);
        held().remove(key);
        if (upperRow !== undefined) at.startEdit(upperRow);
        else {
          held().reopen(into);
          at.select(into);
        }
      });
      caretAt(above.id, joined.caret);
      quietKeys.current.add(into);
      if (goes === undefined && upperRow === undefined && upper?.stored === undefined) return true;
      at.acts.remember({ addresses: [], back: () => unjoin(join), kind: "text", rows: [above.id] });
      return true;
    };

    return {
      keyDown: (event: CutKey): boolean => {
        const box = event.target;
        const key = held().live;
        const at = page.current;
        if (at === undefined || key === null || !(box instanceof HTMLTextAreaElement)) return false;
        if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return false;
        if (inputMethodKey(event)) return false;
        if (box.hasAttribute("data-tree-negative")) return false;
        const drawn = rowOfLineKey(key) ?? key;
        if (box.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE) !== drawn) return false;
        const acted =
          (event.key === "Enter" && enter(key, box, at)) ||
          (event.key === "Backspace" && backspace(key, box, at));
        if (acted) event.preventDefault();
        return acted;
      },
      made: (key: string): boolean => {
        const split = splits.current.get(key);
        if (split === undefined) return lineOf(key)?.takenFrom !== undefined;
        splits.current.delete(key);
        page.current?.acts.remember({
          addresses: [],
          back: () => unsplit(split),
          kind: "text",
          rows: [rowOf(split.first) ?? split.first],
        });
        return true;
      },
      quiet: (key: string): boolean => quietKeys.current.delete(key),
    };
  })();
  const keys = cuts.current;

  useEffect(() => {
    const heard = (event: StorageEvent) => {
      if (event.key === null || event.key === entry) setDrops(readDrops(entry));
    };
    window.addEventListener("storage", heard);
    return () => window.removeEventListener("storage", heard);
  }, [entry]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: each read, each retry and each change of a line may let a held removal go; the helpers read refs
  useEffect(() => {
    const { issueKey: issue, lines: kept } = now.current;
    const read = treeNow.current;
    const drawn = withAnswered(read, kept.answered);
    const settle = (key: string, change: (drop: Drop) => Drop | undefined) =>
      changeDrops((before) =>
        before.flatMap((each) => {
          const after = each.key === key ? change(each) : each;
          return after === undefined ? [] : [after];
        })
      );
    for (const drop of drops) {
      const standing = read.rows.get(drop.row);
      if (standing === undefined || isRemoved(standing.state)) {
        if (read.rows.size > 0) settle(drop.key, () => undefined);
        continue;
      }
      if (drop.sent === true || sending.current.has(drop.key)) continue;
      const waiting = kept.lines.find((line) => line.key === drop.into);
      const into = rowOf(drop.into);
      if (into === undefined || !drawn.rows.has(into)) continue;
      if (!tookThem(waiting, drop.was)) continue;
      sending.current.add(drop.key);
      api.send(dropRequest(issue, drop, standing), { key: drop.key, login: reader }).then(
        () => {
          sending.current.delete(drop.key);
          settle(drop.key, (before) => ({ ...before, sent: true }));
          now.current.readAgain();
        },
        (error: unknown) => {
          sending.current.delete(drop.key);
          if (landedBefore(error)) settle(drop.key, (before) => ({ ...before, sent: true }));
          else if (refusedOutright(error)) {
            settle(drop.key, () => undefined);
            page.current?.acts.say(drop.row, refusalWords(error, TREE_WORDS.notes.refused));
          } else {
            const wait = RETRY_MS[Math.min(tries, RETRY_MS.length - 1)];
            window.setTimeout(() => setTries((before) => before + 1), wait);
            return;
          }
          now.current.readAgain();
        }
      );
    }
  }, [drops, lines.lines, lines.answered, readAt, tries]);

  return useMemo(() => ({ ...keys, gone, page }), [gone, keys]);
}
