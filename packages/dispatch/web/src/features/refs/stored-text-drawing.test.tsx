import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { snippetSource } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import {
  loadedEngine,
  type MarkdownEngine,
  setParseWorkerFactory,
  useMarkdownHeadline,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { formTree, withoutFormComments } from "./task-form-drawing-fixture";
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
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={body.markdown} tree={body.latest} />
    )
  );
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
    withQueries(
      <MarkdownPreview
        taskComments={WHOLE_TEXT}
        lines={2}
        markdown={body.markdown}
        tree={body.latest}
      />
    )
  );
  expect(view.container.textContent).toContain("Deploy");
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(parses).toBe(0);
});

function Headline({ max, tree }: { max: number; tree: DisplayTree }): ReactNode {
  return <span data-headline="">{useMarkdownHeadline(tree, max, WHOLE_TEXT)?.text}</span>;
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
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={body.markdown} tree={body.latest} />
    )
  );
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
        taskComments={EMPTY_CUT}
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
          taskComments={EMPTY_CUT}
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
      <MarkdownPreview
        taskComments={EMPTY_CUT}
        lines={3}
        markdown={body.markdown}
        tree={treeHead(body.latest, 40)}
      />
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

test("a preview node budget cuts a long prefix of textless blocks", () => {
  const rule = { type: "horizontal_rule" };
  const end = { content: [{ text: "Not in the excerpt", type: "text" }], type: "paragraph" };
  const source: DisplayTree = {
    content: [...Array.from({ length: 500 }, () => rule), end],
    type: "doc",
  };
  expect(treeHead(source, 512)).toBe(source);
  expect(treeHead(source, 512, { maxNodes: 4 }).content).toEqual([rule, rule, rule]);
});

test("a preview never keeps the first half of a word split across a mark boundary", () => {
  const text = { text: "See CORE-2", type: "text" };
  const marked = { marks: [{ type: "strong" }], text: "345", type: "text" };
  const source: DisplayTree = {
    content: [{ content: [text, marked], type: "paragraph" }],
    type: "doc",
  };
  const head = treeHead(source, text.text.length, { wholeWords: true });
  expect(head.content).toEqual([{ content: [{ text: "See …", type: "text" }], type: "paragraph" }]);
  expect(treeHead(source, 512, { wholeWords: true })).toBe(source);
});

test("the version mode keeps the attributes the server wrote, where the latest reading drops them", () => {
  const decision = stored("an-answered-decision");
  expect(JSON.stringify(decision.version)).toContain("answered");
  expect(JSON.stringify(decision.latest)).not.toContain("answered");
});

test("a text Dispatch does not store is parsed, which is what the counter counts", () => {
  const view = render(
    withQueries(<MarkdownBody taskComments={WHOLE_TEXT} markdown="Stop the **deploy**." />)
  );
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(parses).toBeGreaterThan(0);
});

// The task form's comment (`task-comments.ts`), drawn from trees pmdoc's generator recorded for
// its corpus, which Go's `Parse` reads into the same trees (`pmdoc/parse_test.go`): every view
// draws it as nothing from the tree itself, so none of them parses markdown to do it.
test("a stored task of the form draws its comment as nothing in a body, a preview and a headline, and parses no markdown", async () => {
  const tree = formTree("task-form-checked-heading");
  const view = render(
    withQueries(
      <>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="" tree={tree} />
        <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown="" tree={tree} />
        <Headline max={80} tree={tree} />
      </>
    )
  );
  await waitFor(() =>
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe("Heading CHARLIE")
  );
  expect(view.container.textContent).not.toContain("<!--");
  expect(view.container.querySelectorAll('input[type="checkbox"]')).toHaveLength(1);
  expect(parses).toBe(0);
});

/** The engine every row below draws with. */
function sharedEngine(): MarkdownEngine {
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the Markdown engine did not load");
  return engine;
}

/** `tree` drawn into a document by the engine. */
function decoded(engine: MarkdownEngine, tree: DisplayTree): ProseMirrorNode {
  const doc = engine.draw(tree);
  if (doc === undefined) throw new Error("the engine refused the tree");
  return doc;
}

/** The checked task of `task-form-checked-heading`, drawn by `engine`: its document, the task,
 *  and the paragraph it opens with, which holds the comment alone. */
interface CheckedTask {
  readonly comment: ProseMirrorNode;
  readonly doc: ProseMirrorNode;
  readonly task: ProseMirrorNode;
}

function checkedTask(engine: MarkdownEngine): CheckedTask {
  const doc = decoded(engine, formTree("task-form-checked-heading"));
  const task = doc.child(0).child(0);
  return { comment: task.child(0), doc, task };
}

/** `doc` with `item` in place of its list's one item. */
function withItem({ doc }: CheckedTask, item: ProseMirrorNode): ProseMirrorNode {
  const list = doc.child(0);
  return doc.copy(doc.content.replaceChild(0, list.copy(list.content.replaceChild(0, item))));
}

/** A tree that holds a checked task's own paragraph node where it is not the form's, and how
 *  `build` makes it of the task `own`. */
interface Sharing {
  readonly place: string;
  readonly build: (engine: MarkdownEngine, own: CheckedTask) => ProseMirrorNode;
}

/** The paragraph in an item with no task state, after a paragraph of words, and cut out on its
 *  own. */
const SHARING: readonly Sharing[] = [
  {
    build: (_engine, own) => {
      const { task } = own;
      return withItem(own, task.type.create({ ...task.attrs, checked: null }, task.content));
    },
    place: "an ordinary list item",
  },
  {
    build: (engine, own) => {
      const later = decoded(engine, formTree("inline-drawing-later-checked"));
      const words = later.child(0).child(0).child(0);
      return withItem(own, own.task.copy(own.task.content.addToStart(words)));
    },
    place: "a later paragraph",
  },
  {
    build: (_engine, { comment, doc }) => doc.copy(doc.content.replaceChild(0, comment)),
    place: "a cut that left the paragraph alone",
  },
];

/** What `paintInlineMarkdown` draws of `doc` under `scope` with the engine's serializer, and
 *  whether painting leaves `doc`'s JSON unchanged. */
function painted(
  engine: MarkdownEngine,
  doc: ProseMirrorNode,
  scope: TaskCommentScope = WHOLE_TEXT
): { html: string; kept: boolean } {
  const before = doc.toJSON();
  const element = document.createElement("span");
  paintInlineMarkdown(element, doc, engine, scope);
  return { html: element.innerHTML, kept: Bun.deepEquals(doc.toJSON(), before, true) };
}

/** The inline painter's drawing of the reference of `doc`: the same tree with only the form's
 *  comment taken out of its JSON. */
function referencePaint(engine: MarkdownEngine, doc: ProseMirrorNode): string {
  return painted(engine, decoded(engine, withoutFormComments(doc.toJSON() as DisplayTree))).html;
}

for (const { build, place } of SHARING) {
  for (const taskFirst of [true, false]) {
    test(`the inline painter judges one paragraph node by where it stands, with one engine and serializer: the task and ${place}, ${taskFirst ? "the task first" : `${place} first`}`, () => {
      const engine = sharedEngine();
      const own = checkedTask(engine);
      const other = build(engine, own);
      let shared = false;
      other.descendants((node) => {
        shared ||= node === own.comment;
      });
      expect(shared, "the other tree holds the task's own paragraph node").toBe(true);
      const docs: [ProseMirrorNode, boolean][] = [
        [own.doc, true],
        [other, false],
      ];
      for (const [doc, form] of taskFirst ? docs : docs.reverse()) {
        const drawn = painted(engine, doc);
        expect(drawn.kept, "the painted document reads as it did").toBe(true);
        expect(drawn.html).toBe(referencePaint(engine, doc));
        expect(drawn.html.includes("&lt;!-- --&gt;"), form ? "the task" : place).toBe(!form);
      }
    });
  }
}

test("the inline painter draws the form's comment under the empty cut, and a cut's named comment as nothing", () => {
  const engine = sharedEngine();
  const own = checkedTask(engine);
  expect(painted(engine, own.doc, EMPTY_CUT).html).toContain("&lt;!-- --&gt;");
  const cut = SHARING[2].build(engine, own);
  expect(painted(engine, cut).html, "a whole text's cut paragraph").toContain("&lt;!-- --&gt;");
  const named = painted(engine, cut, cutScope([0]));
  expect(named.html).not.toContain("&lt;!--");
  expect(named.kept).toBe(true);
});

/** A drawing of a stored text's tree as a preview makes one: the engine decodes the tree the
 *  server sent, and the inline painter paints the document. */
type TreeDraw = (engine: MarkdownEngine, tree: DisplayTree) => string;

const drawTree: TreeDraw = (engine, tree) => painted(engine, decoded(engine, tree)).html;

/** A mutant drawing that hides the form's comment by taking the content of the task's first
 *  paragraph out of the tree it is handed, then draws what is left. */
const deletingFromTree: TreeDraw = (engine, tree) => {
  const [list] = tree.content as DisplayTree[];
  const [item] = list.content as DisplayTree[];
  const [paragraph] = item.content as DisplayTree[];
  Reflect.deleteProperty(paragraph, "content");
  return drawTree(engine, tree);
};

// The tree a surface draws is the server's JSON, which the page's cache holds and every other
// surface of the same record draws again: the drawing reads it and changes nothing of it. A
// drawing that hid the comment by taking it out of that tree draws the same as the real one, so
// only the keeping check tells the two apart.
for (const [drawing, draw, kept] of [
  ["the drawing", drawTree, true],
  ["mutant: a drawing that takes the comment out of its tree", deletingFromTree, false],
] as const) {
  test(`${drawing} draws a stored task of the form as its reference, and the keeping check ${kept ? "passes" : "fails"}`, () => {
    const engine = sharedEngine();
    const tree = formTree("task-form-checked-heading");
    const before = structuredClone(tree);
    const want = drawTree(engine, withoutFormComments(formTree("task-form-checked-heading")));
    expect(want, "the reference draws no comment").not.toContain("&lt;!--");
    expect(draw(engine, tree), "what it draws").toBe(want);
    expect(Bun.deepEquals(tree, before, true), "the keeping check").toBe(kept);
  });
}
