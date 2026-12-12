import {
  createContext,
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { card, focusVisibleRing, linkText } from "../../../theme/shell-classes";
import type { ComposerKind } from "../../conversation/composer-model";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, TEXT_COMMENT_ANSWERS, TEXT_THREAD_WORDS } from "../page-words";
import { useReadOnlyTextCaret } from "./read-only-caret";
import {
  admitTextSelection,
  type CommentComposerEvent,
  type CommentComposerResult,
  type CommentComposerState,
  type CommentNode,
  type CommentReadiness,
  commentComposerReducer,
  EMPTY_COMMENT_COMPOSER,
  type TextCommentSelection,
  type TextCommentTarget,
} from "./text-comments";

interface ComposerScope {
  readonly state: CommentComposerState;
  readonly dispatch: Dispatch<CommentComposerEvent>;
  readonly surfaces: Map<string, string>;
}

const ComposerContext = createContext<ComposerScope | undefined>(undefined);

/** One writing box for all text surfaces in an issue, even when its node changes views. */
export function TextCommentComposerScope({
  children,
}: {
  readonly children: ReactNode;
}): ReactNode {
  const [state, dispatch] = useReducer(commentComposerReducer, EMPTY_COMMENT_COMPOSER);
  const [surfaces] = useState(() => new Map<string, string>());
  const value = useMemo(() => ({ dispatch, state, surfaces }), [state, surfaces]);
  return <ComposerContext.Provider value={value}>{children}</ComposerContext.Provider>;
}

/** Thread reply boxes yield to the selected-text writing box without losing their drafts. */
export function useTextCommentComposerState(): CommentComposerState {
  return useContext(ComposerContext)?.state ?? EMPTY_COMMENT_COMPOSER;
}

export type TextCommentSendAnswer =
  | {
      readonly kind: "accepted";
      readonly id: string | undefined;
      readonly quoteKept: boolean;
      readonly quoteChanged?: boolean;
    }
  | { readonly kind: "refused"; readonly reason: string; readonly quoteChanged?: boolean };

export interface TextCommentSend {
  readonly body: string;
  readonly kind: ComposerKind;
  readonly selection: TextCommentSelection;
}

export interface TextCommentOpenRequest {
  /** Each editor-bar press has a new identity; it opens this same writing box. */
  readonly id: string;
  readonly kind: ComposerKind;
  readonly selection: TextCommentSelection;
}

export interface TextCommentComposerProps {
  readonly node: CommentNode;
  readonly readiness: CommentReadiness;
  readonly wordsRef: RefObject<HTMLElement | null>;
  /** A served anchor or a resolver over served paragraph anchors. Undefined admits no control. */
  readonly target:
    | TextCommentTarget
    | ((range: Range) => TextCommentTarget | undefined)
    | undefined;
  readonly onSend: (send: TextCommentSend) => Promise<TextCommentSendAnswer>;
  /** Adds the accepted server record to a thread or reply row, without inventing a quote. */
  readonly onSent?: (answer: TextCommentSendAnswer, result: CommentComposerResult) => void;
  readonly openRequest?: TextCommentOpenRequest;
  /** A revision from the shared read, not a timer or a fresh per-node request. */
  readonly quoteRevision?: string | number;
  /** Wide layouts can portal this same form into their one margin. Narrow layouts leave it here. */
  readonly composerHost?: HTMLElement | null;
  /** Document-mode rows take a selection caret instead of opening a node editor. */
  readonly readOnly?: boolean;
}

interface SelectedText {
  readonly selection: TextCommentSelection;
  readonly left: number;
  readonly top: number;
}

/** Reads only an actual range inside this one words surface. Matching words elsewhere never
 * supply its anchor, and the selection cannot cross a nested node or a neighbouring row. */
export function readTextCommentSelection(
  words: HTMLElement,
  node: CommentNode,
  target: TextCommentComposerProps["target"],
  readiness: CommentReadiness
): SelectedText | undefined {
  const selected = words.ownerDocument.getSelection();
  if (selected === null || selected.isCollapsed || selected.rangeCount !== 1) return undefined;
  const range = selected.getRangeAt(0);
  if (!words.contains(range.commonAncestorContainer)) return undefined;
  const ownerId = (container: Node) => {
    const element = container.nodeType === Node.ELEMENT_NODE ? container : container.parentElement;
    return element instanceof Element
      ? element.closest("[data-node-id]")?.getAttribute("data-node-id")
      : undefined;
  };
  const startOwner = ownerId(range.startContainer);
  const endOwner = ownerId(range.endContainer);
  if (startOwner !== node.id || endOwner !== node.id) return undefined;
  const before = range.cloneRange();
  before.selectNodeContents(words);
  before.setEnd(range.startContainer, range.startOffset);
  const through = range.cloneRange();
  through.selectNodeContents(words);
  through.setEnd(range.endContainer, range.endOffset);
  const selection = admitTextSelection(
    node,
    {
      end: through.toString().length,
      endNodeId: endOwner,
      start: before.toString().length,
      startNodeId: startOwner,
      text: words.textContent ?? "",
    },
    typeof target === "function" ? target(range) : target,
    readiness
  );
  if (selection === undefined) return undefined;
  const rectangles = range.getClientRects();
  const end = rectangles.item(rectangles.length - 1) ?? range.getBoundingClientRect();
  return { left: end.right, selection, top: end.bottom };
}

/** One composer for selection, shortcut and editor-bar Comment, Suggest and Ask. The host owns
 * the real write; pending never adds an optimistic thread or clears the draft. */
export function TextCommentComposer({
  node,
  readiness,
  wordsRef,
  target,
  onSend,
  onSent,
  openRequest,
  quoteRevision,
  composerHost,
  readOnly = false,
}: TextCommentComposerProps): ReactNode {
  const scope = useContext(ComposerContext);
  if (scope === undefined) {
    throw new Error("TextCommentComposer requires BodyFrame or TextCommentComposerScope.");
  }
  const { state, dispatch, surfaces } = scope;
  const [selected, setSelected] = useState<SelectedText>();
  const kind = state.kind;
  const fieldId = useId();
  const field = useRef<HTMLTextAreaElement>(null);
  const sent = useRef(false);
  const revision = useRef(quoteRevision);
  const handledRequest = useRef<string | undefined>(undefined);
  const pending = state.phase === "composer/send-pending";
  const open = state.selection?.nodeId === node.id && state.surfaceId === fieldId;
  useReadOnlyTextCaret(wordsRef, readOnly);

  // A new drawing takes an existing box only after its old surface leaves this issue.
  useLayoutEffect(() => {
    surfaces.set(fieldId, node.id);
    dispatch({
      nodeId: node.id,
      ownerPresent: state.surfaceId !== undefined && surfaces.has(state.surfaceId),
      surfaceId: fieldId,
      type: "claim-surface",
    });
    return () => {
      surfaces.delete(fieldId);
      dispatch({
        nextSurfaceId: [...surfaces].find(([, nodeId]) => nodeId === node.id)?.[0],
        surfaceId: fieldId,
        type: "release-surface",
      });
    };
  }, [dispatch, fieldId, node.id, surfaces]);

  useEffect(() => {
    const words = wordsRef.current;
    if (words === null) return;
    const document = words.ownerDocument;
    const read = () => readTextCommentSelection(words, node, target, readiness);
    const changed = () => setSelected(read());
    changed();
    const shortcut = (event: KeyboardEvent) => {
      if (!(event.ctrlKey || event.metaKey) || !event.altKey || event.key.toLowerCase() !== "m") {
        return;
      }
      const selection = read();
      if (selection === undefined) return;
      event.preventDefault();
      dispatch({ selection: selection.selection, surfaceId: fieldId, type: "open" });
      setSelected(undefined);
    };
    document.addEventListener("selectionchange", changed);
    document.addEventListener("keydown", shortcut);
    return () => {
      document.removeEventListener("selectionchange", changed);
      document.removeEventListener("keydown", shortcut);
    };
  }, [dispatch, fieldId, node, readiness, target, wordsRef]);

  useEffect(() => {
    if (open) field.current?.focus();
  }, [open]);

  useEffect(() => {
    if (revision.current === quoteRevision) return;
    revision.current = quoteRevision;
    if (open) dispatch({ type: "quote-changed" });
  }, [dispatch, open, quoteRevision]);

  useEffect(() => {
    if (
      openRequest === undefined ||
      handledRequest.current === openRequest.id ||
      state.selection !== undefined
    ) {
      return;
    }
    const selection = openRequest.selection;
    const admitted = admitTextSelection(
      node,
      {
        end: selection.end,
        endNodeId: selection.nodeId,
        start: selection.start,
        startNodeId: selection.nodeId,
        text: wordsRef.current?.textContent ?? node.text,
      },
      selection.target,
      readiness
    );
    if (admitted === undefined) return;
    handledRequest.current = openRequest.id;
    dispatch({ kind: openRequest.kind, selection: admitted, surfaceId: fieldId, type: "open" });
    setSelected(undefined);
  }, [dispatch, fieldId, node, openRequest, readiness, state.selection, wordsRef]);

  useEffect(() => {
    if (state.result === undefined || state.surfaceId !== fieldId) return;
    const document = wordsRef.current?.ownerDocument;
    if (document === undefined) return;
    const result = state.result;
    const focus = () => {
      const attribute = result.placement === "thread" ? "data-margin-item" : "data-node-id";
      const element = document.querySelector<HTMLElement>(
        `[${attribute}=${JSON.stringify(result.id)}]`
      );
      if (element === null) return false;
      element.focus();
      element.scrollIntoView?.({ block: "nearest" });
      return true;
    };
    if (focus()) return;
    const observer = new MutationObserver(() => {
      if (focus()) observer.disconnect();
    });
    observer.observe(document.body, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [fieldId, state.result, state.surfaceId, wordsRef]);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (state.selection === undefined || state.draft.trim() === "" || sent.current || pending) {
      return;
    }
    sent.current = true;
    dispatch({ type: "send" });
    let answer: TextCommentSendAnswer;
    try {
      answer = await onSend({ body: state.draft, kind, selection: state.selection });
    } catch (error) {
      sent.current = false;
      dispatch({
        reason: error instanceof Error ? error.message : TEXT_COMMENT_ANSWERS.failed,
        type: "refused",
      });
      return;
    }
    sent.current = false;
    if (answer.quoteChanged === true) dispatch({ type: "quote-changed" });
    if (answer.kind === "refused") {
      dispatch({ reason: answer.reason, type: "refused" });
      return;
    }
    if (answer.id !== undefined) {
      onSent?.(answer, {
        id: answer.id,
        nodeId: node.id,
        placement: answer.quoteKept ? "thread" : "reply-row",
      });
    }
    dispatch({ id: answer.id, quoteKept: answer.quoteKept, type: "accepted" });
    wordsRef.current?.ownerDocument.getSelection()?.removeAllRanges();
    setSelected(undefined);
  };

  const form =
    state.selection === undefined || !open ? null : (
      <form
        aria-busy={pending || undefined}
        aria-label={TEXT_THREAD_WORDS.composer}
        className={`min-w-0 space-y-2 rounded-xl border p-3 ${card}`}
        data-comment-composer=""
        data-composer-state={state.phase}
        onKeyDown={(event) => {
          if (event.key !== "Escape" || pending) return;
          event.preventDefault();
          dispatch({ type: "cancel" });
          setSelected(undefined);
          wordsRef.current?.closest<HTMLElement>("[data-node-id]")?.focus();
        }}
        onSubmit={(event) => void submit(event)}
      >
        <blockquote className="whitespace-pre-wrap border-l-2 pl-2" {...authorText}>
          {state.selection.quote}
        </blockquote>
        <label className="block text-sm" htmlFor={fieldId} {...pageChrome}>
          {kind === "ask"
            ? TEXT_THREAD_WORDS.ask
            : kind === "suggestion"
              ? TEXT_THREAD_WORDS.suggest
              : TEXT_THREAD_WORDS.comment}
        </label>
        <textarea
          className={`block min-h-24 w-full min-w-0 rounded border p-2 ${focusVisibleRing}`}
          disabled={pending}
          id={fieldId}
          onChange={(event) => dispatch({ draft: event.currentTarget.value, type: "draft" })}
          ref={field}
          value={state.draft}
        />
        {state.announcement === "" ? null : <p role="status">{state.announcement}</p>}
        <div className="flex flex-wrap gap-3">
          <button disabled={pending || state.draft.trim() === ""} type="submit" {...pageChrome}>
            {pending ? ANSWER_LINES.sending : TEXT_THREAD_WORDS.send}
          </button>
          <button
            className={linkText}
            disabled={pending}
            onClick={() => {
              dispatch({ type: "cancel" });
              setSelected(undefined);
              wordsRef.current?.closest<HTMLElement>("[data-node-id]")?.focus();
            }}
            type="button"
            {...pageChrome}
          >
            {TEXT_THREAD_WORDS.cancel}
          </button>
        </div>
      </form>
    );

  return (
    <>
      {state.selection !== undefined || selected === undefined ? null : (
        <button
          className={`fixed z-30 rounded border px-3 py-2 text-sm ${card} ${focusVisibleRing}`}
          onClick={() => {
            dispatch({ selection: selected.selection, surfaceId: fieldId, type: "open" });
            setSelected(undefined);
          }}
          onMouseDown={(event) => event.preventDefault()}
          style={{
            left: `clamp(4px, ${selected.left}px, calc(100% - 6rem))`,
            top: selected.top,
          }}
          type="button"
          {...pageChrome}
        >
          {TEXT_THREAD_WORDS.comment}
        </button>
      )}
      {composerHost == null || form === null ? form : createPortal(form, composerHost)}
      {open || state.surfaceId !== fieldId || state.announcement === "" ? null : (
        <p role="status">{state.announcement}</p>
      )}
    </>
  );
}
