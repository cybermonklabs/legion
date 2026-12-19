import type {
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
import { requestMermaidDrawing } from "../refs/mermaid-diagrams";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { RequirementSlots } from "./ask-block";
import { countDocumentWork } from "./document-counters";
import { editorAttributes } from "./editor-attributes";
import { loadEditorStyles } from "./editor-styles";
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

/** Whether `view` takes edits, has the focus and holds a selection: where a document's chords for
 *  the selection (Comment, Define) act. A read-only or historical document cannot hold focus. */
export function editingSelection(view: EditorHandle["view"] | undefined): boolean {
  return view?.editable === true && view.hasFocus() && !view.state.selection.empty;
}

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
export type EditorOptions = CreateProofEditorOptions & {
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
  const [{ constructProofEditor }, { installTypedBlocks }] = await importWhenOnline(() =>
    Promise.all([import("@legion/proof-editor"), import("./ask-block"), loadEditorStyles()])
  );
  // `createProofEditor`'s two phases, run here so the caller holds the construction between
  // them (`onConstructed`).
  const construction = await constructProofEditor(root, {
    scrollerLabels: SCROLLER_LABELS,
    ...options,
    beforeBuild: (view) => {
      installTypedBlocks(
        view,
        options.blockSchema,
        options.onAskBlockHosts,
        options.watchPicture,
        options.askStateOf,
        options.requirementSlots
      );
      options.beforeBuild?.(view);
    },
    drawMermaid: requestMermaidDrawing,
    highlightCode: requestCodeHighlighting,
    drawLinkPreview: gitHubSnippetPreviews,
  });
  countDocumentWork("editor");
  // Binding shows the editor from its first batch, before the full build resolves.
  for (const [name, value] of Object.entries(editorAttributes)) {
    construction.view.dom.setAttribute(name, value);
  }
  options.onConstructed?.(construction);
  const handle = await construction.bind();
  window.__dispatchEditorHandles?.set(construction.view.dom, handle);
  return handle;
};

// A standalone Yjs document for an editor with no live connection.
export async function createDoc(): Promise<YDoc> {
  const { createProofDoc } = await importWhenOnline(() => import("@legion/proof-editor"));
  const doc = createProofDoc();
  countDocumentWork("ydoc");
  return doc;
}
