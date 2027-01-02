import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import type {
  BlockMark,
  CursorPlace,
  CursorReturn,
  DocumentJSON,
  EditorInsertHost,
  EditorLineHosts,
  EditorReferencePicker,
  EditorReferences,
  PendingPicture,
  ReferenceInsertion,
  RetryPlace,
} from "@legion/proof-editor";
import { createDisplaySchema, type Schema } from "@legion/proof-editor/display";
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
import { uniquePrefixMatch } from "../features/refs/text-references";

const viewSchemas = new WeakMap<EditorOptions["blockSchema"], Promise<Schema>>();

export interface FakeEditor {
  access: NonNullable<EditorOptions["access"]>;
  blockMarks: BlockMark[][];
  commented: number;
  destroyed: boolean;
  documentJSON: DocumentJSON | undefined;
  focused: string[];
  markdown: string | undefined;
  focusedBlocks: string[];
  focuses: { id: string; reveal: boolean }[];
  insertHost: EditorInsertHost | null | undefined;
  insertedPictures: [RetryPlace, PendingPicture][];
  insertPictureResult: boolean;
  cursorReturns: CursorReturn;
  returnedCursors: { readonly place: CursorPlace; readonly reveal: boolean }[];
  removedPictures: string[];
  lineHosts: EditorLineHosts | null | undefined;
  removePictureResult: RetryPlace | undefined;
  resolvedPictures: [string, string][];
  resolvePictureResult: boolean;
  options: EditorOptions;
  remoteMarks: Record<string, StoredMark>[];
  root: HTMLElement;
  references: EditorReferences | null | undefined;
  revealed: boolean;
  referencePicker: EditorReferencePicker | null | undefined;
  saves: boolean[];
  insertions: ReferenceInsertion[];
  selectionEmpty: boolean;
  selectedBlock: string | null;
  viewProps: Record<string, unknown>;
  zoomed: string | null;
}

interface FakeConnection extends DocumentConnection {
  destroyed: boolean;
  outcome: SaveOutcome;
  readmitted: number;
  reconnected: number;
  savedAsked: number;
}

export interface FakeDocumentRuntime {
  admit(readOnly: boolean): void;
  callbacks: ConnectionCallbacks[];
  connections: FakeConnection[];
  editors: FakeEditor[];
  holdBuilds(): () => void;
  holdSaves(): () => void;
  pending(state: PendingState): void;
  refuse(): void;
  refuseUpdate(outcome: Promise<RefusalOutcome>): void;
  runtime: DocumentRuntimeValue;
  status(state: ConnectionStatus): void;
  sync(): void;
  text: string;
}

function textOf(tree: DocumentJSON): string {
  if (tree.text !== undefined) return tree.text;
  return (tree.content ?? []).map(textOf).join(tree.type === "doc" ? "\n" : "");
}

export function markedText(tree: DocumentJSON | undefined, type: string): string[] {
  if (tree === undefined) return [];
  if (tree.marks?.some((mark) => mark.type === type) === true && tree.text !== undefined) {
    return [tree.text];
  }
  return (tree.content ?? []).flatMap((child) => markedText(child, type));
}

export function fakeDocumentRuntime(
  seed: { cursorReturns?: CursorReturn; editableText?: boolean; text?: string } = {}
): FakeDocumentRuntime {
  const callbacks: ConnectionCallbacks[] = [];
  const connections: FakeConnection[] = [];
  const editors: FakeEditor[] = [];
  let held: Promise<void> | undefined;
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
      onUnsavedChanged: () => () => {},
      readmit() {
        connection.readmitted += 1;
      },
      reconnect() {
        connection.reconnected += 1;
      },
      outcome: { unsaved: [] },
      readmitted: 0,
      reconnected: 0,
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
    let viewSchema: Schema | undefined;
    if (options.onConstructed === undefined || options.anchoredBlock !== undefined) {
      let schema = viewSchemas.get(options.blockSchema);
      if (schema === undefined) {
        schema = createDisplaySchema({ blockSchema: options.blockSchema });
        viewSchemas.set(options.blockSchema, schema);
      }
      viewSchema = await schema;
    }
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
      cursorReturns: seed.cursorReturns ?? "back",
      insertPictureResult: false,
      lineHosts: undefined,
      insertions: [],
      returnedCursors: [],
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
      zoomed: null,
    };
    const takeText = () => {
      if (seed.editableText !== true) return;
      root.classList.add("ProseMirror");
      root.tabIndex = 0;
      const takes = !editor.destroyed && editor.access === "edit";
      root.contentEditable = String(takes);
      if (!takes) root.blur();
    };
    takeText();
    root.textContent = options.ydoc.getXmlFragment("prosemirror").toString();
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
        takeText();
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
      zoom(address: string | null) {
        const ids = [...root.querySelectorAll<HTMLElement>("[data-block-id]")].map(
          (element) => element.dataset.blockId ?? ""
        );
        editor.zoomed =
          address === null
            ? null
            : isIdPrefix(address)
              ? (uniquePrefixMatch(ids, address) ?? null)
              : ids.includes(address)
                ? address
                : null;
        return editor.zoomed;
      },
      zoomedBlock() {
        return editor.zoomed;
      },
      zoomActive() {
        return editor.zoomed !== null;
      },
      zoomShows(blockId: string | null) {
        return editor.zoomed === null || blockId === editor.zoomed;
      },
      setDocumentName() {},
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
      setLineHosts(hosts: EditorLineHosts | null) {
        editor.lineHosts = hosts;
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
        takeText();
      },
      returnCursor(place: CursorPlace, { reveal }: { reveal: boolean }) {
        if (editor.destroyed || editor.access !== "edit") return "later";
        editor.returnedCursors.push({ place, reveal });
        if (editor.cursorReturns === "back") root.focus();
        return editor.cursorReturns;
      },
      focusComment: () => root.focus({ preventScroll: true }),
      linkAtCaret: () => null,
      openLinkAtCaret: () => false,
      view: {
        coordsAtPos: () => root.getBoundingClientRect(),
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
        someProp(name: string, read: (value: unknown) => unknown) {
          const value = editor.viewProps[name];
          return value === undefined ? undefined : read(value);
        },
        state: {
          doc: { descendants() {} },
          schema: viewSchema,
          selection: {
            get empty() {
              return editor.selectionEmpty;
            },
          },
        },
      },
    } as unknown as EditorHandle;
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
    const construction: EditorConstruction = {
      cursorPlace: () => {
        const at = editors.length;
        return { anchor: at, anchorBlock: null, head: at, headBlock: null, type: "text" };
      },
      destroy: async () => {
        await handle.destroy();
      },
      saveInputBeforeTeardown: async (saved) => {
        editor.saves.push(root.isConnected);
        if (heldSaves !== undefined) await heldSaves;
        await saved();
      },
      closeLinkBox: () => {},
      returnCursor: handle.returnCursor,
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

export function runtimeWithBlocks(blockIds: readonly string[]): FakeDocumentRuntime {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const createEditor = fake.runtime.createEditor;
  return {
    ...fake,
    runtime: {
      ...fake.runtime,
      createEditor: async (root, options) => {
        const handle = await createEditor(root, options);
        root.innerHTML = blockIds.map((id) => `<p data-block-id="${id}">a block</p>`).join("");
        return handle;
      },
    },
  };
}
