/**
 * The server supplies stored versions, the document text the Inbox's two reference cards read,
 * and the comment a historical address highlights. The live room must keep the same socket across
 * version switches and store the held keystroke once its original frames reach the server.
 */
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
} from "./api";
import {
  countDocumentSockets,
  documentEditor,
  documentTransport,
  openDocumentSockets,
  openSpec,
  placeCaretAtEnd,
  readDocumentCounts,
} from "./editor";
import { inboxPane, selectedRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { pauseClock } from "./page-clock";
import { READING_PANE_WIDTH } from "./reading-pane";
import { type Browser, expect, type Page, test } from "./test";
import { withAlice } from "./users";

const PROJECT = { key: "MODES", name: "Document modes" };
const PAST_TEXT = "The ledger keeps three leases";
const CURRENT_TEXT = "The ledger keeps seven leases";
const CHARACTER = "!";
const session = {
  actor: { id: "e2e-document-modes", kind: "session" as const },
  as: "agent" as const,
};

async function seedVersionedSpec() {
  await createProject(PROJECT);
  const issue = await createIssue({
    project: PROJECT.key,
    spec: PAST_TEXT,
    title: "Ledger leases",
  });
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ find: PAST_TEXT, op: "replace", with: CURRENT_TEXT }] },
    session
  );
  return issue;
}

async function expectDocumentCounts(
  page: Page,
  sockets: () => number,
  expected: number,
  stage: string
): Promise<void> {
  const counts = { ...(await readDocumentCounts(page)), websocketEvents: sockets() };
  console.log(`${stage}: ${JSON.stringify(counts)}`);
  expect(counts, stage).toEqual({
    editors: expected,
    sockets: expected,
    websocketEvents: expected,
    ydocs: expected,
  });
}

/** A separate tab with no saved edits proves that this build's counters can read live work. */
async function expectLiveControl(browser: Browser): Promise<void> {
  const text = "The live control admits edits";
  const issue = await createIssue({
    project: PROJECT.key,
    spec: text,
    title: "Live document control",
  });
  await withAlice(browser, async (page) => {
    const sockets = countDocumentSockets(page);
    await openSpec(page, issue.key, text);
    const editor = documentEditor(page);
    await placeCaretAtEnd(editor);
    await page.keyboard.type(CHARACTER);
    await expect(editor.getByText(`${text}${CHARACTER}`, { exact: true })).toBeVisible();
    await expectDocumentCounts(page, sockets, 1, "Fresh live tab after one character");
  });
}

function pastDocument(page: Page) {
  return page
    .getByRole("region", { name: "Document version 1" })
    .getByRole("article", { name: "Document" });
}

// SLOW(>=2s): two stored versions, the historical page, and a live edit in a second tab.
test("R7: a page opened at a past version draws its text without a room @display-mode", async ({
  browser,
  page,
}) => {
  const issue = await seedVersionedSpec();
  const sockets = countDocumentSockets(page);
  await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
  const past = pastDocument(page);
  await expect(past.getByText(PAST_TEXT, { exact: true })).toBeVisible();
  await expect(past).toHaveAttribute("data-document-drawn", "true");
  await expect(past).not.toContainText(CURRENT_TEXT);
  await expectDocumentCounts(page, sockets, 0, "Past version on first navigation");
  await expectLiveControl(browser);
});

// SLOW(>=2s): the connected room, its two version turns, the server's read after release, and the live control.
test("R8: turning to a past version and back keeps one room and its unsent character @display-mode", async ({
  browser,
  page,
}) => {
  const issue = await seedVersionedSpec();
  const sockets = countDocumentSockets(page);
  const openSockets = openDocumentSockets(page);
  const transport = await documentTransport(page);
  await page.clock.install();
  await openSpec(page, issue.key, CURRENT_TEXT);
  expect(openSockets(), "the original room is open before typing").toBe(1);
  await expectDocumentCounts(page, sockets, 1, "Current version before typing");

  const editor = documentEditor(page);
  const typed = `${CURRENT_TEXT}${CHARACTER}`;
  transport.holdClientFrames();
  await placeCaretAtEnd(editor);
  await page.keyboard.type(CHARACTER);
  await expect(editor.getByText(typed, { exact: true })).toBeVisible();
  const storedText = async () => (await getArtifactText(issue.primary_artifact_id)).markdown.trim();
  expect(await storedText(), "the held edit has not reached the server").toBe(CURRENT_TEXT);

  // Do not let the provider reconnect on its own during the turns. Give the version fetch's
  // React Query notification one tick at a time, only while the original socket is still open.
  await pauseClock(page);
  const picker = page.getByRole("combobox", { name: "Version", exact: true });
  await picker.selectOption("1");
  const past = pastDocument(page);
  const versionText = past.getByText(PAST_TEXT, { exact: true });
  await expect
    .poll(async () => {
      expect(openSockets(), "the original room stays open while the version loads").toBe(1);
      await page.clock.runFor(1);
      return versionText.isVisible();
    })
    .toBe(true);
  await expect(past).toHaveAttribute("data-document-drawn", "true");
  await expect(editor).toHaveCount(0);
  expect(openSockets(), "the original room stays open on the past version").toBe(1);
  await expectDocumentCounts(page, sockets, 1, "After turning to the past version");

  await picker.selectOption("");
  await expect(editor.getByText(typed, { exact: true })).toBeVisible();
  expect(openSockets(), "the original room stays open on the return to Current").toBe(1);
  await expectDocumentCounts(page, sockets, 1, "After returning to Current");
  expect(await storedText(), "the server still lacks the character before release").toBe(
    CURRENT_TEXT
  );

  await transport.releaseClientFrames();
  await expect
    .poll(storedText, { message: "the server stores the released character once" })
    .toBe(typed);
  await expectLiveControl(browser);
});

// SLOW(>=2s): the Inbox and both reference cards fetch the referenced document, then the live control opens.
test("R9: the Inbox reference card and hover card draw a document without a room @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const text = "The mirror replays the ledger";
  const target = await createIssue({ project: PROJECT.key, title: "Mirror rollout" });
  // A reference to a document by its own address is what a card draws the document's text for
  // (`reference-target.ts` reads the text of an `artifact` route); the issue's `/spec` address
  // names the issue, whose card draws its title and status.
  await createIssueArtifact(target.key, { content: `${text}\n`, name: "notes.md" });
  const question = await createIssue({ project: PROJECT.key, title: "Question with no document" });
  const ask = await createAsk(
    question.key,
    { question: `dispatch://${target.key}/artifact/notes-md` },
    session
  );
  const sockets = countDocumentSockets(page);
  await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
  await page.goto(inboxAt(ask.id));
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.id);
  const card = inboxPane(page).getByTestId(`ask-${ask.id}`);
  const unfurl = card.getByRole("region", { name: "References" });
  await expect(unfurl.getByText(text, { exact: true })).toBeVisible();
  await expectDocumentCounts(page, sockets, 0, "Inbox reference card");

  const reference = card.locator("[data-ask-card-words] a[data-dispatch-ref]");
  await reference.hover();
  const hover = page.getByRole("tooltip").and(page.locator("#ref-preview"));
  await expect(reference).toHaveAttribute("aria-describedby", "ref-preview");
  await expect(hover.getByText(text, { exact: true })).toBeVisible();
  await expectDocumentCounts(page, sockets, 0, "Inbox hover card");
  await expectLiveControl(browser);
});

// SLOW(>=2s): the version and its comment load in a fresh tab, followed by the live control.
test("R11: a past-version comment link pulses its quote without a room @display-mode", async ({
  browser,
  page,
}) => {
  const issue = await seedVersionedSpec();
  const quote = "The ledger";
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote }, body: "Keep this part of the lease record." },
    session
  );
  const sockets = countDocumentSockets(page);
  await page.goto(
    `/issues/${issue.key}/artifacts/spec?v=1&comment=${encodeURIComponent(comment.id)}`
  );
  const past = pastDocument(page);
  const mark = past.locator(`span[data-id="${comment.id}"]`);
  await expect(mark.and(past.locator(".dispatch-mark-pulse"))).toHaveCSS(
    "animation-name",
    "dispatch-mark-pulse"
  );
  await expect(mark).toHaveText(quote);
  await expect(past).toContainText(PAST_TEXT);
  await expectDocumentCounts(page, sockets, 0, "Past version with a pulsing comment quote");
  await expectLiveControl(browser);
});
