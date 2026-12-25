import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { type ProseMirrorNode, Y } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { ApiError, api } from "../../api/client";
import type { CommentRead, IssueReferenceSummary } from "../../api/types";
import { createEditor } from "../doc/editor";
import { compiledBlockSchema } from "../doc/schema";
import { NoTooltips } from "../issue-page/NoTooltips";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { RowText } from "../issue-page/RowText";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import type { CitedPost } from "./post-citation";
import { ReferenceNamesProvider } from "./reference-names";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
const COMMENT = `dispatch://CORE-1/comment/${COMMENT_ID}`;
const COMMENT_PAGE = `${TEST_ORIGIN}/issues/CORE-1/comments/${COMMENT_ID}`;
const CITATION = "CORE-1 · comment by alice";
const PERSON = "dispatch://person/dana@example.test";

const COMMENT_BODY = "Hold the deploy until the mirror replays the whole ledger.";

const CORE_1: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Replay the mirror",
};

function commentRead(): CommentRead {
  return {
    comment: {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: COMMENT_BODY,
      body_tree: displayTree(COMMENT_BODY),
      created_at: "2026-11-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id: COMMENT_ID,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
    replies: [],
  } as unknown as CommentRead;
}

const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  spies.push(
    spyOn(api, "getComment").mockResolvedValue(commentRead()),
    spyOn(api, "getIssueSummary").mockResolvedValue(CORE_1),
    spyOn(api, "getReferences").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no block" })
    ),
    spyOn(api, "listUsers").mockResolvedValue([{ login: "dana@example.test" }])
  );
});

afterEach(() => {
  document.getSelection()?.removeAllRanges();
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

function page(content: ReactNode) {
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>{content}</MemoryRouter>
    </QueryClientProvider>
  );
}

function body(markdown: string) {
  return page(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
}

function paragraph(container: HTMLElement, n = 0): HTMLParagraphElement {
  const found = container.querySelectorAll("p")[n];
  if (found === undefined) {
    throw new Error(`The body drew no paragraph ${n}.`);
  }
  return found;
}

function copy(range: Range) {
  const selection = document.getSelection();
  if (selection === null) {
    throw new Error("The page has no selection.");
  }
  selection.removeAllRanges();
  selection.addRange(range);
  const start =
    range.startContainer instanceof Element
      ? range.startContainer
      : range.startContainer.parentElement;
  const clipboardData = new DataTransfer();
  const event = new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData });
  start?.dispatchEvent(event);
  return {
    html: clipboardData.getData("text/html"),
    prevented: event.defaultPrevented,
    text: clipboardData.getData("text/plain"),
    types: [...clipboardData.types],
  };
}

function whole(node: Node): Range {
  const range = document.createRange();
  range.selectNodeContents(node);
  return range;
}

function markup(html: string): HTMLElement {
  const element = document.createElement("div");
  element.innerHTML = html;
  return element;
}

test("a bare address of a comment is copied as its address in the text, and as a link to its page drawn as its citation in the rich text", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
    expect(markup(copied.html).textContent).toBe(`See ${CITATION} first.`);
  } finally {
    view.unmount();
  }
});

test("a link whose words its author wrote is copied as those words and its address", async () => {
  const view = body(`See [the hold on the deploy](${COMMENT}) first.`);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("a")?.getAttribute("href")).toBe(
        `/issues/CORE-1/comments/${COMMENT_ID}`
      )
    );
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.text).toBe(`See the hold on the deploy (${COMMENT}) first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe("the hold on the deploy");
  } finally {
    view.unmount();
  }
});

test("a person, drawn as their login with no link, is copied as their address", async () => {
  const view = body(`Ask ${PERSON} about the mirror.`);
  try {
    await waitFor(() =>
      expect(view.container.textContent).toBe("Ask dana@example.test about the mirror.")
    );
    expect(view.container.querySelector("a")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`Ask ${PERSON} about the mirror.`);
    expect(markup(copied.html).querySelector("a")).toBeNull();
    expect(markup(copied.html).textContent).toBe("Ask dana@example.test about the mirror.");
  } finally {
    view.unmount();
  }
});

test("a selection that holds no reference is left to the browser's own copy", async () => {
  const view = body(`See ${COMMENT} first.\n\nNothing is cited here.`);
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    expect(copy(whole(paragraph(view.container))).prevented).toBe(true);
    const copied = copy(whole(paragraph(view.container, 1)));
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a linked picture's fallback words stay on the browser's copy path", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    ...CORE_1,
    documents: [
      {
        id: "notes",
        kind: "doc",
        latest_version: 1,
        name: "notes.md",
        primary: false,
        slug: "notes-md",
      },
    ],
  });
  const view = body("See [![notes](dispatch://CORE-1/artifact/notes-md)](dispatch://CORE-1) here.");
  try {
    const words = await view.findByText("CORE-1 notes-md");
    expect(words.closest("a")).toHaveAttribute("href", "/issues/CORE-1");
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("copying a text reference beside a linked picture leaves the picture's fallback words as drawn", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    ...CORE_1,
    documents: [
      {
        id: "notes",
        kind: "doc",
        latest_version: 1,
        name: "notes.md",
        primary: false,
        slug: "notes-md",
      },
    ],
  });
  const view = body(
    `See [![notes](dispatch://CORE-1/artifact/notes-md)](dispatch://CORE-1) and ${COMMENT}.`
  );
  try {
    await view.findByText("CORE-1 notes-md");
    await waitFor(() => expect(view.container.textContent).toContain(CITATION));
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See CORE-1 notes-md and ${COMMENT}.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(2);
    expect(links[0]?.textContent).toBe("CORE-1 notes-md");
    expect(links[0]?.getAttribute("href")).toBe(`${TEST_ORIGIN}/issues/CORE-1`);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("a selection that starts inside a reference's words copies the whole reference", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const link = view.container.querySelector(`a[data-dispatch-ref="${COMMENT}"]`);
    const words = link?.firstChild;
    if (!(words instanceof Text) || words.data !== CITATION) {
      throw new Error("The citation is not one run of words inside its link.");
    }
    const range = document.createRange();
    range.setStart(words, "CORE-1 · ".length);
    range.setEnd(paragraph(view.container), paragraph(view.container).childNodes.length);
    expect(range.toString()).toBe("comment by alice first.");
    const copied = copy(range);
    expect(copied.text).toBe(`${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

test("a selection that starts in a turn's head, outside every body, copies the body's references as their addresses", async () => {
  const view = page(
    <article>
      <header>alice replied</header>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`See ${COMMENT} first.`} />
    </article>
  );
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    const head = view.container.querySelector("header");
    if (head === null) {
      throw new Error("The turn drew no head.");
    }
    const sentence = paragraph(view.container);
    const range = document.createRange();
    range.setStart(head, 0);
    range.setEnd(sentence, sentence.childNodes.length);
    const copied = copy(range);
    expect(copied.prevented).toBe(true);
    expect(copied.text).toContain("alice replied");
    expect(copied.text).toContain(`See ${COMMENT} first.`);
    expect(copied.text).not.toContain(CITATION);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
    expect(markup(copied.html).querySelector("header")?.textContent).toBe("alice replied");
  } finally {
    view.unmount();
  }
});

test("a selection that runs from one body into the next copies each body's references as their addresses", async () => {
  const view = page(
    <>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`See ${COMMENT} first.`} />
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`Ask ${PERSON} about the mirror.`} />
    </>
  );
  try {
    await waitFor(() => {
      expect(paragraph(view.container, 0).textContent).toBe(`See ${CITATION} first.`);
      expect(paragraph(view.container, 1).textContent).toBe(
        "Ask dana@example.test about the mirror."
      );
    });
    const last = paragraph(view.container, 1);
    const range = document.createRange();
    range.setStart(paragraph(view.container, 0), 0);
    range.setEnd(last, last.childNodes.length);
    const copied = copy(range);
    expect(copied.prevented).toBe(true);
    expect(copied.text).toContain(`See ${COMMENT} first.`);
    expect(copied.text).toContain(`Ask ${PERSON} about the mirror.`);
    expect(copied.text).not.toContain(CITATION);
    expect(copied.text).not.toContain("Ask dana@example.test");
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(markup(copied.html).textContent).toContain("Ask dana@example.test about the mirror.");
  } finally {
    view.unmount();
  }
});

test("a reference a preview drew, as the Conversation's collapsed card draws a comment, is copied as its address", async () => {
  const view = page(
    <button type="button">
      <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={`See ${COMMENT} first.`} />
    </button>
  );
  try {
    const preview = view.container.querySelector("[data-markdown-preview]");
    if (preview === null) {
      throw new Error("The card drew no preview.");
    }
    await waitFor(() => expect(preview.textContent).toBe(`See ${CITATION} first.`));
    const copied = copy(whole(preview));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

test("a reference a row's own pass drew is copied as its address in the text, and as a link to its page in the rich text", async () => {
  const text = `See ${COMMENT} first.`;
  const published = publishedNames(new Map([[COMMENT, COMMENT_BODY]]), {
    cited: new Map<string, CitedPost>([[COMMENT, { author: { id: "alice", kind: "user" } }]]),
  });
  const view = page(
    <NoTooltips>
      <ReferenceNamesProvider>
        <Publisher published={published} />
        <RowText markdown={text} tabStops tree={displayTree(text)} />
      </ReferenceNamesProvider>
    </NoTooltips>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector(`a[data-row-reference="${COMMENT}"]`)?.textContent).toBe(
        CITATION
      )
    );
    expect(view.container.querySelector("[data-dispatch-ref]")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});

async function pasteCopied(copied: { html: string; text: string }) {
  const root = document.body.appendChild(document.createElement("div"));
  const ydoc = new Y.Doc();
  const editor = await createEditor(root, {
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    user: { color: "#0369a1", name: "alice" },
    watchPicture: () => () => {},
    ydoc,
  });
  try {
    editor.reveal();
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/html", copied.html);
    clipboardData.setData("text/plain", copied.text);
    const event = new ClipboardEvent("paste", { cancelable: true, clipboardData });
    act(() => editor.view.dispatchEvent(event));
    expect(event.defaultPrevented).toBe(true);
    const written = editor.getMarkdown();
    const reparsed = loadedEngine()?.parse(written);
    if (reparsed === undefined) throw new Error("the pasted document did not parse again");
    return { document: editor.view.state.doc, reparsed };
  } finally {
    await editor.destroy();
    ydoc.destroy();
    root.remove();
  }
}

function picturesIn(doc: ProseMirrorNode) {
  const pictures: { attrs: ProseMirrorNode["attrs"]; marks: string[] }[] = [];
  doc.descendants((node) => {
    if (node.type.name === "image") {
      pictures.push({ attrs: node.attrs, marks: node.marks.map((mark) => mark.type.name) });
    }
  });
  return pictures;
}

const PICTURE = "dispatch://CORE-1/artifact/shot-png@v1";
const PICTURE_BYTES = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1";

for (const { name, destination, link } of [
  { name: "unlinked", destination: null, link: "" },
  {
    name: "external",
    destination: "https://docs.example/chart",
    link: "https://docs.example/chart",
  },
  { name: "Dispatch", destination: "dispatch://CORE-2", link: "dispatch://CORE-2" },
  {
    name: "activity",
    destination: "dispatch://CORE-2/activity",
    link: "dispatch://CORE-2/activity",
  },
  { name: "log", destination: "dispatch://CORE-2/log", link: "dispatch://CORE-2/log" },
  { name: "unsafe", destination: "javascript:alert(1)", link: "" },
  { name: "stripped", destination: "dispatch://CORE-2/unknown", link: "" },
]) {
  for (const besideReference of [false, true]) {
    test(`copying a loaded ${name} artifact picture ${besideReference ? "beside a reference" : "alone"} pastes authored picture metadata`, async () => {
      const image = `![  shot.png  ](${PICTURE} "image title")`;
      const picture = destination === null ? image : `[${image}](${destination} "link title")`;
      const view = body(besideReference ? `See ${picture} and ${COMMENT}.` : picture);
      try {
        const drawn = await view.findByRole("img", { name: "shot.png" });
        expect(drawn).toHaveAttribute("src", PICTURE_BYTES);
        if (besideReference) {
          await waitFor(() => expect(view.container.textContent).toContain(CITATION));
        }
        const range = document.createRange();
        if (besideReference) range.selectNodeContents(paragraph(view.container));
        else range.selectNode(drawn);
        const copied = copy(range);
        expect(copied.prevented).toBe(true);
        expect(copied.text).toBe(besideReference ? `See  and ${COMMENT}.` : "");
        const html = markup(copied.html);
        const restored = html.querySelector("img");
        expect(restored?.getAttribute("src")).toBe(PICTURE);
        expect(restored?.getAttribute("alt")).toBe("  shot.png  ");
        expect(restored?.getAttribute("title")).toBe("image title");
        expect(restored?.getAttribute("data-link") ?? "").toBe(link);
        expect(restored?.closest("a")?.getAttribute("href") ?? "").toBe(link);
        expect(restored?.closest("a")?.getAttribute("title") ?? "").toBe(
          link === "" ? "" : "link title"
        );
        expect(view.container.querySelector("img")).toHaveAttribute("src", PICTURE_BYTES);
        const pasted = await pasteCopied(copied);
        for (const doc of [pasted.document, pasted.reparsed]) {
          expect(picturesIn(doc)).toEqual([
            {
              attrs: {
                alt: "  shot.png  ",
                link,
                linkTitle: link === "" ? "" : "link title",
                src: PICTURE,
                title: "image title",
              },
              marks: [],
            },
          ]);
        }
      } finally {
        view.unmount();
      }
    });
  }
}

for (const held of [false, true]) {
  for (const { name, alt, caption } of [
    { name: "empty", alt: "", caption: "shot-png" },
    { name: "padded", alt: "  shot.png  ", caption: "shot.png" },
  ]) {
    test(`copying a ${held ? "held" : "loaded"} artifact picture keeps ${name} raw alt without using its caption`, async () => {
      const markdown = `[![${alt}](${PICTURE} "image title")](https://docs.example/chart "link title")`;
      const view = page(
        <ReferenceReadsHeld.Provider value={held}>
          <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
        </ReferenceReadsHeld.Provider>
      );
      try {
        await waitFor(() =>
          expect(view.container.querySelector("[data-dispatch-picture]")?.textContent).toBe(
            held ? caption : ""
          )
        );
        if (held) expect(view.container.querySelector("img")).toBeNull();
        else await view.findByRole("img", { name: caption });
        const copied = copy(whole(paragraph(view.container)));
        expect(copied.prevented).toBe(true);
        expect(copied.text).toBe(held ? caption : "");
        const pasted = await pasteCopied(copied);
        for (const doc of [pasted.document, pasted.reparsed]) {
          expect(picturesIn(doc)).toEqual([
            {
              attrs: {
                alt,
                link: "https://docs.example/chart",
                linkTitle: "link title",
                src: PICTURE,
                title: "image title",
              },
              marks: [],
            },
          ]);
        }
        expect(view.container.querySelector("img[src]") === null).toBe(held);
      } finally {
        view.unmount();
      }
    });
  }
}

test("an older artifact placeholder without raw-alt metadata copies its display caption", async () => {
  const view = body(`![shot.png](${PICTURE} "image title")`);
  try {
    await view.findByRole("img", { name: "shot.png" });
    view.container.querySelector("[data-dispatch-picture]")?.removeAttribute("data-picture-alt");
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    const pasted = await pasteCopied(copied);
    expect(picturesIn(pasted.document)[0]?.attrs).toEqual({
      alt: "shot.png",
      link: "",
      linkTitle: "",
      src: PICTURE,
      title: "image title",
    });
  } finally {
    view.unmount();
  }
});

test("selecting only some held picture caption words stays on the browser's copy path", async () => {
  const view = page(
    <ReferenceReadsHeld.Provider value={true}>
      <MarkdownBody markdown={`![shot.png](${PICTURE})`} taskComments={WHOLE_TEXT} />
    </ReferenceReadsHeld.Provider>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toBe("shot.png"));
    const words = view.container.querySelector("[data-dispatch-picture]")?.firstChild;
    if (!(words instanceof Text)) throw new Error("the held caption is not text");
    const range = document.createRange();
    range.setStart(words, 1);
    range.setEnd(words, 4);
    const copied = copy(range);
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

for (const { name, source } of [
  { name: "artifact", source: PICTURE },
  { name: "web", source: "https://images.example/chart.png" },
]) {
  test(`copying a mixed text and ${name} picture link leaves the destination on text alone`, async () => {
    const view = body(
      `[before ![chart](${source} "image title") after](https://docs.example/chart "link title") and ${COMMENT}.`
    );
    try {
      await view.findByRole("img", { name: "chart" });
      await waitFor(() => expect(view.container.textContent).toContain(CITATION));
      const copied = copy(whole(paragraph(view.container)));
      expect(copied.text).toBe(`before  after and ${COMMENT}.`);
      const pasted = await pasteCopied(copied);
      expect(picturesIn(pasted.document)).toEqual([
        {
          attrs: { alt: "chart", link: "", linkTitle: "", src: source, title: "image title" },
          marks: [],
        },
      ]);
      const words: { text: string; href: unknown }[] = [];
      pasted.document.descendants((node) => {
        if (node.isText && node.marks.some((mark) => mark.type.name === "link")) {
          words.push({
            href: node.marks.find((mark) => mark.type.name === "link")?.attrs.href,
            text: node.text ?? "",
          });
        }
      });
      expect(words).toContainEqual({ href: "https://docs.example/chart", text: "before " });
      expect(words).toContainEqual({ href: "https://docs.example/chart", text: " after" });
    } finally {
      view.unmount();
    }
  });
}

test("a plain web picture alone keeps the browser's copy path", async () => {
  const view = body('![chart](https://images.example/chart.png "image title")');
  try {
    const image = await view.findByRole("img", { name: "chart" });
    const range = document.createRange();
    range.selectNode(image);
    const copied = copy(range);
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a held unlinked artifact picture copies its authored image without a destination", async () => {
  const view = page(
    <ReferenceReadsHeld.Provider value={true}>
      <MarkdownBody markdown={`![shot.png](${PICTURE} "image title")`} taskComments={WHOLE_TEXT} />
    </ReferenceReadsHeld.Provider>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toBe("shot.png"));
    expect(view.container.querySelector("img")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe("shot.png");
    const pasted = await pasteCopied(copied);
    expect(picturesIn(pasted.document)).toEqual([
      {
        attrs: { alt: "shot.png", link: "", linkTitle: "", src: PICTURE, title: "image title" },
        marks: [],
      },
    ]);
    expect(view.container.querySelector("img")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a linked web picture beside a copied reference keeps its existing image attributes", async () => {
  const view = body(
    `[![chart](https://images.example/chart.png "image title")](https://docs.example/chart "link title") and ${COMMENT}.`
  );
  try {
    await view.findByRole("img", { name: "chart" });
    await waitFor(() => expect(view.container.textContent).toContain(CITATION));
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.text).toBe(` and ${COMMENT}.`);
    const pasted = await pasteCopied(copied);
    expect(picturesIn(pasted.document)).toEqual([
      {
        attrs: {
          alt: "chart",
          link: "https://docs.example/chart",
          linkTitle: "link title",
          src: "https://images.example/chart.png",
          title: "image title",
        },
        marks: [],
      },
    ]);
  } finally {
    view.unmount();
  }
});

test("a failed artifact picture keeps its fallback words on the browser's copy path", async () => {
  const view = body(`[![shot.png](${PICTURE} "image title")](https://docs.example/chart)`);
  try {
    const image = await view.findByRole("img", { name: "shot.png" });
    act(() => image.dispatchEvent(new Event("error")));
    await view.findByText("CORE-1 shot-png");
    expect(view.container.querySelector("img")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("copying an artifact picture whose outer target is missing does not restore its removed link", async () => {
  const getComment = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "COMMENT_NOT_FOUND", error: "no comment" })
  );
  const view = body(`[![shot.png](${PICTURE} "image title")](${COMMENT} "link title")`);
  try {
    const image = await view.findByRole("img", { name: "shot.png" });
    await waitFor(() =>
      expect(image.closest("a")).toHaveAttribute("data-dispatch-missing", COMMENT)
    );
    expect(image.closest("a")).not.toHaveAttribute("href");
    const range = document.createRange();
    range.selectNode(image);
    const copied = copy(range);
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe("");
    expect(markup(copied.html).querySelector("img")?.getAttribute("data-link")).toBeNull();
    const pasted = await pasteCopied(copied);
    expect(picturesIn(pasted.document)).toEqual([
      {
        attrs: { alt: "shot.png", link: "", linkTitle: "", src: PICTURE, title: "image title" },
        marks: [],
      },
    ]);
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});
