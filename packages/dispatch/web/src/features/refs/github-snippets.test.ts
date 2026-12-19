import { afterEach, expect, jest, type Mock, setSystemTime, spyOn, test } from "bun:test";
import type { GitHubSnippetAnswer, GitHubSnippetRead } from "@legion/contracts";
import { settled, until } from "@legion/test-fixtures/wait";
import { QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";

import { answerRequests } from "../../__tests__/network";
import { api } from "../../__tests__/shared-api";
import { type Admission, backgroundAdmission } from "../../api/background-admission";
import { DispatchQueryClient } from "../../api/query-client";
import {
  openInteractiveScope,
  openPageLoadScope,
  READ_SCOPE_QUIET_MS,
  useReadScopeHold,
} from "../../api/read-purpose";
import { drawnSources } from "./drawn-sources";
import {
  type DrawnGitHubSnippet,
  drawableGitHubSnippet,
  drawGitHubSnippets,
  fileLanguage,
  type GitHubLineLink,
  gitHubSnippetFigure,
  gitHubSnippetHeader,
  invalidateGitHubSnippets,
  parseGitHubLineLink,
  requestGitHubSnippet,
  setGitHubSnippetReader,
  standaloneGitHubLineLink,
} from "./github-snippets";
import { finishBlock } from "./MarkdownBody";

const COMMIT = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00";
const RANGE = "https://github.com/acme/widgets/blob/main/src/main.go#L10-L20";

/** A paragraph whose content is `html`, as a painted body draws one. */
function paragraph(html: string): HTMLParagraphElement {
  const element = document.createElement("p");
  element.innerHTML = html;
  return element;
}

test("a line link names its repository, what it names after blob/, and its lines", () => {
  expect(parseGitHubLineLink(RANGE)).toEqual({
    blob: "main/src/main.go",
    from: 10,
    owner: "acme",
    repo: "widgets",
    to: 20,
  });
  expect(parseGitHubLineLink(`https://github.com/acme/widgets/blob/${COMMIT}/a.ts#L15`)).toEqual({
    blob: `${COMMIT}/a.ts`,
    from: 15,
    owner: "acme",
    repo: "widgets",
    to: 15,
  });
  // A branch whose name holds a / stays in the blob whole: the route tells the ref from the path.
  expect(
    parseGitHubLineLink("https://github.com/acme/widgets/blob/feature/snippets/a%20b.md?plain=1#L2")
  ).toEqual({ blob: "feature/snippets/a b.md", from: 2, owner: "acme", repo: "widgets", to: 2 });
  // The repository stays as the link writes it; the server reads its canonical name.
  expect(parseGitHubLineLink("https://github.com/Acme/Widgets/blob/main/a.ts#L3")).toEqual({
    blob: "main/a.ts",
    from: 3,
    owner: "Acme",
    repo: "Widgets",
    to: 3,
  });
});

test("an address that is no line link of a file is read as none", () => {
  for (const href of [
    "https://github.com/acme/widgets/blob/main/src/main.go",
    "https://github.com/acme/widgets/blob/main/src/main.go#L20-L10",
    "https://github.com/acme/widgets/blob/main#L1",
    "https://github.com/acme/widgets/tree/main/src/main.go#L1",
    "https://github.com/acme/widgets/pull/7#L1",
    "https://gitlab.com/acme/widgets/blob/main/src/main.go#L1",
    "https://github.com/acme/widgets/blob/main/src/main.go?ref=x#L1",
    "https://github.com:8443/acme/widgets/blob/main/src/main.go#L1",
    "https://github.com/acme/widgets/blob/main/src/main.go#L0",
    "https://github.com/acme/widgets/blob/main/src/main.go#L1C3-L2C4",
    // An owner Dispatch reads no repository of, and names that decode to a / or a control
    // character (`decodedSegment`), name nothing GitHub holds.
    "https://github.com/-acme/widgets/blob/main/src/main.go#L1",
    "https://github.com/acme/widgets/blob/main/src%2Fmain.go#L1",
    "https://github.com/acme/widgets/blob/main/src/ma%01in.go#L1",
    "dispatch://ACME-1",
  ]) {
    expect(parseGitHubLineLink(href)).toBeUndefined();
  }
});

test("a line link alone in its paragraph is standalone, and one inside a sentence is not", () => {
  const alone = paragraph(`<a href="${RANGE}">${RANGE}</a>`);
  const standalone = standaloneGitHubLineLink(alone);
  expect(standalone?.href).toBe(RANGE);
  expect(standalone?.anchor).toBe(alone.querySelector("a") ?? undefined);
  expect(standalone?.outer).toBe(alone.querySelector("a") ?? undefined);
  expect(standalone?.link.blob).toBe("main/src/main.go");
  // Its own words, and white space around it, still leave it alone.
  expect(standaloneGitHubLineLink(paragraph(` <a href="${RANGE}">the parser</a> `))).toBeDefined();

  for (const html of [
    `See <a href="${RANGE}">${RANGE}</a> for the parser.`,
    `<a href="${RANGE}">${RANGE}</a> and more`,
    `<a href="${RANGE}">one</a> <a href="${RANGE}">two</a>`,
    `<a href="https://github.com/acme/widgets/blob/main/src/main.go">a file</a>`,
  ]) {
    expect(standaloneGitHubLineLink(paragraph(html))).toBeUndefined();
  }
  // A list item is no paragraph unless the body drew a tight one's paragraph into it
  // (`data-spread="false"`, below).
  const item = document.createElement("li");
  item.innerHTML = `<a href="${RANGE}">${RANGE}</a>`;
  expect(standaloneGitHubLineLink(item)).toBeUndefined();
});

test("a line link alone under emphasis is standalone, as the editor reads it, and emphasis with more words is not", () => {
  // `**`, `*` and `~~` around the link, nested or not, and emphasis inside the link's own words:
  // the link is still all the paragraph's words. `outer` is the outermost element it is drawn in.
  for (const [html, outer] of [
    [`<strong><a href="${RANGE}">${RANGE}</a></strong>`, "STRONG"],
    [`<em><a href="${RANGE}">${RANGE}</a></em>`, "EM"],
    [`<del><a href="${RANGE}">${RANGE}</a></del>`, "DEL"],
    [` <strong> <em><a href="${RANGE}">${RANGE}</a></em> </strong> `, "STRONG"],
    [`<a href="${RANGE}">the <strong>parser</strong></a>`, "A"],
  ] as const) {
    const standalone = standaloneGitHubLineLink(paragraph(html));
    expect(standalone?.href, html).toBe(RANGE);
    expect(standalone?.outer.nodeName, html).toBe(outer);
  }
  for (const html of [
    `<strong>See <a href="${RANGE}">${RANGE}</a> in bold.</strong>`,
    `<strong><a href="${RANGE}">${RANGE}</a></strong> and more`,
    `<em><a href="${RANGE}">one</a></em> <a href="${RANGE}">two</a>`,
    `<strong><a href="${RANGE}">one</a><a href="${RANGE}">two</a></strong>`,
    `<span><a href="${RANGE}">${RANGE}</a></span>`,
    `<code><a href="${RANGE}">${RANGE}</a></code>`,
    `<a href="${RANGE}">${RANGE}</a><img src="https://example.test/a.png" alt="">`,
  ]) {
    expect(standaloneGitHubLineLink(paragraph(html)), html).toBeUndefined();
  }
});

/** A link to two lines of a file the highlighter draws plain, so a row needs no worker. */
const NOTES = "https://github.com/acme/widgets/blob/main/notes.txt#L1-L2";

/** A painted body of `html`, which is what the schema's serializer writes, drawn as a block body
 *  draws it (`finishBlock`: task boxes, and each tight item's one paragraph unwrapped), and then
 *  with each GitHub snippet, which a stand-in for the route answers at once with two lines. */
function drawnBody(html: string): { root: HTMLElement; asked: string[] } {
  const root = document.createElement("div");
  root.innerHTML = html;
  finishBlock(root);
  const asked: string[] = [];
  const answer: DrawnGitHubSnippet = { commit: COMMIT, lines: ["one", "two"], path: "notes.txt" };
  drawGitHubSnippets(root, (link: GitHubLineLink, draw) => {
    asked.push(link.blob);
    draw(answer);
    return () => {};
  });
  return { asked, root };
}

/** The node names of `element`'s children, white space left out. */
function childNames(element: Element | null | undefined): string[] {
  return Array.from(element?.childNodes ?? [])
    .filter((node) => node.nodeType !== node.TEXT_NODE || (node.textContent ?? "").trim() !== "")
    .map((node) => node.nodeName);
}

test("a link alone in a tight item's only paragraph draws its lines inside the item, which stays in its list", () => {
  const { asked, root } = drawnBody(
    `<ul><li data-spread="false"><p><a href="${NOTES}">${NOTES}</a></p></li>` +
      `<li data-spread="false"><p>another item</p></li></ul>`
  );
  expect(asked).toEqual(["main/notes.txt"]);
  const [first, second] = root.querySelectorAll("ul > li");
  expect(childNames(first)).toEqual(["FIGURE"]);
  expect(first?.querySelector("figcaption a")?.getAttribute("href")).toBe(NOTES);
  expect(first?.querySelector("pre > code")?.textContent).toBe("one\ntwo");
  // The figure is a drawing of the link it took the place of, as a repaint reads it.
  expect(drawnSources.get(first?.firstElementChild as Node)?.nodeName).toBe("A");
  expect(second?.textContent).toBe("another item");
  expect(root.querySelectorAll("ul > li")).toHaveLength(2);
});

test("a link alone under emphasis draws its lines in place of its paragraph, or of the emphasis in a tight item", () => {
  const { asked, root } = drawnBody(
    `<p><em><a href="${NOTES}">${NOTES}</a></em></p>` +
      `<ul><li data-spread="false"><p><strong><a href="${NOTES}">${NOTES}</a></strong></p></li></ul>` +
      `<p><strong>See <a href="${NOTES}">${NOTES}</a> in bold.</strong></p>`
  );
  expect(asked).toEqual(["main/notes.txt", "main/notes.txt"]);
  expect(childNames(root)).toEqual(["FIGURE", "UL", "P"]);
  expect(drawnSources.get(root.firstElementChild as Node)?.nodeName).toBe("P");
  const item = root.querySelector("ul > li");
  expect(childNames(item)).toEqual(["FIGURE"]);
  expect(drawnSources.get(item?.firstElementChild as Node)?.nodeName).toBe("STRONG");
  // The link inside a bold sentence stays a link.
  expect(root.lastElementChild?.querySelector("a")?.getAttribute("href")).toBe(NOTES);
});

test("a link alone in a tight task item keeps the item's box beside its lines", () => {
  const { root } = drawnBody(
    `<ul><li data-item-type="task" data-checked="true" data-spread="false">` +
      `<p><a href="${NOTES}">${NOTES}</a></p></li></ul>`
  );
  const item = root.querySelector("li");
  expect(childNames(item)).toEqual(["INPUT", "FIGURE"]);
  const box = item?.querySelector<HTMLInputElement>("input[data-markdown-task-checkbox]");
  expect(box?.checked).toBe(true);
  expect(box?.disabled).toBe(true);
});

test("a link alone in a tight item's paragraph before a nested list draws its lines before that list", () => {
  const { asked, root } = drawnBody(
    `<ul><li data-spread="false"><p><a href="${NOTES}">${NOTES}</a></p>` +
      `<ul><li data-spread="false"><p>a nested item</p></li></ul></li></ul>`
  );
  expect(asked).toEqual(["main/notes.txt"]);
  const item = root.querySelector("ul > li");
  expect(childNames(item)).toEqual(["FIGURE", "UL"]);
  expect(drawnSources.get(item?.firstElementChild as Node)?.nodeName).toBe("P");
  expect(item?.querySelector("ul > li")?.textContent).toBe("a nested item");
});

test("a link alone in a loose task item's paragraph carries the item's box into its header", () => {
  const { root } = drawnBody(
    `<ul><li data-item-type="task" data-checked="false" data-spread="true">` +
      `<p><a href="${NOTES}">${NOTES}</a></p><p>a second paragraph</p></li></ul>`
  );
  const item = root.querySelector("li");
  expect(childNames(item)).toEqual(["FIGURE", "P"]);
  const box = item?.querySelector<HTMLInputElement>("figcaption > input");
  expect(box?.hasAttribute("data-markdown-task-checkbox")).toBe(true);
  expect(box?.checked).toBe(false);
  // The paragraph the figure stands for keeps its own box, which a repaint compares.
  const source = drawnSources.get(item?.firstElementChild as Node);
  expect(childNames(source)).toEqual(["INPUT", "A"]);
});

test("a link inside a sentence of a list item stays a link, and nothing is asked for it", () => {
  const html =
    `<ul><li data-spread="false"><p>read <a href="${NOTES}">the notes</a> first</p></li>` +
    `<li data-item-type="task" data-checked="false" data-spread="false">` +
    `<p>see <a href="${NOTES}">the notes</a></p></li></ul>`;
  const { asked, root } = drawnBody(html);
  expect(asked).toEqual([]);
  expect(root.querySelector("figure")).toBeNull();
  expect(Array.from(root.querySelectorAll("li"), (item) => item.textContent)).toEqual([
    "read the notes first",
    "see the notes",
  ]);
});

test("an answer with no snippet, or a snippet with no lines, draws the link alone", () => {
  expect(drawableGitHubSnippet(null)).toBeNull();
  expect(drawableGitHubSnippet({ commit: COMMIT, lines: null, path: "notes.txt" })).toBeNull();
  expect(drawableGitHubSnippet({ commit: COMMIT, lines: ["one"], path: "notes.txt" })).toEqual({
    commit: COMMIT,
    lines: ["one"],
    path: "notes.txt",
  });
});

/** The two lines `NOTES` names, at `COMMIT`, as the route answers them. */
const NOTES_LINES = { commit: COMMIT, lines: ["one", "two"], path: "notes.txt" };
/** An hour, far past the time the answer of a link at a branch is drawn again. */
const AN_HOUR_MS = 3_600_000;

/** The route's stand-in of the row that runs, put back after the row. */
let snippetRoute: Mock<typeof api.getGitHubSnippet> | undefined;

// A row whose wait or assertion fails never reaches a `finally` of its own, so the route, the
// clock and the reader whose answers the page keeps are put back here, before the next row.
afterEach(() => {
  snippetRoute?.mockRestore();
  snippetRoute = undefined;
  setSystemTime();
  setGitHubSnippetReader("");
});

/** Stands in for the route, which answers `answers` in turn, and refuses a read past them. */
function routeAnswering(...answers: GitHubSnippetAnswer[]): Mock<typeof api.getGitHubSnippet> {
  const route = spyOn(api, "getGitHubSnippet").mockRejectedValue(
    new Error("the route was read more often than the row answers")
  );
  for (const answer of answers)
    route.mockResolvedValueOnce({
      ...answer,
      metadata: { repositoryId: "3130", deadline: Date.now() + 86_400_000 },
    });
  snippetRoute = route;
  return route;
}

/** The link to `NOTES`' two lines at `COMMIT`. */
function notesAtACommit(): GitHubLineLink {
  const link = parseGitHubLineLink(
    `https://github.com/acme/widgets/blob/${COMMIT}/notes.txt#L1-L2`
  );
  if (link === undefined) throw new Error("the link at a commit reads as no line link");
  return link;
}

/** What `requestGitHubSnippet` draws for `link`, once it draws it. */
async function drawnFor(link: GitHubLineLink): Promise<DrawnGitHubSnippet | null> {
  const { promise, resolve } = Promise.withResolvers<DrawnGitHubSnippet | null>();
  const cancel = requestGitHubSnippet(link, resolve);
  try {
    return await settled(`the draw of ${link.blob}`, promise);
  } finally {
    cancel();
  }
}

test("a null answer at a commit is drawn again only while it is fresh, so the lines the route gives later are drawn", async () => {
  setGitHubSnippetReader("null-then-lines-reader");
  const start = Date.now();
  setSystemTime(start);
  const route = routeAnswering({ snippet: null }, { snippet: NOTES_LINES });
  const link = notesAtACommit();
  expect(await drawnFor(link)).toBeNull();
  expect(route).toHaveBeenCalledTimes(1);
  // At once, the kept null is drawn again with no read.
  expect(await drawnFor(link)).toBeNull();
  expect(route).toHaveBeenCalledTimes(1);
  // A null is no fact of the commit: once it is no longer fresh the route is read again.
  setSystemTime(start + AN_HOUR_MS);
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(2);
});

test("lines at a commit are drawn again an hour later while their authority remains current", async () => {
  setGitHubSnippetReader("commit-lines-reader");
  const start = Date.now();
  setSystemTime(start);
  const route = routeAnswering({ snippet: NOTES_LINES });
  const link = notesAtACommit();
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(1);
  setSystemTime(start + AN_HOUR_MS);
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(1);
});

test("lines at a SHA-256 repository's commit, 64 hex digits, are drawn again an hour later as a SHA-1 commit's are", async () => {
  setGitHubSnippetReader("sha256-commit-lines-reader");
  const start = Date.now();
  setSystemTime(start);
  const route = routeAnswering({ snippet: NOTES_LINES });
  const link = parseGitHubLineLink(
    `https://github.com/acme/widgets/blob/${"c7".repeat(32)}/notes.txt#L1-L2`
  );
  if (link === undefined) throw new Error("the link at a SHA-256 commit reads as no line link");
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(1);
  setSystemTime(start + AN_HOUR_MS);
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(1);
});

test("a link mounted after its repository was invalidated reads again rather than join the read begun before, which answers its own drawing null", async () => {
  setGitHubSnippetReader("invalidated-read-reader");
  const old = Promise.withResolvers<GitHubSnippetRead>();
  const metadata = { repositoryId: "3130", deadline: Date.now() + 86_400_000 };
  const route = spyOn(api, "getGitHubSnippet")
    .mockReturnValueOnce(old.promise)
    .mockResolvedValueOnce({ snippet: NOTES_LINES, metadata })
    .mockRejectedValue(new Error("the route was read more often than the row answers"));
  snippetRoute = route;
  const link = notesAtACommit();
  const drawnBefore = Promise.withResolvers<DrawnGitHubSnippet | null>();
  const cancelBefore = requestGitHubSnippet(link, drawnBefore.resolve);
  invalidateGitHubSnippets(["3130"]);
  const drawnAfter = Promise.withResolvers<DrawnGitHubSnippet | null>();
  const cancelAfter = requestGitHubSnippet(link, drawnAfter.resolve);
  try {
    old.resolve({ snippet: NOTES_LINES, metadata });
    expect(
      await settled("the draw of the link mounted after the invalidation", drawnAfter.promise),
      "the link mounted after the invalidation"
    ).toEqual(NOTES_LINES);
    expect(
      await settled("the draw of the read begun before the invalidation", drawnBefore.promise),
      "the drawing that waited on the read begun before the invalidation"
    ).toBeNull();
    expect(route).toHaveBeenCalledTimes(2);
    // The late answer neither replaced the newer read's retained lines nor started a read.
    expect(await drawnFor(link), "the link mounted once both reads answered").toEqual(NOTES_LINES);
    expect(route).toHaveBeenCalledTimes(2);
  } finally {
    cancelBefore();
    cancelAfter();
  }
});

/** The link to the first line of `name` on the branch `main`. */
function onMain(name: string): GitHubLineLink {
  const link = parseGitHubLineLink(`https://github.com/acme/widgets/blob/main/${name}#L1`);
  if (link === undefined) throw new Error(`the link to ${name} reads as no line link`);
  return link;
}

// A snippet's read names what it is for as it starts (`readOutsideQueries`). A link drawn while
// the page's first load lasts reads `initial`, which waits for no budget. Once the page-load scope
// has closed, a link drawn reads in the background: it waits for the browser's budget of
// background starts, a cancel of its one drawing calls it off before anything of it goes out,
// and once it has its start it goes as `background`. A person's press that draws a link again
// while its read waits for its start makes that read theirs: it goes at once, as `interactive`.
test("a snippet drawn after the page-load scope closes is sent as background, once it has its start, and as interactive once a press draws it again", async () => {
  setGitHubSnippetReader("page-load-scope-reader");
  const sent: { readonly blob: string | null; readonly read: string | null }[] = [];
  answerRequests(
    http.get("/api/v1/repositories/:owner/:repo/snippet", ({ request }) => {
      sent.push({
        blob: new URL(request.url).searchParams.get("blob"),
        read: request.headers.get("Dispatch-Web-Read"),
      });
      return Response.json({ snippet: null });
    })
  );
  const asked: { readonly grant: () => void; readonly signal: AbortSignal | undefined }[] = [];
  const admit = spyOn(backgroundAdmission, "admit").mockImplementation(({ signal }) => {
    const { promise, reject, resolve } = Promise.withResolvers<Admission>();
    signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
    asked.push({ grant: () => resolve({ started: () => undefined }), signal });
    return promise;
  });
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  openPageLoadScope(queryClient);
  // What the page shows while it waits holds the page-load scope open (`useReadScopeHold`); once
  // it lets go, the scope closes a quiet wait later. The row moves the clock through that wait.
  const hold = renderHook(({ held }: { held: boolean }) => useReadScopeHold(held), {
    initialProps: { held: true },
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
  try {
    await drawnFor(onMain("a.md"));
    expect({ asked: asked.length, sent }).toEqual({
      asked: 0,
      sent: [{ blob: "main/a.md", read: "initial" }],
    });
    jest.useFakeTimers();
    hold.rerender({ held: false });
    jest.advanceTimersByTime(READ_SCOPE_QUIET_MS);
    jest.useRealTimers();

    const cancel = requestGitHubSnippet(onMain("b.md"), () => {});
    await until("the read of b.md asks for its start", () => asked.length === 1);
    cancel();
    await until("the read of b.md is called off", () => asked[0]?.signal?.aborted === true);

    const drawn = drawnFor(onMain("c.md"));
    await until("the read of c.md asks for its start", () => asked.length === 2);
    expect(sent).toHaveLength(1);
    asked[1]?.grant();
    await drawn;
    expect(sent).toEqual([
      { blob: "main/a.md", read: "initial" },
      { blob: "main/c.md", read: "background" },
    ]);

    const waiting = requestGitHubSnippet(onMain("d.md"), () => {});
    await until("the read of d.md asks for its start", () => asked.length === 3);
    openInteractiveScope(queryClient);
    await drawnFor(onMain("d.md"));
    waiting();
    expect({ asked: asked.length, sent: sent.slice(2) }).toEqual({
      asked: 3,
      sent: [{ blob: "main/d.md", read: "interactive" }],
    });
  } finally {
    jest.useRealTimers();
    hold.unmount();
    admit.mockRestore();
    queryClient.clear();
  }
});

test("a snippet's header names the repository, the path, the lines and the commit", () => {
  const link = parseGitHubLineLink(RANGE);
  if (link === undefined) throw new Error("the range link reads as no line link");
  const snippet = { commit: COMMIT, lines: ["ten", "eleven"], path: "src/main.go" };
  expect(gitHubSnippetHeader(link, snippet)).toEqual({
    commit: "c0ffee0",
    commitId: COMMIT,
    lines: "Lines 10 to 20",
    path: "src/main.go",
    repository: "acme/widgets",
  });
  const one = parseGitHubLineLink(`https://github.com/acme/widgets/blob/${COMMIT}/src/main.go#L15`);
  if (one === undefined) throw new Error("the one-line link reads as no line link");
  expect(gitHubSnippetHeader(one, snippet).lines).toBe("Line 15");
});

test("a snippet's figure links its header to GitHub and draws its lines as a block of the file's language", () => {
  const link = parseGitHubLineLink(RANGE);
  if (link === undefined) throw new Error("the range link reads as no line link");
  const figure = gitHubSnippetFigure(
    link,
    RANGE,
    { commit: COMMIT, lines: ["func a() {", "}"], path: "src/main.go" },
    document
  );
  const anchor = figure.querySelector("figcaption > a");
  expect(anchor?.getAttribute("href")).toBe(RANGE);
  expect(anchor?.getAttribute("target")).toBe("_blank");
  const parts = [...figure.querySelectorAll<HTMLElement>("[data-snippet-part]")].map((part) => [
    part.dataset.snippetPart,
    part.textContent,
    part.title,
  ]);
  expect(parts).toEqual([
    ["file", "acme/widgets/src/main.go", "acme/widgets/src/main.go"],
    ["lines", "Lines 10 to 20", "Lines 10 to 20"],
    ["commit", "c0ffee0", COMMIT],
  ]);
  const code = figure.querySelector("pre > code");
  expect(code?.parentElement?.dataset.language).toBe("go");
  expect(code?.textContent).toBe("func a() {\n}");
});

test("a file's language is the one the highlighter reads its extension as, or none", () => {
  expect(fileLanguage("src/main.go")).toBe("go");
  expect(fileLanguage("web/App.tsx")).toBe("typescript");
  expect(fileLanguage("include/a.h")).toBe("c");
  expect(fileLanguage("README.md")).toBe("md");
  expect(fileLanguage("Makefile")).toBe("");
  expect(fileLanguage(".gitignore")).toBe("");
  expect(fileLanguage("data.unknown")).toBe("");
});
