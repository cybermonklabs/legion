/** @stack real The cross-project filters read and narrow the server list. */
import { ISSUE_LABEL_MAX } from "@legion/contracts/dispatch-api-constants";
import { createIssue, createProject, patchIssue, putIssueState } from "./api";
import { openFilterPanel, pickFromList } from "./filters";
import { expect, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";

async function enableIssuesAcross(page: Page): Promise<void> {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
}

async function listRead(
  page: Page,
  address: string,
  filters: string,
  change: () => Promise<unknown>
): Promise<void> {
  const response = page.waitForResponse((answer) => {
    const url = new URL(answer.url());
    return url.pathname === "/api/v2/issues" && answer.request().method() === "GET";
  });
  await change();
  const read = await response;
  expect(read.status()).toBe(200);
  const expected = new URLSearchParams(`limit=100&offset=0&sort=rank&${filters}`);
  const actual = new URL(read.url()).searchParams;
  expected.sort();
  actual.sort();
  expect(String(actual)).toBe(String(expected));
  await expect(page).toHaveURL(new URL(address, page.url()).href);
}

async function pickFilter(page: Page, name: string, value: string): Promise<void> {
  const panel = await openFilterPanel(page);
  await pickFromList(panel.getByRole("button", { name, exact: true }), value);
  await page.keyboard.press("Escape");
}

// SLOW(>=2s): creates two projects and issues, enables the preview, and visits three views.
test("Triage and Pinned narrow the Issues list and All restores the open list", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const triage = await createIssue({ project: "AA", title: "Needs triage" });
  const todo = await createIssue({ project: "BB", title: "Ready to start" });
  await patchIssue(triage.key, { status: "triage" });
  await patchIssue(todo.key, { status: "todo" });
  await putIssueState(todo.key, { pinned: true }, { login: "alice" });
  await enableIssuesAcross(page);
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  const view = page.getByRole("group", { name: "Issues view" });
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  await expect(rows).toHaveCount(2);

  await listRead(page, "/issues?view=triage", "status=triage", () =>
    view.getByRole("button", { name: "Triage", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", triage.key);
  await expect(page.getByText("1 issue in board order.")).toBeVisible();
  const triageFilters = await openFilterPanel(page);
  const status = triageFilters.getByRole("button", { name: "Status", exact: true });
  await expect(status).toHaveAttribute("aria-disabled", "true");
  await status.press("Enter");
  await expect(status).toHaveAttribute("aria-expanded", "false");
  await status.click({ force: true });
  await expect(status).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(status).toBeFocused();
  await page.keyboard.press("Escape");

  await listRead(page, "/issues?view=pinned", "open=true&pinned=true", () =>
    view.getByRole("button", { name: "Pinned", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", todo.key);
  await expect(page.getByText("1 open issue in board order.")).toBeVisible();

  await listRead(page, "/issues", "open=true", () =>
    view.getByRole("button", { name: "All", exact: true }).click()
  );
  await expect(rows).toHaveCount(2);

  await page.goBack();
  await expect(view.getByRole("button", { name: "Pinned", exact: true })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", todo.key);
  await page.goForward();
  await expect(view.getByRole("button", { name: "All", exact: true })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await expect(rows).toHaveCount(2);
});

// SLOW(>=2s): seeds cross-project issues, applies five filters, and reloads the filtered address.
test("project, status, priority, label and search compose in the address and survive reload", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const selected = await createIssue({
    project: "BB",
    title: "Selected issue",
    priority: 1,
    labels: ["reviewable"],
  });
  await patchIssue(selected.key, { status: "todo" });
  await createIssue({ project: "BB", title: "Other issue", priority: 1 });
  await createIssue({
    project: "AA",
    title: "Selected in Alpha",
    priority: 1,
    labels: ["reviewable"],
  });
  await enableIssuesAcross(page);
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);

  let address = "project=BB";
  await listRead(page, `/issues?${address}`, `open=true&${address}`, () =>
    pickFilter(page, "Project", "BB · Beta")
  );
  address += "&status=todo";
  await listRead(page, `/issues?${address}`, address, () => pickFilter(page, "Status", "Todo"));
  address += "&priority=1";
  await listRead(page, `/issues?${address}`, address, () => pickFilter(page, "Priority", "P1"));
  const beforeLabel = page.url();
  const traffic = watchApiRequests(page);
  const tooLong = "x".repeat(ISSUE_LABEL_MAX + 1);
  address += "&label=reviewable";
  await listRead(page, `/issues?${address}`, address, async () => {
    const panel = await openFilterPanel(page);
    await panel.getByRole("button", { name: "Has label", exact: true }).click();
    const entry = page.getByRole("combobox", { name: "Label name", exact: true });
    await entry.fill(tooLong);
    await entry.press("Enter");
    await expect(entry).toHaveAttribute("aria-invalid", "true");
    await expect(entry).toHaveValue(tooLong);
    await expect(
      page.getByRole("option", { name: `Add label "${tooLong}"`, exact: true })
    ).toHaveCount(0);
    await expect(page).toHaveURL(beforeLabel);
    await entry.fill("reviewable");
    await page.getByRole("option", { name: 'Add label "reviewable"', exact: true }).click();
    await page.keyboard.press("Escape");
  });
  expect(
    traffic.requests.filter(({ path }) =>
      new URL(path, page.url()).searchParams.getAll("label").includes(tooLong)
    )
  ).toEqual([]);
  address += "&q=Selected+issue";
  await listRead(page, `/issues?${address}`, address, () =>
    page.getByRole("searchbox", { name: "Search issues", exact: true }).fill("Selected issue")
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", selected.key);

  await listRead(page, `/issues?${address}`, address, () => page.reload());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", selected.key);
});

// SLOW(>=2s): seeds three generations across two projects and switches hierarchy filters.
test("Roots only and direct Parent replace one another across projects", async ({ page }) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const root = await createIssue({ project: "AA", title: "Root" });
  const child = await createIssue({ project: "BB", title: "Child", parent: root.key });
  await createIssue({ project: "AA", title: "Grandchild", parent: child.key });
  await enableIssuesAcross(page);
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  const panel = await openFilterPanel(page);
  const roots = panel.getByRole("button", { name: "Roots only", exact: true });
  await listRead(page, "/issues?roots=1", "open=true&roots=true", () => roots.click());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", root.key);

  await panel.getByRole("searchbox", { name: "Parent", exact: true }).fill(root.key);
  await listRead(page, `/issues?parent=${root.key}`, `open=true&parent=${root.key}`, () =>
    panel.getByRole("button", { name: "Set parent", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", child.key);

  await listRead(page, "/issues?roots=1", "open=true&roots=true", () => roots.click());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", root.key);
});
