import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { Profiler, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Agent, DisplayTree } from "../../api/types";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { AgentName } from "./AgentName";
import { resetCodeHighlighting } from "./code-highlighting";
import { invalidateGitHubSnippets } from "./github-snippets";
import { MarkdownBody } from "./MarkdownBody";
import * as markdownEngine from "./markdown-engine";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import {
  AddOnWorker,
  addOnAnswers,
  demandsWords,
  described,
  type PaintWatch,
  pageTasks,
  paintedHolders,
  recordMutations,
  timedInboxOpens,
  watchPaint,
} from "./painted-holders-fixture";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);
afterEach(restoreParseWorker);
afterEach(() => invalidateGitHubSnippets());

function Selected({
  children,
  generation = "1",
  selected = true,
}: {
  children: ReactNode;
  generation?: string;
  selected?: boolean;
}): ReactNode {
  return (
    <MemoryRouter>
      <InboxOpenGenerationContext value={generation}>
        <section data-inbox-thread="thread-1">
          <InboxOpenPaintScope threadId={selected ? "thread-1" : undefined}>
            {children}
          </InboxOpenPaintScope>
        </section>
      </InboxOpenGenerationContext>
    </MemoryRouter>
  );
}

function bodyOf(container: HTMLElement): HTMLElement {
  const body = container.querySelector<HTMLElement>(".dispatch-markdown");
  if (body === null) throw new Error("The body did not mount.");
  return body;
}

function canonical(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return JSON.stringify(node.nodeValue);
  if (!(node instanceof Element)) return "";
  const attributes = Array.from(node.attributes)
    .filter(({ name }) => name !== BLOCK_ID_ATTRIBUTE && name !== "elementtiming")
    .map(({ name, value }) => `${name}=${JSON.stringify(value)}`)
    .sort();
  return `<${node.nodeName} ${attributes.join(" ")}>${Array.from(node.childNodes, canonical).join("")}</${node.nodeName}>`;
}

function expectTaggedAtBuild(body: HTMLElement, watch: PaintWatch, prefix: string): string {
  const holders = paintedHolders(body);
  expect(holders.length).toBeGreaterThan(0);
  const tags = new Set(holders.map((holder) => holder.getAttribute("elementtiming")));
  expect(holders.filter((holder) => !holder.hasAttribute("elementtiming")).map(described)).toEqual(
    []
  );
  expect(tags.size).toBe(1);
  const [identifier] = tags;
  expect(identifier).toStartWith(prefix);
  expect(body).not.toHaveAttribute("elementtiming");
  expect(body).toHaveAttribute("data-inbox-open-body", "");
  expect(watch.retagged()).toEqual([]);
  expect(watch.partial()).toEqual([]);
  return identifier as string;
}

const PREFIX = inboxOpenPrefix("1", "thread-1");
const REF = "dispatch://CORE-1/ask/ask-1";
const LINK = "https://github.com/acme/widgets/blob/main/notes.txt#L1-L2";

const WIDE_ROW = "A row of words much wider than the column the body is drawn in";

const CODE_LINE = "const wide = 'a line wider than its block';";

const HOLDERS = [
  "# A heading holding [a link](https://example.com/a)",
  "1. First\n2. Second\n   - Nested one\n   - Nested two",
  "- [x] Done task\n- [ ] Open task",
  "Words with **strong** ones.",
  "| Left | Right |\n|:-----|------:|\n| a | b |\n|  | c |",
  `| Wide |\n|------|\n| ${WIDE_ROW} |`,
  `\`\`\`js\n${CODE_LINE}\n\`\`\``,
  "- Loose item\n\n  Its second paragraph\n\n- Another",
].join("\n\n");

function wideTable(body: HTMLElement): HTMLTableElement {
  const table = [...body.querySelectorAll("table")].find((found) =>
    found.textContent?.includes(WIDE_ROW)
  );
  if (table === undefined) throw new Error("The wide table is not drawn.");
  return table;
}

const LONG_LIST = "- x\n".repeat(300);

const PARSED_IN_THE_WORKER = `${HOLDERS}\n\n${"Filler words. ".repeat(160)}`;

async function plainPaint(markdown: string, tree: DisplayTree | undefined): Promise<string> {
  const view = render(
    <MemoryRouter>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </MemoryRouter>
  );
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    return Array.from(body.childNodes, canonical).join("");
  } finally {
    view.unmount();
  }
}

const PATHS = [
  { name: "a replacing paint in its commit", preserve: false, sliced: false },
  { name: "a preserving paint in its commit", preserve: true, sliced: false },
  { name: "a replacing paint in slices", preserve: false, sliced: true },
  { name: "a preserving paint in slices", preserve: true, sliced: true },
] as const;

for (const { name, preserve, sliced } of PATHS) {
  test(`the painter tags every text holder of a body with its identifier as it builds it, in ${name}`, async () => {
    const markdown = sliced ? `${HOLDERS}\n\n${LONG_LIST}` : HOLDERS;
    const tree = displayTree(markdown);
    const want = await plainPaint(markdown, tree);
    let watch: PaintWatch | undefined;
    const tasks = pageTasks(() => watch?.taskEnded());
    try {
      const view = render(
        <Selected>
          <MarkdownBody
            markdown={markdown}
            preservePaintedNodes={preserve}
            taskComments={WHOLE_TEXT}
            tree={tree}
          />
        </Selected>
      );
      const body = bodyOf(view.container);
      watch = watchPaint(body);
      watch.taskEnded();
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      expectTaggedAtBuild(body, watch, PREFIX);
      expect(Array.from(body.childNodes, canonical).join("")).toBe(want);
      view.unmount();
    } finally {
      watch?.stop();
      tasks.restore();
    }
  });
}

for (const { name, preserve, sliced } of PATHS) {
  test(`a result selected again in ${name} builds every text holder again tagged anew, keeps a wide table's sideways offset and draws its code block whole`, async () => {
    const markdown = sliced ? `${HOLDERS}\n\n${LONG_LIST}` : HOLDERS;
    const tree = displayTree(markdown);
    const want = await plainPaint(markdown, tree);
    const draw = (generation: string) => (
      <Selected generation={generation}>
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={preserve}
          taskComments={WHOLE_TEXT}
          tree={tree}
        />
      </Selected>
    );
    let watch: PaintWatch | undefined;
    const tasks = pageTasks(() => watch?.taskEnded());
    const view = render(draw("1"));
    try {
      const body = bodyOf(view.container);
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      const table = wideTable(body);
      table.scrollLeft = 40;
      const code = body.querySelector("pre");
      watch = watchPaint(body);
      watch.taskEnded();
      view.rerender(draw("2"));
      expect(body).toHaveAttribute("data-markdown-pending");
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      expectTaggedAtBuild(body, watch, inboxOpenPrefix("2", "thread-1"));
      expect(Array.from(body.childNodes, canonical).join("")).toBe(want);
      const swapped = wideTable(body);
      expect([swapped === table, swapped.scrollLeft]).toEqual([false, 40]);
      const drawn = body.querySelector("pre");
      expect([drawn === code, drawn?.textContent]).toEqual([false, CODE_LINE]);
    } finally {
      watch?.stop();
      tasks.restore();
      view.unmount();
    }
  });
}

test("a preserving body selected again keeps the blocks it swapped in, and its reference's drawing, through its next paint", async () => {
  const read = spyOn(api, "getAsk").mockResolvedValue(thread(answeredAsk()));
  const markdown = `${HOLDERS}\n\nSee ${REF} here.`;
  const edited = `${markdown}\n\nAn edit's new words.`;
  const draw = (generation: string, source: string) => (
    <Selected generation={generation}>
      <MarkdownBody
        markdown={source}
        preservePaintedNodes
        taskComments={WHOLE_TEXT}
        tree={displayTreeOnce(source)}
      />
    </Selected>
  );
  const prefix = inboxOpenPrefix("2", "thread-1");
  const view = render(draw("1", markdown));
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(referenceLink(body)?.textContent ?? "").not.toBe(""));
    view.rerender(draw("2", markdown));
    await waitFor(() =>
      expect(referenceLink(body)?.closest("p")?.getAttribute("elementtiming")).toStartWith(prefix)
    );
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const table = wideTable(body);
    const link = referenceLink(body);
    await waitFor(() => expect(link?.textContent ?? "").not.toBe(""));
    const name = link?.textContent;
    view.rerender(draw("2", edited));
    const added = await waitFor(() => {
      const found = [...body.querySelectorAll("p")].find(
        (paragraph) => paragraph.textContent === "An edit's new words."
      );
      if (found === undefined) throw new Error("The edit is not drawn.");
      return found;
    });
    expect({
      added: added.getAttribute("elementtiming")?.startsWith(prefix),
      link: referenceLink(body) === link,
      name: link?.textContent,
      table: wideTable(body) === table,
    }).toEqual({ added: true, link: true, name, table: true });
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("after a reselection, a preserving body's edit that unticks its task shows it unticked and keeps its snippet's figure", async () => {
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue(notes());
  const nested = "  - x\n".repeat(300);
  const source = (box: " " | "x") => `- [${box}] Done\n\n${nested}\n[notes.txt](${LINK})`;
  const draw = (generation: string, box: " " | "x") => (
    <Selected generation={generation}>
      <MarkdownBody markdown={source(box)} preservePaintedNodes taskComments={WHOLE_TEXT} />
    </Selected>
  );
  const prefix = inboxOpenPrefix("2", "thread-1");
  const view = render(draw("1", " "));
  try {
    const body = bodyOf(view.container);
    const item = () => body.querySelector('li[data-item-type="task"]');
    const box = () => item()?.querySelector<HTMLInputElement>("input[data-markdown-task-checkbox]");
    const figure = () => body.querySelector("figure[data-github-snippet]");
    await waitFor(() => expect(figure()).not.toBeNull());
    view.rerender(draw("2", "x"));
    await waitFor(() =>
      expect(item()?.querySelector("p")?.getAttribute("elementtiming")).toStartWith(prefix)
    );
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    await waitFor(() => expect(figure()).not.toBeNull());
    expect(box()?.checked).toBe(true);
    const drawn = figure();
    view.rerender(draw("2", " "));
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect({
      box: box()?.checked,
      figure: figure() === drawn,
      item: item()?.getAttribute("data-checked"),
    }).toEqual({ box: false, figure: true, item: "false" });
  } finally {
    view.unmount();
    route.mockRestore();
  }
});

test("a held body selected again builds its picture without its source until the hold ends", async () => {
  const src = "https://example.test/held-picture.png";
  const markdown = `![Held picture](${src})`;
  const draw = (generation: string, held: boolean) => (
    <Selected generation={generation}>
      <ReferenceReadsHeld.Provider value={held}>
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes
          taskComments={WHOLE_TEXT}
          tree={displayTreeOnce(markdown)}
        />
      </ReferenceReadsHeld.Provider>
    </Selected>
  );
  const prefix = inboxOpenPrefix("2", "thread-1");
  const view = render(draw("1", true));
  try {
    const body = bodyOf(view.container);
    const picture = () => body.querySelector("img");
    await waitFor(() => expect(picture()).not.toBeNull());
    view.rerender(draw("2", true));
    await waitFor(() =>
      expect(picture()?.closest("p")?.getAttribute("elementtiming")).toStartWith(prefix)
    );
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect(picture()).not.toHaveAttribute("src");
    view.rerender(draw("2", false));
    await waitFor(() => expect(picture()).toHaveAttribute("src", src));
  } finally {
    view.unmount();
  }
});

test("the painter tags every text holder of a body the parse worker formats as it builds it", async () => {
  const worker = installFakeParseWorker();
  const view = render(
    <Selected>
      <MarkdownBody markdown={PARSED_IN_THE_WORKER} taskComments={WHOLE_TEXT} />
    </Selected>
  );
  try {
    const body = bodyOf(view.container);
    expect(body).toHaveAttribute("data-markdown-pending");
    const watch = watchPaint(body);
    await act(async () => {
      await worker.answer(0);
      watch.taskEnded();
    });
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expectTaggedAtBuild(body, watch, PREFIX);
    expect(body.querySelector("table")).not.toBeNull();
    watch.stop();
  } finally {
    view.unmount();
  }
});

test("a body the parse worker formats takes off its pending flag in the task that puts its formatted content in", async () => {
  const worker = installFakeParseWorker();
  const view = render(
    <Selected>
      <MarkdownBody markdown={PARSED_IN_THE_WORKER} taskComments={WHOLE_TEXT} />
    </Selected>
  );
  try {
    const body = bodyOf(view.container);
    expect(body).toHaveAttribute("data-markdown-pending");
    const batches: { swapped: boolean; flagged: boolean }[] = [];
    const observer = new MutationObserver((records) =>
      batches.push({
        flagged: records.some(
          (record) => record.target === body && record.attributeName === "data-markdown-pending"
        ),
        swapped: records.some((record) => record.target === body && record.type === "childList"),
      })
    );
    observer.observe(body, {
      attributeFilter: ["data-markdown-pending"],
      attributes: true,
      childList: true,
    });
    await act(async () => {
      await worker.answer(0);
    });
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    observer.disconnect();
    expect(body.querySelector("table"), "cannot decide: the body was not formatted").not.toBeNull();
    expect(batches.filter(({ swapped, flagged }) => swapped || flagged)).toEqual([
      { flagged: true, swapped: true },
    ]);
  } finally {
    view.unmount();
  }
});

test("a body's literal fallback goes into a tagged element of its own, which a reselection builds again", async () => {
  quietConsoleError();
  const draw = (generation: string) => (
    <Selected generation={generation}>
      <MarkdownBody
        markdown="Literal **source**"
        taskComments={WHOLE_TEXT}
        tree={{ type: "unknown_node" }}
      />
    </Selected>
  );
  const view = render(draw("1"));
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body).toHaveAttribute("data-markdown-fallback"));
    const source = body.querySelector("[data-markdown-source]");
    expect(source?.textContent).toBe("Literal **source**");
    expect(source?.getAttribute("elementtiming")).toStartWith(PREFIX);
    expect(body).not.toHaveAttribute("elementtiming");
    expect(body.textContent).toBe("Literal **source**");
    view.rerender(draw("2"));
    await waitFor(() =>
      expect(
        body.querySelector("[data-markdown-source]")?.getAttribute("elementtiming")
      ).toStartWith(inboxOpenPrefix("2", "thread-1"))
    );
    expect(body.querySelector("[data-markdown-source]") === source).toBe(false);
    expect(body.textContent).toBe("Literal **source**");
  } finally {
    view.unmount();
  }
});

test("an inline body's words in an Inbox scope carry no tag: the part around it times them", async () => {
  const view = render(
    <Selected>
      <MarkdownBody markdown="Inline **words**" taskComments={WHOLE_TEXT} variant="inline" />
    </Selected>
  );
  try {
    const inline = bodyOf(view.container);
    await waitFor(() => expect(inline.textContent).toBe("Inline words"));
    expect(inline.querySelector("strong")?.textContent).toBe("words");
    expect(inline).not.toHaveAttribute("data-inbox-open-body");
    expect(view.container.querySelectorAll("[elementtiming]").length).toBe(0);
  } finally {
    view.unmount();
  }
});

function holdTheEngine(): { readonly load: () => void; readonly restore: () => void } {
  const answer = markdownEngine.renderWithEngine;
  const waiting: (() => void)[] = [];
  let loaded = false;
  const held = spyOn(markdownEngine, "renderWithEngine").mockImplementation((...call) => {
    if (loaded) return answer(...call);
    let cancel: (() => void) | undefined;
    let cancelled = false;
    waiting.push(() => {
      if (!cancelled) cancel = answer(...call);
    });
    return () => {
      cancelled = true;
      cancel?.();
    };
  });
  return {
    load: () => {
      loaded = true;
      for (const run of waiting.splice(0)) run();
    },
    restore: () => held.mockRestore(),
  };
}

test.each([
  { body: "a stored text", stored: true },
  { body: "a text short enough to parse on the page", stored: false },
])(
  "$body whose engine is still loading is marked pending from its first commit in an Inbox scope, and draws empty and unmarked outside one",
  ({ stored }) => {
    const engine = holdTheEngine();
    const markdown = "Words the engine draws.";
    const tree = stored ? displayTree(markdown) : undefined;
    const view = render(
      <>
        <Selected>
          <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
        </Selected>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
      </>
    );
    try {
      const [inScope, outside] = view.container.querySelectorAll(".dispatch-markdown");
      expect([inScope?.getAttribute("data-markdown-pending"), inScope?.textContent]).toEqual([
        "true",
        "",
      ]);
      expect(outside?.outerHTML).toBe(
        '<div class="dispatch-markdown prose prose-sm break-words max-w-none"></div>'
      );
      act(() => engine.load());
      expect([inScope?.hasAttribute("data-markdown-pending"), inScope?.textContent]).toEqual([
        false,
        markdown,
      ]);
      expect(outside?.textContent).toBe(markdown);
    } finally {
      view.unmount();
      engine.restore();
    }
  }
);

test("a no-markup host keeps its literal text and tags nothing", () => {
  const view = render(
    <Selected>
      <ReferenceHostIs host="diff">
        <MarkdownBody markdown="**literal**" taskComments={WHOLE_TEXT} />
      </ReferenceHostIs>
    </Selected>
  );
  try {
    expect(view.container.querySelectorAll("[data-inbox-open-body]").length).toBe(0);
    expect(view.container.querySelectorAll("[elementtiming]").length).toBe(0);
    expect(view.container.textContent).toBe("**literal**");
  } finally {
    view.unmount();
  }
});

test("a body outside Inbox scope keeps its existing DOM and timing behaviour", async () => {
  const view = render(
    <MarkdownBody
      elementTiming="existing-surface"
      markdown="Ordinary **body**"
      taskComments={WHOLE_TEXT}
    />
  );
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("p")?.textContent).toBe("Ordinary body"));
    expect(body).not.toHaveAttribute("data-inbox-open-body");
    expect(body).toHaveAttribute("elementtiming", "existing-surface");
    expect(body.querySelector("p")).toHaveAttribute("elementtiming", "existing-surface");
    expect(body.querySelectorAll("span")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

const MANY = "*a* ".repeat(300).trim();

for (const preserve of [false, true]) {
  test(`a ${preserve ? "preserving" : "replacing"} paint attaches a paragraph, an item and a cell of more than 500 nodes each whole`, async () => {
    const markdown = [MANY, `- ${MANY}`, `| Cell |\n|------|\n| ${MANY} |`].join("\n\n");
    const tree = displayTree(markdown);
    let watch: PaintWatch | undefined;
    const first = new Map<string, string>();
    const tasks = pageTasks(() => {
      watch?.taskEnded();
      for (const holder of view?.container.querySelectorAll("p, li") ?? []) {
        const name = holder.closest("td") === null ? holder.nodeName : "TD";
        if (!first.has(name)) first.set(name, holder.textContent ?? "");
      }
    });
    let view: RenderResult | undefined;
    try {
      view = render(
        <Selected>
          <MarkdownBody
            markdown={markdown}
            preservePaintedNodes={preserve}
            taskComments={WHOLE_TEXT}
            tree={tree}
          />
        </Selected>
      );
      const body = bodyOf(view.container);
      watch = watchPaint(body);
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      const words = "a ".repeat(300).trim();
      expect(Object.fromEntries(first)).toEqual({ LI: words, P: words, TD: words });
      expect(watch.partial()).toEqual([]);
      expectTaggedAtBuild(body, watch, PREFIX);
    } finally {
      watch?.stop();
      view?.unmount();
      tasks.restore();
    }
  });
}

function linkAtAttach(container: () => HTMLElement | undefined) {
  let shown: string | undefined;
  return {
    read() {
      if (shown !== undefined) return;
      const paragraph = [...(container()?.querySelectorAll("p") ?? [])].find((p) =>
        p.textContent?.includes("here.")
      );
      if (paragraph !== undefined) shown = paragraph.querySelector("a")?.textContent ?? "";
    },
    shown: () => shown,
  };
}

function referenceLink(container: HTMLElement): HTMLAnchorElement | null {
  const paragraph = [...container.querySelectorAll("p")].find((p) =>
    p.textContent?.includes("here.")
  );
  return paragraph?.querySelector("a") ?? null;
}

for (const target of ["unread", "named"] as const) {
  test(`a paragraph holding a reference link whose target is ${target} shows what the link draws first when its last slice attaches it`, async () => {
    const ask = answeredAsk();
    const read = spyOn(api, "getAsk").mockImplementation(() =>
      target === "named" ? Promise.resolve(thread(ask)) : new Promise(() => {})
    );
    const markdown = `${LONG_LIST}\nSee ${REF} here.`;
    const tree = displayTree(markdown);
    const warm = `See ${REF} warm.`;
    const draw = (row: boolean) => (
      <Selected>
        <MarkdownBody markdown={warm} taskComments={WHOLE_TEXT} tree={displayTreeOnce(warm)} />
        {row ? <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} /> : null}
      </Selected>
    );
    const view = render(draw(false));
    const attached = linkAtAttach(
      () => view.container.querySelectorAll<HTMLElement>(".dispatch-markdown")[1]
    );
    try {
      if (target === "named") {
        await waitFor(() =>
          expect(bodyOf(view.container).querySelector("a")?.textContent).toContain("by")
        );
      }
      const tasks = pageTasks(() => attached.read());
      try {
        view.rerender(draw(true));
        attached.read();
        const body = view.container.querySelectorAll<HTMLElement>(".dispatch-markdown")[1];
        tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      } finally {
        tasks.restore();
      }
      const body = view.container.querySelectorAll<HTMLElement>(".dispatch-markdown")[1];
      await waitFor(() => expect(referenceLink(body)?.textContent ?? "").not.toBe(""));
      const drawn = referenceLink(body)?.textContent;
      expect(drawn).not.toBe("");
      if (target === "named") expect(drawn).toContain("by");
      expect(attached.shown()).toBe(drawn);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });

  test(`a paragraph holding a reference link whose target is ${target} shows what the link draws first when the parse worker's answer attaches it`, async () => {
    const ask = answeredAsk();
    const read = spyOn(api, "getAsk").mockImplementation(() =>
      target === "named" ? Promise.resolve(thread(ask)) : new Promise(() => {})
    );
    const worker = installFakeParseWorker();
    const markdown = `${"Lead words. ".repeat(200)}\n\nSee ${REF} here.`;
    const warm = `See ${REF} warm.`;
    const draw = (row: boolean) => (
      <Selected>
        <MarkdownBody markdown={warm} taskComments={WHOLE_TEXT} tree={displayTreeOnce(warm)} />
        {row ? <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} /> : null}
      </Selected>
    );
    const view = render(draw(false));
    const attached = linkAtAttach(
      () => view.container.querySelectorAll<HTMLElement>(".dispatch-markdown")[1]
    );
    try {
      if (target === "named") {
        await waitFor(() =>
          expect(bodyOf(view.container).querySelector("a")?.textContent).toContain("by")
        );
      }
      view.rerender(draw(true));
      const body = view.container.querySelectorAll<HTMLElement>(".dispatch-markdown")[1];
      expect(body).toHaveAttribute("data-markdown-pending");
      await act(async () => {
        await worker.answer(0);
        attached.read();
      });
      await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
      const drawn = referenceLink(body)?.textContent;
      expect(drawn).not.toBe("");
      if (target === "named") expect(drawn).toContain("by");
      expect(attached.shown()).toBe(drawn);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });
}

const trees = new Map<string, DisplayTree | undefined>();
function displayTreeOnce(markdown: string): DisplayTree | undefined {
  if (!trees.has(markdown)) trees.set(markdown, displayTree(markdown));
  return trees.get(markdown);
}

function notes(): GitHubSnippetRead {
  return {
    metadata: { deadline: Date.now() + 86_400_000, repositoryId: "3130" },
    snippet: {
      commit: "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00",
      lines: ["one", "two"],
      path: "notes.txt",
    },
  };
}

test("the holders the open demands no entry of are tagged too: a loose item, an empty cell, and a task item holding only its box and a snippet", async () => {
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue(notes());
  const markdown = [
    "- Loose item\n\n  Its second paragraph\n\n- Another",
    "| Left | Right |\n|------|-------|\n|  | c |",
    `- [ ] [notes.txt](${LINK})`,
  ].join("\n\n");
  const view = render(
    <Selected>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={displayTree(markdown)} />
    </Selected>
  );
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("figure[data-github-snippet]")).not.toBeNull());
    const identifier = body.querySelector("p")?.getAttribute("elementtiming");
    expect(identifier).toStartWith(PREFIX);
    const loose = body.querySelector("li");
    const empty = body.querySelector("td");
    const task = body.querySelector("figure[data-github-snippet]")?.closest("li");
    for (const holder of [loose, empty, task]) {
      expect(holder?.getAttribute("elementtiming")).toBe(identifier as string);
      expect(holder === null || holder === undefined ? true : demandsWords(holder)).toBe(false);
    }
    expect(task?.querySelector("input[data-markdown-task-checkbox]")).not.toBeNull();
    const parts = [...(task?.querySelectorAll("[data-snippet-part], pre") ?? [])];
    expect(parts.length).toBe(4);
    for (const part of parts) expect(part.getAttribute("elementtiming")).toBe(identifier as string);
  } finally {
    view.unmount();
    route.mockRestore();
  }
});

const PLANNER_SESSION: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

for (const preserve of [false, true]) {
  test(`a byline the registry names while a long ${preserve ? "preserving" : "replacing"} body still attaches draws none of the body again, and all its words land`, async () => {
    const named = Promise.withResolvers<void>();
    const agents = spyOn(api, "listAgents").mockImplementation(async () => {
      await named.promise;
      return [PLANNER_SESSION];
    });
    const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await named.promise;
      return statesOf([PLANNER_SESSION])(sessions, roles);
    });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const main = document.createElement("main");
    main.id = "main-content";
    document.body.append(main);
    const opens = timedInboxOpens(main);
    const markdown = `First paragraph.\n\n${"- x\n".repeat(600)}\nLast paragraph.`;
    const tree = displayTreeOnce(markdown);
    const tasks = pageTasks(() => {});
    let paints = 0;
    let view: RenderResult | undefined;
    try {
      opens.open(PREFIX);
      view = render(
        <QueryClientProvider client={client}>
          <Selected>
            <AgentName actor={{ id: "planner", kind: "session" }} inline />
            <MarkdownBody
              markdown={markdown}
              onRendered={() => {
                paints += 1;
              }}
              preservePaintedNodes={preserve}
              taskComments={WHOLE_TEXT}
              tree={tree}
            />
          </Selected>
        </QueryClientProvider>,
        { container: main }
      );
      const body = bodyOf(main);
      const byline = () => main.querySelector("[data-agent-name]")?.textContent ?? "";
      const items = () => body.querySelectorAll("li").length;
      tasks.until(() => items() > 0);
      expect(items()).toBeLessThan(600);
      expect(body).toHaveAttribute("data-markdown-pending");
      expect(byline()).toBe("session:planner…");
      const changes = recordMutations(body, {
        attributeOldValue: true,
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      await act(async () => named.resolve());
      tasks.until(() => byline() === "Planner");
      expect(items()).toBeLessThan(600);
      expect(body).toHaveAttribute("data-markdown-pending");
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      const records = changes.take();
      changes.stop();
      expect(
        records
          .filter(
            (record) =>
              record.removedNodes.length > 0 ||
              (record.type === "attributes" && record.attributeName !== "data-markdown-pending") ||
              record.type === "characterData"
          )
          .map((record) => `${record.type} on ${described(record.target)}`)
      ).toEqual([]);
      expect(items()).toBe(600);
      expect(body.textContent).toBe(`First paragraph.${"x".repeat(600)}Last paragraph.`);
      expect(paints).toBe(1);
    } finally {
      view?.unmount();
      tasks.restore();
      opens.restore();
      main.remove();
      states.mockRestore();
      agents.mockRestore();
    }
  });
}

for (const preserve of [false, true]) {
  test(`a byline the registry names while a long ${preserve ? "preserving" : "replacing"} body still attaches leaves every word of its first paragraph, longer than a batch, on the page`, async () => {
    const named = Promise.withResolvers<void>();
    const agents = spyOn(api, "listAgents").mockImplementation(async () => {
      await named.promise;
      return [PLANNER_SESSION];
    });
    const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await named.promise;
      return statesOf([PLANNER_SESSION])(sessions, roles);
    });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const main = document.createElement("main");
    main.id = "main-content";
    document.body.append(main);
    const opens = timedInboxOpens(main);
    const markdown = `${"*a* ".repeat(400).trim()}\n\nLast paragraph.`;
    const tasks = pageTasks(() => {});
    let view: RenderResult | undefined;
    try {
      opens.open(PREFIX);
      view = render(
        <QueryClientProvider client={client}>
          <Selected>
            <AgentName actor={{ id: "planner", kind: "session" }} inline />
            <MarkdownBody
              markdown={markdown}
              preservePaintedNodes={preserve}
              taskComments={WHOLE_TEXT}
              tree={displayTreeOnce(markdown)}
            />
          </Selected>
        </QueryClientProvider>,
        { container: main }
      );
      const body = bodyOf(main);
      const emphasis = () => body.querySelector("p")?.querySelectorAll("em").length ?? 0;
      tasks.until(() => emphasis() > 0);
      expect(body).toHaveAttribute("data-markdown-pending");
      await act(async () => named.resolve());
      tasks.until(() => main.querySelector("[data-agent-name]")?.textContent === "Planner");
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      expect(emphasis(), "the first paragraph's words on the page").toBe(400);
      expect(body.querySelectorAll("p")).toHaveLength(2);
    } finally {
      view?.unmount();
      tasks.restore();
      opens.restore();
      main.remove();
      states.mockRestore();
      agents.mockRestore();
    }
  });
}

test("a live edit of one body draws nothing again in another, which keeps a focused link in its heading", async () => {
  const kept = "# A heading holding [a link](https://example.com/a)\n\nAnd words.";
  const draw = (other: string) => (
    <Selected>
      <MarkdownBody markdown={kept} taskComments={WHOLE_TEXT} tree={displayTreeOnce(kept)} />
      <MarkdownBody markdown={other} taskComments={WHOLE_TEXT} tree={displayTreeOnce(other)} />
    </Selected>
  );
  const view = render(draw("Before the edit."));
  try {
    const [body, other] = view.container.querySelectorAll<HTMLElement>(".dispatch-markdown");
    await waitFor(() => expect(other.textContent).toBe("Before the edit."));
    const link = body.querySelector<HTMLAnchorElement>("h1 a");
    expect(link?.closest("h1")?.getAttribute("elementtiming")).toStartWith(PREFIX);
    act(() => link?.focus());
    expect(document.activeElement === link).toBe(true);
    const changes = recordMutations(body, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    view.rerender(draw("After the edit."));
    await waitFor(() => expect(other.textContent).toBe("After the edit."));
    expect(changes.take().map((record) => record.type)).toEqual([]);
    changes.stop();
    expect(document.activeElement === link).toBe(true);
  } finally {
    view.unmount();
  }
});

function timedPage() {
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = timedInboxOpens(main);
  const layout = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
  });
  return {
    main,
    opens,
    restore: () => {
      opens.restore();
      layout.mockRestore();
      main.remove();
    },
  };
}

test("a live edit of a body after its open's mark keeps the paragraph its paint put in", async () => {
  const { main, opens, restore } = timedPage();
  const draw = (text: string) => (
    <Selected>
      <MarkdownBody markdown={text} taskComments={WHOLE_TEXT} tree={displayTreeOnce(text)} />
    </Selected>
  );
  let view: RenderResult | undefined;
  try {
    opens.open(PREFIX);
    view = render(draw("A reply before its edit."), { container: main });
    const body = bodyOf(main);
    await waitFor(() => expect(body.textContent).toBe("A reply before its edit."));
    act(() => opens.paint(performance.now()));
    await waitFor(() => expect(opens.marks()).toHaveLength(1));
    view.rerender(draw("A reply after its edit."));
    const edited = body.querySelector("p");
    expect(edited?.textContent).toBe("A reply after its edit.");
    await act(async () => {});
    expect(body.querySelector("p") === edited, "the paragraph the edit's paint put in").toBe(true);
    expect(opens.marks()).toHaveLength(1);
  } finally {
    view?.unmount();
    restore();
  }
});

test("a live edit of a body while its open waits draws its new words in the edit's one commit", async () => {
  const { main, opens, restore } = timedPage();
  const commits: string[] = [];
  const draw = (text: string) => (
    <Selected>
      <Profiler
        id="reply"
        onRender={() => commits.push(main.querySelector(".dispatch-markdown")?.textContent ?? "")}
      >
        <MarkdownBody markdown={text} taskComments={WHOLE_TEXT} tree={displayTreeOnce(text)} />
      </Profiler>
    </Selected>
  );
  let view: RenderResult | undefined;
  try {
    opens.open(PREFIX);
    view = render(draw("A reply before its edit."), { container: main });
    await act(async () => {});
    expect(bodyOf(main).textContent).toBe("A reply before its edit.");
    const before = commits.length;
    view.rerender(draw("A reply after its edit."));
    await act(async () => {});
    expect(opens.marks(), "the open still waits for its paint").toEqual([]);
    expect(commits.slice(before)).toEqual(["A reply after its edit."]);
  } finally {
    view?.unmount();
    restore();
  }
});

function onDispatchPage(): () => void {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  return () => page.happyDOM.setURL(originalURL);
}

const PICTURE = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

test("a picture is tagged with its body's identifier by its owner, and one that fails ends on its tagged fallback box", async () => {
  const leave = onDispatchPage();
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
  }));
  const view = render(
    <Selected>
      <MarkdownBody markdown={PICTURE} taskComments={WHOLE_TEXT} tree={displayTree(PICTURE)} />
    </Selected>
  );
  try {
    const body = bodyOf(view.container);
    const image = await waitFor(() => {
      const found = body.querySelector("img");
      if (found === null) throw new Error("The picture is not drawn yet.");
      return found;
    });
    const identifier = image.getAttribute("elementtiming");
    expect(identifier).toStartWith(PREFIX);
    const watch = watchPaint(body);
    act(() => {
      image.dispatchEvent(new Event("error"));
    });
    watch.taskEnded();
    const box = await waitFor(() => {
      const found = body.querySelector<HTMLElement>("[data-inbox-open-text]");
      if (found === null) throw new Error("The fallback box is not drawn yet.");
      return found;
    });
    expect(body.querySelectorAll("img").length).toBe(0);
    expect(box.getAttribute("elementtiming")).toBe(identifier as string);
    expect(box.textContent?.trim()).not.toBe("");
    expect(box.closest("a")).not.toBeNull();
    expect(
      [...body.querySelectorAll("[elementtiming]")].filter(demandsWords).map(described)
    ).toEqual([described(box)]);
    expect(watch.retagged()).toEqual([]);
    watch.stop();
  } finally {
    view.unmount();
    summary.mockRestore();
    names.mockRestore();
    leave();
  }
});

function sameAcrossRoots(text: string): string {
  return text.replaceAll(/(inbox-open:1:thread-1:)[^"]*/g, "$1part");
}

const ADD_ONS = [
  "```js\nconst coloured = 1;\n```",
  `[notes.txt](${LINK})`,
  "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```",
  PICTURE,
  `See ${REF} here.`,
].join("\n\n");

type OpenMoment = "before" | "slicing" | "during" | "after" | undefined;

function placeOf(root: Node, node: Node): string {
  const steps: number[] = [];
  for (let at: Node | null = node; at !== null && at !== root; at = at.parentNode) {
    steps.unshift(
      at.parentNode === null ? -1 : [...at.parentNode.childNodes].indexOf(at as ChildNode)
    );
  }
  return steps.join(".");
}

function recorded(root: Node, record: MutationRecord): string {
  const nodes = (list: NodeList): string =>
    Array.from(list, (node) =>
      node instanceof Element ? node.outerHTML : JSON.stringify(node.textContent)
    ).join("");
  const value =
    record.type === "attributes"
      ? (record.target as Element).getAttribute(record.attributeName ?? "")
      : record.type === "characterData"
        ? record.target.textContent
        : "";
  return `${record.type} ${placeOf(root, record.target)} ${record.attributeName ?? ""}=${value} +${nodes(record.addedNodes)} -${nodes(record.removedNodes)}`;
}

const pageWorker = globalThis.Worker;

async function paintAgainstOpen(
  path: (typeof PATHS)[number],
  moment: OpenMoment
): Promise<string[]> {
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  resetCodeHighlighting();
  resetMermaidDiagrams();
  invalidateGitHubSnippets();
  const colours = Promise.withResolvers<void>();
  const drawings = Promise.withResolvers<void>();
  const snippet = Promise.withResolvers<GitHubSnippetRead>();
  addOnAnswers.colours = colours.promise;
  addOnAnswers.drawings = drawings.promise;
  const route = spyOn(api, "getGitHubSnippet").mockReturnValue(snippet.promise);
  const read = spyOn(api, "getAsk").mockReturnValue(new Promise(() => {}));
  const leave = onDispatchPage();
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = moment === undefined ? undefined : timedInboxOpens(main);
  const startAt = (at: OpenMoment): void => {
    if (at === moment) opens?.open(PREFIX);
  };
  const markdown = path.sliced ? `${ADD_ONS}\n\n${"- x\n".repeat(900)}` : ADD_ONS;
  const tree = displayTreeOnce(markdown);
  const log: string[] = [];
  const changes = recordMutations(main, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  let watch: PaintWatch | undefined;
  const ended = (): void => {
    watch?.taskEnded();
    const records = changes.take();
    if (records.length === 0) return;
    log.push(...records.map((record) => sameAcrossRoots(recorded(main, record))), "-- task end");
  };
  const clock = spyOn(performance, "now").mockReturnValue(performance.now());
  const tasks = pageTasks(ended);
  let view: RenderResult | undefined;
  try {
    startAt("before");
    view = render(
      <Selected>
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={path.preserve}
          taskComments={WHOLE_TEXT}
          tree={tree}
        />
      </Selected>,
      { container: main }
    );
    const body = bodyOf(main);
    watch = watchPaint(body);
    ended();
    if (path.sliced) {
      tasks.until(() => body.querySelector("li") !== null);
      expect(body).toHaveAttribute("data-markdown-pending");
      startAt("slicing");
    }
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    startAt("during");
    await act(async () => {
      colours.resolve();
      drawings.resolve();
      snippet.resolve(notes());
    });
    for (let turn = 0; turn < 10; turn += 1) await act(async () => {});
    tasks.until(() => tasks.pending() === 0);
    ended();
    startAt("after");
    ended();
    expect(body.querySelector("pre .proof-code-token")).not.toBeNull();
    expect(body.querySelector("figure[data-github-snippet]")).not.toBeNull();
    expect(body.querySelector("figure.dispatch-mermaid")).not.toBeNull();
    expect(body.querySelector("[data-dispatch-picture] img")).not.toBeNull();
    expect(body.querySelector("a:not([data-dispatch-picture])")?.textContent).not.toBe("");
    expect(watch.retagged()).toEqual([]);
    expect(watch.partial()).toEqual([]);
    expect(
      paintedHolders(body)
        .filter((holder) => !holder.hasAttribute("elementtiming"))
        .map(described)
    ).toEqual([]);
    const tags = new Set(
      [...body.querySelectorAll("[elementtiming]")].map((tagged) =>
        tagged.getAttribute("elementtiming")
      )
    );
    expect(tags.size).toBe(1);
    expect([...tags][0]).toStartWith(PREFIX);
    log.push(sameAcrossRoots(main.innerHTML));
    return log;
  } finally {
    watch?.stop();
    changes.stop();
    tasks.restore();
    clock.mockRestore();
    view?.unmount();
    opens?.restore();
    main.remove();
    leave();
    read.mockRestore();
    route.mockRestore();
    globalThis.Worker = pageWorker;
    resetCodeHighlighting();
    resetMermaidDiagrams();
  }
}

for (const path of PATHS) {
  test(`${path.name} draws each add-on alike, each tag built by its owner, whether an open starts before, during or after the add-ons' waits${path.sliced ? " or while the body still draws" : ""}`, async () => {
    const unarmed = await paintAgainstOpen(path, undefined);
    const moments: OpenMoment[] = path.sliced
      ? ["before", "slicing", "during", "after"]
      : ["before", "during", "after"];
    for (const moment of moments) {
      expect({ log: await paintAgainstOpen(path, moment), moment }).toEqual({
        log: unarmed,
        moment,
      });
    }
  });
}

const CHIPPED =
  "Mapped in [DEMO-7](dispatch://DEMO-7), as [its spec](dispatch://DEMO-7/spec) says.";

async function chippedBody(view: RenderResult): Promise<HTMLElement> {
  const chip = await view.findByTestId("item-chip");
  await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
  return bodyOf(view.container);
}

test("a body drawn with chips in the selected result draws the chip as outside a scope, and tags only its text holders", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  try {
    const outside = render(
      <MemoryRouter>
        <MarkdownBody chips markdown={CHIPPED} referenceText="" taskComments={WHOLE_TEXT} />
      </MemoryRouter>
    );
    const plain = Array.from((await chippedBody(outside)).childNodes, canonical).join("");
    outside.unmount();
    const inside = render(
      <Selected>
        <MarkdownBody chips markdown={CHIPPED} referenceText="" taskComments={WHOLE_TEXT} />
      </Selected>
    );
    const body = await chippedBody(inside);
    expect(Array.from(body.childNodes, canonical).join("")).toBe(plain);
    const holders = paintedHolders(body);
    expect(holders.length).toBeGreaterThan(0);
    expect(
      holders.map((holder) => holder.getAttribute("elementtiming")?.startsWith(PREFIX))
    ).toEqual(holders.map(() => true));
    const chip = inside.getByTestId("item-chip");
    expect(chip.hasAttribute("elementtiming")).toBe(false);
    expect(chip.querySelector("[elementtiming]")).toBeNull();
    inside.unmount();
  } finally {
    getIssueSummary.mockRestore();
  }
});
