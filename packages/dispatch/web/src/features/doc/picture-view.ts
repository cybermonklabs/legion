import {
  DOMSerializer,
  type EditorView,
  type NodeView,
  type NodeViewConstructor,
  type ProseMirrorNode,
  TextSelection,
} from "@legion/proof-editor";

import { artifactVersionPath } from "../../api/client";
import { isPlainClick } from "../../lib/plain-click";
import { pictureClassName } from "../refs/DispatchPicture";
import { withDrawnAddress } from "../refs/file-address";
import { openPictureLightbox, type PictureLightbox } from "../refs/PictureViewer";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  pendingPictureSpec,
  pictureReference,
  referenceHref,
  shortForm,
} from "../refs/routes";

function fallbackLink(
  route: DispatchReferenceRoute,
  document: Document,
  placeCaretAfter: () => void
): HTMLAnchorElement {
  const link = document.createElement("a");
  const href = referenceHref(route);
  if (href !== undefined) {
    link.setAttribute("href", href);
  }
  link.dataset.dispatchHref = buildDispatchReference(route);
  link.textContent = shortForm(route);
  link.draggable = false;
  link.addEventListener("mousedown", (event) => {
    if (event.button === 0) placeCaretAfter();
  });
  return link;
}

function fallbackWords(route: DispatchReferenceRoute, document: Document): HTMLSpanElement {
  const words = document.createElement("span");
  words.style.userSelect = "text";
  words.textContent = shortForm(route);
  return words;
}

function pictureLinkAnchor(node: ProseMirrorNode, document: Document): HTMLElement | undefined {
  const drawn = node.type.spec.toDOM?.(node);
  if (!Array.isArray(drawn) || drawn[0] !== "a") return undefined;
  return DOMSerializer.renderSpec(document, ["a", drawn[1]]).dom as HTMLElement;
}

export type WatchPicture = (
  route: DispatchReferenceRoute,
  onPicture: (src: string | undefined) => void
) => () => void;

export function pictureView(
  stored: ProseMirrorNode,
  document: Document,
  placeCaretAfter: () => void,
  watchPicture: WatchPicture
): NodeView {
  const node = withDrawnAddress(stored);
  const pending = pendingPictureSpec(node.attrs);
  if (pending !== undefined) {
    const dom = DOMSerializer.renderSpec(document, pending).dom as HTMLSpanElement;
    dom.style.backgroundColor = "color-mix(in oklab, currentColor 8%, transparent)";
    dom.style.borderRadius = "var(--radius-md)";
    dom.style.padding = "0 0.25rem";
    return { dom };
  }

  const picture = pictureReference(node.attrs);
  if (picture === undefined) {
    const toDOM = node.type.spec.toDOM;
    if (toDOM === undefined) {
      throw new Error(`the ${node.type.name} node has no toDOM`);
    }
    return { dom: DOMSerializer.renderSpec(document, toDOM(node)).dom };
  }
  const { named, route } = picture;
  const wrapper = document.createElement("span");
  wrapper.dataset.dispatchDocPicture = buildDispatchReference(route);
  const linked = pictureLinkAnchor(node, document);
  linked?.append(wrapper);
  let link: HTMLAnchorElement | undefined;
  let lightbox: PictureLightbox | undefined;
  let shown: string | undefined;
  const showLink = () => {
    shown = undefined;
    if (linked === undefined) {
      link = fallbackLink(route, document, placeCaretAfter);
      wrapper.replaceChildren(link);
    } else {
      wrapper.replaceChildren(fallbackWords(route, document));
    }
  };
  const showPicture = (src: string) => {
    const img = document.createElement("img");
    img.setAttribute("alt", picture.caption);
    img.setAttribute("loading", "lazy");
    img.className = pictureClassName;
    img.addEventListener("error", () => {
      if (img.parentNode === wrapper) showLink();
    });
    if (linked === undefined) {
      img.addEventListener("click", (event) => {
        if (!isPlainClick(event)) return;
        event.preventDefault();
        lightbox = openPictureLightbox(document, src, picture.caption) ?? lightbox;
      });
    }
    link = undefined;
    shown = src;
    wrapper.replaceChildren(img);
    img.setAttribute("src", src);
  };
  let stopWatching = () => {};
  if (named === undefined) {
    showLink();
  } else if (named.version !== undefined) {
    showPicture(artifactVersionPath(named.owner, named.slug, named.version));
  } else {
    showLink();
    stopWatching = watchPicture(route, (src) => {
      if (src === shown) return;
      if (src === undefined) showLink();
      else showPicture(src);
    });
  }
  return {
    dom: linked ?? wrapper,
    stopEvent: (event) =>
      event.type !== "dragstart" &&
      link !== undefined &&
      event.target instanceof Node &&
      link.contains(event.target),
    destroy: () => {
      stopWatching();
      lightbox?.close();
    },
  };
}

export function pictureNodeView(view: EditorView, watchPicture: WatchPicture): NodeViewConstructor {
  return (node, _view, getPos) =>
    pictureView(
      node,
      view.dom.ownerDocument,
      () => {
        const pos = getPos();
        if (pos === undefined) return;
        view.dispatch(
          view.state.tr.setSelection(TextSelection.create(view.state.doc, pos + node.nodeSize))
        );
      },
      watchPicture
    );
}
