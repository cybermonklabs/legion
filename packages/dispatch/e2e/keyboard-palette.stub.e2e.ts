/** @stack stub
 *  The command palette as the page draws it: which rows a route offers, where the arrows go,
 *  what a filtered list holds, which dialog a row opens, and how the list fits a short or
 *  shrinking window.
 *
 *  Every row here reads what the browser does with one fixed answer - the listing, the focus,
 *  the address a row navigates to, the panels a chord toggles - so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). What stayed in `keyboard-palette.e2e.ts`, and why, is written there.
 */
import { expect } from "@playwright/test";

import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import {
  createAsk,
  createIssue,
  createProject,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { listTrigger } from "./filters";
import { selectedRow } from "./inbox-pane";
import { modKey, openIssue } from "./keyboard-palette";
import { searchPath } from "./search";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself",
    request: "GET /api/v1/issues/CORE-6/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself",
    request: "GET /api/v1/me/replies?issue=CORE-6&state=unread",
  },
  {
    project: "stub",
    row: "Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself",
    request: "GET /api/v1/search/results?keywords_only=true&number_project=CORE&q=operations",
  },
  {
    project: "stub",
    row: "Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself",
    request: "GET /api/v1/search/results?number_project=CORE&q=operations",
  },
  {
    project: "stub",
    row: "Shift+S and Shift+M toggle the sidebar and the margin, and the choice survives a reload",
    request: "GET /api/v1/issues/CORE-7/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "Shift+S and Shift+M toggle the sidebar and the margin, and the choice survives a reload",
    request: "GET /api/v1/me/replies?issue=CORE-7&state=unread",
  },
  {
    project: "stub",
    row: "a List row's own row runs on the row that opened the palette, and its movement keys are no rows",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a List row's own row runs on the row that opened the palette, and its movement keys are no rows",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=in_progress",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=needs_review",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=retro",
  },
  {
    project: "stub",
    row: "a board card's row runs on the card that opened the palette",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=testing",
  },
  {
    project: "stub",
    row: "a failed palette search keeps its Retry action",
    request: "GET /api/v1/issues/CORE-4/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a failed palette search keeps its Retry action",
    request: "GET /api/v1/me/replies?issue=CORE-4&state=unread",
  },
  {
    project: "stub",
    row: "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
    request: "GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
    request: "GET /api/v1/search/results?keywords_only=true&q=open+the+row",
  },
  {
    project: "stub",
    row: "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
    request: "GET /api/v1/search?q=open+the+row",
  },
  {
    project: "stub",
    row: "a fresh open starts on an empty query, so it lists the new page's actions",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a fresh open starts on an empty query, so it lists the new page's actions",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "a fresh open starts on an empty query, so it lists the new page's actions",
    request: "GET /api/v1/search/results?number_project=CORE&q=astrolabe",
  },
  {
    project: "stub",
    row: "a window that shrinks under an open palette keeps the highlighted row in view",
    request: "GET /api/v1/issues/CORE-10/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a window that shrinks under an open palette keeps the highlighted row in view",
    request: "GET /api/v1/me/replies?issue=CORE-10&state=unread",
  },
  {
    project: "stub",
    row: "below xl the margin is the route's own sheet, so Shift+M and its row change nothing",
    request: "GET /api/v1/issues/CORE-2/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "below xl the margin is the route's own sheet, so Shift+M and its row change nothing",
    request: "GET /api/v1/me/replies?issue=CORE-2&state=unread",
  },
  {
    project: "stub",
    row: "g d opens the route's project Documents, from an issue key or a project path, and g p picks a project",
    request: "GET /api/v1/issues/CORE-3/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "g d opens the route's project Documents, from an issue key or a project path, and g p picks a project",
    request: "GET /api/v1/me/replies?issue=CORE-3&state=unread",
  },
  {
    project: "stub",
    row: "g d opens the route's project Documents, from an issue key or a project path, and g p picks a project",
    request: "GET /api/v1/search/results?keywords_only=true&number_project=CORE&q=operations",
  },
  {
    project: "stub",
    row: "g d opens the route's project Documents, from an issue key or a project path, and g p picks a project",
    request: "GET /api/v1/search/results?number_project=CORE&q=operations",
  },
  {
    project: "stub",
    row: "on a short window the palette fits the screen and each highlighted row shows whole",
    request: "GET /api/v1/issues/CORE-9/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "on a short window the palette fits the screen and each highlighted row shows whole",
    request: "GET /api/v1/me/replies?issue=CORE-9&state=unread",
  },
  {
    project: "stub",
    row: "the arrows keep the highlighted row in view when the list is longer than the palette",
    request: "GET /api/v1/issues/CORE-5/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the arrows keep the highlighted row in view when the list is longer than the palette",
    request: "GET /api/v1/me/replies?issue=CORE-5&state=unread",
  },
  {
    project: "stub",
    row: "the rail's Search control shows the same actions as the keyboard palette",
    request: "GET /api/v1/issues/CORE-8/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the rail's Search control shows the same actions as the keyboard palette",
    request: "GET /api/v1/me/replies?issue=CORE-8&state=unread",
  }
);

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const issue = async (title: string) => (await createIssue({ project: "CORE", title })).key;
  return {
    astrolabe: await issue("Astrolabe calibration"),
    compactMargin: await issue("Compact margin"),
    documents: await issue("Documents from an issue"),
    failedSearch: await issue("Failed palette search"),
    longList: await issue("Long list"),
    openers: await issue("Openers"),
    panels: await issue("Panel toggles"),
    project: "CORE",
    railSearch: await issue("Rail search"),
    shortWindow: await issue("Short window"),
    shrinkingWindow: await issue("Shrinking window"),
  };
});

test.use({ abortsUnanswered });

const inboxTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Inbox palette" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: { id: "e2e-palette", kind: "session" }, as: "agent" }
  );
  return { askId: ask.id, issue: issue.key };
});

const boardTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Board palette" });
  return { issue: issue.key, project: "CORE" };
});

const listTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "List palette" });
  return { issue: issue.key, project: "CORE" };
});

const architectureTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  return { project: "CORE" };
});

const nestedArchitectureTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: {
        "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
        "web.md": "---\ntitle: Web\nparent: platform\n---\nThe SPA.\n",
      },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  return { project: "CORE" };
});

test("a failed palette search keeps its Retry action", async ({ page, scene }) => {
  let searches = 0;
  await page.route(searchPath, async (route) => {
    searches += 1;
    await route.fulfill({
      body: JSON.stringify({ code: "INTERNAL", error: "search index unavailable" }),
      contentType: "application/json",
      status: 500,
    });
  });
  await page.clock.install();
  await openIssue(page, scene.failedSearch, "Failed palette search");
  await page.keyboard.press(`${await modKey(page)}+k`);
  const dialog = page.getByRole("dialog", { name: "Search" });
  const input = page.getByRole("combobox", { name: "Search" });
  await input.fill("astrolabe");

  const failure = dialog.getByRole("alert");
  await expect
    .poll(
      async () => {
        await page.clock.runFor(QUERY_RETRY_DELAY_MS + 50);
        return failure.count();
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(1);
  await expect(failure).toHaveText(/Search failed\./);
  const retry = failure.getByRole("button", { name: "Retry" });
  await expect(retry).toBeVisible();
  const searchesBeforeRetry = searches;
  await retry.click();
  await expect.poll(() => searches).toBeGreaterThan(searchesBeforeRetry);
});

test("g d opens the route's project Documents, from an issue key or a project path, and g p picks a project", async ({
  page,
  scene,
}) => {
  await openIssue(page, scene.documents, "Documents from an issue");

  await page.keyboard.press("g");
  await page.keyboard.press("d");
  await expect(page).toHaveURL(/\/projects\/CORE\/documents$/);

  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("p");
  const dialog = page.getByRole("dialog", { name: "Search" });
  const input = page.getByRole("combobox", { name: "Search" });
  await input.fill("operations");
  const projects = dialog.getByRole("group", { name: "Projects" });
  await expect(projects).toBeVisible();
  await expect(projects.getByRole("option")).toHaveCount(1);
  await input.press("Enter");
  await expect(page).toHaveURL(/\/projects\/OPS\/issues/);

  await expect(page.getByRole("heading", { level: 1, name: "Operations" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("d");
  await expect(page).toHaveURL(/\/projects\/OPS\/documents$/);
});

test("Shift+S and Shift+M toggle the sidebar and the margin, and the choice survives a reload", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await openIssue(page, scene.panels, "Panel toggles");
  await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
  await expect(page.getByTestId("margin-rail")).toHaveCount(0);

  await page.keyboard.press("Shift+S");
  await expect(page.getByTestId("sidebar-rail")).toBeVisible();
  await page.keyboard.press("Shift+M");
  await expect(page.getByTestId("margin-rail")).toBeVisible();

  await page.reload();
  await expect(page.getByTestId("sidebar-rail")).toBeVisible();
  await expect(page.getByTestId("margin-rail")).toBeVisible();

  await page.locator("body").focus();
  await page.keyboard.press("Shift+S");
  await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
  await page.keyboard.press("Shift+M");
  await expect(page.getByTestId("margin-rail")).toHaveCount(0);
});

test("the rail's Search control shows the same actions as the keyboard palette", async ({
  page,
  scene,
}) => {
  await openIssue(page, scene.railSearch, "Rail search");
  await page.getByRole("button", { name: /^search/i }).click();

  const dialog = page.getByRole("dialog", { name: "Search" });
  const actions = dialog.getByRole("group", { name: "Actions" });
  await expect(actions.getByRole("option", { name: "Close issue" })).toBeVisible();
  await expect(actions.getByRole("option", { name: "Go to Inbox" })).toBeVisible();
});

inboxTest(
  "a focus-dependent row is offered, survives filtering, and runs on the row that opened the palette",
  async ({ page, scene }) => {
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", scene.askId);
    await page.keyboard.press(`${await modKey(page)}+k`);

    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(
      actions.getByRole("option", { name: "Open the row's issue, document or thread" })
    ).toHaveCount(1);
    await expect(actions.getByRole("option", { name: "Next row" })).toHaveCount(0);
    await expect(actions.getByRole("option", { name: "Previous row" })).toHaveCount(0);

    const input = page.getByRole("combobox", { name: "Search" });
    await input.fill("open the row");
    const open = actions.getByRole("option", { name: "Open the row's issue, document or thread" });
    await expect(open).toHaveCount(1);

    await input.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.issue}/asks/`));
  }
);

boardTest(
  "a board card's row runs on the card that opened the palette",
  async ({ page, scene }) => {
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/projects/${scene.project}/issues`);
    await page.getByRole("button", { name: "Board" }).click();
    const card = page.getByRole("article", { name: `${scene.issue} Board palette` });
    await expect(card).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(card).toBeFocused();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(actions.getByRole("option", { name: "Open issue" })).toHaveCount(1);
    for (const absent of [
      "Next card",
      "Previous card",
      "Next column",
      "Previous column",
      "Open the focused card's issue",
    ]) {
      await expect.soft(actions.getByRole("option", { name: absent })).toHaveCount(0);
    }
    await actions.getByRole("option", { name: "Open issue" }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.issue}`));
  }
);

test("a fresh open starts on an empty query, so it lists the new page's actions", async ({
  page,
  scene,
}) => {
  const input = page.getByRole("combobox", { name: "Search" });
  const dialog = page.getByRole("dialog", { name: "Search" });
  const actions = dialog.getByRole("group", { name: "Actions" });

  await page.goto(`/projects/${scene.project}/issues`);
  await expect(page.getByRole("heading", { level: 1, name: "Core" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await input.fill("astrolabe");
  await expect(dialog.getByRole("option")).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);

  await page
    .getByRole("link", { name: /Astrolabe calibration/ })
    .first()
    .click();
  await expect(
    page
      .getByTestId("issue-header")
      .getByRole("heading", { level: 1, name: "Astrolabe calibration" })
  ).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(input).toHaveValue("");
  await expect(actions.getByRole("option", { name: "Close issue" })).toBeVisible();
});

listTest(
  "a List row's own row runs on the row that opened the palette, and its movement keys are no rows",
  async ({ page, scene }) => {
    await page.goto(`/projects/${scene.project}/issues`);
    const row = page
      .getByRole("table", { name: "Project issues table" })
      .locator("[data-issue-row]", { hasText: "List palette" });
    await expect(row).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(row).toBeFocused();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    await expect(actions.getByRole("option", { name: "Open issue" })).toHaveCount(1);
    for (const absent of ["Next issue", "Previous issue", "Open the focused issue"]) {
      await expect.soft(actions.getByRole("option", { name: absent })).toHaveCount(0);
    }
    await actions.getByRole("option", { name: "Open issue" }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.issue}$`));
  }
);

inboxTest(
  "the Inbox offers the selection's snooze but not the keys that mark and clear it",
  async ({ page, scene }) => {
    await page.goto("/");
    const row = page.locator("[data-inbox-row]");
    await expect(row).toHaveCount(1);
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", scene.askId);
    await row.focus();
    await page.keyboard.press("x");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");

    const dialog = page.getByRole("dialog", { name: "Search" });
    const actions = dialog.getByRole("group", { name: "Actions" });
    const snooze = actions.getByRole("option", {
      name: "Snooze the focused ask, or every selected ask",
    });
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(snooze).toHaveCount(1);
    await expect
      .soft(actions.getByRole("option", { name: "Select or deselect the selected ask" }))
      .toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(row).toBeFocused();

    await page.keyboard.press("Escape");
    await expect(row).not.toBeFocused();
    await expect(bar).toContainText("1 selected");
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(snooze).toHaveCount(1);
    await expect.soft(actions.getByRole("option", { name: "Clear the selection" })).toHaveCount(0);

    await snooze.click();
    await expect(dialog).toHaveCount(0);
    await expect(listTrigger(bar, "Snooze selected asks")).toBeFocused();
    await expect(bar).toContainText("1 selected");
  }
);

test("below xl the margin is the route's own sheet, so Shift+M and its row change nothing", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 800, width: 1024 });
  await openIssue(page, scene.compactMargin, "Compact margin");
  const stored = () => page.evaluate(() => localStorage.getItem("dispatch.shell.margin:alice"));
  const before = await stored();

  await page.keyboard.press(`${await modKey(page)}+k`);
  const dialog = page.getByRole("dialog", { name: "Search" });
  const actions = dialog.getByRole("group", { name: "Actions" });
  await expect(actions.getByRole("option", { name: "Create issue" })).toBeVisible();
  for (const absent of ["Toggle margin", "Toggle sidebar"]) {
    await expect.soft(actions.getByRole("option", { name: absent })).toHaveCount(0);
  }
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);

  await page.locator("body").focus();
  await page.keyboard.press("Shift+M");
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(dialog).toBeVisible();
  expect(await stored()).toBe(before);
});

architectureTest(
  "the Architecture tab offers its focused component's Open row, and not its movement keys",
  async ({ page, scene }) => {
    await page.goto(`/projects/${scene.project}/architecture`);
    const row = page.locator('[data-component-row="platform"]');
    await expect(row).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(row).toBeFocused();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    const open = actions.getByRole("option", {
      name: "Open the focused component: its children, else its details",
    });
    await expect(open).toHaveCount(1);
    for (const absent of ["Next component", "Previous component"]) {
      await expect.soft(actions.getByRole("option", { name: absent })).toHaveCount(0);
    }
    await open.click();
    await expect(page).toHaveURL(/\/projects\/CORE\/architecture\?component=platform$/);
  }
);

test("Keyboard shortcuts is a row that opens its own dialog, and a project is a row of the bar itself", async ({
  page,
  scene,
}) => {
  await openIssue(page, scene.openers, "Openers");
  const dialog = page.getByRole("dialog", { name: "Search" });
  const actions = dialog.getByRole("group", { name: "Actions" });

  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(actions.getByRole("option", { name: "Go to project…" })).toHaveCount(0);
  await page.getByRole("combobox", { name: "Search" }).fill("operations");
  await dialog.getByRole("group", { name: "Projects" }).getByRole("option").click();
  await expect(dialog).toHaveCount(0);
  await expect(page).toHaveURL(/\/projects\/OPS\/issues/);

  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await actions.getByRole("option", { name: "Keyboard shortcuts" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("dialog", { name: "Keyboard shortcuts" })).toBeVisible();
});

test("the arrows keep the highlighted row in view when the list is longer than the palette", async ({
  page,
  scene,
}) => {
  await openIssue(page, scene.longList, "Long list");
  await page.keyboard.press(`${await modKey(page)}+k`);
  const input = page.getByRole("combobox", { name: "Search" });
  const rows = page
    .getByRole("dialog", { name: "Search" })
    .getByRole("group", { name: "Actions" })
    .getByRole("option");
  await expect(rows.first()).toBeInViewport();
  const last = rows.last();
  await expect(last).not.toBeInViewport();

  await input.press("ArrowUp");
  await expect(input).toHaveAttribute(
    "aria-activedescendant",
    (await last.getAttribute("id")) as string
  );
  await expect(last).toBeInViewport();
});

nestedArchitectureTest(
  "a nested Architecture level offers Up one level, and not the keys that move into children",
  async ({ page, scene }) => {
    await page.goto(`/projects/${scene.project}/architecture?component=platform`);
    const row = page.locator('[data-component-row="web"]');
    await expect(row).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await expect(row).toBeFocused();

    await page.keyboard.press(`${await modKey(page)}+k`);
    const actions = page.getByRole("dialog", { name: "Search" }).getByRole("group", {
      name: "Actions",
    });
    const up = actions.getByRole("option", { name: "Up one level" });
    await expect(up).toHaveCount(1);
    await expect(
      actions.getByRole("option", { name: "Into the focused component's children" })
    ).toHaveCount(0);
    await up.click();
    await expect(page).toHaveURL(/\/projects\/CORE\/architecture$/);
  }
);

test("on a short window the palette fits the screen and each highlighted row shows whole", async ({
  page,
  scene,
}) => {
  await openIssue(page, scene.shortWindow, "Short window");
  const dialog = page.getByRole("dialog", { name: "Search" });
  const input = page.getByRole("combobox", { name: "Search" });
  for (const [width, height] of [
    [1440, 300],
    [1440, 240],
    [1279, 200],
  ] as const) {
    await page.setViewportSize({ height, width });
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(dialog.getByRole("group", { name: "Actions" })).toBeVisible();
    await expect.soft(dialog, `${width}x${height}`).toBeInViewport({ ratio: 1 });
    await expect(input, `${width}x${height}`).toHaveAttribute("aria-activedescendant", /./);
    for (let step = 0; step < 6; step += 1) {
      const active = await input.getAttribute("aria-activedescendant");
      await expect(page.locator(`[id="${active}"]`), `${width}x${height}`).toBeInViewport({
        ratio: 1,
      });
      await input.press("ArrowDown");
      await expect(input, `${width}x${height}`).not.toHaveAttribute(
        "aria-activedescendant",
        active ?? ""
      );
    }
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  }
});

test("a window that shrinks under an open palette keeps the highlighted row in view", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await openIssue(page, scene.shrinkingWindow, "Shrinking window");
  await page.keyboard.press(`${await modKey(page)}+k`);
  const input = page.getByRole("combobox", { name: "Search" });
  await expect(
    page.getByRole("dialog", { name: "Search" }).getByRole("group", { name: "Actions" })
  ).toBeVisible();
  await expect(input).toHaveAttribute("aria-activedescendant", /./);
  for (let step = 0; step < 10; step += 1) {
    const left = await input.getAttribute("aria-activedescendant");
    await input.press("ArrowDown");
    await expect(input).not.toHaveAttribute("aria-activedescendant", left ?? "");
  }
  const active = page.locator(`[id="${await input.getAttribute("aria-activedescendant")}"]`);
  await expect(active).toBeInViewport({ ratio: 1 });

  await page.setViewportSize({ height: 420, width: 1440 });
  await expect(active).toBeInViewport({ ratio: 1 });
});
