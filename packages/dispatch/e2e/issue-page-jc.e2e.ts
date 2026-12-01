/** the editor that opens on a press is the live document's (`/ws/doc`), and the letter typed there is read back from the document the server stores; the link rows are named by the server's batched names read */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { pageFocusedRow } from "../web/src/theme/classes";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  getArtifactText,
} from "./api";
import { nextFrames, settledScrollTop } from "./frames";
import { gotoIssue, phase } from "./issue-page";
import {
  DESKTOP,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusThePage,
  nodeRow,
  PHONE,
} from "./issue-page-g";
import { caretInNode, caretInRowBlock, focusInside, rowReference } from "./issue-page-i";
import { caretWord } from "./issue-page-j";
import { planBody, planView } from "./issue-page-k";
import { connect } from "./live-socket-watch";
import { expect, type Locator, type Page, test } from "./test";
import type { Point } from "./touch";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/**
 * A press on the words of a row of the new issue page, read on the real stack, as the reason at
 * the file's start says (`e2e/__tests__/row-map.test.ts` reads it there): the rows of the checks
 * c-row-press, c-address-press and c-line-at-press. Each seeds the issues it reads
 * (`seedPresses`, `seedDecision`, `seedNearEnd`) - for most, a spec, a plan and a comment of
 * bob's, with a statement and a task whose words link another issue - turns the new page on for
 * alice with `phase` (`e2e/issue-page.ts`), and reads the page through
 * `e2e/issue-page-g.ts`, `e2e/issue-page-i.ts`, `e2e/issue-page-j.ts` and `e2e/issue-page-k.ts`.
 * The `chromium` project reads it at 1440 px with the mouse, and the `iphone` project at 390 px
 * with a finger's tap.
 */

/** The project `seedPresses` makes. */
const PROJECT = "ACME";

/** The title of the issue the link rows name, which the page draws as the link's words once its
 *  batched names read has answered. */
const LINKED_TITLE = "The issue a link names";

/** The letter typed where a press put the caret, which is in none of the pressed words. */
const TYPED = "x";

/** A row the reader presses on a word of: the block it is (`block`), its words, and the word
 *  pressed, `at` characters into it. */
interface PressedWords {
  readonly at: number;
  readonly block: string;
  readonly word: string;
  readonly words: string;
}

/** The statement of the spec and the task of the plan a press puts the caret in. */
const PRESSED = {
  statement: {
    at: 4,
    block: "r-press",
    word: "paragraph",
    words: "Every pressed paragraph keeps the caret where the reader put it.",
  },
  task: {
    at: 3,
    block: "t-press",
    word: "listener",
    words: "Build the listener that hears a press on the words of a row.",
  },
} as const satisfies Record<string, PressedWords>;

/** A callout of the spec, a block that holds other blocks: a paragraph, a code block and a table,
 *  each pressed on a word of its own. A callout is no statement, so the Spec view draws it only
 *  where an address keeps it. */
const CALLOUT = {
  block: "c-note",
  cell: { at: 4, block: "c-note", word: "tablecell", words: "tablecell words" },
  code: { at: 2, block: "c-note", word: "build", words: "bun run build --watch" },
  note: {
    at: 3,
    block: "c-note",
    word: "release",
    words: "Notes keep the release steps together.",
  },
} as const;

/** Bob's comment, a row that takes no caret, and the word of it pressed. */
const COMMENT = {
  at: 3,
  word: "outline",
  words: "Bob reads every row of the outline before it ships.",
};

/** The blocks whose words link the other issue, in the spec and in the plan. */
const LINKING = { statement: "r-link", task: "t-link" } as const;

interface PressesSeed {
  /** Bob's comment's id, which is its node's. */
  readonly comment: string;
  readonly key: string;
  /** The key of the issue the link rows name. */
  readonly linked: string;
  /** The node ids of the rows whose words link `linked`. */
  readonly linking: { readonly statement: string; readonly task: string };
  readonly planArtifactId: string;
  /** The node ids of the statement and the task a press puts the caret in, and of the callout. */
  readonly pressed: { readonly callout: string; readonly statement: string; readonly task: string };
  readonly specArtifactId: string;
}

/** One issue whose spec holds the pressed statement and a statement linking another issue, whose
 *  plan holds the pressed task and a task linking that issue, and on which bob, who is not the
 *  reader, wrote one comment. Every write goes through `e2e/api.ts`, as alice but for bob's
 *  comment, which bob writes. */
async function seedPresses(): Promise<PressesSeed> {
  await createProject({ key: PROJECT, name: "Acme" });
  const linked = await createIssue({ force: true, project: PROJECT, title: LINKED_TITLE });
  const link = `dispatch://${linked.key}`;
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    // The spec's first callout is its summary, which the page draws as the issue's sentences and
    // in no row (`spec-summary.ts`), so the pressed callout is its second.
    spec:
      ":::callout{#memo}\nPresses put the caret where they land.\n:::\n\n" +
      `:::requirement{#${PRESSED.statement.block}}\n${PRESSED.statement.words}\n:::\n\n` +
      `:::requirement{#${LINKING.statement}}\nThe issue ${link} is where this link goes.\n:::\n\n` +
      `:::callout{#${CALLOUT.block}}\n${CALLOUT.note.words}\n\n` +
      `\`\`\`\n${CALLOUT.code.words}\n\`\`\`\n\n` +
      `| Kind | Note |\n| --- | --- |\n| ${CALLOUT.cell.words} | more |\n:::\n`,
    title: "A press puts the caret where it lands",
  });
  const plan = await createIssueArtifact(issue.key, {
    content:
      "How the press is built.\n\n" +
      `:::plan_task{#${PRESSED.task.block}}\n${PRESSED.task.words}\n:::\n\n` +
      `:::plan_task{#${LINKING.task}}\nRead ${link} before the build starts.\n:::\n`,
    name: "plan.md",
  });
  const comment = await createComment(issue.key, { body: COMMENT.words }, { login: "bob" });
  const specArtifactId = issue.primary_artifact_id ?? "";
  const specSlug = (await getArtifact(specArtifactId)).slug;
  const planSlug = plan.artifact.slug;
  return {
    comment: comment.id,
    key: issue.key,
    linked: linked.key,
    linking: {
      statement: blockNodeId(specSlug, LINKING.statement),
      task: blockNodeId(planSlug, LINKING.task),
    },
    planArtifactId: plan.artifact.id,
    pressed: {
      callout: blockNodeId(specSlug, CALLOUT.block),
      statement: blockNodeId(specSlug, PRESSED.statement.block),
      task: blockNodeId(planSlug, PRESSED.task.block),
    },
    specArtifactId,
  };
}

/** The markdown the server stores for the document `artifactId`. */
async function storedMarkdown(artifactId: string): Promise<string> {
  return (await getArtifactText(artifactId)).markdown;
}

/** The text of block `blockId` of the editor a row holds with the focus in it, its spaces run
 *  together; null while no row's editor holds the focus or it draws no such block. */
function editedBlockText(page: Page, blockId: string): Promise<string | null> {
  return page.evaluate((block) => {
    const editable = document.activeElement?.closest('[contenteditable="true"]') ?? null;
    if (editable === null || editable.closest("[data-node-row]") === null) return null;
    const drawn = editable.querySelector(`[data-block-id="${block}"]`);
    return drawn === null ? null : (drawn.textContent ?? "").replace(/\s+/g, " ").trim();
  }, blockId);
}

/**
 * Where a press on `target` lands, in the viewport, read once it has stood still for five frames
 * running, so the read is of a page that has stopped moving: with `pressed`, a quarter into the
 * character `pressed.at` characters into the word `pressed.word` of the row's drawn words, which
 * the browser reads as a caret `at` characters into that word; without it, the middle of the
 * first box `target` draws, which is its first line. Null where the words draw no such word or
 * `target` draws no box. A frame the browser holds back is given up on after 100 ms, as
 * `settledScrollTop` (`e2e/frames.ts`) gives it up.
 */
function settledPoint(
  target: Locator,
  pressed?: { readonly at: number; readonly word: string }
): Promise<Point | null> {
  return target.evaluate(async (element, wanted) => {
    const place = (): { x: number; y: number } | null => {
      if (wanted === undefined) {
        const box = element.getClientRects()[0];
        return box === undefined
          ? null
          : { x: box.left + box.width / 2, y: box.top + box.height / 2 };
      }
      const words = element.querySelector("[data-node-words]");
      if (words === null) return null;
      const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        const found = ` ${text.textContent ?? ""} `.indexOf(` ${wanted.word} `);
        if (found < 0) continue;
        const range = document.createRange();
        range.setStart(text, found + wanted.at);
        range.setEnd(text, found + wanted.at + 1);
        const box = range.getBoundingClientRect();
        return { x: box.left + box.width / 4, y: (box.top + box.bottom) / 2 };
      }
      return null;
    };
    let last = place();
    for (let still = 0, frames = 0; still < 5 && frames < 200; frames++) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      setTimeout(drawn.resolve, 100);
      await drawn.promise;
      const now = place();
      still = now !== null && last !== null && now.x === last.x && now.y === last.y ? still + 1 : 0;
      last = now;
    }
    return last;
  }, pressed);
}

/** A press at `at` as the reader's hand makes it: a finger's tap on the phone, and a click of the
 *  mouse at the desktop width. */
async function pressAt(page: Page, at: Point, phone: boolean): Promise<void> {
  if (phone) await page.touchscreen.tap(at.x, at.y);
  else await page.mouse.click(at.x, at.y);
}

/** Brings `row`'s words to the middle of the screen, clear of what stays at its top and foot, and
 *  answers where a press `pressed.at` characters into its word `pressed.word` lands, once the
 *  page has stopped moving: on the row's words and on no link or control in them, at that very
 *  place of that word, which the row asserts first. `what` names the row in a failure. With
 *  `placed`, the row stays where the case put it. */
async function wordPoint(
  page: Page,
  row: Locator,
  pressed: { readonly at: number; readonly word: string },
  what: string,
  placed = false
): Promise<Point> {
  if (!placed) {
    await row
      .locator("[data-node-words]")
      .first()
      .evaluate((words) => words.scrollIntoView({ block: "center" }));
  }
  const point = await settledPoint(row, pressed);
  expect(point, `the ${what}'s words draw no word "${pressed.word}"`).not.toBeNull();
  const at = point ?? { x: 0, y: 0 };
  expect(
    await row.evaluate((element, p) => {
      const hit = document.elementFromPoint(p.x, p.y);
      const words = element.querySelector("[data-node-words]");
      return words?.contains(hit) === true && hit?.closest("a, button, [data-node-trail]") === null;
    }, at),
    `the point (${at.x}, ${at.y}) is not on the ${what}'s words`
  ).toBe(true);
  expect(
    await caretWord(page, at),
    `the point (${at.x}, ${at.y}) is not ${pressed.at} characters into the word "${pressed.word}"`
  ).toEqual({ offset: pressed.at, word: pressed.word });
  return at;
}

/**
 * A press in the middle of a word of `row`, which takes a caret, opens its editor with the caret
 * at that place of that word, and a letter typed goes in there: read back from the editor's text,
 * and from the document the server stores, then removed with Backspace, which leaves the stored
 * document as it was before the press, and Escape takes the caret out of the row. `artifactId` is
 * the document the row's block is of.
 */
async function expectPressPutsCaret(
  page: Page,
  row: Locator,
  pressed: PressedWords,
  artifactId: string,
  phone: boolean,
  what: string
): Promise<void> {
  const before = await storedMarkdown(artifactId);
  expect(before, `the stored document does not hold the ${what}'s words`).toContain(pressed.words);
  expect(await focusInside(row), `the ${what}'s row holds the focus before the press`).toBe(false);
  await pressAt(page, await wordPoint(page, row, pressed, what), phone);
  await expect
    .poll(() => caretInNode(page), { message: "a press on the text opened no editor" })
    .toBe(true);
  await expect
    .poll(() => caretInRowBlock(page, pressed.block), {
      message: `a press on the ${what}'s words put the caret outside its block`,
    })
    .toBe(true);
  await expect
    .poll(() => caretWord(page, "selection"), {
      message: `a press ${pressed.at} characters into "${pressed.word}" put the caret elsewhere`,
    })
    .toEqual({ offset: pressed.at, word: pressed.word });

  // The pressed words with the letter written where the press put the caret.
  const typed = pressed.words.replace(
    pressed.word,
    `${pressed.word.slice(0, pressed.at)}${TYPED}${pressed.word.slice(pressed.at)}`
  );
  await page.keyboard.type(TYPED);
  await expect
    .poll(() => editedBlockText(page, pressed.block), {
      message: `the letter typed after the press is not in "${pressed.word}" where the press landed`,
    })
    .toContain(typed);
  await expect
    .poll(() => storedMarkdown(artifactId), {
      message: `the letter typed in the ${what} was not stored where the press landed`,
    })
    .toContain(typed);
  await page.keyboard.press("Backspace");
  await expect
    .poll(() => editedBlockText(page, pressed.block), {
      message: `Backspace did not take the typed letter out of the ${what}`,
    })
    .toContain(pressed.words);
  await expect
    .poll(() => storedMarkdown(artifactId), {
      message: `the stored document is not as it was before the press on the ${what}`,
    })
    .toBe(before);
  await page.keyboard.press("Escape");
  await expect
    .poll(() => caretInNode(page), { message: `Escape left the caret in the ${what}` })
    .toBe(false);
}

/** A press on a word of `row`, which takes no caret, moves the focus to the row and does no
 *  more: no caret goes in, no editor is drawn in it, and it says nothing at the row. */
async function expectPressMovesFocusOnly(
  page: Page,
  row: Locator,
  phone: boolean,
  what: string
): Promise<void> {
  await expect(row, `the ${what}'s row is marked as taking typing`).not.toHaveAttribute(
    "data-editable"
  );
  expect(await focusInside(row), `the ${what}'s row holds the focus before the press`).toBe(false);
  await pressAt(page, await wordPoint(page, row, COMMENT, what), phone);
  await expect(row, `a press on the ${what}'s words left the focus off its row`).toBeFocused();
  await nextFrames(page);
  expect(await caretInNode(page), `a press on the ${what}'s words put a caret in a row`).toBe(
    false
  );
  await expect(
    row.locator("[data-editor-box]"),
    `a press on the ${what}'s words drew an editor in its row`
  ).toHaveCount(0);
  await expect(
    row.locator("[data-row-report]"),
    `a press on the ${what}'s words said something at its row`
  ).toHaveCount(0);
}

/** A press on the link `row`'s words draw for issue `linked` follows it: the page's address is
 *  that issue's. The link is read first, drawn by the issue's title and leading to it. */
async function expectLinkFollowed(
  page: Page,
  row: Locator,
  linked: string,
  phone: boolean,
  what: string
): Promise<void> {
  const link = rowReference(row, `dispatch://${linked}`);
  await expect(link, `the ${what}'s words draw no link named by ${linked}'s title`).toContainText(
    LINKED_TITLE
  );
  expect(
    new URL(await link.evaluate((anchor) => (anchor as HTMLAnchorElement).href)).pathname,
    `the link in the ${what}'s words does not lead to ${linked}`
  ).toMatch(new RegExp(`/issues/${linked}$`));
  await link.evaluate((anchor) => anchor.scrollIntoView({ block: "center" }));
  const point = await settledPoint(link);
  expect(point, `the link in the ${what}'s words draws no box`).not.toBeNull();
  const at = point ?? { x: 0, y: 0 };
  expect(
    await link.evaluate(
      (anchor, p) => document.elementFromPoint(p.x, p.y)?.closest("a") === anchor,
      at
    ),
    `the point (${at.x}, ${at.y}) is not on the link in the ${what}'s words`
  ).toBe(true);
  await pressAt(page, at, phone);
  await expect(
    page,
    `a press on the link in the ${what}'s words did not follow it to ${linked}`
  ).toHaveURL(new RegExp(`/issues/${linked}(?:[/?#]|$)`));
}

// R8: a press on the words of a row that takes a caret opens its editor with the caret where the
// press landed, as Enter opens it, in the Conversation outline and in the Plan view's steps,
// which both edit through the outline's own editing (`IssueTree.tsx`'s `useNodeEditing`), and in
// the Spec view's row of a node that is no statement, at 1440 px with the mouse and at 390 px
// with a finger. A letter typed then goes in at that place, and is taken out again. The words of
// a code block and of a table in a row are its text too. A press on a row that takes no caret -
// bob's comment, which no document holds - moves the focus to it and opens nothing, and a press
// on a link in a row's words follows the link. The Plan view's steps are its tasks alone, every
// one of which takes a caret, so the row that takes none is read in the outline. Each press is
// read once the page has stopped moving, and each load once it has gone quiet.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, three loads of the page read
// once each has gone quiet, and eight presses, five of them followed by a letter typed, stored
// and taken out again.
test("a press on a row puts the caret where it lands @phone", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);

    // The Conversation outline, opened with no row holding the focus.
    const outlineLoad = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expectLoadSettled(outlineLoad);
    await focusThePage(page);
    const statement = nodeRow(page, seeded.pressed.statement).first();
    const comment = nodeRow(page, seeded.comment).first();
    await expect(
      statement,
      "the outline draws the statement's row unmarked as taking typing"
    ).toHaveAttribute("data-editable", "");
    await expect(comment, "the outline draws no row for bob's comment").toBeVisible();

    await expectPressMovesFocusOnly(page, comment, phone, "bob's comment");
    await expectPressPutsCaret(
      page,
      statement,
      PRESSED.statement,
      seeded.specArtifactId,
      phone,
      "statement"
    );
    // A row's code block and its table are its text: a press on a word of either opens the
    // editor with the caret in that word, as a press on its paragraph does.
    const callout = nodeRow(page, seeded.pressed.callout).first();
    await expect(
      callout,
      "the outline draws the callout's row unmarked as taking typing"
    ).toHaveAttribute("data-editable", "");
    for (const [pressed, what] of [
      [CALLOUT.code, "callout's code block"],
      [CALLOUT.cell, "callout's table"],
    ] as const) {
      await focusThePage(page);
      await expectPressPutsCaret(page, callout, pressed, seeded.specArtifactId, phone, what);
    }
    await expectLinkFollowed(
      page,
      nodeRow(page, seeded.linking.statement).first(),
      seeded.linked,
      phone,
      "linking statement"
    );

    // The Spec view draws the callout, which is no statement, where an address names it, with
    // its words whole: a press on a word of them puts the caret in that word, as on a statement.
    const specLoad = watchApiRequests(page);
    await gotoIssue(page, `${presetPath(seeded.key, "spec")}#b-${CALLOUT.block}`);
    await expectOpeningLanded(page);
    await expectLoadSettled(specLoad);
    const kept = page.locator(`[data-spec-other][data-node-id="${seeded.pressed.callout}"]`);
    await expect(
      kept,
      "the Spec view keeps no row taking typing for the callout its address names"
    ).toHaveAttribute("data-editable", "");
    await focusThePage(page);
    await expectPressPutsCaret(page, kept, CALLOUT.note, seeded.specArtifactId, phone, "kept row");

    // The Plan view's steps.
    const planLoad = watchApiRequests(page);
    await gotoIssue(page, presetPath(seeded.key, "plan"));
    await expectLoadSettled(planLoad);
    await expect(
      planView(page, "chart"),
      "the Plan view does not open on the chart"
    ).toHaveAttribute("aria-pressed", "true");
    await planView(page, "steps").click();
    await expect(planView(page, "steps"), "the Plan view does not draw its steps").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const steps = planBody(page).locator("[data-node-row]");
    const task = steps.and(page.locator(`[data-node-id="${seeded.pressed.task}"]`));
    await expect(
      task,
      "the Plan view's steps draw the task's row unmarked as taking typing"
    ).toHaveAttribute("data-editable", "");

    await expectPressPutsCaret(page, task, PRESSED.task, seeded.planArtifactId, phone, "task");
    await expectLinkFollowed(
      page,
      steps.and(page.locator(`[data-node-id="${seeded.linking.task}"]`)),
      seeded.linked,
      phone,
      "linking task"
    );
  });
});

/** A decision of the issue's decisions document: its heading, and the paragraph under it, which
 *  the outline draws in the decision's row with the heading, and the word of it pressed. */
const DECISION = {
  heading: "The table keeps the writes",
  pressed: {
    at: 3,
    word: "append",
    words: "The file loses a write when two agents append together.",
  },
} as const;

/** One issue whose decisions document holds one decision, a heading and a paragraph under it,
 *  written through `e2e/api.ts` as alice. */
async function seedDecision(): Promise<{
  readonly decisionsArtifactId: string;
  readonly key: string;
}> {
  await createProject({ key: PROJECT, name: "Acme" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: ":::requirement{#r-one}\nOne statement of the issue.\n:::\n",
    title: "A press on a decision's words",
  });
  const decisions = await createIssueArtifact(issue.key, {
    content: `## ${DECISION.heading}\n\n${DECISION.pressed.words}\n`,
    name: "decisions.md",
  });
  return { decisionsArtifactId: decisions.artifact.id, key: issue.key };
}

// R8: a decision's row takes a caret, and its words are its heading and the paragraph under it,
// but its editor edits the heading's block alone, as Enter does (the editor's one-block hold,
// `node-caret.ts`'s `keepsToBlock`). So a press on a word of that paragraph opens the heading's
// editor with the caret at the end of the heading, the place in that block nearest the press, and
// a letter typed goes in there and is stored there; it is then taken out again.
// SLOW(>=2s): an issue seeded with a spec and a decisions document, one load of the page read
// once it has gone quiet, and one press followed by a letter typed, stored and taken out again.
test("a press on the words under a decision's heading puts the caret at the end of the heading @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedDecision, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    const load = watchApiRequests(page);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await expectLoadSettled(load);
    await focusThePage(page);
    const decision = page
      .locator('[data-node-row][data-node-type="decision"]')
      .filter({ hasText: DECISION.heading })
      .first();
    await expect(
      decision,
      "the outline draws the decision's row unmarked as taking typing"
    ).toHaveAttribute("data-editable", "");
    await expect(
      decision.locator("[data-node-words]").first(),
      "the decision's row does not draw the paragraph under its heading"
    ).toContainText(DECISION.pressed.words);

    const { at, word } = DECISION.pressed;
    const last = DECISION.heading.slice(DECISION.heading.lastIndexOf(" ") + 1);
    const before = await storedMarkdown(seeded.decisionsArtifactId);
    await pressAt(page, await wordPoint(page, decision, DECISION.pressed, "decision"), phone);
    await expect
      .poll(() => caretInNode(page), { message: "a press on the text opened no editor" })
      .toBe(true);
    await expect
      .poll(() => caretWord(page, "selection"), {
        message: `a press ${at} characters into "${word}" under the decision's heading did not put the caret at the end of the heading`,
      })
      .toEqual({ offset: last.length, word: last });
    await page.keyboard.type(TYPED);
    await expect
      .poll(() => storedMarkdown(seeded.decisionsArtifactId), {
        message:
          "the letter typed after the press was not stored at the end of the decision's heading",
      })
      .toContain(`## ${DECISION.heading}${TYPED}\n`);
    await page.keyboard.press("Backspace");
    await expect
      .poll(() => storedMarkdown(seeded.decisionsArtifactId), {
        message: "the stored decisions document is not as it was before the press",
      })
      .toBe(before);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), { message: "Escape left the caret in the decision" })
      .toBe(false);
  });
});

// R1 and R8: a press on the words of the Spec view's rows keeps the page where it stands also on
// the view opened at the address of a block, as a followed link to a statement or to a node the
// view keeps opens it: the editor the press opens draws the addressed block's document, and
// nothing that document does on its first draw moves the page the press left in place. Read on
// a statement and on the row the address keeps, at 1440 px with the mouse and at 390 px with a
// finger, each pressed once the page has stopped moving.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, one load of the Spec view read
// once it has gone quiet, and two presses, each read once the page has stopped moving.
test("a press on the Spec view opened at a block's address keeps the page where it stands @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    const load = watchApiRequests(page);
    await gotoIssue(page, `${presetPath(seeded.key, "spec")}#b-${CALLOUT.block}`);
    await expectOpeningLanded(page);
    await expectLoadSettled(load);
    const statement = page.locator(
      `[data-spec-statement][data-node-id="${seeded.pressed.statement}"]`
    );
    const kept = page.locator(`[data-spec-other][data-node-id="${seeded.pressed.callout}"]`);
    await expect(kept, "the Spec view keeps no row for the block its address names").toHaveCount(1);
    for (const [row, pressed, what] of [
      [statement, PRESSED.statement, "statement"],
      [kept, CALLOUT.note, "kept row"],
    ] as const) {
      await focusThePage(page);
      const at = await wordPoint(page, row, pressed, what);
      const before = await settledScrollTop(page);
      await pressAt(page, at, phone);
      await expect
        .poll(() => caretWord(page, "selection"), {
          message: `a press ${pressed.at} characters into "${pressed.word}" of the ${what} put the caret elsewhere`,
        })
        .toEqual({ offset: pressed.at, word: pressed.word });
      const moved = (await settledScrollTop(page)) - before;
      expect(
        Math.abs(moved),
        `a press on the ${what}'s words, on the Spec view opened at a block's address, moves the page ${moved} px`
      ).toBeLessThanOrEqual(1);
      await page.keyboard.press("Escape");
      await expect
        .poll(() => caretInNode(page), { message: `Escape left the caret in the ${what}` })
        .toBe(false);
    }
  });
});

/** Opens the Conversation outline of `seeded` at the address of its callout's block, as a
 *  followed link to that block opens it, and waits until the load has gone quiet. The address's
 *  landing leaves the focus on the callout's row, and keeps it there until the reader acts. */
async function openOutlineAtAddress(page: Page, seeded: PressesSeed): Promise<void> {
  const load = watchApiRequests(page);
  await gotoIssue(page, `/issues/${seeded.key}/conversation#b-${CALLOUT.block}`);
  await expectOpeningLanded(page);
  await expectLoadSettled(load);
}

// R9: on the Conversation outline opened at the address of a block, a press on the words of
// another row puts the caret in the word pressed and keeps the page where it stands: the editor
// the press opens draws the whole document, the addressed block among it, and follows no address
// as it is drawn. Read at 1440 px with the mouse and at 390 px with a finger, once the page has
// stopped moving.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, one load of the outline read
// once it has gone quiet, and one press read once the page has stopped moving.
test("a press on the Conversation outline opened at a block's address keeps the page where it stands @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    await openOutlineAtAddress(page, seeded);
    const statement = nodeRow(page, seeded.pressed.statement).first();
    const { at, word } = PRESSED.statement;
    const point = await wordPoint(page, statement, PRESSED.statement, "statement");
    const before = await settledScrollTop(page);
    await pressAt(page, point, phone);
    await expect
      .poll(() => caretWord(page, "selection"), {
        message: `a press ${at} characters into "${word}" of the statement put the caret elsewhere`,
      })
      .toEqual({ offset: at, word });
    const moved = (await settledScrollTop(page)) - before;
    expect(
      Math.abs(moved),
      `a press on the statement's words, on the outline opened at a block's address, moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), { message: "Escape left the caret in the statement" })
      .toBe(false);
  });
});

// R9: Enter on a row of the Conversation outline opened at the address of a block puts the caret
// in the row's block and keeps the page where it stands, as a press does: the row's editor
// follows no address as it is drawn. The row is brought to the middle of the screen and given the
// focus first, and the page is read once it has stopped moving, before Enter and after it.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, one load of the outline read
// once it has gone quiet, and one Enter read once the page has stopped moving.
test("Enter on a row of the Conversation outline opened at a block's address keeps the page where it stands @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    await openOutlineAtAddress(page, seeded);
    const statement = nodeRow(page, seeded.pressed.statement).first();
    await statement.evaluate((row) => row.scrollIntoView({ block: "center" }));
    await statement.focus();
    await expect(statement, "the statement's row takes no focus").toBeFocused();
    const before = await settledScrollTop(page);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretInRowBlock(page, PRESSED.statement.block), {
        message: "Enter on the statement's row put no caret in its block",
      })
      .toBe(true);
    const moved = (await settledScrollTop(page)) - before;
    expect(
      Math.abs(moved),
      `Enter on the statement's row, on the outline opened at a block's address, moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), { message: "Escape left the caret in the statement" })
      .toBe(false);
  });
});

// R9: a row's editor follows no change of the address made after it binds either: on the
// Conversation outline opened at the address of a block, a press opens a statement's editor with
// the caret in the word pressed, and then the address changes to another block of the same
// document, the statement whose words link another issue, by a `hashchange` the router does not
// navigate on (`history.replaceState`, then the event), which only the row editor's own listener
// hears (`ProofDocument.tsx`'s `follow`). The caret stays in the word it was put in, in the
// edited block, and the page stays where it stood. An assignment to `location.hash` is a
// followed link: the view lands on the newly addressed row, as R9 says, and the editing ends.
// Read at 1440 px with the mouse and at 390 px with a finger, once the page has stopped moving.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, one load of the outline read
// once it has gone quiet, a press, and a change of the address, each read once the page has
// stopped moving.
test("a row's editor opened at a block's address follows no later change of the address @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    await openOutlineAtAddress(page, seeded);
    const statement = nodeRow(page, seeded.pressed.statement).first();
    const { at, word } = PRESSED.statement;
    await pressAt(page, await wordPoint(page, statement, PRESSED.statement, "statement"), phone);
    await expect
      .poll(() => caretWord(page, "selection"), {
        message: `a press ${at} characters into "${word}" of the statement put the caret elsewhere`,
      })
      .toEqual({ offset: at, word });
    const before = await settledScrollTop(page);
    await page.evaluate((block) => {
      const from = window.location.href;
      window.history.replaceState(window.history.state, "", `#b-${block}`);
      window.dispatchEvent(
        new HashChangeEvent("hashchange", { newURL: window.location.href, oldURL: from })
      );
    }, LINKING.statement);
    await expect
      .poll(() => page.evaluate(() => window.location.hash), {
        message: "the address did not change to the other statement",
      })
      .toBe(`#b-${LINKING.statement}`);
    const moved = (await settledScrollTop(page)) - before;
    expect(
      await caretInRowBlock(page, PRESSED.statement.block),
      "a later change of the address took the caret out of the edited block"
    ).toBe(true);
    expect(
      await caretWord(page, "selection"),
      "a later change of the address moved the caret in the edited block"
    ).toEqual({ offset: at, word });
    expect(
      Math.abs(moved),
      `a later change of the address, with a row's editor open, moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInNode(page), { message: "Escape left the caret in the statement" })
      .toBe(false);
  });
});

/** The block a press near its document's end is made on: the one statement of a spec that holds
 *  nothing else but its summary, the last statement of a longer spec, and the one task of a plan,
 *  which the Plan view's steps draw. */
const NEAR_END = {
  last: { at: 2, block: "r-last", word: "longer", words: "The last statement of the longer spec." },
  only: { at: 3, block: "r-only", word: "statement", words: "One statement of the issue." },
  task: { at: 2, block: "t-only", word: "task", words: "One task of the plan." },
} as const satisfies Record<string, PressedWords>;

interface NearEndSeed {
  /** The keys of the three issues: by the statement of `NEAR_END` each holds, and the one whose
   *  decisions document opens with `DECISION` and whose plan holds the task `NEAR_END.task`. */
  readonly keys: { readonly last: string; readonly only: string; readonly start: string };
  /** The node ids of the two statements and of the task. */
  readonly pressed: { readonly last: string; readonly only: string; readonly task: string };
}

/** Three issues: two with a spec that opens with its summary, one whose spec holds only the
 *  statement `NEAR_END.only` after it and one whose spec holds eight statements more before the
 *  statement `NEAR_END.last`, and one whose decisions document holds the one decision
 *  `DECISION`, its first block, and whose plan holds the one task `NEAR_END.task`. */
async function seedNearEnd(): Promise<NearEndSeed> {
  await createProject({ key: PROJECT, name: "Acme" });
  const summary = ":::callout{#memo}\nA press near a spec's end keeps the caret's line.\n:::\n\n";
  const only = await createIssue({
    force: true,
    project: PROJECT,
    spec: `${summary}:::requirement{#${NEAR_END.only.block}}\n${NEAR_END.only.words}\n:::\n`,
    title: "A spec of one statement",
  });
  const earlier = Array.from(
    { length: 8 },
    (_, index) =>
      `:::requirement{#r-${index + 1}}\nStatement ${index + 1} stands above the last one.\n:::\n\n`
  ).join("");
  const last = await createIssue({
    force: true,
    project: PROJECT,
    spec: `${summary}${earlier}:::requirement{#${NEAR_END.last.block}}\n${NEAR_END.last.words}\n:::\n`,
    title: "A longer spec",
  });
  const start = await createIssue({
    force: true,
    project: PROJECT,
    spec: ":::requirement{#r-one}\nOne statement of the issue.\n:::\n",
    title: "A decision at its document's start",
  });
  await createIssueArtifact(start.key, {
    content: `## ${DECISION.heading}\n\n${DECISION.pressed.words}\n`,
    name: "decisions.md",
  });
  const plan = await createIssueArtifact(start.key, {
    content: `How the press is built.\n\n:::plan_task{#${NEAR_END.task.block}}\n${NEAR_END.task.words}\n:::\n`,
    name: "plan.md",
  });
  return {
    keys: { last: last.key, only: only.key, start: start.key },
    pressed: {
      last: blockNodeId(
        (await getArtifact(last.primary_artifact_id ?? "")).slug,
        NEAR_END.last.block
      ),
      only: blockNodeId(
        (await getArtifact(only.primary_artifact_id ?? "")).slug,
        NEAR_END.only.block
      ),
      task: blockNodeId(plan.artifact.slug, NEAR_END.task.block),
    },
  };
}

/** The caret's line on the screen, with the box of the row's editor it stands in, read once it
 *  has stood still for five frames running, as `settledPoint` reads a point; null while the caret
 *  stands in no row's editor. Read in the page. */
function settledCaretLine(page: Page): Promise<{
  readonly bottom: number;
  readonly boxBottom: number;
  readonly boxTop: number;
  readonly top: number;
} | null> {
  return page.evaluate(async () => {
    const read = () => {
      const selection = window.getSelection();
      if (selection === null || selection.rangeCount === 0) return null;
      const line = selection.getRangeAt(0).getClientRects()[0];
      const box = selection.anchorNode?.parentElement
        ?.closest("[data-node-row] [data-editor-box]")
        ?.getBoundingClientRect();
      if (line === undefined || box === undefined) return null;
      return { bottom: line.bottom, boxBottom: box.bottom, boxTop: box.top, top: line.top };
    };
    let last = read();
    for (let still = 0, frames = 0; still < 5 && frames < 200; frames++) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      setTimeout(drawn.resolve, 100);
      await drawn.promise;
      const now = read();
      still = now !== null && last !== null && now.top === last.top ? still + 1 : 0;
      last = now;
    }
    return last;
  });
}

// R10: a press puts the caret's line at the height of the press, within 1 px, also on a block
// near its document's end or its start, where the editor's box cannot scroll the block that far:
// the box gives the room the scroll needs, and the page does not move. Read in each view of R1
// and R8: in the Spec view on the one statement of a spec that holds nothing else but its
// summary and on the last statement of a longer spec, where the box holds too little below the
// block; in the Conversation outline on a decision that opens its decisions document, pressed on
// the paragraph under its heading, where the caret goes to the end of the heading, which the
// editor draws above the press with nothing above it to scroll; and in the Plan view's steps on
// the one task of a plan. At 1440 px with the mouse and at 390 px with a finger, each pressed
// once the page has stopped moving.
// SLOW(>=2s): three issues seeded with a spec each, four loads of the page read once each has
// gone quiet, and four presses, each read once the page has stopped moving.
test("a press near its document's start or end keeps the caret's line at the press @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedNearEnd, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    const heading = DECISION.heading.slice(DECISION.heading.lastIndexOf(" ") + 1);
    for (const { caret, path, pressed, row, steps = false, what } of [
      {
        caret: { offset: NEAR_END.only.at, word: NEAR_END.only.word },
        path: presetPath(seeded.keys.only, "spec"),
        pressed: NEAR_END.only,
        row: page.locator(`[data-spec-statement][data-node-id="${seeded.pressed.only}"]`),
        what: "one statement",
      },
      {
        caret: { offset: NEAR_END.last.at, word: NEAR_END.last.word },
        path: presetPath(seeded.keys.last, "spec"),
        pressed: NEAR_END.last,
        row: page.locator(`[data-spec-statement][data-node-id="${seeded.pressed.last}"]`),
        what: "last statement",
      },
      {
        caret: { offset: heading.length, word: heading },
        path: `/issues/${seeded.keys.start}/conversation`,
        pressed: DECISION.pressed,
        row: page
          .locator('[data-node-row][data-node-type="decision"]')
          .filter({ hasText: DECISION.heading })
          .first(),
        what: "decision",
      },
      {
        caret: { offset: NEAR_END.task.at, word: NEAR_END.task.word },
        path: presetPath(seeded.keys.start, "plan"),
        pressed: NEAR_END.task,
        row: planBody(page).locator(`[data-node-row][data-node-id="${seeded.pressed.task}"]`),
        steps: true,
        what: "task",
      },
    ]) {
      const load = watchApiRequests(page);
      await gotoIssue(page, path);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expectLoadSettled(load);
      if (steps) {
        await planView(page, "steps").click();
        await expect(
          planView(page, "steps"),
          "the Plan view does not draw its steps"
        ).toHaveAttribute("aria-pressed", "true");
      }
      await focusThePage(page);
      const at = await wordPoint(page, row, pressed, what);
      const before = await settledScrollTop(page);
      // The height the page hears the press at, which a click gives in whole pixels.
      await page.evaluate(() => {
        window.addEventListener("click", (event) => Reflect.set(window, "pressY", event.clientY), {
          capture: true,
          once: true,
        });
      });
      await pressAt(page, at, phone);
      await expect
        .poll(() => caretWord(page, "selection"), {
          message: `a press ${pressed.at} characters into "${pressed.word}" of the ${what} put the caret elsewhere`,
        })
        .toEqual(caret);
      const pressY = await page.evaluate(() => {
        const heard: unknown = Reflect.get(window, "pressY");
        return typeof heard === "number" ? heard : Number.NaN;
      });
      const line = await settledCaretLine(page);
      expect(line, `a press on the ${what} put the caret in no row's editor`).not.toBeNull();
      const { bottom = 0, boxBottom = 0, boxTop = 0, top = 0 } = line ?? {};
      expect(
        Math.abs((top + bottom) / 2 - pressY),
        `a press on the ${what} heard at ${pressY} px puts the caret's line from ${top} to ${bottom} px`
      ).toBeLessThanOrEqual(1);
      expect(
        top >= boxTop && bottom <= boxBottom,
        `the caret's line, from ${top} to ${bottom} px, is outside the editor's box, from ${boxTop} to ${boxBottom} px`
      ).toBe(true);
      const moved = (await settledScrollTop(page)) - before;
      expect(
        Math.abs(moved),
        `a press on the ${what}'s words moves the page ${moved} px`
      ).toBeLessThanOrEqual(1);
      await page.keyboard.press("Escape");
      await expect
        .poll(() => caretInNode(page), { message: `Escape left the caret in the ${what}` })
        .toBe(false);
    }
  });
});

// R8: a press on a word of a row's code block or of its table opens the row's editor, and a
// reader's act that comes before the editor draws - a turn of the wheel at 1440 px, a swipe of a
// finger at 390 px - does not end that editing: the caret still goes in where the press landed
// once the editor draws. The press lands on a scroller that takes the focus of a press, which
// the stage then takes out of the page. The row holds the editor's document socket (`/ws/doc/`)
// until the act is made, so the act stands in that window on every run.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, two loads of the outline read
// once each has gone quiet, and two presses, each with an act before the editor draws.
test("a press on a row's code block or table keeps its editing through an act before the editor draws @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    // While `held` is set, the document socket the page opens next waits until it is resolved.
    // The two members the row uses, since ES2022's lib, which the package's type check reads,
    // names no `PromiseWithResolvers`.
    let held: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;
    let waiting = false;
    await page.routeWebSocket(/\/ws\/doc\//u, async (route) => {
      if (held !== undefined) {
        waiting = true;
        await held.promise;
      }
      connect(route);
    });
    for (const [pressed, what] of [
      [CALLOUT.code, "callout's code block"],
      [CALLOUT.cell, "callout's table"],
    ] as const) {
      const load = watchApiRequests(page);
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expectLoadSettled(load);
      await focusThePage(page);
      const callout = nodeRow(page, seeded.pressed.callout).first();
      const at = await wordPoint(page, callout, pressed, what);
      held = Promise.withResolvers<void>();
      waiting = false;
      try {
        await pressAt(page, at, phone);
        await expect
          .poll(() => waiting, { message: `a press on the ${what} opened no document socket` })
          .toBe(true);
        expect(await caretInNode(page), `the ${what}'s editor drew before the act`).toBe(false);
        if (phone) {
          const touch = await page.context().newCDPSession(page);
          const from = { x: at.x, y: at.y + 60 };
          await touch.send("Input.dispatchTouchEvent", { touchPoints: [from], type: "touchStart" });
          await touch.send("Input.dispatchTouchEvent", {
            touchPoints: [{ x: from.x, y: from.y - 40 }],
            type: "touchMove",
          });
          await touch.send("Input.dispatchTouchEvent", { touchPoints: [], type: "touchEnd" });
          await touch.detach();
        } else {
          await page.mouse.wheel(0, 40);
        }
      } finally {
        held.resolve();
        held = undefined;
      }
      await expect
        .poll(() => caretWord(page, "selection"), {
          message: `an act before the ${what}'s editor drew ended the editing a press on it opened`,
        })
        .toEqual({ offset: pressed.at, word: pressed.word });
      await page.keyboard.press("Escape");
      await expect
        .poll(() => caretInNode(page), { message: `Escape left the caret in the ${what}` })
        .toBe(false);
    }
  });
});

/** One frame read from a press or Enter on a row until its editor holds the caret: how long after
 *  the reading started, the top of the pressed word where the row draws it in sight (null where it
 *  draws it nowhere), the tops of the row and of the row after it, the page's scroll offset,
 *  whether the row draws its focused look (`pageFocusedRow`), and whether the caret stands in the
 *  row's block of its editor. */
interface EditFrame {
  readonly caret: boolean;
  readonly focused: boolean;
  readonly next: number | null;
  readonly row: number;
  readonly scroll: number;
  readonly t: number;
  readonly word: number | null;
}

/** Reads every animation frame from `act` - a press or Enter on `row` - until the caret stands in
 *  `pressed.block` of the row's editor, or for 5 s: the frame before the act, and each frame
 *  after it to the first that holds the caret. A word drawn where nothing can see it - the
 *  editor's text while what holds it is hidden or clear - is drawn nowhere. Read in the page. */
async function framesOfEdit(
  page: Page,
  row: Locator,
  pressed: PressedWords,
  act: () => Promise<void>
): Promise<{ readonly before: EditFrame; readonly frames: readonly EditFrame[] }> {
  await row.evaluate(
    (element, { block, focusedLook, word }) => {
      const next = [...document.querySelectorAll("[data-node-row]")].find(
        (other) =>
          !element.contains(other) &&
          !other.contains(element) &&
          (element.compareDocumentPosition(other) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
      );
      const wordTop = (): number | null => {
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
          const found = ` ${text.textContent ?? ""} `.indexOf(` ${word} `);
          const parent = text.parentElement;
          const seen = parent?.checkVisibility({ opacityProperty: true, visibilityProperty: true });
          if (found < 0 || parent === null || seen !== true) {
            continue;
          }
          const range = document.createRange();
          range.setStart(text, found);
          range.setEnd(text, found + word.length);
          const box = range.getBoundingClientRect();
          if (box.width > 0 && box.height > 0) return box.top;
        }
        return null;
      };
      const start = performance.now();
      const read = () => {
        const anchor = window.getSelection()?.anchorNode ?? null;
        const editable = document.activeElement?.closest('[contenteditable="true"]') ?? null;
        return {
          caret:
            editable !== null &&
            element.contains(editable) &&
            editable.querySelector(`[data-block-id="${block}"]`)?.contains(anchor) === true,
          focused:
            element.classList.contains(focusedLook) ||
            element.querySelector(`.${CSS.escape(focusedLook)}`) !== null,
          next: next === undefined ? null : next.getBoundingClientRect().top,
          row: element.getBoundingClientRect().top,
          scroll: document.scrollingElement?.scrollTop ?? 0,
          t: Math.round(performance.now() - start),
          word: wordTop(),
        };
      };
      const frames = [read()];
      Reflect.set(window, "editFrames", frames);
      const step = () => {
        const frame = read();
        frames.push(frame);
        if (!frame.caret && performance.now() - start < 5000) requestAnimationFrame(step);
      };
      requestAnimationFrame(step);
    },
    { block: pressed.block, focusedLook: pageFocusedRow.split(" ")[0] ?? "", word: pressed.word }
  );
  const read = () =>
    page.evaluate(() => {
      const frames: unknown = Reflect.get(window, "editFrames");
      return Array.isArray(frames) ? (frames as EditFrame[]) : [];
    });
  const before = (await read())[0];
  if (before === undefined) throw new Error("no frame was read before the act");
  await act();
  await expect
    .poll(async () => {
      const last = (await read()).at(-1);
      return last !== undefined && (last.caret || last.t >= 5000);
    })
    .toBe(true);
  return { before, frames: (await read()).filter((frame) => frame.t > before.t) };
}

/** What moved in `frames` before the first that holds the caret, against `before`: each frame in
 *  which the pressed words are drawn nowhere or off where they stood, the row moved, the page
 *  scrolled, or the row after it moved - once the row draws its focused look, from where it stood
 *  as that look was first drawn - by more than 1 px. The look a row draws under its words as it
 *  takes the focus - an outline row's body, acts and margin - is the press's own change, which a
 *  press on a row that takes no caret makes as well (R8). Empty where nothing moved and the editor
 *  put the caret in. */
function movedBeforeTheDraw(before: EditFrame, frames: readonly EditFrame[]): readonly string[] {
  const drawn = frames.findIndex((frame) => frame.caret);
  const moved: string[] =
    drawn < 0 ? ["the editor put no caret in the row's block within 5 s"] : [];
  const off = (now: number | null, then: number | null) =>
    now === null || then === null ? now !== then : Math.abs(now - then) > 1;
  const looked = before.focused ? before : frames.find((frame) => frame.focused);
  for (const frame of frames.slice(0, drawn < 0 ? undefined : drawn)) {
    const at = `${frame.t - before.t} ms after the act`;
    if (frame.word === null) moved.push(`${at}: the pressed words are drawn nowhere`);
    else if (off(frame.word, before.word)) {
      moved.push(`${at}: the pressed words stand at ${frame.word} px, not ${before.word} px`);
    }
    if (off(frame.row, before.row)) moved.push(`${at}: the row moved to ${frame.row} px`);
    if (off(frame.scroll, before.scroll)) {
      moved.push(`${at}: the page scrolled from ${before.scroll} to ${frame.scroll}`);
    }
    const stood = frame.focused && looked !== undefined ? looked : before;
    if (off(frame.next, stood.next)) {
      moved.push(`${at}: the row after it moved from ${stood.next} px to ${frame.next} px`);
    }
  }
  return moved;
}

// R10: from a press on a row's words until its editor has drawn, the pressed words stay drawn
// where they stand, and neither the row, nor the row after it, nor the page moves, in any frame;
// after the draw, the caret's line stands at the height of the press. The editor a press opens
// is mounted afresh for each press, and reads its document from the room before it draws (the
// stage, `document-stage.tsx`), so every press has those frames. Read in each animation frame,
// on six presses each in the Spec view and in the Conversation outline, at 1440 px with the mouse
// and at 390 px with a finger. At 390 px, one press and one Enter are made on the outline row
// whose top stands just under what stays at the top of the page, where a row that drew its words
// nowhere for those frames let the page scroll by itself (the tester's finding). In each view, one
// more press is ended by an Escape before the editor draws, which leaves no copy of the words.
// SLOW(>=2s): an issue seeded with a spec, a plan and a comment, two loads of the page read once
// each has gone quiet, sixteen presses and one Enter, each read in every frame or once the page
// has stopped moving.
test("a press keeps the pressed words and the page still until the editor draws, and the caret's line at the press @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const phone = testInfo.project.name === "iphone";
  await phase(browser, seedPresses, async (page, seeded) => {
    await page.setViewportSize(phone ? PHONE : DESKTOP);
    // Where the editor never draws, as after an Escape that the page hears before the draw, the
    // row is drawn as it was and no copy of its words is left on the page. The Escape is sent in
    // the first frame after the press's commit has taken the row's words down for the editor,
    // which comes before the editor has read its document from the room and drawn it.
    const escapeBeforeTheDraw = async (row: Locator, view: string) => {
      const at = await wordPoint(page, row, PRESSED.statement, `statement in the ${view}`);
      await row.evaluate((element, { block, word }) => {
        // The row's own words, which no copy of them holds.
        const words = () =>
          [...element.querySelectorAll("[data-node-words]")].find(
            (one) => one.closest("[inert]") === null
          );
        const watch = new MutationObserver(() => {
          if (words()?.textContent?.includes(word) === true) return;
          watch.disconnect();
          requestAnimationFrame(() => {
            const drawn = element.querySelector(
              `[contenteditable="true"] [data-block-id="${CSS.escape(block)}"]`
            );
            Reflect.set(window, "drawnAtEscape", drawn !== null);
            document.activeElement?.dispatchEvent(
              new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Escape" })
            );
          });
        });
        watch.observe(element, { characterData: true, childList: true, subtree: true });
      }, PRESSED.statement);
      await pressAt(page, at, phone);
      await expect
        .poll(() => page.evaluate(() => Reflect.get(window, "drawnAtEscape")), {
          message: `the press in the ${view} took the row's words down for its editor`,
        })
        .not.toBeUndefined();
      expect(
        await page.evaluate(() => Reflect.get(window, "drawnAtEscape")),
        `the Escape in the ${view} was sent before the editor drew`
      ).toBe(false);
      // The editor would have drawn by now had the Escape not ended the editing.
      await page.waitForTimeout(1500);
      await settledScrollTop(page);
      expect(
        await row.evaluate((element) => ({
          copies: element.querySelectorAll("[inert]").length,
          drawn: element.querySelectorAll("[data-node-words]").length,
          editor: element.querySelector('[contenteditable="true"]') !== null,
          unseen: [...element.querySelectorAll<HTMLElement>("[style]")].some(
            (one) => one.style.opacity === "0"
          ),
        })),
        `the row in the ${view} after an Escape before the draw`
      ).toEqual({ copies: 0, drawn: 1, editor: false, unseen: false });
      expect(await caretInNode(page), `the Escape in the ${view} left the caret`).toBe(false);
      await wordPoint(page, row, PRESSED.statement, `statement in the ${view} after the Escape`);
      await page.evaluate(() => Reflect.deleteProperty(window, "drawnAtEscape"));
    };
    const press = async (row: Locator, pressed: PressedWords, what: string, placed = false) => {
      const at = await wordPoint(page, row, pressed, what, placed);
      const scrolled = await settledScrollTop(page);
      await page.evaluate(() => {
        window.addEventListener("click", (event) => Reflect.set(window, "pressY", event.clientY), {
          capture: true,
          once: true,
        });
      });
      const { before, frames } = await framesOfEdit(page, row, pressed, () =>
        pressAt(page, at, phone)
      );
      expect(movedBeforeTheDraw(before, frames), `a press on the ${what} moved`).toEqual([]);
      const pressY = await page.evaluate(() => {
        const heard: unknown = Reflect.get(window, "pressY");
        return typeof heard === "number" ? heard : Number.NaN;
      });
      const line = await settledCaretLine(page);
      const { bottom = 0, top = 0 } = line ?? {};
      expect(
        Math.abs((top + bottom) / 2 - pressY),
        `a press on the ${what} heard at ${pressY} px leaves the caret's line from ${top} to ${bottom} px`
      ).toBeLessThanOrEqual(1);
      const moved = (await settledScrollTop(page)) - scrolled;
      expect(
        Math.abs(moved),
        `a press on the ${what} moves the page ${moved} px`
      ).toBeLessThanOrEqual(1);
      await page.keyboard.press("Escape");
      await expect
        .poll(() => caretInNode(page), { message: `Escape left the caret in the ${what}` })
        .toBe(false);
    };
    for (const [view, path] of [
      ["Spec view", presetPath(seeded.key, "spec")],
      ["outline", `/issues/${seeded.key}/conversation`],
    ] as const) {
      const load = watchApiRequests(page);
      await gotoIssue(page, path);
      await expectIssuePageDrawn(page);
      await expectOpeningLanded(page);
      await expectLoadSettled(load);
      const row =
        view === "Spec view"
          ? page.locator(`[data-spec-statement][data-node-id="${seeded.pressed.statement}"]`)
          : nodeRow(page, seeded.pressed.statement).first();
      for (let count = 1; count <= 6; count++) {
        await focusThePage(page);
        await press(row, PRESSED.statement, `statement in the ${view}, press ${count} of 6`);
      }
      await focusThePage(page);
      await escapeBeforeTheDraw(row, view);
    }
    if (!phone) return;
    // The outline at the foot of the page, as the tester found it: the row of the outline whose
    // top stands first under what stays at the top of the page (the height the page keeps clear
    // of it, its `scroll-padding-top`), with the page at the end of its scroll, so a row drawn a
    // line shorter for a frame takes the page's end up with it.
    const underHead = async (): Promise<{
      readonly id: string;
      readonly pressed: PressedWords;
    }> => {
      await page.evaluate(() => window.scrollTo({ top: document.documentElement.scrollHeight }));
      await settledScrollTop(page);
      const found = await page.evaluate(() => {
        const stays = Number.parseFloat(
          getComputedStyle(document.documentElement).scrollPaddingTop
        );
        for (const row of document.querySelectorAll<HTMLElement>(
          "[data-node-row][data-editable]"
        )) {
          const text = row.querySelector("[data-node-words]")?.textContent ?? "";
          const word = text.split(/\s+/u).find((one) => /^[A-Za-z]{5,}$/u.test(one));
          const id = row.dataset.nodeId ?? "";
          if (
            row.getBoundingClientRect().top >= stays &&
            word !== undefined &&
            id.includes("#b-")
          ) {
            return { block: id.slice(id.indexOf("#b-") + 3), id, text, word };
          }
        }
        return undefined;
      });
      if (found === undefined) throw new Error("no row that takes a caret stands under the head");
      return {
        id: found.id,
        pressed: { at: 2, block: found.block, word: found.word, words: found.text },
      };
    };
    await focusThePage(page);
    const pressedUnder = await underHead();
    const under = nodeRow(page, pressedUnder.id).first();
    await press(under, pressedUnder.pressed, "outline row under the head", true);
    await under.focus();
    await expect(under, "the row under the head takes no focus").toBeFocused();
    await underHead();
    const scrolled = await settledScrollTop(page);
    const { before, frames } = await framesOfEdit(page, under, pressedUnder.pressed, () =>
      page.keyboard.press("Enter")
    );
    expect(
      movedBeforeTheDraw(before, frames),
      "Enter on the outline row under the head moved"
    ).toEqual([]);
    const moved = (await settledScrollTop(page)) - scrolled;
    expect(
      Math.abs(moved),
      `Enter on the outline row under the head moves the page ${moved} px`
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
  });
});
