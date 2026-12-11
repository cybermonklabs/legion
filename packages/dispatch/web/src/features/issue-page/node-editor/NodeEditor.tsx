import {
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { pageFailedText } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import {
  applyLocalEdit,
  applyRemoteEdit,
  beginRecovery,
  beginSave,
  type CaretRequest,
  canEditNodeInPlace,
  closeEditor,
  completeRead,
  completeRecovery,
  completeSave,
  diffText,
  INITIAL_NODE_EDITOR_STATE,
  mapPosition,
  NODE_EDITOR_WORDS,
  type NodeEditGate,
  type NodeEditorState,
  type NodeEditorTransport,
  type NodeText,
  nodeEditorStatus,
  type OwnerMode,
  openEditor,
  refuseEntry,
  sessionOf,
  undoLocalEdit,
} from "./node-editor-state";

export interface NodeEditorProps {
  readonly nodeId: string;
  readonly ownerMode: OwnerMode;
  /** The node's scoped write path; none keeps the node read-only. Kept the same object across
   *  renders, since a new one subscribes to the node's live changes again. */
  readonly transport: NodeEditorTransport | undefined;
  readonly readOnly?: boolean;
  readonly protectedContent?: boolean;
  readonly isClosed?: boolean;
  /** Puts the focus back on the row; called as Escape closes the editor. */
  readonly onReturnToRow: () => void;
  /** The row's words as the view draws them, shown whenever the editor is not open. */
  readonly children: ReactNode;
}

/**
 * The one-node editor (R7): the node's own text, edited where its row draws it.
 *
 * A host draws it as the words of the focused row, inside that row's `[data-node-row]`. Until the
 * reader enters, it draws the row's words as the view drew them, which the reader can select and
 * copy. Enter on the row, or a press on the words that leaves no selection, reads the node
 * through the transport and opens an editable box holding that node's text alone, with the caret
 * at the end or where the press landed; nothing of a neighbouring node or of a document is
 * mounted. Each edit is saved at once against the revision the node was read at, one save out at
 * a time; the status line says Loading, Saving, Saved, or the server's reason with the words
 * kept, and a revision conflict offers the merge with the latest text. Escape returns to the row
 * before any outer Escape runs, and Ctrl+Z (Cmd+Z) undoes the reader's own last edit.
 *
 * A node stays read-only, its words as the view drew them, where `canEditNodeInPlace` refuses:
 * on a document-mode owner (D5), with no transport, for a reader who may not edit it, on a
 * protected block or on a closed issue. Entry then says why, and opens nothing.
 */
export function NodeEditor(props: NodeEditorProps): ReactNode {
  return <OneNodeEditor key={props.nodeId} {...props} />;
}

function OneNodeEditor({
  nodeId,
  ownerMode,
  transport,
  readOnly,
  protectedContent,
  isClosed,
  onReturnToRow,
  children,
}: NodeEditorProps): ReactNode {
  const gate = canEditNodeInPlace({ ownerMode, transport, readOnly, protectedContent, isClosed });
  const [state, setState] = useState<NodeEditorState>(INITIAL_NODE_EDITOR_STATE);
  const held = useRef(state);
  const mounted = useRef(true);
  const props = useRef({ gate, onReturnToRow });
  props.current = { gate, onReturnToRow };
  const root = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const box = useRef<HTMLDivElement | null>(null);
  const caretAfterWrite = useRef<number | null>(null);
  const [actions] = useState(() =>
    editorActions({ nodeId, state: held, mounted, props, box, caretAfterWrite, draw: setState })
  );

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  // Entry: Enter on the row itself, and a press on the row's words. The row is the host's, and
  // takes the focus and the press before anything inside it.
  useLayoutEffect(() => {
    const row = root.current?.closest<HTMLElement>("[data-node-row]");
    if (row === null || row === undefined) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (
        event.target !== row ||
        event.key !== "Enter" ||
        event.defaultPrevented ||
        inputMethodKey(event) ||
        event.altKey ||
        event.ctrlKey ||
        event.metaKey ||
        event.shiftKey
      ) {
        return;
      }
      event.preventDefault();
      actions.enter("end");
    };
    const onClick = (event: MouseEvent) => {
      const drawn = words.current;
      if (event.button !== 0 || event.defaultPrevented || drawn === null) return;
      const offset = pressedOffset(drawn, event);
      if (offset !== null) actions.enter(offset);
    };
    row.addEventListener("keydown", onKeyDown);
    row.addEventListener("click", onClick);
    return () => {
      row.removeEventListener("keydown", onKeyDown);
      row.removeEventListener("click", onClick);
    };
  }, [actions]);

  const editable = gate.editable;
  useLayoutEffect(() => {
    actions.gateChanged(editable);
  }, [actions, editable]);

  const holding = state.mode === "editing" || (state.mode === "reading" && state.session !== null);
  const live = gate.editable ? gate.transport : undefined;
  useEffect(() => {
    if (!holding || live?.subscribeRemote === undefined) return;
    return live.subscribeRemote(nodeId, actions.remote);
  }, [actions, holding, live, nodeId]);

  const editing = state.mode === "editing";
  const text = state.mode === "editing" ? state.session.text : null;

  // The editor opens holding the node's text as read, with the focus, and the caret where the
  // entry asked for it.
  useLayoutEffect(() => {
    const element = box.current;
    const now = held.current;
    if (!editing || element === null || now.mode !== "editing") return;
    element.textContent = now.session.text;
    element.focus({ preventScroll: true });
    placeCaret(element, now.caret === "end" ? now.session.text.length : now.caret);
  }, [editing]);

  // A change the browser did not draw itself - another client's, an undo, a line break - is
  // written into the box, with the caret kept in its place.
  useLayoutEffect(() => {
    const element = box.current;
    if (text === null || element === null) return;
    const drawn = element.textContent ?? "";
    if (drawn === text) return;
    const caret = caretAfterWrite.current ?? movedCaret(element, drawn, text);
    caretAfterWrite.current = null;
    element.textContent = text;
    if (caret !== null) placeCaret(element, caret);
  }, [text]);

  // The box holds plain text: a line break, a paste and a drop go in as text, undo is the
  // reader's own, and formatting is refused. An input method's composition is read once it
  // ends. These are the DOM's own events: React draws no `inputType`, and reads composition
  // from keys where the window has no `CompositionEvent`.
  useLayoutEffect(() => {
    const element = box.current;
    if (!editing || element === null) return;
    const onBeforeInput = (event: InputEvent) => {
      const kind = event.inputType;
      if (kind === "historyUndo") {
        event.preventDefault();
        actions.undo();
      } else if (kind === "historyRedo" || kind.startsWith("format")) {
        event.preventDefault();
      } else if (kind === "insertParagraph" || kind === "insertLineBreak") {
        event.preventDefault();
        actions.insert("\n", null);
      } else if (
        (kind === "insertFromPaste" || kind === "insertFromDrop") &&
        event.dataTransfer !== null
      ) {
        event.preventDefault();
        const ranges = typeof event.getTargetRanges === "function" ? event.getTargetRanges() : [];
        actions.insert(event.dataTransfer.getData("text/plain"), ranges[0] ?? null);
      }
    };
    element.addEventListener("beforeinput", onBeforeInput);
    element.addEventListener("compositionstart", actions.compositionStart);
    element.addEventListener("compositionend", actions.compositionEnd);
    return () => {
      element.removeEventListener("beforeinput", onBeforeInput);
      element.removeEventListener("compositionstart", actions.compositionStart);
      element.removeEventListener("compositionend", actions.compositionEnd);
    };
  }, [actions, editing]);

  const status = nodeEditorStatus(state, gate);
  const revision = sessionOf(state)?.persisted.revision;
  const escapeToRow = (event: ReactKeyboardEvent<HTMLElement>): boolean => {
    if (event.key !== "Escape" || inputMethodKey(event)) return false;
    event.preventDefault();
    event.stopPropagation();
    actions.close();
    return true;
  };

  return (
    <div
      className="min-w-0"
      data-node-edit-state={status.phase}
      data-node-editor=""
      data-node-id={nodeId}
      data-persisted-revision={revision}
      ref={root}
    >
      {editing ? (
        // biome-ignore lint/a11y/useSemanticElements: the node's text is edited where its row draws it, in an editable region of that row (`[contenteditable="true"]`), which a textarea is not.
        <div
          aria-label={NODE_EDITOR_WORDS.box}
          aria-multiline="true"
          className="max-h-[50vh] min-w-0 overflow-y-auto overscroll-contain whitespace-pre-wrap rounded-sm outline-1 outline-offset-2 outline-page-line [overflow-wrap:anywhere] focus:outline-2 focus:outline-focus"
          contentEditable
          data-node-editor-box=""
          onInput={actions.input}
          onKeyDown={(event) => {
            if (escapeToRow(event) || inputMethodKey(event)) return;
            const undo = event.key === "z" || event.key === "Z";
            if (undo && (event.ctrlKey || event.metaKey) && !event.altKey && !event.shiftKey) {
              event.preventDefault();
              actions.undo();
            }
          }}
          ref={box}
          role="textbox"
          spellCheck
          tabIndex={0}
          {...authorText}
        />
      ) : (
        <div className="min-w-0" data-node-editor-words="" ref={words}>
          {children}
        </div>
      )}
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-4">
        <p
          className={`m-0 min-w-0 ${status.failed ? pageFailedText : pageMutedText}`}
          data-node-edit-status=""
          role="status"
        >
          {status.words === "" ? null : <span {...pageChrome}>{status.words}</span>}
          {status.reason === null ? null : (
            <>
              {" "}
              <span {...authorText}>{status.reason}</span>
            </>
          )}
        </p>
        {status.merge ? (
          <button
            className={`dispatch-inline-link font-medium ${pageInkText}`}
            onClick={actions.recover}
            onKeyDown={escapeToRow}
            // The press leaves the focus in the box, where the merged words land.
            onMouseDown={(event) => event.preventDefault()}
            type="button"
            {...pageChrome}
          >
            {NODE_EDITOR_WORDS.merge}
          </button>
        ) : null}
      </div>
    </div>
  );
}

/** What the editor's handlers reach: its state as last committed, its props as last drawn, and
 *  its box. */
interface EditorPlaces {
  readonly nodeId: string;
  readonly state: RefObject<NodeEditorState>;
  readonly mounted: RefObject<boolean>;
  readonly props: RefObject<{ readonly gate: NodeEditGate; readonly onReturnToRow: () => void }>;
  readonly box: RefObject<HTMLDivElement | null>;
  /** Where the caret goes after the next write into the box, for a change the reader made. */
  readonly caretAfterWrite: RefObject<number | null>;
  readonly draw: (state: NodeEditorState) => void;
}

/**
 * The editor's handlers, made once per editor. Each reads the state as last committed, so an
 * answer that lands after later edits applies to them, and runs the read or the write the state
 * asks for: the node read on entry and on the merge, and the save each edit needs.
 */
function editorActions({
  nodeId,
  state,
  mounted,
  props,
  box,
  caretAfterWrite,
  draw,
}: EditorPlaces) {
  let reads = 0;
  /** Whether an input method is composing in the box; the box is read once it ends. */
  let composing = false;
  /** Another client's change that came while an input method composed, applied as it ends. */
  let heldRemote: NodeText | null = null;
  const commit = (next: NodeEditorState): void => {
    if (!mounted.current || next === state.current) return;
    state.current = next;
    draw(next);
  };
  const save = (): void => {
    const { gate } = props.current;
    if (!mounted.current || !gate.editable) return;
    const begun = beginSave(state.current);
    if (begun === null) return;
    commit(begun.state);
    const { write } = begun;
    gate.transport.saveNode(nodeId, write).then(
      (answer) => {
        commit(completeSave(state.current, write, answer));
        save();
      },
      (error: unknown) => commit(completeSave(state.current, write, refusedBy(error)))
    );
  };
  /** Reads the box's text after the browser changed it, as the reader's edit. */
  const input = (): void => {
    const element = box.current;
    const now = state.current;
    if (composing || element === null || now.mode !== "editing") return;
    const edit = diffText(now.session.text, element.textContent ?? "", caretOffset(element));
    if (edit === null) return;
    commit(applyLocalEdit(now, edit));
    save();
  };
  const remote = (change: NodeText): void => {
    if (composing) {
      heldRemote = change;
      return;
    }
    commit(applyRemoteEdit(state.current, change));
    save();
  };
  return {
    enter(caret: CaretRequest): void {
      const { gate } = props.current;
      const now = state.current;
      if (!mounted.current) return;
      if (!gate.editable) {
        commit(refuseEntry(now));
        return;
      }
      if (now.mode === "editing") {
        box.current?.focus({ preventScroll: true });
        return;
      }
      reads += 1;
      const read = reads;
      const next = openEditor(now, { read, caret });
      if (next === now) return;
      commit(next);
      if (next.mode !== "opening") return;
      gate.transport.readNode(nodeId).then(
        (answer) => commit(completeRead(state.current, read, answer)),
        (error: unknown) => commit(completeRead(state.current, read, refusedBy(error)))
      );
    },
    input,
    compositionStart(): void {
      composing = true;
    },
    compositionEnd(): void {
      composing = false;
      input();
      const change = heldRemote;
      heldRemote = null;
      if (change !== null) remote(change);
    },
    remote,
    /** Puts `data` in place of `range`, or of the selection, as the reader's edit. */
    insert(data: string, range: AbstractRange | null): void {
      const element = box.current;
      const now = state.current;
      if (element === null || now.mode !== "editing") return;
      const span = offsetsIn(element, range ?? selectedRange(element));
      if (span === null) return;
      const next = applyLocalEdit(now, { ...span, insert: data });
      if (next === now) return;
      caretAfterWrite.current = span.from + data.length;
      commit(next);
      save();
    },
    undo(): void {
      const now = state.current;
      const next = undoLocalEdit(now);
      if (now.mode !== "editing" || next.mode !== "editing") return;
      const change = diffText(now.session.text, next.session.text);
      if (change === null) return;
      caretAfterWrite.current = change.from + change.insert.length;
      commit(next);
      save();
    },
    close(): void {
      commit(closeEditor(state.current));
      props.current.onReturnToRow();
    },
    recover(): void {
      const { gate } = props.current;
      const now = state.current;
      const next = beginRecovery(now);
      if (!gate.editable || next === now) return;
      commit(next);
      gate.transport.readNode(nodeId).then(
        (answer) => {
          commit(completeRecovery(state.current, answer));
          save();
        },
        (error: unknown) => commit(completeRecovery(state.current, refusedBy(error)))
      );
    },
    /** A node that turns read-only closes its editor; one that turns editable saves what waits. */
    gateChanged(editable: boolean): void {
      const now = state.current;
      if (editable) {
        save();
        return;
      }
      if (now.mode !== "editing" && now.mode !== "opening") return;
      const element = box.current;
      const focused = element?.contains(element.ownerDocument.activeElement);
      commit(closeEditor(now));
      if (focused) props.current.onReturnToRow();
    },
  };
}

/** A read or a save whose promise rejected, read as the server's refusal. */
function refusedBy(error: unknown): { readonly kind: "refused"; readonly reason: string } {
  return { kind: "refused", reason: error instanceof Error ? error.message : String(error) };
}

/** The offset of the point (`node`, `offset`) in `element`'s text. */
function textOffset(element: HTMLElement, node: Node, offset: number): number {
  const range = element.ownerDocument.createRange();
  range.setStart(element, 0);
  range.setEnd(node, offset);
  return range.toString().length;
}

/** The caret's offset in `element`'s text, or undefined where the selection is not in it. */
function caretOffset(element: HTMLElement): number | undefined {
  const selection = element.ownerDocument.getSelection();
  const node = selection?.focusNode;
  if (selection === null || node === null || node === undefined || !element.contains(node)) {
    return undefined;
  }
  return textOffset(element, node, selection.focusOffset);
}

function selectedRange(element: HTMLElement): AbstractRange | null {
  const selection = element.ownerDocument.getSelection();
  return selection === null || selection.rangeCount === 0 ? null : selection.getRangeAt(0);
}

/** `range` as offsets in `element`'s text, or null where it does not lie in it. */
function offsetsIn(
  element: HTMLElement,
  range: AbstractRange | null
): { readonly from: number; readonly to: number } | null {
  if (
    range === null ||
    !element.contains(range.startContainer) ||
    !element.contains(range.endContainer)
  ) {
    return null;
  }
  return {
    from: textOffset(element, range.startContainer, range.startOffset),
    to: textOffset(element, range.endContainer, range.endOffset),
  };
}

/** Puts the caret at `offset` in the box's text, which the editor keeps as one text node. */
function placeCaret(element: HTMLElement, offset: number): void {
  const selection = element.ownerDocument.getSelection();
  if (selection === null) return;
  const node = element.firstChild;
  if (node === null) selection.collapse(element, 0);
  else selection.collapse(node, Math.min(offset, node.textContent?.length ?? 0));
}

/** The caret in `element`, moved from `drawn` to `text`, or null where the selection is not in
 *  the box. Text inserted at the caret goes after it. */
function movedCaret(element: HTMLElement, drawn: string, text: string): number | null {
  const caret = caretOffset(element);
  const change = diffText(drawn, text);
  if (caret === undefined || change === null) return null;
  return mapPosition(caret, change, -1);
}

/** What a press on the row's words opens instead of the editor: their links and controls. */
const WORD_CONTROLS =
  'a[href], button, input, select, textarea, summary, label, [role="button"], [role="link"]';

/**
 * Where a press landed in the drawn words, as an offset in their text, or null for a press that
 * opens no editor: one on a link or a control among the words, one that selected words (for a
 * copy or a comment), and one outside the words. The point comes from the press's coordinates,
 * which hold where the words were drawn anew as the press focused the row; where the browser
 * cannot say what lies at a point, it comes from the caret the press left.
 */
function pressedOffset(drawn: HTMLElement, event: MouseEvent): number | null {
  const control = event.target instanceof Element ? event.target.closest(WORD_CONTROLS) : null;
  if (control !== null && drawn.contains(control)) return null;
  const owner = drawn.ownerDocument;
  const selection = owner.getSelection();
  if (selection !== null && !selection.isCollapsed) return null;
  let point: { readonly node: Node; readonly offset: number } | null = null;
  if (typeof owner.caretPositionFromPoint === "function") {
    const position = owner.caretPositionFromPoint(event.clientX, event.clientY);
    if (position !== null) point = { node: position.offsetNode, offset: position.offset };
  } else if (typeof owner.caretRangeFromPoint === "function") {
    const range = owner.caretRangeFromPoint(event.clientX, event.clientY);
    if (range !== null) point = { node: range.startContainer, offset: range.startOffset };
  }
  if (point === null && selection?.focusNode != null) {
    point = { node: selection.focusNode, offset: selection.focusOffset };
  }
  if (point === null || !drawn.contains(point.node)) return null;
  return textOffset(drawn, point.node, point.offset);
}
