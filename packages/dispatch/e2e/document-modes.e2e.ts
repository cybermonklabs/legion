/** @stack real
 * The real server indexes the Inbox's decision and reply rows and serves the trees, block paths,
 * marks and version events their panes read. Stored versions and referenced documents are also
 * read here. The live room must keep its socket across version switches and save the held edit.
 */
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
  getAsk,
} from "./api";
import {
  countDocumentSockets,
  documentEditor,
  documentTransport,
  indexedBlockAsk,
  openDocumentSockets,
  openSpec,
  pickVersion,
  placeCaretAtEnd,
  readDocumentCounts,
} from "./editor";
import { inboxList, inboxPane, selectedRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { replyRowId } from "./inbox-threads";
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

function decisionBlock(id: string, question: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\n${question}\n\n- Ship\n- Hold\n:::\n`;
}

function paneDocument(page: Page) {
  return inboxPane(page).locator('article[aria-label="Document"][data-document-drawn]');
}

function recordTextReads(page: Page) {
  const reads: string[] = [];
  page.on("request", (request) => {
    const { pathname, search } = new URL(request.url());
    if (request.method() === "GET" && /^\/api\/v1\/artifacts\/[^/]+\/text$/.test(pathname)) {
      reads.push(`${pathname}${search}`);
    }
  });
  return reads;
}

// SLOW(>=2s): thirty indexed decisions, thirty Inbox selections, an answer and a live tab.
test("R1: j walks thirty document panes and the thirtieth decision can be answered without a room @display-mode", async ({
  browser,
  page,
}) => {
  test.setTimeout(120_000);
  await createProject(PROJECT);
  const count = 30;
  const textByAsk = new Map<string, string>();
  for (let i = 1; i <= count; i += 1) {
    const text = `The ledger records rollout number ${i}.`;
    const block = `rollout-${i}`;
    // Thirty near copies on purpose: `force` takes them past the duplicate check, which refused
    // the second one (409 POSSIBLE_DUPLICATE).
    const issue = await createIssue(
      {
        force: true,
        project: PROJECT.key,
        spec: `${text}\n\n${decisionBlock(block, `Ship rollout ${i}?`)}`,
        title: `Rollout ${i}`,
      },
      session
    );
    const ask = await indexedBlockAsk(issue.key, block);
    textByAsk.set(ask.id, text);
  }
  const sockets = countDocumentSockets(page);
  const reads = recordTextReads(page);
  await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
  await page.goto("/?assignee=everyone&group=none&sort=newest");
  await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(count);
  const visited = new Set<string>();
  let id = "";
  for (let i = 0; i < count; i += 1) {
    if (i !== 0) {
      await page.keyboard.press("j");
      await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", id);
    }
    id = (await selectedRow(page).getAttribute("data-inbox-row")) ?? "";
    expect(visited.has(id), `row ${id} is visited once`).toBe(false);
    visited.add(id);
    const text = textByAsk.get(id);
    if (text === undefined) throw new Error(`Unexpected Inbox row: ${id}`);
    const doc = paneDocument(page);
    await expect(doc.getByText(text, { exact: true })).toBeVisible();
    await expect(doc.locator(`[data-ask-card="${id}"]`)).toBeVisible();
  }
  console.log(`R1 j walk: ${reads.length} document text reads ${JSON.stringify(reads)}`);
  await expectDocumentCounts(page, sockets, 0, "After walking thirty decision panes");
  const card = paneDocument(page).locator(`[data-ask-card="${id}"]`);
  await card.getByRole("radio", { name: "Ship", exact: true }).click();
  await card.getByRole("button", { name: "Answer", exact: true }).click();
  await expect.poll(async () => (await getAsk(id)).ask.answer?.selected).toEqual(["Ship"]);
  for (const other of visited) {
    if (other !== id) expect((await getAsk(other)).ask.state, other).toBe("open");
  }
  await expectDocumentCounts(page, sockets, 0, "After answering the thirtieth decision");
  await expectLiveControl(browser);
});

// SLOW(>=2s): two decisions indexed on one issue, an answer and a live control.
test("R2: Enter and a digit act on the second decision in its pane @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const issue = await createIssue(
    {
      project: PROJECT.key,
      spec: `Rollout decisions\n\n${decisionBlock("first", "Ship the ledger?")}\n${decisionBlock("second", "Ship the mirror?")}`,
      title: "Two rollout decisions",
    },
    session
  );
  const first = await indexedBlockAsk(issue.key, "first");
  const second = await indexedBlockAsk(issue.key, "second");
  const sockets = countDocumentSockets(page);
  const reads = recordTextReads(page);
  await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
  await page.goto(inboxAt(first.id));
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", first.id);
  // The Inbox's sort order is independent of the block order in the document.
  const ordered = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row")));
  await page.keyboard.press(ordered.indexOf(first.id) < ordered.indexOf(second.id) ? "j" : "k");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", second.id);
  const doc = paneDocument(page);
  const card = doc.locator(`[data-ask-card="${second.id}"]`);
  const hold = card.getByRole("radio", { name: "Hold", exact: true });
  await expect(hold).toBeVisible();
  console.log(`R2 decision walk: ${reads.length} document text reads ${JSON.stringify(reads)}`);
  await page.keyboard.press("2");
  await expect(hold).toBeChecked();
  await expect(
    doc.locator(`[data-ask-card="${first.id}"]`).getByRole("radio", { name: "Hold" })
  ).not.toBeChecked();
  await page.keyboard.press("Enter");
  await expect(card.locator("[data-ask-answer]")).toBeFocused();
  await card.getByRole("button", { name: "Answer", exact: true }).click();
  await expect.poll(async () => (await getAsk(second.id)).ask.answer?.selected).toEqual(["Hold"]);
  expect((await getAsk(first.id)).ask.state).toBe("open");
  await expectDocumentCounts(page, sockets, 0, "After answering the second decision");
  await expectLiveControl(browser);
});

async function commentThread(issue: string, quote: string, occurrence = 0) {
  const root = await createComment(issue, {
    anchor: { artifact: "spec", occurrence, quote },
    body: `Review ${quote}.`,
  });
  await createComment(issue, { body: `Reply about ${quote}.`, reply_to: root.id }, session);
  const anchor = root.anchor;
  if (anchor?.block_id == null || anchor.mark_id == null)
    throw new Error(`No anchor for ${root.id}`);
  return { block: anchor.block_id, item: replyRowId(root.id), mark: anchor.mark_id };
}

async function openThreadPane(page: Page, item: string): Promise<void> {
  await page.setViewportSize({ height: 900, width: READING_PANE_WIDTH });
  await page.goto(inboxAt(item));
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item);
}

// SLOW(>=2s): two pinned reply rows, a suggestion and an anchored ask, then an edit in a live tab.
test("R3: two thread panes of one paragraph each light only their own mark @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const words =
    "The mirror replays the ledger, returns the lease, tracks the version and records the handoff.";
  const issue = await createIssue({ project: PROJECT.key, spec: words, title: "Ledger handoff" });
  const first = await commentThread(issue.key, "replays the ledger");
  const second = await commentThread(issue.key, "returns the lease");
  const suggestion = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "tracks the version" },
      body: "Use the last version.",
      suggestion: { replace_with: "tracks the last version" },
    },
    session
  );
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "records the handoff" },
      question: "Which handoff?",
    },
    session
  );
  const sockets = countDocumentSockets(page);
  const reads = recordTextReads(page);
  await openThreadPane(page, first.item);
  const doc = paneDocument(page);
  for (const [own, other] of [
    [first, second],
    [second, first],
  ]) {
    if (own === second) {
      const ordered = await inboxList(page)
        .locator('[data-inbox-row^="reply:"]')
        .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row")));
      await page.keyboard.press(
        ordered.indexOf(first.item) < ordered.indexOf(second.item) ? "j" : "k"
      );
    }
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", own.item);
    const wrap = doc.locator(`[data-dispatch-thread-anchor="${own.block}"]`);
    await expect(
      wrap.locator(`p[data-block-id="${own.block}"] + [data-dispatch-thread-slot]`)
    ).toBeVisible();
    await expect(wrap.locator(`[data-id="${own.mark}"].dispatch-mark-active`)).toHaveCount(1);
    const inactive = wrap.locator(`[data-id="${other.mark}"]`);
    await expect(inactive).toHaveClass(/\bmark-comment\b/);
    await expect(inactive).not.toHaveClass(/\bdispatch-mark-active\b/);
    await expect(
      wrap.locator(`[data-proof="suggestion"][data-id="${suggestion.anchor?.mark_id}"]`)
    ).toHaveCount(1);
    await expect(wrap.locator('span[data-dispatch="ask"]')).toHaveText("records the handoff");
    expect(ask.anchor?.mark_id).toBeTruthy();
  }
  console.log(`R3 thread walk: ${reads.length} document text reads ${JSON.stringify(reads)}`);
  await expectDocumentCounts(page, sockets, 0, "After opening both paragraph threads");
  await expectLiveControl(browser);
});

// SLOW(>=2s): the indexed reply opens its marked paragraph, followed by the live control.
test("R4: only the second occurrence of an equal phrase is marked @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const quote = "the lease";
  const issue = await createIssue({
    project: PROJECT.key,
    spec: `${quote} follows ${quote}.`,
    title: "Two equal phrases",
  });
  const thread = await commentThread(issue.key, quote, 1);
  const sockets = countDocumentSockets(page);
  await openThreadPane(page, thread.item);
  const paragraph = paneDocument(page).locator(
    `[data-dispatch-thread-anchor="${thread.block}"] > p`
  );
  const mark = paragraph.locator(`[data-id="${thread.mark}"].dispatch-mark-active`);
  await expect(mark).toHaveText(quote);
  expect(await paragraph.evaluate((block) => block.firstChild?.nodeValue)).toBe(
    `${quote} follows `
  );
  await expect(paragraph.locator("[data-id]")).toHaveCount(1);
  await expect(paragraph.locator("+ [data-dispatch-thread-slot]")).toBeVisible();
  await expectDocumentCounts(page, sockets, 0, "Repeated phrase in a pane");
  await expectLiveControl(browser);
});

// SLOW(>=2s): the second table's nested anchor needs a block-path read before the thread can draw.
test("R5: a cell thread stands under the second table with an identical quote @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const quote = "three leases";
  const table = `| Held |\n| --- |\n| ${quote} |`;
  const issue = await createIssue({
    project: PROJECT.key,
    spec: `# First table\n\n${table}\n\n# Second table\n\n${table}`,
    title: "Equal table cells",
  });
  const thread = await commentThread(issue.key, quote, 1);
  const sockets = countDocumentSockets(page);
  const path = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname ===
      `/api/v2/artifacts/${issue.primary_artifact_id}/blocks/${thread.block}`
  );
  await openThreadPane(page, thread.item);
  expect((await path).ok()).toBe(true);
  const tables = paneDocument(page).locator("table");
  await expect(tables).toHaveCount(2);
  await expect(tables.first().locator("[data-id]")).toHaveCount(0);
  await expect(tables.last().locator(`[data-id="${thread.mark}"].dispatch-mark-active`)).toHaveText(
    quote
  );
  await expect(tables.last().locator("+ [data-dispatch-thread-slot]")).toBeVisible();
  await expectDocumentCounts(page, sockets, 0, "Table path and placed reply");
  await expectLiveControl(browser);
});

// SLOW(>=2s): a real version event invalidates the displayed text, then a fresh tab edits.
test("R6: a version event causes one block-bearing pane read and draws the new words @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const old = "The old lease record.";
  const next = "The new lease record.";
  const issue = await createIssue({
    project: PROJECT.key,
    spec: `Keep this anchor.\n\n${old}`,
    title: "A fresh version",
  });
  const thread = await commentThread(issue.key, "Keep this anchor");
  const sockets = countDocumentSockets(page);
  const id = issue.primary_artifact_id;
  const sequence: string[] = [];
  const ready = Promise.withResolvers<void>();
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as {
        type: string;
        event?: { type: string; payload?: { artifact_id?: string } };
      };
      if (frame.type === "events_start") ready.resolve();
      if (frame.event?.type === "artifact.version" && frame.event.payload?.artifact_id === id) {
        sequence.push("version");
      }
    });
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === `/api/v1/artifacts/${id}/text`) sequence.push(`text${url.search}`);
  });
  await openThreadPane(page, thread.item);
  await expect(paneDocument(page).getByText(old)).toBeVisible();
  await ready.promise;
  sequence.length = 0;
  await editArtifact(id, { ops: [{ find: old, op: "replace", with: next }] }, session);
  await expect(paneDocument(page).getByText(next)).toBeVisible({ timeout: 5000 });
  expect(sequence).toEqual(["version", "text?blocks=true"]);
  await expectDocumentCounts(page, sockets, 0, "After a version redraws the pane");
  await expectLiveControl(browser);
});

// SLOW(>=2s): a thread's rail needs the served block counts before the pulse, then the live control.
test("R10: a pane's rail pulses its block without loading an editor @display-mode", async ({
  browser,
  page,
}) => {
  await createProject(PROJECT);
  const issue = await createIssue({
    project: PROJECT.key,
    spec: "Keep the lease until the mirror catches up.",
    title: "Pulse the lease block",
  });
  const thread = await commentThread(issue.key, "Keep the lease");
  const sockets = countDocumentSockets(page);
  await openThreadPane(page, thread.item);
  const doc = paneDocument(page);
  const block = doc.locator(`[data-block-id="${thread.block}"]`);
  await doc.getByRole("button", { name: "1 references on block", exact: true }).click();
  await expect(block).toHaveClass(/\bdispatch-mark-pulse\b/);
  await expect(block).toHaveCSS("animation-name", "dispatch-mark-pulse");
  await expect(block).not.toHaveClass(/\bdispatch-mark-pulse\b/, { timeout: 2500 });
  await expectDocumentCounts(page, sockets, 0, "Pane rail pulse");
  await expectLiveControl(browser);
});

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
  await pickVersion(page, 1);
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

  await pickVersion(page, null);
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
