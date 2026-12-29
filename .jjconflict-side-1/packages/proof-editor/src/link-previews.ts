import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

export interface LinkPreviewDrawer {
  previews(href: string): boolean;
  draw(href: string, container: HTMLElement): () => void;
}

const key = new PluginKey<DecorationSet>("link-previews");

function standaloneLinkHref(node: ProseMirrorNode): string | undefined {
  if (node.type.name !== "paragraph" || node.childCount === 0) return undefined;
  let href: string | undefined;
  for (let index = 0; index < node.childCount; index += 1) {
    const child = node.child(index);
    const link = child.isText ? child.marks.find((mark) => mark.type.name === "link") : undefined;
    const address: unknown = link?.attrs.href;
    if (typeof address !== "string" || (href !== undefined && address !== href)) return undefined;
    href = address;
  }
  return href;
}

export function linkPreviewsPlugin(drawLinkPreview?: LinkPreviewDrawer) {
  const cancels = new WeakMap<Node, () => void>();
  const previewed = new WeakMap<ProseMirrorNode, string | null>();
  function previewOf(node: ProseMirrorNode, drawer: LinkPreviewDrawer): string | null {
    let href = previewed.get(node);
    if (href === undefined) {
      const standalone = standaloneLinkHref(node);
      href = standalone !== undefined && drawer.previews(standalone) ? standalone : null;
      previewed.set(node, href);
    }
    return href;
  }
  function decorations(doc: ProseMirrorNode): DecorationSet {
    if (drawLinkPreview === undefined) return DecorationSet.empty;
    const widgets: Decoration[] = [];
    doc.descendants((node, position) => {
      if (!node.isTextblock) return true;
      const href = previewOf(node, drawLinkPreview);
      if (href !== null) {
        widgets.push(
          Decoration.widget(
            position + node.nodeSize,
            (view) => {
              const container = view.dom.ownerDocument.createElement("div");
              container.contentEditable = "false";
              container.dataset.linkPreview = "";
              cancels.set(container, drawLinkPreview.draw(href, container));
              return container;
            },
            {
              destroy: (widget) => cancels.get(widget)?.(),
              ignoreSelection: true,
              key: `link-preview ${href}`,
              side: -1,
              stopEvent: () => true,
            }
          )
        );
      }
      return false;
    });
    return DecorationSet.create(doc, widgets);
  }

  return $prose(
    () =>
      new Plugin<DecorationSet>({
        key,
        state: {
          init: (_, state) => decorations(state.doc),
          apply: (transaction, previous) =>
            transaction.docChanged ? decorations(transaction.doc) : previous,
        },
        props: { decorations: (state) => key.getState(state) },
      })
  );
}
