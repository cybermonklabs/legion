import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { EditorState, EditorView } from "@legion/proof-editor/testing";
import { cleanup, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { MarkdownBody } from "../refs/MarkdownBody";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceHostIs } from "../refs/reference-host";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { pictureNodeView } from "./picture-view";

/**
 * The class "each place Dispatch draws a picture": every place draws a link around one whole
 * picture (`[![x](i.png)](https://u.com "lt")`, the image node's `link` and `linkTitle`) as a text
 * link is drawn there. A web link and a `dispatch://` link are one anchor around the picture,
 * which stays drawn; an address no text link would draw (`javascript:`) is no anchor at all, and
 * the picture is drawn as an unlinked one. A new place that draws a picture joins `SURFACES`.
 *
 * Each place draws a picture on another website and a Dispatch artifact picture pinned to its
 * version: the document editor's picture view (`pictureNodeView`) in the live document and in a
 * past version, which is that view in a read-only editor (`VersionView.tsx`); the body a comment,
 * a message and an ask are drawn in (`MarkdownBody` over a stored text's tree, the engine's
 * `pictureSerializer`, `collectReferenceAnchors` and `DispatchPicture`); and the preview drawn
 * inside another control, which draws no link of its own at all (`MarkdownPreview`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** CORE-1's summary, whose pictures the rows draw, and CORE-2's, which the `dispatch://` link
 *  names: the reads a body's references make. */
function summary(key: string): IssueReferenceSummary {
  return { documents: [], key, project: "CORE", status: "in_progress", title: `Issue ${key}` };
}

// The dashboard is served from an origin, where a picture's same-origin bytes route resolves;
// happy-dom's page starts at `about:blank`, where every Dispatch picture would fail at once.
const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";
/** The editor views a row mounted, which the row's end destroys. */
const editors: EditorView[] = [];

beforeEach(() => {
  pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/spec");
});

afterEach(() => {
  cleanup();
  for (const view of editors.splice(0)) {
    view.dom.parentElement?.remove();
    view.destroy();
  }
  testWindow.happyDOM.setURL(pageBefore);
});

/** A picture each place draws: its Markdown and the `src` its `<img>` loads. */
interface Picture {
  readonly name: string;
  readonly markdown: string;
  readonly src: string;
  /** Where the picture's own link opens where a place draws one for an unlinked picture: a body
   *  links a Dispatch picture to its artifact's page, and the editor draws none. */
  readonly ownLink: (surface: Surface) => string | null;
}

const PICTURES: readonly Picture[] = [
  {
    markdown: "![x](i.png)",
    name: "a picture from another website",
    ownLink: () => null,
    src: "i.png",
  },
  {
    markdown: "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
    name: "a Dispatch artifact picture",
    ownLink: (surface) => (surface.editor ? null : "/issues/CORE-1/artifacts/shot-png?v=1"),
    src: "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1",
  },
];

/** A place that draws a picture: `draw` puts `markdown` on the page and answers the element it
 *  drew it into. */
interface Surface {
  readonly name: string;
  /** The document editor, whose links its click handler opens from `data-dispatch-href`
   *  (`useReferenceClick`); every other place's links are the browser's, opened by `href`. */
  readonly editor: boolean;
  /** Draws no link at all: a preview inside another control. */
  readonly inert: boolean;
  readonly draw: (markdown: string) => HTMLElement;
}

/** The document editor's view of `markdown`, with the picture node view the page installs. */
function editorView(markdown: string, editable: boolean): HTMLElement {
  const doc = loadedEngine()?.parse(markdown);
  if (doc === undefined) throw new Error(`the engine refused ${markdown}`);
  const mount = document.createElement("div");
  document.body.append(mount);
  const view = new EditorView(mount, {
    editable: () => editable,
    state: EditorState.create({ doc }),
  });
  view.setProps({
    nodeViews: {
      image: pictureNodeView(view, () => {
        throw new Error("a picture pinned to its version watches nothing");
      }),
    },
  });
  editors.push(view);
  return view.dom;
}

/** A stored text drawn as `surface`'s record draws it: from the tree the server sends with it. */
function body(surface: "margin-comment-body" | "conversation-message" | "ask-card-question") {
  return (markdown: string): HTMLElement =>
    renderWithQueries(
      <MarkdownBody
        markdown={markdown}
        surface={surface}
        taskComments={WHOLE_TEXT}
        tree={displayTree(markdown)}
      />
    ).container;
}

const SURFACES: readonly Surface[] = [
  {
    draw: (markdown) => editorView(markdown, true),
    editor: true,
    inert: false,
    name: "the live document's picture view",
  },
  {
    draw: (markdown) => editorView(markdown, false),
    editor: true,
    inert: false,
    name: "a past version's picture view",
  },
  { draw: body("margin-comment-body"), editor: false, inert: false, name: "a comment" },
  { draw: body("conversation-message"), editor: false, inert: false, name: "a message" },
  { draw: body("ask-card-question"), editor: false, inert: false, name: "an ask" },
  {
    draw: (markdown) =>
      renderWithQueries(
        <ReferenceHostIs host="control">
          <MarkdownPreview
            lines={2}
            markdown={markdown}
            taskComments={WHOLE_TEXT}
            tree={displayTree(markdown)}
          />
        </ReferenceHostIs>
      ).container,
    editor: false,
    inert: true,
    name: "a preview inside another control",
  },
];

/** Where `anchor` opens: its `dispatch://` target's dashboard path, which the editor's click
 *  handler opens (its sanitized `href` is empty), or its `href`. */
function opens(anchor: Element, surface: Surface): string | null {
  const target = anchor.getAttribute("data-dispatch-href");
  if (!surface.editor || target === null) return anchor.getAttribute("href");
  const route = parseNodeReference(target);
  return route === undefined ? null : (referenceHref(route) ?? null);
}

/** The picture `root` draws, once it is drawn. */
async function drawnPicture(root: HTMLElement, picture: Picture): Promise<HTMLImageElement> {
  return waitFor(() => {
    const img = root.querySelector<HTMLImageElement>(`img[src="${picture.src}"]`);
    if (img === null) throw new Error(`no picture of ${picture.src} in ${root.innerHTML}`);
    return img;
  });
}

for (const surface of SURFACES) {
  test(`${surface.name} draws a linked picture's link as a text link is drawn there`, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summary(key)
    );
    try {
      for (const picture of PICTURES) {
        const row = `${surface.name}, ${picture.name}`;

        // A web link: one anchor around the picture, with the link's address and title.
        const web = await drawnPicture(
          surface.draw(`See [${picture.markdown}](https://u.com "lt") here.`),
          picture
        );
        const webLink = web.closest("a");
        if (surface.inert) {
          expect(webLink, row).toBeNull();
        } else {
          expect(webLink?.getAttribute("href"), row).toBe("https://u.com");
          expect(webLink?.getAttribute("title"), row).toBe("lt");
          expect(webLink?.parentElement?.closest("a") ?? null, row).toBeNull();
        }

        // An address no text link draws: no anchor, and the picture drawn as an unlinked one.
        const unsafe = surface.draw(`See [${picture.markdown}](javascript:alert(1)) here.`);
        const bare = await drawnPicture(unsafe, picture);
        expect(bare.closest("a")?.getAttribute("href") ?? null, row).toBe(
          surface.inert ? null : picture.ownLink(surface)
        );
        expect(unsafe.querySelector('[href^="javascript"]'), row).toBeNull();

        // A `dispatch://` link: one anchor that opens the issue it names, around the picture.
        const dispatch = await drawnPicture(
          surface.draw(`See [${picture.markdown}](dispatch://CORE-2) here.`),
          picture
        );
        const dispatchLink = dispatch.closest("a");
        if (surface.inert) {
          expect(dispatchLink, row).toBeNull();
        } else {
          expect(dispatchLink === null ? null : opens(dispatchLink, surface), row).toBe(
            "/issues/CORE-2"
          );
          expect(dispatchLink?.parentElement?.closest("a") ?? null, row).toBeNull();
        }
      }
    } finally {
      getIssueSummary.mockRestore();
    }
  });
}
