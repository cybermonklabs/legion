/** @stack real each row reads two issues the server seeded on the new issue page: it moves
 *  between them in the browser and opens and closes Details there */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createComment, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import {
  closeDetails,
  detailsClose,
  detailsControl,
  gotoIssue,
  issuePage,
  viewportAt,
} from "./issue-page";
import { drawer } from "./issue-page-drawer";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect, type Locator, type Page } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

interface TwoIssues {
  readonly first: string;
  readonly second: string;
}

async function seedTwoIssues(): Promise<TwoIssues> {
  await createProject({ key: "OPN", name: "Opener" });
  const first = await createIssue({ project: "OPN", title: "The first issue the reader reads" });
  const second = await createIssue({
    parent: first.key,
    project: "OPN",
    title: "The second issue, under the first",
  });
  return { first: first.key, second: second.key };
}

function pathLink(page: Page, key: string): Locator {
  return issuePage(page).getByTestId("issue-path").locator(`a[href="/issues/${key}"]`);
}

async function expectShutOnArrival(page: Page, key: string, arrival: string): Promise<void> {
  await expect(page).toHaveURL(new RegExp(`/issues/${key}(?:[/?#]|$)`));
  await expect(detailsControl(page), `${arrival}: the page draws no Details control`).toBeVisible();
  await nextFrames(page);
  await expect(drawer(page), `${arrival}: Details is open on arrival`).toBeHidden();
  await expect(detailsControl(page)).toHaveAttribute("aria-expanded", "false");
}

for (const width of [1024, 390] as const) {
  // SLOW(>=2s): two seeded issues, then Details opened on one and three moves in the browser between them.
  test(`at ${width} px Details is shut on each arrival at an issue, also on a return to the first one${width < 768 ? " @phone @phone-only" : ""}`, async ({
    page,
  }) => {
    const { first, second } = await seedTwoIssues();
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${second}`);
    await expectShutOnArrival(page, second, "the load of the second issue");
    await expect(
      pathLink(page, first),
      "the second issue's path draws no link to the first"
    ).toBeVisible();
    await pathLink(page, first).click();
    await expectShutOnArrival(page, first, "the move to the first issue");
    await detailsControl(page).click();
    await expect(drawer(page), "the Details control opened no Details").toBeVisible();

    await page.goBack();
    await expectShutOnArrival(page, second, "Back to the second issue");
    await page.goForward();
    await expectShutOnArrival(page, first, "Forward to the first issue, where Details was open");
  });
}

const PLACES = [
  { kind: "over the page", width: 1024 },
  { kind: "docked", width: 1440 },
] as const;

function editTitle(page: Page): Locator {
  return issuePage(page).getByRole("button", { exact: true, name: CONTROL_LABELS.edit_title });
}

async function arriveShut(page: Page, width: number): Promise<void> {
  await createProject({ key: "OPN", name: "Opener" });
  const { key } = await createIssue({ project: "OPN", title: "The issue whose Details opens" });
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, `/issues/${key}`);
  if (width >= 1280) {
    await expect(drawer(page), `at ${width} px Details is not open on arrival`).toBeVisible();
    await closeDetails(page);
  }
  await expect(drawer(page), `at ${width} px Details is not shut`).toBeHidden();
  await expect(detailsControl(page), "the page draws no Details control").toBeVisible();
}

for (const place of PLACES) {
  // SLOW(>=2s): a seeded issue, then Details opened by a mouse press on its control and closed by Enter on its Close.
  test(`at ${place.width} px (${place.kind}) Close after a mouse press on the Details control gives the focus to that control`, async ({
    page,
  }) => {
    await arriveShut(page, place.width);
    await expect(editTitle(page), "the page draws no Edit title").toHaveCount(1);
    await editTitle(page).focus();
    await detailsControl(page).click();
    await expect(drawer(page), "the Details control opened no Details").toBeVisible();
    await expect(
      editTitle(page),
      "the mouse press moved the focus off Edit title, so the row proves nothing"
    ).toBeFocused();
    await detailsClose(page).focus();
    await page.keyboard.press("Enter");
    await expect(drawer(page), "Enter on Close left Details open").toBeHidden();
    await expect(
      detailsControl(page),
      "Close gave the focus to Edit title, not to the Details control that opened Details"
    ).toBeFocused();
  });

  // SLOW(>=2s): a seeded issue, then Details opened by Enter on its control and closed by Enter on its Close.
  test(`at ${place.width} px (${place.kind}) Close after Enter on the Details control gives the focus to that control`, async ({
    page,
  }) => {
    await arriveShut(page, place.width);
    await detailsControl(page).focus();
    await page.keyboard.press("Enter");
    await expect(drawer(page), "Enter on the Details control opened no Details").toBeVisible();
    await expect(
      detailsControl(page),
      "Enter on the Details control moved the focus"
    ).toBeFocused();
    await detailsClose(page).focus();
    await page.keyboard.press("Enter");
    await expect(drawer(page), "Enter on Close left Details open").toBeHidden();
    await expect(
      detailsControl(page),
      "Close did not give the focus to the Details control"
    ).toBeFocused();
  });
}

// SLOW(>=2s): a seeded issue with nothing said, loaded twice at each of two widths, once with the conversation's code held.
test("at 1024 and 390 px Shift+M pressed before the empty conversation lands keeps the focus in Details, and an ordinary arrival still puts the caret in Row words", async ({
  page,
}) => {
  await createProject({ key: "OPN", name: "Opener" });
  const { key } = await createIssue({
    project: "OPN",
    title: "An issue where nothing is said yet",
  });
  const address = `/issues/${key}/conversation?conversation=tree`;
  const treeCode = "**/assets/ConversationTreeTab-*.js";
  const rowWords = page.getByRole("textbox", { exact: true, name: "Row words" });
  const focusInDetails = () => drawer(page).evaluate((box) => box.contains(document.activeElement));
  for (const width of [1024, 390] as const) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, address);
    await expect(
      rowWords,
      `at ${width} px an ordinary arrival put no caret in Row words`
    ).toBeFocused();

    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    await page.route(treeCode, async (route) => {
      asked.resolve();
      await answer.promise;
      await route.continue();
    });
    await page.goto("about:blank");
    await page.goto(address);
    await asked.promise;
    await expect(detailsControl(page), "the page draws no Details control").toBeVisible();
    await expect(drawer(page), `at ${width} px Details is open on arrival`).toBeHidden();
    await page.keyboard.press("Shift+M");
    await expect(
      drawer(page),
      `at ${width} px Shift+M before the landing opened no Details`
    ).toBeVisible();
    await expect
      .poll(() => focusInDetails(), `at ${width} px Shift+M put the focus outside Details`)
      .toBe(true);
    answer.resolve();
    await expect(
      page.locator("[data-tree-blank], [data-tree-line]").first(),
      `at ${width} px the empty conversation did not draw`
    ).toBeAttached();
    await nextFrames(page);
    expect(
      await focusInDetails(),
      `at ${width} px the empty conversation's landing took the focus out of Details`
    ).toBe(true);
    await expect(rowWords, `at ${width} px the caret went to Row words`).toHaveCount(0);
    await page.unroute(treeCode);
  }
});

// SLOW(>=2s): a seeded issue with one post, loaded at two widths, and Details opened and closed from the post's row.
test("at 1440 and 390 px Shift+M pressed on a focused row of the conversation opens Details, and a second Shift+M closes it", async ({
  page,
}) => {
  await createProject({ key: "OPN", name: "Opener" });
  const { key } = await createIssue({ project: "OPN", title: "An issue with one post" });
  await createComment(key, { body: "A post whose row holds the focus." });
  const row = page.locator('[data-tree-row^="comment/"]');
  for (const width of [1440, 390] as const) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${key}/conversation?conversation=tree`);
    await expect(row, `at ${width} px the conversation draws no row for the post`).toHaveCount(1);
    if (width >= 1280) await closeDetails(page);
    await expect(drawer(page), `at ${width} px Details is not shut`).toBeHidden();
    await row.focus();
    await expect(row, `at ${width} px the post's row did not take the focus`).toBeFocused();
    await page.keyboard.press("Shift+M");
    await expect(
      drawer(page),
      `at ${width} px Shift+M on a focused row opened no Details`
    ).toBeVisible();
    await page.keyboard.press("Shift+M");
    await expect(drawer(page), `at ${width} px a second Shift+M left Details open`).toBeHidden();
  }
});
