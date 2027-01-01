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
import { openCardRecipients } from "./ask-card";
import { openIssueDetails } from "./issue-details";
import { frontLiveView } from "./live-views";
import { openRefPicker } from "./ref-picker";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const REFILLING = "The agent list is refilling. Try again in a moment.";
const ROW_POLL_MS = 1_000;
const ROW_RETRY_AFTER_SECONDS = 1;
const REFILL_TIMEOUT = 20_000;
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

async function untilRefilling(scope: Page | Locator): Promise<void> {
  await untilShown(refillingNotice(scope), "the refilling notice shows");
}

async function untilNotRefilling(scope: Page | Locator): Promise<void> {
  const notice = refillingNotice(scope);
  await spendPageTimeUntil(
    notice.page(),
    async () => (await notice.count()) === 0,
    "the refilling notice goes"
  );
}

async function untilShown(locator: Locator, message: string): Promise<void> {
  await spendPageTimeUntil(locator.page(), () => locator.isVisible(), message);
}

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

async function expectNoAbsenceClaim(page: Page): Promise<void> {
  await expect(page.getByText("No agents are connected.")).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Agents empty state" })).toHaveCount(0);
  await expect(page.getByText("No reference matches.")).toHaveCount(0);
  await expect(page.getByText(/may have ended/)).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Subscribers: \d/ })).toHaveCount(0);
  await expect(page.getByText(/^Reaches \d/)).toHaveCount(0);
  await expect(page.getByRole("img", { exact: true, name: "Not running" })).toHaveCount(0);
  await expect(page.getByTestId("issue-route-unreachable")).toHaveCount(0);
  await expect(page.getByTestId("issue-details-route-unreachable")).toHaveCount(0);
}

async function expectNoUnreachableWording(page: Page): Promise<void> {
  await expect(page.getByText(/Envoy listener unreachable/)).toHaveCount(0);
  await expect(page.getByText(/Could not (load|refresh) agents/)).toHaveCount(0);
  await expect(page.getByTestId("agent-list-unreachable")).toHaveCount(0);
  await expect(page.getByTestId("issue-route-unknown")).toHaveCount(0);
}

async function expectNoRefillingWording(page: Page): Promise<void> {
  await expect(refillingNotice(page)).toHaveCount(0);
  await expect(page.getByText(REFILLING)).toHaveCount(0);
  await expect(page.getByTestId("issue-route-refilling")).toHaveCount(0);
}

async function openIssueConversation(page: Page, issueKey: string): Promise<void> {
  await page.goto(`/issues/${issueKey}/conversation`);
  await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
  await openIssueDetails(page);
}

async function openReferencePicker(page: Page): Promise<Locator> {
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await field.fill("");
  return openRefPicker(field, "@");
}

async function askRecipients(page: Page, askId: string): Promise<Locator> {
  return openCardRecipients(page.getByTestId(`ask-${askId}`));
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

async function expectFreshViewsRefilling(page: Page, fixture: RefillFixture): Promise<void> {
  await openIssueConversation(page, fixture.issueKey);
  const header = page.getByTestId("issue-header");
  await untilRefilling(header);
  await expect(refillingNotice(header)).toHaveText(REFILLING);
  await expect(refillingNotice(header)).toHaveAttribute("role", "status");
  await expect(page.getByRole("button", { name: "Subscribers", exact: true })).toBeVisible();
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
test("a list that starts refilling after a complete read claims no agent absent, and recovers", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const fixture = await seedRefillFixture([planner, watcher]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    await alice.clock.install();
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
    await expect(issuePage.getByRole("button", { name: "Subscribers: 1" })).toBeVisible();
    await expect(issuePage.getByTestId("issue-route-unknown")).toHaveCount(0);
    await expect(issuePage.getByTestId("issue-details-route-unreachable")).toHaveCount(0);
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

    const during = await openReferencePicker(issuePage);
    await untilRefilling(during);
    await expect(refillingNotice(during)).toHaveText(REFILLING);
    await expect(during.getByRole("option", { name: plannerRow })).toBeVisible();
    await expect(issuePage.getByText("No reference matches.")).toHaveCount(0);

    await expectFreshViewsRefilling(page, fixture);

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

    await page.goto("/");
    const refilled = await askRecipients(page, fixture.askId);
    await untilRefilling(refilled);
    await expect(refillingNotice(refilled)).toHaveText(REFILLING);

    await setListsState("ok");

    await untilNotRefilling(agentsPage);
    await expect(refillingNotice(agentsPage)).toHaveCount(0);
    await expect(agentRow(agentsPage, planner.session_id)).toBeVisible();
    await untilNotRefilling(livePage);
    await expect(refillingNotice(livePage)).toHaveCount(0);
    await expectPlannerFacts(livePage);

    await openIssueConversation(issuePage, fixture.issueKey);
    await expect(issuePage.getByRole("button", { name: "Subscribers: 1" })).toBeVisible();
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
test("an empty list that starts refilling never says nobody is connected", async ({ browser }) => {
  test.setTimeout(120_000);
  const fixture = await seedRefillFixture([]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
    await alice.clock.install();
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
    await expect(issuePage.getByRole("button", { name: "Subscribers: 1" })).toBeVisible();
    await expect(issuePage.getByTestId("issue-details-route-unreachable")).toContainText(
      "Nobody holds it right now"
    );
    const before = await openReferencePicker(issuePage);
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
test("a listener refilling from the first read shows every view refilling", async ({ browser }) => {
  const fixture = await seedRefillFixture([planner, watcher]);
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
test("a listener that cannot answer reads as unreachable on every view, never as refilling", async ({
  browser,
}) => {
  test.setTimeout(150_000);
  const fixture = await seedRefillFixture([planner, watcher]);
  const alice = await asUser(browser, "alice");
  await pollAgentListEvery(alice, ROW_POLL_MS);
  try {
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
    await expect(page.getByRole("button", { name: "Subscribers", exact: true })).toBeVisible();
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
