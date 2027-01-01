import type { BlockSchema, BlockTypeSchema } from "@legion/contracts";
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
  type ViewMutationRecord,
} from "@legion/proof-editor";
import { pictureNodeView, type WatchPicture } from "./picture-view";
import {
  type AskBlockHost,
  applyAskBlockShell,
  askShellSlots,
  renderAskBlockShell,
  renderTypedBlock,
} from "./typed-block-drawing";

function typedBlockView(
  node: ProseMirrorNode,
  document: Document,
  type: BlockTypeSchema
): { dom: HTMLElement; contentDOM: HTMLElement | undefined } {
  const { dom, contentDOM } = DOMSerializer.renderSpec(document, renderTypedBlock(node, type));
  const blockId = node.attrs.blockId;
  if (typeof blockId === "string" && blockId !== "") {
    (dom as HTMLElement).dataset.blockId = blockId;
  }
  return { contentDOM, dom: dom as HTMLElement };
}

class TypedBlockView extends SlottedBlockView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement | undefined;
  protected readonly slots: readonly HTMLElement[] = [];

  constructor(node: ProseMirrorNode, document: Document, type: BlockTypeSchema) {
    super(node);
    const drawn = typedBlockView(node, document, type);
    this.dom = drawn.dom;
    this.contentDOM = drawn.contentDOM;
  }
}

let nextHostKey = 0;

function inDocumentOrder<T>(hosts: Iterable<T>, at: (host: T) => Node): T[] {
  return [...hosts].sort((left, right) =>
    at(left).compareDocumentPosition(at(right)) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
  );
}

export interface RequirementBlockHost {
  readonly blockId: string;
  readonly key: number;
  readonly marks: HTMLElement;
  readonly references: HTMLElement;
}

export interface RequirementSlots {
  onHostsChange(hosts: readonly RequirementBlockHost[]): void;
}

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
    this.dom = drawn.dom;
    this.contentDOM = drawn.contentDOM;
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

export function installTypedBlocks(
  view: EditorView,
  blockSchema: BlockSchema,
  onHostsChange: (hosts: readonly AskBlockHost[]) => void,
  watchPicture: WatchPicture,
  anchoredBlock?: AnchoredBlock,
  askStateOf?: AskStateOf,
  requirementSlots?: RequirementSlots,
  witness?: AskBlockHost["witness"]
): void {
  const registry = new Map<number, AskBlockHost>();
  const publish = () => {
    onHostsChange(
      inDocumentOrder(registry.values(), (host) => host.header).map((host) => ({
        ...host,
        witness,
      }))
    );
  };
  const nodeViews: Record<string, NodeViewConstructor> = {
    ...view.props.nodeViews,
    ...Object.fromEntries(
      blockSchema.types
        .filter((type) => type.name !== "ask")
        .map((type) => [
          type.name,
          (node: ProseMirrorNode) => new TypedBlockView(node, view.dom.ownerDocument, type),
        ])
    ),
    ask: (node: ProseMirrorNode) =>
      new AskBlockView(node, view.dom.ownerDocument, registry, publish),
    image: pictureNodeView(view, watchPicture),
  };
  const requirementType = blockSchema.types.find((type) => type.name === "requirement");
  if (requirementSlots !== undefined && requirementType !== undefined) {
    const requirements = new Map<number, RequirementBlockHost>();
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
    const publishAnchored = () => anchoredBlock.onHostChange([...anchored.values()].at(-1));
    const pluginViews: Record<string, NodeViewConstructor> = {};
    view.someProp("nodeViews", (views) => {
      for (const [name, construct] of Object.entries(views)) pluginViews[name] ??= construct;
    });
    for (const type of Object.values(view.state.schema.nodes)) {
      if (!type.isBlock || type.name === "doc" || type.spec.toDOM === undefined) {
        continue;
      }
      if (type.name in nodeViews) {
        continue;
      }
      nodeViews[type.name] = (...drawing) =>
        new AnchoredBlockView(
          drawing[0],
          view.dom.ownerDocument,
          anchoredBlock.blockId,
          anchored,
          publishAnchored,
          pluginViews[type.name]?.(...drawing)
        );
    }
  }
  view.setProps({
    nodeViews,
    plugins: [...(view.props.plugins ?? []), askBlockEditingPlugin],
  });
  if (askStateOf !== undefined) {
    view.updateState(
      view.state.reconfigure({
        plugins: [...view.state.plugins, readingsInOpenAsksPlugin(askStateOf)],
      })
    );
  }
}
