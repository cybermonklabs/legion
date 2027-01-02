import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ComponentProps, ReactNode } from "react";
import { type IssueWithDocuments, linkedIssues } from "../../__tests__/linked-issues";
import { displayTree, snippetSource, snippetTree } from "../../__tests__/display-trees";
import { pictureDocument } from "../../__tests__/document-rows";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { type ReferenceHost, ReferenceHostIs } from "./reference-host";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, DRAWING_CASES, formTree, withoutFormComments } from "./task-form-drawing-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function stored(name: string): { markdown: string; snippet: DisplayTree } {
  const found = (fixtures as { name: string; markdown: string; snippet?: DisplayTree }[]).find(
    (fixture) => fixture.name === name
  );
  if (found?.snippet === undefined) {
    throw new Error(`no marked snippet named ${name} in the display-tree fixture`);
  }
  return { markdown: found.markdown, snippet: found.snippet };
}

const issue: IssueWithDocuments = {
  documents: [],
  key: "CORE-1",
  status: "in_progress",
  title: "Design decision",
};

const pictured: IssueWithDocuments = {
  ...issue,
  documents: [pictureDocument("shot-png")],
};

type PreviewProps = Omit<ComponentProps<typeof MarkdownPreview>, "taskComments"> & {
  host?: ReferenceHost;
  taskComments?: TaskCommentScope;
};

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

const CORE_1_DRAWN = '[aria-label="CORE-1, In progress, Design decision"]';

afterEach(() => {
  restoreParseWorker();
  cleanup();
});

for (const kind of ["comment", "message"] as const) {
  test(`only the preview with a session author converts the UTC timestamp of a ${kind}`, async () => {
    const utc = "2026-03-08T06:30:00Z";
    const markdown = `**Start** at ${utc}.`;
    const selector = `time[datetime="${utc}"]`;
    const identity = {
      document: undefined,
      id: "post-1",
      issue: undefined,
      kind,
    } as const;
    const session = renderPreview({
      lines: 1,
      markdown,
      source: { ...identity, authorKind: "session" },
    });
    const unknown = renderPreview({
      lines: 1,
      markdown,
      source: { ...identity, authorKind: undefined },
    });
    try {
      await waitFor(() => {
        const time = session.preview().querySelector(selector);
        expect(time?.textContent).toBeTruthy();
        expect(time?.textContent).not.toBe(utc);
        expect(unknown.preview().querySelector("strong")?.textContent).toBe("Start");
        expect(words(unknown.preview())).toBe(`Start at ${utc}.`);
        expect(unknown.preview().querySelector(selector)).toBeNull();
      });
    } finally {
      session.view.unmount();
      unknown.view.unmount();
    }
  });
}

test("an agent's preview converts a UTC timestamp in plain words and keeps the blocks before it in one run of text", async () => {
  const utc = "2026-03-08T06:30:00Z";
  const { preview, view } = renderPreview({
    lines: 3,
    markdown: `- one\n- two\n\nBuilt at ${utc}.`,
    source: {
      authorKind: "session",
      document: undefined,
      id: "post-1",
      issue: undefined,
      kind: "comment",
    },
  });
  try {
    await waitFor(() =>
      expect(preview().querySelector(`time[datetime="${utc}"]`)?.textContent).toBeTruthy()
    );
    expect(preview().firstChild?.textContent).toBe("one two ");
    expect(words(preview())).toMatch(/^one two Built at .+\.$/);
    expect(words(preview())).not.toContain(utc);
  } finally {
    view.unmount();
  }
});

test("a hit inside bold or code text is marked inside the formatting, with no syntax left", async () => {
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
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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
    const glyph = linked?.querySelector("svg[data-status-glyph]") ?? null;
    const authored = Array.from(linked?.childNodes ?? []).find(
      (node) => node instanceof Text && node.data.trim() !== ""
    );
    if (glyph === null || authored === undefined) throw new Error("no glyph or no words drawn");
    expect(glyph).toHaveAttribute("data-status-glyph", "in_progress");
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
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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

test("a hit marks the word the server matched, not the same letters inside other words", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(pictured);
  const testWindow = window as unknown as HappyDOMWindow;
  const pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
  const markdown = "The broken layout: ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
  const { preview, rerender, view } = renderPreview({ host: "control", lines: 2, markdown });
  try {
    await waitFor(() => expect(preview().querySelector("img")).not.toBeNull());
    const thumbnail = preview().querySelector("img");
    expect(thumbnail?.getAttribute("src")).toBe("/api/v2/artifacts/artifact-shot-png/versions/1");
    expect(thumbnail?.className.split(" ")).toEqual(
      expect.arrayContaining(["h-10", "w-10", "object-cover"])
    );
    expect(words(preview())).toBe("The broken layout: shot.png");
    expect(preview().querySelector("a")).toBeNull();
    expect(thumbnail?.closest("[data-dispatch-picture]")?.tagName).toBe("SPAN");

    rerender({ host: "record", lines: 2, markdown });
    await waitFor(() => expect(preview().querySelector("a img")).not.toBeNull());
    expect(preview().querySelector("a")?.getAttribute("href")).toBe(
      "/issues/CORE-1/artifacts/shot-png?v=1"
    );
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
    testWindow.happyDOM.setURL(pageBefore);
  }
});

test("a linked picture in a preview inside another control is inert, as a text link there is, and keeps its picture", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(pictured);
  const testWindow = window as unknown as HappyDOMWindow;
  const pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
  const markdown = [
    '[![chart](https://example.com/a.png)](https://u.com "lt")',
    "[![badge](https://example.com/b.png)](dispatch://CORE-1)",
    "[![shot.png](dispatch://CORE-1/artifact/shot-png@v1)](https://u.com)",
    "and [a text link](https://u.com).",
  ].join(" ");
  const { preview, view } = renderPreview({
    host: "control",
    lines: 2,
    markdown,
    tree: displayTree(markdown),
  });
  try {
    await waitFor(() =>
      expect(
        preview().querySelector('img[src="/api/v2/artifacts/artifact-shot-png/versions/1"]')
      ).not.toBeNull()
    );
    expect(preview().querySelector('img[src="https://example.com/a.png"]')).not.toBeNull();
    expect(preview().querySelector('img[src="https://example.com/b.png"]')).not.toBeNull();
    expect(preview().querySelector("a")).toBeNull();
    expect(preview().querySelectorAll("[data-markdown-link]")).toHaveLength(4);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
    testWindow.happyDOM.setURL(pageBefore);
  }
});

test("a link in text mode is plain text: no anchor and no link look, a reference still by its key", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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
    const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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
    const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(issue);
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

test("a superseded worker paint never takes the timing mark of the text it replaced", async () => {
  const worker = installFakeParseWorker();
  const prose = (name: string): string => `${name} readable prose. `.repeat(300).trim();
  const paints: boolean[] = [];
  const { preview, rerender, view } = renderPreview({ lines: 2, markdown: prose("First") });
  try {
    await act(() => worker.answer(0));
    expect(words(preview())).toBe(prose("First"));

    rerender({ lines: 2, markdown: prose("Superseded") });
    await act(() => worker.waitForRequests(2));
    rerender({ lines: 2, markdown: prose("Pending") });
    await act(() => worker.answer(1));
    await act(() => worker.waitForRequests(3));
    expect(words(preview())).toBe(prose("Superseded"));

    rerender({
      lines: 2,
      markdown: prose("First"),
      elementTiming: "current",
      onTextPaint: (hasWords) => {
        paints.push(hasWords);
      },
    });
    expect(words(preview())).toBe(prose("Superseded"));
    expect(preview()).toHaveAttribute("data-markdown-pending", "true");
    expect(preview()).not.toHaveAttribute("elementtiming");
    expect(paints).toEqual([]);

    await act(() => worker.answer(2));
    expect(words(preview())).toBe(prose("Pending"));
    expect(preview()).not.toHaveAttribute("elementtiming");
    expect(paints).toEqual([]);

    await act(() => worker.answer(3));
    expect(words(preview())).toBe(prose("First"));
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true]);
  } finally {
    view.unmount();
  }
});

test("a superseded worker paint clears an existing timing mark without hiding marked pending text", async () => {
  const worker = installFakeParseWorker();
  const prose = (name: string): string => `${name} readable prose. `.repeat(300).trim();
  const paints: boolean[] = [];
  const props: PreviewProps = {
    elementTiming: "current",
    lines: 2,
    markdown: prose("First"),
    onTextPaint: (hasWords) => {
      paints.push(hasWords);
    },
  };
  const { preview, rerender, view } = renderPreview(props);
  try {
    await act(() => worker.answer(0));
    expect(words(preview())).toBe(prose("First"));
    expect(preview()).not.toHaveAttribute("data-markdown-pending");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true]);

    rerender({ ...props, markdown: prose("Ignored") });
    await act(() => worker.waitForRequests(2));
    rerender(props);
    await afterFrameAndTasks();
    expect(words(preview())).toBe(prose("First"));
    expect(preview()).not.toHaveAttribute("data-markdown-pending");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true, true]);

    await act(() => worker.answer(1));
    expect(words(preview())).toBe(prose("First"));
    expect(preview()).not.toHaveAttribute("data-markdown-pending");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true, true]);

    rerender({ ...props, markdown: prose("Superseded") });
    await act(() => worker.waitForRequests(3));
    rerender(props);
    expect(words(preview())).toBe(prose("First"));
    expect(preview()).toHaveAttribute("data-markdown-pending", "true");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true, true]);

    await act(() => worker.answer(2));
    await act(() => worker.waitForRequests(4));
    expect(words(preview())).toBe(prose("Superseded"));
    expect(preview()).toHaveAttribute("data-markdown-pending", "true");
    expect(preview()).not.toHaveAttribute("elementtiming");
    expect(paints).toEqual([true, true]);

    await act(() => worker.answer(3));
    expect(words(preview())).toBe(prose("First"));
    expect(preview()).not.toHaveAttribute("data-markdown-pending");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true, true, true]);
  } finally {
    view.unmount();
  }
});

test("an equal tree keeps a preview's timing mark without another paint notification", async () => {
  const paints: boolean[] = [];
  const props: PreviewProps = {
    elementTiming: "first",
    lines: 2,
    markdown: "Deploy safely.",
    onTextPaint: (hasWords) => {
      paints.push(hasWords);
    },
    tree: snippetTree("Deploy safely."),
  };
  const { preview, rerender, view } = renderPreview(props);
  try {
    await afterFrameAndTasks();
    expect(preview().getAttribute("elementtiming")).toBe("first");
    expect(paints).toEqual([true]);

    rerender({ ...props, elementTiming: "current", tree: structuredClone(props.tree) });
    await afterFrameAndTasks();

    expect(preview().textContent).toBe("Deploy safely.");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true]);
  } finally {
    view.unmount();
  }
});

test("timing enabled after an unobserved paint marks an equal tree without reporting another paint", async () => {
  const paints: boolean[] = [];
  const props: PreviewProps = {
    lines: 2,
    markdown: "Deploy safely.",
    tree: snippetTree("Deploy safely."),
  };
  const { preview, rerender, view } = renderPreview(props);
  try {
    await afterFrameAndTasks();
    expect(preview().textContent).toBe("Deploy safely.");
    expect(preview()).not.toHaveAttribute("elementtiming");

    rerender({
      ...props,
      elementTiming: "current",
      onTextPaint: (hasWords) => {
        paints.push(hasWords);
      },
      tree: structuredClone(props.tree),
    });
    await afterFrameAndTasks();

    expect(preview().textContent).toBe("Deploy safely.");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a preview reports changed trees and decoration paints under unchanged Markdown", async () => {
  const paints: boolean[] = [];
  const props: PreviewProps = {
    elementTiming: "current",
    lines: 2,
    markdown: "Deploy safely.",
    onTextPaint: (hasWords) => {
      paints.push(hasWords);
    },
    tree: snippetTree("Deploy safely."),
  };
  const empty = snippetTree("");
  const { preview, rerender, view } = renderPreview(props);
  try {
    await afterFrameAndTasks();
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true]);

    rerender({ ...props, tree: empty });
    await afterFrameAndTasks();
    expect(preview().textContent).toBe("");
    expect(preview()).not.toHaveAttribute("elementtiming");
    expect(paints).toEqual([true, false]);

    rerender({ ...props, lead: "Reply — ", tree: structuredClone(empty) });
    await afterFrameAndTasks();
    expect(preview().textContent).toBe("Reply — ");
    expect(preview().getAttribute("elementtiming")).toBe("current");
    expect(paints).toEqual([true, false, true]);
  } finally {
    view.unmount();
  }
});

test("a body the engine cannot parse shows its literal text, led, and never as HTML", async () => {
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
    expect(marks(preview())).toEqual([]);

    rerender({ lines: 2, markdown: "**fixed** astrolabe" });
    await waitFor(() => expect(preview().querySelector("strong")?.textContent).toBe("fixed"));
    expect(preview().getAttribute("data-markdown-fallback")).toBeNull();
    expect(preview().textContent).toBe("fixed astrolabe");
  } finally {
    view.unmount();
  }
});

test("a body holding raw HTML shows its characters and never as HTML", async () => {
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
    await waitFor(() =>
      expect(preview()).toHaveAttribute("title", "Stop the deploy 1. one 2. two")
    );
    rerender({ lines: 1, markdown: body.markdown, tree: body.latest });
    await waitFor(() => expect(preview()).not.toHaveAttribute("title"));
  } finally {
    view.unmount();
  }
});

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
