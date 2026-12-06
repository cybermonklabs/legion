/** @stack real the sessions are the fake Envoy's registrations and the credential request the fake
 *  broker's pending one, each changed while the issue page is open, and the ask a session writes
 *  reaches the page as the live socket's event */
import { agentIn, messageTurn, writer } from "./agent-name";
import { setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
import {
  claimIssue,
  createAsk,
  createIssue,
  createMessage,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { drawer } from "./inbox-drawer";
import { sidebarInbox } from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";
import {
  describeReads,
  moveClockUntil,
  moveClockUntilAnswers,
  pageNow,
  recordWireReads,
  type WireReads,
} from "./wire-reads";

// c-fresh (dispatch://INFRA-8052, the Verification document): nothing an open issue page shows goes
// stale. Each change is made right after the page records an answer of the read that would show
// it, which is the worst case for a poll, and each step's deadline runs from its change on the
// page's own clock (`moveClockUntil`): a new agent's name and a drawn agent gone unresponsive
// within 25 s through the states read's poll, a credential request in the open Inbox drawer within
// 25 s through the credential list's poll, and the sidebar's number on the ask's own event.
//
// The negative control sets the agents poll to an hour through the suite's knob
// (`pollAgentListEvery(alice, 3_600_000)` beside the sign-in in `openIssuePage`), and the first
// two rows then fail.

const STATES = "/api/v1/agents/states";
const CREDENTIALS = "/api/v1/credential-requests";
/** Each change's deadline, the check's 25 s, on the page's clock. */
const DEADLINE_MS = 25_000;
/** How far a row moves the page's clock between two looks: a third of the shell's 15 s polls, so
 *  a drawing is read at most this late. */
const STEP_MS = 5_000;

/** The issue page `path`, opened for alice on the page's own clock with its reads recorded from
 *  the first. */
async function openIssuePage(
  browser: Browser,
  path: string
): Promise<{ alice: BrowserContext; page: Page; reads: WireReads }> {
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.clock.install();
  const reads = await recordWireReads(page);
  await page.goto(path);
  return { alice, page, reads };
}

/** A failure that names the answers on `pathname` since `mark`, UNKNOWN where there were none. */
function since(reads: WireReads, pathname: string, mark: number, step: string): () => string {
  return () => {
    const answers = reads.answers(pathname, mark);
    return answers.length === 0
      ? `UNKNOWN: ${step}: no answer on ${pathname} was recorded since the change`
      : `${step}, not within ${DEADLINE_MS} ms of the change; the answers on ${pathname} since:\n${describeReads(answers)}`;
  };
}

/** A project, an issue, and a session's claim of it and a message on it, written while the session
 *  is listed under `title`. */
async function seedClaimed(sessionId: string, title: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fresh states" });
  await patchIssue(issue.key, { status: "todo" });
  await setLiveSessions([{ capabilities: ["aside", "btw"], session_id: sessionId, title }]);
  const token = await mintAgentToken("poll-cut-fresh", "alice");
  await claimIssue(issue.key, { ...writer(sessionId, title), token });
  const message = await createMessage(
    issue.key,
    { body: "Picking this up." },
    writer(sessionId, title)
  );
  return { issueKey: issue.key, messageId: message.id };
}

// SLOW(>=2s): the issue's Conversation loaded, and a poll moved on the page's clock.
test("an agent that registers while the page names it shows its name within 25 s", async ({
  browser,
}) => {
  const newcomer = "fresh-newcomer";
  const stamped = "Newcomer (stamped)";
  const registered = "Newcomer (registered)";
  const { issueKey, messageId } = await seedClaimed(newcomer, stamped);
  // It leaves before the page loads, so the page names it - its claim and its message - before it
  // registers again.
  await setLiveSessions([]);
  const { alice, page, reads } = await openIssuePage(browser, `/issues/${issueKey}/conversation`);
  try {
    const turn = agentIn(messageTurn(page, messageId), newcomer);
    await expect(turn).toHaveAttribute("data-agent-state", "not-running");
    await expect(turn).toContainText(stamped);
    await reads.waitForAnswers(STATES, 1, 0, "step 1: the page's states reads");
    await reads.settle([STATES]);

    const change = reads.mark();
    await setLiveSessions([
      { capabilities: ["aside", "btw"], session_id: newcomer, title: registered },
    ]);
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: since(reads, STATES, change, "step 1: the new agent's name does not show"),
        from: await pageNow(page),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () =>
        (await settledState("the message's agent", [
          ["registered", turn.filter({ hasText: registered })],
          ["stamped", turn.filter({ hasText: stamped })],
        ])) === "registered"
    );
    console.log(
      `c-fresh step 1: shown ${took} ms after the registration\n${describeReads(reads.answers(STATES, change))}`
    );
    await expect(turn).toHaveAttribute("data-agent-state", "running");
    await expect(agentIn(page.getByTestId("issue-claim"), newcomer)).toContainText(registered);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the issue's Conversation loaded, and a poll moved on the page's clock.
test("a drawn agent that goes unresponsive shows its new state within 25 s", async ({
  browser,
}) => {
  const worker = "fresh-worker";
  const { issueKey } = await seedClaimed(worker, "Worker");
  const { alice, page, reads } = await openIssuePage(browser, `/issues/${issueKey}/conversation`);
  try {
    const holder = agentIn(page.getByTestId("issue-claim"), worker);
    await expect(holder).toHaveAttribute("data-agent-state", "running");
    await reads.waitForAnswers(STATES, 1, 0, "step 2: the page's states reads");
    await reads.settle([STATES]);

    const change = reads.mark();
    await setSessionLastSeen(worker, Date.now() - 6 * 60_000);
    await setSessionState(worker, "unresponsive");
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: since(reads, STATES, change, "step 2: the agent's shown state does not change"),
        from: await pageNow(page),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () =>
        (await settledState("the claim's holder", [
          ["unresponsive", holder.and(page.locator('[data-agent-state="unresponsive"]'))],
          ["running", holder.and(page.locator('[data-agent-state="running"]'))],
        ])) === "unresponsive"
    );
    console.log(
      `c-fresh step 2: shown ${took} ms after the change\n${describeReads(reads.answers(STATES, change))}`
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the issue's Conversation loaded, the Inbox drawer opened over it, and two polls of
// the credential list moved on the page's clock.
test("a credential request opened while the Inbox drawer is open shows in it within 25 s", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fresh drawer" });
  const { alice, page, reads } = await openIssuePage(browser, `/issues/${issue.key}/conversation`);
  try {
    await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
    const opened = reads.mark();
    await openInboxDrawer(page);
    const box = drawer(page);
    const request = box.getByRole("region", { name: "Credential requests" }).getByRole("link");
    const empty = box.getByText("Nothing needs you");
    await expect(empty).toBeVisible();
    // Right after an answer of the credential list, which polls every 15 s.
    await moveClockUntilAnswers(page, reads, {
      after: opened,
      count: 1,
      pathname: CREDENTIALS,
      stepMs: 15_000,
      what: "step 3: the credential list's read with the drawer open",
      withinMs: 30_000,
    });

    const change = reads.mark();
    await setPendingCredentialRequests([
      {
        approve_url: "https://secrets.internal.example/approve/record-fresh",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["FRESH_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-fresh",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
      },
    ]);
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: since(
          reads,
          CREDENTIALS,
          change,
          "step 3: the request does not show in the drawer"
        ),
        from: await pageNow(page),
        pathnames: [CREDENTIALS],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () =>
        (await settledState("the open drawer", [
          ["the request", request.filter({ hasText: "FRESH_API_KEY" })],
          ["nothing", empty],
        ])) === "the request"
    );
    console.log(
      `c-fresh step 3: shown ${took} ms after the request opened\n${describeReads(reads.answers(CREDENTIALS, change))}`
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the issue's Conversation loaded, and an ask written and its event awaited.
test("an ask for the reader raises the sidebar's number on the ask's event", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fresh number" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    // Every frame the live socket brings, as text, so the row reads the ask's own event arrive.
    const frames: string[] = [];
    page.on("websocket", (socket) => {
      socket.on("framereceived", ({ payload }) => {
        frames.push(typeof payload === "string" ? payload : payload.toString("utf8"));
      });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const inbox = sidebarInbox(page);
    await expect(inbox).toHaveText("Inbox");

    // The page's clock does not move from the change on, so no poll can raise the number: only
    // the ask's event can.
    const from = await pageNow(page);
    const ask = await createAsk(
      issue.key,
      { question: "Which way do we go?" },
      writer("fresh-asker", "Asker")
    );
    await expect
      .poll(() => frames.some((frame) => frame.includes(ask.id)), {
        message: "step 4: the ask's event never reached the page",
      })
      .toBe(true);
    await expect(inbox, "step 4: the sidebar's number on the ask's event").toHaveText(
      /^Inbox\s*1$/
    );
    const took = (await pageNow(page)) - from;
    console.log(`c-fresh step 4: raised ${took} ms after the ask was written`);
    expect(took, "step 4: the number rose within 25 s of the ask").toBeLessThanOrEqual(DEADLINE_MS);
  } finally {
    await alice.close();
  }
});
