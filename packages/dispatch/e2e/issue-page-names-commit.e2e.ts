/** @stack real the server stores the outline's comments and answers its names read */
import type { BrowserContext, Page, TestInfo } from "@playwright/test";
import { createComment, createIssue, createProject } from "./api";
import { DESKTOP, nodeRow, PHONE } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/** The citing row as one read of the page finds it. */
interface CitingRow {
  /** Whether the citing row is drawn. */
  readonly drawn: boolean;
  /** Whether the citing row's words name the cited issue by its key, rather than by the address
   *  the comment wrote. */
  readonly named: boolean;
}

/** One animation frame of a load, as the page itself laid it out. */
interface NamesFrame extends CitingRow {
  /** Each node row on screen, with the top of its own box as the frame paints it. */
  readonly visible: readonly { readonly id: string; readonly top: number }[];
}

declare global {
  interface Window {
    __namesCommit?: { frames: NamesFrame[]; now: () => CitingRow; stopped: boolean };
  }
}

const ROWS = 160;
/** The row the page opens at, whose comment cites another issue. */
const CITING = 120;

/** The issue's 160 comments: each a complete comment of 35 sentences, but the 120th, which cites
 *  another issue of the project by its address alone, so the rows below it are on screen. */
interface CitingRows {
  readonly cited: string;
  readonly citing: string;
  readonly key: string;
}

async function storeCitingRows(project: string): Promise<CitingRows> {
  await createProject({ key: project, name: "Outline names" });
  const issue = await createIssue({ project, title: "Name every cited issue" });
  const cited = await createIssue({ project, title: "The cited issue" });
  let citing: string | undefined;
  for (let index = 0; index < ROWS; index += 1) {
    const body =
      index + 1 === CITING
        ? `See dispatch://${cited.key}.`
        : `Row ${index + 1}. ${"These are the complete words of this conversation entry. ".repeat(35)}Tail marker ${index + 1}.`;
    const comment = await createComment(issue.key, { body }, { as: "user", login: "alice" });
    if (index + 1 === CITING) citing = comment.id;
  }
  if (citing === undefined) throw new Error("the fixture stored no citing comment");
  return { cited: cited.key, citing, key: issue.key };
}

/** Opens a page of the new issue page for `context` at the project's size and CPU rate: 1440 by
 *  900 px at 2 times slower on the desktop, 390 by 844 px at 4 times on the phone. */
async function throttledPage(context: BrowserContext, testInfo: TestInfo): Promise<Page> {
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  const phone = testInfo.project.name === "iphone";
  await page.setViewportSize(phone ? PHONE : DESKTOP);
  const session = await context.newCDPSession(page);
  await session.send("Emulation.setCPUThrottlingRate", { rate: phone ? 4 : 2 });
  return page;
}

/**
 * Records every frame of the load from before the page's own scripts run: in a ResizeObserver
 * made in each animation-frame callback, which the browser calls after the page's own observers
 * and before the paint, so each sample reads the layout that frame paints. It reads whether the
 * citing row is drawn and names the cited issue, and the top of each node row on screen; `now`
 * reads the citing row at the moment it is called. Runs in the page: every name it reads is its
 * own.
 */
function sampleNames({ cited, citing }: { readonly cited: string; readonly citing: string }) {
  const address = `dispatch://${cited}`;
  const now = () => {
    const words = document
      .querySelector(`[data-issue-body] [data-node-row][data-node-id="${CSS.escape(citing)}"]`)
      ?.querySelector("[data-node-words]")?.textContent;
    return typeof words === "string"
      ? { drawn: true, named: words.includes(cited) && !words.includes(address) }
      : { drawn: false, named: false };
  };
  const record: { frames: NamesFrame[]; now: () => CitingRow; stopped: boolean } = {
    frames: [],
    now,
    stopped: false,
  };
  window.__namesCommit = record;
  const read = (sample: ResizeObserver): void => {
    sample.disconnect();
    const outline = document.querySelector('[data-issue-body] [role="tree"]');
    const visible: { id: string; top: number }[] = [];
    for (const item of outline === null ? [] : outline.children) {
      if (!item.hasAttribute("data-node-row")) continue;
      const { bottom, top } = item.getBoundingClientRect();
      if (bottom <= 0 || top >= innerHeight) continue;
      visible.push({ id: item.getAttribute("data-node-id") ?? "", top });
    }
    record.frames.push({ ...now(), visible });
    if (!record.stopped && record.frames.length < 20_000) requestAnimationFrame(arm);
  };
  function arm(): void {
    const sample = new ResizeObserver(() => read(sample));
    sample.observe(document.documentElement);
  }
  requestAnimationFrame(arm);
}

// SLOW(>=2s): stores 160 complete comments, opens the real page at the comment that cites another
// issue under a throttled CPU, and samples every frame of the load until it has settled.
test("the names answer is drawn before the load settles and moves no row on screen @phone", async ({
  browser,
}, testInfo) => {
  const seed = await storeCitingRows("NAMES");
  const context = await asUser(browser, "alice");
  try {
    const page = await throttledPage(context, testInfo);
    await page.addInitScript(sampleNames, { cited: seed.cited, citing: seed.citing });
    const requests = watchApiRequests(page);
    await page.goto(`/issues/${seed.key}/comments/${seed.citing}`);
    // The row is present, named or not: on a throttled phone the bundle's own start can leave
    // the network quiet for the settle's window before the page has sent its first read.
    await expect(nodeRow(page, seed.citing)).toHaveCount(1);
    await expectLoadSettled(requests);
    // The first draw is read where the check reads it: at the settle, with nothing waited for.
    const atSettle = await page.evaluate(() => {
      const record = window.__namesCommit;
      if (record === undefined) return null;
      record.stopped = true;
      return record.now();
    });
    const sent = requests.requests.map(({ method, path }) => `${method} ${path}`);
    const frames = await page.evaluate(() => window.__namesCommit?.frames ?? []);
    await testInfo.attach("names-commit-frames", {
      body: JSON.stringify(frames),
      contentType: "application/json",
    });
    await testInfo.attach("names-commit-requests", {
      body: JSON.stringify(sent),
      contentType: "application/json",
    });
    expect(
      sent.some((request) => request.startsWith("GET /api/v1/reference-targets")),
      "no names read was sent before the load settled, so the settle read nothing it waits on"
    ).toBe(true);
    expect(atSettle?.drawn, "the citing row was not drawn when the load settled").toBe(true);
    expect(atSettle?.named, "the cited issue was not named when the load settled").toBe(true);

    const commit = frames.findIndex((frame) => frame.named);
    const before = frames[commit - 1];
    const after = frames[commit];
    expect(
      before?.drawn === true && before.named === false,
      "no frame drew the citing row before its names were drawn, so no move could be read"
    ).toBe(true);
    if (before === undefined || after === undefined) throw new Error("no names commit was sampled");
    expect(
      after.visible.some(({ id }) => id === seed.citing),
      "the citing row was not on screen when its names were drawn"
    ).toBe(true);
    const tops = new Map(before.visible.map(({ id, top }) => [id, top]));
    const moved = after.visible.flatMap(({ id, top }) => {
      const was = tops.get(id);
      return was === undefined || Math.abs(was - top) <= 0.5 ? [] : [{ id, top, was }];
    });
    expect(moved, "a row on screen moved when the names were drawn").toEqual([]);
  } finally {
    await context.close();
  }
});
