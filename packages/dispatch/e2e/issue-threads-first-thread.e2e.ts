/** @stack real
 *  Which threads stand in an issue's Threads tab and in the reader's Inbox, their order by last
 *  activity, the thread each page shows first and the read marks each page sends are the
 *  server's: its paged thread reads of the issue, its Inbox read and its thread read marks. */

import { setTimeout as sleep } from "node:timers/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, patchIssue } from "./api";
import { nextFrames } from "./frames";
import {
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const WORDS = {
  first: "Alpha mirror: should the restart test run before the copy?",
  second: "Bravo ledger: is the digest of the copy the live one?",
  third: "Charlie clock: does each mirror keep a clock of its own?",
} as const;

type Name = keyof typeof WORDS;

const NAMES: readonly Name[] = ["first", "second", "third"];

const SHORT_REPLY = "Yes, run it first.";

const TALL_REPLY = Array.from(
  { length: 90 },
  (_, line) => `Line ${line + 1} of a reply taller than the pane that shows it.`
).join("\n\n");

interface Seeded {
  readonly ids: Record<Name, string>;
  readonly key: string;
}

async function seed({
  first = true,
  reply = SHORT_REPLY,
  threads = NAMES,
}: {
  readonly first?: boolean;
  readonly reply?: string;
  readonly threads?: readonly Name[];
} = {}): Promise<Seeded> {
  if (first) {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
  }
  const issue = await createIssue({
    project: "CORE",
    title: first ? "Mirror catch-up after a restart" : "Ledger digest at start",
  });
  await patchIssue(issue.key, { assignee: "alice" });
  const ids: Partial<Record<Name, string>> = {};
  for (const name of [...threads].reverse()) {
    ids[name] = await seedCommentThread(issue.key, WORDS[name], reply);
  }
  return { ids: ids as Record<Name, string>, key: issue.key };
}

interface PageUnderTest {
  readonly name: string;
  readonly address: (key: string, record?: string) => string;
  readonly arrive: (page: Page, key: string) => Promise<void>;
  readonly before: (key: string) => string;
  readonly list: string;
  readonly pane: string;
  readonly search: string;
}

const SHOWN = "[data-testid='inbox-pane'], [data-testid='inbox-reading-view']";

const ISSUE_PAGE: PageUnderTest = {
  address: (key, record) => `${buildIssuePath({ key, kind: "threads", record })}?threads=1`,
  arrive: async (page, key) => {
    await page.goto(ISSUE_PAGE.before(key));
    await page
      .getByRole("tablist", { name: "Issue detail" })
      .getByRole("tab", { name: "Threads" })
      .click();
  },
  before: (key) => `${buildIssuePath({ key, kind: "conversation" })}?threads=1`,
  list: "#issue-threads-panel [data-issue-threads-list]",
  name: "the issue page",
  pane: `#issue-threads-panel :is(${SHOWN})`,
  search: "#issue-threads-panel [data-control='search-box']",
};

const PAGES: readonly PageUnderTest[] = [ISSUE_PAGE];

interface Surface {
  readonly address: (seeded: Seeded) => string;
  readonly list: string;
  readonly name: string;
  readonly named: (page: Page, seeded: Seeded) => Name | "none";
  readonly pane: string;
  readonly search: string;
}

function nameOf(seeded: Seeded, id: string | null | undefined): Name | "none" {
  return (
    NAMES.find((name) => seeded.ids[name] === id || replyRowId(seeded.ids[name]) === id) ?? "none"
  );
}

const INBOX: Surface = {
  address: () => "/",
  list: "[data-testid='inbox-list']",
  name: "the Inbox",
  named: (page, seeded) => nameOf(seeded, new URL(page.url()).searchParams.get("item")),
  pane: `#main-content :is(${SHOWN})`,
  search: "#main-content [data-control='search-box']",
};

function tabSurface(under: PageUnderTest): Surface {
  return {
    address: (seeded) => under.address(seeded.key),
    list: under.list,
    name: `the Threads tab of ${under.name}`,
    named: (page, seeded) => {
      const path = new URL(page.url()).pathname;
      const tail = path.slice(path.lastIndexOf("/") + 1);
      return nameOf(seeded, tail);
    },
    pane: under.pane,
    search: under.search,
  };
}

function row(page: Page, list: string, seeded: Seeded, name: Name) {
  return page.locator(list).locator(`[data-inbox-row="${replyRowId(seeded.ids[name])}"]`);
}

async function shows(page: Page, surface: Pick<Surface, "pane">): Promise<Name | "nothing"> {
  const pane = page.locator(surface.pane);
  if ((await pane.count()) === 0) return "nothing";
  const text = (await pane.first().textContent()) ?? "";
  return NAMES.find((name) => text.includes(WORDS[name])) ?? "nothing";
}

async function drawn(page: Page, list: string, seeded: Seeded, names: readonly Name[]) {
  for (const name of names) await expect(row(page, list, seeded, name)).toBeVisible();
  await nextFrames(page);
  await sleep(800);
}

function pathOf(page: Page): string {
  const url = new URL(page.url());
  return url.pathname + url.search;
}

for (const under of PAGES) {
  const tab = tabSurface(under);

  // SLOW(>=2s): it seeds three threads, clicks the Threads tab at 1440 px and steps Back.
  test(`on ${under.name} at 1440 px a click on the Threads tab shows the first thread beside the list at once, as the Inbox shows its first item: the address names it in place of the tab's own without a step in the history, its row is the shown one, the focus stays on the tab, j shows the second, and one Back leaves the tab`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    await under.arrive(page, seeded.key);
    const threadsTab = page
      .getByRole("tablist", { name: "Issue detail" })
      .getByRole("tab", { name: "Threads" });
    await expect
      .poll(() => pathOf(page), "the address names the first thread")
      .toBe(under.address(seeded.key, seeded.ids.first));
    await expect(page.locator(under.pane).getByText(WORDS.first).first()).toBeVisible();
    await expect(row(page, under.list, seeded, "first")).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    await expect(threadsTab, "the arrival moved the focus off the tab").toBeFocused();

    await page.keyboard.press("j");
    await expect
      .poll(() => pathOf(page), "j after the arrival")
      .toBe(under.address(seeded.key, seeded.ids.second));
    await expect(page.locator(under.pane).getByText(WORDS.second).first()).toBeVisible();

    await page.goBack();
    await expect.poll(() => pathOf(page), "one Back leaves the tab").toBe(under.before(seeded.key));
  });

  // SLOW(>=2s): it seeds three threads and loads the Threads tab's own address at 1440 px.
  test(`on ${under.name} a fresh load of the Threads tab at 1440 px shows the first thread beside the list without a step in the history, and Back leaves the tab`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/issues");
    await page.goto(under.address(seeded.key));
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
    await expect(page.locator(under.pane).getByText(WORDS.first).first()).toBeVisible();
    await page.goBack();
    await expect
      .poll(() => new URL(page.url()).pathname, "one Back leaves the tab")
      .toBe("/issues");
  });

  // SLOW(>=2s): it seeds three threads and loads the tab at two widths below the split.
  test(`on ${under.name} at 390 and 800 px the Threads tab shows the list alone in its single layout and its address names no thread @phone`, async ({
    page,
  }) => {
    const seeded = await seed();
    for (const width of [390, 800]) {
      await page.setViewportSize({ height: 844, width });
      await page.goto(under.address(seeded.key));
      await drawn(page, under.list, seeded, ["first"]);
      await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
        "data-issue-threads",
        "single"
      );
      await expect(page.locator(under.pane), `a thread shown at ${width} px`).toHaveCount(0);
      expect(pathOf(page), `the address at ${width} px`).toBe(under.address(seeded.key));
    }
  });

  // SLOW(>=2s): it seeds three threads, loads four addresses and narrows and reloads the window.
  test(`on ${under.name} a thread the address names wins over the first, also one the list does not hold; a thread the reader picked stays shown when the window narrows and after a reload there; the first thread's address opened in a new window at 800 px shows it`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(under.address(seeded.key, seeded.ids.second));
    await drawn(page, under.list, seeded, ["first"]);
    expect(await shows(page, under), "a named thread").toBe("second");
    expect(pathOf(page)).toBe(under.address(seeded.key, seeded.ids.second));

    const hidden = `${buildIssuePath({ key: seeded.key, kind: "threads", record: seeded.ids.third })}?threads=1&q=Alpha`;
    await page.goto(hidden);
    await drawn(page, under.list, seeded, ["first"]);
    await expect(row(page, under.list, seeded, "third")).toHaveCount(0);
    expect(await shows(page, under), "a named thread the search hides").toBe("third");
    expect(pathOf(page)).toBe(hidden);

    await page.goto(under.address(seeded.key));
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
    await row(page, under.list, seeded, "third")
      .locator('time[data-list-part="age"]')
      .first()
      .click();
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.third));
    await page.setViewportSize({ height: 900, width: 800 });
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "single"
    );
    await nextFrames(page);
    await sleep(500);
    expect(await shows(page, under), "the reader's pick after narrowing").toBe("third");
    expect(pathOf(page)).toBe(under.address(seeded.key, seeded.ids.third));
    await page.reload();
    await expect(page.locator(under.pane).getByText(WORDS.third).first()).toBeVisible();
    expect(pathOf(page)).toBe(under.address(seeded.key, seeded.ids.third));

    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(under.address(seeded.key));
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
    const copy = await page.context().newPage();
    await copy.setViewportSize({ height: 900, width: 800 });
    await copy.goto(page.url());
    await expect(copy.locator(under.pane).getByText(WORDS.first).first()).toBeVisible();
    await sleep(800);
    expect(pathOf(copy), "the copied address").toBe(under.address(seeded.key, seeded.ids.first));
    await copy.close();
  });

  // SLOW(>=2s): it seeds three threads and moves the window across the split four times.
  test(`on ${under.name} narrowing below two columns drops the first thread the tab showed by itself for the list alone, widening shows it again, and a reply typed into it keeps it through the narrowing, as the Inbox does`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(under.address(seeded.key));
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
    await page.setViewportSize({ height: 900, width: 800 });
    await expect(page.locator("[data-issue-threads]")).toHaveAttribute(
      "data-issue-threads",
      "single"
    );
    await expect(page.locator(under.pane)).toHaveCount(0);
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key));
    await expect(row(page, under.list, seeded, "first")).toBeVisible();
    await page.setViewportSize({ height: 900, width: 1440 });
    await expect.poll(() => pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
    const reply = page.locator(under.pane).getByRole("textbox", { name: "Reply" });
    await reply.click();
    await page.keyboard.type("Keep this");
    await page.setViewportSize({ height: 900, width: 800 });
    await nextFrames(page);
    await sleep(500);
    await expect(reply, "the typed reply after narrowing").toHaveValue("Keep this");
    expect(pathOf(page)).toBe(under.address(seeded.key, seeded.ids.first));
  });

  // SLOW(>=2s): it seeds three threads and holds the list's reads for three seconds.
  test(`on ${under.name} while the list's reads are held the Threads tab shows no thread, and once they answer it shows the first row the list shows, the search's first in place of the newest`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    const { promise: released, resolve: release } = Promise.withResolvers<void>();
    await page.route(
      /\/api\/v[12]\/issues\/[^/]+\/(?:comments|messages|ask-threads)\?/,
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        await released;
        return route.fallback();
      }
    );
    const searched = `${under.address(seeded.key)}&q=Bravo`;
    await page.goto(searched);
    await sleep(2_000);
    await expect(page.locator(under.pane), "a thread before the rows").toHaveCount(0);
    expect(pathOf(page)).toBe(searched);
    release();
    await expect
      .poll(() => pathOf(page))
      .toBe(`${under.address(seeded.key, seeded.ids.second)}&q=Bravo`);
    await expect(page.locator(under.pane).getByText(WORDS.second).first()).toBeVisible();
  });

  // SLOW(>=2s): it seeds an issue without threads and one with three, and opens New thread.
  test(`on ${under.name} the Threads tab of an issue without threads shows its empty words and no thread, and New thread stays open over the first thread`, async ({
    page,
  }) => {
    const seeded = await seed({ threads: [] });
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(under.address(seeded.key));
    await expect(page.locator("#issue-threads-panel [data-issue-threads-empty]")).toBeVisible();
    await sleep(800);
    await expect(page.locator(under.pane)).toHaveCount(0);
    expect(pathOf(page)).toBe(under.address(seeded.key));

    const full = await seed({ first: false });
    await page.goto(under.address(full.key));
    await expect.poll(() => pathOf(page)).toBe(under.address(full.key, full.ids.first));
    await page.getByRole("button", { exact: true, name: "New thread" }).first().click();
    await expect.poll(() => pathOf(page)).toBe(under.address(full.key));
    await sleep(DWELL_MS + 500);
    expect(pathOf(page), "New thread left open").toBe(under.address(full.key));
    expect(await shows(page, under), "New thread left open").toBe("nothing");
  });

  // SLOW(>=2s): it seeds three threads and walks the Inbox and the tab through six steps each.
  test(`on ${under.name} the Threads tab answers a search that hides the first thread, a search that leaves no row, its clearing and a move across the split as the Inbox does`, async ({
    browser,
  }) => {
    const seeded = await seed();
    const walk = async (surface: Surface) => {
      const page = await (await asUser(browser, "alice")).newPage();
      try {
        await holdReadMarks(page);
        await page.setViewportSize({ height: 900, width: 1440 });
        await page.goto(surface.address(seeded));
        await drawn(page, surface.list, seeded, NAMES);
        const readings: { step: string; named: string; shows: string }[] = [];
        const note = async (step: string) => {
          await nextFrames(page);
          await sleep(800);
          readings.push({
            named: surface.named(page, seeded),
            shows: await shows(page, surface),
            step,
          });
        };
        await note("arrival");
        const search = page.locator(surface.search).first();
        await search.fill("Bravo");
        await note("a search for Bravo hides the first");
        await search.fill("Zulu");
        await note("a search that leaves no row");
        await search.fill("");
        await note("the search cleared");
        await page.setViewportSize({ height: 900, width: 800 });
        await note("narrowed to 800 px");
        await page.setViewportSize({ height: 900, width: 1440 });
        await note("widened to 1440 px");
        return readings;
      } finally {
        await page.context().close();
      }
    };
    const inbox = await walk(INBOX);
    const threads = await walk(tab);
    console.log(`the readings of both pages: ${JSON.stringify({ inbox, threads }, null, 2)}`);
    expect(inbox[0], "the Inbox's own arrival").toEqual({
      named: "first",
      shows: "first",
      step: "arrival",
    });
    expect(threads, `${tab.name} beside the Inbox`).toEqual(inbox);
  });

  for (const reply of ["short", "tall"] as const) {
    // SLOW(>=2s): it seeds three threads and waits past the dwell on the Inbox and on the tab.
    test(`on ${under.name} arriving on the Threads tab and pressing nothing sends the first thread's read mark after the dwell, for a ${reply} reply, exactly as arriving on the Inbox does`, async ({
      browser,
    }) => {
      const seeded = await seed({ reply: reply === "short" ? SHORT_REPLY : TALL_REPLY });
      const measure = async (surface: Surface) => {
        const user = await asUser(browser, "alice");
        const page = await user.newPage();
        try {
          const marks: string[] = [];
          page.on("request", (request) => {
            const mark = /\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(
              new URL(request.url()).pathname
            );
            if (request.method() === "PUT" && mark?.[1] !== undefined) marks.push(mark[1]);
          });
          await holdReadMarks(page);
          await page.setViewportSize({ height: 900, width: 1440 });
          await page.goto(surface.address(seeded));
          await expect(page.locator(surface.pane).getByText(WORDS.first).first()).toBeVisible();
          await sleep(DWELL_MS + 1_500);
          return {
            first: marks.includes(seeded.ids.first),
            others: [...new Set(marks.filter((id) => id !== seeded.ids.first))].map((id) =>
              nameOf(seeded, id)
            ),
          };
        } finally {
          await user.close();
        }
      };
      const inbox = await measure(INBOX);
      const threads = await measure(tab);
      console.log(
        `the read marks of both pages, ${reply} reply: ${JSON.stringify({ inbox, threads })}`
      );
      if (reply === "short") {
        expect(inbox, "the Inbox marks the first thread read").toEqual({ first: true, others: [] });
      }
      expect(threads, `${tab.name} beside the Inbox`).toEqual(inbox);
    });
  }

  // SLOW(>=2s): it seeds three threads and steps on before the dwell on the Inbox and on the tab.
  test(`on ${under.name} j before the dwell is over sends no read mark for the first thread and sends the second's, on the Threads tab as on the Inbox`, async ({
    browser,
  }) => {
    const seeded = await seed();
    const measure = async (surface: Surface) => {
      const user = await asUser(browser, "alice");
      const page = await user.newPage();
      try {
        const marks: string[] = [];
        page.on("request", (request) => {
          const mark = /\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(
            new URL(request.url()).pathname
          );
          if (request.method() === "PUT" && mark?.[1] !== undefined) marks.push(mark[1]);
        });
        await holdReadMarks(page);
        await page.setViewportSize({ height: 900, width: 1440 });
        await page.goto(surface.address(seeded));
        await expect(page.locator(surface.pane).getByText(WORDS.first).first()).toBeVisible();
        await page.keyboard.press("j");
        await expect(page.locator(surface.pane).getByText(WORDS.second).first()).toBeVisible();
        await sleep(DWELL_MS + 1_500);
        return [...new Set(marks)].map((id) => nameOf(seeded, id));
      } finally {
        await user.close();
      }
    };
    const inbox = await measure(INBOX);
    const threads = await measure(tab);
    console.log(`the read marks of both pages after j: ${JSON.stringify({ inbox, threads })}`);
    expect(inbox, "the Inbox's marks after j").toEqual(["second"]);
    expect(threads, `${tab.name} beside the Inbox`).toEqual(inbox);
  });

  // SLOW(>=2s): it seeds three threads and opens both pages behind another page.
  test(`on ${under.name} arriving in a browser tab that stays in the background sends no read mark, on the Threads tab as on the Inbox`, async ({
    browser,
  }) => {
    const seeded = await seed();
    const measure = async (surface: Surface) => {
      const user = await asUser(browser, "alice");
      const page = await user.newPage();
      const front = await user.newPage();
      try {
        const marks: string[] = [];
        page.on("request", (request) => {
          const mark = /\/api\/v1\/me\/threads\/([^/]+)\/read$/.exec(
            new URL(request.url()).pathname
          );
          if (request.method() === "PUT" && mark?.[1] !== undefined) marks.push(mark[1]);
        });
        await holdReadMarks(page);
        await page.setViewportSize({ height: 900, width: 1440 });
        await front.bringToFront();
        const state = await page.evaluate(() => document.visibilityState);
        await page.goto(surface.address(seeded));
        await expect(page.locator(surface.pane).getByText(WORDS.first).first()).toBeAttached();
        await sleep(DWELL_MS + 1_500);
        const hidden = marks.map((id) => nameOf(seeded, id));
        await page.bringToFront();
        await sleep(DWELL_MS + 1_500);
        const shown = [...new Set(marks)].map((id) => nameOf(seeded, id));
        return { hidden, shown, state };
      } finally {
        await user.close();
      }
    };
    const inbox = await measure(INBOX);
    console.log(`the Inbox's page behind another reads its visibility as ${inbox.state}`);
    test.skip(
      inbox.state !== "hidden",
      `this browser keeps a page behind another visible (${inbox.state}), so no row here can hide one`
    );
    const threads = await measure(tab);
    console.log(
      `the read marks of both pages behind another: ${JSON.stringify({ inbox, threads })}`
    );
    expect(inbox, "the Inbox behind another page, then in front").toEqual({
      hidden: [],
      shown: ["first"],
      state: "hidden",
    });
    expect(threads, `${tab.name} beside the Inbox`).toEqual(inbox);
  });
}
