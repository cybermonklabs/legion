/** @stack real asserts the fake Envoy's state across resets; status writes re-read; writes
 *  persisted and re-read */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { repoControlName, repoTextControlName } from "../web/src/features/issue/RepoControl";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { NOT_OWNER_NAME } from "../web/src/theme/settings-classes";
import { getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  editAsk,
  getIssue,
  getIssueEvents,
  mintAgentToken,
  patchIssue,
  putProjectDefaultRepository,
} from "./api";
import { recordClipboard } from "./clipboard";
import { setDefaultFont } from "./default-font";
import { needsYouCards } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { focusHolder } from "./focus";
import { nextFrames } from "./frames";
import { untilRoutesSeeRequests } from "./held-press";
import { closeDetails, detailsControl, gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow, openAgentsFollowing, pinsList, propertyGroup, rowValue } from "./issue-page-h";
import { childrenSection } from "./issue-page-i";
import { historyPanel } from "./issue-page-m";
import { actionsControl, actionsMenu, issueHeader, waitingCount } from "./issue-page-p";
import { expectView, viewPanel } from "./issue-views";
import { pressChord } from "./keyboard";
import { watchWrites } from "./keyed-writes";
import { resetDatabase } from "./reset";
import { safariPress } from "./safari-press";
import { clearIssueCreator } from "./seed";
import { type Browser, expect, type Locator, test } from "./test";
import { expectQueriesSettled, issueAskReads, watchApiRequests } from "./traffic";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

async function expectOptions(options: Locator, rows: readonly string[]): Promise<void> {
  await expect
    .poll(() =>
      options.evaluateAll((all) =>
        all.map((option) =>
          `${option.querySelector('svg[data-icon="check"]') === null ? "" : "✓"}${option.textContent ?? ""}`
            .replace(/\s+/g, " ")
            .trim()
        )
      )
    )
    .toEqual(rows);
}

test("database reset clears fake Envoy subscribers before the next issue", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const staleIssue = await createIssue({ project: "CORE", title: "Stale subscriber" });
  await setLiveSessions([{ session_id: "stale-session", title: "Stale session" }]);
  await setInterests([
    {
      session_id: "stale-session",
      topics: [
        `notifications.dispatch.issue.${staleIssue.key}`,
        `notifications.dispatch.issue.${staleIssue.key}.>`,
      ],
    },
  ]);
  await resetDatabase();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "No stale subscriber" });
  expect(issue.key).toBe(staleIssue.key);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}`);
    const subscribers = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v2/issues/${issue.key}/subscribers`
    );
    await actionsControl(page).click();
    const agentsFollowing = actionsMenu(page)
      .getByRole("menuitem")
      .filter({ hasText: CONTROL_LABELS.agents_following });
    await agentsFollowing.click();
    expect((await subscribers).status()).toBe(200);
    await expect(
      issueHeader(page).getByRole("region", { exact: true, name: "Subscribed agents" })
    ).toHaveCount(0);
    await actionsControl(page).click();
    await expect(agentsFollowing).toHaveText(`${CONTROL_LABELS.agents_following} (0)`);
  } finally {
    await context.close();
  }
});

test("the head closes an issue and reopens it into Backlog", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Close from the header" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/issues/${issue.key}`);
    const close = page.getByRole("button", { name: "Close issue" });
    await expect(close).toBeVisible();
    const closing = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await close.click();
    expect((await closing).status()).toBe(200);
    const closedNotice = issueHeader(page).locator("p", { hasText: STATE_LINES.closed });
    await expect(closedNotice).toBeVisible();
    const reopen = issueHeader(page).getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.reopen_into_backlog,
    });
    await expect(reopen).toBeVisible();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        closed_at: expect.any(String),
        status: "done",
      });

    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await expect(page.getByRole("region", { name: "Done (collapsed)" })).toContainText("1");
    await page.getByRole("button", { name: "Show Icebox and Done" }).click();
    const done = page.getByRole("region", { name: "Done", exact: true });
    await done.scrollIntoViewIfNeeded();
    await expect(
      done.getByRole("article", { name: `${issue.key} Close from the header` })
    ).toBeVisible();

    await page.goto(`/issues/${issue.key}`);
    const reopening = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await reopen.click();
    expect((await reopening).status()).toBe(200);
    await expect(closedNotice).toHaveCount(0);
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({ closed_at: null, status: "backlog" });

    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    const backlog = page.getByRole("region", { name: "Backlog" });
    await expect(
      backlog.getByRole("article", { name: `${issue.key} Close from the header` })
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

test("Details' Opened by names the session or the person who opened the issue, and None when no one is recorded", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([
    {
      session_id: "e2e-session",
      title: "chief of staff",
    },
  ]);
  const sessionIssue = await createIssue(
    { project: "CORE", title: "Session-authored issue" },
    session
  );
  const humanIssue = await createIssue({ project: "CORE", title: "Human-authored issue" });
  const historicalIssue = await createIssue({ project: "CORE", title: "Historical issue" });
  await clearIssueCreator(historicalIssue.key);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${sessionIssue.key}`);
    await openDetails(page);
    const openedBy = rowValue(detailsRow(page, PROPERTY_LABELS.opened_by));
    await expect(openedBy).toContainText("chief of staff");
    const sessionScreenshot = testInfo.outputPath("details-session-creator.png");
    await propertyGroup(page, "about").screenshot({ path: sessionScreenshot });
    await testInfo.attach("session-authored issue's Details", {
      contentType: "image/png",
      path: sessionScreenshot,
    });

    await gotoIssue(page, `/issues/${humanIssue.key}`);
    await openDetails(page);
    await expect(openedBy).toContainText("alice");
    const humanScreenshot = testInfo.outputPath("details-human-creator.png");
    await propertyGroup(page, "about").screenshot({ path: humanScreenshot });
    await testInfo.attach("human-authored issue's Details", {
      contentType: "image/png",
      path: humanScreenshot,
    });

    await gotoIssue(page, `/issues/${historicalIssue.key}`);
    await openDetails(page);
    await expect(openedBy).toHaveText(CONTROL_LABELS.none);
    const historicalScreenshot = testInfo.outputPath("details-historical-creator.png");
    await propertyGroup(page, "about").screenshot({ path: historicalScreenshot });
    await testInfo.attach("historical issue's Details", {
      contentType: "image/png",
      path: historicalScreenshot,
    });
  } finally {
    await context.close();
  }
});

test("the head copies its key and persists its title and status, and Details persists the route", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First decision" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const copied = await recordClipboard(page);
  const issueWrites: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "PATCH" && request.url().includes("/api/v1/issues/")) {
      issueWrites.push(`${new Date().toISOString()} PATCH ${request.url()} ${request.postData()}`);
    }
  });
  const attachIssueWrites = () =>
    testInfo.attach("issue-writes.log", {
      body: issueWrites.join("\n"),
      contentType: "text/plain",
    });

  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    const heading = page
      .getByTestId("issue-header")
      .getByRole("heading", { level: 1, name: "First decision" });
    await expect(heading).toBeVisible();
    const copyKey = page.getByRole("button", { name: `Copy issue key ${issue.key}` });
    await copyKey.click();
    await expect(page.getByText("Copied", { exact: true })).toBeVisible();
    await expect.poll(copied).toEqual([issue.key]);
    await copyKey.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(copied).toEqual([issue.key, `dispatch://${issue.key}`]);
    await openDetails(page);
    const routeRow = detailsRow(page, PROPERTY_LABELS.route);
    await expect(
      routeRow.getByRole("button", { name: "Messages default to no route" })
    ).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("issue-page-1280.png"),
    });
    await page.getByTestId("issue-header").getByRole("button", { name: "Edit title" }).click();
    const issueTitle = page.getByLabel("Issue title");
    await issueTitle.fill("First decision revised");
    await issueTitle.press("Enter");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ title: "First decision revised" });
    await pickFromList(listTrigger(page.getByTestId("issue-header"), "Status"), "Todo");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ status: "todo" });
    const routeBox = routeRow.getByLabel(PROPERTY_LABELS.route, { exact: true });
    const saveRoute = routeRow.getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.save_route,
    });
    await routeRow.getByRole("button", { name: "Messages default to no route" }).click();
    await routeBox.fill("role:legion-controller-core");
    await saveRoute.click();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        route: "role:legion-controller-core",
      });
    await routeRow
      .getByRole("button", { name: "Messages default to role:legion-controller-core" })
      .click();
    await routeBox.fill("");
    await expect(saveRoute).toBeEnabled();
    await expect(routeBox).toHaveValue("");
    await saveRoute.click();
    try {
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ route: null });
    } finally {
      await attachIssueWrites();
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a cold issue load, then a route written through Details and read back.
test("a pointer press of Save route, as Safari makes it, hands the focus back to the button that opens the editor @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Route set by pointer" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    await expect(
      page
        .getByTestId("issue-header")
        .getByRole("heading", { level: 1, name: "Route set by pointer" })
    ).toBeVisible();
    await openDetails(page);
    const details = detailsRow(page, PROPERTY_LABELS.route);
    await details.getByRole("button", { name: "Messages default to no route" }).click();
    await details
      .getByLabel(PROPERTY_LABELS.route, { exact: true })
      .fill("role:legion-controller-core");
    await safariPress(
      details.getByRole("button", { exact: true, name: CONTROL_LABELS.save_route })
    );
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({ route: "role:legion-controller-core" });
    const opener = details.getByRole("button", {
      name: "Messages default to role:legion-controller-core",
    });
    await expect(
      opener,
      "Save route was pressed and the route's editor is still open"
    ).toBeVisible();
    await expect(
      opener,
      "the reader's own Save route, pressed as Safari presses, closed the editor and left the focus off the button that opens it"
    ).toBeFocused();
  } finally {
    await context.close();
  }
});

test("issue pages show subscribers, external-link fallbacks, and children", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First decision" });
  const child = await createIssue({
    parent: issue.key,
    project: "CORE",
    title: "Child decision",
  });
  const grandchild = await createIssue({
    parent: child.key,
    project: "CORE",
    title: "Grandchild decision",
  });
  await patchIssue(grandchild.key, { status: "done" });
  await patchIssue(issue.key, {
    external_links: [{ kind: "github_issue", url: "https://github.com/sjawhar/legion/issues/815" }],
  });
  await createAsk(issue.key, { question: "First ask" }, session);
  await subscribeSession(issue.key);
  await expect
    .poll(async () =>
      (await getIssueEvents(issue.key)).some((event) => event.actor.id === "e2e-session")
    )
    .toBe(true);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    const subscribedAgents = await openAgentsFollowing(page);
    await expect(subscribedAgents).toContainText("e2e-session-title");
    await expect(subscribedAgents.getByText("e2e-session", { exact: true })).toHaveCount(0);
    await expect(subscribedAgents.locator("[data-agent-name='e2e-session']")).toHaveCount(1);
    await openDetails(page);
    const links = detailsRow(page, PROPERTY_LABELS.external_links);
    await expect(links.getByRole("link", { name: /sjawhar\/legion#815/ })).toContainText(
      STATE_LINES.github_unreadable
    );
    await expect(
      links.getByRole("link", { name: "https://github.com/sjawhar/legion/issues/815" })
    ).toHaveCount(0);
    await expect(rowValue(detailsRow(page, PROPERTY_LABELS.components))).toContainText(
      CONTROL_LABELS.components_not_attached
    );
    await gotoIssue(page, `/issues/${issue.key}/children`);
    const childRow = childrenSection(page).locator(`li[data-child-row="${child.key}"]`);
    await expect(childRow.locator("a[data-child-link]")).toHaveText(
      `${child.key} · Child decision`
    );
    await expect(childRow.locator("[data-child-done]")).toHaveText(
      `1 ${CONTROL_LABELS.count_of} 2 ${CONTROL_LABELS.count_done}`
    );
    await expect(childRow.locator("time")).toHaveCount(1);
  } finally {
    await context.close();
  }
});

test("a subscriber no longer live shows its last heartbeat, not its subscription's last write", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Heartbeat of a departed agent" });
  const subscribedAt = Date.now() - 3 * 60 * 60 * 1000;
  const lastHeartbeat = Date.now() - 60 * 60 * 1000;
  await setLiveSessions([]);
  await setInterests([
    {
      last_seen: lastHeartbeat,
      session_id: "e2e-departed-session",
      topics: [
        `notifications.dispatch.issue.${issue.key}`,
        `notifications.dispatch.issue.${issue.key}.>`,
      ],
      updated_at: subscribedAt,
    },
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    const subscribedAgents = await openAgentsFollowing(page);
    const row = subscribedAgents
      .locator("li")
      .filter({ has: page.locator("[data-agent-name='e2e-departed-session']") });
    await expect(row.locator("time")).toHaveAttribute(
      "dateTime",
      new Date(lastHeartbeat).toISOString()
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two open pages, and two parent changes made through the mover's own UI, each
test("editing the parent in Details moves the issue between the parents' children live", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const oldParent = await createIssue({ project: "CORE", title: "Old parent" });
  const newParent = await createIssue({ project: "CORE", title: "New parent" });
  const mover = await createIssue({
    parent: oldParent.key,
    project: "CORE",
    title: "Moving decision",
  });

  const context = await asUser(browser, "alice");
  const parentPage = await context.newPage();
  const moverPage = await context.newPage();
  try {
    const noChildren = childrenSection(parentPage).locator("h2[data-children-none]");
    const parentRow = detailsRow(moverPage, PROPERTY_LABELS.parent);
    const parentBox = parentRow.getByLabel(PROPERTY_LABELS.parent, { exact: true });
    const saveParent = parentRow.getByRole("button", {
      exact: true,
      name: CONTROL_LABELS.save_parent,
    });
    await Promise.all([
      (async () => {
        await gotoIssue(parentPage, `/issues/${newParent.key}/children`);
        await expect(noChildren).toBeVisible();
      })(),
      (async () => {
        await gotoIssue(moverPage, `/issues/${mover.key}`);
        await openDetails(moverPage);
        await expect(
          parentRow.getByRole("link", { exact: true, name: oldParent.key })
        ).toBeVisible();
      })(),
    ]);
    await parentRow.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_parent }).click();
    await parentBox.fill(newParent.key);
    await saveParent.click();
    await expect(parentRow.getByRole("link", { exact: true, name: newParent.key })).toBeVisible();

    const movedRow = childrenSection(parentPage).locator(
      `li[data-child-row="${mover.key}"] a[data-child-link]`
    );
    await expect(movedRow).toHaveText(`${mover.key} · Moving decision`);

    await parentRow.getByRole("button", { exact: true, name: CONTROL_LABELS.edit_parent }).click();
    await parentBox.fill("");
    await saveParent.click();
    await expect(
      parentRow.getByRole("button", { exact: true, name: CONTROL_LABELS.set_parent })
    ).toBeVisible();
    await expect
      .poll(() => getIssue(mover.key), { intervals: [50, 50, 100, 200, 500] })
      .toMatchObject({ parent: null });

    await expect(movedRow).toHaveCount(0);
    await expect(noChildren).toBeVisible();
  } finally {
    await context.close();
  }
});

test("an answered ask remains in the issue conversation", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First decision" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Newest ask" },
    session
  );

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto(`/issues/${issue.key}`);
    const askCard = page.getByTestId(`ask-${ask.id}`);
    await askCard.getByRole("radio", { name: "Ship" }).check();
    await askCard.getByRole("button", { exact: true, name: "Answer" }).click();
    await page.getByRole("tab", { name: "Conversation" }).click();
    const conversationAsk = page.getByTestId(`ask-${ask.id}`);
    await expect(conversationAsk).toHaveCount(1);
    await expect(conversationAsk).toContainText("Answered by");
  } finally {
    await context.close();
  }
});

type AskListRow = { id: string; state: string };

// SLOW(>=2s): Visit cached Notes after answering on Spec, then retry a refused Notes read.
test("Back keeps a pending question visible while the previous document's ask read fails", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Release plan\n",
    title: "Release decisions",
  });
  const { artifact: notes } = await createIssueArtifact(issue.key, {
    content: "# Release notes\n",
    name: "notes.md",
  });
  const answer = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    session
  );
  const pending = await createAsk(issue.key, { question: "Who will publish the notes?" }, session);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const traffic = watchApiRequests(page);
  const notesPath = `/issues/${issue.key}/artifacts/${notes.slug}`;
  const reads = issueAskReads(issue.key);
  const isNotes = reads.document(notes.id);
  const isSpec = reads.document(issue.primary_artifact_id);
  const answeredCard = needsYouCards(page).getByTestId(`ask-${answer.id}`);
  const pendingCard = needsYouCards(page).getByTestId(`ask-${pending.id}`);
  const pendingRow = expect.objectContaining({ id: pending.id, state: "open" });
  const notesReadStarted = Promise.withResolvers<void>();
  const releaseNotesRead = Promise.withResolvers<void>();
  try {
    const initialNotes = page.waitForResponse((response) => isNotes(new URL(response.url())));
    await page.goto(notesPath);
    const cached = await initialNotes;
    expect(cached.status()).toBe(200);
    expect(await cached.json()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ id: answer.id, state: "open" }),
        pendingRow,
      ])
    );
    await expectQueriesSettled(page, traffic, async () => {
      await expect(answeredCard).toBeVisible();
      await expect(pendingCard).toBeVisible();
    });

    await pressChord(page, "t", "s");
    await expect(page).toHaveURL(`/issues/${issue.key}/spec`);
    await expectQueriesSettled(page, traffic, () => expect(answeredCard).toBeVisible());
    await answeredCard.getByRole("radio", { name: "Ship" }).check();
    const written = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${answer.id}/answer`
    );
    const freshSpecRead = page.waitForResponse(
      (response) => response.ok() && isSpec(new URL(response.url()))
    );
    await answeredCard.getByRole("button", { exact: true, name: "Answer" }).click();
    expect((await written).ok()).toBe(true);
    const specRows: AskListRow[] = await (await freshSpecRead).json();
    expect(specRows).toEqual(expect.arrayContaining([pendingRow]));
    expect(specRows.some((row) => row.id === answer.id)).toBe(false);
    await expectQueriesSettled(page, traffic, () => expect(answeredCard).toHaveCount(0));
    await expect(pendingCard).toBeVisible();

    await page.route(isNotes, async (route) => {
      notesReadStarted.resolve();
      await releaseNotesRead.promise;
      await route.fulfill({
        json: { code: "UNPROCESSABLE", message: "Cannot read notes asks" },
        status: 422,
      });
    });
    await untilRoutesSeeRequests(page);
    const notesRead = page.waitForResponse((response) => isNotes(new URL(response.url())));
    await page.goBack();
    await expect(page).toHaveURL(notesPath);
    await notesReadStarted.promise;
    await expect(pendingCard).toBeVisible();
    await expect(answeredCard).toHaveCount(0);
    releaseNotesRead.resolve();
    expect((await notesRead).status()).toBe(422);
    const failure = marginShell(page)
      .getByTestId("margin-sheet")
      .getByRole("alert")
      .filter({ hasText: "Could not load this document's asks." });
    await expectQueriesSettled(page, traffic, () => expect(failure).toBeVisible());
    await expect(pendingCard).toBeVisible();
    await expect(answeredCard).toHaveCount(0);

    await page.unroute(isNotes);
    const retriedNotes = page.waitForResponse((response) => isNotes(new URL(response.url())));
    await expect(failure.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    await page.evaluate(() =>
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
    );
    const retried = await retriedNotes;
    expect(retried.status()).toBe(200);
    const notesRows: AskListRow[] = await retried.json();
    expect(notesRows).toEqual(expect.arrayContaining([pendingRow]));
    expect(notesRows.some((row) => row.id === answer.id)).toBe(false);
    await expect(failure).toHaveCount(0);
    await expect(pendingCard).toBeVisible();
    await expect(answeredCard).toHaveCount(0);

    await page.getByRole("tab", { name: "Conversation" }).click();
    const conversationAsk = viewPanel(page, "Conversation").getByTestId(`ask-${answer.id}`);
    await expect(conversationAsk).toHaveCount(1);
    await expect(conversationAsk).toContainText("Answered by");
    await expect(pendingCard).toBeVisible();
  } finally {
    releaseNotesRead.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): Answer through Details and hold two live list reads across another question opening.
test("a later-started document read keeps the pending question that an earlier request saw", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Release plan\n", title: "Release" });
  const answer = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the release?" },
    session
  );
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const traffic = watchApiRequests(page);
  const margin = marginShell(page).getByTestId("margin-sheet");
  const pinned = margin.getByRole("tab", { name: "Pinned" });
  const comments = margin.getByRole("tab", { name: "Comments" });
  const reads = issueAskReads(issue.key);
  const isSpec = reads.document(issue.primary_artifact_id);
  const inRace = (url: URL) => isSpec(url) || reads.whole(url);
  const wholeStarted = Promise.withResolvers<void>();
  const readWhole = Promise.withResolvers<void>();
  const specSample = Promise.withResolvers<AskListRow[]>();
  const sendSpec = Promise.withResolvers<void>();
  try {
    await gotoIssue(page, `/issues/${issue.key}/spec`);
    await openDetails(page);
    const answeredCard = needsYouCards(page).getByTestId(`ask-${answer.id}`);
    await expectQueriesSettled(page, traffic, () => expect(answeredCard).toBeVisible());
    await answeredCard.getByRole("radio", { name: "Ship" }).check();
    const written = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/asks/${answer.id}/answer`
    );
    await answeredCard.getByRole("button", { exact: true, name: "Answer" }).click();
    expect((await written).ok()).toBe(true);
    await expectQueriesSettled(page, traffic, () => expect(answeredCard).toHaveCount(0));

    let tookWhole = false;
    let tookSpec = false;
    await page.route(inRace, async (route) => {
      const url = new URL(route.request().url());
      if (reads.whole(url) && !tookWhole) {
        tookWhole = true;
        wholeStarted.resolve();
        await readWhole.promise;
        await route.fulfill({ response: await route.fetch() });
      } else if (isSpec(url) && !tookSpec) {
        tookSpec = true;
        const response = await route.fetch();
        specSample.resolve(await response.json());
        await sendSpec.promise;
        await route.fulfill({ response });
      } else {
        await route.fulfill({ json: { message: "Later ask read unavailable" }, status: 422 });
      }
    });
    await untilRoutesSeeRequests(page);
    await pinned.click();
    await expect(pinned).toHaveAttribute("aria-selected", "true");
    await wholeStarted.promise;
    const driver = await createAsk(
      issue.key,
      { question: "Is the release schedule final?" },
      session
    );
    const earlierRows = await specSample.promise;
    const driverRow = expect.objectContaining({ id: driver.id, state: "open" });
    expect(earlierRows).toEqual(expect.arrayContaining([driverRow]));

    const pending = await createAsk(issue.key, { question: "Who publishes the release?" }, session);
    const pendingRow = expect.objectContaining({ id: pending.id, state: "open" });
    expect(earlierRows.some((ask) => ask.id === pending.id)).toBe(false);
    const wholeResponse = page.waitForResponse((response) => reads.whole(new URL(response.url())));
    readWhole.resolve();
    const whole = await wholeResponse;
    expect(whole.status()).toBe(200);
    expect(await whole.json()).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ id: answer.id, state: "answered" }),
        driverRow,
        pendingRow,
      ])
    );

    const specResponse = page.waitForResponse(
      (response) => response.ok() && isSpec(new URL(response.url()))
    );
    const refusedRefresh = page.waitForResponse(
      (response) => response.status() === 422 && isSpec(new URL(response.url()))
    );
    sendSpec.resolve();
    const spec = await specResponse;
    expect(spec.status()).toBe(200);
    expect(await spec.json()).toEqual(earlierRows);
    await refusedRefresh;
    await expectQueriesSettled(page, traffic, () =>
      expect(pinned).toHaveAttribute("aria-selected", "true")
    );

    await comments.click();
    await expect(comments).toHaveAttribute("aria-selected", "true");
    const failure = margin.getByRole("alert").filter({
      hasText: "Could not load this document's asks.",
    });
    await expect(failure).toBeVisible();
    await expect(needsYouCards(page).getByTestId(`ask-${pending.id}`)).toBeVisible();
    await expect(needsYouCards(page).getByTestId(`ask-${driver.id}`)).toBeVisible();
    await page.unroute(inRace);
    const refreshedSpec = page.waitForResponse((response) => isSpec(new URL(response.url())));
    await expect(failure.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    await page.evaluate(() =>
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
    );
    const refreshed = await refreshedSpec;
    expect(refreshed.status()).toBe(200);
    expect(await refreshed.json()).toEqual(expect.arrayContaining([driverRow, pendingRow]));
    await expect(failure).toHaveCount(0);
    await expect(needsYouCards(page).getByTestId(`ask-${pending.id}`)).toBeVisible();
    await expect(needsYouCards(page).getByTestId(`ask-${driver.id}`)).toBeVisible();
    await expect(answeredCard).toHaveCount(0);
  } finally {
    readWhole.resolve();
    sendSpec.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): Overlap Spec and Pinned reads across an answer by another viewer.
test("an externally answered anchored question stays out after an overlapping issue read", async ({
  browser,
}) => {
  await expectExternalAnswerStaysOut(browser, "spec");
});

// SLOW(>=2s): Overlap Spec and Pinned reads across an answer by another viewer.
test("an externally answered unanchored question stays out after an overlapping issue read", async ({
  browser,
}) => {
  await expectExternalAnswerStaysOut(browser);
});

// SLOW(>=2s): Overlap Spec and Pinned reads across an answer to a Plan question.
test("an externally answered plan question stays out after an overlapping issue read", async ({
  browser,
}) => {
  await expectExternalAnswerStaysOut(browser, "plan");
});

async function expectExternalAnswerStaysOut(browser: Browser, anchorDocument?: "spec" | "plan") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The release is ready for review.",
    title: "Release",
  });
  const plan =
    anchorDocument === "plan"
      ? (
          await createIssueArtifact(issue.key, {
            content: "The rollout is ready.",
            name: "plan.md",
          })
        ).artifact
      : undefined;
  const question = await createAsk(
    issue.key,
    {
      anchor:
        anchorDocument === undefined
          ? undefined
          : {
              artifact: plan?.slug ?? "spec",
              quote: plan ? "rollout is ready" : "ready for review",
            },
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the reviewed release?",
    },
    session
  );
  if (plan !== undefined) expect(plan.role).toBe("plan");
  if (anchorDocument === undefined) {
    expect(question.anchor).toBeNull();
  } else {
    expect(question.anchor?.artifact_id).toBe(plan?.id ?? issue.primary_artifact_id);
  }
  const driver = await createAsk(
    issue.key,
    { options: [{ label: "Publish" }, { label: "Wait" }], question: "Who publishes the notes?" },
    session
  );
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const traffic = watchApiRequests(page);
  const margin = marginShell(page).getByTestId("margin-sheet");
  const pinned = margin.getByRole("tab", { name: "Pinned" });
  const comments = margin.getByRole("tab", { name: "Comments" });
  const reads = issueAskReads(issue.key);
  const isSpec = reads.document(issue.primary_artifact_id);
  const isWhole = reads.whole;
  const specStarted = Promise.withResolvers<void>();
  const readSpec = Promise.withResolvers<void>();
  const wholeSnapshot = Promise.withResolvers<unknown>();
  const releaseWhole = Promise.withResolvers<void>();
  const staleCard = needsYouCards(page).getByTestId(`ask-${question.id}`);
  const pendingCard = needsYouCards(page).getByTestId(`ask-${driver.id}`);
  const answeredCard = page.locator(
    `[data-margin-item="${question.id}"][data-margin-section="decided"]`
  );
  const openRow = expect.objectContaining({ id: question.id, state: "open" });
  const answeredRow = expect.objectContaining({ id: question.id, state: "answered" });
  try {
    const specPath = `/issues/${issue.key}/spec`;
    await gotoIssue(page, specPath);
    await openDetails(page);
    await expectQueriesSettled(page, traffic, async () => {
      await expect(staleCard).toBeVisible();
      await expect(pendingCard).toBeVisible();
    });

    let tookSpec = false;
    let tookWhole = false;
    await page.route(
      (url) => isSpec(url) || isWhole(url),
      async (route) => {
        const url = new URL(route.request().url());
        if (isSpec(url) && !tookSpec) {
          tookSpec = true;
          specStarted.resolve();
          await readSpec.promise;
        } else if (isWhole(url) && !tookWhole) {
          tookWhole = true;
          const response = await route.fetch();
          expect(response.status()).toBe(200);
          wholeSnapshot.resolve(await response.json());
          await releaseWhole.promise;
          await route.fulfill({ response });
          return;
        } else {
          await route.fulfill({ json: { message: "Later ask read unavailable" }, status: 422 });
          return;
        }
        await route.fulfill({ response: await route.fetch() });
      }
    );
    await untilRoutesSeeRequests(page);
    const edited = await editAsk(
      driver.id,
      { question: "Who publishes the revised notes?" },
      session
    );
    expect(edited.id).toBe(driver.id);
    await specStarted.promise;
    await pinned.click();
    await expect(pinned).toHaveAttribute("aria-selected", "true");
    const staleRows = await wholeSnapshot.promise;
    expect(staleRows).toEqual(expect.arrayContaining([openRow]));
    expect(staleRows).not.toEqual(expect.arrayContaining([answeredRow]));

    const answer = await answerAsk(
      question.id,
      { expected_edited_at: question.edited_at, selected: ["Ship"] },
      { login: "bob" }
    );
    expect(answer.state).toBe("answered");

    const freshResponse = page.waitForResponse(
      (response) => response.ok() && isSpec(new URL(response.url()))
    );
    readSpec.resolve();
    const fresh = await freshResponse;
    expect(fresh.status()).toBe(200);
    const freshRows: AskListRow[] = await fresh.json();
    expect(freshRows).toEqual(
      expect.arrayContaining([expect.objectContaining({ id: driver.id, state: "open" })])
    );
    if (anchorDocument === "spec") {
      expect(freshRows).toEqual(expect.arrayContaining([answeredRow]));
    } else {
      expect(freshRows.some((row) => row.id === question.id)).toBe(false);
    }

    const staleResponse = page.waitForResponse(
      (response) => response.ok() && isWhole(new URL(response.url()))
    );
    releaseWhole.resolve();
    const stale = await staleResponse;
    expect(await stale.finished()).toBeNull();
    expect(await stale.json()).toEqual(staleRows);
    await expectQueriesSettled(page, traffic, () =>
      expect(pinned).toHaveAttribute("aria-selected", "true")
    );
    await comments.click();
    await expect(comments).toHaveAttribute("aria-selected", "true");
    await expect(pendingCard).toBeVisible();
    await expect(pendingCard).toContainText(edited.question);
    await expect(staleCard).toHaveCount(0);
    if (anchorDocument === "spec") await expect(answeredCard).toContainText("Ship");
    await expect(page).toHaveURL(specPath);
  } finally {
    readSpec.resolve();
    releaseWhole.resolve();
    await alice.close();
  }
}

test("a quote-anchored ask identifies its document in Details and Conversation", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "A quoted passage.",
    title: "Anchored decision",
  });
  const ask = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "quoted passage" }, question: "What does this mean?" },
    session
  );
  if (ask.anchor === null || ask.anchor.block_id === null) {
    throw new Error("anchored ask is missing its document block");
  }
  const documentHref = `/issues/${issue.key}/spec#b-${encodeURIComponent(ask.anchor.block_id)}`;

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}/spec`);
    await openDetails(page);
    const marginCard = needsYouCards(page).getByTestId(`ask-${ask.id}`);
    await expect(marginCard.getByRole("link", { name: "spec.md" })).toHaveAttribute(
      "href",
      documentHref
    );
    await expect(marginCard).toContainText("quoted passage");

    await page.getByRole("tab", { name: "Conversation" }).click();
    const conversationCard = viewPanel(page, "Conversation").getByTestId(`ask-${ask.id}`);
    await expect(conversationCard.getByRole("link", { name: "spec.md" })).toHaveAttribute(
      "href",
      documentHref
    );
    await expect(conversationCard).toContainText("quoted passage");
  } finally {
    await alice.close();
  }
});

test("closing an issue removes its asks from the inbox and pinning stays private", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "First decision" });
  const otherIssue = await createIssue({ project: "CORE", title: "Second decision" });
  await createAsk(issue.key, { question: "First ask" }, session);
  await createAsk(otherIssue.key, { question: "Second ask" }, session);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const inbox = await alice.newPage();
  try {
    await Promise.all([page.goto(`/issues/${issue.key}`), inbox.goto("/")]);
    await expect(inbox.locator("[data-inbox-row]")).toHaveCount(2);
    await page.getByRole("button", { name: "Close issue" }).click();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        closed_at: expect.any(String),
        status: "done",
      });
    await expect(issueHeader(page).locator("p", { hasText: STATE_LINES.closed })).toBeVisible();
    await expect(inbox.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(inbox.getByText("First ask", { exact: true })).toHaveCount(0);
    await page.getByRole("button", { name: "Pin issue" }).click();
    await expect(page.getByRole("button", { name: "Unpin issue" })).toBeEnabled();
    await page.reload();
    await expect(page.getByRole("heading", { name: "Pinned", exact: true })).toBeVisible();
    const bob = await asUser(browser, "bob");
    const bobPage = await bob.newPage();
    try {
      await bobPage.goto("/?assignee=everyone");
      await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);
      await expect(bobPage.getByText("First ask", { exact: true })).toHaveCount(0);
      await expect(bobPage.getByRole("heading", { name: "Pinned", exact: true })).toHaveCount(0);
    } finally {
      await bob.close();
    }
  } finally {
    await alice.close();
  }
});

test("pinning survives an immediate full navigation", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Navigation-safe event pin" });
  await createMessage(issue.key, { body: "Pinned before navigation" });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    const initialState = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/v1/me/state" && response.ok()
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    await initialState;
    const getIntercepted = Promise.withResolvers<void>();
    const releaseGet = Promise.withResolvers<void>();
    const queueState = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/v1/me/state" && response.ok()
    );
    const putIntercepted = Promise.withResolvers<void>();
    const releasePut = Promise.withResolvers<void>();
    let firstPut = true;
    await page.route("**/api/v1/me/state", async (route) => {
      getIntercepted.resolve();
      await releaseGet.promise;
      await route.continue();
    });
    await page.route("**/api/v1/me/issues/*/state", async (route) => {
      const body = route.request().postDataJSON();
      if (
        route.request().method() !== "PUT" ||
        !firstPut ||
        body === null ||
        typeof body !== "object" ||
        !("dismissed" in body)
      ) {
        await route.continue();
        return;
      }
      firstPut = false;
      putIntercepted.resolve();
      await releasePut.promise;
      await route.continue();
    });
    await page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ has: page.getByText("Pinned before navigation", { exact: true }) })
      .getByRole("button", { exact: true, name: "Pin" })
      .click();
    await getIntercepted.promise;
    releaseGet.resolve();
    await queueState;
    await putIntercepted.promise;
    const navigated = page.waitForEvent(
      "framenavigated",
      (frame) => frame === page.mainFrame() && new URL(frame.url()).pathname === "/"
    );
    const navigation = page.goto("/");
    await navigated;
    releasePut.resolve();
    await navigation;
    await page.unroute("**/api/v1/me/state");
    await page.unroute("**/api/v1/me/issues/*/state");
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    await expect(pinsList(page)).toContainText("Pinned before navigation");
  } finally {
    await alice.close();
  }
});

test("a human can request an agent's unsubscribe from an issue and the session is told", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Subscriber removal" });
  await setLiveSessions([{ session_id: "e2e-unsub-session", title: "Worker (e2e)" }]);
  await setInterests([
    {
      session_id: "e2e-unsub-session",
      topics: [
        `notifications.dispatch.issue.${issue.key}`,
        `notifications.dispatch.issue.${issue.key}.>`,
      ],
    },
  ]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();

  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    const subscribedAgents = await openAgentsFollowing(page);
    await expect(subscribedAgents.getByText("Worker (e2e)", { exact: true })).toBeVisible();
    await expect(subscribedAgents.locator('[data-agent-name="e2e-unsub-session"]')).toHaveAttribute(
      "data-agent-state",
      "running"
    );

    await subscribedAgents.getByRole("button", { name: "Unsubscribe" }).click();
    const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
    await expect(dialog).toContainText(
      `Unsubscribe Worker (e2e) from ${issue.key}? The agent's program ends the subscription when it gets your request, and tells the agent.`
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();

    await expect(
      subscribedAgents.getByText("Unsubscribe requested", { exact: true })
    ).toBeVisible();
    await expect(subscribedAgents.getByRole("button", { name: "Unsubscribe" })).toHaveCount(0);
    await expect(subscribedAgents).toContainText("the agent's program has not confirmed it yet");

    await expect
      .poll(async () =>
        (await getUnsubscribeCalls()).some((call) => call.session_id === "e2e-unsub-session")
      )
      .toBe(true);

    await expect
      .poll(async () =>
        (await getIssueEvents(issue.key))
          .map((event) => event.type)
          .filter((type) => type.startsWith("subscription."))
      )
      .toEqual(["subscription.remove_requested"]);

    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await expect(historyPanel(page)).toContainText("Unsubscribe requested for Worker (e2e)");
    await page.getByRole("tab", { name: "Conversation" }).click();
    await expect(page.getByRole("list", { name: "Conversation turns" })).not.toContainText(
      "Unsubscribe requested"
    );
  } finally {
    await alice.close();
  }
});

async function subscribeSession(issueKey: string): Promise<void> {
  await setLiveSessions([{ session_id: "e2e-session", title: "e2e-session-title" }]);
  await setInterests([
    {
      session_id: "e2e-session",
      topics: [
        `notifications.dispatch.issue.${issueKey}`,
        `notifications.dispatch.issue.${issueKey}.>`,
      ],
    },
  ]);
}

// SLOW(>=2s): a cold load of the spec, and a tap that opens the picker before one that leaves it
test("on a touch screen 1280 px wide, the version picker takes a tap just over it, and the tab above keeps its own edge", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "One line.", title: "Tap the picker" });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const picker = listTrigger(page, "Version");
    await expect(picker).toBeVisible();
    const box = await picker.boundingBox();
    if (box === null) throw new Error("the version picker is not drawn");
    await page.touchscreen.tap(box.x + box.width / 2, box.y - 6);
    await expect(picker).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("Escape");
    await expect(picker).toHaveAttribute("aria-expanded", "false");

    let over: Locator | undefined;
    let tab: { height: number; width: number; x: number; y: number } | null = null;
    for (const candidate of await page.getByTestId("issue-tabs").getByRole("tab").all()) {
      const edge = await candidate.boundingBox();
      if (
        edge === null ||
        (await candidate.getAttribute("aria-selected")) === "true" ||
        edge.y + edge.height > box.y ||
        Math.min(edge.x + edge.width, box.x + box.width) <= Math.max(edge.x, box.x) ||
        (tab !== null && edge.y + edge.height <= tab.y + tab.height)
      ) {
        continue;
      }
      over = candidate;
      tab = edge;
    }
    if (over === undefined || tab === null) {
      throw new Error("no tab stands over the picker");
    }
    const left = Math.max(tab.x, box.x);
    const right = Math.min(tab.x + tab.width, box.x + box.width);
    await page.touchscreen.tap((left + right) / 2, tab.y + tab.height - 1);
    await expect(over).toHaveAttribute("aria-selected", "true");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a cold issue load and the reload the row proves the indicator survives, with a
test("the head flips between Waiting on you and Waiting on agents as the newest reply changes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Whose turn" });
  const ask = await createAsk(issue.key, { question: "Which layout?" }, session);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    const indicator = waitingCount(page);
    await expect(indicator).toHaveText(`${PROPERTY_LABELS.waiting_on_you} · 1`);

    await createComment(issue.key, { ask_id: ask.id, body: "Which widths matter?" });
    await expect(indicator).toHaveText(`${PROPERTY_LABELS.waiting_on_agents} · 1`);
    await page.reload();
    await expect(indicator).toHaveText(`${PROPERTY_LABELS.waiting_on_agents} · 1`);

    await createComment(issue.key, { ask_id: ask.id, body: "390, 1280 and 1536." }, session);
    await expect(indicator).toHaveText(`${PROPERTY_LABELS.waiting_on_you} · 1`);
  } finally {
    await context.close();
  }
});

test("the head delivers the click that ends a title edit to the control under the pointer", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Short title" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const pressWhileEditingTitle = async (control: Locator) => {
    await page.getByTestId("issue-header").getByRole("button", { name: "Edit title" }).click();
    await expect(page.getByLabel("Issue title")).toBeFocused();
    await expect(control).toBeEnabled();
    await expect(control).toBeVisible();
    const box = await control.boundingBox();
    if (box === null) {
      throw new Error("the control must be visible while the title is being edited");
    }
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.up();
  };
  try {
    for (const width of [1024, 1279]) {
      await page.setViewportSize({ height: 800, width });
      await page.goto(`/issues/${issue.key}`);
      await expect(
        page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Short title" })
      ).toBeVisible();

      const pin = page.getByRole("button", { exact: true, name: "Pin issue" });
      await pressWhileEditingTitle(pin);
      await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
      await pressWhileEditingTitle(page.getByRole("button", { name: "Unpin issue" }));
      await expect(pin).toBeVisible();

      await pressWhileEditingTitle(page.getByRole("button", { name: "Close issue" }));
      await expect(
        page.getByRole("button", { exact: true, name: CONTROL_LABELS.reopen_into_backlog })
      ).toBeVisible();
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ status: "done" });
      if (width === 1024) {
        const shot = testInfo.outputPath("issue-header-title-edit-click-1024.png");
        await page.screenshot({ path: shot });
        await testInfo.attach("close clicked straight out of a title edit (1024px)", {
          contentType: "image/png",
          path: shot,
        });
      }
      await patchIssue(issue.key, { status: "triage" });
    }
  } finally {
    await context.close();
  }
});

test("Enter in the title's editor, and a click outside it, close it and leave the next key to the page @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Title before the edits" });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 900, width: 1280 });
    const patched = watchWrites(page, "PATCH", `/api/v1/issues/${issue.key}`);
    await page.goto(`/issues/${issue.key}`);
    const header = page.getByTestId("issue-header");
    const heading = (title: string) => header.getByRole("heading", { level: 1, name: title });
    const editTitle = header.getByRole("button", { name: "Edit title" });
    const editor = page.getByRole("textbox", { name: "Issue title" });
    await expect(heading("Title before the edits")).toBeVisible();

    const typeTitle = async (title: string) => {
      await editTitle.click();
      await expect(editor).toBeFocused();
      await editor.fill("");
      await page.keyboard.type(title);
      await expect(editor).toHaveValue(title);
    };
    const expectClosedOn = async (title: string) => {
      await expect.poll(async () => (await getIssue(issue.key)).title).toBe(title);
      await expect(editor).toHaveCount(0);
      await expect(heading(title)).toBeVisible();
      await expect(editTitle).toBeVisible();
      await nextFrames(page);
      await nextFrames(page);
      const holder = await focusHolder(page);
      expect(holder.takesText, `the focus is in ${holder.name}, which takes text`).toBe(false);
      await page.keyboard.press("x");
      await expect(editor).toHaveCount(0);
      await expect(heading(title)).toBeVisible();
    };

    await typeTitle("Saved by Enter");
    await page.keyboard.press("Enter");
    await expectClosedOn("Saved by Enter");
    await page.keyboard.press("t");
    await expect(page.getByTestId("chord-indicator")).toHaveText(/t/);
    await page.keyboard.press("c");
    await expectView(page, "Conversation");

    await typeTitle("Saved by a click outside");
    await header.getByText(issue.key, { exact: true }).click();
    await expectClosedOn("Saved by a click outside");

    expect(patched.map(({ input }) => input)).toEqual([
      { title: "Saved by Enter" },
      { title: "Saved by a click outside" },
    ]);
  } finally {
    await context.close();
  }
});

test("a long title keeps its lines and its place while it is edited @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const title =
    "A title long enough to take several lines of the header on a phone and two at a desk, so that a box of one line would hide its end from the person who edits it";
  const issue = await createIssue({ project: "CORE", title });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const header = page.getByTestId("issue-header");
    const heading = header.getByRole("heading", { level: 1, name: title });
    const editor = header.getByRole("textbox", { name: "Issue title" });
    for (const width of [390, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/issues/${issue.key}`);
      await expect(heading).toBeVisible();
      const read = await heading.boundingBox();
      expect(read?.height, `the title takes one line at ${width} px`).toBeGreaterThan(50);

      await header.getByRole("button", { name: "Edit title" }).click();
      await expect(editor).toBeFocused();
      expect(await editor.boundingBox(), `the title moves at ${width} px`).toEqual(read);
      expect(
        await editor.evaluate((box: HTMLTextAreaElement) => ({
          caret: box.selectionStart,
          hidden: box.scrollHeight - box.clientHeight,
        }))
      ).toEqual({ caret: title.length, hidden: 0 });
      await editor.click({ position: { x: 2, y: 2 } });
      await expect(editor).toBeFocused();
      const edge = await editor.evaluate((box: HTMLTextAreaElement) => {
        const frame = box.parentElement?.parentElement;
        if (!frame) throw new Error("the title's text area has no frame");
        const drawn = getComputedStyle(frame).borderTopColor;
        frame.style.borderColor = "var(--color-focus)";
        return { drawn, focus: getComputedStyle(frame).borderTopColor };
      });
      expect(edge.drawn, "the frame under the mouse does not show the focus").toBe(edge.focus);
      await page.keyboard.press("Escape");
      await expect(heading).toBeVisible();
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): Four page loads, and two titles opened at two sizes and with a large font.
test("by touch, the box of a one-line title is 44 px high and its words stay where the heading drew them", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ship it" });
  const priority = await createPriority({ owner: "alice", title: "Ship it" });
  const place = (part: Locator) =>
    part.evaluate((at) => {
      const { height, width, x, y } = at.getBoundingClientRect();
      const { borderTopWidth, lineHeight, paddingTop } = getComputedStyle(at);
      const words = y + Number.parseFloat(borderTopWidth) + Number.parseFloat(paddingTop);
      return { height, hidden: at.scrollHeight - at.clientHeight, lineHeight, width, words, x, y };
    });

  for (const hasTouch of [true, false]) {
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      for (const kind of ["issue", "priority"] as const) {
        const page = await context.newPage();
        await page.goto(kind === "issue" ? `/issues/${issue.key}` : `/priorities/${priority.id}`);
        const header = page.getByTestId(`${kind}-header`);
        const heading = header.getByRole("heading", { level: 1, name: "Ship it" });
        const editor = header.getByRole("textbox", {
          name: kind === "issue" ? "Issue title" : "Title",
        });
        const opener =
          kind === "issue" ? header.getByRole("button", { name: "Edit title" }) : heading;
        const heightAt = async (width: number, height = 900) => {
          await page.setViewportSize({ height, width });
          await expect(heading).toBeVisible();
          const closed = await place(heading);
          await opener.click();
          await expect(editor).toBeFocused();
          const boxHeight = hasTouch ? Math.max(44, closed.height) : closed.height;
          expect(
            await place(editor),
            `the box of the ${kind}'s title at ${width} px, touch ${hasTouch}`
          ).toEqual({ ...closed, height: boxHeight });
          await page.keyboard.press("Enter");
          await expect(editor).toHaveCount(0);
          return closed.height;
        };
        expect(await heightAt(390)).toBe(38);
        expect(await heightAt(1024)).toBe(30);
        await setDefaultFont(page, 32);
        expect(await heightAt(280, 1200)).toBeGreaterThan(44);
        await page.close();
      }
    } finally {
      await context.close();
    }
  }
});

test("text of two lines pasted into the middle of a title becomes one line with the caret after it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "prefix suffix" });
  const context = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { name: "Edit title" }).click();
    const editor = header.getByRole("textbox", { name: "Issue title" });
    await expect(editor).toBeFocused();
    await editor.evaluate((box: HTMLTextAreaElement) => box.setSelectionRange(7, 7));
    await page.evaluate(() => navigator.clipboard.writeText("A\n  B"));
    await page.keyboard.press("ControlOrMeta+v");
    await expect(editor).toHaveValue("prefix A   Bsuffix");
    await page.keyboard.type("X");
    await expect(editor, "the caret leaves the pasted text").toHaveValue("prefix A   BXsuffix");
    await page.keyboard.press("Enter");
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ title: "prefix A   BXsuffix" });
  } finally {
    await context.close();
  }
});

test("the Assignee picker reassigns an issue; a personal token's issues go to its owner", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", title: "Who answers this?" },
    { login: "Bob" }
  );
  expect(issue.assignee).toBe("bob");

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    const control = page.getByLabel(`Assignee of ${issue.key}`);
    const people = page.getByRole("listbox", { name: `Assignee of ${issue.key} options` });
    await expect(control).toHaveAccessibleName(`Assignee of ${issue.key} bob`);
    await control.focus();
    await control.click();
    await expectOptions(people.getByRole("option"), ["Unassigned", "alice", "✓bob"]);

    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await people.getByRole("option", { exact: true, name: "alice" }).click();
    expect((await patch).postDataJSON()).toEqual({ assignee: "alice" });
    await expect(control).toHaveAccessibleName(`Assignee of ${issue.key} alice`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ assignee: "alice" });
    const events = await getIssueEvents(issue.key);
    expect(events.filter((event) => event.type === "issue.updated").at(-1)).toMatchObject({
      actor: { id: "alice", kind: "user" },
      payload: { assignee: "alice" },
    });
    const shot = testInfo.outputPath(`details-assignee-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`Details assignee (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await control.click();
    await people.getByRole("option", { exact: true, name: "Unassigned" }).click();
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ assignee: null });
    await page.reload();
    await openDetails(page);
    await expect(page.getByLabel(`Assignee of ${issue.key}`)).toHaveAccessibleName(
      `Assignee of ${issue.key} Unassigned`
    );

    const token = await mintAgentToken("Architect", "alice");
    const agent = {
      actor: { id: "architect-session", kind: "session" as const },
      as: "agent" as const,
      token,
    };
    const hers = await createIssue({ project: "CORE", title: "Minted for Alice" }, agent);
    expect(hers.assignee).toBe("alice");
    const child = await createIssue(
      { parent: hers.key, project: "CORE", title: "Child of Alice's issue" },
      { actor: agent.actor, as: "agent" }
    );
    expect(child.assignee).toBe("alice");
    await gotoIssue(page, `/issues/${hers.key}`);
    await openDetails(page);
    await expect(page.getByLabel(`Assignee of ${hers.key}`)).toHaveAccessibleName(
      `Assignee of ${hers.key} alice`
    );
  } finally {
    await context.close();
  }
});

test("Details' Repository suggests its project's default repository, and a child resolves to the repository the issue takes", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  await putProjectDefaultRepository("OPS", "acme/elsewhere");
  const parent = await createIssue({ project: "CORE", title: "Change the pinned toolchain" });
  expect(parent).toMatchObject({ repo: null, resolved_repo: "acme/widgets" });
  const child = await createIssue({
    force: true,
    parent: parent.key,
    project: "CORE",
    title: "Bump",
  });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await gotoIssue(page, `/issues/${parent.key}`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.repository);
    const words = (key: string, resolvedRepo: string | null) =>
      row.getByRole("button", {
        exact: true,
        name: repoTextControlName(key, { resolvedRepo, words: { CONTROL_LABELS } }),
      });
    const box = (key: string) =>
      row.getByRole("combobox", { exact: true, name: repoControlName(key) });
    await expect(words(parent.key, "acme/widgets")).toHaveText("acme/widgets");
    await expect(words(parent.key, "acme/widgets")).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    await words(parent.key, "acme/widgets").click();
    await expect(box(parent.key)).toBeFocused();
    await expect(box(parent.key)).toHaveValue("");
    await expect(box(parent.key)).toHaveAttribute("placeholder", "acme/widgets");
    await expect(row.locator('datalist > option[value="acme/widgets"]')).toHaveCount(1);
    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${parent.key}`
    );
    await box(parent.key).fill("acme/gadgets");
    await box(parent.key).press("Enter");
    expect((await patch).postDataJSON()).toEqual({ repo: "acme/gadgets" });
    await expect(words(parent.key, "acme/gadgets")).toHaveText("acme/gadgets");
    await expect
      .poll(() => getIssue(child.key))
      .toMatchObject({ repo: null, resolved_repo: "acme/gadgets" });
    const events = await getIssueEvents(parent.key);
    expect(events.filter((event) => event.type === "issue.updated").at(-1)).toMatchObject({
      actor: { id: "alice", kind: "user" },
      payload: { repo: "acme/gadgets", resolved_repo: "acme/gadgets" },
    });
    const shot = testInfo.outputPath(`details-repository-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`Details repository (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await words(parent.key, "acme/gadgets").click();
    await expect(box(parent.key)).toHaveValue("acme/gadgets");
    await row
      .getByRole("button", { exact: true, name: `Clear the repository of ${parent.key}` })
      .click();
    await expect
      .poll(() => getIssue(parent.key))
      .toMatchObject({ repo: null, resolved_repo: "acme/widgets" });
    await page.reload();
    await openDetails(page);
    await expect(words(parent.key, "acme/widgets")).toHaveText("acme/widgets");
    await expect(words(parent.key, "acme/widgets")).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );

    await createProject({ key: "BARE", name: "Bare" });
    const bare = await createIssue({ project: "BARE", title: "No default repository" });
    expect(bare.resolved_repo).toBeNull();
    const projectsRead = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === "/api/v1/projects" &&
        new URL(page.url()).pathname === `/issues/${bare.key}`
    );
    await gotoIssue(page, `/issues/${bare.key}`);
    await projectsRead;
    await openDetails(page);
    await expect(detailsRow(page, PROPERTY_LABELS.parent)).toBeVisible();
    await expect(words(bare.key, null)).toHaveText(CONTROL_LABELS.none);
    await words(bare.key, null).click();
    await expect(box(bare.key)).toHaveAttribute("placeholder", "owner/name");
    await expect(row.locator("datalist > option")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("Details' Repository follows its project's default repository as it is set and cleared", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  const issue = await createIssue({ project: "CORE", title: "Follows the default" });
  expect(issue).toMatchObject({ repo: null, resolved_repo: "acme/widgets" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.clock.install();
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.repository);
    const words = (resolvedRepo: string | null) =>
      row.getByRole("button", {
        exact: true,
        name: repoTextControlName(issue.key, { resolvedRepo, words: { CONTROL_LABELS } }),
      });
    const box = row.getByRole("combobox", { exact: true, name: repoControlName(issue.key) });
    const suggested = async (resolvedRepo: string | null): Promise<void> => {
      await words(resolvedRepo).click();
      await expect(box).toHaveAttribute("placeholder", resolvedRepo ?? "owner/name");
      await expect(row.locator("datalist > option")).toHaveCount(resolvedRepo === null ? 0 : 1);
      if (resolvedRepo !== null) {
        await expect(row.locator("datalist > option")).toHaveAttribute("value", resolvedRepo);
      }
      await page.keyboard.press("Escape");
      await expect(box).toHaveCount(0);
    };
    await expect(words("acme/widgets")).toHaveText("acme/widgets");
    await suggested("acme/widgets");

    await putProjectDefaultRepository("CORE", "acme/gadgets");
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(words("acme/gadgets")).toHaveText("acme/gadgets");
    await expect(words("acme/gadgets")).toHaveAccessibleDescription(
      "acme/gadgets, inherited or the project's default"
    );
    await suggested("acme/gadgets");

    await putProjectDefaultRepository("CORE", null);
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(words(null)).toHaveText(CONTROL_LABELS.none);
    await suggested(null);

    await putProjectDefaultRepository("CORE", "acme/widgets");
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(words("acme/widgets")).toHaveText("acme/widgets");
    await expect(words("acme/widgets")).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
  } finally {
    await context.close();
  }
});

async function refusalBelowTrigger(trigger: Locator, refusal: Locator) {
  const [triggerRect, refusalRect, cellRect] = await Promise.all([
    trigger.boundingBox(),
    refusal.boundingBox(),
    trigger.evaluate((node) => node.closest("dd")?.getBoundingClientRect().toJSON()),
  ]);
  if (triggerRect === null || refusalRect === null || cellRect === undefined) {
    throw new Error("expected the trigger, the refusal and the cell to have boxes");
  }
  return {
    below: refusalRect.y >= triggerRect.y + triggerRect.height - 0.5,
    insideCell: refusalRect.x + refusalRect.width <= cellRect.right + 0.5,
  };
}

test("at 360 px the Repository row puts the server's refusal under its control", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await putProjectDefaultRepository("CORE", "acme/widgets");
  const issue = await createIssue({ project: "CORE", title: "A narrow refusal" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 800, width: 360 });
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.repository);
    const trigger = row.getByRole("button", {
      exact: true,
      name: repoTextControlName(issue.key, {
        resolvedRepo: "acme/widgets",
        words: { CONTROL_LABELS },
      }),
    });
    const box = row.getByRole("combobox", { exact: true, name: repoControlName(issue.key) });

    await trigger.click();
    await box.fill("acme gadgets");
    await box.press("Enter");
    const own = row.getByRole("alert").filter({ hasText: NOT_OWNER_NAME });
    await expect(own).toBeVisible();
    await expect(box, "the box closed on a name that is no owner/name").toBeVisible();
    const [boxRect, ownRect] = await Promise.all([box.boundingBox(), own.boundingBox()]);
    expect(
      boxRect !== null && ownRect !== null && ownRect.y >= boxRect.y + boxRect.height - 0.5,
      "the box's refusal does not stand under the box"
    ).toBe(true);

    const refusal = "repo must be owner/name, said the server";
    await page.route(`**/api/v1/issues/${issue.key}`, (route) =>
      route.request().method() === "PATCH"
        ? route.fulfill({
            body: JSON.stringify({ code: "INVALID_ISSUE", error: refusal }),
            contentType: "application/json",
            status: 400,
          })
        : route.fallback()
    );
    await box.fill("acme/gadgets");
    await box.press("Enter");
    await expect(box).toHaveCount(0);
    const server = row.getByText(refusal);
    await expect(server).toBeVisible();
    expect(await refusalBelowTrigger(trigger, server)).toEqual({ below: true, insideCell: true });
  } finally {
    await context.close();
  }
});

test("an issue's whole title wraps at every width, whether prose or one unbroken word @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const title200 = "Dispatch cuts off titles that are far too long. ".repeat(5).slice(0, 200);
  const prose = await createIssue({ project: "CORE", title: title200 });
  expect(prose.title).toHaveLength(200);
  const title100 = "supercalifragilisticexpialidocious".repeat(3).slice(0, 100);
  expect(title100).toHaveLength(100);
  expect(title100).not.toContain(" ");
  const oneWord = await createIssue({ project: "CORE", title: title100 });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const issue of [prose, oneWord]) {
      await page.goto(`/issues/${issue.key}`);
      const title = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
      await expect(title).toHaveText(issue.title);
      await assertWhole(title);
      await assertPageFits(page);
      await page.screenshot({
        path: testInfo.outputPath(`issue-title-${issue.key}-whole.png`),
        fullPage: true,
      });
    }
  } finally {
    await context.close();
  }
});

test("Details stays as the reader left it, open or closed, from one issue to the next", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "First issue" });
  const second = await createIssue({ project: "CORE", title: "Second issue" });
  const third = await createIssue({ project: "CORE", title: "Third issue" });
  const notes = "https://example.com/design-notes/issue-header-details";
  await patchIssue(second.key, {
    external_links: [
      { kind: "github_pr", url: "https://github.com/sjawhar/legion/pull/2051" },
      { kind: "url", url: notes },
    ],
  });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const heading = (title: string) =>
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title });
    await gotoIssue(page, `/issues/${first.key}`);
    await expect(heading("First issue")).toBeVisible();
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");
    await expect(marginShell(page)).toBeVisible();

    await gotoIssue(page, `/issues/${second.key}`);
    await expect(heading("Second issue")).toBeVisible();
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "true");
    await expect(detailsRow(page, PROPERTY_LABELS.repository)).toBeVisible();
    const pullRequests = detailsRow(page, PROPERTY_LABELS.pull_request);
    await expect(
      pullRequests.locator('a[href="https://github.com/sjawhar/legion/pull/2051"]')
    ).toHaveCount(1);
    const links = detailsRow(page, PROPERTY_LABELS.external_links);
    await expect(links.getByRole("link", { name: notes })).toHaveAttribute("href", notes);
    await expect(pullRequests.getByRole("link", { name: notes })).toHaveCount(0);

    await closeDetails(page);
    await gotoIssue(page, `/issues/${third.key}`);
    await expect(heading("Third issue")).toBeVisible();
    await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
    await expect(marginShell(page)).toBeHidden();
  } finally {
    await context.close();
  }
});
