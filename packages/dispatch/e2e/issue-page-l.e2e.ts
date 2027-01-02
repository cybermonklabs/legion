/** @stack real
 *  Each row writes from the box at the foot and then reads its own write: the comment, reply or
 *  read mark Dispatch stored, and the row the outline draws from the server's reads. */
import type { Locator, Page } from "@playwright/test";

import type { ArtifactBlock } from "../web/src/api/types";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  CURRENT_POINT,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
} from "../web/src/features/issue-page/page-words";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { getArtifactBlocks, getIssueEvents, getMessage, getMyState, listComments } from "./api";
import { nextFrames } from "./frames";
import { gotoIssue, openDetails, phase } from "./issue-page";
import {
  blockNode,
  expectIssuePageDrawn,
  focusRow,
  nodeRow,
  nodeRows,
  parentOfRow,
} from "./issue-page-g";
import {
  branchMoreRows,
  expectActivePreset,
  focusedNodeId,
  focusInside,
  onScreen,
} from "./issue-page-i";
import {
  CITED_TITLE,
  citesWords,
  clearOfBox,
  composer,
  composerField,
  composerTarget,
  endPlace,
  outlineEnd,
  STATEMENT_BLOCKS,
  STATEMENT_WORDS,
  type StatementsSeed,
  scrollEndUnderBox,
  seedFortyComments,
  seedHistoryTurns,
  seedPastFifty,
  seedStatements,
  seedUnreadIssue,
  sendFromComposer,
} from "./issue-page-l";
import { historyItem, historyPanel } from "./issue-page-m";
import { pressChord } from "./keyboard";
import { watchWrites } from "./keyed-writes";
import { commentWithBody } from "./margin-helpers";
import { spendPageClock } from "./round-trips";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";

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
