/**
 * Use Chromium's real tab order and focus after the server changes the Inbox or records a review.
 * These destinations depend on which controls the browser removes or disables after each write.
 * @stack real the server's writes remove or disable the controls that decide where the focus goes,
 * and its live feed redraws the Inbox after each one
 */
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  getAsk,
  getInbox,
  listMyReplies,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { listOf, listTrigger } from "./filters";
import { focusHolder, focusLabel } from "./focus";
import {
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
} from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const QUESTION = "Ship the ledger?";
const FOLLOW_UP = "Keep a receipt?";
const DESKTOP = { height: 720, width: 1280 };
const READING_VIEW = { height: 800, width: 1100 };

function issue(title: string) {
  return createIssue({ project: "CORE", spec: `# ${title}\n`, title });
}

function question(issueKey: string, text = QUESTION) {
  return createAsk(issueKey, { question: text }, asSession());
}

function questionBody(page: Page) {
  return page.getByRole("region", { exact: true, name: "Question body" });
}

function button(scope: Page | Locator, name: string | RegExp) {
  return scope.getByRole("button", { exact: true, name });
}

async function pressTo(page: Page, key: string, next: Locator) {
  await page.keyboard.press(key);
  const focus = await focusHolder(page);
  expect(await focusLabel(next, "expected control"), `${key} focused ${focus.name}`).toBe(
    "expected control"
  );
}

async function tabThrough(page: Page, ...stops: Locator[]) {
  for (const stop of stops) await pressTo(page, "Tab", stop);
}

async function expectBodyFocus(page: Page) {
  expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
}

test.use({ viewport: DESKTOP });

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

// SLOW(>=2s): Load two asks and walk from the shell across the list into the reading column.
test("[focus-inbox] Tab walks the Inbox controls and j/k move the selected row", async ({
  page,
}) => {
  const next = await issue("Receipt storage");
  const start = await issue("Ledger release");
  const second = await question(next.key, FOLLOW_UP);
  const first = await question(start.key);
  await page.goto("/?group=waiting-on");
  await expect(questionBody(page)).toBeVisible();
  const nav = page.getByRole("complementary", { name: "Navigation" });
  const main = page.getByRole("main");
  const section = main.getByRole("group", { name: "Inbox section" });
  const list = inboxList(page);
  const band = button(list, "Waiting on you (2)");
  await expect(button(section, /^Blocked on you:/u)).toBeVisible();
  await expect(band).toBeVisible();
  const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
  await tabThrough(page, skip, nav.getByRole("link", { exact: true, name: "Dispatch" }));
  await pressTo(page, "Shift+Tab", skip);
  await pressTo(page, "Enter", main);
  const view = button(main, "View");
  const newMessage = button(main, "New message");
  await tabThrough(
    page,
    main.getByRole("searchbox", { name: "Search asks" }),
    main.getByRole("link", { exact: true, name: "Answered by you" }),
    button(section, "All"),
    button(section, /^Blocked on you:/u),
    button(main, "Filter"),
    view,
    newMessage
  );

  const firstRow = inboxRow(page, first.id).and(list.getByRole("listitem"));
  const secondRow = inboxRow(page, second.id).and(list.getByRole("listitem"));
  const selectsFirst = firstRow.getByRole("checkbox", {
    name: `Select ${start.key}: ${QUESTION}`,
  });
  const opensFirst = firstRow.getByRole("link", { name: `${start.key} ${start.title}` });
  await tabThrough(page, band, selectsFirst, opensFirst);
  await page.keyboard.press("j");
  await expect(secondRow).toBeFocused();
  await expect(secondRow).toHaveAttribute("aria-current", "true");
  await page.keyboard.press("k");
  await expect(firstRow).toBeFocused();
  await expect(firstRow).toHaveAttribute("aria-current", "true");
  const pane = main.getByRole("region", { name: "Selected question" });
  await tabThrough(
    page,
    selectsFirst,
    opensFirst,
    secondRow.getByRole("checkbox", { name: `Select ${next.key}: ${FOLLOW_UP}` }),
    secondRow.getByRole("link", { name: `${next.key} ${next.title}` }),
    page.getByRole("separator", { name: "Resize reading pane" }),
    pane.getByRole("link", { name: `${start.key} ${start.title}` }),
    pane.getByRole("link", { name: "Open page" }),
    listTrigger(pane, `Priority of ${start.key}`),
    listTrigger(pane, `Snooze ${start.key}: ${QUESTION}`),
    button(pane.locator("header"), /^Copy reference /u),
    questionBody(page)
  );
  await seedCommentThread(start.key, "Lease time", "One hour.");
  const more = button(main, "More");
  await expect(more).toBeVisible();
  await view.focus();
  await tabThrough(page, more, newMessage);
  await pressTo(page, "Shift+Tab", more);
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("menu", { name: "More" }).getByRole("menuitem", { name: "Mark all read" })
  ).toBeFocused();
});

// SLOW(>=2s): Wait for the real ask and its session name, then walk the card before and after a pick.
test("[focus-ask-card] Tab walks the ask card in reading order", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  const target = await issue("Ledger release");
  const ask = await createAsk(
    target.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: QUESTION },
    asSession()
  );
  await page.goto("/");
  const card = inboxPane(page).getByTestId(`ask-${ask.id}`);
  const author = button(card, THREAD_SESSION.title);
  const ship = card.getByRole("radio", { name: "Ship", exact: true });
  const askBack = button(card, "Ask back");
  const actions = button(card, "More actions");
  await expect(author).toBeVisible();
  await expect(askBack).toBeVisible();
  await pressTo(page, "l", questionBody(page));
  await tabThrough(
    page,
    author,
    card.getByRole("link", { name: `Open live conversation with ${THREAD_SESSION.title}` }),
    button(card, /^Copy reference /u),
    ship,
    card.getByRole("textbox", { name: "Ask a question back" }),
    askBack,
    actions
  );
  await ship.focus();
  await page.keyboard.press("Space");
  await expect(ship).toBeChecked();
  await tabThrough(
    page,
    card.getByRole("textbox", { name: "Your answer" }),
    button(card, "Answer"),
    actions
  );
  const menu = page.getByRole("menu", { name: "More actions" });
  await page.keyboard.press("Enter");
  await expect(menu.getByRole("menuitem", { name: "Rewrite" })).toBeFocused();
  await expect(menu.getByRole("menuitem", { name: "Ask back" })).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: /^Hand this question to/u })).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Decline to answer" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(actions).toBeFocused();
});

// SLOW(>=2s): Save a decision block, sync the real editor, and switch tabs twice with arrows.
test("[focus-spec-tab] the tab list, Spec toolbar, Open decisions and editor are in order", async ({
  page,
}) => {
  const target = await issue("Ledger release");
  await editArtifact(
    target.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: `:::ask{#ship-decision urgency="high" multiple="false" state="open"}\n${QUESTION}\n\n- Ship\n- Hold\n:::\n`,
          op: "insert",
        },
      ],
    },
    asSession()
  );
  await page.goto(`/issues/${target.key}/spec`);
  const tabs = page.getByRole("tablist", { name: "Issue detail" });
  const spec = tabs.getByRole("tab", { exact: true, name: "Spec" });
  const dashboard = tabs.getByRole("tab", { exact: true, name: "Dashboard" });
  const editor = page.getByRole("textbox", { exact: true, name: "Document editor" });
  const decision = page
    .getByRole("navigation", { name: "Open decisions" })
    .getByRole("link", { name: QUESTION });
  const version = listTrigger(page, "Version");
  await expect(decision).toBeVisible();
  await expect(editor).toBeEditable();
  await version.focus();
  await pressTo(page, "Shift+Tab", spec);
  await pressTo(page, "ArrowLeft", dashboard);
  await expect(dashboard).toHaveAttribute("aria-selected", "true");
  await pressTo(page, "ArrowRight", spec);
  await expect(spec).toHaveAttribute("aria-selected", "true");
  await expect(version).toBeVisible();
  await expect(editor).toBeEditable();
  await tabThrough(
    page,
    version,
    button(page, "Name version"),
    button(page.getByTestId("issue-tabs"), /^Copy (?:ref|reference)/iu),
    button(page, "Copy link to block"),
    decision,
    editor
  );
});

// SLOW(>=2s): Submit an answer and read its saved state at each of the two Inbox widths.
test("[focus-after-answer] answering leaves focus in Question body at both Inbox widths", async ({
  page,
}) => {
  const target = await issue("Ledger release");
  const next = await question(target.key, FOLLOW_UP);
  for (const viewport of [DESKTOP, READING_VIEW]) {
    const ask = await question(target.key, `Release at ${viewport.width}?`);
    await page.setViewportSize(viewport);
    await page.goto("/");
    const row = inboxRow(page, ask.id).and(inboxList(page).getByRole("listitem"));
    await expect(row).toBeVisible();
    if (viewport === READING_VIEW) {
      await pressTo(page, "j", row);
      await pressTo(page, "Enter", questionBody(page));
      await expect(readingView(page)).toBeVisible();
    } else {
      await expect(row).toHaveAttribute("aria-current", "true");
    }
    const card = inboxPane(page).getByTestId(`ask-${ask.id}`);
    const field = card.getByRole("textbox", { name: "Your answer" });
    await expect(field).toBeEditable();
    await pressTo(page, "Enter", field);
    await page.keyboard.insertText("Release the ledger.");
    await pressTo(page, "Tab", button(card, "Answer"));
    await page.keyboard.press("Enter");
    await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");
    await expect(card).toHaveCount(0);
    await expect(inboxPane(page).getByTestId(`ask-${next.id}`)).toBeVisible();
    await expect(questionBody(page)).toBeFocused();
  }
});

// SLOW(>=2s): Save a dismiss, a snooze and two approvals, and check focus after each one settles.
test("[focus-after-dismiss] [focus-after-snooze] [focus-after-approval] focus after a dismiss, a snooze and the two Approve buttons", async ({
  page,
}) => {
  const target = await issue("Ledger release");
  const ask = await question(target.key);
  const thread = await seedCommentThread(target.key, "Lease time", "One hour.");
  const requested = await issue("Receipt storage");
  const { ask: inboxApproval } = withOpenedAsk(
    await requestApproval(requested.primary_artifact_id, {}, asSession())
  );
  const reviewed = await issue("Mirror audit");
  await requestApproval(reviewed.primary_artifact_id, {}, asSession());

  const threadId = replyRowId(thread);
  await page.goto(`/?item=${threadId}`);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", threadId);
  await pressTo(page, "l", questionBody(page));
  await pressTo(
    page,
    "Escape",
    inboxRow(page, threadId).and(inboxList(page).getByRole("listitem"))
  );
  await page.keyboard.press("e");
  await expect(inboxRow(page, threadId)).toHaveCount(0);
  await expect
    .poll(async () =>
      (await listMyReplies({ kind: ["reply"], state: "dismissed" })).rows?.map(
        (row) => row.thread_id
      )
    )
    .toContain(thread);
  await expectBodyFocus(page);

  await page.goto(`/?item=${ask.id}`);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", ask.id);
  const snooze = listTrigger(inboxPane(page), `Snooze ${target.key}: ${QUESTION}`);
  await pressTo(page, "h", snooze);
  await page.keyboard.press("Enter");
  await expect(listOf(snooze).getByRole("combobox")).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Enter");
  await expect
    .poll(async () => (await getInbox()).find(({ id }) => id === ask.id)?.snoozed_until)
    .toEqual(expect.any(String));
  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect(paneScroller(page)).toBeFocused();

  await page.goto(`/?item=${inboxApproval.id}`);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", inboxApproval.id);
  const inboxApprove = button(inboxPane(page), "Approve");
  await expect(inboxApprove).toBeEnabled();
  await inboxApprove.focus();
  await page.keyboard.press("Enter");
  await expect.poll(async () => (await getAsk(inboxApproval.id)).ask.state).toBe("answered");
  await expect(inboxRow(page, inboxApproval.id)).toHaveCount(0);
  await expect(questionBody(page)).toBeFocused();

  await page.goto(`/issues/${reviewed.key}/spec`);
  const specApprove = button(page, "Approve");
  await expect(specApprove).toBeEnabled();
  await specApprove.focus();
  await page.keyboard.press("Enter");
  await expect(button(page, "Approved v1")).toBeVisible();
  await expect(specApprove).toHaveCount(0);
  await expectBodyFocus(page);
});
