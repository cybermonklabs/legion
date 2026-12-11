import type { ProofEditorConstruction } from "@legion/proof-editor";
import {
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { pageFailedText } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { nodeEditorSession } from "./node-editor-session";
import {
  type CaretRequest,
  canEditNodeInPlace,
  hasDraft,
  NODE_EDITOR_WORDS,
  type NodeEditorTransport,
  nodeEditorStatus,
  type OwnerMode,
  sessionOf,
} from "./node-editor-state";
import type { RichNodeEditor } from "./rich-node-editor";

export interface NodeEditorProps {
  readonly nodeId: string;
  readonly ownerMode: OwnerMode;
  /** Stable, host-owned native transport. Without it a node remains read-only (D5). */
  readonly transport: NodeEditorTransport | undefined;
  readonly readOnly?: boolean;
  readonly protectedContent?: boolean;
  readonly isClosed?: boolean;
  readonly onReturnToRow: () => void;
  readonly children: ReactNode;
}

/** Only this node is given to Proof. The drawn words keep their layout box while its real
 * ProseMirror view edits in that box, with native internal scrolling. The status slot is
 * reserved in every state, including reading, so entry and acknowledgments move no neighbour.
 * The host still owns native routes, authorization, and refresh of the acknowledged row. */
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
  const store = useMemo(() => nodeEditorSession(nodeId, transport), [nodeId, transport]);
  const state = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot);
  const session = sessionOf(state);
  const holding = session !== null;
  const keepingView = holding && state.mode !== "open-refused";
  const editing = state.mode === "editing" && gate.editable;
  const root = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const host = useRef<HTMLDivElement | null>(null);
  const editor = useRef<RichNodeEditor | null>(null);
  const current = useRef({ gate, onReturnToRow });
  current.current = { gate, onReturnToRow };
  const drawing = useRef(children);
  if (!holding) drawing.current = children;
  const [ready, setReady] = useState(false);

  const returnToRow = (): void => {
    store.close();
    current.current.onReturnToRow();
  };
  const handlers = useRef({ returnToRow });
  handlers.current = { returnToRow };

  useLayoutEffect(() => {
    const focused = editor.current?.view.hasFocus() ?? false;
    store.setEditable(gate.editable);
    if (!gate.editable && focused) current.current.onReturnToRow();
  }, [gate.editable, store]);

  useLayoutEffect(() => {
    const row = root.current?.closest<HTMLElement>("[data-node-row]");
    if (row === null || row === undefined) return;
    const enter = (caret: CaretRequest): void => {
      if (!current.current.gate.editable) store.refuseEntry();
      else store.enter(caret);
    };
    const onKeyDown = (event: KeyboardEvent): void => {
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
      enter("end");
    };
    const onClick = (event: MouseEvent): void => {
      const drawn = words.current;
      if (event.button !== 0 || event.defaultPrevented || drawn === null) return;
      const offset = pressedOffset(drawn, event);
      if (offset !== null) enter(offset);
    };
    row.addEventListener("keydown", onKeyDown);
    row.addEventListener("click", onClick);
    return () => {
      row.removeEventListener("keydown", onKeyDown);
      row.removeEventListener("click", onClick);
    };
  }, [store]);

  const liveTransport = gate.editable ? gate.transport : undefined;
  useEffect(() => {
    if (!holding) return;
    return liveTransport?.subscribeRemote?.(nodeId, store.remote);
  }, [holding, liveTransport, nodeId, store]);

  useEffect(() => {
    const element = host.current;
    const kept = sessionOf(store.getSnapshot());
    if (!keepingView || element === null || kept === null) return;
    let live = true;
    let construction: ProofEditorConstruction | undefined;
    let mounted: RichNodeEditor | undefined;
    setReady(false);
    const build = async (): Promise<void> => {
      const [{ createRichNodeEditor }] = await Promise.all([
        import("./rich-node-editor"),
        import("@legion/proof-editor/style.css"),
      ]);
      if (!live) return;
      const built = await createRichNodeEditor(element, {
        content: kept.content,
        draft: kept.document,
        onChange: store.change,
        onConstructed(next) {
          construction = next;
          if (!live) void next.destroy();
        },
        onKeyDown(event) {
          if (inputMethodKey(event)) return false;
          if (
            event.key === "Escape" ||
            (event.key === "Enter" && (event.ctrlKey || event.metaKey) && !event.altKey)
          ) {
            event.preventDefault();
            event.stopPropagation();
            store.save();
            handlers.current.returnToRow();
            return true;
          }
          return false;
        },
        onCompositionEnd: store.save,
        onBlur(event) {
          store.save();
          if (event.relatedTarget instanceof Node && !root.current?.contains(event.relatedTarget)) {
            store.close();
          }
        },
      });
      if (!live) {
        await built.destroy();
        return;
      }
      mounted = built;
      editor.current = built;
      store.attach(built);
      setReady(true);
    };
    void build().catch((error: unknown) => {
      if (live) store.failEditor(error);
    });
    return () => {
      live = false;
      editor.current = null;
      if (mounted !== undefined) {
        store.detach(mounted);
        void mounted.destroy();
      } else {
        void construction?.destroy();
      }
    };
  }, [keepingView, store]);

  useLayoutEffect(() => {
    const mounted = editor.current;
    if (!ready || mounted === null) return;
    mounted.setEditable(editing);
    const now = store.getSnapshot();
    if (editing && now.mode === "editing") mounted.focus(now.caret);
  }, [editing, ready, store]);

  // A component can go away while its native write is still pending. Its session, not its
  // React lifetime, receives that answer. Returning to this host/node resumes the kept draft.
  useEffect(
    () => () => {
      store.close();
    },
    [store]
  );

  const status = nodeEditorStatus(state, gate);
  const failed = status.failed;
  const retry =
    gate.editable &&
    (session?.phase === "save-refused" || session?.phase === "revision-conflict");
  const draft = hasDraft(session);
  const escapeToRow = (event: ReactKeyboardEvent<HTMLButtonElement>): void => {
    if (event.key !== "Escape" || inputMethodKey(event)) return;
    event.preventDefault();
    event.stopPropagation();
    returnToRow();
  };
  const actionClass = `dispatch-inline-link shrink-0 font-medium ${pageInkText}`;

  return (
    <div
      className="min-w-0"
      data-node-edit-state={status.phase}
      data-node-editor=""
      data-node-id={nodeId}
      data-persisted-revision={session?.persisted.revision}
      ref={root}
    >
      <div className="relative min-h-6 min-w-0" data-node-editor-content="">
        <div
          aria-hidden={editing && ready ? true : undefined}
          className={editing && ready ? "invisible min-w-0" : "min-w-0"}
          data-node-editor-words=""
          inert={editing && ready}
          ref={words}
        >
          {drawing.current}
        </div>
        {holding ? (
          <div
            className="absolute inset-0 min-w-0 outline-1 outline-offset-2 outline-page-line"
            data-node-editor-host=""
            hidden={!editing || !ready}
            ref={host}
            style={{ background: "transparent", color: "inherit", font: "inherit" }}
            {...authorText}
          />
        ) : null}
      </div>
      <div
        aria-live="polite"
        className={`flex h-5 min-h-5 min-w-0 items-baseline gap-x-2 overflow-x-auto overflow-y-hidden whitespace-nowrap text-xs leading-5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden ${failed ? pageFailedText : pageMutedText}`}
        data-node-edit-status=""
        data-node-status=""
        role="status"
      >
        <span data-node-editor-message="">
          <span {...pageChrome}>
            {editing && !ready && status.words === "" ? NODE_EDITOR_WORDS.loading : status.words}
          </span>
          {status.reason === null ? null : (
            <>
              {" "}
              <span {...authorText}>{status.reason}</span>
            </>
          )}
        </span>
        {retry ? (
          <button
            className={actionClass}
            disabled={session?.pending !== null}
            onClick={store.retry}
            onKeyDown={escapeToRow}
            type="button"
            {...pageChrome}
          >
            {NODE_EDITOR_WORDS.retry}
          </button>
        ) : null}
        {gate.editable && session?.phase === "revision-conflict" ? (
          <button
            className={actionClass}
            disabled={session.pending !== null}
            onClick={store.recover}
            onKeyDown={escapeToRow}
            type="button"
            {...pageChrome}
          >
            {NODE_EDITOR_WORDS.merge}
          </button>
        ) : null}
        {!editing && draft && gate.editable ? (
          <button
            className={actionClass}
            onClick={() => store.enter("end")}
            onKeyDown={escapeToRow}
            type="button"
            {...pageChrome}
          >
            {NODE_EDITOR_WORDS.keep_editing}
          </button>
        ) : null}
        {draft ? (
          <button
            className={actionClass}
            disabled={session?.pending !== null}
            onClick={store.discard}
            onKeyDown={escapeToRow}
            title={session?.pending !== null ? NODE_EDITOR_WORDS.discard_pending : undefined}
            type="button"
            {...pageChrome}
          >
            {NODE_EDITOR_WORDS.discard}
          </button>
        ) : null}
      </div>
    </div>
  );
}

function textOffset(element: HTMLElement, node: Node, offset: number): number {
  const range = element.ownerDocument.createRange();
  range.selectNodeContents(element);
  range.setEnd(node, offset);
  return range.toString().length;
}

const WORD_CONTROLS =
  'a[href], button, input, select, textarea, summary, label, [role="button"], [role="link"]';

/** Selecting words and pressing a link do not enter editing. A caret boundary next to an
 * atom is measured in the rendered words and translated by ProseMirror after the node loads. */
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
