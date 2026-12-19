import type {
  AnchoredBlock,
  AskStateOf,
  CreateProofEditorOptions,
  ProofEditorConstruction,
  ProofEditorHandle,
  YDoc,
} from "@legion/proof-editor";

import type { BlockSchema } from "../../api/types";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { requestCodeHighlighting } from "../refs/code-highlighting";
import { gitHubSnippetPreviews } from "../refs/github-snippets";
import { loadedTablePart, loadTablePart } from "../refs/markdown-engine";
import { requestMermaidDrawing } from "../refs/mermaid-diagrams";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { RequirementSlots } from "./ask-block";
import { editorAttributes } from "./editor-attributes";
import type { EditorFramesKey } from "./editor-table-frames";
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
    /** A browser check sets this before the page loads to reach a loader the page offers no
     *  control for, or to read a bound editor's whole model and selection (`e2e/editor.ts`,
     *  `editorDocument`). The page never sets it. */
    __dispatchEditorHandles?: WeakMap<Element, EditorHandle>;
  }
}

/** The editor as `createEditor` hands it to its host before the build (`onConstructed`); `bind`
 *  stays `createEditor`'s own. */
export type EditorConstruction = Omit<ProofEditorConstruction, "bind">;
export type EditorOptions = Omit<CreateProofEditorOptions, "tableFrame"> & {
  /** Which block hosts a thread, and who to tell when its slot comes and goes, for the
   *  `AnchoredBlockView` `installTypedBlocks` mounts below. The reading pane passes one; a
   *  document's own page passes none, and then no such view is installed at all. */
  anchoredBlock?: AnchoredBlock;
  /** The server's read of the answer state of the ask each block shows, by block id, for the
   *  refusal of a reading in an ask it reads open (`readingsInOpenAsksPlugin`). A read-only
   *  editor, which takes no edit, passes none. */
  askStateOf?: AskStateOf;
  blockSchema: BlockSchema;
  /** The document's decision blocks, in document order, whenever the set changes. */
  onAskBlockHosts: (hosts: readonly AskBlockHost[]) => void;
  /** Called once with the editor's construction, as it stands before its build draws a block.
   *  The handle comes only after the build's last batch, many tasks after the first batch
   *  showed the editor and began taking edits, so a host that tears the editor down or changes
   *  its access while the batches run does so through this (`destroy`, `setAccess`): a
   *  destroyed construction's build stops. */
  onConstructed?: (construction: EditorConstruction) => void;
  /** Who to tell when the slots of the requirement blocks come and go, for the
   *  `RequirementBlockView` `installTypedBlocks` mounts below, which the coverage marks of the
   *  live spec are drawn in. The Spec panel's document passes one; every other editor passes
   *  none, and then a requirement draws as every other typed block does. */
  requirementSlots?: RequirementSlots;
  /** The key of the frames of the editor's tables (`useEditorTableFrames`): each build reports
   *  its tables there, through the `tableFrame` the table part makes for it
   *  (`editorTableFrame`). An editor given none draws each table in ProseMirror's own view. */
  tableFrames?: EditorFramesKey;
  /** What a version-less picture's latest version is read through, for the `image` node view
   *  `installTypedBlocks` mounts below. The reading is the page's (`watchPicturePath`, bound to
   *  its query client), so a picture shares one summary read with the links and cards beside it;
   *  the caller passes it because only React holds that client. */
  watchPicture: WatchPicture;
};
export type CreateEditor = (root: HTMLElement, options: EditorOptions) => Promise<EditorHandle>;

// The editor library sits behind `import()` so the issue route ships none of it until a
// document mounts; `importWhenOnline` holds the retry policy for a chunk that fails offline.
// Every editor's mermaid blocks (the live document, a read-only one, a past version) draw through
// `requestMermaidDrawing`, in the Mermaid worker comments use, never on the page's thread, and every
// editor draws a GitHub line link alone in its paragraph with its lines under it
// (`gitHubSnippetPreviews`), as a rendered body does.
//
// Dispatch's own node views travel with it (`ask-block.ts`): they are written against the
// `DOMSerializer` and the views and plugins the editor's library exports, so a page that imported
// them to call them after the editor existed would parse a quarter of a megabyte of the editor's
// library before its first paint - which is the very thing this `import()` is here to prevent.
export const createEditor: CreateEditor = async (root, options) => {
  const [{ constructProofEditor, tableFrameNodeViews }, { installTypedBlocks }] =
    await importWhenOnline(() =>
      Promise.all([
        import("@legion/proof-editor"),
        import("./ask-block"),
        import("@legion/proof-editor/style.css"),
        // An editor's tables are framed by the table part as it builds (`editorTableFrame`).
        loadTablePart(),
      ])
    );
  // Each build reports its tables to the frames of its host's hook (`useEditorTableFrames`).
  const tableFrame = options.tableFrames && loadedTablePart().editorTableFrame(options.tableFrames);
  // `createProofEditor`'s two phases, run here so the caller holds the construction between
  // them (`onConstructed`).
  const construction = await constructProofEditor(root, {
    scrollerLabels: SCROLLER_LABELS,
    ...options,
    tableFrame,
    beforeBuild: (view) => {
      installTypedBlocks(
        view,
        options.blockSchema,
        options.onAskBlockHosts,
        options.watchPicture,
        options.anchoredBlock,
        options.askStateOf,
        options.requirementSlots,
        // The table frames' views go in the same direct map, so no view of the pane's thread
        // takes their place (`installTypedBlocks`).
        tableFrame === undefined ? undefined : { views: tableFrameNodeViews(view) }
      );
      options.beforeBuild?.(view);
    },
    drawMermaid: requestMermaidDrawing,
    highlightCode: requestCodeHighlighting,
    drawLinkPreview: gitHubSnippetPreviews,
  });
  // Binding shows the editor from its first batch, before the full build resolves.
  for (const [name, value] of Object.entries(editorAttributes)) {
    construction.view.dom.setAttribute(name, value);
  }
  options.onConstructed?.(construction);
  const handle = await construction.bind();
  window.__dispatchEditorHandles?.set(construction.view.dom, handle);
  return handle;
};

// A standalone Yjs document for an editor with no live connection (a historical version). It is
// the editor library's, loaded with it, since the editor that binds it follows at once.
export async function createDoc(): Promise<YDoc> {
  const { createProofDoc } = await importWhenOnline(() => import("@legion/proof-editor"));
  return createProofDoc();
}
