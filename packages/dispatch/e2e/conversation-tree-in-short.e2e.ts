/** @stack real "In short" on the Conversation that ships: the spec's three sentences above the
 *  outline on a phone and over Contents from 600 px, rows that do not move once drawn, the two rows
 *  that open the page's own Plan and Verification, the number of checks the Verification tab
 *  shows, and the same sentences on the other page */

import { VERIFICATION_WORDS } from "../web/src/features/issue-page/page-words";
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  editArtifact,
  getIssue,
  userHeaders,
} from "./api";
import {
  planDocument,
  SUMMARY_SENTENCES,
  specDocument,
  verificationDocument,
} from "./issue-layout-seed-text";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { stillFaults, takeFrames, watchRow } from "./tree-still";

const PROJECT = "INSHORT";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const DOCUMENT_CHECKS = 2;

const WIDTHS = [
  { height: 844, width: 390 },
  { height: 900, width: 800 },
  { height: 900, width: 1440 },
] as const;

const STILL_WIDTHS = [
  { height: 844, width: 390 },
  { height: 900, width: 1440 },
] as const;

const LONGER =
  "The issue page draws one ordered body in place of nine tabs, and a reader who holds a row while someone saves a longer summary finds that row where it stood, at every width the page is read at.";

async function send(path: string, body: object, session: boolean): Promise<Response> {
  const headers = session
    ? { Authorization: `Bearer ${e2eAgentToken}` }
    : await userHeaders("alice");
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(session ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function operate(key: string, op: object): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, true);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  return answer.nodes[0]?.address ?? "";
}

async function seed(
  project: string,
  title: string,
  count = 1
): Promise<{ readonly key: string; readonly posts: readonly string[] }> {
  const { key } = await createIssue({
    force: true,
    project,
    spec: specDocument({ openQuestion: false, requirements: 3, summary: true }),
    title,
  });
  await createIssueArtifact(key, {
    content: verificationDocument({ checks: DOCUMENT_CHECKS, issueKey: key, requirements: 3 }),
    name: "verification.md",
  });
  await createIssueArtifact(key, {
    content: planDocument({ issueKey: key, planTasks: 3, requirements: 3 }),
    name: "plan.md",
  });
  const posts: string[] = [];
  for (let at = 0; at < count; at += 1) {
    const words =
      at === 0 ? "A store whose readers agree." : `A post of the tree, the ${at + 1} of them.`;
    const posted = await send(
      `/api/v2/issues/${key}/comments`,
      { body: words, under: `dispatch://${key}` },
      false
    );
    expect(posted.ok, `a post: ${await posted.clone().text()}`).toBe(true);
    const made: { readonly id: string } = await posted.json();
    posts.push(made.id);
  }
  const rule = await operate(key, {
    kind: "requirement",
    op: "create",
    text: "Each reader reads its own lease.",
    under: `dispatch://${key}/comment/${posts[0]}`,
  });
  await operate(key, {
    fields: { negative_control: "A reader with no lease is let in and the run fails." },
    kind: "check",
    op: "create",
    serves: [rule],
    text: "A reader without a lease is refused.",
    under: rule,
  });
  return { key, posts };
}

const WATCH = () => {
  const held: {
    first?: number;
    frames: {
      tops: number[];
      seen: number[];
      contents: number | null;
      above: boolean;
      shown: boolean;
      sentences: number;
    }[];
  } = { frames: [] };
  Object.assign(window, { __inShort: held });
  const tick = () => {
    const tab = document.querySelector("[data-conversation-tree]");
    const rows = [...document.querySelectorAll("[data-tree-row]")].slice(0, 4);
    if (tab !== null && rows.length > 0 && held.frames.length < 240) {
      held.first ??= performance.now();
      const from = tab.getBoundingClientRect().top;
      const drawn = [...tab.querySelectorAll("[data-testid=issue-three-things]")].filter(
        (section) => section.getClientRects().length > 0
      );
      const entry = document.querySelector("[data-tree-map-pane] [data-tree-map]");
      held.frames.push({
        above: drawn.some((section) => section.closest("aside") === null),
        contents:
          entry === null || entry.getClientRects().length === 0
            ? null
            : Math.round(entry.getBoundingClientRect().top),
        seen: rows.map((row) => Math.round(row.getBoundingClientRect().top)),
        sentences: drawn[0]?.querySelectorAll("li [data-author-text]").length ?? 0,
        shown: drawn.length > 0,
        tops: rows.map((row) => Math.round(row.getBoundingClientRect().top - from)),
      });
    }
    requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
};

interface Watched {
  readonly firstRow: number;
  readonly frames: readonly {
    readonly tops: readonly number[];
    readonly seen: readonly number[];
    readonly contents: number | null;
    readonly above: boolean;
    readonly shown: boolean;
    readonly sentences: number;
  }[];
  readonly inShortAnswered: number;
  readonly treeAnswered: number;
}

async function watched(page: Page, key: string): Promise<Watched> {
  return page.evaluate((issue) => {
    const held: { first: number; frames: Watched["frames"] } = Reflect.get(window, "__inShort");
    const ends = (part: string) =>
      performance
        .getEntriesByType("resource")
        .filter(
          (entry): entry is PerformanceResourceTiming =>
            entry instanceof PerformanceResourceTiming && entry.name.includes(part)
        )
        .map((entry) => entry.responseEnd);
    return {
      firstRow: held.first,
      frames: held.frames,
      inShortAnswered: Math.max(0, ...ends("/api/v1/artifacts/"), ...ends("/reference-targets")),
      treeAnswered: Math.min(...ends(`/api/v2/issues/${issue}/tree`)),
    };
  }, key);
}

function inShort(page: Page): Locator {
  return page.locator("[data-testid=issue-three-things]:visible");
}

async function sentences(section: Locator): Promise<string[]> {
  return (await section.locator("li [data-author-text]").allInnerTexts()).map((words) =>
    words.replace(/\s+/g, " ").trim()
  );
}

async function picture(page: Page, name: string): Promise<void> {
  const png = (await page.screenshot()).toString("base64");
  const size = 3000;
  const parts = Math.ceil(png.length / size);
  for (let at = 0; at < parts; at += 1) {
    console.log(
      `IN-SHORT-PICTURE ${name} ${at + 1}/${parts} ${png.slice(at * size, (at + 1) * size)}`
    );
  }
}

async function verificationTabChecks(page: Page): Promise<number> {
  const panel = page.locator("#issue-verification-panel");
  await expect(panel.locator("[data-view-check]").first()).toBeVisible();
  await expect(panel.locator("[data-testid=verification-check]").first()).toBeVisible();
  const tree = new Set(
    await panel
      .locator("[data-view-check]")
      .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-view-check")))
  );
  return tree.size + (await panel.locator("[data-testid=verification-check]").count());
}

// SLOW(>=2s): a seeded issue read at three widths, each with its tabs, and the other page
test("In short stands above the outline on a phone and over Contents at 800 and 1440 px with the spec's sentences, in the rows' first paint; no row moves once drawn; its rows open Plan and Verification, whose checks it counts; the other page draws the same sentences", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "In short" });
  await page.addInitScript(WATCH);
  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      const { key } = await seed(PROJECT, `In short at ${size.width} px`);
      await page.setViewportSize({ height: size.height, width: size.width });
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const section = inShort(page);
      await expect(section).toHaveCount(1);
      await expect.poll(() => sentences(section)).toEqual([...SUMMARY_SENTENCES]);
      const phone = size.width < 600;
      expect(
        await section.evaluate((element) => element.closest("[data-tree-map-pane]") !== null),
        phone ? "In short stands in the pane on a phone" : "In short is not in the pane"
      ).toBe(!phone);
      await page.waitForTimeout(1500);
      const seen = await watched(page, key);
      console.log(
        `IN-SHORT-WAIT ${JSON.stringify({
          firstRowAfterTree: Math.round(seen.firstRow - seen.treeAnswered),
          inShortAfterTree: Math.round(seen.inShortAnswered - seen.treeAnswered),
          width: size.width,
        })}`
      );
      await picture(page, `in-short-${size.width}`);
      expect(seen.frames.length, "no frame was watched").toBeGreaterThan(0);
      const first = seen.frames[0];
      for (const frame of seen.frames) {
        expect(frame.tops, "a row moved after the rows were drawn").toEqual(first?.tops);
        expect(frame.shown, "In short came or went after the rows were drawn").toBe(first?.shown);
        expect(frame.above, "In short came or went above drawn rows").toBe(first?.above);
      }
      expect(first?.shown, "In short was not in the rows' first paint").toBe(true);
      expect(first?.above, "In short stood above the rows when they were drawn").toBe(phone);

      const number = await section.locator("[data-brief-total]").innerText();
      await section.locator('[data-brief-row="verification"]').click();
      await expect(page).toHaveURL(`/issues/${key}/verification?conversation=tree`);
      const shown = await verificationTabChecks(page);
      expect(shown, "the seed's checks").toBe(DOCUMENT_CHECKS + 1);
      expect(number.replace(/\s+/g, " ").trim()).toBe(`${shown} ${VERIFICATION_WORDS.check_many}`);
      await page.goBack();
      await expect(inShort(page)).toHaveCount(1);
      await inShort(page).locator('[data-brief-row="plan"]').click();
      await expect(page).toHaveURL(`/issues/${key}/plan?conversation=tree`);

      if (size.width === 1440) {
        await page.goto(`/issues/${key}/conversation?issue_page=new`);
        await expect(inShort(page)).toHaveCount(1);
        await expect.poll(() => sentences(inShort(page))).toEqual([...SUMMARY_SENTENCES]);
      }
    });
  }
});

const SUMMARY_READ = (url: URL) =>
  url.pathname === "/api/v1/reference-targets" &&
  url.searchParams.getAll("ref").some((ref) => ref.endsWith("#b-summary"));

for (const size of STILL_WIDTHS) {
  // SLOW(>=2s): a tree of 40 posts seeded and read, a row taken in hand, and the spec saved once
  test(`at ${size.width} px a summary that grows when the spec is saved, and answers apart from the tree, moves no row: the row in hand and the first Contents row stand where they stood`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    const project = `ISLIVE${size.width}`;
    await createProject({ key: project, name: "In short grows" });
    const { key, posts } = await seed(project, `A summary that grows at ${size.width} px`, 40);
    const spec = (await getIssue(key)).primary_artifact_id;
    await page.setViewportSize(size);
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const section = inShort(page);
    await expect.poll(() => sentences(section)).toEqual([...SUMMARY_SENTENCES]);
    const held = `[data-tree-row="comment/${posts[17]}"]`;
    const previous = page.locator(`[data-tree-row="comment/${posts[16]}"]`);
    await previous.evaluate((row) => row.scrollIntoView({ block: "center" }));
    await previous.focus();
    await page.keyboard.press("ArrowDown");
    await expect(page.locator(held)).toBeFocused();
    expect(
      await page
        .locator("[role=tree]")
        .evaluate((tree) => tree.getBoundingClientRect().bottom > window.innerHeight),
      "the tree reaches past the window's foot, so nothing after it stands in the window as the browser's scroll anchor"
    ).toBe(true);
    await page.waitForTimeout(500);
    const topOf = (selector: string) =>
      page
        .locator(selector)
        .first()
        .evaluate((element) => element.getBoundingClientRect().top);
    const wide = size.width >= 600;
    const contents = "[data-tree-map-pane] [data-tree-map]";
    const rowBefore = await topOf(held);
    await watchRow(page, held, { name: "row" });
    const contentsBefore = wide ? await topOf(contents) : Number.NaN;
    if (wide) await watchRow(page, contents, { name: "contents" });
    await page.route(SUMMARY_READ, async (route) => {
      await new Promise((done) => setTimeout(done, 800));
      await route.continue();
    });
    try {
      await editArtifact(spec, {
        ops: [{ find: SUMMARY_SENTENCES[0], op: "replace", with: LONGER }],
      });
      await expect
        .poll(() => sentences(section), { timeout: 15_000 })
        .toEqual([LONGER, ...SUMMARY_SENTENCES.slice(1)]);
      await page.waitForTimeout(500);
    } finally {
      await page.unroute(SUMMARY_READ);
    }
    expect(stillFaults(await takeFrames(page, "row"), rowBefore), "the row in hand").toEqual([]);
    if (wide) {
      expect(
        stillFaults(await takeFrames(page, "contents"), contentsBefore),
        "the first Contents row"
      ).toEqual([]);
    }
    await expect(page.locator(held)).toBeFocused();
  });

  // SLOW(>=2s): two seeded issues, each read once with its summary's first read refused
  test(`at ${size.width} px a summary read that fails once is read again before the rows are drawn, and its answer moves no row, in time or late`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    const project = `ISFAIL${size.width}`;
    await createProject({ key: project, name: "In short read again" });
    await page.addInitScript(WATCH);
    await page.setViewportSize(size);
    for (const late of [false, true]) {
      await test.step(
        late ? "the second read answers after the wait" : "the second read answers in time",
        async () => {
          const { key } = await seed(project, `A summary read again${late ? " late" : ""}`);
          let reads = 0;
          const answered = Promise.withResolvers<void>();
          await page.route(SUMMARY_READ, async (route) => {
            reads += 1;
            if (reads === 1) {
              await route.fulfill({ json: { code: "UNAVAILABLE", error: "not now" }, status: 503 });
              return;
            }
            if (late) await new Promise((done) => setTimeout(done, 1_500));
            await route.continue();
            answered.resolve();
          });
          try {
            await page.goto(`/issues/${key}/conversation?conversation=tree`);
            await expect(page.locator("[data-tree-row]").first()).toBeVisible();
            const again = await Promise.race([
              answered.promise.then(() => true),
              new Promise<false>((done) => setTimeout(() => done(false), 10_000)),
            ]);
            expect(again, "the summary was read again").toBe(true);
            await page.waitForTimeout(1_000);
            const { frames } = await watched(page, key);
            const first = frames[0];
            expect(first, "no frame was watched").toBeDefined();
            for (const frame of frames) {
              expect(frame.seen, "a row moved in the window after the rows were drawn").toEqual(
                first?.seen
              );
              expect(frame.contents, "a Contents row moved after the rows were drawn").toBe(
                first?.contents
              );
              expect(frame.shown, "In short came or went after the rows were drawn").toBe(
                first?.shown
              );
              expect(frame.sentences, "sentences came after the rows were drawn").toBe(
                first?.sentences
              );
            }
            if (!late) {
              expect(first?.sentences, "the summary was not in the rows' first paint").toBe(3);
              return;
            }
            expect(first?.shown, "In short stood in the first paint without its summary").toBe(
              false
            );
            await page.getByRole("tab", { exact: true, name: "Plan" }).click();
            await page.getByRole("tab", { exact: true, name: "Conversation" }).click();
            await expect.poll(() => sentences(inShort(page))).toEqual([...SUMMARY_SENTENCES]);
          } finally {
            await page.unroute(SUMMARY_READ);
          }
        }
      );
    }
  });
}
