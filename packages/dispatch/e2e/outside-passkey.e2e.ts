/** @stack real The enrollment link, WebAuthn ceremonies and restricted project list must cross
 *  the real Dispatch server and PostgreSQL. */
import { randomUUID } from "node:crypto";
import { type BrowserContext, expect, type Page, test } from "@playwright/test";

import { createProject } from "./api";
import { listOf } from "./filters";
import { harnessListeners } from "./harness-listeners";
import { harnessPorts, stacksVariable, stackValue } from "./harness-ports";
import { startHarness } from "./harness-start";
import { withDatabase } from "./pg-url";
import { dropDatabase, sqlAt } from "./psql";
import { asUser } from "./users";
import { addVirtualPasskey } from "./virtual-passkey";

const admin = "passkey-admin@example.test";
const outsider = "outsider@other.example";
const unlisted = "unlisted@other.example";
const invitedProject = { key: "PRIV", name: "Invited work" };
const otherProject = { key: "OTHER", name: "Other work" };
const enrollBegin = "/auth/passkey/register/begin";
const loginFinish = "/auth/passkey/login/finish";

function answerTo(page: Page, method: string, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === method &&
      decodeURIComponent(new URL(response.url()).pathname) === path
  );
}

async function expectProjects(page: Page, keys: string[]): Promise<void> {
  const answer = await page.request.get("/api/v1/projects", { maxRedirects: 0 });
  expect(answer.status(), `GET /api/v1/projects returns [${keys.join(", ")}]`).toBe(200);
  const projects = (await answer.json()) as { key: string }[];
  expect(
    projects.map(({ key }) => key),
    "all project keys in the real API answer"
  ).toEqual(keys);
}

async function expectRestrictedSession(page: Page, combined: boolean): Promise<void> {
  await expect(page.getByRole("link", { name: outsider, exact: true })).toBeVisible();
  const whoami = await page.request.get("/api/v1/whoami", { maxRedirects: 0 });
  expect(whoami.status(), "GET /api/v1/whoami for the passkey session").toBe(200);
  expect(await whoami.json()).toMatchObject({
    kind: "user",
    login: outsider,
    member_kind: "restricted",
  });
  if (!combined) {
    const projects = await page.request.get("/api/v1/projects", { maxRedirects: 0 });
    expect(projects.status(), "an unfiltered project list is refused").toBe(403);
    expect(await projects.json()).toEqual({ code: "RESTRICTED_MEMBER", error: expect.any(String) });
    return;
  }
  await expectProjects(page, [invitedProject.key]);
  const navigation = page.getByRole("navigation", { name: "Navigation", exact: true });
  const projects = navigation.locator('a[href^="/projects/"]');
  await expect(projects).toHaveCount(1);
  await expect(projects).toHaveAttribute("href", `/projects/${invitedProject.key}`);
}

function passkeySignIn(page: Page) {
  return page.getByRole("button", { name: "Sign in with a passkey", exact: true });
}

const proof = process.env.DISPATCH_E2E_OUTSIDE_PASSKEY;

// SLOW(>=2s): a dedicated real Dispatch server migrates an empty database for the Chromium row.
test("a passkey link needs a direct invitation and enabled restricted-member access", async ({
  browser,
  browserName,
}, testInfo) => {
  test.skip(browserName !== "chromium", "the virtual authenticator requires Chromium");
  test.setTimeout(240_000);
  if (proof !== undefined && proof !== "1" && proof !== "combined")
    throw new Error("DISPATCH_E2E_OUTSIDE_PASSKEY must be unset, 1 (enrollment only), or combined");
  if (process.env.PLAYWRIGHT_BASE_URL) {
    if (proof !== undefined) throw new Error("the passkey proof requires its own local stack");
    test.skip(true, "needs local PostgreSQL for its own server");
  }
  const stackDatabase = stackValue(process.env, "DATABASE_URL");
  if (!stackDatabase) throw new Error("the Playwright stack needs its own PostgreSQL URL");
  const server = withDatabase(stackDatabase, "postgres");
  const name = `outside_passkey_${randomUUID().replaceAll("-", "")}`;
  const database = withDatabase(server, name);
  const ports = harnessPorts();
  await sqlAt(server, [`create database ${name}`]);
  try {
    const harness = await startHarness({
      env: {
        [stacksVariable]: "",
        DATABASE_URL: database,
        DISPATCH_E2E_ADMINS: admin,
        DISPATCH_E2E_AGENT_SECRETS_URL: "",
        DISPATCH_E2E_FILE_STORE_ENDPOINT: "",
        DISPATCH_E2E_NATS_URLS: "",
        DISPATCH_E2E_PG_RELAY_PORT: "",
        DISPATCH_E2E_PASSKEY_LINKS_AVAILABLE:
          process.env.DISPATCH_E2E_PASSKEY_LINKS_AVAILABLE ?? "",
        DISPATCH_E2E_PORT: "",
        DISPATCH_E2E_SERVER_URL: "http://localhost:{port}",
        FAKE_ENVOY_PORT: String(ports.fakeEnvoy.port),
        FAKE_GITHUB_PORT: String(ports.fakeGithub.port),
        FAKE_MODEL_PORT: String(ports.fakeModel.port),
      },
      listeners: harnessListeners.filter(({ key }) => key === "dispatch"),
      logDir: testInfo.outputPath("admin-stack"),
    });
    const contexts: BrowserContext[] = [];
    try {
      const baseURL = `http://localhost:${harness.env.DISPATCH_E2E_PORT}`;
      const adminContext = await asUser(browser, admin, {
        baseURL,
        permissions: ["clipboard-read", "clipboard-write"],
      });
      contexts.push(adminContext);
      const adminPage = await adminContext.newPage();
      const inviteeRows = `select count(*) from people where email = '${outsider}'`;

      await test.step("the admin directly lists one email on one of two projects", async () => {
        for (const project of [invitedProject, otherProject]) {
          expect(
            await createProject(
              { ...project, default_assignee: admin },
              { as: "agent", baseUrl: baseURL }
            ),
            `seed the ${project.key} project`
          ).toMatchObject({ ...project, default_assignee: admin });
        }
        await expectProjects(adminPage, [otherProject.key, invitedProject.key]);
        await adminPage.goto(`/projects/${invitedProject.key}/access`);
        const people = adminPage.getByRole("region", {
          name: "People on the access list",
          exact: true,
        });
        const addPeople = people.getByRole("button", { name: "Add people", exact: true });
        await addPeople.click();
        const picker = listOf(addPeople);
        await picker.getByRole("combobox", { name: "Search people", exact: true }).fill(outsider);
        await picker.getByRole("option", { name: `Add ${outsider}`, exact: true }).click();
        const row = people.getByRole("listitem").filter({
          has: adminPage.getByText(outsider, { exact: true }),
        });
        await expect(row).toBeVisible();
        expect(await sqlAt(database, [inviteeRows])).toBe("0");
        await adminPage.goto(`/projects/${otherProject.key}/access`);
        await expect(addPeople).toBeVisible();
        await expect(people.getByRole("listitem")).toHaveCount(0);
      });

      await adminPage.goto("/settings#members-heading");
      const members = adminPage.getByRole("region", { name: "Members", exact: true });
      const emailField = members.getByRole("textbox", { name: "Invited email", exact: true });
      const createLink = members.getByRole("button", { name: "Create Passkey Link", exact: true });
      const requestLink = async (email: string) => {
        await emailField.fill(email);
        const [answer] = await Promise.all([
          answerTo(adminPage, "POST", `/api/v2/people/${email}/passkey-links`),
          createLink.click(),
        ]);
        return answer;
      };

      await test.step("the admin cannot create a link for an unlisted address", async () => {
        const answer = await requestLink(unlisted);
        expect(answer.status(), "mint for the unlisted email").toBe(409);
        const body = await answer.json();
        expect(body).toMatchObject({ code: "PASSKEY_LINK_NOT_INVITED" });
        expect(body).not.toHaveProperty("link");
        await expect(members.getByRole("alert")).toBeVisible();
        expect(await sqlAt(database, ["select count(*) from passkey_links"])).toBe("0");
      });

      if (proof === undefined) {
        await test.step("the default refuses a link for a listed address", async () => {
          const answer = await requestLink(outsider);
          expect(answer.status(), "mint before restricted-member access is available").toBe(409);
          const body = await answer.json();
          expect(body).toMatchObject({ code: "RESTRICTED_MEMBER_UNAVAILABLE" });
          expect(body).not.toHaveProperty("link");
          await expect(members.getByRole("alert")).toBeVisible();
          expect(await sqlAt(database, ["select count(*) from passkey_links"])).toBe("0");
        });
        return;
      }

      const { link, mint } = await test.step("the admin creates and copies the link", async () => {
        const answer = await requestLink(outsider);
        expect(answer.status(), "mint for the directly listed email").toBe(201);
        const shown = members.getByRole("status").filter({ hasText: outsider });
        const code = shown.locator("code");
        await expect(code).toBeVisible();
        const text = await code.innerText();
        const enrollment = new URL(text);
        expect(enrollment.origin).toBe(baseURL);
        expect(enrollment.pathname).toBe("/enroll");
        expect(enrollment.search).toBe("");
        expect(enrollment.hash).toMatch(/^#[A-Za-z0-9_-]{43}$/);
        await expect(shown.locator("time[datetime]")).toBeVisible();
        await shown.getByRole("button", { name: "Copy", exact: true }).click();
        await expect
          .poll(() => adminPage.evaluate(() => navigator.clipboard.readText()))
          .toBe(text);
        await shown.getByRole("button", { name: "Close", exact: true }).click();
        await expect(shown).toHaveCount(0);
        return { link: text, mint: answer.request() };
      });

      await test.step("repeating the mint does not reveal or replace the link", async () => {
        const key = await mint.headerValue("idempotency-key");
        if (!key) throw new Error("the browser mint did not send an idempotency key");
        const linkHashes = "select encode(token_sha256, 'hex') from passkey_links";
        const stored = await sqlAt(database, [linkHashes]);
        expect(stored, "exactly one stored link hash before the repeat").toMatch(/^[0-9a-f]{64}$/);
        const { status, body } = await adminPage.evaluate(
          async ({ path, key, data, contentType }) => {
            const headers = new Headers({ "Idempotency-Key": key });
            if (contentType) headers.set("Content-Type", contentType);
            const reply = await fetch(path, {
              method: "POST",
              headers,
              body: data,
              redirect: "error",
            });
            return { status: reply.status, body: await reply.text() };
          },
          {
            path: new URL(mint.url()).pathname,
            key,
            data: mint.postData(),
            contentType: await mint.headerValue("content-type"),
          }
        );
        expect(status, "repeat of the original admin request under the same key").toBe(409);
        expect(JSON.parse(body)).toEqual({ code: "KEY_COMMITTED", error: expect.any(String) });
        expect(body.includes("/enroll")).toBe(false);
        expect(body.includes(new URL(link).hash.slice(1))).toBe(false);
        expect(await sqlAt(database, [linkHashes]), "only the original link remains").toBe(stored);
      });

      // A first enrollment makes a limited member, which Dispatch refuses while a request can
      // still run without the row policies; in production an operator turns the switch on first.
      await test.step("the operator turns row security on", async () => {
        await sqlAt(database, [
          "update row_security_switch set turned_on_at = coalesce(turned_on_at, clock_timestamp())",
          "update row_security_switch set seen_at = coalesce(seen_at, clock_timestamp())",
        ]);
      });

      const outsiderContext = await browser.newContext({ baseURL });
      contexts.push(outsiderContext);
      const outsiderPage = await outsiderContext.newPage();
      const { cdp, authenticatorId } = await addVirtualPasskey(outsiderPage);

      await test.step("Chromium enrolls the listed email as a restricted member", async () => {
        await outsiderPage.goto(link);
        await expect(
          outsiderPage.getByRole("heading", { name: "Enroll a passkey", exact: true })
        ).toBeVisible();
        await expect(outsiderPage.getByText(outsider, { exact: true })).toBeVisible();
        await expect(outsiderPage).toHaveURL(`${baseURL}/enroll`);
        await outsiderPage.getByRole("button", { name: "Create a passkey", exact: true }).click();
        await expect(outsiderPage).toHaveURL(`${baseURL}/`);
        const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId });
        expect(credentials.length).toBe(1);
        expect(credentials[0]?.isResidentCredential).toBe(true);
        await expectRestrictedSession(outsiderPage, proof === "combined");
        expect(await sqlAt(database, [inviteeRows])).toBe("1");
      });

      await test.step("the same authenticator signs in again after a real sign-out", async () => {
        outsiderPage.once("dialog", (dialog) => void dialog.accept());
        await outsiderPage.getByRole("button", { name: "Sign out", exact: true }).click();
        await expect(passkeySignIn(outsiderPage)).toBeVisible();
        expect((await outsiderPage.request.get("/auth/whoami")).status()).toBe(401);
        const [answer] = await Promise.all([
          answerTo(outsiderPage, "POST", loginFinish),
          passkeySignIn(outsiderPage).click(),
        ]);
        expect(answer.status(), "discoverable passkey sign-in").toBe(200);
        await expectRestrictedSession(outsiderPage, proof === "combined");
      });

      await test.step("a fresh browser context cannot reuse the spent link", async () => {
        const context = await browser.newContext({ baseURL });
        contexts.push(context);
        const page = await context.newPage();
        const [answer] = await Promise.all([answerTo(page, "POST", enrollBegin), page.goto(link)]);
        expect(answer.status(), "begin enrollment with the spent token").toBe(410);
        expect(await answer.json()).toMatchObject({ code: "INVITATION_USED" });
        await expect(page.getByRole("alert")).toHaveText(/\S/);
        await expect(
          page.getByRole("button", { name: "Create a passkey", exact: true })
        ).toHaveCount(0);
        await expect(
          page.getByRole("link", { name: "Sign in with a passkey", exact: true })
        ).toBeVisible();
        await expect(page).toHaveURL(`${baseURL}/enroll`);
        expect((await page.request.get("/auth/whoami")).status()).toBe(401);
      });

      await test.step("admin deletion ends the session and refuses the old passkey", async () => {
        const answer = await adminPage.request.patch(
          `/api/v2/people/${encodeURIComponent(outsider)}`,
          {
            data: { passkeys: null },
            headers: { Origin: baseURL },
            maxRedirects: 0,
          }
        );
        expect(answer.status(), "delete the invited member's passkeys").toBe(200);
        expect(await answer.json()).toMatchObject({ email: outsider, logins_ended: true });
        expect((await outsiderPage.request.get("/auth/whoami")).status()).toBe(401);
        await outsiderPage.reload();
        const [refusal] = await Promise.all([
          answerTo(outsiderPage, "POST", loginFinish),
          passkeySignIn(outsiderPage).click(),
        ]);
        expect(refusal.status(), "sign-in with a deleted passkey").toBe(401);
        expect(await refusal.json()).toMatchObject({ code: "PASSKEY_UNKNOWN" });
        await expect(outsiderPage.getByRole("alert")).toHaveText(/\S/);
        await expect(passkeySignIn(outsiderPage)).toBeVisible();
        expect((await outsiderPage.request.get("/auth/whoami")).status()).toBe(401);
      });
    } finally {
      try {
        await Promise.all(contexts.map((context) => context.close()));
      } finally {
        await harness.stop();
      }
    }
  } finally {
    await dropDatabase(server, name);
  }
});
