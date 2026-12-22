import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ComponentProps, ReactNode } from "react";

import { snippetSource } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import type { DisplayTree, IssueReferenceSummary } from "../../api/types";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { type ReferenceHost, ReferenceHostIs } from "./reference-host";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, DRAWING_CASES, formTree, withoutFormComments } from "./task-form-drawing-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/**
 * `MarkdownPreview` on its own: the inputs a real surface hands it that the one-fixture surface
 * test (`markdown-surfaces.test.tsx`) never does.
 *
 * The highlight rows below are a deliberate behaviour change of this task, not tests bent to
 * pass. They used to hand the preview the matched phrases and assert that the browser found
 * those words in its own rendered text; the server now reads the hit's snippet and marks the
 * runs it matched in the tree it sends (`pmdoc.DisplaySnippetJSON`), and the preview draws
 * those marks. So each row hands it the snippet tree Go made - from the fixture `pmdoc`'s
 * `TestWebDisplayFixture` writes and CI checks - and asserts the same thing of the result:
 * which words are marked, and that no syntax and no `dispatch://` is left in what a reader
 * sees.
 */

/** One marked snippet of the display-tree fixture, by name. */
function stored(name: string): { markdown: string; snippet: DisplayTree } {
  const found = (fixtures as { name: string; markdown: string; snippet?: DisplayTree }[]).find(
    (fixture) => fixture.name === name
  );
  if (found?.snippet === undefined) {
    throw new Error(`no marked snippet named ${name} in the display-tree fixture`);
  }
  return { markdown: found.markdown, snippet: found.snippet };
}

/** CORE-1's summary read, which a reference to it shows. */
const issue: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Design decision",
};

/** A preview's own props, with the shape of the host it is drawn in: whether a reference in it
 *  is a live link is the host's property, never a prop of the preview (`ReferenceHostIs`). */
type PreviewProps = Omit<ComponentProps<typeof MarkdownPreview>, "taskComments"> & {
  host?: ReferenceHost;
  taskComments?: TaskCommentScope;
};

/** Renders one preview under a query client (a reference inside resolves its title through
 *  one), and hands back its root and a rerender with new props. */
function renderPreview(props: PreviewProps) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrap = ({
    host = "record",
    taskComments = WHOLE_TEXT,
    ...next
  }: PreviewProps): ReactNode => (
    <QueryClientProvider client={client}>
      <ReferenceHostIs host={host}>
        <MarkdownPreview {...next} taskComments={taskComments} />
      </ReferenceHostIs>
    </QueryClientProvider>
  );
  const view = render(wrap(props));
  const preview = (): HTMLElement => {
    const element = view.container.querySelector<HTMLElement>("[data-markdown-preview]");
    if (element === null) throw new Error("no MarkdownPreview rendered");
    return element;
  };
  return { preview, rerender: (next: PreviewProps) => view.rerender(wrap(next)), view };
}

function marks(element: HTMLElement): (string | null)[] {
  return Array.from(element.querySelectorAll("mark"), (mark) => mark.textContent);
}

function words(element: HTMLElement): string {
  return (element.textContent ?? "").replace(/\s+/g, " ").trim();
}

/** The element a reference to CORE-1 renders into, once CORE-1's summary is read: it names the
 *  issue by its key, its status's words and its title, and draws the status mark and the key. */
const CORE_1_DRAWN = '[aria-label="CORE-1, In progress, Design decision"]';

// The parse worker's fake is restored first: that ends a wait no body ended
// (`parse-worker-fixture.ts`), which closes the act the wait holds open before `cleanup`
// unmounts. A row that reaches its deadline never reaches its own `finally`.
afterEach(() => {
  restoreParseWorker();
  cleanup();
});

test("a hit inside bold or code text is marked inside the formatting, with no syntax left", async () => {
  // q="bold word" and q=code: `**<mark>Bold</mark>** <mark>word</mark>, see `<mark>code</mark>``.
  const hit = stored("marks-inside-formatting");
  const { preview, view } = renderPreview({
    highlightClassName: "hit",
    lines: 2,
    markdown: hit.markdown,
    tree: hit.snippet,
  });
  try {
    await waitFor(() => expect(preview().querySelector("strong")).not.toBeNull());
    expect(preview().querySelector("strong mark")?.textContent).toBe("Bold");
    expect(preview().querySelector("code mark")?.textContent).toBe("code");
    expect(marks(preview())).toEqual(["Bold", "word", "code"]);
    expect(preview().textContent).not.toContain("**");
    expect(preview().textContent).not.toContain("`");
  } finally {
    view.unmount();
  }
});

test("a hit inside a dispatch:// reference keeps its highlight on the key the reference draws", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  // q=CORE-1, as Postgres answers it: `Tracked as dispatch://<b>CORE</b><b>-1</b> since
  // Monday` - ts_headline marks the address's words one by one, so the reference stands in three
  // text nodes. The preview reads it whole, draws the issue's status mark and its key, and marks
  // the key whole.
  const bare = stored("a-marked-reference");
  const { preview, rerender, view } = renderPreview({
    highlightClassName: "hit",
    lines: 2,
    markdown: snippetSource(bare.markdown),
    tree: bare.snippet,
  });
  try {
    await waitFor(() => expect(preview().querySelector(CORE_1_DRAWN)).not.toBeNull());
    const reference = preview().querySelector<HTMLElement>("[data-dispatch-ref]");
    if (reference === null) throw new Error("the reference did not render as one");
    expect(reference.textContent?.trim()).toBe("CORE-1");
    expect(reference.querySelector("svg[data-status-glyph]")).toHaveAttribute(
      "aria-label",
      "In progress"
    );
    expect(marks(preview())).toEqual(["CORE-1"]);
    expect(reference.querySelector("mark")?.textContent).toBe("CORE-1");
    expect(words(preview())).toBe("Tracked as CORE-1 since Monday.");

    // The same search over a bare key: `Tracked as <b>CORE</b><b>-1</b> since Monday`.
    const key = stored("a-marked-key");
    rerender({
      highlightClassName: "hit",
      lines: 2,
      markdown: snippetSource(key.markdown),
      tree: key.snippet,
    });
    await waitFor(() => expect(marks(preview())).toEqual(["CORE-1"]));
    expect(preview().querySelector("[data-dispatch-ref] mark")?.textContent).toBe("CORE-1");
    expect(preview().querySelector(CORE_1_DRAWN)).not.toBeNull();

    // q=design on a hand-written link to the same target: a link whose words its author wrote
    // keeps those words (R8), after the issue's status mark, so the hit is marked where the
    // reader reads it.
    const linkHit = stored("a-marked-link-to-a-reference");
    rerender({
      highlightClassName: "hit",
      lines: 2,
      markdown: snippetSource(linkHit.markdown),
      tree: linkHit.snippet,
    });
    await waitFor(() =>
      expect(preview().querySelector("[data-dispatch-ref]")?.textContent?.trim()).toBe("the design")
    );
    const linked = preview().querySelector<HTMLElement>("[data-dispatch-ref]");
    expect(linked?.querySelector("mark")?.textContent).toBe("design");
    // The author's words keep their own nodes, so the status mark is drawn in the span that
    // opens the link (`portalHost`), before them.
    const glyph = linked?.querySelector("svg[data-status-glyph]") ?? null;
    const authored = Array.from(linked?.childNodes ?? []).find(
      (node) => node instanceof Text && node.data.trim() !== ""
    );
    if (glyph === null || authored === undefined) throw new Error("no glyph or no words drawn");
    expect(glyph).toHaveAttribute("data-status-glyph", "◐");
    expect(
      Boolean(glyph.compareDocumentPosition(authored) & Node.DOCUMENT_POSITION_FOLLOWING)
    ).toBeTrue();
    expect(marks(preview())).toEqual(["design"]);
    expect(preview().textContent).not.toContain("](");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a hit on a stored autolink's key reads as the reference it links to, its key marked whole", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  // q=CORE over the link a document stores for the autolink `<dispatch://CORE-1>`, as Postgres
  // answers it once the cut is widened back to the whole link: `See
  // [dispatch://<b>CORE</b>-1](dispatch://<b>CORE</b>-1) since Monday.` - ts_headline marks the
  // key in the address as well as in the words. The server keeps the mark on the words alone, so
  // the link still points at CORE-1: a link whose words are its own address reads as the issue's
  // status mark and its key, and a key drawn in place of marked words is marked whole.
  const hit = stored("a-marked-autolink-to-a-reference");
  const { preview, view } = renderPreview({
    highlightClassName: "hit",
    lines: 2,
    markdown: snippetSource(hit.markdown),
    tree: hit.snippet,
  });
  try {
    await waitFor(() => expect(preview().querySelector(CORE_1_DRAWN)).not.toBeNull());
    const reference = preview().querySelector<HTMLElement>("[data-dispatch-ref]");
    if (reference === null) throw new Error("the autolink did not render as a reference");
    expect(reference.textContent?.trim()).toBe("CORE-1");
    expect(reference.querySelector("svg[data-status-glyph]")).not.toBeNull();
    expect(reference.querySelector("mark")?.textContent).toBe("CORE-1");
    expect(marks(preview())).toEqual(["CORE-1"]);
    expect(words(preview())).toBe("See CORE-1 since Monday.");
    expect(preview().textContent).not.toContain("dispatch://");
    await waitFor(() =>
      expect(reference.closest("a")?.getAttribute("href")).toBe("/issues/CORE-1")
    );
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

// q=spec over `[the **spec** rule](dispatch://CORE-1/spec)`: Proof's schema ranks `link` first and
// the search mark last, so the paint draws one anchor around all the words, the strong inside it
// and the mark inside the strong. The words are formatted in part, so they stay where the paint
// drew them, and the mark among them takes the surface's class as every other mark the paint
// drew does. The tree is written here, since the fixture holds no such snippet.
test("a search mark inside a marked link keeps the surface's class", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    ...issue,
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
  });
  const link = { attrs: { href: "dispatch://CORE-1/spec" }, type: "link" };
  const tree: DisplayTree = {
    content: [
      {
        content: [
          { marks: [link], text: "the ", type: "text" },
          {
            marks: [link, { type: "strong" }, { type: "searchHighlight" }],
            text: "spec",
            type: "text",
          },
          { marks: [link], text: " rule", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const { preview, view } = renderPreview({
    highlightClassName: "hit",
    lines: 2,
    markdown: "[the **spec** rule](dispatch://CORE-1/spec)",
    tree,
  });
  try {
    await waitFor(() =>
      expect(preview().querySelector("[data-dispatch-ref]")?.getAttribute("href")).toBe(
        "/issues/CORE-1/spec"
      )
    );
    const links = preview().querySelectorAll("[data-dispatch-ref]");
    expect(
      links.length,
      `the marked link was drawn as ${links.length} links: ${preview().innerHTML}`
    ).toBe(1);
    const [reference] = links;
    expect(reference?.textContent).toBe("the spec rule");
    expect(reference?.querySelector("strong")?.textContent, preview().innerHTML).toBe("spec");
    const mark = reference?.querySelector("mark");
    expect(mark?.textContent).toBe("spec");
    expect(mark?.className, preview().innerHTML).toBe("hit");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a hit marks the word the server matched, not the same letters inside other words", async () => {
  // q=port: `Report the <mark>port</mark> number to the support team before we export`. The
  // server marks whole lexemes, and the preview draws the marks of the tree and adds none of
  // its own, so `support` and `export` stay plain.
  // The last row's plain `CORE-1` is a reference, so the preview reads that issue's summary.
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const hit = stored("a-mark-on-one-word-alone");
  const { preview, view } = renderPreview({
    highlightClassName: "hit",
    lines: 2,
    markdown: hit.markdown,
    tree: hit.snippet,
  });
  try {
    await waitFor(() => expect(preview()).toHaveTextContent("export"));
    expect(marks(preview())).toEqual(["port"]);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a lead with no body shows the lead alone", async () => {
  // A reply quote whose parent is not loaded: `Replying to a message`, and nothing after it.
  const { preview, view } = renderPreview({
    lead: "Replying to a message",
    lines: 1,
    markdown: "",
  });
  try {
    await waitFor(() => expect(preview().textContent).toBe("Replying to a message"));
    expect(preview().getAttribute("data-markdown-fallback")).toBeNull();
  } finally {
    view.unmount();
  }
});

// A trail is the app's own mark after the text, as a lead is its words before it: the "…" a
// search hit's row ends a snippet with where the server cut it out of a longer text.
// It is plain text at the end of the line, inside the clamp, and a preview given none ends as its
// text does.
test("a trail stands after the text as the app's own mark, and a preview given none has none", async () => {
  const { preview, rerender, view } = renderPreview({
    lines: 1,
    markdown: "Draw **each** page and read",
    trail: "…",
  });
  try {
    await waitFor(() => expect(preview().querySelector("strong")?.textContent).toBe("each"));
    expect(preview().textContent).toBe("Draw each page and read…");

    rerender({ lines: 1, markdown: "Draw **each** page and read" });
    await waitFor(() => expect(preview().textContent).toBe("Draw each page and read"));
  } finally {
    view.unmount();
  }
});

test("a Dispatch picture shows as its thumbnail beside its caption, a link only where its host links", async () => {
  // The dashboard is served from an origin, where a picture's same-origin bytes route resolves;
  // at happy-dom's `about:blank` every picture would fail at once (`MarkdownBody.test.tsx`).
  const testWindow = window as unknown as HappyDOMWindow;
  const pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
  const markdown = "The broken layout: ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
  const { preview, rerender, view } = renderPreview({ host: "control", lines: 2, markdown });
  try {
    await waitFor(() => expect(preview().querySelector("img")).not.toBeNull());
    const thumbnail = preview().querySelector("img");
    expect(thumbnail?.getAttribute("src")).toBe(
      "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
    );
    expect(thumbnail?.className.split(" ")).toEqual(
      expect.arrayContaining(["h-10", "w-10", "object-cover"])
    );
    expect(words(preview())).toBe("The broken layout: shot.png");
    // Shape 2 decided it: the host is a link or a button, so the picture sits in link-styled
    // text and the host is what a click follows.
    expect(preview().querySelector("a")).toBeNull();
    expect(thumbnail?.closest("[data-dispatch-picture]")?.tagName).toBe("SPAN");

    // Shape 1: a record a reader reads, where the picture's link to its page works.
    rerender({ host: "record", lines: 2, markdown });
    await waitFor(() => expect(preview().querySelector("a img")).not.toBeNull());
    expect(preview().querySelector("a")?.getAttribute("href")).toBe(
      "/issues/CORE-1/artifacts/shot-png?v=1"
    );
  } finally {
    view.unmount();
    testWindow.happyDOM.setURL(pageBefore);
  }
});

// A host whose own Enter and click are a row's one action - a search hit - draws each link of its
// preview as the words around it (`linkLook="text"`): no anchor, which would compete with the row,
// and no link look, which would offer a second action. Each is still the preview's inert link
// span (`data-markdown-link`), a reference's keeping its hover card (`data-dispatch-ref`) and
// drawing as every issue reference does, its status mark and its key, and is marked
// `data-link-look="text"`, which the link look (styles.css) skips. The default keeps the link
// look on the same words, so its spans carry no such mark.
test("a link in text mode is plain text: no anchor and no link look, a reference still by its key", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const markdown = "Read [the plan](https://example.com/plan) and dispatch://CORE-1 today.";
  const { preview, rerender, view } = renderPreview({
    host: "control",
    lines: 1,
    linkLook: "text",
    markdown,
  });
  const links = () =>
    Array.from(preview().querySelectorAll("[data-markdown-link]"), (link) => ({
      look: link.getAttribute("data-link-look"),
      reference: link.getAttribute("data-dispatch-ref"),
      text: link.textContent?.trim(),
    }));
  try {
    await waitFor(() => expect(preview().querySelector(CORE_1_DRAWN)).not.toBeNull());
    expect(words(preview())).toBe("Read the plan and CORE-1 today.");
    expect(preview().querySelector("a")).toBeNull();
    expect(links()).toEqual([
      { look: "text", reference: null, text: "the plan" },
      { look: "text", reference: "dispatch://CORE-1", text: "CORE-1" },
    ]);

    rerender({ host: "control", lines: 1, markdown });
    await waitFor(() =>
      expect(links()).toEqual([
        { look: null, reference: null, text: "the plan" },
        { look: null, reference: "dispatch://CORE-1", text: "CORE-1" },
      ])
    );
    expect(preview().querySelector("a")).toBeNull();
    expect(preview().querySelector("[data-link-look]")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a lead is the app's own words: syntax and a reference in it stay literal while the body formats", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  // A session titles itself; its title is the lead of every quote of its messages.
  const lead = "Replying to **Planner** (dispatch://CORE-1) — ";
  const { preview, view } = renderPreview({ lead, lines: 1, markdown: "*body*" });
  try {
    await waitFor(() => expect(preview().querySelector("em")?.textContent).toBe("body"));
    expect(preview().textContent).toBe(`${lead}body`);
    expect(preview().querySelector("strong")).toBeNull();
    expect(preview().querySelector("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a body that is only a code fence shows its code on the line, with no fence and no block", async () => {
  const { preview, view } = renderPreview({
    lines: 1,
    markdown: "```ts\nconst plan = 1;\nsee dispatch://CORE-1\n```",
  });
  try {
    await waitFor(() => expect(preview()).toHaveTextContent("const plan = 1;"));
    const code = preview().querySelector("code");
    expect(code?.textContent?.startsWith("const plan = 1;")).toBe(true);
    expect(code?.textContent).toContain("see dispatch://CORE-1");
    expect(preview().querySelector("pre")).toBeNull();
    expect(preview().textContent).not.toContain("```");
    // Code is code: a reference written inside the fence is not resolved.
    expect(preview().querySelector("[data-dispatch-ref]")).toBeNull();
    expect(preview().getAttribute("data-markdown-fallback")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a body whose first block is a list keeps every item's formatting on one line, without its markers", async () => {
  const { preview, view } = renderPreview({
    lines: 1,
    markdown: "1. **Stop** the deploy\n2. Check `deploy.yml`\n   - nested *note*\n\nThen report.",
  });
  try {
    await waitFor(() => expect(preview()).toHaveTextContent("Then report."));
    expect(words(preview())).toBe("Stop the deploy Check deploy.yml nested note Then report.");
    expect(preview().querySelector("ol, ul, li, p")).toBeNull();
    expect(preview().querySelector("strong")?.textContent).toBe("Stop");
    // The second item's code and the nested item's emphasis: a preview that formats only its
    // first textblock and flattens the rest to plain words loses both.
    expect(preview().querySelector("code")?.textContent).toBe("deploy.yml");
    expect(preview().querySelector("em")?.textContent).toBe("note");
  } finally {
    view.unmount();
  }
});

test("a line break inside a paragraph reads as a space, so nothing after it falls below the clamp", async () => {
  const { preview, view } = renderPreview({
    lines: 1,
    markdown: "first line  \nsecond line\\\nthird line",
  });
  try {
    await waitFor(() => expect(preview()).toHaveTextContent("third line"));
    expect(preview().querySelector("br")).toBeNull();
    expect(words(preview())).toBe("first line second line third line");
  } finally {
    view.unmount();
  }
});

for (const { title, markdown, wholeText } of [
  {
    title: "a refused whole text links a key past its byte order mark in its literal fallback",
    markdown: '\ufeffCORE-1 <span data-dispatch="bogus">a span</span>',
    wholeText: true,
  },
  {
    title:
      "a refused piece keeps a key right after its byte order mark as text and links a later one",
    markdown: '\ufeffCORE-1 cites CORE-1 <span data-dispatch="bogus">a span</span>',
    wholeText: false,
  },
]) {
  test(title, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
    const { preview, view } = renderPreview({ lines: 2, markdown, wholeText });
    try {
      await waitFor(() => {
        expect(preview()).toHaveAttribute("data-markdown-fallback", "true");
        expect(preview()).not.toHaveAttribute("data-markdown-pending");
        expect(preview().textContent?.startsWith("\ufeff")).toBe(true);
        expect(preview().querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveAttribute(
          "href",
          "/issues/CORE-1"
        );
      });
      expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      expect(preview().querySelectorAll('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveLength(
        1
      );
      expect(preview().firstChild?.textContent).toBe(wholeText ? "\ufeff" : "\ufeffCORE-1 cites ");
      expect(preview()).toHaveTextContent('<span data-dispatch="bogus">a span</span>');
      expect(preview().querySelector("span[data-dispatch]")).toBeNull();
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });
}

for (const { title, markdown, wholeText } of [
  {
    title: "a pending whole text links a key past its byte order mark before its parse answers",
    markdown: `\ufeffCORE-1 ${"pending ".repeat(400)}`,
    wholeText: true,
  },
  {
    title:
      "a pending piece keeps a key right after its byte order mark as text and links a later one",
    markdown: `\ufeffCORE-1 cites CORE-1 ${"pending ".repeat(400)}`,
    wholeText: false,
  },
]) {
  test(title, async () => {
    const worker = installFakeParseWorker();
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
    const { preview, view } = renderPreview({ lines: 2, markdown, wholeText });
    try {
      await act(() => worker.waitForRequests(1));
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
      await waitFor(() => {
        expect(preview()).toHaveAttribute("data-markdown-pending", "true");
        expect(preview().textContent?.startsWith("\ufeff")).toBe(true);
        expect(preview().querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveAttribute(
          "href",
          "/issues/CORE-1"
        );
        expect(preview().querySelectorAll('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveLength(
          1
        );
        if (!wholeText) {
          expect(preview().textContent?.startsWith("\ufeffCORE-1 ")).toBe(true);
        }
      });
      await act(() => worker.answer(0));
      await waitFor(() => expect(preview()).not.toHaveAttribute("data-markdown-pending"));
      expect(preview().querySelector(CORE_1_DRAWN)).not.toBeNull();
    } finally {
      restoreParseWorker();
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });
}

// Past `markdownWorkerThreshold` the preview's body is parsed off the page, so this row drives
// the faked worker (`parse-worker-fixture.ts`): the clamp it proves - the whole body parsed,
// never the two lines the reader can see - is the one the dashboard applies to a body that size.
test("a long body is parsed whole in the worker, so formatting past any visible cut renders and leaves no syntax", async () => {
  const worker = installFakeParseWorker();
  const { preview, view } = renderPreview({
    lines: 2,
    markdown: `${"word ".repeat(400)}**held** and [docs](https://example.com/docs)`,
  });
  try {
    await act(() => worker.answer(0));
    await waitFor(() => expect(preview().querySelector("strong")?.textContent).toBe("held"));
    expect(preview().textContent).not.toContain("**");
    expect(preview().textContent).not.toContain("](");
    expect(preview().textContent?.endsWith("held and docs")).toBe(true);
  } finally {
    restoreParseWorker();
    view.unmount();
  }
});

// Inside an Inbox scope a text parsed off the page shows its source first, so its element is built
// once more once the parse lands, and Chromium times the formatted words. That element draws from
// the parse the engine keeps, so the worker is asked once and no element is built after it.
test("inside an Inbox scope a long body's element is built once more once its parse lands, and the worker is asked once", async () => {
  const worker = installFakeParseWorker();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <InboxOpenPaintScope threadId="row-1">
        <MarkdownPreview
          lines={2}
          markdown={`${"word ".repeat(400)}**held**`}
          taskComments={WHOLE_TEXT}
        />
      </InboxOpenPaintScope>
    </QueryClientProvider>
  );
  const preview = () => view.container.querySelector<HTMLElement>("[data-markdown-preview]");
  const built: Element[] = [];
  const watch = new MutationObserver((records) => {
    for (const node of records.flatMap((record) => [...record.addedNodes])) {
      if (node instanceof Element && node.matches("[data-markdown-preview]")) built.push(node);
    }
  });
  watch.observe(view.container, { childList: true, subtree: true });
  try {
    expect(preview()?.querySelector("[data-markdown-source]")).not.toBeNull();
    await act(() => worker.answer(0));
    await waitFor(() => expect(preview()?.querySelector("strong")?.textContent).toBe("held"));
    await flushTasks();
    expect(built.length).toBe(1);
    expect(built[0] === preview()).toBe(true);
    expect(preview()).not.toHaveAttribute("data-markdown-pending");
    expect(preview()).toHaveAttribute("data-inbox-open-text", "");
    expect(preview()?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("0", "row-1"));
    expect(worker.requests.length).toBe(1);
  } finally {
    watch.disconnect();
    view.unmount();
  }
});

test.each([
  ["wordless", `<!-- ${"hidden old ".repeat(300)}-->`, "New readable prose. ".repeat(300), true],
  ["readable", "Old readable prose. ".repeat(300), `<!-- ${"hidden new ".repeat(300)}-->`, false],
] as const)(
  "an older %s worker paint neither reports nor marks the new preview",
  async (_kind, older, current, hasWords) => {
    const worker = installFakeParseWorker();
    const first: boolean[] = [];
    const latest: boolean[] = [];
    const { preview, rerender, view } = renderPreview({
      lines: 2,
      markdown: older,
      elementTiming: "first",
      onTextPaint: (readable) => first.push(readable),
    });
    try {
      await act(() => worker.waitForRequests(1));
      rerender({
        lines: 2,
        markdown: current,
        elementTiming: "first",
        onTextPaint: (readable) => latest.push(readable),
      });
      await act(() => worker.answer(0));
      await act(() => worker.waitForRequests(2));
      expect(preview()).toHaveAttribute("data-markdown-pending", "true");
      expect(words(preview())).toBe(hasWords ? "" : older.trim());
      expect(first).toEqual([]);
      expect(latest).toEqual([]);
      expect(preview()).not.toHaveAttribute("elementtiming");

      await act(() => worker.answer(1));
      expect(preview()).not.toHaveAttribute("data-markdown-pending");
      expect(words(preview())).toBe(hasWords ? current.trim() : "");
      expect(latest).toEqual([hasWords]);
      expect(preview().getAttribute("elementtiming")).toBe(hasWords ? "first" : null);
    } finally {
      view.unmount();
    }
  }
);

test("preview timing reads text once on mount and once on an image repaint, not on rerenders", async () => {
  let prototype: object | null = Object.getPrototypeOf(document.createElement("span"));
  while (prototype !== null && !Object.hasOwn(prototype, "textContent")) {
    prototype = Object.getPrototypeOf(prototype);
  }
  const original =
    prototype === null ? undefined : Object.getOwnPropertyDescriptor(prototype, "textContent");
  const getter = original?.get;
  if (prototype === null || original === undefined || getter === undefined) {
    throw new Error("the preview element has no textContent getter");
  }
  const reports: boolean[] = [];
  let reads = 0;
  Object.defineProperty(prototype, "textContent", {
    ...original,
    get(this: Node) {
      if (this instanceof Element && this.hasAttribute("data-markdown-preview")) reads++;
      return getter.call(this);
    },
  });
  try {
    const props = (markdown: string, elementTiming: string): PreviewProps => ({
      lines: 2,
      markdown,
      elementTiming,
      onTextPaint: (hasWords) => reports.push(hasWords),
    });
    const { preview, rerender } = renderPreview(props("Readable text.", "first"));
    expect(reads).toBe(1);
    expect(reports).toEqual([true]);

    for (let i = 0; i < 10; i++) rerender(props("Readable text.", `next-${i}`));
    await act(async () => {
      for (let i = 0; i < 3; i++) {
        const { promise, resolve } = Promise.withResolvers<number>();
        requestAnimationFrame(resolve);
        await promise;
      }
    });
    expect(reads).toBe(1);
    expect(reports).toEqual([true]);
    expect(preview()).toHaveAttribute("elementtiming", "next-9");

    rerender(props("![Diagram](/icon.svg)", "image"));
    expect(reads).toBe(2);
    expect(reports).toEqual([true, false]);
    expect(preview().querySelector('img[alt="Diagram"]')).not.toBeNull();
    expect(preview()).not.toHaveAttribute("elementtiming");
  } finally {
    Object.defineProperty(prototype, "textContent", original);
  }
});

test("a body the engine cannot parse shows its literal text, led, and never as HTML", async () => {
  // A span of a mark kind this schema has no parser for is a body the parse still throws on
  // (`markdown-engine.test.ts`); raw HTML is no longer one, since the engine draws a block of
  // HTML as a paragraph holding its text. This is a text Dispatch does not store - the only kind
  // the browser still parses - so it carries no tree and no mark: the marks a search hit shows
  // now ride in the snippet's own tree, and a body with no tree has none. That is the deliberate
  // change; what this row holds still is the fallback itself.
  const source = '<span data-dispatch="bogus">alert(1)</span> astrolabe <mark>x</mark>';
  const { preview, rerender, view } = renderPreview({
    lead: "Replying to Planner — ",
    lines: 2,
    markdown: source,
  });
  try {
    await waitFor(() => expect(preview()).toHaveAttribute("data-markdown-fallback", "true"));
    expect(preview().textContent).toBe(`Replying to Planner — ${source}`);
    expect(preview().querySelector("span[data-dispatch]")).toBeNull();
    // The author's own `<mark>` is text, never an element.
    expect(marks(preview())).toEqual([]);

    // Edited into a body that parses, it renders formatted and stops being the fallback.
    rerender({ lines: 2, markdown: "**fixed** astrolabe" });
    await waitFor(() => expect(preview().querySelector("strong")?.textContent).toBe("fixed"));
    expect(preview().getAttribute("data-markdown-fallback")).toBeNull();
    expect(preview().textContent).toBe("fixed astrolabe");
  } finally {
    view.unmount();
  }
});

test("a body holding raw HTML shows its characters and never as HTML", async () => {
  // A comment holding `<script>alert(1)</script> astrolabe <mark>x</mark>`: a text Dispatch has
  // no stored reading of, so the preview parses it as a body. The raw HTML is the characters
  // its author typed, and the body is not the fallback.
  const source = "<script>alert(1)</script> astrolabe <mark>x</mark>";
  const { preview, view } = renderPreview({
    lead: "Replying to Planner — ",
    lines: 2,
    markdown: source,
  });
  try {
    await waitFor(() => expect(preview().textContent).toBe(`Replying to Planner — ${source}`));
    expect(preview().getAttribute("data-markdown-fallback")).toBeNull();
    expect(preview().querySelector("script")).toBeNull();
    // The author's own `<mark>` is text, not an element: nothing in the source drew as HTML,
    // and only a run the server marked in a tree is a `<mark>` here.
    expect(preview().querySelector("mark")).toBeNull();
    expect(marks(preview())).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("the hover text is the whole text as plain words, never its source, and a preview not asked for one has none", async () => {
  const body = (fixtures as { name: string; markdown: string; latest: DisplayTree }[]).find(
    (fixture) => fixture.name === "a-two-block-title"
  );
  if (body === undefined) {
    throw new Error("no stored text named a-two-block-title in the display-tree fixture");
  }
  const { preview, rerender, view } = renderPreview({
    fullTitle: true,
    lines: 1,
    markdown: body.markdown,
    tree: body.latest,
  });
  try {
    await waitFor(() => expect(preview().querySelector("strong")?.textContent).toBe("Stop"));
    // The hover text is the shared projection, which writes an ordered list's item with its
    // number as a rendered body draws it (issue page decisions 66 and 88): `1. one` keeps `1.`.
    await waitFor(() =>
      expect(preview()).toHaveAttribute("title", "Stop the deploy 1. one 2. two")
    );
    rerender({ lines: 1, markdown: body.markdown, tree: body.latest });
    await waitFor(() => expect(preview()).not.toHaveAttribute("title"));
  } finally {
    view.unmount();
  }
});

/** What a full-title preview of `tree` draws once its title has come: its markup, its title and
 *  whether the tree reads as it did before. */
async function drawnPreview(
  tree: DisplayTree,
  taskComments: TaskCommentScope = WHOLE_TEXT
): Promise<{ html: string; kept: boolean; title: string | null }> {
  const before = structuredClone(tree);
  const { preview, view } = renderPreview({
    fullTitle: true,
    lines: 2,
    markdown: "",
    taskComments,
    tree,
  });
  try {
    await waitFor(() => expect(preview()).toHaveAttribute("title"));
    return {
      html: preview().innerHTML,
      kept: Bun.deepEquals(tree, before, true),
      title: preview().getAttribute("title"),
    };
  } finally {
    view.unmount();
  }
}

// The task form's comment (`task-comments.ts`) draws as nothing in the preview's line and in its
// title, from the tree pmdoc's generator recorded for each file of the case table
// (`task-form-drawing-fixture.ts`): each drawing is the drawing of the same tree with only that
// comment taken out of its JSON, and every other comment draws as written.
for (const { hidden, name, shown, tree } of DRAWING_CASES) {
  test(`a preview of ${name} draws its line and its title as the same tree with only the form's comment taken out`, async () => {
    const drawn = await drawnPreview(tree());
    const reference = await drawnPreview(withoutFormComments(tree()));
    expect(drawn.html).toBe(reference.html);
    expect(drawn.title).toBe(reference.title);
    expect(drawn.kept, "the tree reads as it did before").toBe(true);
    for (const value of shown) expect(drawn.title).toContain(value);
    if (hidden > 0) {
      expect(drawn.title).not.toContain("<!--");
      expect(drawn.html).not.toContain("&lt;!--");
    }
  });
}

test("a preview drawn with the empty cut draws the form's comment in its line and its title, as it always has", async () => {
  const drawn = await drawnPreview(formTree("task-form-checked-heading"), EMPTY_CUT);
  expect(drawn.title).toBe(`${COMMENT} Heading CHARLIE`);
  expect(drawn.html).toContain("&lt;!-- --&gt;");
  expect(drawn.kept).toBe(true);
});
