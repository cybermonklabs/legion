/** @stack real a status write must move the server-computed bar; the server's import refusal is the
 *  assertion */
import { createHash } from "node:crypto";

import {
  createIssue,
  createProject,
  getArchitecture,
  getIssue,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { openIssueDetails } from "./issue-details";
import { onBody } from "./keyboard-issue";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function expectTouchTarget(locator: Locator): Promise<void> {
  const box = await locator.boundingBox();
  expect(box?.height ?? 0).toBeGreaterThanOrEqual(44);
}

/** A 90-character component title: on a phone it must truncate, never widen the row or the page. */
const longTitle =
  "Observability pipeline for ingesting, enriching, and retaining structured service telemetry";

/** The component model the fake GitHub serves: Platform contains Web and API, GitHub is
 *  external, Docs and the long-titled Observability have no tracked work. */
const model = {
  "api.md": "---\ntitle: API\nparent: platform\n---\nThe HTTP surface.\n",
  "docs.md": "---\ntitle: Docs\n---\nThe handbook.\n",
  "github.md": "---\ntitle: GitHub\nexternal: true\n---\nThe forge.\n",
  "observability.md": `---\ntitle: ${longTitle}\n---\nTraces and metrics.\n`,
  "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
  "web.md":
    "---\ntitle: Web\nparent: platform\ndepends_on: [api]\npaths: [packages/web]\n---\nThe **SPA**.\n",
};
const modelCommit = createHash("sha1").update(JSON.stringify(model)).digest("hex");

/** Seeds CORE with the model imported and work attached in every mode: two issues on Web (one
 *  in progress with a child inheriting Web, one done), one on API, one unassigned, one not
 *  architectural. */
async function seedArchitecture() {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({ "legion/arch": { contents: "read", files: model, installation_id: 101 } });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  const source = await syncArchitectureSource("CORE", "legion/arch");
  expect(source.last_error).toBeNull();

  const login = await createIssue({ project: "CORE", title: "Web login" });
  const shipped = await createIssue({ project: "CORE", title: "Web shipped" });
  const child = await createIssue({ parent: login.key, project: "CORE", title: "Login child" });
  const contract = await createIssue({ project: "CORE", title: "API contract" });
  // A long title, so the phone assertion on its Unassigned row link is not vacuous.
  const loose = await createIssue({
    project: "CORE",
    title: "Loose end: consolidate every remaining flag into the shared runtime configuration",
  });
  const hire = await createIssue({ project: "CORE", title: "Hire someone" });
  await patchIssue(login.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(login.key, { status: "in_progress" });
  await patchIssue(shipped.key, { components: { ids: ["web"], mode: "explicit" } });
  await patchIssue(shipped.key, { status: "done" });
  await patchIssue(contract.key, { components: { ids: ["api"], mode: "explicit" } });
  await patchIssue(hire.key, { components: { mode: "none", reason: "hiring, not code" } });
  return { child, contract, hire, login, loose, shipped };
}

function row(page: Page, title: string): Locator {
  return page.getByRole("article", { name: new RegExp(`^${title},`) });
}

async function screenshot(page: Page, projectName: string, name: string): Promise<void> {
  const dir = process.env.DISPATCH_ARCHITECTURE_SCREENSHOT_DIR;
  if (dir === undefined) {
    return;
  }
  const width = projectName === "iphone" ? "390" : "1280";
  await page.screenshot({ fullPage: true, path: `${dir}/${name}-${width}.png` });
}

// SLOW(>=2s): one row for the whole Architecture page - the seeded model and its six issues, the
// bars over them, a drill-down, a row's details, a status change that has to move a bar, and the
// Unassigned picker. Each clause of the title is a press the row has to make.
// @pr: The Architecture page whole: bars over the seeded model, a drill-down, details, a bar that a status change moves, and the Unassigned picker.
test("a project with a source opens on its Architecture: bars, drill-down, details, a bar that moves on a status change, and the Unassigned picker @pr", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    // Spec item 1: the project opens at /architecture (the URL changes; Back stays sane).
    await page.goto("/projects/CORE");
    await expect(page).toHaveURL(/\/projects\/CORE\/architecture$/);
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const source = page.getByTestId("architecture-source");
    await expect(source).toContainText("legion/arch/main");
    await expect(source).toContainText(`at ${modelCommit.slice(0, 8)}`);
    await expect(source).toContainText("checked");
    const scope = page.getByTestId("architecture-scope");
    await expect(scope).toContainText("1/6 issues done");
    await expect(scope).toContainText("2 components with no tracked work");
    await expect(scope).toContainText("1 unassigned");
    await expect(scope).toContainText("1 not architectural");

    // Root rows: Platform carries the fill bar and the count, the external GitHub row has no
    // bar, Docs has a dashed track and no count.
    const platform = row(page, "Platform");
    await expect(platform).toContainText("1/4 issues done");
    await expect(platform.getByTestId("progress-fill")).toHaveCSS("width", /^\d+(\.\d+)?px$/);
    const github = row(page, "GitHub");
    await expect(github).toContainText("external");
    await expect(github).not.toContainText("issues done");
    await expect(github.locator("[data-tone]")).toHaveCount(0);
    const docs = row(page, "Docs");
    await expect(docs).toContainText("No tracked work");
    await expect(docs.locator('[data-tone="no-work"]')).toHaveClass(/border-dashed/);
    const chevron = page.getByRole("link", { name: "Open the components inside Platform" });

    // Item 8: the chevron descends; the breadcrumb leads back.
    await chevron.click();
    await expect(page).toHaveURL(/\?component=platform$/);
    await expect(page.getByRole("navigation", { name: "Component level" })).toHaveText(
      /All components\s*\/\s*Platform/
    );
    await expect(row(page, "Web")).toContainText("1/3 issues done");
    await expect(row(page, "API")).toContainText("0/1 issues done");
    await expect(row(page, "Platform")).toHaveCount(0);

    // Item 7: a row opens its details below the tree — Work, then Code & definition.
    await row(page, "Web").getByRole("link", { exact: true, name: "Web" }).click();
    await expect(page).toHaveURL(/\?component=web$/);
    const details = page.getByTestId("component-details");
    await expect(details.getByRole("heading", { level: 2, name: "Web" })).toBeVisible();
    const openWork = details.getByRole("list", { name: "Open work on Web" });
    // Unfinished work by lifecycle status (the triage child before its in-progress parent).
    await expect(openWork.getByRole("listitem")).toHaveText([/Login child/, /Web login/]);
    await expect(page.getByTestId(`work-${issues.login.key}`)).toContainText("In progress");
    await expect(page.getByTestId(`work-${issues.child.key}`)).toContainText("inherited");
    await expect(page.getByTestId(`work-${issues.shipped.key}`)).toHaveCount(0);
    await details.getByRole("button", { name: "Show 1 done" }).click();
    await expect(page.getByTestId(`work-${issues.shipped.key}`)).toContainText("Web shipped");
    await expect(details.locator("strong", { hasText: "SPA" })).toBeVisible();
    await expect(details.getByText("packages/web")).toBeVisible();
    await expect(details.getByRole("link", { exact: true, name: "API" })).toHaveAttribute(
      "href",
      "/projects/CORE/architecture?component=api"
    );
    await screenshot(page, "chromium", "architecture-tree");

    // Item 9: a work row's chevron expands the issue's children in place.
    await page.getByRole("button", { name: `Expand children of ${issues.login.key}` }).click();
    await expect(
      page.getByRole("list", { name: `Children of ${issues.login.key}` }).getByRole("listitem")
    ).toHaveText([/Login child/]);

    // Item 11: closing an issue through the API moves the bar without a reload (the live event
    // feed).
    await patchIssue(issues.contract.key, { status: "done" });
    await expect(row(page, "API")).toContainText("1/1 issues done");
    await expect(scope).toContainText("2/6 issues done");

    // Item 12: the Unassigned list; the picker attaches the issue and the count moves.
    await scope.getByRole("button", { name: "1 unassigned" }).click();
    await expect(page).toHaveURL(/\?component=web&view=unassigned$/);
    const unassigned = page.getByTestId("unassigned-list");
    const looseLink = unassigned.getByRole("link", {
      name: `${issues.loose.key} · Loose end: consolidate every remaining flag into the shared runtime configuration`,
    });
    await expect(looseLink).toBeVisible();
    const attach = unassigned.getByRole("button", {
      name: `Attach ${issues.loose.key} to components`,
    });
    await attach.click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await expect(page.getByRole("option", { name: "web · Web" })).toBeVisible();
    // External components are never offered: the server would refuse them.
    await expect(page.getByRole("option", { name: "github · GitHub" })).toHaveCount(0);
    await screenshot(page, "chromium", "architecture-unassigned-picker");
    await page.getByRole("option", { name: "web · Web" }).click();
    await search.press("Escape");
    await expect
      .poll(() => getIssue(issues.loose.key).then((issue) => issue.components))
      .toMatchObject({ ids: ["web"], mode: "explicit" });
    await expect(scope).toContainText("0 unassigned");
    await expect(row(page, "Web")).toContainText("1/4 issues done");
    await expect(
      unassigned.getByText("Every issue is attached to a component or declared not architectural.")
    ).toBeVisible();

    // The Not architectural list names the reason; Reconsider puts the issue back in play.
    await scope.getByRole("button", { name: "1 not architectural" }).click();
    const none = page.getByTestId("not-architectural-list");
    await expect(none).toContainText("hiring, not code");
    await none.getByRole("button", { name: "Reconsider" }).click();
    await expect
      .poll(() => getIssue(issues.hire.key).then((issue) => issue.components.mode))
      .toBe("inherit");
    await expect(scope).toContainText("1 unassigned");
    await expect(scope).toContainText("0 not architectural");
  } finally {
    await context.close();
  }
});

test("Project fetches the table only after opening Issues List @pr", async ({ browser }) => {
  const { login } = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  const tableChunk = /\/assets\/DataTable-[\w-]+\.js$/;
  const tableRequests: string[] = [];
  page.on("request", (request) => {
    if (tableChunk.test(new URL(request.url()).pathname)) tableRequests.push(request.url());
  });
  try {
    await page.goto("/projects/CORE");
    await expect(page.getByTestId("architecture-source")).toBeVisible();
    expect(tableRequests, "Architecture requests for the table chunk").toEqual([]);

    await page.getByRole("tab", { name: "Documents" }).click();
    await expect(page.getByRole("button", { name: "New document" })).toBeVisible();
    expect(tableRequests, "Documents requests for the table chunk").toEqual([]);

    await page.getByRole("tab", { name: "Issues" }).click();
    await expect(page.getByTestId("board-column-header").first()).toBeVisible();
    expect(tableRequests, "Issues Board requests for the table chunk").toEqual([]);

    await page.getByRole("button", { name: "List", exact: true }).click();
    const table = page.getByRole("table", { name: "Project issues table" });
    await expect(
      table.getByRole("link", { name: `${login.key} ${login.title}`, exact: true })
    ).toBeVisible();
    expect(tableRequests, "Issues List requests for the same table chunk").toHaveLength(1);
  } finally {
    await context.close();
  }
});

// The reason box is a multi-line input, so Enter writes a line in it and Ctrl/Cmd+Enter saves -
// the rule every Dispatch-owned multi-line input keeps. This one sits in a form, so the key
// submits that form, which is the same save its button makes.
test("the architecture reason box writes a line on Enter and saves on Ctrl/Cmd+Enter", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/projects/CORE/architecture?view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    await unassigned.getByRole("button", { name: "Not architectural…" }).click();
    const reason = unassigned.getByRole("textbox", {
      name: `Why ${issues.loose.key} is not architectural`,
    });
    await reason.fill("A flag sweep");

    // Enter writes a line and saves nothing: the regression guard for the key that saves.
    await reason.press("Enter");
    await reason.pressSequentially("no component owns it");
    await expect(reason).toHaveValue("A flag sweep\nno component owns it");
    expect((await getIssue(issues.loose.key)).components.mode).toBe("inherit");

    await reason.press("ControlOrMeta+Enter");
    await expect
      .poll(() => getIssue(issues.loose.key).then((issue) => issue.components))
      .toMatchObject({ mode: "none", reason: "A flag sweep\nno component owns it" });
  } finally {
    await context.close();
  }
});

// The narrow-screen half of the row above. The page's behaviour is the same in both projects;
// what a 390 px screen decides is this: the component titles stay inside their links rather than
// widening the page, a work row's title keeps its own line, and the Unassigned picker's controls
// are touch-sized. Each claim is read where the page renders it, reached by its own URL. The
// touch rule is the phone layout's alone (styles.css gives every control 44 px below 1280 px
// where a pointer of the device is coarse), so the row runs on the phone and nowhere else.
test("the Architecture page keeps its titles inside their links and its Unassigned controls touch-sized @phone @phone-only", async ({
  browser,
}, testInfo) => {
  const issues = await seedArchitecture();
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture");
    const chevron = page.getByRole("link", { name: "Open the components inside Platform" });
    await expectTouchTarget(chevron);
    // A long title truncates inside its row: neither the link nor the page scrolls sideways
    // (phone styles.css makes every `a` inline-flex, which would shrink-wrap a `block` link).
    const longLink = row(page, longTitle).getByRole("link", { exact: true, name: longTitle });
    await expect
      .poll(() => longLink.evaluate((node) => node.scrollWidth <= node.clientWidth))
      .toBe(true);
    expect(
      await page.evaluate(() => (document.scrollingElement?.scrollWidth ?? 0) === window.innerWidth)
    ).toBe(true);

    // A work row's title is readable on a phone: it takes its own line under the chevron, so the
    // status pill and timestamp wrap beneath it instead of squeezing it to "CORE-1 · We".
    await page.goto("/projects/CORE/architecture?component=web");
    const workRow = page.getByTestId(`work-${issues.login.key}`);
    const workLink = workRow.getByRole("link", { name: `${issues.login.key} · Web login` });
    await expect(workLink).toBeVisible();
    const [linkBox, rowBox] = await Promise.all([workLink.boundingBox(), workRow.boundingBox()]);
    expect(linkBox).not.toBeNull();
    expect(rowBox).not.toBeNull();
    expect((linkBox?.width ?? 0) / (rowBox?.width ?? 1)).toBeGreaterThan(0.6);
    await expect
      .poll(() => workLink.evaluate((node) => node.scrollWidth <= node.clientWidth + 1))
      .toBe(true);
    await screenshot(page, testInfo.project.name, "architecture-tree");

    // The Unassigned row's head takes its own line and the long title ellipsizes inside its link
    // (the controls stack under it): the link itself never overflows, and the Attach button and
    // the component search it opens are both touch-sized.
    await page.goto("/projects/CORE/architecture?component=web&view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    const looseLink = unassigned.getByRole("link", {
      name: `${issues.loose.key} · Loose end: consolidate every remaining flag into the shared runtime configuration`,
    });
    await expect(looseLink).toBeVisible();
    await expect
      .poll(() => looseLink.evaluate((node) => node.scrollWidth <= node.clientWidth))
      .toBe(true);
    const attach = unassigned.getByRole("button", {
      name: `Attach ${issues.loose.key} to components`,
    });
    await attach.click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await expect(page.getByRole("option", { name: "web · Web" })).toBeVisible();
    await expectTouchTarget(attach);
    await expectTouchTarget(search);
    await screenshot(page, testInfo.project.name, "architecture-unassigned-picker");
  } finally {
    await context.close();
  }
});

// A components write draws its row's saving note in place of the row's controls, so the reader's
// own press drops the focus to the page's body, and the list hands it to the link of the row now
// at the saved row's index once the write settles. A focus on the body as it settles says only
// that a control went, not who took it. Here the write's answer is held while the reader moves on
// to the next row's Attach, and a write made straight to Dispatch attaches that row: the page
// reads the tree again through its live feed, the row leaves the list and Attach goes with it, so
// the focus falls to the body, where the write settling leaves it, scrolling nothing. A list that
// took any focus on the body as the write settled for the write's own loss would move it to the
// link of the row left at the saved row's index. The body is read again two frames later, so
// a late move fails the row too. `@phone` because removing the retained row can shorten the
// phone page below its previous scroll offset.
// SLOW(>=2s): the Architecture model imported and three issues left unassigned, then a write whose
// answer is held across a second write that the page reads through its live feed.
test("a components write that settles after a live update took away the control the reader moved to leaves the focus on the body @phone", async ({
  browser,
}) => {
  const issues = await seedArchitecture();
  // Two more issues no component holds, so the list holds three rows: the one the reader saves,
  // the one they move to, and the one left at the saved row's index once both have gone.
  const second = await createIssue({ project: "CORE", title: "Second loose end" });
  const third = await createIssue({ project: "CORE", title: "Third loose end" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture?view=unassigned");
    const unassigned = page.getByTestId("unassigned-list");
    const rows = unassigned.locator('[data-testid^="attachment-"]');
    await expect(rows).toHaveCount(3);
    // The list's order is the issue list's, read from the page: the first row is the one saved.
    const keys = await rows.evaluateAll((items) =>
      items.map((item) => item.getAttribute("data-testid")?.replace(/^attachment-/, "") ?? "")
    );
    expect([...keys].sort()).toEqual([issues.loose.key, second.key, third.key].sort());
    const [saved, movedTo, left] = keys;

    // The write reaches Dispatch, which takes it and tells the page through its live feed; its
    // answer is held, as a slow network would hold it, until the row lets it go.
    const answer = Promise.withResolvers<() => Promise<void>>();
    await page.route(`**/api/v1/issues/${saved}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const response = await route.fetch();
      answer.resolve(() => route.fulfill({ response }));
    });
    const savedRow = unassigned.getByTestId(`attachment-${saved}`);
    await savedRow.getByRole("button", { name: `Attach ${saved} to components` }).click();
    const search = page.getByRole("combobox", { name: "Search components" });
    await page.getByRole("option", { name: "web · Web" }).click();
    await search.press("Escape");
    await expect(savedRow.getByRole("status")).toHaveText("Saving…");
    const releaseAnswer = await answer.promise;
    expect((await getIssue(saved)).components).toMatchObject({ ids: ["web"], mode: "explicit" });

    // While the answer is out the reader moves to the next row's Attach, and a write made straight
    // to Dispatch attaches that row.
    const attach = unassigned.getByRole("button", { name: `Attach ${movedTo} to components` });
    await attach.focus();
    await expect(attach).toBeFocused();
    await patchIssue(movedTo, { components: { ids: ["api"], mode: "explicit" } });
    await expect(attach).toHaveCount(0);
    await expect
      .poll(() => onBody(page), "Attach went and the focus did not fall to the page's body")
      .toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await releaseAnswer();
    await expect(savedRow, "the write settled and its row is still listed").toHaveCount(0);
    // The row now at the saved row's index, where the write's own loss would have landed.
    await expect(rows).toHaveCount(1);
    await expect(unassigned.getByTestId(`attachment-${left}`)).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the write settled");
  } finally {
    await context.close();
  }
});

test("Refresh with a broken model keeps the last model up behind an error banner; /issues keeps its filter; a project without a source opens on Issues", async ({
  browser,
}) => {
  await seedArchitecture();
  await createProject({ key: "OPS", name: "Ops" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/projects/CORE/architecture");
    await expect(row(page, "Platform")).toBeVisible();

    // Api.md and api.md are both component "api": the push is rejected whole and the tree
    // keeps the model it had, its commit named in the banner.
    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: { ...model, "Api.md": "Duplicate casing.\n" },
        installation_id: 101,
      },
    });
    const synced = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v1/projects/CORE/architecture-sources/legion/arch/sync") &&
        response.ok()
    );
    await page
      .getByTestId("architecture-source")
      .getByRole("button", { name: "Refresh legion/arch" })
      .click();
    await synced;
    const banner = page.getByRole("alert");
    await expect(banner).toContainText("Last import failed:");
    await expect(banner).toContainText("duplicate component id");
    await expect(banner).toContainText(`showing the model from ${modelCommit.slice(0, 8)}`);
    await expect(row(page, "Platform")).toContainText("1/4 issues done");
    await expect(row(page, "Platform")).toHaveClass(/border-dashed/);
    await expect(page.getByTestId("architecture-source")).toContainText(
      `at ${modelCommit.slice(0, 8)}`
    );
    const tree = await getArchitecture("CORE");
    expect((tree.sources ?? []).map((source) => [source.repo, source.last_commit])).toEqual([
      ["legion/arch", modelCommit],
    ]);
    expect((tree.components ?? []).map((component) => component.id).sort()).toEqual([
      "api",
      "docs",
      "github",
      "observability",
      "platform",
      "web",
    ]);

    // The Issues tab lives at /issues now and keeps its filter parameters.
    await page.goto("/projects/CORE/issues?label=frontend");
    await expect(page).toHaveURL(/\/projects\/CORE\/issues\?label=frontend$/);
    await expect(page.getByRole("tab", { name: "Issues" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeVisible();

    // A project without a source has no Architecture tab and opens on Issues, the filter
    // parameters forwarded.
    await page.goto("/projects/OPS?label=frontend");
    await expect(page).toHaveURL(/\/projects\/OPS\/issues\?label=frontend$/);
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a project with no architecture source answers the read, so its pages make no failed request", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "No model here" });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const failures: string[] = [];
    page.on("response", (response) => {
      if (response.status() >= 400) {
        failures.push(`${response.status()} ${new URL(response.url()).pathname}`);
      }
    });

    // The read itself: having no source is an answer, not a refusal.
    const read = await page.request.get("/api/v1/projects/CORE/architecture-sources");
    expect(read.status()).toBe(200);
    expect(await read.json()).toEqual([]);

    // Both surfaces that ask the question on every visit.
    await page.goto(`/issues/${issue.key}`);
    // The issue page asks for the sources where it draws the components, a row of Details.
    await expect(await openIssueDetails(page)).toBeVisible();
    await expect(page.getByTestId("issue-components")).toBeVisible();
    await page.goto("/projects/CORE");
    await expect(page).toHaveURL("/projects/CORE/issues");
    await expect(page.getByRole("tab", { name: "Architecture" })).toHaveCount(0);
    expect(failures).toEqual([]);
  } finally {
    await context.close();
  }
});
