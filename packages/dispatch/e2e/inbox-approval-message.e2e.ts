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
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-approval-message", kind: "session" as const },
  as: "agent" as const,
};

const PROJECT = "MSG";

const INBOX = "/?assignee=everyone";

function inboxAt(askId: string): string {
  return `/?item=${askId}&assignee=everyone`;
}

const QUESTION = "[data-ask-question]";

const FOOT = "[data-held-foot]";
const NOTE = { name: "Note (optional)" } as const;

function documentRead(artifactId: string): RegExp {
  return new RegExp(`/api/v1/artifacts/${artifactId}$`, "u");
}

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

const HELD_SUMMARY = "The mirror takes the clock on Thursday.";

const FALLBACK_MARK = "The fallback note names the window and who signs it off.";
const FALLBACK_SUMMARY = `The export window moves to Sunday.\n\n${FALLBACK_MARK}`;

const TWO_DOCUMENT_SUMMARY = "The live sync replaces the nightly export.";

const REPLIED_SUMMARY = "The ledger hands its clock to the mirror at the next lease.";
const PERSON_REPLY = "Does the mirror keep the clock if the lease moves mid-replay?";
const AGENT_REPLY = "It does: the lease carries the clock's last reading to whoever holds it next.";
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
  issueKey: string;
  question: string;
  specName: string;
}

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

async function seedTwoDocuments(): Promise<Seed> {
  await createProject({ key: PROJECT, name: "Mirror rollout" });
  const issue = await createIssue({ project: PROJECT, spec: SPEC, title: "Mirror rollout" });
  const artifactId = issue.primary_artifact_id;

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

test("the reading pane draws the request's whole question as markdown above the document", async ({
  browser,
}) => {
  const seed = await seedApproval(RICH_SUMMARY);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);

    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);

    const question = pane.locator(QUESTION);
    await expect(question).toContainText(`Approve ${seed.specName} (version 1)? ${RICH_OPENING}`);
    await expect(question.getByRole("listitem")).toHaveText(RICH_STEPS);
    await expect(question.getByRole("link", { name: RICH_LINK_TEXT })).toHaveAttribute(
      "href",
      RICH_LINK_HREF
    );
    await expect(question).toContainText(RICH_CLOSING);

    await expect(paneScroller(page).locator(QUESTION)).toHaveCount(1);
    const drawn = pane.getByRole("region", { name: "Document version 1" });
    await expect(drawn).toBeVisible();
    const questionFirst = await drawn.evaluate((version, selector) => {
      const block = document.querySelector(`[data-testid="inbox-pane"] ${selector}`);
      if (block === null) {
        throw new Error("the pane drew no approval question beside the document it drew");
      }
      return (block.compareDocumentPosition(version) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    }, QUESTION);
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

    const read = await holdFirstRequest(page, documentRead(seed.artifactId));
    await page.goto(inboxAt(seed.askId));

    const opening = pane.getByRole("status", { name: `Opening ${seed.specName}` });
    await expect(opening).toBeVisible();
    const question = pane.locator(QUESTION);
    await expect(question).toHaveText(seed.question);
    await expect(paneScroller(page).locator(QUESTION)).toHaveCount(1);
    await expect(opening).toBeVisible();
    await expect(pane.getByRole("region", { name: /^Document version/u })).toHaveCount(0);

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

    const card = pane.getByTestId(`ask-${seed.askId}`);
    await expect(card).toBeVisible();
    await expect(pane.locator(QUESTION)).toHaveCount(1);
    await expect(card.getByText(FALLBACK_MARK)).toHaveCount(1);
    await expect(pane.getByText(FALLBACK_MARK)).toHaveCount(1);
    await expect(page.getByText(FALLBACK_MARK)).toHaveCount(2);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the document read is refused through the client's own retries before the failure is drawn.
test("an approval whose document cannot be read says so with Retry, keeps no room for the unread document, and Retry draws it", async ({
  browser,
}) => {
  const seed = await seedApproval(FALLBACK_SUMMARY);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    const refusedRead = `**/api/v1/artifacts/${seed.artifactId}`;
    await page.route(refusedRead, (route) =>
      route.fulfill({
        body: JSON.stringify({
          code: "DOC_SERVICE_UNAVAILABLE",
          error: "document service is unavailable",
        }),
        contentType: "application/json",
        status: 500,
      })
    );
    await page.goto(inboxAt(seed.askId));

    const card = pane.getByTestId(`ask-${seed.askId}`);
    const failure = card.getByRole("alert").filter({ hasText: "Could not open spec.md." });
    const retry = failure.getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible();
    const held = await card.locator("[data-approval-held]").boundingBox();
    const failed = await failure.boundingBox();
    expect(held, "the card draws the box the document stands in").not.toBeNull();
    expect(failed, "the card draws the failure").not.toBeNull();
    expect(
      (held?.height ?? 0) - (failed?.height ?? 0),
      "the box under the question keeps no room for the document it could not read"
    ).toBeLessThan(40);

    await page.unroute(refusedRead);
    await retry.click();
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    await expect(failure).toHaveCount(0);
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

    const question = pane.locator(QUESTION);
    await expect(question).toHaveText(seed.question);
    await expect(question).toContainText("verification.md (version 1)");

    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    const changed = pane.locator(".dispatch-change-block");
    await expect(changed).toHaveCount(1);
    await expect(changed.locator(".dispatch-change-added")).toHaveText([ADDED_WORD]);
    await expect(changed.locator(".dispatch-change-removed-words")).toHaveText([REMOVED_WORD]);
  } finally {
    await alice.close();
  }
});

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

test("the reading-pane row for an approval request with replies on its ask: each reply under the question, and a reply box that adds one", async ({
  browser,
}) => {
  const seed = await seedApproval(REPLIED_SUMMARY);
  await createComment(seed.issueKey, { ask_id: seed.askId, body: PERSON_REPLY }, { login: "bob" });
  await createComment(seed.issueKey, { ask_id: seed.askId, body: AGENT_REPLY }, session);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    await page.goto(inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);

    const question = pane.locator(QUESTION);
    await expect(question).toHaveText(seed.question);

    const thread = paneScroller(page).getByTestId(`thread-${seed.askId}`);
    await expect(thread.getByText(PERSON_REPLY, { exact: true })).toBeVisible();
    await expect(thread.getByText(AGENT_REPLY, { exact: true })).toBeVisible();

    const drawn = pane.getByRole("region", { name: "Document version 1" });
    await expect(drawn).toBeVisible();
    expect(
      await drawnInOrder(page, [
        QUESTION,
        `[data-testid="thread-${seed.askId}"]`,
        '[aria-label="Document version 1"]',
      ])
    ).toBe(true);

    const foot = pane.locator(FOOT);
    const box = foot.getByRole("textbox", NOTE);
    await expect(box).toBeVisible();
    await box.fill(READER_REPLY);
    await foot.getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(thread.getByText(READER_REPLY, { exact: true })).toBeVisible();
    await expect(box).toHaveValue("");
    await expect
      .poll(async () => ((await getAsk(seed.askId)).replies ?? []).map((reply) => reply.body))
      .toEqual([PERSON_REPLY, AGENT_REPLY, READER_REPLY]);

    await expect(foot.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(drawn).toBeVisible();
  } finally {
    await alice.close();
  }
});

const MOVED_SUMMARY = "The mirror keeps the ledger's clock through a replay.";
const WORDS_LATEST = "The retry budget is nine attempts per lease.";

test("Approve waits while the pane draws another version than the request names, and a pick of the named version follows the request", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the case is read at desktop size");
  const seed = await seedApproval(MOVED_SUMMARY);
  await editArtifact(
    seed.artifactId,
    { ops: [{ find: WORDS_BEFORE, op: "replace", with: WORDS_AFTER }], summary: "Seven tries" },
    session
  );
  await expect.poll(async () => (await getAsk(seed.askId)).ask.approval?.version).toBe(2);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pane = inboxPane(page);
    const foot = pane.locator(FOOT);
    const approve = foot.getByRole("button", { exact: true, name: "Approve" });
    const reason = (reading: number, named: number) =>
      foot.getByText(
        `You are reading version ${reading} of ${seed.specName}. This request is for version ${named}.`
      );
    const answers: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes(`/asks/${seed.askId}/answer`)) {
        answers.push(request.url());
      }
    });
    await page.goto(inboxAt(seed.askId));
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();

    await pane.getByRole("combobox", { name: "Version 2" }).selectOption("1");
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    await expect(reason(1, 2)).toBeVisible();
    await expect(approve).toHaveAttribute("aria-disabled", "true");
    await pane.getByRole("combobox", { name: "Version 1" }).selectOption("2");
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    await expect(reason(1, 2)).toHaveCount(0);
    await expect(approve).not.toHaveAttribute("aria-disabled");

    const third = await holdFirstRequest(
      page,
      new RegExp(`/api/v1/artifacts/${seed.artifactId}/versions/3$`, "u")
    );
    await editArtifact(
      seed.artifactId,
      { ops: [{ find: WORDS_AFTER, op: "replace", with: WORDS_LATEST }], summary: "Nine tries" },
      session
    );
    await expect(reason(2, 3)).toBeVisible();
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    await expect(approve).toHaveAttribute("aria-disabled", "true");
    await approve.click({ force: true });
    await nextFrames(page);
    expect(answers).toEqual([]);
    expect((await getAsk(seed.askId)).ask.state).toBe("open");

    await (await third.held).continue();
    await expect(pane.getByRole("region", { name: "Document version 3" })).toBeVisible();
    await expect(reason(2, 3)).toHaveCount(0);
    await expect(approve).not.toHaveAttribute("aria-disabled");
    await approve.click();
    await expect.poll(() => answers.length).toBe(1);
    await expect
      .poll(async () => (await getAsk(seed.askId)).ask.answer?.selected)
      .toEqual(["Approve"]);
  } finally {
    await alice.close();
  }
});

test("a reply typed in the approval pane and not sent is not read as a reply to a question that opened again", async ({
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
    const draft = "A reply I have not sent yet.";
    const box = inboxPane(page).locator(FOOT).getByRole("textbox", NOTE);
    await box.fill(draft);
    await expect(box).toHaveValue(draft);
    const unsent = async () => {
      await nextFrames(page);
      await expect(page.getByTestId("ask-unsent-reply")).toHaveCount(0);
      await expect(page.getByText(/opened again before you sent your reply/)).toHaveCount(0);
    };

    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await selectRow(page, seed.askId);
    await expect(box, "the reading view's reply box holds the draft").toHaveValue(draft);
    await unsent();

    await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
    await navigateInApp(page, `/issues/${seed.issueKey}`);
    await peekTrigger(page).click();
    const card = drawer(page).getByTestId(`ask-${seed.askId}`);
    await expect(card).toBeVisible();
    await expect(card.getByRole("radio", { name: /^Approve/ })).toBeVisible();
    await unsent();
    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);

    await navigateInApp(page, inboxAt(seed.askId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.askId);
    await expect(box, "the pane's reply box keeps the draft").toHaveValue(draft);
  } finally {
    await alice.close();
  }
});
