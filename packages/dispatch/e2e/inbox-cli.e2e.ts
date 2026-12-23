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

/**
 * INFRA-1017 end to end: the real `dispatch` command, run as its own process under a personal
 * token the person minted on the Settings page, against the real server, beside the page a real
 * browser renders from the same data.
 *
 * What it proves, in one seeded workspace: `dispatch inbox` lists exactly the questions and
 * credential requests the Inbox page lists, and marks expired the one request the page marks
 * expired; its counts are the page's own numbers, neither of which counts that expired request as
 * needing the person; and every act the token makes - an answer, a review, a message - is
 * recorded as the person with the agent beside them, which every reader renders. Last, the
 * Settings checkbox that narrows a token to the person scope alone stops it approving, and
 * ticking it back lets it approve again.
 *
 * The second row reads the `Unread threads` band on the command's own surface (INFRA-450): the
 * two threads of this seed the reader has not caught up with, each named by its owner, the agent
 * that wrote the newest reply and how long ago, and the count the call leaves in its details.
 *
 * Two run details. The viewport is pinned to the reading column's width, because the Inbox draws
 * a row one way above it and another below (`e2e/inbox-pane.ts`). And the deferred ask's snooze
 * is a day out: the page bands a row by the browser's clock (`features/inbox/Inbox.tsx`) while the
 * write is judged by the database's (`api/ask_snooze.go`), so a snooze near its own boundary
 * would band one way in the command and the other on the page for no fault of the code's.
 */

/** The session that asks the questions of this seed: an agent of the team, told from the one the
 *  command runs as so a reader can see which agent acted for the person. */
const asker = {
  actor: {
    id: "e2e-inbox-cli-asker",
    kind: "session" as const,
    origin: { session_title: "Planner" },
  },
  as: "agent" as const,
};

/** The live session the person writes to: the target of the seed's one-off message, and of the
 *  message the command's token sends. */
const worker: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/w/inbox-cli",
  machine_id: "e2e-inbox-cli",
  roles: [],
  session_id: "e2e-inbox-cli-worker",
  title: "Worker",
};

/** How the person's own agent is named everywhere its acts are read. */
const actingThrough = `alice, acting through session ${cliSession}`;

/** One heading of `dispatch inbox`: the number it carries, and the lines printed under it. */
interface CommandSection {
  readonly count: number;
  readonly rows: string[];
}

/** The command's output as its headings and their rows. A heading is `<name> <count>` on its own
 *  line and every row under it begins `- `, so the shape is read without re-spelling a line. */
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

/** The section a heading names, or a failure naming what was printed instead: a missing heading
 *  is the command's answer being wrong, not this spec's own undefined. */
function section(sections: Map<string, CommandSection>, heading: string): CommandSection {
  const found = sections.get(heading);
  expect(found, `${heading} is not among ${[...sections.keys()].join(", ")}`).toBeDefined();
  return found ?? { count: 0, rows: [] };
}

/** The asks a printed section is about, sorted: each row ends in the ask's own `dispatch://`
 *  reference, whose last segment is the id. Sorted, because the page groups an owner's rows
 *  together (`features/inbox/grouping.ts`) and the command prints the server's order flat, so
 *  the two agree on which asks are listed rather than on where a group puts them. */
function printedAsks(printed: CommandSection): string[] {
  return printed.rows.map((row) => (row.split(" · ").at(-1) ?? "").split("/").at(-1) ?? "").sort();
}

/** Whether a printed credential request is an expired one: the field after its request time is
 *  the mark, `expired` with the deadline or alone, which a pending request's line never carries
 *  (`credentialRequestLine`, `packages/envoy-client/src/dispatch-commands/session.ts`). */
function printedExpired(row: string): boolean {
  return /^expired( |$)/.test(row.split(" · ")[3] ?? "");
}

/** The ids of the rows a locator holds, in the order the page draws them. */
function rowIds(rows: Locator): Promise<string[]> {
  return rows.evaluateAll((found) => found.map((row) => row.getAttribute("data-inbox-row") ?? ""));
}

/** Every row of the Inbox list, by id: the reader's asks and their own threads together. */
function listedRows(page: Page): Promise<string[]> {
  return rowIds(page.locator("[data-inbox-row]"));
}

/** The asks the page has in one band, sorted the same way; the threads the band also holds are
 *  the command's `Unread threads` and not its ask bands. */
async function bandAsks(page: Page, band: "human" | "agent" | "later"): Promise<string[]> {
  const ids = await rowIds(page.locator(`[data-inbox-row][data-inbox-section="${band}"]`));
  return ids.filter((id) => !isThreadRow(id)).sort();
}

/** The `ref` of each thread a printed `Unread threads` band lists, sorted: each row ends in the
 *  thread's own `ref`, the address its row on the page opens, which the server's row carries
 *  too. Sorted, because what is compared is which threads are listed and not the order one read
 *  of the two happened to answer them in. */
function printedThreads(printed: CommandSection): string[] {
  return printed.rows.map((row) => row.split(" · ").at(-1) ?? "").sort();
}

/** The fields of the one line the band printed for the thread `ref` names, or a failure naming
 *  what was printed instead: a thread the band left out is the command's answer being wrong. */
function threadFields(printed: CommandSection, ref: string): string[] {
  const row = printed.rows.find((line) => line.endsWith(` · ${ref}`));
  expect(row, `no unread thread ends in ${ref}: ${printed.rows.join(" | ")}`).toBeDefined();
  return (row ?? "").split(" · ");
}

/** A short relative age, which is what a thread's line carries in place of a timestamp. */
const relativeAge = /^(<1m|\d+[mhd])$/;

/** The details the last `dispatch` call recorded: the command prints its counts nowhere and
 *  leaves them in the ledger line it writes for its host, under the state directory the run was
 *  given, which is its home (`e2e/dispatch-cli.ts`). */
function callDetails(home: string): Record<string, unknown> {
  const ledger = readFileSync(join(home, "sessions", cliSession, "results.jsonl"), "utf-8");
  const lines = ledger.trimEnd().split("\n");
  const entry = JSON.parse(lines.at(-1) ?? "{}") as { details?: Record<string, unknown> };
  return entry.details ?? {};
}

/** A sidebar entry, found by how its name begins. */
function railEntry(page: Page, name: RegExp): Locator {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name });
}

/** A sidebar entry's number, read off the entry's text: the badge after its name, 0 when it
 *  carries none. */
function badgeNumber(text: string): number {
  const digits = /(\d+)\s*$/.exec(text.trim());
  return digits === null ? 0 : Number(digits[1]);
}

/** One write an agent makes for its person: the person's own token as the bearer, and `session=`
 *  naming the agent, which the server records as the act beside them (`actingPerson`). */
function withToken(path: string, token: string, body: object): Promise<Response> {
  const url = new URL(path, baseUrl);
  url.searchParams.set("session", cliSession);
  return fetch(url, {
    body: JSON.stringify(body),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
}

/** Everything the one workspace holds, by what each part is for. */
interface SeededInbox {
  readonly approvalAsk: string;
  readonly deferredAsk: string;
  /** The deadline of the expired credential request, as the broker wrote it. */
  readonly expiredDeadline: string;
  readonly gateIssue: string;
  readonly ordinaryAsk: string;
  readonly reviewedArtifact: string;
  readonly reviewedIssue: string;
}

/**
 * One person's workspace as the Inbox shows it: questions waiting on them, one waiting on an
 * agent, one they deferred, an approval request, two credential requests from the broker (one
 * pending, one whose deadline passed before anybody decided it), a question on someone else's
 * issue (not theirs, so neither list holds it) and one on a project document (which waits on the
 * project's default assignee, the reader, so both lists hold it), an unread reply thread and a
 * one-off message to a session that has been answered.
 */
async function seedInbox(): Promise<SeededInbox> {
  await setLiveSessions([worker]);
  await createProject({ key: "CORE", name: "Core" });

  // A human's issue is assigned to its creator, so each of these is alice's own.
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
  // The agent took the question back, so its row sits in the Waiting-on-agents band.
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
  // A day out, far from the band's boundary either clock judges it by.
  await snoozeAsk(deferredAsk.id, new Date(Date.now() + 24 * 3_600_000).toISOString(), {
    login: "alice",
  });
  const approval = withOpenedAsk(await requestApproval(gate.primary_artifact_id, {}, asker));
  await createAsk(elsewhere.key, { question: "Does this block bob's release?" }, asker);

  // A document has no assignee, so its question waits on CORE's default assignee: alice, who
  // created CORE naming nobody else. It is her own, and both lists hold it.
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen the signed-in URL.\n",
    name: "Runbook",
  });
  await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    asker
  );

  // The broker lists its pending requests first and its expired ones after them. The pending one
  // carries no state, as an older broker sends it; the expired one carries the mark and the
  // deadline a current broker names, an hour gone.
  const expiredDeadline = new Date(Date.now() - 3_600_000).toISOString();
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
      expiredDeadline
    ),
  ]);

  // A thread of alice's that an agent has written in since she last read it.
  const thread = await createComment(ordinary.key, { body: "Please draft the rollout note." });
  await createComment(
    ordinary.key,
    { body: "Drafted; it needs your flag name.", reply_to: thread.id },
    asker
  );

  // A one-off message to a session, answered, so the Agents page has a conversation to show.
  const message = await createAgentMessage(
    worker.session_id,
    { body: "How far is the backfill?", delivery: "aside" },
    { login: "alice" }
  );
  // The session stamps its title on what it writes, as a live one does, so every reader names
  // the thread by the session's name rather than by its id (`delivery.ResolveSessionTitles`).
  await replyToMessageDelivery(
    message.id,
    { attempt: 1, body: "Half-way; the flag name is next." },
    { id: worker.session_id, kind: "session", origin: { session_title: worker.title } }
  );

  return {
    approvalAsk: approval.ask.id,
    deferredAsk: deferredAsk.id,
    expiredDeadline,
    gateIssue: gate.key,
    ordinaryAsk: ordinaryAsk.id,
    reviewedArtifact: reviewed.primary_artifact_id,
    reviewedIssue: reviewed.key,
  };
}

// SLOW(>=2s): it seeds seven issues, six asks, an approval request, a document, two credential
// requests, a reply thread and an answered message, mints a token on Settings, runs the real
// `dispatch inbox` in a fresh `bun` process, then makes five writes under the token around eight
// loads of Settings, the Inbox, the answers page, the Agents page and two issues.
test("dispatch inbox under the person's own token lists the Inbox page's own rows, and every act the token makes is the person's with their agent beside it", async ({
  browser,
}) => {
  // Fresh `bun` processes for the command, a seeded workspace and a page of its own.
  test.setTimeout(240_000);
  const seeded = await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-"));
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    // The row markup differs above and below the split width, and the rail's Inbox entry this
    // row reads is drawn only where the sidebar docks, so the width is the spec's own rather than
    // whatever the project's device leaves: beside the column with the sidebar docked.
    await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    // The person mints the token on the Settings page. The New token dialog holds both scopes
    // unless the reader clears one, and step 6 below reads those boxes; what proves this token
    // holds both is what it goes on to do with them.
    await page.goto("/settings");
    await page.getByRole("button", { name: "New token" }).click();
    const newToken = page.getByRole("dialog", { name: "New token" });
    await newToken.getByLabel("Label", { exact: true }).fill("Inbox reader");
    await newToken.getByRole("button", { name: "Create token" }).click();
    // textContent waits for the code element to attach, and an element's text is never null,
    // so the check below only narrows the type.
    const token = await page.getByRole("status").locator("code").first().textContent();
    if (token === null) throw new Error("Settings minted no agent token");
    expect(token).toMatch(/^dsp_[A-Za-z0-9_-]{43}$/);

    // 1. The command, under that token, against the same server the page reads.
    const inbox = await runDispatch(["inbox"], home, { token });
    expect(inbox.code, `${inbox.stdout}${inbox.stderr}`).toBe(0);
    const sections = printedSections(inbox.stdout);
    const printedRequests = section(sections, "Credential requests");

    // 2. The counts, read off the sidebar rather than summed here, and taken while the page is
    // still on Settings: the Inbox's reading pane selects its first row and marks that thread
    // read (`features/inbox/pane-selection.ts`, `ThreadRowCard`), so a count read after the Inbox
    // opens races that mark and can take one thread fewer than the command printed.
    //
    // The rail carries one number for the Inbox and no `Replies` entry at all
    // (`features/sidebar/Sidebar.tsx`, `features/inbox/useInboxCount.ts`): the work waiting on
    // the reader plus the threads they have not caught up with, which is the command's
    // `Needs you` and `Unread threads` together. The seed leaves two threads unread, so the
    // thread term is load-bearing rather than a zero that would pass either way. It also lists
    // one expired credential request, which nobody can decide any more, so neither number
    // counts it (`awaitsDecision`, `@legion/contracts`): a command that counted it would print a
    // `Needs you` one above the rail's.
    const pendingRequests = printedRequests.rows.filter((row) => !printedExpired(row));
    expect(pendingRequests).toHaveLength(1);
    expect(printedRequests.rows.filter(printedExpired)).toEqual([
      expect.stringContaining(` · expired ${seeded.expiredDeadline} · `),
    ]);
    const needsYou = section(sections, "Needs you").count;
    const unreadThreads = section(sections, "Unread threads").count;
    expect(needsYou).toBe(section(sections, "Needs you").rows.length + pendingRequests.length);
    expect(unreadThreads).toBeGreaterThan(0);
    expect(unreadThreads).toBe(
      (await listMyReplies({ kind: ["reply", "agent"] }, { login: "alice" })).total
    );
    // An Inbox entry the rail has not drawn yet reads as no number, which the poll waits out.
    const inboxEntry = railEntry(page, /^Inbox/);
    await expect
      .poll(async () =>
        (await inboxEntry.count()) === 0 ? undefined : badgeNumber(await inboxEntry.innerText())
      )
      .toBe(needsYou + unreadThreads);
    // Read once the poll above has held the rail's Inbox entry, so the rail has drawn: no
    // Replies entry at this instant is none in the rail.
    expect(await railEntry(page, /^Replies/).count()).toBe(0);

    await page.goto("/");
    await expect(inboxRow(page, seeded.ordinaryAsk)).toBeVisible();
    const later = page.getByRole("button", { name: /^Snoozed \(\d+\)$/ });
    await later.click();
    await expect(later).toHaveAttribute("aria-expanded", "true");
    await expect(inboxRow(page, seeded.deferredAsk)).toBeVisible();

    expect(printedAsks(section(sections, "Needs you"))).toEqual(await bandAsks(page, "human"));
    expect(printedAsks(section(sections, "Waiting on agents"))).toEqual(
      await bandAsks(page, "agent")
    );
    expect(printedAsks(section(sections, "Later"))).toEqual(await bandAsks(page, "later"));
    expect(section(sections, "Waiting on agents").count).toBe(
      (await bandAsks(page, "agent")).length
    );
    expect(section(sections, "Later").count).toBe((await bandAsks(page, "later")).length);
    // Neither list holds a question that is not the person's own: bob's issue's is on the
    // server's list and in neither of these, and the document's is hers through CORE's default.
    // The Inbox list holds the reader's own threads beside the asks, and those are the command's
    // `Unread threads`, so each kind of row is counted against the bands that list it.
    const listed = await listedRows(page);
    expect(listed.filter((id) => !isThreadRow(id))).toHaveLength(
      section(sections, "Needs you").rows.length +
        section(sections, "Waiting on agents").rows.length +
        section(sections, "Later").rows.length
    );
    expect(listed.filter(isThreadRow)).toHaveLength(
      section(sections, "Unread threads").rows.length
    );

    // The credential requests, line for line: the page lists one row per request the command
    // prints, in the same order, each naming the same secret, and marks "Expired" the one row
    // the command marks expired and no other.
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

    // 3. An answer the agent makes with the token is the person's answer, with the agent beside
    // it. The reading column keeps a question the reader had begun answering when it is answered
    // elsewhere (`features/inbox/pane-selection.ts`), which is where the Inbox shows this one.
    const card = await askCard(page, seeded.ordinaryAsk);
    await card.getByLabel("Your answer").fill("Drafting my own words here");
    const answered = await withToken(`/api/v1/asks/${seeded.ordinaryAsk}/answer`, token, {
      expected_edited_at: null,
      selected: [],
      text: "Read DISPATCH_INBOX_FLAG.",
    });
    expect(answered.status, await answered.text()).toBe(200);
    await expect(card).toContainText(`Answered by ${actingThrough}`);
    await expect(card).toContainText("Read DISPATCH_INBOX_FLAG.");

    // Done says the same of it. The token holds `approve`, so the answered ask's row names the
    // agent that answered through it (R2 of dispatch://INFRA-8121/spec); the card its Change
    // answer opens is the ask's own, which names the person with the agent beside them, and the
    // record under the card holds the answer. The card opens on the form seeded with the answer,
    // and Cancel leaves it on the record it would have replaced.
    await page.goto(DONE);
    await expect(inboxRow(page, seeded.ordinaryAsk).locator("[data-done-token]")).toContainText(
      "answered through your token"
    );
    const answerCard = await pressChangeAnswer(page, seeded.ordinaryAsk);
    await expect(answerCard.getByLabel("Your answer")).toHaveValue("Read DISPATCH_INBOX_FLAG.");
    await expect(answerEntries(page, seeded.ordinaryAsk, "answer")).toContainText(
      "Read DISPATCH_INBOX_FLAG."
    );
    await answerCard.getByRole("button", { name: "Cancel" }).click();
    await expect(answerCard).toContainText(`Answered by ${actingThrough}`);

    // 4. A review made with the token is the person's review, with the agent beside it.
    const reviewed = await withToken(
      `/api/v1/artifacts/${seeded.reviewedArtifact}/reviews`,
      token,
      { state: "approved" }
    );
    expect(reviewed.status, await reviewed.text()).toBe(201);
    await page.goto(`/issues/${seeded.reviewedIssue}`);
    await page.getByRole("button", { name: "Approved v1" }).click();
    await expect(page.getByRole("dialog", { name: "Reviews" })).toContainText(
      `${actingThrough} approved v1`
    );

    // 5. A message sent with the token reaches the session, and the Agents page shows it as a
    // card naming the agent that sent it for her.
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

    // 6. The Approve box of the token's own Edit dialog is what lets it settle an approval.
    // Cleared, the approval request is refused for want of the scope; ticked again, the same
    // answer lands.
    await page.goto("/settings");
    // What the page offers a new token: both boxes, which is what the token above was minted
    // with and what every act it made rested on.
    await page.getByRole("button", { name: "New token" }).click();
    await expect(newToken.getByLabel("Act as you (new token)")).toBeChecked();
    await expect(newToken.getByLabel("Approve and control credentials (new token)")).toBeChecked();
    await newToken.getByRole("button", { name: "Cancel" }).click();
    // The token's labels follow the write rather than the press (`AgentTokensSection.tsx`), so
    // they are read once the server has answered the dialog's Save.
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
    const refused = await withToken(
      `/api/v1/asks/${seeded.approvalAsk}/answer`,
      token,
      approvalBody
    );
    expect(refused.status).toBe(403);
    expect(await refused.json()).toMatchObject({ code: "OAUTH_SCOPE_REQUIRED" });
    expect(refused.headers.get("WWW-Authenticate")).toBe(
      'Bearer error="insufficient_scope", scope="approve"'
    );
    // The refusal left the request open: nothing was approved on the strength of a credential
    // the person had just narrowed.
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
    const approvedNow = await withToken(
      `/api/v1/asks/${seeded.approvalAsk}/answer`,
      token,
      approvalBody
    );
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
  // A fresh `bun` process for the command, a seeded workspace and a page of its own.
  test.setTimeout(240_000);
  await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-threads-"));
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    // The width the row above pins, for the same reasons.
    await page.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    // The reader's own token, as the agent acting for her presents it; the row above mints one
    // on the Settings page, which is where a person makes theirs.
    const token = await mintAgentToken("Thread reader", "alice");
    const inbox = await runDispatch(["inbox"], home, { token });
    expect(inbox.code, `${inbox.stdout}${inbox.stderr}`).toBe(0);
    const printed = section(printedSections(inbox.stdout), "Unread threads");
    // The heading's number is the lines under it, as every other band's is.
    expect(printed.count).toBe(printed.rows.length);

    // The threads the server answers this reader, and no others: the comment thread of hers an
    // agent has written in, and the message she sent a session that it answered.
    const listed = await listMyReplies({ kind: ["reply", "agent"] }, { login: "alice" });
    const listedRowsRead = listed.rows ?? [];
    expect(listed.total).toBe(2);
    expect(printedThreads(printed)).toEqual(listedRowsRead.map((row) => row.ref).sort());

    // And the same two on the page, which lists a thread row beside the asks under the id the
    // server's row is named by. Polled, because the page reads its threads of its own accord.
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

    // The Reply row is named by the issue its thread sits on and carries the head of the line
    // she opened it with; its author is the agent that wrote the newest reply, not her.
    expect(threadFields(printed, replyRow.ref)).toEqual([
      replyRow.issue?.key,
      "comment",
      replyRow.subject,
      `session ${asker.actor.id}`,
      expect.stringMatching(relativeAge),
      replyRow.ref,
    ]);

    // The Agent row sits on no issue and in no document, so it is named by the session, under
    // the name the page knows it by.
    expect(threadFields(printed, agentRow.ref)).toEqual([
      worker.title,
      "agent",
      agentRow.subject,
      `session ${worker.session_id}`,
      expect.stringMatching(relativeAge),
      agentRow.ref,
    ]);

    // What the call tells its host it listed.
    expect(callDetails(home)).toMatchObject({ unread_threads: printed.count });
  } finally {
    await alice.close();
    rmSync(home, { force: true, recursive: true });
  }
});

test("dispatch inbox lists a thread the reader was mentioned in, the page's own thread row for it", async ({
  browser,
}) => {
  // A fresh `bun` process for the command, a seeded workspace and a page of its own.
  test.setTimeout(240_000);
  await seedInbox();
  const home = mkdtempSync(join(tmpdir(), "dispatch-inbox-cli-mention-"));
  const alice = await asUser(browser, "alice");

  try {
    // Bob names alice in a thread of his own issue that she has never written in. The thread's
    // mark of hers is the row a mention gives her (dispatch://INFRA-1152/spec, R5), seeded here
    // as that row: unread, its newest write bob's comment.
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

    // The server's own row of the thread, and the command's line for it: named by bob's issue,
    // its author bob.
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

    // And the page lists the same thread row. Polled, because the page reads its threads of its
    // own accord.
    await page.goto("/");
    await expect
      .poll(async () => (await listedRows(page)).filter(isThreadRow))
      .toContain(replyRowId(mention.id));
  } finally {
    await alice.close();
    rmSync(home, { force: true, recursive: true });
  }
});
