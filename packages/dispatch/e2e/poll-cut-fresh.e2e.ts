/** @stack real listener registrations, broker requests and ask events change while the issue
 *  page is open; routed sockets hold the live answers for the freshness controls */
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
import { byDeadline, gateListFrames, listFrames } from "./list-views";
import { watchFrameTexts } from "./live-socket-watch";
import { openInboxDrawer } from "./pick-writes";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

// c-fresh (INFRA-8052) keeps its 25 s bound. The lists now arrive through views rather than
// polls. Its negative control holds agents frames at gate.hold(), after the initial snapshot;
// neither a clock jump nor an obsolete poll seam can stop or release a server-side refresher.
const DEADLINE_MS = 25_000;

async function openIssuePage(browser: Browser, path: string) {
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const frames = listFrames(page);
  const gate = await gateListFrames(page, "agents");
  await page.goto(path);
  await byDeadline(
    "UNKNOWN: the issue's scoped agents snapshot",
    Date.now(),
    30_000,
    () => frames.of("agents").filter(({ frame }) => frame.type === "snapshot").length,
    (count) => count > 0
  );
  return { alice, frames, gate, page };
}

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

// SLOW(>=2s): the issue's Conversation loads and a listener refresh brings its registration.
test("an agent that registers while the page names it shows its name within 25 s", async ({
  browser,
}) => {
  test.setTimeout(45_000);
  const newcomer = "fresh-newcomer";
  const stamped = "Newcomer (stamped)";
  const registered = "Newcomer (registered)";
  const { issueKey, messageId } = await seedClaimed(newcomer, stamped);
  await setLiveSessions([]);
  const { alice, page, frames } = await openIssuePage(browser, `/issues/${issueKey}/conversation`);
  try {
    const turn = agentIn(messageTurn(page, messageId), newcomer);
    await expect(turn).toHaveAttribute("data-agent-state", "not-running");
    await expect(turn).toContainText(stamped);
    const changed = Date.now();
    await setLiveSessions([
      { capabilities: ["aside", "btw"], session_id: newcomer, title: registered },
    ]);
    await byDeadline(
      "step 1: the registered agent reaches the view",
      changed,
      DEADLINE_MS,
      () => frames.body("agents"),
      (body) =>
        body !== undefined &&
        "agents" in body &&
        body.agents.some((row) => row.title === registered)
    );
    const remaining = () => ({ timeout: Math.max(1, DEADLINE_MS - (Date.now() - changed)) });
    await expect(turn).toHaveAttribute("data-agent-state", "running", remaining());
    await expect(turn).toContainText(registered, remaining());
    await expect(agentIn(page.getByTestId("issue-claim"), newcomer)).toContainText(
      registered,
      remaining()
    );
    console.log(`c-fresh step 1: shown ${Date.now() - changed} ms after the registration`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the listener refresh delivers the drawn session's changed state.
test("a drawn agent that goes unresponsive shows its new state within 25 s", async ({
  browser,
}) => {
  test.setTimeout(45_000);
  const worker = "fresh-worker";
  const { issueKey } = await seedClaimed(worker, "Worker");
  const { alice, page, frames } = await openIssuePage(browser, `/issues/${issueKey}/conversation`);
  try {
    const holder = agentIn(page.getByTestId("issue-claim"), worker);
    await expect(holder).toHaveAttribute("data-agent-state", "running");
    const changed = Date.now();
    await setSessionLastSeen(worker, Date.now() - 6 * 60_000);
    await setSessionState(worker, "unresponsive");
    await byDeadline(
      "step 2: the changed state reaches the view",
      changed,
      DEADLINE_MS,
      () => frames.body("agents"),
      (body) =>
        body !== undefined &&
        "agents" in body &&
        body.agents.some((row) => row.session_id === worker && row.state === "unresponsive")
    );
    await expect(holder).toHaveAttribute("data-agent-state", "unresponsive", {
      timeout: Math.max(1, DEADLINE_MS - (Date.now() - changed)),
    });
    console.log(`c-fresh step 2: shown ${Date.now() - changed} ms after the change`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the broker's real reader checks pending requests every fifteen seconds.
test("a credential request opened while the Inbox drawer is open shows in it within 25 s", async ({
  browser,
}) => {
  test.setTimeout(45_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fresh drawer" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const frames = listFrames(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
    await openInboxDrawer(page);
    const box = drawer(page);
    await expect(box.getByText("Nothing needs you")).toBeVisible();
    await byDeadline(
      "UNKNOWN: the initial credential snapshot",
      Date.now(),
      30_000,
      () =>
        frames.of("credential_requests").filter(({ frame }) => frame.type === "snapshot").length,
      (count) => count > 0
    );
    const changed = Date.now();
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
    await expect(box.getByRole("region", { name: "Credential requests" })).toContainText(
      "FRESH_API_KEY",
      { timeout: Math.max(1, DEADLINE_MS - (Date.now() - changed)) }
    );
    console.log(`c-fresh step 3: shown ${Date.now() - changed} ms after the request opened`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the issue's Conversation loads, then an ask and its live event update the count.
test("an ask for the reader raises the sidebar's number on the ask's event", async ({
  browser,
}) => {
  test.setTimeout(40_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fresh number" });
  const asker = writer("fresh-asker", "Asker");
  await createAsk(issue.key, { question: "Which branch goes first?" }, asker);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const frames = watchFrameTexts(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    const inbox = sidebarInbox(page);
    await expect(inbox).toHaveText(/^Inbox\s*1$/);
    const changed = Date.now();
    const ask = await createAsk(issue.key, { question: "Which way do we go?" }, asker);
    await byDeadline(
      "step 4: the ask's event reaches the page",
      changed,
      DEADLINE_MS,
      () => frames.some((frame) => frame.includes(ask.id)),
      Boolean
    );
    await expect(inbox).toHaveText(/^Inbox\s*2$/, {
      timeout: Math.max(1, DEADLINE_MS - (Date.now() - changed)),
    });
    console.log(`c-fresh step 4: raised ${Date.now() - changed} ms after the ask was written`);
  } finally {
    await alice.close();
  }
});
