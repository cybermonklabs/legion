/** @stack real the rows draw what the server stored and indexed - a document's blocks, the
 *  decisions read, a result, the one batched read of names - on the new page the reader's stored
 *  preference turns on */
import { DisplayTreeSchema } from "@legion/contracts";
import type { APIResponse, Locator, Page, Route } from "@playwright/test";

import type { Actor, IssueCoverage, IssueDecisions, ReferenceTargets } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { chipWords } from "../web/src/features/issue-page/node-row-chip";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  issueStatusWord,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { wordsOf } from "../web/src/features/refs/tree-fragment";
import { setLiveSessions } from "./agents";
import { createComment, deleteComment, getAsk, getIssue, listComments } from "./api";
import { nextFrames } from "./frames";
import { seedReviewList } from "./issue-layout-seed";
import {
  DESKTOP,
  type DrawnRow,
  drawnRows,
  expectRowGroups,
  expectRowLayouts,
  expectSeedDrawn,
  focusRow,
  focusThePage,
  LONG_ROWS,
  nodeRow,
  nodeRows,
  ONE_LINE_WORDS,
  openIssue,
  PHONE,
  PLANNER_TITLE,
  parentOfRow,
  phase,
  READER,
  type RowSeed,
  rowAct,
  rowBody,
  rowGroups,
  rowLayouts,
  rowMore,
  rowOf,
  rowWords,
  seedLongRows,
  seedRows,
  seedWideNote,
  unfoldEveryBranch,
  WIDE_NOTE_COLUMNS,
} from "./issue-page-g";
import { answerTo } from "./keyed-writes";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { assertPageFits, assertWhole } from "./unclipped";

// What this file's init script keeps on the page's window.
declare global {
  interface Window {
    /** The long row in the first view at each frame from the first it drew its words in. */
    __firstViewFrames?: FirstViewFrame[];
  }
}

/**
 * Part G of the new issue page, "A node's row": one node of an issue
 * drawn as one row of the approved design, in the new page's body, which draws the
 * conversation's rows with every branch unfolded until part I's outline replaces them. Each row
 * is one `check` block of part G's Verification document,
 * named by its `-g` string, and reads the page through `e2e/issue-page-g.ts`; every row unfolds
 * each folded branch before it reads, so it holds on part I's outline too.
 *
 * The rows are on the real stack: the page draws what the server stored and indexed - a
 * document's blocks, the decisions read, the batched names - and the new page is the reader's
 * own preference (`withIssuePage`).
 */

/** An address, the short form of one, or a slug, which no chip, author or tag draws (R4). */
function addressesOf(seeded: RowSeed): RegExp {
  return new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b|session:`, "u");
}

/** An author as a row's group draws it: the name and the `data-glyph` token of its shape. */
interface DrawnAuthor {
  readonly author: string;
  readonly shape: string;
}

/** The kinds of node the model holds no author for, whose rows draw none (R3, R5). A decision is
 *  none of them: its row draws who decided it, as the decisions read's entry names them. */
const AUTHORLESS: readonly string[] = ["check", "child_issue", "plan_task", "requirement"];

/** Each row that draws an author other than the one `stored` gives its node, or that draws one
 *  where its kind has none. A row of neither, which the seed gave no known author, is left out. */
function authorOffences(
  rows: readonly DrawnRow[],
  stored: ReadonlyMap<string, DrawnAuthor>
): string[] {
  return rows.flatMap((row) => {
    const want =
      stored.get(row.id ?? "") ?? (AUTHORLESS.includes(row.type ?? "") ? null : undefined);
    if (want === undefined) return [];
    const drawn = row.author === null ? null : { author: row.author, shape: row.authorShape };
    return JSON.stringify(drawn) === JSON.stringify(want)
      ? []
      : [`the ${row.type} ${row.id} draws ${JSON.stringify(drawn)}, not ${JSON.stringify(want)}`];
  });
}

/** How many rendering frames the page's writer goes on looking for its field in after a Reply or
 *  an Answer (`DRAWING_FRAMES` in `outline-writer.tsx`: ten after the first), and one more. */
const WRITER_FRAMES = 12;

/** Waits out those frames, two at a time. */
async function writerFramesPass(page: Page): Promise<void> {
  for (let passed = 0; passed < WRITER_FRAMES; passed += 2) await nextFrames(page);
}

// c-row-layout: every row at both widths, read off the page's own layout (R1, R4, R5, R8).
// SLOW(>=2s): a seeded issue of every kind of node, loaded at two widths with each load waited
// out to a 1.5 s quiet window, a third load read row by row, and a picture opened.
test("a node draws its kind at the right of its row and every node starts at one left edge @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedRows, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize(size);
      const settling = watchApiRequests(page);
      await openIssue(page, seeded.key);
      await expectLoadSettled(settling);
      const where = `the conversation at ${size.width} px`;
      if (size.width === PHONE.width) {
        // The outline's load puts the focus on the first question that waits on the reader, in
        // the outline's order, and holds its row on screen: the seed holds two such.
        const waiting = [seeded.waitingLong, seeded.openQuestion];
        const first = (await drawnRows(page)).find((row) => waiting.includes(row.id ?? ""));
        expect(first, `${where} draws no question that waits on the reader`).toBeDefined();
        const question = first?.id ?? "";
        await expect(
          nodeRow(page, question).first(),
          `${where} does not focus that question at load`
        ).toBeFocused();
        // A waiting question's words are drawn whole and the focused row draws its body, so the
        // row of the seed's 160 words is taller than the screen, which holds it from its top: at
        // or below what stays at the top of the screen (the view row, at 390 px) and above the
        // screen's foot. Read against the window's top alone, a row under that band passed.
        await expect
          .poll(
            async () => {
              const row = nodeRow(page, question).first();
              const below = await belowWhatStays(row);
              const top = (await row.boundingBox())?.y;
              return below !== undefined && below >= 0 && top !== undefined && top < size.height;
            },
            {
              message: `${where} holds the top of that question's row under what stays at the top or off screen`,
            }
          )
          .toBe(true);
      }
      await expectSeedDrawn(page, seeded);
      await expect
        .poll(() => nodeRows(page).count(), { message: `${where} draws no row` })
        .toBeGreaterThan(0);
      const layouts = await rowLayouts(page, seeded.slugs.spec);
      expectRowLayouts(layouts, where, true, size.width);
      // Decision 246: the spec's requirement is a statement and the requirement inside the
      // plan's decision is a block, so the view draws a bullet of each colour, each on its own
      // row, for the check above to read.
      expect(
        layouts
          .filter((row) => row.type === "requirement" && !row.context)
          .map((row) => [row.id, row.statement]),
        `${where} draws no statement beside a requirement of another document`
      ).toEqual(
        expect.arrayContaining([
          [`${seeded.slugs.spec}#b-r-one`, true],
          [`${seeded.slugs.plan}#b-r1`, false],
        ])
      );
      expectRowGroups(await rowGroups(page), where, size.width, addressesOf(seeded));
      // R17 of the root, F17: the rows name what their words cite from the one batched read.
      expect(
        settling.requests
          .map((request) => request.path)
          .filter(
            (path) =>
              path.includes(`/issues/${seeded.child}/summary`) || path.includes("/issues/UTF-16")
          ),
        `${where}: a row reads a target of its own for a reference its words cite`
      ).toEqual([]);
    }

    await page.setViewportSize(DESKTOP);
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    const rows = await drawnRows(page);
    // No row for the issue, which the header names (R8).
    expect(
      rows.filter((row) => row.type === "issue"),
      "the body draws the issue's own row"
    ).toEqual([]);
    // A one-line statement with no state is 29 px tall at 1440 px (R1).
    const oneLine = (await rowLayouts(page, seeded.slugs.spec)).find(
      (row) => row.id === `${seeded.slugs.spec}#b-r-one`
    );
    expect(
      oneLine?.height ?? 1e6,
      "the one-line statement is taller than 29 px"
    ).toBeLessThanOrEqual(29);

    // A child: its status, what blocks it and who holds it, and no author (R5). Its status word
    // stands before its title, with its key and its status mark (`ChildIssueLead`; the triage's
    // item 54), where it stood first among the facts after the title before. The mark names the
    // status too, in its own `title`, so the read takes the word the unit draws in letters: the
    // page's own words beside the mark and the key.
    const child = nodeRow(page, seeded.child).first();
    const facts = child.locator("[data-child-facts]");
    await expect(
      child.locator("[data-child-lead] > [data-page-chrome]"),
      "the child's row draws no status word before its title"
    ).toContainText(issueStatusWord((await getIssue(seeded.child)).status));
    await expect(facts).toContainText(seeded.blocker);
    await expect(facts).toContainText(PROPERTY_LABELS.blocked_by);
    await expect(facts.locator("a", { hasText: seeded.blocker })).toHaveCount(1);
    await expect(
      facts.locator("[data-child-holder]"),
      "the child's holder is drawn in a link"
    ).not.toContainText("session:");
    await expect(
      facts.locator("[data-child-holder] a"),
      "the child's holder is a link"
    ).toHaveCount(0);
    await expect(child.locator("[data-node-margin] [data-node-author]")).toHaveCount(0);

    // `r-cites`: the document it cites by the page's word, the child it cites by its status mark
    // and its key, its title in its accessible name, among its bold words and its two paragraphs
    // (R4, F14).
    const cites = nodeRow(page, `${seeded.slugs.spec}#b-r-cites`).first();
    await expect(cites.locator("a[data-row-chip]").first()).toHaveText(NODE_TYPE_NAMES.document);
    await expect(rowWords(cites)).not.toContainText("notes.md");
    await expectIssueReference(
      cites.locator(`a[data-row-reference="dispatch://${seeded.child}"]`),
      {
        key: seeded.child,
        status: "triage",
        title: seeded.childTitle,
      }
    );
    await expect(rowWords(cites).locator("strong")).toHaveCount(1);
    await expect(rowWords(cites).locator("p")).toHaveCount(2);

    // `r-ties`: its words cite r-one's block by its address, which they draw as a chip in place
    // naming r-one by its first words, with no source line, no mark and no address (R4).
    const ties = rowWords(nodeRow(page, `${seeded.slugs.spec}#b-r-ties`).first());
    await expect(ties.locator("a[data-row-chip]")).toHaveCount(1);
    await expect(ties.locator("a[data-row-chip]")).toHaveText(ONE_LINE_WORDS);
    for (const source of [":::", "**", "dispatch://"]) {
      await expect(ties, `r-ties' words draw "${source}"`).not.toContainText(source);
    }

    // The needs chip names its target by its first words, with no mark of markdown (F18).
    const needs = nodeRow(page, `${seeded.slugs.plan}#b-t2`).first().locator("[data-node-chip]");
    await expect(needs, "t2 draws other than its one needs chip").toHaveCount(1);
    await expect(needs.locator("[data-chip-name]")).toHaveText(/^1\. Stand/u);
    await expect(needs, "the needs chip draws a mark of markdown").not.toHaveText(/[*\\]/u);

    // The decision that quotes a typed block draws none of its source, and its reference is a
    // chip in place, which names r-one by its first words (F20).
    const raw = rowOf(rows, seeded.raw);
    expect(raw?.text ?? ":::", "the decision draws a typed block's source").not.toContain(":::");
    expect(raw?.text ?? "dispatch://", "the decision draws an address").not.toContain(
      "dispatch://"
    );
    const rawChip = rowWords(nodeRow(page, seeded.raw).first()).locator("a[data-row-chip]");
    await expect(rawChip).toHaveCount(1);
    await expect(rawChip).toHaveText(ONE_LINE_WORDS);

    // A chip in a node's words names its target in plain words, as the chip at the end of the
    // words does: the unsure decision cites t1, whose words are bold and open on "1\." (R4, F18).
    const cited = rowWords(nodeRow(page, seeded.unsure).first()).locator("a[data-row-chip]");
    await expect(cited).toHaveCount(1);
    await expect(cited).toHaveText(/^1\. Stand/u);
    await expect(cited, "a chip in a decision's words draws a mark of markdown").not.toHaveText(
      /[*\\]/u
    );

    // An agent's link and a word that only looks like a key (R4).
    const linked = nodeRow(page, seeded.linked).first();
    await expect(linked.locator("a", { hasText: "UTF-16" })).toHaveCount(0);
    await expect(rowWords(linked)).toContainText("in UTF-16.");

    // A picture is 84 px tall, and a press opens it whole (R4).
    const picture = nodeRow(page, seeded.pictured).first().locator("[data-node-words] img");
    await expect(picture).toBeVisible();
    expect(
      Math.round((await picture.boundingBox())?.height ?? 0),
      "the picture is not 84 px tall"
    ).toBe(84);
    await picture.click();
    await expect(
      page.locator("dialog[open] img"),
      "a press does not open the picture whole"
    ).toBeVisible();
    await page.keyboard.press("Escape");

    // A fold control folds its branch to one line with its count, and a second press unfolds it.
    // The row is named by its node's id: a locator that filters on `aria-expanded` would move to
    // the next unfolded row once this one folds.
    const unfolded = await nodeRows(page)
      .filter({ has: page.locator(':scope[aria-expanded="true"]') })
      .first()
      .getAttribute("data-node-id");
    expect(unfolded, "no row holds an unfolded branch").not.toBeNull();
    const parent = nodeRow(page, unfolded ?? "").first();
    await parent.locator("button[data-node-bullet]").click();
    await expect(parent).toHaveAttribute("aria-expanded", "false");
    await expect(parent.locator("[data-node-count]")).toHaveCount(1);
    // The press takes no focus, so the folded row draws its one line and not its words whole.
    await expect(
      parent.locator("[data-node-first-line]"),
      "the folded branch is not drawn on one line"
    ).toHaveCount(1);
    await parent.locator("button[data-node-bullet]").click();
    await expect(parent).toHaveAttribute("aria-expanded", "true");

    // At 390 px a focused comment's Reply is under 44 px (R1).
    await page.setViewportSize(PHONE);
    const comment = await focusRow(page, seeded.comment);
    expect((await rowAct(comment, "reply").boundingBox())?.height ?? 1e6).toBeLessThan(44);
  });
});

/** How far `row`'s top stands below the bottom of the band that stays at the top of the screen
 *  above the rows, in CSS pixels: the view row at 390 px, the sticky box that holds the view
 *  controls (`[data-filter-row]`), as part D's padding row finds it. Undefined while nothing
 *  above the rows stays. */
async function belowWhatStays(row: Locator): Promise<number | undefined> {
  return row.evaluate((element) => {
    let band = document.querySelector("[data-filter-row]");
    while (band !== null && getComputedStyle(band).position !== "sticky") {
      band = band.parentElement;
    }
    if (band === null) return undefined;
    return element.getBoundingClientRect().top - band.getBoundingClientRect().bottom;
  });
}

// Decision 113: a focused row stands below everything that stays at the top of the screen. At
// 390 px the view row stays there. A row whose top lies 10 px under it takes the focus with no
// scroll of the browser's own (`preventScroll`, as a chord or an address puts the focus), so
// only the row's own placement (`useRowOnScreen`) can move it: under part G the header publishes
// no band, and `bringOnScreen` alone leaves the row where it is. Then `t s` puts the focus on the
// Spec view's tab-stop row from the page's foot, which the chord shows and the row places: the
// Spec view draws its statements as rows, so `t s` alone reaches one.
// SLOW(>=2s): a seeded issue of every kind of node, its rows and their names waited for, a
// focus and a chord each waited out.
test("at 390 px a focused row stands below the view row that stays at the top, after a focus that does not scroll and after t s", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    await focusThePage(page);
    // A row with room below it to be scrolled up to the view row, scrolled until its top lies
    // 10 px under the view row's bottom.
    const id = await page.evaluate(() => {
      let band = document.querySelector("[data-filter-row]");
      while (band !== null && getComputedStyle(band).position !== "sticky") {
        band = band.parentElement;
      }
      const stays = band?.getBoundingClientRect().height ?? 0;
      const room = document.documentElement.scrollHeight - window.innerHeight;
      for (const row of document.querySelectorAll<HTMLElement>("[data-node-row]")) {
        const top = row.getBoundingClientRect().top + window.scrollY;
        const at = top - stays + 10;
        if (top > window.innerHeight && at < room) {
          window.scrollTo(0, at);
          return row.getAttribute("data-node-id");
        }
      }
      return null;
    });
    expect(id, "no row has room below it to be scrolled under the view row").not.toBeNull();
    const row = nodeRow(page, id ?? "").first();
    await nextFrames(page);
    expect(
      (await belowWhatStays(row)) ?? 0,
      "the row was not scrolled under the view row"
    ).toBeLessThan(0);
    await row.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
    await expect(row).toBeFocused();
    await expect
      .poll(async () => (await belowWhatStays(row)) ?? -1, {
        message: "a focused row's top lies under the view row that stays at the top",
      })
      .toBeGreaterThanOrEqual(0);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page, "t s did not open Spec").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "spec")}$`)
    );
    const first = page.locator("[data-node-row]:focus");
    await expect(first, "t s focused no row").toHaveCount(1);
    await expect
      .poll(async () => (await belowWhatStays(first)) ?? -1, {
        message: "after t s the focused row's top lies under the view row that stays at the top",
      })
      .toBeGreaterThanOrEqual(0);
  });
});

// Decision 282: at 390 px a note whose body holds a table of sixteen columns, drawn in its row and
// not edited, made the whole page 794 px wide. A wide block in a node's words scrolls sideways
// inside itself, as a table does in a document's reading: the page is no wider than the screen,
// and the table's own scroll still reaches its last column.
// SLOW(>=2s): an issue with one note seeded and loaded at 390 px, and its table waited for until
// the batched read that carries a block's words draws it.
test("at 390 px a note's table of sixteen columns scrolls inside its row, and the page is no wider than the screen", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await phase(browser, seedWideNote, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await openIssue(page, seeded.key);
    const table = rowWords(nodeRow(page, seeded.note)).locator("table");
    await expect
      .poll(
        async () => {
          await unfoldEveryBranch(page);
          return table.locator("th").count();
        },
        { message: "the note's row never drew the heads of its table" }
      )
      .toBe(WIDE_NOTE_COLUMNS);
    await expect(table, "the note's table is not drawn").toBeVisible();
    // The poll above waited until the row drew the whole table, and a read of the page's widths
    // lays the page out first, so one read gives the widths the table leaves the page.
    const widths = await page.evaluate(() => ({
      client: document.documentElement.clientWidth,
      scroll: document.documentElement.scrollWidth,
    }));
    expect(widths.client, "the page is laid out wider than the screen").toBeLessThanOrEqual(
      PHONE.width
    );
    expect(widths.scroll, "the note's table makes the page wider than the screen").toBe(
      widths.client
    );
    // The table is drawn whole and a read of its widths lays it out first, and the scroll this
    // sets is read back in the same task, where nothing else can move it, so one read holds.
    const own = await table.evaluate((element) => {
      const box = { client: element.clientWidth, scroll: element.scrollWidth };
      element.scrollLeft = element.scrollWidth;
      return { ...box, left: element.scrollLeft };
    });
    expect(
      own.scroll,
      "the table is no wider than its own box, so it has nothing to scroll"
    ).toBeGreaterThan(own.client);
    expect(own.left, "the table does not scroll sideways to its last column").toBeGreaterThan(0);
  });
});

/** The session that writes a comment on the issue and then deletes it. Its title is long enough
 *  that a chip cuts both the comment's citation and its deleted line to a chip's 32 characters,
 *  so the chip draws the longest run it can. */
const CORRECTOR_TITLE = "Release planner of the nightly export";
const corrector: Actor = {
  id: "issue-layout-corrector",
  kind: "session",
  origin: { session_title: CORRECTOR_TITLE },
};

/** `seedReviewList`'s issue, with a comment the corrector wrote on it and then deleted, by its
 *  address, and the corrector listed live, so the page names it by its title. */
async function seedDeletedComment() {
  const seeded = await seedReviewList();
  await setLiveSessions([
    { capabilities: [], roles: [], session_id: corrector.id, title: CORRECTOR_TITLE },
  ]);
  const asCorrector = { actor: corrector, as: "agent" as const };
  const comment = await createComment(
    seeded.key,
    { body: "The ledger replays twice at 02:00." },
    asCorrector
  );
  await deleteComment(comment.id, asCorrector);
  return { ...seeded, comment: `dispatch://${seeded.key}/comment/${comment.id}` };
}

// A tie's chip naming a post its author deleted draws the post's citation and then its deleted
// line, each cut to a chip's 32 characters, and in a narrow row the deleted line moves to the next
// line inside the chip, so the chip stays inside its row (the layout rule, `web/src/AGENTS.md`).
// No edge of the tree names a comment today: a decision's shaped links name blocks of the spec
// alone. So the row answers the page's decisions read with one more shaped link than the server
// sends, from a decision to the deleted comment, in the shape of the link the decision has.
// SLOW(>=2s): a seeded issue with a comment written and deleted, the outline loaded at 360 px on a
// faked decisions read, and the chip measured against its row.
test("a decision's chip naming a deleted comment stays inside its row at 360 px, on a decisions read the row fakes", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await phase(browser, seedDeletedComment, async (page, seeded) => {
    const decision = blockNodeId(seeded.specSlug, seeded.tiedOlder);
    await page.route(
      new RegExp(`/api/v1/issues/${seeded.key}/decisions(?:\\?|$)`, "u"),
      async (route) => {
        const response = await route.fetch();
        const read = (await response.json()) as IssueDecisions;
        const tied = (read.entries ?? []).find(
          (entry) => entry.document?.block_id === seeded.tiedOlder
        );
        const link = tied?.shaped?.[0];
        if (tied === undefined || link === undefined) {
          throw new Error(`the decisions read answers no shaped link of ${seeded.tiedOlder}`);
        }
        const id = seeded.comment.slice(seeded.comment.lastIndexOf("/") + 1);
        // A comment is no block, so the link's target names none.
        const to = {
          ...link.to,
          block_id: undefined,
          id,
          kind: "comment" as const,
          ref: seeded.comment,
        };
        tied.shaped = [...(tied.shaped ?? []), { ...link, to }];
        await route.fulfill({ json: read, response });
      }
    );
    await page.setViewportSize({ height: PHONE.height, width: 360 });
    await openIssue(page, seeded.key);
    const chip = nodeRow(page, decision)
      .first()
      .locator("[data-node-chip]")
      .filter({ has: page.locator("[data-post-deleted]") });
    await expect
      .poll(
        async () => {
          await unfoldEveryBranch(page);
          return chip.count();
        },
        { message: "the decision draws no chip for the deleted comment" }
      )
      .toBe(1);
    await expect(
      chip.locator("[data-chip-name]"),
      "the chip reads the comment otherwise"
    ).toHaveText(
      `${chipWords(`${seeded.key} · comment by ${CORRECTOR_TITLE}`)} · ${chipWords(
        `${CONTROL_LABELS.post_deleted_by} ${CORRECTOR_TITLE}`
      )}`
    );
    // Every line box of the chip ends inside its row's box.
    const outside = await chip.evaluate((element) => {
      const row = element.closest("[data-node-row]")?.getBoundingClientRect();
      if (row === undefined) return ["the chip sits in no row"];
      return [...element.getClientRects()]
        .filter((line) => line.left < row.left - 0.5 || line.right > row.right + 0.5)
        .map((line) => `${line.left}-${line.right} in ${row.left}-${row.right}`);
    });
    expect(outside, "the chip runs past its row at 360 px").toEqual([]);
    await assertPageFits(page);
  });
});

// Long text needs no expansion action, before or after frame changes and focus changes.
// SLOW(>=2s): a seeded issue of every node kind, read at three widths, then focus and Keep open
// transitions on its real rows.
test("agent messages, answered questions and the reader's words stay whole before and after resizing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    for (const width of [1440, 1024, 390, 1440]) {
      await page.setViewportSize({ height: DESKTOP.height, width });
      await unfoldEveryBranch(page);
      await focusThePage(page);
      for (const id of [
        seeded.longMessage,
        seeded.longComment,
        seeded.answeredLong,
        seeded.waitingLong,
      ]) {
        const row = nodeRow(page, id).first();
        await row.scrollIntoViewIfNeeded();
        await expect(rowMore(row), `${id} needs expansion at ${width} px`).toHaveCount(0);
        await assertWhole(rowWords(row));
        expect(
          await rowWords(row).evaluate((words) => words.scrollHeight - words.clientHeight),
          `${id} hides words at ${width} px`
        ).toBeLessThanOrEqual(1);
      }
    }
    // Focus never supplies the rest of a long message: it was whole already and remains so.
    await focusRow(page, seeded.longMessage);
    await focusRow(page, seeded.comment);
    await expect
      .poll(async () =>
        (await rowLayouts(page, seeded.slugs.spec)).find((row) => row.id === seeded.longMessage)
      )
      .toMatchObject({ more: null, wordsHidden: 0 });

    const layouts = await rowLayouts(page, seeded.slugs.spec);
    expect(
      layouts.find((row) => row.id === seeded.longComment),
      "the reader's own long comment is cut"
    ).toMatchObject({
      more: null,
      own: true,
      wordsHidden: 0,
    });
    await expect(nodeRow(page, seeded.answered).first().locator("[data-answer-text]")).toHaveText(
      seeded.answerWords,
      { useInnerText: true }
    );
    expect(
      await nodeRow(page, seeded.answered)
        .first()
        .locator("[data-answer-text]")
        .evaluate((text) => text.scrollHeight - text.clientHeight),
      "the reader's answer hides a word"
    ).toBeLessThanOrEqual(1);
    expect((await getAsk(seeded.waitingLong)).ask.waiting_on_person).toBe(READER);
    expect(
      layouts.find((row) => row.id === seeded.waitingLong),
      "the waiting question is cut"
    ).toMatchObject({
      more: null,
      wordsHidden: 0,
    });

    // Focused, the answered question is whole, with no more, on the focused card.
    const answered = await focusRow(page, seeded.answeredLong);
    await expect(rowMore(answered)).toHaveCount(0);
    expect(
      await rowWords(answered).evaluate((words) => words.scrollHeight - words.clientHeight),
      "the focused answered question hides a word"
    ).toBeLessThanOrEqual(1);
    await expect(answered.locator("[data-node-card]").first()).toHaveCSS(
      "background-color",
      "rgb(250, 250, 249)"
    );

    // A statement with no author says so in its body, not on its row (R3).
    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await expect(rowBody(statement).locator("[data-node-author]")).toHaveText(
      CONTROL_LABELS.unknown_author
    );
    await expect(statement.locator("[data-node-margin] [data-node-author]")).toHaveCount(0);

    // Keep open keeps a body when the focus moves on; a second press lets it close (R6).
    await rowBody(statement).getByRole("button", { name: CONTROL_LABELS.keep_open }).click();
    await focusRow(page, seeded.comment);
    await expect(rowBody(statement)).toHaveCount(1);
    await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await rowBody(statement).getByRole("button", { name: CONTROL_LABELS.let_close }).click();
    await focusRow(page, seeded.comment);
    await expect(rowBody(statement)).toHaveCount(0);

    // No element of a row carries a `title` (R6).
    expect(await nodeRows(page).locator("[title]").count()).toBe(0);
  });
});

/** Where a long jump leaves the whole rows, read in the task that makes the jump. */
interface Jump {
  /** The top of the words of the row the jump put across the view's top. */
  readonly crossingTop: number;
  /** Whether a forbidden expansion control is already drawn on that row or `first`. */
  readonly cut: boolean;
  /** The first row wholly in view, and its top. */
  readonly first: string | null;
  readonly top: number;
  /** Every row in view, by node id, top to bottom. */
  readonly inView: readonly string[];
}

/** Opens issue `key` at `size` and waits until it draws every long row `seedLongRows` wrote,
 *  with every branch open. */
async function openLongRows(
  page: Page,
  key: string,
  size: { height: number; width: number },
  where: string
): Promise<void> {
  await page.setViewportSize(size);
  await openIssue(page, key);
  await expect
    .poll(
      async () => {
        await unfoldEveryBranch(page);
        return nodeRows(page).count();
      },
      { message: `${where} the page never drew every long row` }
    )
    .toBeGreaterThan(LONG_ROWS);
}

/** Jumps the page, as a drag of the scrollbar does, to 40 px above the foot of the words of row
 *  `crossing`, and reads where the rows stand in the same task. */
function jumpAbove(page: Page, crossing: string): Promise<Jump> {
  return page.evaluate((id): Jump => {
    const row = document.querySelector(`[data-node-row][data-node-id="${id}"]`);
    const words = row?.querySelector("[data-node-words]");
    if (row == null || words == null) throw new Error(`the row of ${id} is not drawn`);
    window.scrollTo(0, words.getBoundingClientRect().bottom + window.scrollY - 40);
    const boxes = [...document.querySelectorAll("[data-node-row]")].map(
      (drawn) => [drawn, drawn.getBoundingClientRect()] as const
    );
    const first = boxes.find(([, box]) => box.top >= 0 && box.bottom <= window.innerHeight);
    return {
      crossingTop: words.getBoundingClientRect().top,
      cut: [row, first?.[0]].some((drawn) => drawn?.querySelector("[data-node-more]") != null),
      first: first?.[0].getAttribute("data-node-id") ?? null,
      inView: boxes
        .filter(([, box]) => box.bottom > 0 && box.top < window.innerHeight)
        .map(([drawn]) => drawn.getAttribute("data-node-id") ?? ""),
      top: first?.[1].top ?? Number.NaN,
    };
  }, crossing);
}

/** After the next frames, the first row wholly in view and the crossing row must still be whole
 *  and stand within a pixel of where the jump left them. The row above remains whole as well. */
async function expectFirstHeld(
  page: Page,
  rows: { readonly above: string; readonly crossing: string },
  jump: Jump,
  where: string
): Promise<void> {
  await expect(
    rowMore(nodeRow(page, rows.above)),
    `${where} the row above the view needs expansion`
  ).toHaveCount(0);
  await nextFrames(page);
  const first = nodeRow(page, jump.first ?? "");
  const top = await first.evaluate((row) => row.getBoundingClientRect().top);
  expect(
    Math.abs(top - jump.top),
    `${where} the first row wholly in view moved from ${jump.top} px to ${top} px`
  ).toBeLessThanOrEqual(1);
  await expect(rowMore(first), `${where} the first row wholly in view was cut`).toHaveCount(0);
  await expect(
    rowMore(nodeRow(page, rows.crossing)),
    `${where} the row across the view's top was cut`
  ).toHaveCount(0);
}

/** The planner's row that holds the page's middle, of the rows `rows` names. */
async function middleRow(page: Page, rows: readonly string[], where: string): Promise<string> {
  const middle = await page.evaluate(
    (ids) =>
      ids.find((id) => {
        const words = document.querySelector(
          `[data-node-row][data-node-id="${id}"] [data-node-words]`
        );
        const half = document.documentElement.scrollHeight / 2;
        return words !== null && words.getBoundingClientRect().bottom + window.scrollY >= half;
      }) ?? null,
    rows
  );
  expect(middle, `${where} no long row holds the page's middle`).not.toBeNull();
  return middle ?? "";
}

// Long jumps must keep the first row wholly in view where it landed, with both that row and
// the crossing row drawn whole. The phone run retains its three-device-pixel scroll coverage.
// SLOW(>=2s): sixty-six long rows seeded, loaded at two widths and scrolled from foot to middle.
test("a long jump into the middle keeps the first whole row in view where it stood @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongRows, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await openLongRows(page, seeded.key, size, where);
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await nextFrames(page);
      await expect(nodeRows(page).locator("[data-node-more]")).toHaveCount(0);
      const crossing = await middleRow(page, seeded.rows, where);
      const jump = await jumpAbove(page, crossing);
      const at = seeded.rows.indexOf(crossing);
      expect(
        jump,
        `${where} the jump did not land with a whole row crossing the view's top above the first row wholly in view`
      ).toMatchObject({ cut: false, first: seeded.rows[at + 1] });
      expect(jump.crossingTop, `${where} the crossing row's words start in view`).toBeLessThan(0);
      await expectFirstHeld(page, { above: seeded.rows[at - 1] ?? "", crossing }, jump, where);
    }
  });
});

// A landing on the reader's rows has the same stability contract as a landing on an agent's.
// SLOW(>=2s): sixty-six long rows seeded and loaded at two widths, with a jump at each.
test("a long jump onto the reader's rows keeps the first of them where it stood @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongRows, async (page, seeded) => {
    const mine = seeded.own[0] ?? "";
    const above = seeded.rows[seeded.rows.indexOf(seeded.aboveOwn) - 1] ?? "";
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await openLongRows(page, seeded.key, size, where);
      await expect(
        rowMore(nodeRow(page, seeded.rows[0] ?? "")),
        `${where} the first row needs expansion`
      ).toHaveCount(0);
      const jump = await jumpAbove(page, seeded.aboveOwn);
      expect(
        jump,
        `${where} the jump did not land with the planner's whole row across the view's top`
      ).toMatchObject({ cut: false, first: mine });
      expect(jump.crossingTop, `${where} the planner's row's words start in view`).toBeLessThan(0);
      expect(
        jump.inView,
        `${where} a row other than the reader's own stands in view under the planner's`
      ).toEqual([seeded.aboveOwn, ...seeded.own.slice(0, jump.inView.length - 1)]);
      await expectFirstHeld(page, { above, crossing: seeded.aboveOwn }, jump, where);
    }
  });
});

/** What a row read of the long row in the first view at each frame from the first it drew its
 *  words in, from a script that runs before the page's own. */
interface FirstViewFrame {
  readonly cut: boolean;
  readonly height: number;
  readonly hidden: number;
  readonly lastWord: boolean;
  readonly top: number;
  readonly view: number;
}

// The first row's words may arrive after its node. Their first frame already draws the final
// word with no height cut, and keeps that same height for the next 60 frames at both widths.
// SLOW(>=2s): sixty-six long rows seeded, loaded at two widths and watched over 61 frames.
test("a long row is whole on its first frame and its height holds 60 frames later @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongRows, async (page, seeded) => {
    await page.addInitScript((id) => {
      const frames: FirstViewFrame[] = [];
      window.__firstViewFrames = frames;
      const read = () => {
        const row = document.querySelector(`[data-node-row][data-node-id="${id}"]`);
        const words = row?.querySelector("[data-node-words] [data-author-text]");
        if (row !== null && (words?.textContent ?? "").trim() !== "") {
          const box = row.getBoundingClientRect();
          frames.push({
            cut: row.querySelector("[data-node-more]") !== null,
            height: box.height,
            hidden:
              words === undefined || words === null ? -1 : words.scrollHeight - words.clientHeight,
            lastWord: words?.textContent?.includes("w160") === true,
            top: box.top,
            view: window.innerHeight,
          });
        }
        if (frames.length <= 60) requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
    }, seeded.statement);
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openIssue(page, seeded.key);
      await page.waitForFunction(() => (window.__firstViewFrames?.length ?? 0) > 60);
      // The wait above saw more than 60 frames recorded, and the script stops recording once it
      // holds 61, so one read holds every frame the checks below read.
      const frames = await page.evaluate(() => window.__firstViewFrames ?? []);
      const [first] = frames;
      if (first === undefined) throw new Error(`${where} the row never drew its words`);
      expect(first.top, `${where} the row was drawn outside the first view`).toBeLessThan(
        first.view
      );
      expect(first.cut, `${where} the first frame needs expansion`).toBe(false);
      expect(first.lastWord, `${where} the first frame omits the final word`).toBe(true);
      expect(first.hidden, `${where} the first frame clips words`).toBeLessThanOrEqual(1);
      expect(frames.every((frame) => !frame.cut && frame.lastWord && frame.hidden <= 1)).toBe(true);
      expect(
        frames.map((frame) => frame.height).filter((height) => height !== first.height),
        `${where} the row's height changed in the 60 frames after its first`
      ).toEqual([]);
    }
  });
});

// c-author: R3 at 1440 px with every branch unfolded, and at 390 px.
// SLOW(>=2s): a seeded issue of every kind of node, loaded and read at two widths with its rows
// and their names waited for each time, then two rows focused.
test("an author is drawn by name and shape, and an agent's decision by its uncertainty @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    const reader = { author: READER, shape: GLYPH_TOKENS.authors.person };
    // The planner, whom the registry does not list, by the title its session stamped on each
    // write the seed made as it: its messages and asks, and the decisions it wrote, whose
    // decider the decisions read names with that title (`DecisionEntry.decided_by.title`).
    const plannerAuthor = { author: "Planner", shape: GLYPH_TOKENS.authors.agent };
    // An agent the registry does not list and whose own record stamps no title: the recorder of
    // the result, whom the page names by its own word for an agent nothing names.
    const unnamedAgent = {
      author: CONTROL_LABELS.unnamed_author,
      shape: GLYPH_TOKENS.authors.agent,
    };
    const stored = new Map<string, DrawnAuthor>([
      [seeded.comment, reader],
      [seeded.longComment, reader],
      [seeded.pictured, reader],
      [seeded.change, reader],
      ...seeded.replies.map((reply): [string, DrawnAuthor] => [reply, reader]),
      [seeded.linked, plannerAuthor],
      [seeded.longMessage, plannerAuthor],
      [seeded.answered, plannerAuthor],
      [seeded.answeredLong, plannerAuthor],
      [seeded.waitingLong, plannerAuthor],
      [seeded.openQuestion, plannerAuthor],
      [seeded.result, unnamedAgent],
      [seeded.shaping, plannerAuthor],
      [seeded.changed, plannerAuthor],
      [seeded.unsure, plannerAuthor],
      [seeded.raw, plannerAuthor],
    ]);
    for (const size of [DESKTOP, PHONE]) {
      await page.setViewportSize(size);
      await openIssue(page, seeded.key);
      await expectSeedDrawn(page, seeded);
      // A person by their login and an agent by its role's word, or by the page's word for one
      // that names none, each by its kind's shape: people share one, agents another. A decision
      // draws who decided it. A node the model holds no author for draws none.
      await expect
        .poll(async () => authorOffences(await drawnRows(page), stored), {
          message: "a row draws its author other than by the stored actor's name and kind",
        })
        .toEqual([]);
      // The poll above waited until every row drew its stored author, and nothing moved since,
      // so one read lists the rows that poll saw.
      const rows = await drawnRows(page);
      const where = `at ${size.width} px`;
      for (const row of rows) {
        expect(row.author ?? "", `the ${row.type} ${row.id} ${where} draws an id`).not.toMatch(
          /session:|019a1c0a/u
        );
      }
      // The answer is word for word, with no "Unsure"; only the seeded decision says it.
      expect(
        rowOf(rows, seeded.answered)?.answerText,
        `the answer ${where} is not drawn word for word`
      ).toBe(seeded.answerWords);
      expect(rowOf(rows, seeded.answered)?.unsure ?? null).toBeNull();
      expect(rows.filter((row) => row.unsure !== null).map((row) => row.id)).toEqual([
        seeded.unsure,
      ]);
      expect(rowOf(rows, seeded.unsure)?.unsure).toBe(CONTROL_LABELS.unsure);
    }
    await page.setViewportSize(DESKTOP);
    // The planner's open row gives its whole title; a node with no author says so in a third
    // shape.
    const planner = await focusRow(page, seeded.linked);
    await expect(rowBody(planner).locator("[data-node-author-title]")).toHaveText(PLANNER_TITLE);
    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    const unknown = await rowBody(statement)
      .locator("[data-node-author] svg[data-glyph]")
      .getAttribute("data-glyph");
    // The rows drew their stored authors at both widths above, and since then only the width and
    // the focus moved, which leave each row's margin shape as drawn, so one read gives each one.
    const rows = await drawnRows(page);
    expect(
      new Set([
        rowOf(rows, seeded.comment)?.authorShape,
        rowOf(rows, seeded.linked)?.authorShape,
        unknown,
      ]).size,
      "a person, an agent and an author nobody recorded do not each have a shape of their own"
    ).toBe(3);
  });
});

// c-writer: R7 and R10 at 1440 px.
// SLOW(>=2s): a seeded issue of every kind of node, its rows and their names waited for, then
// six rows focused, three presses waited out for the writer's frames, and a read of the API.
test("a row's Reply and Answer set the page's writer, and a decision asked to change draws it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    const writes = watchApiRequests(page);

    // Reply aims the box at the foot (part L's `IssueComposer.tsx`) and puts the caret in its
    // line, the one the box draws: the line that writes on the issue stays mounted, hidden, while
    // the line edits a comment. Answer and a press on an option put no caret in the box, which
    // answers no ask (`OutlineWriter.answer`).
    const boxField = page.locator('[data-testid="issue-composer"] textarea:visible');
    const comment = await focusRow(page, seeded.comment);
    await expect(rowAct(comment, "reply"), "the focused comment draws no Reply").toHaveCount(1);
    await expect(rowAct(comment, "answer")).toHaveCount(0);
    await rowAct(comment, "reply").click();
    await writerFramesPass(page);
    await expect(boxField, "Reply does not put the caret in the box").toBeFocused();
    await expect(comment).not.toBeFocused();

    const question = await focusRow(page, seeded.openQuestion);
    await expect(rowAct(question, "answer")).toHaveCount(1);
    await expect(rowAct(question, "reply")).toHaveCount(1);
    const option = question.locator('[data-pick-option="1024 px"]');
    await option.click();
    await expect(option).toHaveAttribute("aria-pressed", "true");
    await expect(option).toContainText("●");
    await expect(question.locator('[data-pick-option="1280 px"]')).toContainText("○");
    await writerFramesPass(page);
    await expect(
      boxField,
      "a press on an option put the caret in the box, which answers no ask"
    ).not.toBeFocused();
    await rowAct(question, "answer").click();
    await writerFramesPass(page);
    await expect(
      boxField,
      "Answer put the caret in the box, which answers no ask"
    ).not.toBeFocused();
    await expect(question).toBeFocused();

    // A statement takes a Reply, which writes a comment on its text (part L's R11), so it draws
    // Reply; a check takes none in today's model, so it draws no act.
    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await expect(statement.locator("[data-row-act]")).toHaveCount(1);
    await expect(rowAct(statement, "reply"), "the focused statement draws no Reply").toHaveCount(1);
    const check = await focusRow(page, `${seeded.slugs.verification}#b-c1`);
    await expect(check.locator("[data-row-act]")).toHaveCount(0);

    // The decision that shaped a statement waits for review: Keep and Change.
    const shaping = await focusRow(page, seeded.shaping);
    await expect(shaping.locator("button[data-row-action]")).toHaveCount(2);

    // The decision a person asked to change says so, holds the change under it, and draws no
    // Keep and no Change (R10, F6).
    const changed = rowOf(await drawnRows(page), seeded.changed);
    expect(changed).toMatchObject({
      state: "change_requested",
      stateWord: NODE_STATE_WORDS.decision.change_requested,
    });
    expect(
      (await listComments(seeded.key)).some((one) => one.id === seeded.change),
      "the server holds no comment for the change"
    ).toBe(true);
    expect(
      await parentOfRow(page, seeded.change),
      "the change is not drawn under its decision"
    ).toBe(seeded.changed);
    const outlined = await focusRow(page, seeded.changed);
    await expect(outlined.locator("button[data-row-action]")).toHaveCount(0);

    // Nothing was sent: Reply aims the box at the foot (`IssueComposer.tsx`), Answer and an
    // option set the page's writer alone, and nothing was typed in the box or sent from it. A
    // thread's read mark is the page's own record of what the reader read
    // (`outline-thread-read.tsx`), and no write of theirs.
    expect(
      writes.requests.filter(
        (request) =>
          ["PATCH", "POST", "PUT"].includes(request.method) &&
          !request.path.includes("/me/threads/")
      ),
      "a press on a row's act wrote something"
    ).toEqual([]);
  });
});

// Coverage without Dispatch-Trees supplies real plain words, so the held names read is the
// only source of r-cites' marked reading.
// SLOW(>=2s): every node kind seeded, a coverage response read without trees, and the names
// response held until the statement draws from its fallback parse.
test("a row drawn from its fallback parse keeps its body container when reference-targets supplies its tree", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seed = async () => {
    const seeded = await seedRows();
    const reference = buildDispatchReference({
      block: { id: "r-cites" },
      key: seeded.key,
      kind: "artifact",
      slug: seeded.slugs.spec,
    });
    // Coverage addresses this block through /spec. Its document draft reads the /artifact alias.
    // A real citation puts that exact alias in the page's first batched names request too.
    await createComment(seeded.key, { body: reference });
    return { reference, seeded };
  };
  await phase(browser, seed, async (page, { reference, seeded }) => {
    const rowId = blockNodeId(seeded.slugs.spec, "r-cites");
    const coveragePath = `/api/v1/issues/${seeded.key}/coverage`;
    await page.route(`**${coveragePath}`, async (route) => {
      // The real server omits optional trees without this header. No response data is invented.
      const headers = { ...route.request().headers() };
      delete headers["dispatch-trees"];
      await route.continue({ headers });
    });
    const coverageResponse = answerTo(page, "GET", coveragePath);
    const targetsPath = "/api/v1/reference-targets";
    const release = Promise.withResolvers<void>();
    const targets = Promise.withResolvers<{ response: APIResponse; route: Route }>();
    const issueReference = buildDispatchReference({ key: seeded.key, kind: "issue" });
    await page.route(`**${targetsPath}?**`, async (route) => {
      const refs = new URL(route.request().url()).searchParams.getAll("ref");
      if (!refs.includes(reference)) return route.continue();
      const response = await route.fetch();
      // Hold every request for this block, including a link's own read, so none supplies it early.
      // The tree's batch also names the issue itself.
      if (refs.includes(issueReference)) targets.resolve({ response, route });
      await release.promise;
      await route.fulfill({ response });
    });
    try {
      await openIssue(page, seeded.key);
      const coverage = await coverageResponse;
      expect(coverage.status()).toBe(200);
      const covered = (await coverage.json()) as IssueCoverage;
      const statements = (covered.requirements ?? []).filter(
        (requirement) => requirement.block_id === "r-cites"
      );
      expect(statements, "coverage did not supply the seeded statement's fallback").toHaveLength(1);
      expect(
        statements[0]?.text_tree,
        "coverage bypassed the fallback with a tree"
      ).toBeUndefined();
      expect(statements[0]?.text).toContain("The measured rows are in");

      const { response, route } = await targets.promise;
      expect(route.request().headers()["dispatch-trees"]).toBe("1");
      expect(response.status()).toBe(200);
      const answered = (await response.json()) as ReferenceTargets;
      const supplied = (answered.targets ?? []).filter((target) => target.ref === reference);
      expect(supplied, "the held response did not contain the seeded target").toHaveLength(1);
      expect(supplied[0]?.gone).toBe(false);
      const serverTree = DisplayTreeSchema.parse(supplied[0]?.text_tree);
      expect(wordsOf(serverTree)).toContain("The measured rows are in");
      expect(wordsOf(serverTree)).toContain("One row per node, and one edge per row.");

      await unfoldEveryBranch(page);
      const row = nodeRow(page, rowId);
      await expect(row, "the seeded statement is not drawn exactly once").toHaveCount(1);
      await focusRow(page, rowId);
      // The direct child is MarkdownBody's outer root, not a nested renderer or a row's facts.
      const body = rowWords(row).locator(":scope > div > .dispatch-markdown");
      await expect(body).toHaveCount(1);
      await expect(body).toBeVisible();
      await expect(body).toContainText("The measured rows are in");
      await expect(body).toContainText("One row per node, and one edge per row.");
      await expect(body.locator("p")).not.toHaveCount(0);
      await expect(
        body.locator("strong"),
        "the fallback already drew the server's mark"
      ).toHaveCount(0);
      const captured = await body.evaluateHandle((element) => element);
      try {
        const released = page.waitForResponse((answer) => answer.url() === route.request().url());
        release.resolve();
        const delivered = await released;
        expect(delivered.status()).toBe(200);
        // This mark is absent from coverage's plain words. It proves the server tree was painted.
        await expect(body.locator("strong")).toHaveText("measured");
        await expect(body).toContainText("One row per node, and one edge per row.");
        expect(
          await body.evaluate(
            (current, original) => original.isConnected && current === original,
            captured
          ),
          "arriving server tree unmounted and remounted RowText's body container"
        ).toBe(true);
      } finally {
        await captured.dispose();
      }
    } finally {
      release.resolve();
    }
  });
});
