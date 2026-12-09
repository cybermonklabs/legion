/** @stack real these rows need the real server to enforce project ownership across two signed-in
 *  people, persist group membership, and apply the configured administrator's member changes and
 *  refusals. A recording cannot show that those writes changed the database or that the refused
 *  write did not. */
import { randomUUID } from "node:crypto";
import { rm } from "node:fs/promises";
import { createProject } from "./api";
import { harnessVariables, stacksVariable, stackValue } from "./harness-ports";
import { startHarness } from "./harness-start";
import { watchLiveSockets } from "./live-socket-watch";
import { dropDatabase, sql, sqlAt } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser, signIn } from "./users";

const project = { key: "CORE", name: "Core project" };
const projectPath = `/projects/${project.key}`;
const newcomer = "new-member@example.test";

// These rows run in the full Chromium lane. The pull-request lane has a fixed real-stack budget.
// SLOW(>=2s): The owner and the reader open separate browser contexts and load the Access tab.
test("the owner adds a person and a non-owner reads the same access list", async ({
  browser,
  page,
}) => {
  await createProject(project, { login: "alice" });
  await page.goto(projectPath);
  const accessTab = page.getByRole("tab", { name: "Access", exact: true });
  await expect(accessTab).toBeVisible();
  await accessTab.click();
  await expect(page).toHaveURL(`${projectPath}/access`);
  const access = page.getByRole("tabpanel", { name: "Access" });
  await expect(access.getByText("Owner: alice", { exact: true })).toBeVisible();

  const people = access.getByRole("region", { name: "People on the access list" });
  await expect(people.getByText("No people on the access list.")).toBeVisible();
  await people.getByRole("textbox", { name: "Add a person" }).fill(newcomer);
  await people.getByRole("button", { name: "Add person", exact: true }).click();
  const added = people.getByRole("listitem").filter({ hasText: newcomer });
  await expect(added.getByText(newcomer, { exact: true })).toBeVisible();
  await expect(added.getByText("Not signed in yet", { exact: true })).toBeVisible();
  await expect(access.getByRole("region", { name: "Personal tokens" })).toBeVisible();

  const bob = await asUser(browser, "bob");
  try {
    const reader = await bob.newPage();
    await reader.goto(`${projectPath}/access`);
    const readOnly = reader.getByRole("tabpanel", { name: "Access" });
    await expect(
      readOnly.getByText("Only alice, the project's owner, changes who may see it.", {
        exact: true,
      })
    ).toBeVisible();
    await expect(readOnly.getByText(newcomer, { exact: true })).toBeVisible();
    await expect(readOnly.getByRole("textbox", { name: "Add a person" })).toBeDisabled();
    await expect(readOnly.getByRole("button", { name: "Add person", exact: true })).toBeDisabled();
    await expect(readOnly.getByRole("button", { name: `Remove ${newcomer}` })).toBeDisabled();
    await expect(readOnly.getByRole("combobox", { name: "Add a group" })).toBeDisabled();
    await expect(readOnly.getByRole("textbox", { name: "Give this project to" })).toBeDisabled();
    await expect(readOnly.getByRole("region", { name: "Personal tokens" })).toHaveCount(0);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): The owner and limited member open separate pages and the member waits for a live update.
test("a limited member's open projects list shows a project when its owner adds them", async ({
  browser,
  page,
}) => {
  test.skip(
    Boolean(process.env.PLAYWRIGHT_BASE_URL),
    "needs the local database to seed membership"
  );
  await createProject(project, { login: "alice" });
  await sql(
    `insert into people (email, member_kind) values (${sqlLiteral(newcomer)}, 'restricted')`
  );

  await page.goto(`${projectPath}/access`);
  const people = page.getByRole("region", { name: "People on the access list" });
  await people.getByRole("textbox", { name: "Add a person" }).fill(newcomer);

  const member = await asUser(browser, newcomer);
  try {
    const reader = await member.newPage();
    const sockets = watchLiveSockets(reader);
    await reader.goto("/settings");
    const projects = reader.getByRole("table", { name: "Projects", exact: true });
    const entry = projects.getByRole("cell", { name: project.name, exact: true });
    await expect(
      projects.getByRole("cell", { name: "No projects yet.", exact: true })
    ).toBeVisible();
    await expect(entry).toHaveCount(0);
    await expect.poll(() => sockets.received).toContain("events_start");

    await people.getByRole("button", { name: "Add person", exact: true }).click();
    await expect(people.getByText(newcomer, { exact: true })).toBeVisible();
    await expect(entry).toBeVisible();
  } finally {
    await member.close();
  }
});

// SLOW(>=2s): Settings loads after sign-in and saves a group through the real server.
test("a full member creates a group and sees its members in Settings", async ({ page }) => {
  await page.goto("/settings#groups-heading");
  await expect(page.getByRole("heading", { name: "Settings", level: 1 })).toBeVisible();
  const groups = page.getByRole("region", { name: "Groups", exact: true });
  await expect(groups.getByRole("heading", { name: "Groups", exact: true })).toBeVisible();
  await expect(groups.getByText("No groups yet.")).toBeVisible();
  await groups.getByRole("textbox", { name: "Group name" }).fill("release-reviewers");
  await groups
    .getByRole("textbox", { name: "Member emails (separate with commas or lines)" })
    .fill("riley@example.test\nsam@example.test");
  await groups.getByRole("button", { name: "New group" }).click();
  const group = groups.getByRole("row").filter({
    has: page.getByRole("rowheader", { name: "release-reviewers", exact: true }),
  });
  await expect(group.getByRole("cell", { name: "alice", exact: true })).toBeVisible();
  await expect(group.getByText("riley@example.test (not signed in yet)")).toBeVisible();
  await expect(group.getByText("sam@example.test (not signed in yet)")).toBeVisible();
});

// SLOW(>=2s): Only the Members row starts an admin server, on a new database it migrates.
test("an admin can pre-register a limited member but cannot downgrade a project owner", async ({
  browser,
}, testInfo) => {
  // Building and starting a separate stack can exceed the default timeout in an issue pod.
  test.setTimeout(240_000);
  test.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "needs a local Postgres for its own server");
  const stackDatabase = stackValue(process.env, "DATABASE_URL");
  const parts = postgresUrlParts(stackDatabase ?? "");
  if (!stackDatabase || !parts) throw new Error("the Playwright stack needs a Postgres URL");
  const name = `project_access_${randomUUID().replaceAll("-", "")}`;
  const database = `${parts.server}/${name}${parts.tail}`;
  const admin = "access-admin@example.test";
  const owner = "project-owner@example.test";
  await sqlAt(stackDatabase, [`create database ${name}`]);
  try {
    const harness = await startHarness({
      env: {
        // A separate stack gets new ports, not the shared stack's manifest or fixed ports.
        ...Object.fromEntries(Object.values(harnessVariables).map((variable) => [variable, ""])),
        [stacksVariable]: "",
        DATABASE_URL: database,
        DISPATCH_E2E_ADMINS: admin,
        DISPATCH_E2E_FILE_STORE_ENDPOINT: "",
        DISPATCH_E2E_NATS_URLS: "",
      },
      logDir: testInfo.outputPath("admin-stack"),
    });
    try {
      const baseURL = `http://127.0.0.1:${harness.env.DISPATCH_E2E_PORT}`;
      const context = await asUser(browser, owner, { baseURL });
      try {
        // A new project's default assignee is its owner. Sign them in before seeding it.
        await createProject(
          { ...project, default_assignee: owner },
          { as: "agent", baseUrl: baseURL }
        );
        await signIn(context, admin);
        const page = await context.newPage();
        await page.goto("/settings#members-heading");
        await expect(page.getByRole("heading", { name: "Settings", level: 1 })).toBeVisible();
        const members = page.getByRole("region", { name: "Members", exact: true });
        await expect(members.getByRole("heading", { name: "Members", exact: true })).toBeVisible();
        await members.getByRole("textbox", { name: "Email to pre-register" }).fill(newcomer);
        await members
          .getByRole("combobox", { name: "Kind", exact: true })
          .selectOption({ label: "Limited member" });
        await members.getByRole("button", { name: "Pre-register member" }).click();
        const registered = members.getByRole("row").filter({
          has: page.getByRole("rowheader", { name: newcomer, exact: true }),
        });
        await expect(registered.getByRole("cell", { name: "Not signed in yet" })).toBeVisible();
        await expect(
          registered.getByRole("option", { name: "Limited member", selected: true })
        ).toHaveCount(1);

        const ownerKind = members.getByRole("combobox", { name: `Member kind for ${owner}` });
        const full = ownerKind.getByRole("option", { name: "Full member", selected: true });
        await expect(full).toHaveCount(1);
        await ownerKind.selectOption({ label: "Limited member" });
        await expect(members.getByRole("alert")).toContainText(
          `Cannot make this member limited. They own projects: ${project.key}. Give these projects or groups to another full member first.`
        );
        await expect(full).toHaveCount(1);
      } finally {
        await context.close();
      }
    } finally {
      await harness.stop();
    }
  } finally {
    await dropDatabase(stackDatabase, name);
    // The optional real broker also uses this row's unique name for its database and file.
    const brokerDatabase = `${name}_broker`;
    const brokerServer = parts.server.replace(/[^a-zA-Z0-9_.-]/g, "_");
    await dropDatabase(stackDatabase, brokerDatabase);
    await rm(
      new URL(
        `../../envoy/out/dispatch-e2e-broker/memory-secrets-${brokerDatabase}-${brokerServer}.json`,
        import.meta.url
      ),
      { force: true }
    );
  }
});

/** The two parts of a libpq URL around its path: `server`, the scheme, `://` and the authority, up
 *  to the first `/`, `?` or `#` after the `://`, and `tail`, the text from the first `?` or `#`
 *  after that to the end, or "" where there is none. It answers undefined for a URL that does not
 *  start with `postgres://` or `postgresql://`. The harness's Unix-socket URL can have no host
 *  (`postgres://<user>@/<database>?host=<dir>`, `socketUrl` in e2e/harness-postgres.ts), which
 *  WHATWG's `URL` refuses, so the parts are found with string searches, each of which reads the
 *  URL once. */
function postgresUrlParts(url: string): { server: string; tail: string } | undefined {
  const scheme = url.indexOf("://");
  if (scheme === -1) return undefined;
  const name = url.slice(0, scheme);
  if (name !== "postgres" && name !== "postgresql") return undefined;
  const path = firstIndexOf(url, ["/", "?", "#"], scheme + "://".length);
  return { server: url.slice(0, path), tail: url.slice(firstIndexOf(url, ["?", "#"], path)) };
}

/** The index of the first of `characters` in `text` at or after `from`, or the text's length where
 *  none is there. */
function firstIndexOf(text: string, characters: readonly string[], from: number): number {
  let first = text.length;
  for (const character of characters) {
    const at = text.indexOf(character, from);
    if (at !== -1 && at < first) first = at;
  }
  return first;
}
