/** These rows read the snippet a GitHub line link draws, through the real server's snippet route,
 * its access read and its cache, the GitHub App client against the fake GitHub, the document room
 * and the agent stream. A stub cannot prove what the route answers each reader or asks GitHub.
 * @stack real the snippet route's access read and its GitHub reads, counted at the fake GitHub, on
 * a comment, an ask, a message, a document and an agent's live turn */
import { createHash, randomBytes } from "node:crypto";

import type { Browser, Page } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  publishAgentStreamFrame,
  putProjectDefaultRepository,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { fakeGithubSnippetReads, seedFakeGithub } from "./fake-github-helpers";
import { frontLiveView } from "./live-views";
import { sql } from "./psql";
import {
  conversationTurn,
  expandedComment,
  referenceSession,
  SESSION_ID,
} from "./reference-surfaces";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const REPO = "acme/widgets";
const PATH = "src/main.go";
const OTHER_PATH = "src/other.go";
/** The commit the fake GitHub's branches name: it derives it from the repository's architecture
 *  files, and this repository holds none (`commitFor` in `fake-github.ts`). */
const BRANCH_HEAD = createHash("sha1").update("{}").digest("hex");

/** A Go file of `count` numbered lines, so the lines a snippet draws say which they are. */
function goFile(count: number): string {
  return Array.from({ length: count }, (_, at) => goLine(at + 1)).join("\n");
}

function goLine(line: number): string {
  return `var line${line} = "line ${line}"`;
}

/** Seeds the two projects every row reads through: SNIP, public, where the records are written,
 *  which bob and alice both see and which names no repository; and VAULT, alice's and private,
 *  whose default repository is REPO, which bob does not see. The fake GitHub holds REPO with the
 *  branches main and feature/snippets at BRANCH_HEAD, the commit `pinned`, and `files`. Each row
 *  names a commit of its own, since the server keeps each file it read by commit for its life. */
async function seedSnippets(pinned: string, files: Record<string, string>): Promise<void> {
  await seedFakeGithub({
    [REPO]: {
      branches: ["main", "feature/snippets"],
      commits: [pinned],
      contents: "read",
      installation_id: 4764,
      source_files: files,
    },
  });
  await createProject({ key: "SNIP", name: "Snippets" });
  await createProject({ key: "VAULT", name: "Vault" });
  await putProjectDefaultRepository("VAULT", REPO);
  await sql("update projects set visibility = 'private' where key = 'VAULT'");
}

/** The links each surface's text holds, each alone in its paragraph but `sentence`. */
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

/** The snippet figure whose header links to `href`. */
function snippet(scope: Locator, href: string): Locator {
  return scope.locator("figure[data-github-snippet]").filter({
    has: scope.page().locator(`figcaption a[href="${href}"]`),
  });
}

/** Holds each snippet of `scope` to what alice reads: the four standalone links drawn as their
 *  lines, highlighted, under a header naming the repository, the path, the lines and the commit
 *  that links to GitHub; the range past the end and the link inside a sentence drawn as links. */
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
  }
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(drawn.length);
  // The range past the end and the link inside a sentence stay links, with no error beside them.
  await expect(scope.locator(`a[href="${links.past}"]`)).toHaveCount(1);
  await expect(snippet(scope, links.past)).toHaveCount(0);
  await expect(scope.locator("p", { hasText: "inside a sentence" }).locator("a")).toHaveAttribute(
    "href",
    links.sentence
  );
  await expect(snippet(scope, links.sentence)).toHaveCount(0);
  await expect(scope.getByRole("alert")).toHaveCount(0);
}

/** Every answer the snippet route gives `page` from now on, by the `blob` it was asked for. */
function snippetAnswers(page: Page): Map<string, unknown> {
  const answers = new Map<string, unknown>();
  page.on("response", async (response) => {
    const url = new URL(response.url());
    if (!/\/api\/v[12]\/repositories\/[^/]+\/[^/]+\/snippet$/.test(url.pathname)) return;
    answers.set(url.searchParams.get("blob") ?? "", await response.json());
  });
  return answers;
}

type Surface = "comment" | "ask" | "message" | "document" | "agent";

/** The issue whose records hold the text, and the ids of its comment, ask and message. */
interface Written {
  readonly issue: string;
  readonly comment: string;
  readonly ask: string;
  readonly message: string;
}

/** Writes `text` on each surface: the spec of an issue of SNIP, a comment, an ask and a message
 *  on it, and a turn of the reference session's live view. */
async function writeEverywhere(text: string): Promise<Written> {
  await setLiveSessions([referenceSession]);
  const issue = await createIssue({ project: "SNIP", spec: text, title: "Snippets" });
  const written = {
    ask: (await createAsk(issue.key, { question: text })).id,
    comment: (await createComment(issue.key, { body: text })).id,
    issue: issue.key,
    message: (await createMessage(issue.key, { body: text })).id,
  };
  await publishAgentStreamFrame(
    SESSION_ID,
    {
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
    "replay"
  );
  return written;
}

/** Opens `surface` of `written` in `page`, answering the scope its text draws in. */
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

/** Opens `surface` as bob and holds it to his reading: each standalone link's answer arrives and
 *  holds no snippet and no line, and each link stays a link, with no figure. */
async function checkPlainForBob(
  browser: Browser,
  surface: Surface,
  written: Written,
  pinned: string
): Promise<void> {
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    const answers = snippetAnswers(page);
    const scope = await openSurface(page, surface, written);
    const links = linksAt(pinned);
    const asked = [links.branch, links.slash, links.commit, links.one, links.past].map(
      (href) => new URL(href).pathname.split("/blob/")[1] ?? ""
    );
    await expect
      .poll(() => asked.filter((blob) => answers.has(blob)).length, "bob's snippet answers")
      .toBe(asked.length);
    for (const blob of asked) {
      expect(answers.get(blob), `bob's answer for ${blob}`).toEqual({ snippet: null });
    }
    for (const href of Object.values(links)) {
      await expect(scope.locator(`a[href="${href}"]`).first()).toBeVisible();
    }
    await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(0);
  } finally {
    await bob.close();
  }
}

for (const surface of ["comment", "ask", "message", "document", "agent"] as const) {
  // SLOW(>=2s): opens one surface as two readers and reads four highlighted snippets.
  test(`a GitHub line link draws its lines in a ${surface} for a reader of a project that names its repository, and a link for another reader`, async ({
    browser,
    page,
  }) => {
    const pinned = randomBytes(20).toString("hex");
    await seedSnippets(pinned, { [PATH]: goFile(30) });
    const written = await writeEverywhere(textAt(pinned));
    // alice sees VAULT, which names the repository.
    await checkDrawn(await openSurface(page, surface, written), pinned);
    // bob sees SNIP and not VAULT.
    await checkPlainForBob(browser, surface, written, pinned);
  });
}

// SLOW(>=2s): draws twenty snippets, then draws them again after a reload.
test("a page of twenty line links at a commit reads each of its two files from GitHub once, and a second draw reads none", async ({
  page,
}) => {
  const pinned = randomBytes(20).toString("hex");
  await seedSnippets(pinned, { [OTHER_PATH]: goFile(30), [PATH]: goFile(30) });
  const hrefs = Array.from({ length: 20 }, (_, at) => {
    const path = at % 2 === 0 ? PATH : OTHER_PATH;
    const first = 1 + Math.floor(at / 2);
    return `https://github.com/${REPO}/blob/${pinned}/${path}#L${first}-L${first + 5}`;
  });
  const issue = await createIssue({ project: "SNIP", title: "Twenty snippets" });
  const comment = await createComment(issue.key, { body: hrefs.join("\n\n") });
  const once = {
    contents: { [REPO]: { [`${pinned}:${OTHER_PATH}`]: 1, [`${pinned}:${PATH}`]: 1 } },
    refs: {},
  };

  await page.goto(`/issues/${issue.key}/conversation`);
  let scope = await expandedComment(page, comment.id);
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(20);
  expect(await fakeGithubSnippetReads()).toMatchObject(once);
  expect(Object.keys((await fakeGithubSnippetReads()).contents[REPO] ?? {})).toHaveLength(2);

  await page.reload();
  scope = await expandedComment(page, comment.id);
  await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(20);
  expect(await fakeGithubSnippetReads()).toEqual(
    expect.objectContaining({ contents: once.contents, refs: {} })
  );
});
