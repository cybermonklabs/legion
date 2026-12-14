/** @stack real the document room `/ws/doc`, stored text read back after typing, and the server's
 *  reference titles, spec block parts and comment marks */

import {
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifactText,
  latestVersion,
  putDocumentRead,
} from "./api";
import { documentEditor, marginCard, markSpan, openSpec, placeCaret } from "./editor";
import { expect, type Locator, type Page, test } from "./test";
import {
  type Carets,
  endSelectionHold,
  holdSelectionReads,
  keepDocumentView,
  paragraph,
  readCarets,
} from "./unread-caret";

const FIRST_LINE = "abcdef = 1";
const SECOND_LINE = "ghij = 2";
const CARET_PARAGRAPH = `${FIRST_LINE}\\\n${SECOND_LINE}`;
const OTHER_PARAGRAPH = "Another paragraph waits here.";
const CHANGED_PARAGRAPH = "Another paragraph changed here.";
const REFERENCE_TITLE = "The referenced issue's title";
const REFERENCE_KEY = "CORE-2";
const paths = ["pulse end", "reference title", "spec marks", "margin hover"] as const;
const keys = [
  {
    key: "End",
    moved: 10,
    insertAt(stored: string): number {
      return stored.indexOf(FIRST_LINE) + FIRST_LINE.length;
    },
  },
  {
    key: "ArrowRight",
    moved: 1,
    insertAt(stored: string): number {
      return stored.indexOf(FIRST_LINE) + 1;
    },
  },
  {
    key: "ArrowDown",
    moved: 11,
    insertAt(stored: string): number {
      return stored.indexOf(SECOND_LINE);
    },
  },
] as const;

type RedrawPath = (typeof paths)[number];

interface HeldAnswer {
  release(): void;
  requested: Promise<void>;
}

/** The comment whose margin card the margin-hover rows hover, and its mark in the document. */
interface MarginComment {
  commentId: string;
  markId: string;
}

type Reading = Carets & { drawingCount: number };

interface CaretRecord {
  path: RedrawPath;
  key: string;
  beforeRelease: Reading;
  afterRelease: Reading | null;
  storedParagraph: string | null;
}

declare global {
  interface Window {
    __holdPulseEnd?: boolean;
    __heldPulseEnds?: (() => void)[];
  }
}

/** Keeps only pulse-end callbacks, before any application script can capture setTimeout. The
 *  hold starts just before the hash change; every unrelated timer keeps its real clock. */
async function installPulseHold(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const browserWindow: Window = window;
    const realSetTimeout = browserWindow.setTimeout.bind(browserWindow);
    const held: (() => void)[] = [];
    window.__heldPulseEnds = held;
    browserWindow.setTimeout = (handler: TimerHandler, delay?: number, ...args: unknown[]) => {
      if (
        window.__holdPulseEnd === true &&
        typeof handler === "function" &&
        handler.toString().includes("pulse-end")
      ) {
        held.push(() => handler(...args));
        // Pulse timers are never cancelled. Keep their ids outside the real timer's ids.
        return -held.length;
      }
      return realSetTimeout(handler, delay, ...args);
    };
  });
}

/** Holds the matching read, not the document's text or socket. `requested` proves that the page
 *  reached this path before the row moves its caret. */
async function holdAnswer(page: Page, matches: (url: URL) => boolean): Promise<HeldAnswer> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  const { promise: requested, resolve: sawRequest } = Promise.withResolvers<void>();
  await page.route(matches, async (route) => {
    sawRequest();
    await held;
    await route.continue();
  });
  return { release, requested };
}

/** Positions in the paragraph's ProseMirror content, not text-character counts: the hard break
 *  occupies position 10, so the start of line two is 11 rather than the end of line one's 10. */
function readParagraphCarets(caret: Locator): Promise<Carets> {
  return caret.evaluate((element) => {
    const view = window.__unreadCaretView;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const start = view.posAtDOM(element, 0);
    const selection = window.getSelection();
    const focus = selection?.focusNode ?? null;
    const browser =
      selection?.isCollapsed === true && focus !== null && element.contains(focus)
        ? view.posAtDOM(focus, selection.focusOffset) - start
        : null;
    return { browser, proseMirror: view.state.selection.head - start };
  });
}

/** What the path's redraw draws: the pulse class while the pulse lasts, the reference's title,
 *  the changed block's mark, or the active class on the comment's mark. */
function drawingOf(
  page: Page,
  path: RedrawPath,
  other: Locator,
  margin: MarginComment | undefined
): Locator {
  switch (path) {
    case "pulse end":
      return documentEditor(page).locator(".dispatch-mark-pulse");
    case "reference title":
      return other.locator(`.dispatch-reference[data-dispatch-href="dispatch://${REFERENCE_KEY}"]`);
    case "spec marks":
      return other.and(page.locator(".bg-callout-info"));
    case "margin hover":
      if (margin === undefined) throw new Error("the margin hover has no comment mark");
      return markSpan(page, margin.markId).locator(".dispatch-mark-active");
  }
}

/** Reads the caret paragraph from the server's markdown, retaining its hard-break spelling. */
function caretParagraph(markdown: string): string {
  const found = markdown
    .trimEnd()
    .split("\n\n")
    .find((candidate) => candidate.includes(SECOND_LINE));
  if (found === undefined)
    throw new Error(`the stored markdown has no caret paragraph: ${markdown}`);
  return found;
}

for (const path of paths) {
  for (const run of keys) {
    // SLOW(>=2s): opens a real document, holds a redraw across an unread caret move, then reads the stored edit.
    test(`${path} after unread ${run.key} stores X at the browser's caret`, async ({ page }) => {
      await createProject({ key: "CORE", name: "Core" });
      const third = path === "reference title" ? `Read ${REFERENCE_KEY} next.` : OTHER_PARAGRAPH;
      const issue = await createIssue({
        project: "CORE",
        spec: `Opening words keep the caret away from the document's start.\n\n${CARET_PARAGRAPH}\n\n${third}\n`,
        title: "A redraw after an unread caret move",
      });
      const artifactId = issue.primary_artifact_id;
      let answer: HeldAnswer | undefined;
      let margin: MarginComment | undefined;
      if (path === "pulse end") {
        await installPulseHold(page);
      } else if (path === "reference title") {
        const reference = await createIssue({ project: "CORE", title: REFERENCE_TITLE });
        expect(reference.key, "the issue the reference paragraph names").toBe(REFERENCE_KEY);
        // Only CORE-2's title/status summary is held. CORE-1's issue, document text and document
        // room still load; DocumentReferences resolves this other issue through issueSummaryQuery.
        answer = await holdAnswer(
          page,
          (url) => url.pathname === `/api/v1/issues/${REFERENCE_KEY}/summary`
        );
      } else if (path === "spec marks") {
        expect(await latestVersion(artifactId), "the fresh spec's version").toBe(1);
        await putDocumentRead(artifactId, 1);
        await editArtifact(artifactId, {
          ops: [{ find: OTHER_PARAGRAPH, op: "replace", with: CHANGED_PARAGRAPH }],
        });
        expect(await latestVersion(artifactId), "the changed spec's version").toBe(2);
        // Hold only useSpecMarks' part_of read of this spec, not /artifacts/<id>/blocks, which
        // LiveDocumentBody also uses for its reference panel. The picker is closed, so no other
        // surface here reads these parts; the text, block listing and document room still load.
        answer = await holdAnswer(
          page,
          (url) =>
            url.pathname === "/api/v1/references" &&
            url.searchParams.get("kind") === "part_of" &&
            url.searchParams.get("to") === `dispatch://${issue.key}/spec`
        );
      } else if (path === "margin hover") {
        const comment = await createComment(issue.key, {
          anchor: { artifact: "spec", quote: OTHER_PARAGRAPH },
          body: "Review the other paragraph.",
        });
        if (comment.anchor === null) throw new Error("the comment has no document mark");
        margin = { commentId: comment.id, markId: comment.anchor.mark_id };
      }

      // A held read answers only when it is released, so `finally` releases it whichever step
      // fails first; the page fixture closes the page itself.
      try {
        await openSpec(page, issue.key, SECOND_LINE);
        const caret = paragraph(page, 2);
        await expect(caret, "the two-line caret paragraph").toHaveText(
          `${FIRST_LINE}${SECOND_LINE}`
        );
        await expect(caret.locator("br"), "the CommonMark hard break is drawn").toHaveCount(1);
        const lines = await caret.evaluate((element) => {
          const text = [...element.childNodes].filter((node) => node.nodeType === Node.TEXT_NODE);
          if (text.length !== 2) throw new Error("the caret paragraph does not hold two text runs");
          return text.map((node) => {
            const range = document.createRange();
            range.selectNodeContents(node);
            return range.getBoundingClientRect().top;
          });
        });
        expect(lines[1], "the hard break draws the second line below the first").toBeGreaterThan(
          lines[0]
        );
        if (answer !== undefined) await answer.requested;
        if (margin !== undefined) {
          await expect(
            markSpan(page, margin.markId),
            "the comment mark covers the other paragraph"
          ).toHaveText(OTHER_PARAGRAPH);
          await expect(
            marginCard(page, margin.commentId),
            "the comment's margin card"
          ).toBeVisible();
          await page.mouse.move(0, 0);
        }
        await placeCaret(page, "before", FIRST_LINE, caret);
        await keepDocumentView(page);
        await expect
          .poll(() => readParagraphCarets(caret), {
            message: "both carets start at paragraph 2's start",
          })
          .toEqual({ browser: 0, proseMirror: 0 });
        await expect(documentEditor(page), "the editor has focus before the key").toBeFocused();

        const other = paragraph(page, 3);
        if (path === "pulse end") {
          const blockId = await other.getAttribute("data-block-id");
          expect(blockId, "the pulse target's block id").toMatch(/^[A-Za-z0-9-]+$/);
          await page.evaluate((id) => {
            window.__holdPulseEnd = true;
            window.location.hash = `b-${id}`;
          }, blockId);
          await expect(other, "the focused hash starts the block pulse").toHaveClass(
            /dispatch-mark-pulse/
          );
          expect(
            await page.evaluate(() => window.__heldPulseEnds?.length),
            "the pulse-end timer itself is held"
          ).toBeGreaterThan(0);
        }

        const drawing = drawingOf(page, path, other, margin);
        const readNow = async (): Promise<Reading> => ({
          ...(await readParagraphCarets(caret)),
          drawingCount: await drawing.count(),
        });
        const storedBefore = caretParagraph((await getArtifactText(artifactId)).markdown);
        const insertion = run.insertAt(storedBefore);
        const expected = `${storedBefore.slice(0, insertion)}X${storedBefore.slice(insertion)}`;

        await holdSelectionReads(page);
        await page.keyboard.press(run.key);
        const record: CaretRecord = {
          path,
          key: run.key,
          beforeRelease: await readNow(),
          afterRelease: null,
          storedParagraph: null,
        };
        const annotation = { type: "caret readings", description: JSON.stringify(record) };
        test.info().annotations.push(annotation);
        expect(
          record.beforeRelease.drawingCount,
          `${path}: what the path draws before release`
        ).toBe(path === "pulse end" ? 1 : 0);
        expect(record.beforeRelease.browser, `${run.key}: the page's caret before release`).toBe(
          run.moved
        );
        expect(record.beforeRelease.proseMirror, "ProseMirror's selection before release").toBe(0);

        if (answer !== undefined) answer.release();
        else if (path === "pulse end") {
          await page.evaluate(() => {
            window.__holdPulseEnd = false;
            const held = window.__heldPulseEnds;
            if (held === undefined || held.length === 0)
              throw new Error("no pulse-end timer is held");
            for (const handler of held.splice(0)) handler();
          });
        } else {
          if (margin === undefined) throw new Error("the margin hover has no comment card");
          await marginCard(page, margin.commentId).hover();
        }
        // Assert the actual drawing before delivering selectionchange, not merely that the
        // answer arrived. This remains required even at code where the redraw loses the caret.
        await expect(drawing, `${path}: what the redraw draws before selectionchange`).toHaveCount(
          path === "pulse end" ? 0 : 1
        );
        if (path === "reference title") {
          await expect(drawing, "the reference title's accessible name").toHaveAttribute(
            "aria-label",
            new RegExp(REFERENCE_TITLE)
          );
        }
        record.afterRelease = await readNow();
        annotation.description = JSON.stringify(record);
        await endSelectionHold(page);
        await page.keyboard.type("X");
        await expect
          .poll(
            async () => {
              record.storedParagraph = caretParagraph((await getArtifactText(artifactId)).markdown);
              annotation.description = JSON.stringify(record);
              return record.storedParagraph;
            },
            { message: "the stored caret paragraph receives X" }
          )
          .toContain("X");
        expect(record.storedParagraph, `${path} / ${run.key}: the stored caret paragraph`).toBe(
          expected
        );
      } finally {
        answer?.release();
      }
    });
  }
}

// A comment's mark glows for 2 seconds after it is made, and each repaint of the marks works the
// glow out afresh (`indexed-mark-decorations.ts`), so the first repaint after those 2 seconds
// redraws the mark, whatever the update was for. The row lets that redraw land after a click into
// a decision and before the browser reports the click's caret. ProseMirror also reads an unread
// caret when its DOM observer sees any change in the editor, so the repaint follows the click at
// once, with the glow's 2 seconds already over. The editor holds the focus before the click, so
// the click goes through none of the editor's focus handling.
// SLOW(>=2s): waits out a mark's 2-second glow before the click.
test("a click into a decision enters it when a mark's glow ends before the browser reports the click", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "Intro words",
      ':::ask{#first urgency="med" multiple="false" state="open"}\nFirst question?\n\n- Yes\n- No\n:::',
      "Below the decision",
    ].join("\n\n"),
    title: "A click before a mark's glow ends",
  });
  await openSpec(page, issue.key, "Below the decision");
  const editor = documentEditor(page);
  const decision = editor.locator('[data-dispatch-ask-block="first"]');
  await expect(decision.locator("[data-ask-card]"), "the decision's answer card").toBeVisible();
  await placeCaret(page, "after", "Below the decision");
  await keepDocumentView(page);
  await page.mouse.move(0, 0);

  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Intro words" },
    body: "A fresh comment.",
  });
  if (comment.anchor === null) throw new Error("the comment has no document mark");
  const glow = editor.locator(`[data-mark-id="${comment.anchor.mark_id}"]`);
  await expect(glow, "the fresh comment's mark glows").toHaveClass(/proof-mark-new/);
  const glowingSince = await page.evaluate(() => Date.now());

  // The glow lasts 2 seconds from the mark's own time, which is no later than when the row first
  // saw it glow, so past that the next repaint drops it.
  await page.waitForFunction((since) => Date.now() >= since + 2_000, glowingSince);
  await expect(glow, "nothing repainted the mark in its 2 seconds").toHaveClass(/proof-mark-new/);

  await holdSelectionReads(page);
  const question = decision.getByText("First question?");
  await question.click();
  // The click stands where this row is about: no repaint came after it, and ProseMirror has not
  // read its caret.
  const clicked = await readCarets(question);
  await expect(glow, "a repaint came between the click and the hover").toHaveClass(
    /proof-mark-new/
  );
  expect(clicked.browser, "the browser's caret is not in the question").not.toBeNull();
  expect(
    clicked.proseMirror < 0 || clicked.proseMirror > "First question?".length,
    `ProseMirror read the click before the repaint: ${JSON.stringify(clicked)}`
  ).toBe(true);
  // The pointer moves on over another block, and the outline controls follow it in a transaction
  // that sets no selection. Its repaint drops the glow before the browser reports the click.
  await editor.getByText("Below the decision").hover();
  await expect(glow, "the repaint dropped the glow before selectionchange").not.toHaveClass(
    /proof-mark-new/
  );
  await endSelectionHold(page);
  await expect(decision, "the click put the caret in the decision").toHaveAttribute(
    "data-dispatch-ask-editing",
    "true"
  );
});

// A person holds a click far longer than the milliseconds between a click and a redraw, so a
// redraw often lands while the button is still down. prosemirror-view writes the editor's older
// caret over a plain click's at that redraw too: it holds back only for a press it leaves to the
// browser (`delaySelUpdate`). The row presses the button on the decision's question, dispatches a
// transaction that changes neither the document nor the selection, as a timer's update does, and
// only then lets the button up. The mark's glow is past its 2 seconds, so that transaction's
// repaint redraws the mark.
// SLOW(>=2s): waits out a mark's 2-second glow before the press.
test("a click into a decision enters it when a redraw comes while the button is still down", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "Intro words",
      ':::ask{#first urgency="med" multiple="false" state="open"}\nFirst question?\n\n- Yes\n- No\n:::',
      "Below the decision",
    ].join("\n\n"),
    title: "A redraw while the button is down",
  });
  await openSpec(page, issue.key, "Below the decision");
  const editor = documentEditor(page);
  const decision = editor.locator('[data-dispatch-ask-block="first"]');
  await expect(decision.locator("[data-ask-card]"), "the decision's answer card").toBeVisible();
  await placeCaret(page, "after", "Below the decision");
  await keepDocumentView(page);
  await page.mouse.move(0, 0);

  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Intro words" },
    body: "A fresh comment.",
  });
  if (comment.anchor === null) throw new Error("the comment has no document mark");
  const glow = editor.locator(`[data-mark-id="${comment.anchor.mark_id}"]`);
  await expect(glow, "the fresh comment's mark glows").toHaveClass(/proof-mark-new/);
  const glowingSince = await page.evaluate(() => Date.now());
  await page.waitForFunction((since) => Date.now() >= since + 2_000, glowingSince);
  await expect(glow, "nothing repainted the mark in its 2 seconds").toHaveClass(/proof-mark-new/);

  await holdSelectionReads(page);
  const question = decision.getByText("First question?");
  await question.hover();
  await page.mouse.down();
  const pressed = await readCarets(question);
  await expect(glow, "a repaint came with the press").toHaveClass(/proof-mark-new/);
  expect(pressed.browser, "the browser's caret is not in the question").not.toBeNull();
  expect(
    pressed.proseMirror < 0 || pressed.proseMirror > "First question?".length,
    `ProseMirror read the press before the redraw: ${JSON.stringify(pressed)}`
  ).toBe(true);
  await page.evaluate(() => {
    const view = window.__unreadCaretView;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    view.dispatch(view.state.tr);
  });
  await expect(glow, "the redraw repainted the mark while the button was down").not.toHaveClass(
    /proof-mark-new/
  );
  await page.mouse.up();
  await endSelectionHold(page);
  await expect(decision, "the held click put the caret in the decision").toHaveAttribute(
    "data-dispatch-ask-editing",
    "true"
  );
});

// A keyboard focus. The reference plugins answer each focus of the editor with a transaction that
// redraws a reference the editor's caret touches, and that redraw writes the editor's caret to the
// page. The row has the page hold a caret from before the focus that ProseMirror has not read: a
// key's move, whose report the row holds across the blur and the Tab back. ProseMirror's own focus
// handling keeps the editor's caret over it (`handlers.focus`), and the focus's redraw must too.
test("a Tab into the editor keeps the editor's caret when the focus redraws the reference it touches", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const words = `Read ${REFERENCE_KEY} next.`;
  const issue = await createIssue({
    project: "CORE",
    spec: `Opening words keep the caret away from the document's start.\n\n${words}\n`,
    title: "A Tab into the editor",
  });
  const reference = await createIssue({ project: "CORE", title: REFERENCE_TITLE });
  expect(reference.key, "the issue the reference names").toBe(REFERENCE_KEY);
  await openSpec(page, issue.key, "next.");
  const editor = documentEditor(page);
  const caret = paragraph(page, 2);
  const title = caret.locator(
    `.dispatch-reference[data-dispatch-href="dispatch://${REFERENCE_KEY}"]`
  );
  await expect(title, "the reference's title").toHaveCount(1);
  await placeCaret(page, "before", " next.", caret);
  await keepDocumentView(page);
  const atReference = `Read ${REFERENCE_KEY}`.length;
  await expect
    .poll(() => readCarets(caret), { message: "both carets stand at the reference's end" })
    .toEqual({ browser: atReference, proseMirror: atReference });
  await expect(title, "the caret reveals the reference").toHaveCount(0);

  await holdSelectionReads(page);
  await page.keyboard.press("End");
  expect(await readCarets(caret), "End moved the page's caret alone").toEqual({
    browser: words.length,
    proseMirror: atReference,
  });
  // The editor gives up the focus to a button just before it, with the page's selection left in
  // the editor, and the Tab comes back from that button.
  await editor.evaluate((element) => {
    const button = element.ownerDocument.createElement("button");
    button.type = "button";
    button.textContent = "Before the editor";
    element.before(button);
    button.focus();
  });
  await expect(editor, "the button took the focus").not.toBeFocused();
  await expect(title, "the blur draws the reference's title again").toHaveCount(1);
  await page.keyboard.press("Tab");
  await expect(editor, "the Tab focused the editor").toBeFocused();
  await expect(title, "the focus's redraw reveals the reference again").toHaveCount(0);
  await expect
    .poll(
      async () => {
        const read = await readCarets(caret);
        return read.browser === read.proseMirror;
      },
      { message: "the page's caret and ProseMirror's agree after the focus" }
    )
    .toBe(true);
  expect(
    await readCarets(caret),
    "the focus's redraw took the caret from before the focus"
  ).toEqual({ browser: atReference, proseMirror: atReference });
  await endSelectionHold(page);
});
