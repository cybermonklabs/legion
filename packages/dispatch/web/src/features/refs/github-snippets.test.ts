import { afterEach, expect, type Mock, setSystemTime, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import type { GitHubSnippetAnswer } from "@legion/contracts/dispatch-api-v2";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { settled } from "@legion/test-fixtures/wait";

import { ApiError, api } from "../../api/client";
import { drawnSources } from "./drawn-sources";
import {
  type DrawnGitHubSnippet,
  drawableGitHubSnippet,
  drawGitHubSnippets,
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
import { buildEngine } from "./markdown-serializer";

const COMMIT = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00";
const RANGE = "https://github.com/acme/widgets/blob/main/src/main.go#L10-L20";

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
  expect(
    parseGitHubLineLink("https://github.com/acme/widgets/blob/feature/snippets/a%20b.md?plain=1#L2")
  ).toEqual({ blob: "feature/snippets/a b.md", from: 2, owner: "acme", repo: "widgets", to: 2 });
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
  expect(standaloneGitHubLineLink(paragraph(` <a href="${RANGE}">the parser</a> `))).toBeDefined();

  for (const html of [
    `See <a href="${RANGE}">${RANGE}</a> for the parser.`,
    `<a href="${RANGE}">${RANGE}</a> and more`,
    `<a href="${RANGE}">one</a> <a href="${RANGE}">two</a>`,
    `<a href="https://github.com/acme/widgets/blob/main/src/main.go">a file</a>`,
  ]) {
    expect(standaloneGitHubLineLink(paragraph(html))).toBeUndefined();
  }
  const item = document.createElement("li");
  item.innerHTML = `<a href="${RANGE}">${RANGE}</a>`;
  expect(standaloneGitHubLineLink(item)).toBeUndefined();
});

test("a line link alone under emphasis is standalone, as the editor reads it, and emphasis with more words is not", () => {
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
    `<a href="${RANGE}"><img src="badge.svg" alt="build"></a>`,
    `<strong><em><a href="${RANGE}"><img src="badge.svg" alt="build"></a></em></strong>`,
    `<a href="${RANGE}"><em><img src="badge.svg" alt="build"></em></a>`,
  ]) {
    expect(standaloneGitHubLineLink(paragraph(html)), html).toBeUndefined();
  }
});

const NOTES = "https://github.com/acme/widgets/blob/main/notes.txt#L1-L2";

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
  expect(root.lastElementChild?.querySelector("a")?.getAttribute("href")).toBe(NOTES);
});

test("a successful source answer replaces text links without replacing pictures linked to the same lines", () => {
  const image = `<img src="badge.svg" alt="build" title="Build status">`;
  const anchor = `<a href="${NOTES}" title="Build source">${image}</a>`;
  for (const html of [
    `<p>${anchor}</p>`,
    `<p><strong>${anchor}</strong></p>`,
    `<p><em>${anchor}</em></p>`,
    `<p><del>${anchor}</del></p>`,
    `<p><strong><em><del>${anchor}</del></em></strong></p>`,
    `<p><a href="${NOTES}" title="Build source"><em>${image}</em></a></p>`,
    `<p><a href="${NOTES}" title="Build source">build ${image}</a></p>`,
    `<ul><li data-spread="false"><p><strong>${anchor}</strong></p></li></ul>`,
  ]) {
    const { asked, root } = drawnBody(`<p><a href="${NOTES}">the notes</a></p>${html}`);
    expect(asked, html).toEqual(["main/notes.txt"]);
    expect(root.querySelectorAll("figure[data-github-snippet]"), html).toHaveLength(1);
    expect(root.querySelector("pre > code")?.textContent, html).toBe("one\ntwo");
    expect(root.querySelectorAll("img"), html).toHaveLength(1);
    const picture = root.querySelector("img");
    expect(picture?.getAttribute("src"), html).toBe("badge.svg");
    expect(picture?.getAttribute("alt"), html).toBe("build");
    expect(picture?.getAttribute("title"), html).toBe("Build status");
    expect(picture?.closest("a")?.getAttribute("href"), html).toBe(NOTES);
    expect(picture?.closest("a")?.getAttribute("title"), html).toBe("Build source");
  }
});

test("a successful source answer keeps a linked Dispatch picture's placeholder before its portal draws", async () => {
  const engine = buildEngine(await createHeadlessProof());
  const source = "dispatch://CORE-1/artifact/chart-png@v1";
  const picture = `[![chart](${source} "image title")](${NOTES} "link title")`;
  for (const markdown of [picture, `**${picture}**`, `***${picture}***`, `- **${picture}**`]) {
    const parsed = engine.parse(`[the notes](${NOTES})\n\n${markdown}\n`);
    if (parsed === undefined) throw new Error("the linked picture Markdown did not parse");
    const root = document.createElement("div");
    root.append(engine.serializer.serializeFragment(parsed.content, { document }));
    finishBlock(root);
    expect(root.querySelector("img"), markdown).toBeNull();
    drawGitHubSnippets(root, (_link, draw) => {
      draw({ commit: COMMIT, lines: ["one", "two"], path: "notes.txt" });
      return () => {};
    });
    expect(root.querySelectorAll("figure[data-github-snippet]"), markdown).toHaveLength(1);
    expect(root.querySelector("pre > code")?.textContent, markdown).toBe("one\ntwo");
    expect(root.querySelectorAll("[data-dispatch-picture]"), markdown).toHaveLength(1);
    const placeholder = root.querySelector("[data-dispatch-picture]");
    expect(placeholder?.getAttribute("data-dispatch-picture"), markdown).toBe(source);
    expect(placeholder?.getAttribute("data-picture-caption"), markdown).toBe("chart");
    expect(placeholder?.closest("a")?.getAttribute("href"), markdown).toBe(NOTES);
    expect(placeholder?.closest("a")?.getAttribute("title"), markdown).toBe("link title");
  }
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

const NOTES_LINES = { commit: COMMIT, lines: ["one", "two"], path: "notes.txt" };
const AN_HOUR_MS = 3_600_000;

let snippetRoute: Mock<typeof api.getGitHubSnippet> | undefined;

afterEach(() => {
  snippetRoute?.mockRestore();
  snippetRoute = undefined;
  setSystemTime();
  setGitHubSnippetReader("");
});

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

function notesAtACommit(): GitHubLineLink {
  const link = parseGitHubLineLink(
    `https://github.com/acme/widgets/blob/${COMMIT}/notes.txt#L1-L2`
  );
  if (link === undefined) throw new Error("the link at a commit reads as no line link");
  return link;
}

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
  expect(await drawnFor(link)).toBeNull();
  expect(route).toHaveBeenCalledTimes(1);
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

test.each([
  ["SHA-1", "C7".repeat(20)],
  ["SHA-256", "C7".repeat(32)],
])("an uppercase %s commit's lines are drawn again an hour later", async (format, commit) => {
  setGitHubSnippetReader(`uppercase-${format}-commit-lines-reader`);
  const start = Date.now();
  setSystemTime(start);
  const route = routeAnswering({ snippet: NOTES_LINES });
  const link = parseGitHubLineLink(
    `https://github.com/acme/widgets/blob/${commit}/notes.txt#L1-L2`
  );
  if (link === undefined) throw new Error("the link at an uppercase commit reads as no line link");
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  setSystemTime(start + AN_HOUR_MS);
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(1);
});

test("a range asks for its first and last line, and a single line for that line alone", async () => {
  setGitHubSnippetReader("asked-lines-reader");
  const route = routeAnswering({ snippet: NOTES_LINES }, { snippet: NOTES_LINES });
  const range = notesAtACommit();

  await drawnFor(range);
  await drawnFor({ ...range, to: range.from });

  const line = { blob: `${COMMIT}/notes.txt`, from: 1, repo: "acme/widgets" };
  expect(route.mock.calls).toEqual([[{ ...line, to: 2 }], [line]]);
});

test("a server that has no such route leaves the link alone, and the next drawing asks again", async () => {
  setGitHubSnippetReader("earlier-server-reader");
  const route = routeAnswering()
    .mockRejectedValueOnce(new ApiError(404, { code: "NO_ROUTE", error: "no such route" }))
    .mockResolvedValueOnce({
      snippet: NOTES_LINES,
      metadata: { repositoryId: "3130", deadline: Date.now() + 86_400_000 },
    });
  const link = notesAtACommit();

  expect(await drawnFor(link)).toBeNull();
  expect(await drawnFor(link)).toEqual(NOTES_LINES);
  expect(route).toHaveBeenCalledTimes(2);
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
    expect(await drawnFor(link), "the link mounted once both reads answered").toEqual(NOTES_LINES);
    expect(route).toHaveBeenCalledTimes(2);
  } finally {
    cancelBefore();
    cancelAfter();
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

test.each([
  ["theories/Lists.v", "coq"],
  ["web/Row.tsx", "javascript"],
  ["include/list.hpp", "cpp"],
  ["Makefile", undefined],
])("a snippet of %s is a block of %s", (path, language) => {
  const link = parseGitHubLineLink(RANGE);
  if (link === undefined) throw new Error("the range link reads as no line link");
  const figure = gitHubSnippetFigure(link, RANGE, { commit: COMMIT, lines: ["x"], path }, document);
  const code = figure.querySelector<HTMLElement>("pre > code");
  expect([code?.parentElement?.dataset.language, code?.dataset.language]).toEqual([
    language,
    language,
  ]);
});
