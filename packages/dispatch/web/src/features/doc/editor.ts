import type {
  CreateProofEditorOptions,
  ProofEditorConstruction,
  ProofEditorHandle,
  StoredMark,
} from "@legion/proof-editor";
import type { Doc } from "yjs";

import type { BlockSchema } from "../../api/types";
import { requestMermaidDrawing } from "../refs/mermaid-diagrams";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { AnchoredBlock, AskStateOf } from "./ask-block";
import type { WatchPicture } from "./picture-view";
import { MARKS_MAP_NAME } from "./roots";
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
/** The editor as `createEditor` hands it to its host before the build (`onConstructed`); `bind`
 *  stays `createEditor`'s own. */
export type EditorConstruction = Omit<ProofEditorConstruction, "bind">;
export type EditorOptions = CreateProofEditorOptions & {
  /** Which block hosts a thread, and who to tell when its slot comes and goes, for the
   *  `AnchoredBlockView` `installTypedBlocks` mounts below. The reading pane passes one; a
   *  document's own page passes none, and then no such view is installed at all. */
  anchoredBlock?: AnchoredBlock;
  /** The server's read of the answer state of the ask each block shows, by block id, for the
   *  refusal of a reading in an ask it reads open (`readingsInOpenAsksPlugin`). A read-only
   *  editor, which takes no edit, passes none. */
  askStateOf?: AskStateOf;
  blockSchema: BlockSchema;
  /** The copy of a selection in the editor that covers a table the host froze through
   *  `tableFrame` (`editor-table-frames.tsx`): it writes what shows and answers true, or answers
   *  false, and ProseMirror's own copy stands. Read only with `tableFrame`. */
  copyShownTables?: (event: ClipboardEvent) => boolean;
  /** The document's decision blocks, in document order, whenever the set changes. */
  onAskBlockHosts: (hosts: readonly AskBlockHost[]) => void;
  /** Called once with the editor's construction, as it stands before its build draws a block.
   *  The handle comes only after the build's last batch, many tasks after the first batch
   *  showed the editor and began taking edits, so a host that tears the editor down or changes
   *  its access while the batches run does so through this (`destroy`, `setAccess`): a
   *  destroyed construction's build stops. */
  onConstructed?: (construction: EditorConstruction) => void;
  /** What a version-less picture's latest version is read through, for the `image` node view
   *  `installTypedBlocks` mounts below. The reading is the page's (`watchPicturePath`, bound to
   *  its query client), so a picture shares one summary read with the links and cards beside it;
   *  the caller passes it because only React holds that client. */
  watchPicture: WatchPicture;
};
export type CreateEditor = (root: HTMLElement, options: EditorOptions) => Promise<EditorHandle>;

export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  role: "textbox",
} as const;

// The editor library sits behind `import()` so the issue route ships none of it until a
// document mounts; `importWhenOnline` holds the retry policy for a chunk that fails offline.
// Every editor's mermaid blocks (the live document, a read-only one, a past version) draw through
// `requestMermaidDrawing`, in the Mermaid worker comments use, never on the page's thread.
//
// Dispatch's own node views travel with it (`ask-block.ts`): they are written against
// ProseMirror's `DOMSerializer`, `Plugin` and `PluginKey`, so a page that imported them to call
// them after the editor existed would parse a quarter of a megabyte of the editor's library
// before its first paint - which is the very thing this `import()` is here to prevent.
export const createEditor: CreateEditor = async (root, options) => {
  const [{ constructProofEditor, tableFrameNodeViews }, { installTypedBlocks }] =
    await importWhenOnline(() =>
      Promise.all([
        import("@legion/proof-editor"),
        import("./ask-block"),
        import("@legion/proof-editor/style.css"),
      ])
    );
  // `createProofEditor`'s two phases, run here so the caller holds the construction between
  // them (`onConstructed`).
  const construction = await constructProofEditor(root, {
    ...options,
    beforeBuild: (view) => {
      installTypedBlocks(
        view,
        options.blockSchema,
        options.onAskBlockHosts,
        options.watchPicture,
        options.anchoredBlock,
        options.askStateOf,
        // The table frames' views go in the same direct map, so no view of the pane's thread
        // takes their place (`installTypedBlocks`).
        options.tableFrame === undefined
          ? undefined
          : { copy: options.copyShownTables, views: tableFrameNodeViews(view) }
      );
      options.beforeBuild?.(view);
    },
    drawMermaid: requestMermaidDrawing,
  });
  options.onConstructed?.(construction);
  const handle = await construction.bind();
  for (const [name, value] of Object.entries(editorAttributes)) {
    handle.view.dom.setAttribute(name, value);
  }
  return handle;
};

// bindRemoteMarks projects the document's `marks` map into the editor now and after every
// transaction that changes it, and returns the unbinding. The projection waits for the end of the
// transaction: Yjs calls the map's observers before the deep observer through which y-prosemirror
// draws the same transaction's text, so projecting from the map's observer sees the text before
// the update and writes it back (a remote accept of a suggestion, arriving with its projection,
// reverts). The observer only notes that the map changed.
export function bindRemoteMarks(doc: Doc, handle: EditorHandle): () => void {
  const marks = doc.getMap(MARKS_MAP_NAME);
  const project = () => {
    handle.applyRemoteMarks(marks.toJSON() as Record<string, StoredMark>, {
      hydrateAnchors: false,
    });
  };
  let changed = false;
  const noteChange = () => {
    changed = true;
  };
  const projectChange = () => {
    if (changed) {
      changed = false;
      project();
    }
  };
  project();
  marks.observe(noteChange);
  doc.on("afterTransaction", projectChange);
  return () => {
    marks.unobserve(noteChange);
    doc.off("afterTransaction", projectChange);
  };
}

// A standalone Yjs document for an editor with no live connection (a historical version).
export async function createDoc(): Promise<Doc> {
  const { Doc } = await importWhenOnline(() => import("yjs"));
  return new Doc();
}
