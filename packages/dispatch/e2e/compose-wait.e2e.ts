/** A person takes as long as they like to write a comment on a document (dispatch://INFRA-727).
 *
 *  Each row opens the margin composer from a selection, leaves it open while something that can
 *  take the provisional mark away happens, and then presses Send. Every row records, every
 *  `SAMPLE_MS`, whether the mark's span is still in the page, and prints that line with the row's
 *  result: it is what tells a sweep (the span goes at `SWEPT_AT_MS`, one unrecorded-mark TTL
 *  after the settlement that first saw it) from a reconnect (the span goes when the socket does).
 *
 *  All three waits these rows turn on are the server's own timers, which no page clock reaches,
 *  so each is shortened at the server: the harness runs it with `DISPATCH_TEST_SETTLE_DELAY`,
 *  `DISPATCH_TEST_UNRECORDED_MARK_TTL` and `DISPATCH_TEST_MARK_WAIT` (`e2e/run-server.sh`) in
 *  place of the document service's own 2 s, minute and second. The path is the one a person
 *  meets; only its scale is the harness's, and the constants below are where that scale is
 *  written down. At that scale no row needs a timeout of its own: each fits the suite's 30 s
 *  (`e2e/playwright.config.ts`).
 *
 *  @stack real anchors settled by the server, live document edits by a second writer */

import { createIssue, createProject, editArtifact, getArtifactText, listComments } from "./api";
import {
  actionBar,
  barAction,
  composer,
  connectedDot,
  documentEditor,
  documentTransport,
  expectMark,
  markSpan,
  openSpec,
  selectEditorText,
} from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const SPEC = [
  "## Review",
  "",
  "The quick brown fox jumps over the lazy dog.",
  "",
  "A second paragraph gives the composer something else to leave alone.",
  "",
].join("\n");
const QUOTE = "jumps over the lazy dog";
const SETTLE_MS = 250;
const UNRECORDED_MARK_TTL_MS = 4_000;
const SAMPLE_MS = SETTLE_MS;
const SWEPT_AT_MS = SETTLE_MS + UNRECORDED_MARK_TTL_MS;
const PAST_THE_SWEEP_MS = SWEPT_AT_MS + 4 * SAMPLE_MS;
const GONE_MESSAGE =
  "The text you selected was changed or deleted, so this comment has nothing to attach to. " +
  "Your draft is kept — select the text again to attach it.";
const UNREMEMBERED_MESSAGE =
  "The words you selected read in more than one place, and nothing kept of where you selected " +
  "them says which one this comment is about. " +
  "Your draft is kept — select the text again to attach it.";

async function watchMark(
  page: Page,
  markId: string,
  writtenAt: number,
  untilMs: number,
  log: string[]
): Promise<void> {
  while (Date.now() - writtenAt < untilMs) {
    // One sample of this instant, by design: the row measures when the span goes, so a read
    // that waited for it to settle would move the sample and blur the log it builds.
    const present = (await markSpan(page, markId).count()) > 0;
    const at = Math.round((Date.now() - writtenAt) / SAMPLE_MS) * SAMPLE_MS;
    log.push(`${at}ms:${present ? "present" : "gone"}`);
    // The sampler's period: `SAMPLE_MS` is the shortest step the server takes here, so sampling
    // that often resolves every one of them. This row waits by sampling, and the log it builds
    // is the measurement.
    await page.waitForTimeout(SAMPLE_MS);
  }
}

function presentAt(log: readonly string[], at: number): boolean {
  return (
    log
      .find((sample) => {
        const taken = Number.parseInt(sample, 10);
        return Number.isFinite(taken) && taken >= at;
      })
      ?.endsWith(":present") ?? false
  );
}

async function openComposer(
  page: Page,
  issueKey: string,
  draft: string
): Promise<{ by: string | null; markId: string; writtenAt: number }> {
  await openSpec(page, issueKey, "quick brown fox");
  await selectEditorText(page, QUOTE);
  await barAction(page, "Comment");
  const span = documentEditor(page).locator('span[data-proof="comment"][data-id]');
  await expect(span).toHaveCount(1);
  const writtenAt = Date.now();
  // The span's selector requires `data-id` and the count above waited for it, so this read
  // is never null and the check below only narrows the type.
  const markId = await span.getAttribute("data-id");
  const by = await span.getAttribute("data-by");
  if (markId === null) throw new Error("The provisional comment mark has no data-id.");
  await expect(composer(page)).toContainText(QUOTE);
  await composer(page).getByLabel("Comment").fill(draft);
  return { by, markId, writtenAt };
}

async function send(page: Page): Promise<void> {
  await composer(page).getByRole("button", { exact: true, name: "Send" }).click();
}

async function theComment(issueKey: string, artifactId: string) {
  await expect.poll(() => listComments(issueKey, artifactId).then((rows) => rows.length)).toBe(1);
  const [comment] = await listComments(issueKey, artifactId);
  if (comment.anchor === null) throw new Error("The comment the composer sent has no anchor.");
  return comment;
}

async function untilSwept(artifactId: string): Promise<void> {
  const marked = (await getArtifactText(artifactId)).token;
  await expect
    .poll(async () => (await getArtifactText(artifactId)).token, {
      intervals: [SAMPLE_MS],
      message: "the sweep did not take the mark while its author was away",
    })
    .not.toBe(marked);
}

async function reviewIssue() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec: SPEC, title: "Review the spec" });
}

// SLOW(>=2s): the row watches the sweep's own window go by on the server, which no page clock
test("a comment written for longer than the unrecorded-mark TTL keeps its anchor", async ({
  browser,
}, testInfo) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  const log: string[] = [];
  try {
    const page = await alice.newPage();
    const { by, markId, writtenAt } = await openComposer(page, issue.key, "Why this one?");
    expect(by).toBe("alice");
    await watchMark(page, markId, writtenAt, PAST_THE_SWEEP_MS, log);
    await testInfo.attach("mark-span-presence", { body: log.join(" "), contentType: "text/plain" });
    console.log(`long compose: ${log.join(" ")}`);
    expect(presentAt(log, SWEPT_AT_MS)).toBe(true);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Why this one?");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    console.log(`long compose (final): ${log.join(" ")}`);
    await alice.close();
  }
});

// SLOW(>=2s): the span has to be read past the moment the sweep would have taken it, so the row
test("a comment written across a socket reconnect keeps its anchor", async ({
  browser,
}, testInfo) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  const log: string[] = [];
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    const { markId, writtenAt } = await openComposer(page, issue.key, "Reconnected mid-sentence.");
    await watchMark(page, markId, writtenAt, SETTLE_MS + SAMPLE_MS, log);
    log.push("severed");
    await transport.sever();
    await expect(connectedDot(page)).toHaveText("connected");
    log.push("reconnected");
    await watchMark(page, markId, writtenAt, PAST_THE_SWEEP_MS, log);
    await testInfo.attach("mark-span-presence", { body: log.join(" "), contentType: "text/plain" });
    console.log(`reconnect: ${log.join(" ")}`);
    expect(presentAt(log, SWEPT_AT_MS)).toBe(true);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Reconnected mid-sentence.");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    console.log(`reconnect (final): ${log.join(" ")}`);
    await alice.close();
  }
});

// SLOW(>=2s): the sweep this row waits out is the server's, one unrecorded-mark TTL after the
test("a comment written while its author is offline past the TTL keeps its anchor", async ({
  browser,
}, testInfo) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  const log: string[] = [];
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    const { markId, writtenAt } = await openComposer(page, issue.key, "Back from a long lunch.");
    transport.hold();
    await transport.sever();
    log.push("offline");
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");
    log.push("online");
    await watchMark(page, markId, writtenAt, Date.now() - writtenAt + 2 * SAMPLE_MS, log);
    await testInfo.attach("mark-span-presence", { body: log.join(" "), contentType: "text/plain" });
    console.log(`offline: ${log.join(" ")}`);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Back from a long lunch.");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    console.log(`offline (final): ${log.join(" ")}`);
    await alice.close();
  }
});

test("a comment whose mark another writer's edit removed re-anchors to the same text", async ({
  browser,
}) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { markId } = await openComposer(page, issue.key, "Still worth asking.");
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "The quick brown fox jumps over the lazy dog.",
            op: "replace",
            with: "The swift red fox jumps over the lazy dog.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("swift red fox");
    await expect(markSpan(page, markId)).toHaveCount(0);
    await expect(documentEditor(page)).toContainText(QUOTE);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Still worth asking.");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a comment whose selected text another writer deleted says so and keeps its draft", async ({
  browser,
}) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openComposer(page, issue.key, "Please revise.");
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "The quick brown fox jumps over the lazy dog.",
            op: "replace",
            with: "Nothing of the sort.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("Nothing of the sort.");
    await expect(documentEditor(page)).not.toContainText(QUOTE);

    await send(page);
    await expect(composer(page)).toContainText(GONE_MESSAGE);
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Please revise.");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
  } finally {
    await alice.close();
  }
});

const REPEATED_SPEC = [
  "## Review",
  "",
  "The quick brown fox jumps over the lazy dog. The vet looks at the lazy dog again.",
  "",
].join("\n");
const REPEATED_QUOTE = "the lazy dog";

async function repeatedIssue() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec: REPEATED_SPEC, title: "Review the spec" });
}

async function selectSecondReading(page: Page, quote: string): Promise<void> {
  const editor = documentEditor(page);
  await editor.waitFor();
  await editor.focus();
  await editor.evaluate((root, quote) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const runs: { node: Node; start: number; end: number }[] = [];
    let text = "";
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node.parentElement?.isContentEditable !== true) continue;
      const start = text.length;
      text += node.textContent ?? "";
      runs.push({ end: text.length, node, start });
    }
    const index = text.indexOf(quote, text.indexOf(quote) + 1);
    const first = runs.find((run) => run.start <= index && index < run.end);
    const last = runs.find(
      (run) => run.start < index + quote.length && index + quote.length <= run.end
    );
    if (index < 0 || first === undefined || last === undefined) {
      throw new Error(`the editor holds no second reading of: ${quote}`);
    }
    const range = document.createRange();
    range.setStart(first.node, index - first.start);
    range.setEnd(last.node, index + quote.length - last.start);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, quote);
  await actionBar(page).waitFor({ state: "visible" });
}

function markOffsets(page: Page): Promise<{ id: string; offset: number }[]> {
  return documentEditor(page)
    .locator('span[data-proof="comment"][data-id]')
    .evaluateAll((spans) =>
      spans.map((span) => {
        const paragraph = span.closest("p");
        let offset = 0;
        if (paragraph !== null) {
          const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT);
          for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
            if (span.contains(text)) break;
            offset += (text.nodeValue ?? "").length;
          }
        }
        return { id: span.getAttribute("data-id") ?? "", offset };
      })
    );
}

// SLOW(>=2s): the mark goes to the server's sweep while the tab is away, one unrecorded-mark TTL
test("a comment on words that read twice keeps the reading its author selected", async ({
  browser,
}) => {
  const issue = await repeatedIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "quick brown fox");
    await expect(connectedDot(page)).toHaveText("connected");
    await selectSecondReading(page, REPEATED_QUOTE);
    await barAction(page, "Comment");
    const span = documentEditor(page).locator('span[data-proof="comment"][data-id]');
    await expect(span).toHaveCount(1);
    expect((await markOffsets(page)).map((mark) => mark.offset)).toEqual([62]);
    await composer(page).getByLabel("Comment").fill("Which dog is this?");

    transport.hold();
    await transport.sever();
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Which dog is this?");
    expect(comment.anchor?.quote).toBe(REPEATED_QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", REPEATED_QUOTE);
    expect(await markOffsets(page)).toEqual([{ id: comment.anchor?.mark_id ?? "", offset: 62 }]);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("an ask whose selected text another writer deleted is not called a comment", async ({
  browser,
}) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "quick brown fox");
    await selectEditorText(page, QUOTE);
    await barAction(page, "Ask");
    await expect(composer(page)).toContainText(QUOTE);
    await composer(page).getByLabel("Question").fill("Which dog?");
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "The quick brown fox jumps over the lazy dog.",
            op: "replace",
            with: "Nothing of the sort.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("Nothing of the sort.");

    await composer(page).locator('button[type="submit"]').click();
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Question")).toHaveValue("Which dog?");
    expect(await composer(page).textContent()).not.toContain("this comment");
  } finally {
    await alice.close();
  }
});

const TWO_READINGS_SPEC = ["## Review", "", "Alpha the lazy dog. Beta the lazy dog.", ""].join(
  "\n"
);

function readingOffsets(page: Page): Promise<number[]> {
  return documentEditor(page).evaluate((root, quote) => {
    const paragraph = Array.from(root.querySelectorAll("p")).find((node) =>
      (node.textContent ?? "").includes(quote)
    );
    const text = paragraph?.textContent ?? "";
    const found: number[] = [];
    for (let at = text.indexOf(quote); at !== -1; at = text.indexOf(quote, at + 1)) found.push(at);
    return found;
  }, REPEATED_QUOTE);
}

test("a comment keeps its own reading when another writer adds an earlier one", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: TWO_READINGS_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Alpha");
    await expect(connectedDot(page)).toHaveText("connected");
    await selectSecondReading(page, REPEATED_QUOTE);
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    expect((await markOffsets(page)).map((mark) => mark.offset)).toEqual([
      (await readingOffsets(page))[1],
    ]);
    await composer(page).getByLabel("Comment").fill("Which dog is this?");

    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "Alpha the lazy dog. Beta the lazy dog.",
            op: "replace",
            with: "Zero the lazy dog. Alpha the lazy dog. Beta the lazy dog.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("Zero the lazy dog");

    await send(page);
    await expect
      .poll(async () => {
        if ((await listComments(issue.key, issue.primary_artifact_id)).length > 0) return "sent";
        const shown = (await composer(page).textContent()) ?? "";
        return shown.includes("Your draft is kept") ? "refused" : "waiting";
      })
      .not.toBe("waiting");

    const rows = await listComments(issue.key, issue.primary_artifact_id);
    if (rows.length === 0) {
      await expect(composer(page).getByLabel("Comment")).toHaveValue("Which dog is this?");
      return;
    }
    const readings = await readingOffsets(page);
    expect(readings).toHaveLength(3);
    expect(await markOffsets(page)).toEqual([
      { id: rows[0]?.anchor?.mark_id ?? "", offset: readings[2] },
    ]);
  } finally {
    await alice.close();
  }
});

const TWO_PARAGRAPH_SPEC = [
  "## Review",
  "",
  "Alpha the lazy dog sits here.",
  "",
  "Beta the lazy dog sits there.",
  "",
].join("\n");

test("a comment whose own paragraph lost the words is not moved to another paragraph", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: TWO_PARAGRAPH_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Alpha the lazy dog");
    await expect(connectedDot(page)).toHaveText("connected");
    await selectEditorText(page, REPEATED_QUOTE);
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    await composer(page).getByLabel("Comment").fill("Which dog is this?");

    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          { find: "Alpha the lazy dog sits here.", op: "replace", with: "Nothing of the sort." },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("Nothing of the sort.");
    await expect(documentEditor(page)).toContainText("Beta the lazy dog sits there.");

    await send(page);
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which dog is this?");
    expect(await composer(page).textContent()).not.toContain("changed or deleted");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await markOffsets(page)).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a comment is not moved to the block's other reading when its own words are deleted", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: TWO_READINGS_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Alpha");
    await expect(connectedDot(page)).toHaveText("connected");
    await selectSecondReading(page, REPEATED_QUOTE);
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    await composer(page).getByLabel("Comment").fill("Which dog is this?");

    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "Alpha the lazy dog. Beta the lazy dog.",
            op: "replace",
            with: "Alpha the lazy dog.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).not.toContainText("Beta");

    await send(page);
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which dog is this?");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await markOffsets(page)).toEqual([]);
  } finally {
    await alice.close();
  }
});

const ACROSS_BLOCKS_SPEC = [
  "## Review",
  "",
  "The quick brown fox jumps.",
  "",
  "Over the lazy dog it goes.",
  "",
].join("\n");

async function selectAcrossBlocks(page: Page, from: string, to: string): Promise<void> {
  const editor = documentEditor(page);
  await editor.waitFor();
  await editor.focus();
  await editor.evaluate(
    (root, { from: start, to: end }) => {
      const paragraphs = Array.from(root.querySelectorAll("p"));
      const first = paragraphs.find((node) => (node.textContent ?? "").includes(start));
      const last = paragraphs.find((node) => (node.textContent ?? "").includes(end));
      const head = first?.firstChild;
      const tail = last?.firstChild;
      if (head === null || head === undefined || tail === null || tail === undefined) {
        throw new Error(`the editor holds no paragraph pair for: ${start} / ${end}`);
      }
      const range = document.createRange();
      range.setStart(head, (head.textContent ?? "").indexOf(start));
      range.setEnd(tail, (tail.textContent ?? "").indexOf(end) + end.length);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    },
    { from, to }
  );
  await actionBar(page).waitFor({ state: "visible" });
}

// SLOW(>=2s): the mark goes to the server's sweep while the tab is away, one unrecorded-mark TTL
test("a comment on words that run across two paragraphs keeps its anchor", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ACROSS_BLOCKS_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "quick brown fox");
    await selectAcrossBlocks(page, "jumps.", "Over the lazy dog");
    await barAction(page, "Comment");
    const span = documentEditor(page).locator('span[data-proof="comment"][data-id]');
    await expect(span).toHaveCount(2);
    await composer(page).getByLabel("Comment").fill("Which sentence is this?");

    transport.hold();
    await transport.sever();
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Which sentence is this?");
    expect(comment.anchor?.orphaned).toBe(false);
    await expect(markSpan(page, comment.anchor?.mark_id ?? "")).toHaveCount(2);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

const ACROSS_BLOCKS_TWICE_SPEC = [
  "## Review",
  "",
  "The fox jumps.",
  "",
  "Over the lazy dog it goes.",
  "",
  "A hound also jumps.",
  "",
  "Over the lazy dog it trots.",
  "",
].join("\n");

test("a cross-block refusal does not claim the words moved while they are where they were", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ACROSS_BLOCKS_TWICE_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "The fox jumps");
    await expect(connectedDot(page)).toHaveText("connected");
    await selectAcrossBlocks(page, "jumps.", "Over the lazy dog");
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      2
    );
    await composer(page).getByLabel("Comment").fill("Which pair is this?");

    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          { find: "The fox jumps.", op: "replace", with: "The swift fox jumps." },
          {
            find: "Over the lazy dog it goes.",
            op: "replace",
            with: "Over the lazy dog it bounds.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await expect(documentEditor(page)).toContainText("The swift fox jumps.");

    await send(page);
    await expect(composer(page)).toContainText(UNREMEMBERED_MESSAGE);
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which pair is this?");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await composer(page).textContent()).not.toContain("no longer where you selected it");
    expect(await composer(page).textContent()).not.toContain("with the same text around them");
  } finally {
    await alice.close();
  }
});

const WHOLE_BLOCK_SPEC = ["## Review", "", "Ship it now.", ""].join("\n");
const WHOLE_BLOCK_ELSEWHERE_SPEC = [
  "## Review",
  "",
  "Ship it now.",
  "",
  "I heard someone say Ship it now. today.",
  "",
].join("\n");

// SLOW(>=2s): the mark goes to the server's sweep while the tab is away, one unrecorded-mark TTL
test("a comment on a whole block is not attached to either reading a rewrite of that block leaves", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: WHOLE_BLOCK_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Ship it now.");
    await selectEditorText(page, "Ship it now.");
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    await composer(page).getByLabel("Comment").fill("Which one is this?");

    transport.hold();
    await transport.sever();
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "Ship it now.",
            op: "replace",
            with: "We said Ship it now. Then: Ship it now. again",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toContainText("We said Ship it now.");

    await send(page);
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which one is this?");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await markOffsets(page)).toEqual([]);
    expect(await composer(page).textContent()).not.toContain("with the same text around them");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the mark goes to the server's sweep while the tab is away, one unrecorded-mark TTL
test("a comment on a whole block that is deleted is not moved to the one reading left elsewhere", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: WHOLE_BLOCK_ELSEWHERE_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "I heard someone say");
    await selectEditorText(page, "Ship it now.");
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    await composer(page).getByLabel("Comment").fill("Which one is this?");

    transport.hold();
    await transport.sever();
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            find: "Ship it now.",
            occurrence: 0,
            op: "replace",
            with: "Nothing of the sort.",
          },
        ],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toContainText("Nothing of the sort.");
    await expect(documentEditor(page)).toContainText("I heard someone say Ship it now. today.");

    await send(page);
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which one is this?");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await markOffsets(page)).toEqual([]);
  } finally {
    await alice.close();
  }
});

const HARD_BREAK_SPEC = [
  "## Review",
  "",
  "Ship it now.",
  "",
  "Notes:  ",
  "Ship it now.  ",
  "Later text here.",
  "",
].join("\n");

// SLOW(>=2s): the mark goes to the server's sweep while the tab is away, one unrecorded-mark TTL
test("a comment on a whole block is not moved to a line of another paragraph", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: HARD_BREAK_SPEC,
    title: "Review the spec",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Later text here.");
    await selectEditorText(page, "Ship it now.");
    await barAction(page, "Comment");
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveCount(
      1
    );
    await composer(page).getByLabel("Comment").fill("Which one is this?");

    transport.hold();
    await transport.sever();
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [{ find: "Ship it now.", occurrence: 0, op: "replace", with: "Nothing of the sort." }],
      },
      { actor: { id: "e2e-compose-wait", kind: "session" }, as: "agent" }
    );
    await untilSwept(issue.primary_artifact_id);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toContainText("Nothing of the sort.");

    await send(page);
    await expect(composer(page)).toContainText("Your draft is kept");
    await expect(composer(page).getByLabel("Comment")).toHaveValue("Which one is this?");
    expect(await listComments(issue.key, issue.primary_artifact_id)).toHaveLength(0);
    expect(await markOffsets(page)).toEqual([]);
  } finally {
    await alice.close();
  }
});
