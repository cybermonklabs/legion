/** The source-output rows declared in `task-comment-drawing.e2e.ts` and, against pinned main, in
 *  `task-comment-drawing.multiprocess.e2e.ts`: the exact source held while a preview's parse is
 *  owed or its drawing failed, and the comment bytes the command line, the version diff and the
 *  raw search excerpt keep. */

import { mkdirSync } from "node:fs";
import { snippetSegments, snippetText } from "@legion/contracts/dispatch-snippet";

import { createProject, editArtifact } from "../api";
import { runDispatch } from "../dispatch-cli";
import type { DispatchProcess } from "../harness-processes";
import { inboxRow } from "../inbox-pane";
import { searchable, searchPath } from "../search";
import { settledValue } from "../settled";
import { serveWithoutDisplayTrees } from "../strip-trees";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
} from "../test";
import { asUser } from "../users";
import { buildContext } from "./builds";
import { documentSource, formFixtures, originCase, slicedFixture } from "./fixtures";
import { expectCompleted, openSearch, renderMode, searchOption } from "./mounts";
import { pageAt } from "./pinned-builds";
import { ORIGIN_QUERY, PROJECT, searchHit, seedAsks } from "./rows";
import { latestText, publishedWrite, storedVersion } from "./seed";
import { formOf, markerAbsence, RowEvidence, shownText, watchAnswers } from "./surfaces";
import { COMMENT } from "./trees";

/** The exact characters `root` holds, as written: a source fallback keeps every byte, so no
 *  whitespace is normalised away. */
function heldSource(root: Locator, what: string): Promise<string> {
  return settledValue(`the source ${what} holds`, async () => (await root.textContent()) ?? "");
}

/** The parse worker's chunk and the drawing engine's serializer chunk, which pinned main's build
 *  names as the head's does. */
const WORKER_CHUNK = /\/assets\/markdown-parse\.worker[^/]*\.js(\?.*)?$/;
const SERIALIZER_CHUNK = /\/assets\/markdown-serializer[^/]*\.js(\?.*)?$/;

/** The pending fallback of `askId`'s short row in the Inbox of the page `open` loads: every
 *  display tree is stripped from `context`'s answers, so the preview parses in the browser, and
 *  the parse worker's chunk is held until `release`, or until a read here fails. Answers the exact
 *  source the preview holds while its parse is owed, and how many requests for the chunk the route
 *  held. */
async function pendingFallback(
  context: BrowserContext,
  open: (path: string) => Promise<Page>,
  askId: string,
  what: string
): Promise<{
  readonly held: string;
  readonly preview: Locator;
  readonly release: () => void;
  readonly workerRequestsHeld: number;
}> {
  const { promise: workerHeld, resolve: release } = Promise.withResolvers<void>();
  try {
    await serveWithoutDisplayTrees(context);
    let asked = 0;
    await context.route(WORKER_CHUNK, async (route) => {
      asked += 1;
      await workerHeld;
      await route.continue();
    });
    const page = await open("/");
    const preview = inboxRow(page, askId).locator("[data-markdown-preview]");
    await expect(preview, `${what}: the preview owes its parse`).toHaveAttribute(
      "data-markdown-pending"
    );
    const held = await heldSource(preview, `${what}'s short row`);
    expect(await renderMode(preview), `${what}: its render mode`).toBe("pending-source");
    expect(asked, `${what}: the page asked for the parse worker's chunk`).toBeGreaterThan(0);
    return { held, preview, release, workerRequestsHeld: asked };
  } catch (error) {
    release();
    throw error;
  }
}

/** The failed fallback of `askId`'s short row in the Inbox of the page `open` loads: the drawing
 *  engine's chunk is refused, with the tab's three recovery reloads spent from its first script
 *  on, as `recordTabReloads` of e2e/shell.ts spends them, so the refusal reloads nothing. Answers
 *  the exact source the preview holds, and how many requests for the chunk the route refused. */
async function failedFallback(
  context: BrowserContext,
  open: (path: string) => Promise<Page>,
  askId: string,
  what: string
): Promise<{ readonly held: string; readonly serializerRequestsRefused: number }> {
  await context.addInitScript(() => {
    const now = Date.now();
    window.sessionStorage.setItem(
      "dispatch.chunk-reloads",
      JSON.stringify([now - 3 * 60_000, now - 2 * 60_000, now - 60_000])
    );
  });
  let refused = 0;
  await context.route(SERIALIZER_CHUNK, async (route) => {
    refused += 1;
    await route.abort();
  });
  const page = await open("/");
  const preview = inboxRow(page, askId).locator("[data-markdown-preview]");
  await expect(preview, `${what}: the preview's drawing failed`).toHaveAttribute(
    "data-markdown-fallback"
  );
  const held = await heldSource(preview, `${what}'s short row`);
  expect(await renderMode(preview), `${what}: its render mode`).toBe("failed-source");
  expect(refused, `${what}: the drawing engine's chunk was requested`).toBeGreaterThan(0);
  return { held, serializerRequestsRefused: refused };
}

async function pageOf(context: BrowserContext, path: string): Promise<Page> {
  const page = await context.newPage();
  await page.goto(path);
  return page;
}

/** Holds the worker's chunk until the pending preview's exact source has been read, then lets
 *  the real worker answer and checks the completed drawing. */
export async function pendingSourceRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const fixture = slicedFixture();
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/pending-source");
  const alice = await asUser(browser, "alice");
  let release = () => {};
  try {
    const pending = await pendingFallback(
      alice,
      (path) => pageOf(alice, path),
      ask.id,
      "pending fallback"
    );
    release = pending.release;
    expect(pending.held, "pending fallback: the preview holds the question's exact source").toBe(
      fixture.markdown
    );
    expect(pending.held.split(COMMENT).length - 1, "pending fallback: with its comment").toBe(1);
    evidence.add({
      fixture: fixture.name,
      mode: "pending-source",
      mount: "/ short row",
      route: { workerRequestsHeld: pending.workerRequestsHeld },
      source: pending.held,
    });
    release();
    await expectCompleted(pending.preview, "pending fallback: the recovered short row");
    const text = await shownText(pending.preview, "pending fallback: the recovered short row");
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
    release();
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
    const { held, serializerRequestsRefused } = await failedFallback(
      alice,
      (path) => pageOf(alice, path),
      ask.id,
      "failed fallback"
    );
    expect(held, "failed fallback: the preview holds the question's exact source").toBe(
      fixture.markdown
    );
    expect(held.split(COMMENT).length - 1, "failed fallback: with its comment").toBe(1);
    evidence.add({
      fixture: fixture.name,
      mode: "failed-source",
      mount: "/ short row",
      route: { serializerRequestsRefused },
      source: held,
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** Drives the pending and the failed fallback on the head and on pinned main by the same route
 *  means, each in a context of its own pinned to its build, and requires both builds to hold the
 *  same bytes, the question's exact source with its comment. */
export async function pinnedSourceFallbacksRow(
  browser: Browser,
  testInfo: TestInfo
): Promise<void> {
  const pendingFixture = slicedFixture();
  const failedFixture = formFixtures()[0];
  const [pendingAsk, failedAsk] = await seedAsks([pendingFixture, failedFixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/source-fallbacks (pinned)");
  const builds = [
    { build: "a", label: "the head" },
    { build: "b", label: "pinned main" },
  ] as const satisfies readonly { build: DispatchProcess; label: string }[];
  type Held = { readonly bytes: string; readonly route: Record<string, number> };
  const held: Record<"pending" | "failed", Held[]> = { failed: [], pending: [] };
  for (const { build, label } of builds) {
    const pendingContext = await buildContext(browser, build);
    let release = () => {};
    try {
      const pending = await pendingFallback(
        pendingContext,
        (path) => pageAt(pendingContext, build, path),
        pendingAsk.id,
        `pending fallback on ${label}`
      );
      release = pending.release;
      held.pending.push({
        bytes: pending.held,
        route: { workerRequestsHeld: pending.workerRequestsHeld },
      });
    } finally {
      release();
      await pendingContext.close();
    }
    const failedContext = await buildContext(browser, build);
    try {
      const failed = await failedFallback(
        failedContext,
        (path) => pageAt(failedContext, build, path),
        failedAsk.id,
        `failed fallback on ${label}`
      );
      held.failed.push({
        bytes: failed.held,
        route: { serializerRequestsRefused: failed.serializerRequestsRefused },
      });
    } finally {
      await failedContext.close();
    }
  }
  for (const [mode, fixture] of [
    ["pending", pendingFixture],
    ["failed", failedFixture],
  ] as const) {
    const [head, main] = held[mode];
    expect(main?.bytes, `${mode} fallback: pinned main holds the question's exact source`).toBe(
      fixture.markdown
    );
    expect(head?.bytes, `${mode} fallback: the head holds the same bytes as pinned main`).toBe(
      main?.bytes
    );
    evidence.add({
      clause: "c-drawing: the pending and the failed fallback show the same bytes as at main",
      fixture: fixture.name,
      head,
      mode: `${mode}-source`,
      mount: "/ short row",
      pinned: main,
    });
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

    await searchable(ORIGIN_QUERY, "document", written.artifactId);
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
