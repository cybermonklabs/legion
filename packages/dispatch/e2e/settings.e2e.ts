/** @stack real project defaults and architecture sources saved, refused and re-read */
import { createHash } from "node:crypto";

import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import { repoControlName, repoTextControlName } from "../web/src/features/issue/RepoControl";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  baseUrl,
  createIssue,
  createProject,
  getIssue,
  listProjectDefaultAssignees,
  putProjectDefaultAssignee,
  putProjectDefaultRepository,
  userHeaders,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { listTrigger } from "./filters";
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import {
  answerTo,
  dropFirstAnswer,
  firstWritePerKey,
  runClockUntil,
  watchWrites,
} from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

function listOf(page: Page, label: string): Locator {
  return page.getByRole("listbox", { exact: true, name: `${label} options` });
}

async function pick(page: Page, label: string, option: string): Promise<void> {
  await listTrigger(page, label).click();
  await listOf(page, label).getByRole("option", { exact: true, name: option }).click();
}

function offered(page: Page, label: string): Promise<string[]> {
  return listOf(page, label)
    .getByRole("option")
    .evaluateAll((options) =>
      options.map((option) =>
        [...option.children]
          .filter((part) => part.getAttribute("aria-hidden") !== "true")
          .map((part) => part.textContent ?? "")
          .join("")
      )
    );
}

const coreProject = "/api/v2/projects/CORE";

function readsDefaultAssignees(url: URL): boolean {
  return (
    url.pathname === "/api/v2/projects" && url.searchParams.get("include") === "default_assignee"
  );
}

function writeAnswerRow(answer: Record<string, unknown>): Record<string, unknown> {
  const { write_recipients: recipients, ...row } = answer;
  expect(recipients).toEqual({
    known: expect.any(Boolean),
    items: expect.any(Array),
    event_ids: expect.any(Array),
  });
  return row;
}

// SLOW(>=2s): Three page loads, two writes read back from the server, and a retry of the save.
test("a person sets a project's default repository in Settings, a new issue of the project resolves to it, and Clear puts it back to None", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const pinned = await createIssue({ project: "CORE", repo: "acme/gadgets", title: "Pinned" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const box = page.getByRole("textbox", { exact: true, name: "Default repository of CORE" });
  const save = page.getByRole("button", {
    exact: true,
    name: "Save the default repository of CORE",
  });
  const clear = page.getByRole("button", {
    exact: true,
    name: "Clear the default repository of CORE",
  });

  try {
    const firstAnswer = dropFirstAnswer(page, `**${coreProject}`, "PATCH");
    const writes = watchWrites(page, "PATCH", coreProject);
    await page.clock.install();
    await page.goto("/settings");
    await expect(
      page.locator("main").getByRole("heading", { exact: true, name: "Projects" })
    ).toBeVisible();
    await expect(
      page.getByRole("columnheader", { exact: true, name: "Default repository" })
    ).toBeVisible();
    await expect(box).toHaveValue("");
    await expect(box).toHaveAttribute("placeholder", "None");
    await expect(clear).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "Repositories → Projects" })).toHaveCount(0);

    await box.fill("acme");
    await save.click();
    await expect(
      page.getByRole("alert").filter({ hasText: "Write the repository as owner/name." })
    ).toBeVisible();
    await expect(box).toHaveValue("acme");
    await expect(box).toHaveAttribute("aria-invalid", "true");
    expect(writes).toEqual([]);

    const set = answerTo(page, "PATCH", coreProject);
    await box.fill("acme/widgets");
    await save.click();
    const setAnswer = await runClockUntil(page, set);
    expect(await firstAnswer).toBe(200);
    expect(setAnswer.request().postDataJSON()).toEqual({ default_repository: "acme/widgets" });
    expect(writeAnswerRow(await setAnswer.json())).toMatchObject({
      default_repository: "acme/widgets",
      key: "CORE",
    });
    await expect(box).toHaveValue("acme/widgets");
    await expect(clear).toBeVisible();
    const shot = testInfo.outputPath(`repository-default-${testInfo.project.name}.png`);
    await page.screenshot({ fullPage: true, path: shot });
    await testInfo.attach(`repository default (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    const inheriting = await createIssue({ force: true, project: "CORE", title: "Inheriting" });
    expect(inheriting).toMatchObject({ repo: null, resolved_repo: "acme/widgets" });
    expect(await getIssue(pinned.key)).toMatchObject({
      repo: "acme/gadgets",
      resolved_repo: "acme/gadgets",
    });
    await gotoIssue(page, `/issues/${inheriting.key}`);
    await openDetails(page);
    const repositoryRow = detailsRow(page, PROPERTY_LABELS.repository);
    const repository = repositoryRow.getByRole("button", {
      exact: true,
      name: repoTextControlName(inheriting.key, {
        resolvedRepo: "acme/widgets",
        words: { CONTROL_LABELS },
      }),
    });
    await expect(repository).toHaveText("acme/widgets");
    await expect(repository).toHaveAccessibleDescription(
      `acme/widgets, ${CONTROL_LABELS.repository_inherited}`
    );
    await repository.click();
    const repositoryBox = repositoryRow.getByRole("combobox", {
      exact: true,
      name: repoControlName(inheriting.key),
    });
    await expect(repositoryBox).toHaveValue("");
    await expect(repositoryBox).toHaveAttribute("placeholder", "acme/widgets");

    await page.goto("/settings");
    await expect(box).toHaveValue("acme/widgets");
    const cleared = answerTo(page, "PATCH", coreProject);
    await clear.click();
    const clearAnswer = await cleared;
    expect(clearAnswer.request().postDataJSON()).toEqual({ default_repository: null });
    const clearedRow = writeAnswerRow(await clearAnswer.json());
    expect(clearedRow).toMatchObject({ key: "CORE" });
    expect(clearedRow).not.toHaveProperty("default_repository");
    await expect(box).toHaveValue("");
    await expect(box).toHaveAttribute("placeholder", "None");
    await expect(clear).toHaveCount(0);
    await expect
      .poll(() => getIssue(inheriting.key))
      .toMatchObject({ repo: null, resolved_repo: null });
    expect(await getIssue(pinned.key)).toMatchObject({
      repo: "acme/gadgets",
      resolved_repo: "acme/gadgets",
    });
    const firstWrites = firstWritePerKey(writes);
    expect(writes.length).toBeGreaterThan(firstWrites.length);
    expect(firstWrites).toEqual([
      { input: { default_repository: "acme/widgets" }, key: expect.any(String) },
      { input: { default_repository: null }, key: expect.any(String) },
    ]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): A load of Settings, each of whose sections reads its own settings, and a save.
test("a default repository written -owner/name is refused at its box with no write sent, and acme/widgets typed next is the one write", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const box = page.getByRole("textbox", { exact: true, name: "Default repository of CORE" });
  const save = page.getByRole("button", {
    exact: true,
    name: "Save the default repository of CORE",
  });

  try {
    const writes = watchWrites(page, "PATCH", coreProject);
    await page.goto("/settings");
    await expect(box).toHaveValue("");

    await box.fill("-owner/name");
    await save.click();
    await expect(page.getByRole("cell").filter({ has: box }).getByRole("alert")).toHaveText(
      "Write the repository as owner/name."
    );
    await expect(box).toHaveValue("-owner/name");
    await expect(box).toHaveAttribute("aria-invalid", "true");

    const set = answerTo(page, "PATCH", coreProject);
    await box.fill("acme/widgets");
    await save.click();
    expect((await set).status()).toBe(200);
    expect(writes.map(({ input }) => input)).toEqual([{ default_repository: "acme/widgets" }]);
    await expect(box).toHaveValue("acme/widgets");
  } finally {
    await context.close();
  }
});

test("a late answer to a default repository save does not undo a default another browser set since", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const box = page.getByRole("textbox", { exact: true, name: "Default repository of CORE" });

  try {
    const held = Promise.withResolvers<void>();
    const savedOnServer = Promise.withResolvers<void>();
    await page.route(`**${coreProject}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const response = await route.fetch();
      savedOnServer.resolve();
      await held.promise;
      return route.fulfill({ response });
    });
    await page.goto("/settings");
    await expect(box).toHaveValue("acme/widgets");

    await box.fill("acme/gadgets");
    await page
      .getByRole("button", { exact: true, name: "Save the default repository of CORE" })
      .click();
    await savedOnServer.promise;
    const heard = page.waitForResponse(
      async (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === "/api/v1/projects" &&
        ((await response.json()) as { default_repo?: string; key: string }[]).some(
          (project) => project.key === "CORE" && project.default_repo === "acme/widgets"
        )
    );
    await putProjectDefaultRepository("CORE", "acme/widgets");
    await heard;
    await expect(box).toHaveValue("acme/gadgets");

    const answered = answerTo(page, "PATCH", coreProject);
    const readAgain = answered.then(() =>
      page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === "/api/v1/projects"
      )
    );
    held.resolve();
    await answered;
    await readAgain;
    await expect(box).toHaveValue("acme/widgets");
  } finally {
    await context.close();
  }
});

test("a human creates a project from Settings and immediately creates an issue under it", async ({
  browser,
}, testInfo) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    await expect(
      page.locator("main").getByRole("heading", { exact: true, name: "Projects" })
    ).toBeVisible();
    await page.getByLabel("Key", { exact: true }).fill("qa");
    await page.getByLabel("Name", { exact: true }).fill("Quality");
    const defaultAssignee = page.getByRole("button", { name: /^Default assignee(?! of )/ });
    await expect(defaultAssignee).toHaveText("alice");
    await page.getByRole("button", { name: "New project" }).click();
    await expect(page.getByRole("cell", { exact: true, name: "QA" })).toBeVisible();
    await listTrigger(page, "Source project").click();
    await expect(
      listOf(page, "Source project").getByRole("option", { exact: true, name: "QA · Quality" })
    ).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(listTrigger(page, "Default assignee of QA")).toHaveText("alice");
    await page.screenshot({
      path: testInfo.outputPath("project-create-settings.png"),
      fullPage: true,
    });

    const issue = await createIssue({ project: "QA", title: "Track quality issues" });
    expect(issue.key).toBe("QA-1");

    await page.goto(`/issues/${issue.key}`);
    await expect(page).toHaveTitle(`${issue.key} · ${issue.title} · Dispatch`);
  } finally {
    await context.close();
  }
});

test("an architecture source saves after the GitHub App access check, fails inline once uninstalled, and deletes", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({ "legion/arch": { contents: "write", installation_id: 101 } });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    await expect(page.getByRole("heading", { name: "Architecture sources" })).toBeVisible();
    await pick(page, "Source project", "CORE · Core");
    await page.getByLabel("Source repository").fill("Legion/Arch");
    const sourceSaved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-sources/legion/arch") &&
        response.ok()
    );
    await page.getByRole("button", { name: "Add source" }).click();
    await sourceSaved;
    await expect(page.getByRole("cell", { exact: true, name: "legion/arch" })).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "main" })).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "Access verified" })).toBeVisible();

    await pick(page, "Source project", "CORE · Core");
    await page.getByLabel("Source repository").fill("legion/arch");
    await page.getByLabel("Branch", { exact: true }).fill("no-such-branch");
    await page.getByRole("button", { name: "Add source" }).click();
    await expect(
      page
        .getByRole("alert")
        .filter({ hasText: "branch no-such-branch of legion/arch: the branch does not exist" })
    ).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "main" })).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "no-such-branch" })).toHaveCount(0);
    await page.getByLabel("Branch", { exact: true }).fill("main");

    await seedFakeGithub({});
    await pick(page, "Source project", "CORE · Core");
    await page.getByLabel("Source repository").fill("legion/arch");
    await page.getByLabel("Branch", { exact: true }).fill("next");
    await page.getByRole("button", { name: "Add source" }).click();
    await expect(
      page.getByRole("alert").filter({ hasText: "of legion/arch: the GitHub App is not installed" })
    ).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "legion/arch" })).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "main" })).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "next" })).toHaveCount(0);
    await page.screenshot({
      path: testInfo.outputPath("architecture-source-settings.png"),
      fullPage: true,
    });

    await page
      .getByRole("button", { name: "Delete architecture source legion/arch for CORE" })
      .click();
    await expect(page.getByText("No architecture sources yet.")).toBeVisible();
    await expect(page.getByRole("cell", { exact: true, name: "legion/arch" })).not.toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): A load of Settings, a save, the import a refresh runs, and a delete.
test("an architecture source typed owner/x.git.git is listed as owner/x.git, and its refresh and delete reach that source", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const files = {
    "api.md": "---\ntitle: HTTP API\ndepends_on: {store: build}\n---\nThe API surface.\n",
    "store.md": "---\ntitle: Store\n---\nThe durable state.\n",
  };
  await seedFakeGithub({ "owner/x.git": { contents: "read", files, installation_id: 101 } });
  const commit = createHash("sha1").update(JSON.stringify(files)).digest("hex");
  const sourcePath = "/api/v2/projects/CORE/architecture-sources/owner/x.git.git";
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const answered = (method: string, path: string) =>
    page.waitForResponse(
      (response) =>
        response.request().method() === method && response.url().endsWith(path) && response.ok()
    );

  try {
    await page.goto("/settings");
    await pick(page, "Source project", "CORE · Core");
    await page.getByLabel("Source repository").fill("owner/x.git.git");
    const saved = answered("PUT", sourcePath);
    await page.getByRole("button", { name: "Add source" }).click();
    await saved;
    await expect(page.getByRole("cell", { exact: true, name: "owner/x.git" })).toBeVisible();

    const synced = answered("POST", "/api/v2/projects/CORE/architecture-syncs");
    await page
      .getByRole("button", { name: "Refresh architecture source owner/x.git for CORE" })
      .click();
    await synced;
    await expect(page.getByText(`Synced ${commit.slice(0, 12)} · 2 components`)).toBeVisible();

    const deleted = answered("DELETE", sourcePath);
    await page
      .getByRole("button", { name: "Delete architecture source owner/x.git for CORE" })
      .click();
    await deleted;
    await expect(page.getByText("No architecture sources yet.")).toBeVisible();
  } finally {
    await context.close();
  }
});

test("Refresh imports the architecture model and a rejected model keeps the previous import", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const files = {
    "api.md": "---\ntitle: HTTP API\ndepends_on: {store: build}\n---\nThe API surface.\n",
    "store.md": "---\ntitle: Store\n---\nThe durable state.\n",
  };
  await seedFakeGithub({ "legion/arch": { contents: "read", files, installation_id: 101 } });
  const commit = createHash("sha1").update(JSON.stringify(files)).digest("hex");
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    await pick(page, "Source project", "CORE · Core");
    await page.getByLabel("Source repository").fill("legion/arch");
    const sourceSaved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-sources/legion/arch") &&
        response.ok()
    );
    await page.getByRole("button", { name: "Add source" }).click();
    await sourceSaved;

    const synced = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
        response.ok()
    );
    await page
      .getByRole("button", { name: "Refresh architecture source legion/arch for CORE" })
      .click();
    await synced;
    await expect(page.getByText(`Synced ${commit.slice(0, 12)} · 2 components`)).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("architecture-source-synced.png"),
      fullPage: true,
    });

    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: { "Api.md": "Duplicate casing.\n", "api.md": "Original.\n" },
        installation_id: 101,
      },
    });
    const rejected = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
        response.ok()
    );
    await page
      .getByRole("button", { name: "Refresh architecture source legion/arch for CORE" })
      .click();
    await rejected;
    await expect(page.getByText(/duplicate component id/)).toBeVisible();
    await expect(
      page.getByText(`Previous model stays up at ${commit.slice(0, 12)} · 2 components`)
    ).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("architecture-source-sync-rejected.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});

test("Settings stays inside the viewport @phone", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const width = testInfo.project.name === "chromium" ? 1280 : 390;
    if (testInfo.project.name === "chromium") {
      await page.setViewportSize({ height: 900, width });
    }
    await page.goto("/settings");
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Architecture sources" })).toBeVisible();

    const measured = await page.evaluate(() => ({
      client: document.documentElement.clientWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(measured.scroll).toBeLessThanOrEqual(measured.client);
  } finally {
    await alice.close();
  }
});

test("a person sets and changes a project's default assignee, and no write clears one", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    const ops = listTrigger(page, "Default assignee of OPS");
    await expect(core).toBeVisible();
    await expect(
      page.getByText("Every project names a default assignee, and it cannot be cleared")
    ).toBeVisible();
    await expect(
      page.getByText("Every project names a default assignee, and it cannot be cleared")
    ).toContainText(
      "A question without an explicit recipient also reaches that person when its issue is unassigned or it is on a project document."
    );
    await expect(core).toHaveText("alice");
    await expect(ops).toBeEnabled();
    await expect(ops).toHaveText("bob");

    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, "Default assignee of CORE")).toEqual(["alice", "bob"]);

    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" && new URL(response.url()).pathname === coreProject
    );
    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "bob" })
      .click();
    expect((await saved).ok()).toBe(true);

    await page.reload();
    await expect(core).toHaveText("bob");
    await page.screenshot({
      path: testInfo.outputPath("project-default-assignee-settings.png"),
      fullPage: true,
    });

    const changed = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" && new URL(response.url()).pathname === coreProject
    );
    await core.focus();
    await pick(page, "Default assignee of CORE", "alice");
    expect((await changed).ok()).toBe(true);
    await page.reload();
    await expect(core).toHaveText("alice");
    await expect(ops).toBeEnabled();
    await expect(ops).toHaveText("bob");

    const refused = await fetch(new URL(coreProject, baseUrl), {
      body: JSON.stringify({ default_assignee: null }),
      headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
      method: "PATCH",
    });
    expect(refused.status).toBe(400);
    expect(await refused.json()).toMatchObject({ code: "INVALID_PROJECT" });
    await page.reload();
    await expect(core).toHaveText("alice");
    const defaults = await listProjectDefaultAssignees({ as: "user", login: "alice" });
    expect(defaults.map((row) => [row.project, row.assignee]).sort()).toEqual([
      ["CORE", "alice"],
      ["OPS", "bob"],
    ]);
  } finally {
    await context.close();
  }
});

test("a default assignee picked while the last pick is saving waits its turn, and the last pick is the one kept", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const held = Promise.withResolvers<void>();
    const wire: string[] = [];
    await page.route(`**${coreProject}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const { default_assignee: assignee } = route.request().postDataJSON() as {
        default_assignee: string;
      };
      const first = wire.length === 0;
      wire.push(`sent ${assignee}`);
      if (!first) return route.fallback();
      await held.promise;
      const response = await route.fetch();
      wire.push(`answered ${assignee}`);
      return route.fulfill({ response });
    });
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, "Default assignee of CORE")).toEqual(["alice", "bob"]);

    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "bob" })
      .click();
    await expect(core).toHaveText("bob");
    await expect.poll(() => wire).toEqual(["sent bob"]);

    await pick(page, "Default assignee of CORE", "alice");
    await expect(core).toHaveText("alice");
    expect(wire).toEqual(["sent bob"]);

    const second = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === coreProject &&
        response.request().postDataJSON()?.default_assignee === "alice"
    );
    held.resolve();
    expect((await second).ok()).toBe(true);
    expect(wire).toEqual(["sent bob", "answered bob", "sent alice"]);
    await expect(core).toHaveText("alice");

    await page.reload();
    await expect(core).toHaveText("alice");
    const defaults = await listProjectDefaultAssignees({ as: "user", login: "alice" });
    expect(defaults.filter((row) => row.project === "CORE")).toEqual([
      { assignee: "alice", project: "CORE" },
    ]);
  } finally {
    await context.close();
  }
});

test("default assignee picks made when Settings is left and reopened supersede the pick queued before leaving, and the newest is the one sent after the held save", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  await createProject({ key: "QA", name: "Quality" }, { login: "carol" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const held = Promise.withResolvers<void>();
    const wire: string[] = [];
    await page.route(`**${coreProject}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const { default_assignee: assignee } = route.request().postDataJSON() as {
        default_assignee: string;
      };
      const first = wire.length === 0;
      wire.push(`sent ${assignee}`);
      if (first) await held.promise;
      const response = await route.fetch();
      wire.push(`answered ${assignee}`);
      return route.fulfill({ response });
    });
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await core.focus();
    await core.click();
    await expect
      .poll(() => offered(page, "Default assignee of CORE"))
      .toEqual(["alice", "bob", "carol"]);

    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "bob" })
      .click();
    await expect(core).toHaveText("bob");
    await expect.poll(() => wire).toEqual(["sent bob"]);
    await pick(page, "Default assignee of CORE", "carol");
    await expect(core).toHaveText("carol");

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await navigation.getByRole("link", { name: "Inbox" }).click();
    await expect(core).toHaveCount(0);
    await navigation.getByRole("link", { name: "Settings" }).click();
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect
      .poll(() => offered(page, "Default assignee of CORE"))
      .toEqual(["alice", "bob", "carol"]);
    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "alice" })
      .click();
    await expect(core).toHaveText("alice");

    held.resolve();
    await expect.poll(() => wire.includes("answered alice")).toBe(true);
    await expect(core).toHaveText("alice");

    await page.reload();
    await expect(core).toHaveText("alice");
    const defaults = await listProjectDefaultAssignees({ as: "user", login: "alice" });
    expect(defaults.filter((row) => row.project === "CORE")).toEqual([
      { assignee: "alice", project: "CORE" },
    ]);
    expect(wire).toEqual(["sent bob", "answered bob", "sent alice", "answered alice"]);
  } finally {
    await context.close();
  }
});

test("default assignee picks made while a save is out are superseded by the newest, so only it follows the save", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  await createProject({ key: "QA", name: "Quality" }, { login: "carol" });
  await createProject({ key: "ENG", name: "Engineering" }, { login: "dave" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const held = Promise.withResolvers<void>();
    const wire: string[] = [];
    await page.route(`**${coreProject}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      const { default_assignee: assignee } = route.request().postDataJSON() as {
        default_assignee: string;
      };
      const first = wire.length === 0;
      wire.push(`sent ${assignee}`);
      if (first) await held.promise;
      const response = await route.fetch();
      wire.push(`answered ${assignee}`);
      return route.fulfill({ response });
    });
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect
      .poll(() => offered(page, "Default assignee of CORE"))
      .toEqual(["alice", "bob", "carol", "dave"]);

    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "bob" })
      .click();
    await expect.poll(() => wire).toEqual(["sent bob"]);
    for (const login of ["carol", "dave", "alice"]) {
      await pick(page, "Default assignee of CORE", login);
      await expect(core).toHaveText(login);
    }

    held.resolve();
    await expect.poll(() => wire.includes("answered alice")).toBe(true);
    await expect(core).toHaveText("alice");
    expect(wire).toEqual(["sent bob", "answered bob", "sent alice", "answered alice"]);
    const defaults = await listProjectDefaultAssignees({ as: "user", login: "alice" });
    expect(defaults.filter((row) => row.project === "CORE")).toEqual([
      { assignee: "alice", project: "CORE" },
    ]);
  } finally {
    await context.close();
  }
});

test("a default assignee save refused while Settings is left says so when Settings is reopened", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  await putProjectDefaultAssignee("CORE", { assignee: "alice" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    const held = Promise.withResolvers<void>();
    let answered = false;
    await page.route(`**${coreProject}`, async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      await held.promise;
      answered = true;
      return route.fulfill({
        json: { code: "ASSIGNEE_NOT_ALLOWED", error: "the default assignee save was refused" },
        status: 400,
      });
    });
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, "Default assignee of CORE")).toEqual(["alice", "bob"]);
    await listOf(page, "Default assignee of CORE")
      .getByRole("option", { exact: true, name: "bob" })
      .click();

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await navigation.getByRole("link", { name: "Inbox" }).click();
    await expect(core).toHaveCount(0);
    held.resolve();
    await expect.poll(() => answered).toBe(true);

    await navigation.getByRole("link", { name: "Settings" }).click();
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await expect(
      page.getByRole("alert").filter({ hasText: "the default assignee save was refused" })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a default assignee the page has not read yet is never shown as Unassigned", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultAssignee("CORE", { assignee: "alice" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    let read: "hold" | "fail" | "pass" = "hold";
    const held = Promise.withResolvers<void>();
    await page.route(readsDefaultAssignees, async (route) => {
      if (read === "hold") {
        await held.promise;
        return route.abort().catch(() => {});
      }
      if (read === "fail") {
        return route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 });
      }
      return route.fallback();
    });
    await page.clock.install();
    await page.goto("/settings");
    const core = listTrigger(page, "Default assignee of CORE");
    await expect(core).toBeVisible();
    await expect(core).toBeDisabled();
    await expect(core).not.toHaveText(/Unassigned/);
    await expect(core).toHaveText("Loading…");

    read = "fail";
    held.resolve();
    await page.reload();
    const loadError = page
      .getByRole("alert")
      .filter({ hasText: "Couldn't load the default assignees." });
    await expect
      .poll(
        async () => {
          await page.clock.runFor(QUERY_RETRY_DELAY_MS + 50);
          return loadError.count();
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(1);
    await expect(core).toBeDisabled();
    await expect(core).toHaveText("Unavailable");

    read = "pass";
    await loadError.getByRole("button", { name: "Retry" }).click();
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await expect(loadError).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("while a token's scope change is out, its other scope boxes look as boxes that cannot be pressed", async ({
  page,
}) => {
  const writes: string[] = [];
  const held = Promise.withResolvers<void>();
  await page.route("**/api/v2/me/agent-tokens/*", async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    writes.push(new URL(route.request().url()).pathname);
    await held.promise;
    return route.fallback();
  });
  await page.goto("/settings");
  await page.getByRole("button", { name: "New token" }).click();
  const newToken = page.getByRole("dialog", { name: "New token" });
  await newToken.getByLabel("Label", { exact: true }).fill("Scoped");
  await newToken.getByRole("button", { name: "Create token" }).click();
  await expect(newToken).toHaveCount(0);
  const editScoped = page.getByRole("button", { exact: true, name: "Edit Scoped" });
  const edit = page.getByRole("dialog", { name: "Edit Scoped" });
  await editScoped.click();
  const actAsYou = edit.getByRole("checkbox", { exact: true, name: "Act as you (Scoped)" });
  const approve = edit.getByRole("checkbox", {
    exact: true,
    name: "Approve and control credentials (Scoped)",
  });
  await expect(approve).toBeChecked();
  await expect(actAsYou).toBeChecked();
  await page.mouse.move(0, 0);
  const atRest = await actAsYou.screenshot();

  await approve.click();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect.poll(() => writes.length).toBe(1);
  await page.mouse.move(0, 0);
  await expect
    .poll(async () => (await actAsYou.screenshot()).equals(atRest), {
      message: "a scope box held by the change still looks as it does at rest",
    })
    .toBe(false);

  held.resolve();
  await expect(edit).toHaveCount(0);
  await editScoped.click();
  await expect(approve).not.toBeChecked();
  await page.mouse.move(0, 0);
  await expect
    .poll(async () => (await actAsYou.screenshot()).equals(atRest), {
      message: "the scope box does not look as it did at rest once the change is answered",
    })
    .toBe(true);
  await expect(actAsYou).toBeChecked();
  expect(writes).toHaveLength(1);
});
