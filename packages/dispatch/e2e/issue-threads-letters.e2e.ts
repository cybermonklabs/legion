/** @stack real
 *  The letters a reader types at once after r on a thread whose read is still on its way, on the
 *  Inbox and on an issue's Threads tab: they wait for the thread's reply box and nothing else
 *  takes them. */

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import {
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const PRIORITY = 3;

const FIRST = "Letters first: does the reply box take the words typed at once?";

const SECOND = "Letters second: a thread the reader moves to while a reply waits.";

const REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

interface Seeded {
  readonly first: string;
  readonly key: string;
  readonly second: string;
  readonly threads: Readonly<Record<string, { readonly id: string; readonly words: string }>>;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Letters typed after r" });
  await patchIssue(issue.key, { assignee: "alice", priority: PRIORITY });
  const second = await seedCommentThread(issue.key, SECOND, "The second thread's reply.");
  const first = await seedCommentThread(issue.key, FIRST, "The first thread's reply.");
  return {
    first: replyRowId(first),
    key: issue.key,
    second: replyRowId(second),
    threads: {
      [replyRowId(first)]: { id: first, words: FIRST },
      [replyRowId(second)]: { id: second, words: SECOND },
    },
  };
}

interface Surface {
  readonly address: (key: string) => string;
  readonly name: string;
  readonly pane: string;
  readonly root: string;
  readonly singlePane: string;
}

const SURFACES: readonly Surface[] = [
  {
    address: () => "/",
    name: "the Inbox",
    pane: "[data-testid='inbox-pane']",
    root: "#main-content",
    singlePane: "[data-testid='inbox-reading-view']",
  },
  {
    address: (key) => `${buildIssuePath({ key, kind: "threads" })}?threads=1`,
    name: "the Threads tab",
    pane: "#issue-threads-panel [data-testid='inbox-pane']",
    root: "#issue-threads-panel",
    singlePane: "#issue-threads-panel",
  },
];

interface HeldReads {
  readonly asked: Promise<void>;
  readonly release: () => void;
}

async function holdThreadReads(page: Page): Promise<HeldReads> {
  const asked = Promise.withResolvers<void>();
  const open = Promise.withResolvers<void>();
  await page.route(/\/api\/v1\/comments\//, async (route) => {
    if (route.request().method() === "GET") {
      asked.resolve();
      await open.promise;
    }
    await route.fallback();
  });
  return { asked: asked.promise, release: () => open.resolve() };
}

async function openSlowly(page: Page, surface: Surface, seeded: Seeded): Promise<HeldReads> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await holdReadMarks(page);
  const reads = await holdThreadReads(page);
  await page.goto(surface.address(seeded.key));
  await clickRow(page, surface, seeded.first);
  await reads.asked;
  await expect(page.locator(surface.pane).getByText(FIRST).first()).toBeVisible();
  return reads;
}

async function clickRow(page: Page, surface: Surface, row: string): Promise<void> {
  await page
    .locator(surface.root)
    .locator(`[data-inbox-row="${row}"]`)
    .locator('time[data-list-part="age"]')
    .first()
    .click();
}

function replyBox(page: Page, surface: Surface): Locator {
  return page.locator(surface.pane).locator(REPLY_BOX);
}

function searchBox(page: Page, surface: Surface): Locator {
  return page.locator(surface.root).locator("[data-control='search-box']");
}

for (const surface of SURFACES) {
  test(`on ${surface.name}, the letters typed at 60 ms a key after r on a thread whose read is held arrive in its reply box, and no key of the page takes one`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("half a reply", { delay: 60 });
    await expect(replyBox(page, surface), "the read is still held").toHaveCount(0);
    reads.release();
    await expect(replyBox(page, surface)).toHaveValue("half a reply");
    await expect(replyBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
  });

  test(`on ${surface.name}, letters held after r stay out of the search box the reader clicks into while the read is held, and out of the thread`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("ha", { delay: 60 });
    await searchBox(page, surface).click();
    reads.release();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface)).toHaveValue("");
    await expect(searchBox(page, surface)).toBeFocused();
    await expect(searchBox(page, surface)).toHaveValue("");
  });

  test(`on ${surface.name}, letters held after r do not follow the reader to another row clicked while the read is held`, async ({
    page,
  }) => {
    const seeded = await seed();
    const reads = await openSlowly(page, surface, seeded);
    await page.keyboard.press("r");
    await page.keyboard.type("ha", { delay: 60 });
    await clickRow(page, surface, seeded.second);
    reads.release();
    await expect(page.locator(surface.pane).getByText(SECOND).first()).toBeVisible();
    await expect(replyBox(page, surface)).toHaveCount(1);
    await expect(replyBox(page, surface)).toHaveValue("");
    await expect(replyBox(page, surface)).not.toBeFocused();
    await expect(page.locator("[data-text-hold]")).toHaveCount(0);
  });
}

interface Walk {
  readonly held: boolean;
  readonly pause: number;
  readonly single: boolean;
}

const WALKS: readonly Walk[] = [false, true].flatMap((single) =>
  [60, 0].flatMap((pause) => [false, true].map((held) => ({ held, pause, single })))
);

interface Typed {
  readonly box: string;
  readonly drawn: readonly string[];
  readonly value: string;
}

async function noteTyping(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const typed: Typed[] = [];
    const seen = window as unknown as { paneOf?: string; typedInto: Typed[] };
    seen.typedInto = typed;
    document.addEventListener(
      "input",
      (event) => {
        const box = event.target;
        if (!(box instanceof HTMLTextAreaElement) || box.hasAttribute("data-text-hold")) return;
        const pane = seen.paneOf === undefined ? null : document.querySelector(seen.paneOf);
        typed.push({
          box: box.getAttribute("aria-label") ?? "",
          drawn: [...(pane?.querySelectorAll("[data-inbox-thread]") ?? [])].map(
            (thread) => thread.getAttribute("data-inbox-thread") ?? ""
          ),
          value: box.value,
        });
      },
      true
    );
  });
}

function walkName(walk: Walk): string {
  const layout = walk.single ? "in the single layout" : "beside the list";
  const pause = walk.pause > 0 ? `${walk.pause} ms apart` : "with no pause";
  const read = walk.held ? ", the next thread's read held," : "";
  return `${layout}, j then r and the letters ${pause}${read}`;
}

for (const surface of SURFACES) {
  for (const walk of WALKS) {
    test(`on ${surface.name}, ${walkName(walk)} put the letters in the next thread's reply box and none in the thread before`, async ({
      page,
    }) => {
      const seeded = await seed();
      await page.setViewportSize({ height: 900, width: walk.single ? 800 : 1440 });
      await holdReadMarks(page);
      await noteTyping(page);
      await page.goto(surface.address(seeded.key));
      const shownRows = page.locator(surface.root).locator("[data-inbox-row]").filter({
        visible: true,
      });
      await expect(shownRows.first()).toBeVisible();
      const order = await shownRows.evaluateAll((rows) =>
        rows.map((row) => row.getAttribute("data-inbox-row") ?? "")
      );
      const at = Math.min(order.indexOf(seeded.first), order.indexOf(seeded.second));
      const from = order[at] ?? "";
      const to = order[at + 1] ?? "";
      expect([from, to].sort(), `the two threads stand next to each other in ${order}`).toEqual(
        [seeded.first, seeded.second].sort()
      );
      const before = seeded.threads[from];
      const next = seeded.threads[to];
      if (before === undefined || next === undefined) throw new Error("the walk has no threads");
      const pane = page.locator(walk.single ? surface.singlePane : surface.pane);
      await clickRow(page, surface, from);
      await expect(pane.getByText(before.words).filter({ visible: true }).first()).toBeVisible();
      await expect(pane.locator(REPLY_BOX)).toBeVisible();
      await page.evaluate(
        (selector) => {
          (window as unknown as { paneOf?: string }).paneOf = selector;
        },
        walk.single ? surface.singlePane : surface.pane
      );
      const reads = walk.held ? await holdThreadReads(page) : undefined;
      await page.keyboard.press("j");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.press("r");
      if (walk.pause > 0) await page.waitForTimeout(walk.pause);
      await page.keyboard.type("half a reply", { delay: walk.pause });
      reads?.release();
      await expect(pane.getByText(next.words).filter({ visible: true }).first()).toBeVisible();
      await expect(pane.locator(REPLY_BOX)).toHaveValue("half a reply");
      await expect(pane.locator(REPLY_BOX)).toBeFocused();
      const typed = await page.evaluate(
        () => (window as unknown as { typedInto: Typed[] }).typedInto
      );
      expect(
        typed.filter((each) => !each.drawn.includes(next.id)),
        "every letter went into the next thread's box, none into the thread before"
      ).toEqual([]);
      const searched = await searchBox(page, surface).evaluateAll((fields) =>
        fields.map((field) => (field as HTMLInputElement).value)
      );
      expect(
        searched.filter((words) => words !== ""),
        "no letter reached the search"
      ).toEqual([]);
      await expect(page.getByRole("dialog")).toHaveCount(0);
      expect((await getIssue(seeded.key)).priority).toBe(PRIORITY);
    });
  }
}
