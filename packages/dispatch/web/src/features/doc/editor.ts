import type { BlockSchema } from "@legion/contracts";
import type {
  AnchoredBlock,
  AnchoredBlockHost,
  AskStateOf,
  CreateProofEditorOptions,
  ProofEditorConstruction,
  ProofEditorHandle,
  YDoc,
} from "@legion/proof-editor";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { requestCodeHighlighting } from "../refs/code-highlighting";
import { fileAtVersion } from "../refs/file-address";
import { gitHubSnippetPreviews } from "../refs/github-snippets";
import { requestMermaidDrawing } from "../refs/mermaid-diagrams";
import { needsSpecSlug } from "../refs/reference-target";
import {
  buildDispatchReference,
  nodeRouteFromHref,
  parseNodeReference,
  referenceHref,
} from "../refs/routes";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { RequirementSlots } from "./ask-block";
import { editorAttributes } from "./editor-attributes";
import type { WatchPicture } from "./picture-view";
import type { AskBlockHost } from "./typed-block-drawing";

export type {
  MarkAction,
  RecordMarkPlacement,
  RemarkOutcome,
  RemarkRefusal,
  RetypedMark,
  RetypeOutcome,
  RetypeRefusal,
  StoredMark,
} from "@legion/proof-editor";

export type EditorHandle = ProofEditorHandle;

declare global {
  interface Window {
    __dispatchEditorHandles?: WeakMap<Element, EditorHandle>;
  }
}

export type EditorConstruction = Omit<ProofEditorConstruction, "bind">;
export type EditorOptions = CreateProofEditorOptions & {
  anchoredBlock?: AnchoredBlock;
  askStateOf?: AskStateOf;
  blockSchema: BlockSchema;
  onAskBlockHosts: (hosts: readonly AskBlockHost[]) => void;
  onConstructed?: (construction: EditorConstruction) => void;
  requirementSlots?: RequirementSlots;
  watchPicture: WatchPicture;
};
export type CreateEditor = (root: HTMLElement, options: EditorOptions) => Promise<EditorHandle>;

export const createEditor: CreateEditor = async (root, options) => {
  const [{ constructProofEditor, documentContainsSnapshot }, { installTypedBlocks }] =
    await importWhenOnline(() =>
      Promise.all([
        import("@legion/proof-editor"),
        import("./ask-block"),
        import("@legion/proof-editor/style.css"),
      ])
    );
  const anchor = options.anchoredBlock;
  let tableAnchor: AnchoredBlockHost | undefined;
  let blockAnchor: AnchoredBlockHost | undefined;
  const tableFrames =
    options.tableFrames === undefined || anchor === undefined
      ? options.tableFrames
      : {
          ...options.tableFrames,
          anchor: {
            blockId: anchor.blockId,
            onHostChange(host: AnchoredBlockHost | undefined) {
              tableAnchor = host;
              anchor.onHostChange(tableAnchor ?? blockAnchor);
            },
          },
        };
  const anchoredBlock =
    anchor === undefined || tableFrames === undefined
      ? anchor
      : {
          blockId: anchor.blockId,
          onHostChange(host: AnchoredBlockHost | undefined) {
            blockAnchor = host;
            anchor.onHostChange(tableAnchor ?? blockAnchor);
          },
        };
  const construction = await constructProofEditor(root, {
    scrollerLabels: SCROLLER_LABELS,
    nativeLinkPath: (address) => {
      const route = parseNodeReference(address);
      if (route === undefined) return fileAtVersion(address)?.link;
      return needsSpecSlug(route) ? undefined : referenceHref(route);
    },
    webLinkReference: (href) => {
      const route = nodeRouteFromHref(href);
      return route === undefined ? undefined : buildDispatchReference(route);
    },
    ...options,
    tableFrames,
    beforeBuild: (view) => {
      installTypedBlocks(
        view,
        options.blockSchema,
        options.onAskBlockHosts,
        options.watchPicture,
        anchoredBlock,
        options.askStateOf,
        options.requirementSlots,
        {
          contains: (snapshot) => documentContainsSnapshot(options.ydoc, snapshot),
          subscribe: (listener) => {
            options.ydoc.on("update", listener);
            return () => options.ydoc.off("update", listener);
          },
        },
        tableFrames !== undefined
      );
      options.beforeBuild?.(view);
    },
    drawMermaid: requestMermaidDrawing,
    highlightCode: requestCodeHighlighting,
    drawLinkPreview: gitHubSnippetPreviews,
  });
  for (const [name, value] of Object.entries(editorAttributes)) {
    construction.view.dom.setAttribute(name, value);
  }
  options.onConstructed?.(construction);
  const handle = await construction.bind();
  window.__dispatchEditorHandles?.set(construction.view.dom, handle);
  return handle;
};

export async function createDoc(): Promise<YDoc> {
  const { createProofDoc } = await importWhenOnline(() => import("@legion/proof-editor"));
  return createProofDoc();
}
