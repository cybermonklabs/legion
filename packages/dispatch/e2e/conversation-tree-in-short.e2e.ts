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

const PROJECT = "INSHORT";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const DOCUMENT_CHECKS = 2;

const WIDTHS = [
  { height: 844, width: 390 },
  { height: 900, width: 800 },
  { height: 900, width: 1440 },
] as const;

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

/** An issue whose spec holds the summary, with a Verification document of two checks, a plan of
 *  three steps, and a post in the tree with a requirement under it that one check of the tree
 *  serves. */
async function seed(title: string): Promise<string> {
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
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
  const posted = await send(
    `/api/v2/issues/${key}/comments`,
    { body: "A store whose readers agree.", under: `dispatch://${key}` },
    false
  );
  expect(posted.ok, `a post: ${await posted.clone().text()}`).toBe(true);
  const post: { readonly id: string } = await posted.json();
  const rule = await operate(key, {
    kind: "requirement",
    op: "create",
    text: "Each reader reads its own lease.",
    under: `dispatch://${key}/comment/${post.id}`,
  });
  await operate(key, {
    fields: { negative_control: "A reader with no lease is let in and the run fails." },
    kind: "check",
    op: "create",
    serves: [rule],
    text: "A reader without a lease is refused.",
    under: rule,
  });
  return key;
}

/** Each frame from the first drawn row: the tops of the first rows, from the top of the tab,
 *  whether In short is drawn anywhere in the tab, and whether it is drawn in the reading column.
 *  From 600 px the column holds a copy the container hides, which a narrower tab shows; a hidden
 *  copy is not drawn. */
const WATCH = () => {
  const held: {
    first?: number;
    frames: { tops: number[]; above: boolean; shown: boolean }[];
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
      held.frames.push({
        above: drawn.some((section) => section.closest("aside") === null),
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
    readonly above: boolean;
    readonly shown: boolean;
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

// SLOW(>=2s): a seeded issue read at three widths, each a page load, the Verification tab, the Plan
// tab and the other page.
test("In short stands above the outline on a phone and over Contents at 800 and 1440 px with the spec's sentences, in the rows' first paint; no row moves once drawn; its rows open Plan and Verification, whose checks it counts; the other page draws the same sentences", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "In short" });
  await page.addInitScript(WATCH);
  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      const key = await seed(`In short at ${size.width} px`);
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

      // The other page shows In short at 1440 px; at 800 px it is not in sight there.
      if (size.width === 1440) {
        await page.goto(`/issues/${key}/conversation?issue_page=new`);
        await expect(inShort(page)).toHaveCount(1);
        await expect.poll(() => sentences(inShort(page))).toEqual([...SUMMARY_SENTENCES]);
      }
    });
  }
});
