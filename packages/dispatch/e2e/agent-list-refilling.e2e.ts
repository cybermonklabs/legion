/** @stack real drives the fake Envoy listener's refusal states and asserts the page's reading of
 *  them */
import {
  agentRow,
  type FakeSession,
  pollAgentListEvery,
  setInterests,
  setListsState,
  setLiveSessions,
  spendPageTimeUntil,
} from "./agents";
import {
  baseUrl,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  getIssue,
  patchIssue,
  userHeaders,
} from "./api";
import { openAskRecipients } from "./ask-card";
import { agentsFollowing, openIssueDetails } from "./issue-details";
import { frontLiveView } from "./live-views";
import { openRefPicker } from "./ref-picker";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// A refused registry read cannot establish absence, whether it asked for states or the full list.
// The shared retry policy waits Retry-After plus jitter before reporting failure. The rows spend
// those waits on the page's clock (`untilRefilling`, `untilNotRefilling`, `untilShown`) rather
// than waiting them out.

const REFILLING = "The agent list is refilling. Try again in a moment.";
// The agent list's cadence on these rows' pages.
const ROW_POLL_MS = 1_000;
// The `Retry-After` these rows' refilling list carries.
const ROW_RETRY_AFTER_SECONDS = 1;
// The bound on Dispatch's answer taking up the rows' own `Retry-After`: it serves the listener's
// answer from a copy at most 5 s old (`routeRosterTTL`), and a margin for a loaded runner. An
// upper bound only: the poll passes as soon as the answer does.
const REFILL_TIMEOUT = 20_000;
// The bound on the two polling pages' reads in the row whose listener cannot answer: one poll
// (`ROW_POLL_MS`), the two half-second retries of the read it makes and a margin, measured from
// whenever the state flipped. That row spends this time on the page's clock before it reads them
// (`untilShown`), so what the bound is left to cover is the real round trips of the reads the
// jumps fire.
const POLL_TIMEOUT = 30_000;
const PLANNER_ROLE = "refill-planner";
const DOCUMENT_SLUG = "refill-notes";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/refill-planner",
  machine_id: "box-refill",
  roles: [PLANNER_ROLE],
  session_id: "refill-planner-session",
  title: "Planner (refill)",
};
/** The picker's row for that session, told from the role row beneath it: a row's accessible
 *  name is its words and the line under them, and a role's line names the session holding it,
 *  so the session's name alone matches both (`e2e/ref-picker.ts`). */
const plannerRow = new RegExp(`^${planner.title.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&")}`);
const watcher: FakeSession = {
  dir: "/srv/refill-watcher",
  machine_id: "box-refill",
  session_id: "refill-watcher-session",
  title: "Watcher (refill)",
};

interface RefillFixture {
  askId: string;
  issueKey: string;
}

/** One issue routed to the planner's role with an open ask the planner wrote (so the planner
 *  follows it), one project document, and the watcher subscribed to both. `sessions` is what the
 *  listener's list names while it answers. */
async function seedRefillFixture(sessions: FakeSession[]): Promise<RefillFixture> {
  await setLiveSessions(sessions);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refilling route" });
  await patchIssue(issue.key, { route: `role:${PLANNER_ROLE}` });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the refill?" },
    { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
  );
  await createProjectDocument("CORE", {
    content: "# Refill notes\n\nWho is listening.\n",
    name: "Refill notes",
  });
  await setInterests([
    {
      session_id: watcher.session_id,
      topics: [
        `notifications.dispatch.issue.${issue.key}.>`,
        `notifications.dispatch.document.CORE.${DOCUMENT_SLUG}.>`,
      ],
    },
  ]);
  return { askId: ask.id, issueKey: issue.key };
}

const livePath = `/agents/${planner.session_id}/live`;
const documentPath = `/projects/CORE/documents/${DOCUMENT_SLUG}`;

function refillingNotice(scope: Page | Locator): Locator {
  return scope.getByTestId("agent-list-refilling");
}

/** Moves the page's clock until `scope` shows the refilling notice: after a read's refusal and its
 *  two retries, or, on a page that polls the list, its next poll and those. */
async function untilRefilling(scope: Page | Locator): Promise<void> {
  await untilShown(refillingNotice(scope), "the refilling notice shows");
}

/** Moves the page's clock until `scope` shows no refilling notice: a polling page's next poll, or
 *  the retry it was waiting on, reads the complete list again. */
async function untilNotRefilling(scope: Page | Locator): Promise<void> {
  const notice = refillingNotice(scope);
  await spendPageTimeUntil(
    notice.page(),
    async () => (await notice.count()) === 0,
    "the refilling notice goes"
  );
}

/** Moves the page's clock until `locator` shows: how the row whose listener cannot answer waits
 *  for a view to say so - after its read's two half-second retries, or, on a page that polls the
 *  list, after its next poll and those - the page timers `untilRefilling` spends as well. */
async function untilShown(locator: Locator, message: string): Promise<void> {
  await spendPageTimeUntil(locator.page(), () => locator.isVisible(), message);
}

/** The planner's live view names its machine and its working directory, each in a part of the
 *  composer's footer (`AgentConversationPage`), scoped to the view in front because two live
 *  views can be mounted at once (`e2e/live-views.ts`). */
async function expectPlannerFacts(page: Page): Promise<void> {
  const footer = frontLiveView(page).getByTestId("agent-composer-footer");
  await expect(footer.getByTestId("agent-footer-machine")).toHaveText("box-refill");
  await expect(footer.getByTestId("agent-footer-dir")).toHaveText("/srv/refill-planner");
}

const STATES_READ = `/api/v1/agents/states?id=${planner.session_id}&id=${watcher.session_id}`;

async function agentsAnswer(path = "/api/v1/agents"): Promise<{
  code: unknown;
  retryAfter: string | null;
  status: number;
}> {
  const response = await fetch(new URL(path, baseUrl), {
    headers: await userHeaders(),
  });
  const body = (await response.json()) as { code?: unknown };
  return {
    code: body.code,
    retryAfter: response.headers.get("Retry-After"),
    status: response.status,
  };
}

/** No view on the page claims an agent is absent. Every assertion is a count of zero, so a caller
 *  first waits for what the page does say. The header's "⋯" menu draws its Agents following
 *  with a count only once the page's read of them has answered, so it is read with the menu
 *  open (`expectNoFollowingCount`). */
async function expectNoAbsenceClaim(page: Page): Promise<void> {
  await expect(page.getByText("No agents are connected.")).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Agents empty state" })).toHaveCount(0);
  await expect(page.getByText("No reference matches.")).toHaveCount(0);
  await expect(page.getByText(/may have ended/)).toHaveCount(0);
  await expect(page.getByRole("heading", { name: /^Reaches \d/ })).toHaveCount(0);
  await expect(page.getByRole("img", { exact: true, name: "Not running" })).toHaveCount(0);
  await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);
}

/** The header's "⋯" menu, opened: while the page's read of who follows the issue has not
 *  answered, it draws no Agents following and no count. */
async function expectNoFollowingCount(page: Page): Promise<void> {
  await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "More" }).click();
  await expect(page.locator("[data-issue-more-menu]")).toBeVisible();
  await expect(agentsFollowing(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
}

/** The header's "⋯" menu, opened, says `count` agents follow the issue. */
async function expectFollowing(page: Page, count: number): Promise<void> {
  await page.getByTestId("issue-header").getByRole("button", { exact: true, name: "More" }).click();
  await expect(agentsFollowing(page, count)).toBeVisible();
  await page.keyboard.press("Escape");
}

/** The page says nothing of an unreachable listener. */
async function expectNoUnreachableWording(page: Page): Promise<void> {
  await expect(page.getByText(/Envoy listener unreachable/)).toHaveCount(0);
  await expect(page.getByText(/Could not (load|refresh) agents/)).toHaveCount(0);
  await expect(page.getByTestId("agent-list-unreachable")).toHaveCount(0);
  await expect(page.getByTestId("issue-route-unknown")).toHaveCount(0);
}

/** The page says nothing of a refilling list. */
async function expectNoRefillingWording(page: Page): Promise<void> {
  await expect(refillingNotice(page)).toHaveCount(0);
  await expect(page.getByText(REFILLING)).toHaveCount(0);
  await expect(page.getByTestId("issue-route-refilling")).toHaveCount(0);
}

/** Opens the issue's Conversation and the header's Details, where the subscribers are. */
async function openIssueConversation(page: Page, issueKey: string): Promise<void> {
  await page.goto(`/issues/${issueKey}/conversation`);
  await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
  await openIssueDetails(page);
}

/** Opens the issue composer's reference picker afresh. Opening it reads the agent list again
 *  (`useRefPicker`), so a list that changed since the last open is the one shown. */
async function openReferencePicker(page: Page): Promise<Locator> {
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await field.fill("");
  return openRefPicker(field, "@");
}

/** The ask's Reaches list, which the chevron beside its asker's name opens in a popover on its
 *  card: opened, and answered. */
async function askRecipients(page: Page, askId: string): Promise<Locator> {
  return openAskRecipients(page.getByTestId(`ask-${askId}`));
}

async function openProjectList(page: Page, issueKey: string): Promise<void> {
  await page.goto("/projects/CORE/issues");
  await expect(
    page
      .getByRole("table", { name: "Project issues table" })
      .locator(`[data-issue-row="${issueKey}"]`)
  ).toHaveCount(1);
}

async function openProjectBoard(page: Page, issueKey: string): Promise<void> {
  await page.getByRole("button", { name: "Board" }).click();
  await expect(page.locator(`[data-board-card="${issueKey}"]`)).toHaveCount(1);
}

/** Every refilling view a fresh page shows, after a reload or a first visit: the issue header's
 *  subscribers and route, the reference picker, the document's subscribers, the ask card's
 *  recipients, and the project list and board. */
async function expectFreshViewsRefilling(page: Page, fixture: RefillFixture): Promise<void> {
  await openIssueConversation(page, fixture.issueKey);
  // The issue's ask card shows its own recipients notice in the Conversation and the margin.
  const header = page.getByTestId("issue-header");
  await untilRefilling(header);
  await expect(refillingNotice(header)).toHaveText(REFILLING);
  await expect(refillingNotice(header)).toHaveAttribute("role", "status");
  await expectNoFollowingCount(page);
  await expect(page.getByTestId("issue-route-refilling")).toHaveText(
    `Route reach unknown: ${REFILLING}`
  );
  const suggestions = await openReferencePicker(page);
  await untilRefilling(suggestions);
  await expect(refillingNotice(suggestions)).toHaveText(REFILLING);
  await expectNoAbsenceClaim(page);
  await expectNoUnreachableWording(page);

  await page.goto(documentPath);
  await untilRefilling(page);
  await expect(refillingNotice(page)).toHaveText(REFILLING);
  await expect(page.getByRole("region", { name: "Subscribed agents" })).toHaveCount(0);
  await expectNoAbsenceClaim(page);
  await expectNoUnreachableWording(page);

  await page.goto("/");
  const recipients = await askRecipients(page, fixture.askId);
  await untilRefilling(recipients);
  await expect(refillingNotice(recipients)).toHaveText(REFILLING);
  await expect(
    recipients
      .getByRole("list", { name: "Followers" })
      .getByRole("img", { exact: true, name: "Running state unknown" })
  ).toHaveCount(1);
  await expectNoAbsenceClaim(page);
  await expectNoUnreachableWording(page);

  await openProjectList(page, fixture.issueKey);
  await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);
  await openProjectBoard(page, fixture.issueKey);
  await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);
}

// SLOW(>=2s): it seeds an issue, an ask and a document, signs in and makes a dozen loads across
// four pages, reading the views before the list refills and after it recovers, and every view,
// the project list and board too, while it refills; it moves the page's clock through each poll
// and retry until the view shows the change.
test("a list that starts refilling after a complete read claims no agent absent, and recovers", async ({
  browser,
}) => {
  // Four pages and a dozen loads of them, each a few seconds' work on a busy machine; the waits
  // on the agent list are page timers the clock spends, so they cost this deadline only the real
  // round trips of the reads they wait on and the short pauses between two readings of the page
  // (`spendPageTimeUntil`, `e2e/agents.ts`).
  test.setTimeout(120_000);
  const fixture = await seedRefillFixture([planner, watcher]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    // The clock is the context's, so all four pages below share it, and moving it for one moves
    // the timers of each: the polling pages' polls as much as the fresh page's retries.
    await alice.clock.install();
    // A complete read: every view names the agents and counts what it reaches.
    const agentsPage = await alice.newPage();
    await agentsPage.goto("/agents");
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    await expectNoRefillingWording(agentsPage);

    const livePage = await alice.newPage();
    await livePage.goto(livePath);
    await expectPlannerFacts(livePage);
    await expectNoRefillingWording(livePage);

    const issuePage = await alice.newPage();
    await openIssueConversation(issuePage, fixture.issueKey);
    await expectFollowing(issuePage, 1);
    await expect(issuePage.getByTestId("issue-route-unknown")).toHaveCount(0);
    await expect(issuePage.getByTestId("issue-route-unreachable")).toHaveCount(0);
    const before = await openReferencePicker(issuePage);
    await expect(before.getByRole("option", { name: plannerRow })).toBeVisible();
    await expectNoRefillingWording(issuePage);

    const page = await alice.newPage();
    await page.goto(documentPath);
    const subscribed = page.getByRole("region", { name: "Subscribed agents" });
    await expect(subscribed.getByText(watcher.title, { exact: true })).toBeVisible();
    await expect(subscribed.getByRole("img", { exact: true, name: "Running" })).toHaveCount(1);
    await page.goto("/");
    const recipients = await askRecipients(page, fixture.askId);
    await expect(recipients).toContainText("Reaches 2");

    await setListsState("refilling", { retryAfterSeconds: ROW_RETRY_AFTER_SECONDS });

    // The open composer reads the list again as its suggestions open: the rows it had stay, and
    // the refilling notice stands where the agent and role rows are read from.
    const during = await openReferencePicker(issuePage);
    await untilRefilling(during);
    await expect(refillingNotice(during)).toHaveText(REFILLING);
    await expect(during.getByRole("option", { name: plannerRow })).toBeVisible();
    await expect(issuePage.getByText("No reference matches.")).toHaveCount(0);

    await expectFreshViewsRefilling(page, fixture);

    // The two polling pages refreshed in place: rows and details from the complete read stay,
    // under the refilling notice, and nothing reads as gone or unreachable.
    await untilRefilling(agentsPage);
    await expect(refillingNotice(agentsPage)).toHaveText(REFILLING);
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    await expect(agentsPage.getByRole("alert")).toHaveCount(0);
    await expectNoAbsenceClaim(agentsPage);
    await expectNoUnreachableWording(agentsPage);
    await untilRefilling(livePage);
    await expect(refillingNotice(livePage)).toHaveText(REFILLING);
    await expectPlannerFacts(livePage);
    await expectNoAbsenceClaim(livePage);
    await expectNoUnreachableWording(livePage);

    // The ask card read while the list refilled is the one a Retry brings back.
    await page.goto("/");
    const refilled = await askRecipients(page, fixture.askId);
    await untilRefilling(refilled);
    await expect(refillingNotice(refilled)).toHaveText(REFILLING);

    await setListsState("ok");

    // Recovery: the polls take the complete read back, and a Retry or a reload counts again.
    await untilNotRefilling(agentsPage);
    await expect(refillingNotice(agentsPage)).toHaveCount(0);
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    await untilNotRefilling(livePage);
    await expect(refillingNotice(livePage)).toHaveCount(0);
    await expectPlannerFacts(livePage);

    await openIssueConversation(issuePage, fixture.issueKey);
    await expectFollowing(issuePage, 1);
    await expect(issuePage.getByTestId("issue-route-refilling")).toHaveCount(0);
    await expect(issuePage.getByTestId("issue-route-unknown")).toHaveCount(0);
    await expect(
      (await openReferencePicker(issuePage)).getByRole("option", { name: plannerRow })
    ).toBeVisible();
    await expectNoRefillingWording(issuePage);

    await refilled.getByRole("button", { name: "Retry" }).click();
    await expect(refilled).toContainText("Reaches 2");
    await expectNoRefillingWording(page);

    await page.goto(documentPath);
    await expect(
      page
        .getByRole("region", { name: "Subscribed agents" })
        .getByRole("img", { exact: true, name: "Running" })
    ).toHaveCount(1);
    await expectNoRefillingWording(page);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue, an ask and a document, signs in and makes ten loads across four
// pages, reading each view on the complete empty list and again while it refills; it moves the
// page's clock through each poll and retry until the view shows the refilling notice.
test("an empty list that starts refilling never says nobody is connected", async ({ browser }) => {
  // Four pages and ten loads of them, each a few seconds' work on a busy machine; the waits on
  // the agent list are page timers the clock spends, so they cost this deadline only the real
  // round trips of the reads they wait on and the short pauses between two readings of the page
  // (`spendPageTimeUntil`, `e2e/agents.ts`).
  test.setTimeout(120_000);
  const fixture = await seedRefillFixture([]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    // The clock is the context's, so all four pages below share it, and moving it for one moves
    // the timers of each: the polling pages' polls as much as the fresh page's retries.
    await alice.clock.install();
    // A complete, empty read is a true absence, and each view says so.
    const agentsPage = await alice.newPage();
    await agentsPage.goto("/agents");
    await expect(agentsPage.getByRole("region", { name: "Agents empty state" })).toHaveText(
      "No agents are connected."
    );

    const livePage = await alice.newPage();
    await livePage.goto(livePath);
    await expect(
      livePage.getByText("Not in the live session list — it may have ended.")
    ).toBeVisible();

    const issuePage = await alice.newPage();
    await openIssueConversation(issuePage, fixture.issueKey);
    await expectFollowing(issuePage, 1);
    // The head says a route that reaches nobody in the design's sentence (11.1 row 7).
    await expect(issuePage.getByTestId("issue-route-unreachable")).toContainText(
      "Messages on this issue reach nobody"
    );
    const before = await openReferencePicker(issuePage);
    // A complete, empty list: the picker offers no agent and no role of its own, and says
    // nothing about a list it could not read.
    await expect(before.getByRole("option", { name: plannerRow })).toHaveCount(0);
    await expect(refillingNotice(before)).toHaveCount(0);

    const page = await alice.newPage();
    await page.goto(documentPath);
    await expect(
      page
        .getByRole("region", { name: "Subscribed agents" })
        .getByRole("img", { exact: true, name: "Not running" })
    ).toHaveCount(1);
    await page.goto("/");
    const recipients = await askRecipients(page, fixture.askId);
    await expect(recipients).toContainText("Reaches 2");
    await expect(recipients.getByRole("img", { exact: true, name: "Not running" })).toHaveCount(2);
    await openProjectList(page, fixture.issueKey);
    await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(1);
    await openProjectBoard(page, fixture.issueKey);
    await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(1);
    // The view choice is remembered; the refilling pass opens the List first, as here.
    await page.getByRole("button", { name: "List" }).click();

    await setListsState("refilling", { retryAfterSeconds: ROW_RETRY_AFTER_SECONDS });

    const during = await openReferencePicker(issuePage);
    await untilRefilling(during);
    await expect(refillingNotice(during)).toHaveText(REFILLING);
    await expect(issuePage.getByText("No reference matches.")).toHaveCount(0);

    await expectFreshViewsRefilling(page, fixture);

    await untilRefilling(agentsPage);
    await expect(refillingNotice(agentsPage)).toHaveText(REFILLING);
    await expect(agentsPage.getByRole("alert")).toHaveCount(0);
    await expectNoAbsenceClaim(agentsPage);
    await expectNoUnreachableWording(agentsPage);
    await untilRefilling(livePage);
    await expect(refillingNotice(livePage)).toHaveText(REFILLING);
    await expectNoAbsenceClaim(livePage);
    await expectNoUnreachableWording(livePage);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue, an ask and a document, polls the server's agent list until its
// copy of the listener's answer, up to 5 s old, carries the new Retry-After, then signs in and
// makes six loads, moving the page's clock through each read's retries until each view says the
// list is refilling.
test("a listener refilling from the first read shows every view refilling", async ({ browser }) => {
  const fixture = await seedRefillFixture([planner, watcher]);
  // The harness disables roster caching, so changing Retry-After reaches the next read rather
  // than waiting out the production cache's five-second TTL.
  await setListsState("refilling");
  const refusedFirst = { code: "ENVOY_REFILLING", retryAfter: "5", status: 503 };
  expect(await agentsAnswer()).toEqual(refusedFirst);
  expect(await agentsAnswer(STATES_READ)).toEqual(refusedFirst);
  await setListsState("refilling", { retryAfterSeconds: ROW_RETRY_AFTER_SECONDS });
  const refused = {
    code: "ENVOY_REFILLING",
    retryAfter: String(ROW_RETRY_AFTER_SECONDS),
    status: 503,
  };
  await expect.poll(() => agentsAnswer(), { timeout: REFILL_TIMEOUT }).toEqual(refused);
  expect(await agentsAnswer(STATES_READ)).toEqual(refused);
  expect(await getIssue(fixture.issueKey)).toMatchObject({
    route_status: "unknown",
    route_status_reason: "refilling",
  });
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/agents");
    await untilRefilling(page);
    await expect(refillingNotice(page)).toHaveText(REFILLING);
    await expect(page.getByRole("heading", { name: "Agents", level: 1 })).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);
    await expectNoAbsenceClaim(page);
    await expectNoUnreachableWording(page);

    await page.goto(livePath);
    await untilRefilling(page);
    await expect(refillingNotice(page)).toHaveText(REFILLING);
    await expect(page.getByTestId("agent-list-loading")).toHaveCount(0);
    await expectNoAbsenceClaim(page);
    await expectNoUnreachableWording(page);

    await expectFreshViewsRefilling(page, fixture);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an issue, an ask and a document, signs in and makes eight loads across
// three pages, moving the page's clock through each read's two retries, and each polling page's
// next poll, until every view says the listener is unreachable.
test("a listener that cannot answer reads as unreachable on every view, never as refilling", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const fixture = await seedRefillFixture([planner, watcher]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    // The clock is the context's, so all three pages below share it, and moving it for one moves
    // the timers of each: the polling pages' polls as much as the fresh page's retries.
    await alice.clock.install();
    const agentsPage = await alice.newPage();
    await agentsPage.goto("/agents");
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    const livePage = await alice.newPage();
    await livePage.goto(livePath);
    await expectPlannerFacts(livePage);

    await setListsState("down");
    const unavailable = { code: "ENVOY_UNAVAILABLE", retryAfter: null, status: 503 };
    expect(await agentsAnswer()).toEqual(unavailable);
    expect(await agentsAnswer(STATES_READ)).toEqual(unavailable);
    expect(await getIssue(fixture.issueKey)).toMatchObject({
      route_status: "unknown",
      route_status_reason: "unreachable",
    });

    const page = await alice.newPage();
    await page.goto("/agents");
    const couldNotLoad = page.getByText(/^Could not load agents: /);
    await untilShown(couldNotLoad, "the Agents page says it could not load the agents");
    await expect(couldNotLoad).toBeVisible();
    await expectNoRefillingWording(page);
    await expectNoAbsenceClaim(page);

    await page.goto(livePath);
    const unreachable = page.getByTestId("agent-list-unreachable");
    await untilShown(unreachable, "the live view says the listener is unreachable");
    await expect(unreachable).toHaveText(
      "Could not check the live session list — Envoy listener unreachable."
    );
    await expectNoRefillingWording(page);
    await expectNoAbsenceClaim(page);

    await openIssueConversation(page, fixture.issueKey);
    const issueSubscribers = page
      .getByRole("alert")
      .filter({ hasText: "Subscribed agents unavailable — Envoy listener unreachable." });
    await untilShown(issueSubscribers, "the issue says its subscribed agents are unavailable");
    await expect(issueSubscribers).toBeVisible();
    await expectNoFollowingCount(page);
    await expect(page.getByTestId("issue-route-unknown")).toHaveText("Route reach unknown");
    const suggestions = await openReferencePicker(page);
    const suggestionsUnreachable = suggestions.getByTestId("agent-list-unreachable");
    await untilShown(
      suggestionsUnreachable,
      "the reference picker says the listener is unreachable"
    );
    await expect(suggestionsUnreachable).toHaveText(
      "Could not load live agents — Envoy listener unreachable."
    );
    await expectNoRefillingWording(page);
    await expectNoAbsenceClaim(page);

    await page.goto(documentPath);
    const documentSubscribers = page
      .getByRole("alert")
      .filter({ hasText: "Subscribed agents unavailable — Envoy listener unreachable." });
    await untilShown(
      documentSubscribers,
      "the document says its subscribed agents are unavailable"
    );
    await expect(documentSubscribers).toBeVisible();
    await expectNoRefillingWording(page);
    await expectNoAbsenceClaim(page);

    await page.goto("/");
    const recipients = await askRecipients(page, fixture.askId);
    const askSubscribers = recipients
      .getByRole("alert")
      .filter({ hasText: "Subscribers unavailable — Envoy listener unreachable." });
    await untilShown(askSubscribers, "the ask card says its subscribers are unavailable");
    await expect(askSubscribers).toBeVisible();
    await expect(
      recipients
        .getByRole("list", { name: "Followers" })
        .getByRole("img", { exact: true, name: "Running state unknown" })
    ).toHaveCount(1);
    await expectNoRefillingWording(page);
    await expectNoAbsenceClaim(page);

    await openProjectList(page, fixture.issueKey);
    await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);
    await openProjectBoard(page, fixture.issueKey);
    await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);

    // The polling pages refreshed in place: they keep the rows they had and say the refresh
    // failed, not that the list is refilling. Each says so after its next poll (`ROW_POLL_MS`) and
    // that read's two retries, which the clock is moved through.
    await untilShown(
      agentsPage.getByRole("alert").filter({ hasText: /^Could not refresh agents: / }),
      "the Agents page's poll says it could not refresh"
    );
    await expect(agentsPage.getByRole("alert")).toHaveText(/^Could not refresh agents: /, {
      timeout: POLL_TIMEOUT,
    });
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    await expectNoRefillingWording(agentsPage);
    await expectNoAbsenceClaim(agentsPage);
    const liveUnreachable = livePage.getByTestId("agent-list-unreachable");
    await untilShown(liveUnreachable, "the live view's poll says the listener is unreachable");
    await expect(liveUnreachable).toBeVisible({
      timeout: POLL_TIMEOUT,
    });
    await expectPlannerFacts(livePage);
    await expectNoRefillingWording(livePage);
    await expectNoAbsenceClaim(livePage);
  } finally {
    await alice.close();
  }
});
