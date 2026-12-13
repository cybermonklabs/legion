/** @stack real listener registrations, broker requests and ask events change while the issue
 *  page is open, and the live socket brings each change to it */
import { agentIn, messageTurn, writer } from "./agent-name";
import { type FakeSession, setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
import {
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { drawer } from "./inbox-drawer";
import { sidebarInbox } from "./inbox-threads";
import { contentsPane, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { byDeadline, listFrames } from "./list-views";
import { watchFrameTexts } from "./live-socket-watch";
import { openInboxDrawer } from "./pick-writes";
import { activeRosterViews, rosterSubscribes } from "./poll-cut-views";
import { navigateInApp } from "./sends";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

// Each row's bound: what the write changed shows on the page within 25 s of it.
const DEADLINE_MS = 25_000;

/** `outline` opens the new issue page at 1440 px, where its Contents pane is drawn. */
async function openIssuePage(
  browser: Browser,
  path: string,
  { outline = false }: { readonly outline?: boolean } = {}
) {
  const alice = await asUser(browser, "alice");
  if (outline) await withIssuePage(alice, "alice");
  const page = await alice.newPage();
  if (outline) await page.setViewportSize(viewportAt(1440));
  const frames = listFrames(page);
  await page.goto(path);
  await byDeadline(
    "UNKNOWN: the issue's scoped agents snapshot",
    Date.now(),
    30_000,
    () => frames.of("agents").filter(({ frame }) => frame.type === "snapshot").length,
    (count) => count > 0
  );
  return { alice, frames, page };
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

/**
 * An issue whose spec's summary cites a comment `citer` wrote on another issue, and a comment
 * `commenter` wrote on the issue itself, whose address is the route a row moves to. With no view
 * on, only the Contents pane draws the summary, under "In short", and the outline draws no row of
 * it (`spec-summary.ts`); the cited comment is on another issue, so the page draws no byline of
 * it. So the summary's line is all of the page that names `citer`.
 */
async function seedCitation(citer: FakeSession, commenter: FakeSession) {
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([citer, commenter]);
  const cited = await createIssue({ project: "CORE", title: "Cited review" });
  const review = await createComment(
    cited.key,
    { body: "The review is done." },
    writer(citer.session_id, citer.title)
  );
  const issue = await createIssue({
    project: "CORE",
    spec: `:::callout{#summary kind="note"}\nThe rollout waits on dispatch://${cited.key}/comment/${review.id}.\n:::\n`,
    title: "Fresh citation",
  });
  const comment = await createComment(
    issue.key,
    { body: "Picking this up." },
    writer(commenter.session_id, commenter.title)
  );
  return { citedKey: cited.key, commentId: comment.id, issueKey: issue.key };
}

// The move is inside one issue page, so the Contents pane stays mounted, and its line is all of the
// page that names the cited author: only its names keep the author in the page's scoped agents
// view across the move.
// SLOW(>=2s): the new issue page's Conversation loaded, a move to one of its comments, and a
// listener refresh delivered by the agents view.
test("a citation line kept across a move inside the issue page shows its author's new title within 25 s", async ({
  browser,
}) => {
  const citer: FakeSession = {
    capabilities: ["aside", "btw"],
    session_id: "fresh-citer",
    title: "Release reviewer",
  };
  const commenter: FakeSession = {
    capabilities: ["aside", "btw"],
    session_id: "fresh-commenter",
    title: "Commenter",
  };
  const renamed = "Rollout checker";
  const { citedKey, commentId, issueKey } = await seedCitation(citer, commenter);
  const { alice, frames, page } = await openIssuePage(browser, `/issues/${issueKey}/conversation`, {
    outline: true,
  });
  const scopedIds = () =>
    activeRosterViews(frames).flatMap(({ view }) =>
      "query" in view ? new URLSearchParams(view.query).getAll("id") : []
    );
  try {
    // The summary's sentences, which `IssueThreeThings` draws from the page's names
    // (`useIssueNames`) and keeps while those stand.
    const sentences = contentsPane(page)
      .getByTestId("issue-three-things")
      .locator("li [data-author-text]");
    const citing = (title: string) =>
      sentences.filter({ hasText: `${citedKey} · comment by ${title}` });
    await expect(
      citing(citer.title),
      "step 5: the summary's line does not name S by its title"
    ).toHaveCount(1);
    await byDeadline(
      "UNKNOWN: step 5: the page's scoped agents views name S",
      Date.now(),
      10_000,
      scopedIds,
      (ids) => ids.includes(citer.session_id)
    );

    const moved = frames.sockets.sent.length;
    const commentPath = `/issues/${issueKey}/comments/${commentId}`;
    await navigateInApp(page, commentPath);
    await expect(page).toHaveURL(new RegExp(`${commentPath}$`));
    await expect(citing(citer.title), "step 5: the move took the line off the page").toHaveCount(1);
    await expect(
      agentIn(page.locator("body"), citer.session_id),
      "step 5: the page draws S as an agent"
    ).toHaveCount(0);
    await expect(
      page.getByText(citer.title),
      "step 5: the page draws S's title outside the line"
    ).toHaveCount(1);

    const changed = Date.now();
    await setLiveSessions([{ ...citer, title: renamed }, commenter]);
    await byDeadline(
      "step 5: S's new title reaches the page's agents view",
      changed,
      DEADLINE_MS,
      () => frames.body("agents"),
      (body) =>
        body !== undefined &&
        "agents" in body &&
        body.agents.some((row) => row.session_id === citer.session_id && row.title === renamed)
    );
    await expect(citing(renamed), "step 5: the line does not show S's new title").toHaveCount(1, {
      timeout: Math.max(1, DEADLINE_MS - (Date.now() - changed)),
    });
    await expect(citing(citer.title)).toHaveCount(0);
    const afterMove = rosterSubscribes(frames, moved).flatMap(({ view }) =>
      "query" in view ? [view.query] : []
    );
    console.log(
      `c-fresh step 5: shown ${Date.now() - changed} ms after the rename\n${afterMove.join("\n")}`
    );
    expect(
      afterMove.filter(
        (query) => !new URLSearchParams(query).getAll("id").includes(citer.session_id)
      ),
      "step 5: a scoped agents view subscribed after the move does not name S"
    ).toEqual([]);
    expect(scopedIds(), "step 5: the page's scoped agents views after the move").toContain(
      citer.session_id
    );
  } finally {
    await alice.close();
  }
});
