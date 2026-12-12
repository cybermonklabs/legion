import { type ReactNode, useLayoutEffect, useRef } from "react";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { pageFailedText, pageHeaderControl } from "../../../theme/classes";
import { NODE_EDITOR_WORDS } from "../node-editor/node-editor-state";
import { authorText, pageChrome } from "../page-structure";
import { GraphRefusalText } from "./GraphEditStatus";
import { GRAPH_EDIT_WORDS, type OpenDraft } from "./graph-editing-model";
import type { GraphEditing } from "./useGraphEditing";

export interface GraphDraftNodeProps {
  readonly editing: GraphEditing;
  readonly returnTo: (nodeId: string) => HTMLElement | null;
  /** Mount the stored node's GraphNodeMenu here once its refreshed facts are available. Its
   *  native row listener then also handles moves while this editor keeps the caret. */
  readonly renderActions?: (nodeId: string) => ReactNode;
}

/** Draw once at `state.draft.slot`, not at every serves placement of its anchor. After create,
 *  this same editor represents its stored `nodeId`; do not also draw that node's reading row
 *  until the editor closes. A fast create answer never interrupts the next typed character. */
export function GraphDraftNode(props: GraphDraftNodeProps): ReactNode {
  const draft = props.editing.state.draft;
  if (draft.phase === "closed") return null;
  const key = `${draft.slot.anchorId}:${draft.slot.where}`;
  return <DraftEditor {...props} draft={draft} key={key} />;
}

function DraftEditor({
  draft,
  editing,
  renderActions,
  returnTo,
}: GraphDraftNodeProps & { readonly draft: OpenDraft }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const composing = useRef(false);
  const initialText = useRef(draft.phase === "empty" ? "" : draft.text);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    element.textContent = initialText.current;
    element.focus({ preventScroll: true });
    const range = document.createRange();
    range.selectNodeContents(element);
    range.collapse(false);
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    const beforeInput = (event: InputEvent): void => {
      if (event.inputType.startsWith("format") || event.inputType === "insertParagraph") {
        event.preventDefault();
      }
    };
    element.addEventListener("beforeinput", beforeInput);
    return () => element.removeEventListener("beforeinput", beforeInput);
  }, []);
  const pending = draft.phase === "creating" || draft.phase === "saving";
  const refused = draft.phase === "create-refused" || draft.phase === "save-refused";
  const nodeId = "nodeId" in draft ? draft.nodeId : undefined;
  return (
    <div
      className="min-w-0"
      data-draft-anchor={draft.slot.anchorId}
      data-draft-where={draft.slot.where}
      data-node-editor=""
      data-node-id={nodeId}
      data-node-row={nodeId === undefined ? undefined : ""}
      data-transient-node={nodeId === undefined ? "" : undefined}
      role="treeitem"
      tabIndex={-1}
    >
      {/* biome-ignore lint/a11y/useSemanticElements: this is the prose draft's editable region in the one-node row editor, not a textarea or a whole document. */}
      <div
        aria-label={NODE_EDITOR_WORDS.box}
        aria-multiline="false"
        className="min-w-0 whitespace-pre-wrap outline-1 outline-page-line [overflow-wrap:anywhere] focus:outline-focus"
        contentEditable
        onBlur={(event) => {
          if (draft.phase !== "empty" || event.currentTarget.textContent !== "") return;
          editing.cancelDraft();
        }}
        onCompositionEnd={(event) => {
          composing.current = false;
          editing.typeDraft(event.currentTarget.textContent ?? "");
        }}
        onCompositionStart={() => {
          composing.current = true;
        }}
        onInput={(event) => {
          if (!composing.current) editing.typeDraft(event.currentTarget.textContent ?? "");
        }}
        onKeyDown={(event) => {
          if (inputMethodKey(event)) return;
          if (event.key === "Escape") {
            event.preventDefault();
            event.stopPropagation();
            editing.cancelDraft();
            returnTo(nodeId ?? draft.slot.anchorId)?.focus({ preventScroll: true });
          } else if (event.key === "Enter") {
            event.preventDefault();
            event.stopPropagation();
          }
        }}
        onPaste={(event) => {
          event.preventDefault();
          const selection = document.getSelection();
          if (selection === null || selection.rangeCount === 0) return;
          const range = selection.getRangeAt(0);
          if (!event.currentTarget.contains(range.commonAncestorContainer)) return;
          const text = document.createTextNode(event.clipboardData.getData("text/plain"));
          range.deleteContents();
          range.insertNode(text);
          range.setStartAfter(text);
          range.collapse(true);
          selection.removeAllRanges();
          selection.addRange(range);
          editing.typeDraft(event.currentTarget.textContent ?? "");
        }}
        ref={box}
        role="textbox"
        spellCheck
        tabIndex={0}
        {...authorText}
      />
      <span className={refused ? pageFailedText : undefined} role="status">
        {pending ? (
          <span {...pageChrome}>{NODE_EDITOR_WORDS.saving}</span>
        ) : draft.phase === "ready" ? (
          <span {...pageChrome}>{NODE_EDITOR_WORDS.saved}</span>
        ) : draft.phase === "create-refused" ? (
          <GraphRefusalText refusal={draft.refusal} />
        ) : draft.phase === "save-refused" ? (
          <>
            <span {...pageChrome}>{NODE_EDITOR_WORDS.save_refused} </span>
            <span {...authorText}>{draft.reason}</span>
          </>
        ) : null}
      </span>
      {refused ? (
        <button
          className={pageHeaderControl}
          onClick={editing.retryDraft}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
          {...pageChrome}
        >
          {GRAPH_EDIT_WORDS.retry}
        </button>
      ) : null}
      {nodeId === undefined ? null : renderActions?.(nodeId)}
    </div>
  );
}
