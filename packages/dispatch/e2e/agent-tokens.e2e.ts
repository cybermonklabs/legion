/** @stack real token mint, attribution, privacy between two contexts, revoke */
import { mkdirSync, writeFileSync } from "node:fs";

import {
  type AgentToken,
  type CreateAgentTokenInput,
  type CreatedAgentToken,
  DISPATCH_READ_ONLY_TOKEN,
  DISPATCH_TOKEN_SCOPES,
  type DispatchTokenScope,
} from "@legion/contracts";

import * as scopeChoices from "../web/src/features/settings/dispatch-scope-choices";
import { inlineWarningText } from "../web/src/theme/classes";
import { baseUrl, createIssue, createProject, e2eAgentToken, getIssue, userHeaders } from "./api";
import { type CliRun, runDispatch } from "./dispatch-cli";
import { answerTo, keyedWrite } from "./keyed-writes";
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

/** Presses the section's New token and answers the dialog it opens. */
async function openNewToken(page: Page): Promise<Locator> {
  await page.getByRole("button", { name: "New token" }).click();
  const dialog = page.getByRole("dialog", { name: "New token" });
  await expect(dialog).toBeVisible();
  return dialog;
}

/** Writes `label` in the open New token dialog and presses Create token, with its boxes and its
 *  expiry as they stand. Answers the token the mint answered, after checking the page shows its
 *  value once. */
async function makeToken(page: Page, label: string): Promise<CreatedAgentToken> {
  const dialog = page.getByRole("dialog", { name: "New token" });
  await dialog.getByLabel("Label", { exact: true }).fill(label);
  const minted = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v1/me/agent-tokens"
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

    // The card tells the reader which directory a session reads its envoy.json from. Asserted
    // whole, so a variable the client no longer reads cannot be listed here unnoticed.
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
    await alicePage.getByRole("button", { name: "Revoke Architect" }).click();
    // The revoked token stands under the ended tokens, which the list shows closed.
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
  /** The New token dialog holds exactly `held`, and none of its boxes is disabled. */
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
  // A build before read-only tokens has no such box, so it fails here.
  await expect(readOnly, 'the dialog that makes a token has a "Read only" box').toBeVisible();
  await expectFormHolds(["person", "approve"]);

  // Ticking Read only clears Approve, and ticking Approve clears Read only. Neither box is
  // disabled for it: each press is taken, and the other box follows it.
  await readOnly.check();
  await expectFormHolds(["person", "read"]);
  await approve.check();
  await expectFormHolds(["person", "approve"]);

  // A token that only reads, for nobody: Read only ticked and Act as you cleared.
  await readOnly.check();
  await actAsYou.uncheck();
  await expectFormHolds(["read"]);
  const reader = (await makeToken(page, "Reader")).token;

  // A token that reads as its person. The dialog opens again at its start after the mint.
  await openNewToken(page);
  await expectFormHolds(["person", "approve"]);
  await readOnly.check();
  await expectFormHolds(["person", "read"]);
  const personalReader = (await makeToken(page, "Personal reader")).token;

  // Each token as Dispatch lists it after a reload, not as the mint's answer: its scopes as
  // labels on its row, and as words with no box in its Edit dialog.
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

  // Dispatch names each token read only, and refuses it a write.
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
  const path = "/api/v1/me/agent-tokens";
  const withCreation = ["person", "approve", "issue-create"];
  const withoutCreation = ["person", "approve"];
  /** The one token Dispatch lists for alice after a save: it is labelled `label`, holds `scopes`
   *  and keeps the minted expiry. Answers its id. */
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
  // A build before Create issues has no such box in the New token dialog, so it fails here.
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
  expect(minted.status(), "POST /api/v1/me/agent-tokens").toBe(201);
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

/** The `--priority` row of a command's help: the flag's own line and the lines of its
 *  description under it, up to the next flag. */
function priorityRow(help: string): string {
  const lines = help.split("\n");
  const start = lines.findIndex((line) => /^ {2}--priority\b/.test(line));
  expect(start, `the help has no --priority row:\n${help}`).toBeGreaterThan(-1);
  const next = lines.findIndex((line, index) => index > start && /^ {2}--/.test(line));
  return lines.slice(start, next === -1 ? undefined : next).join("\n");
}

// SLOW(>=2s): seven cold `bun` starts of the real `dispatch` command around minting and widening
// personal tokens in Settings.
test("Settings gives p0 only where its box is ticked, and the command sets P0 only under a token that holds it", async ({
  page,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  // Each credential writes an issue of its own, seeded at priority 2 as alice, so no earlier step
  // leaves a later step writing priority 0 onto an issue already at P0.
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
  // A build before p0 draws no Set P0 box in the New token dialog, so it fails here.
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

  // Whoami names p0 for "With P0" alone among the three credentials.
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

  // The command's help names p0 on the --priority row under each credential.
  for (const [label, token] of [
    ["With P0", withP0],
    ["Without P0", withoutP0],
    ["shared token", e2eAgentToken],
  ] as const) {
    const help = await runDispatch(["issue-update", "--help"], home, { token });
    expect(help.code, `issue-update --help under ${label}: ${help.stdout}${help.stderr}`).toBe(0);
    expect(priorityRow(help.stdout), `the --priority row under ${label}`).toMatch(/\bp0\b/);
  }

  // Both credentials without p0 are refused priority 0, and each issue keeps priority 2.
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

  // The token minted with Set P0 ticked sets priority 0.
  const allowed = await runDispatch(
    ["issue-update", "--issue", third.key, "--priority", "0"],
    home,
    { token: withP0 }
  );
  expect(allowed.code, `P0 under With P0: ${allowed.stdout}${allowed.stderr}`).toBe(0);
  expect((await getIssue(third.key)).priority).toBe(0);

  // Giving p0 to "Without P0" in its Edit dialog widens it in place, and the command then sets
  // priority 0.
  await page.getByRole("button", { exact: true, name: "Edit Without P0" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Without P0" });
  const rowSetP0 = edit.getByRole("checkbox", { exact: true, name: "Set P0 (Without P0)" });
  await expect(rowSetP0).toBeVisible();
  await expect(rowSetP0).not.toBeChecked();
  await rowSetP0.check();
  const patched = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      /^\/api\/v1\/me\/agent-tokens\/[^/]+$/.test(new URL(response.url()).pathname)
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

/** Every scope a personal token that writes can hold, in the contract's order: the contract's
 *  scopes less `read`, which no such token holds. */
const WRITABLE_SCOPES = DISPATCH_TOKEN_SCOPES.filter((scope) => scope !== "read");

/** The short label the token list draws for each of `WRITABLE_SCOPES`. Keyed by the contract's
 *  type, so a writable scope the contract adds fails the typecheck until it has its label here. */
const WRITABLE_SCOPE_LABELS: Readonly<Record<Exclude<DispatchTokenScope, "read">, string>> = {
  approve: "Approve",
  "issue-create": "Create issues",
  p0: "Set P0",
  person: "Act as you",
  settings: "Change settings",
};

/** Every choice of a scope that `dispatch-scope-choices.ts` exports, each with the description
 *  (`allows`) the dialogs that choose scopes draw under its box. */
const SCOPE_CHOICES = Object.values(scopeChoices).flatMap((each) =>
  typeof each === "object" && "allows" in each ? [each] : []
);

/** Mints a personal token for alice through the API, as a script would: `fields` are the mint's
 *  own, and a mint that names no scopes holds person and approve. */
async function mintAsAlice(fields: CreateAgentTokenInput): Promise<CreatedAgentToken> {
  const response = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
    body: JSON.stringify(fields),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  // Without the body's closing newline the message stays the one line above the matcher's, which
  // a negative control's verdict reads (scripts/e2e/docs/dispatch-spec-job.md).
  const body = (await response.clone().text()).trimEnd();
  expect(response.status, `the mint of ${fields.name}: ${body}`).toBe(201);
  return (await response.json()) as CreatedAgentToken;
}

/** Revokes alice's token `id` through the API. */
async function revokeAsAlice(id: string): Promise<void> {
  const response = await fetch(new URL(`/api/v1/me/agent-tokens/${id}`, baseUrl), {
    headers: await userHeaders("alice"),
    method: "DELETE",
  });
  expect(response.ok, `the revoke of ${id}: ${response.status}`).toBe(true);
}

/** Alice's tokens as Dispatch lists them now. */
async function aliceTokens(): Promise<AgentToken[]> {
  const response = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, "GET /api/v1/me/agent-tokens").toBe(200);
  return (await response.json()) as AgentToken[];
}

/** How many lines of text `element` draws: the heights at which the middles of its runs of text
 *  stand, two middles within 4 px of each other being one line. A run cut with an ellipsis is
 *  one line; a run that wraps is a line for each of its lines. */
function drawnLinesOf(element: Locator): Promise<number> {
  return element.evaluate((root) => {
    const middles: number[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      // Text no one sees - a head's screen-reader words, clipped to a pixel - draws no line.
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

/** The colour the page paints `className` in: the warning colour, for `inlineWarningText`. */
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

/** The table's row of the token labelled `name`: the row that holds the name's text, as any build
 *  of the table draws it. No name these rows read holds another's. */
function tokenRow(page: Page, name: string): Locator {
  return page
    .getByRole("table", { name: "Agent tokens" })
    .getByRole("row")
    .filter({ hasText: name });
}

/** The card of the token labelled `name`, below the width the table needs: the item whose name is
 *  that button. */
function tokenCard(page: Page, name: string): Locator {
  return page.locator("li").filter({ has: page.getByRole("button", { exact: true, name }) });
}

/** The token list in whichever form the page draws it: the table, or the live tokens' cards. */
function tokenList(page: Page): Locator {
  return page
    .getByRole("table", { exact: true, name: "Agent tokens" })
    .or(page.getByRole("list", { exact: true, name: "Agent tokens" }));
}

/** Waits two frames and a task: what a ResizeObserver reports in a frame, and the render its
 *  callback schedules, have run by then. */
async function framesPassed(page: Page): Promise<void> {
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve, 0)));
    return promise;
  });
}

/** Caps the Settings column at `width` px, which must be no wider than the window gives it:
 *  Settings fills the main column, which is 1,072 px in a 1440 px window, the width the approved
 *  desktop picture draws, and a cap past that width cannot widen it. Answers once the token section
 *  is that wide and the token list has drawn what it chose at that width. */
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

/** How the name of `token` stands in `within`, in a row or on a card: the element titled with the
 *  whole name and the prefix draws it. Answers how many lines it takes, whether its box cuts it
 *  (`whole`) and with an ellipsis, and the width its words take against its box's. */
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

/** The room the first line of `card` leaves its token's name, read off what the line draws, not
 *  off the name's own box: the line's width less what stands beside the name there, Edit and
 *  Revoke on a live card, with the gap before each, and less the name button's own sides. */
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

/** The tokens of the two expiry rows below, minted for alice: one that expires in 6 days and one
 *  in 8, one whose expiry is `shortLivedMs` ahead, one revoked, one with a name of 100 characters
 *  and one that holds every writable scope. Answers each by its name. */
async function mintExpiryNoticeTokens(shortLivedMs: number) {
  const now = Date.now();
  // The short-lived token first, so its time runs out while the others are made.
  const shortLived = await mintAsAlice({
    expires_at: new Date(now + shortLivedMs).toISOString(),
    name: "Short-lived token",
  });
  const sixDays = await mintAsAlice({
    expires_at: new Date(now + 6 * DAY_MS).toISOString(),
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
  return { everyScope, eightDays, hundred, longName, revoked, shortLived, sixDays };
}

/** Waits until the token `minted`'s expiry is past, by the clock of this process, which the
 *  server's shares. Reject a missing or invalid expiry before starting a wait that cannot end. */
async function expiryPassed(minted: AgentToken): Promise<void> {
  const expiry = Date.parse(minted.expires_at);
  expect(
    Number.isFinite(expiry),
    `the short-lived token's expires_at parses: ${String(minted.expires_at)}`
  ).toBe(true);
  await expect
    .poll(() => Date.now() > expiry + 1_000, {
      intervals: [100],
      message: "the short-lived token's expiry passed",
      timeout: Math.max(5_000, expiry + 10_000 - Date.now()),
    })
    .toBe(true);
}

// At 1440 px with the Settings column set to 896 px, each token is a card. Then a 1728 px window
// with the column set to 1,300 px gives the full writable-scope fixture its table: one line per
// token, the expiry within 7 days a warning with the days left, and ended tokens below the live
// ones.
// The Edit dialog changes a token's scopes, New token with 30 days gives a token that expires
// 30 days after its making, and the Inbox shows nothing of any token.
// SLOW(>=2s): the 30-second token must expire before the ended rows are read.
test("c-c-expiry-notice: at 1440 px each token is a card in an 896 px column and one line of the table in a wide-enough one, its expiry warns within 7 days, ended tokens stand below, Edit and New token work, and the Inbox shows no token", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(30_000);
  // A read with each of the 6-day and 8-day tokens, and a run of the dispatch command built from
  // this tree under each. What they answer is kept beside the run's other output before any of it
  // is checked, so a failing run keeps it too.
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
  // A read with each of the 6-day and 8-day tokens carries Dispatch-Token-Expires with its
  // expires_at.
  for (const { label, minted, read } of reads) {
    expect(read.status, `a read with ${label}`).toBe(200);
    // Each time is there before the two are compared: `Date.parse` makes a missing one NaN, and
    // NaN is NaN under `toBe`, so a header and an expires_at both missing would compare equal.
    const header = read.headers.get("Dispatch-Token-Expires");
    expect(header, `Dispatch-Token-Expires of ${label}`).not.toBeNull();
    const expires = Date.parse(header ?? "");
    expect(expires, `Dispatch-Token-Expires of ${label} parses: ${header}`).not.toBeNaN();
    expect(minted.expires_at, `the expires_at minted for ${label}`).toEqual(expect.any(String));
    expect(expires, `Dispatch-Token-Expires of ${label}`).toBe(Date.parse(minted.expires_at));
  }
  // The dispatch command built from this tree warns once, on standard error, under the 6-day
  // token, with the expiry that token's header names, and not at all under the 8-day token.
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
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await setSettingsColumn(page, 896);
  // The 896 px column draws cards; the 1,300 px column below, on the same page in a wider window,
  // reads the complete writable-scope set as a table.
  await expect(tokenCard(page, "Six days left")).toHaveCount(1);
  await expect(page.getByRole("table", { name: "Agent tokens" })).toHaveCount(0);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-1440-896.png") });
  const tableColumnWidth = 1300;
  await page.setViewportSize({ height: 900, width: 1728 });
  await setSettingsColumn(page, tableColumnWidth);
  const table = page.getByRole("table", { name: "Agent tokens" });
  await expect(tokenRow(page, "Six days left")).toBeVisible();

  /** Each of `names`' rows is one line of text, and none is taller than its 44 px line and its
   *  border; the head is one line too, so no column wraps; and the table fits its box, which
   *  does not scroll sideways. */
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

  // All of the every-scope token's labels stand on its line, with no description beside them.
  const labels = tokenRow(page, "Every scope").getByRole("list", {
    exact: true,
    name: "Scopes of Every scope",
  });
  await expect(labels.getByRole("listitem")).toHaveText(
    WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope])
  );
  const cell = await labels.locator("xpath=ancestor::td[1]").boundingBox();
  // The assertion above waited for every label, so this read holds every one.
  for (const label of await labels.getByRole("listitem").all()) {
    const each = await label.boundingBox();
    expect(
      each && cell && each.x + each.width <= cell.x + cell.width + 0.5,
      "a label inside its cell"
    ).toBe(true);
  }
  // No scope's description stands in the table: none of those the dialogs draw, read for each of
  // the contract's scopes.
  expect(
    DISPATCH_TOKEN_SCOPES.filter((scope) => !SCOPE_CHOICES.some(({ id }) => id === scope)),
    "the contract's scopes with no choice in dispatch-scope-choices.ts"
  ).toEqual([]);
  for (const { allows } of SCOPE_CHOICES) {
    await expect(table, `the table draws no scope's description: ${allows}`).not.toContainText(
      allows
    );
  }

  // The 6-day token's expiry is the warning, with the days left; the 8-day token's a plain date.
  const warning = await colourOf(page, inlineWarningText);
  const sixExpires = tokenRow(page, "Six days left").locator("time").last();
  await expect(sixExpires).toHaveText(/ · in 6 days$/);
  expect(await sixExpires.evaluate((time) => getComputedStyle(time).color)).toBe(warning);
  const eightExpires = tokenRow(page, "Eight days left").locator("time").last();
  const eightDate = await page.evaluate(
    (at) =>
      new Intl.DateTimeFormat(undefined, {
        day: "numeric",
        month: "short",
        year: "numeric",
      }).format(new Date(at)),
    tokens.eightDays.expires_at
  );
  await expect(eightExpires).toHaveText(eightDate);
  expect(await eightExpires.evaluate((time) => getComputedStyle(time).color)).not.toBe(warning);

  // Edit changes a token's scopes, and keeps its expiry.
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

  // New token with 30 days: Dispatch makes it to expire 30 days after its making.
  const newToken = await openNewToken(page);
  // The choice's radio is the label's own, drawn as the label: the reader presses the words.
  await newToken.getByText("30 days", { exact: true }).click();
  await expect(newToken.getByRole("radio", { name: "30 days" })).toBeChecked();
  const thirty = await makeToken(page, "Thirty days");
  const lived = Date.parse(thirty.expires_at) - Date.parse(thirty.created_at);
  expect(
    Math.abs(lived - 30 * DAY_MS),
    `expires_at ${thirty.expires_at} against created_at ${thirty.created_at}`
  ).toBeLessThan(60_000);

  // The Inbox shows nothing of any token.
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

  // The expired and the revoked tokens stand below the live ones, under a closed toggle.
  await expiryPassed(tokens.shortLived);
  // Pin the page 1 s past the short-lived token's expiry after the process clock has passed it,
  // keeping the time labels stable while the list measures its table.
  await page.clock.setFixedTime(Date.parse(tokens.shortLived.expires_at) + 1_000);
  await page.goto("/settings");
  await setSettingsColumn(page, tableColumnWidth);
  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope", "Thirty days"];
  await expect(tokenRow(page, "Thirty days")).toBeVisible();
  await expectOneLineEach(live);
  // Each column's drawn width and the table's, kept beside the run's other output with a picture
  // of the section: what the table takes in the 1,300 px Settings column.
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
  // The toggle's `aria-expanded` above is set in the render that draws the ended rows, so one
  // read holds every row of the table.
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
  await expect(tokenRow(page, "Short-lived token").locator("time").last()).toHaveText("Expired");
  await expect(
    tokenRow(page, "Revoked before the read").getByText("Revoked", { exact: true })
  ).toBeVisible();
  await expectOneLineEach(["Short-lived token", "Revoked before the read"]);
});

// At 390 px on the phone project: the page does not scroll sideways, and each token's card, live
// or ended, is at most three lines, its second line inside the card, and its third line cut
// nowhere, the longest a card can draw included. The every-scope card's labels do not fit their
// line even tight, so they wrap: that card is four lines, each label whole inside the card and the
// window. The short-lived token expires 30 seconds after its mint, and the row waits past that
// before it reads the cards.
// SLOW(>=2s): six tokens minted and a 30-second one waited out before the cards are read.
test("c-c-expiry-notice: at 390 px the page does not scroll sideways and each token's card is at most three lines, four where its scopes wrap @phone @phone-only", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(30_000);
  await expiryPassed(tokens.shortLived);
  await page.goto("/settings");
  const cards = page.getByRole("list", { name: "Agent tokens" });
  await expect(cards).toBeVisible();
  await assertPageFits(page);

  // A line whose overflow is hidden keeps the page from scrolling as a wrap does, and leaves its
  // last labels outside the card.
  const labels = await tokenCard(page, "Every scope").evaluate((card, name) => {
    const style = getComputedStyle(card);
    const box = card.getBoundingClientRect();
    const left = box.left + Number.parseFloat(style.paddingLeft);
    const right = box.right - Number.parseFloat(style.paddingRight);
    const list = card.querySelector(`ul[aria-label="Scopes of ${name}"]`);
    return [...(list?.children ?? [])].map((item) => {
      const label = item.firstElementChild as HTMLElement;
      const at = label.getBoundingClientRect();
      return {
        text: label.textContent ?? "",
        insideCard: at.left >= left - 0.5 && at.right <= right + 0.5,
        insideWindow: at.left >= 0 && at.right <= window.innerWidth,
        whole: label.scrollWidth <= label.clientWidth,
      };
    });
  }, "Every scope");
  expect(
    labels.map((label) => label.text),
    "the every-scope card's labels"
  ).toEqual(WRITABLE_SCOPES.map((scope) => WRITABLE_SCOPE_LABELS[scope]));
  for (const label of labels) {
    expect(label, `the label ${label.text}, whole, inside the card and the window`).toEqual({
      text: label.text,
      insideCard: true,
      insideWindow: true,
      whole: true,
    });
  }

  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope"];
  for (const name of live) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    const lines = await drawnLinesOf(card);
    if (name === "Every scope") expect(lines, "the lines of the every-scope card").toBe(4);
    else expect(lines, `the lines of ${name}'s card`).toBeLessThanOrEqual(3);
  }
  // The every-scope card's second line, its prefix and all its labels, is the widest: it stands
  // inside the card's padding, cut nowhere. The widths are kept beside the run's other output.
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
  // A card whose line holds its pills with their padding keeps it, as the approved pictures draw
  // them; only a card whose line they would run past, here the every-scope one, draws them
  // without it.
  for (const [name, padded] of [
    ["Six days left", true],
    ["Every scope", false],
  ] as const) {
    const pill = tokenCard(page, name)
      .getByRole("list", { exact: true, name: `Scopes of ${name}` })
      .getByRole("listitem")
      .first()
      .locator("span")
      .first();
    const side = await pill.evaluate((label) => getComputedStyle(label).paddingLeft);
    expect(side !== "0px", `${name}'s pills keep their side padding (${side})`).toBe(padded);
  }
  const warning = await colourOf(page, inlineWarningText);
  const sixDays = tokenCard(page, "Six days left").getByText("in 6d", { exact: true });
  expect(await sixDays.evaluate((time) => getComputedStyle(time).color)).toBe(warning);
  // A plain date, the 8-day token's expiry, is drawn in another colour: a warning colour that
  // fell back to the plain one would pass the line above.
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
  await assertPageFits(page);
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-390.png") });

  // The longest third line a card draws: a token made to the latest expiry a mint takes and used
  // at once, read on a page whose clock stands 6.5 days before that expiry, says it was made and
  // used 12 months ago and expires in 6 or 7 days. Every other token has ended by then, the
  // revoked one among them, whose card names "Revoked" in that place. Each card's third line
  // stands whole in the card; the lines and their widths are kept beside the run's other output.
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
  // The live card and an ended card are awaited above, and the toggle draws every ended card in
  // one render, so one read holds every card's third line.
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
          // The drawn words: a live card holds its days left in both forms and shows one.
          text: line.innerText,
        };
      })
    );
  writeFileSync(testInfo.outputPath("third-lines.json"), JSON.stringify(thirdLines, null, 2));
  expect(thirdLines, "the cards, live and ended").toHaveLength(7);
  expect(
    thirdLines.map(({ text }) => text),
    "the longest live card's third line, and the revoked card's"
  ).toEqual(
    expect.arrayContaining([
      expect.stringMatching(/^Created 12mo ago · Used 12mo ago · Expires in [67]d$/),
      "Created 12mo ago · Used never · Revoked",
    ])
  );
  for (const { client, scroll, text } of thirdLines) {
    expect(scroll, `the third line "${text}" cut nowhere`).toBeLessThanOrEqual(client);
  }
  await assertPageFits(page);
});

const NAME_103 =
  "The deploy pipeline of the infra cluster holds this token for its nightly runs, that report its status.";
const NAME_40 = "spare token for the nightly release jobs";

/** The seven tokens of the layout rows below, minted for alice: one named with 103 characters,
 *  one with 40, and five with short names, as the approved pictures draw them. Each holds the two
 *  scopes a mint that names none gets, is made now, is never used and expires in 90 days. */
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

// In a 1440 px window with the Settings column set to 896 px: the table of these seven
// tokens needs 949 px in the pod's font (DejaVu Sans, measured on the built page), so each token
// is a card of at most three lines. Each name stands on one line, whole where it fits - the
// 40-character and the 103-character names both do - and cut with an ellipsis only where it does
// not, and each card keeps Edit and Revoke on its first line.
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
    // The name's line holds Edit and Revoke: each stands at its middle, above the second line.
    const first = await card.getByRole("button", { exact: true, name: token.name }).boundingBox();
    // The card's second line is drawn in the same render as its name, which is awaited above.
    const second = await card.locator(":scope > div").nth(1).boundingBox();
    if (first === null || second === null) throw new Error(`${token.name}'s lines are not drawn`);
    for (const label of [`Edit ${token.name}`, `Revoke ${token.name}`]) {
      // A live card draws Edit and Revoke in the render that drew its name, so each has its box.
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

// The same seven tokens with the Settings column widened to 1,072 px in the test, the approved
// desktop picture's width: their table's 949 px fit, so each token is one line of the table, the
// 40-character name stands whole, the 103-character name is cut with an ellipsis and carries the
// whole name as its title, which a hover shows, and Edit and Revoke stand in view at the row's
// end.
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

  // The whole name is the cut name's title, which a hover shows.
  const row = tokenRow(page, NAME_103);
  const cutName = await nameDrawn(row, long);
  expect(
    { cut: !cutName.whole, ellipsis: cutName.ellipsis },
    "the 103-character name is cut with an ellipsis"
  ).toEqual({ cut: true, ellipsis: true });

  // The first token made is the list's last row, below the window's first screen: the reader
  // scrolls to it.
  await row.scrollIntoViewIfNeeded();
  // Native title tooltips need full-window capture, not a screenshot of page content.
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

// The same seven tokens in a 1440 px window with the Settings width main gives and none set by
// the test: the page draws the table of (2), each token one line of it, the 40-character name
// whole, and Edit and Revoke in view at each row's end.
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
  }
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("c-c-token-layout-2-main-width.png") });
});

// The Settings column at 1,072 px, as in (2), with tokens whose table is wider than that: three
// hold every writable scope, two of them named with 40 characters, a fourth expires in 6 days,
// and the page's clock stands 10 minutes after their making and their use, so Created and Last
// used read "10 minutes ago". Their table cannot hold all the scope labels and names at 1,072 px,
// so each token is a card, and each 40-character name stands whole on its card. A switch at a
// fixed width below that need, 1,060 px, draws the table here, whose Name column cuts both names,
// so the names' check fails.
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
  // The names first, wherever the page draws them, so the table a fixed switch draws fails here.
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
  // The ages the need was measured with, in a card's short words.
  await expect(tokenCard(page, "laptop").locator(":scope > p")).toHaveText(
    /^Created 10m ago · Used 10m ago · Expires /,
    { useInnerText: true }
  );
  await section.screenshot({ path: testInfo.outputPath("c-c-token-layout-2b.png") });
});

// At 390 px on the phone project, a touch device with no pointer hover: the card of the
// 103-character token keeps Edit and Revoke on its first line, each at least 44 px high and wide,
// and a tap on its name opens the Edit dialog, whose title holds all 103 characters, wrapped
// rather than cut.
test("c-c-token-layout (3): at 390 px with no hover the 103-character card keeps Edit and Revoke on its first line, and a tap on its name shows the whole name @phone @phone-only", async ({
  page,
}, testInfo) => {
  await mintSevenNames();
  await page.goto("/settings");
  // What the page reads of its device, kept beside the run's other output.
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
  // The card stands below the window's first screen; the reader scrolls to it.
  await card.scrollIntoViewIfNeeded();
  const nameButton = card.getByRole("button", { exact: true, name: NAME_103 });
  // The card awaited and scrolled into view above is drawn, so its name's button has its box.
  const first = await nameButton.boundingBox();
  // The card's second line is drawn in the same render as its name, read on the line above.
  const second = await card.locator(":scope > div").nth(1).boundingBox();
  if (first === null || second === null) throw new Error("the card's lines are not drawn");
  for (const label of [`Edit ${NAME_103}`, `Revoke ${NAME_103}`]) {
    const button = card.getByRole("button", { exact: true, name: label });
    await expect(button).toBeInViewport({ ratio: 1 });
    // The assertion above waited for the button wholly in view, so it has its box now.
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
  // The open dialog fits the window, so the window's width the title is read against below is
  // the device's own: a phone zoomed out to fit a wider page would widen it.
  await assertPageFits(page);
  const title = dialog.getByRole("heading", { name: `Edit ${NAME_103}` });
  await expect(title).toHaveText(`Edit ${NAME_103}`);
  // Every character of the title is drawn inside the window and the title's own box: nothing of
  // it is cut, at a side or by an ellipsis.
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

/** After Create token made `made`: the panel with its one-time value stands in the viewport,
 *  above the token list, whichever form the list takes, and the panel's first line holds the
 *  focus, which the panel draws as a 2 px ring round itself, as the after-create picture does. */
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
  // The value awaited in the viewport above stands inside the panel, so the panel has its box.
  const panelBox = await panel.boundingBox();
  // The list was drawn before the dialog opened and stays drawn, so it has its box as well.
  const listBox = await tokenList(page).boundingBox();
  if (panelBox === null || listBox === null) throw new Error("the panel or the list is not drawn");
  expect(panelBox.y + panelBox.height, "the panel above the token list").toBeLessThanOrEqual(
    listBox.y
  );
}

// At 1440 px with the 896 px column of (1) and the seven tokens: once Create token closes the New
// token dialog, the panel with the made token's one-time value stands in the viewport, above the
// token list, and its first line holds the focus.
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

// The same at 1440 px with the Settings width main gives and none set by the test, where the seven
// tokens are the table: the panel stands in the viewport above the table and holds the focus.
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

// The same seven-token setup at 390 px on the phone project, including both long names.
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

/** Starting at the made token panel's focused heading, copy with keys alone and authenticate
 *  with the clipboard's value. */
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

// Once Create token has closed the dialog, with the keyboard alone, one Tab from the panel's
// first line reaches Copy token and Enter presses it: the clipboard then holds the made token's
// value, and a read with that value answers 200.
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

// A card with the room writes the days left in full. The seven tokens of (1) and one more that
// expires in 6 days: at the 896 px column of (1) that token's card reads "Expires in 6 days", in
// the warning colour, and not the narrow "in 6d" that a 390 px card takes; a 90-day token's card
// draws its date in another colour.
test("c-c-token-layout (6): at an 896 px column a 6-day token's card writes its days left in full", async ({
  page,
}, testInfo) => {
  const laptop = (await mintSevenNames()).find((token) => token.name === "laptop");
  if (laptop === undefined) throw new Error("the 90-day token laptop is not made");
  await mintAsAlice({
    expires_at: new Date(Date.now() + 6 * DAY_MS).toISOString(),
    name: "Six days left",
  });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  await setSettingsColumn(page, 896);
  const card = tokenCard(page, "Six days left");
  await expect(card).toHaveCount(1);
  const facts = card.locator(":scope > p");
  await expect(facts).toHaveText(/ · Expires in 6 days$/, { useInnerText: true });
  const days = facts.getByText("in 6 days", { exact: true });
  await expect(days).toBeVisible();
  await expect(facts.getByText("in 6d", { exact: true })).toBeHidden();
  const warning = await colourOf(page, inlineWarningText);
  expect(await days.evaluate((words) => getComputedStyle(words).color)).toBe(warning);
  // A plain date, a 90-day token's expiry, is drawn in another colour: a warning colour that fell
  // back to the plain one would pass the line above.
  const plain = tokenCard(page, laptop.name).locator("time").last();
  await expect(plain).toHaveAttribute("datetime", laptop.expires_at);
  expect(
    await plain.evaluate((time) => getComputedStyle(time).color),
    "the 90-day card's plain date, in a colour other than the warning's"
  ).not.toBe(warning);
  await card.screenshot({ path: testInfo.outputPath("c-c-token-layout-6.png") });
});

/** The one-time value of the token the New token dialog just made, in its "Copy this token now"
 *  panel. */
function shownOnce(page: Page): Locator {
  return page
    .getByRole("status")
    .filter({ hasText: "Copy this token now." })
    .locator("code")
    .first();
}

// A made token's value is shown once, in the "Copy this token now" panel, so that panel must stand
// in view when the New token dialog closes: a person who sees no change but the new row leaves
// Settings without the token, and must revoke it and make another.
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

// The same seven-token setup on a phone, including the 40- and 103-character names.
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
