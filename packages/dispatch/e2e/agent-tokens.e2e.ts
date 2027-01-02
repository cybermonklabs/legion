/** @stack real token mint, attribution, privacy between two contexts, revoke */
import { mkdirSync, writeFileSync } from "node:fs";

import {
  DISPATCH_READ_ONLY_TOKEN,
  DISPATCH_TOKEN_SCOPES,
  type DispatchTokenScope,
  IDEMPOTENCY_KEY_COMMITTED,
} from "@legion/contracts";
import type {
  AgentToken,
  CreateAgentTokenInput,
  CreatedAgentToken,
} from "@legion/contracts/dispatch-api-v2";
import { everyRow } from "@legion/contracts/whole-list";

import * as scopeChoices from "../web/src/lib/dispatch-scope-choices";
import { inlineWarningText } from "../web/src/theme/classes";
import { baseUrl, createIssue, createProject, e2eAgentToken, getIssue, userHeaders } from "./api";
import { type CliRun, runDispatch } from "./dispatch-cli";
import { barAction, listOf } from "./filters";
import { dismissBanner, offerReload, serveNextBuild } from "./foot-floats";
import { answerTo, keyedWrite } from "./keyed-writes";
import { expectClearPresses } from "./press-areas";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

async function createAskWithToken(issue: string, token: string): Promise<Response> {
  return fetch(new URL(`/api/v1/issues/${issue}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: { id: "architect-session", kind: "session", origin: { session_title: "Architect" } },
      question: "Which release gate should we use?",
    }),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function whoamiWithToken(token: string): Promise<Response> {
  return fetch(new URL("/api/v1/whoami", baseUrl), {
    headers: { Authorization: `Bearer ${token}` },
  });
}

async function createCommentWithToken(issue: string, token: string): Promise<Response> {
  return fetch(new URL(`/api/v1/issues/${issue}/comments`, baseUrl), {
    body: JSON.stringify({
      actor: { id: "reader-session", kind: "session" },
      body: "Written with a read-only token.",
    }),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function openNewToken(page: Page): Promise<Locator> {
  await (await barAction(page, "New token")).click();
  const dialog = page.getByRole("dialog", { name: "New token" });
  await expect(dialog).toBeVisible();
  return dialog;
}

function tokenList(page: Page): Locator {
  return page.getByRole("region", { exact: true, name: "Tokens" });
}

function tokenRow(page: Page, name: string): Locator {
  return tokenList(page).getByRole("row", { exact: true, name });
}

function tokenRows(page: Page): Locator {
  return tokenList(page).locator("[data-token-row]");
}

function namesDrawn(page: Page): Promise<(string | null)[]> {
  return tokenRows(page).evaluateAll((rows) => rows.map((row) => row.getAttribute("aria-label")));
}

async function expectPermissions(page: Page, name: string, words: string): Promise<void> {
  await expect(tokenRow(page, name).getByRole("cell").nth(2)).toHaveText(words);
}

async function show(page: Page, which: "Ended" | "Live"): Promise<void> {
  await tokenList(page).getByRole("button", { exact: true, name: which }).click();
}

async function askToRevoke(page: Page, name: string): Promise<Locator> {
  await tokenRow(page, name)
    .getByRole("button", { name: `Revoke ${name}` })
    .click();
  const asked = page.getByRole("dialog", { exact: true, name: `Revoke “${name}”?` });
  await expect(asked).toBeVisible();
  return asked;
}

async function makeToken(page: Page, label: string): Promise<CreatedAgentToken> {
  const dialog = page.getByRole("dialog", { name: "New token" });
  await dialog.getByLabel("Name", { exact: true }).fill(label);
  const minted = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/me/agent-tokens"
  );
  await dialog.getByRole("button", { name: "Create token" }).click();
  const answer = await minted;
  expect(answer.status(), `the mint of ${label}`).toBe(201);
  const made = (await answer.json()) as CreatedAgentToken;
  await expect(dialog).toHaveCount(0);
  await expect(
    page.getByRole("status").filter({ hasText: "Copy this token now." }).locator("code").first()
  ).toHaveText(made.token);
  return made;
}

test("a personal agent token attributes its ask, remains private, and is revoked from Settings", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Agent token attribution" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  const alicePage = await alice.newPage();
  const bobPage = await bob.newPage();

  try {
    await alicePage.goto("/settings");
    await openNewToken(alicePage);
    const { token } = await makeToken(alicePage, "Architect");
    expect(token).toMatch(/^dsp_[A-Za-z0-9_-]{43}$/);
    const tokenPrefix = `dsp_${token.slice(4, 12)}`;

    await expect(alicePage.getByRole("status").getByText(/^If the file exists/)).toHaveText(
      "If the file exists, replace its dispatch section with this one and keep the rest. " +
        "An agent under a named omp profile, or with CLAUDE_CONFIG_DIR set, reads the " +
        "envoy.json in that directory instead; any other agent reads the file " +
        "ENVOY_CONFIG_FILE names when it is set."
    );

    const created = await createAskWithToken(issue.key, token);
    expect(created.status).toBe(201);

    await alicePage.goto("/");
    await expect(alicePage.getByText("Architect (for alice)")).toBeVisible();

    await bobPage.goto("/settings");
    await expect(bobPage.getByRole("cell", { name: tokenPrefix })).toHaveCount(0);
    await expect(bobPage.getByText("No agent tokens yet.")).toBeVisible();

    await alicePage.goto("/settings");
    const answered = alicePage.waitForResponse(
      (response) =>
        response.request().method() === "DELETE" &&
        /^\/api\/v2\/tokens\/[^/]+$/.test(new URL(response.url()).pathname)
    );
    const asked = await askToRevoke(alicePage, "Architect");
    await asked.getByRole("button", { exact: true, name: "Revoke" }).click();
    expect((await answered).status(), "DELETE /api/v2/tokens/{id} of Architect").toBe(204);
    await expect(tokenRow(alicePage, "Architect")).toHaveCount(0);
    await show(alicePage, "Ended");
    await expect(tokenRow(alicePage, "Architect").getByText(tokenPrefix)).toBeVisible();
    await expect(tokenRow(alicePage, "Architect").getByText(/^Revoked/)).toBeVisible();

    const revoked = await createAskWithToken(issue.key, token);
    expect(revoked.status).toBe(401);
    expect(await revoked.json()).toMatchObject({ code: "TOKEN_REVOKED" });
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("read-only tokens made in Settings list their permissions, read whoami, and are refused a comment", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Read-only tokens" });
  const newToken = page.getByRole("dialog", { name: "New token" });
  const box = (label: string) =>
    newToken.getByRole("checkbox", { exact: true, name: `${label} (new token)` });
  const actAsYou = box("Act as you");
  const approve = box("Approve and control credentials");
  const readOnly = box("Read only");
  const expectFormHolds = async (held: readonly string[]) => {
    for (const [scope, each] of [
      ["person", actAsYou],
      ["approve", approve],
      ["read", readOnly],
    ] as const) {
      await expect(each).toBeChecked({ checked: held.includes(scope) });
      await expect(each).toBeEnabled();
    }
  };

  await page.goto("/settings");
  await expect(page.getByText("No agent tokens yet.")).toBeVisible();
  await openNewToken(page);
  await expect(readOnly, 'the dialog that makes a token has a "Read only" box').toBeVisible();
  await expectFormHolds(["person", "approve"]);

  await readOnly.check();
  await expectFormHolds(["person", "read"]);
  await approve.check();
  await expectFormHolds(["person", "approve"]);

  await readOnly.check();
  await actAsYou.uncheck();
  await expectFormHolds(["read"]);
  const reader = (await makeToken(page, "Reader")).token;

  await openNewToken(page);
  await expectFormHolds(["person", "approve"]);
  await readOnly.check();
  await expectFormHolds(["person", "read"]);
  const personalReader = (await makeToken(page, "Personal reader")).token;

  await page.reload();
  for (const [label, words] of [
    ["Reader", ["Read only"]],
    ["Personal reader", ["Act as you", "Read only"]],
  ] as const) {
    await expectPermissions(page, label, words.join(", "));
    await page.getByRole("button", { exact: true, name: `Edit ${label}` }).click();
    const edit = page.getByRole("dialog", { name: `Edit ${label}` });
    await expect(
      edit.getByRole("list", { exact: true, name: `What ${label} may do` }).getByRole("listitem")
    ).toHaveText([...words]);
    await expect(edit.getByRole("checkbox")).toHaveCount(0);
    await edit.getByRole("button", { name: "Close" }).click();
    await expect(edit).toHaveCount(0);
  }

  for (const [label, token, scopes] of [
    ["Reader", reader, ["read"]],
    ["Personal reader", personalReader, ["person", "read"]],
  ] as const) {
    const whoami = await whoamiWithToken(token);
    expect(whoami.status, `GET /api/v1/whoami with ${label}`).toBe(200);
    expect(await whoami.json(), `the scopes whoami names for ${label}`).toMatchObject({
      scopes: [...scopes],
    });
    const comment = await createCommentWithToken(issue.key, token);
    expect(comment.status, `POST /api/v1/issues/${issue.key}/comments with ${label}`).toBe(403);
    expect(await comment.json()).toMatchObject({ code: DISPATCH_READ_ONLY_TOKEN });
  }
});

test("Settings mints Create issues and saves its removal and addition on a token", async ({
  page,
}) => {
  const label = "Issue filer";
  const path = "/api/v2/me/agent-tokens";
  const withCreation = ["person", "approve", "issue-create"];
  const withoutCreation = ["person", "approve"];
  const savedScopes = async (scopes: readonly string[], expiresAt: string): Promise<string> => {
    const tokens = await aliceTokens();
    expect(tokens.length, "the saved token list holds one token").toBe(1);
    const [saved] = tokens;
    if (saved === undefined) throw new Error("the saved token is missing from the list");
    expect(saved.name, "the saved token's label").toBe(label);
    expect(saved.scopes, "the token list's saved scopes").toEqual([...scopes]);
    expect(saved.expires_at, "scope changes keep the token's expiry").toBe(expiresAt);
    return saved.id;
  };

  await page.goto("/settings");
  await expect(page.getByText("No agent tokens yet.")).toBeVisible();
  const newToken = await openNewToken(page);
  const newChoice = newToken.getByRole("checkbox", {
    exact: true,
    name: "Create issues (new token)",
  });
  await expect(
    newChoice,
    'the New token dialog has a "Create issues (new token)" box'
  ).toBeVisible();
  await expect(newChoice).not.toBeChecked();
  await newChoice.check();
  await expect(newChoice).toBeChecked();
  await expect(newToken.getByRole("radio", { name: "90 days" })).toBeChecked();
  const minting = answerTo(page, "POST", path);
  const made = await makeToken(page, label);
  const minted = await minting;
  expect(minted.status(), "POST /api/v2/me/agent-tokens").toBe(201);
  expect(keyedWrite(minted.request()).input).toEqual({
    expires_at: new Date(made.expires_at).toISOString(),
    name: label,
    scopes: withCreation,
  });
  const lived = Date.parse(made.expires_at) - Date.parse(made.created_at);
  expect(
    Math.abs(lived - 90 * DAY_MS),
    `expires_at ${made.expires_at} against created_at ${made.created_at}`
  ).toBeLessThan(60_000);
  const id = await savedScopes(withCreation, made.expires_at);
  expect(id, "the token list holds the minted token").toBe(made.id);
  await openNewToken(page);
  await expect(newChoice).not.toBeChecked();
  await newToken.getByRole("button", { name: "Cancel" }).click();
  await expect(newToken).toHaveCount(0);

  const edit = page.getByRole("dialog", { name: `Edit ${label}` });
  const choice = edit.getByRole("checkbox", {
    exact: true,
    name: `Create issues (${label})`,
  });
  for (const [checked, scopes] of [
    [false, withoutCreation],
    [true, withCreation],
  ] as const) {
    await page.getByRole("button", { exact: true, name: `Edit ${label}` }).click();
    await expect(edit).toBeVisible();
    await expect(choice).toBeChecked({ checked: !checked });
    await choice.setChecked(checked);
    await expect(choice).toBeChecked({ checked });
    const saving = answerTo(page, "PATCH", `${path}/${id}`);
    await edit.getByRole("button", { name: "Save" }).click();
    const saved = await saving;
    expect(saved.status(), "PATCH the token's scopes").toBe(200);
    expect(keyedWrite(saved.request()).input).toEqual({ scopes });
    await expect(edit).toHaveCount(0);
    expect(
      await savedScopes(scopes, made.expires_at),
      "the scope change keeps the same token"
    ).toBe(id);
    await expectPermissions(
      page,
      label,
      checked ? "Act as you, Approve, Create issues" : "Act as you, Approve"
    );
  }
  await page.reload();
  expect(await savedScopes(withCreation, made.expires_at), "reload keeps the same token").toBe(id);
  await page.getByRole("button", { exact: true, name: `Edit ${label}` }).click();
  await expect(edit).toBeVisible();
  await expect(choice).toBeChecked();
  await edit.getByRole("button", { name: "Cancel" }).click();
  await expect(edit).toHaveCount(0);
});

function priorityRow(help: string): string {
  const lines = help.split("\n");
  const start = lines.findIndex((line) => /^ {2}--priority\b/.test(line));
  expect(start, `the help has no --priority row:\n${help}`).toBeGreaterThan(-1);
  const next = lines.findIndex((line, index) => index > start && /^ {2}--/.test(line));
  return lines.slice(start, next === -1 ? undefined : next).join("\n");
}

// SLOW(>=2s): seven cold `bun` starts of the real `dispatch` command around minting and widening
test("Settings gives p0 only where its box is ticked, and the command sets P0 only under a token that holds it", async ({
  page,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const [first, second, third, fourth] = [
    await createIssue({ priority: 2, project: "CORE", title: "Rotate the signing key" }),
    await createIssue({ priority: 2, project: "CORE", title: "Drain the stale worker pool" }),
    await createIssue({ priority: 2, project: "CORE", title: "Trim the audit log retention" }),
    await createIssue({ priority: 2, project: "CORE", title: "Verify the backup restore" }),
  ] as const;

  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });

  await page.goto("/settings");
  await expect(page.getByText("No agent tokens yet.")).toBeVisible();
  const newToken = await openNewToken(page);
  const newTokenSetP0 = newToken.getByRole("checkbox", { exact: true, name: "Set P0 (new token)" });
  await expect(
    newTokenSetP0,
    'the New token dialog has a "Set P0 (new token)" box once whoami answers'
  ).toBeVisible();
  await expect(newTokenSetP0).not.toBeChecked();
  await expect(
    newToken.getByText("Makes work P0: sets P0, or moves, clears or files work under a P0 issue.", {
      exact: true,
    })
  ).toBeVisible();

  const withoutP0 = (await makeToken(page, "Without P0")).token;
  await openNewToken(page);
  await newTokenSetP0.check();
  const withP0 = (await makeToken(page, "With P0")).token;
  await openNewToken(page);
  await expect(newTokenSetP0).not.toBeChecked();
  await newToken.getByRole("button", { name: "Cancel" }).click();
  await expect(newToken).toHaveCount(0);

  for (const [label, token, holdsP0] of [
    ["With P0", withP0, true],
    ["Without P0", withoutP0, false],
    ["shared token", e2eAgentToken, false],
  ] as const) {
    const whoami = await whoamiWithToken(token);
    expect(whoami.status, `GET /api/v1/whoami with ${label}`).toBe(200);
    const { scopes } = (await whoami.json()) as { scopes: string[] };
    expect(scopes.includes("p0"), `whoami scopes for ${label}: ${scopes.join(",")}`).toBe(holdsP0);
  }

  for (const [label, token] of [
    ["With P0", withP0],
    ["Without P0", withoutP0],
    ["shared token", e2eAgentToken],
  ] as const) {
    const help = await runDispatch(["issue-update", "--help"], home, { token });
    expect(help.code, `issue-update --help under ${label}: ${help.stdout}${help.stderr}`).toBe(0);
    expect(priorityRow(help.stdout), `the --priority row under ${label}`).toMatch(/\bp0\b/);
  }

  for (const [label, token, issue] of [
    ["Without P0", withoutP0, first],
    ["shared token", e2eAgentToken, second],
  ] as const) {
    const refused = await runDispatch(
      ["issue-update", "--issue", issue.key, "--priority", "0"],
      home,
      { token }
    );
    expect(refused.code, `P0 under ${label}: ${refused.stdout}${refused.stderr}`).toBe(1);
    const lines = `${refused.stdout}\n${refused.stderr}`.split("\n");
    expect(
      lines.some((line) => line.includes("OAUTH_SCOPE_REQUIRED") && /\bp0\b/.test(line)),
      `refusal under ${label} names OAUTH_SCOPE_REQUIRED and p0: ${refused.stdout}${refused.stderr}`
    ).toBe(true);
    expect((await getIssue(issue.key)).priority, `${issue.key} after refusal under ${label}`).toBe(
      2
    );
  }

  const allowed = await runDispatch(
    ["issue-update", "--issue", third.key, "--priority", "0"],
    home,
    { token: withP0 }
  );
  expect(allowed.code, `P0 under With P0: ${allowed.stdout}${allowed.stderr}`).toBe(0);
  expect((await getIssue(third.key)).priority).toBe(0);

  await page.getByRole("button", { exact: true, name: "Edit Without P0" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Without P0" });
  const rowSetP0 = edit.getByRole("checkbox", { exact: true, name: "Set P0 (Without P0)" });
  await expect(rowSetP0).toBeVisible();
  await expect(rowSetP0).not.toBeChecked();
  await rowSetP0.check();
  const patched = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      /^\/api\/v2\/me\/agent-tokens\/[^/]+$/.test(new URL(response.url()).pathname)
  );
  await edit.getByRole("button", { name: "Save" }).click();
  expect((await patched).status(), "PATCH scopes of Without P0").toBe(200);
  await expect(edit).toHaveCount(0);
  await expectPermissions(page, "Without P0", "Act as you, Approve, Set P0");

  const widenedWhoami = await whoamiWithToken(withoutP0);
  expect(widenedWhoami.status, "GET /api/v1/whoami after widening Without P0").toBe(200);
  const widened = (await widenedWhoami.json()) as { scopes: string[] };
  expect(widened.scopes, `widened scopes of Without P0: ${widened.scopes.join(",")}`).toContain(
    "p0"
  );

  const afterWiden = await runDispatch(
    ["issue-update", "--issue", fourth.key, "--priority", "0"],
    home,
    { token: withoutP0 }
  );
  expect(
    afterWiden.code,
    `P0 after widening Without P0: ${afterWiden.stdout}${afterWiden.stderr}`
  ).toBe(0);
  expect((await getIssue(fourth.key)).priority).toBe(0);
});

const DAY_MS = 24 * 60 * 60 * 1000;

const WRITABLE_SCOPES = DISPATCH_TOKEN_SCOPES.filter((scope) => scope !== "read");

const WRITABLE_SCOPE_LABELS: Readonly<Record<Exclude<DispatchTokenScope, "read">, string>> = {
  approve: "Approve",
  "issue-create": "Create issues",
  p0: "Set P0",
  person: "Act as you",
  settings: "Change settings",
};

const SCOPE_CHOICES = Object.values(scopeChoices).flatMap((each) =>
  typeof each === "object" && "allows" in each ? [each] : []
);

async function mintAsAlice(
  fields: CreateAgentTokenInput,
  headers?: Record<string, string>
): Promise<CreatedAgentToken> {
  const response = await fetch(new URL("/api/v2/me/agent-tokens", baseUrl), {
    body: JSON.stringify(fields),
    headers: { ...(headers ?? (await userHeaders("alice"))), "Content-Type": "application/json" },
    method: "POST",
  });
  const body = (await response.clone().text()).trimEnd();
  expect(response.status, `the mint of ${fields.name}: ${body}`).toBe(201);
  return (await response.json()) as CreatedAgentToken;
}

async function revokeAsAlice(id: string): Promise<void> {
  const response = await fetch(new URL(`/api/v2/tokens/${id}`, baseUrl), {
    headers: await userHeaders("alice"),
    method: "DELETE",
  });
  expect(response.ok, `the revoke of ${id}: ${response.status}`).toBe(true);
}

async function aliceTokens(): Promise<AgentToken[]> {
  const headers = await userHeaders("alice");
  return everyRow(
    async ({ limit, offset }) => {
      const page = new URL(`/api/v2/me/agent-tokens?limit=${limit}&offset=${offset}`, baseUrl);
      const response = await fetch(page, { headers });
      expect(response.status, "GET /api/v2/me/agent-tokens").toBe(200);
      return (await response.json()) as { items: AgentToken[]; total: number };
    },
    (token) => token.id,
    "This list kept changing while it was read. Try again."
  );
}

function colourOf(page: Page, className: string): Promise<string> {
  return page.evaluate((classes) => {
    const probe = document.createElement("span");
    probe.className = classes;
    document.body.append(probe);
    const colour = getComputedStyle(probe).color;
    probe.remove();
    return colour;
  }, className);
}

async function expectExpiry(
  page: Page,
  token: AgentToken,
  words: RegExp,
  warns: boolean
): Promise<void> {
  const time = tokenRow(page, token.name).getByText(words);
  await expect(time, token.name).toHaveAttribute("datetime", token.expires_at);
  const colour = await time.evaluate((drawn) => getComputedStyle(drawn).color);
  const warning = await colourOf(page, inlineWarningText);
  expect(colour === warning, `${token.name} in the warning colour`).toBe(warns);
}

async function expectWholeRows(page: Page): Promise<void> {
  const cut = await tokenRows(page).evaluateAll((rows) =>
    rows.flatMap((row) =>
      [...row.querySelectorAll("td")].flatMap((cell) => {
        const box = cell.getBoundingClientRect();
        const words = document.createRange();
        words.selectNodeContents(cell);
        const over = [...words.getClientRects()].some(
          ({ left, right }) => left < box.left - 0.5 || right > box.right + 0.5
        );
        return over ? [`${row.getAttribute("aria-label")}: ${cell.innerText}`] : [];
      })
    )
  );
  expect(cut, "the cells whose words run past them").toEqual([]);
}

async function scopeBoxDrawn(box: Locator) {
  await box.evaluate((button) => button.scrollIntoView({ block: "center" }));
  const { left, top, right } = await pressArea(box);
  return box.evaluate(
    (button, tap) => {
      const mark = button.getBoundingClientRect();
      return {
        tap,
        onLabel: button.closest("label")?.contains(document.elementFromPoint(tap.x, tap.y)),
        onMark:
          tap.x >= mark.left && tap.x <= mark.right && tap.y >= mark.top && tap.y <= mark.bottom,
      };
    },
    { x: (left + right) / 2, y: top + 1 }
  );
}

async function mintExpiryNoticeTokens(page: Page, notice: "live" | "expired") {
  const headers = await userHeaders("alice");
  const now = Date.now();
  const requestedExpiry = now + 20_000;
  const shortLived = await mintAsAlice(
    { expires_at: new Date(requestedExpiry).toISOString(), name: "Short-lived token" },
    headers
  );
  const shortExpiry = Date.parse(shortLived.expires_at);
  expect(shortExpiry, "the short-lived mint saved the requested expiry").toBe(requestedExpiry);
  expect(
    Date.parse(shortLived.created_at),
    "the short-lived token was minted before its expiry"
  ).toBeLessThan(shortExpiry);
  const noticeTime = shortExpiry + (notice === "live" ? -1_000 : 1_000);
  const sixDayExpiry = await page.evaluate((at) => {
    const date = new Date(at);
    date.setDate(date.getDate() + 6);
    return date.toISOString();
  }, noticeTime);
  const sixDays = await mintAsAlice({
    expires_at: sixDayExpiry,
    name: "Six days left",
  });
  const eightDays = await mintAsAlice({
    expires_at: new Date(now + 8 * DAY_MS).toISOString(),
    name: "Eight days left",
  });
  const revoked = await mintAsAlice({ name: "Revoked before the read" });
  await revokeAsAlice(revoked.id);
  const hundred =
    "The token the nightly release jobs on the shared build farm use to file their reports and their asks";
  expect(hundred).toHaveLength(100);
  const longName = await mintAsAlice({ name: hundred });
  const everyScope = await mintAsAlice({ name: "Every scope", scopes: [...WRITABLE_SCOPES] });
  return { everyScope, eightDays, hundred, longName, noticeTime, revoked, shortLived, sixDays };
}

async function expiryPassed(minted: CreatedAgentToken): Promise<void> {
  const expiry = Date.parse(minted.expires_at);
  expect(
    Number.isFinite(expiry),
    `the short-lived token's expires_at parses: ${String(minted.expires_at)}`
  ).toBe(true);
  await expect
    .poll(() => Date.now() > expiry + 1_000, {
      intervals: [100],
      message: "the short-lived token's expiry passed",
      timeout: Math.max(5_000, expiry + 5_000 - Date.now()),
    })
    .toBe(true);
  const read = await whoamiWithToken(minted.token);
  expect(read.status, "a read with the expired Short-lived token").toBe(401);
  expect(await read.json()).toMatchObject({ code: "TOKEN_EXPIRED" });
}

// SLOW(>=2s): the short-lived token must expire before the ended rows are read.
test("c-c-expiry-notice: a token says in how many days it expires and warns within 7 days as the command does, Edit and New token work, an expired token stands under Ended, and the Inbox shows no token", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(page, "live");
  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });
  const reads: {
    label: string;
    minted: CreatedAgentToken;
    read: Response;
    run: CliRun;
    warns: boolean;
  }[] = [];
  for (const [label, minted, warns] of [
    ["Six days left", tokens.sixDays, true],
    ["Eight days left", tokens.eightDays, false],
  ] as const) {
    const read = await whoamiWithToken(minted.token);
    const run = await runDispatch(["api", "--path", "/api/v1/whoami"], home, {
      token: minted.token,
    });
    reads.push({ label, minted, read, run, warns });
  }
  writeFileSync(
    testInfo.outputPath("headers-and-stderr.txt"),
    reads
      .map(({ label, minted, read, run }) => {
        const stderr = run.stderr.split("\n").filter((line) => line !== "");
        return [
          label,
          `  expires_at: ${minted.expires_at}`,
          `  GET /api/v1/whoami: ${read.status}`,
          `  Dispatch-Token-Expires: ${read.headers.get("Dispatch-Token-Expires") ?? "(none)"}`,
          `  dispatch api --path /api/v1/whoami: exit code ${run.code}`,
          ...(stderr.length === 0
            ? ["  stderr: (none)"]
            : stderr.map((line) => `  stderr: ${line}`)),
        ].join("\n");
      })
      .join("\n\n")
      .concat("\n")
  );
  for (const { label, minted, read } of reads) {
    expect(read.status, `a read with ${label}`).toBe(200);
    const header = read.headers.get("Dispatch-Token-Expires");
    expect(header, `Dispatch-Token-Expires of ${label}`).not.toBeNull();
    const expires = Date.parse(header ?? "");
    expect(expires, `Dispatch-Token-Expires of ${label} parses: ${header}`).not.toBeNaN();
    expect(minted.expires_at, `the expires_at minted for ${label}`).toEqual(expect.any(String));
    expect(expires, `Dispatch-Token-Expires of ${label}`).toBe(Date.parse(minted.expires_at));
  }
  const warningStart = "dispatch: warning: this personal token expires at ";
  for (const { label, read, run, warns } of reads) {
    expect(run.code, `dispatch api under ${label}: ${run.stdout}${run.stderr}`).toBe(0);
    const header = read.headers.get("Dispatch-Token-Expires");
    expect(
      run.stderr.split("\n").filter((line) => line.startsWith(warningStart)),
      `the expiry warnings on standard error under ${label}: ${JSON.stringify(run.stderr)}`
    ).toEqual(
      warns
        ? [
            `${warningStart}${header}; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.`,
          ]
        : []
    );
  }
  await page.clock.setFixedTime(tokens.noticeTime);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(tokenRow(page, "Short-lived token")).toBeVisible();
  await expectPermissions(
    page,
    "Every scope",
    WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope]).join(", ")
  );
  expect(
    DISPATCH_TOKEN_SCOPES.filter((scope) => !SCOPE_CHOICES.some(({ id }) => id === scope)),
    "the contract's scopes with no choice in dispatch-scope-choices.ts"
  ).toEqual([]);
  for (const { allows } of SCOPE_CHOICES) {
    await expect(
      tokenList(page),
      `the table draws no permission's description: ${allows}`
    ).not.toContainText(allows);
  }
  await expectExpiry(page, tokens.sixDays, /^in 6 days$/, true);
  await expectExpiry(page, tokens.eightDays, /^in [78] days$/, false);

  await page.getByRole("button", { exact: true, name: "Edit Eight days left" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Eight days left" });
  await edit
    .getByRole("checkbox", { name: "Approve and control credentials (Eight days left)" })
    .uncheck();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toHaveCount(0);
  await expectPermissions(page, "Eight days left", "Act as you");
  const changed = (await aliceTokens()).find((each) => each.id === tokens.eightDays.id);
  expect(changed?.scopes, "the scopes Dispatch lists for Eight days left").toEqual(["person"]);
  expect(changed?.expires_at).toBe(tokens.eightDays.expires_at);

  await page.clock.setSystemTime(Date.now());
  const newToken = await openNewToken(page);
  await newToken.getByText("30 days", { exact: true }).click();
  await expect(newToken.getByRole("radio", { name: "30 days" })).toBeChecked();
  const thirty = await makeToken(page, "Thirty days");
  const lived = Date.parse(thirty.expires_at) - Date.parse(thirty.created_at);
  expect(
    Math.abs(lived - 30 * DAY_MS),
    `expires_at ${thirty.expires_at} against created_at ${thirty.created_at}`
  ).toBeLessThan(60_000);

  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  const main = page.getByRole("main");
  const minted = [
    tokens.shortLived,
    tokens.sixDays,
    tokens.eightDays,
    tokens.revoked,
    tokens.longName,
    tokens.everyScope,
    thirty,
  ];
  for (const each of minted) await expect(main).not.toContainText(`dsp_${each.prefix}`);
  for (const name of [
    "Six days left",
    "Eight days left",
    "Short-lived token",
    "Revoked before the read",
    "Every scope",
    "Thirty days",
    tokens.hundred,
  ]) {
    await expect(main).not.toContainText(name);
  }
  await expect(main).not.toContainText(/in 6 days|in 6d|Expired/);

  await expiryPassed(tokens.shortLived);
  await page.clock.setFixedTime(Date.parse(tokens.shortLived.expires_at) + 1_000);
  await page.goto("/settings");
  await expect(tokenRow(page, "Thirty days")).toBeVisible();
  expect((await namesDrawn(page)).toSorted(), "the live tokens").toEqual(
    ["Six days left", "Eight days left", tokens.hundred, "Every scope", "Thirty days"].toSorted()
  );
  await show(page, "Ended");
  await expect(tokenRows(page)).toHaveCount(2);
  const expired = tokenRow(page, "Short-lived token");
  await expect(expired.getByText(`dsp_${tokens.shortLived.prefix}`, { exact: true })).toBeVisible();
  await expect(expired.getByText(/^Expired \S+ \S+ \d{4}$/)).toBeVisible();
  await expect(
    tokenRow(page, "Revoked before the read").getByText(/^Revoked \S+ \S+ \d{4}$/),
    "the day of the owner's own revoke, with no name"
  ).toBeVisible();
  await expect(tokenList(page).getByRole("button", { name: /^(Edit|Revoke) / })).toHaveCount(0);
});

// SLOW(>=2s): six tokens are minted and the short-lived one expires before the page is read.
test("c-c-expiry-notice: at 390 px each token's facts and its start stand whole under its name, and the page does not scroll sideways @phone @phone-only", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(page, "expired");
  await expiryPassed(tokens.shortLived);
  await page.clock.setFixedTime(tokens.noticeTime);
  await page.goto("/settings");
  const held = WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope]).join(", ");
  for (const [token, facts] of [
    [tokens.sixDays, /^Act as you, Approve · never used · expires in 6 days · dsp_\S+$/],
    [tokens.eightDays, /^Act as you, Approve · never used · expires in [78] days · dsp_\S+$/],
    [tokens.everyScope, new RegExp(`^${held} · never used · expires in \\d+ days · dsp_\\S+$`)],
  ] as const) {
    const row = tokenRow(page, token.name);
    await expect(row.getByText(facts), token.name).toBeVisible();
    await expect(row.getByText(facts)).toContainText(`dsp_${token.prefix}`);
    const [words, revoke] = await Promise.all([
      row.getByText(facts).boundingBox(),
      row.getByRole("button", { exact: true, name: `Revoke ${token.name}` }).boundingBox(),
    ]);
    if (words === null || revoke === null) throw new Error(`${token.name} is not drawn`);
    expect(words.x + words.width, `the facts of ${token.name} run on under Revoke`).toBeGreaterThan(
      revoke.x + revoke.width / 2
    );
  }
  await expectExpiry(page, tokens.sixDays, /^in 6 days$/, true);
  await expectExpiry(page, tokens.eightDays, /^in [78] days$/, false);
  await expectWholeRows(page);
  await assertPageFits(page);

  await show(page, "Ended");
  await expect(
    tokenRow(page, "Short-lived token").getByText(/ · expired \S+ \S+ \d{4} · dsp_/)
  ).toBeVisible();
  await expect(
    tokenRow(page, "Revoked before the read").getByText(/ · revoked \S+ \S+ \d{4} · dsp_/)
  ).toBeVisible();
  await expectWholeRows(page);
  await assertPageFits(page);
});

const SEVEN_NAMES = [
  "The deploy pipeline of the infra cluster holds this token for its nightly runs, that report its status.",
  "spare token for the nightly release jobs",
  "release script on the build farm",
  "nightly cost reader",
  "laptop",
  "ci-runner deploy bot",
  "old build farm pod",
] as const;

async function mintSevenNames(): Promise<void> {
  for (const name of SEVEN_NAMES) await mintAsAlice({ name });
}

for (const [width, height] of [
  [390, 844],
  [820, 1180],
  [1280, 900],
] as const) {
  // SLOW(>=2s): eight tokens are minted and one revoked before the table is read.
  test(`at ${width} px with a touch screen each press of the tokens is clear of the others, and no word is cut`, async ({
    browser,
  }) => {
    await mintSevenNames();
    const ended = await mintAsAlice({ name: "Revoked before the read" });
    await revokeAsAlice(ended.id);
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/settings");
      const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
      expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      await expect(tokenRows(page)).toHaveCount(7);
      await expectWholeRows(page);
      await assertPageFits(page);
      const over = await page
        .getByTestId("tokens-table-scroll")
        .evaluate((box) => box.scrollWidth - box.clientWidth);
      expect(over, "how far the table runs out of its box").toBe(0);
      for (const name of SEVEN_NAMES) {
        const acts = tokenRow(page, name).getByRole("button");
        await expect(acts).toHaveCount(2);
        await acts.first().scrollIntoViewIfNeeded();
        await expectClearPresses(acts, `in the row of ${name} at ${width} px`);
      }
      await show(page, "Ended");
      await expect(tokenRows(page)).toHaveCount(1);
      await expectWholeRows(page);
      await assertPageFits(page);
    } finally {
      await context.close();
    }
  });
}

test("at 820, 1280 and 1440 px Edit and Revoke stand on the line of the name in a row of 37 px, in sight without a sideways scroll", async ({
  page,
}) => {
  await mintAsAlice({ name: "laptop", scopes: ["read"] });
  await mintAsAlice({ name: "every permission", scopes: [...WRITABLE_SCOPES] });
  for (const width of [820, 1280, 1440]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto("/settings");
    const row = tokenRow(page, "laptop");
    await expect(row).toBeVisible();
    const places = await row.evaluate((line) => {
      const box = line.closest('[data-testid="tokens-table-scroll"]');
      if (box === null) throw new Error("the row stands in no table");
      const name = line.querySelector("td span");
      const middle = (part: Element | null | undefined) => {
        const drawn = part?.getBoundingClientRect();
        return drawn === undefined ? Number.NaN : drawn.top + drawn.height / 2;
      };
      const acts = [...line.querySelectorAll("button")];
      return {
        height: line.getBoundingClientRect().height,
        offTheLine: acts.map((act) => Math.abs(middle(act) - middle(name)) > 1),
        over: box.scrollWidth - box.clientWidth,
      };
    });
    expect(places, `the row of a token at ${width} px`).toEqual({
      height: 37,
      offTheLine: [false, false],
      over: 0,
    });
  }
});

const LIST_FRESH_MS = 30_000;

test("Escape in the dialog of a token revoked elsewhere since it opened puts the focus on New token", async ({
  page,
}) => {
  await mintAsAlice({ name: "first token" });
  const edited = await mintAsAlice({ name: "edited token" });
  await mintAsAlice({ name: "last token" });
  const now = Date.now();
  await page.clock.setFixedTime(now);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await page.getByRole("button", { exact: true, name: "Edit edited token" }).click();
  await expect(page.getByRole("dialog", { name: "Edit edited token" })).toBeVisible();
  await revokeAsAlice(edited.id);
  await page.clock.setFixedTime(now + LIST_FRESH_MS + 1_000);
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  const dialog = page.getByRole("dialog", { exact: true, name: "edited token" });
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", { exact: true, name: "New token" })).toBeFocused();
});

test("Revoke sends nothing before a person confirms it: Cancel keeps the token, and the red button ends it", async ({
  page,
}) => {
  const kept = await mintAsAlice({ name: "nightly report" });
  await mintAsAlice({ name: "laptop" });
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "DELETE") sent.push(new URL(request.url()).pathname);
  });
  await page.goto("/settings");
  const asked = await askToRevoke(page, kept.name);
  await expect(asked.getByText("Agents that use this token stop working at once.")).toBeVisible();
  const cancel = asked.getByRole("button", { exact: true, name: "Cancel" });
  await expect(cancel).toBeFocused();
  const confirm = asked.getByRole("button", { exact: true, name: "Revoke" });
  const red = await colourOf(page, "text-danger");
  expect(await confirm.evaluate((button) => getComputedStyle(button).color)).toBe(red);
  const opener = page.locator(`button[aria-label="Revoke ${kept.name}"]`);
  expect(await opener.evaluate((button) => getComputedStyle(button).color)).not.toBe(red);
  await page.keyboard.press("Enter");
  await expect(asked).toHaveCount(0);
  await expect(opener).toBeFocused();
  expect((await whoamiWithToken(kept.token)).status, "a read after Cancel").toBe(200);
  expect(sent, "the revokes sent before a person confirmed").toEqual([]);

  await askToRevoke(page, kept.name);
  const answered = answerTo(page, "DELETE", `/api/v2/tokens/${kept.id}`);
  await confirm.click();
  expect((await answered).status()).toBe(204);
  await expect(tokenRow(page, kept.name)).toHaveCount(0);
  expect(await namesDrawn(page)).toEqual(["laptop"]);
  await expect(tokenList(page).locator(":focus"), "the focus stays at the tokens").toHaveCount(1);
  expect((await whoamiWithToken(kept.token)).status, "a read after the revoke").toBe(401);
  expect(sent).toEqual([`/api/v2/tokens/${kept.id}`]);
});

test("search and the filter Permissions find a token among the live and among the ended ones, and one page keeps its search field and numbers", async ({
  page,
}) => {
  const reader = await mintAsAlice({ name: "Nightly report", scopes: ["read"] });
  await mintAsAlice({ name: "Build machine", scopes: ["person"] });
  await mintAsAlice({ name: "Night watch", scopes: ["person", "approve"] });
  for (const name of ["Old nightly", "Old laptop"]) {
    await revokeAsAlice((await mintAsAlice({ name })).id);
  }
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto("/settings");
  const pager = page.getByTestId("tokens-table-pager");
  const search = tokenList(page).getByRole("searchbox", { name: "Search tokens" });
  await expect(pager).toContainText("3 of 3 tokens");
  await expect(pager).toContainText("Page 1 of 1");
  await page.keyboard.press("f");
  await expect(search).toBeFocused();
  await page.keyboard.type("night");
  await expect(pager).toContainText("2 of 3 tokens");
  expect((await namesDrawn(page)).toSorted()).toEqual(["Night watch", "Nightly report"]);
  await show(page, "Ended");
  await expect(tokenRows(page)).toHaveCount(1);
  expect(await namesDrawn(page)).toEqual(["Old nightly"]);
  await search.fill(`dsp_${reader.prefix}`);
  await expect(tokenList(page).getByText("No tokens match.")).toBeVisible();
  await show(page, "Live");
  await expect(tokenRow(page, "Nightly report")).toBeVisible();
  expect(await namesDrawn(page)).toEqual(["Nightly report"]);
  await search.fill("");

  await tokenList(page).getByRole("button", { exact: true, name: "Filter Permissions" }).click();
  await page.getByRole("option", { name: /^Approve\b/ }).click();
  await page.keyboard.press("Escape");
  await expect(pager).toContainText("1 of 3 tokens");
  expect(await namesDrawn(page)).toEqual(["Night watch"]);
});

// SLOW(>=2s): 52 tokens are minted, so that they fill more than one page.
test("more than 50 tokens stand on pages of 50, and no choice shows all of them", async ({
  page,
}) => {
  for (let n = 1; n <= 52; n += 1) {
    await mintAsAlice({ name: `token ${String(n).padStart(2, "0")}` });
  }
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto("/settings");
  const pager = page.getByTestId("tokens-table-pager");
  await expect(pager).toContainText("Rows 1–50 of 52");
  await expect(pager).toContainText("Page 1 of 2");
  const sizes = pager.getByRole("button", { name: /Rows per page/ });
  await sizes.click();
  await expect(listOf(sizes).getByRole("option")).toHaveText([
    "25 per page",
    "50 per page",
    "100 per page",
    "250 per page",
  ]);
  await page.keyboard.press("Escape");
  await pager.getByRole("button", { name: /Next/ }).click();
  await expect(pager).toContainText("Rows 51–52 of 52");
  await expect(tokenRows(page)).toHaveCount(2);
  await show(page, "Ended");
  await expect(tokenList(page).getByText("No ended tokens.")).toBeVisible();
  await show(page, "Live");
  await expect(pager).toContainText("Rows 1–50 of 52");
});

// SLOW(>=2s): the list's read must fail three times, 500 ms apart, before Retry shows.
test("a list of tokens that cannot be read says so with Retry inside its table, and Retry brings the tokens", async ({
  page,
}) => {
  await mintAsAlice({ name: "laptop" });
  const list = /\/api\/v2\/me\/agent-tokens\?/;
  await page.route(list, (route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 })
  );
  await page.goto("/settings");
  await expect(tokenList(page).getByRole("searchbox", { name: "Search tokens" })).toBeVisible();
  await expect(tokenList(page).getByRole("columnheader", { name: /^Permissions/ })).toBeVisible();
  await expect(
    page.getByTestId("tokens-table-scroll").getByText("Could not load tokens.")
  ).toBeVisible();
  await expect(tokenList(page).getByText("No agent tokens yet.")).toHaveCount(0);
  await expect(page.getByTestId("tokens-table-pager")).not.toContainText("of 0");
  await page.unroute(list);
  await tokenList(page).getByRole("button", { name: "Retry loading tokens" }).click();
  await expect(tokenRow(page, "laptop")).toBeVisible();
  await expect(tokenList(page).getByText("Could not load tokens.")).toHaveCount(0);
});

async function listTokensWith(
  page: Page,
  fields: ReadonlyMap<string, Partial<AgentToken>>
): Promise<void> {
  await page.route(/\/api\/v2\/me\/agent-tokens\?/, async (route) => {
    const response = await route.fetch();
    const listed = (await response.json()) as { items: AgentToken[] };
    await route.fulfill({
      json: {
        ...listed,
        items: listed.items.map((token) => ({ ...token, ...fields.get(token.id) })),
      },
      response,
    });
  });
}

const LONG_LOGIN = "the.whole.platform.operations.and.release.team@subsidiary.example.com";

for (const width of [390, 1280]) {
  test(`at ${width} px an ended token says the day of its revoke and the whole login of another person who revoked it`, async ({
    page,
  }) => {
    const revokers = new Map<string, Partial<AgentToken>>();
    for (const [name, by] of [
      ["nightly release jobs", "admin@example.com"],
      ["reader", LONG_LOGIN],
      ["old laptop", undefined],
    ] as const) {
      const { id } = await mintAsAlice({ name });
      await revokeAsAlice(id);
      if (by !== undefined) revokers.set(id, { revoked_by: by });
    }
    await listTokensWith(page, revokers);
    await page.setViewportSize({ height: 900, width });
    await page.goto("/settings");
    await expect(tokenList(page).getByText("No live tokens.")).toBeVisible();
    await show(page, "Ended");
    await expect(tokenRows(page)).toHaveCount(3);
    for (const [name, end] of [
      ["nightly release jobs", /^revoked \S+ \S+ \d{4} by admin@example\.com$/i],
      ["reader", new RegExp(`^revoked \\S+ \\S+ \\d{4} by ${LONG_LOGIN}$`, "i")],
      ["old laptop", /^revoked \S+ \S+ \d{4}$/i],
    ] as const) {
      await expect(tokenRow(page, name).getByText(end).last(), name).toBeVisible();
    }
    await expectWholeRows(page);
    await assertPageFits(page);
  });
}

async function expectShownFirst(page: Page, made: CreatedAgentToken): Promise<void> {
  const panel = page.getByRole("status").filter({ hasText: "Copy this token now." });
  const value = panel.locator("code").first();
  await expect(value).toHaveText(made.token);
  await expect(
    panel.getByRole("heading", { name: "Copy this token now. It will not be shown again." }),
    "the panel's first line holds the focus"
  ).toBeFocused();
  const shadow = await panel.evaluate((box) => getComputedStyle(box).boxShadow);
  const ring = /([a-z]+\([^)]*\)) 0px 0px 0px 2px/.exec(shadow);
  expect(ring?.[1], `the panel's focus ring (box-shadow ${shadow})`).toBeDefined();
  expect(ring?.[1], "the ring's colour").not.toBe("rgba(0, 0, 0, 0)");
  await expect(value, "the one-time value in the viewport").toBeInViewport({ ratio: 1 });
  await expect(
    panel.getByRole("button", { name: "Copy token" }),
    "Copy token in the viewport"
  ).toBeInViewport({ ratio: 1 });
  const panelBox = await panel.boundingBox();
  const listBox = await tokenList(page).boundingBox();
  if (panelBox === null || listBox === null) throw new Error("the panel or the list is not drawn");
  expect(panelBox.y + panelBox.height, "the panel above the token list").toBeLessThanOrEqual(
    listBox.y
  );
}

test("at 390 px with a coarse pointer each scope box of the New token dialog keeps its 16 px mark under the 44 px button floor, and its label holds the 44 px target and takes the tap @phone @phone-only", async ({
  page,
}) => {
  await page.goto("/settings");
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  const dialog = await openNewToken(page);
  const boxes = dialog.getByRole("checkbox");
  const count = await boxes.count();
  expect(count, "the New token dialog's scope boxes").toBeGreaterThan(0);
  for (let index = 0; index < count; index += 1) {
    const box = boxes.nth(index);
    const name = (await box.getAttribute("aria-label")) ?? `scope box ${index}`;
    await box.evaluate((button) => button.scrollIntoView({ block: "center" }));
    const area = await pressArea(box);
    expect(await box.boundingBox(), `${name}'s mark`).toMatchObject({ height: 16, width: 16 });
    expect(area.right - area.left, `${name}'s target width`).toBeGreaterThanOrEqual(44);
    expect(area.bottom - area.top, `${name}'s target height`).toBeGreaterThanOrEqual(44);
    const checked = await box.getAttribute("aria-checked");
    for (const want of [checked === "true" ? "false" : "true", checked]) {
      const changes = await tapLabelAwayFromMark(page, box, name);
      await expect(box, `${name} after a tap on its label away from its mark`).toHaveAttribute(
        "aria-checked",
        want ?? "false"
      );
      expect(await changes(), `${name}'s changes of aria-checked from one tap`).toBe(1);
    }
  }
});

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

async function pressArea(control: Locator): Promise<Edges> {
  return control.evaluate((node) => {
    const frame = node.closest("label") ?? node.parentElement ?? node;
    const face = frame.getBoundingClientRect();
    const before = getComputedStyle(frame, "::before");
    let [left, top, right, bottom] = [face.left, face.top, face.right, face.bottom];
    if (before.position === "absolute") {
      const width = Number.parseFloat(before.width);
      const height = Number.parseFloat(before.height);
      const x = face.left + face.width / 2;
      const y = face.top + face.height / 2;
      left = Math.min(left, x - width / 2);
      right = Math.max(right, x + width / 2);
      top = Math.min(top, y - height / 2);
      bottom = Math.max(bottom, y + height / 2);
    }
    return { bottom, left, right, top };
  });
}

const EXPIRY_NAMES = ["7 days", "30 days", "90 days", "366 days", "A date…"] as const;

test("at 390 px with a coarse pointer each expiry choice of the New token dialog keeps its 16 px mark in a label with a 44 px target inside the dialog, and a tap on the label picks it @phone @phone-only", async ({
  page,
}) => {
  await page.goto("/settings");
  const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
  expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  const dialog = await openNewToken(page);
  for (const name of [...EXPIRY_NAMES, "90 days"]) {
    const choice = dialog.getByRole("radio", { exact: true, name });
    await choice.evaluate((button) => button.scrollIntoView({ block: "center" }));
    expect(await choice.boundingBox(), `${name}'s mark`).toMatchObject({ height: 16, width: 16 });
    const area = await pressArea(choice);
    expect(area.right - area.left, `${name}'s target width`).toBeGreaterThanOrEqual(44);
    expect(area.bottom - area.top, `${name}'s target height`).toBeGreaterThanOrEqual(44);
    const around = await dialog.boundingBox();
    if (around === null) throw new Error("UNKNOWN: the dialog is not drawn");
    expect(area.left, `${name}'s target from the dialog's left`).toBeGreaterThanOrEqual(around.x);
    expect(area.right, `${name}'s target to the dialog's right`).toBeLessThanOrEqual(
      around.x + around.width
    );
    await dialog.getByText(name, { exact: true }).tap();
    await expect(dialog.getByRole("radio", { checked: true })).toHaveAccessibleName(name);
  }
});

for (const { height, width } of [
  { height: 844, width: 390 },
  { height: 1024, width: 768 },
  { height: 900, width: 1280 },
  { height: 900, width: 1440 },
]) {
  test(`at ${width} px with a coarse pointer no press area of the New token dialog's expiry choices and date covers another, and a tap in the date's area reaches the date`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice", { hasTouch: true, viewport: { height, width } });
    try {
      const page = await alice.newPage();
      await page.goto("/settings");
      const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
      expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      const dialog = await openNewToken(page);
      await dialog.getByText("A date…", { exact: true }).tap();
      const date = dialog.getByLabel("Expiry date", { exact: true });
      await expect(date).toBeVisible();
      const areas: { name: string; area: Edges }[] = [];
      for (const name of EXPIRY_NAMES) {
        areas.push({
          area: await pressArea(dialog.getByRole("radio", { exact: true, name })),
          name,
        });
      }
      areas.push({ area: await pressArea(date), name: "Expiry date" });
      for (const { name, area } of areas) {
        expect(
          area.bottom - area.top,
          `${name}: the height of its press area`
        ).toBeGreaterThanOrEqual(44);
      }
      for (const [index, one] of areas.entries()) {
        for (const other of areas.slice(index + 1)) {
          const covered =
            one.area.left < other.area.right &&
            other.area.left < one.area.right &&
            one.area.top < other.area.bottom &&
            other.area.top < one.area.bottom;
          expect(covered, `${one.name} and ${other.name} cover each other`).toBe(false);
        }
      }
      for (const up of [21.5, 20, 18, 16, 0, -20]) {
        for (const across of [-20, 0, 20]) {
          await dialog.getByLabel("Name", { exact: true }).focus();
          await date.evaluate((input) => input.scrollIntoView({ block: "center" }));
          const box = await date.boundingBox();
          if (box === null) throw new Error("UNKNOWN: the Expiry date field is not drawn");
          await page.touchscreen.tap(box.x + box.width / 2 + across, box.y + box.height / 2 - up);
          const tap = `a tap ${up} px above and ${across} px beside the middle of the date`;
          await expect(dialog.getByRole("radio", { checked: true }), tap).toHaveAccessibleName(
            "A date…"
          );
          await expect(date, tap).toBeFocused();
        }
      }
    } finally {
      await alice.close();
    }
  });
}

type ChoicesEnd = "come" | "cannot load";

async function holdExpiryChoices(
  page: Page
): Promise<{ asks: () => number; end: (as: ChoicesEnd) => void }> {
  const ends = [Promise.withResolvers<ChoicesEnd>()];
  let asks = 0;
  await page.route(/\/assets\/panel-parts-[\w-]+\.js$/, async (route) => {
    const end = ends[asks];
    asks += 1;
    ends.push(Promise.withResolvers());
    await ((await end?.promise) === "come" ? route.continue() : route.fulfill({ status: 404 }));
  });
  return { asks: () => asks, end: (as) => ends[asks - 1]?.resolve(as) };
}

for (const { hasTouch, height, width } of [
  { hasTouch: false, height: 900, width: 1440 },
  { hasTouch: true, height: 1180, width: 820 },
]) {
  test(`at ${width} px New token opens before its expiry choices have come, holds Create token until they come, and nothing moves as they do`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice", { hasTouch, viewport: { height, width } });
    try {
      const page = await alice.newPage();
      const choices = await holdExpiryChoices(page);
      await page.goto("/settings");
      await expect.poll(choices.asks, { message: "the page asked for the choices" }).toBe(1);
      const dialog = await openNewToken(page);
      const label = dialog.getByLabel("Name", { exact: true });
      await expect(label).toBeFocused();
      const create = dialog.getByRole("button", { name: "Create token" });
      await expect(create).toHaveAttribute("aria-disabled", "true");
      await expect(create).toHaveAccessibleDescription("The expiry choices have not loaded.");
      await expect(dialog.getByRole("radio")).toHaveCount(0);
      const before = await create.boundingBox();

      choices.end("come");
      await expect(dialog.getByRole("radio", { name: "90 days" })).toBeChecked();
      expect(await create.boundingBox(), "Create token as the choices come").toEqual(before);
      await expect(create).not.toHaveAttribute("aria-disabled");
      await expect(label).toBeFocused();
    } finally {
      await alice.close();
    }
  });
}

test("expiry choices that cannot load say so in their place with a Retry, and the page keeps what was typed in it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const choices = await holdExpiryChoices(page);
  await page.goto("/settings");
  await expect.poll(choices.asks, { message: "the page asked for the choices" }).toBe(1);
  const project = page
    .locator("form")
    .filter({ has: page.getByRole("button", { includeHidden: true, name: "New project" }) })
    .getByLabel("Name", { exact: true });
  await project.fill("Kept name");
  const dialog = await openNewToken(page);
  const create = dialog.getByRole("button", { name: "Create token" });
  const before = await create.boundingBox();

  choices.end("cannot load");
  const refusal = dialog.getByRole("alert");
  await expect(refusal).toContainText("Could not load the expiry choices.");
  expect(await create.boundingBox(), "the buttons once the choices could not load").toEqual(before);
  await expect(create).toHaveAttribute("aria-disabled", "true");
  await refusal.getByRole("button", { name: "Retry" }).click();
  await expect.poll(choices.asks, { message: "Retry asked for the choices" }).toBe(2);
  choices.end("come");
  const chosen = dialog.getByRole("radio", { name: "90 days" });
  await expect(chosen).toBeChecked();
  await expect(chosen, "the focus Retry held").toBeFocused();
  await expect(create).not.toHaveAttribute("aria-disabled");
  await expect(project, "the page did not load itself again").toHaveValue("Kept name");
});

for (const name of ["Cancel", "Create token"] as const) {
  test(`a mouse press on ${name} straight from an expiry date out of the range reaches it, as the words about the date come in`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/settings");
    const dialog = await openNewToken(page);
    await dialog.getByLabel("Name", { exact: true }).fill("dated");
    await dialog.getByRole("radio", { name: "A date…" }).click();
    const date = dialog.getByLabel("Expiry date", { exact: true });
    await date.fill("2020-01-01");
    const words = dialog
      .getByText(/^Choose a date from .+ to .+\.$/)
      .and(dialog.locator(":visible"));
    await expect(words).toHaveCount(0);
    const button = dialog.getByRole("button", { exact: true, name });
    await button.evaluate((control) => {
      control.addEventListener("click", () => {
        document.documentElement.dataset.pressed = "true";
      });
    });
    await expect(button, `UNKNOWN: ${name} is outside the window`).toBeInViewport({ ratio: 1 });
    const at = await button.boundingBox();
    if (at === null) throw new Error(`UNKNOWN: ${name} is not drawn`);

    await page.mouse.move(at.x + at.width / 2, at.y + 2);
    await page.mouse.down();
    await expect(words).toHaveCount(1);
    expect(await button.boundingBox(), `${name} as the words come`).toEqual(at);
    await page.mouse.up();
    await expect(page.locator("html"), `the press on ${name}`).toHaveAttribute(
      "data-pressed",
      "true"
    );
    await expect(dialog).toHaveCount(name === "Cancel" ? 0 : 1);
  });
}

test("a form changed after its creation was refused offers no Retry and is sent as it shows, and a press on Creating token… with a cleared Name asks for nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const answer = Promise.withResolvers<void>();
  const sent: { expires_at: string; name: string }[] = [];
  await page.route("**/api/v2/me/agent-tokens", async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    sent.push(route.request().postDataJSON());
    if (sent.length > 1) await answer.promise;
    return route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 });
  });
  await page.goto("/settings");
  const dialog = await openNewToken(page);
  const label = dialog.getByLabel("Name", { exact: true });
  await label.fill("dated");
  await dialog.getByRole("button", { name: "Create token" }).click();
  const retry = dialog.getByRole("button", { name: "Retry" });
  await expect(retry).toBeVisible();

  await dialog.getByRole("radio", { name: "A date…" }).click();
  await expect(retry).toHaveCount(0);
  await expect(dialog.getByRole("alert")).toContainText("Couldn't create the agent token.");
  const date = dialog.getByLabel("Expiry date", { exact: true });
  const picked = await date.getAttribute("max");
  if (picked === null) throw new Error("UNKNOWN: the expiry date has no last day");
  await date.fill(picked);
  await dialog.getByRole("button", { name: "Create token" }).click();
  const creating = dialog.getByRole("button", { name: "Creating token…" });
  await expect(creating).toBeVisible();
  await expect.poll(() => sent.length).toBe(2);
  const day = await page.evaluate(
    (at) => new Date(at).toLocaleDateString("sv"),
    sent[1]?.expires_at ?? ""
  );
  expect(day, "the day that was sent").toBe(picked);

  await label.fill("");
  await expect(label).toBeFocused();
  await page.evaluate(() => {
    document.addEventListener(
      "invalid",
      () => {
        document.documentElement.dataset.asked = "true";
      },
      true
    );
  });
  await page.keyboard.press("Enter");
  const at = await creating.boundingBox();
  if (at === null) throw new Error("UNKNOWN: Creating token… is not drawn");
  await page.mouse.click(at.x + at.width / 2, at.y + at.height / 2);
  await expect(creating, "the focus after the press").toBeFocused();
  await expect(page.locator("html"), "the browser asked for a value").not.toHaveAttribute(
    "data-asked"
  );
  expect(sent).toHaveLength(2);
  answer.resolve();
  await expect(dialog.getByRole("alert")).toBeVisible();
  await expect(retry, "Retry over a cleared Name").toHaveCount(0);
});

for (const [now, last, drawn] of [
  ["2026-03-09T00:30:00-04:00", "2027-03-09", "Expires Mar 9, 2027"],
  ["2027-11-06T00:30:00-04:00", "2028-11-05", "Expires Nov 5, 2028"],
] as const) {
  test(`in New York at ${now} the last date a new token can have is drawn and sent as the day chosen`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice", { timezoneId: "America/New_York" });
    try {
      const page = await alice.newPage();
      await page.clock.setFixedTime(new Date(now));
      const sent: string[] = [];
      await page.route("**/api/v2/me/agent-tokens", async (route) => {
        if (route.request().method() !== "POST") return route.continue();
        sent.push(route.request().postDataJSON().expires_at);
        return route.fulfill({ json: { code: "FORBIDDEN", error: "no" }, status: 403 });
      });
      await page.goto("/settings");
      const dialog = await openNewToken(page);
      await dialog.getByLabel("Name", { exact: true }).fill("dated");
      await dialog.getByRole("radio", { name: "A date…" }).click();
      const date = dialog.getByLabel("Expiry date", { exact: true });
      const offered = await date.getAttribute("max");
      if (offered === null) throw new Error("UNKNOWN: the expiry date has no last day");
      await date.fill(offered);
      await expect(dialog.getByText(/^Expires .+/)).toHaveText(drawn);
      expect(offered, "the last date offered").toBe(last);
      await dialog.getByRole("button", { name: "Create token" }).click();
      await expect.poll(() => sent.length).toBe(1);
      const day = await page.evaluate((at) => new Date(at).toLocaleDateString("sv"), sent[0] ?? "");
      expect(day, "the day that was sent").toBe(last);
    } finally {
      await alice.close();
    }
  });
}

async function tapLabelAwayFromMark(
  page: Page,
  box: Locator,
  name: string
): Promise<() => Promise<number>> {
  await box.evaluate((button) => {
    const seen = { changes: 0 };
    new MutationObserver((records) => {
      seen.changes += records.filter((record) => record.attributeName === "aria-checked").length;
    }).observe(button, { attributes: true });
    Object.assign(button, { seenChanges: seen });
  });
  const { onLabel, onMark, tap } = await scopeBoxDrawn(box);
  expect(onMark, `${name}'s tap point off its mark`).toBe(false);
  expect(onLabel, `${name}'s label takes input at the top of its target`).toBe(true);
  await page.touchscreen.tap(tap.x, tap.y);
  return () =>
    box.evaluate(
      (button) => (button as HTMLElement & { seenChanges: { changes: number } }).seenChanges.changes
    );
}

// SLOW(>=2s): three tokens minted behind a mint whose answer is lost, then two readings of the list.
test("on a touch screen 1366 px wide, a touch near one button of the tokens a lost mint may have made never reaches the button or the date beside it", async ({
  browser,
}) => {
  const label = "Lost planner";
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1366 },
  });
  try {
    const page = await context.newPage();
    await page.route("**/api/v2/me/agent-tokens", async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      for (let made = 0; made < 3; made += 1) await mintAsAlice({ name: label });
      return route.fulfill({
        json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "the key's write was made" },
        status: 409,
      });
    });
    await page.goto("/settings");
    const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
    expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const dialog = await openNewToken(page);
    await dialog.getByLabel("Name", { exact: true }).fill(label);
    await dialog.getByRole("button", { name: "Create token" }).click();
    const offers = page.getByRole("button", { name: /^Revoke the one created/ });
    await expect(offers).toHaveCount(3);

    const list = page.getByRole("list").filter({ has: offers });
    const read = () =>
      list.evaluate((drawn) => {
        drawn.scrollIntoView({ block: "center" });
        const rows = [...drawn.querySelectorAll("li")].map((row) => {
          const button = row.querySelector("button");
          const date = row.querySelector("span");
          if (button === null || date === null) throw new Error("a row needs a button and a date");
          return { button, date };
        });
        const buttons = rows.map(({ button }) => button);
        const touched = (x: number, y: number) => {
          const hit = document.elementFromPoint(x, y);
          const at = buttons.findIndex((button) => button.contains(hit));
          return at === -1 ? "no button" : `button ${at + 1}`;
        };
        return rows.map(({ button, date }) => {
          const face = button.getBoundingClientRect();
          const line = date.getBoundingClientRect();
          const x = face.left + face.width / 2;
          const middle = face.top + face.height / 2;
          return {
            above: touched(x, middle - 21),
            below: touched(x, middle + 21),
            date: touched(line.left + line.width / 2, line.top + 1),
            dateIsUnder: line.top >= face.bottom,
          };
        });
      });
    const own = (dateIsUnder: boolean) =>
      [1, 2, 3].map((at) => ({
        above: `button ${at}`,
        below: `button ${at}`,
        date: "no button",
        dateIsUnder,
      }));
    expect(await read(), "21 px above and below each button's middle").toEqual(own(false));

    await list.evaluate((drawn) => {
      const pressed: string[] = [];
      Object.assign(drawn, { pressed });
      drawn.addEventListener(
        "click",
        (press) => {
          press.stopPropagation();
          const buttons = [...drawn.querySelectorAll("button")];
          const at = buttons.findIndex((button) => button.contains(press.target as Node));
          pressed.push(at === -1 ? "no button" : `button ${at + 1}`);
        },
        { capture: true }
      );
    });
    for (const shift of [0, 0.5]) {
      await list.evaluate((drawn, top) => {
        Object.assign(drawn.style, { position: "relative", top: `${top}px` });
        drawn.scrollIntoView({ block: "center" });
      }, shift);
      for (const at of [1, 2, 3]) {
        for (const down of [-21.5, -21, 21, 21.5]) {
          for (const across of [-20, 0, 20]) {
            const box = await offers.nth(at - 1).boundingBox();
            if (box === null) throw new Error(`UNKNOWN: button ${at} is not drawn`);
            await list.evaluate((drawn) => {
              (drawn as HTMLElement & { pressed: string[] }).pressed.length = 0;
            });
            await page.touchscreen.tap(
              box.x + box.width / 2 + across,
              box.y + box.height / 2 + down
            );
            await expect
              .poll(
                () =>
                  list.evaluate((drawn) => (drawn as HTMLElement & { pressed: string[] }).pressed),
                `a tap ${down} px below and ${across} px beside the middle of button ${at}, the list ${shift} px lower`
              )
              .toEqual([`button ${at}`]);
          }
        }
      }
    }

    await list.evaluate((drawn) => {
      drawn.style.width = "200px";
    });
    expect(await read(), "the same with each date under its button").toEqual(own(true));
  } finally {
    await context.close();
  }
});

test("c-c-token-layout (4): at 1440 px with no width set by the test, once Create token closes the dialog, the one-time value stands in the viewport above the token list and its panel holds the focus", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(tokenRows(page)).toHaveCount(7);
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expectShownFirst(page, made);
  await page.screenshot({ path: testInfo.outputPath("c-c-token-layout-4-1440-main-width.png") });
});

test("c-c-token-layout (4): at 390 px, once Create token closes the dialog, the one-time value stands in the viewport above the token list and its panel holds the focus @phone @phone-only", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.goto("/settings");
  await expect(tokenRows(page)).toHaveCount(7);
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expectShownFirst(page, made);
  await page.screenshot({ path: testInfo.outputPath("c-c-token-layout-4-390.png") });
});

async function copyShownTokenByKeys(page: Page, made: CreatedAgentToken): Promise<Locator> {
  const panel = page.getByRole("status").filter({ hasText: "Copy this token now." });
  await page.keyboard.press("Tab");
  await expect(
    panel.getByRole("button", { name: "Copy token" }),
    "one Tab after Create token"
  ).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(panel.getByText("Copied", { exact: true })).toBeVisible();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied, "the clipboard holds the made token's value").toBe(made.token);
  expect((await whoamiWithToken(copied)).status, "a read with the copied value").toBe(200);
  return panel;
}

test("c-c-token-layout (5): after Create token, Tab and Enter alone copy the made token's value, and a read with the copied value answers 200", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"], {
    origin: new URL(page.url()).origin,
  });
  await expect(tokenRows(page)).toHaveCount(7);
  await openNewToken(page);
  const made = await makeToken(page, "Copied by keys");
  const panel = await copyShownTokenByKeys(page, made);
  await panel.screenshot({ path: testInfo.outputPath("c-c-token-layout-5.png") });
});

test("c-c-token-layout (5): at 390 px, Tab and Enter alone copy the made token's value, and a read with the copied value answers 200 @phone @phone-only", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.goto("/settings");
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"], {
    origin: new URL(page.url()).origin,
  });
  await expect(tokenRows(page)).toHaveCount(7);
  await openNewToken(page);
  const made = await makeToken(page, "Copied by keys");
  await expectShownFirst(page, made);
  const panel = await copyShownTokenByKeys(page, made);
  await panel.screenshot({ path: testInfo.outputPath("c-c-token-layout-5-390.png") });
});

function shownOnce(page: Page): Locator {
  return page
    .getByRole("status")
    .filter({ hasText: "Copy this token now." })
    .locator("code")
    .first();
}

test("the new token's one-time value stands in view once the New token dialog closes, with seven tokens listed", async ({
  page,
}) => {
  for (const n of [1, 2, 3, 4, 5, 6, 7]) await mintAsAlice({ name: `Listed token ${n}` });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(tokenRow(page, "Listed token 7")).toBeVisible();
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expect(shownOnce(page)).toHaveText(made.token);
  await expect(
    shownOnce(page),
    "the token's one-time value, once the dialog closed"
  ).toBeInViewport();
});

test("the new token's one-time value stands in view once the New token dialog closes, on a phone @phone @phone-only", async ({
  page,
}) => {
  await mintSevenNames();
  await page.goto("/settings");
  await expect(tokenRows(page)).toHaveCount(7);
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expect(shownOnce(page)).toHaveText(made.token);
  await expect(
    shownOnce(page),
    "the token's one-time value, once the dialog closed"
  ).toBeInViewport();
});

test("while New token is open a screen reader reaches only the dialog, and Settings again once Escape closes it", async ({
  page,
}) => {
  await page.goto("/settings");
  const opener = page.getByRole("button", { name: "New token" });
  const dialog = await openNewToken(page);
  await expect(dialog.getByLabel("Name", { exact: true })).toBeFocused();
  await expect(opener).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "Agent tokens" })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(opener).toBeFocused();
  await expect(page.getByRole("heading", { name: "Agent tokens" })).toHaveCount(1);
});

test("with New token open, Dismiss on the update notice leaves the dialog open with the focus, and Tab goes to its Name", async ({
  page,
}) => {
  await serveNextBuild(page);
  await page.goto("/settings");
  await offerReload(page);

  const dialog = await openNewToken(page);
  const label = dialog.getByLabel("Name", { exact: true });
  await expect(label).toBeFocused();
  await dismissBanner(page);
  await expect(dialog).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(label).toBeFocused();
});

// SLOW(>=2s): a second Chromium launched, whose scrollbar takes room.
test("where the scrollbar takes room, the dark layer behind New token covers its strip too, and the page keeps its place", async ({
  baseURL,
  channel,
  headless,
  launchOptions,
  playwright,
}) => {
  const browser = await playwright.chromium.launch({
    ...launchOptions,
    channel,
    headless,
    ignoreDefaultArgs: ["--hide-scrollbars"],
  });
  try {
    const alice = await asUser(browser, "alice", {
      baseURL,
      viewport: { height: 720, width: 1280 },
    });
    const page = await alice.newPage();
    await page.goto("/settings");
    const opener = page.getByRole("button", { name: "New token" });
    await expect(opener).toBeVisible();
    await page.waitForFunction(() => document.documentElement.scrollHeight > innerHeight);
    expect(await page.evaluate(() => innerWidth - document.documentElement.clientWidth)).toBe(15);
    const place = await opener.boundingBox();
    const dialog = await openNewToken(page);
    const layer = () =>
      page.evaluate(() => {
        const box = document
          .elementFromPoint(innerWidth - 1, innerHeight / 2)
          ?.getBoundingClientRect();
        return box && [box.x, box.y, box.width, box.height];
      });
    await expect.poll(layer).toEqual([0, 0, 1280, 720]);
    const covered = page.getByRole("button", { includeHidden: true, name: "New token" });
    expect(await covered.boundingBox(), "New token behind the dialog").toEqual(place);
    await page.mouse.click(1278, 360);
    await expect(dialog).toHaveCount(0);
    expect(await page.evaluate(() => innerWidth - document.documentElement.clientWidth)).toBe(15);
  } finally {
    await browser.close();
  }
});
