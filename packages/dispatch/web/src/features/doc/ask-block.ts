import {
  type AnchoredBlock,
  type AnchoredBlockHost,
  AnchoredBlockView,
  type AskStateOf,
  askBlockEditingPlugin,
  DOMSerializer,
  type EditorView,
  type NodeView,
  type NodeViewConstructor,
  type ProseMirrorNode,
  portalSlot,
  readingsInOpenAsksPlugin,
  SlottedBlockView,
  type TableFrameNodeViews,
  type ViewMutationRecord,
} from "@legion/proof-editor";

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
 * attribute. */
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

/** Sorts `hosts` by the position of each host's DOM node in the document. */
function inDocumentOrder<T>(hosts: Iterable<T>, at: (host: T) => Node): T[] {
  return [...hosts].sort((left, right) =>
    at(left).compareDocumentPosition(at(right)) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
  );
}

/** A requirement block's two slots, which React portals the coverage marks into and which
 *  ProseMirror never reads back (`ignoreMutation`): `marks`, the last child of the block's header,
 *  and `references`, after its content hole. */
export interface RequirementBlockHost {
  readonly blockId: string;
  /** Stable per mounted view in the editor, for React keys. */
  readonly key: number;
  readonly marks: HTMLElement;
  readonly references: HTMLElement;
}

/** Who to tell when the requirement blocks' slots come and go. */
export interface RequirementSlots {
  /** Every live host, in document order, once a requirement's view has mounted or gone. */
  onHostsChange(hosts: readonly RequirementBlockHost[]): void;
}

/**
 * The node view of a requirement on the live spec, whose block carries the coverage read's marks
 * of it: `typedBlockView`'s drawing, the same DOM under the same `data-block-id`, with two slots a
 * React portal fills (`SlottedBlockView` says why they need a node view), the gaps in `marks`, the
 * last child of the block's header, and the Referenced-by toggle in `references`, after its
 * content hole. Its hosts go to a registry, which tells `RequirementSlots` of every live one.
 */
class RequirementBlockView extends SlottedBlockView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  protected readonly slots: readonly HTMLElement[];
  private readonly key = nextHostKey++;

  constructor(
    node: ProseMirrorNode,
    document: Document,
    type: BlockTypeSchema,
    private readonly registry: Map<number, RequirementBlockHost>,
    private readonly publish: () => void
  ) {
    super(node);
    const drawn = typedBlockView(node, document, type);
    this.dom = drawn.dom as HTMLElement;
    this.contentDOM = drawn.contentDOM ?? undefined;
    const marks = portalSlot(document, "requirementSlot", "marks");
    const references = portalSlot(document, "requirementSlot", "references");
    this.slots = [marks, references];
    this.dom.querySelector(":scope > [data-proof-block-summary]")?.append(marks);
    this.contentDOM?.after(references);
    const blockId = node.attrs.blockId;
    this.registry.set(this.key, {
      blockId: typeof blockId === "string" ? blockId : "",
      key: this.key,
      marks,
      references,
    });
    this.publish();
  }

  destroy(): void {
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
    this.slot = portalSlot(document, "dispatchThreadSlot", blockId);
    this.dom = document.createElement("div");
    this.dom.dataset.dispatchThreadAnchor = blockId;
    this.dom.append(framed.dom, this.slot);
    this.registry.set(this.key, { blockId, key: this.key, slot: this.slot });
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
}

/** Installs the document's typed blocks in the editor: `AskBlockView` for every `ask` node,
 * reporting the live set of hosts (in document order) whenever it changes,
 * `renderTypedBlock`'s node view for every other type in the block schema, `pictureNodeView` for
 * every `image` node (a picture whose source is a Dispatch reference draws from its version's
 * bytes route, a version-less one from its latest version's, which `watchPicture` reports), while
 * keeping the library's other node views, and `askBlockEditingPlugin`. Call once per editor,
 * right after it is created.
 *
 * With `tables`, the views of each table's frame and header cells join the same map.
 *
 * With `anchoredBlock`, every plain block type of the editor's schema that has no node view yet -
 * a paragraph, a heading, a quote, a list - takes `AnchoredBlockView`, which gives the one block
 * that `anchoredBlock` names a slot for a thread and draws every other block of those types by
 * its own spec, exactly as the default view does; a table, its rows and its cells never do, and
 * an anchored table takes its slot after its frame (`AnchoredTableView`). Without it nothing
 * changes: the document's own page installs no such view at all.
 *
 * With `requirementSlots`, a `requirement` takes `RequirementBlockView`, which draws it as the
 * typed block's own view does and gives it the two slots the live spec's coverage marks are drawn
 * in, and `requirementSlots` is told of every live slot. Without it a requirement draws as every
 * other typed block does: only the Spec panel's document asks for the slots. */
export function installTypedBlocks(
  view: EditorView,
  blockSchema: BlockSchema,
  onHostsChange: (hosts: readonly AskBlockHost[]) => void,
  watchPicture: WatchPicture,
  anchoredBlock?: AnchoredBlock,
  askStateOf?: AskStateOf,
  requirementSlots?: RequirementSlots,
  tables?: TypedBlockTables
): void {
  const registry = new Map<number, AskBlockHost>();
  const publish = () => {
    onHostsChange(inDocumentOrder(registry.values(), (host) => host.header));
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
  const requirementType = blockSchema.types.find((type) => type.name === "requirement");
  if (requirementSlots !== undefined && requirementType !== undefined) {
    const requirements = new Map<number, RequirementBlockHost>();
    // A view publishes as it is made, before ProseMirror puts its DOM into the editor, where alone
    // its block's place in the document can be read. So the hosts are told on the next turn, once
    // the editor's update has placed every view it made, at once for every view that mounted or
    // went in this one.
    let telling = false;
    const publishRequirements = () => {
      if (telling) {
        return;
      }
      telling = true;
      queueMicrotask(() => {
        telling = false;
        requirementSlots.onHostsChange(
          inDocumentOrder(requirements.values(), (host) => host.marks)
        );
      });
    };
    nodeViews.requirement = (node: ProseMirrorNode) =>
      new RequirementBlockView(
        node,
        view.dom.ownerDocument,
        requirementType,
        requirements,
        publishRequirements
      );
  }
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
  view.setProps({
    nodeViews,
    plugins: [...(view.props.plugins ?? []), askBlockEditingPlugin],
  });
  // A transaction filter is a state plugin's, so the refusal joins the state's plugins.
  if (askStateOf !== undefined) {
    view.updateState(
      view.state.reconfigure({
        plugins: [...view.state.plugins, readingsInOpenAsksPlugin(askStateOf)],
      })
    );
  }
}
