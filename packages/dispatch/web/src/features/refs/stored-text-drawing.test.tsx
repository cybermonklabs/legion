import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { snippetSource } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import fixtures from "./__fixtures__/display-trees.json";
import {
  forgetStoredTextReader,
  useMarkdownHeadline,
  useStoredTextReader,
} from "./display-reading";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import {
  loadedEngine,
  type MarkdownEngine,
  setParseWorkerFactory,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { treeHead } from "./tree-fragment";

/**
 * The views draw the reading Go made of a stored text and parse no markdown for it.
 *
 * Every tree here is Go's own, from the fixture `pmdoc`'s `TestWebDisplayFixture` writes and CI
 * checks: a tree the browser's parser made would prove nothing about the trees the server
 * sends.
 *
 * How the parses are counted: the shared engine (`markdown-engine.ts`) is one object the whole
 * page holds, and its `parse` is the only markdown parser any of these three surfaces can
 * reach - `useRenderedMarkdown`, the mermaid pass and `useMarkdownHeadline` all go through it,
 * and the parse worker is asked only for a body the engine was given no tree for. So `parses`
 * below counts every parse these surfaces could make, and the parse-worker factory throws, so a
 * body that reached the worker instead would fail the test rather than slip past the counter.
 * The last row is the control: a text Dispatch does not store is parsed, and the counter sees
 * it.
 */
let parses = 0;
let engine: MarkdownEngine;
let countedParse: Mock<MarkdownEngine["parse"]>;

/** One fixture case: the stored text and the readings Go made of it. */
interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DisplayTree;
  readonly version: DisplayTree;
  readonly snippet?: DisplayTree;
}

function stored(name: string): Fixture {
  const found = (fixtures as Fixture[]).find((fixture) => fixture.name === name);
  if (found === undefined) {
    throw new Error(`no stored text named ${name} in the display-tree fixture`);
  }
  return found;
}

function withQueries(children: ReactNode): ReactNode {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
  const loaded = loadedEngine();
  if (loaded === undefined) {
    throw new Error("the Markdown engine did not load");
  }
  engine = loaded;
});

beforeEach(() => {
  parses = 0;
  const own = engine.parse.bind(engine);
  countedParse = spyOn(engine, "parse").mockImplementation((...args) => {
    parses += 1;
    return own(...args);
  });
  setParseWorkerFactory(() => {
    throw new Error("a stored text was sent to the parse worker");
  });
});

afterEach(() => {
  try {
    setParseWorkerFactory(undefined);
    cleanup();
  } finally {
    // Last, and even when a step above throws: the engine outlives this file, and every later
    // file of the process parses with it.
    countedParse.mockRestore();
  }
});

test("MarkdownBody draws a stored text's tree and parses no markdown for it", () => {
  const body = stored("formatted-body");
  const view = render(withQueries(<MarkdownBody markdown={body.markdown} tree={body.latest} />));
  const root = view.container.querySelector("[data-markdown-fallback]");
  expect(root).toBeNull();
  expect(view.container.querySelector("h1")?.textContent).toBe("Deploy");
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(view.container.querySelector("code")?.textContent).toBe("make check");
  expect(view.container.querySelectorAll("li")).toHaveLength(2);
  expect(parses).toBe(0);
});

test("MarkdownPreview draws a stored text's tree and parses no markdown for it", () => {
  const body = stored("formatted-body");
  const view = render(
    withQueries(<MarkdownPreview lines={2} markdown={body.markdown} tree={body.latest} />)
  );
  expect(view.container.textContent).toContain("Deploy");
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(parses).toBe(0);
});

function Headline({ max, tree }: { max: number; tree: DisplayTree }): ReactNode {
  return <span data-headline="">{useMarkdownHeadline(tree, max)?.text}</span>;
}

test("useMarkdownHeadline takes the plain words of a tree and parses no markdown", async () => {
  const body = stored("formatted-body");
  const view = render(withQueries(<Headline max={100} tree={body.latest} />));
  await waitFor(() => {
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe(
      "Deploy Stop the deploy and run make check first. one item two"
    );
  });
  expect(parses).toBe(0);
});

test("a headline writes a reference as a rendered body's link reads it before its title resolves", async () => {
  const body = stored("a-reference");
  const view = render(withQueries(<Headline max={100} tree={body.latest} />));
  await waitFor(() => {
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe(
      "Tracked as dispatch://CORE-1 since Monday."
    );
  });
  expect(parses).toBe(0);
});

test("a mermaid block is drawn from the tree with no second parse of the body", () => {
  const body = stored("a-mermaid-block");
  const view = render(withQueries(<MarkdownBody markdown={body.markdown} tree={body.latest} />));
  expect(view.container.querySelector("pre[data-language='mermaid']")).not.toBeNull();
  // The open-fence check is the one thing that would parse the body again
  // (`mermaid-diagrams.ts`); a stored text's fences are closed, so the drawing asks for none.
  expect(parses).toBe(0);
});

test("a preview marks the runs the server matched, from the snippet's own tree", () => {
  const hit = stored("a-marked-snippet");
  if (hit.snippet === undefined) {
    throw new Error("the marked snippet carries no snippet tree");
  }
  const view = render(
    withQueries(
      <MarkdownPreview
        highlightClassName="hit"
        lines={2}
        markdown={hit.markdown}
        tree={hit.snippet}
      />
    )
  );
  const marks = [...view.container.querySelectorAll("mark")];
  expect(marks.map((mark) => mark.textContent)).toEqual(["deploy", "port"]);
  expect(marks.every((mark) => mark.className === "hit")).toBe(true);
  expect(parses).toBe(0);
});

test("a hit inside a reference's own words is drawn inside the reference, in the surface's class", async () => {
  // The snippet's own text cites `dispatch://CORE-1`, so the preview resolves that reference and
  // reads the issue's summary; without the spy that read reaches the network and the row fails on
  // it rather than on what it asserts (main's #2906 made a snippet's references its body's own).
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Design decision",
  });
  const hit = stored("a-marked-reference");
  if (hit.snippet === undefined) {
    throw new Error("the marked reference carries no snippet tree");
  }
  try {
    const view = render(
      withQueries(
        <MarkdownPreview
          highlightClassName="hit"
          lines={2}
          markdown={snippetSource(hit.markdown)}
          tree={hit.snippet}
        />
      )
    );
    // The title has not come yet, so the reference draws the words with the server's mark
    // where the server put it, over `CORE-1` and not the scheme; the title replaces them later.
    const mark = view.container.querySelector("mark");
    expect(mark?.className).toBe("hit");
    expect(mark?.textContent).toBe("CORE-1");
    expect(mark?.closest("[data-dispatch-ref]")?.textContent).toBe("dispatch://CORE-1");
    expect(parses).toBe(0);
    // The summary read the reference made is answered inside `act`, before the spy is let go.
    await act(async () => {
      await getIssueSummary.mock.results[0]?.value;
    });
  } finally {
    getIssueSummary.mockRestore();
  }
});

test("a view that shows the head of a text cuts the tree and parses nothing", () => {
  const body = stored("a-long-answer");
  const view = render(
    withQueries(
      <MarkdownPreview lines={3} markdown={body.markdown} tree={treeHead(body.latest, 40)} />
    )
  );
  const shown = view.container.textContent ?? "";
  expect(shown.endsWith("…")).toBe(true);
  expect(shown.length).toBeLessThanOrEqual(42);
  expect(body.markdown.startsWith(shown.slice(0, -1))).toBe(true);
  expect(parses).toBe(0);
});

test("a cut short of the whole text leaves it whole", () => {
  const body = stored("one-paragraph");
  expect(treeHead(body.latest, 400)).toBe(body.latest);
});

test("the version mode keeps the attributes the server wrote, where the latest reading drops them", () => {
  const decision = stored("an-answered-decision");
  expect(JSON.stringify(decision.version)).toContain("answered");
  expect(JSON.stringify(decision.latest)).not.toContain("answered");
});

function EmptyHeadline(): ReactNode {
  return <span data-headline="">{useMarkdownHeadline(undefined, 100, "")?.text}</span>;
}

test("an empty stored text draws nothing, parses nothing and loads no reader", () => {
  forgetStoredTextReader();
  const reader = renderHook(() => useStoredTextReader());
  try {
    const view = render(withQueries(<MarkdownBody markdown="" />));
    expect(view.container.textContent).toBe("");
    expect(view.container.querySelector("[data-markdown-fallback]")).toBeNull();
    expect(view.container.querySelector("[data-markdown-pending]")).toBeNull();
    const headlineView = render(withQueries(<EmptyHeadline />));
    expect(headlineView.container.querySelector("[data-headline]")?.textContent).toBe("");
    expect(parses).toBe(0);
    expect(reader.result.current).toBe("idle");
  } finally {
    reader.unmount();
  }
});

test("a text Dispatch does not store is parsed, which is what the counter counts", () => {
  const view = render(withQueries(<MarkdownBody markdown="Stop the **deploy**." />));
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(parses).toBeGreaterThan(0);
});
