import { blockQuoteRange, documentQuoteRange } from "@legion/proof-editor/display";
import { useCallback, useRef } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { issueComposerKey } from "../conversation/composer-model";
import { useIssuePageChoice } from "../issue-page/choice";
import { useMargin } from "../margin/margin-context";
import { withBlock } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { type KeyBinding, takesText } from "../shell/keymap";
import { quoteInto, quoteReplyKey } from "../threads/quote-reply";
import { selectionMarkdown } from "../threads/selection-markdown";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import type { EditorHandle, EditorOptions } from "./editor";

export type DocumentQuoteReply = NonNullable<EditorOptions["onQuoteReply"]>;

export function useDocumentQuoteReply(
  artifact: Artifact | undefined,
  page: boolean,
  version: number | undefined,
  refuse: (message: string | undefined) => void
): DocumentQuoteReply {
  const navigate = useNavigate();
  const [choice] = useIssuePageChoice();
  const margin = useMargin();
  const current = useRef({ artifact, choice, margin, navigate, page, refuse, version });
  current.current = { artifact, choice, margin, navigate, page, refuse, version };
  return useCallback((view, selection) => {
    const { artifact, choice, margin, navigate, page, refuse, version } = current.current;
    if (artifact === undefined) return;
    const blocks = selectionMarkdown(selection, view.dom);
    if (blocks.length === 0) return;
    const route = documentRoute(artifact, version);
    refuse(undefined);
    const key = artifact.issue_key;
    if (key !== null || version !== undefined) {
      const start = selection.startContainer;
      const element = start instanceof Element ? start : start.parentElement;
      const host = element?.closest(`[data-proof-block-type]${BLOCK_ID_SELECTOR}`);
      const id = (host ?? element?.closest(BLOCK_ID_SELECTOR))?.getAttribute(BLOCK_ID_ATTRIBUTE);
      const block =
        id == null ? undefined : withBlock(documentRoute(artifact), id, version?.toString());
      const source = buildDispatchReference(block ?? route);
      const quoteBlocks = [...blocks, `[Source document](${source})`];
      if (key !== null) {
        quoteInto(issueComposerKey(key, choice === "outline"), quoteBlocks);
        void navigate(buildIssuePath({ key, kind: "conversation" }));
      } else if (route.kind === "document") {
        void margin.composeForDocument(artifact.id, quoteBlocks).catch(() => {});
        if (!page) void navigate(buildProjectPath(route));
      }
    } else if (route.kind === "document") {
      const from = view.posAtDOM(selection.startContainer, selection.startOffset);
      const to = view.posAtDOM(selection.endContainer, selection.endOffset);
      const range = blockQuoteRange(view.state.doc, from, to);
      if (range === undefined) {
        refuse("Select text within one block in the live document to anchor a comment.");
        return;
      }
      void margin
        .composeForMark({
          anchor: { artifact: artifact.id, block_range: range, quote: range.quote },
          kind: "comment",
          quoteBlocks: blocks,
        })
        .catch(() => {});
      if (!page) void navigate(buildProjectPath(route));
    }
    view.dom.ownerDocument.getSelection()?.removeAllRanges();
  }, []);
}

export function documentQuoteKey(
  editor: () => EditorHandle | undefined,
  quote: DocumentQuoteReply
): KeyBinding {
  const selected = () => {
    const view = editor()?.view;
    if (view === undefined || view.dom.closest("[hidden]") !== null) return undefined;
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
  return {
    ...quoteReplyKey(
      "Quote selected document words in a reply",
      () => {
        const selection = selected();
        if (selection !== undefined) quote(selection.view, selection.range);
      },
      () => selected() !== undefined
    ),
    inEditable: true,
  };
}
