/**
 * @stack real rows read where focus goes as an editor closes or an Inbox write removes its control,
 * including a held refusal that restores the last thread
 */
import { inboxThreadRow } from "@legion/contracts";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, listMyReplies, userHeaders } from "./api";
import { tabTo } from "./focus";
import { holdRequests } from "./held-press";
import {
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectRow,
} from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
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
            new RegExp(`/api/v2/issues/${issue.key}$`)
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
