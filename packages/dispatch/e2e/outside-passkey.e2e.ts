/** @stack real Enrollment, single-use links, discoverable sign-in and session revocation must
 *  cross the real server and database. A recording cannot prove that the passkey signs in only
 *  the invited member or that deleting it ends the browser session it issued. */
import { randomUUID } from "node:crypto";
import { rm } from "node:fs/promises";

import { createProject } from "./api";
import { harnessVariables, stacksVariable, stackValue } from "./harness-ports";
import { startHarness } from "./harness-start";
import { dropDatabase, sqlAt } from "./psql";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import { addVirtualPasskey } from "./virtual-passkey";

const admin = "passkey-admin@example.test";
const outsider = "outsider@other.example";
const invitedProject = { key: "PRIV", name: "Invited work" };
const otherProject = { key: "OTHER", name: "Other work" };

/** Require the scoped element to exist exactly once and settle visibly before using it. */
async function shown(what: string, locator: Locator): Promise<void> {
  expect(await settledState(what, [["shown", locator]])).toBe("shown");
  await expect(locator, what).toHaveCount(1);
}

/** The project's person row, scoped by both the access-list region and its exact email. */
async function accessPerson(page: Page): Promise<Locator> {
  const people = page.getByRole("region", { name: "People on the access list", exact: true });
  await shown("the project's People region", people);
  const row = people.getByRole("listitem").filter({
    has: page.getByText(outsider, { exact: true }),
  });
  await shown("the invited email's access row", row);
  return row;
}

/** Members is the admin's member page, not the project's access list. */
async function membersSection(page: Page): Promise<Locator> {
  const members = page.getByRole("region", { name: "Members", exact: true });
  await shown("the admin's Members section", members);
  await shown(
    "the Members passkey-count column",
    members.getByRole("columnheader", {
      name: "Passkeys",
      exact: true,
    })
  );
  return members;
}

/** Require the invited member's own count, never another person's cell with the same number. */
async function memberWithCount(page: Page, count: number): Promise<Locator> {
  const members = await membersSection(page);
  const row = members.getByRole("row").filter({
    has: page.getByRole("rowheader", { name: outsider, exact: true }),
  });
  await shown("the invited email's member row", row);
  const cell = row.getByRole("cell", { name: String(count), exact: true });
  await shown(`the member's count of ${count} passkeys`, cell);
  await expect(cell).toHaveText(String(count));
  return row;
}

/** Read the whole settled project list; absence alone would also pass an empty sidebar. */
async function projectsShown(page: Page, keys: readonly string[]): Promise<void> {
  const navigation = page.getByRole("navigation", { name: "Navigation", exact: true });
  await shown("the signed-in navigation", navigation);
  const links = navigation.locator('a[href^="/projects/"]');
  await expect(links).toHaveCount(keys.length);
  expect(
    await settledValue("the sidebar's project keys", () =>
      links.evaluateAll((links) =>
        links.map((link) => new URL((link as HTMLAnchorElement).href).pathname.split("/")[2]).sort()
      )
    )
  ).toEqual([...keys].sort());
}

async function signedIn(page: Page): Promise<void> {
  await shown(
    "the invited email signed in",
    page.getByText(`Signed in as ${outsider}`, {
      exact: true,
    })
  );
  await projectsShown(page, [invitedProject.key]);
  const identity = await page.evaluate(async () => {
    const response = await fetch("/api/v1/whoami");
    return { status: response.status, body: await response.json() };
  });
  expect(identity, "the passkey's browser session is the invited limited member").toMatchObject({
    status: 200,
    body: { kind: "user", login: outsider, member_kind: "limited" },
  });
}

async function signedOut(page: Page): Promise<void> {
  await shown(
    "the signed-out passkey action",
    page.getByRole("button", {
      name: "Sign in with a passkey",
      exact: true,
    })
  );
  await shown(
    "Google beside the passkey action",
    page.getByRole("link", {
      name: "Sign in with Google",
      exact: true,
    })
  );
  await expect(page.getByText(`Signed in as ${outsider}`, { exact: true })).toHaveCount(0);
}

/** A libpq URL can name a Unix socket with an empty authority, which WHATWG URL rejects. */
function databaseUrl(url: string, name: string): string {
  const parts = /^(postgres(?:ql)?:\/\/[^/?#]*)(?:\/[^?#]*)?([?#][\s\S]*)?$/.exec(url);
  if (parts === null) throw new Error("this stack's DATABASE_URL is no postgres:// URL");
  return `${parts[1]}/${name}${parts[2] ?? ""}`;
}

// One row keeps the enrollment, sign-out and revocation in order: the automatic fixture resets
// the database before each row. No @pr tag: this row boots another real stack.
// SLOW(>=2s): A fresh admin stack migrates a database and three contexts exercise real WebAuthn ceremonies.
test("an invited person enrolls from an admin's single-use link, signs in with a passkey and loses that session when the admin deletes it", async ({
  browser,
}, testInfo) => {
  const stackDatabase = stackValue(process.env, "DATABASE_URL");
  if (!stackDatabase) throw new Error("the Playwright stack needs its own Postgres URL");
  const name = `outside_passkey_${randomUUID().replaceAll("-", "")}`;
  const database = databaseUrl(stackDatabase, name);
  const brokerServer = database
    .slice(0, database.indexOf(`/${name}`))
    .replace(/[^a-zA-Z0-9_.-]/g, "_");
  await sqlAt(stackDatabase, [`create database ${name}`]);
  try {
    const harness = await startHarness({
      env: {
        ...Object.fromEntries(Object.values(harnessVariables).map((variable) => [variable, ""])),
        [stacksVariable]: "",
        DATABASE_URL: database,
        DISPATCH_E2E_ADMINS: admin,
        DISPATCH_E2E_SERVER_URL: "http://localhost:{port}",
        DISPATCH_E2E_FILE_STORE_ENDPOINT: "",
        DISPATCH_E2E_NATS_URLS: "",
      },
      logDir: testInfo.outputPath("admin-stack"),
    });
    try {
      const baseURL = `http://localhost:${harness.env.DISPATCH_E2E_PORT}`;
      const adminContext = await asUser(browser, admin, {
        baseURL,
        permissions: ["clipboard-read", "clipboard-write"],
      });
      const outsiderContext = await browser.newContext({ baseURL });
      const strangerContext = await browser.newContext({ baseURL });
      try {
        const adminPage = await adminContext.newPage();
        const outsiderPage = await outsiderContext.newPage();
        await addVirtualPasskey(outsiderPage);
        await test.step("the admin lists the outsider on one of two projects", async () => {
          for (const project of [invitedProject, otherProject]) {
            expect(
              await createProject(
                { ...project, default_assignee: admin },
                {
                  as: "agent",
                  baseUrl: baseURL,
                }
              ),
              `the ${project.key} project seed`
            ).toMatchObject({ ...project, default_assignee: admin });
          }
          await adminPage.goto(`/projects/${invitedProject.key}/access`);
          await shown(
            "the configured admin signed in",
            adminPage.getByText(`Signed in as ${admin}`, {
              exact: true,
            })
          );
          await projectsShown(adminPage, [invitedProject.key, otherProject.key]);
          await shown(
            "the invited project's access page",
            adminPage.getByRole("heading", {
              name: invitedProject.name,
              exact: true,
            })
          );
          await shown(
            "the access-list email field",
            adminPage.getByRole("textbox", {
              name: "Add a person",
              exact: true,
            })
          );
          await adminPage
            .getByRole("textbox", { name: "Add a person", exact: true })
            .fill(outsider);
          await adminPage.getByRole("button", { name: "Add person", exact: true }).click();
          const row = await accessPerson(adminPage);
          await shown("the not-yet-enrolled count", row.getByText("0 passkeys", { exact: true }));
          await shown(
            "the invited person has not signed in",
            row.getByText("Not signed in yet", {
              exact: true,
            })
          );
          await adminPage.goto(`/projects/${otherProject.key}/access`);
          await shown(
            "the uninviting project's access page",
            adminPage.getByRole("heading", {
              name: otherProject.name,
              exact: true,
            })
          );
          await shown(
            "the other project invites nobody",
            adminPage.getByText("No people on the access list.", {
              exact: true,
            })
          );
        });

        const link =
          await test.step("the admin makes a member-page link and copies it", async () => {
            await adminPage.goto("/settings#members-heading");
            const members = await membersSection(adminPage);
            await expect(
              members.getByRole("rowheader", { name: outsider, exact: true })
            ).toHaveCount(0);
            const form = members.locator("form").filter({
              has: adminPage.getByRole("textbox", { name: "Invited email", exact: true }),
            });
            await shown("the invited-email link form", form);
            const email = form.getByRole("textbox", { name: "Invited email", exact: true });
            await shown("the invited-email link field", email);
            await email.fill(outsider);
            await expect(email).toHaveValue(outsider);
            const makeLink = form.getByRole("button", { name: "Passkey link", exact: true });
            await shown("the invited-email link action", makeLink);
            await makeLink.click();
            const answer = members.getByRole("status").filter({
              has: adminPage.getByText(`Passkey link for ${outsider}`, { exact: true }),
            });
            await shown("the invited email's one-time link answer", answer);
            const code = answer.locator("code");
            await shown("the link text", code);
            const made =
              (await settledValue("the enrollment link", () => code.textContent())) ?? "";
            expect(made, "the canonical hostname and fragment's 32-byte token").toMatch(
              new RegExp(`^${baseURL}/enroll#[A-Za-z0-9_-]{43}$`)
            );
            await shown("the link's lapse time", answer.locator("time[datetime]"));
            await expect(answer).toContainText("Lapses");
            await answer.getByRole("button", { name: "Copy", exact: true }).click();
            await shown("the link was copied", answer.getByText("Copied", { exact: true }));
            expect(await adminPage.evaluate(() => navigator.clipboard.readText())).toBe(made);
            await answer.getByRole("button", { name: "Close", exact: true }).click();
            await expect(answer).toHaveCount(0);
            return made;
          });

        await test.step("a new context enrolls as the invited email and sees only its project", async () => {
          await outsiderPage.goto("/");
          await signedOut(outsiderPage);
          await outsiderPage.goto(link);
          await shown(
            "the enrollment heading",
            outsiderPage.getByRole("heading", {
              name: "Enroll a passkey",
              exact: true,
            })
          );
          await shown(
            "enrollment names the invited email",
            outsiderPage.getByText(`Create a passkey for ${outsider}.`, {
              exact: true,
            })
          );
          await expect(outsiderPage).toHaveURL(`${baseURL}/enroll`);
          await shown(
            "the enrollment action",
            outsiderPage.getByRole("button", {
              name: "Create a passkey",
              exact: true,
            })
          );
          await outsiderPage.getByRole("button", { name: "Create a passkey", exact: true }).click();
          await signedIn(outsiderPage);
          await expect(outsiderPage).toHaveURL(`${baseURL}/`);
        });

        await test.step("the person signs out and signs in again with the discoverable passkey", async () => {
          outsiderPage.once("dialog", (dialog) => void dialog.accept());
          await outsiderPage.getByRole("button", { name: "Sign out", exact: true }).click();
          await signedOut(outsiderPage);
          await outsiderPage
            .getByRole("button", { name: "Sign in with a passkey", exact: true })
            .click();
          await signedIn(outsiderPage);
        });

        await test.step("following the same link again refuses enrollment", async () => {
          const page = await strangerContext.newPage();
          await page.goto(link);
          const refusal = page.getByRole("alert");
          await shown("the spent-link refusal", refusal);
          await expect(refusal).toContainText(
            "This link has been used already. Sign in with your passkey."
          );
          await expect(
            page.getByRole("button", { name: "Create a passkey", exact: true })
          ).toHaveCount(0);
          await expect(page).toHaveURL(`${baseURL}/enroll`);
          await shown(
            "the used-link passkey sign-in",
            page.getByRole("link", {
              name: "Sign in with a passkey",
              exact: true,
            })
          );
        });

        await test.step("the Access tab and member page both show one passkey", async () => {
          await adminPage.goto(`/projects/${invitedProject.key}/access`);
          await shown(
            "the access row's enrolled passkey count",
            (await accessPerson(adminPage)).getByText("1 passkey", {
              exact: true,
            })
          );
          await adminPage.goto("/settings#members-heading");
          const row = await memberWithCount(adminPage, 1);
          await shown(
            "the member's passkey-link action",
            row.getByRole("button", { name: "Passkey link", exact: true })
          );
          await shown(
            "the member's delete action",
            row.getByRole("button", { name: "Delete passkeys", exact: true })
          );
        });

        await test.step("the admin deletes the person's passkeys after confirming the email", async () => {
          const row = await memberWithCount(adminPage, 1);
          await row.getByRole("button", { name: "Delete passkeys", exact: true }).click();
          const question = adminPage.getByRole("dialog", { name: "Delete passkeys?", exact: true });
          await shown("the passkey-deletion confirmation", question);
          await expect(question).toContainText(
            `Delete every passkey for ${outsider} and end their browser sessions?`
          );
          await question.getByRole("button", { name: "Delete passkeys", exact: true }).click();
          const empty = await memberWithCount(adminPage, 0);
          await expect(
            empty.getByRole("button", { name: "Delete passkeys", exact: true })
          ).toHaveCount(0);
        });

        await test.step("the open session ends, its passkey is refused and both counts are zero", async () => {
          // Send the open page's existing cookie again: clearing it would hide failed revocation.
          await outsiderPage.reload();
          await signedOut(outsiderPage);
          await outsiderPage
            .getByRole("button", { name: "Sign in with a passkey", exact: true })
            .click();
          const refusal = outsiderPage.getByRole("alert");
          await shown("the deleted-passkey refusal", refusal);
          await expect(refusal).toHaveText(
            "Dispatch does not know this passkey. Ask an administrator for a new link."
          );
          await signedOut(outsiderPage);
          expect(
            await outsiderPage.evaluate(async () => (await fetch("/auth/whoami")).status)
          ).toBe(401);
          await adminPage.reload();
          await memberWithCount(adminPage, 0);
          await adminPage.goto(`/projects/${invitedProject.key}/access`);
          await shown(
            "the access row's deleted passkey count",
            (await accessPerson(adminPage)).getByText("0 passkeys", {
              exact: true,
            })
          );
        });
      } finally {
        await adminContext.close();
        await outsiderContext.close();
        await strangerContext.close();
      }
    } finally {
      await harness.stop();
    }
  } finally {
    await dropDatabase(stackDatabase, name);
    // The optional real broker uses the stack's unique database name and leaves its memory file.
    await dropDatabase(stackDatabase, `${name}_broker`);
    await rm(
      new URL(
        `../../envoy/out/dispatch-e2e-broker/memory-secrets-${name}_broker-${brokerServer}.json`,
        import.meta.url
      ),
      { force: true }
    );
  }
});
