import { blockQuoteRange, documentQuoteRange } from "@legion/proof-editor/display";
import { type RefObject, useCallback, useRef } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { issueDocumentCommentKey } from "../conversation/composer-model";
import { useConversationAsked } from "../conversation-tree/tree-here";
import { useIssuePageChoice } from "../issue-page/choice";
import { useMargin } from "../margin/margin-context";
import { withBlock } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath, CONVERSATION_TODAY } from "../refs/page-routes";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { type KeyBinding, takesText } from "../shell/keymap";
import { quoteInto, quoteReplyKey } from "../threads/quote-reply";
import { readSelectionMarkdown } from "../threads/selection-markdown";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import type { EditorHandle, EditorOptions } from "./editor";

export type DocumentQuoteReply = NonNullable<EditorOptions["onQuoteReply"]>;

export function useDocumentQuoteReply(
  artifact: Artifact | undefined,
  page: boolean,
  version: number | undefined,
  refuse: (message: string | undefined) => void,
  liveEditor?: RefObject<EditorHandle | undefined>
): DocumentQuoteReply {
  const navigate = useNavigate();
  const [choice] = useIssuePageChoice();
  const outline = choice === "outline";
  const conversation = useConversationAsked("");
  const search =
    outline || conversation === CONVERSATION_TODAY.value
      ? ""
      : `?${CONVERSATION_TODAY.name}=${CONVERSATION_TODAY.value}`;
  const margin = useMargin();
  const reply = { outline, search };
  const current = useRef({ artifact, liveEditor, margin, navigate, page, refuse, reply, version });
  current.current = { artifact, liveEditor, margin, navigate, page, refuse, reply, version };
  return useCallback((view, selection) => {
    const { artifact, margin, navigate, page, refuse, reply, version } = current.current;
    if (artifact === undefined) return;
    const { blocks, firstContentNode, lastContentNode } = readSelectionMarkdown(
      selection,
      view.dom
    );
    if (blocks.length === 0) return;
    const route = documentRoute(artifact, version);
    refuse(undefined);
    const key = artifact.issue_key;
    const range =
      route.kind === "document" && version === undefined
        ? blockQuoteRange(
            view.state.doc,
            view.posAtDOM(selection.startContainer, selection.startOffset),
            view.posAtDOM(selection.endContainer, selection.endOffset),
            firstContentNode === undefined || lastContentNode === undefined
              ? undefined
              : { from: view.posAtDOM(firstContentNode, 0), to: view.posAtDOM(lastContentNode, 0) }
          )
        : undefined;
    const start = firstContentNode ?? selection.startContainer;
    const element = start instanceof Element ? start : start.parentElement;
    const liveTable = version === undefined ? element?.closest(`table${BLOCK_ID_SELECTOR}`) : null;
    const host =
      (version === undefined
        ? element?.closest(`[data-proof-block-type]${BLOCK_ID_SELECTOR}`)
        : undefined) ?? element?.closest(BLOCK_ID_SELECTOR);
    const id =
      liveTable?.getAttribute(BLOCK_ID_ATTRIBUTE) ??
      range?.block_id ??
      host?.getAttribute(BLOCK_ID_ATTRIBUTE);
    const block =
      id == null || (version !== undefined && !/^saved-quote-[0-9a-f]{64}$/u.test(id))
        ? undefined
        : withBlock(documentRoute(artifact), id, version?.toString());
    const source = buildDispatchReference(block ?? route);
    const quoteBlocks = [...blocks, `[Source document](${source})`];
    if (key !== null) {
      quoteInto(issueDocumentCommentKey(key, reply.outline), quoteBlocks);
      void navigate(buildIssuePath({ key, kind: "conversation" }) + reply.search);
    } else if (route.kind === "document") {
      let sourceSnapshot: { snapshot: string; quote: string } | undefined;
      if (range === undefined && version === undefined) {
        const editor = current.current.liveEditor?.current;
        const snapshot = editor?.view === view ? editor.quoteSourceSnapshot() : undefined;
        if (snapshot === undefined) {
          refuse("Wait for the live document to load, then select the text again to quote it.");
          return;
        }
        sourceSnapshot = { snapshot, quote: selection.toString() };
      }
      const composed =
        range === undefined
          ? margin.composeForDocument(artifact.id, quoteBlocks, sourceSnapshot)
          : margin.composeForMark({
              anchor: { artifact: artifact.id, block_range: range, quote: range.quote },
              kind: "comment",
              quoteBlocks,
            });
      void composed.catch(() => {});
      if (!page) void navigate(buildProjectPath(route));
    }
    view.dom.ownerDocument.getSelection()?.removeAllRanges();
  }, []);
}

export function documentQuoteKey(
  editor: () => EditorHandle | undefined,
  quote: DocumentQuoteReply,
  editing = false
): KeyBinding {
  const selected = () => {
    const view = editor()?.view;
    if (view === undefined || view.editable !== editing || view.dom.closest("[hidden]") !== null) {
      return undefined;
    }
    if (editing && !view.hasFocus()) return undefined;
    const active = view.dom.ownerDocument.activeElement;
    if (
      active instanceof HTMLSelectElement ||
      (active !== null && active !== view.dom && takesText(active))
    ) {
      return undefined;
    }
    const range = documentQuoteRange(view.dom);
    if (range !== undefined) return { range, view };
  };
  const binding = quoteReplyKey(
    "Quote selected document words in a reply",
    () => {
      const selection = selected();
      if (selection !== undefined) quote(selection.view, selection.range);
    },
    () => selected() !== undefined
  );
  return editing
    ? { ...binding, id: "quote-reply-in-editor", inEditable: true, keys: "$mod+Alt+q" }
    : binding;
}
