/** The source-output rows declared in `task-comment-drawing.e2e.ts`: the exact source held while
 *  a preview's parse is owed or its drawing failed, and the comment bytes the command line, the
 *  version diff and the raw search excerpt keep. */

import { mkdirSync } from "node:fs";
import { snippetSegments, snippetText } from "@legion/contracts/dispatch-snippet";

import { createProject, editArtifact } from "../api";
import { runDispatch } from "../dispatch-cli";
import { inboxRow } from "../inbox-pane";
import { searchPath } from "../search";
import { settledValue } from "../settled";
import { serveWithoutDisplayTrees } from "../strip-trees";
import { type Browser, expect, type Locator, type TestInfo } from "../test";
import { asUser } from "../users";
import { documentSource, formFixtures, originCase, slicedFixture } from "./fixtures";
import { expectCompleted, openSearch, renderMode, searchOption } from "./mounts";
import { ORIGIN_QUERY, PROJECT, searchHit, seedAsks } from "./rows";
import { latestText, publishedWrite, storedVersion } from "./seed";
import { formOf, markerAbsence, RowEvidence, shownText, watchAnswers } from "./surfaces";
import { COMMENT } from "./trees";

/** The exact characters `root` holds, as written: a source fallback keeps every byte, so no
 *  whitespace is normalised away. */
function heldSource(root: Locator, what: string): Promise<string> {
  return settledValue(`the source ${what} holds`, async () => (await root.textContent()) ?? "");
}

/** Holds the worker's chunk until the pending preview's exact source has been read, then lets
 *  the real worker answer and checks the completed drawing. */
export async function pendingSourceRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const fixture = slicedFixture();
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/pending-source");
  const alice = await asUser(browser, "alice");
  const { promise: workerHeld, resolve: releaseWorker } = Promise.withResolvers<void>();
  try {
    await serveWithoutDisplayTrees(alice);
    // The worker's chunk is held until the pending source is read, and let go in any case below.
    let asked = false;
    await alice.route(/\/assets\/markdown-parse\.worker[^/]*\.js(\?.*)?$/, async (route) => {
      asked = true;
      await workerHeld;
      await route.continue();
    });
    const page = await alice.newPage();
    await page.goto("/");
    const preview = inboxRow(page, ask.id).locator("[data-markdown-preview]");
    await expect(preview, "pending fallback: the preview owes its parse").toHaveAttribute(
      "data-markdown-pending"
    );
    const held = await heldSource(preview, "the pending fallback's short row");
    expect(held, "pending fallback: the preview holds the question's exact source").toBe(
      fixture.markdown
    );
    expect(held.split(COMMENT).length - 1, "pending fallback: with its comment").toBe(1);
    expect(await renderMode(preview), "pending fallback: its render mode").toBe("pending-source");
    expect(asked, "pending fallback: the page asked for the parse worker's chunk").toBe(true);
    evidence.add({
      fixture: fixture.name,
      mode: "pending-source",
      mount: "/ short row",
      source: held,
    });
    releaseWorker();
    await expectCompleted(preview, "pending fallback: the recovered short row");
    const text = await shownText(preview, "pending fallback: the recovered short row");
    expect(markerAbsence(text, formOf(fixture)), "pending fallback: the recovered drawing").toEqual(
      []
    );
    evidence.add({
      fixture: fixture.name,
      mode: "completed",
      mount: "/ short row",
      shown: text.slice(0, 200),
    });
  } finally {
    releaseWorker();
    await alice.close();
  }
  await evidence.attach();
}

/** Refuses the drawing module with the tab's reloads spent, and checks the preview's exact source. */
export async function failedSourceRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const fixture = formFixtures()[0];
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/failed-source");
  const alice = await asUser(browser, "alice");
  try {
    // The tab's three recovery reloads are spent from its first script on, as
    // `recordTabReloads` of e2e/shell.ts spends them, so the refused chunk reloads nothing.
    await alice.addInitScript(() => {
      const now = Date.now();
      window.sessionStorage.setItem(
        "dispatch.chunk-reloads",
        JSON.stringify([now - 3 * 60_000, now - 2 * 60_000, now - 60_000])
      );
    });
    let refused = 0;
    await alice.route(/\/assets\/markdown-serializer[^/]*\.js(\?.*)?$/, async (route) => {
      refused += 1;
      await route.abort();
    });
    const page = await alice.newPage();
    await page.goto("/");
    const preview = inboxRow(page, ask.id).locator("[data-markdown-preview]");
    await expect(preview, "failed fallback: the preview's drawing failed").toHaveAttribute(
      "data-markdown-fallback"
    );
    const held = await heldSource(preview, "the failed fallback's short row");
    expect(held, "failed fallback: the preview holds the question's exact source").toBe(
      fixture.markdown
    );
    expect(held.split(COMMENT).length - 1, "failed fallback: with its comment").toBe(1);
    expect(await renderMode(preview), "failed fallback: its render mode").toBe("failed-source");
    expect(refused, "failed fallback: the drawing engine's chunk was requested").toBeGreaterThan(0);
    evidence.add({
      fixture: fixture.name,
      mode: "failed-source",
      mount: "/ short row",
      source: held,
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** The line of `markdown` around each `<!-- -->` in it, in order: what each source output must
 *  show of the occurrence, its own context included, so one occurrence lost while an identical one
 *  stays is seen. */
function commentLines(markdown: string): string[] {
  return markdown.split("\n").flatMap((line) => {
    const count = line.split(COMMENT).length - 1;
    return Array.from({ length: count }, () => line);
  });
}

/** Reads both stored versions through the command line, the drawn version diff and the raw
 *  search excerpt, keeping every comment's bytes and its own line. */
export async function sourceBytesRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const source = documentSource(originCase("ordinary-then-task-html-atoms").source);
  const written = await publishedWrite(PROJECT, "Two comments", source);
  if (!written.accepted) throw new Error(`the two-comment source was refused: ${written.refusal}`);
  const first = await storedVersion(written.artifactId, 1);
  expect(
    commentLines(first.markdown),
    "the stored source holds two comments in distinct lines"
  ).toHaveLength(2);
  expect(new Set(commentLines(first.markdown)).size, "the two comments' lines differ").toBe(2);
  await editArtifact(
    written.artifactId,
    { ops: [{ find: "follows", op: "replace", with: "follows here" }] },
    { as: "agent" }
  );
  const current = await latestText(written.artifactId);
  expect(commentLines(current.markdown)).toEqual(commentLines(first.markdown));
  const evidence = new RowEvidence(testInfo, "task drawing/source-bytes");
  evidence.add({ current: current.markdown, version1: first.markdown });

  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });
  const read = await runDispatch(
    ["doc-read", "--issue", written.issueKey, "--artifact", "spec"],
    home
  );
  expect(read.code, `${read.stdout}${read.stderr}`).toBe(0);
  const trailer = read.stdout.indexOf("Document token:");
  expect(trailer, read.stdout).toBeGreaterThan(-1);
  expect(read.stdout.slice(0, trailer), "doc-read prints the current text as stored").toBe(
    `${current.markdown}\n\n`
  );
  const past = await runDispatch(
    ["doc-read", "--issue", written.issueKey, "--artifact", "spec", "--version", "1"],
    home
  );
  expect(past.code, `${past.stdout}${past.stderr}`).toBe(0);
  expect(
    past.stdout.slice(0, first.markdown.length),
    "doc-read --version 1 prints the version as stored"
  ).toBe(first.markdown);
  evidence.add({ cli: { current: read.stdout, version1: past.stdout } });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${written.issueKey}/artifacts/spec?v=1`);
    await page.getByRole("button", { name: "Diff vs current" }).click();
    const diff = page.getByTestId("change-view");
    await expect(diff).toBeVisible();
    const folds = diff.getByRole("button", { name: /^Show \d+ unchanged blocks$/ });
    while ((await settledValue("the diff's folded runs", () => folds.count())) > 0) {
      await folds.first().click();
    }
    const blocks = await settledValue("the diff's source blocks", () =>
      diff.locator("pre[data-change]").evaluateAll((pres) =>
        pres.map((pre) => ({
          change: pre.getAttribute("data-change"),
          text: pre.textContent ?? "",
        }))
      )
    );
    const before = blocks.filter((block) => block.change !== "added");
    expect(
      before.flatMap((block) => commentLines(block.text)),
      "the diff shows each comment of version 1 with its own line"
    ).toEqual(commentLines(first.markdown));
    evidence.add({ diff: blocks });

    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    const dialog = await openSearch(page, ORIGIN_QUERY);
    await searchOption(dialog, "document", written.artifactId);
    const hit = await searchHit(answers, "document", written.artifactId);
    // The raw excerpt is the snippet's own characters with the server's marks taken off, as the
    // palette's literal source reads it (`SearchPalette`'s `ResultOption`).
    const raw = String(hit.snippet ?? "");
    const excerpt = snippetSegments(raw)
      .map((segment) => segment.text)
      .join("");
    expect(excerpt, "the raw excerpt is the stored text, both comments kept").toBe(
      current.markdown
    );
    expect(hit.snippet_tree_task_comments ?? [], "only the task's comment is eligible").toEqual([
      1,
    ]);
    const cli = await runDispatch(["search", "--query", ORIGIN_QUERY], home);
    expect(cli.code, `${cli.stdout}${cli.stderr}`).toBe(0);
    // The command prints the snippet as `snippetText` writes it, each match in `**`.
    expect(cli.stdout, "the command's search line holds the raw excerpt").toContain(
      snippetText(raw)
    );
    evidence.add({ cliSearch: cli.stdout, excerpt, snippet: raw });
  } finally {
    await alice.close();
  }

  // After every drawing, the stored texts are what they were.
  expect((await storedVersion(written.artifactId, 1)).markdown).toBe(first.markdown);
  expect((await latestText(written.artifactId)).markdown).toBe(current.markdown);
  await evidence.attach();
}
