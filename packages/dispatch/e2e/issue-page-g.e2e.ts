import type { Locator } from "@playwright/test";

import type { Actor, IssueDecisions } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { chipWords } from "../web/src/features/issue-page/node-row-chip";
import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  issueStatusWord,
  NODE_TYPE_NAMES,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { setLiveSessions } from "./agents";
import { createComment, deleteComment, getIssue } from "./api";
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
  nodeRow,
  nodeRows,
  ONE_LINE_WORDS,
  openIssue,
  PHONE,
  PLANNER_TITLE,
  phase,
  READER,
  type RowSeed,
  rowBody,
  rowGroups,
  rowLayouts,
  rowOf,
  rowWords,
  seedRows,
  seedWideNote,
  unfoldEveryBranch,
  WIDE_NOTE_COLUMNS,
} from "./issue-page-g";
import { pressChord } from "./keyboard";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { assertPageFits } from "./unclipped";

declare global {
  interface Window {
    __firstViewFrames?: FirstViewFrame[];
  }
}

function addressesOf(seeded: RowSeed): RegExp {
  return new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b|session:`, "u");
}

interface DrawnAuthor {
  readonly author: string;
  readonly shape: string;
}

const AUTHORLESS: readonly string[] = ["check", "child_issue", "plan_task", "requirement"];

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

// SLOW(>=2s): a seeded issue of every kind of node, loaded at two widths with each load waited
// If this test fails because it is brittle, delete it.
test("a node draws its kind at the right of its row and every node starts at one left edge @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedRows, async (page, seeded) => {
    const readAt = async (size: typeof DESKTOP | typeof PHONE) => {
      await page.setViewportSize(size);
      const settling = await watchLoad(page);
      await expectNothingLater(page, settling, () => openIssue(page, seeded.key));
      const where = `the conversation at ${size.width} px`;
      if (size.width === PHONE.width) {
        const waiting = [seeded.waitingLong, seeded.openQuestion];
        const first = (await drawnRows(page)).find((row) => waiting.includes(row.id ?? ""));
        expect(first, `${where} draws no question that waits on the reader`).toBeDefined();
        const question = first?.id ?? "";
        await expect(
          nodeRow(page, question).first(),
          `${where} does not focus that question at load`
        ).toBeFocused();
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
      expect(
        settling.requests
          .map((request) => request.path)
          .filter(
            (path) =>
              path.includes(`/issues/${seeded.child}/summary`) || path.includes("/issues/UTF-16")
          ),
        `${where}: a row reads a target of its own for a reference its words cite`
      ).toEqual([]);
    };
    await readAt(DESKTOP);

    const rows = await drawnRows(page);
    expect(
      rows.filter((row) => row.type === "issue"),
      "the body draws the issue's own row"
    ).toEqual([]);

    const child = nodeRow(page, seeded.child).first();
    const facts = child.locator("[data-child-facts]");
    await expect(facts).toContainText(issueStatusWord((await getIssue(seeded.child)).status));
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

    const ties = rowWords(nodeRow(page, `${seeded.slugs.spec}#b-r-ties`).first());
    await expect(ties.locator("a[data-row-chip]")).toHaveCount(1);
    await expect(ties.locator("a[data-row-chip]")).toHaveText(ONE_LINE_WORDS);
    for (const source of [":::", "**", "dispatch://"]) {
      await expect(ties, `r-ties' words draw "${source}"`).not.toContainText(source);
    }

    const needs = nodeRow(page, `${seeded.slugs.plan}#b-t2`).first().locator("[data-node-chip]");
    await expect(needs, "t2 draws other than its one needs chip").toHaveCount(1);
    await expect(needs.locator("[data-chip-name]")).toHaveText(/^1\. Stand/u);
    await expect(needs, "the needs chip draws a mark of markdown").not.toHaveText(/[*\\]/u);

    const raw = rowOf(rows, seeded.raw);
    expect(raw?.text ?? ":::", "the decision draws a typed block's source").not.toContain(":::");
    expect(raw?.text ?? "dispatch://", "the decision draws an address").not.toContain(
      "dispatch://"
    );
    const rawChip = rowWords(nodeRow(page, seeded.raw).first()).locator("a[data-row-chip]");
    await expect(rawChip).toHaveCount(1);
    await expect(rawChip).toHaveText(ONE_LINE_WORDS);

    const cited = rowWords(nodeRow(page, seeded.unsure).first()).locator("a[data-row-chip]");
    await expect(cited).toHaveCount(1);
    await expect(cited).toHaveText(/^1\. Stand/u);
    await expect(cited, "a chip in a decision's words draws a mark of markdown").not.toHaveText(
      /[*\\]/u
    );

    const linked = nodeRow(page, seeded.linked).first();
    await expect(linked.locator("a", { hasText: "UTF-16" })).toHaveCount(0);
    await expect(rowWords(linked)).toContainText("in UTF-16.");

    const picture = nodeRow(page, seeded.pictured).first().locator("[data-node-words] img");
    await expect(picture).toBeVisible();
    await picture.click();
    await expect(
      page.getByRole("dialog").getByRole("img"),
      "a press does not open the picture whole"
    ).toBeVisible();
    await page.keyboard.press("Escape");

    const unfolded = await nodeRows(page)
      .filter({ has: page.locator(':scope[aria-expanded="true"]') })
      .first()
      .getAttribute("data-node-id");
    expect(unfolded, "no row holds an unfolded branch").not.toBeNull();
    const parent = nodeRow(page, unfolded ?? "").first();
    await parent.locator("button[data-node-bullet]").click();
    await expect(parent).toHaveAttribute("aria-expanded", "false");
    await expect(parent.locator("[data-node-count]")).toHaveCount(1);
    await expect(
      parent.locator("[data-node-first-line]"),
      "the folded branch is not drawn on one line"
    ).toHaveCount(1);
    await parent.locator("button[data-node-bullet]").click();
    await expect(parent).toHaveAttribute("aria-expanded", "true");

    await readAt(PHONE);
  });
});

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

// SLOW(>=2s): a seeded issue of every kind of node, its rows and their names waited for, a
// If this test fails because it is brittle, delete it.
test("at 390 px a focused row stands below the view row that stays at the top, after a focus that does not scroll and after t s", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    await focusThePage(page);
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
    await pressChord(page, "t", "s");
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

// SLOW(>=2s): an issue with one note seeded and loaded at 390 px, and its table waited for until
// If this test fails because it is brittle, delete it.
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

const CORRECTOR_TITLE = "Release planner of the nightly export";
const corrector: Actor = {
  id: "issue-layout-corrector",
  kind: "session",
  origin: { session_title: CORRECTOR_TITLE },
};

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

// SLOW(>=2s): a seeded issue with a comment written and deleted, the outline loaded at 360 px on a
// If this test fails because it is brittle, delete it.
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

interface FirstViewFrame {
  readonly cut: boolean;
  readonly height: number;
  readonly top: number;
  readonly view: number;
}

// SLOW(>=2s): a seeded issue of every kind of node, loaded and read at two widths with its rows
// If this test fails because it is brittle, delete it.
test("an author is drawn by name and shape, and an agent's decision by its uncertainty @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    const reader = { author: READER, shape: GLYPH_TOKENS.authors.person };
    const plannerAuthor = { author: "Planner", shape: GLYPH_TOKENS.authors.agent };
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
      await expect
        .poll(async () => authorOffences(await drawnRows(page), stored), {
          message: "a row draws its author other than by the stored actor's name and kind",
        })
        .toEqual([]);
      const rows = await drawnRows(page);
      const where = `at ${size.width} px`;
      for (const row of rows) {
        expect(row.author ?? "", `the ${row.type} ${row.id} ${where} draws an id`).not.toMatch(
          /session:|019a1c0a/u
        );
      }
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
    const planner = await focusRow(page, seeded.linked);
    await expect(rowBody(planner).locator("[data-node-author-title]")).toHaveText(PLANNER_TITLE);
    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    const unknown = await rowBody(statement)
      .locator("[data-node-author] svg[data-glyph]")
      .getAttribute("data-glyph");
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
