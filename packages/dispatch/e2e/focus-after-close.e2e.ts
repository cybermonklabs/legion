/**
 * @stack real rows read where focus goes as an editor closes, an Inbox write removes its control or
 * a press takes its own control away, including a held refusal that restores the last thread
 */
import { inboxThreadRow } from "@legion/contracts";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { setLiveSessions } from "./agents";
import {
  acceptSuggestion,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  deleteComment,
  listMyReplies,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
  userHeaders,
} from "./api";
import {
  defineRule,
  definingBlockLink,
  openSurface,
  seedProject,
  seedSurface,
  selectWords,
  TESTER,
} from "./ask-card";
import { itemsOf, nextFive, TILES, waitingOf } from "./dashboard-support";
import {
  barAction,
  composer,
  openMarginCard,
  openSpec,
  selectEditorText,
  threadCard,
} from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { setModelRules } from "./fake-model-helpers";
import { tabTo } from "./focus";
import { refuseChanges, updateBanner } from "./foot-floats";
import { nextFrames } from "./frames";
import { holdRequests } from "./held-press";
import { drawer } from "./inbox-drawer";
import {
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  openCardMore,
  paneScroller,
  readingView,
  selectRow,
} from "./inbox-pane";
import { INBOX, inboxAt, seedInbox as seedPaneInbox } from "./inbox-reading-pane";
import {
  asSession,
  replyRowId,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { seedReplyNesting, seedReviewList } from "./issue-layout-seed";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { expectOpeningLanded, nodeRow, nodeRows } from "./issue-page-g";
import { branchMoreRows, openPreset } from "./issue-page-i";
import { planChart } from "./issue-page-k";
import { withIssuePage } from "./issue-page-option";
import { seedTimedPlan } from "./issue-page-plan-chart";
import { backToList, loadThreads, openRow, recordEntry, threadRow } from "./issue-page-threads";
import { pendingWrites } from "./keyed-writes";
import { openInboxDrawer } from "./pick-writes";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";

test.use({ viewport: { height: 900, width: 1280 } });

async function expectHandoff(page: Page, target: Locator, label: string) {
  await expect
    .soft(target, `${label}: focus goes to the expected control`)
    .toBeFocused({ timeout: 1000 });
  expect
    .soft(
      await page.evaluate(() => document.activeElement?.tagName),
      `${label}: focus must not fall to BODY`
    )
    .not.toBe("BODY");
}

async function followAndGoBack(page: Page, link: Locator) {
  await link.press("Enter");
  await expect(link).toHaveCount(0);
  await expectHandoff(page, page.getByRole("main"), "the first time");
  await page.goBack();
}

const ROUTE = "role:legion-controller-core";

const EDITORS = {
  parent: {
    box: PROPERTY_LABELS.parent,
    oldBox: "Parent",
    oldOpener: "None, set parent issue",
    oldReturning: "None, set parent issue",
    oldSave: "Save parent",
    save: CONTROL_LABELS.save_parent,
  },
  route: {
    box: PROPERTY_LABELS.route,
    oldBox: "Message route",
    oldOpener: "Messages default to no route",
    oldReturning: `Messages default to ${ROUTE}`,
    oldSave: "Save route",
    save: CONTROL_LABELS.save_route,
  },
} as const;

type Editor = keyof typeof EDITORS;

const PAGES = [
  {
    editorOf: async (page: Page, key: string, editor: Editor) => {
      await page.goto(`/issues/${key}`);
      await openIssueDetails(page);
      const { oldBox, oldOpener, oldReturning, oldSave } = EDITORS[editor];
      return {
        box: page.getByRole("textbox", { exact: true, name: oldBox }),
        cancel: page.getByRole("button", { exact: true, name: "Cancel" }),
        opener: page.getByRole("button", { name: oldOpener }),
        returning: page.getByRole("button", { name: oldReturning }),
        row: page.locator("body"),
        save: page.getByRole("button", { exact: true, name: oldSave }),
      };
    },
    issuePages: 0,
    labelOf: (action: string, editor: Editor) => `${action} ${editor} editor`,
  },
  {
    editorOf: async (page: Page, key: string, editor: Editor) => {
      await withIssuePage(page.context(), "alice");
      await gotoIssue(page, `/issues/${key}`);
      await openDetails(page);
      const row = marginShell(page).locator(`[data-details-row="${editor}"]`);
      const opener = row.locator('[data-details-opener="control"]');
      return {
        box: row.getByRole("textbox", { exact: true, name: EDITORS[editor].box }),
        cancel: row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel }),
        opener,
        returning: opener,
        row,
        save: row.getByRole("button", { exact: true, name: EDITORS[editor].save }),
      };
    },
    issuePages: 1,
    labelOf: (action: string, editor: Editor) =>
      `${action} in the ${editor} editor of the new issue page`,
  },
] as const;

for (const { editorOf, issuePages, labelOf } of PAGES) {
  for (const editor of ["route", "parent"] as const) {
    for (const action of ["Save", "Cancel", "Escape"] as const) {
      const label = labelOf(action, editor);
      test(`${label} returns focus to its opener`, async ({ page }) => {
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Configure routing" });
        const parent =
          editor === "parent" && action === "Save"
            ? await createIssue({ project: "CORE", title: "Parent issue" })
            : undefined;
        const { box, cancel, opener, returning, row, save } = await editorOf(
          page,
          issue.key,
          editor
        );
        await expect(opener, `${label}: opener is visible`).toBeVisible();
        await expect(
          page.locator("[data-issue-page]"),
          `${label}: the other issue page is drawn`
        ).toHaveCount(issuePages);
        await opener.press("Enter");
        await expect(box, `${label}: opening the editor focuses the field`).toBeFocused();
        if (action === "Save") {
          await box.fill(parent?.key ?? ROUTE);
          const held = await holdRequests(
            page,
            "PATCH",
            new RegExp(`/api/v1/issues/${issue.key}$`)
          );
          try {
            await save.press("Enter");
            await expect.poll(held.count, { message: `${label}: Save sends one request` }).toBe(1);
            await expect(box, `${label}: the editor closes before the response`).toBeHidden();
            await expectHandoff(page, returning, label);
          } finally {
            await held.release();
          }
          if (parent !== undefined) {
            await expect(
              row.getByRole("link", { name: parent.key }),
              `${label}: saved parent link`
            ).toBeVisible();
          }
        } else {
          if (action === "Cancel") {
            await cancel.press("Enter");
          } else {
            await page.keyboard.press("Escape");
          }
          await expect(box, `${label}: the editor closes`).toBeHidden();
          await expectHandoff(page, opener, label);
        }
      });
    }
  }
}

const dismissPath = "/api/v1/me/inbox/dismiss";

async function seedDismissedRows(expected: number) {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  const entries = (rows ?? [])
    .map(inboxThreadRow)
    .flatMap((row) =>
      row.kind === "agent" ? [] : [[replyRowId(row.thread_id), { version: row.version }] as const]
    );
  expect(entries, "Move to Inbox: every seeded thread can be dismissed").toHaveLength(expected);
  const response = await fetch(new URL(dismissPath, baseUrl), {
    body: JSON.stringify({
      seen_replies: Object.fromEntries(entries),
      threads: entries.map(([id]) => id),
    }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
  });
  expect(response.ok, `Move to Inbox: seed dismissed threads (${response.status})`).toBe(true);
}

for (const action of ["Dismiss", "Move to Inbox"] as const) {
  for (const surface of ["list", "reading pane", "card head at the split width"] as const) {
    for (const position of ["next row", "previous row", "empty list"] as const) {
      const atSplit = surface === "card head at the split width";
      const where = atSplit ? `card head at ${SPLIT_WIDTH} px` : surface;
      const label = `${action} in the Inbox ${where} with ${position}`;
      test(`${label} hands off focus`, async ({ page }) => {
        if (atSplit) await page.setViewportSize({ height: 900, width: SPLIT_WIDTH });
        await setLiveSessions([THREAD_SESSION]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Replay budget" });
        const first = replyRowId(await seedCommentThread(issue.key, "How far back?", "One hour."));
        const second =
          position === "empty list"
            ? first
            : replyRowId(await seedCommentThread(issue.key, "Which mirror?", "The first mirror."));
        const count = position === "empty list" ? 1 : 2;
        const restore = action === "Move to Inbox";
        if (restore) await seedDismissedRows(count);
        await page.goto(restore ? "/?show=dismissed" : "/");
        const rows = inboxList(page).locator("[data-inbox-row]");
        await expect(rows, `${label}: seeded rows are present`).toHaveCount(count);
        const index = position === "previous row" ? 1 : 0;
        const rowAtIndex = rows.nth(index);
        const id = await settledState(`${label}: seeded thread at index ${index}`, [
          [first, rowAtIndex.and(inboxRow(page, first))],
          [second, rowAtIndex.and(inboxRow(page, second))],
        ]);
        const target =
          count === 1
            ? page.getByRole("region", { name: "Inbox list" })
            : inboxRow(page, id === first ? second : first);
        await selectRow(page, id);
        const column = surface === "list" ? inboxList(page) : inboxPane(page);
        const surfaceRoot = atSplit ? await headControls(page) : column;
        const button = surfaceRoot.locator(`[data-inbox-dismiss="${id}"]`);
        await expect(button, `${label}: row action is visible`).toHaveText(action);
        await page.mouse.move(0, 0);
        const held = await holdRequests(page, "POST", new RegExp(`${dismissPath}$`));
        try {
          await button.press("Enter");
          await expect
            .poll(held.count, { message: `${label}: first press sends one request` })
            .toBe(1);
          await expect(
            inboxRow(page, id),
            `${label}: the thread leaves before the response`
          ).toHaveCount(0);
          await expectHandoff(page, target, label);
        } finally {
          await held.release();
        }
      });
    }
  }
}

for (const action of ["Dismiss", "Move to Inbox"] as const) {
  for (const surface of ["e key on a focused thread row", "reading view"] as const) {
    const inReadingView = surface === "reading view";
    for (const position of ["next row", "previous row", "empty list"] as const) {
      const where = inReadingView
        ? `in the ${surface} at ${PHONE_LAYOUT_WIDTH} px`
        : `using the ${surface}`;
      const label = `${action} ${where} with ${position}`;
      test(`${label} hands off focus`, async ({ page }) => {
        if (inReadingView) await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
        await setLiveSessions([THREAD_SESSION]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Replay budget" });
        const count = position === "empty list" ? 1 : 2;
        const first = replyRowId(await seedCommentThread(issue.key, "How far back?", "One hour."));
        const second =
          count === 1
            ? first
            : replyRowId(await seedCommentThread(issue.key, "Which mirror?", "The first mirror."));
        const restore = action === "Move to Inbox";
        if (restore) await seedDismissedRows(count);
        await page.goto(restore ? "/?show=dismissed" : "/");
        const rows = inboxList(page).locator("[data-inbox-row]");
        await expect(rows, `${label}: seeded rows are present`).toHaveCount(count);
        const index = position === "previous row" ? 1 : 0;
        const rowAtIndex = rows.nth(index);
        const id = await settledState(`${label}: seeded thread at index ${index}`, [
          [first, rowAtIndex.and(inboxRow(page, first))],
          [second, rowAtIndex.and(inboxRow(page, second))],
        ]);
        const other = id === first ? second : first;
        const row = inboxRow(page, id);
        const view = readingView(page);
        await selectRow(page, id);
        if (!inReadingView) await row.focus();
        await page.mouse.move(0, 0);

        const held = await holdRequests(page, "POST", new RegExp(`${dismissPath}$`));
        try {
          if (inReadingView) {
            const button = (await headControls(page)).locator(`[data-inbox-dismiss="${id}"]`);
            await expect(button, `${label}: reading view action`).toHaveText(action);
            await button.press("Enter");
          } else {
            await expect(row, `${label}: row itself has focus before the press`).toBeFocused();
            await page.keyboard.press("e");
          }
          await expect
            .poll(held.count, { message: `${label}: first press sends one request` })
            .toBe(1);
          await expect(row, `${label}: the thread leaves before the response`).toHaveCount(0);
          if (inReadingView) {
            if (count === 1) {
              await expect(view, `${label}: reading view closes`).toHaveCount(0);
            } else {
              await expect(
                view,
                `${label}: reading view opens the surviving thread`
              ).toHaveAttribute("data-inbox-reading-row", other);
            }
          }
          const fallback = page.getByRole("region", {
            exact: true,
            name: "Inbox list",
          });
          const successor = inReadingView
            ? view.locator(`[data-inbox-dismiss="${other}"]`)
            : inboxRow(page, other);
          const target = count === 1 ? fallback : successor;
          await expectHandoff(page, target, label);
        } finally {
          await held.release();
        }
      });
    }
  }
}

for (const reader of ["stays on the Inbox list", "leaves for New message"] as const) {
  const label = `a refused last-thread e-key dismiss when the reader ${reader}`;
  test(`${label} preserves focus after restoration`, async ({ page }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Replay budget" });
    const id = replyRowId(await seedCommentThread(issue.key, "How far back?", "One hour."));
    const path = new RegExp(`${dismissPath}$`);
    const gate = Promise.withResolvers<void>();
    let sent = 0;
    const refuse = async (route: Route) => {
      if (route.request().method() !== "POST") {
        await route.fallback();
        return;
      }
      sent += 1;
      await gate.promise;
      await route.fulfill({ json: { error: "not found" }, status: 404 });
    };
    await page.route(path, refuse);
    try {
      await page.goto("/");
      const rows = inboxList(page).locator("[data-inbox-row]");
      const row = inboxRow(page, id);
      const fallback = inboxList(page).and(
        page.getByRole("region", { exact: true, name: "Inbox list" })
      );
      const newMessage = page.getByRole("button", { exact: true, name: "New message" });
      await expect(rows, `${label}: the seeded thread is the only row`).toHaveCount(1);
      await expect(row, `${label}: the seeded thread is present`).toHaveCount(1);
      await selectRow(page, id);
      await row.focus();
      await expect(row, `${label}: the row itself has focus before e`).toBeFocused();
      await page.mouse.move(0, 0);
      await page.keyboard.press("e");
      await expect
        .poll(() => sent, { message: `${label}: e sends one dismiss`, timeout: 1000 })
        .toBe(1);
      await expect(row, `${label}: the thread leaves while the dismiss is pending`).toHaveCount(0, {
        timeout: 1000,
      });
      await expect(rows, `${label}: the pending dismiss empties the list`).toHaveCount(0, {
        timeout: 1000,
      });
      await expectHandoff(page, fallback, `${label} while pending`);
      if (reader === "leaves for New message") {
        await tabTo(page, newMessage, "New message", 12, "Shift+Tab");
        await expect(newMessage, `${label}: the reader left before the refusal`).toBeFocused({
          timeout: 1000,
        });
      }
      const answered = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" && new URL(response.url()).pathname === dismissPath
      );
      gate.resolve();
      const response = await answered;
      expect(response.status(), `${label}: the dismiss is refused over HTTP`).toBe(404);
      expect(await response.json(), `${label}: the refusal body reaches the browser`).toEqual({
        error: "not found",
      });
      await expect(row, `${label}: the same thread is restored`).toHaveCount(1);
      await expect(rows, `${label}: restoration leaves exactly the seeded thread`).toHaveCount(1);
      await expect(
        page.getByRole("alert").filter({ hasText: "not found" }),
        `${label}: the refusal is shown`
      ).toBeVisible();
      const target = reader === "stays on the Inbox list" ? fallback : newMessage;
      await expect(target, `${label}: the current focus target is connected`).toBeAttached();
      await expectHandoff(page, target, `${label} after restoration`);
      expect(sent, `${label}: restoration sends no second dismiss`).toBe(1);
    } finally {
      gate.resolve();
      await page.unroute(path, refuse);
    }
  });
}

for (const action of ["Dismiss", "Move to Inbox"] as const) {
  for (const width of [SPLIT_WIDTH, PHONE_LAYOUT_WIDTH] as const) {
    const inReadingPane = width === SPLIT_WIDTH;
    const surface = inReadingPane ? "reading pane" : "reading view";
    for (const position of ["next row", "previous row", "empty list"] as const) {
      const label = `${action} using the e key in the ${surface} at ${width} px with ${position}`;
      test(`${label} hands off focus`, async ({ page }) => {
        await page.setViewportSize({ height: 900, width });
        await setLiveSessions([THREAD_SESSION]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Replay budget" });
        const count = position === "empty list" ? 1 : 2;
        const firstSubject = "How far back?";
        const secondSubject = "Which mirror?";
        const firstThread = await seedCommentThread(issue.key, firstSubject, "One hour.");
        const first = replyRowId(firstThread);
        const secondThread =
          count === 1
            ? firstThread
            : await seedCommentThread(issue.key, secondSubject, "The first mirror.");
        const second = replyRowId(secondThread);
        const restore = action === "Move to Inbox";
        if (restore) await seedDismissedRows(count);
        await page.goto(restore ? "/?show=dismissed" : "/");
        const rows = inboxList(page).locator("[data-inbox-row]");
        await expect(rows, `${label}: seeded rows are present`).toHaveCount(count);
        const index = position === "previous row" ? 1 : 0;
        const rowAtIndex = rows.nth(index);
        const id = await settledState(`${label}: seeded thread at index ${index}`, [
          [first, rowAtIndex.and(inboxRow(page, first))],
          [second, rowAtIndex.and(inboxRow(page, second))],
        ]);
        const other = id === first ? second : first;
        const row = inboxRow(page, id);
        const scroller = paneScroller(page);
        const expectPaneThread = async (rowId: string, message: string) => {
          const thread = rowId === first ? firstThread : secondThread;
          await expect(
            inboxPane(page).locator(`article[data-inbox-thread-card="${thread}"]`),
            `${message}: the card is the thread's`
          ).toBeVisible();
          await expect(
            scroller.locator(`[data-inbox-thread-turn="${thread}"]`),
            `${message}: the root turn reads the subject`
          ).toContainText(rowId === first ? firstSubject : secondSubject);
        };
        const view = readingView(page);

        if (inReadingPane && index === 1) {
          await expect(rows.first(), `${label}: the pane starts on the first row`).toHaveAttribute(
            "data-inbox-selected",
            "true"
          );
          await page.keyboard.press("j");
        }
        await row.focus();
        await expect(row, `${label}: the thread row has focus before Enter`).toBeFocused();
        await page.keyboard.press("Enter");
        if (inReadingPane) {
          await expectPaneThread(id, `${label}: the pane shows the thread`);
          await page.keyboard.press("l");
        } else {
          await expect(view, `${label}: the view opens the thread`).toHaveAttribute(
            "data-inbox-reading-row",
            id
          );
        }
        await expect(scroller, `${label}: ${surface} holds focus before e`).toBeFocused();
        if (inReadingPane) await page.mouse.move(0, 0);

        const held = await holdRequests(page, "POST", new RegExp(`${dismissPath}$`));
        try {
          await page.keyboard.press("e");
          await expect
            .poll(held.count, { message: `${label}: first press sends one request` })
            .toBe(1);
          await expect(row, `${label}: the thread leaves before the response`).toHaveCount(0);
          if (count === 1) {
            const fallback = page.getByRole("region", {
              exact: true,
              name: "Inbox list",
            });
            await expectHandoff(page, fallback, label);
          } else {
            if (inReadingPane) {
              await expectPaneThread(other, `${label}: the pane shows the surviving thread`);
            } else {
              await expect(view, `${label}: the view opens the surviving thread`).toHaveAttribute(
                "data-inbox-reading-row",
                other
              );
            }
            await expectHandoff(page, scroller, label);
          }
        } finally {
          await held.release();
        }
      });
    }
  }
}

interface TakenAway {
  readonly act: () => Promise<void>;
  readonly control: Locator;
  readonly target: Locator;
}

const focusedIn = (scope: Locator) => scope.locator(":focus");

const drawerRow = (page: Page, id: string) => drawer(page).locator(`[data-inbox-row="${id}"]`);

async function draftInTheDrawer(page: Page, open: () => Promise<void>): Promise<TakenAway> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const root = await seedCommentThread(issue.key, "How far back?", "One hour.");
  await open();
  await openInboxDrawer(page);
  const row = drawerRow(page, replyRowId(root));
  await row.getByRole("textbox", { name: "Reply" }).fill("Call it umber.");
  await deleteComment(root);
  const control = drawer(page).getByRole("button", { exact: true, name: "Discard my draft" });
  return { act: () => control.press("Enter"), control, target: focusedIn(drawer(page)) };
}

async function quoteCard(page: Page, spec = "The quick brown fox") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Words of a card" });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "On brown",
  });
  await createComment(issue.key, { body: "Brown stays.", reply_to: root.id }, { login: "bob" });
  await openSpec(page, issue.key, "The quick brown fox");
  return { card: await openMarginCard(page, root.id), issue, root };
}

async function openDashboard(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/dashboard`);
  const waiting = waitingOf(page.locator("main"));
  await expect(waiting).toBeVisible();
  return waiting;
}

async function askComposer(page: Page): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The quick brown fox",
    title: "Choose a direction",
  });
  await openSpec(page, issue.key, "The quick brown fox");
  await selectEditorText(page, "brown");
  await barAction(page, "Ask");
  const form = composer(page);
  await form.getByLabel("Option 1 label").fill("Ship");
  await form.getByRole("button", { name: "Add option" }).click();
  await form.getByLabel("Option 2 label").fill("Hold");
  return form;
}

async function narrowThreads(page: Page, width: number): Promise<{ id: string; key: string }> {
  await page.setViewportSize({ height: 900, width });
  await withIssuePage(page.context(), "alice");
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Threads of one issue" });
  await createComment(issue.key, { body: "The first thread." });
  const { id } = await createComment(issue.key, { body: "The second thread." });
  await createComment(issue.key, { body: "The third thread." });
  await loadThreads(page, issue.key);
  await expect(threadRow(page, id)).toBeVisible();
  return { id, key: issue.key };
}

const TAKEN_AWAY: Record<string, (page: Page) => Promise<TakenAway>> = {
  "Cancel of a change in the issue page's decisions": async (page) => {
    await withIssuePage(page.context(), "alice");
    const seeded = await seedReviewList();
    await openPreset(page, seeded.key, "decisions");
    const row = nodeRow(page, blockNodeId(seeded.specSlug, seeded.tiedNewer)).first();
    const change = row.locator('button[data-row-action="change"]');
    await change.press("Enter");
    await expect(row.getByLabel(CONTROL_LABELS.your_change)).toBeFocused();
    const control = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
    return { act: () => control.press("Enter"), control, target: change };
  },
  "Cancel of a change in a decision's card": async (page) => {
    const seeded = await seedReviewList();
    const waiting = await openDashboard(page, seeded.key);
    const item = itemsOf(waiting).filter({ hasText: "Tie the second statement" });
    const change = item.getByRole("button", { exact: true, name: "Change" });
    await change.press("Enter");
    const control = item.getByRole("button", { exact: true, name: "Cancel" });
    return { act: () => control.press("Enter"), control, target: change };
  },
  "Show the next five of the dashboard": async (page) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Six questions" });
    for (const question of ["One?", "Two?", "Three?", "Four?", "Five?", "Six?"])
      await createAsk(issue.key, { question }, asSession());
    const waiting = await openDashboard(page, issue.key);
    await expect(itemsOf(waiting)).toHaveCount(5);
    const control = nextFive(waiting);
    return {
      act: () => control.press("Enter"),
      control,
      target: focusedIn(itemsOf(waiting).nth(5)),
    };
  },
  "Show the next 20 of a dashboard tile": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Many children" });
    for (let child = 0; child < 21; child += 1) {
      const { key } = await createIssue({
        parent: issue.key,
        project: "CORE",
        title: `Child ${child}`,
      });
      await patchIssue(key, { status: "done" });
    }
    await openDashboard(page, issue.key);
    await page.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).click();
    const links = page.getByRole("list", { exact: true, name: TILES.children }).getByRole("link");
    await expect(links).toHaveCount(20);
    const control = page.getByRole("button", { name: /^Show the next 20/ });
    return { act: () => control.press("Enter"), control, target: links.nth(20) };
  },
  "Show more of an Inbox group": async (page) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Many threads" });
    await seedBulkReplyThreads({ count: 51, issueKey: issue.key, prefix: "Bulk" });
    await page.goto("/");
    const rows = inboxList(page).locator("[data-inbox-row]");
    await expect(rows).toHaveCount(50);
    const control = inboxList(page).locator("[data-inbox-show-more]");
    return { act: () => control.press("Enter"), control, target: rows.nth(50) };
  },
  "Show more of an Inbox group, in the drawer over the threads of the old issue page": async (
    page
  ) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const many = await createIssue({ project: "CORE", title: "Many threads" });
    await seedBulkReplyThreads({ count: 50, issueKey: many.key, prefix: "Bulk" });
    const last = await createIssue({ project: "CORE", title: "The oldest thread" });
    await seedBulkReplyThreads({ count: 1, issueKey: last.key, olderThan: 500, prefix: "Last" });
    await page.goto(`/issues/${last.key}/threads?threads=1`);
    const behind = page.getByRole("main").locator("[data-inbox-row]");
    await expect(behind).toHaveCount(1);
    const id = (await behind.getAttribute("data-inbox-row")) ?? "";
    await openInboxDrawer(page);
    const control = drawer(page).locator("[data-inbox-show-more]");
    await expect(drawerRow(page, id)).toHaveCount(0);
    return { act: () => control.press("Enter"), control, target: drawerRow(page, id) };
  },
  "Show more of the old issue page's threads, with no thread left to read": async (page) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Many threads" });
    await seedBulkReplyThreads({ count: 15, issueKey: issue.key, prefix: "Bulk" });
    for (let ask = 1; ask <= 8; ask += 1) {
      await createAsk(issue.key, { question: `Question ${ask}?` }, asSession());
    }
    await page.goto(`/issues/${issue.key}/threads?threads=1`);
    const rows = page.getByRole("main").locator("[data-inbox-row]");
    await expect(rows).toHaveCount(20);
    const control = page.getByRole("button", { exact: true, name: "Show more (3 left)" });
    return { act: () => control.press("Enter"), control, target: rows.nth(20) };
  },
  "Enter on a thread's row below 1024 px": async (page) => {
    const { id } = await narrowThreads(page, 1000);
    const control = threadRow(page, id).getByRole("link");
    return {
      act: () => control.press("Enter"),
      control,
      target: backToList(page),
    };
  },
  "Back to the list below 1024 px": async (page) => {
    const { id, key } = await narrowThreads(page, 1000);
    await openRow(page, key, id);
    const control = backToList(page);
    return {
      act: () => control.press("Enter"),
      control,
      target: threadRow(page, id).getByRole("link"),
    };
  },
  "Escape on a button of an open thread": async (page) => {
    const { id, key } = await narrowThreads(page, 1280);
    await openRow(page, key, id);
    const control = recordEntry(page, id).getByRole("button", { exact: true, name: "Edit" });
    return {
      act: () => control.press("Escape"),
      control,
      target: threadRow(page, id).getByRole("link"),
    };
  },
  "Hide sidebar": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await page.goto("/projects/CORE/issues");
    const control = page.getByRole("button", { name: "Hide sidebar" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("button", { name: "Show sidebar" }),
    };
  },
  "Show sidebar": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await page.goto("/projects/CORE/issues");
    await page.getByRole("button", { name: "Hide sidebar" }).click();
    const control = page.getByRole("button", { name: "Show sidebar" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("button", { name: "Hide sidebar" }),
    };
  },
  "Shift+S on a link of the sidebar": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await page.goto("/projects/CORE/issues");
    const control = page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Agents/ });
    return {
      act: () => control.press("Shift+S"),
      control,
      target: page.getByRole("button", { name: "Show sidebar" }),
    };
  },
  "Hide margin": async (page) => {
    await quoteCard(page);
    const control = page.getByRole("button", { exact: true, name: "Hide margin" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("button", { exact: true, name: "Show margin" }),
    };
  },
  "Show margin": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "Bare",
    });
    await openSpec(page, issue.key, "The quick brown fox");
    await page.getByRole("button", { exact: true, name: "Hide margin" }).click();
    const control = page.getByRole("button", { exact: true, name: "Show margin" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("button", { exact: true, name: "Hide margin" }),
    };
  },
  "Shift+M on a button of the margin": async (page) => {
    const { card } = await quoteCard(page);
    const control = card.getByRole("button", { exact: true, name: "Edit" });
    return {
      act: () => control.press("Shift+M"),
      control,
      target: page.getByRole("button", { exact: true, name: "Show margin" }),
    };
  },
  "Discard my draft of a reply to a deleted comment": async (page) => {
    const { card, root } = await quoteCard(page);
    await card.getByRole("textbox", { name: "Reply" }).fill("Call it umber.");
    await deleteComment(root.id);
    const control = card.getByRole("button", { exact: true, name: "Discard my draft" });
    return { act: () => control.press("Enter"), control, target: focusedIn(card) };
  },
  "Discard my draft of a reply to a deleted comment, in the Inbox": async (page) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Replay budget" });
    const root = await seedCommentThread(issue.key, "How far back?", "One hour.");
    await page.goto("/");
    await selectRow(page, replyRowId(root));
    await inboxPane(page).getByRole("textbox", { name: "Reply" }).fill("Call it umber.");
    await deleteComment(root);
    const control = inboxPane(page).getByRole("button", { exact: true, name: "Discard my draft" });
    return { act: () => control.press("Enter"), control, target: paneScroller(page) };
  },
  "Discard my draft of a reply to a deleted comment, in the Inbox drawer": (page) =>
    draftInTheDrawer(page, async () => {
      await page.goto("/settings");
    }),
  "Discard my draft of a reply to a deleted comment, in the drawer over an open thread of the old issue page":
    (page) =>
      draftInTheDrawer(page, async () => {
        const issue = await createIssue({ project: "CORE", title: "Another thread" });
        const root = await seedCommentThread(issue.key, "Which mirror?", "The first mirror.");
        await page.goto(`/issues/${issue.key}/threads?threads=1`);
        const behind = page.getByRole("main");
        await behind.locator(`[data-inbox-row="${replyRowId(root)}"]`).click();
        await expect(
          behind.getByTestId("inbox-pane-scroller"),
          "the page draws a scroller of the same name"
        ).toBeVisible();
      }),
  "Escape in Decline to answer, opened by its key in the Inbox": async (page) => {
    await openInboxAsk(page, "plainAskId");
    await page.keyboard.press("n");
    const control = page
      .getByRole("dialog", { name: "Decline to answer" })
      .getByRole("button", { exact: true, name: "Cancel" });
    return { act: () => control.press("Escape"), control, target: page.getByRole("main") };
  },
  "Discard my edit of a deleted comment": async (page) => {
    const { card, root } = await quoteCard(page);
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    await card.getByLabel("Edit comment").fill("On umber");
    await deleteComment(root.id);
    const control = card.getByRole("button", { exact: true, name: "Discard my edit" });
    return { act: () => control.press("Enter"), control, target: focusedIn(card) };
  },
  "Use my draft of other words": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "A draft for other words",
    });
    await openSpec(page, issue.key, "The quick brown fox");
    await selectEditorText(page, "brown");
    await barAction(page, "Comment");
    await composer(page).getByLabel("Comment").fill("Half a thought");
    await selectEditorText(page, "quick");
    await barAction(page, "Comment");
    const control = composer(page).getByRole("button", { name: "Use my draft" });
    return {
      act: () => control.press("Enter"),
      control,
      target: composer(page).getByLabel("Comment"),
    };
  },
  "Remove of an ask's last option": async (page) => {
    const form = await askComposer(page);
    const control = form.getByRole("button", { name: "Remove option 2" });
    return {
      act: () => control.press("Enter"),
      control,
      target: form.getByRole("button", { name: "Remove option 1" }),
    };
  },
  "Remove of an ask's only option": async (page) => {
    const form = await askComposer(page);
    await form.getByRole("button", { name: "Remove option 2" }).click();
    const control = form.getByRole("button", { name: "Remove option 1" });
    return {
      act: () => control.press("Enter"),
      control,
      target: form.getByRole("button", { name: "Add option" }),
    };
  },
  "Opening an accepted suggestion": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "An accepted suggestion",
    });
    const { id } = await createComment(issue.key, {
      anchor: { artifact: "spec", quote: "fox" },
      body: "Suggested replacement.",
      suggestion: { replace_with: "cat" },
    });
    await acceptSuggestion(id, { login: "bob" });
    await page.goto(`/issues/${issue.key}/conversation`);
    const outer = page
      .locator(`[data-turn="comment:${id}"]`)
      .getByRole("button", { name: "Expand thread" });
    if ((await outer.count()) > 0) await outer.click();
    const card = threadCard(page, id);
    const control = card.getByRole("button", { expanded: false });
    return { act: () => control.press("Enter"), control, target: focusedIn(card) };
  },
  "Dismiss of the update notice": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await page.route("**/api/v1/dashboard/builds", (route) =>
      route.fulfill({
        json: { live: ["/assets/index-next.js"], serving: "/assets/index-next.js" },
      })
    );
    await page.goto("/projects/CORE/issues");
    await expect(page.getByTestId("main-content")).toBeVisible();
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    const control = updateBanner(page).getByRole("button", { name: "Dismiss update notice" });
    return { act: () => control.press("Enter"), control, target: page.getByRole("main") };
  },
  "Clear filter of the architecture page": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: { "docs.md": "---\ntitle: Docs\n---\nThe handbook.\n" },
        installation_id: 101,
      },
    });
    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
    expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
    await page.goto("/projects/CORE/architecture?view=no-work");
    const control = page.getByRole("button", { exact: true, name: "Clear filter" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("navigation", { name: "Component level" }),
    };
  },
  "Edit of one's own reply in the margin": async (page) => {
    const { card, issue, root } = await quoteCard(page);
    await createComment(issue.key, { body: "On the brown again.", reply_to: root.id });
    const own = card.getByRole("listitem").filter({ hasText: "On the brown again." });
    const control = own.getByRole("button", { exact: true, name: "Edit" });
    return { act: () => control.press("Enter"), control, target: card.getByLabel("Edit comment") };
  },
  "Discard of a draft in the Conversation": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "A draft to drop" });
    await page.goto(`/issues/${issue.key}/conversation`);
    const box = page
      .getByRole("form", { name: /composer/ })
      .getByRole("textbox")
      .first();
    await box.fill("Half a thought");
    await box.press("Escape");
    const control = page
      .getByRole("alert")
      .filter({ hasText: "Discard draft?" })
      .getByRole("button", { exact: true, name: "Discard" });
    return { act: () => control.press("Enter"), control, target: box };
  },
  "Edit of a comment in Threads": async (page) => {
    const { id, key } = await narrowThreads(page, 1280);
    await openRow(page, key, id);
    const control = recordEntry(page, id).getByRole("button", { exact: true, name: "Edit" });
    return {
      act: () => control.press("Enter"),
      control,
      target: focusedIn(recordEntry(page, id)),
    };
  },
  "N more rows below in the tree": async (page) => {
    await withIssuePage(page.context(), "alice");
    const seeded = await seedReplyNesting();
    await page.goto(`/issues/${seeded.key}/conversation`);
    const folds = nodeRows(page).getByRole("button", { exact: true, name: CONTROL_LABELS.unfold });
    await expect(nodeRow(page, seeded.head)).toHaveCount(1);
    await expectOpeningLanded(page);
    for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1)
      await folds.first().click();
    const control = branchMoreRows(page).getByRole("button");
    return {
      act: () => control.press("Enter"),
      control,
      target: nodeRow(page, seeded.third),
    };
  },
  "Escape in the old header's title box": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "A title" });
    await page.goto(`/issues/${issue.key}`);
    const edit = page.getByRole("button", { exact: true, name: "Edit title" });
    await edit.press("Enter");
    const control = page.getByRole("textbox", { exact: true, name: "Issue title" });
    return { act: () => control.press("Escape"), control, target: edit };
  },
  "Escape on a link of a definition": async (page) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    await setLiveSessions([TESTER]);
    const { link } = await definingBlockLink(seeded);
    await setModelRules([defineRule("flip audit", "The check of each ledger row.", [link])]);
    const hand = await openSurface(page, "reading pane", seeded);
    await hand.grab();
    await selectWords(hand.question, "flip audit");
    await page.keyboard.press("d");
    const control = page.locator("[data-define-popover]").getByRole("link");
    return {
      act: () => control.press("Escape"),
      control,
      target: inboxList(page).locator("[data-inbox-row]").first(),
    };
  },
  "A component's link of the architecture page": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: {
          "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
          "web.md": "---\ntitle: Web\nparent: platform\n---\nThe page.\n",
        },
        installation_id: 101,
      },
    });
    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
    expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
    await page.goto("/projects/CORE/architecture");
    const control = page.getByRole("link", { name: "Open the components inside Platform" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("main"),
    };
  },
  "A document's link in a project, opened a second time": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await createProjectDocument("CORE", { content: "# Notes\n\nWords.\n", name: "notes.md" });
    await page.goto("/projects/CORE/documents");
    const control = page.locator("main").getByRole("link", { name: "notes.md" });
    await followAndGoBack(page, control);
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("main"),
    };
  },
  "Back to the project's documents, pressed a second time on a document's page": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    await page.goto("/projects/CORE/documents/nothing-here");
    const control = page.getByRole("link", { name: "Back to CORE documents" });
    await followAndGoBack(page, control);
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("main"),
    };
  },
  "View artifacts of an issue": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "No such file" });
    await page.goto(`/issues/${issue.key}/artifacts/nothing-here`);
    const control = page.getByRole("link", { name: "View artifacts" });
    return {
      act: () => control.press("Enter"),
      control,
      target: page.getByRole("main"),
    };
  },
};

for (const [label, arrange] of Object.entries(TAKEN_AWAY)) {
  test(`${label} leaves the focus on a control that stays`, async ({ page }) => {
    const { act, control, target } = await arrange(page);
    await expect(control, `${label}: the control is drawn`).toBeVisible();
    await control.focus();
    await act();
    await expect(control, `${label}: the control leaves the page`).toHaveCount(0);
    await expectHandoff(page, target, label);
  });
}

for (const [name, first] of [
  ["Next item", 0],
  ["Previous item", 1],
] as const) {
  test(`${name} of the phone's reading view keeps the focus at the end of the list`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width: 390 });
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Replay budget" });
    const ids = [
      replyRowId(await seedCommentThread(issue.key, "How far back?", "One hour.")),
      replyRowId(await seedCommentThread(issue.key, "Which mirror?", "The first mirror.")),
    ];
    await page.goto("/");
    const rows = inboxList(page).locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    const order = await rows.evaluateAll((all) =>
      all.map((row) => row.getAttribute("data-inbox-row") ?? "")
    );
    expect([...order].sort()).toEqual([...ids].sort());
    await selectRow(page, order[first] ?? "");
    const control = readingView(page)
      .locator("[data-inbox-reading-bar]")
      .getByRole("button", { exact: true, name });
    await control.press("Enter");
    await expect(readingView(page)).toHaveAttribute(
      "data-inbox-reading-row",
      order[1 - first] ?? ""
    );
    await nextFrames(page);
    await expectHandoff(page, control, name);
    await page.keyboard.press("Tab");
    await expect(page.locator(":focus"), `${name}: Tab reaches a control`).toHaveCount(1);
    await expect(control, `${name}: Tab leaves it`).not.toBeFocused();
    await page.keyboard.press("Shift+Tab");
    await expect(page.locator(":focus"), `${name}: Shift+Tab reaches a control`).toHaveCount(1);
    await expect(control, `${name}: Shift+Tab passes by it`).not.toBeFocused();
  });
}

for (const { ask, label, lands, shows, to } of [
  {
    ask: "decisionAskId",
    label: "Skip to the answer",
    lands: "the answer's first option",
    shows: "[data-ask-option]",
    to: (page: Page) => readingView(page).locator("[data-ask-option]"),
  },
  {
    ask: "approvalAskId",
    label: "Next change",
    lands: "the menu's button",
    shows: ".dispatch-change-block",
    to: (page: Page) => readingView(page).locator("[data-ask-card-head] [data-ask-more]"),
  },
] as const) {
  test(`${label} in the More menu of the phone's card brings its place into view and gives the focus to ${lands}`, async ({
    page,
  }) => {
    const seed = await seedPaneInbox();
    await page.setViewportSize({ height: 800, width: 390 });
    await page.goto(INBOX);
    await selectRow(page, seed[ask]);
    const menu = await openCardMore(await headControls(page));
    const control = menu.getByRole("menuitem", { exact: true, name: label });
    await expect(control).toBeVisible();
    const place = readingView(page).locator(shows).first();
    await expect(place, `${label}: its place is drawn`).toBeAttached();
    const above = () => place.evaluate((element) => element.getBoundingClientRect().top);
    const before = await above();
    await control.focus();
    await control.press("Enter");
    await expect(menu, `${label}: the menu shuts`).toBeHidden();
    await expect(place, `${label}: its place is in view`).toBeInViewport();
    if (label === "Next change") {
      await expect.poll(above, { message: `${label}: the pane moves` }).not.toBe(before);
    }
    await expectHandoff(page, to(page).first(), label);
  });
}

test("Hide sidebar held down by its key hides the sidebar once and keeps the focus on Show sidebar", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await page.goto("/projects/CORE/issues");
  const show = page.getByRole("button", { name: "Show sidebar" });
  await page.getByRole("button", { name: "Hide sidebar" }).focus();
  await page.keyboard.down("Enter");
  await expectHandoff(page, show, "the first press");
  for (let repeat = 0; repeat < 3; repeat += 1) await page.keyboard.down("Enter");
  await expectHandoff(page, show, "the repeats of the held key");
  await page.keyboard.up("Enter");
  await expectHandoff(page, show, "the end of the held key");
});

test("Discard pressed with the pointer on the sign-in page leaves the focus on the list, on no other Discard", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({ project: "CORE", title: "Parser rollout" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const moves = await Promise.all(
    ["First move", "Second move"].map((title) =>
      createIssue({ parent: epic.key, project: "CORE", title })
    )
  );
  for (const { key } of moves) await refuseChanges(page, key);
  await page.goto("/projects/CORE/issues");
  for (const { key } of moves)
    await page.getByRole("checkbox", { exact: true, name: `Select ${key}` }).check();
  await page.getByRole("toolbar").getByRole("button", { name: "Take out of epic" }).click();
  for (const { key } of moves) await expect(pendingWrites(page)).toContainText(key);
  await page.context().clearCookies();
  await (await page.context().newPage()).goto("/");
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
  const kept = page.getByRole("region", { name: "Kept changes" });
  const discards = kept.getByRole("button", { exact: true, name: "Discard" });
  await expect(discards).toHaveCount(2);
  await discards.first().click();
  await expect(discards).toHaveCount(1);
  await expectHandoff(page, kept, "Discard by pointer");
});

async function closeTheShortcuts(page: Page) {
  const shortcuts = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  for (const round of ["first", "second"]) {
    await page.keyboard.press("?");
    await expect(shortcuts).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(shortcuts).toBeHidden();
    await expectHandoff(page, page.getByRole("main"), `the ${round} Escape in the shortcuts`);
  }
}

async function leaveTheFocusOnTheBody(page: Page): Promise<void> {
  const at = await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    return document.activeElement?.tagName;
  });
  expect(at, "the focus before the shortcuts open").toBe("BODY");
}

async function openDecisions(page: Page): Promise<Locator> {
  await withIssuePage(page.context(), "alice");
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two decisions" });
  for (const question of ["Which mirror moves first?", "Which ledger moves last?"])
    await createAsk(issue.key, { question, urgency: "med" });
  await page.goto(`/issues/${issue.key}/decisions`);
  const first = nodeRows(page).first();
  await expect(first, "the opened view places the focus").toBeFocused();
  await leaveTheFocusOnTheBody(page);
  return first;
}

async function openInboxAsk(page: Page, ask: "approvalAskId" | "plainAskId"): Promise<void> {
  const seed = await seedPaneInbox();
  await page.goto(inboxAt(seed[ask]));
  await expect(inboxRow(page, seed[ask])).toBeVisible();
  await leaveTheFocusOnTheBody(page);
}

async function drawPanesLate(page: Page): Promise<void> {
  await page.addInitScript((delay) => {
    const { scheduler } = window as Window & {
      scheduler?: { postTask(task: () => void, options: object): Promise<void> };
    };
    if (scheduler === undefined) throw new Error("The browser has no scheduler");
    const post = scheduler.postTask.bind(scheduler);
    scheduler.postTask = (task, options) => post(task, { ...options, delay });
  }, 1500);
}

async function openTwoAsks(page: Page): Promise<Locator> {
  await drawPanesLate(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two questions" });
  for (const question of ["Which mirror moves first?", "Which ledger moves last?"])
    await createAsk(issue.key, { question, urgency: "med" });
  await page.goto(INBOX);
  const rows = inboxList(page).locator("[data-inbox-row]");
  await expect(rows).toHaveCount(2);
  const [first = "", next = ""] = await rows.evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-inbox-row") ?? "")
  );
  await page.goto(inboxAt(first));
  const cardOf = (ask: string) => inboxPane(page).getByTestId(`ask-${ask}`);
  await expect(cardOf(first).locator("[data-ask-answer]")).toBeVisible();
  await leaveTheFocusOnTheBody(page);
  return cardOf(next);
}

const PAGE_KEYS: Record<
  string,
  {
    readonly keys: readonly (string | ((page: Page) => Promise<void>))[];
    readonly open: (page: Page) => Promise<() => Promise<void>>;
  }
> = {
  "Enter in the Inbox": {
    keys: ["Enter"],
    open: async (page) => {
      await openInboxAsk(page, "plainAskId");
      const answer = inboxPane(page).locator("[data-ask-answer]");
      await expect(answer).toBeVisible();
      return () => expect(answer).toBeFocused();
    },
  },
  "j and at once Enter in the Inbox": {
    keys: ["j", "Enter"],
    open: async (page) => {
      const next = await openTwoAsks(page);
      return () => expect(next.locator("[data-ask-answer]")).toBeFocused();
    },
  },
  "j and at once a in the Inbox": {
    keys: ["j", "a"],
    open: async (page) => {
      const next = await openTwoAsks(page);
      const people = page.getByRole("dialog", { name: "Hand this question to" });
      return async () => {
        await expect(people).toBeVisible();
        await expect(next).toBeVisible();
      };
    },
  },
  "Space in the Inbox": {
    keys: ["Space"],
    open: async (page) => {
      await openInboxAsk(page, "approvalAskId");
      const scroller = paneScroller(page);
      await expect
        .poll(() => scroller.evaluate((node) => node.scrollHeight - node.clientHeight))
        .toBeGreaterThan(1000);
      const top = () => scroller.evaluate((node) => node.scrollTop);
      await expect.poll(top).toBe(0);
      return () => expect.poll(top).toBeGreaterThan(200);
    },
  },
  "Tab in an issue's decisions": {
    keys: ["Tab"],
    open: async (page) => {
      const first = await openDecisions(page);
      return () => expect(first).toBeFocused();
    },
  },
  "j in an issue's decisions": {
    keys: ["j"],
    open: async (page) => {
      const first = await openDecisions(page);
      return () => expect(first).toBeFocused();
    },
  },
  "j in an issue's decisions, once Details has closed too,": {
    keys: ["Shift+M", (page) => expect(marginShell(page)).toBeVisible(), "Escape", "j"],
    open: async (page) => {
      const first = await openDecisions(page);
      return async () => {
        await expect(marginShell(page)).toBeHidden();
        await expect(first).toBeFocused();
      };
    },
  },
  "j in the plan's chart": {
    keys: ["j"],
    open: async (page) => {
      await withIssuePage(page.context(), "alice");
      const { key } = await seedTimedPlan();
      await page.goto(`/issues/${key}/plan`);
      const focused = planChart(page).locator("[data-plan-bar-row]:focus");
      await expect(focused, "the opened view places the focus").toHaveCount(1);
      await leaveTheFocusOnTheBody(page);
      return () => expect(focused).toHaveCount(1);
    },
  },
};

for (const [label, { keys, open }] of Object.entries(PAGE_KEYS)) {
  test(`${label} acts after the shortcuts close as it does before they open`, async ({ page }) => {
    const acted = await open(page);
    await closeTheShortcuts(page);
    for (const key of keys) {
      if (typeof key === "string") await page.keyboard.press(key);
      else await key(page);
    }
    await acted();
  });
}

test("Tab after the skip link of an issue page goes to the first control of the main part", async ({
  page,
}) => {
  const first = await openDecisions(page);
  await closeTheShortcuts(page);
  await page.getByRole("link", { exact: true, name: "Skip to content" }).press("Enter");
  await expect(page.getByRole("main")).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(first).not.toBeFocused();
  expect(
    await page.getByRole("main").evaluate((main) => main.contains(document.activeElement))
  ).toBe(true);
  await expect(page.getByRole("main")).not.toBeFocused();
});
