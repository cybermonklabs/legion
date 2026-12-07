/** Every question these rows open is the server's own dry run of a status change, which it
 *  answers as the rule is on whatever the setting, and every choice they confirm is a change the
 *  server writes over the issues it names, held at the route until the row lets it through.
 *
 *  @stack real each question is the server's dry run of a status change, each confirmed choice is
 *  a change the server writes over the issues it names, and one row's board reads its list again
 *  on the live socket's word of that change before the change's answer lands */

import type { Issue, StatusChangeInput } from "../web/src/api/types";
import { WAY_OUT_LABELS } from "../web/src/features/issue/parent-status/ParentStatusDialog";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag } from "./board-drag";
import { pressDialogBackdrop } from "./dialog-backdrop";
import { listTrigger, pickFromList } from "./filters";
import { gotoIssue } from "./issue-page";
import { choiceLabel, holdChosenChange, openBoard, question, seedTree } from "./parent-status";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** Which way out of the question a focus row below takes: the two that close it before any
 *  choice, which write nothing, and the three that close it while the chosen change is out. */
type FocusWayOut = "keep" | "cancel" | "escape" | "backdrop" | "close";

/** Every way out of the question, each of which every focus row below takes. */
const WAYS_OUT: readonly FocusWayOut[] = ["keep", "cancel", "escape", "backdrop", "close"];

/** Whether `way` is taken after a choice, so it closes the question with that chosen change out
 *  and leaves it going. The other two are taken before any choice: they write nothing and leave
 *  the issue and the page as they were. */
function leavesChangeOut(way: FocusWayOut): boolean {
  return way !== "keep" && way !== "cancel";
}

/** What each way out is called in a row's message, so a failure says which one dropped the
 *  focus. */
const wayOutSaid: Readonly<Record<FocusWayOut, string>> = {
  backdrop: "the backdrop while the chosen change is out",
  cancel: `${WAY_OUT_LABELS.cancel} before a choice`,
  close: `${WAY_OUT_LABELS.close} while the chosen change is out`,
  escape: "Escape while the chosen change is out",
  keep: `${WAY_OUT_LABELS.keep} before a choice`,
};

/**
 * Takes `way` out of `dialog`, the question of a move whose chosen change is held at the route
 * (`holdChosenChange`). Keep as it is and Cancel close it before any choice, so nothing is
 * written; Escape, the backdrop and Close close it once the chosen change `choice` names is out
 * and still held. The backdrop is the sheet the question draws under itself
 * (`pressDialogBackdrop`), pressed at its own top left corner, which is outside the dialog's box.
 */
async function leaveQuestion(
  page: Page,
  dialog: Locator,
  way: FocusWayOut,
  choice: string
): Promise<void> {
  if (way === "keep" || way === "cancel") {
    const label = way === "keep" ? WAY_OUT_LABELS.keep : WAY_OUT_LABELS.cancel;
    await dialog.getByRole("button", { exact: true, name: label }).click();
    return;
  }
  await dialog.getByRole("button", { exact: true, name: choice }).click();
  await expect(dialog.getByRole("button", { exact: true, name: "Saving…" })).toBeVisible();
  if (way === "escape") {
    await page.keyboard.press("Escape");
  } else if (way === "backdrop") {
    await pressDialogBackdrop(page);
  } else {
    await dialog.getByRole("button", { exact: true, name: WAY_OUT_LABELS.close }).click();
  }
}

/** Opens `issue`'s page, drawn far enough for the header's controls to be there. */
async function openIssuePage(page: Page, issue: Issue): Promise<void> {
  await page.goto(`/issues/${issue.key}`);
  await expect(page.getByRole("heading", { level: 1, name: issue.title })).toBeVisible();
}

/** The new issue page's Issue actions control, which opens its one group of actions. The header
 *  it stands in holds the status select and the question a status write of either asks
 *  (`features/issue-page/IssueHeader.tsx`). */
function issueActions(page: Page): Locator {
  return page.getByTestId("issue-header").getByRole("button", {
    exact: true,
    name: CONTROL_LABELS.issue_actions,
  });
}

/** Opens `issue`'s new page at the address that draws it for a reader who has not turned it on
 *  (`?issue_page=new`), drawn far enough for the header's controls to be there. */
async function openNewIssuePage(page: Page, issue: Issue): Promise<void> {
  await gotoIssue(page, `/issues/${issue.key}?issue_page=new`);
  await expect(issueActions(page)).toBeVisible();
}

/** Opens the new page's Issue actions group and presses the action `id` in it, as a reader does,
 *  and answers the group's own control. The group closes under that press and hands the focus to
 *  that control before the action runs (`features/issue-page/IssueActionsMenu.tsx`), so the
 *  question the action asks opens from it. */
async function pressIssueAction(page: Page, id: "close" | "reopen"): Promise<Locator> {
  const control = issueActions(page);
  await control.click();
  await page.locator(`button[data-issue-action="${id}"]`).click();
  return control;
}

/** Runs the palette's row `label` on `page`: `$mod+k` opens the bar, the row's own words find it
 *  among the Actions, and Enter runs it. The bar gives the focus back to whatever held it as it
 *  opened and goes, and the row runs after that (`SearchPalette.tsx`). */
async function runPaletteRow(page: Page, label: string): Promise<void> {
  await page.keyboard.press("Control+k");
  await page.getByRole("combobox", { name: "Search" }).fill(label);
  await expect(
    page
      .getByRole("dialog", { name: "Search" })
      .getByRole("group", { name: "Actions" })
      .getByRole("option", { name: label })
  ).toBeVisible();
  await page.keyboard.press("Enter");
}

/** The focus inside the card of `key`: the card itself, or a control inside it, which is where
 *  the press that moved the card left it (`focusAfterMove`, `features/project/IssueBoard.tsx`).
 *  Nothing of it matches while the focus stands on the page's body. */
function focusInCard(page: Page, key: string): Locator {
  return page.locator(`[data-board-card="${key}"]:focus, [data-board-card="${key}"] :focus`);
}

/** The board's own keyboard move of `key`'s card from Todo to Backlog - `Shift+H`, the previous
 *  status - pressed with the focus on that card, as a reader makes it. Answers the focus inside
 *  the card (`focusInCard`) and the question the move asks. */
async function moveCardByKey(
  page: Page,
  key: string
): Promise<{ control: Locator; dialog: Locator }> {
  const card = page.locator(`[data-board-card="${key}"]`);
  await expect(card).toBeVisible();
  await card.focus();
  await page.keyboard.press("Shift+H");
  return { control: focusInCard(page, key), dialog: question(page, key, "backlog") };
}

/** One focus row: the control the question is opened from, named as the row's title names it;
 *  the choice a way out taken after a choice answers the question with; how it seeds an issue the
 *  question is asked of, named for `name`, and what it seeds once before that (`before`); how it
 *  opens that question from the control, which it answers with both; and the row's budget, which
 *  holds its whole run of every way out (`WAYS_OUT`). A row whose question something other than
 *  the control itself opens - the palette's row for the same move, a drop or a key on the board -
 *  names that in `openedBy`, which its title reads. */
interface FocusRow {
  /** What the row seeds once, before the first issue it seeds: what every way out of the row
   *  shares, such as the issue a lane of the board is drawn for. */
  readonly before?: () => Promise<void>;
  readonly choice: string;
  readonly control: string;
  /** Opens the question from the control the row answers for, and answers that control: the
   *  control itself, or, for a move made on the board, the focus inside the card the move was
   *  made from (`focusInCard`), since the press that moved it may have left the focus on a
   *  control inside the card. */
  readonly open: (page: Page, opened: Issue) => Promise<{ control: Locator; dialog: Locator }>;
  /** What opened the question, where the control itself did not: the row's title names it, so
   *  two rows that watch one control are told apart by what opened the question. */
  readonly openedBy?: string;
  /** How the row loads the page it opens the question from, where that is not today's issue
   *  page: the new page's own address (`openNewIssuePage`), or the board (`openBoard`). */
  readonly openPage?: (page: Page, opened: Issue) => Promise<void>;
  readonly seed: (name: string) => Promise<Issue>;
  readonly timeout: number;
}

/** The title `row` runs under: what opened the question, where that was not the control itself
 *  (`openedBy`), and the control every way out gives the focus back to. */
function focusRowTitle(row: FocusRow): string {
  const opened =
    row.openedBy === undefined ? "the question" : `the question ${row.openedBy} opened`;
  return `parent-status-choice: every way out of ${opened} gives the focus back to ${row.control}`;
}

/**
 * One way out, on a `page` already loaded on `opened`: `row.open` opens the question from the
 * control it answers, and `way` closes it. Asserts that the control keeps the focus, which is
 * what each row below proves.
 */
async function focusAfterWayOut(
  page: Page,
  row: FocusRow,
  way: FocusWayOut,
  opened: Issue
): Promise<void> {
  const { control, dialog } = await row.open(page, opened);
  await expect(dialog).toBeVisible();
  await leaveQuestion(page, dialog, way, row.choice);
  await expect(dialog).toHaveCount(0);
  await expect(
    control,
    `${wayOutSaid[way]}: the focus did not come back to ${row.control}`
  ).toBeFocused();
}

/** A done child under a done parent: reopening the child is a move Dispatch's rule stops, since
 *  it would leave the parent done over an open child, so the question offers moving that parent
 *  into work. */
async function seedClosedUnderDone(name: string): Promise<Issue> {
  const parent = await createIssue({ project: "CORE", title: `${name} parent` });
  const child = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: `${name} child`,
  });
  await patchIssue(child.key, { status: "done" });
  await patchIssue(parent.key, { status: "done" });
  return child;
}

/** A parent in Todo with open issues two levels under it, named for `name`: one move of that
 *  parent to Backlog - dropped into a Backlog cell, or moved there by the board's own key - is a
 *  move Dispatch's rule stops, since a child of it is in work. */
async function seedBoardTree(name: string): Promise<Issue> {
  return (await seedTree(name, "todo")).parent;
}

const FOCUS_ROWS: readonly FocusRow[] = [
  // Close issue is held while the question is checking, asking and writing, never disabled
  // (`heldPress`, `features/issue/IssueHeader.tsx`), so it keeps the focus the reader's press left
  // on it and the question gives that focus back at every way out, not at Close alone: the two that
  // write nothing - Keep as it is and Cancel - and the three that close the question while the
  // chosen change is out - Escape, the backdrop and Close. The focus assertion, "<way out>: the
  // focus did not come back to Close issue", fails for each of the five where Close issue disables
  // itself under the press: Chromium takes the focus off a control that turns disabled, and the
  // question then has nothing to give the focus back to.
  {
    choice: choiceLabel.include_children,
    control: "Close issue",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Close issue" });
      await control.click();
      return { control, dialog: question(page, opened.key, "done") };
    },
    seed: async (name) => (await seedTree(`Close ${name}`)).parent,
    timeout: 120_000,
  },
  // The status select is held while the question is checking, asking and writing - `aria-disabled`
  // and a pick that writes nothing - never disabled, so the question gives the focus back to it at
  // every way out. The focus assertion fails for each way out where the select disables itself
  // under the pick, which drops a keyboard reader's focus onto the page's body.
  {
    choice: choiceLabel.include_children,
    control: "the status select",
    open: async (page, opened) => {
      const control = listTrigger(page.getByTestId("issue-header"), "Status");
      await control.focus();
      await pickFromList(control, "Backlog");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    seed: async (name) => (await seedTree(`Pick ${name}`)).parent,
    timeout: 120_000,
  },
  // Reopen, the closed issue's one way back, is held the same way as Close issue, so the question a
  // reopen asks - its parent is done, and would be left done over an open child - gives the focus
  // back to Reopen at every way out. The focus assertion fails for each way out where Reopen
  // disables itself under the press.
  {
    choice: choiceLabel.include_parent,
    control: "Reopen",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Reopen issue" });
      await control.click();
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    seed: (name) => seedClosedUnderDone(`Reopen ${name}`),
    timeout: 120_000,
  },
  // The palette's Close issue row runs with the palette gone and the focus wherever the palette
  // gave it back - on no control, where the reader opened the palette from the page itself - so the
  // row hands the focus to the header's Close issue before it asks (`openFromControl`,
  // `features/issue/IssueHeader.tsx`), and the question gives it back there at every way out. The
  // focus assertion, "<way out>: the focus did not come back to Close issue", fails for each of the
  // five where the row asks with the focus still on the body: the question records no opener then
  // and leaves the focus where it found it.
  {
    choice: choiceLabel.include_children,
    control: "Close issue",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Close issue" });
      await runPaletteRow(page, "Close issue");
      return { control, dialog: question(page, opened.key, "done") };
    },
    openedBy: "the palette's Close issue",
    seed: async (name) => (await seedTree(`Palette ${name}`)).parent,
    timeout: 150_000,
  },
  // The palette's Reopen issue row, the same way: it hands the focus to the header's Reopen, the
  // closed issue's one way back, before it asks the question its parent being done raises. The
  // focus assertion fails for each way out where the row asks with the focus on the page's body.
  {
    choice: choiceLabel.include_parent,
    control: "Reopen",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Reopen issue" });
      await runPaletteRow(page, "Reopen issue");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    openedBy: "the palette's Reopen issue",
    seed: (name) => seedClosedUnderDone(`Palette reopen ${name}`),
    timeout: 150_000,
  },
  // The new page's status select is held while the question is checking, asking and writing: only a
  // closed issue disables it (`features/issue-page/IssuePropertiesRow.tsx`), since the browser
  // takes the focus off a control that turns disabled. So the pick leaves the focus on the select,
  // and the question gives it back there at every way out. The focus assertion fails for each way
  // out where the select disables itself under the pick: the question then opens from the page's
  // body, and the header's keeper lands the reader on Issue actions (`HEADER_FOCUS_FALLBACKS`,
  // `features/issue-page/IssueHeader.tsx`) rather than on the select.
  {
    choice: choiceLabel.include_children,
    control: "the new page's status select",
    open: async (page, opened) => {
      const control = page.getByTestId("issue-header").getByRole("combobox", {
        exact: true,
        name: PROPERTY_LABELS.status,
      });
      await control.focus();
      await control.selectOption("backlog");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Pick ${name}`)).parent,
    timeout: 150_000,
  },
  // Close issue stands in the new page's one group of actions, which closes under the press and
  // hands the focus to its own control, Issue actions, before the action runs
  // (`features/issue-page/IssueActionsMenu.tsx`): the pressed action is hidden with the closed
  // group, so Issue actions is the control the question opens from and gives the focus back to at
  // every way out. Where the question gives it back to nothing, the header's keeper lands the
  // reader on that same control (`HEADER_FOCUS_FALLBACKS`, `features/issue-page/IssueHeader.tsx`),
  // save after a press on the backdrop, which is the reader putting the focus on the page and no
  // loss the keeper owes them. The focus assertion fails for each way out where the question leaves
  // the focus on the page's body.
  {
    choice: choiceLabel.include_children,
    control: "the new page's Issue actions",
    open: async (page, opened) => ({
      control: await pressIssueAction(page, "close"),
      dialog: question(page, opened.key, "done"),
    }),
    openedBy: "the new page's Issue actions Close issue",
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Group ${name}`)).parent,
    timeout: 150_000,
  },
  // Reopen into Backlog, the closed issue's one way back, stands in the same group and is pressed
  // the same way, and the question a reopen asks - its parent is done, and would be left done over
  // an open child - gives the focus back to Issue actions at every way out. The focus assertion
  // fails for each way out where the question leaves the focus on the page's body.
  {
    choice: choiceLabel.include_parent,
    control: "the new page's Issue actions",
    open: async (page, opened) => ({
      control: await pressIssueAction(page, "reopen"),
      dialog: question(page, opened.key, "backlog"),
    }),
    openedBy: "the new page's Issue actions Reopen into Backlog",
    openPage: openNewIssuePage,
    seed: (name) => seedClosedUnderDone(`Back ${name}`),
    timeout: 150_000,
  },
  // The new page's palette Close issue row runs with the palette gone and the focus wherever the
  // palette gave it back, which is nowhere at all where the reader opened the palette from the page
  // itself. So the row hands the focus to the control that opens the Issue actions group, where
  // Close issue stands, before it asks (`openFromControl`, `moveControl`,
  // `features/issue-page/useIssuePalette.ts`); never to the action's own button, which takes a
  // press only while that group is open and which the question hides, since the question's own
  // focus closes the group behind it. The question gives the focus back to the group's control at
  // every way out. The focus assertion fails for each way out where the row asks with the focus
  // still on the body: the question records no opener then and leaves the reader on the page's
  // body. The header's keeper does not stand in for the hand-off, since it leaves a focus the
  // reader's own press put on the page (`pressedOntoPage`, `focus-keeper.ts`) and a press on the
  // backdrop is one.
  {
    choice: choiceLabel.include_children,
    control: "the new page's Issue actions",
    open: async (page, opened) => {
      await runPaletteRow(page, "Close issue");
      return { control: issueActions(page), dialog: question(page, opened.key, "done") };
    },
    openedBy: "the new page's palette Close issue",
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Bar ${name}`)).parent,
    timeout: 150_000,
  },
  // The new page's palette Reopen issue row, the same way: it hands the focus to the control that
  // opens the Issue actions group, where Reopen into Backlog stands, before it asks the question
  // its parent being done raises. The focus assertion fails for each way out where the row asks
  // with the focus on the page's body.
  {
    choice: choiceLabel.include_parent,
    control: "the new page's Issue actions",
    open: async (page, opened) => {
      await runPaletteRow(page, "Reopen issue");
      return { control: issueActions(page), dialog: question(page, opened.key, "backlog") };
    },
    openedBy: "the new page's palette Reopen issue",
    openPage: openNewIssuePage,
    seed: (name) => seedClosedUnderDone(`Band ${name}`),
    timeout: 150_000,
  },
  // A card pressed with the mouse takes the focus as the press goes down - it is the drag's own
  // activator and takes the focus like any other target (`IssueCard`, tabIndex -1) - so the drop is
  // made with the focus in the card, and the question the rule's refusal raises opens from there
  // and gives the focus back there at every way out. The card is drawn where it stood until a
  // chosen change lands, so there is a card to come back to. The focus assertion fails for each way
  // out where the question leaves the focus on the page's body: the board draws no keeper of its
  // own, so nothing else would put the reader back in the card they moved, and the board's keys
  // reach no card from the body. The row seeds the P0 lane's own card its drop aims at once, before
  // anything else (`before`).
  {
    before: async () => {
      // The P0 lane is drawn for the issue in it, which this row's drop aims at, and that issue
      // stays in it for every tree the row seeds after it.
      const anchor = await createIssue({ project: "CORE", title: "P0 anchor" });
      await patchIssue(anchor.key, { priority: 0, status: "todo" });
    },
    choice: choiceLabel.include_children,
    control: "the card",
    open: async (page, opened) => {
      const card = page.locator(`[data-board-card="${opened.key}"]`);
      await expect(card).toBeVisible();
      await mouseDrag(
        page,
        card,
        page
          .getByRole("region", { name: "P0 lane" })
          .getByRole("region", { exact: true, name: "Backlog" })
      );
      return {
        control: focusInCard(page, opened.key),
        dialog: question(page, opened.key, "backlog"),
      };
    },
    openedBy: "a board drop by pointer",
    openPage: (page) => openBoard(page, true),
    seed: (name) => seedBoardTree(`Drag ${name}`),
    timeout: 240_000,
  },
  // The board's own keyboard move - `Shift+H`, the previous status - is made from the focused card,
  // and the question opens from that card the same way. The focus assertion fails for each way out
  // where the question leaves the focus on the page's body, from which the next `Shift+H` would
  // move nothing.
  {
    choice: choiceLabel.include_children,
    control: "the card",
    open: (page, opened) => moveCardByKey(page, opened.key),
    openedBy: "a board move by key",
    openPage: (page) => openBoard(page, false),
    seed: (name) => seedBoardTree(`Keys ${name}`),
    timeout: 180_000,
  },
];

for (const row of FOCUS_ROWS) {
  // Each row seeds one issue the question is asked of - a tree of four issues, a pair, or a
  // closed issue under a done parent: its `seed` - for the two ways out that write nothing and
  // the first that leaves a change going, and one for each of the other two; every change chosen
  // is held at the route.
  // SLOW(>=2s): those seeded issues, each with a load of the page or the board, the question's
  // dry runs, and every held change's landing.
  test(focusRowTitle(row), async ({ browser }) => {
    test.setTimeout(row.timeout);
    await createProject({ key: "CORE", name: "Core" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1920, height: 900 });
      await row.before?.();
      // Keep as it is and Cancel close the question before any choice, so they leave the seeded
      // issue and the page as they were: they share one seeding and one load, the second of them
      // opens the question again on that issue, and so does the first way out that leaves a
      // change going, below.
      const kept = await row.seed("kept");
      await (row.openPage ?? openIssuePage)(page, kept);
      for (const way of WAYS_OUT.filter((each) => !leavesChangeOut(each))) {
        await focusAfterWayOut(page, row, way, kept);
      }
      // Escape, the backdrop and Close leave the chosen change going, and it writes the issue.
      // The first of them takes the issue and the page the two above left as they were, with its
      // change held at the route; each way out after that takes an issue of its own, that change
      // held, and a load of the page.
      for (const [taken, way] of WAYS_OUT.filter(leavesChangeOut).entries()) {
        const opened = taken === 0 ? kept : await row.seed(way);
        const change = await holdChosenChange(page, opened.key);
        if (taken > 0) await (row.openPage ?? openIssuePage)(page, opened);
        await focusAfterWayOut(page, row, way, opened);
        change.land();
        await change.release();
      }
    } finally {
      await context.close();
    }
  });
}

// Escape gives the focus back to the card the board's own key moved, while the chosen change is
// out. Once that change lands, the board reads its list again and draws the card in the column of
// its new status, which takes the card's old element away. The focus stays with the card there,
// as it does where the question stays open until the change lands and the place follows: a
// keyboard reader who pressed Shift+H is left on that card, not on the page's body, from which
// the next key would move nothing. Here the reader moves a parent's card from Todo by Shift+H,
// chooses Move them with it and presses Escape while that change is held at the route; the focus
// is back on the card; then the change lands. The focus assertion fails where the card drawn in
// Backlog does not take the focus the card in Todo held.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, the question's dry runs and the
// held change's landing.
test("parent-status-choice: a board move by key whose question closed while its chosen change was out keeps the focus in the card once the change lands and the board draws it in its new column", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await seedBoardTree("Keys landing");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent.key);
    await openBoard(page, false);
    const { control, dialog } = await moveCardByKey(page, parent.key);
    await leaveQuestion(page, dialog, "escape", choiceLabel.include_children);
    await expect(dialog).toHaveCount(0);
    await expect(control, "Escape did not give the focus back to the card").toBeFocused();
    change.land();
    await expect.poll(async () => (await getIssue(parent.key)).status).toBe("backlog");
    await expect(
      page
        .getByRole("region", { name: "Backlog", exact: true })
        .locator(`[data-board-card="${parent.key}"]`)
    ).toBeVisible();
    await expect(
      focusInCard(page, parent.key),
      "the focus fell onto the page's body as the board drew the card in its new column"
    ).toHaveCount(1);
  } finally {
    await context.close();
  }
});

// The same keyboard move, where the board's live socket reads the list again before the chosen
// change's answer reaches the page: Dispatch makes the change and tells the page's live socket,
// and the read that event starts draws the card in Backlog, which takes the card's old element
// and the focus with it, while the change's own answer is still on its way. Once that answer
// lands, the landing gives the focus to the card as it does where the answer comes first. Here the
// reader moves a parent's card from Todo by Shift+H, chooses Move them with it and presses Escape
// while the change is held at the route; then the route lets the change through to Dispatch and
// holds Dispatch's answer until the board has drawn the card in Backlog; then the answer reaches
// the page. The focus assertion fails where the landing tells the board to focus the card only
// once a later read draws the card at another status than the list held when the answer came
// (`tellOnceDrawn`, board-moves.ts): the live read drew it there first, and no later read moves it.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, the question's dry runs, the
// held change's landing and the live read that draws it.
test("parent-status-choice: a board move by key whose question closed while its chosen change was out keeps the focus in the card where the board's live read draws it in its new column before the change's answer lands", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await seedBoardTree("Keys live first");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const letThrough = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    await page.route(`**/api/v1/issues/${parent.key}/status-change`, async (route) => {
      const request = route.request();
      if (request.method() !== "POST" || (request.postDataJSON() as StatusChangeInput).dry_run) {
        return route.fallback();
      }
      await letThrough.promise;
      const response = await route.fetch();
      await answer.promise;
      await route.fulfill({ response });
    });
    await openBoard(page, false);
    const { control, dialog } = await moveCardByKey(page, parent.key);
    await leaveQuestion(page, dialog, "escape", choiceLabel.include_children);
    await expect(dialog).toHaveCount(0);
    await expect(control, "Escape did not give the focus back to the card").toBeFocused();

    // Dispatch makes the change, and the live read it starts draws the card in Backlog while the
    // change's answer waits at the route.
    letThrough.resolve();
    await expect.poll(async () => (await getIssue(parent.key)).status).toBe("backlog");
    await expect(
      page
        .getByRole("region", { name: "Backlog", exact: true })
        .locator(`[data-board-card="${parent.key}"]`),
      "the board's live read did not draw the card in Backlog before the change's answer"
    ).toBeVisible();

    // The answer reaches the page, and the landing gives the focus to the card.
    answer.resolve();
    await expect(
      focusInCard(page, parent.key),
      "the focus stayed on the page's body once the change's answer landed after the board's live read had drawn the card in its new column"
    ).toHaveCount(1);
  } finally {
    await context.close();
  }
});
