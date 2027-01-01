/** @stack real
 *  A reference's mark is the status the server's issue summary and batched names read answer,
 *  and a status or title written after load must reach the open comment, the live editor and the
 *  new issue page's rows through the server's event feed. */

import type { Issue } from "../web/src/api/types";
import { REF_PREVIEW_OPEN_DELAY_MS } from "../web/src/features/refs/ref-preview-timing";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  dashboardOrigin,
  getIssue,
  patchIssue,
  putIssueState,
} from "./api";
import { literal } from "./dashboard-support";
import { documentEditor } from "./editor";
import { nextFrames } from "./frames";
import { inboxRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import {
  expandedComment,
  expectIssueReference,
  expectStatusMark,
  issueReferenceName,
  REFERENCE_AGENT_TITLE,
  RENDERED_BODY,
  referenceAgent,
} from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";
import { asUser } from "./users";

const MARKS = {
  done: { tone: "text-page-passed", words: "Done" },
  in_progress: { tone: "text-page-in-progress", words: "In progress" },
  todo: { tone: "text-page-not-run", words: "Todo" },
} as const;

type Status = keyof typeof MARKS;

const WORDS = "the warm one";

async function issueIn(status: Status, title: string): Promise<Issue> {
  const issue = await createIssue({ project: "CORE", title });
  return patchIssue(issue.key, { status });
}

async function expectTone(reference: Locator, status: Status): Promise<void> {
  await expect(reference.locator("svg[data-status-glyph]")).toHaveClass(
    new RegExp(`(^| )${MARKS[status].tone}( |$)`, "u")
  );
}

async function expectRead(
  reference: Locator,
  issue: Pick<Issue, "key" | "title">,
  status: Status
): Promise<void> {
  await expectIssueReference(reference, { ...issue, status });
  await expectTone(reference, status);
}

async function expectBare(
  scope: Locator,
  issue: Pick<Issue, "key" | "title">,
  status: Status
): Promise<Locator> {
  const reference = scope.getByRole("link", {
    exact: true,
    name: issueReferenceName({ ...issue, status }),
  });
  await expect(reference, `${issue.key} is not named by its key, status and title`).toHaveCount(1);
  await expectRead(reference, issue, status);
  return reference;
}

async function expectRowWordedLink(row: Locator, status: Status): Promise<void> {
  const worded = row.getByRole("link", { exact: true, name: `${MARKS[status].words} ${WORDS}` });
  await expect(worded, "the row's worded link is not named by its status and words").toHaveCount(1);
  await expect(worded.locator("svg[data-status-glyph]")).toHaveCount(1);
  await expect(worded).toHaveText(WORDS);
}

async function markDocument(page: Page): Promise<void> {
  await page.evaluate(() => {
    document.documentElement.dataset.referenceStatus = "loaded once";
  });
}

async function expectNotReloaded(page: Page): Promise<void> {
  await expect(page.locator("html")).toHaveAttribute("data-reference-status", "loaded once");
}

function editorTitle(page: Page, key: string): Locator {
  return documentEditor(page).locator(
    `a.dispatch-reference[data-dispatch-href="dispatch://${key}"]`
  );
}

// SLOW(>=2s): five issues, an ask and two comments seeded, and the Conversation drawn twice over:
test("an issue reference draws the words written until its summary answers, then its status mark and its key, its title in its name, and a worded link its mark and its words", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const done = await issueIn("done", "Ship the cache");
  const moving = await issueIn("in_progress", "Warm the cache");
  const idle = await issueIn("todo", "Drain the queue");
  const host = await createIssue({ project: "CORE", title: "Status host" });
  const question = "Which cache warms first?";
  const ask = await createAsk(
    host.key,
    { options: [{ label: "Hot" }, { label: "Cold" }], question },
    referenceAgent
  );
  const cited = await createComment(
    host.key,
    { body: "The queue drains at noon." },
    referenceAgent
  );
  const missing = "CORE-99";
  const written = {
    address: `dispatch://${moving.key}`,
    ask: `dispatch://${host.key}/ask/${ask.id}`,
    comment: `dispatch://${host.key}/comment/${cited.id}`,
    page: `${dashboardOrigin}/issues/${idle.key}/conversation`,
  };
  const comment = await createComment(
    host.key,
    {
      body: [
        `Bare ${done.key}, address ${written.address}, page ${written.page},`,
        `worded [${WORDS}](${written.address}), ask ${written.ask},`,
        `comment ${written.comment} and missing ${missing}.`,
      ].join(" "),
    },
    referenceAgent
  );

  const held = new Set<string>();
  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  await page.route("**/api/v1/issues/*/summary", async (route) => {
    held.add(new URL(route.request().url()).pathname);
    await released;
    await route.continue();
  });

  await page.goto(`/issues/${host.key}/conversation`);
  const body = (await expandedComment(page, comment.id)).locator(RENDERED_BODY).first();
  await expect
    .poll(() => [...held].sort(), { message: "the page asked for no summary of the cited issues" })
    .toEqual(
      expect.arrayContaining([done, moving, idle].map(({ key }) => `/api/v1/issues/${key}/summary`))
    );
  const asked = `${host.key} · question by ${REFERENCE_AGENT_TITLE}`;
  const commented = `${host.key} · comment by ${REFERENCE_AGENT_TITLE}`;
  await expect(body.getByRole("link", { exact: true, name: asked })).toHaveCount(1);
  for (const words of [done.key, written.address, written.page, WORDS]) {
    await expect(body).toContainText(words);
  }
  await expect(body.locator("svg[data-status-glyph]")).toHaveCount(0);
  for (const { title } of [done, moving, idle]) {
    await expect(body).not.toContainText(title);
  }

  release();
  await expectBare(body, done, "done");
  await expectBare(body, moving, "in_progress");
  await expectBare(body, idle, "todo");
  for (const { title } of [done, moving, idle]) {
    await expect(body).not.toContainText(title);
  }
  const worded = body.getByRole("link", {
    exact: true,
    name: `${MARKS.in_progress.words} ${WORDS}`,
  });
  await expect(worded).toHaveCount(1);
  await expectStatusMark(
    worded.locator("svg[data-status-glyph]"),
    "in_progress",
    "the worded link"
  );
  await expectTone(worded, "in_progress");
  await expect(worded).toHaveText(WORDS);
  await expect(worded).not.toHaveAttribute("aria-label");
  for (const name of [asked, commented]) {
    const other = body.getByRole("link", { exact: true, name });
    await expect(other).toHaveCount(1);
    await expect(other.locator("svg[data-status-glyph]")).toHaveCount(0);
  }
  await expect(body).toContainText(`missing ${missing}.`);
  await expect(body.getByRole("link", { name: new RegExp(missing, "u") })).toHaveCount(0);
  await expect(body.locator("svg[data-status-glyph]")).toHaveCount(4);
});

interface Cited {
  readonly cited: Issue;
  readonly other: Issue;
  readonly host: Issue;
  readonly comment: string;
}

async function seedCited(status: Status = "todo"): Promise<Cited> {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await issueIn(status, "Warm the cache");
  const other = await issueIn("todo", "Drain the queue");
  const host = await createIssue({
    project: "CORE",
    spec: `The plan waits on ${cited.key} and ${other.key}.`,
    title: "Status host",
  });
  const placed = await comment(
    host.key,
    `dispatch://${host.key}`,
    `Before the rollout, ${cited.key} waits on ${other.key}, as [${WORDS}](dispatch://${cited.key}) says.`,
    false
  );
  await putIssueState(host.key, { last_read_seq: (await getIssue(host.key)).last_seq });
  return { cited, comment: placed, host, other };
}

function treeWords(id: string): string {
  return `[data-tree-row="comment/${id}"] [data-tree-words]`;
}

interface Surfaces {
  readonly comment: Locator;
  readonly editor: Page;
  readonly row: Locator;
  readonly pages: readonly Page[];
}

async function openSurfaces(page: Page, rows: Page, seeded: Cited): Promise<Surfaces> {
  await page.goto(`/issues/${seeded.host.key}/conversation`);
  const comment = (await expandedComment(page, seeded.comment)).locator(RENDERED_BODY).first();
  const editor = await page.context().newPage();
  await editor.goto(`/issues/${seeded.host.key}/spec`);
  await withIssuePage(rows.context(), "alice");
  await rows.goto(`/issues/${seeded.host.key}/conversation?conversation=tree`);
  const row = rows.locator(treeWords(seeded.comment)).first();
  return { comment, editor, pages: [page, editor, rows], row };
}

async function expectEverywhere(
  surfaces: Surfaces,
  issue: Pick<Issue, "key" | "title">,
  status: Status
): Promise<void> {
  await expectBare(surfaces.comment, issue, status);
  const title = editorTitle(surfaces.editor, issue.key);
  await expect(title).toHaveCount(1);
  await expectRead(title, issue, status);
  await expectBare(surfaces.row, issue, status);
}

// SLOW(>=2s): three pages open side by side - the Conversation, the spec's live editor and the
test("a cited issue moved to in progress and then closed moves its mark in a comment, the editor and a row with no reload, and no other mark", async ({
  browser,
  page,
}) => {
  const seeded = await seedCited();
  const uncited = await issueIn("todo", "Rotate the keys");
  const rowsContext = await asUser(browser, "alice");
  try {
    const surfaces = await openSurfaces(page, await rowsContext.newPage(), seeded);
    await expectEverywhere(surfaces, seeded.cited, "todo");
    await expectEverywhere(surfaces, seeded.other, "todo");
    for (const shown of surfaces.pages) await markDocument(shown);

    for (const status of ["in_progress", "done"] as const) {
      await patchIssue(uncited.key, { status });
      await patchIssue(seeded.cited.key, { status });
      await expectEverywhere(surfaces, seeded.cited, status);
      await expectEverywhere(surfaces, seeded.other, "todo");
      await expect(surfaces.comment.locator("svg[data-status-glyph]")).toHaveCount(3);
      await expect(documentEditor(surfaces.editor).locator("svg[data-status-glyph]")).toHaveCount(
        2
      );
    }
    for (const shown of surfaces.pages) await expectNotReloaded(shown);
  } finally {
    await rowsContext.close();
  }
});

function peek(page: Page): Locator {
  return page.locator("#ref-preview");
}

// SLOW(>=2s): the Conversation, the spec's live editor and the new issue page, each loaded once,
test("a reference's peek shows the title and the status on hover and keyboard focus in a comment, on hover in the editor and on keyboard focus alone in the new issue page's column, and a row names the title", async ({
  browser,
  page,
}) => {
  const seeded = await seedCited("in_progress");
  const { cited } = seeded;
  const rowsContext = await asUser(browser, "alice");
  try {
    const rows = await rowsContext.newPage();
    await rows.clock.install();
    const surfaces = await openSurfaces(page, rows, seeded);

    const reference = await expectBare(surfaces.comment, cited, "in_progress");
    await expect(
      page.getByRole("list", { name: "Conversation turns" }).getByText("New", { exact: true })
    ).toHaveCount(0);
    await expectBare(surfaces.comment, seeded.other, "todo");
    await reference.hover();
    await expect(peek(page)).toBeVisible();
    await expect(peek(page)).toContainText(cited.title);
    await expect(peek(page)).toContainText(MARKS.in_progress.words);
    await expect(reference).toHaveAttribute("aria-describedby", "ref-preview");
    await page.keyboard.press("Escape");
    await expect(peek(page)).toHaveCount(0);

    await page.mouse.move(0, 0);
    await reference.focus();
    await expect(peek(page)).toBeVisible();
    await expect(peek(page)).toContainText(cited.title);
    await expect(peek(page)).toContainText(MARKS.in_progress.words);
    await reference.blur();
    await expect(peek(page)).toHaveCount(0);

    const worded = surfaces.comment.getByRole("link", {
      exact: true,
      name: `${MARKS.in_progress.words} ${WORDS}`,
    });
    await worded.hover();
    await expect(peek(page)).toBeVisible();
    await expect(peek(page)).toContainText(cited.title);
    await expect(peek(page)).not.toContainText(WORDS);
    await page.mouse.move(0, 0);
    await expect(peek(page)).toHaveCount(0);

    const title = editorTitle(surfaces.editor, cited.key);
    await expect(title).toHaveAttribute("aria-label", issueReferenceName(cited));
    await title.hover();
    await expect(peek(surfaces.editor)).toBeVisible();
    await expect(peek(surfaces.editor)).toContainText(cited.title);
    await expect(peek(surfaces.editor)).toContainText(MARKS.in_progress.words);

    await expectBare(surfaces.row, cited, "in_progress");
    await expectRowWordedLink(surfaces.row, "in_progress");

    const inColumn = rows
      .locator("main[data-no-hover-preview]")
      .locator(`${treeWords(seeded.comment)} a[data-dispatch-ref]`, { hasText: WORDS });
    await expect(inColumn).toHaveCount(1);
    await inColumn.hover();
    await rows.clock.runFor(REF_PREVIEW_OPEN_DELAY_MS * 2);
    await nextFrames(rows);
    await expect(peek(rows), "a hover in the column opened a peek").toHaveCount(0);
    await inColumn.focus();
    await expect(peek(rows)).toBeVisible();
    await expect(peek(rows)).toContainText(cited.title);
    await expect(peek(rows)).toContainText(MARKS.in_progress.words);
  } finally {
    await rowsContext.close();
  }
});

// SLOW(>=2s): four pages open side by side - the Conversation, the spec's live editor, the new
test("a bare key draws its mark and its key in a comment, the editor, a row and an Inbox line, a thread's full title writes the key alone, and a rename moves only the peek and the name", async ({
  browser,
  page,
}) => {
  const seeded = await seedCited();
  const { cited } = seeded;
  const subject = `Where does ${cited.key} go, after [${WORDS}](dispatch://${cited.key})?`;
  const root = await createComment(seeded.host.key, { body: subject });
  await createComment(
    seeded.host.key,
    { body: "It warms before the drain.", reply_to: root.id },
    referenceAgent
  );
  const rowsContext = await asUser(browser, "alice");
  try {
    const surfaces = await openSurfaces(page, await rowsContext.newPage(), seeded);
    await expectEverywhere(surfaces, cited, "todo");
    await expectRowWordedLink(surfaces.row, "todo");

    const inbox = await page.context().newPage();
    await inbox.goto("/");
    const line = inboxRow(inbox, replyRowId(root.id)).locator("a[data-inbox-owner]");
    await expect(line).toHaveCount(1);
    const reference = line.locator(`[data-dispatch-ref="dispatch://${cited.key}"]`).first();
    await expectRead(reference, cited, "todo");
    await expect(line).toHaveAccessibleName(
      new RegExp(literal(issueReferenceName({ ...cited, status: "todo" })))
    );
    const fullTitle = `Where does ${cited.key} go, after ${WORDS}?`;
    await expect(line.locator("[data-markdown-preview]")).toHaveAttribute("title", fullTitle);

    const pages = [...surfaces.pages, inbox];
    for (const shown of pages) await markDocument(shown);
    const renamed = { key: cited.key, title: "Warm the cache first" };
    await patchIssue(cited.key, { title: renamed.title });
    await expectEverywhere(surfaces, renamed, "todo");
    await expectRead(reference, renamed, "todo");
    await expect(line).toHaveAccessibleName(
      new RegExp(literal(issueReferenceName({ ...renamed, status: "todo" })))
    );
    await expect(line.locator("[data-markdown-preview]")).toHaveAttribute("title", fullTitle);
    await expect(
      surfaces.comment.getByRole("link", { exact: true, name: `${MARKS.todo.words} ${WORDS}` })
    ).toHaveCount(1);
    await expectRowWordedLink(surfaces.row, "todo");
    await (await expectBare(surfaces.comment, renamed, "todo")).hover();
    await expect(peek(page)).toContainText(renamed.title);
    for (const shown of pages) await expectNotReloaded(shown);
  } finally {
    await rowsContext.close();
  }
});
