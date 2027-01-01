/** @stack real the snippet route's access read and its GitHub reads, counted at the fake GitHub, on
 * a comment, an ask, a message, a document and an agent's live turn, for readers whose project,
 * linked GitHub account and machine credential decide what the route answers them */
import { createHash, randomBytes } from "node:crypto";

import type { Browser, BrowserContext, Page } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
  putProjectDefaultRepository,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { fakeGithubSnippetReads, holdFakeGithub, seedFakeGithub } from "./fake-github-helpers";
import { githubUsers, linkThroughSettings, readSnippet, seedGithubLinking } from "./github-account";
import {
  blobOf,
  bothLines,
  drawLinks,
  linesOf,
  previewCounter,
  projectNaming,
  queryKey,
  readerBrowser,
  readThroughBoth,
  resetProxyRequests,
  type Source,
  seedSources,
  snippetAnswers,
  snippetAnswersHandled,
  snippetUpstreams,
  tenToTwelve,
  watchSnippetAnswers,
  withReads,
} from "./github-snippet-sources";
import { dispatchProcesses, pinnedTo } from "./harness-processes";
import { frontLiveView } from "./live-views";
import { sql } from "./psql";
import {
  conversationTurn,
  expandedComment,
  referenceSession,
  SESSION_ID,
} from "./reference-surfaces";
import { answerAgentStream } from "./stack-bus";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";
import { dispatchOrigin, verifiedPeople } from "./verified-identity";

const REPO = "acme/widgets";
const PATH = "src/main.go";
const BRANCH_HEAD = createHash("sha1").update("{}").digest("hex");

function goFile(count: number): string {
  return Array.from({ length: count }, (_, at) => goLine(at + 1)).join("\n");
}

function goLine(line: number): string {
  return `var line${line} = "line ${line}"`;
}

async function seedSnippets(pinned: string, files: Record<string, string>): Promise<void> {
  await seedFakeGithub({
    [REPO]: {
      branches: ["main", "feature/snippets"],
      commits: [pinned],
      contents: "read",
      installation_id: 4764,
      source_files: files,
      visibility: "PUBLIC",
    },
  });
  await createProject({ key: "SNIP", name: "Snippets" });
  await createProject({ key: "VAULT", name: "Vault" });
  await putProjectDefaultRepository("VAULT", REPO);
  await sql("update projects set visibility = 'private' where key = 'VAULT'");
}

function linksAt(pinned: string) {
  const base = `https://github.com/${REPO}/blob`;
  return {
    branch: `${base}/main/${PATH}#L10-L20`,
    commit: `${base}/${pinned}/${PATH}#L10-L20`,
    one: `${base}/${pinned}/${PATH}#L15`,
    past: `${base}/${pinned}/${PATH}#L25-L40`,
    sentence: `${base}/${pinned}/${PATH}#L1-L2`,
    slash: `${base}/feature/snippets/${PATH}#L10-L20`,
  };
}

function textAt(pinned: string): string {
  const links = linksAt(pinned);
  return [
    "Snippets of the parser.",
    links.branch,
    links.slash,
    links.commit,
    links.one,
    links.past,
    `The parser starts at ${links.sentence} inside a sentence.`,
  ].join("\n\n");
}

function snippet(scope: Locator, href: string): Locator {
  return scope.locator("figure[data-github-snippet]").filter({
    has: scope.page().locator(`figcaption a[href="${href}"]`),
  });
}

async function checkDrawn(scope: Locator, pinned: string): Promise<void> {
  const links = linksAt(pinned);
  const drawn = [
    { commit: BRANCH_HEAD, from: 10, href: links.branch, lines: "Lines 10 to 20", to: 20 },
    { commit: BRANCH_HEAD, from: 10, href: links.slash, lines: "Lines 10 to 20", to: 20 },
    { commit: pinned, from: 10, href: links.commit, lines: "Lines 10 to 20", to: 20 },
    { commit: pinned, from: 15, href: links.one, lines: "Line 15", to: 15 },
  ];
  for (const { commit, from, href, lines, to } of drawn) {
    const figure = snippet(scope, href);
    await expect(figure).toHaveCount(1);
    const header = figure.locator("figcaption a");
    await expect(header).toHaveAttribute("target", "_blank");
    await expect(header.locator('[data-snippet-part="file"]')).toHaveText(`${REPO}/${PATH}`);
    await expect(header.locator('[data-snippet-part="lines"]')).toHaveText(lines);
    const named = header.locator('[data-snippet-part="commit"]');
    await expect(named).toHaveText(commit.slice(0, 7));
    await expect(named).toHaveAttribute("title", commit);
    const code = figure.locator('pre[data-language="go"] > code');
    const want = Array.from({ length: to - from + 1 }, (_, at) => goLine(from + at)).join("\n");
    await expect(code).toHaveText(want);
    await expect
      .poll(
        () =>
          code
            .locator(".proof-code-token")
            .evaluateAll(
              (spans) => new Set(spans.map((span) => getComputedStyle(span).color)).size
            ),
        `the colours of ${href}`
      )
      .toBeGreaterThan(1);
    await expect(figure.locator("pre")).toHaveCSS("border-radius", "0px");
  }
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(drawn.length);
  await snippetAnswersHandled(scope.page());
  await expect(scope.locator(`a[href="${links.past}"]`)).toHaveCount(1);
  await expect(snippet(scope, links.past)).toHaveCount(0);
  await expect(scope.locator("p", { hasText: "inside a sentence" }).locator("a")).toHaveAttribute(
    "href",
    links.sentence
  );
  await expect(snippet(scope, links.sentence)).toHaveCount(0);
  await expect(scope.getByRole("alert")).toHaveCount(0);
}

function linkKey(href: string): string {
  const url = new URL(href);
  const [, from = "", to = ""] = /^#L(\d+)(?:-L(\d+))?$/.exec(url.hash) ?? [];
  return queryKey(decodeURIComponent(url.pathname.split("/blob/")[1] ?? ""), from, to);
}

let stopAgentStream: (() => Promise<void>) | undefined;

type Surface = "comment" | "ask" | "message" | "document" | "agent";

interface Written {
  readonly issue: string;
  readonly comment: string;
  readonly ask: string;
  readonly message: string;
}

async function showSessionBesideAPrivateProject(sessionID: string, project: string): Promise<void> {
  await sql("insert into session_projects_filled default values on conflict do nothing");
  await sql(
    `insert into session_projects (session_id, project_key) values ('${sessionID}', '${project}')`
  );
  await sql(`insert into session_owners (session_id, login) values ('${sessionID}', 'carol')`);
}

async function writeEverywhere(text: string, project = "SNIP"): Promise<Written> {
  await setLiveSessions([referenceSession]);
  await showSessionBesideAPrivateProject(SESSION_ID, project);
  const issue = await createIssue({ project, spec: text, title: "Snippets" });
  const written = {
    ask: (await createAsk(issue.key, { question: text })).id,
    comment: (await createComment(issue.key, { body: text })).id,
    issue: issue.key,
    message: (await createMessage(issue.key, { body: text })).id,
  };
  await stopAgentStream?.();
  stopAgentStream = await answerAgentStream(SESSION_ID, {
    history: {},
    replay: {
      frames: [
        {
          kind: "message",
          message: {
            at: 1000,
            id: "snippet-turn",
            parts: [{ text, type: "text" }],
            role: "assistant",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: SESSION_ID,
      v: 1,
    },
  });
  return written;
}

async function openSurface(page: Page, surface: Surface, written: Written): Promise<Locator> {
  if (surface === "document") {
    await openSpec(page, written.issue, "inside a sentence");
    return documentEditor(page);
  }
  if (surface === "agent") {
    await page.goto(`/agents/${SESSION_ID}/live`);
    return frontLiveView(page);
  }
  if (surface === "ask") {
    await page.goto(`/issues/${written.issue}/asks/${written.ask}`);
    return page.getByTestId("main-content").getByTestId(`ask-${written.ask}`);
  }
  await page.goto(`/issues/${written.issue}/conversation`);
  return surface === "comment"
    ? expandedComment(page, written.comment)
    : conversationTurn(page, "message", written.message);
}

async function checkPlainForBob(
  browser: Browser,
  surface: Surface,
  written: Written,
  pinned: string
): Promise<void> {
  const bob = await asUser(browser, "bob");
  await watchSnippetAnswers(bob);
  try {
    const page = await bob.newPage();
    const answers = await snippetAnswers(page);
    const scope = await openSurface(page, surface, written);
    const links = linksAt(pinned);
    const asked = [links.branch, links.slash, links.commit, links.one, links.past].map(linkKey);
    expect(new Set(asked).size, "each standalone link sends a query of its own").toBe(asked.length);
    await expect
      .poll(
        () => asked.filter((key) => answers.some((answer) => answer.key === key)).length,
        "bob's snippet answers, one for each query"
      )
      .toBe(asked.length);
    await snippetAnswersHandled(page);
    for (const key of asked) {
      for (const answer of answers.filter((each) => each.key === key)) {
        expect(answer.body, `bob's answer for ${key}`).toEqual({ snippet: null });
      }
    }
    for (const href of Object.values(links)) {
      await expect(scope.locator(`a[href="${href}"]`).first()).toBeVisible();
    }
    await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(0);
    expect(new Set(answers.map((answer) => answer.key)), "the queries bob's page sent").toEqual(
      new Set(asked)
    );
    expect(
      answers.filter((answer) => JSON.stringify(answer.body) !== JSON.stringify({ snippet: null })),
      "every answer bob's page read, a late one among them"
    ).toEqual([]);
  } finally {
    await bob.close();
  }
}

test.beforeEach(async ({ page }) => {
  await watchSnippetAnswers(page.context());
});

test.afterEach(async () => {
  await stopAgentStream?.();
  stopAgentStream = undefined;
});

for (const surface of ["comment", "ask", "message", "document", "agent"] as const) {
  // SLOW(>=2s): opens one surface as two readers and reads four highlighted snippets.
  test(`a GitHub line link draws its lines in a ${surface} for a reader of a project that names its repository, and a link for another reader`, async ({
    browser,
    page,
  }) => {
    const pinned = randomBytes(20).toString("hex");
    await seedSnippets(pinned, { [PATH]: goFile(30) });
    const written = await writeEverywhere(textAt(pinned));
    await checkDrawn(await openSurface(page, surface, written), pinned);
    await checkPlainForBob(browser, surface, written, pinned);
  });
}

async function seedTwoFiles(pinned: string): Promise<readonly [string, string]> {
  const suffix = randomBytes(4).toString("hex");
  const paths = [`src/twenty-${suffix}.go`, `src/other-${suffix}.go`] as const;
  await seedSnippets(pinned, { [paths[0]]: goFile(30), [paths[1]]: goFile(30) });
  return paths;
}

async function twentyLinks(
  paths: readonly [string, string],
  refOf: (index: number) => string
): Promise<{ issue: string; comment: string }> {
  const hrefs = Array.from({ length: 20 }, (_, index) => {
    const first = 1 + Math.floor(index / 2);
    return `https://github.com/${REPO}/blob/${refOf(index)}/${paths[index % 2]}#L${first}-L${first + 5}`;
  });
  const issue = await createIssue({ force: true, project: "SNIP", title: "Twenty snippets" });
  const comment = await createComment(issue.key, { body: hrefs.join("\n\n") });
  return { comment: comment.id, issue: issue.key };
}

async function drawTwenty(page: Page, written: { issue: string; comment: string }): Promise<void> {
  await page.goto(`/issues/${written.issue}/conversation`);
  const scope = await expandedComment(page, written.comment);
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(20);
}

// SLOW(>=2s): draws twenty snippets, then draws them again after a reload.
test("a page of twenty line links at a commit reads each of its two files from GitHub once, and a second draw reads none", async ({
  page,
}) => {
  const pinned = randomBytes(20).toString("hex");
  const paths = await seedTwoFiles(pinned);
  const written = await twentyLinks(paths, () => pinned);
  const once = { [REPO]: Object.fromEntries(paths.map((path) => [`${pinned}/${path}`, 1])) };

  await drawTwenty(page, written);
  expect(await fakeGithubSnippetReads()).toEqual(once);
  await page.reload();
  const again = await expandedComment(page, written.comment);
  await expect(again.locator("figure[data-github-snippet]")).toHaveCount(20);
  expect(await fakeGithubSnippetReads()).toEqual(once);
});

// SLOW(>=2s): draws twenty snippets at a branch, then twenty at the commit it resolved to.
test("a page of twenty line links at a branch reads each of its two files from GitHub once, and the same files at the branch's commit read none", async ({
  page,
}) => {
  const pinned = randomBytes(20).toString("hex");
  const paths = await seedTwoFiles(pinned);
  const once = { [REPO]: Object.fromEntries(paths.map((path) => [`main/${path}`, 1])) };

  await drawTwenty(page, await twentyLinks(paths, () => "main"));
  expect(await fakeGithubSnippetReads()).toEqual(once);
  await drawTwenty(page, await twentyLinks(paths, () => BRANCH_HEAD));
  expect(await fakeGithubSnippetReads()).toEqual(once);
});

// SLOW(>=2s): draws twenty snippets, half at a branch and half at its commit, all cold.
test("a cold page of twenty line links to two files, half at a branch and half at its commit, reads GitHub at most once for each file and ref", async ({
  page,
}) => {
  const pinned = randomBytes(20).toString("hex");
  const paths = await seedTwoFiles(pinned);
  await drawTwenty(
    page,
    await twentyLinks(paths, (index) => (Math.floor(index / 2) % 2 === 0 ? "main" : BRANCH_HEAD))
  );
  const reads = (await fakeGithubSnippetReads())[REPO] ?? {};
  const blobs = paths.flatMap((path) => [`main/${path}`, `${BRANCH_HEAD}/${path}`]);
  expect(Object.keys(reads).every((blob) => blobs.includes(blob))).toBe(true);
  expect(Object.values(reads).every((count) => count === 1)).toBe(true);
  expect(Object.values(reads).reduce((sum, count) => sum + count, 0)).toBeLessThanOrEqual(4);
});

function linkTo(
  source: Source,
  ref: string = source.commit,
  range = "L10-L12",
  path: string = source.paths[0]
): string {
  return `https://github.com/${source.repo}/blob/${ref}/${path}#${range}`;
}

async function talkProject(): Promise<string> {
  await createProject({ key: "TALK", name: "Talk" });
  return "TALK";
}

async function expectReads(
  context: BrowserContext,
  source: Source,
  version: 1 | 2,
  want: "lines" | "none",
  who: string
): Promise<void> {
  const wanted = want === "lines" ? tenToTwelve : null;
  expect(await bothLines(context, source, version), `${who}, /api/v${version}`).toEqual([
    wanted,
    wanted,
  ]);
}

// SLOW(>=2s): draws a branch and a commit link, opens each header, reads both API versions.
test("header and source link at a branch and commit", async ({ page }) => {
  const [first, second] = await seedSources([
    { label: "header-v1", visibility: "PUBLIC" },
    { label: "header-v2", visibility: "PUBLIC" },
  ]);
  if (first === undefined || second === undefined) throw new Error("two sources");
  const project = await projectNaming(first.repo, "alice");
  await projectNaming(second.repo, "alice");
  await page
    .context()
    .route("https://github.com/**", (route) =>
      route.fulfill({ body: "GitHub", contentType: "text/plain", status: 200 })
    );
  const atBranch = linkTo(first, "main", "L10-L20");
  const atCommit = linkTo(first, first.commit, "L10-L20");
  const { scope } = await drawLinks(page, project, [atBranch, atCommit]);
  for (const { href, named } of [
    { href: atBranch, named: first.branchHead },
    { href: atCommit, named: first.commit },
  ]) {
    const figure = snippet(scope, href);
    await expect(figure).toHaveCount(1);
    const header = figure.locator("figcaption a");
    await expect(header).toHaveAttribute("target", "_blank");
    await expect(header.locator('[data-snippet-part="file"]')).toHaveText(
      `${first.repo}/${first.paths[0]}`
    );
    await expect(header.locator('[data-snippet-part="lines"]')).toHaveText("Lines 10 to 20");
    const commit = header.locator('[data-snippet-part="commit"]');
    await expect(commit).toHaveText(named.slice(0, 7));
    await expect(commit).toHaveAttribute("title", named);
    const code = figure.locator('pre[data-language="go"] > code');
    await expect(code).toHaveText(linesOf(10, 20).join("\n"));
    await expect
      .poll(
        () =>
          code
            .locator(".proof-code-token")
            .evaluateAll(
              (spans) => new Set(spans.map((span) => getComputedStyle(span).color)).size
            ),
        `the colours of ${href}`
      )
      .toBeGreaterThan(1);
    const opened = page.waitForEvent("popup");
    await header.click();
    const destination = await opened;
    expect(destination.url(), "the page the header opens").toBe(href);
    await destination.close();
  }
  for (const [source, version] of [
    [first, 1],
    [second, 2],
  ] as const) {
    for (const [ref, named] of [
      ["main", source.branchHead],
      [source.commit, source.commit],
    ] as const) {
      for (const read of await readThroughBoth(
        page.context(),
        source.repo,
        { blob: blobOf(ref, source.paths[0]), from: 10, to: 20 },
        version
      )) {
        expect(read.lines, `lines at ${ref} through /api/v${version}`).toEqual(linesOf(10, 20));
        expect(read.commit, `the commit ${ref} read at through /api/v${version}`).toBe(named);
      }
    }
  }
});

// SLOW(>=2s): draws a one-line link beside a link inside a sentence.
test("one line and inline sentence", async ({ page }) => {
  const [source] = await seedSources([{ label: "one-line", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  const project = await projectNaming(source.repo, "alice");
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const one = linkTo(source, source.commit, "L15");
  const inline = linkTo(source, source.commit, "L1-L2");
  const { scope } = await drawLinks(
    page,
    project,
    [one, `The parser starts at ${inline} inside a sentence.`],
    1
  );
  const figure = snippet(scope, one);
  await expect(figure.locator('figcaption a [data-snippet-part="lines"]')).toHaveText("Line 15");
  await expect(figure.locator('pre[data-language="go"] > code')).toHaveText(goLine(15));
  const sentence = scope.locator("p", { hasText: "inside a sentence" });
  await expect(sentence.locator("a")).toHaveAttribute("href", inline);
  await expect(sentence).toContainText("The parser starts at");
  await snippetAnswersHandled(page);
  await expect(snippet(scope, inline)).toHaveCount(0);
  await expect(scope.getByRole("alert")).toHaveCount(0);
  for (const version of [1, 2] as const) {
    for (const read of await readThroughBoth(
      page.context(),
      source.repo,
      { blob: blobOf(source.commit, source.paths[0]), from: 15 },
      version
    )) {
      expect(read.lines, `the one line through /api/v${version}`).toEqual([goLine(15)]);
    }
  }
  expect(errors, "errors the page raised").toEqual([]);
});

// SLOW(>=2s): signs in and draws one link's lines through both servers.
test("a link alone in the first paragraph of a task item keeps its whole checkbox in the header", async ({
  page,
}) => {
  const [source] = await seedSources([{ label: "task-item", visibility: "PUBLIC" }]);
  if (source === undefined) throw new Error("one source seeded");
  const project = await projectNaming(source.repo, "alice");
  const item = `- [x] ${linkTo(source)}\n\n  A second paragraph.`;
  const { scope } = await drawLinks(page, project, [item], 1);
  const header = scope.locator("figure[data-github-snippet] > figcaption");
  const box = header.getByRole("checkbox");
  await expect(box).toBeChecked();
  const [boxAt, headerAt] = [await box.boundingBox(), await header.boundingBox()];
  if (boxAt === null || headerAt === null) throw new Error("the preview has no place on the page");
  expect(boxAt.x - headerAt.x, "from the header's edge to its checkbox").toBeCloseTo(12, 0);
});

// SLOW(>=2s): reads two PUBLIC sources as alice, whose project names them, and as bob.
test("public project filter", async ({ page }) => {
  const [first, second] = await seedSources([
    { label: "filter-v1", visibility: "PUBLIC" },
    { label: "filter-v2", visibility: "PUBLIC" },
  ]);
  if (first === undefined || second === undefined) throw new Error("two sources");
  await projectNaming(first.repo, "alice");
  await projectNaming(second.repo, "alice");
  const talk = await talkProject();
  const bob = await readerBrowser(page, verifiedPeople.bob);
  await watchSnippetAnswers(bob);
  try {
    for (const [source, version] of [
      [first, 1],
      [second, 2],
    ] as const) {
      await expectReads(
        page.context(),
        source,
        version,
        "lines",
        "alice, whose project names the repository"
      );
      await expectReads(bob, source, version, "none", "bob, who sees no project naming it");
    }
    const href = linkTo(first);
    const written = await drawLinks(page, talk, [href]);
    await expect(written.scope.locator("figure[data-github-snippet] pre code")).toHaveText(
      tenToTwelve.join("\n")
    );
    const opened = await bob.newPage();
    const answers = await snippetAnswers(opened, first.repo);
    await opened.goto(`${dispatchOrigin()}/issues/${written.issue}/conversation`);
    const scope = await expandedComment(opened, written.comment);
    await expect.poll(() => answers.length, "bob's snippet answers").toBeGreaterThan(0);
    await snippetAnswersHandled(opened);
    expect(
      answers.map((answer) => answer.body),
      "every answer bob's page read"
    ).toEqual(answers.map(() => ({ snippet: null })));
    await expect(scope.locator(`a[href="${href}"]`)).toBeVisible();
    await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): links alice and bob to two GitHub users and opens five surfaces as each.
test("private and internal reader authority", async ({ page }) => {
  const sources = await seedSources([
    { label: "private-v1", visibility: "PRIVATE" },
    { label: "private-v2", visibility: "PRIVATE" },
    { label: "internal-v1", visibility: "INTERNAL" },
    { label: "internal-v2", visibility: "INTERNAL" },
  ]);
  const [privateV1, privateV2, internalV1, internalV2] = sources;
  if (
    privateV1 === undefined ||
    privateV2 === undefined ||
    internalV1 === undefined ||
    internalV2 === undefined
  ) {
    throw new Error("four sources");
  }
  for (const source of sources) await projectNaming(source.repo, "everyone");
  const talk = await talkProject();
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
    withReads(githubUsers.bob, []),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  const bob = await readerBrowser(page, verifiedPeople.bob, githubUsers.bob);
  await watchSnippetAnswers(bob);
  try {
    for (const [source, version] of [
      [privateV1, 1],
      [privateV2, 2],
      [internalV1, 1],
      [internalV2, 2],
    ] as const) {
      await expectReads(page.context(), source, version, "lines", "alice, whom GitHub permits");
      await expectReads(bob, source, version, "none", "bob, whom GitHub denies");
    }
    const href = linkTo(privateV1);
    const internalHref = linkTo(internalV1);
    const sentence = linkTo(privateV1, privateV1.commit, "L1-L2");
    const written = await writeEverywhere(
      [href, internalHref, `The vault opens at ${sentence} inside a sentence.`].join("\n\n"),
      talk
    );
    for (const surface of ["comment", "ask", "message", "document", "agent"] as const) {
      const aliceScope = await openSurface(page, surface, written);
      const drawn = snippet(aliceScope, href);
      await expect(drawn, `alice's ${surface}`).toHaveCount(1);
      await expect(drawn.locator("pre code")).toHaveText(tenToTwelve.join("\n"));
      const drawnInternal = snippet(aliceScope, internalHref);
      await expect(drawnInternal, `alice's ${surface}, INTERNAL`).toHaveCount(1);
      await expect(drawnInternal.locator("pre code")).toHaveText(tenToTwelve.join("\n"));
      await snippetAnswersHandled(page);
      await expect(snippet(aliceScope, sentence)).toHaveCount(0);
      const bobPage = await bob.newPage();
      const answers = await snippetAnswers(bobPage);
      const bobScope = await openSurface(bobPage, surface, written);
      await expect(bobScope.locator(`a[href="${href}"]`).first(), `bob's ${surface}`).toBeVisible();
      await expect(
        bobScope.locator(`a[href="${internalHref}"]`).first(),
        `bob's ${surface}, INTERNAL`
      ).toBeVisible();
      const asked = [href, internalHref].map(linkKey);
      await expect
        .poll(
          () => asked.filter((key) => answers.some((answer) => answer.key === key)).length,
          `bob's ${surface} snippet answers, one for each PRIVATE and INTERNAL query`
        )
        .toBe(asked.length);
      await snippetAnswersHandled(bobPage);
      for (const key of asked) {
        for (const answer of answers.filter((each) => each.key === key)) {
          expect(answer.body, `bob's ${surface} answer for ${key}`).toEqual({ snippet: null });
        }
      }
      await test.info().attach(`bob-${surface}-snippet-answers`, {
        body: JSON.stringify(answers.filter((answer) => asked.includes(answer.key))),
        contentType: "application/json",
      });
      await expect(bobScope.locator("figure[data-github-snippet]"), `bob's ${surface}`).toHaveCount(
        0
      );
      expect(
        answers.filter(
          (answer) => JSON.stringify(answer.body) !== JSON.stringify({ snippet: null })
        ),
        `every answer bob's ${surface} read`
      ).toEqual([]);
      await bobPage.close();
    }
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): bob points his own project, issue, link and a pull request at PRIVATE and INTERNAL sources through both versions.
test("metadata edits cannot grant private source", async ({ page }) => {
  const specs = [
    { label: "metadata-private-v1", visibility: "PRIVATE" as const },
    { label: "metadata-private-v2", visibility: "PRIVATE" as const },
    { label: "metadata-internal-v1", visibility: "INTERNAL" as const },
    { label: "metadata-internal-v2", visibility: "INTERNAL" as const },
  ];
  const sources = await seedSources(specs);
  for (const source of sources) await projectNaming(source.repo, "alice");
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
    withReads(githubUsers.bob, []),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  const bob = await readerBrowser(page, verifiedPeople.bob, githubUsers.bob);
  try {
    await createProject({ key: "BOBS", name: "Bob's" }, { login: "bob" });
    const issue = await createIssue({ project: "BOBS", title: "Bob's work" }, { login: "bob" });
    for (const [index, source] of sources.entries()) {
      const version = index % 2 === 0 ? 1 : 2;
      const visibility = specs[index]?.visibility ?? "PRIVATE";
      await expectReads(page.context(), source, version, "lines", "alice, whom GitHub permits");
      await expectReads(bob, source, version, "none", `bob before his edits (${visibility})`);
      await putProjectDefaultRepository("BOBS", source.repo, { login: "bob" });
      await patchIssue(issue.key, { repo: source.repo }, { login: "bob" });
      await patchIssue(issue.key, { external_links: [{ url: linkTo(source) }] }, { login: "bob" });
      expect(
        (await getIssue(issue.key, { login: "bob" })).external_links?.map((link) => link.url),
        "the link bob wrote on his own issue"
      ).toEqual([linkTo(source)]);
      await sql(
        "insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source, title, url, event_at) " +
          `values ('${source.repo}', ${41 + index}, '${source.commit}', '${issue.key.toLowerCase()}-work', 'open', ` +
          `'${issue.key}', 'branch', 'Bob''s branch', 'https://github.com/${source.repo}/pull/${41 + index}', now())`
      );
      expect(
        await sql(
          `select count(*) from pull_request_heads where repo = '${source.repo}' and issue_key = '${issue.key}' and attribution_source = 'branch'`
        ),
        "the branch-attributed pull request of bob's issue"
      ).toBe("1");
      await expectReads(
        bob,
        source,
        version,
        "none",
        `bob after pointing his metadata at the ${visibility} repository`
      );
    }
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): bob reads after alice warmed a source and while alice's proof is held.
test("warm and in-flight source never grants another reader", async ({ page }) => {
  const sources = await seedSources([
    { label: "warm-v1", visibility: "PRIVATE" },
    { label: "warm-v2", visibility: "PRIVATE" },
    { label: "flight-v1", visibility: "PRIVATE" },
    { label: "flight-v2", visibility: "PRIVATE" },
  ]);
  const [warmV1, warmV2, flightV1, flightV2] = sources;
  if (
    warmV1 === undefined ||
    warmV2 === undefined ||
    flightV1 === undefined ||
    flightV2 === undefined
  ) {
    throw new Error("four sources");
  }
  for (const source of sources) await projectNaming(source.repo, "everyone");
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
    withReads(githubUsers.bob, []),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  const bob = await readerBrowser(page, verifiedPeople.bob, githubUsers.bob);
  try {
    for (const [source, version] of [
      [warmV1, 1],
      [warmV2, 2],
    ] as const) {
      await expectReads(page.context(), source, version, "lines", "alice warming the source");
      const counter = await previewCounter(source.repo);
      await expectReads(bob, source, version, "none", "bob on alice's warm bytes and proof");
      expect(
        (await counter.reads()).filter((read) => read.kind === "proof").map(({ token }) => token),
        "the authority bob's read asked GitHub for"
      ).toEqual([`user:${githubUsers.bob.id}`]);
    }
    for (const [source, version] of [
      [flightV1, 1],
      [flightV2, 2],
    ] as const) {
      const proof = await holdFakeGithub({
        kind: "repository",
        login: githubUsers.alice.login,
        repo: source.repo,
      });
      try {
        const aliceRead = readSnippet(
          page.context(),
          source.repo,
          { blob: blobOf(source.commit, source.paths[0]), from: 10, to: 12 },
          { process: "a", version }
        );
        await expect.poll(() => proof.arrived(), "alice's proof in flight at GitHub").toBe(1);
        await resetProxyRequests();
        const counter = await previewCounter(source.repo);
        let bobAnswered = false;
        const bobReads = bothLines(bob, source, version).finally(() => {
          bobAnswered = true;
        });
        await expect
          .poll(async () => (await snippetUpstreams()).sort(), "bob's reads at both processes")
          .toEqual(["a", "b"]);
        expect(await counter.reads(), "GitHub reads sent while alice's proof is held").toEqual([]);
        expect(bobAnswered, "bob's reads answered while alice's proof is held").toBe(false);
        await proof.release();
        expect(await bobReads, `bob while alice's proof is in flight, /api/v${version}`).toEqual([
          null,
          null,
        ]);
        expect(
          (await counter.reads()).filter((read) => read.kind === "proof").map(({ token }) => token),
          "the authority bob's read asked GitHub for once alice's proof returned"
        ).toEqual([`user:${githubUsers.bob.id}`]);
        expect((await aliceRead).lines, "alice's read once her proof returned").toEqual(
          tenToTwelve
        );
      } finally {
        await proof.release();
      }
    }
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): reads private sources as an unlinked browser and with alice's agent token.
test("unlinked and machine readers receive no private source", async ({ page }) => {
  const sources = await seedSources([
    { label: "machine-v1", visibility: "PRIVATE" },
    { label: "machine-v2", visibility: "PRIVATE" },
  ]);
  for (const source of sources) await projectNaming(source.repo, "everyone");
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  const token = await mintAgentToken("snippet-reader", "alice");
  const unlinked = await readerBrowser(page, verifiedPeople.bob);
  try {
    for (const [index, source] of sources.entries()) {
      const version = index === 0 ? 1 : 2;
      await expectReads(page.context(), source, version, "lines", "alice's linked browser");
      await expectReads(unlinked, source, version, "none", "a browser with no linked account");
      const params = new URLSearchParams({
        blob: blobOf(source.commit, source.paths[0]),
        from: "10",
        to: "12",
      });
      for (const target of dispatchProcesses) {
        const response = await fetch(
          `${dispatchOrigin()}/api/v${version}/repositories/${source.repo}/snippet?${params}`,
          { headers: { Authorization: `Bearer ${token}`, ...pinnedTo(target) } }
        );
        expect(response.status, `alice's agent token on Dispatch ${target.toUpperCase()}`).toBe(
          200
        );
        expect(
          await response.json(),
          `alice's agent token on Dispatch ${target.toUpperCase()}`
        ).toEqual({
          snippet: null,
        });
      }
    }
  } finally {
    await unlinked.close();
  }
});

// SLOW(>=2s): reads two sources whose GitHub answer names no visibility.
test("missing visibility grants nothing", async ({ page }) => {
  const sources = await seedSources([
    { label: "omitted-v1", visibility: "omit" },
    { label: "omitted-v2", visibility: "omit" },
  ]);
  const projects: string[] = [];
  for (const source of sources) projects.push(await projectNaming(source.repo, "alice"));
  await seedGithubLinking([
    withReads(
      githubUsers.alice,
      sources.map((source) => source.repo)
    ),
  ]);
  await linkThroughSettings(page, githubUsers.alice);
  for (const [index, source] of sources.entries()) {
    await expectReads(
      page.context(),
      source,
      index === 0 ? 1 : 2,
      "none",
      "a repository GitHub named no visibility for"
    );
  }
  const first = sources[0];
  if (first === undefined) throw new Error("two sources");
  const answers = await snippetAnswers(page, first.repo);
  const { scope } = await drawLinks(page, projects[0] ?? "", [linkTo(first)], 0);
  await expect.poll(() => answers.length, "the page's snippet answer").toBeGreaterThan(0);
  await snippetAnswersHandled(page);
  await expect(scope.locator(`a[href="${linkTo(first)}"]`)).toBeVisible();
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(0);
});

// SLOW(>=2s): draws a binary, an oversized, a missing and a past-the-end link.
test("unreadable oversized and out-of-range files stay links", async ({ page }) => {
  const [source] = await seedSources([
    {
      binaryFiles: ["assets/logo.png"],
      files: {
        "assets/logo.png": "\u0089PNG",
        "src/huge.go": `${goFile(30)}\n${"x".repeat(600_000)}`,
      },
      label: "unreadable",
      visibility: "PUBLIC",
    },
  ]);
  if (source === undefined) throw new Error("one source seeded");
  const project = await projectNaming(source.repo, "alice");
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const links = [
    {
      from: 1,
      href: linkTo(source, source.commit, "L1-L2", "assets/logo.png"),
      path: "assets/logo.png",
      to: 2,
    },
    {
      from: 10,
      href: linkTo(source, source.commit, "L10-L12", "src/huge.go"),
      path: "src/huge.go",
      to: 12,
    },
    {
      from: 1,
      href: linkTo(source, source.commit, "L1-L2", "src/missing.go"),
      path: "src/missing.go",
      to: 2,
    },
    { from: 25, href: linkTo(source, source.commit, "L25-L40"), path: source.paths[0], to: 40 },
  ];
  const answers = await snippetAnswers(page, source.repo);
  const { scope } = await drawLinks(
    page,
    project,
    links.map((link) => link.href),
    0
  );
  await expect
    .poll(() => answers.length, "the page's snippet answers")
    .toBeGreaterThanOrEqual(links.length);
  await snippetAnswersHandled(page);
  for (const { href } of links) await expect(scope.locator(`a[href="${href}"]`)).toBeVisible();
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
  for (const version of [1, 2] as const) {
    for (const { from, path, to } of links) {
      for (const read of await readThroughBoth(
        page.context(),
        source.repo,
        { blob: blobOf(source.commit, path), from, to },
        version
      )) {
        expect(read.lines, `${path} lines ${from} to ${to} through /api/v${version}`).toBeNull();
      }
    }
  }
  expect(errors, "errors the page raised").toEqual([]);
});

// SLOW(>=2s): reads public and private sources the App is not installed on.
test("public outside installation uses only available public authority", async ({ page }) => {
  const sources = await seedSources([
    { installationMissing: true, label: "outside-v1", visibility: "PUBLIC" },
    { installationMissing: true, label: "outside-v2", visibility: "PUBLIC" },
    { installationMissing: true, label: "outside-cold-v1", visibility: "PUBLIC" },
    { installationMissing: true, label: "outside-cold-v2", visibility: "PUBLIC" },
    { installationMissing: true, label: "outside-private", visibility: "PRIVATE" },
  ]);
  const [publicV1, publicV2, coldV1, coldV2, privateOutside] = sources;
  if (
    publicV1 === undefined ||
    publicV2 === undefined ||
    coldV1 === undefined ||
    coldV2 === undefined ||
    privateOutside === undefined
  ) {
    throw new Error("five sources");
  }
  for (const source of sources) await projectNaming(source.repo, "everyone");
  await seedGithubLinking([withReads(githubUsers.alice, [privateOutside.repo])]);
  await linkThroughSettings(page, githubUsers.alice);
  const unlinked = await readerBrowser(page, verifiedPeople.bob);
  try {
    for (const [source, version] of [
      [publicV1, 1],
      [publicV2, 2],
    ] as const) {
      const counter = await previewCounter(source.repo);
      await expectReads(
        page.context(),
        source,
        version,
        "lines",
        "alice's usable token on a PUBLIC repository"
      );
      const reads = await counter.reads();
      expect(
        reads.length,
        "GitHub reads of the PUBLIC repository outside the installation"
      ).toBeGreaterThan(0);
      expect(
        reads.every((read) => read.token === `user:${githubUsers.alice.id}`),
        `the authority those reads used: ${JSON.stringify(reads)}`
      ).toBe(true);
      const shared = await previewCounter(source.repo);
      await expectReads(
        unlinked,
        source,
        version,
        "lines",
        "an admitted reader on confirmed PUBLIC bytes"
      );
      expect(await shared.reads(), "GitHub reads for the shared PUBLIC answer").toEqual([]);
    }
    for (const [source, version] of [
      [coldV1, 1],
      [coldV2, 2],
    ] as const) {
      const counter = await previewCounter(source.repo);
      await expectReads(
        unlinked,
        source,
        version,
        "none",
        "a browser with no usable credential on a cold repository"
      );
      expect(
        (await counter.reads()).filter((read) => read.outcome === "answered"),
        "GitHub reads answered for the browser with no credential"
      ).toEqual([]);
    }
    for (const version of [1, 2] as const) {
      await expectReads(
        page.context(),
        privateOutside,
        version,
        "none",
        "alice on a PRIVATE repository outside the installation"
      );
    }
  } finally {
    await unlinked.close();
  }
});

// SLOW(>=2s): links alice, makes her stored access token one the server cannot open, and reads public source through both versions.
test("a linked reader whose stored token cannot be opened still reads public source", async ({
  page,
}) => {
  const sources = await seedSources([
    { label: "unopened-v1", visibility: "PUBLIC" },
    { label: "unopened-v2", visibility: "PUBLIC" },
  ]);
  for (const source of sources) await projectNaming(source.repo, "alice");
  await seedGithubLinking([withReads(githubUsers.alice, [])]);
  await linkThroughSettings(page, githubUsers.alice);
  const [first] = sources;
  if (first === undefined) throw new Error("two sources");
  await expectReads(page.context(), first, 1, "lines", "alice, linked, her token readable");
  expect(
    await sql(
      "with replaced as (update github_connections set access_token = 'gh1:' || md5(access_token) where state = 'connected' returning 1) select count(*) from replaced"
    ),
    "alice's connection, its sealed access token replaced"
  ).toBe("1");
  for (const [index, source] of sources.entries()) {
    await expectReads(
      page.context(),
      source,
      index === 0 ? 1 : 2,
      "lines",
      "alice, linked, her stored token unreadable"
    );
  }
});
