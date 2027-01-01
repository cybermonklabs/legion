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

import * as scopeChoices from "../web/src/features/settings/dispatch-scope-choices";
import { inlineWarningText } from "../web/src/theme/classes";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  getIssue,
  mintAgentToken,
  userHeaders,
} from "./api";
import { pressFaults } from "./design-audits";
import { type CliRun, runDispatch } from "./dispatch-cli";
import { dismissBanner, serveNextBuild, updateBanner } from "./foot-floats";
import { answerTo, keyedWrite } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser, signIn } from "./users";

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
  await page.getByRole("button", { name: "New token" }).click();
  const dialog = page.getByRole("dialog", { name: "New token" });
  await expect(dialog).toBeVisible();
  return dialog;
}

async function makeToken(page: Page, label: string): Promise<CreatedAgentToken> {
  const dialog = page.getByRole("dialog", { name: "New token" });
  await dialog.getByLabel("Label", { exact: true }).fill(label);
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
        "A session under a named omp profile, or with CLAUDE_CONFIG_DIR set, reads the " +
        "envoy.json in that directory instead; any other session reads the file " +
        "ENVOY_CONFIG_FILE names when it is set."
    );

    const created = await createAskWithToken(issue.key, token);
    expect(created.status).toBe(201);

    await alicePage.goto("/");
    await expect(alicePage.getByText("Architect (for alice)")).toBeVisible();

    await bobPage.goto("/settings");
    await expect(bobPage.getByRole("cell", { name: tokenPrefix })).toHaveCount(0);
    await expect(bobPage.getByText("No agent tokens yet.")).toBeVisible();

    alicePage.once("dialog", (dialog) => dialog.accept());
    await alicePage.goto("/settings");
    const answered = alicePage.waitForResponse(
      (response) =>
        response.request().method() === "DELETE" &&
        /^\/api\/v2\/tokens\/[^/]+$/.test(new URL(response.url()).pathname)
    );
    await alicePage.getByRole("button", { name: "Revoke Architect" }).click();
    expect((await answered).status(), "DELETE /api/v2/tokens/{id} of Architect").toBe(204);
    await alicePage.getByRole("button", { name: "Ended tokens (1)" }).click();
    await expect(
      alicePage
        .getByRole("row", { name: new RegExp(`Architect ${tokenPrefix}`) })
        .getByText("Revoked")
    ).toBeVisible();

    const revoked = await createAskWithToken(issue.key, token);
    expect(revoked.status).toBe(401);
    expect(await revoked.json()).toMatchObject({ code: "TOKEN_REVOKED" });
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("another person's sign-in from another tab leaves no token of the person before in Settings", async ({
  browser,
}) => {
  await mintAgentToken("Alice's helper", "alice");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/settings");
    const revoke = page.getByRole("button", { name: "Revoke Alice's helper" });
    await expect(revoke).toBeVisible();

    await signIn(context, "bob");
    const otherTab = await context.newPage();
    await otherTab.goto("/");
    await expect(page.getByText("Signed in as bob")).toBeVisible();
    await expect(page.getByText("No agent tokens yet.")).toBeVisible();
    await expect(revoke).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("read-only tokens made in Settings list their scopes, read whoami, and are refused a comment", async ({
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
    await expect(
      page.getByRole("list", { exact: true, name: `Scopes of ${label}` }).getByRole("listitem")
    ).toHaveText([...words]);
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
    await expect(
      page.getByRole("list", { exact: true, name: `Scopes of ${label}` }).getByRole("listitem")
    ).toHaveText(checked ? ["Act as you", "Approve", "Create issues"] : ["Act as you", "Approve"]);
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
  await expect(
    page.getByRole("list", { exact: true, name: "Scopes of Without P0" }).getByRole("listitem")
  ).toHaveText(["Act as you", "Approve", "Set P0"]);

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

function drawnLinesOf(element: Locator): Promise<number> {
  return element.evaluate((root) => {
    const middles: number[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const box = node.parentElement?.getBoundingClientRect();
      if ((node.textContent ?? "").trim() === "" || box === undefined || box.width <= 1) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        if (rect.width > 0 && rect.height > 0) middles.push(rect.top + rect.height / 2);
      }
    }
    middles.sort((a, b) => a - b);
    let lines = 0;
    let last = Number.NEGATIVE_INFINITY;
    for (const middle of middles) {
      if (middle - last > 4) {
        lines += 1;
        last = middle;
      }
    }
    return lines;
  });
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

async function expectPlainDate(
  time: Locator,
  at: string,
  parts: Intl.DateTimeFormatOptions,
  what: string
): Promise<void> {
  const page = time.page();
  const date = await page.evaluate(
    ({ at, parts }) => new Intl.DateTimeFormat(undefined, parts).format(new Date(at)),
    { at, parts }
  );
  await expect(time, what).toHaveAttribute("datetime", at);
  await expect(time, what).toHaveText(date);
  expect(
    await time.evaluate((drawn) => getComputedStyle(drawn).color),
    `${what}, in a colour other than the warning's`
  ).not.toBe(await colourOf(page, inlineWarningText));
}

function tokenRow(page: Page, name: string): Locator {
  return page
    .getByRole("table", { name: "Agent tokens" })
    .getByRole("row")
    .filter({ hasText: name });
}

function tokenCard(page: Page, name: string): Locator {
  return page.locator("li").filter({ has: page.getByRole("button", { exact: true, name }) });
}

function tokenList(page: Page): Locator {
  return page
    .getByRole("table", { exact: true, name: "Agent tokens" })
    .or(page.getByRole("list", { exact: true, name: "Agent tokens" }));
}

async function framesPassed(page: Page): Promise<void> {
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve, 0)));
    return promise;
  });
}

async function setSettingsColumn(page: Page, width: number): Promise<void> {
  const section = page.getByRole("region", { name: "Agent tokens" });
  await section.locator("xpath=../..").evaluate((column, px) => {
    (column as HTMLElement).style.maxWidth = `${px}px`;
  }, width);
  await expect
    .poll(async () => Math.round((await section.boundingBox())?.width ?? 0), {
      message: "the token section's width",
    })
    .toBe(width);
  await framesPassed(page);
}

async function nameDrawn(within: Locator, token: AgentToken) {
  const name = within.getByTitle(`${token.name} · dsp_${token.prefix}`, { exact: true });
  await expect(name).toHaveText(token.name);
  const drawn = await name.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return {
      box: element.clientWidth,
      ellipsis: getComputedStyle(element).textOverflow === "ellipsis",
      whole: element.scrollWidth <= element.clientWidth,
      words: range.getBoundingClientRect().width,
    };
  });
  return { ...drawn, lines: await drawnLinesOf(name) };
}

function nameRoom(card: Locator): Promise<number> {
  return card
    .locator(":scope > div")
    .first()
    .evaluate((line) => {
      const px = (value: string) => Number.parseFloat(value) || 0;
      const sides = (element: Element) => {
        const style = getComputedStyle(element);
        return (
          px(style.paddingLeft) +
          px(style.paddingRight) +
          px(style.borderLeftWidth) +
          px(style.borderRightWidth)
        );
      };
      const [name, ...beside] = line.children;
      const gap = px(getComputedStyle(line).columnGap);
      return (
        line.getBoundingClientRect().width -
        sides(line) -
        (name === undefined ? 0 : sides(name)) -
        beside.reduce((taken, each) => taken + gap + each.getBoundingClientRect().width, 0)
      );
    });
}

interface ScopeLabelDrawn {
  readonly text: string;
  readonly left: number;
  readonly right: number;
  readonly middle: number;
  readonly whole: boolean;
  readonly insideCard: boolean;
  readonly insideWindow: boolean;
}

function scopeLabelsDrawn(
  card: Locator,
  name: string
): Promise<{ readonly labels: ScopeLabelDrawn[]; readonly padding: string }> {
  return card.evaluate((root, subject) => {
    const style = getComputedStyle(root);
    const box = root.getBoundingClientRect();
    const left = box.left + Number.parseFloat(style.paddingLeft);
    const right = box.right - Number.parseFloat(style.paddingRight);
    const list = root.querySelector(`ul[aria-label="Scopes of ${subject}"]`);
    const drawn = [...(list?.children ?? [])].map((item) => item.firstElementChild as HTMLElement);
    if (drawn.length === 0) throw new Error(`the card of ${subject} draws no scope label`);
    return {
      labels: drawn.map((label) => {
        const at = label.getBoundingClientRect();
        return {
          text: label.textContent ?? "",
          left: at.left,
          right: at.right,
          middle: at.top + at.height / 2,
          whole: label.scrollWidth <= label.clientWidth,
          insideCard: at.left >= left - 0.5 && at.right <= right + 0.5,
          insideWindow: at.left >= 0 && at.right <= window.innerWidth,
        };
      }),
      padding: getComputedStyle(drawn[0]).paddingLeft,
    };
  }, name);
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

async function spaceBetweenActs(row: Locator, name: string): Promise<number> {
  const edit = await row.getByRole("button", { exact: true, name: `Edit ${name}` }).boundingBox();
  const revoke = await row
    .getByRole("button", { exact: true, name: `Revoke ${name}` })
    .boundingBox();
  if (edit === null || revoke === null) throw new Error(`${name}'s Edit or Revoke is not drawn`);
  return revoke.x - (edit.x + edit.width);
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
test("c-c-expiry-notice: at 1440 px each token is a card in an 896 px column and one line of the table in a wide-enough one, its expiry warns within 7 days, ended tokens stand below, Edit and New token work, and the Inbox shows no token", async ({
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
  await setSettingsColumn(page, 896);
  await expect(tokenCard(page, "Six days left")).toHaveCount(1);
  await expect(tokenCard(page, "Short-lived token")).toBeVisible();
  await expect(page.getByRole("table", { name: "Agent tokens" })).toHaveCount(0);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-1440-896.png") });
  const tableColumnWidth = 1300;
  await page.setViewportSize({ height: 900, width: 1728 });
  await setSettingsColumn(page, tableColumnWidth);
  const table = page.getByRole("table", { name: "Agent tokens" });
  await expect(tokenRow(page, "Six days left")).toBeVisible();
  await expect(tokenRow(page, "Short-lived token")).toBeVisible();

  const expectOneLineEach = async (names: readonly string[]) => {
    expect(await drawnLinesOf(table.getByRole("row").first()), "the head's lines").toBe(1);
    for (const name of names) {
      const row = tokenRow(page, name);
      expect(await drawnLinesOf(row), `the lines of ${name}'s row`).toBe(1);
      const box = await row.boundingBox();
      expect(box?.height, `the height of ${name}'s row`).toBeLessThanOrEqual(45);
    }
    expect(
      await table.locator("xpath=..").evaluate((box) => box.scrollWidth <= box.clientWidth),
      "the table fits its box"
    ).toBe(true);
  };
  await expectOneLineEach(["Six days left", "Eight days left", tokens.hundred, "Every scope"]);

  const labels = tokenRow(page, "Every scope").getByRole("list", {
    exact: true,
    name: "Scopes of Every scope",
  });
  await expect(labels.getByRole("listitem")).toHaveText(
    WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope])
  );
  const cell = await labels.locator("xpath=ancestor::td[1]").boundingBox();
  for (const label of await labels.getByRole("listitem").all()) {
    const each = await label.boundingBox();
    expect(
      each && cell && each.x + each.width <= cell.x + cell.width + 0.5,
      "a label inside its cell"
    ).toBe(true);
  }
  expect(
    DISPATCH_TOKEN_SCOPES.filter((scope) => !SCOPE_CHOICES.some(({ id }) => id === scope)),
    "the contract's scopes with no choice in dispatch-scope-choices.ts"
  ).toEqual([]);
  for (const { allows } of SCOPE_CHOICES) {
    await expect(table, `the table draws no scope's description: ${allows}`).not.toContainText(
      allows
    );
  }

  const warning = await colourOf(page, inlineWarningText);
  const sixExpires = tokenRow(page, "Six days left").locator("time").last();
  await expect(sixExpires).toHaveText(/ · in 6 days$/);
  expect(await sixExpires.evaluate((time) => getComputedStyle(time).color)).toBe(warning);
  const eightExpires = tokenRow(page, "Eight days left").locator("time").last();
  await expectPlainDate(
    eightExpires,
    tokens.eightDays.expires_at,
    { day: "numeric", month: "short", year: "numeric" },
    "the expiry of a token with eight days left"
  );

  await page.getByRole("button", { exact: true, name: "Edit Eight days left" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Eight days left" });
  await edit
    .getByRole("checkbox", { name: "Approve and control credentials (Eight days left)" })
    .uncheck();
  await edit.getByRole("button", { name: "Save" }).click();
  await expect(edit).toHaveCount(0);
  await expect(
    page.getByRole("list", { exact: true, name: "Scopes of Eight days left" }).getByRole("listitem")
  ).toHaveText(["Act as you"]);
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
  await setSettingsColumn(page, tableColumnWidth);
  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope", "Thirty days"];
  await expect(tokenRow(page, "Thirty days")).toBeVisible();
  await expectOneLineEach(live);
  const widths = await table.evaluate((drawn) => ({
    columns: [...drawn.querySelectorAll("thead th")].map((head) => ({
      head: head.textContent,
      width: Math.round(head.getBoundingClientRect().width * 10) / 10,
    })),
    rowHeight: drawn.querySelector("tbody tr")?.getBoundingClientRect().height,
    headHeight: drawn.querySelector("thead tr")?.getBoundingClientRect().height,
    table: drawn.getBoundingClientRect().width,
  }));
  const settingsWidth = await page
    .getByRole("region", { name: "Agent tokens" })
    .evaluate((section) => section.getBoundingClientRect().width);
  writeFileSync(
    testInfo.outputPath("column-widths.json"),
    JSON.stringify({ ...widths, settings: settingsWidth, viewport: page.viewportSize() }, null, 2)
  );
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-wide-table.png") });
  const ended = page.getByRole("button", { name: "Ended tokens (2)" });
  await expect(ended).toHaveAttribute("aria-expanded", "false");
  await expect(tokenRow(page, "Short-lived token")).toHaveCount(0);
  await expect(tokenRow(page, "Revoked before the read")).toHaveCount(0);
  await ended.click();
  await expect(ended).toHaveAttribute("aria-expanded", "true");
  const names = await table
    .getByRole("row")
    .evaluateAll((rows) =>
      rows.map(
        (row) =>
          row.querySelector("[title]")?.getAttribute("title")?.split(" · dsp_")[0] ?? "(toggle)"
      )
    );
  const toggleAt = names.indexOf("(toggle)", 1);
  expect(new Set(names.slice(1, toggleAt)), "the live rows, above the toggle").toEqual(
    new Set(live)
  );
  expect(new Set(names.slice(toggleAt + 1)), "the ended rows, below it").toEqual(
    new Set(["Short-lived token", "Revoked before the read"])
  );
  const expiredRow = tokenRow(page, "Short-lived token");
  await expect(
    expiredRow.getByText(`dsp_${tokens.shortLived.prefix}`, { exact: true })
  ).toBeVisible();
  await expect(expiredRow.locator("time").last()).toHaveText("Expired");
  await expect(
    tokenRow(page, "Revoked before the read").getByRole("cell").last(),
    "the day of the owner's own revoke, with no name"
  ).toHaveText(/^Revoked \S+ \S+ \d{4}$/);
  await expectOneLineEach(["Short-lived token", "Revoked before the read"]);
});

// SLOW(>=2s): six tokens are minted and the short-lived one expires before the cards are read.
test("c-c-expiry-notice: at 390 px the page does not scroll sideways and each token's card is at most three lines, four where its scopes wrap @phone @phone-only", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(page, "expired");
  await expiryPassed(tokens.shortLived);
  await page.clock.setFixedTime(tokens.noticeTime);
  await page.goto("/settings");
  const cards = page.getByRole("list", { name: "Agent tokens" });
  await expect(cards).toBeVisible();
  await assertPageFits(page);
  await page.evaluate(async () => {
    await document.fonts.ready;
  });
  await framesPassed(page);
  const fittingFacts = await tokenCard(page, "Six days left")
    .locator(":scope > p")
    .evaluate((line) => {
      const words = document.createRange();
      words.selectNodeContents(line);
      return {
        fits: words.getBoundingClientRect().width <= line.clientWidth,
        letterSpacing: getComputedStyle(line).letterSpacing,
      };
    });
  expect(fittingFacts, "a fitting facts line keeps normal letter spacing").toEqual({
    fits: true,
    letterSpacing: "normal",
  });

  const { labels } = await scopeLabelsDrawn(tokenCard(page, "Every scope"), "Every scope");
  expect(
    labels.map((label) => label.text),
    "the every-scope card's labels"
  ).toEqual(WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope]));
  for (const { insideCard, insideWindow, text, whole } of labels) {
    expect(
      { insideCard, insideWindow, whole },
      `the label ${text}, whole, inside the card and the window`
    ).toEqual({ insideCard: true, insideWindow: true, whole: true });
  }

  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope"];
  for (const name of live) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    const lines = await drawnLinesOf(card);
    if (name === "Every scope") expect(lines, "the lines of the every-scope card").toBe(4);
    else expect(lines, `the lines of ${name}'s card`).toBeLessThanOrEqual(3);
  }
  const widths = await tokenCard(page, "Every scope").evaluate((card) => {
    const line = card.children[1] as HTMLElement;
    const style = getComputedStyle(card);
    const inside =
      card.getBoundingClientRect().width -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight);
    const drawn = [...line.children].reduce(
      (right, child) => Math.max(right, child.getBoundingClientRect().right),
      line.getBoundingClientRect().left
    );
    return {
      card: card.getBoundingClientRect().width,
      cardInside: inside,
      line: line.getBoundingClientRect().width,
      lineContent: drawn - line.getBoundingClientRect().left,
      lineScroll: line.scrollWidth,
    };
  });
  writeFileSync(testInfo.outputPath("card-widths.json"), JSON.stringify(widths, null, 2));
  expect(widths.lineContent, "the second line's content inside the card").toBeLessThanOrEqual(
    widths.cardInside + 0.5
  );
  expect(widths.lineScroll, "the second line cut nowhere").toBeLessThanOrEqual(
    Math.ceil(widths.line)
  );
  for (const [name, padded] of [
    ["Six days left", true],
    ["Every scope", false],
  ] as const) {
    const { padding } = await scopeLabelsDrawn(tokenCard(page, name), name);
    expect(padding !== "0px", `${name}'s pills keep their side padding (${padding})`).toBe(padded);
  }
  const warning = await colourOf(page, inlineWarningText);
  const sixDays = tokenCard(page, "Six days left").getByText("in 6 days", {
    exact: true,
  });
  expect(await sixDays.evaluate((time) => getComputedStyle(time).color)).toBe(warning);
  const eightDays = tokenCard(page, "Eight days left").locator("time").last();
  await expect(eightDays).toHaveAttribute("datetime", tokens.eightDays.expires_at);
  expect(
    await eightDays.evaluate((time) => getComputedStyle(time).color),
    "the 8-day card's plain date, in a colour other than the warning's"
  ).not.toBe(warning);

  await page.getByRole("button", { name: "Ended tokens (2)" }).click();
  for (const name of ["Short-lived token", "Revoked before the read"]) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    expect(await drawnLinesOf(card), `the lines of ${name}'s card`).toBeLessThanOrEqual(3);
  }
  const expiredCard = tokenCard(page, "Short-lived token");
  await expect(
    expiredCard.getByText(`dsp_${tokens.shortLived.prefix}`, { exact: true })
  ).toBeVisible();
  await expect(expiredCard.getByText("Expired", { exact: true })).toBeVisible();
  await assertPageFits(page);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-390.png") });

  const year = await mintAsAlice({
    expires_at: new Date(Date.now() + 366 * DAY_MS - 60_000).toISOString(),
    name: "A year's token",
  });
  expect((await whoamiWithToken(year.token)).status, "a read with A year's token").toBe(200);
  await page.clock.setFixedTime(Date.parse(year.expires_at) - 6.5 * DAY_MS);
  await page.reload();
  await expect(tokenCard(page, "A year's token")).toHaveCount(1);
  await page.getByRole("button", { name: "Ended tokens (6)" }).click();
  await expect(tokenCard(page, "Revoked before the read")).toHaveCount(1);
  const thirdLines = await page
    .locator("li")
    .filter({ has: page.locator(":scope > p") })
    .evaluateAll((items) =>
      items.map((item) => {
        const line = item.lastElementChild as HTMLElement;
        return {
          card: item.getBoundingClientRect().width,
          client: line.clientWidth,
          scroll: line.scrollWidth,
          text: line.innerText,
        };
      })
    );
  writeFileSync(testInfo.outputPath("third-lines.json"), JSON.stringify(thirdLines, null, 2));
  expect(thirdLines, "the cards, live and ended").toHaveLength(7);
  expect(
    thirdLines.map(({ text }) => text),
    "the third lines of the live card with 6 days left and of the revoked card"
  ).toEqual(
    expect.arrayContaining([
      expect.stringMatching(/^Created 12mo ago · Used 12mo ago · Expires in [67]d$/),
      expect.stringMatching(/^Created 12mo ago · Used never · Revoked \S+ \S+$/),
    ])
  );
  for (const { client, scroll, text } of thirdLines) {
    expect(scroll, `the third line "${text}" cut nowhere`).toBeLessThanOrEqual(client);
  }
  await assertPageFits(page);

  const longest = {
    created_at: "2026-06-10T12:00:00Z",
    expires_at: "2027-05-30T12:00:00Z",
    last_used_at: "2026-06-12T12:00:00Z",
  };
  const revokedAt = "2027-05-01T12:00:00Z";
  const dated = /^Created 11mo ago · Used 11mo ago · Expires (May 30|30 May)$/;
  const ownRevoke = "Revoked before the read";
  const longestCards = [
    { fields: longest, lines: 3, name: "A year's token", third: dated, token: year },
    {
      fields: { ...longest, revoked_at: revokedAt },
      name: ownRevoke,
      lines: 3,
      third: /^Created 11mo ago · Used 11mo ago · Revoked (May 1|1 May)$/,
      token: tokens.revoked,
    },
    {
      fields: { ...longest, revoked_at: revokedAt, revoked_by: "admin@example.com" },
      lines: 4,
      name: "Short-lived token",
      third: /^Created 11mo ago · Used 11mo ago · Revoked (May 1|1 May) by admin@example\.com$/,
      token: tokens.shortLived,
    },
  ];
  await listTokensWith(
    page,
    new Map(longestCards.map(({ fields, token }) => [token.id, fields] as const))
  );
  await page.clock.setFixedTime(Date.parse("2027-05-10T12:00:00Z"));
  await page.reload();
  await page.getByRole("button", { name: /^Ended tokens \(\d+\)$/ }).click();
  await expect(tokenCard(page, ownRevoke).getByTitle(/ by you$/)).toHaveCount(1);
  await framesPassed(page);
  for (const { lines, name, third } of longestCards) {
    const card = tokenCard(page, name);
    expect(await card.count(), `the cards of ${name}`).toBe(1);
    const facts = await card.evaluate((item) => {
      const line = item.lastElementChild as HTMLElement;
      return { client: line.clientWidth, scroll: line.scrollWidth, text: line.innerText };
    });
    expect(facts.text, `the longest third line of ${name}`).toMatch(third);
    expect(
      facts.scroll,
      `the longest third line of ${name}, "${facts.text}", cut nowhere`
    ).toBeLessThanOrEqual(facts.client);
    expect(await drawnLinesOf(card), `the lines of ${name}'s card`).toBeLessThanOrEqual(lines);
  }
  await assertPageFits(page);

  const at = await page.evaluate((when) => new Date(when).toLocaleString(), revokedAt);
  await tokenCard(page, ownRevoke).getByRole("button", { exact: true, name: ownRevoke }).tap();
  const dialog = page.getByRole("dialog", { exact: true, name: ownRevoke });
  await expect(dialog).toBeVisible();
  expect(
    await dialog.evaluate((form) => form.querySelector("p")?.textContent),
    "the owner's own revoke, with its full time, in the dialog"
  ).toBe(`dsp_${tokens.revoked.prefix} · revoked ${at} by you`);
  expect(await wholeWords(dialog), "the dialog's words stand whole in its width").toBe(true);
  await assertPageFits(page);
});

const NAME_103 =
  "The deploy pipeline of the infra cluster holds this token for its nightly runs, that report its status.";
const NAME_40 = "spare token for the nightly release jobs";

async function mintSevenNames(): Promise<CreatedAgentToken[]> {
  expect(NAME_103).toHaveLength(103);
  expect(NAME_40).toHaveLength(40);
  const minted: CreatedAgentToken[] = [];
  for (const name of [
    NAME_103,
    NAME_40,
    "release script on the build farm",
    "nightly cost reader",
    "laptop",
    "ci-runner deploy bot",
    "old build farm pod",
  ]) {
    minted.push(await mintAsAlice({ name }));
  }
  return minted;
}

test("c-c-token-layout (1): at 1440 px in an 896 px column each token is a card of at most three lines, each name on one line and whole where it fits, with Edit and Revoke on its first line", async ({
  page,
}, testInfo) => {
  const minted = await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  const section = page.getByRole("region", { name: "Agent tokens" });
  await setSettingsColumn(page, 896);
  await expect(section.getByRole("list", { exact: true, name: "Agent tokens" })).toBeVisible();
  await expect(section.getByRole("table", { name: "Agent tokens" })).toHaveCount(0);
  for (const token of minted) {
    const card = tokenCard(page, token.name);
    await expect(card).toHaveCount(1);
    expect(await drawnLinesOf(card), `the lines of ${token.name}'s card`).toBeLessThanOrEqual(3);
    const name = await nameDrawn(card, token);
    expect(name.lines, `the lines of ${token.name}'s name`).toBe(1);
    const room = await nameRoom(card);
    const fits = name.words <= room + 0.5;
    expect(
      { cut: !name.whole && name.ellipsis, whole: name.whole },
      `${token.name}, drawn ${name.words.toFixed(1)} px wide with ${room.toFixed(1)} px of room on its line, stands whole where it fits and is cut with an ellipsis only where it does not`
    ).toEqual({ cut: !fits, whole: fits });
    const first = await card.getByRole("button", { exact: true, name: token.name }).boundingBox();
    const second = await card.locator(":scope > div").nth(1).boundingBox();
    if (first === null || second === null) throw new Error(`${token.name}'s lines are not drawn`);
    for (const label of [`Edit ${token.name}`, `Revoke ${token.name}`]) {
      const at = await card.getByRole("button", { exact: true, name: label }).boundingBox();
      if (at === null) throw new Error(`${label} is not drawn`);
      expect(
        Math.abs(at.y + at.height / 2 - (first.y + first.height / 2)),
        `${label} on the name's line`
      ).toBeLessThanOrEqual(2);
      expect(at.y + at.height, `${label} above the card's second line`).toBeLessThanOrEqual(
        second.y + 0.5
      );
    }
  }
  for (const token of minted.slice(0, 2)) {
    const name = await nameDrawn(tokenCard(page, token.name), token);
    expect(
      { fits: name.words <= name.box + 0.5, whole: name.whole },
      `the ${token.name.length}-character name stands whole`
    ).toEqual({ fits: true, whole: true });
  }
  await section.screenshot({ path: testInfo.outputPath("c-c-token-layout-1.png") });
});

test("in a 1,024 px window with a mouse alone a token's card keeps its space above its name and above its second line", async ({
  page,
}) => {
  const minted = await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto("/settings");
  await setSettingsColumn(page, 700);
  await expect(tokenCard(page, minted[0].name)).toHaveCount(1);
  expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(false);
  for (const token of minted) {
    const card = tokenCard(page, token.name);
    const outer = await card.boundingBox();
    const first = await card.locator(":scope > div").first().boundingBox();
    const second = await card.locator(":scope > div").nth(1).boundingBox();
    if (outer === null || first === null || second === null) {
      throw new Error(`${token.name}'s card is not drawn`);
    }
    expect(first.y - outer.y, `the space above ${token.name}'s name`).toBeCloseTo(12, 0);
    expect(
      second.y - (first.y + first.height),
      `the space above ${token.name}'s second line`
    ).toBeCloseTo(8, 0);
  }
});

test("c-c-token-layout (2): in a 1,072 px Settings column each token is one line of the table, the 40-character name whole and the 103-character one cut and titled whole, with Edit and Revoke in view at the row's end", async ({
  page,
}, testInfo) => {
  const minted = await mintSevenNames();
  const [long, forty] = minted;
  if (long === undefined || forty === undefined) throw new Error("the two long names are not made");
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await setSettingsColumn(page, 896);
  await expect(tokenCard(page, NAME_40)).toHaveCount(1);
  await setSettingsColumn(page, 1072);
  const table = page.getByRole("table", { name: "Agent tokens" });
  await expect(table).toBeVisible();
  for (const token of minted) {
    expect(await drawnLinesOf(tokenRow(page, token.name)), `the lines of ${token.name}'s row`).toBe(
      1
    );
  }
  const wholeName = await nameDrawn(tokenRow(page, NAME_40), forty);
  expect(
    { fits: wholeName.words <= wholeName.box + 0.5, whole: wholeName.whole },
    "the 40-character name stands whole"
  ).toEqual({ fits: true, whole: true });

  const row = tokenRow(page, NAME_103);
  const cutName = await nameDrawn(row, long);
  expect(
    { cut: !cutName.whole, ellipsis: cutName.ellipsis },
    "the 103-character name is cut with an ellipsis"
  ).toEqual({ cut: true, ellipsis: true });

  await row.scrollIntoViewIfNeeded();
  await row.getByTitle(`${NAME_103} · dsp_${long.prefix}`, { exact: true }).hover();
  const shell = table.locator("xpath=..");
  const box = await shell.boundingBox();
  const rowBox = await row.boundingBox();
  for (const label of [`Edit ${NAME_103}`, `Revoke ${NAME_103}`]) {
    const button = row.getByRole("button", { exact: true, name: label });
    await expect(button).toBeInViewport({ ratio: 1 });
    const at = await button.boundingBox();
    expect(
      at && box && at.x >= box.x && at.x + at.width <= box.x + box.width,
      `${label.split(" ")[0]} inside the table's box`
    ).toBe(true);
    expect(
      at && rowBox && rowBox.x + rowBox.width - (at.x + at.width),
      `${label.split(" ")[0]} at the row's end`
    ).toBeLessThanOrEqual(label.startsWith("Revoke") ? 24 : 96);
  }
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("c-c-token-layout-2.png") });
});

test("c-c-token-layout (2): at 1440 px with no width set by the test each token is one line of the table, the 40-character name whole, with Edit and Revoke in view at each row's end", async ({
  page,
}, testInfo) => {
  const minted = await mintSevenNames();
  const forty = minted[1];
  if (forty === undefined) throw new Error("the 40-character name is not made");
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(page.getByRole("table", { name: "Agent tokens" })).toBeVisible();
  await framesPassed(page);
  const wholeName = await nameDrawn(tokenRow(page, NAME_40), forty);
  expect(
    { fits: wholeName.words <= wholeName.box + 0.5, whole: wholeName.whole },
    "the 40-character name stands whole"
  ).toEqual({ fits: true, whole: true });
  for (const token of minted) {
    const row = tokenRow(page, token.name);
    expect(await drawnLinesOf(row), `the lines of ${token.name}'s row`).toBe(1);
    await row.scrollIntoViewIfNeeded();
    const rowBox = await row.boundingBox();
    for (const label of [`Edit ${token.name}`, `Revoke ${token.name}`]) {
      const button = row.getByRole("button", { exact: true, name: label });
      await expect(button).toBeInViewport({ ratio: 1 });
      const at = await button.boundingBox();
      expect(
        at && rowBox && rowBox.x + rowBox.width - (at.x + at.width),
        `${label} at the row's end`
      ).toBeLessThanOrEqual(label.startsWith("Revoke") ? 24 : 96);
    }
    expect(
      await spaceBetweenActs(row, token.name),
      `the space between Edit and Revoke of ${token.name} with a mouse alone`
    ).toBeCloseTo(8, 0);
  }
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("c-c-token-layout-2-main-width.png") });
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): eight tokens are minted and one revoked before the table is read.
  test("at 1440 px each row of the token table holds 44 px targets of Edit and Revoke that meet neither each other, the rows beside them nor Ended tokens", async ({
    page,
  }) => {
    const minted = await mintSevenNames();
    const ended = await mintAsAlice({ name: "Revoked before the read" });
    await revokeAsAlice(ended.id);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/settings");
    const coarse = await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches);
    expect(coarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const table = page.getByRole("table", { name: "Agent tokens" });
    await expect(table.getByRole("button", { name: "Ended tokens (1)" })).toBeVisible();
    const buttons = table.getByRole("button");
    await expect(buttons).toHaveCount(2 * minted.length + 1);
    await framesPassed(page);

    for (const target of await buttons.all()) {
      const what = (await target.getAttribute("aria-label")) ?? "Ended tokens";
      expect(await pressFaults(target, "[data-token-list] button"), what).toEqual([]);
    }
    for (const { name } of minted) {
      expect(
        await spaceBetweenActs(tokenRow(page, name), name),
        `the space between Edit and Revoke of ${name} with a touch screen`
      ).toBeCloseTo(16, 0);
    }
  });
});

test("a wider typeface that arrives after the token table is drawn turns the table to cards in the same 1,072 px column", async ({
  page,
}) => {
  await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(tokenList(page)).toBeVisible();
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  await setSettingsColumn(page, 1072);
  const table = page.getByRole("table", { exact: true, name: "Agent tokens" });
  await expect(table).toBeVisible();
  await page.evaluate(() => {
    const inter = performance
      .getEntriesByType("resource")
      .find(({ name }) => /InterVariable[^/]*\.woff2/.test(name));
    if (inter === undefined) throw new Error("the page asked for no Inter");
    const wider = document.createElement("style");
    wider.textContent = `@font-face {
      font-family: "Dispatch Inter";
      font-weight: 400 700;
      size-adjust: 130%;
      src: url("${inter.name}") format("woff2");
    }`;
    document.head.append(wider);
  });
  await expect(tokenCard(page, NAME_40)).toHaveCount(1);
  await expect(table).toHaveCount(0);
  const section = await page.getByRole("region", { name: "Agent tokens" }).boundingBox();
  expect(Math.round(section?.width ?? 0), "the column's width").toBe(1072);
});

for (const [from, to] of [
  [1072, 600],
  [600, 1072],
] as const) {
  const form = (width: number) => (width === 1072 ? "table" : "list");
  test(`Escape in a token's dialog opened from the ${form(from)}, once the column behind it is ${to} px wide and draws the ${form(to)}, puts the focus on the same token's Edit`, async ({
    page,
  }) => {
    for (const name of ["first token", "edited token", "last token"]) await mintAsAlice({ name });
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/settings");
    await expect(tokenList(page)).toBeVisible();
    await setSettingsColumn(page, from);
    const drawn = (width: number) =>
      page.getByRole(form(width), {
        exact: true,
        includeHidden: true,
        name: "Agent tokens",
      });
    await expect(drawn(from)).toHaveCount(1);
    await expect(drawn(to)).toHaveCount(0);
    await page.getByRole("button", { exact: true, name: "Edit edited token" }).click();
    const dialog = page.getByRole("dialog", { name: "Edit edited token" });
    await expect(dialog).toBeVisible();
    await page
      .locator("section[aria-labelledby=agent-tokens-heading]")
      .locator("xpath=../..")
      .evaluate((column, px) => {
        (column as HTMLElement).style.maxWidth = `${px}px`;
      }, to);
    await expect(drawn(to)).toHaveCount(1);
    await expect(drawn(from)).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(
      page.getByRole("button", { exact: true, name: "Edit edited token" })
    ).toBeFocused();
  });
}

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

test("c-c-token-layout (2b): in a 1,072 px Settings column that cannot hold these tokens' table, each token is a card and each 40-character name stands whole", async ({
  page,
}, testInfo) => {
  const now = Date.now();
  const forties = [NAME_40, "spare token for the nightly release run2"];
  for (const name of forties) expect(name).toHaveLength(40);
  const minted: CreatedAgentToken[] = [];
  for (const name of [...forties, "ci-runner deploy bot"]) {
    minted.push(await mintAsAlice({ name, scopes: [...WRITABLE_SCOPES] }));
  }
  minted.push(
    await mintAsAlice({ expires_at: new Date(now + 6 * DAY_MS).toISOString(), name: "laptop" })
  );
  for (const name of [NAME_103, "nightly cost reader", "old build farm pod"]) {
    minted.push(await mintAsAlice({ name }));
  }
  for (const token of minted) {
    expect((await whoamiWithToken(token.token)).status, `a read with ${token.name}`).toBe(200);
  }
  await page.clock.setFixedTime(now + 10 * 60_000 + 5_000);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(tokenList(page)).toBeVisible();
  await setSettingsColumn(page, 1072);
  const section = page.getByRole("region", { name: "Agent tokens" });
  for (const token of minted.filter((each) => forties.includes(each.name))) {
    const name = await nameDrawn(section, token);
    expect(name.lines, `the lines of ${token.name}`).toBe(1);
    expect(
      { fits: name.words <= name.box + 0.5, whole: name.whole },
      `the 40-character name ${token.name} stands whole`
    ).toEqual({ fits: true, whole: true });
  }
  await expect(section.getByRole("table", { name: "Agent tokens" })).toHaveCount(0);
  for (const token of minted) await expect(tokenCard(page, token.name)).toHaveCount(1);
  await expect(tokenCard(page, "laptop").locator(":scope > p")).toHaveText(
    /^Created 10m ago · Used 10m ago · Expires /,
    { useInnerText: true }
  );
  await section.screenshot({ path: testInfo.outputPath("c-c-token-layout-2b.png") });
});

test("c-c-token-layout (3): at 390 px with no hover the 103-character card keeps Edit and Revoke on its first line, and a tap on its name shows the whole name @phone @phone-only", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.goto("/settings");
  const device = await page.evaluate(() => ({
    hoverNone: matchMedia("(hover: none)").matches,
    maxTouchPoints: navigator.maxTouchPoints,
    pointerCoarse: matchMedia("(pointer: coarse)").matches,
    width: window.innerWidth,
  }));
  writeFileSync(testInfo.outputPath("device.json"), JSON.stringify(device, null, 2));
  expect(device.hoverNone && device.maxTouchPoints > 0, "a touch device with no hover").toBe(true);

  const card = tokenCard(page, NAME_103);
  await expect(card).toHaveCount(1);
  await card.scrollIntoViewIfNeeded();
  const nameButton = card.getByRole("button", { exact: true, name: NAME_103 });
  const first = await nameButton.boundingBox();
  const second = await card.locator(":scope > div").nth(1).boundingBox();
  if (first === null || second === null) throw new Error("the card's lines are not drawn");
  for (const label of [`Edit ${NAME_103}`, `Revoke ${NAME_103}`]) {
    const button = card.getByRole("button", { exact: true, name: label });
    await expect(button).toBeInViewport({ ratio: 1 });
    const at = await button.boundingBox();
    if (at === null) throw new Error(`${label} is not drawn`);
    const what = label.split(" ")[0];
    expect(at.width, `${what}'s width`).toBeGreaterThanOrEqual(44);
    expect(at.height, `${what}'s height`).toBeGreaterThanOrEqual(44);
    expect(
      Math.abs(at.y + at.height / 2 - (first.y + first.height / 2)),
      `${what} on the name's line`
    ).toBeLessThanOrEqual(2);
    expect(at.y + at.height, `${what} above the card's second line`).toBeLessThanOrEqual(
      second.y + 0.5
    );
  }
  await assertPageFits(page);

  await nameButton.tap();
  const dialog = page.getByRole("dialog", { name: `Edit ${NAME_103}` });
  await expect(dialog).toBeVisible();
  await assertPageFits(page);
  const title = dialog.getByRole("heading", { name: `Edit ${NAME_103}` });
  await expect(title).toHaveText(`Edit ${NAME_103}`);
  expect(
    await title.evaluate((heading) => {
      const range = document.createRange();
      range.selectNodeContents(heading);
      const box = heading.getBoundingClientRect();
      const rects = [...range.getClientRects()];
      return {
        cut: heading.scrollWidth > heading.clientWidth,
        inside: rects.every(
          (rect) =>
            rect.left >= Math.max(0, box.left) - 0.5 &&
            rect.right <= Math.min(window.innerWidth, box.right) + 0.5
        ),
        lines: new Set(rects.map((rect) => Math.round(rect.top))).size > 1,
      };
    }),
    "the dialog's title holds the whole name"
  ).toEqual({ cut: false, inside: true, lines: true });
  await dialog.screenshot({ path: testInfo.outputPath("c-c-token-layout-3-390.png") });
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

function wholeWords(element: Locator): Promise<boolean> {
  return element.evaluate((drawn) => drawn.scrollWidth <= drawn.clientWidth);
}

function revokedCard(card: Locator) {
  return card.evaluate((item) => {
    const measured = (drawn: Element | null | undefined) => {
      if (!(drawn instanceof HTMLElement)) throw new Error("the card draws no such line");
      return { text: drawn.innerText, whole: drawn.scrollWidth <= drawn.clientWidth };
    };
    const first = item.firstElementChild;
    return {
      facts: measured(item.lastElementChild),
      mark: (first?.lastElementChild as HTMLElement | null)?.innerText,
      name: measured(first?.querySelector("button span")),
    };
  });
}

test("a token that another person revoked is one line of a table the column holds, and a card of three lines in a narrower column, each with the day and that person's login whole", async ({
  page,
}, testInfo) => {
  const by = "admin@example.com";
  const revoked = await mintAsAlice({
    expires_at: new Date(Date.now() + 6 * DAY_MS).toISOString(),
    name: NAME_40,
  });
  await revokeAsAlice(revoked.id);
  await mintAsAlice({ name: "laptop" });
  await listTokensWith(page, new Map([[revoked.id, { revoked_by: by }]]));
  const listed = (await aliceTokens()).find(({ id }) => id === revoked.id);
  if (listed === undefined) throw new Error("the revoked token is not listed");
  await page.setViewportSize({ height: 900, width: 1728 });
  await page.goto("/settings");
  await expect(tokenList(page)).toBeVisible();
  await setSettingsColumn(page, 1300);
  await page.getByRole("button", { name: "Ended tokens (1)" }).click();

  const row = tokenRow(page, NAME_40);
  const cells = row.getByRole("cell");
  await expect(cells.last()).toHaveText(/^Revoked .+ by admin@example\.com$/);
  expect(
    await cells.evaluateAll((drawn) =>
      drawn.map((cell) => cell.querySelector("time")?.dateTime ?? cell.textContent)
    ),
    "the row's cells"
  ).toEqual([
    NAME_40,
    `dsp_${listed.prefix}`,
    "Act as youApprove",
    listed.created_at,
    "Never",
    listed.expires_at,
    listed.revoked_at,
  ]);
  await expectPlainDate(
    row.locator("time").nth(1),
    listed.expires_at,
    { day: "numeric", month: "short", year: "numeric" },
    "the expiry on the revoked token's row, six days before it"
  );
  expect(await drawnLinesOf(row), "the lines of the revoked token's row").toBe(1);
  expect((await nameDrawn(row, revoked)).whole, "the 40-character name stands whole").toBe(true);
  expect(
    await wholeWords(page.getByRole("table", { name: "Agent tokens" }).locator("xpath=..")),
    "the table fits its box"
  ).toBe(true);
  const section = page.getByRole("region", { name: "Agent tokens" });
  await section.screenshot({ path: testInfo.outputPath("revoked-by-another-table.png") });

  const card = tokenCard(page, NAME_40);
  await page.setViewportSize({ height: 900, width: 1440 });
  await expect(card).toHaveCount(1);
  for (const width of [1440, 896]) {
    if (width === 896) await setSettingsColumn(page, width);
    else await framesPassed(page);
    expect(await drawnLinesOf(card), `the lines of the card at ${width} px`).toBe(3);
    const { facts, mark, name } = await revokedCard(card);
    expect(
      { facts: facts.whole, name: name.whole },
      `the card's words at ${width} px, each whole`
    ).toEqual({ facts: true, name: true });
    expect(mark, "beside the name").toBe("Revoked");
    expect(facts.text).toMatch(/^Created .+ · Used never · Revoked \S+ \S+ by admin@example\.com$/);
    await assertPageFits(page);
    await section.screenshot({ path: testInfo.outputPath(`revoked-by-another-${width}.png`) });
  }
});

test("at 390 px the card of a revoked token keeps its name whole beside Revoked and says below when it was revoked, with the whole login of another person who did it, and a tap on its name shows the time of the revoke @phone @phone-only", async ({
  page,
}, testInfo) => {
  const cards = [
    { by: "admin@example.com", name: "nightly release jobs" },
    {
      by: "the.whole.platform.operations.and.release.team@subsidiary.example.com",
      name: "reader",
    },
    { by: undefined, name: "old laptop" },
  ];
  const expires = Date.now() + 366 * DAY_MS - 60_000;
  const revokers = new Map<string, Partial<AgentToken>>();
  for (const { by, name } of cards) {
    const { id, token } = await mintAsAlice({ expires_at: new Date(expires).toISOString(), name });
    expect((await whoamiWithToken(token)).status, `a read with ${name}`).toBe(200);
    await revokeAsAlice(id);
    if (by !== undefined) revokers.set(id, { revoked_by: by });
  }
  await listTokensWith(page, revokers);
  const listed = await aliceTokens();
  await page.clock.setFixedTime(expires - 6.5 * DAY_MS);
  await page.goto("/settings");
  await page.getByRole("button", { name: `Ended tokens (${cards.length})` }).click();
  await expect(
    page.getByRole("list", { exact: true, name: "Ended tokens" }).locator(":scope > li")
  ).toHaveCount(cards.length);
  await framesPassed(page);
  for (const { by, name: label } of cards) {
    const card = tokenCard(page, label);
    expect(await card.count(), `the cards of ${label}`).toBe(1);
    const { facts, mark, name } = await revokedCard(card);
    expect(name.whole, `the name ${label} stands whole`).toBe(true);
    expect(mark, `beside the name ${label}`).toBe("Revoked");
    expect(
      facts.text.replace(/Revoked \S+ \S+/, "Revoked on a day"),
      `the last line of ${label}`
    ).toBe(
      `Created 12mo ago · Used 12mo ago · Revoked on a day${by === undefined ? "" : ` by ${by}`}`
    );
    expect(facts.whole, `"${facts.text}" cut nowhere`).toBe(true);
  }
  await assertPageFits(page);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("revoked-by-another-390.png") });

  for (const [index, { by, name }] of cards.entries()) {
    const token = listed.find((each) => each.name === name);
    if (!token?.revoked_at) throw new Error(`${name} is not listed as revoked`);
    const at = await page.evaluate((when) => new Date(when).toLocaleString(), token.revoked_at);
    await tokenCard(page, name).getByRole("button", { exact: true, name }).tap();
    const dialog = page.getByRole("dialog", { exact: true, name });
    await expect(dialog).toBeVisible();
    expect(
      await dialog.evaluate((form) => form.querySelector("p")?.textContent),
      `the first line of ${name}'s dialog`
    ).toBe(`dsp_${token.prefix} · revoked ${at} by ${by ?? "you"}`);
    expect(
      await wholeWords(dialog),
      `${by ?? "you"} stands whole in the width of ${name}'s dialog`
    ).toBe(true);
    await assertPageFits(page);
    await dialog.screenshot({
      path: testInfo.outputPath(`revoked-by-another-dialog-${index + 1}.png`),
    });
    await dialog.getByRole("button", { name: "Close" }).click();
    await expect(dialog).toHaveCount(0);
  }
});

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
          await dialog.getByLabel("Label", { exact: true }).focus();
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
  { hasTouch: true, height: 844, width: 390 },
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
      const label = dialog.getByLabel("Label", { exact: true });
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
    await dialog.getByLabel("Label", { exact: true }).fill("dated");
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

test("a form changed after its creation was refused offers no Retry and is sent as it shows, and a press on Creating token… with a cleared Label asks for nothing", async ({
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
  const label = dialog.getByLabel("Label", { exact: true });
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
  await expect(retry, "Retry over a cleared Label").toHaveCount(0);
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
      await dialog.getByLabel("Label", { exact: true }).fill("dated");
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
    await dialog.getByLabel("Label", { exact: true }).fill(label);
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

test("at 390 px the scope labels a card draws without their padding keep the gap between them and stand on one line where they fit, wrap where they do not, and the card stays three lines, four where they wrap @phone @phone-only", async ({
  page,
}, testInfo) => {
  const cards = {
    "Two scopes": undefined,
    "Tight scopes": ["person", "approve", "p0", "issue-create"],
    "Four scopes": WRITABLE_SCOPES.slice(0, 4),
    "Every scope": [...WRITABLE_SCOPES],
  } as const;
  for (const [name, scopes] of Object.entries(cards)) {
    await mintAsAlice(scopes === undefined ? { name } : { name, scopes: [...scopes] });
  }
  await page.goto("/settings");
  await expect(page.getByRole("list", { name: "Agent tokens" })).toBeVisible();
  await assertPageFits(page);
  const drawn: Record<string, LabelsDrawn & { lines: number }> = {};
  for (const name of Object.keys(cards)) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    drawn[name] = { ...(await labelsDrawn(card, name)), lines: await drawnLinesOf(card) };
  }
  writeFileSync(testInfo.outputPath("label-gaps.json"), JSON.stringify(drawn, null, 2));

  const wide = drawn["Two scopes"];
  expect(wide.padding, "Two scopes's labels keep their side padding").not.toBe("0px");
  expect(wide.gaps, "Two scopes's labels on one line").toHaveLength(1);
  const gap = wide.gaps[0].px;
  expect(gap, "the gap between labels drawn with their padding").toBeGreaterThan(0);
  for (const [name, labelLines, lines] of [
    ["Tight scopes", 1, 3],
    ["Four scopes", 2, 4],
    ["Every scope", 2, 4],
  ] as const) {
    const tight = drawn[name];
    expect(tight.padding, `${name}'s labels drawn without their padding`).toBe("0px");
    expect(tight.texts, `${name}'s labels`).toEqual(
      cards[name].map((scope) => WRITABLE_SCOPE_LABELS[scope])
    );
    expect(tight.gaps.length, `${name}'s labels that share a line`).toBeGreaterThan(0);
    for (const between of tight.gaps) {
      expect(
        between.px,
        `the gap between ${between.labels} in ${name}'s card`
      ).toBeGreaterThanOrEqual(gap - 0.5);
    }
    expect(tight.outside, `${name}'s labels outside its card`).toEqual([]);
    expect(tight.labelLines, `${name}'s label lines`).toBe(labelLines);
    expect(tight.lines, `the lines of ${name}'s card`).toBe(lines);
  }
  await assertPageFits(page);
});

interface LabelsDrawn {
  readonly texts: string[];
  readonly padding: string;
  readonly gaps: { labels: string; px: number }[];
  readonly labelLines: number;
  readonly outside: string[];
}

async function labelsDrawn(card: Locator, name: string): Promise<LabelsDrawn> {
  const { labels, padding } = await scopeLabelsDrawn(card, name);
  return {
    texts: labels.map((label) => label.text),
    padding,
    gaps: labels.slice(1).flatMap((label, index) => {
      const before = labels[index];
      return Math.abs(label.middle - before.middle) < 1
        ? [{ labels: `${before.text} and ${label.text}`, px: label.left - before.right }]
        : [];
    }),
    labelLines: new Set(labels.map((label) => Math.round(label.middle))).size,
    outside: labels.filter((label) => !label.insideCard).map((label) => label.text),
  };
}

test("c-c-token-layout (4): at 1440 px with the 896 px column of (1), once Create token closes the dialog, the one-time value stands in the viewport above the token list and its panel holds the focus", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await setSettingsColumn(page, 896);
  await expect(tokenList(page)).toBeVisible();
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expectShownFirst(page, made);
  await page.screenshot({ path: testInfo.outputPath("c-c-token-layout-4-1440.png") });
});

test("c-c-token-layout (4): at 1440 px with no width set by the test, once Create token closes the dialog, the one-time value stands in the viewport above the token list and its panel holds the focus", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await expect(page.getByRole("table", { name: "Agent tokens" })).toBeVisible();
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
  await expect(tokenList(page)).toBeVisible();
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
  await expect(tokenList(page)).toBeVisible();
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
  await expect(tokenList(page)).toBeVisible();
  await openNewToken(page);
  const made = await makeToken(page, "Copied by keys");
  await expectShownFirst(page, made);
  const panel = await copyShownTokenByKeys(page, made);
  await panel.screenshot({ path: testInfo.outputPath("c-c-token-layout-5-390.png") });
});

test("c-c-token-layout (6): at an 896 px column a 6-day token's card writes its days left in full", async ({
  page,
}, testInfo) => {
  const laptop = (await mintSevenNames()).find((token) => token.name === "laptop");
  if (laptop === undefined) throw new Error("the 90-day token laptop is not made");
  const { displayTime, expiry } = await page.evaluate(() => {
    const date = new Date();
    const displayTime = date.setHours(12, 0, 0, 0);
    date.setDate(date.getDate() + 6);
    // Keep fewer than six 24-hour periods left, even when the clocks go back.
    date.setHours(10, 0, 0, 0);
    return { displayTime, expiry: date.toISOString() };
  });
  await mintAsAlice({
    expires_at: expiry,
    name: "Six days left",
  });
  await page.clock.setSystemTime(displayTime);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await setSettingsColumn(page, 896);
  const card = tokenCard(page, "Six days left");
  await expect(card).toHaveCount(1);
  const facts = card.locator(":scope > p");
  await expect(facts).toHaveText(/ · Expires in 6 days$/, { useInnerText: true });
  const days = facts.getByText("in 6 days", { exact: true });
  await expect(days).toBeVisible();
  const warning = await colourOf(page, inlineWarningText);
  expect(await days.evaluate((words) => getComputedStyle(words).color)).toBe(warning);
  const plain = tokenCard(page, laptop.name).locator("time").last();
  await expect(plain).toHaveAttribute("datetime", laptop.expires_at);
  expect(
    await plain.evaluate((time) => getComputedStyle(time).color),
    "the 90-day card's plain date, in a colour other than the warning's"
  ).not.toBe(warning);
  await card.screenshot({ path: testInfo.outputPath("c-c-token-layout-6.png") });
});

test("at 390 px a token's card writes its days left in full where its own line holds them, else in the narrow words, and chooses again when its line changes @phone @phone-only", async ({
  page,
}, testInfo) => {
  const expires_at = new Date(Date.now() + 6 * DAY_MS).toISOString();
  const yearAgo = new Date(Date.now() - 359 * DAY_MS).toISOString();
  const long = { created_at: yearAgo, last_used_at: yearAgo };
  const first = await mintAsAlice({ expires_at, name: "First six days" });
  const second = await mintAsAlice({ expires_at, name: "Second six days" });
  const third = await mintAsAlice({ expires_at, name: "Third six days" });
  await mintAsAlice({ name: "Spare" });
  const fields = new Map<string, Partial<AgentToken>>([
    [second.id, long],
    [third.id, { created_at: new Date(Date.now() - 92 * DAY_MS).toISOString() }],
  ]);
  await listTokensWith(page, fields);
  await page.goto("/settings");
  await expect(tokenList(page)).toBeVisible();
  await page.evaluate(async () => {
    await document.fonts.ready;
  });
  await framesPassed(page);
  const warning = await colourOf(page, inlineWarningText);
  const window = page.viewportSize();
  const drawn: object[] = [];
  const expectDays = async (name: string, line: string, days: "in 6 days" | "in 6d") => {
    const facts = tokenCard(page, name).locator(":scope > p");
    await expect(facts).toHaveText(`${line} · Expires ${days}`, { useInnerText: true });
    const read = await facts.evaluate((shown) => {
      const days = [...shown.querySelectorAll("time")].at(-1) as HTMLElement;
      const copy = shown.cloneNode(true) as HTMLElement;
      copy.style.letterSpacing = "normal";
      ([...copy.querySelectorAll("time")].at(-1) as HTMLElement).textContent = "in 6 days";
      shown.after(copy);
      const words = document.createRange();
      words.selectNodeContents(copy);
      const inFull = words.getBoundingClientRect().width;
      copy.remove();
      return {
        colour: getComputedStyle(days).color,
        cut: shown.scrollWidth > shown.clientWidth,
        inFull,
        room: shown.getBoundingClientRect().width,
      };
    });
    drawn.push({ days, line, name, ...read });
    writeFileSync(testInfo.outputPath("days-left-390.json"), JSON.stringify(drawn, null, 2));
    expect(
      read.inFull <= read.room,
      `${name}'s line needs ${read.inFull} px in full and has ${read.room} px`
    ).toBe(days === "in 6 days");
    expect(read.cut, `${name}'s line is cut`).toBe(false);
    expect(read.colour, `the colour of ${name}'s days left`).toBe(warning);
  };
  const shortLine = "Created just now · Used never";
  const longLine = "Created 12mo ago · Used 12mo ago";
  await expectDays("First six days", shortLine, "in 6 days");
  await expectDays("Second six days", longLine, "in 6d");
  await expectDays("Third six days", "Created 3mo ago · Used never", "in 6 days");
  await assertPageFits(page);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("days-left-390.png") });

  fields.clear();
  fields.set(first.id, long);
  page.once("dialog", (dialog) => dialog.accept());
  await page.getByRole("button", { name: "Revoke Spare" }).click();
  await expectDays("First six days", longLine, "in 6d");
  await expectDays("Second six days", shortLine, "in 6 days");
  expect(page.viewportSize(), "the window kept its size").toEqual(window);
  await assertPageFits(page);
});

test("the last line of a card with a plain expiry date stands uncut in tighter letters where it needs more room than it has, and in normal letters where it fits @phone @phone-only", async ({
  page,
}, testInfo) => {
  const yearAgo = new Date(Date.now() - 359 * DAY_MS).toISOString();
  const token = await mintAsAlice({ name: "Plain date" });
  await listTokensWith(page, new Map([[token.id, { created_at: yearAgo, last_used_at: yearAgo }]]));
  await page.goto("/settings");
  await expect(tokenList(page)).toBeVisible();
  await page.evaluate(async () => {
    await document.fonts.ready;
  });
  await framesPassed(page);
  const facts = tokenCard(page, "Plain date").locator(":scope > p");
  await expect(facts).toHaveText(
    /^Created 12mo ago · Used 12mo ago · Expires [A-Z][a-z]{2} \d{1,2}$/,
    { useInnerText: true }
  );
  const drawn: object[] = [];
  const read = async (where: string) => {
    const line = await facts.evaluate((shown) => {
      const copy = shown.cloneNode(true) as HTMLElement;
      copy.style.letterSpacing = "normal";
      shown.after(copy);
      const words = document.createRange();
      words.selectNodeContents(copy);
      const needs = words.getBoundingClientRect().width;
      copy.remove();
      return {
        cut: shown.scrollWidth > shown.clientWidth,
        needs,
        normal: getComputedStyle(shown).letterSpacing === "normal",
        room: shown.getBoundingClientRect().width,
      };
    });
    drawn.push({ where, ...line });
    writeFileSync(testInfo.outputPath("plain-date-line.json"), JSON.stringify(drawn, null, 2));
    return line;
  };
  const first = await read("at 390 px");
  expect(first.cut, "the line at 390 px is cut").toBe(false);
  expect(first.normal, "the line at 390 px has normal letters where it fits").toBe(
    first.needs <= first.room
  );
  const list = tokenList(page);
  const besideLine =
    (await list.evaluate((node) => node.getBoundingClientRect().width)) - first.room;
  for (const spare of [-8, 2, -8]) {
    const where = `with ${spare} px to spare`;
    await list.evaluate(
      (node, width) => {
        node.style.width = `${width}px`;
      },
      first.needs + spare + besideLine
    );
    await framesPassed(page);
    const line = await read(where);
    expect(line.room - line.needs, `the room ${where}`).toBeCloseTo(spare, 0);
    expect(line.normal, `normal letters ${where}`).toBe(spare > 0);
    expect(line.cut, `the line is cut ${where}`).toBe(false);
  }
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
  await expect(tokenCard(page, NAME_40)).toHaveCount(1);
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
  await expect(dialog.getByLabel("Label", { exact: true })).toBeFocused();
  await expect(opener).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "Agent tokens" })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(opener).toBeFocused();
  await expect(page.getByRole("heading", { name: "Agent tokens" })).toHaveCount(1);
});

test("with New token open, Dismiss on the update notice leaves the dialog open with the focus, and Tab goes to its Label", async ({
  page,
}) => {
  await serveNextBuild(page);
  await page.goto("/settings");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(updateBanner(page)).toBeVisible();

  const dialog = await openNewToken(page);
  const label = dialog.getByLabel("Label", { exact: true });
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
