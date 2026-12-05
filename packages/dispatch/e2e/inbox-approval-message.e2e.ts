/** @stack real the reading pane draws the document under review from its live room */
import {
  answerAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { holdFirstRequest } from "./editor";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import { SPLIT_WIDTH } from "./reading-pane";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The question an approval request asks, in the Inbox's reading column (INFRA-963): the
 * requester's own words, rendered as markdown above the document inside the column's one
 * scroller, and drawn by the question's own card instead wherever the column cannot open that
 * document - so the question is on screen once either way. Under that question the column draws
 * the replies on the request's own ask and the box a reply is written in, as every ask card does.
 *
 * Every document here is made up: this repository is public, so nothing names a real person, host
 * or project. The seed is built from `e2e/api.ts`, `e2e/seed.ts` and `e2e/users.ts` alone, so this
 * file runs against the commit before the block and fails there.
 *
 * No row is tagged `@phone`: the column is drawn from `SPLIT_WIDTH`, which the `chromium`
 * project's own 1280 px meets and the `iphone` project's 390 px never does.
 */

const session = {
  actor: { id: "e2e-approval-message", kind: "session" as const },
  as: "agent" as const,
};

const PROJECT = "MSG";

/** The list every row reads: the cleared assignee filter, so a question nobody holds is listed. */
const INBOX = "/?assignee=everyone";

/** The address the Inbox writes for a selected row (`buildInboxPath`: the item, then the filter). */
function inboxAt(askId: string): string {
  return `/?item=${askId}&assignee=everyone`;
}

/** The column's own read of the document, which is the read every row here holds or refuses: the
 *  document's metadata, not its text, and no other route under that id. */
function documentRead(artifactId: string): RegExp {
  return new RegExp(`/api/v1/artifacts/${artifactId}$`, "u");
}

// ---------------------------------------------------------------------------
// The document every row approves, and the three questions asked about it.
// ---------------------------------------------------------------------------

const WORDS_BEFORE = "The retry budget is three attempts per lease.";
const WORDS_AFTER = "The retry budget is seven attempts per lease.";
const REMOVED_WORD = "three";
const ADDED_WORD = "seven";
const SPEC = [
  "# Mirror rollout",
  "",
  "The mirror replays what the ledger wrote while it was away.",
  "",
  WORDS_BEFORE,
  "",
].join("\n");

/** A question of two paragraphs, with a list and a link in it: what a plain-text block would
 *  show as its own markup, and a rendered one shows as list items and an anchor. */
const RICH_OPENING = "The ledger moves onto the mirror clock this week, in two steps:";
const RICH_STEPS = [
  "the ledger stops writing its own clock;",
  "the mirror answers for it from then on.",
];
const RICH_LINK_TEXT = "the rollout note";
const RICH_LINK_HREF = "https://example.test/rollout-note";
const RICH_CLOSING = `The window and the rollback are written down in ${RICH_LINK_TEXT}.`;
const RICH_SUMMARY = [
  RICH_OPENING,
  "",
  ...RICH_STEPS.map((step) => `- ${step}`),
  "",
  `The window and the rollback are written down in [${RICH_LINK_TEXT}](${RICH_LINK_HREF}).`,
].join("\n");

/** The question the held row asks: one line, since that row is about when the block is drawn. */
const HELD_SUMMARY = "The mirror takes the clock on Thursday.";

/** The question the refused row asks. Its mark sits in the second paragraph on purpose: the
 *  short row draws the whole question through the one renderer on one line, so the mark is on
 *  the page twice, once in that row and once in the drawn question body, and a count of it
 *  shows the body drawn once. */
const FALLBACK_MARK = "The fallback note names the window and who signs it off.";
const FALLBACK_SUMMARY = `The export window moves to Sunday.\n\n${FALLBACK_MARK}`;

/** The question the two-document row asks. */
const TWO_DOCUMENT_SUMMARY = "The live sync replaces the nightly export.";

/** The question the replied-to row asks. */
const REPLIED_SUMMARY = "The ledger hands its clock to the mirror at the next lease.";
/** The two replies the request's ask carries before the reader opens it, one of each kind of
 *  author: a person's question about the request, and the agent's answer to it. */
const PERSON_REPLY = "Does the mirror keep the clock if the lease moves mid-replay?";
const AGENT_REPLY = "It does: the lease carries the clock's last reading to whoever holds it next.";
/** What the reader writes in the request's one note box and sends as a plain reply. */
const READER_REPLY = "Then name that reading in the rollout note before I approve.";

const VERIFICATION = [
  "# Verification",
  "",
  "The mirror answers a replay request within one minute of the lease moving.",
  "",
].join("\n");

interface Seed {
  artifactId: string;
  askId: string;
  /** The issue the request is on, where a reply on its ask is posted. */
  issueKey: string;
  /** The question the server wrote: its own `Approve …?` prefix, then the summary. */
  question: string;
  specName: string;
}

/** One issue, one spec at version 1, and one open request to approve it with `summary`. */
async function seedApproval(summary: string): Promise<Seed> {
  await createProject({ key: PROJECT, name: "Mirror rollout" });
  const issue = await createIssue({ project: PROJECT, spec: SPEC, title: "Mirror rollout" });
  const artifactId = issue.primary_artifact_id;
  const opened = withOpenedAsk(await requestApproval(artifactId, { summary }, session));
  expect(opened.version).toBe(1);
  const spec = await getArtifact(artifactId);
  expect(opened.ask.question).toBe(`Approve ${spec.name} (version 1)? ${summary}`);
  return {
    artifactId,
    askId: opened.ask.id,
    issueKey: issue.key,
    question: opened.ask.question,
    specName: spec.name,
  };
}

/**
 * The same issue with a Verification document beside its spec, the spec approved at version 1 and
 * edited since, and one request - opened with `include_verification` - to approve version 2 of the
 * spec and version 1 of the Verification document together.
 */
async function seedTwoDocuments(): Promise<Seed> {
  await createProject({ key: PROJECT, name: "Mirror rollout" });
  const issue = await createIssue({ project: PROJECT, spec: SPEC, title: "Mirror rollout" });
  const artifactId = issue.primary_artifact_id;

  // An approval of version 1 is what the request below is marked against, so the document the
  // column draws beside the question carries the marks of what changed since.
  const first = withOpenedAsk(
    await requestApproval(artifactId, { summary: "The first draft." }, session)
  );
  await answerAsk(
    first.ask.id,
    { expected_edited_at: null, selected: ["Approve"] },
    { login: "alice" }
  );
  await editArtifact(
    artifactId,
    {
      ops: [{ find: WORDS_BEFORE, op: "replace", with: WORDS_AFTER }],
      summary: "The longer retry budget",
    },
    session
  );

  const verification = await createIssueArtifact(issue.key, {
    content: VERIFICATION,
    name: "verification.md",
  });
  const opened = withOpenedAsk(
    await requestApproval(
      artifactId,
      { include_verification: true, summary: TWO_DOCUMENT_SUMMARY },
      session
    )
  );
  expect(opened.version).toBe(2);
  const spec = await getArtifact(artifactId);
  // `docs.ApprovalQuestion` writes every document the request names, each with its own version.
  expect(opened.ask.question).toBe(
    `Approve ${spec.name} (version 2) and ${verification.artifact.name} (version 1)? ` +
      TWO_DOCUMENT_SUMMARY
  );
  return {
    artifactId,
    askId: opened.ask.id,
    issueKey: issue.key,
    question: opened.ask.question,
    specName: spec.name,
  };
}

// @pr: An approval: the reading pane has to draw the request's whole question above the document it asks about.
test("the reading pane draws the request's whole question as markdown above the document @pr", async ({
  browser,
}) => {
  const seed = await seedApproval(RICH_SUMMARY);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);

    // Nothing is clicked: the Inbox selects the first row when it opens, and this list holds one.
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);

    // The whole question, not the one line a short row shows: the server's own prefix with the
    // summary's first paragraph, and then the parts that only a renderer draws - the list as list
    // items, and the link as an anchor to where it points.
    const question = pane.getByTestId("pane-approval-question");
    await expect(question).toContainText(`Approve ${seed.specName} (version 1)? ${RICH_OPENING}`);
    await expect(question.getByRole("listitem")).toHaveText(RICH_STEPS);
    await expect(question.getByRole("link", { name: RICH_LINK_TEXT })).toHaveAttribute(
      "href",
      RICH_LINK_HREF
    );
    await expect(question).toContainText(RICH_CLOSING);

    // In the column's one scroller, above the document: a reader who scrolls past the question
    // has the whole column for the document under it.
    await expect(paneScroller(page).getByTestId("pane-approval-question")).toHaveCount(1);
    const drawn = pane.getByRole("region", { name: "Document version 1" });
    await expect(drawn).toBeVisible();
    const questionFirst = await drawn.evaluate((version) => {
      const block = document.querySelector('[data-testid="pane-approval-question"]');
      if (block === null) {
        throw new Error("the pane drew no approval question beside the document it drew");
      }
      return (block.compareDocumentPosition(version) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    });
    expect(questionFirst).toBe(true);
  } finally {
    await alice.close();
  }
});

test("the approval question stands while the document's skeleton does", async ({ browser }) => {
  const seed = await seedApproval(HELD_SUMMARY);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);

    // Installed before the navigation, so the column's read of the document is held from the
    // first attempt it makes and the document's place holds the skeleton.
    const read = await holdFirstRequest(page, documentRead(seed.artifactId));
    await page.goto(inboxAt(seed.askId));

    const opening = pane.getByRole("status", { name: `Opening ${seed.specName}` });
    await expect(opening).toBeVisible();
    const question = pane.getByTestId("pane-approval-question");
    await expect(question).toHaveText(seed.question);
    await expect(paneScroller(page).getByTestId("pane-approval-question")).toHaveCount(1);
    // Both at once: the question is the pane's own and waits on none of the document's reads.
    await expect(opening).toBeVisible();
    await expect(pane.getByRole("region", { name: /^Document version/u })).toHaveCount(0);

    // The held read is let through at the end of the row, so no request is left hanging, and the
    // document takes the skeleton's place under the question that stood all along.
    await (await read.held).continue();
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    await expect(question).toHaveText(seed.question);
  } finally {
    await alice.close();
  }
});

test("an approval whose document cannot be read falls back to the card, which draws the question once", async ({
  browser,
}) => {
  const seed = await seedApproval(FALLBACK_SUMMARY);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);

    // Every attempt is refused, not the first alone: the shared client retries a 5xx twice, so a
    // route that lets the later attempts through never reaches the fallback at all.
    let refused = 0;
    await page.route(`**/api/v1/artifacts/${seed.artifactId}`, async (route) => {
      refused += 1;
      await route.fulfill({
        body: JSON.stringify({
          code: "DOC_SERVICE_UNAVAILABLE",
          error: "document service is unavailable",
        }),
        contentType: "application/json",
        status: 500,
      });
    });
    await page.goto(inboxAt(seed.askId));
    await expect.poll(() => refused).toBeGreaterThanOrEqual(3);

    // The card takes the document's place, and the block above it is not drawn: the card asks
    // the whole question itself, in its own frame, so the question is in the pane once - the
    // request's question block is the card's (dispatch://INFRA-6758, c-fixes row 13).
    const card = pane.getByTestId(`ask-${seed.askId}`);
    await expect(card).toBeVisible();
    await expect(pane.getByTestId("pane-approval-question")).toHaveCount(1);
    await expect(card.getByText(FALLBACK_MARK)).toHaveCount(1);
    await expect(pane.getByText(FALLBACK_MARK)).toHaveCount(1);
    // Twice on the page in all: the list row draws the same subject in its own line, which the
    // one renderer flattens whole where the regular-expression stripper it replaced
    // showed its first line alone.
    await expect(page.getByText(FALLBACK_MARK)).toHaveCount(2);
  } finally {
    await alice.close();
  }
});

test("a request naming the spec and the Verification document names both above the marked document", async ({
  browser,
}) => {
  const seed = await seedTwoDocuments();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    await page.goto(inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);

    // One question naming both documents, each at the version this request names.
    const question = pane.getByTestId("pane-approval-question");
    await expect(question).toHaveText(seed.question);
    await expect(question).toContainText("verification.md (version 1)");

    // The question displaced nothing: the document below it is the version Approve approves, and
    // it carries the marks of every word changed since the approved version 1.
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    const changed = pane.locator(".dispatch-change-block");
    await expect(changed).toHaveCount(1);
    await expect(changed.locator(".dispatch-change-added")).toHaveText([ADDED_WORD]);
    await expect(changed.locator(".dispatch-change-removed-words")).toHaveText([REMOVED_WORD]);
  } finally {
    await alice.close();
  }
});

/** Whether each of `selectors` names an element of the reading column, each one further down it
 *  than the one before: what a reader scrolling the column meets first, then next. */
function drawnInOrder(page: Page, selectors: readonly string[]): Promise<boolean> {
  return inboxPane(page).evaluate((column, wanted) => {
    let above: Element | null = null;
    for (const selector of wanted) {
      const node = column.querySelector(selector);
      if (node === null) {
        return false;
      }
      if (
        above !== null &&
        (above.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING) === 0
      ) {
        return false;
      }
      above = node;
    }
    return true;
  }, selectors);
}

// Verification c-a1 (version 22) names this row: at `main` the column draws the request's
// question and the document's version and no reply on its ask, so the row fails at the first
// reply it reads.
test("the reading-pane row for an approval request with replies on its ask: each reply under the question, and one box, whose Reply adds one", async ({
  browser,
}) => {
  const seed = await seedApproval(REPLIED_SUMMARY);
  // Oldest first: a person's question on the request, then the agent's answer to it.
  await createComment(seed.issueKey, { ask_id: seed.askId, body: PERSON_REPLY }, { login: "bob" });
  await createComment(seed.issueKey, { ask_id: seed.askId, body: AGENT_REPLY }, session);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    await page.goto(inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);

    const question = pane.getByTestId("pane-approval-question");
    await expect(question).toHaveText(seed.question);

    // Each reply on the ask, in the column's one scroller, in the ask's own thread.
    const thread = paneScroller(page).getByTestId(`thread-${seed.askId}`);
    await expect(thread.getByText(PERSON_REPLY, { exact: true })).toBeVisible();
    await expect(thread.getByText(AGENT_REPLY, { exact: true })).toBeVisible();

    // The version the request asks about is still drawn, and each reply stands under the
    // question, below that document: the card draws the question, the request's state, the
    // document and then the thread (dispatch://INFRA-6758; the design's Part 2, 9.6 rows 3
    // and 4, "The document, inside the card, after the question and before the thread").
    const drawn = pane.getByRole("region", { name: "Document version 1" });
    await expect(drawn).toBeVisible();
    expect(
      await drawnInOrder(page, [
        '[data-testid="pane-approval-question"]',
        '[aria-label="Document version 1"]',
        `[data-testid="thread-${seed.askId}"]`,
      ])
    ).toBe(true);

    // One box, and it is the note every send of the request carries: the thread draws no reply
    // box of its own under an open request, where a second, empty box stood beside the note
    // (the accepted root R37, "one box"; step 9's review, fix 6). That one box still sends a
    // plain reply, through its own quiet "Reply" beside Approve and Request changes
    // (INFRA-6758's architect, 2026-12-03): the thread draws the reply, the box empties, and
    // the server holds it after the two that were there, as `main`'s row read them.
    await expect(thread.getByRole("textbox", { name: "Reply" })).toHaveCount(0);
    const box = pane.locator("[data-ask-answer]");
    await expect(box).toHaveCount(1);
    await box.fill(READER_REPLY);
    await pane
      .locator("[data-ask-box-controls]")
      .first()
      .getByRole("button", { exact: true, name: "Reply" })
      .click();
    await expect(thread.getByText(READER_REPLY, { exact: true })).toBeVisible();
    await expect(box).toHaveValue("");
    await expect
      .poll(async () => ((await getAsk(seed.askId)).replies ?? []).map((reply) => reply.body))
      .toEqual([PERSON_REPLY, AGENT_REPLY, READER_REPLY]);
    // The reply approved nothing: the request is open and its documents still await the
    // reader, and both sends that answer it stand where they stood.
    expect((await getAsk(seed.askId)).ask.state).toBe("open");
    expect((await getArtifact(seed.artifactId, { login: "alice" })).approval?.state).toBe(
      "awaiting"
    );

    // The answer controls and the version stand as they were. This part answers the request
    // under the thread, in the card's own answer line, and its pane head draws no Approve
    // (dispatch://INFRA-6758; the design's Part 2, 9.6 row 4, "The discussion and the answer
    // controls, after the document", and 9.4).
    for (const name of ["Approve", "Request changes"]) {
      await expect(
        pane.locator("[data-ask-box-controls]").first().getByRole("button", { exact: true, name })
      ).toBeVisible();
    }
    await expect(
      pane.locator("header").getByRole("button", { exact: true, name: "Approve" })
    ).toHaveCount(0);
    await expect(drawn).toBeVisible();
  } finally {
    await alice.close();
  }
});

// A note the reader types in the approval request's one box, in the reading pane, and has not
// sent is a draft on an open ask. Wherever else the same request is drawn, that box holds the
// same draft and no drawing reads it as a reply typed under a settled ask that has since
// opened again: that note says the reply "was not sent" and stands in a composer's place,
// though nothing settled and nothing was refused. The box is the note Approve and Request
// changes carry, the card's only one, where a second, empty reply box stood beside it (step
// 9's review, fix 6). Below the reading column the Inbox reads the open row in place of the
// list, in the column's own pane, and the request is drawn as a card in the Inbox drawer, at
// every width: the row reads both.
test("a note typed in the approval pane and not sent is the ask's own draft, and no drawing reads it as a reply that was not sent", async ({
  browser,
}) => {
  const seed = await seedApproval(REPLIED_SUMMARY);
  await createComment(seed.issueKey, { ask_id: seed.askId, body: PERSON_REPLY }, { login: "bob" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await page.goto(inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);
    const thread = paneScroller(page).getByTestId(`thread-${seed.askId}`);
    await expect(thread.getByText(PERSON_REPLY, { exact: true })).toBeVisible();
    const draft = "A note I have not sent yet.";
    const box = inboxPane(page).locator("[data-ask-answer]");
    await expect(box, "the pane draws the request's one box").toHaveCount(1);
    await box.fill(draft);
    await expect(box).toHaveValue(draft);
    // The box a drawing of the ask draws a reply it reads as unsent in, by the id it gives that
    // box (`UnsentReply`, web/src/features/inbox/AskThread.tsx), and the note that box says.
    const unsent = async () => {
      await nextFrames(page);
      await expect(page.getByTestId("ask-unsent-reply")).toHaveCount(0);
      await expect(page.getByText(/opened again before you sent your reply/)).toHaveCount(0);
    };

    // Below the column, the reading view draws the same pane: its box holds the draft.
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH - 1 });
    await selectRow(page, seed.askId);
    await expect(box, "the reading view's box holds the draft").toHaveValue(draft);
    await unsent();

    // The drawer draws the request as its card, over another page: the card reads the draft
    // and says nothing of a reply that was not sent. The card is read by what answers an
    // approval, which is a button and no option row (dispatch://INFRA-6758; the design's Part
    // 2, 9.2 row 10d, "An approval: 'Approve' (the one primary) and 'Request changes'"). The
    // drawer's rows are closed until one is pressed, and the open one is the card (the
    // design's Part 2, 9.1; `e2e/header-ask-card.e2e.ts` row 58).
    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await navigateInApp(page, `/issues/${seed.issueKey}`);
    await peekTrigger(page).click();
    const row = drawer(page).locator(`[data-inbox-row="${seed.askId}"]`).first();
    await expect(row, "the drawer's row for the request").toBeVisible();
    await row.locator("time").first().click();
    const card = drawer(page).getByTestId(`ask-${seed.askId}`);
    await expect(card).toBeVisible();
    await expect(card.getByRole("button", { name: /^Approve/ })).toBeVisible();
    await expect(
      card.locator("[data-ask-answer]"),
      "the drawer's card holds the draft in its box"
    ).toHaveValue(draft);
    await unsent();
    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);

    // The draft is still the ask's, so the card had a draft to read: the pane drawn again
    // holds it in its box.
    await navigateInApp(page, inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);
    await expect(box, "the pane's box keeps the draft").toHaveValue(draft);
  } finally {
    await alice.close();
  }
});
