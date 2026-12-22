/** @stack real the sessions are the fake Envoy's registrations and the credential request the fake
 *  broker's pending one, each changed while the issue page is open, and the ask a session writes
 *  reaches the page as the live socket's event */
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
import { openedTurnThread } from "./editor";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { drawer } from "./inbox-drawer";
import { sidebarInbox } from "./inbox-threads";
import { contentsPane, viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { watchFrameTexts } from "./live-socket-watch";
import { openInboxDrawer } from "./pick-writes";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";
import {
  CREDENTIALS,
  describeReads,
  failureSince,
  moveClockUntil,
  moveClockUntilAnswers,
  pageNow,
  recordWireReads,
  STATES,
  someAnswers,
  type WireReads,
} from "./wire-reads";

// Change each source just after its read answers to measure the worst case for a poll.
// Deadlines use the page's clock, so moving that clock does not shorten the measured wait.

/** Each change's deadline, the check's 25 s, on the page's clock. */
const DEADLINE_MS = 25_000;
/** How far a row moves the page's clock between two looks: a third of the shell's 15 s polls, so
 *  a drawing is read at most this late. */
const STEP_MS = 5_000;

/** Opens `path` as alice, on the page's own clock, with its reads recorded from before the load.
 *  `outline` opens the new issue page at 1440 px, where its Contents pane is drawn. */
async function openIssuePage(
  browser: Browser,
  path: string,
  { outline = false }: { readonly outline?: boolean } = {}
): Promise<{ alice: BrowserContext; page: Page; reads: WireReads }> {
  const alice = await asUser(browser, "alice");
  if (outline) await withIssuePage(alice, "alice");
  const page = await alice.newPage();
  if (outline) await page.setViewportSize(viewportAt(1440));
  await page.clock.install();
  const reads = await recordWireReads(page);
  await page.goto(path);
  return { alice, page, reads };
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
    // The message's card draws its agent once its thread is open.
    const turn = agentIn(await openedTurnThread(page, messageTurn(page, messageId)), newcomer);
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
        failure: failureSince(reads, {
          change,
          pathname: STATES,
          step: "step 1: the new agent's name does not show",
          withinMs: DEADLINE_MS,
        }),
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
        failure: failureSince(reads, {
          change,
          pathname: STATES,
          step: "step 2: the agent's shown state does not change",
          withinMs: DEADLINE_MS,
        }),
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
        failure: failureSince(reads, {
          change,
          pathname: CREDENTIALS,
          step: "step 3: the request does not show in the drawer",
          withinMs: DEADLINE_MS,
        }),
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
  const asker = writer("fresh-asker", "Asker");
  // One ask waits on the reader before the page loads, so the number the page draws first is the
  // count read's own answer, and the ask below is written after that answer.
  await createAsk(issue.key, { question: "Which branch goes first?" }, asker);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const frames = watchFrameTexts(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    const inbox = sidebarInbox(page);
    await expect(inbox, "step 4: the sidebar's number before the ask").toHaveText(/^Inbox\s*1$/);

    // The count reads poll nothing, so only the ask's event can raise the number.
    const from = await pageNow(page);
    const ask = await createAsk(issue.key, { question: "Which way do we go?" }, asker);
    await expect
      .poll(() => frames.some((frame) => frame.includes(ask.id)), {
        message: "step 4: the ask's event never reached the page",
      })
      .toBe(true);
    await expect(inbox, "step 4: the sidebar's number on the ask's event").toHaveText(
      /^Inbox\s*2$/
    );
    const took = (await pageNow(page)) - from;
    console.log(`c-fresh step 4: raised ${took} ms after the ask was written`);
    expect(took, "step 4: the number rose within 25 s of the ask").toBeLessThanOrEqual(DEADLINE_MS);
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

// The move is inside one issue page, so the Contents pane stays mounted and its line is drawn
// again only where the page's names change: the move starts a naming generation, whose names
// alone keep the cited author in the page's states reads.
// SLOW(>=2s): the new issue page's Conversation loaded, a move to one of its comments, and polls
// moved on the page's clock.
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
  const { alice, page, reads } = await openIssuePage(browser, `/issues/${issueKey}/conversation`, {
    outline: true,
  });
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
    await reads.waitForAnswers(STATES, 1, 0, "step 5: the page's states reads");

    const moved = reads.mark();
    const commentPath = `/issues/${issueKey}/comments/${commentId}`;
    await navigateInApp(page, commentPath);
    await expect(page).toHaveURL(new RegExp(`${commentPath}$`));
    await moveClockUntilAnswers(page, reads, {
      after: moved,
      count: 1,
      pathname: STATES,
      stepMs: STEP_MS,
      what: "step 5: a states read after the move",
      // Two of the shell's 15 s polls.
      withinMs: 30_000,
    });
    await expect(citing(citer.title), "step 5: the move took the line off the page").toHaveCount(1);
    await expect(
      agentIn(page.locator("body"), citer.session_id),
      "step 5: the page draws S as an agent"
    ).toHaveCount(0);
    await expect(
      page.getByText(citer.title),
      "step 5: the page draws S's title outside the line"
    ).toHaveCount(1);

    const change = reads.mark();
    await setLiveSessions([{ ...citer, title: renamed }, commenter]);
    const took = await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change,
          pathname: STATES,
          step: "step 5: the line does not show S's new title",
          withinMs: DEADLINE_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () =>
        (await settledState("the citation line", [
          ["renamed", citing(renamed)],
          ["before", citing(citer.title)],
        ])) === "renamed"
    );
    const afterMove = someAnswers(
      reads.sent(STATES, moved),
      "step 5: the states reads after the move"
    );
    console.log(`c-fresh step 5: shown ${took} ms after the rename\n${describeReads(afterMove)}`);
    expect(
      describeReads(
        afterMove.filter((read) => !read.url.searchParams.getAll("id").includes(citer.session_id))
      ),
      `step 5: a states read after the move does not name S:\n${describeReads(afterMove)}`
    ).toBe("none");
  } finally {
    await alice.close();
  }
});
