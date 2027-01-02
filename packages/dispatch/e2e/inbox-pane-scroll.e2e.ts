/** @stack real every row draws the document in its live room; another session's edit, a reply and
 *  an event committed elsewhere must reach the open page, and a resumed socket's gap must refresh
 *  the reads it holds; an approval row reads the version the server names latest against the
 *  approval it is marked against */
import { type Browser, expect, type Locator, test } from "@playwright/test";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { COLUMN_LIMIT_MS } from "../web/src/features/inbox/column-limit";
import { createArtifactComment, editArtifact } from "./api";
import { blockId } from "./editor";
import {
  headControls,
  headMenu,
  inboxList,
  inboxPane,
  openCardMore,
  openFootConversation,
  readingViewOf,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import {
  ANCHORED_LINE,
  APPROVAL_FOOT,
  addRowAbove,
  belowHeadLine,
  blockOffset,
  blockPlaces,
  CHANGED_STEP,
  commitEventElsewhere,
  DOCUMENT_FOOT,
  documentTextRead,
  FAILING_NOTE,
  focusAfterStaleness,
  headingOffset,
  headRoom,
  holdThreadReplies,
  INSERTED_HEADING,
  inboxAt,
  LATE_REPLY,
  LATE_REPLY_FIRST_LINE,
  moveColumnBelow,
  moveColumnTo,
  offsetInColumn,
  PLAIN_BLOCK,
  QUESTION,
  QUESTION_BLOCK,
  type QuestionRun,
  RECOVERY_NOTE,
  REWORDED_BUDGET,
  restingColumn,
  rewordBelow,
  runOutPlacement,
  SECOND_BLOCK,
  SECOND_HEADING,
  SECOND_NOTE,
  SECOND_QUESTION,
  SECOND_THREAD_ROOT,
  SECTION_HEADING,
  sectionBarTop,
  seedApprovalPlace,
  seedApprovalWithMarks,
  seedQuestionColumn,
  seedQuestions,
  seedTwoThreads,
  session,
  THREAD_REPLY,
  watchBlockPlaces,
  watchLiveEvents,
  watchLiveGap,
  watchWhoAmI,
} from "./inbox-pane-scroll";
import { holdReadMarks } from "./inbox-threads";
import { holdMermaidWorkers } from "./mermaid-helpers";
import { pauseClock } from "./page-clock";
import { resetDatabase } from "./reset";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { asUser } from "./users";

test.beforeEach(async () => {
  await resetDatabase();
});

interface FirstUnreadAtFoot {
  readonly inView: boolean;
  readonly offset: number;
  readonly text: string;
}

function firstUnreadAtFoot(pane: Locator): Promise<FirstUnreadAtFoot> {
  return pane.locator("[data-foot-replies]").evaluate((replies) => {
    const found = replies.querySelector("[data-inbox-thread-first-unread]");
    if (found === null) {
      throw new Error("the open replies at the foot hold no first unread reply");
    }
    const area = replies.getBoundingClientRect();
    const room = Number.parseFloat(getComputedStyle(replies).paddingTop) || 0;
    const box = found.getBoundingClientRect();
    return {
      inView: box.top >= area.top + replies.clientTop - 1 && box.bottom <= area.bottom + 1,
      offset: box.top - (area.top + replies.clientTop + room),
      text: found.textContent ?? "",
    };
  });
}

// SLOW(>=2s): four drives, each a committed event, a socket gap or a refocus the page must read.
test("the approval pane keeps the place the reader scrolled to", async ({ browser }) => {
  const seed = await seedApprovalPlace();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const events = watchLiveEvents(page);
    const reads = watchWhoAmI(page);
    const gap = await watchLiveGap(page);
    const pane = inboxPane(page);

    await page.goto(inboxAt(seed.approvalAskId));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    await expect(pane).toContainText(APPROVAL_FOOT);

    await moveColumnTo(page, 900);
    const place = (await restingColumn(page)).top;
    expect(place).toBeGreaterThan(400);

    await commitEventElsewhere(seed.otherIssueKey, "The ledger keeps a clock of its own.");
    const beforeGap = reads();
    await gap.open();
    await expect.poll(() => gap.starts().slice(0, 2)).toEqual([true, false]);
    await expect.poll(reads).toBeGreaterThan(beforeGap);
    expect((await restingColumn(page)).top).toBe(place);

    const beforeEvent = events();
    await commitEventElsewhere(seed.otherIssueKey, "The mirror gives the lease back at 02:00.");
    await expect.poll(events).toBeGreaterThan(beforeEvent);
    expect((await restingColumn(page)).top).toBe(place);

    const added = await addRowAbove();
    await expect(inboxList(page).locator("[data-inbox-row]").first()).toHaveAttribute(
      "data-inbox-row",
      added
    );
    expect((await restingColumn(page)).top).toBe(place);

    await commitEventElsewhere(seed.otherIssueKey, "The replay budget is three attempts.");
    const beforeFocus = reads();
    await focusAfterStaleness(page);
    await expect.poll(reads).toBeGreaterThan(beforeFocus);
    expect((await restingColumn(page)).top).toBe(place);

    await expect(pane.getByRole("region", { name: "Document version 1" })).toBeVisible();
    await expect(pane).toContainText(APPROVAL_FOOT);
  } finally {
    await alice.close();
  }
});

async function keepsTheColumn(browser: Browser, run: QuestionRun): Promise<void> {
  const seed = await seedQuestionColumn(run);
  const { threadId } = seed;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const events = watchLiveEvents(page);
    const reads = watchWhoAmI(page);
    const gap = await watchLiveGap(page);
    const text = documentTextRead(page, seed.artifactId);
    const replies = threadId === undefined ? undefined : await holdThreadReplies(page, threadId);
    const pane = inboxPane(page);
    await page.clock.install();

    await page.goto(inboxAt(seed.item));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.item);
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await runOutPlacement(page);

    await moveColumnBelow(page, seed.blockId, 80);
    let standing = (await restingColumn(page)).block;
    expect(standing).not.toBeNull();
    expect(standing).not.toBe(seed.blockId);

    if (replies !== undefined) {
      await expect.poll(replies.requested).toBe(true);
      await expect(pane.getByText(THREAD_REPLY)).toHaveCount(0);
      await replies.release();
      await expect(pane.getByText(THREAD_REPLY)).toHaveCount(1);
      await expect(pane.locator("[data-held-foot]").getByText(THREAD_REPLY)).toHaveCount(1);
      expect(
        (await restingColumn(page)).block,
        "the reply lands at the foot and leaves the column where the reader put it"
      ).toBe(standing);
    }

    const barBefore = run === "heading" ? await sectionBarTop(page) : 0;
    await editArtifact(
      seed.artifactId,
      {
        ops: [{ before: seed.insertedBefore, markdown: seed.insertedMarkdown, op: "insert" }],
        summary: "A block above the opened one",
      },
      session
    );
    await expect(pane.locator("[data-block-id]", { hasText: seed.insertedText })).toHaveCount(1);
    expect((await restingColumn(page)).block).toBe(standing);

    if (run === "heading") {
      await expect.poll(() => sectionBarTop(page)).toBeGreaterThan(barBefore);
    }
    if (run === "plain") {
      await expect(pane.getByTestId("pane-section-bar")).toHaveCount(0);
    }
    if (run === "thread") {
      const heading = await blockId(seed.artifactId, `### ${INSERTED_HEADING}`);
      const openPage = pane.locator("[data-ask-card-head]").first().locator("[data-inbox-owner]");
      await expect(openPage).toHaveAttribute("href", new RegExp(`#b-${heading}$`));
    }

    const added = await addRowAbove();
    await expect(inboxList(page).locator("[data-inbox-row]").first()).toHaveAttribute(
      "data-inbox-row",
      added
    );
    expect((await restingColumn(page)).block).toBe(standing);

    const beforeEvent = events();
    await commitEventElsewhere(seed.otherIssueKey, "The ledger keeps a clock of its own.");
    await expect.poll(events).toBeGreaterThan(beforeEvent);
    expect((await restingColumn(page)).block).toBe(standing);

    const beforeGap = reads();
    await gap.open();
    await expect
      .poll(
        async () => {
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return gap.starts().slice(0, 2);
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toEqual([true, false]);
    await expect.poll(reads).toBeGreaterThan(beforeGap);
    expect((await restingColumn(page)).block).toBe(standing);

    await commitEventElsewhere(seed.otherIssueKey, "The replay budget is three attempts.");
    const beforeFocus = reads();
    await focusAfterStaleness(page);
    await expect.poll(reads).toBeGreaterThan(beforeFocus);
    expect((await restingColumn(page)).block).toBe(standing);

    await text.refuse();
    const beforeFailing = events();
    await editArtifact(
      seed.artifactId,
      { ops: [{ after: "end", markdown: `${FAILING_NOTE}\n`, op: "insert" }], summary: "A note" },
      session
    );
    await expect.poll(events).toBeGreaterThan(beforeFailing);
    await expect.poll(text.refused).toBe(true);
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect(pane.locator("[data-inbox-pane-fallback]")).toHaveCount(0);
    expect((await restingColumn(page)).block).toBe(standing);

    await text.serve();
    await editArtifact(
      seed.artifactId,
      {
        ops: [{ after: "end", markdown: `${RECOVERY_NOTE}\n`, op: "insert" }],
        summary: "A note that reads again",
      },
      session
    );
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect(pane.locator("[data-block-id]", { hasText: RECOVERY_NOTE })).toHaveCount(1);

    await moveColumnBelow(page, seed.blockId, 80);
    standing = (await restingColumn(page)).block;
    expect(standing).not.toBe(seed.blockId);
    await editArtifact(
      seed.artifactId,
      {
        ops: [{ after: "end", markdown: `${SECOND_NOTE}\n`, op: "insert" }],
        summary: "One more note",
      },
      session
    );
    await expect(pane.locator("[data-block-id]", { hasText: SECOND_NOTE })).toHaveCount(1);
    expect((await restingColumn(page)).block).toBe(standing);

    if (threadId !== undefined) {
      await createArtifactComment(
        seed.artifactId,
        { body: LATE_REPLY, reply_to: threadId },
        session
      );
      await expect(pane.getByText(LATE_REPLY_FIRST_LINE)).toHaveCount(1);

      await editArtifact(
        seed.artifactId,
        { ops: [{ find: ANCHORED_LINE, op: "delete" }], summary: "The anchored line goes" },
        session
      );
      await expect(pane.locator("[data-inbox-pane-fallback]")).toBeVisible();
      await openFootConversation(pane);
      const firstUnread = pane.locator("[data-foot-replies] [data-inbox-thread-first-unread]");
      await expect(firstUnread).toBeVisible();
      await expect(firstUnread).toContainText(THREAD_REPLY);
      await expect.poll(async () => (await firstUnreadAtFoot(pane)).offset).toBeLessThanOrEqual(8);
      const shown = await firstUnreadAtFoot(pane);
      expect(shown.offset).toBeGreaterThan(-8);
      expect(shown.inView, "the first unread reply stands whole in the open replies").toBe(true);
    }
  } finally {
    await alice.close();
  }
}

// SLOW(>=2s): six drives, each a write, a socket gap or a refocus the page must draw, and a read
test("the question pane leaves the column where the reader put it, under a heading", async ({
  browser,
}) => {
  await keepsTheColumn(browser, "heading");
});

// SLOW(>=2s): six drives, each a write, a socket gap or a refocus the page must draw, and a read
test("the question pane leaves the column where the reader put it, with no heading above the block", async ({
  browser,
}) => {
  await keepsTheColumn(browser, "plain");
});

// SLOW(>=2s): six drives, each a write, a socket gap or a refocus the page must draw, a read that
test("the question pane leaves the column where the reader put it, for an anchored thread", async ({
  browser,
}) => {
  await keepsTheColumn(browser, "thread");
});

for (const [width, height] of [
  [1440, 900],
  [1024, 768],
  [390, 844],
] as const) {
  // SLOW(>=2s): a long document seeded and drawn before the column's resting place can be read.
  test(`at ${width} px a question far down its document opens at the question, with its options in view under the head, and does not move once drawn${width < 1024 ? " @phone" : ""}`, async ({
    browser,
  }) => {
    const seed = await seedQuestions();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      await watchBlockPlaces(page, QUESTION_BLOCK);
      const pane = inboxPane(page);
      const block = pane.locator(`[data-dispatch-ask-block="${QUESTION_BLOCK}"]`);

      await page.goto(inboxAt(seed.firstAskId));
      await expect(width < 1024 ? readingViewOf(page, seed.firstAskId) : pane).toBeVisible();
      await expect(block.getByText(QUESTION, { exact: true })).toBeInViewport({ ratio: 1 });
      await expect(block.getByRole("radio").last()).toBeInViewport({ ratio: 1 });
      expect((await restingColumn(page)).top, "the column stands at the question").toBeGreaterThan(
        400
      );
      const heading = await belowHeadLine(page, headingOffset(page, SECTION_HEADING));
      const question = await belowHeadLine(page, blockOffset(page, QUESTION_BLOCK));
      const first = heading > -8 ? heading : question;
      expect(first, "the section's heading or the question stands under the head").toBeGreaterThan(
        -8
      );
      expect(first).toBeLessThanOrEqual(8);
      if (width === 1440) expect(heading, "the heading has the room").toBeGreaterThan(-8);

      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(COLUMN_LIMIT_MS);
      expect(await blockPlaces(page), "one place from the first drawing on").toHaveLength(1);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): one document with two threads seeded, drawn at 1440, 1024 and 390, each scrolled.
test("the pane's head keeps a first line at the top of the column, and the phone's head does not", async ({
  browser,
}) => {
  const seed = await seedTwoThreads();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    const pane = inboxPane(page);
    const line = pane.locator("[data-pane-head-line]").first();

    for (const width of [1440, 1024]) {
      const at = `at ${width} px`;
      await page.setViewportSize({ height: 900, width });
      await page.goto(inboxAt(seed.firstItem));
      await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
      await expect(line, `${at} the head keeps a first line`).toBeVisible();
      const room = await headRoom(page);
      expect(room, `${at} the head's first line stands over the column`).toBeGreaterThan(20);

      await expect
        .poll(() => offsetInColumn(page, "[data-pane-head-line]"), {
          message: `${at} the head's first line opens at the column's top`,
        })
        .toBeLessThanOrEqual(1);
      await expect
        .poll(() => belowHeadLine(page, headingOffset(page, SECTION_HEADING)), {
          message: `${at} the anchored section opens under the head's first line`,
        })
        .toBeLessThanOrEqual(8);
      expect(
        await headingOffset(page, SECTION_HEADING),
        `${at} the head's first line covers no part of the anchored section`
      ).toBeGreaterThanOrEqual(room - 2);

      await runOutPlacement(page);
      await moveColumnBelow(page, seed.blockId, 600);
      expect((await restingColumn(page)).top, `${at} the reader moved the column`).toBeGreaterThan(
        200
      );
      expect(
        await offsetInColumn(page, "[data-pane-head-line]"),
        `${at} the head's first line stays at the column's top`
      ).toBeLessThanOrEqual(1);
      expect(await offsetInColumn(page, "[data-pane-head-line]")).toBeGreaterThanOrEqual(-1);
      const issue = pane
        .locator("[data-ask-card-head] [data-ask-head-issue]")
        .filter({ visible: true })
        .first();
      await expect(issue, `${at} the head still names the issue`).toBeVisible();
      const [named, first] = await Promise.all([issue.boundingBox(), line.boundingBox()]);
      if (named === null || first === null) throw new Error(`${at} the head is not drawn`);
      expect(
        [named.y >= first.y - 1, named.y + named.height <= first.y + first.height + 1],
        `${at} the first line still names the issue`
      ).toEqual([true, true]);
    }

    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(inboxAt(seed.firstItem));
    await expect(readingViewOf(page, seed.firstItem)).toBeVisible();
    await expect(
      pane.locator("[data-pane-head-line]"),
      "at 390 px the head stands in the card, as it did"
    ).toHaveCount(0);
    expect(
      await offsetInColumn(page, "[data-ask-card-head]"),
      "at 390 px the card's head opens at the column's top"
    ).toBeLessThanOrEqual(48);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): that long document drawn, then drawn again for the second question.
test("a second question of the document the column shows opens at its own section", async ({
  browser,
}) => {
  const seed = await seedQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);

    await page.goto(inboxAt(seed.firstAskId));
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect
      .poll(() => belowHeadLine(page, headingOffset(page, SECTION_HEADING)))
      .toBeLessThanOrEqual(8);

    await selectRow(page, seed.secondAskId);
    await expect(pane.locator(`[data-dispatch-ask-block="${SECOND_BLOCK}"]`)).toContainText(
      SECOND_QUESTION
    );
    await expect
      .poll(() => belowHeadLine(page, headingOffset(page, SECOND_HEADING)))
      .toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, headingOffset(page, SECOND_HEADING))).toBeGreaterThan(-8);
    await expect(
      pane.locator(`[data-dispatch-ask-block="${SECOND_BLOCK}"]`).getByRole("radio").last()
    ).toBeInViewport({ ratio: 1 });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): that long document drawn, then drawn again for a question with no section.
test("a second question with no heading above it opens at the start of the column", async ({
  browser,
}) => {
  const seed = await seedQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);

    await page.goto(inboxAt(seed.firstAskId));
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect.poll(async () => (await restingColumn(page)).top).toBeGreaterThan(400);

    await selectRow(page, seed.plainAskId);
    await expect(pane.locator(`[data-dispatch-ask-block="${PLAIN_BLOCK}"]`)).toBeVisible();
    await expect.poll(async () => (await restingColumn(page)).top).toBe(0);
    await expect(pane.getByTestId("pane-section-bar")).toHaveCount(0);
    expect(await blockOffset(page, PLAIN_BLOCK)).toBeLessThan(900);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seeds a document with two threads on one block and opens the pane on each in turn,
test("a second thread anchored to the same block opens at that block's section", async ({
  browser,
}) => {
  const seed = await seedTwoThreads();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const pane = inboxPane(page);
    await page.clock.install();

    await page.goto(inboxAt(seed.firstItem));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.firstItem);
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect
      .poll(() => belowHeadLine(page, headingOffset(page, SECTION_HEADING)))
      .toBeLessThanOrEqual(8);

    await runOutPlacement(page);
    await moveColumnBelow(page, seed.blockId, 600);
    expect((await restingColumn(page)).block).not.toBe(seed.blockId);

    await selectRow(page, seed.secondItem);
    await expect(
      pane.locator("[data-inbox-thread-turn]").getByText(SECOND_THREAD_ROOT)
    ).toHaveCount(1);
    await expect
      .poll(() => belowHeadLine(page, headingOffset(page, SECTION_HEADING)))
      .toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, headingOffset(page, SECTION_HEADING))).toBeGreaterThan(-8);
  } finally {
    await alice.close();
  }
});

test("Next change moves the column to the next changed block", async ({ browser }) => {
  const seed = await seedApprovalWithMarks();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);

    await page.goto(inboxAt(seed.approvalAskId));
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    await expect(pane.locator(".dispatch-change-block")).toHaveCount(seed.changedBlocks);
    await expect.poll(async () => (await restingColumn(page)).top).toBe(0);

    await (await openCardMore(await headControls(page)))
      .getByRole("menuitem", { exact: true, name: "Next change" })
      .click();
    await expect
      .poll(() => belowHeadLine(page, offsetInColumn(page, ".dispatch-change-block")))
      .toBeLessThanOrEqual(8);
    expect(
      await belowHeadLine(page, offsetInColumn(page, ".dispatch-change-block"))
    ).toBeGreaterThan(-8);
    expect((await restingColumn(page)).top).toBeGreaterThan(200);
    await expect(pane.locator(".dispatch-change-block").first()).toContainText(CHANGED_STEP);

    const next = pane
      .locator("[data-approval-marking]")
      .getByRole("button", { exact: true, name: "Next change" });
    const headLine = await pane.locator("[data-pane-head-line]").boundingBox();
    const standing = await next.boundingBox();
    if (headLine === null || standing === null) throw new Error("the column draws no Next change");
    expect(standing.y, "Next change stands under the head's line").toBeGreaterThanOrEqual(
      headLine.y + headLine.height
    );
    expect(standing.y, "Next change stands under the head's line").toBeLessThan(
      headLine.y + headLine.height + 24
    );
    await next.click();
    expect((await next.boundingBox())?.y, "a press leaves Next change where it is").toBe(
      standing.y
    );
  } finally {
    await alice.close();
  }
});

interface DrawnChangeLine {
  readonly height: number;
  readonly nextChange: boolean;
}

// SLOW(>=2s): an approval with six changes opened at three widths with a mouse and with a finger.
test("the change line over a marked document is as high at its first drawing as with Next change in it", async ({
  browser,
}) => {
  const seed = await seedApprovalWithMarks();
  for (const pointer of ["mouse", "finger"] as const) {
    const alice = await asUser(browser, "alice", { hasTouch: pointer === "finger" });
    try {
      for (const size of [
        { height: 900, width: 1440 },
        { height: 768, width: 1024 },
        { height: 844, width: 390 },
      ]) {
        const at = `${size.width} px with a ${pointer}`;
        const page = await alice.newPage();
        await page.setViewportSize(size);
        await page.addInitScript(() => {
          const drawn: { height: number; nextChange: boolean }[] = [];
          Reflect.set(window, "changeLines", drawn);
          new MutationObserver(() => {
            const line = document.querySelector("[data-approval-marking]");
            if (line === null) return;
            drawn.push({
              height: line.getBoundingClientRect().height,
              nextChange: line.querySelector("button") !== null,
            });
          }).observe(document, { characterData: true, childList: true, subtree: true });
        });
        await page.goto(inboxAt(seed.approvalAskId));
        await expect(
          page
            .locator("[data-approval-marking]")
            .getByRole("button", { exact: true, name: "Next change" })
        ).toBeVisible();
        const drawn = await page.evaluate(
          () => Reflect.get(window, "changeLines") as DrawnChangeLine[]
        );
        expect(drawn[0]?.nextChange, `${at}: the line's first drawing has no Next change`).toBe(
          false
        );
        expect
          .soft([...new Set(drawn.map(({ height }) => height))], `${at}: the line's heights`)
          .toHaveLength(1);
        await page.close();
      }
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): seeds the questions, holds the diagram undrawn, and waits for another session's
test("Skip to the answer pressed while the placement runs leaves the column at the decision, with the focus on its first option, and pressed after the reader moves the column leaves the column at the answer", async ({
  browser,
}) => {
  const seed = await seedQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdMermaidWorkers(page);
    const pane = inboxPane(page);
    await page.clock.install();

    await page.goto(inboxAt(seed.firstAskId));
    await expect(pane.locator(`[data-dispatch-ask-block="${QUESTION_BLOCK}"]`)).toContainText(
      QUESTION
    );
    const card = await headControls(page);
    const head = card.locator("[data-ask-card-head]").first();
    const more = head.locator("[data-ask-more]");
    const pressInMore = async (name: string) => {
      await more.dispatchEvent("click");
      await expect(more, "the card head's More").toHaveAttribute("aria-expanded", "true");
      const entry = headMenu(page).getByRole("menuitem", { name });
      await expect(entry).toBeVisible();
      await entry.dispatchEvent("click");
      await expect(more, `${name} shuts More`).toHaveAttribute("aria-expanded", "false");
    };
    const option = pane
      .locator(`[data-dispatch-ask-block="${QUESTION_BLOCK}"]`)
      .getByRole("radio")
      .first();
    await pressInMore("Skip to the answer");
    await expect(option).toBeFocused();

    await rewordBelow(seed.artifactId);
    await expect(pane.getByText(REWORDED_BUDGET)).toHaveCount(1);
    expect(await belowHeadLine(page, blockOffset(page, QUESTION_BLOCK))).toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, blockOffset(page, QUESTION_BLOCK))).toBeGreaterThan(-8);

    await runOutPlacement(page);
    expect(await belowHeadLine(page, blockOffset(page, QUESTION_BLOCK))).toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, blockOffset(page, QUESTION_BLOCK))).toBeGreaterThan(-8);

    await pauseClock(page);
    await moveColumnBelow(page, QUESTION_BLOCK, 600);
    await expect(option).not.toBeInViewport();
    await pressInMore("Skip to the answer");
    await expect(option).toBeInViewport({ ratio: 1 });
    await page.clock.resume();
    await page.evaluate(() => window.__releaseMermaid?.());
    await expect(
      pane.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toHaveCount(1);
    await runOutPlacement(page);
    await restingColumn(page);
    await expect(option).toBeInViewport({ ratio: 1 });
  } finally {
    await alice.close();
  }
});

test("a thread whose replies are served after the placement opens at its anchored section", async ({
  browser,
}) => {
  const seed = await seedQuestionColumn("thread");
  if (seed.threadId === undefined) throw new Error("the seed has no comment thread");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const replies = await holdThreadReplies(page, seed.threadId);
    const pane = inboxPane(page);
    await page.clock.install();

    await page.goto(inboxAt(seed.item));
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.item);
    await expect(pane.getByText(DOCUMENT_FOOT)).toHaveCount(1);
    await expect
      .poll(() => belowHeadLine(page, headingOffset(page, SECTION_HEADING)))
      .toBeLessThanOrEqual(8);
    await runOutPlacement(page);

    await expect.poll(replies.requested).toBe(true);
    await expect(pane.getByText(THREAD_REPLY)).toHaveCount(0);
    await replies.release();
    await expect(pane.getByText(THREAD_REPLY)).toHaveCount(1);
    await expect(pane.locator("[data-held-foot]").getByText(THREAD_REPLY)).toHaveCount(1);
    expect(await belowHeadLine(page, headingOffset(page, SECTION_HEADING))).toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, headingOffset(page, SECTION_HEADING))).toBeGreaterThan(-8);
    await openFootConversation(pane);
    const shown = await firstUnreadAtFoot(pane);
    expect(shown.text).toContain(THREAD_REPLY);
    expect(shown.inView, "the first unread reply stands whole in the open replies").toBe(true);
    expect(shown.offset).toBeLessThanOrEqual(8);
    expect(shown.offset).toBeGreaterThan(-8);
    expect(await belowHeadLine(page, headingOffset(page, SECTION_HEADING))).toBeLessThanOrEqual(8);
    expect(await belowHeadLine(page, headingOffset(page, SECTION_HEADING))).toBeGreaterThan(-8);
  } finally {
    await alice.close();
  }
});

test("an approval whose answers carry no reading still marks what changed", async ({ browser }) => {
  const seed = await seedApprovalWithMarks();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const taken = await serveWithoutDisplayTrees(page);
    const pane = inboxPane(page);

    await page.goto(inboxAt(seed.approvalAskId));
    await expect(pane.getByRole("region", { name: "Document version 2" })).toBeVisible();
    await expect(pane.locator(".dispatch-change-block")).toHaveCount(seed.changedBlocks);
    expect([...taken], "the version's reading was taken out").toContainEqual(
      expect.stringMatching(/\?include=text&version=2 markdown_tree$/)
    );
    await expect(
      pane
        .locator("[data-approval-marking]")
        .getByRole("button", { exact: true, name: "Next change" })
    ).toBeEnabled();
    await expect(pane.getByText("Could not load this document version.")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
