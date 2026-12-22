/** @stack stub Chromium moves focus and positions the outline using the recorded issue reads. */
import { expect, type Page } from "@playwright/test";
import {
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "../web/src/features/issue-page/identity-block";
import { KEY_REPORTS } from "../web/src/features/issue-page/page-structure";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { DRAWN_LEVELS } from "../web/src/features/issue-page/tree-fold";
import { getArtifact } from "./api";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, issuePage } from "./issue-page";
import {
  type DrawnRow,
  drawnRows,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  tree,
} from "./issue-page-g";
import {
  focusedNodeId,
  focusInside,
  identityBlockBottom,
  nodeBodies,
  onScreen,
  pinnedBodies,
  standInFootBox,
  treeActiveDescendant,
} from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  const seeded = await seedWholeIssue();
  const specSlug = (await getArtifact(seeded.specArtifactId)).slug;
  const requirement = seeded.requirements[0];
  const decision = seeded.decisions[0];
  if (requirement === undefined || decision === undefined) {
    throw new Error("The whole-issue seed needs its first requirement and the decision behind it");
  }
  return { decision, key: seeded.key, requirement, specSlug };
});

async function openTree(page: Page, key: string): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ height: 900, width: 1280 });
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectOpeningLanded(page);
  await focusThePage(page);
}

async function expectTreeDrawn(page: Page): Promise<void> {
  await expect(
    issuePage(page),
    "the page draws no [data-issue-page] root, so this is not the redesigned issue page"
  ).toHaveCount(1);
  await expect(tree(page), 'the page draws no role="tree" named "Issue tree"').toHaveCount(1);
}

async function visibleIds(page: Page): Promise<string[]> {
  return (await drawnRows(page)).filter((row) => row.visible).map((row) => row.id ?? "<no id>");
}

async function focusedRow(page: Page): Promise<string | null> {
  return (await focusedNodeId(page)) ?? (await treeActiveDescendant(page));
}

/** The focused row is on screen, clear of the sticky identity block and above the box at the
 *  foot, as it must be after every move and not only at the end. The foot is bound as `onScreen`
 *  bounds it: the window's height less the height the page publishes for that box
 *  (`FOOT_HEIGHT_PROPERTY`), unset while no box is drawn. */
async function expectFocusedRowClear(page: Page, after: string): Promise<void> {
  const id = await focusedRow(page);
  expect(id, `${after} left the focus on no row`).not.toBeNull();
  const row = (await drawnRows(page)).find((candidate) => candidate.id === id);
  const box = row?.box ?? null;
  expect(box, `${after} left the focus on a row with no box`).not.toBeNull();
  const header = (await identityBlockBottom(page)) ?? 0;
  expect(
    box?.y ?? -1,
    `after ${after} the focused row sits under the sticky header`
  ).toBeGreaterThanOrEqual(header - 1);
  const floor = await page.evaluate(
    (property) =>
      window.innerHeight -
      (Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue(property)) ||
        0),
    FOOT_HEIGHT_PROPERTY
  );
  expect(
    (box?.y ?? 0) + (box?.height ?? 0),
    `after ${after} the focused row is below the viewport or under the box at its foot`
  ).toBeLessThanOrEqual(floor);
}

async function expectFocusedRowOnScreen(page: Page, after: string, failure: string): Promise<void> {
  const id = await focusedRow(page);
  expect(id, `${after} left the focus on no row`).not.toBeNull();
  await expect
    .poll(() => onScreen(nodeRow(page, id ?? "").first()), { message: `${after} ${failure}` })
    .toBe(true);
}

function zoomMisplaced(page: Page): Promise<string[]> {
  return tree(page).evaluate(
    (element, { band, foot }) => {
      const published = getComputedStyle(document.documentElement);
      const top = Number.parseFloat(published.getPropertyValue(band)) || 0;
      const floor = window.innerHeight - (Number.parseFloat(published.getPropertyValue(foot)) || 0);
      const wrong: string[] = [];
      const line = element.parentElement
        ?.querySelector("[data-crumb]")
        ?.parentElement?.getBoundingClientRect();
      if (line === undefined) wrong.push("no crumb line is drawn");
      else if (line.top < top - 1) {
        wrong.push(
          `the crumb line stands at ${Math.round(line.top)} to ${Math.round(line.bottom)} px, under a band ${top} px tall`
        );
      }
      const row = document.activeElement?.closest("[data-node-row]")?.getBoundingClientRect();
      if (row === undefined) wrong.push("the focus is on no row");
      else if (row.top < top - 1 || row.top >= floor) {
        wrong.push(
          `the focused row's top stands at ${Math.round(row.top)} px, off the screen between ${top} and ${Math.round(floor)} px`
        );
      }
      return wrong;
    },
    { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
  );
}

async function expectZoomPlaced(page: Page, after: string): Promise<void> {
  await expect
    .poll(() => zoomMisplaced(page), {
      message: `${after} left the crumb line under the band or the focused row's top off the screen`,
    })
    .toEqual([]);
  // A growing row used to move the crumb line back under the sticky band.
  await page.waitForTimeout(1_000);
  expect(await zoomMisplaced(page), `${after}, a second later`).toEqual([]);
}

async function pressToOutlineEnd(page: Page, key: "End" | "Home"): Promise<void> {
  await page.keyboard.press(key);
  const ids = await visibleIds(page);
  const [end, row] = key === "End" ? ["last", ids.at(-1)] : ["first", ids[0]];
  expect(await focusedNodeId(page), `${key} did not move to the outline's ${end} row`).toBe(
    row ?? ""
  );
}

function heldIn(rows: readonly DrawnRow[], id: string): number {
  const at = rows.findIndex((row) => row.id === id);
  const level = Number(rows[at]?.level ?? 0);
  let held = 0;
  for (let index = at + 1; index < rows.length; index += 1) {
    if (Number(rows[index]?.level ?? 0) <= level) break;
    held += 1;
  }
  return held;
}

test("the tree's keys move, fold, zoom and cycle the outline", async ({ page, scene }) => {
  await openTree(page, scene.key);

  const order = await visibleIds(page);
  expect(
    order.length,
    "the keys have no rows to move through: the tree draws none"
  ).toBeGreaterThan(3);
  await expectTreeDrawn(page);

  // j, k and the arrows move to the next and previous visible row.
  await page.keyboard.press("Tab");
  expect(await focusedRow(page), "Tab did not put the reader on the first row").toBe(order[0]);
  for (const [index, step] of [
    [1, "j"],
    [2, "ArrowDown"],
    [1, "k"],
    [0, "ArrowUp"],
  ] as const) {
    await page.keyboard.press(step);
    expect(await focusedRow(page), `${step} did not move to row ${index}`).toBe(order[index]);
    await expectFocusedRowClear(page, step);
  }

  // Home and End reach the first and last visible row.
  await page.keyboard.press("End");
  expect(await focusedRow(page), "End did not reach the last visible row").toBe(
    order[order.length - 1]
  );
  await expectFocusedRowClear(page, "End");
  await page.keyboard.press("Home");
  expect(await focusedRow(page), "Home did not reach the first visible row").toBe(order[0]);

  // The right arrow unfolds the focused node and then moves into its first child; the left
  // arrow moves back to the parent and then folds it. The branch is one above the drawn
  // levels, because that is where unfolding draws the children as rows of their own: a
  // branch below them folds to one line the open-deeper key is for (`tree-fold.ts`), which
  // is no child row for an arrow to move into. The page opens folded to the frontier, so
  // there are plenty either way.
  const folded = (await drawnRows(page)).find(
    (row) => row.expanded === "false" && Number(row.level) < DRAWN_LEVELS
  );
  expect(
    folded,
    "no branch above the drawn levels is folded, so the arrows have nothing to unfold"
  ).toBeDefined();
  const branch = folded?.id ?? "";
  await nodeRow(page, branch).first().focus();
  await page.keyboard.press("ArrowRight");
  expect(
    (await drawnRows(page)).find((row) => row.id === branch)?.expanded,
    "the right arrow did not unfold the focused node"
  ).toBe("true");
  expect(await focusedRow(page), "the right arrow left the focused node before unfolding it").toBe(
    branch
  );
  // The branch's first child is the row after it one level deeper, which is where the second
  // right arrow has to land: "not the branch" would also hold for a focus that was lost or
  // that moved to the branch's own sibling.
  const unfolded = (await drawnRows(page)).filter((row) => row.visible);
  const at = unfolded.findIndex((row) => row.id === branch);
  const firstChild = unfolded[at + 1];
  expect(
    firstChild?.level,
    "the unfolded branch draws no row under it, so it has no first child to move into"
  ).toBe(String(Number(unfolded[at]?.level ?? "0") + 1));
  await page.keyboard.press("ArrowRight");
  expect(
    await focusedRow(page),
    "the second right arrow did not move into the branch's first child"
  ).toBe(firstChild?.id);
  await page.keyboard.press("ArrowLeft");
  expect(await focusedRow(page), "the left arrow did not move to the parent").toBe(branch);
  await page.keyboard.press("ArrowLeft");
  expect(
    (await drawnRows(page)).find((row) => row.id === branch)?.expanded,
    "the second left arrow did not fold the focused node"
  ).toBe("false");

  // o pins the focused node's body open, and again closes it.
  await page.keyboard.press("o");
  expect(await pinnedBodies(page).count(), "o pinned no body open").toBe(1);
  await page.keyboard.press("o");
  expect(await pinnedBodies(page).count(), "o did not close the pinned body").toBe(0);

  // . zooms into the focused node and , comes back out one level.
  const whole = await visibleIds(page);
  await page.keyboard.press(".");
  const zoomed = await visibleIds(page);
  expect(zoomed.length, "the zoom key drew the same rows, so it zoomed into nothing").toBeLessThan(
    whole.length
  );
  expect(zoomed[0], "the zoom key did not make the focused node the tree's root").toBe(branch);
  await page.keyboard.press(",");
  expect(await visibleIds(page), "the key back out did not restore the level above").toEqual(whole);

  // q moves to the next open question, whatever its depth.
  await page.keyboard.press("q");
  const question = await focusedRow(page);
  expect(
    (await drawnRows(page)).find((row) => row.id === question)?.type,
    "the next-question key reached a row that is no open question"
  ).toBe("ask");

  // w moves into the decision behind the focused node.
  await nodeRow(page, blockNodeId(scene.specSlug, scene.requirement)).first().focus();
  await page.keyboard.press("w");
  expect(await focusedRow(page), "w did not move into the decision behind the node").toBe(
    blockNodeId(scene.specSlug, scene.decision)
  );

  // z cycles the whole tree: first lines, first lines with bodies to depth two, everything.
  await focusThePage(page);
  const atFirst = await drawnRows(page);
  const firstLines = atFirst.filter((row) => row.visible).map((row) => row.id ?? "<no id>");
  const openAtFirst = new Set(
    atFirst.filter((row) => row.expanded === "true").map((row) => row.id)
  );
  await page.keyboard.press("z");
  expect(
    await nodeBodies(page).count(),
    "the second state of the cycle draws no bodies"
  ).toBeGreaterThan(1);
  await page.keyboard.press("z");
  const everything = await drawnRows(page);
  expect(
    everything.filter((row) => row.visible).length,
    "the third state of the cycle draws no more rows than the first"
  ).toBeGreaterThan(firstLines.length);
  // In that state Left on an open row folds that branch at once, and every other row stays
  // drawn: it recorded a fold the state did not draw, which changed nothing on the page. The
  // branch is one the first state draws folded, so the cycle still comes back to its lines.
  const atBranch = everything.findIndex(
    (row) => row.visible && row.expanded === "true" && !openAtFirst.has(row.id)
  );
  const foldedBranch = everything[atBranch];
  expect(
    foldedBranch,
    "the third state of the cycle draws no branch the first draws folded"
  ).toBeTruthy();
  // Every open branch outside the rows the branch holds is one the fold must leave open.
  const outside = [
    ...everything.slice(0, atBranch),
    ...everything.slice(atBranch + 1 + heldIn(everything, foldedBranch?.id ?? "")),
  ];
  const stillOpen = outside
    .filter((row) => row.visible && row.expanded === "true")
    .map((row) => row.id);
  await focusRow(page, foldedBranch?.id ?? "");
  await page.keyboard.press("ArrowLeft");
  await expect(
    nodeRow(page, foldedBranch?.id ?? "").first(),
    "Left on an open row in the cycle's third state drew the branch still open"
  ).toHaveAttribute("aria-expanded", "false");
  expect(await focusedRow(page), "Left moved off the row it folded").toBe(foldedBranch?.id ?? "");
  const afterFold = await drawnRows(page);
  expect(afterFold.filter((row) => row.visible).length, "the fold drew no fewer rows").toBeLessThan(
    everything.filter((row) => row.visible).length
  );
  expect(
    afterFold.filter((row) => row.visible && row.expanded === "true").map((row) => row.id),
    "the fold closed another branch of the third state"
  ).toEqual(stillOpen);
  await page.keyboard.press("z");
  expect(await visibleIds(page), "the cycle did not come back to the first lines").toEqual(
    firstLines
  );
});

test("Tab enters and leaves the tree at one stop and each key keeps the row on screen", async ({
  page,
  scene,
}) => {
  test.setTimeout(120_000);
  await openTree(page, scene.key);

  const order = await visibleIds(page);

  // One stop in: Tab reaches the tree, and the next Tab leaves it rather than stepping through
  // its rows, as the WAI-ARIA tree pattern requires.
  await page.keyboard.press("Tab");
  expect(await focusInside(tree(page)), "Tab did not enter the tree").toBe(true);
  await expectTreeDrawn(page);
  await page.keyboard.press("j");
  const inside = await focusedRow(page);
  expect(inside, "j moved to no row inside the tree").toBe(order[1]);
  await page.keyboard.press("Tab");
  expect(
    await focusInside(tree(page)),
    "Tab stepped to another row of the tree instead of leaving it"
  ).toBe(false);
  await page.keyboard.press("Shift+Tab");
  expect(await focusInside(tree(page)), "Shift+Tab did not come back into the tree").toBe(true);
  expect(await focusedRow(page), "Shift+Tab came back to another row than the one left").toBe(
    inside
  );

  // The focused row is inside the viewport and clear of the sticky header after every move,
  // including the ones that scroll the page.
  for (let step = 0; step < Math.min(order.length - 1, 12); step += 1) {
    await page.keyboard.press("j");
    await expectFocusedRowClear(page, `move ${step + 1} with j`);
  }
  await pressToOutlineEnd(page, "End");
  await expectFocusedRowClear(page, "End");
  // The cycle key moves no focus, and draws bodies and then whole branches above the focused
  // row: a key that moves no focus still keeps the focused row on screen, held there while the
  // rows above it grow. On a long issue at 1440 by 900, before the page placed it, the row's
  // top stood at 3,276, 3,991 and 694 px after the three presses.
  for (const press of [1, 2, 3]) {
    await page.keyboard.press("z");
    await expectFocusedRowOnScreen(
      page,
      `press ${press} of z on the last row`,
      "left the focused row off the screen"
    );
  }
  await pressToOutlineEnd(page, "Home");
  await expectFocusedRowClear(page, "Home");
  // Home on the first row while it already holds the focus, after the reader scrolled it off
  // the screen: the move moves no focus, and still brings the row back on screen, since a key
  // that leaves the reader on a row they cannot see has taken them nowhere. Before it the row
  // stayed where the scroll left it, thousands of pixels above.
  const first = (await focusedNodeId(page)) ?? "";
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect
    .poll(() => onScreen(nodeRow(page, first).first()), {
      message: "the scroll to the page's foot left the first row on screen",
    })
    .toBe(false);
  await pressToOutlineEnd(page, "Home");
  await expectFocusedRowClear(page, "Home on the row that holds the focus, scrolled off");

  // The box at the foot of the screen: the page draws one to write in and publishes its height
  // on the document element (`FOOT_HEIGHT_PROPERTY` of `identity-block.ts`), and the page
  // brings the focused row clear of it as it does of the band at the top. A 200 px stand-in
  // for that box: every move keeps the focused row whole above it. Measured at the outline's
  // own head with only the height published and no box: the moves from the seventh on lift the
  // row to 8 px above it, and End leaves the last row under it, with the page scrolled as far
  // as it goes.
  const takeFootAway = await standInFootBox(page, 200);
  for (let step = 0; step < Math.min(order.length - 1, 12); step += 1) {
    await page.keyboard.press("j");
    await expectFocusedRowOnScreen(
      page,
      `move ${step + 1} with j`,
      "left the focused row under the box at the foot"
    );
  }
  await pressToOutlineEnd(page, "End");
  await expectFocusedRowOnScreen(page, "End", "left the focused row under the box at the foot");
  await takeFootAway();

  // At 760 px and below the header scrolls away and the view row stays at the top, the band
  // the header publishes (`IDENTITY_HEIGHT_PROPERTY`): the moves up from the outline's last row
  // take the page up under it, and each keeps the focused row whole and clear below it. Home
  // first, so that End moves and places the last row at this size. Measured with the band read
  // as 0 at this size by all three that place a row below it - `bringOnScreen`,
  // `belowWhatStays` (`NodeRow.tsx`) and the page's `scroll-padding-top`, by which a key's
  // focus scrolls - moves with k left the row's top at 40, 13, 15 and 0 px under a band 51 px
  // tall; at the outline's own head, where nothing published the band, at 40, 13 and 0 px.
  await page.setViewportSize({ height: 664, width: 390 });
  await pressToOutlineEnd(page, "Home");
  await pressToOutlineEnd(page, "End");
  for (let step = 0; step < 25; step += 1) {
    await page.keyboard.press("k");
    await expectFocusedRowOnScreen(
      page,
      `move ${step + 1} with k from End at 390x664`,
      "left the focused row off the screen or under the band that stays at the top"
    );
  }
  // A zoom draws the crumb line above the rows it zooms to, and places that line below the
  // band, with the focused row still on screen. The moves up with k leave the row just under
  // the band, where on a long issue the line drawn above it stood at -5 to 39 px under a band
  // 51 px tall, and the reader read it only once they had scrolled.
  await page.keyboard.press(".");
  await expectZoomPlaced(page, ". at 390x664");
  await expectFocusedRowOnScreen(page, ". at 390x664", "left the focused row off the screen");
  // Right on the row the zoom is rooted at, which is drawn open over what it holds, moves to
  // its first child, and where nothing is under it says so at the row, as every key with
  // nowhere to go does. At 390 by 664 it zoomed into the row it was on: nothing moved and
  // nothing was said.
  const [zoomRoot, under] = await drawnRows(page);
  expect(zoomRoot?.id, ". left the focus on another row than the zoom's own").toBe(
    await focusedRow(page)
  );
  await page.keyboard.press("ArrowRight");
  if (under !== undefined && Number(under.level) > Number(zoomRoot?.level)) {
    await expect
      .poll(() => focusedRow(page), {
        message: "Right on the zoom's own row did not move to its first child",
      })
      .toBe(under.id);
  } else {
    await expect(
      nodeRow(page, zoomRoot?.id ?? "")
        .first()
        .locator("[data-row-report]"),
      "Right on the zoom's own row, with nothing under it, did not say so at the row"
    ).toHaveText(KEY_REPORTS.nothing_under);
    expect(await focusedRow(page), "Right with nothing under the row moved the focus").toBe(
      zoomRoot?.id
    );
  }
});
