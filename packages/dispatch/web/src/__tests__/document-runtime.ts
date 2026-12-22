import type {
  BlockMark,
  DocumentJSON,
  EditorInsertHost,
  EditorReferencePicker,
  EditorReferences,
  PendingPicture,
  ReferenceInsertion,
  RetryPlace,
} from "@legion/proof-editor";
import { Awareness, Y } from "@legion/proof-editor/testing";
import type {
  ConnectionCallbacks,
  ConnectionStatus,
  DocumentConnection,
  PendingState,
  RefusalOutcome,
  SaveOutcome,
} from "@legion/proof-editor/transport";

import { installTypedBlocks } from "../features/doc/ask-block";
import type { ConnectDocument } from "../features/doc/connection";
import type {
  CreateEditor,
  EditorConstruction,
  EditorHandle,
  EditorOptions,
  StoredMark,
} from "../features/doc/editor";
import { editorAttributes } from "../features/doc/editor-attributes";
import type { DocumentRuntimeValue } from "../features/doc/runtime";

export interface FakeEditor {
  /** What the editor lets the reader do (`access`), as created or as the host last set it. */
  access: NonNullable<EditorOptions["access"]>;
  /** Each set of block marks the host handed the editor (`setBlockMarks`), in order. */
  blockMarks: BlockMark[][];
  /** How many times the host asked to comment on the selection. */
  commented: number;
  destroyed: boolean;
  /** The document the host drew with `setDocumentJSON`: the tree its server read, which the
   *  fake holds as it came rather than parsing anything. */
  documentJSON: DocumentJSON | undefined;
  focused: string[];
  markdown: string | undefined;
  focusedBlocks: string[];
  /** Each focus the host asked for (`focusMark` and `focusBlock`), in order: the mark's or the
   *  block's id, and whether that focus opens the folds that hide it (`reveal`, which the real
   *  editor reads as true unless the host passes false). Each answers, as the real one does,
   *  whether the editor draws its target: here, whether the root holds an element carrying the
   *  mark's `data-id` or the block's `data-block-id`, which a test draws itself. */
  focuses: { id: string; reveal: boolean }[];
  insertHost: EditorInsertHost | null | undefined;
  insertedPictures: [RetryPlace, PendingPicture][];
  insertPictureResult: boolean;
  removedPictures: string[];
  removePictureResult: RetryPlace | undefined;
  resolvedPictures: [string, string][];
  resolvePictureResult: boolean;
  options: EditorOptions;
  remoteMarks: Record<string, StoredMark>[];
  root: HTMLElement;
  /** What the host last handed the editor to draw its references with (`setReferences`), or
   *  undefined before it has handed it anything; the real plugin reads a block's text through
   *  `scan` and reports what it found through `onKeys`, which a test does in its place. */
  references: EditorReferences | null | undefined;
  /** Whether the host has shown the editor's root (`reveal`), which the real editor keeps
   *  hidden from creation until its first batch that holds a block, or until the host calls
   *  `reveal`. */
  revealed: boolean;
  /** What the host last handed the editor to host its reference picker with
   *  (`setReferencePicker`), or undefined before it has handed it anything; the real plugin
   *  reports the text before the caret through `onCaret` and offers it the document's keys,
   *  which a test does in its place. */
  referencePicker: EditorReferencePicker | null | undefined;
  /** Each save of the editor's unread input the host asked for (`saveInputBeforeTeardown`), in
   *  order: whether the editor's root still stood in the page then. */
  saves: boolean[];
  /** Each pick the host wrote into the document (`insertReference`), in order. */
  insertions: ReferenceInsertion[];
  /** Whether the fake view's selection is empty (a caret); a test sets it to select text. */
  selectionEmpty: boolean;
  /** The innermost block with an id that holds the selection, as `blockIdAtSelection` answers;
   *  a test sets it to copy a block link. */
  selectedBlock: string | null;
  /** The fake view's props bag, where `setProps` accumulates node views the host installs. */
  viewProps: Record<string, unknown>;
}

interface FakeConnection extends DocumentConnection {
  destroyed: boolean;
  /** What each `saved` answers of the store: none unsaved, unless a test says otherwise. */
  outcome: SaveOutcome;
  /** How many times the host asked the server to admit this connection again. */
  readmitted: number;
  /** How many times the host waited for this connection's edits to be saved rows (`saved`). */
  savedAsked: number;
}

export interface FakeDocumentRuntime {
  admit(readOnly: boolean): void;
  /** What the page asked of each connection it opened, in order. */
  callbacks: ConnectionCallbacks[];
  connections: FakeConnection[];
  editors: FakeEditor[];
  /** Holds each build `createEditor` starts until the answer is called: it hands its
   *  construction over (`onConstructed`) and is in `editors` from then, as the real editor is
   *  on the screen from its first batch, and it answers its handle once let go, as the real one
   *  answers after its last batch. */
  holdBuilds(): () => void;
  /** Holds each save of the editor's unread input the host asks for until the answer is called,
   *  as a real editor's save waits for its store to answer the write of that input. */
  holdSaves(): () => void;
  pending(state: PendingState): void;
  /** The server refuses the current socket because the stored document is outside the Proof
   * schema; a destroyed provider hears nothing more, so earlier connections are not told. */
  refuse(): void;
  /** The server refuses an update the current connection sent and closes its socket; `outcome`
   * is what the pending store's drop of the refused edits settles with. */
  refuseUpdate(outcome: Promise<RefusalOutcome>): void;
  runtime: DocumentRuntimeValue;
  status(state: ConnectionStatus): void;
  sync(): void;
  text: string;
}

/** The words of a document as JSON, its top-level blocks a line each: what the fake editor puts
 *  into its root for a document the host drew, as `setMarkdown` puts the markdown it was
 *  handed. */
function textOf(tree: DocumentJSON): string {
  if (tree.text !== undefined) return tree.text;
  return (tree.content ?? []).map(textOf).join(tree.type === "doc" ? "\n" : "");
}

/** The text of every run of `tree` carrying a mark of `type`, in document order: what a mark a
 *  host put into the document it drew reads over. */
export function markedText(tree: DocumentJSON | undefined, type: string): string[] {
  if (tree === undefined) return [];
  if (tree.marks?.some((mark) => mark.type === type) === true && tree.text !== undefined) {
    return [tree.text];
  }
  return (tree.content ?? []).flatMap((child) => markedText(child, type));
}

export function fakeDocumentRuntime(seed: { text?: string } = {}): FakeDocumentRuntime {
  const callbacks: ConnectionCallbacks[] = [];
  const connections: FakeConnection[] = [];
  const editors: FakeEditor[] = [];
  // What the builds `createEditor` starts wait for before they answer, while a test holds them.
  let held: Promise<void> | undefined;
  // What the saves of each editor's unread input wait for before they answer, while a test holds
  // them.
  let heldSaves: Promise<void> | undefined;
  const connect: ConnectDocument = (_artifactId, nextCallbacks) => {
    const doc = new Y.Doc();
    if (seed.text !== undefined) {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText(seed.text)]);
      doc.getXmlFragment("prosemirror").insert(0, [paragraph]);
    }
    const connection: FakeConnection = {
      awareness: new Awareness(doc),
      destroyed: false,
      destroy() {
        connection.destroyed = true;
      },
      doc,
      // The session reads `saved` again at each change a connection reports; this fake reports
      // none, so its reads are the saves a test asks for (`@legion/proof-editor/editing-session`).
      onUnsavedChanged: () => () => {},
      readmit() {
        connection.readmitted += 1;
      },
      outcome: { unsaved: [] },
      readmitted: 0,
      async saved() {
        connection.savedAsked += 1;
        return connection.outcome;
      },
      savedAsked: 0,
      unsavedRows: () => [],
    };
    callbacks.push(nextCallbacks);
    connections.push(connection);
    return connection;
  };
  const createEditor: CreateEditor = async (root, options) => {
    // The real editor's root is hidden from creation until its first batch that holds a block,
    // or until the host calls `reveal` (`@legion/proof-editor`'s `constructProofEditor` and
    // `reveal`), so the fake's is too: a host that never revealed its editor would otherwise be
    // the only one with nothing to show for it. It is an inline `display` set and removed again,
    // as the real one is, rather than a value read off the root and written back, which a second
    // creation in the same element would read as `none`.
    root.style.setProperty("display", "none");
    for (const [name, value] of Object.entries(editorAttributes)) {
      root.setAttribute(name, value);
    }
    const editor: FakeEditor = {
      access: options.access ?? "edit",
      blockMarks: [],
      commented: 0,
      destroyed: false,
      documentJSON: undefined,
      focused: [],
      focusedBlocks: [],
      focuses: [],
      insertHost: undefined,
      insertedPictures: [],
      insertPictureResult: false,
      insertions: [],
      markdown: undefined,
      options,
      remoteMarks: [],
      references: undefined,
      referencePicker: undefined,
      removedPictures: [],
      removePictureResult: undefined,
      resolvedPictures: [],
      resolvePictureResult: false,
      root,
      revealed: false,
      saves: [],
      selectionEmpty: true,
      selectedBlock: null,
      viewProps: { nodeViews: {} },
    };
    root.textContent = options.ydoc.getXmlFragment("prosemirror").toString();
    // The fake draws the whole document as its root's own text, so the root is the element whose
    // text the real editor's first text block mark names (`firstTextTimingPlugin`).
    if (options.firstTextTiming !== undefined) {
      root.setAttribute("elementtiming", options.firstTextTiming);
      options.onFirstText?.((root.textContent ?? "").trim() !== "");
    }
    const handle = {
      applyRemoteMarks(metadata: Record<string, StoredMark>) {
        editor.remoteMarks.push(metadata);
      },
      blockIdAtSelection() {
        return editor.selectedBlock;
      },
      commentOnSelection() {
        editor.commented += 1;
        return true;
      },
      destroy() {
        editor.destroyed = true;
        root.style.removeProperty("display");
      },
      focusBlock(blockId: string, options?: { reveal?: boolean }) {
        editor.focusedBlocks.push(blockId);
        editor.focuses.push({ id: blockId, reveal: options?.reveal ?? true });
        return [...root.querySelectorAll<HTMLElement>("[data-block-id]")].some(
          (element) => element.dataset.blockId === blockId
        );
      },
      focusMark(markId: string, options?: { reveal?: boolean }) {
        editor.focused.push(markId);
        editor.focuses.push({ id: markId, reveal: options?.reveal ?? true });
        return [...root.querySelectorAll<HTMLElement>("[data-id]")].some(
          (element) => element.dataset.id === markId
        );
      },
      getMarkdown: () => editor.markdown ?? root.textContent ?? "",
      markOffsets() {
        return new Map<string, number>();
      },
      removeMark() {},
      remarkMark() {
        return { refused: "gone" as const };
      },
      retypeMark() {
        return { refused: "missing" as const };
      },
      reveal() {
        editor.revealed = true;
        root.style.removeProperty("display");
      },
      setActiveBlocks() {},
      setBlockMarks(marks: readonly BlockMark[]) {
        editor.blockMarks.push([...marks]);
      },
      setActiveMarks() {},
      setDocumentJSON(tree: DocumentJSON) {
        editor.documentJSON = tree;
        root.textContent = textOf(tree);
      },
      setMarkdown(markdown: string) {
        editor.markdown = markdown;
        root.textContent = markdown;
      },
      setReferences(references: EditorReferences | null) {
        editor.references = references;
      },
      setReferencePicker(picker: EditorReferencePicker | null) {
        editor.referencePicker = picker;
      },
      insertReference(insertion: ReferenceInsertion) {
        editor.insertions.push(insertion);
        return true;
      },
      setInsertHost(host: EditorInsertHost | null) {
        editor.insertHost = host;
      },
      resolvePendingPicture(address: string, markdown: string) {
        editor.resolvedPictures.push([address, markdown]);
        return !editor.destroyed && editor.access === "edit" && editor.resolvePictureResult;
      },
      removePendingPicture(address: string) {
        editor.removedPictures.push(address);
        return !editor.destroyed && editor.access === "edit"
          ? editor.removePictureResult
          : undefined;
      },
      insertPendingPicture(place: RetryPlace, picture: PendingPicture) {
        editor.insertedPictures.push([place, picture]);
        return !editor.destroyed && editor.access === "edit" && editor.insertPictureResult;
      },
      setAccess(access: FakeEditor["access"]) {
        editor.access = access;
      },
      view: {
        dispatch() {},
        dom: root,
        get editable() {
          return editor.access === "edit";
        },
        hasFocus: () => root.ownerDocument.activeElement === root,
        props: editor.viewProps,
        setProps(next: Record<string, unknown>) {
          Object.assign(editor.viewProps, next);
        },
        state: {
          doc: { descendants() {} },
          selection: {
            get empty() {
              return editor.selectionEmpty;
            },
          },
        },
      },
    } as unknown as EditorHandle;
    // The real `createEditor` installs Dispatch's node views once the editor library has
    // loaded (`features/doc/editor.ts`); the fake stands in for that call too, so a test reads
    // the same `viewProps.nodeViews` the host would. The fake view holds no state to reconfigure,
    // so the refusal of a reading in an open ask (`askStateOf`) is not installed.
    installTypedBlocks(
      handle.view,
      options.blockSchema,
      options.onAskBlockHosts,
      options.watchPicture,
      options.anchoredBlock,
      undefined,
      options.requirementSlots
    );
    editors.push(editor);
    // The real `createEditor` hands its caller the construction before its build, which answers
    // the handle only after the last batch; the construction's calls are the handle's.
    const construction: EditorConstruction = {
      destroy: async () => {
        await handle.destroy();
      },
      saveInputBeforeTeardown: async (saved) => {
        editor.saves.push(root.isConnected);
        if (heldSaves !== undefined) await heldSaves;
        await saved();
      },
      setAccess: (access) => handle.setAccess(access),
      view: handle.view,
    };
    options.onConstructed?.(construction);
    if (held !== undefined) await held;
    return handle;
  };

  return {
    admit(readOnly) {
      for (const callback of callbacks) {
        callback.onAdmission(readOnly);
      }
    },
    callbacks,
    connections,
    editors,
    holdBuilds() {
      const hold = Promise.withResolvers<void>();
      held = hold.promise;
      return () => {
        if (held === hold.promise) held = undefined;
        hold.resolve();
      };
    },
    holdSaves() {
      const hold = Promise.withResolvers<void>();
      heldSaves = hold.promise;
      return () => {
        if (heldSaves === hold.promise) heldSaves = undefined;
        hold.resolve();
      };
    },
    pending(state) {
      for (const callback of callbacks) {
        callback.onPending(state);
      }
    },
    refuse() {
      callbacks.at(-1)?.onOutsideSchema();
    },
    refuseUpdate(outcome) {
      callbacks.at(-1)?.onUpdateRefused(outcome);
    },
    runtime: { createEditor, loadTransport: async () => connect },
    status(state) {
      for (const callback of callbacks) {
        callback.onStatus(state);
      }
    },
    sync() {
      for (const callback of callbacks) {
        callback.onSynced();
      }
    },
    text: seed.text ?? "",
  };
}
