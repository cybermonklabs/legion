import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";
import { EditorState, NodeSelection, type Transaction } from "@milkdown/kit/prose/state";
import { dropPoint } from "@milkdown/kit/prose/transform";
import { DecorationSet, EditorView, type ViewMutationRecord } from "@milkdown/kit/prose/view";
import type { Window as HappyDOMWindow } from "happy-dom";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { pictureClassName } from "../refs/DispatchPicture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { DispatchReferenceRoute } from "../refs/routes";
import { installTypedBlocks } from "./ask-block";
import { createEditor } from "./editor";
import { pictureView, type WatchPicture } from "./picture-view";
import { compiledBlockSchema } from "./schema";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is. The
// editor rows parse and write their documents with Dispatch's own schema.
let proof: HeadlessProofEditor;
beforeAll(async () => {
  await warmMarkdownRenderer();
  proof = await createHeadlessProof({ blockSchema: compiledBlockSchema });
});

// Milkdown's `image` node: `src`/`alt`/`title` strings and a `toDOM` that writes them onto an
// `<img>`.
const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    image: {
      atom: true,
      attrs: { src: { default: "" }, alt: { default: "" }, title: { default: "" } },
      group: "inline",
      inline: true,
      toDOM: (node) => ["img", { ...node.attrs }],
    },
  },
});

function picture(src: string, alt = "") {
  return schema.node("image", { alt, src });
}

const noCaret = () => {};
/** A watcher for tests whose source pins a version or names no artifact: it is never called. */
const noWatch = () => {
  throw new Error("watchPicture called for a pinned source");
};

/** A watcher the test drives: `report` sends the latest picture to the view, and `stopped`
 *  counts the view's unsubscribes. */
function fakeWatch(initial?: string) {
  const fake = {
    asked: [] as string[],
    report: (_src: string | undefined) => {},
    stopped: 0,
    watch: (route: DispatchReferenceRoute, onPicture: (src: string | undefined) => void) => {
      fake.asked.push(route.kind === "artifact" ? `${route.key}/${route.slug}` : route.kind);
      fake.report = onPicture;
      onPicture(initial);
      return () => {
        fake.stopped += 1;
      };
    },
  };
  return fake;
}

function wrapper(src: string, alt = ""): HTMLElement {
  const { dom } = pictureView(picture(src, alt), document, noCaret, noWatch);
  if (!(dom instanceof HTMLElement) || dom.tagName !== "SPAN") {
    throw new Error(`the view's dom is not a wrapper span: ${(dom as Element).outerHTML}`);
  }
  return dom;
}

function pictureOf(dom: HTMLElement): HTMLImageElement {
  const img = dom.querySelector("img");
  if (img === null) throw new Error(`no <img> in ${dom.outerHTML}`);
  return img;
}

function linkOf(dom: HTMLElement): HTMLAnchorElement {
  const link = dom.querySelector("a");
  if (link === null) throw new Error(`no <a> in ${dom.outerHTML}`);
  return link;
}

// The dashboard is served from an origin, where a picture's same-origin bytes route resolves.
// happy-dom's page starts at `about:blank`, where no relative `src` resolves and every picture
// errors as its `src` is set, so these tests put the page on one. The test DOM is happy-dom's
// window (`__tests__/setup.ts` registers it), which TypeScript knows only as the DOM's.
const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

beforeEach(() => {
  pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/spec");
});

afterEach(() => {
  testWindow.happyDOM.setURL(pageBefore);
});

test.each([
  ["shot.png", "shot.png"],
  ["  ", "picture"],
  [" shot.png ", "shot.png"],
])("a pending picture with alt %p shows Uploading <caption>… with no image", (alt, caption) => {
  const latest = fakeWatch();
  const view = pictureView(
    picture("pending-upload:01234567-89ab-4cde-8fab-0123456789ab", alt),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;

  expect(dom.tagName).toBe("SPAN");
  expect(dom).toHaveAttribute("data-dispatch-pending-picture", "");
  expect(dom).toHaveAttribute("role", "img");
  expect(dom).toHaveAttribute("aria-label", `Uploading ${caption}`);
  expect(dom.textContent).toBe(`Uploading ${caption}…`);
  expect(dom.querySelector("img")).toBeNull();
  expect(latest.asked).toEqual([]);
  expect(view.contentDOM).toBeUndefined();
  expect(view.update).toBeUndefined();
  dom.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("an issue's picture at a version draws from the version's bytes route, captioned by its alt", () => {
  const dom = wrapper("dispatch://CORE-1/artifact/shot-png@v1", "shot.png");

  expect(dom.getAttribute("data-dispatch-doc-picture")).toBe(
    "dispatch://CORE-1/artifact/shot-png@v1"
  );
  const img = pictureOf(dom);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
  expect(img.getAttribute("alt")).toBe("shot.png");
  expect(img.getAttribute("loading")).toBe("lazy");
  expect(img.className).toBe(pictureClassName);
  expect(img.hasAttribute("title")).toBe(false);
  expect(dom.textContent).toBe("");
});

test("a leaf view: no contentDOM, no update, events on the picture kept", () => {
  let caretPlaced = 0;
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"),
    document,
    () => {
      caretPlaced += 1;
    },
    noWatch
  );

  expect(view.contentDOM).toBeUndefined();
  expect(view.update).toBeUndefined();
  const img = pictureOf(view.dom as HTMLElement);
  const click = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  img.dispatchEvent(click);
  expect(view.stopEvent?.(click)).toBe(false);
  expect(caretPlaced).toBe(0);
});

test("an empty caption falls back to the artifact's slug", () => {
  const img = pictureOf(wrapper("dispatch://CORE-1/artifact/shot-png@v1", "  "));

  expect(img.getAttribute("alt")).toBe("shot-png");
});

test("a project document's picture draws from the project's bytes route", () => {
  const img = pictureOf(wrapper("dispatch://CORE/artifact/design@v2", "design"));

  expect(img.getAttribute("src")).toBe("/api/v1/projects/CORE/artifacts/design/versions/2");
});

test("a version the browser cannot draw becomes a link to the artifact's page", () => {
  let caretPlaced = 0;
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/notes-md@v1", "notes.md"),
    document,
    () => {
      caretPlaced += 1;
    },
    noWatch
  );
  const dom = view.dom as HTMLElement;

  pictureOf(dom).dispatchEvent(new Event("error"));

  const link = linkOf(dom);
  expect(link.getAttribute("href")).toBe("/issues/CORE-1/artifacts/notes-md?v=1");
  expect(link.getAttribute("data-dispatch-href")).toBe("dispatch://CORE-1/artifact/notes-md@v1");
  expect(link.textContent).toBe("CORE-1 notes-md");
  expect(link.draggable).toBe(false);
  expect(dom.querySelector("img")).toBeNull();
  expect(dom.childNodes.length).toBe(1);
  const click = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  link.dispatchEvent(click);
  expect(view.stopEvent?.(click)).toBe(true);
  // A primary-button press on the link puts the caret beside the picture, so the selection the
  // editor restores when Firefox focuses it is next to the link; a secondary button does not.
  expect(caretPlaced).toBe(1);
  link.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 2 }));
  expect(caretPlaced).toBe(1);
});

test("an error raised as the source is set is not missed", () => {
  // At `about:blank` a relative `src` fails to parse, and happy-dom raises `error` from the
  // attribute setter itself - the earliest a browser can.
  testWindow.happyDOM.setURL("about:blank");

  const dom = wrapper("dispatch://CORE-1/artifact/notes-md@v1", "notes.md");

  expect(dom.querySelector("img")).toBeNull();
  expect(linkOf(dom).getAttribute("href")).toBe("/issues/CORE-1/artifacts/notes-md?v=1");
});

test("a source that names no artifact is a link at once", () => {
  const source = "dispatch://CORE-1/ask/a1";
  const dom = wrapper(source, "notes.md");

  expect(dom.getAttribute("data-dispatch-doc-picture")).toBe(source);
  expect(dom.querySelector("img")).toBeNull();
  const link = linkOf(dom);
  expect(link.getAttribute("href")).toBe("/issues/CORE-1/asks/a1");
  expect(link.getAttribute("data-dispatch-href")).toBe(source);
  expect(link.textContent).toBe("CORE-1 ask");
});

test("a source that pins no version is its link until the latest version is known, then follows it", () => {
  const latest = fakeWatch();
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;

  expect(latest.asked).toEqual(["CORE-1/shot-png"]);
  expect(linkOf(dom).getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png");

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const img = pictureOf(dom);
  expect(img.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  expect(img.getAttribute("alt")).toBe("shot.png");
  expect(dom.querySelector("a")).toBeNull();
  // The picture's events are the editor's again, as a pinned picture's are.
  const press = new MouseEvent("mousedown", { bubbles: true, button: 0 });
  img.dispatchEvent(press);
  expect(view.stopEvent?.(press)).toBe(false);

  // A new version uploaded while the document is open replaces the picture.
  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  expect(pictureOf(dom).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/4"
  );
  // A target that stops being a picture reads as its link again.
  latest.report(undefined);
  expect(dom.querySelector("img")).toBeNull();
  expect(linkOf(dom).getAttribute("data-dispatch-href")).toBe(
    "dispatch://CORE-1/artifact/shot-png"
  );

  view.destroy?.();
  expect(latest.stopped).toBe(1);
});

test("a source that pins no version draws at once when its latest version is already known", () => {
  const latest = fakeWatch("/api/v1/issues/CORE-1/artifacts/shot-png/versions/2");
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );

  expect(pictureOf(view.dom as HTMLElement).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/2"
  );
});

test("destroying the view closes the full-size layer its picture opened", () => {
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"),
    document,
    noCaret,
    noWatch
  );
  pictureOf(view.dom as HTMLElement).dispatchEvent(
    new MouseEvent("click", { bubbles: true, button: 0, cancelable: true })
  );
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();

  view.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("only the picture that opened the full-size layer closes it", () => {
  const view = (src: string) => pictureView(picture(src, "shot.png"), document, noCaret, noWatch);
  const first = view("dispatch://CORE-1/artifact/shot-png@v1");
  const second = view("dispatch://CORE-1/artifact/shot-png@v2");
  const click = () => new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  pictureOf(first.dom as HTMLElement).dispatchEvent(click());
  // A click that reaches the second picture while the first's layer is open opens nothing.
  pictureOf(second.dom as HTMLElement).dispatchEvent(click());
  expect(document.querySelectorAll('[data-testid="picture-lightbox"]')).toHaveLength(1);

  second.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
  first.destroy?.();
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("a replaced version's late load error leaves the newer picture, and a failed load draws again on its next report", () => {
  const latest = fakeWatch("/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
  const view = pictureView(
    picture("dispatch://CORE-1/artifact/shot-png", "shot.png"),
    document,
    noCaret,
    latest.watch
  );
  const dom = view.dom as HTMLElement;
  const v3 = pictureOf(dom);

  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  v3.dispatchEvent(new Event("error"));
  const v4 = pictureOf(dom);
  expect(v4.getAttribute("src")).toBe("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");

  v4.dispatchEvent(new Event("error"));
  expect(dom.querySelector("img")).toBeNull();
  latest.report("/api/v1/issues/CORE-1/artifacts/shot-png/versions/4");
  expect(pictureOf(dom).getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/4"
  );
});

test("a plain click on a picture opens it at full size; a modified click does not", () => {
  const img = pictureOf(wrapper("dispatch://CORE-1/artifact/shot-png@v1", "shot.png"));

  img.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, ctrlKey: true }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();

  const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
  img.dispatchEvent(click);
  expect(click.defaultPrevented).toBe(true);
  const lightbox = document.querySelector<HTMLDialogElement>('[data-testid="picture-lightbox"]');
  expect(lightbox?.open).toBe(true);
  expect(lightbox?.getAttribute("aria-label")).toBe("shot.png");
  expect(lightbox?.querySelector("img")?.getAttribute("src")).toBe(
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
  );
  // A second click that reaches the picture while it is open opens no second layer.
  img.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
  expect(document.querySelectorAll('[data-testid="picture-lightbox"]')).toHaveLength(1);
  // A click anywhere on it closes it, and it leaves the page.
  lightbox?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
});

test("a picture from elsewhere, or a reference the grammar refuses, is drawn by the schema", () => {
  for (const source of [
    "https://example.invalid/logo.png",
    "logo.png",
    "dispatch://not a reference",
  ]) {
    const view = pictureView(picture(source, "logo"), document, noCaret, noWatch);
    const img = pictureOf(view.dom as HTMLElement);

    expect(img.getAttribute("src")).toBe(source);
    expect(img.getAttribute("alt")).toBe("logo");
    expect((view.dom as HTMLElement).hasAttribute("data-dispatch-doc-picture")).toBe(false);
    const press = new MouseEvent("mousedown", { bubbles: true, button: 0 });
    img.dispatchEvent(press);
    expect(view.stopEvent?.(press)).toBe(false);
  }
});

// The rows of the editor picture state table that draw and press a picture's Move up and Move
// down in an editor (P1-P7, P12); `picture-move.test.ts` holds the rows that read a move alone.

const SHOT_SRC = "dispatch://CORE-1/artifact/shot-png@v1";
const SHOT = `![shot.png](${SHOT_SRC})`;
const NOTES_SRC = "dispatch://CORE-1/artifact/notes-md";
const LOGO_SRC = "https://example.test/logo.png";
const LOGO = `![logo](${LOGO_SRC})`;

/** A watcher that never learns a latest version: a version-less picture stays its link. */
const noLatest: WatchPicture = (_route, onPicture) => {
  onPicture(undefined);
  return () => {};
};

/** An editor on Dispatch's schema over `markdown`, mounted in the page, with the node views and
 *  plugins the document editor installs (`installTypedBlocks`); it keeps each transaction it
 *  dispatches. `close` destroys it. */
function editorOf(markdown: string, editable = true) {
  const place = document.body.appendChild(document.createElement("div"));
  const dispatched: Transaction[] = [];
  const view: EditorView = new EditorView(place, {
    dispatchTransaction: (tr) => {
      dispatched.push(tr);
      view.updateState(view.state.apply(tr));
    },
    editable: () => editable,
    state: EditorState.create({ doc: proof.parseMarkdown(markdown) }),
  });
  installTypedBlocks(view, compiledBlockSchema, () => {}, noLatest);
  return {
    close: () => {
      view.destroy();
      place.remove();
    },
    dispatched,
    view,
  };
}

/** The editor `createEditor` builds - the document editor's own, with its access - over a shared
 *  document seeded with `markdown`, mounted in the page. */
async function liveEditorOf(markdown: string) {
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(proof.parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    user: { color: "#0369a1", name: "alice" },
    watchPicture: noWatch,
    ydoc,
  });
  return {
    close: async () => {
      await handle.destroy();
      root.remove();
    },
    handle,
    root,
  };
}

/** The wrapper of each picture `root` draws, in document order. */
function picturesIn(root: Element): Element[] {
  return [
    ...root.querySelectorAll("[data-dispatch-doc-picture], [data-dispatch-doc-picture-external]"),
  ];
}

/** The names of the buttons inside `element`, in order. */
function buttonNames(element: Element): (string | null)[] {
  return [...element.querySelectorAll("button")].map((button) => button.getAttribute("aria-label"));
}

/** The one button inside `element` named `Move picture <label> <way>`. */
function moveButton(element: Element, label: string, way: "up" | "down"): HTMLButtonElement {
  const found = element.querySelectorAll<HTMLButtonElement>(
    `button[aria-label="Move picture ${label} ${way}"]`
  );
  const button = found[0];
  if (found.length !== 1 || button === undefined) {
    throw new Error(`${found.length} buttons Move picture ${label} ${way} in ${element.outerHTML}`);
  }
  return button;
}

/** The position of the one picture of `doc` whose address is `src`. */
function pictureAt(doc: ProseMirrorNode, src: string): number {
  const found: number[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name === "image" && node.attrs.src === src) found.push(pos);
  });
  if (found.length !== 1) throw new Error(`${found.length} pictures of ${src} in ${doc}`);
  return found[0] ?? -1;
}

/** Where the textblock that reads `text` starts and ends. */
function block(doc: ProseMirrorNode, text: string): { end: number; start: number } {
  let found: { end: number; start: number } | undefined;
  doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === text)
      found = { end: pos + node.nodeSize, start: pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no block reads "${text}" in ${doc}`);
  return found;
}

/** The document ProseMirror's own drop builds for a drag of the picture at `pos` let go at
 *  `boundary` (prosemirror-view 1.42.3, `handleDrop` in `src/input.ts`): the dragged node
 *  selection deleted, then the dragged slice put at the drop point found for `boundary`, mapped
 *  past the deletion. Its `replaceRangeWith` for a slice of one node is this `replaceRange` for an
 *  inline node. */
function dropped(state: EditorState, pos: number, boundary: number): ProseMirrorNode {
  const selection = NodeSelection.create(state.doc, pos);
  const slice = selection.content();
  const tr = state.tr.setSelection(selection);
  tr.deleteSelection();
  const at = tr.mapping.map(dropPoint(state.doc, boundary, slice) ?? boundary);
  tr.replaceRange(at, at, slice);
  return tr.doc;
}

/** A node as its blocks' types and words: a textblock is `type: words` with each picture as
 *  `[picture]`, a container its type and its children. */
function outline(node: ProseMirrorNode): unknown {
  if (node.isTextblock) {
    const words: string[] = [];
    node.forEach((child) => {
      words.push(child.type.name === "image" ? "[picture]" : child.textContent);
    });
    return `${node.type.name}: ${words.join("")}`;
  }
  const children: unknown[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return [node.type.name, ...children];
}

/** Takes the focus off whatever holds it, as a pointer's click in Safari gives it to nothing:
 *  a row's `click()` moves no focus, so the focus it reads is the one the press put there. */
function focusNothing(): void {
  (document.activeElement as HTMLElement | null)?.blur?.();
}

test("P1: in an editable document each picture - drawn, its link, or from elsewhere - is one span holding it and its Move up and Move down", () => {
  const editor = editorOf(
    [SHOT, `![notes.md](${NOTES_SRC})`, LOGO, "After the pictures."].join("\n\n")
  );
  try {
    const { view } = editor;
    const [drawn, linked, external] = picturesIn(view.dom);
    if (drawn === undefined || linked === undefined || external === undefined) {
      throw new Error(`three pictures expected in ${view.dom.outerHTML}`);
    }
    expect(drawn.getAttribute("data-dispatch-doc-picture")).toBe(SHOT_SRC);
    expect(linked.getAttribute("data-dispatch-doc-picture")).toBe(NOTES_SRC);
    expect(external.hasAttribute("data-dispatch-doc-picture-external")).toBe(true);
    for (const [root, label, shown] of [
      [drawn, "shot.png", "IMG"],
      [linked, "notes.md", "A"],
      [external, "logo", "IMG"],
    ] as const) {
      expect(root.tagName).toBe("SPAN");
      expect(root.firstElementChild?.tagName).toBe(shown);
      expect(buttonNames(root)).toEqual([`Move picture ${label} up`, `Move picture ${label} down`]);
      const controls = root.querySelector("[data-picture-controls]");
      expect(controls?.parentElement).toBe(root as HTMLElement);
      expect(controls?.getAttribute("contenteditable")).toBe("false");
      expect(controls?.getAttribute("draggable")).toBe("false");
      expect(moveButton(root, label, "up").type).toBe("button");
      expect(moveButton(root, label, "down").dataset.pictureMove).toBe("down");
    }
    expect(external.querySelector("img")?.getAttribute("src")).toBe(LOGO_SRC);

    // The views the installed constructor builds for the same three nodes: their events and
    // mutations, read where ProseMirror reads them.
    const construct = view.props.nodeViews?.image;
    if (construct === undefined) throw new Error("no image node view was installed");
    const doc = view.state.doc;
    for (const [src, label] of [
      [SHOT_SRC, "shot.png"],
      [NOTES_SRC, "notes.md"],
      [LOGO_SRC, "logo"],
    ] as const) {
      const pos = pictureAt(doc, src);
      const node = doc.nodeAt(pos);
      if (node === null) throw new Error(`no picture at ${pos}`);
      const nodeView = construct(node, view, () => pos, [], DecorationSet.empty);
      try {
        const root = nodeView.dom as HTMLElement;
        const down = moveButton(root, label, "down");
        for (const type of ["mousedown", "click", "keydown", "dragstart"]) {
          const event = new Event(type, { bubbles: true });
          down.dispatchEvent(event);
          expect(nodeView.stopEvent?.(event)).toBe(true);
        }
        const shown = root.firstElementChild;
        if (shown === null) throw new Error(`nothing drawn in ${root.outerHTML}`);
        // A press on the picture is the editor's; on a link it stays the link's, but a drag
        // of it is the editor's.
        const onPicture = new Event(shown.tagName === "A" ? "dragstart" : "mousedown", {
          bubbles: true,
        });
        shown.dispatchEvent(onPicture);
        expect(nodeView.stopEvent?.(onPicture)).toBe(false);
        for (const mutation of [
          { addedNodes: [down.parentElement], target: root, type: "childList" },
          { attributeName: "aria-disabled", target: down, type: "attributes" },
          { attributeName: "src", target: shown, type: "attributes" },
        ]) {
          expect(nodeView.ignoreMutation?.(mutation as unknown as ViewMutationRecord)).toBe(true);
        }
      } finally {
        nodeView.destroy?.();
      }
    }
  } finally {
    editor.close();
  }
});

test("P2: a read-only document draws no Move picture button for any of the three pictures", () => {
  const editor = editorOf(
    [SHOT, `![notes.md](${NOTES_SRC})`, LOGO, "After the pictures."].join("\n\n"),
    false
  );
  try {
    const pictures = picturesIn(editor.view.dom);
    expect(pictures).toHaveLength(3);
    expect(editor.view.dom.querySelectorAll("button, [data-picture-controls]")).toHaveLength(0);
    const external = pictures[2];
    expect(external?.tagName).toBe("SPAN");
    expect(external?.hasAttribute("data-dispatch-doc-picture-external")).toBe(true);
    const img = external?.querySelector("img");
    expect(img?.getAttribute("src")).toBe(LOGO_SRC);
    expect(img?.getAttribute("alt")).toBe("logo");
  } finally {
    editor.close();
  }
});

test("in an editable document a picture still uploading is its placeholder alone, with no Move picture button", () => {
  const editor = editorOf(
    "![shot.png](pending-upload:01234567-89ab-4cde-8fab-0123456789ab)\n\nAfter the picture."
  );
  try {
    const placeholder = editor.view.dom.querySelector("[data-dispatch-pending-picture]");
    expect(placeholder?.textContent).toBe("Uploading shot.png…");
    expect(picturesIn(editor.view.dom)).toHaveLength(0);
    expect(editor.view.dom.querySelectorAll("button, [data-picture-controls]")).toHaveLength(0);
  } finally {
    editor.close();
  }
});

test("P3: the document editor's access draws and takes away every picture's controls in the same views, and a press moves a picture from elsewhere and its focus", async () => {
  const markdown = [
    SHOT,
    "![notes.md](dispatch://CORE-1/artifact/notes-md@v1)",
    "Before the logo.",
    LOGO,
    "After the logo.",
  ].join("\n\n");
  const first = await liveEditorOf(markdown);
  try {
    const roots = picturesIn(first.root);
    expect(roots).toHaveLength(3);
    const moveButtons = () => first.root.querySelectorAll('button[aria-label^="Move picture "]');
    expect(moveButtons()).toHaveLength(6);
    // No move between the three changes: each picture keeps its view and its wrapper.
    for (const [access, drawn] of [
      ["read", 0],
      ["edit", 6],
      ["read", 0],
    ] as const) {
      first.handle.setAccess(access);
      const now = picturesIn(first.root);
      expect(now).toHaveLength(3);
      expect(now.every((root, index) => root === roots[index])).toBe(true);
      expect(moveButtons()).toHaveLength(drawn);
    }
    // The picture's swap for its link, when its version fails to load, keeps its controls.
    first.handle.setAccess("edit");
    const notes = roots[1];
    notes?.querySelector("img")?.dispatchEvent(new Event("error"));
    expect(notes?.firstElementChild?.tagName).toBe("A");
    expect(buttonNames(notes ?? first.root)).toEqual([
      "Move picture notes.md up",
      "Move picture notes.md down",
    ]);
  } finally {
    await first.close();
  }

  const second = await liveEditorOf(markdown);
  try {
    const { view } = second.handle;
    const logo = picturesIn(second.root)[2];
    if (logo === undefined) throw new Error("no picture from elsewhere drawn");
    focusNothing();
    moveButton(logo, "logo", "down").click();
    const markdownAfter = second.handle.getMarkdown();
    expect(markdownAfter.split(LOGO)).toHaveLength(2);
    expect(markdownAfter.indexOf(LOGO)).toBeGreaterThan(markdownAfter.indexOf("After the logo."));
    // The move replaced the node, and so its view: the focus is on the view at the new place.
    const moved = view.nodeDOM(pictureAt(view.state.doc, LOGO_SRC));
    if (!(moved instanceof HTMLElement)) throw new Error("no view at the picture's new place");
    expect(moved).not.toBe(logo as HTMLElement);
    expect(document.activeElement).toBe(moveButton(moved, "logo", "down"));
    second.handle.setAccess("read");
    expect(buttonNames(moved)).toEqual([]);
  } finally {
    await second.close();
  }
});

test("P4: Move down on a picture alone in the first paragraph puts it past the next paragraph in one transaction, as a drop there does, the focus on its new view's held Move down", () => {
  const editor = editorOf(`${SHOT}\n\nNext`);
  try {
    const { dispatched, view } = editor;
    const before = view.state;
    const pos = pictureAt(before.doc, SHOT_SRC);
    const image = before.doc.nodeAt(pos);
    expect(image?.attrs).toEqual({ alt: "shot.png", src: SHOT_SRC, title: null });
    focusNothing();

    moveButton(view.dom, "shot.png", "down").click();

    expect(dispatched).toHaveLength(1);
    const after = view.state.doc;
    expect(outline(after)).toEqual([
      "doc",
      "paragraph: ",
      "paragraph: Next",
      "paragraph: [picture]",
    ]);
    expect(after.toJSON()).toEqual(dropped(before, pos, block(before.doc, "Next").end).toJSON());
    const movedPos = pictureAt(after, SHOT_SRC);
    expect(after.nodeAt(movedPos)?.toJSON()).toEqual(image?.toJSON());
    expect(proof.serializeMarkdown(after).split(SHOT)).toHaveLength(2);
    const moved = view.nodeDOM(movedPos);
    if (!(moved instanceof HTMLElement)) throw new Error("no view at the picture's new place");
    const down = moveButton(moved, "shot.png", "down");
    expect(document.activeElement).toBe(down);
    expect(down.getAttribute("aria-disabled")).toBe("true");
  } finally {
    editor.close();
  }
});

test("P5: Move up on a picture alone in the last paragraph puts it before the paragraph above, as a drop there does, the focus on its new view's held Move up", () => {
  const editor = editorOf(`Prev\n\n${LOGO}`);
  try {
    const { dispatched, view } = editor;
    const before = view.state;
    const pos = pictureAt(before.doc, LOGO_SRC);
    const image = before.doc.nodeAt(pos);
    focusNothing();

    moveButton(view.dom, "logo", "up").click();

    expect(dispatched).toHaveLength(1);
    const after = view.state.doc;
    expect(outline(after)).toEqual([
      "doc",
      "paragraph: [picture]",
      "paragraph: Prev",
      "paragraph: ",
    ]);
    expect(after.toJSON()).toEqual(dropped(before, pos, 0).toJSON());
    expect(after.nodeAt(pictureAt(after, LOGO_SRC))?.toJSON()).toEqual(image?.toJSON());
    const moved = view.nodeDOM(pictureAt(after, LOGO_SRC));
    if (!(moved instanceof HTMLElement)) throw new Error("no view at the picture's new place");
    const up = moveButton(moved, "logo", "up");
    expect(document.activeElement).toBe(up);
    expect(up.getAttribute("aria-disabled")).toBe("true");
  } finally {
    editor.close();
  }
});

test("P6: Move up on a picture first in the document is held: the press moves nothing and leaves the focus on it", () => {
  const editor = editorOf(`${LOGO}\n\nNext`);
  try {
    const { dispatched, view } = editor;
    const before = view.state.doc;
    const up = moveButton(view.dom, "logo", "up");
    expect(up.getAttribute("aria-disabled")).toBe("true");
    expect(moveButton(view.dom, "logo", "down").hasAttribute("aria-disabled")).toBe(false);
    expect(up.disabled).toBe(false);
    focusNothing();

    up.click();

    expect(dispatched).toHaveLength(0);
    expect(view.state.doc).toBe(before);
    expect(document.activeElement).toBe(up);
  } finally {
    editor.close();
  }
});

test("P7: a picture inside a paragraph's words leaves it by Move down for just after it, and by Move up for just before it", () => {
  for (const [way, expected] of [
    ["down", ["doc", "paragraph: Before  after", "paragraph: [picture]"]],
    ["up", ["doc", "paragraph: [picture]", "paragraph: Before  after"]],
  ] as const) {
    const editor = editorOf(`Before ${LOGO} after`);
    try {
      const { dispatched, view } = editor;
      const before = view.state.doc;
      const image = before.nodeAt(pictureAt(before, LOGO_SRC));
      focusNothing();

      moveButton(view.dom, "logo", way).click();

      expect(dispatched).toHaveLength(1);
      expect(outline(view.state.doc)).toEqual([...expected]);
      const movedPos = pictureAt(view.state.doc, LOGO_SRC);
      expect(view.state.doc.nodeAt(movedPos)?.toJSON()).toEqual(image?.toJSON());
      const moved = view.nodeDOM(movedPos);
      if (!(moved instanceof HTMLElement)) throw new Error("no view at the picture's new place");
      expect(document.activeElement).toBe(moveButton(moved, "logo", way));
    } finally {
      editor.close();
    }
  }
});

test("P12: the corpus's picture alone in a table's last cell leaves the table by Move down for just after the next paragraph, as a drop there does", () => {
  // The corpus's table head and its image row (`pmdoc/testdata/corpus/table-cell-pipes.md`): the
  // picture's alt text, address and title each hold a `|`, which the cell escapes.
  const corpus = fixture("table-cell-pipes").markdown.split("\n");
  const imageRow = corpus.find((line) => line.startsWith("| image |")) ?? "";
  const src = "https://example.test/one|two.png";
  const editor = editorOf(`${[corpus[0], corpus[1], imageRow].join("\n")}\n\nAfter`);
  try {
    const { dispatched, view } = editor;
    const before = view.state;
    const pos = pictureAt(before.doc, src);
    const image = before.doc.nodeAt(pos);
    expect(image?.attrs).toEqual({ alt: "one|two", src, title: "one|two" });
    focusNothing();

    moveButton(view.dom, "one|two", "down").click();

    expect(dispatched).toHaveLength(1);
    const after = view.state.doc;
    expect(outline(after)).toEqual([
      "doc",
      [
        "table",
        [
          "table_header_row",
          ["table_header", "paragraph: Where"],
          ["table_header", "paragraph: Cell"],
        ],
        ["table_row", ["table_cell", "paragraph: image"], ["table_cell", "paragraph: "]],
      ],
      "paragraph: After",
      "paragraph: [picture]",
    ]);
    expect(after.toJSON()).toEqual(dropped(before, pos, block(before.doc, "After").end).toJSON());
    const movedPos = pictureAt(after, src);
    expect(after.nodeAt(movedPos)?.toJSON()).toEqual(image?.toJSON());
    const moved = view.nodeDOM(movedPos);
    if (!(moved instanceof HTMLElement)) throw new Error("no view at the picture's new place");
    expect(document.activeElement).toBe(moveButton(moved, "one|two", "down"));
  } finally {
    editor.close();
  }
});
