/** @stack real the rows draw what the server stored and indexed - a document's blocks, the
 *  decisions read, a result, the one batched read of names - on the new page the reader's stored
 *  preference turns on */
import { DisplayTreeSchema } from "@legion/contracts";
import type { APIResponse, Locator, Page, Route } from "@playwright/test";

import type { Actor, IssueCoverage, IssueDecisions, ReferenceTargets } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { chipWords } from "../web/src/features/issue-page/node-row-chip";
import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  issueStatusWord,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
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
import { expectNothingLater, watchApiRequests, watchLoad } from "./traffic";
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

const WRITER_FRAMES = 12;

async function writerFramesPass(page: Page): Promise<void> {
  for (let passed = 0; passed < WRITER_FRAMES; passed += 2) await nextFrames(page);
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
      page.locator("dialog[open] img"),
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

// SLOW(>=2s): a seeded issue of every kind of node, its rows and their names waited for, then
// If this test fails because it is brittle, delete it.
test("an agent message and an answered question are cut at six lines, and the words of the reader and a waiting question are whole", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    const agent = nodeRow(page, seeded.longMessage).first();
    const cutOf = async (id: string) => {
      const target = nodeRow(page, id).first();
      await target.evaluate((element) => {
        const box = element.getBoundingClientRect();
        const under = box.top + window.scrollY - window.innerHeight - 1;
        window.scrollTo(0, under >= 0 ? under : box.bottom + window.scrollY + 1);
      });
      await expect
        .poll(
          async () =>
            (await rowLayouts(page, seeded.slugs.spec)).find((row) => row.id === id)?.more ?? "",
          { message: `${id} draws no more` }
        )
        .toMatch(/^more · [\d,]+ words$/u);
      await target.scrollIntoViewIfNeeded();
      return (await rowLayouts(page, seeded.slugs.spec)).find((row) => row.id === id);
    };
    const cut = await cutOf(seeded.longMessage);
    expect(
      Number(/([\d,]+)/u.exec(cut?.more ?? "")?.[1]?.replace(",", "")),
      "the cut holds back 20 words or fewer"
    ).toBeGreaterThan(20);
    expect((await rowWords(agent).boundingBox())?.height ?? 1e6).toBeLessThanOrEqual(6 * 24 + 12);
    await rowMore(agent).click();
    await focusRow(page, seeded.longMessage);
    await focusRow(page, seeded.comment);
    await expect
      .poll(async () =>
        (await rowLayouts(page, seeded.slugs.spec)).find((row) => row.id === seeded.longMessage)
      )
      .toMatchObject({ more: CONTROL_LABELS.read_less, wordsHidden: 0 });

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
    expect((await cutOf(seeded.answeredLong))?.more ?? "").toMatch(/^more · /u);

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

    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await expect(rowBody(statement).locator("[data-node-author]")).toHaveText(
      CONTROL_LABELS.unknown_author
    );
    await expect(statement.locator("[data-node-margin] [data-node-author]")).toHaveCount(0);

    await rowBody(statement).getByRole("button", { name: CONTROL_LABELS.keep_open }).click();
    await focusRow(page, seeded.comment);
    await expect(rowBody(statement)).toHaveCount(1);
    await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await rowBody(statement).getByRole("button", { name: CONTROL_LABELS.let_close }).click();
    await focusRow(page, seeded.comment);
    await expect(rowBody(statement)).toHaveCount(0);

    expect(await nodeRows(page).locator("[title]").count()).toBe(0);
  });
});

interface Jump {
  readonly crossingTop: number;
  readonly cut: boolean;
  readonly first: string | null;
  readonly top: number;
  readonly inView: readonly string[];
}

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

async function expectFirstHeld(
  page: Page,
  rows: { readonly above: string; readonly crossing: string },
  jump: Jump,
  where: string
): Promise<void> {
  await expect(
    rowMore(nodeRow(page, rows.above)),
    `${where} the row above the view was not cut`
  ).toHaveCount(1);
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

// SLOW(>=2s): sixty-six long rows seeded, loaded at two widths, scrolled to their foot and to
// If this test fails because it is brittle, delete it.
test("a long jump into the middle of the page keeps the first row wholly in view where it stood as the rows there are cut @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongRows, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await openLongRows(page, seeded.key, size, where);
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await expect
        .poll(
          () =>
            page.evaluate(() =>
              [...document.querySelectorAll("[data-node-row]")].some((row) => {
                const box = row.getBoundingClientRect();
                return box.bottom <= 0 && row.querySelector("[data-node-more]") !== null;
              })
            ),
          { message: `${where} no row above the view at the page's foot was cut` }
        )
        .toBe(true);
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

// SLOW(>=2s): sixty-six long rows seeded, loaded at two widths, and each jump into them waited
// If this test fails because it is brittle, delete it.
test("a long jump that lands on the reader's own rows keeps the first of them where it stood as the row above them is cut @phone", async ({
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
        `${where} the first row was not cut`
      ).toHaveCount(1);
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

interface FirstViewFrame {
  readonly cut: boolean;
  readonly height: number;
  readonly top: number;
  readonly view: number;
}

// SLOW(>=2s): sixty-six long rows seeded, and the page loaded at two widths, each watched over
// If this test fails because it is brittle, delete it.
test("a long row in the first view is drawn cut on the first frame it is drawn in, and its height holds 60 frames later @phone", async ({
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
      expect(first.cut, `${where} the row was drawn whole on the first frame it was drawn in`).toBe(
        true
      );
      expect(
        frames.map((frame) => frame.height).filter((height) => height !== first.height),
        `${where} the row's height changed in the 60 frames after its first`
      ).toEqual([]);
    }
  });
});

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
      // The poll above waited until every row drew its stored author, and nothing moved since,
      // so one read lists the rows that poll saw.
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

// SLOW(>=2s): a seeded issue of every kind of node, its rows and their names waited for, then
// If this test fails because it is brittle, delete it.
test("a row's Reply and Answer set the page's writer, and a decision asked to change draws it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedRows, async (page, seeded) => {
    await openIssue(page, seeded.key);
    await expectSeedDrawn(page, seeded);
    const writes = watchApiRequests(page);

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

    const statement = await focusRow(page, `${seeded.slugs.spec}#b-r-one`);
    await expect(statement.locator("[data-row-act]")).toHaveCount(1);
    await expect(rowAct(statement, "reply"), "the focused statement draws no Reply").toHaveCount(1);
    const check = await focusRow(page, `${seeded.slugs.verification}#b-c1`);
    await expect(check.locator("[data-row-act]")).toHaveCount(0);

    const shaping = await focusRow(page, seeded.shaping);
    await expect(shaping.locator("button[data-row-action]")).toHaveCount(2);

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

// SLOW(>=2s): every node kind seeded, a coverage response read without trees, and the names
// If this test fails because it is brittle, delete it.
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
    await createComment(seeded.key, { body: reference });
    return { reference, seeded };
  };
  await phase(browser, seed, async (page, { reference, seeded }) => {
    const rowId = blockNodeId(seeded.slugs.spec, "r-cites");
    const coveragePath = `/api/v1/issues/${seeded.key}/coverage`;
    await page.route(`**${coveragePath}`, async (route) => {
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
