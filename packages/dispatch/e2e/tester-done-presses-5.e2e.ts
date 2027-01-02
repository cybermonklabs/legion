/** @stack real each press that asks for a new page of a project's done issues gets a late refusal, and reads where the focus is */
import type { WebSocketRoute } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { filterPicker, listOf, listTrigger } from "./filters";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { expectFocusKept, returnToTab } from "./refused-read";
import { expect, type Page, test } from "./test";

async function cutter(page: Page): Promise<() => Promise<void>> {
  const open = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    open.add(route);
    connect(route);
  });
  return async () => {
    const lost = [...open];
    open.clear();
    for (const route of lost) await route.close({ code: 1012 });
  };
}

const ROWS = 54;
const pagerOf = (page: Page) => page.getByTestId("issues-table-pager");
const rows = (page: Page) => page.getByRole("link", { name: /^CORE-\d+ Hang lantern/u });
const tab = (page: Page, name: "Done" | "Open") =>
  page.getByRole("tab", { name: new RegExp(`^${name}`, "u") });
const step = (page: Page, name: "Next" | "Previous") =>
  pagerOf(page)
    .getByRole("button")
    .filter({ hasText: new RegExp(name, "u") });
const sortOf = (page: Page, name: string) =>
  page
    .getByRole("columnheader")
    .filter({ hasText: new RegExp(`^${name}`, "u") })
    .getByRole("button")
    .first();
const press = async (page: Page, control: ReturnType<typeof tab>, by: "key" | "mouse") => {
  if (by === "mouse") return control.click();
  await control.focus();
  return page.keyboard.press("Enter");
};

async function seed(page: Page, many: number) {
  await createProject({ key: "CORE", name: "Core" });
  for (let from = 0; from < many; from += 9) {
    await Promise.all(
      Array.from({ length: Math.min(9, many - from) }, async (_, at) => {
        const issue = await createIssue({
          force: true,
          project: "CORE",
          title: `Hang lantern ${from + at + 1}`,
        });
        await patchIssue(issue.key, { status: "done" });
      })
    );
  }
  await createIssue({ force: true, project: "CORE", title: "Hang lantern open" });
  const state = {
    answer: 200 as 200 | 403,
    asked: [] as string[],
    late: 0,
    only: undefined as string | undefined,
    out: 0,
  };
  await page.route(
    ({ pathname }) =>
      /^\/api\/v[12]\/issues$/u.test(pathname) || pathname.includes("dashboard-builds"),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const url = new URL(route.request().url());
      const { answer, late } = state;
      const builds = url.pathname.includes("dashboard-builds");
      state.out += 1;
      if (late > 0) {
        state.asked.push(
          builds ? "builds" : `${url.pathname.slice(5, 7)}${url.search.slice(0, 60)}`
        );
        await new Promise((done) => setTimeout(done, builds ? 300 : late));
      }
      state.out -= 1;
      return builds ||
        answer === 200 ||
        (state.only !== undefined && !url.search.includes(state.only))
        ? route.fallback()
        : route.fulfill({ json: { code: "FORBIDDEN", error: "not yours" }, status: 403 });
    }
  );
  return state;
}

interface Press {
  readonly at: "/projects/CORE/issues" | "/projects/CORE/issues?view=done";
  readonly before?: (page: Page) => Promise<void>;
  readonly does: (page: Page, by: "key" | "mouse") => Promise<unknown>;
  readonly lands?: "Back to inbox" | "the tab Open";
  readonly only?: string;
  readonly readsNothing?: boolean;
  readonly rows?: number;
  readonly widths: readonly number[];
}

const OPEN = "/projects/CORE/issues";
const DONE = "/projects/CORE/issues?view=done";

const PRESSES: Record<string, Press> = {
  "the tab Done": {
    at: OPEN,
    does: (page, by) => press(page, tab(page, "Done"), by),
    widths: [1280, 390],
  },
  "the tab Open": {
    at: DONE,
    does: (page, by) => press(page, tab(page, "Open"), by),
    lands: "the tab Open",
    widths: [1280, 390],
  },
  "a sort by Title": {
    at: DONE,
    does: (page, by) => press(page, sortOf(page, "Title"), by),
    widths: [1280],
  },
  "a sort by Title whose list answers and whose plans are refused": {
    at: DONE,
    does: (page, by) => press(page, sortOf(page, "Title"), by),
    only: "plan_facts",
    widths: [1280],
  },
  "a page size": {
    at: DONE,
    does: async (page, by) => {
      const size = listTrigger(pagerOf(page), "Rows per page");
      await press(page, size, by);
      const option = listOf(size).getByRole("option", { exact: true, name: "100 per page" });
      if (by === "mouse") return option.click();
      await expect(option).toBeVisible();
      await page.keyboard.press("ArrowDown");
      return page.keyboard.press("Enter");
    },
    rows: ROWS,
    widths: [1280, 390],
  },
  "Next page": {
    at: DONE,
    does: (page, by) => press(page, step(page, "Next"), by),
    rows: ROWS,
    widths: [1280, 390],
  },
  "Previous page": {
    at: DONE,
    before: async (page) => {
      await step(page, "Next").click();
      await expect(rows(page)).toHaveCount(ROWS - 50);
    },
    does: (page, by) => press(page, step(page, "Previous"), by),
    readsNothing: true,
    rows: ROWS,
    widths: [1280],
  },
};

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const { activeElement: on } = document;
    return on === null || on === document.body
      ? "BODY"
      : `${on.tagName} ${on.getAttribute("aria-label") ?? on.textContent?.slice(0, 40)}`;
  });

for (const [
  name,
  { at, before, does, lands = "Back to inbox", rows: many = 2, widths },
] of Object.entries(PRESSES)) {
  if (PRESSES[name]?.readsNothing) continue;
  for (const width of widths) {
    for (const by of ["key", "mouse"] as const) {
      test(`at ${width} px ${name} by ${by}, whose read answers 403 after 1,100 ms, gives the focus to ${lands}`, async ({
        page,
      }) => {
        await page.setViewportSize({ height: 844, width });
        const state = await seed(page, many);
        await page.goto(at);
        await expect(rows(page).first()).toBeVisible();
        await before?.(page);
        await page.waitForTimeout(400);
        state.only = PRESSES[name]?.only;
        state.answer = 403;
        state.late = 1100;
        await does(page, by);
        const during = await focusOf(page);
        const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
        const place = lands === "the tab Open" ? tab(page, "Open") : back;
        if (lands === "the tab Open") {
          await expect(
            page.getByRole("alert").filter({ hasText: "Could not load issues." })
          ).toBeVisible();
        } else {
          await expect(back).toBeVisible();
        }
        await page.waitForTimeout(100);
        console.log(
          `SAID ${name.replaceAll(" ", "-")}-${width}-${by} during ${during} | after ${await focusOf(page)} | asked ${JSON.stringify(state.asked)}`
        );
        await expect(place).toBeFocused({ timeout: 1000 });
        await page.waitForTimeout(400);
        await expect.poll(() => state.out).toBe(0);
        await page.waitForTimeout(1200);
        state.answer = 200;
        state.late = 0;
        await returnToTab(page);
        await expect(rows(page).first()).toBeVisible();
        await expect(back).toHaveCount(0);
        await page.waitForTimeout(300);
        console.log(`SAID ${name.replaceAll(" ", "-")}-${width}-${by} back ${await focusOf(page)}`);
        await expectFocusKept(page);
      });
    }
  }
}

for (const [name, { at, before, does, rows: many = 2 }] of Object.entries(PRESSES)) {
  if (!PRESSES[name]?.readsNothing)
    test(`${name} by key, when the reader moves to the sidebar before the 403 comes, leaves the focus there`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 844, width: 1280 });
      const state = await seed(page, many);
      await page.goto(at);
      await expect(rows(page).first()).toBeVisible();
      await before?.(page);
      await page.waitForTimeout(400);
      state.only = PRESSES[name]?.only;
      state.answer = 403;
      state.late = 1100;
      await does(page, "key");
      const link = page
        .getByRole("navigation")
        .getByRole("link", { name: /^Inbox/u })
        .first();
      await link.focus();
      await expect(
        page
          .getByRole("link", { exact: true, name: "Back to inbox" })
          .or(page.getByRole("alert").filter({ hasText: "Could not load issues." }))
      ).toBeVisible();
      await page.waitForTimeout(500);
      console.log(`SAID moved-${name.replaceAll(" ", "-")} ${await focusOf(page)}`);
      await expect(link).toBeFocused();
    });

  test(`${name} by key, whose read answers after 1,100 ms, keeps the focus in the page`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const state = await seed(page, many);
    await page.goto(at);
    await expect(rows(page).first()).toBeVisible();
    await before?.(page);
    await page.waitForTimeout(400);
    state.late = 1100;
    await does(page, "key");
    const during = await focusOf(page);
    await page.waitForTimeout(2200);
    await expect(rows(page).first()).toBeVisible();
    console.log(
      `SAID answered-${name.replaceAll(" ", "-")} during ${during} | after ${await focusOf(page)} | asked ${JSON.stringify(state.asked)}`
    );
    await expectFocusKept(page);
  });
}

test("the filter Labels opened in Done, whose read answers 403 after 1,100 ms with the panel open, keeps the focus off the page body", async ({
  page,
}) => {
  await page.setViewportSize({ height: 844, width: 1280 });
  const state = await seed(page, 2);
  await page.goto(DONE);
  await expect(rows(page).first()).toBeVisible();
  await page.waitForTimeout(400);
  const filter = filterPicker(page, "Labels");
  state.answer = 403;
  state.late = 1100;
  await press(page, filter, "key");
  await page.waitForTimeout(200);
  const opened = await focusOf(page);
  await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeVisible();
  await page.waitForTimeout(300);
  console.log(
    `SAID filter opened ${opened} | after ${await focusOf(page)} | asked ${JSON.stringify(state.asked)}`
  );
  await expectFocusKept(page);
});

test("a standing page of Done that is refused in the background, with the focus on a row, moves the focus to nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 844, width: 1280 });
  const cut = await cutter(page);
  const state = await seed(page, 2);
  await page.goto(DONE);
  await expect(rows(page).first()).toBeVisible();
  await rows(page).first().focus();
  await page.waitForTimeout(1500);
  state.answer = 403;
  state.late = 50;
  await cut();
  const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
  await expect(back).toBeVisible();
  await page.waitForTimeout(500);
  console.log(`SAID background ${await focusOf(page)} | asked ${JSON.stringify(state.asked)}`);
  expect(await focusOf(page), "nothing moves the focus").toBe("BODY");
});

test("the filter's box of Done with typed text, whose read answers 403 after 1,100 ms, moves the focus to nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 844, width: 1280 });
  const state = await seed(page, 2);
  await page.goto(DONE);
  await expect(rows(page).first()).toBeVisible();
  await page.waitForTimeout(400);
  state.answer = 403;
  state.late = 1100;
  await press(page, filterPicker(page, "Labels"), "key");
  await expect
    .poll(() => page.evaluate(() => document.activeElement?.matches("input, [role='combobox']")))
    .toBe(true);
  await page.keyboard.type("lan");
  await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeVisible();
  await page.waitForTimeout(500);
  console.log(`SAID typed ${await focusOf(page)} | asked ${JSON.stringify(state.asked)}`);
  expect(await focusOf(page), "nothing moves the focus").toBe("BODY");
});
