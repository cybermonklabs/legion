/** @stack real the action is a write; the server's search answer; the server's search hits */
import { setTimeout as sleep } from "node:timers/promises";

import { issueSearchIn, openAgents, plannerMention, seedAgents, shownAgentRows } from "./agents";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { listTrigger } from "./filters";
import { nextFrames } from "./frames";
import { inboxSearchBox } from "./inbox-filter";
import { modKey, openIssue } from "./keyboard-palette";
import { searchable, searchPath } from "./search";
import { devices, expect, test } from "./test";
import { asUser } from "./users";

test("the palette lists the issue page's actions, guarded like their buttons, and runs one", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Palette actions" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Palette actions");
    await page.keyboard.press(`${await modKey(page)}+k`);

    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    const actions = dialog.getByRole("group", { name: "Actions" });
    await expect(actions).toBeVisible();
    await expect(page.getByText("Type at least 2 characters")).toBeVisible();

    const close = actions.getByRole("option", { name: "Close issue" });
    await expect(close).toBeVisible();
    await expect(close.locator("kbd")).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Create issue" }).locator("kbd")).toHaveText([
      "c",
    ]);
    await expect(actions.getByRole("option", { name: "Set priority level P2" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Reopen issue" })).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Go to Artifacts" })).toHaveCount(1);
    for (const absent of ["Search and actions", "Search"]) {
      await expect(actions.getByRole("option", { exact: true, name: absent })).toHaveCount(0);
    }

    const rows = dialog.getByRole("option");
    const firstId = await rows.first().getAttribute("id");
    expect(firstId).not.toBeNull();
    await expect(input).toHaveAttribute("aria-activedescendant", firstId as string);
    await input.press("ArrowDown");
    await expect(input).not.toHaveAttribute("aria-activedescendant", firstId as string);
    await input.press("ArrowUp");
    await expect(input).toHaveAttribute("aria-activedescendant", firstId as string);

    const closeId = await close.getAttribute("id");
    await expect(rows.first()).toBeVisible();
    await expect(close).toBeVisible();
    const ids = await rows.evaluateAll((options) => options.map((option) => option.id));
    const closeIndex = ids.indexOf(closeId ?? "");
    expect(closeIndex).toBeGreaterThanOrEqual(0);
    for (let step = 0; step < closeIndex; step += 1) {
      await input.press("ArrowDown");
    }
    await expect(input).toHaveAttribute("aria-activedescendant", closeId as string);
    await input.press("Enter");
    await expect(dialog).toHaveCount(0);
    await expect.poll(() => getIssue(issue.key).then((read) => read.status)).toBe("done");

    await page.reload();
    await expect(page.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(actions.getByRole("option", { name: "Reopen issue" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Close issue" })).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Set priority level P2" })).toHaveCount(0);

    await actions.getByRole("option", { name: "Reopen issue" }).click();
    await expect(dialog).toHaveCount(0);
    await expect.poll(() => getIssue(issue.key).then((read) => read.status)).toBe("backlog");

    await expect(listTrigger(page, `Priority level of ${issue.key}`)).toBeEnabled();
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    await input.fill("priority p2");
    const setP2 = actions.getByRole("option", { name: "Set priority level P2" });
    await expect(actions.getByRole("option")).toHaveCount(1);
    await expect(dialog.getByText('No results for "priority p2"')).toBeVisible();
    await expect(input).not.toHaveAttribute("aria-activedescendant");
    await input.press("Enter");
    await expect(dialog).toBeVisible();
    await input.press("ArrowDown");
    await expect(input).toHaveAttribute(
      "aria-activedescendant",
      (await setP2.getAttribute("id")) as string
    );
    await input.press("Enter");
    await expect(dialog).toHaveCount(0);
    await expect(listTrigger(page, `Priority level of ${issue.key}`)).toHaveAccessibleName(
      `Priority level of ${issue.key} P2`
    );
    await expect.poll(() => getIssue(issue.key).then((read) => read.priority)).toBe(2);
  } finally {
    await context.close();
  }
});

test("a press on a heading of the Search list leaves the cursor in the field", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Press on a heading" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Press on a heading");
    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = dialog.getByRole("combobox", { name: "Search" });
    await expect(input).toBeFocused();
    await dialog.getByText("Actions", { exact: true }).click();
    await expect(input).toBeFocused();
    await page.keyboard.type("close");
    await expect(input).toHaveValue("close");
  } finally {
    await context.close();
  }
});

test("stop-word searches show empty results without Retry", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Stop word search" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Stop word search");
    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });

    for (const query of ["down", "up", "is", "the"]) {
      await page.keyboard.press(`${await modKey(page)}+k`);
      await input.fill(query);
      await expect(dialog.getByText(`No results for "${query}"`)).toBeVisible();
      await expect(dialog.getByRole("alert")).toHaveCount(0);
      await expect(dialog.getByRole("button", { name: "Retry" })).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
    }
  } finally {
    await context.close();
  }
});

test("/ opens the same bar, and a query that is no action's start lists the hits above the actions", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Astrolabe issue calibration" });
  await searchable("astrolabe", "issue", issue.key);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Astrolabe issue calibration");

    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    const actions = dialog.getByRole("group", { name: "Actions" });

    await page.keyboard.press("/");
    await expect(dialog).toBeVisible();
    await expect(actions.getByRole("option", { name: "Close issue" })).toHaveCount(1);
    await input.fill("astrolabe");
    await expect(dialog.getByRole("option")).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    await page.keyboard.press("/");
    await expect(input).toHaveValue("");
    await expect(actions.getByRole("option", { name: "Close issue" })).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    const statusWrites: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
      ) {
        statusWrites.push(request.postData() ?? "");
      }
    });
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(input).toHaveValue("");
    await input.fill("issue");
    const options = dialog.getByRole("option");
    await expect(options.first()).toHaveAttribute("id", /^search-option-issue-/);
    await expect(actions.getByRole("option", { name: "Close issue" })).toBeVisible();
    await expect(options.last()).toHaveAttribute("id", /^search-option-action-/);
    await expect(input).toHaveAttribute("aria-activedescendant", /^search-option-issue-/);
    await input.press("Enter");
    await expect(dialog).toHaveCount(0);
    await expect(
      page
        .getByTestId("issue-header")
        .getByRole("heading", { level: 1, name: "Astrolabe issue calibration" })
    ).toBeVisible();
    await expect(page.getByRole("button", { exact: true, name: "Close issue" })).toBeVisible();
    expect(statusWrites).toEqual([]);
    expect((await getIssue(issue.key)).status).not.toBe("done");
  } finally {
    await context.close();
  }
});

test("a query that holds a card move further in moves no card on Enter", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "Board query one" });
  const second = await createIssue({ project: "CORE", title: "Board query two" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const writes: string[] = [];
    page.on("request", (request) => {
      if (request.method() !== "GET" && new URL(request.url()).pathname.startsWith("/api/")) {
        writes.push(`${request.method()} ${new URL(request.url()).pathname}`);
      }
    });
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/projects/CORE/issues");
    await page.getByRole("button", { name: "Board" }).click();
    await expect(page.locator(`[data-board-card="${first.key}"]`)).toBeVisible();
    await expect(page.locator(`[data-board-card="${second.key}"]`)).toBeVisible();
    const card = page.locator("[data-board-card]").first();
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(card).toBeFocused();

    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    const actions = dialog.getByRole("group", { name: "Actions" });
    for (const [query, move] of [
      ["status", "Move card to the next status"],
      ["down", "Move card down"],
    ] as const) {
      await page.keyboard.press(`${await modKey(page)}+k`);
      await input.fill(query);
      await expect(actions.getByRole("option", { name: move })).toHaveCount(1);
      await expect(dialog.getByText("Searching…")).toHaveCount(0);
      await expect(input).not.toHaveAttribute("aria-activedescendant");
      await input.press("Enter");
      await expect(dialog).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(card).toBeFocused();
    }

    const release = Promise.withResolvers<void>();
    let held = 0;
    await page.route(searchPath, async (route) => {
      held += 1;
      await release.promise;
      await route.continue();
    });
    await page.keyboard.press(`${await modKey(page)}+k`);
    await input.fill("next");
    const nextMove = actions.getByRole("option", { name: "Move card to the next status" });
    await expect(nextMove).toHaveCount(1);
    await input.press("ArrowDown");
    await input.press("Enter");
    await expect(dialog).toBeVisible();
    expect(writes).toEqual([]);
    await expect.poll(() => held).toBeGreaterThan(0);
    await input.press("ArrowDown");
    await input.press("Enter");
    await expect(dialog).toBeVisible();
    await expect(input).not.toHaveAttribute("aria-activedescendant");
    release.resolve();
    await expect(dialog.getByText("Searching…")).toHaveCount(0);
    await expect(input).not.toHaveAttribute("aria-activedescendant");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(card).toBeFocused();
    expect(writes).toEqual([]);
    const [after, other] = await Promise.all([getIssue(first.key), getIssue(second.key)]);
    expect(after.status).toBe(first.status);
    expect(other.status).toBe(second.status);
  } finally {
    await context.close();
  }
});

test("a header write in flight withdraws the rows whose buttons it disables", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "In-flight guard" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const release = Promise.withResolvers<void>();
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() === "PATCH") {
        await release.promise;
      }
      await route.continue();
    });
    await openIssue(page, issue.key, "In-flight guard");

    const closeButton = page.getByRole("button", { name: "Close issue" });
    await closeButton.click();
    await expect(closeButton).toBeDisabled();
    await expect(listTrigger(page, `Priority level of ${issue.key}`)).toBeDisabled();

    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(actions.getByRole("option", { name: "Go to Inbox" })).toBeVisible();
    await expect(actions.getByRole("option", { name: "Close issue" })).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Set priority level P2" })).toHaveCount(0);
    release.resolve();
  } finally {
    await context.close();
  }
});

test("a Set priority row the server refuses is reported by the header, in the digit key's one failure", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refused palette priority" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openIssue(page, issue.key, "Refused palette priority");
    let patches = 0;
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      patches += 1;
      await route.fulfill({
        body: JSON.stringify({ code: "ISSUE_INPUT", error: "Dispatch refused the priority" }),
        contentType: "application/json",
        status: 400,
      });
    });

    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    await dialog
      .getByRole("group", { name: "Actions" })
      .getByRole("option", { name: "Set priority level P2" })
      .click();
    await expect(dialog).toHaveCount(0);

    const header = page.getByTestId("issue-header");
    const priority = listTrigger(header, `Priority level of ${issue.key}`);
    const failure = header.getByRole("alert").filter({ hasText: "Dispatch refused the priority" });
    await expect(failure).toBeVisible();
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} No priority level`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
    expect(patches).toBe(1);

    await page.locator("body").focus();
    await page.keyboard.press("3");
    await expect.poll(() => patches).toBe(2);
    await expect(failure).toHaveCount(1);
    await expect(priority).toHaveAccessibleName(`Priority level of ${issue.key} No priority level`);
  } finally {
    await context.close();
  }
});

test("the Agents page offers a row's picker, which then commits a keyboard pick on Enter", async ({
  browser,
}) => {
  await seedAgents();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openAgents(page);
    const row = shownAgentRows(page).nth(0);
    await page.keyboard.press("j");
    await expect(row).toBeFocused();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const actions = dialog.getByRole("group", { name: "Actions" });
    for (const offered of [
      "Message the focused agent",
      "Pick an issue for the message",
      "Pin or unpin the focused agent",
    ]) {
      await expect(actions.getByRole("option", { name: offered })).toHaveCount(1);
    }
    for (const absent of ["Next agent", "Previous agent", "Select or deselect the focused agent"]) {
      await expect.soft(actions.getByRole("option", { name: absent })).toHaveCount(0);
    }

    const input = page.getByRole("combobox", { name: "Search" });
    await input.fill("pick an issue");
    await expect(actions.getByRole("option")).toHaveCount(1);
    await input.press("Enter");
    await expect(dialog).toHaveCount(0);

    const picker = issueSearchIn(row);
    const toggle = row.getByRole("button", { name: "Choose issue" });
    await expect(picker).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("ArrowDown");
    await expect(picker).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(toggle).toContainText("CORE-2");
    const field = row.getByRole("textbox", { name: "Comment" });
    await expect(field).toBeFocused();
    await expect(field).toHaveValue(`${plannerMention} `);
  } finally {
    await context.close();
  }
});

test("hits that arrive after the reader has arrowed keep the highlight on the row they chose", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Go held search" });
  await searchable("go to", "issue", issue.key);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const release = Promise.withResolvers<void>();
    let held = 0;
    await page.route(searchPath, async (route) => {
      held += 1;
      await release.promise;
      await route.continue();
    });
    await openIssue(page, issue.key, "Go held search");
    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    const rows = dialog.getByRole("group", { exact: true, name: "Actions" }).getByRole("option");
    await input.fill("go to");
    const documents = rows.filter({ hasText: "Go to Artifacts" });
    await expect(documents).toHaveCount(1);
    await expect(rows.filter({ hasNotText: /^Go to / })).toHaveCount(0);
    await expect(rows.first()).toBeVisible();
    const documentsId = await documents.getAttribute("id");
    const ids = await rows.evaluateAll((options) => options.map((option) => option.id));
    await expect(input).toHaveAttribute("aria-activedescendant", ids[0] ?? "");
    for (let step = 0; step < ids.indexOf(documentsId ?? ""); step += 1) {
      await input.press("ArrowDown");
    }
    await expect(input).toHaveAttribute("aria-activedescendant", documentsId as string);
    await expect.poll(() => held).toBeGreaterThan(0);

    release.resolve();
    await expect(dialog.getByRole("option", { name: /Go held search/ })).toHaveCount(1);
    await expect(input).toHaveAttribute("aria-activedescendant", documentsId as string);
    await input.press("Enter");
    await expect(page).toHaveURL(/\/projects\/CORE\/documents$/);
  } finally {
    await context.close();
  }
});

test("an arrow pressed before the search answers reaches no action the query finds mid-label", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Arrow before the issue search" });
  await patchIssue(issue.key, { status: "in_progress" });
  await searchable("issue", "issue", issue.key);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const statusWrites: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
      ) {
        statusWrites.push(request.postData() ?? "");
      }
    });
    const release = Promise.withResolvers<void>();
    let held = 0;
    await page.route(searchPath, async (route) => {
      held += 1;
      await release.promise;
      await route.continue();
    });
    await openIssue(page, issue.key, "Arrow before the issue search");
    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    await input.fill("issue");
    await expect(dialog.getByRole("option", { name: "Close issue" })).toHaveCount(1);
    await input.press("ArrowDown");
    await input.press("Enter");
    await expect(dialog).toBeVisible();
    expect(statusWrites).toEqual([]);
    await expect.poll(() => held).toBeGreaterThan(0);
    await input.press("ArrowDown");
    await input.press("Enter");
    await expect(dialog).toBeVisible();
    await expect(input).not.toHaveAttribute("aria-activedescendant");

    release.resolve();
    await expect(dialog.getByRole("option").first()).toHaveAttribute("id", /^search-option-issue-/);
    await expect(input).toHaveAttribute("aria-activedescendant", /^search-option-issue-/);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole("button", { exact: true, name: "Close issue" })).toBeVisible();
    expect(statusWrites).toEqual([]);
    expect((await getIssue(issue.key)).status).toBe("in_progress");
  } finally {
    await context.close();
  }
});

test("a stale answer refreshing for the same query keeps the arrows off the actions it finds mid-label", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Stale answer for an issue search" });
  await patchIssue(issue.key, { status: "in_progress" });
  await searchable("issue", "issue", issue.key);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const statusWrites: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
      ) {
        statusWrites.push(request.postData() ?? "");
      }
    });
    await page.clock.install();
    await openIssue(page, issue.key, "Stale answer for an issue search");
    const dialog = page.getByRole("dialog", { name: "Search" });
    const input = page.getByRole("combobox", { name: "Search" });
    const hit = dialog.getByRole("option").first();

    await page.keyboard.press(`${await modKey(page)}+k`);
    await input.fill("issue");
    await expect(hit).toHaveAttribute("id", /^search-option-issue-/);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    await page.clock.fastForward("00:31");
    const release = Promise.withResolvers<void>();
    let held = 0;
    await page.route(searchPath, async (route) => {
      held += 1;
      await release.promise;
      await route.continue();
    });
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    await input.fill("issue");
    await expect.poll(() => held).toBeGreaterThan(0);
    await expect(hit).toHaveAttribute("id", /^search-option-issue-/);
    await expect(input).toHaveAttribute("aria-activedescendant", /^search-option-issue-/);
    await input.press("ArrowDown");
    await expect(input).toHaveAttribute("aria-activedescendant", /^search-option-issue-/);
    release.resolve();
    await input.press("Enter");
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole("button", { exact: true, name: "Close issue" })).toBeVisible();
    expect(statusWrites).toEqual([]);
    expect((await getIssue(issue.key)).status).toBe("in_progress");
  } finally {
    await context.close();
  }
});

test("a row whose control has gone since the palette opened does nothing", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Stale row" });
  await patchIssue(issue.key, { status: "done" });
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    let patches = 0;
    page.on("request", (request) => {
      if (request.method() === "PATCH" && request.url().endsWith(`/api/v1/issues/${issue.key}`)) {
        patches += 1;
      }
    });
    await openIssue(page, issue.key, "Stale row");
    await expect(page.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const reopen = dialog
      .getByRole("group", { name: "Actions" })
      .getByRole("option", { name: "Reopen issue" });
    await expect(reopen).toBeVisible();

    await patchIssue(issue.key, { status: "in_progress" }, { login: "bob" });
    await expect(
      page.locator('[data-testid="issue-header"] button[aria-label="Reopen issue"]')
    ).toHaveCount(0);

    await reopen.click();
    await expect(dialog).toHaveCount(0);
    await sleep(100);
    expect((await getIssue(issue.key)).status).toBe("in_progress");
    expect(patches).toBe(0);
  } finally {
    await context.close();
  }
});

test("under a Mac's user agent Control+K in the Inbox's search box opens no bar and the box keeps the focus, and Cmd+K opens the bar", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice", {
    userAgent: devices["Desktop Safari"].userAgent,
  });
  try {
    const page = await context.newPage();
    await page.goto("/");
    expect(await modKey(page), "the page's user agent names no Mac").toBe("Meta");
    const box = inboxSearchBox(page);
    await box.focus();
    await expect(box).toBeFocused();
    const bar = page.getByRole("dialog", { name: "Search" });

    await page.keyboard.press("Control+k");
    await nextFrames(page);
    await expect(bar, "Control+K opened the bar under a Mac's user agent").toHaveCount(0);
    await expect(box, "Control+K took the focus from the search box").toBeFocused();

    await page.keyboard.press("Meta+k");
    await expect(bar, "Cmd+K opened no bar under a Mac's user agent").toBeVisible();
  } finally {
    await context.close();
  }
});

test("under a user agent that names no Mac Control+K in the Inbox's search box opens the bar", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    expect(await modKey(page), "the project's user agent names a Mac").toBe("Control");
    const box = inboxSearchBox(page);
    await box.focus();
    await expect(box).toBeFocused();

    await page.keyboard.press("Control+k");
    await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
  } finally {
    await context.close();
  }
});
