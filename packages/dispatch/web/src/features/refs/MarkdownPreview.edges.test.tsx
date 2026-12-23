import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";

import { snippetSource } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { AskRead, DisplayTree, IssueReferenceSummary } from "../../api/types";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { loadedEngine, useMarkdownHeadline, warmMarkdownRenderer } from "./markdown-engine";
import { ReferenceHostIs } from "./reference-host";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, DRAWING_CASES, formTree, withoutFormComments } from "./task-form-drawing-fixture";
import { Unfurl } from "./Unfurl";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Design decision",
};

const CORE_1_DRAWN = '[aria-label="CORE-1, In progress, Design decision"]';

function tree(name: string): DisplayTree {
  const found = (fixtures as { name: string; latest: DisplayTree }[]).find(
    (fixture) => fixture.name === name
  );
  if (found === undefined) {
    throw new Error(`no stored text named ${name} in the display-tree fixture`);
  }
  return found.latest;
}

function stored(name: string): { markdown: string; snippet: DisplayTree } {
  const found = (fixtures as { name: string; markdown: string; snippet?: DisplayTree }[]).find(
    (fixture) => fixture.name === name
  );
  if (found?.snippet === undefined) {
    throw new Error(`no marked snippet named ${name} in the display-tree fixture`);
  }
  return { markdown: found.markdown, snippet: found.snippet };
}

function askRead(question: string): AskRead {
  return {
    ask: {
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      author: { id: "alice", kind: "user" },
      question,
      question_tree: loadedEngine()?.parse(question)?.toJSON() as DisplayTree,
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
}

function Providers({ children }: { children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

function preview(container: HTMLElement): HTMLElement {
  const element = container.querySelector<HTMLElement>("[data-markdown-preview]");
  if (element === null) throw new Error("no MarkdownPreview rendered");
  return element;
}

afterEach(() => {
  cleanup();
});

test("a preview's clamp is its own display: no display utility that outranks line-clamp, and no prose width cap", async () => {
  const view = render(<MarkdownPreview taskComments={WHOLE_TEXT} lines={1} markdown="**held**" />);
  try {
    const classes = preview(view.container).className.split(/\s+/);
    expect(classes).toContain("line-clamp-1");
    expect(classes).toContain("max-w-none");
    for (const display of ["block", "inline", "inline-block", "flex", "inline-flex", "grid"]) {
      expect(classes).not.toContain(display);
    }
  } finally {
    view.unmount();
  }
});

test("right-to-left text keeps its characters in order, its marks on the words marked, and no syntax", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const source = "שלום **עולם**, ראה `kubectl get pods` ו-dispatch://CORE-1. مرحبا *بالعالم*";
  const view = render(
    <Providers>
      <MarkdownPreview taskComments={WHOLE_TEXT} lines={1} markdown={source} />
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={source} />
    </Providers>
  );
  try {
    const clamped = preview(view.container);
    const body = view.container.querySelector<HTMLElement>(
      ".dispatch-markdown:not([data-markdown-preview])"
    );
    if (body === null) throw new Error("no MarkdownBody rendered");
    for (const element of [clamped, body]) {
      await waitFor(() => expect(element.querySelector(CORE_1_DRAWN)).not.toBeNull());
      expect(element.textContent).toBe("שלום עולם, ראה kubectl get pods ו- CORE-1. مرحبا بالعالم");
      expect(element.querySelector(`${CORE_1_DRAWN} svg[data-status-glyph]`)).toHaveAttribute(
        "aria-label",
        "In progress"
      );
      expect(element.querySelector("strong")?.textContent).toBe("עולם");
      expect(element.querySelector("em")?.textContent).toBe("بالعالم");
      expect(element.querySelector("code")?.textContent).toBe("kubectl get pods");
      expect(element.getAttribute("data-markdown-fallback")).toBeNull();
    }
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a preview inside a link holds no link of its own, and a click on its reference follows the host", async () => {
  const user = userEvent.setup();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const view = render(
    <Providers>
      <Routes>
        <Route
          element={
            <ReferenceHostIs host="control">
              <Link to="/host">
                <MarkdownPreview
                  taskComments={WHOLE_TEXT}
                  lines={2}
                  markdown="see [the docs](https://example.com/docs) and dispatch://CORE-1"
                />
              </Link>
            </ReferenceHostIs>
          }
          path="/"
        />
        <Route element={<p>Host page</p>} path="/host" />
        <Route element={<p>Reference page</p>} path="/issues/:key" />
      </Routes>
    </Providers>
  );
  try {
    const element = preview(view.container);
    await waitFor(() => expect(element.querySelector(CORE_1_DRAWN)).not.toBeNull());
    expect(element.querySelector("a")).toBeNull();
    expect(within(view.container).getAllByRole("link")).toHaveLength(1);
    const reference = element.querySelector<HTMLElement>("[data-dispatch-ref]");
    expect(reference?.getAttribute("data-dispatch-ref")).toBe("dispatch://CORE-1");
    expect(reference?.hasAttribute("href")).toBe(false);
    expect(reference?.textContent?.trim()).toBe("CORE-1");
    expect(reference?.querySelector("svg[data-status-glyph]")).not.toBeNull();
    const docs = Array.from(element.querySelectorAll("[data-markdown-link]")).find(
      (link) => link.textContent === "the docs"
    );
    expect(docs).toBeDefined();
    if (reference === null || reference === undefined) throw new Error("no reference rendered");
    await user.click(reference);
    expect(await screen.findByText("Host page")).toBeDefined();
    expect(screen.queryByText("Reference page")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("search hits mark the runs the server matched, and a reference it matched is marked whole", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const hit = stored("a-marked-word-and-reference");
  const view = render(
    <Providers>
      <MarkdownPreview
        taskComments={EMPTY_CUT}
        highlightClassName="hit"
        lines={2}
        markdown={snippetSource(hit.markdown)}
        tree={hit.snippet}
      />
    </Providers>
  );
  try {
    const element = preview(view.container);
    await waitFor(() => expect(element.querySelector(CORE_1_DRAWN)).not.toBeNull());
    const marks = Array.from(element.querySelectorAll("mark"), (mark) => mark.textContent);
    expect(marks).toEqual(["port", "CORE-1"]);
    const marked = element
      .querySelector("[data-dispatch-ref] mark")
      ?.closest("[data-dispatch-ref]");
    expect(marked?.getAttribute("data-dispatch-ref")).toBe("dispatch://CORE-1");
    expect(element.textContent).not.toContain("dispatch://");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

function Headline({
  markdown,
  max,
  taskComments = WHOLE_TEXT,
  tree,
}: {
  markdown?: string;
  max: number;
  taskComments?: TaskCommentScope;
  tree?: DisplayTree;
}): ReactNode {
  const headline = useMarkdownHeadline(tree, max, taskComments, markdown);
  return headline === undefined ? null : (
    <output data-cut={String(headline.cut)}>{headline.text}</output>
  );
}

test("a headline writes a reference it has not read as written, keeps one in code as written, and never cuts a character in half", async () => {
  const view = render(
    <>
      <Headline max={60} tree={tree("a-headline-with-references")} />
      <Headline max={60} tree={tree("a-headline-of-emoji")} />
      <Headline max={60} tree={tree("a-tag-shaped-run")} />
    </>
  );
  try {
    const [reference, emoji, html] = await waitFor(() => {
      const outputs = Array.from(view.container.querySelectorAll("output"));
      expect(outputs).toHaveLength(3);
      return outputs;
    });
    expect(reference?.textContent).toBe(
      "Blocked on dispatch://CORE-2/ask/a1, see dispatch://CORE-3"
    );
    expect(reference?.getAttribute("data-cut")).toBe("false");
    const cut = emoji?.textContent ?? "";
    expect(cut).toBe(`a${"😀".repeat(59)}…`);
    expect(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/.test(cut)).toBe(false);
    expect(emoji?.getAttribute("data-cut")).toBe("true");
    expect(html?.textContent).toBe("Use Array<string> here");
  } finally {
    view.unmount();
  }
});

test("a headline of a body holding the Legion footer reads its words with no comment in them", async () => {
  const footer = '<!-- legion: {"session":"01HQ8F3K2M4N5P6Q7R8S9T0V","phase":"retro"} -->';
  const view = render(<Headline markdown={`**Retro** complete.\n\n${footer}`} max={60} />);
  try {
    const headline = await waitFor(() => {
      const output = view.container.querySelector("output");
      expect(output).not.toBeNull();
      return output as HTMLElement;
    });
    expect(headline.textContent).toBe("Retro complete.");
    expect(headline.getAttribute("data-cut")).toBe("false");
  } finally {
    view.unmount();
  }
});

test("an ask's unfurl card shows its question once, even when the question ends in an ellipsis", async () => {
  await warmMarkdownRenderer();
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead("Should we wait for **CORE-2**…"));
  const view = render(
    <Providers>
      <Unfurl body="dispatch://CORE-1/ask/ask-1" />
    </Providers>
  );
  try {
    const card = await within(view.container).findByRole("link", {
      name: "Should we wait for CORE-2…",
    });
    expect(card.querySelector("[data-markdown-preview]")).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("an ask's unfurl card never borrows its issue's status, and reads no issue, while the ask loads", async () => {
  jest.useFakeTimers();
  const getAsk = spyOn(api, "getAsk").mockReturnValue(Promise.withResolvers<AskRead>().promise);
  const getIssue = spyOn(api, "getIssue");
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issue);
  const view = render(
    <Providers>
      <Unfurl body="dispatch://CORE-1/ask/ask-1" />
    </Providers>
  );
  try {
    await waitFor(() => expect(getAsk).toHaveBeenCalledWith("ask-1"));
    await tick(20);
    const card = within(view.container).getByRole("link");
    expect(card.textContent).toBe("dispatch://CORE-1/ask/ask-1");
    expect(card.textContent).not.toContain("in_progress");
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    realClock();
    view.unmount();
    getAsk.mockRestore();
    getIssue.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("a long ask's unfurl card shows the whole question under its cut title, formatted", async () => {
  await warmMarkdownRenderer();
  const question = `**Which** of these ${"options ".repeat(10)}ships first?`;
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead(question));
  const view = render(
    <Providers>
      <Unfurl body="dispatch://CORE-1/ask/ask-1" />
    </Providers>
  );
  try {
    const card = await within(view.container).findByRole("link", { name: /^Which of these/ });
    await waitFor(() =>
      expect(card.querySelector("[data-markdown-preview] strong")).not.toBeNull()
    );
    expect(card.firstElementChild?.textContent).toEndWith("…");
    expect(card.querySelector("[data-markdown-preview]")?.textContent).toEndWith("ships first?");
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

async function headlineOf(
  tree: DisplayTree,
  taskComments: TaskCommentScope = WHOLE_TEXT
): Promise<{ kept: boolean; text: string | null }> {
  const before = structuredClone(tree);
  const view = render(<Headline max={200} taskComments={taskComments} tree={tree} />);
  try {
    const output = await waitFor(() => {
      const found = view.container.querySelector("output");
      expect(found).not.toBeNull();
      return found as HTMLOutputElement;
    });
    return { kept: Bun.deepEquals(tree, before, true), text: output.textContent };
  } finally {
    view.unmount();
  }
}

for (const { hidden, name, shown, tree } of DRAWING_CASES) {
  test(`a headline of ${name} reads as the same tree with only the form's comment taken out`, async () => {
    const drawn = await headlineOf(tree());
    const reference = await headlineOf(withoutFormComments(tree()));
    expect(drawn.text).toBe(reference.text);
    expect(drawn.kept, "the tree reads as it did before").toBe(true);
    for (const value of shown) expect(drawn.text).toContain(value);
    if (hidden > 0) expect(drawn.text).not.toContain("<!--");
  });
}

test("a headline under the empty cut reads the form's comment as written", async () => {
  const read = await headlineOf(formTree("task-form-unchecked-quote"), EMPTY_CUT);
  expect(read.text).toBe(`${COMMENT} quoted CHARLIE`);
  expect((await headlineOf(formTree("task-form-unchecked-quote"))).text).toBe("quoted CHARLIE");
});
