/** @stack real the close commits a label write and the row waits for the server's answer to reach
 *  the header before it reads focus again; the server also moves the issue to Done under an open
 *  page, while the case holds the one write of the labels */
import type { Browser, Locator } from "@playwright/test";
import { createIssue, createProject, patchIssue } from "./api";
import { afterPress, expectFocus, untilRoutesSeeRequests } from "./held-press";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const issueAddress = (key: string) => (url: URL) => url.pathname === `/api/v1/issues/${key}`;

async function openLabels(browser: Browser, which: "new" | "old") {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ labels: ["urgent"], project: "CORE", title: "Buy the lanterns" });
  const { key } = await createIssue({
    labels: ["night"],
    project: "CORE",
    spec: "The plan.",
    title: "Hang the lanterns",
  });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  if (which === "new") await withIssuePage(context, "alice");
  const page = await context.newPage();
  await page.goto(`/issues/${key}`);
  await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
  if (which === "new") await openDetails(page);
  const trigger = page.getByRole("button", { exact: true, name: "Edit labels" });
  await expect(trigger).toBeVisible();
  return { context, key, page, trigger };
}

async function pickLabel(page: Page, trigger: Locator, label: string): Promise<void> {
  await trigger.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("option", { name: label })).toBeVisible();
  await page.keyboard.type(label);
  await expect(page.getByRole("option")).toHaveCount(1);
  await page.keyboard.press("Enter");
}

async function becomeDone(page: Page, key: string): Promise<void> {
  await patchIssue(key, { status: "done" });
  await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toHaveCount(0);
}

test("Escape after picking a label leaves focus on the labels trigger", async ({ browser }) => {
  await createProject({ key: "SCR", name: "Scratch" });
  const issue = await createIssue({ project: "SCR", title: "Labels focus row", labels: ["bug"] });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    const labels = page.getByTestId("issue-labels");
    await expect(labels.getByText("bug", { exact: true })).toBeVisible();
    const trigger = page.getByRole("button", { name: "Edit labels" });
    await trigger.click();
    await page.getByRole("option", { name: "bug" }).click();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await expect(labels.getByText("bug", { exact: true })).toHaveCount(0);
    await expect(trigger).toBeFocused();
  } finally {
    await context.close();
  }
});

for (const which of ["new", "old"] as const) {
  for (const removes of [true, false]) {
    // SLOW(>=2s): an issue page is drawn, one write is held, and a live event changes the issue.
    test(`${which} issue page: the labels' button keeps the focus while ${removes ? "a label is taken off" : "a label is added"}, when the issue becomes Done meanwhile, and once the save has ended`, async ({
      browser,
    }) => {
      const { context, key, page, trigger } = await openLabels(browser, which);
      try {
        const writes: Route[] = [];
        await page.route(issueAddress(key), async (route) => {
          if (route.request().method() === "GET") return route.fallback();
          writes.push(route);
        });
        await untilRoutesSeeRequests(page);
        const button = await trigger.elementHandle();
        if (button === null) throw new Error("the page draws no labels' button");
        await pickLabel(page, trigger, removes ? "night" : "urgent");
        await page.keyboard.press("Escape");
        await expect.poll(() => writes.length).toBe(1);
        await afterPress(page);
        await expectFocus(button, { message: "while the labels are saved", timeout: 2_000 });

        await becomeDone(page, key);
        await afterPress(page);
        await expectFocus(button, { message: "once the issue is Done", timeout: 2_000 });

        const [write] = writes;
        if (write === undefined) throw new Error("no write of the labels");
        await write.fulfill({ response: await write.fetch() });
        await expect(page.getByText(/^Saving labels/u)).toHaveCount(0);
        await afterPress(page);
        await expectFocus(button, { message: "once the save has ended", timeout: 2_000 });
      } finally {
        await context.close();
      }
    });
  }

  // SLOW(>=2s): an issue page is drawn, a list is opened, and a live event changes the issue.
  test(`${which} issue page: an open list of labels with an unsaved pick closes when the issue becomes Done, saves nothing, and leaves the focus on the labels' button, which opens the list of what can be taken off`, async ({
    browser,
  }) => {
    const { context, key, page, trigger } = await openLabels(browser, which);
    try {
      const writes: string[] = [];
      page.on("request", (request) => {
        if (request.method() === "PATCH" && issueAddress(key)(new URL(request.url()))) {
          writes.push(request.postData() ?? "");
        }
      });
      await pickLabel(page, trigger, "urgent");
      await becomeDone(page, key);
      await expect(page.getByRole("option")).toHaveCount(0);
      await afterPress(page);
      await expect(trigger).toBeFocused();
      expect(writes).toEqual([]);

      await page.keyboard.press("Enter");
      await expect(page.getByRole("option", { name: "night" })).toBeVisible();
      await expect(page.getByRole("option", { name: "urgent" })).toHaveCount(0);
    } finally {
      await context.close();
    }
  });
}
