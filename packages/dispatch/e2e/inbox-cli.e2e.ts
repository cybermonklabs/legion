/** @stack real runs `dispatch inbox` against the server and compares it with the page */
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAgentMessage,
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getAsk,
  listMyReplies,
  mintAgentToken,
  replyToMessageDelivery,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { cliSession, runDispatch } from "./dispatch-cli";
import { expiredCredentialRequest, setPendingCredentialRequests } from "./fake-broker-helpers";
import { answerEntries, askCard, DONE, inboxRow, pressChangeAnswer } from "./inbox-pane";
import { agentRowId, COMPACT_VIEWPORT_WIDTH, isThreadRow, replyRowId } from "./inbox-threads";
import { sql } from "./psql";
import { SPLIT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const asker = {
  actor: {
    id: "e2e-inbox-cli-asker",
    kind: "session" as const,
    origin: { session_title: "Planner" },
  },
  as: "agent" as const,
};

const worker: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/w/inbox-cli",
  machine_id: "e2e-inbox-cli",
  roles: [],
  session_id: "e2e-inbox-cli-worker",
  title: "Worker",
};

const actingThrough = `alice, acting through agent ${cliSession}`;

interface CommandSection {
  readonly count: number;
  readonly rows: string[];
}

function printedSections(stdout: string): Map<string, CommandSection> {
  const sections = new Map<string, CommandSection>();
  let current: CommandSection | undefined;
  for (const line of stdout.split("\n")) {
    const heading = /^([A-Za-z][A-Za-z ]*) (\d+)$/.exec(line);
    if (heading !== null) {
      current = { count: Number(heading[2]), rows: [] };
      sections.set(heading[1] ?? "", current);
      continue;
    }
    if (line.startsWith("- ") && current !== undefined) current.rows.push(line.slice(2));
  }
  return sections;
}

function section(sections: Map<string, CommandSection>, heading: string): CommandSection {
  const found = sections.get(heading);
  expect(found, `${heading} is not among ${[...sections.keys()].join(", ")}`).toBeDefined();
  return found ?? { count: 0, rows: [] };
}

function printedAsks(printed: CommandSection): string[] {
  return printed.rows.map((row) => (row.split(" · ").at(-1) ?? "").split("/").at(-1) ?? "").sort();
}

function printedExpired(row: string): boolean {
  return /^expired( |$)/.test(row.split(" · ")[3] ?? "");
}

function rowIds(rows: Locator): Promise<string[]> {
  return rows.evaluateAll((found) => found.map((row) => row.getAttribute("data-inbox-row") ?? ""));
}

function listedRows(page: Page): Promise<string[]> {
  return rowIds(page.locator("[data-inbox-row]"));
}

async function bandAsks(page: Page, band: "human" | "agent" | "later"): Promise<string[]> {
  const ids = await rowIds(page.locator(`[data-inbox-row][data-inbox-section="${band}"]`));
  return ids.filter((id) => !isThreadRow(id)).sort();
}

function printedThreads(printed: CommandSection): string[] {
  return printed.rows.map((row) => row.split(" · ").at(-1) ?? "").sort();
}

function threadFields(printed: CommandSection, ref: string): string[] {
  const row = printed.rows.find((line) => line.endsWith(` · ${ref}`));
  expect(row, `no unread thread ends in ${ref}: ${printed.rows.join(" | ")}`).toBeDefined();
  return (row ?? "").split(" · ");
}

const relativeAge = /^(<1m|\d+[mhd])$/;

function callDetails(home: string): Record<string, unknown> {
  const ledger = readFileSync(join(home, "sessions", cliSession, "results.jsonl"), "utf-8");
  const lines = ledger.trimEnd().split("\n");
  const entry = JSON.parse(lines.at(-1) ?? "{}") as { details?: Record<string, unknown> };
  return entry.details ?? {};
}

function railEntry(page: Page, name: RegExp): Locator {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name });
}

function badgeNumber(text: string): number {
  const digits = /(\d+)\s*$/.exec(text.trim());
  return digits === null ? 0 : Number(digits[1]);
}

function withToken(
  path: string,
  token: string,
  body: object,
  method: "POST" | "PUT" = "POST"
): Promise<Response> {
  const url = new URL(path, baseUrl);
  url.searchParams.set("session", cliSession);
  return fetch(url, {
    body: JSON.stringify(body),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method,
  });
}

function answerWithToken(id: string, token: string, answer: object): Promise<Response> {
  return withToken(`/api/v2/asks/${id}/state`, token, { ...answer, state: "answered" }, "PUT");
}

interface SeededInbox {
  readonly approvalAsk: string;
  readonly deferredAsk: string;
  readonly expiredDeadline: string;
  readonly gateIssue: string;
  readonly ordinaryAsk: string;
  readonly reviewedArtifact: string;
  readonly reviewedIssue: string;
}

async function seedInbox(): Promise<SeededInbox> {
  await setLiveSessions([worker]);
  await createProject({ key: "CORE", name: "Core" });

  const ordinary = await createIssue({ project: "CORE", title: "Ship the inbox command" });
  const flag = await createIssue({ project: "CORE", title: "Name the rollout flag" });
  const running = await createIssue({ project: "CORE", title: "Migrate the ask snoozes" });
  const deferred = await createIssue({ project: "CORE", title: "Rotate the agent token" });
  const gate = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
  const reviewed = await createIssue({
    project: "CORE",
    spec: "The rollout note.",
    title: "Write the rollout note",
  });
  const elsewhere = await createIssue(
    { project: "CORE", title: "Bob's own issue" },
    { login: "bob" }
  );

  const ordinaryAsk = await createAsk(
    ordinary.key,
    { question: "Which rollout flag should the command read?" },
    asker
  );
  await createAsk(flag.key, { question: "Is DISPATCH_INBOX the name we want?" }, asker);
  const runningAsk = await createAsk(running.key, { question: "Shall I run the backfill?" }, asker);
  await createComment(
    running.key,
    { ask_id: runningAsk.id, body: "Running the backfill now.", turn: "agent" },
    asker
  );
  const deferredAsk = await createAsk(
    deferred.key,
    { question: "Rotate the token before or after the deploy?" },
    asker
  );
  await snoozeAsk(deferredAsk.id, new Date(Date.now() + 24 * 3_600_000).toISOString(), {
    login: "alice",
  });
  const approval = withOpenedAsk(await requestApproval(gate.primary_artifact_id, {}, asker));
  await createAsk(elsewhere.key, { question: "Does this block bob's release?" }, asker);

  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen the signed-in URL.\n",
    name: "Runbook",
  });
  await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    asker
  );

  const expiredSecond = new Date(Date.now() - 3_600_000).toISOString().split(".")[0];
  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/record-inbox-cli",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["ROLLOUT_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-inbox-cli",
      requested_at: new Date().toISOString(),
      session: { enrollment: worker.session_id, request: worker.session_id },
    },
    expiredCredentialRequest(
      {
        approve_url: "https://secrets.internal.example/approve/record-inbox-cli-expired",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["RETIRED_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-inbox-cli-expired",
        requested_at: new Date(Date.now() - 2 * 3_600_000).toISOString(),
        session: { enrollment: worker.session_id, request: worker.session_id },
      },
      `${expiredSecond}.910Z`
    ),
  ]);

  const thread = await createComment(ordinary.key, { body: "Please draft the rollout note." });
  await createComment(
    ordinary.key,
    { body: "Drafted; it needs your flag name.", reply_to: thread.id },
    asker
  );

  const message = await createAgentMessage(
    worker.session_id,
    { body: "How far is the backfill?", delivery: "aside" },
    { login: "alice" }
  );
  await replyToMessageDelivery(
    message.id,
    { attempt: 1, body: "Half-way; the flag name is next." },
    { id: worker.session_id, kind: "session", origin: { session_title: worker.title } }
  );

  return {
    approvalAsk: approval.ask.id,
    deferredAsk: deferredAsk.id,
    expiredDeadline: `${expiredSecond}.91Z`,
    gateIssue: gate.key,
    ordinaryAsk: ordinaryAsk.id,
    reviewedArtifact: reviewed.primary_artifact_id,
    reviewedIssue: reviewed.key,
  };
}

// SLOW(>=2s): it seeds seven issues, six asks, an approval request, a document, two credential
test("dispatch inbox under the person's own token lists the Inbox page's own rows, and every act the token makes is the person's with their agent beside it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seeded = await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-"));
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    await page.goto("/settings");
    await page.getByRole("button", { name: "New token" }).click();
    const newToken = page.getByRole("dialog", { name: "New token" });
    await newToken.getByLabel("Label", { exact: true }).fill("Inbox reader");
    await newToken.getByRole("button", { name: "Create token" }).click();
    const token = await page.getByRole("status").locator("code").first().textContent();
    if (token === null) throw new Error("Settings minted no agent token");
    expect(token).toMatch(/^dsp_[A-Za-z0-9_-]{43}$/);

    const inbox = await runDispatch(["inbox"], home, { token });
    expect(inbox.code, `${inbox.stdout}${inbox.stderr}`).toBe(0);
    const sections = printedSections(inbox.stdout);
    const printedRequests = section(sections, "Credential requests");

    const pendingRequests = printedRequests.rows.filter((row) => !printedExpired(row));
    expect(pendingRequests).toHaveLength(1);
    expect(printedRequests.rows.filter(printedExpired)).toEqual([
      expect.stringContaining(` · expired ${seeded.expiredDeadline} · `),
    ]);
    const needsYou = section(sections, "Asks waiting on you").count;
    const unreadThreads = section(sections, "Unread threads").count;
    expect(needsYou).toBe(
      section(sections, "Asks waiting on you").rows.length + pendingRequests.length
    );
    expect(unreadThreads).toBeGreaterThan(0);
    expect(unreadThreads).toBe(
      (await listMyReplies({ kind: ["reply", "agent"] }, { login: "alice" })).total
    );
    const inboxEntry = railEntry(page, /^Inbox/);
    await expect
      .poll(async () =>
        (await inboxEntry.count()) === 0 ? undefined : badgeNumber(await inboxEntry.innerText())
      )
      .toBe(needsYou + unreadThreads);
    expect(await railEntry(page, /^Replies/).count()).toBe(0);

    await page.goto("/");
    await expect(inboxRow(page, seeded.ordinaryAsk)).toBeVisible();
    const later = page.getByRole("button", { name: /^Snoozed \(\d+\)$/ });
    await later.click();
    await expect(later).toHaveAttribute("aria-expanded", "true");
    await expect(inboxRow(page, seeded.deferredAsk)).toBeVisible();

    expect(printedAsks(section(sections, "Asks waiting on you"))).toEqual(
      await bandAsks(page, "human")
    );
    expect(printedAsks(section(sections, "Waiting on agents"))).toEqual(
      await bandAsks(page, "agent")
    );
    expect(printedAsks(section(sections, "Snoozed"))).toEqual(await bandAsks(page, "later"));
    expect(section(sections, "Waiting on agents").count).toBe(
      (await bandAsks(page, "agent")).length
    );
    expect(section(sections, "Snoozed").count).toBe((await bandAsks(page, "later")).length);
    const listed = await listedRows(page);
    expect(listed.filter((id) => !isThreadRow(id))).toHaveLength(
      section(sections, "Asks waiting on you").rows.length +
        section(sections, "Waiting on agents").rows.length +
        section(sections, "Snoozed").rows.length
    );
    expect(listed.filter(isThreadRow)).toHaveLength(
      section(sections, "Unread threads").rows.length
    );

    const requests = page.getByRole("region", { name: "Credential requests" });
    expect(printedRequests.count).toBe(printedRequests.rows.length);
    await expect(requests.getByRole("listitem")).toHaveCount(printedRequests.rows.length);
    for (const [index, row] of printedRequests.rows.entries()) {
      const identifiers = row.split(" · ")[1] ?? "";
      expect(identifiers).not.toBe("");
      const requestRow = requests.getByRole("listitem").nth(index);
      await expect(requestRow).toContainText(identifiers);
      await expect(requestRow.getByText("Expired", { exact: true })).toHaveCount(
        printedExpired(row) ? 1 : 0
      );
    }

    const card = await askCard(page, seeded.ordinaryAsk);
    await card.getByLabel("Your answer").fill("Drafting my own words here");
    const answered = await answerWithToken(seeded.ordinaryAsk, token, {
      expected_edited_at: null,
      selected: [],
      text: "Read DISPATCH_INBOX_FLAG.",
    });
    expect(answered.status, await answered.text()).toBe(200);
    await expect(card).toContainText(`You, acting through agent ${cliSession} answered`);
    await expect(card).toContainText("Read DISPATCH_INBOX_FLAG.");

    await page.goto(DONE);
    await expect(inboxRow(page, seeded.ordinaryAsk).locator("[data-done-token]")).toContainText(
      "answered through your token"
    );
    const answerCard = await pressChangeAnswer(page, seeded.ordinaryAsk);
    await expect(answerCard.getByLabel("Your answer", { exact: true })).toHaveValue(
      "Read DISPATCH_INBOX_FLAG."
    );
    await expect(answerEntries(page, seeded.ordinaryAsk, "answer")).toContainText(
      "Read DISPATCH_INBOX_FLAG."
    );
    await answerCard.getByRole("button", { name: "Cancel" }).click();
    const result = answerCard.locator('[data-ask-result="answered"]');
    await expect(result).toContainText(`You, acting through agent ${cliSession} answered`);
    await expect(result).toContainText("Read DISPATCH_INBOX_FLAG.");

    const reviewed = await withToken(
      `/api/v2/artifacts/${seeded.reviewedArtifact}/reviews`,
      token,
      { state: "approved" }
    );
    expect(reviewed.status, await reviewed.text()).toBe(201);
    await page.goto(`/issues/${seeded.reviewedIssue}`);
    await page.getByRole("button", { name: "Approved v1" }).click();
    await expect(page.getByRole("dialog", { name: "Reviews" })).toContainText(
      `${actingThrough} approved v1`
    );

    const sent = await withToken(`/api/v1/agents/${worker.session_id}/messages`, token, {
      body: "Pause the backfill until the flag lands.",
      delivery: "aside",
    });
    expect(sent.status, await sent.text()).toBe(201);
    await page.goto("/agents");
    const workerCard = page
      .getByRole("region", { name: "Agents" })
      .locator("article")
      .filter({ has: page.getByRole("heading", { level: 2, name: worker.title }) });
    await workerCard.getByRole("button", { exact: true, name: worker.title }).click();
    const conversation = workerCard.getByRole("list", {
      name: `Conversation with ${worker.title}`,
    });
    await expect(conversation).toContainText("Pause the backfill until the flag lands.");
    await expect(conversation).toContainText(actingThrough);

    await page.goto("/settings");
    await page.getByRole("button", { name: "New token" }).click();
    await expect(newToken.getByLabel("Act as you (new token)")).toBeChecked();
    await expect(newToken.getByLabel("Approve and control credentials (new token)")).toBeChecked();
    await newToken.getByRole("button", { name: "Cancel" }).click();
    const tokenScopes = page
      .getByRole("list", { exact: true, name: "Scopes of Inbox reader" })
      .getByRole("listitem");
    await expect(tokenScopes).toHaveText(["Act as you", "Approve"]);
    const editToken = page.getByRole("button", { exact: true, name: "Edit Inbox reader" });
    const edit = page.getByRole("dialog", { name: "Edit Inbox reader" });
    const tokenApprove = edit.getByLabel("Approve and control credentials (Inbox reader)");
    await editToken.click();
    await expect(tokenApprove).toBeChecked();
    await tokenApprove.click();
    await expect(tokenApprove).not.toBeChecked();
    await expect(edit.getByLabel("Act as you (Inbox reader)")).toBeChecked();
    await edit.getByRole("button", { name: "Save" }).click();
    await expect(edit).toHaveCount(0);
    await expect(tokenScopes).toHaveText(["Act as you"]);

    const approvalBody = { expected_edited_at: null, selected: ["Approve"] };
    const refused = await answerWithToken(seeded.approvalAsk, token, approvalBody);
    expect(refused.status).toBe(403);
    expect(await refused.json()).toMatchObject({ code: "OAUTH_SCOPE_REQUIRED" });
    expect(refused.headers.get("WWW-Authenticate")).toBe(
      'Bearer error="insufficient_scope", scope="approve"'
    );
    expect((await getAsk(seeded.approvalAsk, { login: "alice" })).ask.state).toBe("open");

    await page.reload();
    await expect(tokenScopes).toHaveText(["Act as you"]);
    await editToken.click();
    await expect(tokenApprove).not.toBeChecked();
    await tokenApprove.click();
    await expect(tokenApprove).toBeChecked();
    await edit.getByRole("button", { name: "Save" }).click();
    await expect(edit).toHaveCount(0);
    await expect(tokenScopes).toHaveText(["Act as you", "Approve"]);
    const approvedNow = await answerWithToken(seeded.approvalAsk, token, approvalBody);
    expect(approvedNow.status, await approvedNow.text()).toBe(200);
    await page.goto(`/issues/${seeded.gateIssue}`);
    await expect(page.getByRole("button", { name: "Approved v1" })).toBeVisible();
  } finally {
    await alice.close();
    rmSync(home, { force: true, recursive: true });
  }
});

test("dispatch inbox lists the reader's unread threads, the page's own thread rows: the thread an agent wrote in and the message a session answered, each with its owner, its replier and its age", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-threads-"));
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    const token = await mintAgentToken("Thread reader", "alice");
    const inbox = await runDispatch(["inbox"], home, { token });
    expect(inbox.code, `${inbox.stdout}${inbox.stderr}`).toBe(0);
    const printed = section(printedSections(inbox.stdout), "Unread threads");
    expect(printed.count).toBe(printed.rows.length);

    const listed = await listMyReplies({ kind: ["reply", "agent"] }, { login: "alice" });
    const listedRowsRead = listed.rows ?? [];
    expect(listed.total).toBe(2);
    expect(printedThreads(printed)).toEqual(listedRowsRead.map((row) => row.ref).sort());

    const threadRows = listedRowsRead
      .map((row) => (row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)))
      .sort();
    await page.goto("/");
    await expect
      .poll(async () => (await listedRows(page)).filter(isThreadRow).sort())
      .toEqual(threadRows);
    expect(printed.rows).toHaveLength(threadRows.length);

    const replyRow = listedRowsRead.find((row) => row.kind !== "agent");
    if (replyRow === undefined) throw new Error("the server answered this reader no Reply row");
    const agentRow = listedRowsRead.find((row) => row.kind === "agent");
    if (agentRow === undefined) throw new Error("the server answered this reader no Agent row");

    expect(threadFields(printed, replyRow.ref)).toEqual([
      replyRow.issue?.key,
      "comment",
      replyRow.subject,
      `session ${asker.actor.id}`,
      expect.stringMatching(relativeAge),
      replyRow.ref,
    ]);

    expect(threadFields(printed, agentRow.ref)).toEqual([
      worker.title,
      "agent",
      agentRow.subject,
      `session ${worker.session_id}`,
      expect.stringMatching(relativeAge),
      agentRow.ref,
    ]);

    expect(callDetails(home)).toMatchObject({ unread_threads: printed.count });
  } finally {
    await alice.close();
    rmSync(home, { force: true, recursive: true });
  }
});

test("dispatch inbox lists a thread the reader was mentioned in, the page's own thread row for it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-mention-"));
  const alice = await asUser(browser, "alice");

  try {
    const elsewhere = await createIssue(
      { project: "CORE", title: "Bob's mention" },
      { login: "bob" }
    );
    const mention = await createComment(
      elsewhere.key,
      { body: "[@Alice](dispatch://person/alice), can you check the flag name?" },
      { login: "bob" }
    );
    await sql(
      `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
       select 'alice', c.id, 'comment', i.project_key, i.key, c.created_at - interval '1 minute', c.created_at, c.id
       from comments c join issues i on i.key = c.issue_key where c.id = '${mention.id}'`
    );

    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    const token = await mintAgentToken("Mention reader", "alice");
    const inbox = await runDispatch(["inbox"], home, { token });
    expect(inbox.code, `${inbox.stdout}${inbox.stderr}`).toBe(0);
    const printed = section(printedSections(inbox.stdout), "Unread threads");

    const listed = await listMyReplies({ kind: ["reply", "agent"] }, { login: "alice" });
    const mentionRow = (listed.rows ?? []).find((row) => row.thread_id === mention.id);
    if (mentionRow === undefined)
      throw new Error("the server answered alice no row of the thread she was mentioned in");
    expect(threadFields(printed, mentionRow.ref)).toEqual([
      elsewhere.key,
      "comment",
      mentionRow.subject,
      "user bob",
      expect.stringMatching(relativeAge),
      mentionRow.ref,
    ]);

    await page.goto("/");
    await expect
      .poll(async () => (await listedRows(page)).filter(isThreadRow))
      .toContain(replyRowId(mention.id));
  } finally {
    await alice.close();
    rmSync(home, { force: true, recursive: true });
  }
});
