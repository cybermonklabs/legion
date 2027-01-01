/** @stack real
 *  Each row writes from the box at the foot and then reads its own write: the comment, reply or
 *  read mark Dispatch stored, and the row the outline draws from the server's reads. */
import type { Locator, Page } from "@playwright/test";

import type { ArtifactBlock } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  CURRENT_POINT,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  getArtifactBlocks,
  getIssueEvents,
  getMessage,
  getMyState,
  listComments,
  patchIssue,
} from "./api";
import { holdFirstRequest } from "./editor";
import { serveNextBuild, updateBanner } from "./foot-floats";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { heldFrameCount, holdFrames, releaseFrames } from "./held-frames";
import { afterPress, holdEnter } from "./held-press";
import { seedReplyNesting } from "./issue-layout-seed";
import { closeDetails, gotoIssue, openDetails, phase } from "./issue-page";
import {
  blockNode,
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  issuePage,
  nodeRow,
  nodeRows,
  PHONE,
  parentOfRow,
  READER,
  rowAct,
  rowOf,
  tree,
  unfoldEveryBranch,
} from "./issue-page-g";
import { detailsRow, liveUpdateTakesTheParentLink, marginSlot } from "./issue-page-h";
import {
  branchMoreRows,
  expectActivePreset,
  focusedNodeId,
  focusInside,
  onScreen,
  openEveryDeeperBranch,
  pickPreset,
} from "./issue-page-i";
import {
  CITED_TITLE,
  citesWords,
  clearOfBox,
  composer,
  composerField,
  composerForm,
  composerKind,
  composerTarget,
  endPlace,
  expectSentLanded,
  holdPostAnswers,
  outlineEnd,
  panelEntry,
  placesHolding,
  replyFromRow,
  STATEMENT_BLOCKS,
  STATEMENT_WORDS,
  type StatementsSeed,
  scrollEndUnderBox,
  seedFortyComments,
  seedHistoryTurns,
  seedPastFifty,
  seedResultAfterAct,
  seedStatements,
  seedUnreadIssue,
  sendFromComposer,
  sendWithKeys,
  wordsInField,
} from "./issue-page-l";
import { daemonOf, focusedNodeFacts, historyItem, historyPanel, rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { loadThreads, recordEntry } from "./issue-page-threads";
import { runClockUntil, watchWrites } from "./keyed-writes";
import { commentWithBody } from "./margin-helpers";
import { expectClearPresses } from "./press-areas";
import { spendPageClock } from "./round-trips";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const PHONE_FORM_MAX = 760;

const LINE_AT_REST = 24;
const LINE_AT_MOST = 150;

const CONTROL_LEAST = 24;

function boxControls(
  page: Page
): Promise<{ readonly height: number; readonly name: string; readonly width: number }[]> {
  return composer(page).evaluate((section) =>
    [...section.querySelectorAll<HTMLElement>("button, textarea")]
      .filter((control) => control.getClientRects().length > 0)
      .map((control) => {
        const box = control.getBoundingClientRect();
        return {
          height: box.height,
          name: (control.getAttribute("aria-label") ?? control.textContent ?? "").trim(),
          width: box.width,
        };
      })
  );
}

async function expectControlsLeast(page: Page, when: string): Promise<void> {
  const controls = await boxControls(page);
  expect(controls.length, `the box draws no control ${when}`).toBeGreaterThan(0);
  expect(
    controls.filter(
      (control) => control.width < CONTROL_LEAST - 0.01 || control.height < CONTROL_LEAST - 0.01
    ),
    `a control of the box is smaller than ${CONTROL_LEAST} by ${CONTROL_LEAST} px ${when}`
  ).toEqual([]);
}

async function expectRefusalControlsLeast(
  page: Page,
  key: string,
  size: { readonly height: number; readonly width: number },
  at: string
): Promise<void> {
  const browser = page.context().browser();
  if (browser === null) throw new Error("the row's page has no browser to open a context in");
  const context = await asUser(browser, READER);
  try {
    await withIssuePage(context, READER);
    const refusing = await context.newPage();
    await refusing.setViewportSize({ height: size.height, width: size.width });
    await refusing.route(`**/api/v1/issues/${key}/comments`, (route) =>
      route.request().method() === "POST"
        ? route.fulfill({
            body: JSON.stringify({ code: "UNAVAILABLE", error: "Dispatch is down." }),
            contentType: "application/json",
            status: 500,
          })
        : route.fallback()
    );
    await refusing.clock.install();
    await gotoIssue(refusing, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(refusing);
    const field = composerField(refusing);
    await field.fill(`A comment Dispatch never takes ${at}.`);
    await field.press("Enter");
    const stop = composer(refusing).getByRole("button", { name: "Stop trying" });
    await runClockUntil(refusing, expect(stop).toBeVisible({ timeout: 60_000 }));
    await stop.click();
    const retry = composer(refusing).getByRole("button", { exact: true, name: "Retry" });
    const discard = composer(refusing).getByRole("button", { name: "Discard draft" });
    await expect(retry, `the stopped send draws no Retry ${at}`).toBeVisible();
    await expect(discard, `the stopped send draws no Discard draft ${at}`).toBeVisible();
    await expectControlsLeast(refusing, `${at}, the send stopped`);
    await discard.click();
    await expect(retry).toHaveCount(0);
  } finally {
    await context.close();
  }
}

async function formBox(page: Page, when: string) {
  const box = await composerForm(page).boundingBox();
  expect(box, `the box's line has no box ${when}`).not.toBeNull();
  return box ?? { height: 0, width: 0, x: 0, y: 0 };
}

async function expectFormAtFoot(page: Page, when: string): Promise<void> {
  const box = await formBox(page, when);
  const viewport = await page.evaluate(() => window.innerHeight);
  const gap = viewport - (box.y + box.height);
  expect(
    Math.abs(gap - 8),
    `the form is not 8 px above the viewport's foot ${when}: it is ${gap.toFixed(1)} px above it`
  ).toBeLessThanOrEqual(1);
}

async function expectFormOnOutline(page: Page, when: string): Promise<void> {
  const box = await formBox(page, when);
  const outline = await tree(page).boundingBox();
  expect(outline, `the page draws no outline ${when}`).not.toBeNull();
  expect(
    Math.abs(box.x - (outline?.x ?? 0)),
    `the form's left edge is ${box.x.toFixed(1)} px and the outline's ${outline?.x.toFixed(1)} px ${when}`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(box.width - (outline?.width ?? 0)),
    `the form is ${box.width.toFixed(1)} px wide and the outline ${outline?.width.toFixed(1)} px ${when}`
  ).toBeLessThanOrEqual(1);
  expect(box.width, `the form is wider than 1,000 px ${when}`).toBeLessThanOrEqual(1000);
}

async function expectFormInset(page: Page, when: string): Promise<void> {
  const box = await formBox(page, when);
  const viewport = await page.evaluate(() => window.innerWidth);
  expect(
    Math.abs(box.x - 8),
    `the form's left edge is ${box.x.toFixed(1)} px ${when}`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(box.width - (viewport - 16)),
    `the form is ${box.width.toFixed(1)} px wide, not ${viewport - 16} px, ${when}`
  ).toBeLessThanOrEqual(1);
}

async function oneRowHolding(page: Page, words: string, what: string): Promise<string> {
  const rows = nodeRows(page).filter({ hasText: words });
  await expect(rows, `${what} is not drawn as one row`).toHaveCount(1);
  await expect(composerField(page), `the box still holds ${what}`).toHaveValue("");
  const id = (await rows.getAttribute("data-node-id")) ?? "";
  expect(
    (await placesHolding(page, words)).filter((place) => place !== id),
    `${what}'s words are held outside its row`
  ).toEqual([]);
  return id;
}

function currentRows(page: Page): Locator {
  return nodeRows(page).filter({ has: page.locator(":scope[aria-current]") });
}

function markedRows(page: Page): Locator {
  return nodeRows(page).filter({ has: page.locator(":scope[data-current-point]") });
}

async function expectPointOn(page: Page, id: string, what: string, when: string): Promise<void> {
  const row = nodeRow(page, id).first();
  await expect(row, `${what} is not the current location ${when}`).toHaveAttribute(
    "aria-current",
    CURRENT_POINT
  );
  await expect(row, `${what} does not carry the current point's own mark ${when}`).toHaveAttribute(
    "data-current-point",
    "here"
  );
  await expect(
    currentRows(page),
    `a row besides ${what} is the current location ${when}`
  ).toHaveCount(1);
  await expect(
    markedRows(page),
    `a row besides ${what} carries a mark of the current point ${when}`
  ).toHaveCount(1);
}

interface Ring {
  readonly color: string;
  readonly offset: string;
  readonly style: string;
  readonly width: string;
}

interface RingClass {
  readonly offset: string;
  readonly token: string;
  readonly width: string;
}

const POINT_RING: RingClass = { offset: "2px", token: "page-quiet", width: "1.5px" };

const PATH_RING_FOLDED: RingClass = { offset: "5px", token: "page-bullet", width: "1px" };

function dotRing(row: Locator): Promise<Ring> {
  return row
    .locator("[data-node-bullet] > i")
    .first()
    .evaluate((dot) => {
      const style = getComputedStyle(dot);
      return {
        color: style.outlineColor,
        offset: style.outlineOffset,
        style: style.outlineStyle,
        width: style.outlineWidth,
      };
    });
}

function owedRing(page: Page, ring: RingClass): Promise<Ring> {
  return page.evaluate(({ offset, token, width }) => {
    const probe = document.createElement("i");
    probe.style.color = `var(--color-${token})`;
    probe.style.outline = `${width} solid`;
    probe.style.outlineOffset = offset;
    document.body.append(probe);
    const style = getComputedStyle(probe);
    const owed = {
      color: style.color,
      offset: style.outlineOffset,
      style: style.outlineStyle,
      width: style.outlineWidth,
    };
    probe.remove();
    return owed;
  }, ring);
}

async function expectSentDrawnUnder(
  page: Page,
  id: string,
  parent: string | null,
  what: string
): Promise<void> {
  await expectSentLanded(page, id);
  await unfoldEveryBranch(page);
  await openEveryDeeperBranch(page);
  await expect.poll(() => parentOfRow(page, id), { message: what }).toBe(parent);
}

// SLOW(>=2s): a thread four levels deep unfolded press by press, three writes from the box each
// If this test fails because it is brittle, delete it.
test("a reply is drawn under the entry it answers, and every node takes a reply @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const stored = await listComments(seeded.key);
    const second = stored.find((comment) => comment.id === seeded.second);
    expect(second?.reply_to, "the server did not flatten the thread onto its head").toBe(
      seeded.head
    );
    expect(second?.answers, "the server kept no answered entry on the second reply").toBe(
      seeded.first
    );

    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const folds = nodeRows(page).getByRole("button", { exact: true, name: CONTROL_LABELS.unfold });
    for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1) {
      await folds.first().click();
    }
    const deeper = branchMoreRows(page);
    await expect(deeper, "the fourth level is not folded to one line").not.toHaveCount(0);
    await expect(deeper.first()).toContainText("1");
    await expect(nodeRow(page, seeded.third)).toHaveCount(0);
    await openEveryDeeperBranch(page);
    await expect(nodeRow(page, seeded.third)).not.toHaveCount(0);
    expect(await parentOfRow(page, seeded.third)).toBe(seeded.second);

    expect(
      await parentOfRow(page, seeded.second),
      `the reply that answers another reply is not drawn under it; the thread's head is ${seeded.head}`
    ).toBe(seeded.first);
    expect(
      await parentOfRow(page, seeded.first),
      "the reply to the thread's head is not drawn under it"
    ).toBe(seeded.head);
    expect(
      await parentOfRow(page, seeded.head),
      "the thread's head is not drawn under the issue"
    ).toBeNull();

    for (const id of [
      seeded.head,
      seeded.first,
      seeded.second,
      seeded.answeredAsk,
      seeded.resolvedAsk,
    ]) {
      const row = await focusRow(page, id);
      await expect(rowAct(row, "reply"), `${id} draws no reply control`).toBeVisible();
    }
    await expect(rowAct(await focusRow(page, seeded.openAsk), "answer")).toBeVisible();

    await replyFromRow(page, seeded.resolvedAsk, "A reply on the resolved question.");
    await expectSentDrawnUnder(
      page,
      (await commentWithBody(seeded.key, undefined, "A reply on the resolved question.")).id,
      seeded.resolvedAsk,
      "the reply on the resolved ask is not drawn under it"
    );
    await replyFromRow(page, seeded.first, "A reply to the first answer.");
    await expectSentDrawnUnder(
      page,
      (await commentWithBody(seeded.key, undefined, "A reply to the first answer.")).id,
      seeded.first,
      "the reply to a reply is not drawn under it"
    );

    const instead = composer(page).getByRole("button", { name: CONTROL_LABELS.write_on_issue });
    await expect(instead, "the box still holds a target after the reply landed").toHaveCount(0);
    await sendFromComposer(page, "A comment on the issue from the composer.");
    await expectSentDrawnUnder(
      page,
      (await commentWithBody(seeded.key, undefined, "A comment on the issue from the composer."))
        .id,
      null,
      "the composer's comment is not drawn under the issue"
    );

    await page.setViewportSize({ height: PHONE.height, width: PHONE.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await nodeRow(page, seeded.head)
      .first()
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .click();
    const counted = branchMoreRows(page);
    await expect(
      counted,
      "the branch below the first level is not one line counting its nodes on a phone"
    ).toHaveCount(1);
    await expect(counted).toContainText(/\d+/);
    await expect(nodeRow(page, seeded.first)).toHaveCount(0);
    await counted.getByRole("button").click();
    await expect(
      nodeRow(page, seeded.first),
      "pressing the counted line draws none of the nodes it holds"
    ).not.toHaveCount(0);
    expect(await parentOfRow(page, seeded.first)).toBe(seeded.head);
  });
});

// SLOW(>=2s): a seeded thread and three questions, a reply written from the box and polled until
// If this test fails because it is brittle, delete it.
test("a reply on a resolved ask is drawn under the ask", async ({ browser }) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(nodeRow(page, seeded.resolvedAsk).first()).toHaveAttribute(
      "data-node-state",
      "resolved"
    );
    await replyFromRow(page, seeded.resolvedAsk, "Still worth a word after it was resolved.");
    const reply = await commentWithBody(
      seeded.key,
      undefined,
      "Still worth a word after it was resolved."
    );
    expect(reply, "Dispatch did not store the reply with the question's ask_id").toMatchObject({
      ask_id: seeded.resolvedAsk,
    });
    await expectSentDrawnUnder(
      page,
      reply.id,
      seeded.resolvedAsk,
      "the reply on the resolved ask is not drawn under it"
    );
    await expect(nodeRow(page, reply.id).first()).toContainText(
      "Still worth a word after it was resolved."
    );
  });
});

// SLOW(>=2s): an agent's comment is written, every branch of the outline unfolds, and the reply
// If this test fails because it is brittle, delete it.
test("a reply typed at once after the mention the box writes for an agent is stored and drawn under the agent's reply", async ({
  browser,
}) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const agents = await createComment(
      seeded.key,
      { body: "An agent's answer to the first entry.", reply_to: seeded.head },
      { actor: { id: "e2e-nesting-asker", kind: "session" }, as: "agent" }
    );
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await unfoldEveryBranch(page);
    await openEveryDeeperBranch(page);
    const row = await focusRow(page, agents.id);
    await rowAct(row, "reply").click();
    const field = composerField(page).first();
    await expect(field, "Reply on the agent's reply put no caret in the box").toBeFocused();
    await expect(field, "the box wrote no mention of the agent").toHaveValue(
      /dispatch:\/\/agent\/e2e-nesting-asker/
    );
    const words = "Typed at once after the mention the box wrote.";
    await page.keyboard.press("End");
    await page.keyboard.type(words);
    await page.keyboard.press("Enter");
    await expect
      .poll(
        async () =>
          (await listComments(seeded.key)).find((comment) => comment.body.includes(words))?.id ??
          null,
        { message: "Dispatch stored no reply holding the words typed at once after the mention" }
      )
      .not.toBeNull();
    await expect(
      composer(page).getByRole("alert"),
      "the box shows a refusal of the reply typed at once after the mention"
    ).toHaveCount(0);
    const reply = (await listComments(seeded.key)).find((comment) => comment.body.includes(words));
    await expect.poll(() => parentOfRow(page, reply?.id ?? "")).toBe(agents.id);
  });
});

// SLOW(>=2s): the thread unfolded and folded again, and four writes from the box, each waited on
// If this test fails because it is brittle, delete it.
test("what the reader sends from the box is drawn, in view and focused, wherever it lands", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(nodeRow(page, seeded.head).first()).toBeVisible();
    const expectLandedOn = async (words: string, how: string): Promise<string> => {
      const row = nodeRows(page).filter({ hasText: words }).first();
      await expect(row, `${how}: the reader's own new words are not drawn`).toBeVisible();
      const id = (await row.getAttribute("data-node-id")) ?? "";
      await expect
        .poll(() => focusedNodeId(page), { message: `${how}: the focus is not on the new row` })
        .toBe(id);
      await expect
        .poll(() => clearOfBox(row), { message: `${how}: the new row is off screen` })
        .toBe(true);
      return id;
    };

    const head = nodeRow(page, seeded.head).first();
    await head.getByRole("button", { exact: true, name: CONTROL_LABELS.unfold }).click();
    await expect(
      nodeRow(page, seeded.first),
      "the thread's head draws no reply once its fold control unfolds it"
    ).not.toHaveCount(0);
    await head.getByRole("button", { exact: true, name: CONTROL_LABELS.fold }).click();
    await expect(
      nodeRow(page, seeded.first),
      "the thread is open after its head's fold control, so a reply under it proves nothing about the fold"
    ).toHaveCount(0);
    await sendWithKeys(page, seeded.head, "A reply under the folded thread.");
    const reply = await expectLandedOn("A reply under the folded thread.", "a reply under a fold");
    expect(await parentOfRow(page, reply), "the reply is not drawn under the row it answers").toBe(
      seeded.head
    );
    await page.keyboard.press("j");
    await expect
      .poll(
        async () => {
          const on = await focusedNodeId(page);
          return on === reply ? "still on the new row" : on === seeded.head ? "the first row" : on;
        },
        { message: "after a keyboard send the next key does not go on from the new row" }
      )
      .toBe(seeded.answeredAsk);

    await sendWithKeys(page, seeded.answeredAsk, "A word under the answered question.");
    const under = await expectLandedOn(
      "A word under the answered question.",
      "a reply under an answered question"
    );
    expect(await parentOfRow(page, under), "that reply is not drawn under the question").toBe(
      seeded.answeredAsk
    );

    await composerField(page).click();
    await sendFromComposer(page, "A new comment on the issue.");
    const comment = await expectLandedOn("A new comment on the issue.", "a new comment");
    await composerField(page).click();
    await composerKind(page, "ask").click();
    await sendFromComposer(page, "A new question of the issue?");
    const question = await expectLandedOn("A new question of the issue?", "a new question");
    const top = (await drawnRows(page)).filter((row) => row.level === "1").map((row) => row.id);
    expect(
      top.slice(-2),
      "a new comment and a new question do not land together at the outline's end"
    ).toEqual([comment, question]);
  });
});

// SLOW(>=2s): a seeded thread and three questions, and three writes whose answers wait for their rows
// If this test fails because it is brittle, delete it.
test("a row drawn before its send is answered takes the focus as the answer comes, and the box keeps the words until then", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    const field = composerField(page);
    const sendAnsweredLate = async (words: string, send: () => Promise<void>): Promise<void> => {
      const release = await holdPostAnswers(page, `**/api/*/issues/${seeded.key}/*`);
      await send();
      const row = nodeRows(page).filter({ hasText: words });
      await expect(row, `no live update drew "${words}" before its answer`).toHaveCount(1);
      await expect(field, `the box let go of "${words}" before its answer`).toHaveValue(words);
      const id = (await row.getAttribute("data-node-id")) ?? "";
      release();
      await expect(field, `the box still holds "${words}" after its answer`).toHaveValue("");
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the answer did not take the focus to the row that already held "${words}"`,
          timeout: 5_000,
        })
        .toBe(id);
    };

    const comment = "A comment drawn before its answer.";
    await sendAnsweredLate(comment, async () => {
      await field.click();
      await field.fill(comment);
      await field.press("Enter");
    });
    const question = "Is a question drawn before its answer?";
    await sendAnsweredLate(question, async () => {
      await field.click();
      await composerKind(page, "ask").click();
      await field.fill(question);
      await field.press("Enter");
    });
    await nodeRow(page, seeded.head)
      .first()
      .getByRole("button", { exact: true, name: CONTROL_LABELS.unfold })
      .click();
    await expect(
      nodeRow(page, seeded.first),
      "the thread stays folded, so no reply under it is drawn before its answer"
    ).not.toHaveCount(0);
    const reply = "A reply drawn before its answer.";
    await sendAnsweredLate(reply, () => sendWithKeys(page, seeded.head, reply));

    await page.setViewportSize({ height: 800, width: 342 });
    const heightOfBox = async () => (await composer(page).boundingBox())?.height ?? 0;
    const narrow = "A comment from a window 342 px wide.";
    await sendAnsweredLate(narrow, async () => {
      await field.click();
      await field.fill(narrow);
      await nextFrames(page);
      const written = await heightOfBox();
      await field.press("Enter");
      await expect(
        composer(page).getByRole("button", { exact: true, name: ANSWER_LINES.sending })
      ).toBeVisible();
      expect(
        await heightOfBox(),
        "the box grows in a window 342 px wide when Send says that it sends"
      ).toBeCloseTo(written, 0);
    });
  });
});

// SLOW(>=2s): a seeded thread and three questions, and a reply written from the box with the keys
// If this test fails because it is brittle, delete it.
test("a send with the keyboard leaves the focus on the reader's row of the outline", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const words = "A reply sent with the keys alone.";
    await sendWithKeys(page, seeded.answeredAsk, words);
    const reply = (await commentWithBody(seeded.key, undefined, words)).id;
    await expect
      .poll(() => focusedNodeId(page), {
        message: "after a reply sent with the keyboard the focus is not on the new reply's row",
      })
      .toBe(reply);
    expect(
      await parentOfRow(page, reply),
      "the reply is not drawn under the question it answers"
    ).toBe(seeded.answeredAsk);
    await page.keyboard.press("k");
    await expect
      .poll(() => focusedNodeId(page), {
        message: "the next key does not go on from the new reply's row",
      })
      .toBe(seeded.answeredAsk);
  });
});

// If this test fails because it is brittle, delete it.
test.skip("what the reader sends from the box past the first 50 rows is drawn, in view and focused @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main an outline of more than 50 top-level rows draws no control for the rest.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedPastFifty, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(
      branchMoreRows(page),
      "an outline of more than 50 top-level rows draws no control for the rest"
    ).toHaveCount(1);
    const words = "A new comment past the first fifty rows.";
    await composerField(page).click();
    await sendFromComposer(page, words);
    const comment = (await commentWithBody(seeded.key, undefined, words)).id;
    const row = nodeRow(page, comment).first();
    await expect(row, "the new comment past the first 50 rows is not drawn").toBeVisible();
    await expect
      .poll(() => focusedNodeId(page), {
        message: "the focus is not on the new comment past the first 50 rows",
      })
      .toBe(comment);
    await expect
      .poll(() => clearOfBox(row), {
        message: "the new comment past the first 50 rows is off screen",
      })
      .toBe(true);
  });
});

async function replyToMessage(key: string, turn: string, words: string): Promise<string> {
  const read = async () =>
    ((await getMessage(key, turn)).replies ?? []).find(
      (one) => one.body === words && one.in_reply_to === turn
    )?.id;
  await expect
    .poll(read, { message: `Dispatch holds no reply "${words}" to message ${turn}` })
    .toBeDefined();
  const id = await read();
  if (id === undefined) throw new Error(`Dispatch holds no reply "${words}" to message ${turn}`);
  return id;
}

// SLOW(>=2s): Details opens its history, and the reply sent from it is read back from the server
// If this test fails because it is brittle, delete it.
test("what the reader sends from the box as a reply to a turn of the daemon's thread is drawn in the panel's history under that turn", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await openDetails(page);
    const turn = historyItem(page, seeded.daemon.id);
    await expect(turn, "the panel's history draws no turn of the daemon's thread").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.daemon.id}"]`).click();
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply to the daemon's turn, from the history.";
    await sendFromComposer(page, words);
    const sent = await replyToMessage(seeded.key, seeded.daemon.id, words);
    const reply = historyItem(page, sent);
    await expect(reply, "the reply is not drawn in the panel's history").toBeVisible();
    await expect(
      historyPanel(page)
        .locator(`[data-history-entry="thread:${seeded.daemon.id}"]`)
        .locator(`[data-history-item="${sent}"]`),
      "the reply is not drawn under the daemon's turn in the history"
    ).toHaveCount(1);
    await expect
      .poll(() => focusInside(reply), { message: "the focus is not on the reply in the history" })
      .toBe(true);
    await expect
      .poll(() => onScreen(reply), { message: "the reply in the history is off screen" })
      .toBe(true);
    await expect(
      nodeRows(page).filter({ hasText: words }),
      "the outline draws a row of the reply to the daemon's turn"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): Details opens its history, and the reply sent from it is read back from the server
// If this test fails because it is brittle, delete it.
test("what the reader sends from the box as a reply to an agent's comment in the panel's history is drawn in the conversation under it", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(
      nodeRow(page, seeded.agent.id),
      "the outline draws the agent's comment before a person wrote in its thread"
    ).toHaveCount(0);
    await openDetails(page);
    const turn = historyItem(page, seeded.agent.id);
    await expect(turn, "the panel's history draws no agent's comment").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.agent.id}"]`).click();
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply to the agent's comment, from the history.";
    await sendFromComposer(page, words);
    const reply = (await commentWithBody(seeded.key, undefined, words)).id;
    await expect
      .poll(() => parentOfRow(page, reply), {
        message: "the reply is not drawn in the conversation under the agent's comment",
      })
      .toBe(seeded.agent.id);
    await expect
      .poll(() => focusedNodeId(page), { message: "the focus is not on the reply's row" })
      .toBe(reply);
    await expect
      .poll(() => clearOfBox(nodeRow(page, reply)), { message: "the reply's row is off screen" })
      .toBe(true);
  });
});

async function watchLandingFocus(page: Page): Promise<() => Promise<string[]>> {
  const moves = await page.evaluateHandle(() => {
    const seen: string[] = [];
    document.addEventListener("focusin", (event) => {
      seen.push(event.target instanceof Element ? event.target.tagName : "null");
    });
    return seen;
  });
  return () => moves.evaluate((seen) => [...seen]);
}

async function seedSendLanding(): Promise<{ key: string; parent: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "The parent the reader moves to" });
  const issue = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "A comment that lands after a live update",
  });
  await createComment(issue.key, { body: "A comment bob wrote first." }, { login: "bob" });
  return { key: issue.key, parent: parent.key };
}

test("a comment from the line at the foot that lands after a live update took away the control the reader moved to leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSendLanding, async (page, seeded) => {
    await page.clock.install();
    await page.setViewportSize({ height: 900, width: 1440 });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await openDetails(page);
    const words = "A comment sent from the line at the foot.";
    const field = composerField(page);
    await field.fill(words);
    await expect(field, "the line at the foot took no caret").toBeFocused();
    const { held } = await holdFirstRequest(
      page,
      new RegExp(`/api/v1/issues/${seeded.key}/comments(?:\\?|$)`),
      { method: "POST" }
    );
    await field.press("Enter");
    const send = await held;
    await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const moves = await watchLandingFocus(page);
    await nextFrames(page);
    expect(await moves(), "the focus left the page's body before the comment landed").toEqual([]);
    await send.continue();
    const comment = await commentWithBody(seeded.key, undefined, words);
    await expect(
      nodeRow(page, comment.id),
      "the comment landed and the outline draws no row of it"
    ).toHaveCount(1);
    await spendPageClock(
      page,
      12_000,
      async () => (await moves()).length,
      0,
      "the comment took focus"
    );
    await expectStillOnBody(page, offsets, before, "the comment from the line at the foot landed");
  });
});

test("a reply to a turn of the history that lands after a live update took away the control the reader moved to leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      const issue = await seedSendLanding();
      const daemon = await createMessage(
        issue.key,
        { body: "The planner's session was replaced; its claim moves to the new one." },
        daemonOf("CORE")
      );
      return { ...issue, daemon: daemon.id };
    },
    async (page, seeded) => {
      await page.clock.install();
      await page.setViewportSize({ height: 900, width: 1440 });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await openDetails(page);
      const turn = historyItem(page, seeded.daemon);
      await expect(turn, "the panel's history draws no turn of the daemon's thread").toHaveCount(1);
      await turn.locator(`[data-history-reply="${seeded.daemon}"]`).click();
      await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
      const words = "A reply to the daemon's turn, from the history.";
      const field = composerField(page);
      await field.fill(words);
      await expect(field, "the line at the foot took no caret").toBeFocused();
      const { held } = await holdFirstRequest(
        page,
        new RegExp(`/api/v1/issues/${seeded.key}/messages(?:\\?|$)`),
        { method: "POST" }
      );
      await field.press("Enter");
      const send = await held;
      await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
      const parentChange = (await getIssueEvents(seeded.key, { order: "desc" })).find(
        (event) => event.type === "issue.updated"
      );
      if (parentChange === undefined)
        throw new Error(`${seeded.key} recorded no issue.updated for the parent change`);
      await expect(
        marginSlot(page).locator(`[data-history-entry="event:${parentChange.id}"]`),
        "the parent change has not landed in Details' separately read history"
      ).toHaveCount(1);
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      const moves = await watchLandingFocus(page);
      await nextFrames(page);
      expect(await moves(), "the focus left the page's body before the reply landed").toEqual([]);
      await send.continue();
      const sent = await replyToMessage(seeded.key, seeded.daemon, words);
      await expect(
        historyItem(page, sent),
        "the reply landed and the panel's history draws no turn of it"
      ).toHaveCount(1);
      await spendPageClock(
        page,
        12_000,
        async () => (await moves()).length,
        0,
        "the reply took focus"
      );
      await expectStillOnBody(page, offsets, before, "the reply to the history's turn landed");
    }
  );
});

async function seedViewSendLanding(): Promise<{ ask: string; key: string; parent: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "The parent the reader moves to" });
  const issue = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "A question replied to under the Decisions view",
  });
  const ask = await createAsk(
    issue.key,
    { question: "Which transport do the services speak?" },
    { actor: { id: "e2e-view-asker", kind: "session" }, as: "agent" }
  );
  return { ask: ask.id, key: issue.key, parent: parent.key };
}

const VIEW_SEND_WORDS = "A reply sent under the Decisions view.";

async function sendUnderView(page: Page, seeded: { ask: string; key: string }) {
  await page.setViewportSize({ height: 900, width: 1440 });
  await gotoIssue(page, `/issues/${seeded.key}/decisions`);
  await expect(
    nodeRow(page, seeded.ask),
    "the Decisions view draws no row of the open question"
  ).toHaveCount(1);
  await openDetails(page);
  const row = await focusRow(page, seeded.ask);
  await rowAct(row, "reply").click();
  await expect(composerTarget(page), "Reply under the view draws no target line").toBeVisible();
  const field = composerField(page);
  await expect(field, "Reply under the view put no caret in the line").toBeFocused();
  await field.fill(VIEW_SEND_WORDS);
  const { held } = await holdFirstRequest(
    page,
    new RegExp(`/api/v1/issues/${seeded.key}/comments(?:\\?|$)`),
    { method: "POST" }
  );
  await field.press("Enter");
  return held;
}

test("under a view a reply that lands after a live update took away the control the reader moved to leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedViewSendLanding, async (page, seeded) => {
    await page.clock.install();
    const send = await sendUnderView(page, seeded);
    await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const moves = await watchLandingFocus(page);
    await nextFrames(page);
    expect(await moves(), "the focus left the page's body before the reply landed").toEqual([]);
    await send.continue();
    await commentWithBody(seeded.key, undefined, VIEW_SEND_WORDS);
    await expect(
      composer(page),
      "the reply landed and the box under the view is still drawn"
    ).toBeHidden();
    await spendPageClock(
      page,
      3_000,
      async () => (await moves()).length,
      0,
      "the reply took focus"
    );
    await expectStillOnBody(page, offsets, before, "the reply sent under the view landed");
  });
});

test("under a view a reply that lands after the reader moved the focus elsewhere leaves the focus where the reader put it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedViewSendLanding, async (page, seeded) => {
    await page.clock.install();
    const send = await sendUnderView(page, seeded);
    const parentLink = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
      exact: true,
      name: seeded.parent,
    });
    await expect(parentLink, "Details draws no link to the parent").toHaveCount(1);
    await parentLink.evaluate((link) => (link as HTMLElement).focus({ preventScroll: true }));
    await expect(parentLink, "the parent's link in Details took no focus").toBeFocused();
    const moves = await watchLandingFocus(page);
    await nextFrames(page);
    expect(await moves(), "the focus moved off the parent's link before the reply landed").toEqual(
      []
    );
    await send.continue();
    await commentWithBody(seeded.key, undefined, VIEW_SEND_WORDS);
    await expect(
      composer(page),
      "the reply landed and the box under the view is still drawn"
    ).toBeHidden();
    await spendPageClock(
      page,
      3_000,
      async () => (await moves()).length,
      0,
      "the reply moved focus"
    );
    await nextFrames(page);
    await expect(
      parentLink,
      "the reply landed and took the focus from the parent's link the reader had moved to"
    ).toBeFocused();
  });
});

const GRAPH = "Graph";

// If this test fails because it is brittle, delete it.
test.skip("what the reader sends from the box as a reply written in Graph is drawn in Graph, in view and focused @owed", {
  annotation: {
    description: "Owed on INFRA-1196: on main the issue page's presets bar draws no display menu.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await pickPreset(page, GRAPH);
    await expectActivePreset(page, GRAPH);
    const head = await focusRow(page, seeded.head);
    await rowAct(head, "reply").click();
    await expect(composerTarget(page), "Graph's Reply draws no target line").toBeVisible();
    const words = "A reply written in Graph.";
    await sendFromComposer(page, words);
    const reply = (await commentWithBody(seeded.key, undefined, words)).id;
    await expectActivePreset(page, GRAPH);
    const row = nodeRow(page, reply).first();
    await expect(row, "the reply written in Graph is not drawn there").toBeVisible();
    await expect
      .poll(() => focusedNodeId(page), { message: "the focus is not on the reply in Graph" })
      .toBe(reply);
    await expect
      .poll(() => clearOfBox(row), { message: "the reply in Graph is off screen" })
      .toBe(true);
  });
});

// SLOW(>=2s): two cold loads, at 1440 px and at 390 px, each with a reply opened and left again
// If this test fails because it is brittle, delete it.
test("the box at the foot is one line at rest, and says where a reply goes @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await serveNextBuild(page);
    for (const size of [DESKTOP, PHONE]) {
      const at = `${size.width}x${size.height}`;
      const phone = size.width <= PHONE_FORM_MAX;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expect(composerField(page), `the box is not drawn at ${at}`).toBeVisible();
      await expect.poll(async () => (await focusedNodeId(page)) !== null).toBe(true);
      const box = await formBox(page, `at ${at}`);
      console.log(`the box at rest at ${at}: ${box.width.toFixed(0)} x ${box.height.toFixed(0)}`);
      expect(
        box.height,
        `the empty box at rest is ${box.height.toFixed(0)} px tall at ${at}, where the picture draws one line, 38 px`
      ).toBeLessThanOrEqual(40);
      await expect(composerField(page)).toHaveAttribute(
        "placeholder",
        phone ? CONTROL_LABELS.issue_placeholder_phone : CONTROL_LABELS.issue_placeholder
      );
      const foot = await composer(page).boundingBox();
      expect(
        Math.round((foot?.y ?? 0) + (foot?.height ?? 0)),
        `the box does not stand at the foot of the screen at ${at}`
      ).toBe(size.height);
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page), `the update banner does not show at ${at}`).toBeVisible();
      const wrapper = await composer(page).locator("..").boundingBox();
      const reach = size.height - (wrapper?.y ?? size.height);
      await expect
        .poll(
          async () =>
            Number.parseFloat(
              await updateBanner(page).evaluate((banner) =>
                getComputedStyle(banner).getPropertyValue("--foot-layer-inset")
              )
            ),
          { message: `the box does not publish its reach of ${reach.toFixed(1)} px at ${at}` }
        )
        .toBeCloseTo(reach, 0);
      const bannerText = updateBanner(page).locator("p");
      expect(
        await bannerText.evaluate((text) =>
          getComputedStyle(text).getPropertyValue("--foot-layer-inset")
        ),
        "the inset must not reach descendants of the float"
      ).toBe("0px");

      await focusRow(page, seeded.head);
      await page.keyboard.press("r");
      await expect(composerField(page)).toBeFocused();
      await expect(
        composerField(page),
        `while replying, the box still says its words go on the issue at ${at}`
      ).toHaveAttribute(
        "placeholder",
        phone ? CONTROL_LABELS.reply_placeholder_phone : CONTROL_LABELS.reply_placeholder
      );
      await page.keyboard.press("Escape");
      await nextFrames(page);

      await focusRow(page, seeded.openAsk);
      await page.keyboard.press("a");
      await nextFrames(page);
      await expect(
        composerTarget(page),
        `a on the open question draws a target line in the box at ${at}`
      ).toHaveCount(0);
      for (const option of ["Left", "Right"]) {
        await expect(
          composer(page).getByRole("button", { exact: true, name: option }),
          `a on the open question draws an option in the box at ${at}`
        ).toHaveCount(0);
      }
      await expect(
        composer(page).getByRole("textbox", { exact: true, name: CONTROL_LABELS.answer }),
        `a on the open question draws an answer field in the box at ${at}`
      ).toHaveCount(0);
      await expect(
        composerField(page),
        `a on the open question put the caret in the box at ${at}`
      ).not.toBeFocused();
      await expect
        .poll(() => focusedNodeId(page), {
          message: `a on the open question took the focus off its row at ${at}`,
        })
        .toBe(seeded.openAsk);
      await expect(
        composerField(page),
        `a on the open question changed what the box at rest says at ${at}`
      ).toHaveAttribute(
        "placeholder",
        phone ? CONTROL_LABELS.issue_placeholder_phone : CONTROL_LABELS.issue_placeholder
      );
    }
  });
});

// SLOW(>=2s): an outline of forty-one rows loaded at four widths, each read from rest to two
// If this test fails because it is brittle, delete it.
test("the box stays at the foot, grows as it is typed and writes both kinds @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedFortyComments, async (page, seeded) => {
    const last = seeded.comments.at(-1) ?? "";
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      const phone = size.width <= PHONE_FORM_MAX;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expect(composerField(page), `the box is not drawn ${at}`).toBeVisible();
      await expect(nodeRow(page, last), `the outline does not draw its last row ${at}`).toHaveCount(
        1
      );
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the page opens with the focus on no row ${at}`,
        })
        .not.toBeNull();

      await expectFormAtFoot(page, `${at}, at load`);
      if (phone) await expectFormInset(page, at);
      else await expectFormOnOutline(page, at);

      const field = composerField(page);
      const rest = await field.boundingBox();
      expect(
        Math.abs((rest?.height ?? 0) - LINE_AT_REST),
        `the empty line is ${rest?.height.toFixed(1)} px tall ${at}`
      ).toBeLessThanOrEqual(0.5);
      await expect(field).toHaveAttribute(
        "placeholder",
        phone ? CONTROL_LABELS.issue_placeholder_phone : CONTROL_LABELS.issue_placeholder
      );
      if (phone) {
        expect(
          rest?.width ?? 0,
          `the field at rest is ${rest?.width.toFixed(0)} px wide ${at}`
        ).toBeGreaterThanOrEqual(240);
        for (const words of [
          CONTROL_LABELS.issue_placeholder_phone,
          CONTROL_LABELS.reply_placeholder_phone,
          CONTROL_LABELS.statement_placeholder_phone,
          CONTROL_LABELS.edit_placeholder_phone,
        ]) {
          const measured = await wordsInField(field, words);
          expect(
            measured.width,
            `"${words}" is ${measured.width.toFixed(1)} px in the field's font, and the field at rest draws ${measured.room.toFixed(1)} px ${at}`
          ).toBeLessThanOrEqual(measured.room);
        }
      }

      for (const kind of ["comment", "ask"] as const) {
        if (phone) {
          await expect(composerKind(page, kind), `a kind is drawn at rest ${at}`).toBeHidden();
        } else {
          await expect(composerKind(page, kind), `a kind is not drawn ${at}`).toBeVisible();
        }
      }
      await expect(composerKind(page, "comment")).toHaveAttribute("aria-pressed", "true");
      await expect(composerKind(page, "ask")).toHaveAttribute("aria-pressed", "false");

      const end = (await drawnRows(page)).at(-1)?.id ?? null;
      await page.keyboard.press("End");
      await expect
        .poll(() => focusedNodeId(page), { message: `End does not focus the last row ${at}` })
        .toBe(end);
      await expectFormAtFoot(page, `${at}, after End`);
      await expect
        .poll(() => clearOfBox(nodeRow(page, end ?? "")), {
          message: `the focused last row does not end above the box ${at}`,
        })
        .toBe(true);

      for (let pressed = 0; pressed < 30; pressed += 1) {
        const inBox = await composer(page).evaluate((section) =>
          section.contains(document.activeElement)
        );
        if (inBox) break;
        await page.keyboard.press("Tab");
      }
      await expect(
        field,
        `Tab from the focused row does not reach the line first ${at}`
      ).toBeFocused();
      for (const kind of ["comment", "ask"] as const) {
        await expect(
          composerKind(page, kind),
          `a kind is not drawn while the box has the focus ${at}`
        ).toBeVisible();
      }
      const send = composer(page).getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.send,
      });
      for (const [next, name] of [
        [composerKind(page, "comment"), "Comment"],
        [composerKind(page, "ask"), "Question"],
        [send, "Send"],
      ] as const satisfies readonly (readonly [Locator, string])[]) {
        await page.keyboard.press("Tab");
        await expect(next, `Tab does not go on to ${name} ${at}`).toBeFocused();
      }
      await expectControlsLeast(page, `${at}, writing on the issue`);
      if (!phone) await expectRefusalControlsLeast(page, seeded.key, size, at);

      await field.focus();
      for (let line = 1; line <= 10; line += 1) {
        if (line > 1) await page.keyboard.press("Shift+Enter");
        await page.keyboard.type(`Line ${line} of ten.`);
      }
      const grown = await field.evaluate((element) => ({
        client: element.clientHeight,
        height: element.getBoundingClientRect().height,
        scroll: element.scrollHeight,
      }));
      expect(
        Math.abs(grown.height - LINE_AT_MOST),
        `the line of ten lines is ${grown.height.toFixed(1)} px tall ${at}`
      ).toBeLessThanOrEqual(1);
      expect(
        grown.scroll,
        `the line of ten lines does not scroll inside itself ${at}`
      ).toBeGreaterThan(grown.client);
      await field.fill("");

      if (phone) {
        await page.keyboard.type(
          "A draft that wraps over three lines or more while the box holds the focus, and over " +
            "more of them once the reader goes back to the outline and the field shares its " +
            "line with Send."
        );
        const fitted = await field.evaluate((element) => ({
          height: element.getBoundingClientRect().height,
          width: element.clientWidth,
        }));
        await focusRow(page, last);
        await expect
          .poll(() => field.evaluate((element) => element.scrollHeight - element.clientHeight), {
            message: `a draft fitted while the box held the focus scrolls inside the field after blur ${at}`,
          })
          .toBeLessThanOrEqual(1);
        const blurred = await field.evaluate((element) => ({
          height: element.getBoundingClientRect().height,
          width: element.clientWidth,
        }));
        expect(
          blurred.width,
          `the field is no narrower once the box has lost the focus ${at}`
        ).toBeLessThan(fitted.width);
        expect(
          blurred.height,
          `the draft is ${fitted.height.toFixed(1)} px tall with the focus and ${blurred.height.toFixed(1)} px after blur ${at}, so it takes no more lines after blur`
        ).toBeGreaterThan(fitted.height + 1);
        expect(
          blurred.height,
          `the draft after blur is ${blurred.height.toFixed(1)} px tall ${at}, past what the field holds unscrolled`
        ).toBeLessThan(LINE_AT_MOST);
        const draft = await field.inputValue();
        await composer(page)
          .getByRole("button", { exact: true, name: CONTROL_LABELS.send })
          .click();
        await oneRowHolding(page, draft, `the draft sent with one press of Send ${at}`);
      }

      const commentWords = `A comment from the box ${at}.`;
      await field.fill(commentWords);
      await field.press("Enter");
      const comment = await oneRowHolding(page, commentWords, `the comment sent ${at}`);
      const questionWords = `A question from the box ${at}?`;
      await field.click();
      await composerKind(page, "ask").click();
      await expect(composerKind(page, "ask")).toHaveAttribute("aria-pressed", "true");
      await field.fill(questionWords);
      await field.press("Enter");
      const question = await oneRowHolding(page, questionWords, `the question sent ${at}`);
      const rows = await drawnRows(page);
      expect(
        [rowOf(rows, comment), rowOf(rows, question)].map((row) => [row?.type, row?.author]),
        `the comment and the question sent ${at} are not the reader's comment and question`
      ).toEqual([
        ["comment", READER],
        ["ask", READER],
      ]);

      await focusRow(page, last);
      await page.keyboard.press("r");
      await expect(field, `r put no caret in the box ${at}`).toBeFocused();
      await expect(
        composer(page).locator("[data-composer-kind]"),
        `a reply draws a kind ${at}`
      ).toHaveCount(0);
      await expectControlsLeast(page, `${at}, replying`);
      await page.keyboard.press("Escape");
      await nextFrames(page);

      await focusRow(page, seeded.question);
      await page.keyboard.press("a");
      await nextFrames(page);
      await expect(
        composerTarget(page),
        `a on the open question draws a target line in the box ${at}`
      ).toHaveCount(0);
      await expectControlsLeast(page, `${at}, after a on the open question`);
    }

    await page.setViewportSize({ height: 900, width: PHONE_FORM_MAX });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    await expectFormInset(page, "at 760x900");
    await expect(composerKind(page, "comment"), "a kind is drawn at rest at 760x900").toBeHidden();
    await expect(composerKind(page, "ask"), "a kind is drawn at rest at 760x900").toBeHidden();
    await page.setViewportSize({ height: 900, width: PHONE_FORM_MAX + 1 });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    await expectFormOnOutline(page, "at 761x900");
    await expect(composerKind(page, "comment"), "a kind is not drawn at 761x900").toBeVisible();
    await expect(composerKind(page, "ask"), "a kind is not drawn at 761x900").toBeVisible();
  });
});

// If this test fails because it is brittle, delete it.
test("ending a reply at the outline's end restores the box's resting reach", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedFortyComments, async (page, seeded) => {
    const at = `at ${DESKTOP.width}x${DESKTOP.height}`;
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page), `the box is not drawn ${at}`).toBeVisible();
    const last = (await drawnRows(page)).at(-1)?.id ?? "";
    await focusRow(page, last);
    await page.keyboard.press("r");
    await expect(
      composerTarget(page),
      `r on the last row draws no target line ${at}`
    ).toBeVisible();

    const toTheEnd = async () => {
      await page.mouse.move(DESKTOP.width / 2, DESKTOP.height / 2);
      await page.mouse.wheel(0, 100_000);
      await expect
        .poll(() =>
          page.evaluate(
            () => document.documentElement.scrollHeight - window.innerHeight - window.scrollY
          )
        )
        .toBeLessThanOrEqual(1);
    };
    await toTheEnd();
    await composer(page).getByRole("button", { name: CONTROL_LABELS.write_on_issue }).click();
    await expect(composerTarget(page), `the reply did not end ${at}`).toHaveCount(0);

    const reach = () =>
      composer(page).evaluate((section) => ({
        height: Math.round(section.getBoundingClientRect().height),
        published: Math.round(
          Number.parseFloat(
            document.documentElement.style.getPropertyValue("--issue-composer-height")
          )
        ),
      }));
    await expect
      .poll(
        async () => {
          const { height, published } = await reach();
          return height < 60 && published === height;
        },
        { message: `the box did not return to one line and publish that height ${at}` }
      )
      .toBe(true);
  });
});

async function seedOneComment(): Promise<{ readonly comment: string; readonly key: string }> {
  await createProject({ key: "HELD", name: "A held key" });
  const issue = await createIssue({ force: true, project: "HELD", title: "One comment to answer" });
  const comment = await createComment(issue.key, { body: "Which mirror is first?" });
  return { comment: comment.id, key: issue.key };
}

// SLOW(>=2s): a reset database, a seeded issue and a cold load of its page.
test("Enter held on Write on the issue instead sends nothing from the box it moves to, and a fresh Enter sends once @webkit @firefox", async ({
  browser,
}) => {
  await phase(browser, seedOneComment, async (page, seeded) => {
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await rowAct(await focusRow(page, seeded.comment), "reply").click();
    await expect(composerTarget(page)).toBeVisible();
    const field = composerField(page);
    await field.fill("Mirror one");
    await composer(page).getByRole("button", { name: CONTROL_LABELS.write_on_issue }).focus();

    await page.keyboard.down("Enter");
    await expect(field).toBeFocused();
    await page.keyboard.down("Enter");
    await page.keyboard.down("Enter");
    await page.keyboard.up("Enter");
    await page.keyboard.type(" is first.");
    await page.keyboard.press("Enter");

    await commentWithBody(seeded.key, undefined, "Mirror one is first.");
    const bodies = (await listComments(seeded.key)).map(({ body }) => body).sort();
    expect(bodies).toEqual(["Mirror one is first.", "Which mirror is first?"]);
  });
});

const THREADS = "Threads";

// SLOW(>=2s): a reset database and a seeded history, then at 1440 px and at 390 px a cold load
// If this test fails because it is brittle, delete it.
test("the box at the foot is never drawn in Threads, and Conversation draws it at rest after Threads @phone", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await pickPreset(page, THREADS);
      await expectActivePreset(page, THREADS);
      await expect(composer(page), `the box at the foot is drawn in Threads ${at}`).toHaveCount(0);
      await pickPreset(page, PRESET_NAMES.conversation);
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expect(
        composerField(page),
        `Conversation draws no box after Threads ${at}`
      ).toBeVisible();
    }
  });
});

// SLOW(>=2s): at two window sizes, the page loads, opens Threads and Details, and opens
// If this test fails because it is brittle, delete it.
test("the box at the foot is never drawn in Threads, and under Threads Details draws no Reply or Edit, so nothing sets a target @phone", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await focusRow(page, seeded.own.id);
      await expect
        .poll(() => focusedNodeId(page), {
          message: `the reader's own comment did not take the focus ${at}`,
        })
        .toBe(seeded.own.id);
      if (size === PHONE) {
        await page.keyboard.press("t");
        await page.keyboard.press("t");
      } else {
        await pickPreset(page, THREADS);
      }
      await expectActivePreset(page, THREADS);
      await expect(composer(page), `the box at the foot is drawn in Threads ${at}`).toHaveCount(0);
      await openDetails(page);
      await expect(
        focusedNodeFacts(page),
        `Details draws no facts in Threads, so the row proves nothing ${at}`
      ).toBeVisible();
      await expect(
        focusedNodeFacts(page),
        `Details' facts in Threads are not the reader's own comment's, so the row proves nothing ${at}`
      ).toHaveAttribute("data-focused-node", seeded.own.id);
      await expect(
        focusedNodeFacts(page).getByRole("button", { exact: true, name: CONTROL_LABELS.edit }),
        `Details' facts of the reader's own comment draw Edit in Threads ${at}`
      ).toHaveCount(0);
      await expect(
        panelEntry(page, seeded.daemon.words),
        `Details' history draws no turn of the daemon's in Threads, so the row proves nothing ${at}`
      ).toBeVisible();
      await expect(
        panelEntry(page, seeded.daemon.words).getByRole("button", {
          exact: true,
          name: CONTROL_LABELS.reply,
        }),
        `a turn of Details' history draws Reply in Threads ${at}`
      ).toHaveCount(0);
      await closeDetails(page);
      await pickPreset(page, PRESET_NAMES.conversation);
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expect(
        composerField(page),
        `Conversation draws no box after Threads ${at}`
      ).toBeVisible();
      await expect(
        composerTarget(page),
        `Conversation after Threads draws a target line in the box ${at}`
      ).toHaveCount(0);
    }
  });
});

async function seedReadMarks() {
  const forty = await seedFortyComments();
  return {
    forty,
    short: await seedUnreadIssue("One comment, shorter than the screen"),
    spec: await seedUnreadIssue(
      "A spec read whole at its view",
      ":::requirement{#r-one}\nThe spec of this issue is read whole at its view.\n:::\n"
    ),
  };
}

async function spendTwoDwells(page: Page, traffic: ApiRequests): Promise<void> {
  const ended = () => traffic.quietFor(0);
  await expect
    .poll(ended, { intervals: [20], message: "a request of the page never ended" })
    .toBe(true);
  for (const half of ["first", "second"] as const) {
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const probe = new IntersectionObserver(() => {
        probe.disconnect();
        resolve();
      });
      probe.observe(document.documentElement);
      return promise;
    });
    if (half === "first") await page.clock.runFor(DWELL_MS);
    else await spendPageClock(page, DWELL_MS, ended, true, "a request the span sent never ended");
  }
}

// SLOW(>=2s): forty comments seeded and three issues opened, each mark read from the server.
// If this test fails because it is brittle, delete it.
test("the end of the outline on screen for a second marks the issue read", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedReadMarks, async (page, seeded) => {
    await page.clock.install();
    const traffic = watchApiRequests(page);
    const stateWrites = (key: string) => watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
    const fortyWrites = stateWrites(seeded.forty.key);
    const shortWrites = stateWrites(seeded.short);
    const specWrites = stateWrites(seeded.spec);
    const newest = async (key: string) =>
      (await getIssueEvents(key, { limit: 1, order: "desc" }))[0]?.seq ?? 0;
    const mark = async (key: string) => (await getMyState())[key]?.last_read_seq ?? 0;

    const { key } = seeded.forty;
    const last = seeded.forty.comments.at(-1) ?? "";
    const head = await newest(key);
    expect(await mark(key), "the seed left the issue read for the reader").toBeLessThan(head);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    await expect(nodeRow(page, last), "the outline does not draw its last row").toHaveCount(1);
    await expect(outlineEnd(page), "the outline draws no read mark").toHaveCount(1);
    expect(
      await onScreen(outlineEnd(page)),
      "the outline's end is on screen at load, so its absence proves nothing"
    ).toBe(false);
    await spendTwoDwells(page, traffic);
    expect(fortyWrites, "the end of the outline off screen wrote the read mark").toEqual([]);
    expect(await mark(key), "the end of the outline off screen marked the issue read").toBeLessThan(
      head
    );

    await scrollEndUnderBox(page, last);
    const under = await endPlace(page, last);
    expect(
      under !== null && under.lastBottom > under.boxTop && under.lastBottom < under.viewport,
      `the outline's last row does not end under the box: ${JSON.stringify(under)}`
    ).toBe(true);
    await spendTwoDwells(page, traffic);
    expect(fortyWrites, "the end of the outline under the box wrote the read mark").toEqual([]);
    expect(
      await mark(key),
      "the end of the outline under the box marked the issue read"
    ).toBeLessThan(head);

    await page.keyboard.press("End");
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(key);
        },
        { message: "the end of the outline on screen did not mark the issue read", timeout: 3_000 }
      )
      .toBe(head);
    await spendTwoDwells(page, traffic);
    expect(
      fortyWrites.map((write) => write.input),
      "the end of the outline on screen did not write the mark once"
    ).toEqual([expect.objectContaining({ last_read_seq: head })]);

    const short = seeded.short;
    const shortHead = await newest(short);
    expect(await mark(short), "the seed left the short issue read for the reader").toBeLessThan(
      shortHead
    );
    await gotoIssue(page, `/issues/${short}/conversation`);
    await expectIssuePageDrawn(page);
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(short);
        },
        {
          message: "the end of an outline shorter than the screen did not mark the issue read",
          timeout: 3_000,
        }
      )
      .toBe(shortHead);
    expect(
      await page.evaluate(() => window.scrollY),
      "the page scrolled to mark an outline shorter than the screen read"
    ).toBe(0);
    await spendTwoDwells(page, traffic);
    expect(shortWrites, "the short outline's end did not write the mark once").toHaveLength(1);

    const spec = seeded.spec;
    const specHead = await newest(spec);
    const before = await mark(spec);
    expect(before, "the seed left the spec's issue read for the reader").toBeLessThan(specHead);
    await gotoIssue(page, `/issues/${spec}/spec`);
    await expectActivePreset(page, PRESET_NAMES.spec);
    await page.evaluate(() =>
      window.scrollTo({ behavior: "instant", top: document.documentElement.scrollHeight })
    );
    expect(
      await page.evaluate(
        () => window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1
      ),
      "the Spec view is not whole on screen"
    ).toBe(true);
    await spendTwoDwells(page, traffic);
    expect(specWrites, "the Spec view wrote the read mark").toEqual([]);
    expect(await mark(spec), "the Spec view marked the issue read").toBe(before);
  });
});

test.skip("the end of the outline on screen for a second marks the issue read, and not where a control that shows more rows ends it @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main an outline of more than 50 top-level rows ends in no control that shows more rows.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedPastFifty, async (page, seeded) => {
    await page.clock.install();
    const traffic = watchApiRequests(page);
    const { key } = seeded;
    const writes = watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
    const head = (await getIssueEvents(key, { limit: 1, order: "desc" }))[0]?.seq ?? 0;
    const mark = async () => (await getMyState())[key]?.last_read_seq ?? 0;
    expect(await mark(), "the seed left the issue read for the reader").toBeLessThan(head);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(composerField(page)).toBeVisible();
    const more = branchMoreRows(page);
    await expect(
      more,
      "an outline of more than 50 top-level rows ends in no control that shows more rows"
    ).toHaveCount(1);
    await page.keyboard.press("End");
    await expect
      .poll(() => onScreen(more), {
        message: "the control that shows more rows is not on screen after End",
      })
      .toBe(true);
    await expect(
      outlineEnd(page),
      "the outline draws its read mark while a control that shows more rows ends it"
    ).toHaveCount(0);
    await spendTwoDwells(page, traffic);
    expect(
      writes,
      "an outline that a control that shows more rows ends wrote the read mark"
    ).toEqual([]);
    expect(
      await mark(),
      "an outline that a control that shows more rows ends marked the issue read"
    ).toBeLessThan(head);
  });
});

interface StatementCase {
  readonly block: string;
  readonly drawsNone: readonly string[];
  readonly quote: string;
  readonly what: string;
  readonly words: string;
}

function statementCases(seeded: StatementsSeed): {
  readonly cites: StatementCase;
  readonly two: StatementCase;
} {
  return {
    cites: {
      block: STATEMENT_BLOCKS.cites,
      drawsNone: [STATEMENT_WORDS.citesLead, seeded.cited, CITED_TITLE],
      quote: citesWords(seeded.cited),
      what: "the statement that cites an issue",
      words: "A comment on the statement that cites an issue.",
    },
    two: {
      block: STATEMENT_BLOCKS.two,
      drawsNone: [STATEMENT_WORDS.first, STATEMENT_WORDS.second],
      quote: `${STATEMENT_WORDS.first} ${STATEMENT_WORDS.second}`,
      what: "the statement of two paragraphs",
      words: "A comment on the statement of two paragraphs.",
    },
  };
}

async function focusSpecStatement(page: Page, id: string): Promise<void> {
  const row = nodeRow(page, id).first();
  await row.focus();
  await expect(row, `the Spec view's row of ${id} does not hold the focus`).toBeFocused();
}

async function commentOnStatement(
  page: Page,
  seeded: StatementsSeed,
  one: StatementCase,
  blocks: readonly ArtifactBlock[],
  focus: (page: Page, id: string) => Promise<unknown>
): Promise<void> {
  const statement = blockNode(seeded.specSlug, one.block);
  await expect(nodeRow(page, statement), `${one.what} draws no row`).toHaveCount(1);
  await focus(page, statement);
  await page.keyboard.press("r");
  await expect(composerField(page), `r on ${one.what} put no caret in the box`).toBeFocused();
  const target = composerTarget(page);
  await expect(target, `r on ${one.what} draws no target line`).toBeVisible();
  await expect(
    target,
    `the target line of ${one.what} does not say the box is replying`
  ).toContainText(CONTROL_LABELS.replying_to);
  await expect(target, `the target line does not name ${one.what} a statement`).toContainText(
    NODE_TYPE_NAMES.requirement
  );
  for (const words of one.drawsNone) {
    await expect(
      target,
      `the target line of ${one.what} draws "${words}", words of the statement`
    ).not.toContainText(words);
  }
  await expect(target, `the target line of ${one.what} draws an address`).not.toContainText(
    "dispatch://"
  );
  await expect(
    composerField(page),
    `the box's placeholder on ${one.what} is not the statement's own`
  ).toHaveAttribute("placeholder", CONTROL_LABELS.statement_placeholder);
  const writes = watchWrites(page, "POST", `/api/v1/issues/${seeded.key}/comments`);
  const read = page.waitForResponse(
    async (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === `/api/v1/issues/${seeded.key}/comments` &&
      (await response.text().catch(() => "")).includes(one.words)
  );
  await page.keyboard.type(one.words);
  await page.keyboard.press("Enter");

  await expect
    .poll(() => writes.map((write) => write.input), {
      message: `the box did not anchor the comment on ${one.what} by the statement's whole words and no occurrence`,
    })
    .toContainEqual(
      expect.objectContaining({
        anchor: { artifact: seeded.specSlug, quote: one.quote },
        body: one.words,
      })
    );
  const comment = await commentWithBody(seeded.key, undefined, one.words);
  expect(
    comment.anchor?.artifact_id,
    `the comment on ${one.what} is not anchored in the spec`
  ).toBe(seeded.specArtifactId);
  expect(
    comment.anchor?.quote,
    `the comment on ${one.what} is not anchored by the statement's whole words`
  ).toBe(one.quote);
  const range = blocks.find((block) => block.id === one.block);
  const anchored = blocks.find((block) => block.id === comment.anchor?.block_id);
  expect(
    range !== undefined &&
      anchored !== undefined &&
      anchored.from >= range.from &&
      anchored.to <= range.to,
    `the comment on ${one.what} is anchored to block ${comment.anchor?.block_id}, not inside ${one.block}`
  ).toBe(true);

  await expect
    .poll(() => focusedNodeId(page), {
      message: `the focus is not back on ${one.what}'s row once its comment landed`,
    })
    .toBe(statement);
  await read;
  await nextFrames(page);
  expect(
    await parentOfRow(page, comment.id),
    `the comment on ${one.what} is drawn in a row under it`
  ).not.toBe(statement);
}

// SLOW(>=2s): Seeds an issue with a comment whose writer fills the target line, and ends a reply to it by touch
test("a touch just under the close button of a reply ends the reply, and sends nothing", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A reply ended by touch" });
  const comment = await createComment(
    issue.key,
    { body: "A comment by an agent with a long title." },
    {
      actor: {
        id: "e2e-long-title",
        kind: "session",
        origin: { session_title: "An agent whose title fills the line ".repeat(6).trim() },
      },
      as: "agent",
    }
  );
  await createComment(issue.key, { body: "A reply.", reply_to: comment.id }, { login: "bob" });
  const alice = await asUser(browser, READER, {
    hasTouch: true,
    viewport: { height: 900, width: 900 },
  });
  await withIssuePage(alice, READER);
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    const writes = watchWrites(page, "POST", `/api/v1/issues/${issue.key}/comments`);
    await focusRow(page, comment.id);
    await page.keyboard.press("r");
    await expect(composerTarget(page)).toBeVisible();
    const words = "Words that are not finished yet.";
    await composerField(page).fill(words);

    const close = composer(page).getByRole("button", { name: CONTROL_LABELS.write_on_issue });
    const send = composer(page).getByRole("button", { exact: true, name: CONTROL_LABELS.send });
    const above = await close.boundingBox();
    const below = await send.boundingBox();
    if (above === null || below === null) throw new Error("a control of the box is not drawn");
    const left = Math.max(above.x, below.x);
    const right = Math.min(above.x + above.width, below.x + below.width);
    expect(right, "UNKNOWN: the close button does not stand over Send").toBeGreaterThan(left);
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "UNKNOWN: the window has no coarse pointer"
    ).toBe(true);

    await page.touchscreen.tap((left + right) / 2, above.y + above.height + 6);
    await expect(composerTarget(page), "the reply did not end").toHaveCount(0);
    await nextFrames(page);
    expect(writes, "the touch sent the words").toHaveLength(0);
    await expect(composerField(page)).toHaveValue(words);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Seeds an issue, then opens an edit whose comment cannot be read in the box at the foot and in Threads, each drawn by touch
test("by touch at 1440 px no press area of Retry meets that of Save while an edited comment cannot be read, under Save in the box at the foot and over Save in Threads", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment that cannot be read" });
  const comment = await createComment(issue.key, { body: "A comment to edit." }, { login: READER });
  const alice = await asUser(browser, READER, {
    hasTouch: true,
    viewport: { height: 900, width: 1440 },
  });
  await withIssuePage(alice, READER);
  try {
    const page = await alice.newPage();
    const error = "Not now, while comments move to a new site.";
    await page.route(`**/api/v2/comments/${comment.id}/body`, (route) =>
      route.fulfill({ json: { code: "UNAVAILABLE", error }, status: 503 })
    );
    const expectRetryClearOfSave = async (box: Locator, where: string) => {
      const retry = box
        .getByRole("alert")
        .getByRole("button", { exact: true, name: CONTROL_LABELS.retry });
      const save = box.getByRole("button", { exact: true, name: CONTROL_LABELS.save });
      await expect(retry).toBeVisible();
      await expect(save).toBeVisible();
      const [one, other] = [await retry.boundingBox(), await save.boundingBox()];
      if (one === null || other === null) throw new Error(`Retry or Save is not drawn ${where}`);
      expect(
        Math.min(one.x + one.width, other.x + other.width) - Math.max(one.x, other.x),
        `UNKNOWN: neither of Retry and Save stands over the other ${where}`
      ).toBeGreaterThan(0);
      await expectClearPresses(retry.or(save), where);
    };

    const facts = await rowFacts(page, issue.key, comment.id);
    await facts.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
    await closeDetails(page);
    await expectRetryClearOfSave(composer(page), "under Save in the box at the foot");

    await loadThreads(page, issue.key, comment.id);
    const entry = recordEntry(page, comment.id);
    await entry.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
    await expectRetryClearOfSave(entry, "over Save in Threads");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): five writes from the box, each read back from the server and the outline.
// If this test fails because it is brittle, delete it.
test("r on a statement writes a comment on its text", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedStatements, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const { cites, two } = statementCases(seeded);
    const blocks = await getArtifactBlocks(seeded.specArtifactId);
    for (const one of [cites, two]) {
      await commentOnStatement(page, seeded, one, blocks, focusRow);

      await expect(composerTarget(page), "the box still names the statement").toHaveCount(0);
      await composerField(page).click();
      const next = `${one.words} Then one on the issue.`;
      await sendFromComposer(page, next);
      const onIssue = await commentWithBody(seeded.key, undefined, next);
      expect(
        onIssue.anchor,
        `the send after the comment on ${one.what} carries an anchor`
      ).toBeNull();
      await expect
        .poll(() => parentOfRow(page, onIssue.id), {
          message: `the send after the comment on ${one.what} is not drawn on the issue`,
        })
        .toBeNull();
    }

    const twice = blockNode(seeded.specSlug, STATEMENT_BLOCKS.twice);
    const refused = "A comment on the statement whose words the spec holds twice.";
    await focusRow(page, twice);
    await page.keyboard.press("r");
    await expect(
      composerField(page),
      "r on the twice-held statement put no caret in the box"
    ).toBeFocused();
    await expect(
      composerTarget(page),
      "r on the twice-held statement draws no target line naming a statement"
    ).toContainText(NODE_TYPE_NAMES.requirement);
    await page.keyboard.type(refused);
    await page.keyboard.press("Enter");
    const refusal = composer(page).getByRole("alert");
    await expect(
      refusal,
      "the box does not say in the page's words why the twice-held statement's comment was refused"
    ).toContainText(ANSWER_LINES.statement_twice);
    await expect(refusal, "the box draws the server's advice").not.toContainText("occurrence");
    await expect(
      composer(page).getByRole("button", { exact: true, name: "Retry" }),
      "the box offers a Retry of the quote the server refuses"
    ).toHaveCount(0);
    await expect(composerField(page), "the refused comment's draft is gone").toHaveValue(refused);
    await expect(composerTarget(page), "the refused comment's target is gone").toContainText(
      NODE_TYPE_NAMES.requirement
    );
    await expectPointOn(
      page,
      twice,
      "the twice-held statement's row",
      "while the box holds its refused comment"
    );
    expect(
      (await listComments(seeded.key)).some((one) => one.body === refused),
      "Dispatch holds the comment it refused"
    ).toBe(false);
  });
});

// If this test fails because it is brittle, delete it.
test.skip("r on a statement writes a comment on its text, and its target line names the first author its node lists @owed", {
  annotation: {
    description: "Owed on INFRA-1196: on main a statement's row names no author.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedStatements, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const statement = blockNode(seeded.specSlug, STATEMENT_BLOCKS.two);
    await expect(nodeRow(page, statement), "the outline draws no row of the statement").toHaveCount(
      1
    );
    const authorOfRow = async () => rowOf(await drawnRows(page), statement)?.author ?? null;
    await expect
      .poll(authorOfRow, { message: "the statement's row names no author" })
      .not.toBeNull();
    const author = (await authorOfRow()) ?? "";
    await focusRow(page, statement);
    await page.keyboard.press("r");
    await expect(composerField(page), "r on the statement put no caret in the box").toBeFocused();
    await expect(
      composerTarget(page),
      `the target line does not name ${author}, the first author the statement's node lists`
    ).toContainText(author);
  });
});

// SLOW(>=2s): the spec's statements are seeded, the Spec view loads, and the comment is read back
// If this test fails because it is brittle, delete it.
test("r on a statement in the Spec view writes a comment on its text", async ({ browser }) => {
  await phase(browser, seedStatements, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/spec`);
    await expectActivePreset(page, PRESET_NAMES.spec);
    await commentOnStatement(
      page,
      seeded,
      {
        ...statementCases(seeded).two,
        what: "the Spec view's statement of two paragraphs",
        words: "A comment on the statement from the Spec view.",
      },
      await getArtifactBlocks(seeded.specArtifactId),
      focusSpecStatement
    );
  });
});

// SLOW(>=2s): the seeded page loads, and its viewport is resized until its foot meets the
// If this test fails because it is brittle, delete it.
test("today's docked composer lifts nothing at the foot of a short wide window", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "DOCK", name: "Today's docked composer" });
  const { key } = await createIssue({
    force: true,
    project: "DOCK",
    title: "Today's page in a window whose foot meets its composer",
  });
  const context = await asUser(browser, READER);
  try {
    const page = await context.newPage();
    await serveNextBuild(page);
    await page.setViewportSize(DESKTOP);
    await page.goto(`/issues/${key}/conversation`);
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(
      updateBanner(page),
      "today's Conversation tab shows no update banner"
    ).toBeVisible();
    const docked = page.getByRole("form", { name: "Comment composer" });
    await expect(docked, "today's Conversation tab draws no docked composer").toBeVisible();
    const bottomOf = async () => {
      const box = await docked.boundingBox();
      return box === null ? Number.NaN : Math.round(box.y + box.height);
    };
    let bottom = await bottomOf();
    for (
      let tries = 0;
      tries < 3 && Math.abs((page.viewportSize()?.height ?? 0) - bottom) > 1;
      tries++
    ) {
      expect(bottom, "the docked composer's foot is not on a desktop screen").toBeLessThan(
        DESKTOP.height
      );
      await page.setViewportSize({ height: bottom, width: DESKTOP.width });
      await expect
        .poll(bottomOf, { message: "the docked composer moved on the resize" })
        .toBeGreaterThan(0);
      bottom = await bottomOf();
    }
    expect(
      Math.abs((page.viewportSize()?.height ?? 0) - bottom),
      "the window's foot never met the docked composer's bottom edge"
    ).toBeLessThanOrEqual(1);
    const inset = () =>
      updateBanner(page).evaluate((banner) =>
        getComputedStyle(banner).getPropertyValue("--foot-layer-inset")
      );
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
    );
    expect(
      await inset(),
      `today's docked composer published a foot inset at ${DESKTOP.width}x${bottom}`
    ).toBe("0px");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a seeded thread and three questions, the thread opened press by press twice, two
// If this test fails because it is brittle, delete it.
test("the outline marks the current point of the conversation on one row, and the mark follows the box and each new act @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectPointOn(page, seeded.openAsk, "the open question's row", "at load");
    const pointRing = await owedRing(page, POINT_RING);
    await expect
      .poll(() => dotRing(nodeRow(page, seeded.openAsk).first()), {
        message:
          "the open question's dot is not ringed as the point's own row: a solid 1.5 px line 2 px off it, in the page's quiet grey",
      })
      .toEqual(pointRing);

    await focusRow(page, seeded.head);
    await page.keyboard.press("r");
    await expect(
      composerField(page),
      "r on the thread's head put no caret in the box"
    ).toBeFocused();
    await expectPointOn(page, seeded.head, "the thread's head", "while the box replies to it");
    await expect(
      nodeRow(page, seeded.openAsk).first(),
      "the open question's row is still the current location while the box replies to the thread's head"
    ).not.toHaveAttribute("aria-current");
    await expect(composerField(page), "the mark took the focus from the box").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(composerTarget(page), "Escape in the box did not end the reply").toHaveCount(0);
    await expectPointOn(
      page,
      seeded.openAsk,
      "the open question's row",
      "once Escape ended the reply to the thread's head"
    );

    const openThread = async (): Promise<void> => {
      const folds = nodeRows(page).getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.unfold,
      });
      for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1) {
        await folds.first().click();
      }
      await openEveryDeeperBranch(page);
      await expect(
        nodeRow(page, seeded.third),
        "the thread's fourth level is not drawn once its branches are open"
      ).not.toHaveCount(0);
    };

    await openThread();
    await focusRow(page, seeded.third);
    await page.keyboard.press("r");
    await expect(
      composerField(page),
      "r on the fourth level's reply put no caret in the box"
    ).toBeFocused();
    await expectPointOn(
      page,
      seeded.third,
      "the fourth level's row",
      "while the box replies to it"
    );
    const head = nodeRow(page, seeded.head).first();
    await head.getByRole("button", { exact: true, name: CONTROL_LABELS.fold }).click();
    await expect(
      nodeRow(page, seeded.third),
      "folding the thread's head left its fourth level drawn"
    ).toHaveCount(0);
    await expect(
      currentRows(page),
      "a row is the current location while the point's own row is folded away"
    ).toHaveCount(0);
    await expect(
      head,
      "the thread's head does not carry the path's mark while the point is folded away under it"
    ).toHaveAttribute("data-current-point", "path");
    await expect(
      markedRows(page),
      "a row besides the thread's head carries a mark while the point is folded away under it"
    ).toHaveCount(1);
    const pathRing = await owedRing(page, PATH_RING_FOLDED);
    await expect
      .poll(() => dotRing(head), {
        message:
          "the folded head's dot is not ringed as a row on the point's path: a solid 1 px line 5 px off it, outside the fold's halo, in the bullets' grey",
      })
      .toEqual(pathRing);
    await head.getByRole("button", { exact: true, name: CONTROL_LABELS.unfold }).click();
    await openThread();
    await expectPointOn(
      page,
      seeded.third,
      "the fourth level's row",
      "once the thread's head is unfolded again"
    );
    await composerField(page).focus();
    await page.keyboard.press("Escape");
    await expect(
      composerTarget(page),
      "Escape in the box did not end the reply to the fourth level"
    ).toHaveCount(0);
    await expectPointOn(
      page,
      seeded.openAsk,
      "the open question's row",
      "once Escape ended the reply to the fourth level"
    );

    const before = "A comment on the issue, written before the question is answered.";
    await sendFromComposer(page, before);
    const earlier = (await commentWithBody(seeded.key, undefined, before)).id;
    await expect(
      nodeRow(page, earlier),
      "the comment written before the answer is not drawn"
    ).not.toHaveCount(0);
    await answerAsk(
      seeded.openAsk,
      { expected_edited_at: null, selected: ["Left"] },
      { login: "bob" }
    );
    await expect(
      nodeRow(page, seeded.openAsk).first(),
      "the answer a second login wrote to the open question is not drawn"
    ).toHaveAttribute("data-node-state", "answered");
    await expectPointOn(
      page,
      seeded.openAsk,
      "the open question's row",
      "once a second login's answer to it, the newest act, landed"
    );
    const words = "A comment on the issue, the newest act of all.";
    await sendFromComposer(page, words);
    const comment = (await commentWithBody(seeded.key, undefined, words)).id;
    await expect(nodeRow(page, comment), "the new comment is not drawn").not.toHaveCount(0);
    await expectPointOn(page, comment, "the new comment's row", "once it landed on the issue");

    const marks = issuePage(page).locator(
      `[aria-current="${CURRENT_POINT}"], [data-current-point]`
    );
    await expect(marks, "the conversation's mark is not read where the page draws it").toHaveCount(
      1
    );
    await pickPreset(page, PRESET_NAMES.spec);
    await expectActivePreset(page, PRESET_NAMES.spec);
    await expect(
      issuePage(page).locator("[data-issue-body]"),
      "the Spec filter still draws the conversation's outline"
    ).toHaveCount(0);
    await expect(marks, "the Spec filter draws a mark of the current point").toHaveCount(0);
  });
});

// If this test fails because it is brittle, delete it.
test.skip("the current point stays on the newest act past a result recorded after it, and rings the control for the rest that it stands behind @owed", {
  annotation: {
    description:
      "Owed on INFRA-1196: on main an outline of more than 50 top-level rows draws no control for the rest.",
    type: "owed",
  },
}, async ({ browser }) => {
  await phase(browser, seedResultAfterAct, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectPointOn(
      page,
      seeded.comment,
      "the comment's row, the newest act the conversation draws",
      "with a check's result recorded after it"
    );
  });
  await phase(browser, seedPastFifty, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const more = branchMoreRows(page);
    await expect(
      more,
      "an outline of more than 50 top-level rows draws no control for the rest"
    ).toHaveCount(1);
    await expect(
      nodeRow(page, seeded.comments.at(-1) ?? ""),
      "the newest comment, the current point, is drawn among the first 50 rows"
    ).toHaveCount(0);
    await expect(
      currentRows(page),
      "a row is the current location while the point stands behind the control for the rest"
    ).toHaveCount(0);
    await expect(
      more.first(),
      "the control for the rest does not carry the path's mark while the point stands behind it"
    ).toHaveAttribute("data-current-point", "path");
  });
});

// SLOW(>=2s): a seeded thread and three questions, the tree cycled to every branch and back.
// If this test fails because it is brittle, delete it.
test("a key of the reader's that drops the focused row from the view hands the focus to the nearest row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await focusRow(page, seeded.head);
    await page.keyboard.press("z");
    await page.keyboard.press("z");
    await expect(
      nodeRow(page, seeded.third),
      "the cycle's last state does not draw the thread's fourth level"
    ).not.toHaveCount(0);
    await focusRow(page, seeded.third);
    const drawn = () =>
      tree(page).evaluate((outline) => {
        const focused = document.activeElement?.closest<HTMLElement>("[data-node-row]");
        return {
          focused:
            focused !== null && focused !== undefined && outline.contains(focused)
              ? (focused.dataset.rowKey ?? null)
              : null,
          keys: [...outline.querySelectorAll<HTMLElement>("[data-node-row]")].map(
            (row) => row.dataset.rowKey ?? ""
          ),
        };
      });
    const before = await drawn();
    const place = before.focused === null ? -1 : before.keys.indexOf(before.focused);
    expect(place, "the thread's fourth level does not hold the focus").not.toBe(-1);

    await page.keyboard.press("z");
    await expect(
      nodeRow(page, seeded.third),
      "the cycle's first state still draws the thread's fourth level"
    ).toHaveCount(0);
    await expect
      .poll(
        async () => {
          const after = await drawn();
          const nearest = after.keys[Math.min(place, after.keys.length - 1)];
          return after.focused !== null && after.focused === nearest;
        },
        {
          message:
            "the key that dropped the focused row left the focus on no row of the tree, or not on the row now at its place or the last row",
        }
      )
      .toBe(true);
  });
});

// SLOW(>=2s): Reply's caret placement is held across a parent-link removal from the live feed.
// If this test fails because it is brittle, delete it.
test("a held Reply caret yields after the reader moves to a parent link that a live update removes @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "WFR", name: "A delayed writer caret" });
      const parent = await createIssue({ project: "WFR", title: "The reader's later place" });
      const issue = await createIssue({
        parent: parent.key,
        project: "WFR",
        title: "Reply waits for its frame",
      });
      const comment = await createComment(issue.key, {
        body: "A comment whose Reply opens the line.",
      });
      return { comment: comment.id, key: issue.key, parent: parent.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectOpeningLanded(page);
      await openDetails(page);
      await focusRow(page, seeded.comment);
      await nextFrames(page);
      await holdFrames(page);
      try {
        await page.keyboard.press("r");
        await expect(composerTarget(page)).toBeVisible();
        expect(await heldFrameCount(page), "Reply queued no held frame").toBeGreaterThan(0);
        const parent = detailsRow(page, "Parent").getByRole("link", {
          exact: true,
          name: seeded.parent,
        });
        await parent.focus();
        await expect(parent).toBeFocused();
        await page.keyboard.press("Shift");
        await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await releaseFrames(page);
        await nextFrames(page);
        await expectStillOnBody(page, offsets, before, "the expired Reply caret placement resumed");
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

interface WriterSeeded {
  readonly comment: string;
  readonly key: string;
  readonly parent: string;
}

async function seedWriterReply(project: string): Promise<WriterSeeded> {
  await createProject({ key: project, name: "A held Reply caret" });
  const parent = await createIssue({ project, title: "The reader's later place" });
  const issue = await createIssue({
    parent: parent.key,
    project,
    title: "Reply waits for its frame",
  });
  const comment = await createComment(issue.key, { body: "A comment whose Reply opens the line." });
  return { comment: comment.id, key: issue.key, parent: parent.key };
}

async function holdWriterReplyCaret(page: Page, seeded: WriterSeeded): Promise<Locator> {
  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expectOpeningLanded(page);
  await openDetails(page);
  await focusRow(page, seeded.comment);
  await page.keyboard.press("r");
  await expect(composerTarget(page), "the first Reply set no target").toBeVisible();
  await expect(composerField(page).first(), "the first Reply placed no caret").toBeFocused();
  await nextFrames(page);
  const row = await focusRow(page, seeded.comment);
  await nextFrames(page);
  await holdFrames(page);
  const queuedBeforeReply = await heldFrameCount(page);
  await page.keyboard.press("r");
  await expect(composerTarget(page), "the repeated Reply lost its target").toBeVisible();
  await expect(composerField(page).first(), "the line drew no field for the caret").toBeVisible();
  await expect(row, "the repeated Reply focused the field before its held frame").toBeFocused();
  await expect(
    composerField(page).first(),
    "the caret reached the line before its held frame"
  ).not.toBeFocused();
  expect(
    await heldFrameCount(page),
    "the repeated Reply queued no additional held frame"
  ).toBeGreaterThan(queuedBeforeReply);
  return row;
}

async function removeWriterParentElsewhere(
  page: Page,
  seeded: WriterSeeded,
  parent: Locator
): Promise<void> {
  const updated = await patchIssue(seeded.key, { parent: null }, { login: "bob" });
  expect(updated.parent, "Bob's write did not clear the issue's parent").toBeNull();
  await expect(parent, "the live issue read did not remove the parent link").toHaveCount(0);
  await expect(page.locator("body"), "removing the parent link did not drop focus").toBeFocused();
}

// SLOW(>=2s): a seeded issue and comment, loaded cold, Details opened and a Reply's frame held.
// If this test fails because it is brittle, delete it.
test("probe a held Reply caret lands in the line once its frame comes @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedWriterReply("WRL"),
    async (page, seeded) => {
      try {
        await holdWriterReplyCaret(page, seeded);
        await releaseFrames(page);
        await expect(
          composerField(page).first(),
          "the held Reply frame put no caret in the line"
        ).toBeFocused();
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

// SLOW(>=2s): Reply's caret placement is held across a parent-link removal from the live feed.
// If this test fails because it is brittle, delete it.
test("probe a held Reply caret yields after the focus moves to a parent link that a live update removes @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedWriterReply("WRM"),
    async (page, seeded) => {
      try {
        await holdWriterReplyCaret(page, seeded);
        const parent = detailsRow(page, "Parent").getByRole("link", {
          exact: true,
          name: seeded.parent,
        });
        await parent.focus();
        await expect(parent).toBeFocused();
        await removeWriterParentElsewhere(page, seeded, parent);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await releaseFrames(page);
        await nextFrames(page);
        await expect(
          composerField(page).first(),
          "the Reply caret placement resumed after the focus left its row for a control a live update removed"
        ).not.toBeFocused();
        await expectStillOnBody(page, offsets, before, "the expired Reply caret placement resumed");
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

// SLOW(>=2s): a seeded issue and comment, loaded cold, Details opened and a Reply's frame held.
// If this test fails because it is brittle, delete it.
test("probe a held Reply caret yields to the reader's key on the Reply's own row @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedWriterReply("WRK"),
    async (page, seeded) => {
      try {
        const row = await holdWriterReplyCaret(page, seeded);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await page.keyboard.press("Shift");
        await expect(row, "Shift alone moved the focus").toBeFocused();
        await releaseFrames(page);
        await nextFrames(page);
        await expect(
          composerField(page).first(),
          "the Reply caret placement resumed after the reader's key on its row"
        ).not.toBeFocused();
        await expect(row, "the expired Reply caret placement left the row").toBeFocused();
        expect(
          await offsets(),
          "the page or a box in it scrolled as the expired Reply caret placement resumed"
        ).toEqual(before);
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

// SLOW(>=2s): Reply's caret placement is held across a parent-link removal from the live feed.
// If this test fails because it is brittle, delete it.
test("probe a held Reply caret yields after the reader's key on a parent link that a live update removes @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedWriterReply("WRB"),
    async (page, seeded) => {
      try {
        await holdWriterReplyCaret(page, seeded);
        const parent = detailsRow(page, "Parent").getByRole("link", {
          exact: true,
          name: seeded.parent,
        });
        await parent.focus();
        await expect(parent).toBeFocused();
        await page.keyboard.press("Shift");
        await removeWriterParentElsewhere(page, seeded, parent);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await releaseFrames(page);
        await nextFrames(page);
        await expect(
          composerField(page).first(),
          "the Reply caret placement resumed after the reader's key on a control a live update removed"
        ).not.toBeFocused();
        await expectStillOnBody(page, offsets, before, "the expired Reply caret placement resumed");
      } finally {
        await releaseFrames(page);
      }
    }
  );
});

// SLOW(>=2s): a thread seeded, then one load of Conversation for each of the two buttons.
test("Use it here and Discard my draft pressed by key give the focus to the box at the foot", async ({
  browser,
}) => {
  await phase(browser, seedReplyNesting, async (page, { key }) => {
    await page.setViewportSize(DESKTOP);
    for (const [name, words] of [
      ["Use it here", "Half a reply"],
      ["Discard my draft", ""],
    ] as const) {
      const left = await createComment(key, { body: `Left, then ${name}.` });
      const next = await createComment(key, { body: `Answered next, then ${name}.` });
      await gotoIssue(page, presetPath(key, "conversation"));
      await expectOpeningLanded(page);
      await rowAct(await focusRow(page, left.id), "reply").click();
      await composerField(page).fill("Half a reply");
      await rowAct(await focusRow(page, next.id), "reply").click();
      await expect(composerField(page), "the first reply is kept aside").toHaveValue("");
      await deleteComment(left.id);
      const offer = composer(page).getByRole("button", { exact: true, name });
      await composer(page).getByRole("button", { name: CONTROL_LABELS.write_on_issue }).click();
      await holdEnter(page, offer);
      await expect(offer, `${name}: the kept reply goes with its button`).toHaveCount(0);
      await afterPress(page);
      await expect(composerField(page), `${name}: the box has the focus`).toBeFocused();
      await expect(composerField(page), `${name}: the box holds what it should`).toHaveValue(words);
      await composerField(page).fill("");
    }
  });
});
