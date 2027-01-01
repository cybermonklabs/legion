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

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function summary(key: string): IssueReferenceSummary {
  return {
    documents: [
      {
        id: "artifact-shot",
        kind: "image",
        latest_version: 1,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key,
    project: "CORE",
    status: "in_progress",
    title: `Issue ${key}`,
  };
}

const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";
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

interface Picture {
  readonly name: string;
  readonly markdown: string;
  readonly src: string;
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
    src: "/api/v2/documents/artifact-shot?version=1&raw=true",
  },
];

interface Surface {
  readonly name: string;
  readonly editor: boolean;
  readonly inert: boolean;
  readonly draw: (markdown: string) => HTMLElement;
}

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
      image: pictureNodeView(view, (_route, onPicture) => {
        onPicture("/api/v2/documents/artifact-shot?version=1&raw=true");
        return () => {};
      }),
    },
  });
  editors.push(view);
  return view.dom;
}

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

function opens(anchor: Element, surface: Surface): string | null {
  const target = anchor.getAttribute("data-dispatch-href");
  if (!surface.editor || target === null) return anchor.getAttribute("href");
  const route = parseNodeReference(target);
  return route === undefined ? null : (referenceHref(route) ?? null);
}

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

        const unsafe = surface.draw(`See [${picture.markdown}](javascript:alert(1)) here.`);
        const bare = await drawnPicture(unsafe, picture);
        expect(bare.closest("a")?.getAttribute("href") ?? null, row).toBe(
          surface.inert ? null : picture.ownLink(surface)
        );
        expect(unsafe.querySelector('[href^="javascript"]'), row).toBeNull();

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
