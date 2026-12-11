import {
  constructProofEditor,
  createProofDoc,
  type DocumentJSON,
  type EditorView,
  type ProofEditorConstruction,
  type ProseMirrorNode,
  TextSelection,
} from "@legion/proof-editor";
import { documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";

import { type CaretRequest, NODE_EDITOR_WORDS, type NodeContent } from "./node-editor-state";

export interface RichSnapshot {
  readonly content: NodeContent;
  readonly document: DocumentJSON;
}

interface RichMerge extends RichSnapshot {
  readonly persistedDocument: DocumentJSON;
  readonly stored: boolean;
}

export interface RichNodeEditor {
  readonly view: EditorView;
  snapshot(): RichSnapshot;
  parse(content: NodeContent): ProseMirrorNode;
  /** A non-history remote transaction maps local undo and selection through the change. */
  merge(base: NodeContent, remote: NodeContent): RichMerge | null;
  focus(caret: CaretRequest): void;
  setEditable(editable: boolean): void;
  destroy(): Promise<void>;
}

interface RichEditorOptions {
  readonly content: NodeContent;
  readonly draft: DocumentJSON | null;
  readonly onChange: (snapshot: RichSnapshot) => void;
  readonly onKeyDown: (event: KeyboardEvent) => boolean;
  readonly onCompositionEnd: () => void;
  readonly onBlur: (event: FocusEvent) => void;
  readonly onConstructed: (construction: ProofEditorConstruction) => void;
}

// One parser for all node editors, loaded only on entry. Its trees are rebuilt against the
// mounted view's schema: ProseMirror node types from two schemas are not interchangeable.
let parser: Promise<HeadlessProofEditor> | undefined;
let blockNumber = 0;

interface ContentReplacement {
  readonly from: number;
  readonly to: number;
  readonly size: number;
}

function difference(before: ProseMirrorNode, after: ProseMirrorNode) {
  const from = before.content.findDiffStart(after.content);
  if (from === null) return null;
  const end = before.content.findDiffEnd(after.content);
  const overlap = from - Math.min(end?.a ?? from, end?.b ?? from);
  const to = (end?.a ?? from) + Math.max(0, overlap);
  const insertedTo = (end?.b ?? from) + Math.max(0, overlap);
  const slice = after.slice(from, insertedTo);
  return { from, to, slice, size: slice.size };
}

function positionAfter(
  position: number,
  edit: ContentReplacement,
  after: boolean
): number {
  if (position < edit.from || (position === edit.from && !after)) return position;
  if (position > edit.to || (position === edit.to && after)) {
    return position + edit.size - (edit.to - edit.from);
  }
  return after ? edit.from + edit.size : edit.from;
}

/** Keep every change inside this node's scroll box, never scroll its outline or the window. */
function scrollCaret(view: EditorView): boolean {
  const box = view.dom.getBoundingClientRect();
  const point = view.coordsAtPos(view.state.selection.head);
  if (point.top < box.top) view.dom.scrollTop -= box.top - point.top;
  else if (point.bottom > box.bottom) view.dom.scrollTop += point.bottom - box.bottom;
  return true;
}

/** The offset used by pointer entry counts the rendered words, including an atom's label. */
function positionAtOffset(view: EditorView, offset: number): number {
  const walker = view.dom.ownerDocument.createTreeWalker(view.dom, 4);
  let remaining = offset;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const length = node.textContent?.length ?? 0;
    if (remaining <= length) return view.posAtDOM(node, Math.max(0, remaining), remaining ? 1 : -1);
    remaining -= length;
  }
  return TextSelection.atEnd(view.state.doc).head;
}

/** A fresh Y.Doc belongs to this node view alone. It is not a document-room connection, and
 * only NodeEditorTransport sends snapshots. Construction is exposed so an unmount during the
 * asynchronous build can destroy it before binding finishes. */
export async function createRichNodeEditor(
  root: HTMLElement,
  options: RichEditorOptions
): Promise<RichNodeEditor> {
  parser ??= createHeadlessProof({ blockId: () => `node-text-${++blockNumber}` });
  const markdown = await parser;
  const ydoc = createProofDoc();
  let construction: ProofEditorConstruction | undefined;
  try {
    construction = await constructProofEditor(root, {
      access: "edit",
      awareness: null,
      beforeBuild: (view) => view.setProps({ editable: () => false }),
      heatMapMode: "hidden",
      proofMarks: false,
      undo: "local",
      user: { color: "#0369a1", name: "" },
      ydoc,
    });
    options.onConstructed(construction);
    const handle = await construction.bind();
    const { view } = handle;
    if (view.isDestroyed) {
      throw new Error("The editor was closed before it opened.");
    }
    const parse = (content: NodeContent): ProseMirrorNode => {
      let tree = content;
      if (typeof tree === "string") {
        blockNumber = 0;
        tree = markdown.parseMarkdown(tree).toJSON() as DocumentJSON;
      }
      return documentFromJSON(
        view.state.schema,
        tree.type === "doc" ? tree : { type: "doc", content: [tree] }
      );
    };
    const structured = typeof options.content !== "string";
    const snapshot = (): RichSnapshot => {
      const document = view.state.doc.toJSON() as DocumentJSON;
      return { content: structured ? document : handle.getMarkdown(), document };
    };
    let importing = true;
    const domEvents = view.props.handleDOMEvents;
    const attributes = view.props.attributes;
    const keyDown = view.props.handleKeyDown;
    view.setProps({
      attributes: (state) => ({
        ...(typeof attributes === "function" ? attributes(state) : attributes),
        "aria-label": NODE_EDITOR_WORDS.box,
        "aria-multiline": "true",
        "data-node-editor-box": "",
        role: "textbox",
        spellcheck: "true",
      }),
      dispatchTransaction(transaction) {
        const before = view.state.doc;
        const applied = view.state.applyTransaction(transaction);
        view.updateState(applied.state);
        if (!importing && !before.eq(view.state.doc)) options.onChange(snapshot());
      },
      handleDOMEvents: {
        ...domEvents,
        blur(editorView, event) {
          const taken = domEvents?.blur?.(editorView, event);
          options.onBlur(event);
          return taken ?? false;
        },
        compositionend(editorView, event) {
          const taken = domEvents?.compositionend?.(editorView, event);
          // ProseMirror finishes reading the composed DOM before the session sends a write.
          setTimeout(options.onCompositionEnd, 0);
          return taken ?? false;
        },
      },
      handleKeyDown(editorView, event) {
        if (options.onKeyDown(event)) return true;
        return keyDown?.(editorView, event) ?? false;
      },
      handleScrollToSelection: scrollCaret,
    });
    const document = parse(options.draft ?? options.content);
    view.dispatch(
      view.state.tr
        .replaceWith(0, view.state.doc.content.size, document.content)
        .setMeta("addToHistory", false)
    );
    importing = false;
    Object.assign(view.dom.style, {
      font: "inherit",
      height: "100%",
      margin: "0",
      maxWidth: "none",
      minHeight: "0",
      overflowWrap: "anywhere",
      overflowY: "auto",
      overscrollBehavior: "contain",
      padding: "0",
    });
    if (view.dom.parentElement !== null) view.dom.parentElement.style.height = "100%";
    handle.reveal();
    return {
      view,
      snapshot,
      parse,
      merge(base, remote) {
        const before = parse(base);
        const latest = parse(remote);
        const change = difference(before, latest);
        if (change !== null) {
          const own = difference(before, view.state.doc);
          // An overlapping snapshot must not overwrite the local draft or its precondition.
          const overlaps = own !== null && (
            Math.max(own.from, change.from) < Math.min(own.to, change.to) ||
            (own.from === own.to && change.from < own.from && own.from < change.to) ||
            (change.from === change.to && own.from < change.from && change.from < own.to)
          );
          if (overlaps) return null;
          const insertion = change.from === change.to;
          const from = own === null ? change.from : positionAfter(change.from, own, !insertion);
          let to = change.to;
          if (own !== null) {
            to = insertion ? from : Math.max(from, positionAfter(change.to, own, false));
          }
          importing = true;
          try {
            view.dispatch(
              view.state.tr.replace(from, to, change.slice).setMeta("addToHistory", false)
            );
          } finally {
            importing = false;
          }
        }
        return {
          ...snapshot(),
          persistedDocument: latest.toJSON() as DocumentJSON,
          stored: view.state.doc.eq(latest),
        };
      },
      focus(caret) {
        if (view.isDestroyed) return;
        const selection =
          caret === "end"
            ? TextSelection.atEnd(view.state.doc)
            : TextSelection.near(view.state.doc.resolve(positionAtOffset(view, caret)));
        view.dispatch(view.state.tr.setSelection(selection).setMeta("addToHistory", false));
        view.focus();
      },
      setEditable(editable) {
        handle.setAccess(editable ? "edit" : "read");
      },
      async destroy() {
        await handle.destroy();
        ydoc.destroy();
      },
    };
  } catch (error) {
    await construction?.destroy();
    ydoc.destroy();
    throw error;
  }
}
