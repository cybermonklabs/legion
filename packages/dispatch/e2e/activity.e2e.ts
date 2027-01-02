/** @stack real pins/unpins and asserts the refetched margin; pins first, then asserts on the
 *  server's stored body */
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  editAsk,
  getIssueEvents,
  patchIssue,
  putIssueState,
  resolveAsk,
  resolveComment,
} from "./api";
import { describeFocus, frameAndTask } from "./focus";
import { expectNoneOf } from "./none-of";
import { sql } from "./psql";
import { expectMountedRows, mountedKeys, readsOf, WINDOW_VIEWPORT } from "./row-window";
import { tenAtATime } from "./scale-seed";
import { setEventCreatedAt, sqlLiteral } from "./seed";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-activity-agent", kind: "session" as const },
  as: "agent" as const,
};

test("the Activity tab lists the event rows the Conversation does not draw", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this specification.",
    title: "One card per conversation",
  });
  const answered = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship it?" },
    agent
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  const retracted = await createAsk(issue.key, { question: "Withdrawn question?" }, agent);
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, agent);
  const resolved = await createComment(issue.key, { body: "A resolved thread." }, agent);
  await resolveComment(resolved.id);
  await createComment(issue.key, { body: "An open thread." }, agent);
  await createMessage(issue.key, { body: "A message thread." }, agent);
  await patchIssue(issue.key, { status: "in_progress" });
  await claimIssue(issue.key, agent);
  await createIssueArtifact(issue.key, { content: "# Note\n", name: "note.md" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    for (const description of ["updated the issue", "claimed the issue", "added note.md"]) {
      await expect(rows.filter({ hasText: description })).toHaveCount(1);
    }
    expect(await rows.count()).toBeGreaterThanOrEqual(3);
    await expect(page.getByRole("list", { name: "Conversation turns" })).toHaveCount(0);
    await expect(page.locator("[data-turn]")).toHaveCount(0);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`activity-rows-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a cold Activity load waits for the Markdown renderer to draw the pull request link.
test("an Activity row for issue.pull_request_closed links the pull request and gives the reason", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Closed pull request" });
  const url = "https://github.com/acme/widgets/pull/42";
  const since = "2026-09-10T12:00:00Z";
  const actor = { kind: "system", id: "pull-request-close" };
  const payload = {
    repo: "acme/widgets",
    number: 42,
    url,
    rule: "done",
    status: "done",
    since,
    comment_id: 123,
    comment_url: `${url}#issuecomment-123`,
  };
  const inserted = await sql(`
    WITH bumped AS (
      UPDATE issues SET last_seq = last_seq + 1, last_event_at = now()
      WHERE key = ${sqlLiteral(issue.key)}
      RETURNING key, last_seq
    ), logged AS (
      INSERT INTO events (issue_key, seq, type, actor, payload, notify)
      SELECT key, last_seq, 'issue.pull_request_closed', ${sqlLiteral(JSON.stringify(actor))}::jsonb,
             ${sqlLiteral(JSON.stringify(payload))}::jsonb, false FROM bumped
      RETURNING id, type
    ), delivered AS (
      INSERT INTO event_delivery_state (id, published_at) SELECT id, now() FROM logged
    )
    SELECT type FROM logged
  `);
  expect(inserted).toBe("issue.pull_request_closed");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const row = page
      .getByRole("list", { name: "Issue activity" })
      .getByRole("listitem")
      .filter({ hasText: "closed pull request acme/widgets#42" });
    await expect(row).toHaveCount(1);
    await expect(row).toBeVisible();
    await expect(row).toContainText(`its issue had been done since ${since}`);
    await expect(row.getByRole("link", { name: "acme/widgets#42", exact: true })).toHaveAttribute(
      "href",
      url
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four messages written in the order the dividers read, three events back-dated and
test("Activity breaks its rows by day and marks where the reader stopped", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Dividers" });
  await createMessage(issue.key, { body: "First yesterday" }, agent);
  await createMessage(issue.key, { body: "Second yesterday" }, agent);
  await createMessage(issue.key, { body: "Third today" }, agent);
  await createMessage(issue.key, { body: "Fourth today" }, agent);

  const events = await getIssueEvents(issue.key, { limit: 100 });
  const first = events.find(
    (event) => event.type === "comment.created" && event.payload.body === "First yesterday"
  );
  const second = events.find(
    (event) => event.type === "comment.created" && event.payload.body === "Second yesterday"
  );
  const third = events.find(
    (event) => event.type === "comment.created" && event.payload.body === "Third today"
  );
  const created = events.find((event) => event.type === "issue.created");
  if (first === undefined || second === undefined || third === undefined || created === undefined) {
    throw new Error("seeded divider events were not recorded");
  }
  const yesterday = new Date(Date.now() - 24 * 60 * 60 * 1_000).toISOString();
  await Promise.all([
    setEventCreatedAt(created.id, yesterday),
    setEventCreatedAt(first.id, yesterday),
    setEventCreatedAt(second.id, yesterday),
  ]);
  await putIssueState(issue.key, { last_read_seq: second.seq });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    let stateWrites = 0;
    page.on("request", (request) => {
      if (
        request.method() === "PUT" &&
        new URL(request.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
      ) {
        stateWrites += 1;
      }
    });
    await page.goto(`/issues/${issue.key}/activity`);

    const list = page.getByRole("list", { name: "Issue activity" });
    const dividers = list.locator("li[aria-label]");
    await expect(dividers).toHaveCount(3);
    expect(
      await dividers.evaluateAll((items) => items.map((item) => item.getAttribute("aria-label")))
    ).toEqual(["Today", "Yesterday", "New since you last read"]);

    const rows = await list
      .locator("li")
      .evaluateAll((items) =>
        items.map((item) => item.getAttribute("data-event-seq") ?? item.getAttribute("aria-label"))
      );
    const unreadIndex = rows.indexOf("New since you last read");
    const secondIndex = rows.indexOf(String(second.seq));
    const thirdIndex = rows.indexOf(String(third.seq));
    expect(secondIndex).toBeGreaterThanOrEqual(0);
    expect(thirdIndex).toBeGreaterThanOrEqual(0);
    expect(unreadIndex).toBeGreaterThan(thirdIndex);
    expect(unreadIndex).toBeLessThan(secondIndex);

    expect(stateWrites).toBe(0);
    await page.getByRole("tab", { name: "Conversation" }).click();
    await expect.poll(() => stateWrites, { intervals: [50, 50, 100, 200, 500] }).toBe(1);
  } finally {
    await alice.close();
  }
});

test("an Activity row pins into the review margin and unpins from it", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pin an event" });
  await patchIssue(issue.key, { status: "in_progress" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const row = page
      .getByRole("list", { name: "Issue activity" })
      .getByRole("listitem")
      .filter({ hasText: "updated the issue" });
    await expect(row).toHaveCount(1);
    await row.getByRole("button", { name: "Pin" }).click();
    await expect(row.getByRole("button", { name: "Unpin" })).toBeVisible();

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    await expect(margin.getByText("Issue updated")).toBeVisible();
    await margin.getByRole("button", { name: "Unpin" }).click();
    await expect(margin.getByText("No pinned items.")).toBeVisible();
    await expect(row.getByRole("button", { exact: true, name: "Pin" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

const editedQuestion = [
  "**Hold** the release until Monday?",
  "",
  "- the nightly build is red",
  "",
  "```sh",
  "bun run verify",
  "```",
].join("\n");

const editedOnOneLine = "Hold the release until Monday? the nightly build is red bun run verify";

const editedSources = ["**", "- the nightly", "`"];

const askedQuestion = "**Ship** the release tonight?";

const askedSources = ["**"];

async function seedEditedAsk(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Formatted questions" });
  const ask = await createAsk(issue.key, { question: askedQuestion }, agent);
  await editAsk(ask.id, { question: editedQuestion }, agent);
  return issue.key;
}

async function expectFormattedAtOneLine(
  where: Locator,
  quoted: string,
  sources: readonly string[]
): Promise<void> {
  expectNoneOf(sources, {
    amongAtLeast: 1,
    are: (source) => !quoted.includes(source),
    matched: "source characters the quoted text does not hold, whose absence could not fail",
    measured: "source characters to look for",
  });
  for (const source of sources) await expect(where).not.toContainText(source);
  await expect(where.locator("[data-markdown-preview]")).toHaveCSS("-webkit-line-clamp", "1");
}

test("the activity line formats a quoted question", async ({ browser }, testInfo) => {
  const key = await seedEditedAsk();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/activity`);
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const asked = rows.filter({ hasText: "asked" });
    const edited = rows.filter({ hasText: "edited the question" });
    await expect(asked).toHaveCount(1);
    await expect(edited).toHaveCount(1);

    await expect(asked.locator("strong")).toHaveText("Ship");
    await expect(edited.locator("strong")).toHaveText("Hold");
    await expect(asked).toContainText("asked “Ship the release tonight?”");
    await expect(edited).toContainText(`edited the question "${editedOnOneLine}"`);
    await expect(edited.locator("code")).toHaveText("bun run verify");
    await expectFormattedAtOneLine(asked, askedQuestion, askedSources);
    await expectFormattedAtOneLine(edited, editedQuestion, editedSources);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`activity-quoted-question-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

test("the margin's pinned event line formats the same quoted question", async ({
  browser,
}, testInfo) => {
  const key = await seedEditedAsk();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${key}/activity`);
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const edited = rows.filter({ hasText: "edited the question" });
    await edited.getByRole("button", { name: "Pin" }).click();
    await expect(edited.getByRole("button", { name: "Unpin" })).toBeVisible();

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    await expect(margin.getByText("Ask edited:")).toBeVisible();
    await expect(margin.locator("strong")).toHaveText("Hold");
    await expect(margin).toContainText(`Ask edited: ${editedOnOneLine}`);
    await expect(margin.locator("code")).toHaveText("bun run verify");
    await expectFormattedAtOneLine(margin, editedQuestion, editedSources);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`margin-quoted-question-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

test("an Activity row says a mention that could not be delivered was not delivered", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention of a missing session" });
  await createComment(
    issue.key,
    { body: "Look at this, @session:ghost.", mentions: [{ target: "session:ghost" }] },
    { login: "alice" }
  );
  await expect
    .poll(async () =>
      (await getIssueEvents(issue.key, { limit: 100 })).flatMap((event) =>
        event.type === "comment.delivery" ? [event.payload.state] : []
      )
    )
    .toEqual(["failed"]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const list = page.getByRole("list", { name: "Issue activity" });
    await expect(
      list
        .getByRole("listitem")
        .filter({ hasText: "could not deliver a comment mention to session:ghost" })
    ).toHaveCount(1);
    await expect(list).not.toContainText("sent a comment mention");
  } finally {
    await alice.close();
  }
});

test("an Activity row whose comment event carried the body in part links to the whole comment", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment longer than one event" });
  const first = "A".repeat(20_000);
  const comment = await createComment(
    issue.key,
    { body: `${first}\n\n${"B".repeat(20_000)}` },
    agent
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    const row = page
      .getByRole("list", { name: "Issue activity" })
      .getByRole("listitem")
      .filter({ hasText: "commented" });
    await expect(row).toHaveCount(1);
    await row.getByRole("button", { name: "Pin" }).click();

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const link = margin.getByRole("link", { name: "Read the whole comment" });
    await expect(link).toBeVisible();

    await link.click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${issue.key}/comments/${comment.id}(\\?|#|$)`)
    );
  } finally {
    await alice.close();
  }
});

const EVENT_ROWS = { key: "data-event-seq", rows: "[data-event-seq]" };

const EVENT_ROW_FLOOR_PX = 44;

const OVERSCAN = 12;

const MOST_EVENT_ROWS = Math.ceil(WINDOW_VIEWPORT.height / EVENT_ROW_FLOOR_PX) + 2 * OVERSCAN;

// SLOW(>=2s): 650 comments seeded through the API and four pages of events scrolled through.
test("Activity mounts one window of 650 events and reads the next page only at the end", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A long history" });
  await tenAtATime(650, (index) => createComment(issue.key, { body: `Note ${index + 1}.` }, agent));
  const [newest] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
  expect(newest?.seq, "the seed wrote 650 events").toBeGreaterThan(650);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WINDOW_VIEWPORT);
    const order: string[] = [];
    const eventPage = (url: URL) =>
      url.pathname === `/api/v2/issues/${issue.key}/events` &&
      url.searchParams.get("limit") === "200";
    page.on("response", async (response) => {
      if (response.request().method() !== "GET" || !eventPage(new URL(response.url()))) return;
      const { items: events } = (await response.json()) as { items: { seq: number }[] };
      order.push(...events.map((event) => String(event.seq)));
    });
    const reads = readsOf(
      page,
      (request) => request.method() === "GET" && eventPage(new URL(request.url()))
    );
    await page.goto(`/issues/${issue.key}/activity`);
    const list = page.getByRole("list", { name: "Issue activity" });
    await expect(list.locator(EVENT_ROWS.rows).first()).toBeVisible();
    await expect.poll(() => order.length).toBe(200);
    const bounds = { ...EVENT_ROWS, max: MOST_EVENT_ROWS, order };
    const opened = await expectMountedRows(page, bounds);
    expect(reads, "a page was read before the reader reached the end").toHaveLength(1);

    const events = newest?.seq ?? 0;
    for (const pages of [2, 3, 4]) {
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await expect.poll(() => reads.length).toBe(pages);
      await expect.poll(() => order.length).toBe(Math.min(pages * 200, events));
      await expectMountedRows(page, bounds);
    }
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(list.locator(`[data-event-seq="${order.at(-1)}"]`)).toBeInViewport();
    await expect(list.locator(`[data-event-seq="${order[0]}"]`)).toHaveCount(0);
    await expectMountedRows(page, bounds);
    expect(reads, "a page was read past the end of the list").toHaveLength(4);

    await page.evaluate(() => window.scrollTo(0, 0));
    const first = list.locator(`[data-event-seq="${order[0]}"]`);
    await first.getByRole("button", { name: "Pin" }).focus();
    let landed: string | null = null;
    for (let press = 0; press < 400 && landed === null; press += 1) {
      await page.keyboard.press("Tab");
      const seq = await page.evaluate(
        () =>
          document.activeElement?.closest("[data-event-seq]")?.getAttribute("data-event-seq") ??
          null
      );
      if (seq === null) throw new Error(`Tab left the list at ${await describeFocus(page)}`);
      if (!opened.includes(seq)) landed = seq;
    }
    expect(landed, "Tab never reached a row the window had not mounted").not.toBeNull();
    await expectMountedRows(page, bounds);

    await page.evaluate(() => window.scrollTo(0, 0));
    await first.getByRole("button", { name: "Pin" }).focus();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight / 2));
    await expect(first).toHaveCount(0);
    await expect(list, "the focus left the list when its row left the window").toBeFocused();
    await page.evaluate(() => window.scrollTo(0, 0));
    await expect(first).toBeFocused();
    await frameAndTask(page);
    expect(await mountedKeys(page, EVENT_ROWS)).toContain(order[0]);
  } finally {
    await alice.close();
  }
});

async function seedComments(count: number) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A long history" });
  await tenAtATime(count, (index) =>
    createComment(issue.key, { body: `Note ${index + 1}.` }, agent)
  );
  const [newest] = await getIssueEvents(issue.key, { limit: 1, order: "desc" });
  expect(newest?.seq, `the seed wrote ${count} events`).toBeGreaterThan(count);
  return { issue, newest: newest?.seq ?? 0 };
}

// SLOW(>=2s): 250 comments seeded through the API and a refused page of older events.
test("a refused page of older events keeps the drawn events and offers Retry beside them", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { issue } = await seedComments(250);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WINDOW_VIEWPORT);
    const olderPage = (url: URL) =>
      url.pathname === `/api/v2/issues/${issue.key}/events` && url.searchParams.has("before");
    const olderReads = readsOf(page, (request) => olderPage(new URL(request.url())));
    await page.route(olderPage, (route) =>
      route.fulfill({ body: JSON.stringify({ error: "the log is down" }), status: 500 })
    );
    await page.goto(`/issues/${issue.key}/activity`);
    const list = page.getByRole("list", { name: "Issue activity" });
    await expect(list.locator(EVENT_ROWS.rows).first()).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(page.getByRole("alert")).toHaveText("Could not load older activity.");
    await expect(page.getByText("Could not load the activity.")).toHaveCount(0);
    expect(await list.locator(EVENT_ROWS.rows).count()).toBeGreaterThan(0);
    const refused = olderReads.length;
    expect(refused, "no older page was requested").toBeGreaterThan(0);

    // A live event is drawn at once above the others, and then the page reads the newest events
    // again; that read ends the list one event later, as any refreshed first page does. Wait for
    // that read and its list, not for the moment between the two.
    const oldestSeq = await list.locator(EVENT_ROWS.rows).last().getAttribute(EVENT_ROWS.key);
    expect(oldestSeq).toMatch(/^\d+$/);
    const note = "A live note.";
    const newestRead = page.waitForResponse(async (response) => {
      const url = new URL(response.url());
      return (
        url.pathname === `/api/v2/issues/${issue.key}/events` &&
        url.searchParams.get("sort") === "-seq" &&
        (await response.text().catch(() => "")).includes(note)
      );
    });
    await createComment(issue.key, { body: note }, agent);
    await (await newestRead).finished();
    await expect(list.locator(`[data-event-seq="${oldestSeq}"]`)).toHaveCount(0, {
      timeout: 15_000,
    });
    await frameAndTask(page);
    await page.waitForTimeout(1_000);
    expect(olderReads, "a live event asked for the refused page again without Retry").toHaveLength(
      refused
    );
    await expect(page.getByRole("alert")).toHaveText("Could not load older activity.");

    await page.unroute(olderPage);
    await page.getByRole("button", { name: "Retry" }).click();
    await expect.poll(() => olderReads.length).toBeGreaterThan(refused);
    await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: /^(Load older|Loading…|Retry)$/ }),
      "the older page never landed"
    ).toHaveCount(0);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(list.locator('[data-event-seq="1"]')).toBeInViewport();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 255 comments written through the API while the reader is in the history.
test("a live batch of 55 events above the reader leaves the reader's event where it was", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { issue, newest } = await seedComments(200);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WINDOW_VIEWPORT);
    let headSeq = 0;
    page.on("response", async (response) => {
      const url = new URL(response.url());
      if (
        response.request().method() !== "GET" ||
        url.pathname !== `/api/v2/issues/${issue.key}/events` ||
        url.searchParams.get("sort") !== "-seq"
      ) {
        return;
      }
      const { items: events } = (await response.json()) as { items: { seq: number }[] };
      headSeq = Math.max(headSeq, events[0]?.seq ?? 0);
    });
    await page.goto(`/issues/${issue.key}/activity`);
    const list = page.getByRole("list", { name: "Issue activity" });
    await expect(list.locator(EVENT_ROWS.rows).first()).toBeVisible();
    await expect.poll(() => headSeq).toBe(newest);
    await page.evaluate(() => window.scrollTo(0, 2_500));
    await frameAndTask(page);
    await frameAndTask(page);
    const reading = await page.evaluate(() => {
      const row = [...document.querySelectorAll<HTMLElement>("[data-event-seq]")].find(
        (each) => each.getBoundingClientRect().top >= 0
      );
      return { seq: row?.dataset.eventSeq ?? "", top: row?.getBoundingClientRect().top ?? -1 };
    });
    expect(reading.seq, "no event row is on screen").not.toBe("");

    await tenAtATime(55, (index) =>
      createComment(issue.key, { body: `Late note ${index + 1}.` }, agent)
    );
    await expect.poll(() => headSeq).toBe(newest + 55);
    await frameAndTask(page);
    await frameAndTask(page);
    const row = list.locator(`[data-event-seq="${reading.seq}"]`);
    await expect(row).toHaveCount(1);
    const box = await row.boundingBox();
    expect(
      Math.abs((box?.y ?? Number.POSITIVE_INFINITY) - reading.top),
      "the reader's event moved when events arrived above it"
    ).toBeLessThanOrEqual(1);
  } finally {
    await alice.close();
  }
});
