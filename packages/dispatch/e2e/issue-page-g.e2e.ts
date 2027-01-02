import type { Actor, DecisionLink, IssueDecisions } from "@legion/contracts";
import type { Locator } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { POST_MARK_WORDS } from "../web/src/features/refs/post-marks";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject, deleteComment } from "./api";
import { nextFrames } from "./frames";
import { seedReviewList } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import {
  DESKTOP,
  focusThePage,
  openIssue,
  PHONE,
  phase,
  seedWideNote,
  WIDE_NOTE_COLUMNS,
} from "./issue-page-g";
import { treeRow } from "./issue-page-m";
import { pressChord } from "./keyboard";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

test.use({ conversation: "rule" });

declare global {
  interface Window {
    __firstViewFrames?: FirstViewFrame[];
  }
}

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

const TREE_POSTS = 80;

async function seedLongTree(): Promise<{ readonly key: string }> {
  await createProject({ key: "STAY", name: "Rows that stay in sight" });
  const { key } = await createIssue({
    project: "STAY",
    spec: "The Spec tab of a tree longer than a phone.",
    title: "A tree longer than a phone",
  });
  for (let post = 1; post <= TREE_POSTS; post += 1) {
    await createComment(key, {
      body: `Post ${post} of a tree longer than a phone.`,
      under: `dispatch://${key}`,
    });
  }
  return { key };
}

// SLOW(>=2s): eighty posts seeded and loaded at 390 px, a scroll, a focus and t s.
// If this test fails because it is brittle, delete it.
test("at 390 px a focused row stands below the view row that stays at the top, after a focus that does not scroll, and t s leaves the focus on the view row's one control, which names Spec, in sight", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongTree, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await openIssue(page, seeded.key);
    await expect(page.locator('[role="tree"] [data-tree-row]')).toHaveCount(TREE_POSTS);
    await focusThePage(page);
    const id = await page.evaluate(() => {
      let band = document.querySelector("[data-filter-row]");
      while (band !== null && getComputedStyle(band).position !== "sticky") {
        band = band.parentElement;
      }
      const stays = band?.getBoundingClientRect().height ?? 0;
      const room = document.documentElement.scrollHeight - window.innerHeight;
      for (const row of document.querySelectorAll<HTMLElement>('[role="tree"] [data-tree-row]')) {
        const top = row.getBoundingClientRect().top + window.scrollY;
        const at = top - stays + 10;
        if (top > window.innerHeight && at < room) {
          window.scrollTo(0, at);
          return row.getAttribute("data-tree-row");
        }
      }
      return null;
    });
    expect(id, "no row has room below it to be scrolled under the view row").not.toBeNull();
    const row = treeRow(page, id ?? "");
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
    const control = page.getByTestId("issue-tabs").locator("[data-tabs-menu]");
    await expect(
      control.locator("[data-tabs-menu-words]"),
      "after t s the view row's one control does not name Spec"
    ).toHaveText(/^Spec( \d+)?$/);
    await expect(control, "t s left the focus off the view row's one control").toBeFocused();
    await expect(
      control,
      "after t s the view row's one control is not whole on the screen"
    ).toBeInViewport({ ratio: 1 });
    expect(
      await control.evaluate((element) => {
        const { bottom, left, right, top } = element.getBoundingClientRect();
        const middle = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
        return middle !== null && element.contains(middle);
      }),
      "after t s something covers the view row's one control"
    ).toBe(true);
  });
});

// SLOW(>=2s): eighty posts seeded and loaded at 1440 px, a focused row, t s and t c.
test("at 1440 px t s from a focused row of the tree leaves the focus on the Spec tab, not on the page, and t c takes it back into the tree", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLongTree, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    await openIssue(page, seeded.key);
    const rows = page.locator('[role="tree"] [data-tree-row]');
    await expect(rows).toHaveCount(TREE_POSTS);
    const row = rows.nth(2);
    await row.focus();
    await expect(row, "the tree's row took no focus").toBeFocused();
    await pressChord(page, "t", "s");
    await expect(page, "t s did not open Spec").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "spec")}$`)
    );
    await expect(
      page.getByTestId("issue-tabs").getByRole("tab", { name: /^Spec( \d+)?$/ }),
      "t s from a focused row left the focus off the Spec tab"
    ).toBeFocused();
    await pressChord(page, "t", "c");
    await expect(page, "t c did not open Conversation").toHaveURL(
      new RegExp(`${presetPath(seeded.key, "conversation")}$`)
    );
    await expect
      .poll(
        () =>
          page.evaluate(
            () =>
              document.activeElement
                ?.closest('[role="tree"] [data-tree-row]')
                ?.getAttribute("data-tree-row") ?? null
          ),
        { message: "t c left the focus outside the tree" }
      )
      .not.toBeNull();
  });
});

// SLOW(>=2s): an issue with one post seeded and loaded at 390 px, and its table waited for until
// If this test fails because it is brittle, delete it.
test("at 390 px a note's table of sixteen columns scrolls inside its row, and the page is no wider than the screen", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await phase(browser, seedWideNote, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await openIssue(page, seeded.key);
    const table = treeRow(page, seeded.note).locator("table");
    await expect
      .poll(() => table.locator("th").count(), {
        message: "the note's row never drew the heads of its table",
      })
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
  const kept = await createComment(
    seeded.key,
    { body: "The ledger replays once at 03:00.\nThe second line." },
    asCorrector
  );
  const gone = await createComment(
    seeded.key,
    { body: "The ledger replays twice at 02:00." },
    asCorrector
  );
  await deleteComment(gone.id, asCorrector);
  return { ...seeded, gone: gone.id, kept: kept.id };
}

function commentLink(
  link: DecisionLink,
  key: string,
  id: string,
  node: Partial<DecisionLink["to"]>
): DecisionLink {
  return {
    ...link,
    to: {
      changed_at: null,
      changed_by: null,
      id,
      issue_key: key,
      kind: "comment",
      made_at: null,
      made_by: [corrector],
      parent: null,
      parent_version: null,
      ref: `dispatch://${key}/comment/${id}`,
      ...node,
    },
  };
}

// SLOW(>=2s): a seeded issue with a comment kept and one deleted, the Decisions tab loaded at 360 px on a faked read.
// If this test fails because it is brittle, delete it.
test("a decision's link to a comment reads its first line and its link to a deleted comment reads Deleted, each inside its card at 360 px, on a decisions read the page fakes", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await phase(browser, seedDeletedComment, async (page, seeded) => {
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
        tied.shaped = [
          ...(tied.shaped ?? []),
          commentLink(link, seeded.key, seeded.kept, {
            state: "live",
            text: "The ledger replays once at 03:00.\nThe second line.",
          }),
          commentLink(link, seeded.key, seeded.gone, {
            deleted_at: new Date().toISOString(),
            deleted_by: corrector,
            state: "gone",
          }),
        ];
        await route.fulfill({ json: read, response });
      }
    );
    await page.setViewportSize({ height: PHONE.height, width: 360 });
    await gotoIssue(page, presetPath(seeded.key, "decisions"));
    const card = page.locator(`#issue-decisions-panel li[data-decision="${seeded.tiedOlder}"]`);
    const links = card.locator("[data-decision-statements] > li");
    const kept = links.filter({ hasText: "The ledger replays once at 03:00." });
    await expect(kept.getByRole("link"), "the kept comment's link").toHaveText(
      "The ledger replays once at 03:00."
    );
    await expect(kept.getByRole("link")).toHaveAttribute(
      "href",
      `/issues/${seeded.key}/comments/${seeded.kept}`
    );
    const gone = links.filter({ hasText: POST_MARK_WORDS.deleted });
    await expect(gone, "the decision draws no entry for the deleted comment").toHaveText([
      POST_MARK_WORDS.deleted,
    ]);
    await expect(gone.getByRole("link"), "the deleted comment is still a link").toHaveCount(0);
    for (const [name, entry] of [
      ["kept", kept],
      ["deleted", gone],
    ] as const) {
      const outside = await entry.evaluate((element) => {
        const box = element.closest("li[data-decision]")?.getBoundingClientRect();
        if (box === undefined) return ["the entry sits in no card"];
        return [...element.getClientRects()]
          .filter((line) => line.left < box.left - 0.5 || line.right > box.right + 0.5)
          .map((line) => `${line.left}-${line.right} in ${box.left}-${box.right}`);
      });
      expect(outside, `the ${name} comment's entry runs past its card at 360 px`).toEqual([]);
    }
    await assertPageFits(page);
  });
});

interface FirstViewFrame {
  readonly cut: boolean;
  readonly height: number;
  readonly top: number;
  readonly view: number;
}
