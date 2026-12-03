import { mkdirSync, writeFileSync } from "node:fs";

import {
  type AgentToken,
  type CreateAgentTokenInput,
  type CreatedAgentToken,
  DISPATCH_READ_ONLY_TOKEN,
} from "@legion/contracts";

import { inlineWarningText } from "../web/src/theme/classes";
import { baseUrl, createIssue, createProject, e2eAgentToken, getIssue, userHeaders } from "./api";
import { runDispatch } from "./dispatch-cli";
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

// This row carries no `@pr` tag: the pull-request lane's real-stack share is at its cap
// (`realStackBudget`, e2e/__tests__/pull-request-lane.test.ts), and the read-only token row below
// took its place there, since it drives the same Settings section. The full lane runs this one.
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

// @pr: Settings and read-only tokens: the New token dialog makes tokens that only read, the list and their Edit dialogs say what they may do, and Dispatch answers each as a token that only reads.
test("read-only tokens made in Settings list their scopes, read whoami, and are refused a comment @pr", async ({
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

/** The `--priority` row of a command's help: the flag's own line and the lines of its
 *  description under it, up to the next flag. */
function priorityRow(help: string): string {
  const lines = help.split("\n");
  const start = lines.findIndex((line) => /^ {2}--priority\b/.test(line));
  expect(start, `the help has no --priority row:\n${help}`).toBeGreaterThan(-1);
  const next = lines.findIndex((line, index) => index > start && /^ {2}--/.test(line));
  return lines.slice(start, next === -1 ? undefined : next).join("\n");
}

// This row carries no `@pr` tag: the pull-request lane's real-stack share is at its cap
// (`realStackBudget`, e2e/__tests__/pull-request-lane.test.ts), so the full lane runs it.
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

/** Mints a personal token for alice through the API, as a script would: `fields` are the mint's
 *  own, and a mint that names no scopes holds every scope but p0. */
async function mintAsAlice(fields: CreateAgentTokenInput): Promise<CreatedAgentToken> {
  const response = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
    body: JSON.stringify(fields),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the mint of ${fields.name}: ${await response.clone().text()}`).toBe(201);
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
function linesOf(element: Locator): Promise<number> {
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

/** The tokens c-c-expiry-notice names, minted for alice: one that expires in 6 days and one in 8,
 *  one whose expiry is `shortLivedMs` ahead, one revoked, one with a name of 100 characters and
 *  one that holds every scope. Answers each by its name. */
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
  const everyScope = await mintAsAlice({
    name: "Every scope",
    scopes: ["person", "approve", "p0"],
  });
  return { everyScope, eightDays, hundred, longName, revoked, shortLived, sixDays };
}

/** Waits until the token `minted`'s expiry is past, by the clock of this process, which the
 *  server's shares: the short-lived token of c-c-expiry-notice is past it when the page reads it. */
async function expiryPassed(minted: AgentToken): Promise<void> {
  const expiry = Date.parse(minted.expires_at);
  await expect
    .poll(() => Date.now() > expiry + 1_000, {
      intervals: [100],
      message: "the short-lived token's expiry passed",
      timeout: Math.max(5_000, expiry + 10_000 - Date.now()),
    })
    .toBe(true);
}

// c-c-expiry-notice (Verification v8), at 1440 px: Settings' token table is one line per token,
// the expiry within 7 days is a warning with the days left, ended tokens stand below the live
// ones, the Edit dialog changes a token's scopes, New token with 30 days gives a token that
// expires 30 days after its making, and the Inbox shows nothing of any token. At the base the
// table draws each token's scope boxes and their descriptions in its row, many lines tall, so the
// count of the first token row's lines fails.
// SLOW(>=2s): the 30-second token of the check's run must expire before the ended rows are read.
test("c-c-expiry-notice: at 1440 px each token is one line, its expiry warns within 7 days, ended tokens stand below, Edit and New token work, and the Inbox shows no token", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(30_000);
  // A read with each of the 6-day and 8-day tokens carries Dispatch-Token-Expires with its
  // expires_at.
  for (const [label, minted] of [
    ["Six days left", tokens.sixDays],
    ["Eight days left", tokens.eightDays],
  ] as const) {
    const read = await whoamiWithToken(minted.token);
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
  // token, and not at all under the 8-day token.
  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });
  const warningLine =
    /^dispatch: warning: this personal token expires at .+; ask its owner for a new token \(Dispatch, Settings, Agent tokens\) before then\.$/;
  for (const [label, minted, warnings] of [
    ["Six days left", tokens.sixDays, 1],
    ["Eight days left", tokens.eightDays, 0],
  ] as const) {
    const run = await runDispatch(["api", "--path", "/api/v1/whoami"], home, {
      token: minted.token,
    });
    expect(run.code, `dispatch api under ${label}: ${run.stdout}${run.stderr}`).toBe(0);
    expect(
      run.stderr.split("\n").filter((line) => warningLine.test(line)),
      `the warnings on standard error under ${label}: ${run.stderr}`
    ).toHaveLength(warnings);
  }
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");
  const table = page.getByRole("table", { name: "Agent tokens" });
  await expect(tokenRow(page, "Six days left")).toBeVisible();

  /** Each of `names`' rows is one line of text, and none is taller than its 44 px line and its
   *  border; the head is one line too, so no column wraps; and the table fits its box, which
   *  does not scroll sideways. */
  const expectOneLineEach = async (names: readonly string[]) => {
    expect(await linesOf(table.getByRole("row").first()), "the head's lines").toBe(1);
    for (const name of names) {
      const row = tokenRow(page, name);
      expect(await linesOf(row), `the lines of ${name}'s row`).toBe(1);
      const box = await row.boundingBox();
      expect(box?.height, `the height of ${name}'s row`).toBeLessThanOrEqual(45);
    }
    expect(
      await table.locator("xpath=..").evaluate((box) => box.scrollWidth <= box.clientWidth),
      "the table fits its box"
    ).toBe(true);
  };
  await expectOneLineEach(["Six days left", "Eight days left", tokens.hundred, "Every scope"]);

  // The every-scope token's three labels stand on its line, with no description beside them.
  const labels = tokenRow(page, "Every scope").getByRole("list", {
    exact: true,
    name: "Scopes of Every scope",
  });
  await expect(labels.getByRole("listitem")).toHaveText(["Act as you", "Approve", "Set P0"]);
  const cell = await labels.locator("xpath=ancestor::td[1]").boundingBox();
  // The assertion above waited for all three labels, so this read holds every one.
  for (const label of await labels.getByRole("listitem").all()) {
    const each = await label.boundingBox();
    expect(
      each && cell && each.x + each.width <= cell.x + cell.width + 0.5,
      "a label inside its cell"
    ).toBe(true);
  }
  await expect(table).not.toContainText("Reads and writes as you");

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
  await page.goto("/settings");
  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope", "Thirty days"];
  await expect(tokenRow(page, "Thirty days")).toBeVisible();
  await expectOneLineEach(live);
  // Each column's drawn width and the table's, kept beside the run's other output with a picture
  // of the section: what the table takes in the Settings column the window gives it.
  const widths = await table.evaluate((drawn) => ({
    columns: [...drawn.querySelectorAll("thead th")].map((head) => ({
      head: head.textContent,
      width: Math.round(head.getBoundingClientRect().width * 10) / 10,
    })),
    rowHeight: drawn.querySelector("tbody tr")?.getBoundingClientRect().height,
    headHeight: drawn.querySelector("thead tr")?.getBoundingClientRect().height,
    table: drawn.getBoundingClientRect().width,
  }));
  writeFileSync(testInfo.outputPath("column-widths.json"), JSON.stringify(widths, null, 2));
  await page
    .getByRole("region", { name: "Agent tokens" })
    .screenshot({ path: testInfo.outputPath("agent-tokens-1440.png") });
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

// c-c-expiry-notice (Verification v8), at 390 px on the phone project: the page does not scroll
// sideways, and each token's card, live or ended, is at most three lines, its second line inside
// the card, and its third line cut nowhere, the longest a card can draw included. At the base the
// token list is a table at every width, with no cards, so the list of cards is not found. The
// short-lived token expires 30 seconds after its mint, as the check's run says, and the row waits
// past that before it reads the cards.
// SLOW(>=2s): six tokens minted and a 30-second one waited out before the cards are read.
test("c-c-expiry-notice: at 390 px the page does not scroll sideways and each token's card is at most three lines @phone @phone-only", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  const tokens = await mintExpiryNoticeTokens(30_000);
  await expiryPassed(tokens.shortLived);
  await page.goto("/settings");
  const cards = page.getByRole("list", { name: "Agent tokens" });
  await expect(cards).toBeVisible();
  await assertPageFits(page);

  const live = ["Six days left", "Eight days left", tokens.hundred, "Every scope"];
  for (const name of live) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    expect(await linesOf(card), `the lines of ${name}'s card`).toBeLessThanOrEqual(3);
  }
  // The every-scope card's second line, its prefix and its three labels, is the widest: it stands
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
  const warning = await colourOf(page, inlineWarningText);
  const sixDays = tokenCard(page, "Six days left").getByText("in 6d", { exact: true });
  expect(await sixDays.evaluate((time) => getComputedStyle(time).color)).toBe(warning);

  await page.getByRole("button", { name: "Ended tokens (2)" }).click();
  for (const name of ["Short-lived token", "Revoked before the read"]) {
    const card = tokenCard(page, name);
    await expect(card).toHaveCount(1);
    expect(await linesOf(card), `the lines of ${name}'s card`).toBeLessThanOrEqual(3);
  }
  await assertPageFits(page);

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
          text: line.textContent,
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

// c-c-token-layout (Verification v8), in a 1440 px window: the row of a token named with 103
// characters is one line, its name is cut with an ellipsis and carries the whole name as its
// title, and Edit and Revoke stand in view at the row's end. At the base the row draws its scope
// boxes and their descriptions, so it is many lines tall, and its name wraps rather than being cut.
test("c-c-token-layout: at 1440 px a 103-character name is cut on its one line, titled whole, with Edit and Revoke in view at the row's end", async ({
  page,
}) => {
  expect(NAME_103).toHaveLength(103);
  expect(NAME_40).toHaveLength(40);
  const long = await mintAsAlice({ name: NAME_103 });
  await mintAsAlice({ name: NAME_40 });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/settings");

  const row = tokenRow(page, NAME_103);
  await expect(row).toBeVisible();
  expect(await linesOf(row), "the lines of the 103-character name's row").toBe(1);
  expect(await linesOf(tokenRow(page, NAME_40)), "the lines of the 40-character name's row").toBe(
    1
  );

  // The whole name is the cut name's title, which a hover shows.
  const name = row.getByTitle(`${NAME_103} · dsp_${long.prefix}`, { exact: true });
  await expect(name).toHaveText(NAME_103);
  expect(
    await name.evaluate((element) => ({
      cut: element.scrollWidth > element.clientWidth,
      ellipsis: getComputedStyle(element).textOverflow,
    })),
    "the name is cut with an ellipsis"
  ).toEqual({ cut: true, ellipsis: "ellipsis" });

  const shell = page.getByRole("table", { name: "Agent tokens" }).locator("xpath=..");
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
});

// c-c-token-layout (Verification v8), at 390 px on the phone project, a touch device with no
// pointer hover: the card of the 103-character token keeps Edit and Revoke on its first line,
// each at least 44 px high and wide, and a tap on its name opens the Edit dialog, whose title
// holds all 103 characters, wrapped rather than cut. At the base there are no cards: the token
// list is a table at every width.
test("c-c-token-layout: at 390 px with no hover the 103-character card keeps Edit and Revoke on its first line, and a tap on its name shows the whole name @phone @phone-only", async ({
  page,
}, testInfo) => {
  await mintAsAlice({ name: NAME_103 });
  await mintAsAlice({ name: NAME_40 });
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
// Settings without the token, and must revoke it and make another. New token stands at the top of
// the section and the panel at its end, below the token list and the sign-in help, so with seven
// tokens listed the panel opens below the window's first screen, and nothing moves the page or the
// focus to it.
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

// The same on a phone, where the cards of three tokens and the sign-in help below them already
// fill more than the window's first screen.
test("the new token's one-time value stands in view once the New token dialog closes, on a phone @phone @phone-only", async ({
  page,
}) => {
  for (const n of [1, 2, 3]) await mintAsAlice({ name: `Listed token ${n}` });
  await page.goto("/settings");
  await expect(tokenCard(page, "Listed token 3")).toHaveCount(1);
  await openNewToken(page);
  const made = await makeToken(page, "Shown once");
  await expect(shownOnce(page)).toHaveText(made.token);
  await expect(
    shownOnce(page),
    "the token's one-time value, once the dialog closed"
  ).toBeInViewport();
});
