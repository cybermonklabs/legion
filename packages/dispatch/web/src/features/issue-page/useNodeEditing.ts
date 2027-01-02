import type { Artifact, DisplayTree } from "@legion/contracts";
import type { EditorView } from "@legion/proof-editor";
import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { abortOnReaderAct } from "../../components/reader-acts";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { focusOnDocument } from "../../lib/roving";
import type { DocumentAdmissions } from "./document-admission";
import { documentOfNode, type NodeDocument } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import {
  caretInBlock,
  caretOutOfBlock,
  confineKey,
  drawsBlock,
  EDITOR_BOX_ATTRIBUTE,
  type EditsHold,
  holdEditorAtBlock,
  holdEditsToBlock,
  loadEditsHold,
  selectionIntoBlock,
  tabStopsFrom,
} from "./node-caret";
import { KEY_REPORTS } from "./page-structure";
import { trackPress } from "./press-focus";
import { rowSelectorOf } from "./tree-focus";

export interface RowEditor {
  readonly view: EditorView;
}

export interface RowEditorHandlers {
  readonly constructed: (editor: RowEditor) => void;
  readonly handle: (editor: RowEditor | undefined) => void;
}

export type OnEditing = (artifactId: string | undefined, handlers?: RowEditorHandlers) => void;

export interface EditedRow {
  readonly artifactId: string;
  readonly blockId: string;
  readonly row: string;
}

export interface NodeEditing {
  readonly editing: EditedRow | undefined;
  readonly edit: (row: string, node: TreeNode) => void;
  readonly stopEditing: () => void;
}

export function nodeEditable(
  place: NodeDocument | undefined,
  isClosed: boolean,
  admissions: DocumentAdmissions
): boolean {
  return !isClosed && place !== undefined && admissions.get(place.artifact.id) !== true;
}

export function useNodeEditing({
  artifacts,
  container,
  onEditing,
  onOwnEdit,
  onReport,
}: {
  artifacts: ReadonlyMap<string, Artifact>;
  container: RefObject<HTMLElement | null>;
  onEditing: OnEditing;
  onOwnEdit: (row: string, block: DisplayTree) => void;
  onReport: (report: string) => void;
}): NodeEditing {
  const [editing, setEditing] = useState<EditedRow | undefined>(undefined);
  const leaving = useRef<string | undefined>(undefined);

  const edit = useCallback(
    (row: string, node: TreeNode) => {
      const place = documentOfNode(node.id, artifacts);
      if (place === undefined) {
        onReport(KEY_REPORTS.no_text);
        return;
      }
      if (editing?.row === row && hold.current !== "on") return;
      setEditing({ artifactId: place.artifact.id, blockId: place.blockId, row });
    },
    [artifacts, editing, onReport]
  );
  const stopEditing = useCallback(() => {
    setEditing((held) => {
      if (held !== undefined) leaving.current = held.row;
      return undefined;
    });
  }, []);

  const editingArtifact = editing?.artifactId;
  const editingBlock = editing?.blockId;
  const editingRow = editing?.row;

  const heldBlock = useRef<string | undefined>(undefined);
  heldBlock.current = editingBlock;
  const load = useRef<{ failed: boolean; readonly hold: Promise<EditsHold> } | undefined>(
    undefined
  );
  const hold = useRef<"awaited" | "loading" | "on">("awaited");
  const holdChanged = useRef<(() => void) | undefined>(undefined);
  const letGo = useRef<(() => void) | undefined>(undefined);
  const editorView = useRef<EditorView | undefined>(undefined);
  const ownEdit = useRef({ onOwnEdit, row: editingRow });
  ownEdit.current = { onOwnEdit, row: editingRow };
  const handlers = useMemo<RowEditorHandlers>(() => {
    const take = (editor: RowEditor | undefined) => {
      letGo.current?.();
      letGo.current = undefined;
      hold.current = "awaited";
      editorView.current = editor?.view;
      const editsHold = load.current?.hold;
      if (editor === undefined || editsHold === undefined) return;
      hold.current = "loading";
      letGo.current = holdEditsToBlock(
        editor.view,
        () => heldBlock.current,
        editsHold,
        () => {
          hold.current = "on";
          holdChanged.current?.();
        },
        (block) => {
          const { onOwnEdit: heard, row } = ownEdit.current;
          if (row !== undefined) heard(row, block);
        }
      );
    };
    return {
      constructed: take,
      handle: (editor) => {
        if (
          editor !== undefined &&
          editor.view === editorView.current &&
          letGo.current !== undefined
        ) {
          return;
        }
        take(editor);
      },
    };
  }, []);
  const report = useRef(onReport);
  report.current = onReport;

  useLayoutEffect(() => {
    if (editingArtifact !== undefined) {
      const asked = { failed: false, hold: loadEditsHold() };
      load.current = asked;
      asked.hold.catch(() => {
        asked.failed = true;
        holdChanged.current?.();
      });
    }
    onEditing(editingArtifact, handlers);
    return () => onEditing(undefined);
  }, [editingArtifact, handlers, onEditing]);

  useEffect(
    () => () => {
      letGo.current?.();
      letGo.current = undefined;
    },
    []
  );

  useEffect(() => {
    const box = container.current;
    if (editing === undefined || box === null) return;
    const { blockId, row: rowKey } = editing;
    const rowSelector = rowSelectorOf(rowKey);
    let settled: (() => void) | undefined;
    const looking = new AbortController();
    const press = trackPress({ onEnd: () => changed(), signal: looking.signal });
    let pressedOn: Node | null | undefined;
    const pressed = (event: Event) => {
      pressedOn = event.target instanceof Node ? event.target : null;
      press.start();
    };
    const lookOptions = { capture: true, signal: looking.signal };
    window.addEventListener("pointerdown", pressed, lookOptions);
    window.addEventListener("mousedown", pressed, lookOptions);
    window.addEventListener(
      "keydown",
      () => {
        if (!press.pressing) pressedOn = undefined;
      },
      lookOptions
    );
    let look: number | undefined;
    const lookSoon = () => {
      if (press.pressing) return;
      window.clearTimeout(look);
      look = window.setTimeout(() => {
        if (!press.pressing) changed();
      }, 0);
    };
    const movedOff = (event: FocusEvent) => {
      const row = box.querySelector(rowSelector);
      if (row !== null && event.target instanceof Node && row.contains(event.target)) lookSoon();
    };
    box.addEventListener("focusout", movedOff, lookOptions);
    const acts = abortOnReaderAct(() => {
      if (settled !== undefined) watch.disconnect();
      else lookSoon();
    });
    const confining = new AbortController();
    const confine = () => {
      if (!acts.signal.aborted) return;
      const row = box.querySelector<HTMLElement>(rowSelector);
      if (row !== null) selectionIntoBlock(row, blockId);
    };
    const cameBack = (event: FocusEvent) => {
      const view = editorView.current;
      if (
        hold.current === "on" &&
        view !== undefined &&
        event.target === view.dom &&
        view.hasFocus()
      ) {
        view.focus();
      }
    };
    let over = false;
    let putOff = false;
    let unhanded = false;
    let handing: number | undefined;
    const endUnplaced = (row: HTMLElement, rowsFocus: boolean, movedOn: boolean): boolean => {
      if (press.pressing) return false;
      over = true;
      if (movedOn) {
        setEditing(undefined);
        return true;
      }
      if (rowsFocus) row.focus();
      if (rowsFocus || box.contains(document.activeElement)) {
        report.current(KEY_REPORTS.editor_closed);
      }
      if (putOff && !rowsFocus) setEditing(undefined);
      else stopEditing();
      return true;
    };
    const place = (): boolean => {
      const row = box.querySelector<HTMLElement>(rowSelector);
      if (over) return true;
      if (row === null) return false;
      if (settled !== undefined) {
        if (hold.current === "on" && (focusOnDocument() || caretOutOfBlock(row, blockId))) {
          caretInBlock(row, blockId);
        }
        return acts.signal.aborted;
      }
      const rowsFocus = holdsRowsFocus(row);
      const offRow = acts.signal.aborted && !rowsFocus;
      if (!putOff && offRow && pressedOn !== undefined && !box.contains(pressedOn)) {
        if (press.pressing) return false;
        putOff = true;
        box.addEventListener("focusin", lookSoon, lookOptions);
      }
      if (hold.current === "awaited" && handing === undefined && drawsBlock(row, blockId)) {
        handing = window.setTimeout(() => {
          const now = box.querySelector<HTMLElement>(rowSelector);
          unhanded = hold.current === "awaited" && now !== null && drawsBlock(now, blockId);
          if (unhanded) changed();
          else handing = undefined;
        }, 0);
      }
      const unheld = load.current?.failed === true || (unhanded && hold.current === "awaited");
      if (putOff) {
        if (unheld) {
          return endUnplaced(
            row,
            rowsFocus,
            pressedOn !== undefined && pressEndsEditing(box, row, pressedOn)
          );
        }
        if (rowsFocus && (pressedOn === undefined || !pressEndsEditing(box, row, pressedOn))) {
          setEditing((held) => (held === editing ? { ...held } : held));
        }
        return hold.current === "on";
      }
      if (offRow || unheld) return endUnplaced(row, rowsFocus, offRow);
      if (hold.current !== "on" || !caretInBlock(row, blockId)) return false;
      settled = holdEditorAtBlock(row, blockId);
      window.clearTimeout(look);
      looking.abort();
      document.addEventListener("selectionchange", changed, { signal: acts.signal });
      document.addEventListener("selectionchange", confine, { signal: confining.signal });
      box.addEventListener("focusin", cameBack, { capture: true, signal: confining.signal });
      return acts.signal.aborted;
    };
    const changed = () => {
      if (place()) watch.disconnect();
    };
    holdChanged.current = () => {
      if (settled === undefined || !acts.signal.aborted) changed();
    };
    const watch = new MutationObserver(changed);
    const frame = requestAnimationFrame(() => {
      if (place()) return;
      watch.observe(box, {
        attributeFilter: ["contenteditable"],
        attributes: true,
        childList: true,
        subtree: true,
      });
    });
    return () => {
      holdChanged.current = undefined;
      cancelAnimationFrame(frame);
      window.clearTimeout(handing);
      window.clearTimeout(look);
      looking.abort();
      acts.abort();
      confining.abort();
      watch.disconnect();
      settled?.();
    };
  }, [container, editing, stopEditing]);

  useEffect(() => {
    const box = container.current;
    if (editingRow === undefined || box === null) return;
    const rowSelector = rowSelectorOf(editingRow);
    const listening = new AbortController();
    box.addEventListener(
      "keydown",
      (event) => {
        const row = box.querySelector<HTMLElement>(rowSelector);
        if (row === null) return;
        confineKey(row, hold.current === "on" ? editingBlock : undefined, event);
      },
      { capture: true, signal: listening.signal }
    );
    box.addEventListener(
      "keydown",
      (event) => {
        if (
          event.key !== "Tab" ||
          event.defaultPrevented ||
          event.altKey ||
          event.ctrlKey ||
          event.metaKey ||
          inputMethodKey(event) ||
          hold.current !== "on" ||
          !(event.target instanceof Element)
        ) {
          return;
        }
        const row = box.querySelector<HTMLElement>(rowSelector);
        const stops =
          row === null ? null : tabStopsFrom(row, editingBlock, event.target, event.shiftKey);
        if (row === null || stops === null) return;
        event.preventDefault();
        const to = stops.find((stop) => {
          stop.focus();
          return document.activeElement === stop;
        });
        if (to === undefined) (document.activeElement as HTMLElement | null)?.blur();
        else if (inEditorBox(row, to)) return;
        if (to === row) stopEditing();
        else setEditing(undefined);
      },
      { signal: listening.signal }
    );
    return () => listening.abort();
  }, [container, editingBlock, editingRow, stopEditing]);

  useEffect(() => {
    const box = container.current;
    if (editingRow === undefined || box === null) return;
    const rowSelector = rowSelectorOf(editingRow);
    const listening = new AbortController();
    let ends = false;
    const press = trackPress({
      onEnd: () => {
        if (!ends) return;
        const row = box.querySelector<HTMLElement>(rowSelector);
        if (row === null || !inEditorBox(row, document.activeElement)) setEditing(undefined);
      },
      signal: listening.signal,
    });
    window.addEventListener(
      "mousedown",
      (event) => {
        const on = event.target instanceof Node ? event.target : null;
        ends = pressEndsEditing(box, box.querySelector<HTMLElement>(rowSelector), on);
        press.start();
      },
      { capture: true, signal: listening.signal }
    );
    box.addEventListener(
      "focusin",
      (event) => {
        const to = event.target;
        if (!(to instanceof Element)) return;
        const entered = to.closest('[role="treeitem"]');
        if (entered === null) return;
        const row = box.querySelector<HTMLElement>(rowSelector);
        if (entered === row || (row !== null && inEditorBox(row, to))) return;
        if (press.pressing) ends = true;
        else setEditing(undefined);
      },
      { signal: listening.signal }
    );
    return () => listening.abort();
  }, [container, editingRow]);

  useEffect(() => {
    const box = container.current;
    if (editingRow === undefined || box === null) return;
    const leave = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event) || event.defaultPrevented) return;
      const row = box.querySelector<HTMLElement>(rowSelectorOf(editingRow));
      if (row === null || !(event.target instanceof Node) || !row.contains(event.target)) return;
      event.preventDefault();
      (document.activeElement as HTMLElement | null)?.blur();
      row.focus();
      stopEditing();
    };
    box.addEventListener("keydown", leave, true);
    return () => box.removeEventListener("keydown", leave, true);
  }, [container, editingRow, stopEditing]);

  useEffect(() => {
    const left = leaving.current;
    if (editingRow !== undefined || left === undefined) return;
    leaving.current = undefined;
    const acted = abortOnReaderAct();
    const frame = requestAnimationFrame(() => {
      if (acted.signal.aborted || !focusOnDocument()) return;
      container.current?.querySelector<HTMLElement>(rowSelectorOf(left))?.focus();
    });
    return () => {
      cancelAnimationFrame(frame);
      acted.abort();
    };
  }, [container, editingRow]);

  return { edit, editing, stopEditing };
}

function inEditorBox(row: HTMLElement, node: Node | null): boolean {
  return row.querySelector(`[${EDITOR_BOX_ATTRIBUTE}]`)?.contains(node) === true;
}

function pressEndsEditing(box: HTMLElement, row: HTMLElement | null, on: Node | null): boolean {
  return box.contains(on) && (row === null || !inEditorBox(row, on));
}

function holdsRowsFocus(row: HTMLElement): boolean {
  const active = document.activeElement;
  if (active === row) return true;
  return inEditorBox(row, active);
}
