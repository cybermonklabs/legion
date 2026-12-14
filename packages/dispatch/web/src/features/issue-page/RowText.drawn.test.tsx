import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import * as markdownBodyModule from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  NOTHING_PUBLISHED,
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
} from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { Publisher } from "./projection-fixture";
import { RowText } from "./RowText";
import * as rowReferencesModule from "./row-references";
import { AppProviders } from "./slots/stage-fixtures";

/**
 * A row's words as the page draws them from the server's reading (`RowText`), read through the
 * keys a reader reaches them by: the outline is one tab stop, and `f` steps through the focused
 * row's links and controls (`useTreeKeymap.ts`'s `rowStops`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** A comment whose one link carries a mark on some of its words. */
const MARKED_LINK = "[the **HTTP** rule](https://example.com/x)";

/** A comment whose one link, to a Dispatch reference, carries a mark on some of its words. */
const MARKED_REFERENCE = "[the **spec** rule](dispatch://CORE-1/spec)";

/** The page's outline of one comment of alice's whose words are `text`, under the page's own
 *  providers and its `issue` scope. */
function drawComment(text: string): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const root = issueTree([
    node({
      author: { id: "alice", kind: "user" },
      id: "comment-1",
      text,
      tree: displayTree(text),
      type: "comment",
    }),
  ]);
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <IssueScope />
        <IssueTree
          artifacts={new Map()}
          context={new Set()}
          filtering={false}
          focusReveal={false}
          holdsEscape={false}
          isClosed={false}
          onEditing={() => {}}
          published={NOTHING_PUBLISHED}
          reveal={undefined}
          root={root}
          rootRow
        />
      </AppProviders>
    </MemoryRouter>
  );
}

/** The comment's row in `view`, once it draws its words' link. */
function commentRow(view: RenderResult): Promise<HTMLElement> {
  return waitFor(() => {
    const drawn = view.container.querySelector<HTMLElement>(
      '[data-node-row][data-node-id="comment-1"]'
    );
    if (drawn === null) throw new Error("the comment's row has not been drawn");
    expect(drawn.querySelector("a[href]"), "the comment's row drew no link").not.toBeNull();
    return drawn;
  });
}

// A link whose words hold a mark is one link, one stop of `f` and one link read aloud: Proof's
// schema ranks `link` first, so the painter draws one anchor holding the mark rather
// than an anchor for each run of the words.
test("a row's marked link is one stop of the f key", async () => {
  const user = userEvent.setup();
  const view = drawComment(MARKED_LINK);
  try {
    const row = await commentRow(view);
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "https://example.com/x")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the HTTP rule"]);
  } finally {
    view.unmount();
  }
});

// Each anchor of a Dispatch reference is a portal's host (`collectReferenceAnchors`). The painter
// draws a marked link as one anchor holding every word, and `joinSplitLinks` skips a reference's
// anchor, so no portal, and none of the words, is taken off the page.
test("a row's reference link whose words carry a mark keeps all its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(
        row.querySelector("[data-node-words]")?.textContent,
        `the row drew its words as ${row.querySelector("[data-node-words]")?.innerHTML}`
      ).toBe("the spec rule")
    );
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// The reference link the painter draws as one anchor is one stop of `f`, and its words keep
// their mark, so the stop reads as all of them.
test("a row's marked reference link is one stop of the f key", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const user = userEvent.setup();
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(row.querySelector("[data-dispatch-ref]")?.getAttribute("href")).toBe(
        "/issues/CORE-1/spec"
      )
    );
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "/issues/CORE-1/spec")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the spec rule"]);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

function renderRowText(row: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const wrap = (children: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(wrap(row));
  return {
    rerender: (next: ReactNode) => view.rerender(wrap(next)),
    unmount: () => {
      view.unmount();
      client.clear();
    },
    view,
  };
}

test("a row drawn from the page's parse keeps its body container when a server tree arrives", async () => {
  const markdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.querySelector("strong")?.textContent).toBe("every word");
      return element as HTMLElement;
    });
    const links = () =>
      [...body.querySelectorAll("a[href]")].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ]);
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

test("unchanged excerpt markdown receiving a richer server tree draws the server tree in place", async () => {
  const excerpt = "Read the plan";
  const serverMarkdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the server words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={excerpt} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.textContent).toBe("Read the plan");
      return element as HTMLElement;
    });
    expect(body.querySelector("a[href]")).toBeNull();

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={excerpt} tabStops tree={serverTree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.querySelector("a[href]")?.getAttribute("href")).toBe("https://example.com/plan");
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

test("a large row refreshed with a new equal-content tree stays complete without pending slices", async () => {
  const paragraphs = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`);
  const markdown = paragraphs.join("\n\n");
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the large row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops tree={tree} />);
  let restoreTasks: (() => void) | undefined;
  try {
    await waitFor(() => {
      expect(
        [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
          (paragraph) => paragraph.textContent
        )
      ).toEqual(paragraphs);
      expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
        "data-markdown-pending"
      );
    });

    const clock = stepPageTasks();
    restoreTasks = clock.restore;
    act(() => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree && { ...tree }} />);
    });
    expect(
      [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
        (paragraph) => paragraph.textContent
      )
    ).toEqual(paragraphs);
    expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
      "data-markdown-pending"
    );
    expect(clock.pending(), "an equal-content refresh scheduled sliced continuation tasks").toBe(0);
  } finally {
    drawn.unmount();
    restoreTasks?.();
  }
});

test("a large row transitioning from client parse to server tree on unchanged markdown paints in slices", async () => {
  const markdown = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`).join(
    "\n\n"
  );
  const serverMarkdown = Array.from(
    { length: 520 },
    (_, index) => `Server paragraph ${index + 1}.`
  ).join("\n\n");
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the large row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops />);
  let restoreTasks: (() => void) | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.querySelectorAll("p").length).toBe(520);
      return element as HTMLElement;
    });

    const clock = stepPageTasks();
    restoreTasks = clock.restore;
    act(() => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={serverTree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(
      clock.pending(),
      "large tree transition scheduled no sliced continuation task"
    ).toBeGreaterThan(0);
    expect(
      body.textContent,
      "large tree transition replaced all 520 paragraphs synchronously"
    ).not.toContain("Server paragraph 520.");

    clock.stepUntil(() => {
      const count = body.querySelectorAll("p").length;
      return count > 0 && count < 520;
    });
    clock.stepUntil(() => clock.pending() === 0);
    expect(body.querySelectorAll("p").length).toBe(520);
    expect(body.textContent).toContain("Server paragraph 520.");
  } finally {
    drawn.unmount();
    restoreTasks?.();
  }
});

const CITED = "dispatch://CORE-7";

/** Each row's reading, one object per words for the whole file, as the page's read hands a row
 *  the reading it held while its words are the same. */
const READINGS = new Map<string, ReturnType<typeof displayTree>>();

function readingOf(text: string) {
  if (!READINGS.has(text)) READINGS.set(text, displayTree(text));
  const tree = READINGS.get(text);
  if (tree === undefined) throw new Error(`the engine refused the words ${text}`);
  return tree;
}

/** What a page publishes while its batched read of the issue `CITED` is out: it asks for it, so
 *  no row reads it on its own. */
const CITED_ASKED: PublishedReferences = { ...NOTHING_PUBLISHED, asked: new Set([CITED]) };

/** What a page publishes once its batched read names the issue `CITED` by `title`, in progress. */
function citedNamed(title: string): PublishedReferences {
  return {
    ...NOTHING_PUBLISHED,
    asked: new Set([CITED]),
    readings: new Map([[CITED, { words: title }]]),
    statuses: new Map([[CITED, "in_progress"]]),
  };
}

/** Rows of the words `texts`, each drawn from the server's reading of them, under a page that
 *  publishes `published` and hands it to its own rows in the render that draws them, as the
 *  outline does (`PublishedReferenceNames`). */
function rows(texts: readonly string[], published: PublishedReferences): ReactNode {
  return (
    <>
      <Publisher published={published} />
      <PublishedReferenceNames published={published}>
        {texts.map((text) => (
          <RowText key={text} markdown={text} tree={readingOf(text)} />
        ))}
      </PublishedReferenceNames>
    </>
  );
}

/** Counts, from here on, each render of the rendered body every row draws its words with
 *  (`MarkdownBody`), by the row's words, and each pass of the row's link pass over a row's
 *  words (`linkRowReferences`), by the words it ran over: the real component and the real pass,
 *  each counted as it is called. */
function countRowDraws() {
  const body = markdownBodyModule.MarkdownBody;
  const link = rowReferencesModule.linkRowReferences;
  const bodies = new Map<string, number>();
  const links = new Map<HTMLElement, number>();
  const bodySpy = spyOn(markdownBodyModule, "MarkdownBody").mockImplementation((props) => {
    bodies.set(props.markdown, (bodies.get(props.markdown) ?? 0) + 1);
    return body(props);
  });
  const linkSpy = spyOn(rowReferencesModule, "linkRowReferences").mockImplementation(
    (root, naming, issue) => {
      links.set(root, (links.get(root) ?? 0) + 1);
      link(root, naming, issue);
    }
  );
  return {
    /** The renders of the body of the row whose words are `text`. */
    bodies: (text: string) => bodies.get(text) ?? 0,
    /** The link passes over the row whose words hold `words`. */
    links: (words: string) =>
      [...links].reduce(
        (sum, [root, count]) => sum + ((root.textContent ?? "").includes(words) ? count : 0),
        0
      ),
    restore: () => {
      bodySpy.mockRestore();
      linkSpy.mockRestore();
    },
  };
}

/** The link a row drew for `CITED`, in the row whose words hold `words`. */
function citedLink(container: HTMLElement, words: string): HTMLAnchorElement | undefined {
  return [
    ...container.querySelectorAll<HTMLAnchorElement>(`a[data-row-reference="${CITED}"]`),
  ].find((anchor) => anchor.closest(".dispatch-markdown")?.textContent?.includes(words) === true);
}

/** The accessible name of the link a row drew for `CITED` (`citedLink`), and words that say
 *  there is none, or that it has none. */
function citedName(container: HTMLElement, words: string): string {
  const link = citedLink(container, words);
  if (link === undefined) return "(no link to the issue)";
  return link.getAttribute("aria-label") ?? `(a link with no name, drawn as "${link.textContent}")`;
}

// A row draws its words again, and runs its link pass again, only where something it draws from
// changed: a names answer that names another row's reference leaves a row that cites nothing as
// it was. The page's rows each drew again for every names answer, and each such draw is a render
// of the row's rendered body and a pass over its words.
test("a row whose names did not change is drawn again neither in its body nor in its link pass when another row's names land", async () => {
  const plain = "Plain words, and no reference in them.";
  const citing = `See ${CITED} for the plan.`;
  const counted = countRowDraws();
  const drawn = renderRowText(rows([plain, citing], CITED_ASKED));
  try {
    await waitFor(() =>
      expect(drawn.view.container.textContent).toContain("Plain words, and no reference")
    );
    const bodies = counted.bodies(plain);
    const links = counted.links("Plain words");
    const citingBodies = counted.bodies(citing);
    await act(async () => {
      drawn.rerender(rows([plain, citing], citedNamed("The cited issue")));
    });
    await waitFor(() =>
      expect(citedName(drawn.view.container, "for the plan")).toContain("The cited issue")
    );
    expect(
      counted.bodies(citing),
      "the row that cites the issue drew its words no more once it was named"
    ).toBeGreaterThan(citingBodies);
    expect(
      counted.bodies(plain) - bodies,
      "the row that cites nothing drew its body again for another row's names"
    ).toBe(0);
    expect(
      counted.links("Plain words") - links,
      "the row that cites nothing ran its link pass again for another row's names"
    ).toBe(0);
  } finally {
    drawn.unmount();
    counted.restore();
  }
});

// A row that held no reference before holds one once a names answer names a bare key in its
// words as an issue: the row reads its references from the names, so its draw follows them.
test("a row whose words hold a bare key the names now name as an issue links the key", async () => {
  const bare = "Blocked on CORE-7 until the plan lands.";
  const plain = "Plain words, and no reference in them.";
  const drawn = renderRowText(rows([bare, plain], NOTHING_PUBLISHED));
  try {
    await waitFor(() => expect(drawn.view.container.textContent).toContain("Blocked on CORE-7"));
    expect(
      citedLink(drawn.view.container, "until the plan lands"),
      "the row linked a bare key no names answer named"
    ).toBeUndefined();
    await act(async () => {
      drawn.rerender(rows([bare, plain], citedNamed("The cited issue")));
    });
    await waitFor(() =>
      expect(
        citedName(drawn.view.container, "until the plan lands"),
        "the row did not link the bare key the names answer named an issue"
      ).toContain("The cited issue")
    );
  } finally {
    drawn.unmount();
  }
});

// Whatever a row draws from that changes draws it again: the issue it cites renamed, its link is
// named anew.
test("a row whose cited issue is renamed draws the new name", async () => {
  const citing = `See ${CITED} for the plan.`;
  const plain = "Plain words, and no reference in them.";
  const drawn = renderRowText(rows([citing, plain], citedNamed("The cited issue")));
  try {
    await waitFor(() =>
      expect(citedName(drawn.view.container, "for the plan")).toContain("The cited issue")
    );
    await act(async () => {
      drawn.rerender(rows([citing, plain], citedNamed("The renamed issue")));
    });
    await waitFor(() =>
      expect(
        citedName(drawn.view.container, "for the plan"),
        "the row kept the issue's old name"
      ).toContain("The renamed issue")
    );
  } finally {
    drawn.unmount();
  }
});

// A row's one reference is an address, written whole, and its name lands only after the row was
// first drawn: the row draws it named then.
test("a row whose one reference is an address draws it named when its name lands after the row's first draw", async () => {
  const linked = `The plan is at ${CITED} for now.`;
  const drawn = renderRowText(rows([linked], CITED_ASKED));
  try {
    await waitFor(() => expect(drawn.view.container.textContent).toContain("The plan is at"));
    expect(citedName(drawn.view.container, "for now")).not.toContain("The cited issue");
    await act(async () => {
      drawn.rerender(rows([linked], citedNamed("The cited issue")));
    });
    await waitFor(() =>
      expect(
        citedName(drawn.view.container, "for now"),
        "the row did not draw its address by the name that landed after its first draw"
      ).toContain("The cited issue")
    );
  } finally {
    drawn.unmount();
  }
});

/** A row under a page that publishes `published`, drawing the reading `tree` while its stored
 *  text is `markdown`, as a block's row draws the whole reading of a shorter excerpt. */
function rowOf(markdown: string, tree: DisplayTree, published: PublishedReferences): ReactNode {
  return (
    <>
      <Publisher published={published} />
      <PublishedReferenceNames published={published}>
        <RowText markdown={markdown} tree={tree} />
      </PublishedReferenceNames>
    </>
  );
}

/** Draws `row` before any names answer and again once the names name `CITED`, whose key stands
 *  in the row's painted text ending "until the plan lands" but outside its words, and checks that
 *  the row links the key then and not before. The row names only references in its words
 *  (`RowText.tsx`'s `useRowNames`), so it draws such a key as written, as a link to its issue.
 *  `drawnFirst` checks the first draw. */
async function expectKeyLinkedOnceNamed(
  row: (published: PublishedReferences) => ReactNode,
  where: string,
  drawnFirst: (container: HTMLElement) => void = () => undefined
): Promise<void> {
  const drawn = renderRowText(row(NOTHING_PUBLISHED));
  try {
    await waitFor(() => expect(drawn.view.container.textContent).toContain("Blocked on CORE-7"));
    await waitFor(() => drawnFirst(drawn.view.container));
    expect(
      citedLink(drawn.view.container, "until the plan lands"),
      "the row linked a key no names answer named"
    ).toBeUndefined();
    await act(async () => {
      drawn.rerender(row(citedNamed("The cited issue")));
    });
    await waitFor(() =>
      expect(
        citedName(drawn.view.container, "until the plan lands"),
        `the row did not link the key ${where} once the names named its issue`
      ).not.toBe("(no link to the issue)")
    );
  } finally {
    drawn.unmount();
  }
}

// A row's body draws raw HTML as its own characters, and the row's pass links a key written
// there as it links one anywhere in the row's words, once the names name its issue. Neither the
// row's words (`wordsOf`), which hold no character of the HTML, nor its stored text hold the key.
test("a row whose raw HTML holds a key the names come to name links the key", async () => {
  const html = readingOf("<div>\nBlocked on CORE-7 until the plan lands.\n</div>");
  await expectKeyLinkedOnceNamed(
    (published) => rowOf("Blocked until the plan lands.", html, published),
    "its raw HTML holds"
  );
});

// A typed block's header draws the block's attributes as characters, which the row's pass reads
// as it reads the row's words. Neither the row's words, which hold the block's content alone, nor
// its stored text hold the key.
test("a row whose typed block's attribute holds a key the names come to name links the key", async () => {
  const block = readingOf(
    ':::check{#c1 run="Blocked on CORE-7 until the plan lands"}\nThe tab lists every check.\n:::'
  );
  await expectKeyLinkedOnceNamed(
    (published) => rowOf("The tab lists every check.", block, published),
    "its block's attribute holds"
  );
});

// A reading the schema refuses is drawn as the stored text's own characters, which the row's pass
// reads. The refused reading holds no words.
test("a row drawn as its stored text, its reading refused, links a key the names come to name", async () => {
  const refused: DisplayTree = { type: "no_such_node" };
  const refusal = quietConsoleError();
  try {
    await expectKeyLinkedOnceNamed(
      (published) => rowOf("Blocked on CORE-7 until the plan lands.", refused, published),
      "its stored text holds"
    );
  } finally {
    refusal.mockRestore();
  }
});

// A key written right before an address is no key in the whole text, since a letter follows it;
// once the row's pass links the address, the key stands alone in the text left before it. The
// page asks its read for the address, so the row reads none of its own.
test("a row whose key is written right before an address links the key the names come to name", async () => {
  const plan = "dispatch://CORE-1/artifact/plan";
  const glued = `Blocked on CORE-7${plan} until the plan lands.`;
  await expectKeyLinkedOnceNamed(
    (published) =>
      rowOf(glued, readingOf(glued), { ...published, asked: new Set([...published.asked, plan]) }),
    "left standing alone by the address",
    (container) =>
      expect(
        container.querySelector(`a[data-row-reference="${plan}"]`),
        "the row's pass did not link the address the key is written before"
      ).not.toBeNull()
  );
});
