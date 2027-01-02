/** @stack real each row refuses or drops the read of a project's done issues and reads where the focus is, until a read answers again */
import type { Page, WebSocketRoute } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { expectFocusKept, returnToTab } from "./refused-read";
import { expect, test } from "./test";

const ROWS = 54;

async function seed(page: Page) {
  await createProject({ key: "CORE", name: "Core" });
  for (let from = 0; from < ROWS; from += 9) {
    await Promise.all(
      Array.from({ length: 9 }, async (_, at) => {
        const issue = await createIssue({
          force: true,
          project: "CORE",
          title: `Hang lantern ${from + at + 1}`,
        });
        await patchIssue(issue.key, { status: "done" });
      })
    );
  }
  const open = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    open.add(route);
    connect(route);
  });
  const state = { answer: 200 as 200 | 403 | 503 };
  await page.route(
    (url) => url.pathname === "/api/v2/issues" && url.searchParams.get("include") === "plan_facts",
    (route) =>
      state.answer === 200 || route.request().method() !== "GET"
        ? route.fallback()
        : route.fulfill({
            json: { code: state.answer === 403 ? "FORBIDDEN" : "UNAVAILABLE", error: "no" },
            status: state.answer,
          })
  );
  const has = (when: string) =>
    page
      .evaluate(() => {
        const { activeElement: on } = document;
        return on === null || on === document.body
          ? "BODY"
          : `${on.tagName} ${(on.getAttribute("aria-label") ?? on.textContent ?? "").slice(0, 60)}`;
      })
      .then((on) => console.log(`SAID ${when}: ${on}`));
  return {
    cut: async () => {
      const lost = [...open];
      open.clear();
      for (const route of lost) await route.close({ code: 1012 });
    },
    has,
    state,
  };
}

const parts = (page: Page) => ({
  gone: page.getByRole("heading", { level: 1, name: "Page not found" }),
  inbox: page.getByRole("link", { exact: true, name: "Back to inbox" }),
  line: page
    .getByRole("alert")
    .filter({ hasText: "Could not refresh the issues. Showing what was last loaded." }),
  next: page.getByRole("button", { name: /^Next/u }),
  pageNo: (n: number) => page.getByText(`Page ${n} of 2`, { exact: true }),
  row: page.getByRole("link", { name: /Hang lantern/u }).nth(2),
});

for (const [name, width] of [
  ["wide", 1280],
  ["narrow", 390],
] as const) {
  const at = `at ${width} px`;

  test(`${at} the focus on a row stays while the read of Done gets no answer, and a pressed Retry that answers leaves it off the page body`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { cut, has, state } = await seed(page);
    const { line, row } = parts(page);
    await page.goto("/projects/CORE/issues?view=done");
    await row.focus();
    state.answer = 503;
    await cut();
    await expect(line).toBeVisible();
    await has(`${name}-row-503`);
    await expect(row).toBeFocused();
    await expect(line.getByRole("button", { name: /^Retry/u })).toHaveCount(1);
    await line.getByRole("button", { name: /^Retry/u }).press("Enter");
    state.answer = 200;
    await expect(line).toHaveCount(0);
    await has(`${name}-row-retry-200`);
    await expectFocusKept(page);
  });

  test(`${at} a pressed Retry of Done that is refused puts the focus on Back to inbox, and the return to the tab brings the page and keeps the focus off the page body`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { cut, has, state } = await seed(page);
    const { gone, inbox, line, row } = parts(page);
    await page.goto("/projects/CORE/issues?view=done");
    await expect(row).toBeVisible();
    state.answer = 503;
    await cut();
    const retry = line.getByRole("button", { name: /^Retry/u });
    await retry.focus();
    await expect(retry).toBeEnabled();
    state.answer = 403;
    await page.keyboard.press("Enter");
    await expect(gone).toBeVisible();
    await has(`${name}-retry-403`);
    await expect(inbox).toBeFocused();
    state.answer = 200;
    await returnToTab(page);
    await expect(row).toBeVisible();
    await expect(gone).toHaveCount(0);
    await has(`${name}-retry-403-back`);
    await expectFocusKept(page);
  });

  test(`${at} a pressed Next page of Done that gets no answer keeps the focus and the rows, and its Retry draws the next page`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { has, state } = await seed(page);
    const { line, next, row } = parts(page);
    await page.goto("/projects/CORE/issues?view=done");
    await expect(row).toBeVisible();
    await next.focus();
    state.answer = 503;
    await page.keyboard.press("Enter");
    await expect(line).toBeVisible();
    await has(`${name}-next-503`);
    await expect(next).toBeFocused();
    await expect(row).toBeVisible();
    await line.getByRole("button", { name: /^Retry/u }).press("Enter");
    state.answer = 200;
    await expect(line).toHaveCount(0);
    await expect(page.getByRole("link", { name: /Hang lantern/u }).first()).toBeVisible();
    await has(`${name}-next-retry-200`);
    await expectFocusKept(page);
  });

  test(`${at} a pressed Next page of Done that is refused puts the focus on Back to inbox, and the return to the tab keeps it off the page body`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { has, state } = await seed(page);
    const { gone, inbox, next, row } = parts(page);
    await page.goto("/projects/CORE/issues?view=done");
    await expect(row).toBeVisible();
    await next.focus();
    state.answer = 403;
    await page.keyboard.press("Enter");
    await expect(gone).toBeVisible();
    await has(`${name}-next-403`);
    await expect(inbox).toBeFocused();
    state.answer = 200;
    await returnToTab(page);
    await expect(gone).toHaveCount(0);
    await expect(page.getByRole("link", { name: /Hang lantern/u }).first()).toBeVisible();
    await has(`${name}-next-403-back`);
    await expectFocusKept(page);
  });

  for (const answer of [403, 503] as const) {
    test(`${at} the tab Done pressed by key whose first read gets ${answer} keeps the focus off the page body, also once it answers`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 844, width });
      const { has, state } = await seed(page);
      const { gone, row } = parts(page);
      await page.goto("/projects/CORE/issues");
      const tab = page.getByRole("tab", { name: /^Done/u });
      await expect(tab).toBeVisible();
      state.answer = answer;
      await tab.focus();
      await page.keyboard.press("Enter");
      const error = page.getByRole("alert").filter({ hasText: "Could not load issues." });
      await expect(answer === 403 ? gone : error).toBeVisible({ timeout: 20_000 });
      await has(`${name}-tab-${answer}`);
      await expectFocusKept(page);
      state.answer = 200;
      if (answer === 403) await returnToTab(page);
      else await error.getByRole("button", { name: /^Retry/u }).press("Enter");
      await expect(row).toBeVisible();
      await has(`${name}-tab-${answer}-back`);
      await expectFocusKept(page);
    });
  }

  test(`${at} a refused read of Done with the focus on a row, which nobody pressed`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { cut, has, state } = await seed(page);
    const { gone, row } = parts(page);
    await page.goto("/projects/CORE/issues?view=done");
    await row.focus();
    state.answer = 403;
    await cut();
    await expect(gone).toBeVisible();
    await has(`${name}-row-403`);
    state.answer = 200;
    await returnToTab(page);
    await expect(row).toBeVisible();
    await has(`${name}-row-403-back`);
  });
}

test("the first view of Done whose read is refused shows the page that is not found, and comes back", async ({
  page,
}) => {
  const { has, state } = await seed(page);
  const { gone, row } = parts(page);
  state.answer = 403;
  await page.goto("/projects/CORE/issues?view=done");
  await expect(gone).toBeVisible();
  await has("first-403");
  state.answer = 200;
  await returnToTab(page);
  await expect(row).toBeVisible();
  await has("first-403-back");
});
