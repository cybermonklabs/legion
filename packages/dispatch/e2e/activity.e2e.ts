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
import { expectNoneOf } from "./none-of";
import { sql } from "./psql";
import { setEventCreatedAt, sqlLiteral } from "./seed";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-activity-agent", kind: "session" as const },
  as: "agent" as const,
};

// The other half of `e2e/conversation.e2e.ts`'s "one card per conversation and no event row":
// the rows the Conversation leaves out are all here, on an issue seeded exactly the same way.
// @pr: The issue's event history, which no other row reads whole.
test("the Activity tab lists the event rows the Conversation does not draw @pr", async ({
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
    // The three kinds the Conversation never draws, each a line of its own.
    for (const description of ["updated the issue", "claimed the issue", "added note.md"]) {
      await expect(rows.filter({ hasText: description })).toHaveCount(1);
    }
    expect(await rows.count()).toBeGreaterThanOrEqual(3);
    // The Conversation's list is not here, and this list carries no conversation card.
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
      INSERT INTO events (issue_key, seq, type, actor, payload, notify, published_at)
      SELECT key, last_seq, 'issue.pull_request_closed', ${sqlLiteral(JSON.stringify(actor))}::jsonb,
             ${sqlLiteral(JSON.stringify(payload))}::jsonb, false, now() FROM bumped
      RETURNING type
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
// the read watermark set, before one cold load of the Activity tab.
test("Activity breaks its rows by day and marks where the reader stopped", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Dividers" });
  await createMessage(issue.key, { body: "First yesterday" }, agent);
  await createMessage(issue.key, { body: "Second yesterday" }, agent);
  await createMessage(issue.key, { body: "Third today" }, agent);
  await createMessage(issue.key, { body: "Fourth today" }, agent);

  const events = await getIssueEvents(issue.key, { limit: 100 });
  const first = events.find(
    (event) => event.type === "message.created" && event.payload.body === "First yesterday"
  );
  const second = events.find(
    (event) => event.type === "message.created" && event.payload.body === "Second yesterday"
  );
  const third = events.find(
    (event) => event.type === "message.created" && event.payload.body === "Third today"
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
    // The Activity tab reads the watermark; it never writes it. Only the Conversation does.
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
    // The dividers are the list's labelled items: a day's, and the unread watermark's.
    const dividers = list.locator("li[aria-label]");
    await expect(dividers).toHaveCount(3);
    expect(
      await dividers.evaluateAll((items) => items.map((item) => item.getAttribute("aria-label")))
    ).toEqual(["Today", "Yesterday", "New since you last read"]);

    // A row is an event line: it reads the event's description ("sent a message"), never the
    // message's own body, so the rows the dividers fall between are found by the
    // `data-event-seq` each row carries.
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
    // Newest first: the divider sits below the oldest unread row and above the newest row the
    // reader had already seen.
    expect(unreadIndex).toBeGreaterThan(thirdIndex);
    expect(unreadIndex).toBeLessThan(secondIndex);

    // Nothing the tab did wrote the reader's watermark, and the Conversation is the control:
    // its own write is what says the page had the chance to make one.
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
    await expect(row.getByRole("button", { name: "Unpin" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    await expect(margin.getByText("Issue updated")).toBeVisible();
    await margin.getByRole("button", { name: "Unpin" }).click();
    await expect(margin.getByText("No pinned items.")).toBeVisible();
    await expect(row.getByRole("button", { name: "Pin" })).toHaveAttribute("aria-pressed", "false");
  } finally {
    await alice.close();
  }
});

// A question an agent wrote is Markdown wherever the reader meets it. The Activity line and the
// margin's event line for the edit each format it at one line, so neither leaks the `**`, the
// list dash or the backticks its author typed.

/** The question the ask is edited into: a whole little document, bold words, a list and a
 *  fenced command, so a line drawing it as its source would leak one of them. */
const editedQuestion = [
  "**Hold** the release until Monday?",
  "",
  "- the nightly build is red",
  "",
  "```sh",
  "bun run verify",
  "```",
].join("\n");

/** What one line of that question reads as, every block of it on the one line a quote gets. */
const editedOnOneLine = "Hold the release until Monday? the nightly build is red bun run verify";

/** The source characters of `editedQuestion`'s bold, its list and its fence, each of which a
 *  line drawing it as its source would show. */
const editedSources = ["**", "- the nightly", "`"];

/** The question as it was first asked, which the ask's `asked` line quotes. */
const askedQuestion = "**Ship** the release tonight?";

/** Its one source character: the bold. It holds no list and no fence. */
const askedSources = ["**"];

/** An issue holding an ask asked with a bold question and then edited into `editedQuestion`. */
async function seedEditedAsk(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Formatted questions" });
  const ask = await createAsk(issue.key, { question: askedQuestion }, agent);
  await editAsk(ask.id, { question: editedQuestion }, agent);
  return issue.key;
}

/** No source character of `quoted`'s formatting (`sources`) is anywhere in `where`, and every
 *  quote it holds is the one clamped line the row gives it. Each of `sources` is first held to
 *  the text `where` quotes, so each absence read here is one a line drawing that text as its
 *  source would fail. */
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
  // One line, cut by the browser rather than by the words: the quote is a clamped preview.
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

    // The bold words are bold, the app's own words around them are still the app's, and the
    // source characters are gone from both lines.
    await expect(asked.locator("strong")).toHaveText("Ship");
    await expect(edited.locator("strong")).toHaveText("Hold");
    await expect(asked).toContainText("asked “Ship the release tonight?”");
    await expect(edited).toContainText(`edited the question "${editedOnOneLine}"`);
    // The fence is a code element holding the command, not three backticks and a language.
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

// The margin's event line is `eventDescription`'s, drawn by `EventBody`: the same quote, drawn
// the same way as the Activity tab's own line.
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
    await expect(edited.getByRole("button", { name: "Unpin" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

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

// The fake listener holds no record of `ghost`, so the mention is refused as `no live session
// ghost` and its receipt settles `failed`: the row must not read as a delivery.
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
    await expect(list).not.toContainText("delivered a comment mention");
  } finally {
    await alice.close();
  }
});

// A comment body is bounded block by block, so one far longer than an event carries rides as
// its first part and the event says so. The row a reader opens then shows the part it has and,
// under it, a link to the comment's own page, which reads the stored body whole. The margin's
// Pinned tab is where the Activity tab draws an event's body, so the row is pinned first.
test("an Activity row whose comment event carried the body in part links to the whole comment", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment longer than one event" });
  // Two 20,000-unit paragraphs: each is inside the 32,000-unit block bound, and together they
  // are past the 32,000 units one event carries, so the event keeps the first paragraph alone.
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
      .filter({ hasText: "commented on" });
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
