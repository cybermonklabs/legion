import {
  DOMSerializer,
  type EditorView,
  type NodeView,
  type NodeViewConstructor,
  type ProseMirrorNode,
  TextSelection,
  type ViewMutationRecord,
} from "@legion/proof-editor";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";

import { artifactVersionPath } from "../../api/client";
import { textMutedOnCanvas } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { pictureClassName } from "../refs/DispatchPicture";
import { isPlainClick, openPictureLightbox } from "../refs/picture-lightbox";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  pendingPictureSpec,
  pictureReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { pictureMove } from "./picture-move";

/** The link a picture falls back to: the reference's short form, with the real SPA path as its
 * `href` (in the read-only version view the click is taken by proof-editor's
 * `markdownLinkClickPlugin`, which opens the page in a new tab; a Ctrl/Cmd-click does the same in
 * the live editor; a middle click uses the real `href`) and `data-dispatch-href` for the live
 * editor's click handler and the hover card. The words are the reference's own, never an author's
 * caption, as `RefLink` shows them until a title resolves. */
function fallbackLink(
  route: DispatchReferenceRoute,
  document: Document,
  placeCaretAfter: () => void
): HTMLAnchorElement {
  const link = document.createElement("a");
  // Only this dashboard's own path becomes an href, and only as `appHref` writes it
  // (`referenceHref`); anything else leaves the link with none, so the words stand and a middle
  // click goes nowhere off the site.
  const href = referenceHref(route);
  if (href !== undefined) {
    link.setAttribute("href", href);
  }
  link.dataset.dispatchHref = buildDispatchReference(route);
  link.textContent = shortForm(route);
  // Not a drag source: the wrapper (ProseMirror's draggable leaf root) is, so a drag that starts
  // on the link moves the picture node as one on the `<img>` does, instead of dropping the
  // browser's own link HTML into the document.
  link.draggable = false;
  // Firefox does not focus a link on mousedown: the editing host takes the focus, and ProseMirror
  // then writes the editor's own selection into the DOM - the document's start, for a reader who
  // has not clicked into the text - which scrolls a long document away from the link before the
  // mouseup and the click land on it. Putting the caret beside the picture first makes that the
  // selection ProseMirror restores, so nothing scrolls. Chromium focuses the link itself, and an
  // unfocused editor moves its caret without touching the DOM selection. Not `preventDefault`:
  // Firefox would then start no drag from the link.
  link.addEventListener("mousedown", (event) => {
    if (event.button === 0) placeCaretAfter();
  });
  return link;
}

/** Watches the bytes route of a version-less picture's latest version: calls its listener at once
 *  and on every change, with undefined while the target is unread, unreadable or no picture the
 *  browser can draw, and returns the function that stops (`watchPicturePath` in
 *  `refs/reference-target.ts`, bound to the page's query client). */
export type WatchPicture = (
  route: DispatchReferenceRoute,
  onPicture: (src: string | undefined) => void
) => () => void;

/** The editor a picture's view moves its picture in, and the node's place there (the node view's
 *  `getPos`). */
export interface PictureEditor {
  readonly getPos: () => number | undefined;
  readonly view: EditorView;
}

/** A picture's node view, with the `sync` that draws its move controls as its editor stands
 *  (`moveControls`); without an editor it draws none, and `sync` does nothing. */
export interface PictureView extends NodeView {
  readonly sync: () => void;
}

const SVG = "http://www.w3.org/2000/svg";

/** A Move button: at least 24 by 24 CSS px at every default font, written in px since a rem
 *  minimum is 18 px at a 12 px font, and 44 px under the touch floor (`styles.css`); painted as
 *  refused while held. */
const moveButtonClassName = `inline-flex min-h-[24px] min-w-[24px] items-center justify-center rounded refused:cursor-default refused:opacity-40 ${textMutedOnCanvas} ${focusVisibleRing}`;

/** The arrow of a Move button, pointing the way the button moves the picture: the arrow of a
 *  priority's Move up and Move down (`StepIcon`, `features/priorities/priorities-columns.tsx`). */
function stepIcon(document: Document, way: "up" | "down"): SVGSVGElement {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", way === "down" ? "h-4 w-4 rotate-180" : "h-4 w-4");
  svg.setAttribute("fill", "none");
  svg.setAttribute("viewBox", "0 0 16 16");
  const path = document.createElementNS(SVG, "path");
  path.setAttribute("d", "M8 13V3M4 7l4-4 4 4");
  path.setAttribute("stroke", "currentColor");
  path.setAttribute("stroke-linecap", "round");
  path.setAttribute("stroke-linejoin", "round");
  path.setAttribute("stroke-width", "1.5");
  svg.append(path);
  return svg;
}

/**
 * The picture's Move up and Move down, the drag of the picture done by presses: two buttons named
 * `Move picture <label> up` and `Move picture <label> down` in a container ProseMirror never edits
 * (`contenteditable="false"`, not draggable), and `sync`, which attaches the container as the last
 * child of `dom` while the editor is editable and detaches it while it is not, so a read-only
 * editor (a closed issue, a past version, the Inbox's reading pane) draws no move control. A
 * button whose move `pictureMove` finds none of is held: `aria-disabled`, and a press that moves
 * nothing, never native `disabled`, so it keeps the focus and its Tab stop. A press first focuses
 * its button, since Safari's pointer click focuses none (`focusedPress` in
 * `components/held-press.ts` does the same for React controls); a live press then dispatches the
 * move, which replaces the node and so this view, and puts the focus on the same button of the view
 * the editor mounts at the picture's new place.
 */
function moveControls(
  dom: HTMLElement,
  label: string,
  editor: PictureEditor
): { controls: HTMLElement; sync: () => void } {
  const document = dom.ownerDocument;
  const controls = document.createElement("span");
  controls.setAttribute("contenteditable", "false");
  controls.setAttribute("draggable", "false");
  controls.setAttribute("data-picture-controls", "");
  controls.className = "ml-1 inline-flex gap-1 align-bottom";
  const buttons = (["up", "down"] as const).map((way) => {
    const direction: -1 | 1 = way === "up" ? -1 : 1;
    const button = document.createElement("button");
    button.type = "button";
    button.className = moveButtonClassName;
    button.dataset.pictureMove = way;
    button.setAttribute("aria-label", `Move picture ${label} ${way}`);
    button.append(stepIcon(document, way));
    button.addEventListener("click", () => {
      button.focus({ preventScroll: true });
      const { view } = editor;
      const pos = editor.getPos();
      const move =
        view.editable && pos !== undefined ? pictureMove(view.state, pos, direction) : undefined;
      if (move === undefined) return;
      view.dispatch(move.tr);
      const moved = view.nodeDOM(move.newImagePos);
      if (moved instanceof HTMLElement) {
        moved.querySelector<HTMLButtonElement>(`[data-picture-move="${way}"]`)?.focus();
      }
    });
    controls.append(button);
    return { button, direction };
  });
  // What the controls were last drawn for: a move depends on the document and the place alone,
  // and the place changes only with the document, so an update that changes neither the document
  // nor `editable` (a selection, a decoration) leaves them as they are.
  let drawn: { doc: ProseMirrorNode; editable: boolean } | undefined;
  const sync = () => {
    const { editable, state } = editor.view;
    if (drawn?.doc === state.doc && drawn.editable === editable) return;
    drawn = { doc: state.doc, editable };
    if (!editable) {
      controls.remove();
      return;
    }
    const pos = editor.getPos();
    for (const { button, direction } of buttons) {
      if (pos !== undefined && pictureMove(state, pos, direction) !== undefined) {
        button.removeAttribute("aria-disabled");
      } else {
        button.setAttribute("aria-disabled", "true");
      }
    }
    if (controls.parentNode !== dom) dom.append(controls);
  };
  return { controls, sync };
}

/** Every change inside a picture's view is the view's own - its controls coming and going and
 *  their held state, the picture's swap for its link - and none is an edit of the document. A
 *  selection made inside it is still the editor's to read, as the default view's is. */
const ignoreMutation = (mutation: ViewMutationRecord) => mutation.type !== "selection";

/**
 * The node view of Milkdown's `image` node. The browser cannot fetch `dispatch://`, so a picture
 * whose source names an artifact (`![shot.png](dispatch://KEY/artifact/shot-png@v1)`, the line a
 * pasted picture is written as) is drawn from the same-origin bytes route of the version it pins,
 * or, for a source written without `@vN`, of the latest version `watchPicture` reports - which
 * follows a new version or a recovered read while the view lives - with the caption
 * `pictureReference` reads (`refs/routes.ts`, the rule it shares with `pictureSerializer`): the
 * `alt`, or the artifact's slug when that is empty. The picture is at its own size, scaled down to
 * the column (`pictureClassName`), and a plain click opens it at full size
 * (`openPictureLightbox`), a layer the view closes when it is destroyed. A version the browser
 * cannot draw (a document, another file, a missing version) errors, and the picture becomes
 * `fallbackLink`; a version-less source shows that link while no latest version is known, and a
 * source that names something other than an artifact is that link at once. `placeCaretAfter` puts
 * the editor's caret just after the node, which the link calls on a primary-button mousedown (the
 * comment in `fallbackLink` says why). A picture still uploading (`pendingPictureSpec`) is its
 * placeholder alone, with no wrapper and no Move controls; once the upload lands its node is a
 * new one, which this view draws with its controls. Any other source - a picture on another
 * website, a relative path, a `dispatch://` string the reference grammar refuses - is the
 * schema's own `toDOM`, inside a `data-dispatch-doc-picture-external` wrapper.
 *
 * Each view is one wrapper `span` for its whole life, whatever it shows, holding two groups in
 * this order: Picture (the drawn picture, its link, or the schema's picture; a swap replaces it
 * alone) and, in `editor` while it is editable, Move (`moveControls`: Move up, then Move down,
 * named for the caption, or for a picture from elsewhere its trimmed `alt`, else `image`). Move is
 * one `inline-flex` box, so on a narrow line both buttons move to the next line together.
 */
export function pictureView(
  node: ProseMirrorNode,
  document: Document,
  placeCaretAfter: () => void,
  watchPicture: WatchPicture,
  editor?: PictureEditor
): PictureView {
  const pending = pendingPictureSpec(node.attrs);
  if (pending !== undefined) {
    const dom = DOMSerializer.renderSpec(document, pending).dom as HTMLSpanElement;
    dom.style.backgroundColor = "color-mix(in oklab, currentColor 8%, transparent)";
    dom.style.borderRadius = "0.25rem";
    dom.style.padding = "0 0.25rem";
    return { dom, sync: () => {} };
  }

  const picture = pictureReference(node.attrs);
  const dom = document.createElement("span");
  const alt = typeof node.attrs.alt === "string" ? node.attrs.alt.trim() : "";
  const move =
    editor === undefined
      ? undefined
      : moveControls(dom, (picture === undefined ? alt : picture.caption) || "image", editor);
  const sync = move?.sync ?? (() => {});
  // A press on a control is the control's, not ProseMirror's node-selection gesture, its lightbox
  // or its keys.
  const inControls = (event: Event) =>
    move !== undefined && event.target instanceof Node && move.controls.contains(event.target);
  if (picture === undefined) {
    const toDOM = node.type.spec.toDOM;
    if (toDOM === undefined) {
      throw new Error(`the ${node.type.name} node has no toDOM`);
    }
    dom.setAttribute("data-dispatch-doc-picture-external", "");
    dom.append(DOMSerializer.renderSpec(document, toDOM(node)).dom);
    sync();
    return { dom, ignoreMutation, stopEvent: inControls, sync };
  }
  const { named, route } = picture;
  dom.dataset.dispatchDocPicture = buildDispatchReference(route);
  let link: HTMLAnchorElement | undefined;
  let lightbox: HTMLDialogElement | undefined;
  // The path the wrapper shows a picture of, undefined while it shows the link: a report of the
  // same path is skipped, and one after a failed load draws again.
  let shown: string | undefined;
  // The picture or the link the wrapper shows, before its controls: a swap replaces it alone.
  let content: HTMLElement | undefined;
  const show = (next: HTMLElement) => {
    if (content === undefined) dom.prepend(next);
    else content.replaceWith(next);
    content = next;
  };
  const showLink = () => {
    shown = undefined;
    link = fallbackLink(route, document, placeCaretAfter);
    show(link);
  };
  const showPicture = (src: string) => {
    const img = document.createElement("img");
    img.setAttribute("alt", picture.caption);
    img.setAttribute("loading", "lazy");
    img.className = pictureClassName;
    // The listener and the picture's place in the wrapper come before `src`, so an error the
    // browser raises at once is caught and replaces the picture rather than preceding it. A
    // picture a newer version already replaced falls back to nothing.
    img.addEventListener("error", () => {
      if (img.parentNode === dom) showLink();
    });
    // ProseMirror selects the node on mousedown and mouseup; the click after them opens it.
    img.addEventListener("click", (event) => {
      if (!isPlainClick(event)) return;
      event.preventDefault();
      lightbox = openPictureLightbox(document, src, picture.caption) ?? lightbox;
    });
    link = undefined;
    shown = src;
    show(img);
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
  sync();
  return {
    dom,
    ignoreMutation,
    // A click on the link is a click on a link, not ProseMirror's node-selection gesture; events
    // on the picture are the editor's, so clicking it selects it. A `dragstart` inside the link (a
    // drag of a DOM selection made over its words) is left to ProseMirror, which drags the picture
    // node, instead of the drop pasting the browser's own link HTML; `copy` and `cut` stay stopped
    // so a native copy of the selected words works.
    stopEvent: (event) =>
      inControls(event) ||
      (event.type !== "dragstart" &&
        link !== undefined &&
        event.target instanceof Node &&
        link.contains(event.target)),
    destroy: () => {
      stopWatching();
      lightbox?.close();
    },
    sync,
  };
}

/** The live picture views of each editor, which `pictureNodeView` keeps and
 *  `pictureControlsPlugin` syncs. */
const liveViews = new WeakMap<EditorView, Set<PictureView>>();

/** `pictureView` as the editor's `image` node view, with its move controls in `view`:
 *  `placeCaretAfter` dispatches a collapsed `TextSelection` just after the node, the caret a
 *  primary-button mousedown on the fallback link places first (the comment in `fallbackLink` says
 *  why). A changed `image` node is a new view (no `update`), so the `node` captured here is
 *  current. Each view counts as live, for `pictureControlsPlugin`, until it is destroyed. */
export function pictureNodeView(view: EditorView, watchPicture: WatchPicture): NodeViewConstructor {
  const live = new Set<PictureView>();
  liveViews.set(view, live);
  return (node, _view, getPos) => {
    const picture = pictureView(
      node,
      view.dom.ownerDocument,
      () => {
        const pos = getPos();
        if (pos === undefined) return;
        view.dispatch(
          view.state.tr.setSelection(TextSelection.create(view.state.doc, pos + node.nodeSize))
        );
      },
      watchPicture,
      { getPos, view }
    );
    live.add(picture);
    return {
      ...picture,
      destroy: () => {
        live.delete(picture);
        picture.destroy?.();
      },
    };
  };
}

/** Keeps every live picture view's move controls as its editor stands (`PictureView.sync`):
 *  ProseMirror calls a plugin's view after each state update and each `setProps`, which is how the
 *  editor's access (`setAccess` in `@legion/proof-editor`) turns `editable` on and off. Installed
 *  beside `askBlockEditingPlugin` by `installTypedBlocks`. */
export const pictureControlsPlugin = new Plugin({
  key: new PluginKey("dispatch-picture-controls"),
  view: (view) => {
    const syncAll = (current: EditorView) => {
      for (const picture of liveViews.get(current) ?? []) picture.sync();
    };
    syncAll(view);
    return { update: syncAll };
  },
});
