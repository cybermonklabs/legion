import { blockQuoteRange } from "@legion/proof-editor/display";
import { type RefObject, useCallback, useRef } from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact } from "../../api/types";
import { type ComposerAnchor, issueComposerKey } from "../conversation/composer-model";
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
  return useCallback((view, { range: selection, table }) => {
    const { artifact, choice, margin, navigate, page, refuse, version } = current.current;
    if (artifact === undefined) return;
    const reads =
      table === undefined
        ? [readSelectionMarkdown(selection, view.dom)]
        : table.ranges.map(({ dom }) => readSelectionMarkdown(dom, dom.commonAncestorContainer));
    const blocks = reads.flatMap((part) => part.blocks);
    const firstContentNode = reads.find(
      (part) => part.firstContentNode !== undefined
    )?.firstContentNode;
    if (blocks.length === 0) return;
    const route = documentRoute(artifact, version);
    refuse(undefined);
    const key = artifact.issue_key;
    const liveSelection =
      route.kind === "document" && version === undefined
        ? {
            from: view.posAtDOM(selection.startContainer, selection.startOffset),
            to: view.posAtDOM(selection.endContainer, selection.endOffset),
          }
        : undefined;
    const range =
      liveSelection === undefined || table !== undefined
        ? undefined
        : blockQuoteRange(view.state.doc, liveSelection.from, liveSelection.to);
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
      let anchor: ComposerAnchor | undefined;
      if (range !== undefined) {
        anchor = { artifact: artifact.id, block_range: range, quote: range.quote };
      } else if (liveSelection !== undefined) {
        const editor = current.current.liveEditor?.current;
        const source =
          editor?.view === view
            ? editor.quoteSourceRange(liveSelection.from, liveSelection.to, table)
            : undefined;
        if (source === undefined) {
          refuse("Wait for the live document to load, then select the text again to quote it.");
          return;
        }
        anchor = {
          artifact: artifact.id,
          quote: table?.ranges.map(({ dom }) => dom.toString()).join("\n") ?? selection.toString(),
          source_range: source,
        };
      }
      const composed =
        anchor === undefined
          ? margin.composeForDocument(artifact.id, quoteBlocks)
          : margin.composeForMark({ anchor, kind: "comment", quoteBlocks });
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
    const handle = editor();
    const view = handle?.view;
    if (view === undefined || view.dom.closest("[hidden]") !== null) return undefined;
    if (view.editable && view.hasFocus()) return undefined;
    const active = view.dom.ownerDocument.activeElement;
    if (
      active instanceof HTMLSelectElement ||
      (active !== null && active !== view.dom && takesText(active))
    ) {
      return undefined;
    }
    const selection = handle?.quoteSelection();
    if (selection !== undefined) return { selection, view };
  };
  return {
    ...quoteReplyKey(
      "Quote selected document words in a reply",
      () => {
        const selection = selected();
        if (selection !== undefined) quote(selection.view, selection.selection);
      },
      () => selected() !== undefined
    ),
    inEditable: true,
  };
}
