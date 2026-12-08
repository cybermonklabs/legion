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
import { connectedDot, documentEditor, marginCard, markSpan, placeCaret } from "./editor";
import { expect, type Page, test } from "./test";
import {
  type Carets,
  endSelectionHold,
  holdSelectionReads,
  keepDocumentView,
  paragraph,
} from "./unread-caret";

const FIRST_LINE = "abcdef = 1";
const SECOND_LINE = "ghij = 2";
const CARET_PARAGRAPH = `${FIRST_LINE}\\\n${SECOND_LINE}`;
const OTHER_PARAGRAPH = "Another paragraph waits here.";
const CHANGED_PARAGRAPH = "Another paragraph changed here.";
const REFERENCE_TITLE = "The referenced issue's title";
const paths = ["pulse end", "reference title", "spec marks", "margin hover"] as const;
const keys = [
  { key: "End", moved: 10 },
  { key: "ArrowRight", moved: 1 },
  { key: "ArrowDown", moved: 11 },
] as const;

type RedrawPath = (typeof paths)[number];

interface HeldAnswer {
  release(): void;
  requested: Promise<void>;
}

interface CaretRecord {
  path: RedrawPath;
  key: string;
  beforeRelease: Carets & { drawingCount: number };
  afterRelease: (Carets & { drawingCount: number }) | null;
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
    const realSetTimeout = window.setTimeout.bind(window);
    const held: (() => void)[] = [];
    window.__heldPulseEnds = held;
    window.setTimeout = (handler: TimerHandler, delay?: number, ...args: unknown[]) => {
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
function readParagraphCarets(page: Page): Promise<Carets> {
  return paragraph(page, 2).evaluate((element) => {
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
      const third = path === "reference title" ? "Read CORE-2 next." : OTHER_PARAGRAPH;
      const issue = await createIssue({
        project: "CORE",
        spec: `Opening words keep the caret away from the document's start.\n\n${CARET_PARAGRAPH}\n\n${third}\n`,
        title: "A redraw after an unread caret move",
      });
      const artifactId = issue.primary_artifact_id;
      let commentId: string | undefined;
      let markId: string | undefined;
      if (path === "reference title") {
        const reference = await createIssue({ project: "CORE", title: REFERENCE_TITLE });
        expect(reference.key, "the issue the reference paragraph names").toBe("CORE-2");
      } else if (path === "spec marks") {
        expect(await latestVersion(artifactId), "the fresh spec's version").toBe(1);
        await putDocumentRead(artifactId, 1);
        await editArtifact(artifactId, {
          ops: [{ find: OTHER_PARAGRAPH, op: "replace", with: CHANGED_PARAGRAPH }],
        });
        expect(await latestVersion(artifactId), "the changed spec's version").toBe(2);
      } else if (path === "margin hover") {
        const comment = await createComment(issue.key, {
          anchor: { artifact: "spec", quote: OTHER_PARAGRAPH },
          body: "Review the other paragraph.",
        });
        if (comment.anchor === null) throw new Error("the comment has no document mark");
        commentId = comment.id;
        markId = comment.anchor.mark_id;
      }

      let answer: HeldAnswer | undefined;
      if (path === "reference title") {
        // Only CORE-2's title/status summary is held. CORE-1's issue, document text and document
        // room still load; DocumentReferences resolves this other issue through issueSummaryQuery.
        answer = await holdAnswer(page, (url) => url.pathname === "/api/v1/issues/CORE-2/summary");
      } else if (path === "spec marks") {
        // Hold only useSpecMarks' part_of read of this spec, not /artifacts/<id>/blocks, which
        // ProofDocument also uses for its reference panel. The picker is closed, so no other
        // surface here reads these parts; the text, block listing and document room still load.
        answer = await holdAnswer(
          page,
          (url) =>
            url.pathname === "/api/v1/references" &&
            url.searchParams.get("kind") === "part_of" &&
            url.searchParams.get("to") === `dispatch://${issue.key}/spec`
        );
      } else if (path === "pulse end") {
        await installPulseHold(page);
      }

      // The page fixture owns and closes its context, including on a failed stored check.
      try {
        await page.goto(`/issues/${issue.key}/spec`);
        await expect(connectedDot(page), "the document room is connected").toHaveText("connected");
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
        if (markId !== undefined && commentId !== undefined) {
          await expect(
            markSpan(page, markId),
            "the comment mark covers the other paragraph"
          ).toHaveText(OTHER_PARAGRAPH);
          await expect(marginCard(page, commentId), "the comment's margin card").toBeVisible();
          await page.mouse.move(0, 0);
        }
        await placeCaret(page, "before", FIRST_LINE, caret);
        await keepDocumentView(page);
        await expect
          .poll(() => readParagraphCarets(page), {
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

        const drawing =
          path === "pulse end"
            ? documentEditor(page).locator(".dispatch-mark-pulse")
            : path === "reference title"
              ? other.locator('.dispatch-reference[data-dispatch-href="dispatch://CORE-2"]')
              : path === "spec marks"
                ? other.and(page.locator(".bg-callout-info"))
                : markSpan(page, markId ?? "").locator(".dispatch-mark-active");
        const storedBefore = caretParagraph((await getArtifactText(artifactId)).markdown);
        const insertion =
          run.key === "End"
            ? storedBefore.indexOf(FIRST_LINE) + FIRST_LINE.length
            : run.key === "ArrowRight"
              ? storedBefore.indexOf(FIRST_LINE) + 1
              : storedBefore.indexOf(SECOND_LINE);
        const expected = `${storedBefore.slice(0, insertion)}X${storedBefore.slice(insertion)}`;

        await holdSelectionReads(page);
        await page.keyboard.press(run.key);
        const record: CaretRecord = {
          path,
          key: run.key,
          beforeRelease: {
            ...(await readParagraphCarets(page)),
            drawingCount: await drawing.count(),
          },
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
          if (commentId === undefined) throw new Error("the margin hover has no comment card");
          await marginCard(page, commentId).hover();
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
        record.afterRelease = {
          ...(await readParagraphCarets(page)),
          drawingCount: await drawing.count(),
        };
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
