import {
  type DocumentJSON,
  documentFromJSON,
  documentQuoteRange,
  type QuoteAnchor,
  quoteAnchor,
  quoteAnchorInLiveDocument,
} from "@legion/proof-editor/display";
import { useCallback, useRef } from "react";
import { useNavigate } from "react-router-dom";

import { api } from "../../api/client";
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
  const quoteRequest = useRef(0);
  return useCallback((view, selection) => {
    const request = ++quoteRequest.current;
    const { artifact, choice, margin, navigate, page, refuse, version } = current.current;
    if (artifact === undefined) return;
    const blocks = selectionMarkdown(selection, view.dom);
    if (blocks.length === 0) return;
    const route = documentRoute(artifact, version);
    if (artifact.issue_key !== null) {
      const start = selection.startContainer;
      const element = start instanceof Element ? start : start.parentElement;
      const host = element?.closest(`[data-proof-block-type]${BLOCK_ID_SELECTOR}`);
      const id = (host ?? element?.closest(BLOCK_ID_SELECTOR))?.getAttribute(BLOCK_ID_ATTRIBUTE);
      const block =
        id == null ? undefined : withBlock(documentRoute(artifact), id, version?.toString());
      const source = buildDispatchReference(block ?? route);
      const key = artifact.issue_key;
      const outline = choice === "outline";
      quoteInto(issueComposerKey(key, outline), [...blocks, `[Source document](${source})`]);
      void navigate(buildIssuePath({ key, kind: "conversation" }));
    } else if (route.kind === "document") {
      const from = view.posAtDOM(selection.startContainer, selection.startOffset);
      const to = view.posAtDOM(selection.endContainer, selection.endOffset);
      const saved = view.state.doc;
      const compose = (anchor: QuoteAnchor | undefined) => {
        if (request !== quoteRequest.current || view.isDestroyed) return;
        if (anchor === undefined) {
          refuse("The selected text changed or could not be found in the live document.");
          return;
        }
        refuse(undefined);
        void margin
          .composeForMark({
            anchor: { artifact: artifact.id, ...anchor },
            kind: "comment",
            quoteBlocks: blocks,
          })
          .catch(() => {});
        if (!page) void navigate(buildProjectPath(route));
      };
      if (version === undefined) {
        compose(quoteAnchor(saved, from, to));
      } else {
        void api
          .getArtifactText(artifact.id)
          .then(({ markdown_tree: tree }) => {
            const live =
              tree === undefined
                ? undefined
                : documentFromJSON(saved.type.schema, tree as DocumentJSON);
            compose(
              live === undefined ? undefined : quoteAnchorInLiveDocument(saved, live, from, to)
            );
          })
          .catch(() => {
            if (request === quoteRequest.current && !view.isDestroyed) {
              refuse("Dispatch could not read the live document. Try Quote reply again.");
            }
          });
      }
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
