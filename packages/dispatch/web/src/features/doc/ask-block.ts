import type { TableFrameNodeViews } from "@legion/proof-editor";
import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type {
  EditorView,
  NodeView,
  NodeViewConstructor,
  ViewMutationRecord,
} from "@milkdown/kit/prose/view";

import type { BlockSchema, BlockTypeSchema } from "../../api/types";
import { pictureNodeView, type WatchPicture } from "./picture-view";
import {
  type AskBlockHost,
  applyAskBlockShell,
  askShellSlots,
  renderAskBlockShell,
  renderTypedBlock,
} from "./typed-block-drawing";

/** The node view of a host-owned typed block other than `ask`: `renderTypedBlock`'s drawing,
 * under the block's id. It stamps `data-block-id` the way `AskBlockView` does, from the node's
 * attribute, since a value import from the editor library would pull the library out of
 * `editor.ts`'s lazy chunk into every page that loads this module. */
function typedBlockView(
  node: ProseMirrorNode,
  document: Document,
  type: BlockTypeSchema
): NodeView {
  const { dom, contentDOM } = DOMSerializer.renderSpec(document, renderTypedBlock(node, type));
  const blockId = node.attrs.blockId;
  if (typeof blockId === "string" && blockId !== "") {
    (dom as HTMLElement).dataset.blockId = blockId;
  }
  return { contentDOM, dom };
}

/** The next key a mounted node view's host is published under, for React keys. */
let nextHostKey = 0;

/**
 * A thread's host slot under the block it is anchored to: the element a React portal fills, and
 * which ProseMirror never reads back (`ignoreMutation`).
 */
export interface AnchoredBlockHost {
  readonly blockId: string;
  /** Stable per mounted view in the editor, for React keys. */
  readonly key: number;
  readonly slot: HTMLElement;
}

/** Which block hosts a thread, and who to tell when its slot comes and goes. */
export interface AnchoredBlock {
  readonly blockId: string;
  /** The live slot, or `undefined` once no view holds one: the block left the document, or the
   *  editor was torn down. */
  readonly onHostChange: (host: AnchoredBlockHost | undefined) => void;
}

/** Draws a node exactly as ProseMirror's own default view would: its schema's `toDOM`, which for
 * every block of the Proof schema is the one that stamps `data-block-id`
 * (`withBlockIdSpec` in `@legion/proof-editor`). Reading the spec rather than writing a drawing of
 * our own is what keeps a plain paragraph or heading drawn the way the document draws it. */
function renderBlockSpec(
  node: ProseMirrorNode,
  document: Document
): { dom: HTMLElement; contentDOM: HTMLElement | undefined } {
  const toDOM = node.type.spec.toDOM;
  if (toDOM === undefined) {
    throw new Error(`the ${node.type.name} block has no DOM spec of its own to draw`);
  }
  const { contentDOM, dom } = DOMSerializer.renderSpec(document, toDOM(node));
  return { contentDOM, dom: dom as HTMLElement };
}

/** The block `block` with the slot a thread about it portals into after it, in the one element
 *  that stands for both. */
function anchorThread(
  document: Document,
  blockId: string,
  block: HTMLElement
): { readonly anchor: HTMLElement; readonly slot: HTMLElement } {
  const slot = document.createElement("div");
  // `not-prose` keeps the editor's Typography off everything React renders into the slot, as
  // the decision shell's own slots do.
  slot.className = "not-prose";
  slot.contentEditable = "false";
  slot.dataset.dispatchThreadSlot = blockId;
  const anchor = document.createElement("div");
  anchor.dataset.dispatchThreadAnchor = blockId;
  anchor.append(block, slot);
  return { anchor, slot };
}

/**
 * The node view of a plain block - a paragraph, a heading, a quote - which has none today. It
 * draws the block by its own schema spec and, for the one block a thread is anchored to, wraps
 * that drawing beside a slot a React portal fills, so the thread is drawn inside the document
 * column directly below its block without a line of DOM being injected into the editor's own
 * tree. `AskBlockView` above says why a slot needs a node view: ProseMirror reads a DOM change
 * inside a spec-rendered node as a suspect edit and redraws the node from its state, which would
 * wipe the portal, so `ignoreMutation` excludes the slot and `stopEvent` keeps the composer's
 * keystrokes out of the editor's keymaps.
 *
 * Every other block of the type draws its spec and nothing else, which is what the default view
 * does: one node view per type is installed, and only the anchored block takes a slot.
 */
class AnchoredBlockView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  private readonly key = nextHostKey++;
  private readonly slot: HTMLElement | undefined;
  private node: ProseMirrorNode;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    blockId: string,
    private readonly registry: Map<number, AnchoredBlockHost>,
    private readonly publish: () => void
  ) {
    this.node = node;
    const drawn = renderBlockSpec(node, document);
    this.contentDOM = drawn.contentDOM;
    if (node.attrs.blockId !== blockId) {
      this.dom = drawn.dom;
      return;
    }
    const { anchor, slot } = anchorThread(document, blockId, drawn.dom);
    this.dom = anchor;
    this.slot = slot;
    this.registry.set(this.key, { blockId, key: this.key, slot });
    this.publish();
  }

  update(node: ProseMirrorNode): boolean {
    // The slot stays mounted, and the portal in it with it, while the block's own text changes;
    // a changed id, type or attribute is another block, which ProseMirror redraws.
    if (!node.sameMarkup(this.node)) {
      return false;
    }
    this.node = node;
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (this.slot?.contains(mutation.target) === true) {
      return true;
    }
    // ProseMirror's own rule for everything else (`NodeViewDesc.ignoreMutation`).
    return this.contentDOM === undefined && mutation.type !== "selection";
  }

  stopEvent(event: Event): boolean {
    return (
      this.slot !== undefined && event.target instanceof Node && this.slot.contains(event.target)
    );
  }

  destroy(): void {
    if (this.slot === undefined) {
      return;
    }
    this.registry.delete(this.key);
    this.publish();
  }
}

/**
 * The anchored block's view where that block is a table: the view of the table's frame
 * (`@legion/proof-editor`'s `tableFrameNodeViews`), and the thread's slot after the frame, as
 * `AnchoredBlockView` puts the slot after a plain block. All but the slot is the frame view's:
 * the table's content, its update, the mutations it reads and the events it keeps.
 */
class AnchoredTableView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | null | undefined;
  private readonly key = nextHostKey++;
  private readonly slot: HTMLElement;

  constructor(
    private readonly framed: NodeView,
    document: Document,
    private readonly blockId: string,
    private readonly registry: Map<number, AnchoredBlockHost>,
    private readonly publish: () => void
  ) {
    this.contentDOM = framed.contentDOM;
    const { anchor, slot } = anchorThread(document, blockId, framed.dom as HTMLElement);
    this.dom = anchor;
    this.slot = slot;
    this.registry.set(this.key, { blockId, key: this.key, slot });
    this.publish();
  }

  update(...args: Parameters<NonNullable<NodeView["update"]>>): boolean {
    // A table under another id is another block, which ProseMirror redraws.
    const [node] = args;
    return node.attrs.blockId === this.blockId && (this.framed.update?.(...args) ?? false);
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    return this.slot.contains(mutation.target) || (this.framed.ignoreMutation?.(mutation) ?? false);
  }

  stopEvent(event: Event): boolean {
    return (
      (event.target instanceof Node && this.slot.contains(event.target)) ||
      (this.framed.stopEvent?.(event) ?? false)
    );
  }

  destroy(): void {
    this.registry.delete(this.key);
    this.publish();
    this.framed.destroy?.();
  }
}

/** The decision block's ProseMirror node view. It owns only the shell — `renderAskBlockShell`'s
 * drawing, the same spec the text engine draws: the card frame with its urgency accent and tint,
 * a header slot, the content hole, and a footer slot — and hands the slots to React through the
 * host registry; `AskBlockCard` renders everything a reader sees in them. Two things make a plain
 * `toDOM` spec unusable here and justify the node view: ProseMirror treats DOM changes inside a
 * spec-rendered node as a suspect edit and redraws the node from its state (wiping a portal and
 * the reader's half-made choice), so `ignoreMutation` excludes the slots; and the slots are
 * `contenteditable="false"` with `stopEvent` keeping keystrokes in the answer controls away from
 * the editor's keymaps. */
class AskBlockView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement;
  private readonly header: HTMLElement;
  private readonly footer: HTMLElement;
  private readonly key = nextHostKey++;
  private node: ProseMirrorNode;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    private readonly registry: Map<number, AskBlockHost>,
    private readonly publish: () => void
  ) {
    this.node = node;
    const { dom } = DOMSerializer.renderSpec(document, renderAskBlockShell(node));
    this.dom = dom as HTMLElement;
    const slots = askShellSlots(this.dom);
    if (slots === undefined) {
      throw new Error("the decision shell has no header, content or footer slot");
    }
    this.contentDOM = slots.content;
    this.header = slots.header;
    this.footer = slots.footer;
    this.applyShell();
    this.register();
  }

  private applyShell(): void {
    // The block's identity is the editor's alone (`renderAskBlockShell` says why).
    const blockId = String(this.node.attrs.blockId);
    this.dom.dataset.blockId = blockId;
    this.dom.dataset.dispatchAskBlock = blockId;
    applyAskBlockShell(this.dom, this.contentDOM, this.node);
  }

  private register(): void {
    this.registry.set(this.key, {
      footer: this.footer,
      header: this.header,
      key: this.key,
      node: this.node,
    });
    this.publish();
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) {
      return false;
    }
    // The content hole stays mounted; only the shell and the card re-render.
    this.node = node;
    this.applyShell();
    this.register();
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    return !this.contentDOM.contains(mutation.target);
  }

  stopEvent(event: Event): boolean {
    return event.target instanceof Node && !this.contentDOM.contains(event.target);
  }

  destroy(): void {
    this.registry.delete(this.key);
    this.publish();
  }
}

/** The document position of the `ask` node the selection head sits inside, or undefined when
 * the caret is outside every decision block. */
export function editingAskBlockPos(state: EditorState): number | undefined {
  const $from = state.selection.$from;
  for (let depth = $from.depth; depth > 0; depth -= 1) {
    if ($from.node(depth).type.name === "ask") {
      return $from.before(depth);
    }
  }
  return undefined;
}

/** Marks the decision block the caret is inside with `data-dispatch-ask-editing="true"` and
 * clears it from every other, on each state update. The rows in the card render a block's options
 * for everyone; the source `- Option: description` list is the only place a human edits them, so
 * `styles.css` shows it only on the marked block — click into the question and the source appears
 * under it; click anywhere else in the document and it folds away. */
export const askBlockEditingPlugin = new Plugin({
  key: new PluginKey("dispatch-ask-block-editing"),
  view: (view) => {
    let marked: HTMLElement | undefined;
    const mark = (current: EditorView): void => {
      const pos = editingAskBlockPos(current.state);
      const target = pos === undefined ? null : current.nodeDOM(pos);
      const next = target instanceof HTMLElement ? target : undefined;
      if (marked !== undefined && marked !== next) {
        delete marked.dataset.dispatchAskEditing;
      }
      if (next !== undefined) {
        next.dataset.dispatchAskEditing = "true";
      }
      marked = next;
    };
    mark(view);
    return {
      destroy: () => {
        if (marked !== undefined) {
          delete marked.dataset.dispatchAskEditing;
        }
      },
      update: mark,
    };
  },
});

/** The answer state the server reads of the ask a block shows, by the block's id (the asks of
 *  the document's owner, `servedAskOf`), or undefined while it reads none. */
export type AskStateOf = (blockId: string) => string | undefined;

/** Each reading of `doc` that stands in an ask block whose ask `askStateOf` reads open, by the
 *  ask block's id and the reading's. */
export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  const found = new Set<string>();
  doc.descendants((node) => {
    if (node.type.name !== "ask") {
      return true;
    }
    const ask = String(node.attrs.blockId);
    if (askStateOf(ask) === "open") {
      node.forEach((child) => {
        if (child.type.name === "reading") {
          found.add(`${ask}/${String(child.attrs.blockId)}`);
        }
      });
    }
    return false;
  });
  return found;
}

/** Refuses a local edit that leaves a reading in an ask the server reads as open, which it did
 *  not stand in before: a reading reads a decision, and an ask is one only once a person answers
 *  it, which the server holds on the ask alone, so the editor reads the ask's state from the
 *  server (`askStateOf`) rather than from the block. A remote update (y-prosemirror's sync,
 *  `y-sync$`) is never refused: the server settles what another writer wrote. */
export function readingsInOpenAsksPlugin(askStateOf: AskStateOf): Plugin {
  return new Plugin({
    key: new PluginKey("dispatch-readings-in-open-asks"),
    filterTransaction: (transaction, state) => {
      if (!transaction.docChanged || transaction.getMeta("y-sync$") !== undefined) {
        return true;
      }
      const before = readingsInOpenAsks(state.doc, askStateOf);
      for (const reading of readingsInOpenAsks(transaction.doc, askStateOf)) {
        if (!before.has(reading)) {
          return false;
        }
      }
      return true;
    },
  });
}

/** The node types of a GFM table: the table, its header row and rows, its header cells and
 *  cells. No `AnchoredBlockView` takes one: the table and its header cells keep the views of its
 *  frame, and its rows and cells ProseMirror's own. */
const TABLE_TYPES: Readonly<Record<string, true>> = {
  table: true,
  table_cell: true,
  table_header: true,
  table_header_row: true,
  table_row: true,
};

/** What an editor made with the table frames (`@legion/proof-editor`'s `tableFrame`) installs
 *  with its typed blocks. */
export interface TypedBlockTables {
  /** The views of a table and its header cells (`tableFrameNodeViews`), for the direct map. */
  readonly views: TableFrameNodeViews;
  /** Writes the copy of a selection in the editor's content that covers a table the host froze,
   *  and answers whether it did; ProseMirror's own copy stands where it did not. */
  readonly copy: ((event: ClipboardEvent) => boolean) | undefined;
}

/** Installs the document's typed blocks in the editor: `AskBlockView` for every `ask` node,
 * reporting the live set of hosts (in document order) whenever it changes,
 * `renderTypedBlock`'s node view for every other type in the block schema, `pictureNodeView` for
 * every `image` node (a picture whose source is a Dispatch reference draws from its version's
 * bytes route, a version-less one from its latest version's, which `watchPicture` reports), while
 * keeping the library's other node views, and `askBlockEditingPlugin`. Call once per editor,
 * right after it is created.
 *
 * With `tables`, the views of each table's frame and header cells join the same map, and a
 * plugin hands the copy of a frozen table to `tables.copy`.
 *
 * With `anchoredBlock`, every plain block type of the editor's schema that has no node view yet -
 * a paragraph, a heading, a quote, a list - takes `AnchoredBlockView`, which gives the one block
 * that `anchoredBlock` names a slot for a thread and draws every other block of those types by
 * its own spec, exactly as the default view does; a table, its rows and its cells never do, and
 * an anchored table takes its slot after its frame (`AnchoredTableView`). Without it nothing
 * changes: the document's own page installs no such view at all. */
export function installTypedBlocks(
  view: EditorView,
  blockSchema: BlockSchema,
  onHostsChange: (hosts: readonly AskBlockHost[]) => void,
  watchPicture: WatchPicture,
  anchoredBlock?: AnchoredBlock,
  askStateOf?: AskStateOf,
  tables?: TypedBlockTables
): void {
  const registry = new Map<number, AskBlockHost>();
  const publish = () => {
    onHostsChange(
      [...registry.values()].sort((left, right) =>
        left.header.compareDocumentPosition(right.header) & Node.DOCUMENT_POSITION_FOLLOWING
          ? -1
          : 1
      )
    );
  };
  const nodeViews: Record<string, NodeViewConstructor> = {
    ...view.props.nodeViews,
    ...Object.fromEntries(
      blockSchema.types
        .filter((type) => type.name !== "ask")
        .map((type) => [
          type.name,
          (node: ProseMirrorNode) => typedBlockView(node, view.dom.ownerDocument, type),
        ])
    ),
    ask: (node: ProseMirrorNode) =>
      new AskBlockView(node, view.dom.ownerDocument, registry, publish),
    image: pictureNodeView(view, watchPicture),
    ...tables?.views,
  };
  if (anchoredBlock !== undefined) {
    const anchored = new Map<number, AnchoredBlockHost>();
    // One block of the document carries the slot, so the newest published host is the only live
    // one; a redraw that mounts the next view before destroying the last leaves it last either
    // way.
    const publishAnchored = () => anchoredBlock.onHostChange([...anchored.values()].at(-1));
    const framedTable = tables?.views.table;
    if (framedTable !== undefined) {
      nodeViews.table = (node, editorView, getPos, decorations, innerDecorations) => {
        const framed = framedTable(node, editorView, getPos, decorations, innerDecorations);
        return node.attrs.blockId === anchoredBlock.blockId
          ? new AnchoredTableView(
              framed,
              view.dom.ownerDocument,
              anchoredBlock.blockId,
              anchored,
              publishAnchored
            )
          : framed;
      };
    }
    for (const type of Object.values(view.state.schema.nodes)) {
      if (!type.isBlock || type.name === "doc" || type.spec.toDOM === undefined) {
        continue;
      }
      if (type.name in nodeViews || TABLE_TYPES[type.name] === true) {
        continue;
      }
      nodeViews[type.name] = (node: ProseMirrorNode) =>
        new AnchoredBlockView(
          node,
          view.dom.ownerDocument,
          anchoredBlock.blockId,
          anchored,
          publishAnchored
        );
    }
  }
  const plugins = [...(view.props.plugins ?? []), askBlockEditingPlugin];
  const copy = tables?.copy;
  if (copy !== undefined) {
    // The copy of a selection in the editor's content that covers a frozen table is the host's,
    // with the rows that show, in their order: ProseMirror's own copy writes the table in the
    // order of the document, rows the reader does not see. A copy from inside a frame's copied
    // rows never reaches ProseMirror (the table view's `stopEvent`); the frame hears it itself.
    plugins.push(
      new Plugin({ props: { handleDOMEvents: { copy: (_view, event) => copy(event) } } })
    );
  }
  view.setProps({ nodeViews, plugins });
  // A transaction filter is a state plugin's, so the refusal joins the state's plugins.
  if (askStateOf !== undefined) {
    view.updateState(
      view.state.reconfigure({
        plugins: [...view.state.plugins, readingsInOpenAsksPlugin(askStateOf)],
      })
    );
  }
}
