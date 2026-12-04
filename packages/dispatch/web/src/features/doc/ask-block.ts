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
  readingsInOpenAsksPlugin,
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

/** The next key a mounted decision block's host is published under, for React keys. */
let nextHostKey = 0;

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

/** Installs the document's typed blocks in the editor: `AskBlockView` for every `ask` node,
 * reporting the live set of hosts (in document order) whenever it changes,
 * `renderTypedBlock`'s node view for every other type in the block schema, `pictureNodeView` for
 * every `image` node (a picture whose source is a Dispatch reference draws from its version's
 * bytes route, a version-less one from its latest version's, which `watchPicture` reports), while
 * keeping the library's other node views, and `askBlockEditingPlugin`. Call once per editor,
 * right after it is created.
 *
 * With `anchoredBlock`, every plain block type of the editor's schema that has no node view yet -
 * a paragraph, a heading, a quote, a list - takes `AnchoredBlockView`, which gives the one block
 * that `anchoredBlock` names a slot for a thread and draws every other block of those types by
 * its own spec, exactly as the default view does. Without it nothing changes: the document's own
 * page installs no such view at all. */
export function installTypedBlocks(
  view: EditorView,
  blockSchema: BlockSchema,
  onHostsChange: (hosts: readonly AskBlockHost[]) => void,
  watchPicture: WatchPicture,
  anchoredBlock?: AnchoredBlock,
  askStateOf?: AskStateOf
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
  };
  if (anchoredBlock !== undefined) {
    const anchored = new Map<number, AnchoredBlockHost>();
    // One block of the document carries the slot, so the newest published host is the only live
    // one; a redraw that mounts the next view before destroying the last leaves it last either
    // way.
    const publishAnchored = () => anchoredBlock.onHostChange([...anchored.values()].at(-1));
    for (const type of Object.values(view.state.schema.nodes)) {
      if (!type.isBlock || type.name === "doc" || type.spec.toDOM === undefined) {
        continue;
      }
      if (type.name in nodeViews) {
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
