/** @stack real the settings of a project saved, refused and re-read on its tab Settings */
import { createHash } from "node:crypto";

import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import { badgeLow } from "../web/src/theme/classes";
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
import { openIssueDetails } from "./issue-details";
import {
  answerTo,
  dropFirstAnswer,
  firstWritePerKey,
  runClockUntil,
  watchWrites,
} from "./keyed-writes";
import {
  repositoriesOf,
  repositoryRow,
  settingsOf,
  settingValue,
  typeRepository,
  typeSetting,
} from "./project-settings";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.use({ viewport: { height: 900, width: 1440 } });

const SETTINGS = settingsOf("CORE");
const ASSIGNEE = "Default assignee";
const REPOSITORY = "Default repository";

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

// SLOW(>=2s): two people sign in, and each change is read again after a reload.
test("the owner adds and removes a person and hands the project over, a reload shows each, and who is not the owner gets no control", async ({
  browser,
  page,
}) => {
  const bea = await asUser(browser, "bea@example.com");
  await (await asUser(browser, "xia@example.com")).close();
  await createProject({ key: "CORE", name: "Core" });
  await page.goto(SETTINGS);
  const people = page.getByRole("region", { exact: true, name: "People with access" });
  const row = (person: string) => people.getByRole("row", { exact: true, name: person });
  const add = page.getByRole("button", { exact: true, name: "Add a person" });
  await add.click();
  const offers = page.getByRole("listbox", { exact: true, name: "People with access options" });
  await offers.getByRole("option", { exact: true, name: "bea@example.com" }).click();
  await offers.getByRole("option", { exact: true, name: "xia@example.com" }).click();
  await page.keyboard.press("Escape");
  await expect(row("bea@example.com")).toBeVisible();
  await expect(row("xia@example.com")).toBeVisible();
  await people.getByRole("button", { exact: true, name: "Remove xia@example.com" }).click();
  await expect(row("xia@example.com")).toHaveCount(0);

  await page.reload();
  await expect(row("bea@example.com")).toBeVisible();
  await expect(row("xia@example.com")).toHaveCount(0);

  await pick(page, "Owner", "bea@example.com");
  await page
    .getByRole("dialog", { exact: true, name: "Transfer CORE?" })
    .getByRole("button", { exact: true, name: "Transfer" })
    .click();
  const owner = settingValue(page, "Owner");
  await expect(owner).toContainText("bea@example.com");
  await page.reload();
  await expect(owner).toContainText("Only the owner and administrators can change who can see it");
  await expect(owner).toContainText("bea@example.com");
  await expect(owner.getByRole("button")).toHaveCount(0);
  await expect(add).toHaveCount(0);
  await expect(page.getByRole("switch")).toHaveCount(0);

  const theirs = await bea.newPage();
  await theirs.goto(SETTINGS);
  await expect(theirs.getByRole("button", { exact: true, name: "Add a person" })).toBeVisible();
  await expect(theirs.getByRole("switch", { name: /^Private project/ })).toBeVisible();
  await bea.close();
});

// SLOW(>=2s): Three page loads, two writes read back from the server, and a retry of the save.
test("a person sets a project's default repository on its tab Settings, a new issue of the project resolves to it, and an empty one puts it back to None", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const pinned = await createIssue({ project: "CORE", repo: "acme/gadgets", title: "Pinned" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const shown = settingValue(page, REPOSITORY);

  try {
    const firstAnswer = dropFirstAnswer(page, `**${coreProject}`, "PATCH");
    const writes = watchWrites(page, "PATCH", coreProject);
    await page.clock.install();
    await page.goto(SETTINGS);
    await expect(shown).toContainText("None");

    await typeSetting(page, REPOSITORY, "acme");
    await expect(shown.getByRole("alert")).toHaveText("Write the repository as owner/name.");
    const field = page.getByRole("textbox", { exact: true, name: REPOSITORY });
    await expect(field).toHaveValue("acme");
    await expect(field).toHaveAttribute("aria-invalid", "true");
    expect(writes).toEqual([]);

    const set = answerTo(page, "PATCH", coreProject);
    await typeSetting(page, REPOSITORY, "acme/widgets");
    const setAnswer = await runClockUntil(page, set);
    expect(await firstAnswer).toBe(200);
    expect(setAnswer.request().postDataJSON()).toEqual({ default_repository: "acme/widgets" });
    expect(writeAnswerRow(await setAnswer.json())).toMatchObject({
      default_repository: "acme/widgets",
      key: "CORE",
    });
    await expect(shown).toContainText("acme/widgets");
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
    await page.goto(`/issues/${inheriting.key}`);
    await openIssueDetails(page);
    const repositoryLabel = `Repository of ${inheriting.key}`;
    const repository = listTrigger(page, repositoryLabel);
    const inheritedBadge = repository.getByText("acme/widgets", { exact: true });
    await expect(inheritedBadge).toBeVisible();
    await expect(inheritedBadge).toContainClass(`${badgeLow.bg} ${badgeLow.text}`);
    await expect(repository).toHaveAccessibleName(`${repositoryLabel} acme/widgets`);
    await expect(repository).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    await repository.click();
    await expect(page.getByRole("combobox", { name: "Search repositories" })).toHaveValue("");
    await expect(
      listOf(page, repositoryLabel).getByRole("option", { selected: true })
    ).toHaveAccessibleName("Inherit");

    await page.goto(SETTINGS);
    await expect(shown).toContainText("acme/widgets");
    const cleared = answerTo(page, "PATCH", coreProject);
    await typeSetting(page, REPOSITORY, "");
    const clearAnswer = await cleared;
    expect(clearAnswer.request().postDataJSON()).toEqual({ default_repository: null });
    const clearedRow = writeAnswerRow(await clearAnswer.json());
    expect(clearedRow).toMatchObject({ key: "CORE" });
    expect(clearedRow).not.toHaveProperty("default_repository");
    await expect(shown).toContainText("None");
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

// SLOW(>=2s): A load of the project, whose tab Settings reads six things, and a save.
test("a default repository written -owner/name is refused under its field with no write sent, and acme/widgets typed next is the one write", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const shown = settingValue(page, REPOSITORY);

  try {
    const writes = watchWrites(page, "PATCH", coreProject);
    await page.goto(SETTINGS);
    await typeSetting(page, REPOSITORY, "-owner/name");
    await expect(shown.getByRole("alert")).toHaveText("Write the repository as owner/name.");
    const field = page.getByRole("textbox", { exact: true, name: REPOSITORY });
    await expect(field).toHaveValue("-owner/name");
    await expect(field).toHaveAttribute("aria-invalid", "true");

    const set = answerTo(page, "PATCH", coreProject);
    await typeSetting(page, REPOSITORY, "acme/widgets");
    expect((await set).status()).toBe(200);
    expect(writes.map(({ input }) => input)).toEqual([{ default_repository: "acme/widgets" }]);
    await expect(shown).toContainText("acme/widgets");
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
  const shown = settingValue(page, REPOSITORY);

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
    await page.goto(SETTINGS);
    await expect(shown).toContainText("acme/widgets");

    await typeSetting(page, REPOSITORY, "acme/gadgets");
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
    await expect(shown).toContainText("acme/gadgets");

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
    await expect(shown).toContainText("acme/widgets");
  } finally {
    await context.close();
  }
});

test("an architecture repository is added after the GitHub App access check, is refused in the dialog once the app is gone, and is removed", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({ "legion/arch": { contents: "write", installation_id: 101 } });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const cell = (words: string) =>
    repositoriesOf(page).getByRole("cell", { exact: true, name: words });

  try {
    await page.goto(SETTINGS);
    const added = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-sources/legion/arch") &&
        response.ok()
    );
    const dialog = await typeRepository(page, "Legion/Arch");
    await added;
    await expect(dialog).toHaveCount(0);
    await expect(repositoryRow(page, "legion/arch")).toBeVisible();
    await expect(cell("main")).toBeVisible();
    await expect(cell("Not yet")).toBeVisible();

    await typeRepository(page, "legion/arch", "no-such-branch");
    await expect(dialog.getByRole("alert")).toContainText(
      "branch no-such-branch of legion/arch: the branch does not exist"
    );
    await seedFakeGithub({});
    await typeRepository(page, "legion/arch", "next");
    await expect(dialog.getByRole("alert")).toContainText(
      "of legion/arch: the GitHub App is not installed"
    );
    await page.screenshot({
      path: testInfo.outputPath("architecture-repository-refused.png"),
      fullPage: true,
    });
    await dialog.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(cell("main")).toBeVisible();
    await expect(cell("no-such-branch")).toHaveCount(0);
    await expect(cell("next")).toHaveCount(0);

    await page.getByRole("button", { exact: true, name: "Remove legion/arch" }).click();
    await expect(repositoriesOf(page).getByText("No repositories.")).toBeVisible();
    await expect(repositoryRow(page, "legion/arch")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): A load of the project, a save, the import a refresh runs, and a removal.
test("an architecture repository typed owner/x.git.git is listed as owner/x.git, and its Refresh and Remove reach that repository", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const files = {
    "api.md": "---\ntitle: HTTP API\ndepends_on: {store: build}\n---\nThe API surface.\n",
    "store.md": "---\ntitle: Store\n---\nThe durable state.\n",
  };
  await seedFakeGithub({ "owner/x.git": { contents: "read", files, installation_id: 101 } });
  const sourcePath = "/api/v2/projects/CORE/architecture-sources/owner/x.git.git";
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const answered = (method: string, path: string) =>
    page.waitForResponse(
      (response) =>
        response.request().method() === method && response.url().endsWith(path) && response.ok()
    );

  try {
    await page.goto(SETTINGS);
    const saved = answered("PUT", sourcePath);
    await typeRepository(page, "owner/x.git.git");
    await saved;
    const row = repositoryRow(page, "owner/x.git");
    await expect(row.getByRole("cell", { exact: true, name: "0" })).toBeVisible();

    const synced = answered("POST", "/api/v2/projects/CORE/architecture-syncs");
    await page.getByRole("button", { exact: true, name: "Refresh owner/x.git" }).click();
    await synced;
    await expect(row.getByRole("cell", { exact: true, name: "2" })).toBeVisible();

    const deleted = answered("DELETE", sourcePath);
    await page.getByRole("button", { exact: true, name: "Remove owner/x.git" }).click();
    await deleted;
    await expect(repositoriesOf(page).getByText("No repositories.")).toBeVisible();
  } finally {
    await context.close();
  }
});

test("Refresh imports the architecture model of a repository, and a rejected model keeps the one before", async ({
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
    await page.goto(SETTINGS);
    const sourceSaved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-sources/legion/arch") &&
        response.ok()
    );
    await typeRepository(page, "legion/arch");
    await sourceSaved;

    const synced = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith("/api/v2/projects/CORE/architecture-syncs") &&
        response.ok()
    );
    await page.getByRole("button", { exact: true, name: "Refresh legion/arch" }).click();
    await synced;
    const row = repositoryRow(page, "legion/arch");
    await expect(row.getByRole("cell", { exact: true, name: "2" })).toBeVisible();
    await expect(row.getByRole("cell", { exact: true, name: "Not yet" })).toHaveCount(0);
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
    await page.getByRole("button", { exact: true, name: "Refresh legion/arch" }).click();
    await rejected;
    await expect(page.getByText(/duplicate component id/)).toBeVisible();
    await expect(
      page.getByText(`The model of ${commit.slice(0, 12)} stays up.`, { exact: false })
    ).toBeVisible();
    await expect(row.getByRole("cell", { exact: true, name: "Failed" })).toBeVisible();
    await expect(row.getByRole("cell", { exact: true, name: "2" })).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("architecture-source-sync-rejected.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): Five loads of a project's tab and two saves, each read back after a reload.
test("a person sets and changes a project's default assignee, and no write clears one", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.goto(SETTINGS);
    const assignee = listTrigger(page, ASSIGNEE);
    await expect(assignee).toHaveText("alice");
    await expect(
      settingValue(page, ASSIGNEE).getByText("Gets each new issue and ask that names nobody else")
    ).toBeVisible();

    await assignee.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob"]);
    for (const login of ["bob", "alice"]) {
      const saved = answerTo(page, "PATCH", coreProject);
      if (login === "bob") {
        await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: login }).click();
      } else {
        await pick(page, ASSIGNEE, login);
      }
      expect((await saved).ok()).toBe(true);
      await page.reload();
      await expect(assignee).toHaveText(login);
    }
    await page.screenshot({
      path: testInfo.outputPath("project-default-assignee-settings.png"),
      fullPage: true,
    });

    const refused = await fetch(new URL(coreProject, baseUrl), {
      body: JSON.stringify({ default_assignee: null }),
      headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
      method: "PATCH",
    });
    expect(refused.status).toBe(400);
    expect(await refused.json()).toMatchObject({ code: "INVALID_PROJECT" });
    await page.reload();
    await expect(assignee).toHaveText("alice");
    await page.goto(settingsOf("OPS"));
    await expect(assignee).toHaveText("bob");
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
    await page.goto(SETTINGS);
    const core = listTrigger(page, ASSIGNEE);
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob"]);

    await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: "bob" }).click();
    await expect(core).toHaveText("bob");
    await expect.poll(() => wire).toEqual(["sent bob"]);

    await pick(page, ASSIGNEE, "alice");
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

test("default assignee picks made when the tab Settings is left and opened again supersede the pick queued before leaving, and the newest is the one sent after the held save", async ({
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
    await page.goto(SETTINGS);
    const core = listTrigger(page, ASSIGNEE);
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob", "carol"]);

    await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: "bob" }).click();
    await expect(core).toHaveText("bob");
    await expect.poll(() => wire).toEqual(["sent bob"]);
    await pick(page, ASSIGNEE, "carol");
    await expect(core).toHaveText("carol");

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await navigation.getByRole("link", { name: "Inbox" }).click();
    await expect(core).toHaveCount(0);
    await navigateInApp(page, SETTINGS);
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob", "carol"]);
    await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: "alice" }).click();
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
    await page.goto(SETTINGS);
    const core = listTrigger(page, ASSIGNEE);
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob", "carol", "dave"]);

    await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: "bob" }).click();
    await expect.poll(() => wire).toEqual(["sent bob"]);
    for (const login of ["carol", "dave", "alice"]) {
      await pick(page, ASSIGNEE, login);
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

test("a default assignee save refused while the tab Settings is left says so when it is opened again", async ({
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
    await page.goto(SETTINGS);
    const core = listTrigger(page, ASSIGNEE);
    await expect(core).toBeEnabled();
    await core.focus();
    await core.click();
    await expect.poll(() => offered(page, ASSIGNEE)).toEqual(["alice", "bob"]);
    await listOf(page, ASSIGNEE).getByRole("option", { exact: true, name: "bob" }).click();

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await navigation.getByRole("link", { name: "Inbox" }).click();
    await expect(core).toHaveCount(0);
    held.resolve();
    await expect.poll(() => answered).toBe(true);

    await navigateInApp(page, SETTINGS);
    await expect(core).toBeEnabled();
    await expect(core).toHaveText("alice");
    await expect(
      page.getByRole("alert").filter({ hasText: "the default assignee save was refused" })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a default assignee the page has not read yet is never shown as nobody", async ({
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
    await page.goto(SETTINGS);
    const shown = settingValue(page, ASSIGNEE);
    await expect(shown).toContainText("Loading…");
    await expect(shown).not.toContainText(/None|Unassigned/);
    await expect(shown.getByRole("button")).toHaveCount(0);

    read = "fail";
    held.resolve();
    await page.reload();
    const loadError = shown
      .getByRole("alert")
      .filter({ hasText: "Could not load the default assignee." });
    await expect
      .poll(
        async () => {
          await page.clock.runFor(QUERY_RETRY_DELAY_MS + 50);
          return loadError.count();
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(1);
    await expect(shown).not.toContainText(/None|Unassigned/);

    read = "pass";
    await loadError.getByRole("button", { name: "Retry loading the default assignee" }).click();
    await expect(listTrigger(page, ASSIGNEE)).toHaveText("alice");
    await expect(loadError).toHaveCount(0);
  } finally {
    await context.close();
  }
});
