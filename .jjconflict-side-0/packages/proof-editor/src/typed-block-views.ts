/**
 * The node views and plugins a host installs over the document's typed blocks that need nothing of
 * the host's own: the node view a block with slots for React takes (`SlottedBlockView`) and each
 * of its slots (`portalSlot`), the slot under the block a thread is anchored to
 * (`AnchoredBlockView`), the mark on the decision block the caret is inside
 * (`askBlockEditingPlugin`), and the refusal of a reading in an ask the server reads open
 * (`readingsInOpenAsksPlugin`). Dispatch installs them with its own decision-block, requirement and
 * typed-block views (`features/doc/ask-block.ts`).
 */

import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import {
  Decoration,
  DecorationSet,
  type EditorView,
  type NodeView,
  type NodeViewConstructor,
  type ViewMutationRecord,
} from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/** The next key an editor's anchored host, or an anchored view's registry entry, takes. */
let nextHostKey = 0;

/**
 * A thread's host slot under the block it is anchored to: the element a React portal fills, and
 * which ProseMirror never reads back (`ignoreMutation`).
 */
export interface AnchoredBlockHost {
  readonly blockId: string;
  /** Stable across block moves, so React keeps the thread mounted. */
  readonly key: number;
  readonly slot: HTMLElement;
}

/** Which block hosts a thread, and who to tell when its slot comes and goes. */
export interface AnchoredBlock {
  readonly blockId: string | undefined;
  /** The live slot, or `undefined` when its block is absent, cleared or torn down. */
  readonly onHostChange: (host: AnchoredBlockHost | undefined) => void;
  /** Receives the live editor's mover, including while its document is still being built. */
  readonly onReady?: (setBlockId: (blockId: string | undefined) => void) => void;
}

/** Draws a node exactly as ProseMirror's own default view would: its schema's `toDOM`, which for
 * every block of the Proof schema is the one that stamps `data-block-id` (`withBlockIdSpec` in
 * `./editor/schema/block-ids.ts`). Reading the spec rather than writing a drawing of our own is
 * what keeps a plain paragraph or heading drawn the way the document draws it. */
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

/**
 * A node view with host-owned chrome and optional slots a React portal fills and ProseMirror never
 * reads back: `AnchoredBlockView`, and Dispatch's typed-block and requirement views. A slot needs a
 * node view, as Dispatch's decision block's does (`AskBlockView`): ProseMirror reads a DOM change inside
 * a spec-rendered node as a suspect edit and redraws the node from its state, which would wipe a
 * portal, so `ignoreMutation` excludes the slots and `stopEvent` keeps the keystrokes and clicks
 * in them out of the editor's keymaps. The slots stay mounted, and the portals in them with them,
 * while the block's own text changes; a changed id, type or attribute is another block, which
 * ProseMirror redraws (`update`).
 *
 * The host owns the attributes of the drawing's chrome as well: each element under `dom` that
 * neither holds the content hole nor sits inside it, such as a typed block's header. A change to
 * them is a DOM change ProseMirror would read as an edit, as above, so `ignoreMutation` ignores
 * it. Every other change takes ProseMirror's own rule: a change to the attributes of `dom`, of the
 * content hole or of an element that holds the hole or sits inside it, where the document's
 * attributes are drawn, and every change of children, text or selection outside the slots.
 */
export abstract class SlottedBlockView implements NodeView {
  abstract readonly dom: HTMLElement;
  abstract readonly contentDOM: HTMLElement | undefined;
  /** The view's slots, or none where it holds none. */
  protected abstract readonly slots: readonly HTMLElement[];
  private node: ProseMirrorNode;

  constructor(node: ProseMirrorNode) {
    this.node = node;
  }

  update(node: ProseMirrorNode): boolean {
    if (!node.sameMarkup(this.node)) {
      return false;
    }
    this.node = node;
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (this.slots.some((slot) => slot.contains(mutation.target))) {
      return true;
    }
    // Attributes on header chrome disjoint from the content hole belong to the host.
    // The root and any ancestor of the content hole still carry document attributes.
    if (
      mutation.type === "attributes" &&
      mutation.target !== this.dom &&
      this.dom.contains(mutation.target) &&
      !this.contentDOM?.contains(mutation.target) &&
      !mutation.target.contains(this.contentDOM ?? null)
    ) {
      return true;
    }
    // ProseMirror's own rule for everything else (`NodeViewDesc.ignoreMutation`).
    return this.contentDOM === undefined && mutation.type !== "selection";
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    return target instanceof Node && this.slots.some((slot) => slot.contains(target));
  }
}

/** One portal slot a node view gives React: a `not-prose` box ProseMirror does not edit, stamped
 *  with one `data-*` attribute. */
export function portalSlot(document: Document, dataKey: string, value: string): HTMLElement {
  const slot = document.createElement("div");
  // `not-prose` keeps the editor's Typography off everything React renders into the slot, as the
  // decision shell's own slots do.
  slot.className = "not-prose";
  slot.contentEditable = "false";
  slot.dataset[dataKey] = value;
  return slot;
}

interface AnchoredBlockTarget {
  blockId: string | undefined;
  readonly slot: HTMLElement;
  readonly registry: Map<number, { blockId: string; frame: HTMLElement }>;
  publish(): void;
}

/** Keeps the portal's element and key while only the old and new block's wrappers are redrawn.
 * Plain blocks without a slot must keep their schema's DOM, including list and table children.
 * `wrap` gives the same slot to a block of a type a plugin of the editor draws (the code block,
 * which the Mermaid view draws), around the plugin's own view. */
export function createAnchoredBlockViews(
  view: EditorView,
  anchoredBlock: AnchoredBlock
): {
  nodeView: NodeViewConstructor;
  plugin: Plugin;
  wrap: (inner: NodeViewConstructor) => NodeViewConstructor;
} {
  const key = nextHostKey++;
  const slot = portalSlot(view.dom.ownerDocument, "dispatchThreadSlot", "");
  let host: AnchoredBlockHost | undefined;
  const target: AnchoredBlockTarget = {
    blockId: anchoredBlock.blockId,
    slot,
    registry: new Map(),
    publish() {
      let next: { blockId: string; frame: HTMLElement } | undefined;
      for (const candidate of target.registry.values()) {
        if (candidate.blockId === target.blockId) {
          next = candidate;
        }
      }
      if (next === undefined) {
        slot.remove();
        if (host !== undefined) {
          host = undefined;
          anchoredBlock.onHostChange(undefined);
        }
        return;
      }
      // A slot already standing last in the block's frame is where it belongs: placing it again
      // would only take it out of the page and put it back.
      if (next.frame.lastChild !== slot) {
        next.frame.append(slot);
      }
      slot.dataset.dispatchThreadSlot = next.blockId;
      if (host?.blockId !== next.blockId) {
        host = { blockId: next.blockId, key, slot };
        anchoredBlock.onHostChange(host);
      }
    },
  };
  let drawnDocument: ProseMirrorNode | undefined;
  let drawnBlock: string | undefined;
  let decorations = DecorationSet.empty;
  const plugin = new Plugin({
    props: {
      decorations(state) {
        if (state.doc === drawnDocument && target.blockId === drawnBlock) {
          return decorations;
        }
        drawnDocument = state.doc;
        drawnBlock = target.blockId;
        const nodes: Decoration[] = [];
        if (target.blockId !== undefined) {
          state.doc.descendants((node, pos) => {
            if (node.isBlock && node.attrs[BLOCK_ID_ATTR] === target.blockId) {
              nodes.push(Decoration.node(pos, pos + node.nodeSize, {}));
            }
          });
        }
        decorations = DecorationSet.create(state.doc, nodes);
        return decorations;
      },
    },
  });
  anchoredBlock.onReady?.((blockId) => {
    if (view.isDestroyed || target.blockId === blockId) {
      return;
    }
    target.blockId = blockId;
    // A decoration change updates only the blocks that gain or lose the slot, not the editor.
    view.setProps({});
    target.publish();
  });
  return {
    nodeView: (node) => new AnchoredBlockView(node, view.dom.ownerDocument, target),
    plugin,
    wrap:
      (inner) =>
      (node, ...rest) =>
        new FramedPluginView(inner(node, ...rest), node, view.dom.ownerDocument, target),
  };
}

/**
 * The node view of a plain block - a paragraph, a heading, a quote - which has none today. It
 * draws the block by its own schema spec and, for the one block a thread is anchored to, wraps
 * that drawing beside a slot a React portal fills (`SlottedBlockView`), so the thread is drawn
 * inside the document column directly below its block without a line of DOM being injected into
 * the editor's own tree, and the composer's keystrokes stay out of the editor's keymaps.
 *
 * Every other block of the type draws its spec and nothing else, which is what the default view
 * does: one node view per type is installed, and only the anchored block takes a slot.
 */
class AnchoredBlockView extends SlottedBlockView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  protected readonly slots: readonly HTMLElement[];
  private readonly key = nextHostKey++;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    private readonly target: AnchoredBlockTarget
  ) {
    super(node);
    const drawn = renderBlockSpec(node, document);
    this.contentDOM = drawn.contentDOM;
    const blockId = node.attrs[BLOCK_ID_ATTR];
    if (blockId !== target.blockId || typeof blockId !== "string") {
      this.dom = drawn.dom;
      this.slots = [];
      return;
    }
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(drawn.dom);
    this.dom = frame;
    this.slots = [target.slot];
    target.registry.set(this.key, { blockId, frame });
    target.publish();
  }

  override update(node: ProseMirrorNode): boolean {
    if (this.slots.length > 0 !== (node.attrs[BLOCK_ID_ATTR] === this.target.blockId)) {
      return false;
    }
    return super.update(node);
  }

  destroy(): void {
    if (this.slots.length === 0) {
      return;
    }
    this.target.registry.delete(this.key);
    this.target.publish();
  }
}

/**
 * A plugin's node view of a block, kept as it is: its drawing, content hole and every call
 * ProseMirror makes of it. Only the block a thread is anchored to is framed with the slot beside
 * the plugin's drawing, as `AnchoredBlockView` frames a spec's, so a code block keeps its Mermaid
 * drawing under a thread. A block that gains or loses the slot is drawn again (`update`).
 */
class FramedPluginView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | null | undefined;
  readonly selectNode?: () => void;
  readonly deselectNode?: () => void;
  readonly setSelection?: NodeView["setSelection"];
  private readonly frame: HTMLElement | undefined;
  private readonly key = nextHostKey++;

  constructor(
    private readonly inner: NodeView,
    node: ProseMirrorNode,
    document: Document,
    private readonly target: AnchoredBlockTarget
  ) {
    this.contentDOM = inner.contentDOM;
    // Only the calls the plugin's view answers, so ProseMirror's own default runs for the others.
    if (inner.selectNode) this.selectNode = () => inner.selectNode?.();
    if (inner.deselectNode) this.deselectNode = () => inner.deselectNode?.();
    if (inner.setSelection) {
      this.setSelection = (anchor, head, root) => inner.setSelection?.(anchor, head, root);
    }
    const blockId = node.attrs[BLOCK_ID_ATTR];
    if (blockId !== target.blockId || typeof blockId !== "string") {
      this.dom = inner.dom as HTMLElement;
      return;
    }
    const frame = document.createElement("div");
    frame.dataset.dispatchThreadAnchor = blockId;
    frame.append(inner.dom);
    this.frame = frame;
    this.dom = frame;
    target.registry.set(this.key, { blockId, frame });
    target.publish();
  }

  update(
    node: ProseMirrorNode,
    decorations: readonly Decoration[],
    innerDecorations: Parameters<NonNullable<NodeView["update"]>>[2]
  ): boolean {
    if ((this.frame !== undefined) !== (node.attrs[BLOCK_ID_ATTR] === this.target.blockId)) {
      return false;
    }
    return this.inner.update?.(node, decorations, innerDecorations) ?? false;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    // Every record inside the slot, a selection's too, is the thread's; the frame's own children
    // are the plugin's drawing and the slot, which the slot's moves change.
    if (
      this.frame !== undefined &&
      (this.target.slot.contains(mutation.target) ||
        (mutation.target === this.frame && mutation.type !== "selection"))
    ) {
      return true;
    }
    return (
      this.inner.ignoreMutation?.(mutation) ??
      // ProseMirror's own rule for a view that has none (`ViewDesc.ignoreMutation`).
      (!this.contentDOM && mutation.type !== "selection")
    );
  }

  stopEvent(event: Event): boolean {
    const { target } = event;
    if (this.frame !== undefined && target instanceof Node && this.target.slot.contains(target)) {
      return true;
    }
    return this.inner.stopEvent?.(event) ?? false;
  }

  destroy(): void {
    this.inner.destroy?.();
    if (this.frame === undefined) {
      return;
    }
    this.target.registry.delete(this.key);
    this.target.publish();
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
 * Dispatch's `styles.css` shows it only on the marked block — click into the question and the
 * source appears under it; click anywhere else in the document and it folds away. */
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
 *  the document's owner and its live text), or undefined while it reads none. */
export type AskStateOf = (blockId: string) => string | undefined;

/** Each reading of `doc` that stands in an ask block whose ask `askStateOf` reads open, by the
 *  ask block's id and the reading's. */
export function readingsInOpenAsks(doc: ProseMirrorNode, askStateOf: AskStateOf): Set<string> {
  const found = new Set<string>();
  doc.descendants((node) => {
    if (node.type.name !== "ask") {
      return true;
    }
    const ask = String(node.attrs[BLOCK_ID_ATTR]);
    if (askStateOf(ask) === "open") {
      node.forEach((child) => {
        if (child.type.name === "reading") {
          found.add(`${ask}/${String(child.attrs[BLOCK_ID_ATTR])}`);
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
      if (!transaction.docChanged || transaction.getMeta(ySyncPluginKey) !== undefined) {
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
