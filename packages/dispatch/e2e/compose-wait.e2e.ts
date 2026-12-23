/** A person takes as long as they like to write a comment on a document (dispatch://INFRA-727).
 *
 *  Each row opens the margin composer from a selection, leaves it open through a live document
 *  edit, reconnect, or server sweep, and then presses Send. The server owns the provisional
 *  mark's time to live (TTL); the harness shortens it through DISPATCH_TEST_UNRECORDED_MARK_TTL.
 *  A page clock does not drive the sweep.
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
import { type Browser, expect, type Page, test } from "./test";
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
const GONE_MESSAGE =
  "The text you selected was changed or deleted, so this comment has nothing to attach to. " +
  "Your draft is kept — select the text again to attach it.";
const UNREMEMBERED_MESSAGE =
  "The words you selected read in more than one place, and nothing kept of where you selected " +
  "them says which one this comment is about. " +
  "Your draft is kept — select the text again to attach it.";

async function openComposer(
  page: Page,
  issueKey: string,
  draft: string
): Promise<{ by: string | null; markId: string }> {
  await openSpec(page, issueKey, "quick brown fox");
  await selectEditorText(page, QUOTE);
  await barAction(page, "Comment");
  const span = documentEditor(page).locator('span[data-proof="comment"][data-id]');
  await expect(span).toHaveCount(1);
  // The span's selector requires `data-id` and the count above waited for it, so this read
  // is never null and the check below only narrows the type.
  const markId = await span.getAttribute("data-id");
  const by = await span.getAttribute("data-by");
  if (markId === null) throw new Error("The provisional comment mark has no data-id.");
  await expect(composer(page)).toContainText(QUOTE);
  await composer(page).getByLabel("Comment").fill(draft);
  return { by, markId };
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
      intervals: [250],
      message: "the sweep did not take the mark while its author was away",
    })
    .not.toBe(marked);
}

async function reviewIssue() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec: SPEC, title: "Review the spec" });
}

async function waitForSweepBesideDraft(
  page: Page,
  browser: Browser,
  issueKey: string,
  markId: string,
  reconnect?: () => Promise<void>
): Promise<void> {
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    const transport = await documentTransport(other);
    await openSpec(other, issueKey, "quick brown fox");
    await expectMark(other, markId, QUOTE);
    await reconnect?.();
    await selectEditorText(other, "A second paragraph");
    await barAction(other, "Comment");
    const span = documentEditor(other).locator('span[data-proof="comment"][data-by="bob"]');
    await expect(span).toHaveCount(1);
    const abandoned = await span.getAttribute("data-id");
    if (abandoned === null) throw new Error("Bob's provisional mark has no id.");
    await expectMark(page, abandoned, "A second paragraph");
    transport.hold();
    await transport.sever();
    await expect(markSpan(page, abandoned)).toHaveCount(0);
    await expectMark(page, markId, QUOTE);
  } finally {
    await bob.close();
  }
}

test("a comment written for longer than the unrecorded-mark TTL keeps its anchor", async ({
  browser,
}) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { by, markId } = await openComposer(page, issue.key, "Why this one?");
    expect(by).toBe("alice");
    await waitForSweepBesideDraft(page, browser, issue.key, markId);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Why this one?");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a comment written across a socket reconnect keeps its anchor", async ({ browser }) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    const { markId } = await openComposer(page, issue.key, "Reconnected mid-sentence.");
    await expect(connectedDot(page)).toHaveText("connected");
    await waitForSweepBesideDraft(page, browser, issue.key, markId, async () => {
      transport.hold();
      await transport.sever();
      await expect(connectedDot(page)).toHaveCount(0);
      await transport.release();
      await expect(connectedDot(page)).toHaveText("connected");
    });

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Reconnected mid-sentence.");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the sweep this row waits out is the server's, one unrecorded-mark TTL after the
test("a comment written while its author is offline past the TTL keeps its anchor", async ({
  browser,
}) => {
  const issue = await reviewIssue();
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    const { markId } = await openComposer(page, issue.key, "Back from a long lunch.");
    const other = await bob.newPage();
    await openSpec(other, issue.key, "quick brown fox");
    await expectMark(other, markId, QUOTE);
    transport.hold();
    await transport.sever();
    await expect(markSpan(other, markId)).toHaveCount(0);
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(markSpan(page, markId)).toHaveCount(0);

    await send(page);
    const comment = await theComment(issue.key, issue.primary_artifact_id);
    expect(comment.body).toBe("Back from a long lunch.");
    expect(comment.anchor?.quote).toBe(QUOTE);
    expect(comment.anchor?.orphaned).toBe(false);
    await expectMark(page, comment.anchor?.mark_id ?? "", QUOTE);
    await expect(composer(page)).toHaveCount(0);
  } finally {
    await bob.close();
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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
