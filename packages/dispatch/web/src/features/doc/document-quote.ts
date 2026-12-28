import { blockQuoteRange, documentQuoteRange } from "@legion/proof-editor/display";
import { type RefObject, useCallback, useRef } from "react";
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
  const margin = useMargin();
  const current = useRef({ artifact, choice, liveEditor, margin, navigate, page, refuse, version });
  current.current = { artifact, choice, liveEditor, margin, navigate, page, refuse, version };
  return useCallback((view, selection) => {
    const { artifact, choice, margin, navigate, page, refuse, version } = current.current;
    if (artifact === undefined) return;
    const { blocks, firstContentNode, lastContentNode } = readSelectionMarkdown(
      selection,
      view.dom
    );
    if (blocks.length === 0) return;
    const route = documentRoute(artifact, version);
    refuse(undefined);
    const key = artifact.issue_key;
    const liveSelection =
      route.kind === "document" && version === undefined
        ? {
            from: view.posAtDOM(selection.startContainer, selection.startOffset),
            to: view.posAtDOM(selection.endContainer, selection.endOffset),
            content:
              firstContentNode === undefined || lastContentNode === undefined
                ? undefined
                : { from: view.posAtDOM(firstContentNode, 0), to: view.posAtDOM(lastContentNode, 0) },
          }
        : undefined;
    const range =
      liveSelection === undefined
        ? undefined
        : blockQuoteRange(
            view.state.doc,
            liveSelection.from,
            liveSelection.to,
            liveSelection.content
          );
    const start = firstContentNode ?? selection.startContainer;
    const element = start instanceof Element ? start : start.parentElement;
    const host = element?.closest(`[data-proof-block-type]${BLOCK_ID_SELECTOR}`);
    const id =
      range?.block_id ??
      (host ?? element?.closest(BLOCK_ID_SELECTOR))?.getAttribute(BLOCK_ID_ATTRIBUTE);
    const block =
      id == null ? undefined : withBlock(documentRoute(artifact), id, version?.toString());
    const source = buildDispatchReference(block ?? route);
    const quoteBlocks = [...blocks, `[Source document](${source})`];
    if (key !== null) {
      quoteInto(issueComposerKey(key, choice === "outline"), quoteBlocks);
      void navigate(buildIssuePath({ key, kind: "conversation" }));
    } else if (route.kind === "document") {
      let sourceSnapshot: { snapshot: string; quote: string } | undefined;
      if (range === undefined && liveSelection !== undefined) {
        const editor = current.current.liveEditor?.current;
        const snapshot =
          editor?.view === view
            ? editor.quoteSourceSnapshot(
                liveSelection.from,
                liveSelection.to,
                liveSelection.content
              )
            : undefined;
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
