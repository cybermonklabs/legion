/** @stack real the page of a project's done issues gets no answer, and the count of an open filter is refused */
import type { WebSocketRoute } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { filterPicker } from "./filters";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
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

const DONE = "/projects/CORE/issues?view=done";
const focusOf = (page: Page) =>
  page.evaluate(() => {
    const { activeElement: on } = document;
    return on === null || on === document.body
      ? "BODY"
      : `${on.tagName} ${on.getAttribute("aria-label") ?? on.textContent?.slice(0, 40)}`;
  });

for (const refusal of [403, 404] as const) {
  for (const order of ["the page fails first", "the filter is open first"] as const) {
    test(`Done that stays after a 503 goes once the count of an open filter is refused with ${refusal}, ${order}`, async ({
      page,
    }) => {
      const cut = await cutter(page);
      await createProject({ key: "CORE", name: "Core" });
      for (const title of ["Hang lantern 1", "Hang lantern 2"]) {
        const issue = await createIssue({ force: true, project: "CORE", title });
        await patchIssue(issue.key, { status: "done" });
      }
      const state = { list: 200, page: 200 };
      const asked: string[] = [];
      await page.route(
        ({ pathname }) => /^\/api\/v[12]\/issues$/u.test(pathname),
        async (route) => {
          const url = new URL(route.request().url());
          if (route.request().method() !== "GET") return route.fallback();
          const list = url.pathname === "/api/v1/issues";
          const status = list ? state.list : state.page;
          asked.push(`${url.pathname.slice(5, 7)} ${status}`);
          if (list && status !== 200) await new Promise((done) => setTimeout(done, 1500));
          return status === 200
            ? route.fallback()
            : route.fulfill({
                json: { code: status === 503 ? "UNAVAILABLE" : "PROJECT_NOT_FOUND", error: "no" },
                status,
              });
        }
      );
      await page.goto(DONE);
      const row = page.getByRole("link", { name: /^CORE-\d+ Hang lantern 1/u });
      await expect(row).toBeVisible();
      await page.waitForTimeout(1500);
      const line = page.getByRole("alert").filter({ hasText: "Could not refresh" });
      const filter = filterPicker(page, "Labels");
      const open = async () => {
        await filter.focus();
        await page.keyboard.press("Enter");
        await expect(page.getByRole("listbox")).toBeVisible();
      };
      if (order === "the filter is open first") {
        await open();
        await page.waitForTimeout(1500);
      }
      state.page = 503;
      if (order === "the filter is open first") state.list = refusal;
      await cut();
      if (order === "the page fails first") {
        await expect(line.first()).toBeVisible();
        await expect(row).toBeVisible();
        await page.waitForTimeout(1200);
        state.list = refusal;
        await open();
      }
      const gone = page.getByRole("heading", { level: 1, name: "Page not found" });
      const went = await gone.waitFor({ timeout: 10_000 }).then(
        () => "gone",
        () => "stays"
      );
      console.log(
        `SAID mixed-${refusal}-${order.replaceAll(" ", "-")} ${went} | rows ${await row.count()} | focus ${await focusOf(page)} | asked ${asked.join(",")}`
      );
      await expect(gone).toBeVisible({ timeout: 1000 });
      await expect(row).toHaveCount(0);
      await expect(page.getByText("Hang lantern")).toHaveCount(0);
    });
  }
}
