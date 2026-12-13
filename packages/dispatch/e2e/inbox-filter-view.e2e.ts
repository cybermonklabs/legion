/** Verification v73, c-panels and c-nothing-lost; panels design v5.
 * The census is independent of the product's option arrays. Its source is the inventory
 * of main at 650c28c40 and f00c7526d (panels design, section 3, F1–F18, V1–V6, D1–D17,
 * A1–A19). Dismissed and Answered by you remain reachable alongside local Done; no narrowing or
 * action disappears.
 * No row is @pr. The iphone project reads the rows at 390 px with touch.
 * @stack real Move to Inbox and Change answer are written and read back, and Done merges the
 * server's cursor-paged dismissals with its offset-paged answers */

import { INBOX_DISMISSED_PAGE } from "@legion/contracts";

import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  dismissInbox,
  getAsk,
  handAskOn,
  listMyAnswers,
  listMyReplies,
  patchIssue,
} from "./api";
import { seedDismissedThreads } from "./dismissed-seed";
import { chooseShow, chooseViewField, openViewField, viewFieldRow } from "./filters";
import { drawer, openDrawerRow, peekTrigger } from "./inbox-drawer";
import {
  assigneeOptions,
  assigneeValue,
  clearAssigneeFilter,
  closeAssigneeFilter,
  openFilterFields,
  openViewFields,
  pickAssignee,
  searchInbox,
  showDone,
} from "./inbox-filter";
import {
  backToList,
  inboxPane,
  inboxRow,
  openPageControl,
  paneScroller,
  selectRow,
} from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH, replyRowId, seedCommentThread } from "./inbox-threads";
import { openField } from "./inbox-view";
import { hasReadingPane, SPLIT_WIDTH } from "./reading-pane";
import { expect, type Locator, type Page, test } from "./test";

const WIDTHS = [1440, 1024, 390] as const;
const FIELDS = ["Priority", "Urgency", "Type", "Project", "Assignee"] as const;
const FIXED_CHOICES = {
  Priority: ["P0", "P1", "P2", "P3", "No priority"],
  Urgency: ["Blocking", "High", "Medium", "Low", "No urgency"],
  Type: ["Question", "Decision", "Approval", "Comment", "Message", "Agent message"],
} as const;
/** The value the census picks in each Filter field, which the field's Clear then takes off. */
const CENSUS_PICK = {
  Assignee: "bob",
  Priority: "P1",
  Project: "CEN",
  Type: "Question",
  Urgency: "High",
} as const satisfies Record<(typeof FIELDS)[number], string>;
const VIEW = [
  {
    group: "List",
    label: "Sort",
    values: ["newest", "priority", "urgency", "type", "project", "assignee"],
    words: ["Newest first", "Priority", "Urgency", "Type", "Project", "Assignee"],
  },
  {
    group: "List",
    label: "Group",
    values: ["priority", "urgency", "type", "project", "assignee", "waiting-on", "none"],
    words: ["Priority", "Urgency", "Type", "Project", "Assignee", "Waiting on", "None"],
  },
  {
    group: "Threads",
    label: "Thread order",
    values: ["oldest", "newest"],
    words: ["Oldest first", "Newest first"],
  },
] as const;
const SESSION = { actor: { id: "panels-agent", kind: "session" as const }, as: "agent" as const };
const OPTIONS = [{ label: "Ship" }, { label: "Hold" }];

function widths(): readonly number[] {
  return test.info().project.name === "iphone" ? [390] : WIDTHS;
}

async function at(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ height: width === 390 ? 844 : width === 1024 ? 768 : 900, width });
}

/** The Filter fields themselves, not Done and View's rows in the phone sheet. */
function filterRows(panel: Locator): Locator {
  return panel.getByRole("button", { name: /^Filter by / });
}

async function shutPanel(page: Page, panel: Locator): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

/** The Dismissed view's and the Answered by you page's own controls, where the Inbox page draws
 *  them at the window's width: on its header line from 1280 px (`COMPACT_VIEWPORT_WIDTH`), on
 *  the head's one row from the split width to 1279 px, and at the lead of the sheet Inbox options
 *  opens on a phone, which this opens. The census reaches both through them, never by address. */
async function viewControls(page: Page): Promise<Locator> {
  const width = page.viewportSize()?.width ?? 0;
  if (width >= COMPACT_VIEWPORT_WIDTH) return page.locator("[data-inbox-header-line]");
  if (width >= SPLIT_WIDTH) return page.locator("[data-inbox-bar]");
  await page.getByRole("button", { name: /^Inbox options/ }).click();
  return page.getByRole("dialog", { name: "Inbox options" });
}

/** Opens the Dismissed view from the Inbox through the page's own **Dismissed**
 *  (`viewControls`). */
async function openDismissedView(page: Page): Promise<void> {
  const controls = await viewControls(page);
  const dismissed = controls.getByRole("button", { exact: true, name: "Dismissed" });
  await expect(dismissed, "census the page's own Dismissed").toBeVisible();
  await dismissed.click();
  await expect(page).toHaveURL(/[?&]show=dismissed/);
}

/** Opens the Answered by you page from the Inbox through the page's own link
 *  (`viewControls`). */
async function openAnsweredByYou(page: Page): Promise<void> {
  const controls = await viewControls(page);
  const answers = controls.getByRole("link", { exact: true, name: "Answered by you" });
  await expect(answers, "census the page's own Answered by you").toBeVisible();
  await answers.click();
  await expect(page).toHaveURL(/\/answers$/);
}

/** The windows the census opens those two in. A desktop project's own window, 1280 px wide,
 *  draws their controls on the header line, so the census reads a window at the split width,
 *  whose head is one row, first; a phone reads its own window alone. The project's own window
 *  comes last, so the rest of the row reads the page in it. */
function censusSizes(page: Page): { height: number; width: number }[] {
  const own = page.viewportSize();
  if (own === null) throw new Error("the census reads the project's own window");
  return own.width >= COMPACT_VIEWPORT_WIDTH ? [{ height: 768, width: SPLIT_WIDTH }, own] : [own];
}

/** Whether the reader's thread rows in `state` (`listMyReplies`) list the thread `id`. */
async function threadListed(
  state: "dismissed" | "inbox",
  id: string
): Promise<boolean | undefined> {
  return (await listMyReplies({ state })).rows?.some((row) => row.thread_id === id);
}

async function seedPanels(key: string) {
  await createProject({ key, name: "Panels" });
  // Signing in these people through real writes makes them choices in the people read as well.
  await createProject({ key: `${key}C`, name: "Carol's project" }, { login: "carol" });
  const openIssue = await createIssue({
    project: key,
    title: "The Inbox still holds this question",
  });
  await patchIssue(openIssue.key, { priority: 1 });
  const open = await createAsk(
    openIssue.key,
    { question: "Which window suits the release?", urgency: "high" },
    SESSION
  );
  const dismissedIssue = await createIssue({ project: key, title: "The dismissed conversation" });
  const thread = await seedCommentThread(
    dismissedIssue.key,
    "Keep the replay notes?",
    "Keep them through the freeze."
  );
  const removed = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: dismissedIssue.key,
  });
  expect(removed.dismissed).toBe(1);
  const answeredIssue = await createIssue({ project: key, title: "The recorded answer" });
  const answered = await createAsk(
    answeredIssue.key,
    { options: OPTIONS, question: "Ship the release?" },
    SESSION
  );
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Ship after the audit.",
  });
  const bobIssue = await createIssue(
    { project: key, title: "The answer now waiting on Bob" },
    { login: "bob" }
  );
  const bob = await createAsk(
    bobIssue.key,
    { options: OPTIONS, question: "Keep Bob's recorded answer?" },
    SESSION
  );
  await handAskOn(bob.id, "bob");
  const bobAsk = await getAsk(bob.id);
  await answerAsk(bob.id, { expected_edited_at: bobAsk.ask.edited_at ?? null, selected: ["Ship"] });
  // The first answer must reach Done through the answers read, not through the dismissed read.
  // Restore also makes this seed valid after the server starts dismissing an own answer's thread.
  await dismissInbox({ restore: true, threads: [replyRowId(answered.id)] });
  expect(await threadListed("dismissed", answered.id)).toBe(false);
  expect((await listMyAnswers()).rows?.some((row) => row.ask_id === answered.id)).toBe(true);
  return {
    answered: answered.id,
    answeredIssue: answeredIssue.key,
    bob: bob.id,
    open: open.id,
    thread: replyRowId(thread),
    threadID: thread,
    threadIssue: dismissedIssue.key,
  };
}

async function onlyAssignee(page: Page, person: string): Promise<void> {
  await clearAssigneeFilter(page);
  await pickAssignee(page, person);
  await expect(assigneeValue(page)).toHaveText(person === "alice" ? "You" : person);
  await closeAssigneeFilter(page);
}

/** c-panels: every visible control of Filter, including each open field's choices, is one
 * height. The width read uses the panel's actual padding and borders, not a copied width. */
test("c-panels: Filter has one control height and fits its controls, and View holds only its two labelled groups @phone", async ({
  page,
}) => {
  await seedPanels("PAN");
  // The running project's configured widths never change during this row.
  for (const width of widths()) {
    await at(page, width);
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
    const panel = await openFilterFields(page);
    await expect(filterRows(panel)).toHaveCount(5);
    const height = await page.evaluate(() => (matchMedia("(pointer: coarse)").matches ? 36 : 28));
    const fields =
      width < SPLIT_WIDTH ? panel.getByRole("group", { exact: true, name: "Filter" }) : panel;
    const measure = async () => {
      // The panel and its opened choices were awaited before their drawn controls are measured.
      const measurements = await fields.locator("button, input, a[href]").evaluateAll((rows) =>
        rows.map((row) => ({
          name: row.getAttribute("aria-label") ?? row.textContent,
          height: row.getBoundingClientRect().height,
          width: row.getBoundingClientRect().width,
        }))
      );
      for (const row of measurements)
        expect(row.height, `${width}px: ${row.name} has a different height`).toBeCloseTo(height, 1);
      const frame = await panel.evaluate((node) => {
        const style = getComputedStyle(node);
        return {
          width: node.getBoundingClientRect().width,
          inset: [
            style.paddingLeft,
            style.paddingRight,
            style.borderLeftWidth,
            style.borderRightWidth,
          ].reduce((total, value) => total + Number.parseFloat(value), 0),
        };
      });
      expect(
        frame.width,
        `${width}px: Filter is wider than its controls and padding`
      ).toBeLessThanOrEqual(Math.max(...measurements.map((row) => row.width)) + frame.inset + 1);
    };
    await measure();
    for (const field of FIELDS) {
      const choices = await openField(page, field.toLowerCase());
      await expect(choices.getByRole("option").first()).toBeVisible();
      // The opened field has drawn its options; every option shares this fixed vocabulary's height.
      for (const option of await choices.getByRole("option").all()) {
        await expect
          .poll(() => option.evaluate((node) => node.getBoundingClientRect().height), {
            message: `${width}px: ${field} choice height`,
          })
          .toBeCloseTo(height, 1);
      }
      await measure();
      await page.keyboard.press("Escape");
      await expect(choices).toHaveCount(0);
    }
    await shutPanel(page, panel);
    const view = await openViewFields(page);
    for (const [group, labels] of [
      ["List", ["Sort", "Group"]],
      ["Threads", ["Thread order"]],
    ] as const) {
      const section = view.getByRole("group", { exact: true, name: group });
      await expect(section).toBeVisible();
      await expect(section.locator("[data-field-row] > span:first-child")).toHaveText([...labels]);
    }
    await expect(view.getByRole("group", { exact: true, name: "Show" })).toHaveCount(0);
    await expect(view.getByText("Dismissed", { exact: true })).toHaveCount(0);
    for (const section of VIEW) {
      const choices = await openViewField(view, section.label);
      await expect(choices.getByRole("radio")).toHaveCount(section.values.length);
      for (const word of section.words)
        await expect(choices.getByRole("radio", { exact: true, name: word })).toHaveCount(1);
      await viewFieldRow(view, section.label).click();
    }
    await shutPanel(page, view);
  }
});

test("c-panels: Done unites dismissed threads and answered asks, keeps You and another assignee, and writes Move to Inbox and Change answer @phone", async ({
  page,
}) => {
  // The running project's configured widths never change during this row.
  for (const [index, width] of widths().entries()) {
    const seed = await seedPanels(`DONE${index}`);
    await at(page, width);
    await page.goto("/");
    await expect(inboxRow(page, seed.open)).toBeVisible();
    await showDone(page, true);
    await expect(inboxRow(page, seed.thread)).toHaveCount(1);
    await expect(inboxRow(page, seed.answered)).toHaveCount(1);
    await expect(
      inboxRow(page, seed.bob),
      `${width}px: You must keep an answered ask that waits on bob`
    ).toBeVisible();
    await onlyAssignee(page, "bob");
    await expect(
      inboxRow(page, seed.bob),
      `${width}px: bob alone must keep the answered ask that waits on bob`
    ).toBeVisible();
    await onlyAssignee(page, "carol");
    await expect(
      inboxRow(page, seed.bob),
      `${width}px: carol alone must hide the answered ask that waits on bob`
    ).toHaveCount(0);
    await onlyAssignee(page, "alice");
    await selectRow(page, seed.thread);
    await inboxPane(page)
      .getByRole("button", { name: /^Move to Inbox:/ })
      .click();
    await expect.poll(async () => threadListed("dismissed", seed.threadID)).toBe(false);
    expect(await threadListed("inbox", seed.threadID)).toBe(true);
    await page.goto("/?show=done");
    await expect(inboxRow(page, seed.thread)).toHaveCount(0);
    await selectRow(page, seed.answered);
    const card = page.locator(`[data-answer-card="${seed.answered}"]`);
    const change = card
      .locator("[data-done-record]")
      .getByRole("button", { exact: true, name: "Change answer" });
    await change.click();
    await expect(card.getByRole("radio", { exact: true, name: "Ship" })).toBeChecked();
    await card.getByRole("radio", { exact: true, name: "Hold" }).check();
    await card.getByLabel("Your answer", { exact: true }).fill("Hold for the audit.");
    await card.getByRole("button", { exact: true, name: "Save answer" }).click();
    await expect(card.locator('[data-done-entry="answer"]').first()).toContainText(
      "Hold for the audit."
    );
    await expect(card.locator('[data-done-entry="answer"]').last()).toContainText("· replaced");
    await expect(change).toBeVisible();
    await expect
      .poll(async () => (await getAsk(seed.answered)).answers?.at(-1)?.selected)
      .toEqual(["Hold"]);
    await expect
      .poll(async () => (await getAsk(seed.answered)).answers?.at(-1)?.text)
      .toBe("Hold for the audit.");
    await change.click();
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(change).toBeVisible();
    await backToList(page);
    await expect(inboxRow(page, seed.answered)).toHaveCount(1);
  }
});

/** F2–F7, F15–F16: five fields, an agent, the section switch and search. F6a, F9–F14:
 * selected unknown people, field search, clear one/all and the bar's removable narrowings. */
test("c-nothing-lost: the census reaches every Filter narrowing and every View choice @phone", async ({
  page,
}) => {
  const seed = await seedPanels("CEN");
  await page.goto("/");
  await expect(inboxRow(page, seed.open)).toBeVisible();
  for (const field of FIELDS) {
    const options = await openField(page, field.toLowerCase());
    if (field in FIXED_CHOICES) {
      for (const word of FIXED_CHOICES[field as keyof typeof FIXED_CHOICES]) {
        await expect(
          options.getByRole("option", { name: new RegExp(`^${word},`) }),
          `census Filter ${field}: ${word}`
        ).toBeVisible();
      }
      await expect(
        page.getByRole("combobox", { name: `Search ${field.toLowerCase()}` })
      ).toHaveCount(0);
    } else if (field === "Project") {
      const search = page.getByRole("combobox", { name: "Search project" });
      await expect(options.getByRole("option", { name: /^No project,/ })).toBeVisible();
      await search.fill("CEN");
      await expect(options.getByRole("option", { name: /^CEN,/ })).toBeVisible();
      await search.fill("nothing-matches");
      await expect(options.getByRole("option")).toHaveCount(0);
      await expect(page.getByText("No matching project.", { exact: true })).toBeVisible();
      await search.fill("");
    } else {
      for (const person of ["Unassigned", "alice", "bob", "carol"])
        await expect(
          options.getByRole("option", { name: new RegExp(`^${person},`) }),
          `census Filter Assignee: ${person}`
        ).toBeVisible();
      const search = page.getByRole("combobox", { name: "Search people" });
      await search.fill("bo");
      await expect(options.getByRole("option")).toHaveCount(1);
      await expect(options.getByRole("option").first()).toContainText("bob");
      await search.fill("");
    }
    const chosen = CENSUS_PICK[field];
    await options.getByRole("option", { name: new RegExp(`^${chosen},`) }).click();
    await expect(
      page.getByRole("button", { exact: true, name: `Clear ${field.toLowerCase()}` }),
      `census clear ${field}`
    ).toBeVisible();
    await page.getByRole("button", { exact: true, name: `Clear ${field.toLowerCase()}` }).click();
    await page.keyboard.press("Escape");
  }
  const fields = await openFilterFields(page);
  await expect(
    fields.getByRole("button", { exact: true, name: "Clear filters" }),
    "census Clear filters"
  ).toBeVisible();
  await fields.getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(assigneeValue(page)).toHaveText("You");
  await shutPanel(page, fields);
  await page.goto(`/?agent=${SESSION.actor.id}&assignee=missing-person&type=question`);
  const agentPanel = await openFilterFields(page);
  await expect(
    agentPanel.getByRole("link", { name: /^Open live conversation with / }),
    "census agent live conversation"
  ).toHaveAttribute("href", new RegExp(SESSION.actor.id));
  await openField(page, "assignee");
  await expect(
    assigneeOptions(page).getByRole("option", { name: /^missing-person,/ }),
    "census person named only by the address"
  ).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Escape");
  await agentPanel.getByRole("button", { exact: true, name: "Remove agent filter" }).click();
  await expect(page).not.toHaveURL(/[?&]agent=/);
  await agentPanel.getByRole("button", { exact: true, name: "Clear filters" }).click();
  await shutPanel(page, agentPanel);
  const sectionPanel = await openFilterFields(page);
  const section = page.getByRole("group", { exact: true, name: "Inbox section" });
  await expect(section.getByRole("button", { name: /^All/ }), "census section All").toBeVisible();
  await section.getByRole("button", { name: /^Blocked on you|^You(?:\s|$)/ }).click();
  await expect(page).toHaveURL(/section=needs-you/);
  await section.getByRole("button", { name: /^All/ }).click();
  await expect(page).not.toHaveURL(/section=needs-you/);
  await shutPanel(page, sectionPanel);
  await searchInbox(page, "Which window");
  await expect(inboxRow(page, seed.open), "census Search asks").toBeVisible();
  await searchInbox(page, "");
  const view = await openViewFields(page);
  for (const entry of VIEW) {
    for (const [at, value] of entry.values.entries()) {
      await chooseViewField(view, entry.label, value);
      await expect(
        viewFieldRow(view, entry.label),
        `census View ${entry.label}: ${entry.words[at]}`
      ).toContainText(entry.words[at] ?? "");
    }
  }
  await shutPanel(page, view);
});

/** D4–D7a, D9–D12 and A3, A11–A13, A15. Dismissed's row, pane and drawer keep their actions;
 * Answered by you and local Done each open Change answer, and Done keeps its bulk actions and
 * both reads' pagination across their real page boundaries. The Dismissed view and the Answered
 * by you page are opened through the controls the page draws in each window the row reads
 * (`censusSizes`), never by address: on the header line from 1280 px, on the head's one row from
 * the split width to 1279 px, and at the lead of the Inbox options sheet on a phone. */
test("c-nothing-lost: the census reaches Done's row, pane, drawer, keyboard, selection, open, copy, change and both Show more actions @phone", async ({
  page,
}) => {
  const seed = await seedPanels("ACT");
  const sizes = censusSizes(page);
  // The Dismissed view's row, pane, open, copy and `e`, read in each window, which the page's own
  // Dismissed opens there. `e` moves the thread to Inbox, so each pass dismisses it again.
  for (const size of sizes) {
    await page.setViewportSize(size);
    await page.goto("/");
    await expect(inboxRow(page, seed.open)).toBeVisible();
    await openDismissedView(page);
    await expect(inboxRow(page, seed.thread)).toBeVisible();
    if (hasReadingPane(page)) {
      const row = inboxRow(page, seed.thread);
      await row.hover();
      // Copy reference left the row for the open item's head (spec R15), which the census reads
      // below; the view of handled items keeps its Move to Inbox on the row.
      await expect(
        row.getByRole("button", { name: /^Copy reference/ }),
        "census row: no Copy reference of its own"
      ).toHaveCount(0);
      await expect(
        row.getByRole("button", { name: /^Move to Inbox:/ }),
        "census row Move to Inbox"
      ).toBeVisible();
    }
    await selectRow(page, seed.thread);
    const open = await openPageControl(page);
    await expect(open, "census Open the item's page").toHaveAttribute(
      "href",
      new RegExp(seed.threadIssue)
    );
    await expect(
      inboxPane(page).getByRole("button", { name: /^Copy reference/ }),
      "census Copy reference in the opened item"
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(
      inboxPane(page).getByRole("button", { name: /^Move to Inbox:/ }),
      "census pane Move to Inbox"
    ).toBeVisible();
    await paneScroller(page).focus();
    await page.keyboard.press("e");
    await expect
      .poll(async () => threadListed("dismissed", seed.threadID), {
        message: "census e moves the thread to Inbox",
      })
      .toBe(false);
    await dismissInbox({ dismiss_through: new Date().toISOString(), issue: seed.threadIssue });
  }
  await page.goto("/?show=done");
  await inboxRow(page, seed.thread).getByRole("checkbox").check();
  const selected = page.getByRole("toolbar", { exact: true, name: "Selected rows" });
  await expect(selected).toContainText("1 selected");
  const phone = !hasReadingPane(page);
  if (phone) {
    await selected.getByRole("button", { exact: true, name: "More selection actions" }).click();
    await page
      .getByRole("dialog", { exact: true, name: "More selection actions" })
      .getByRole("button", { exact: true, name: "Select all" })
      .click();
  } else {
    await selected.getByRole("button", { exact: true, name: "Select all" }).click();
  }
  await expect(selected, "census Select all").toContainText("Every row selected");
  await expect(
    selected.getByRole("button", { exact: true, name: "Clear selection" }),
    "census Clear selection"
  ).toBeVisible();
  await selected.getByRole("button", { exact: true, name: "Clear selection" }).click();
  await expect(selected).toHaveCount(0);
  await inboxRow(page, seed.thread).getByRole("checkbox").check();
  await selected
    .getByRole("button", { exact: true, name: "Move to Inbox selected threads" })
    .click();
  await expect
    .poll(async () => threadListed("dismissed", seed.threadID), {
      message: "census bulk Move to Inbox",
    })
    .toBe(false);
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: seed.threadIssue });
  await page.goto(`/issues/${seed.threadIssue}`);
  await peekTrigger(page).click();
  await chooseShow(page, "Dismissed", drawer(page));
  await openDrawerRow(page, seed.thread);
  const drawnThread = drawer(page).locator(`[data-inbox-row="${seed.thread}"]`);
  await expect(
    drawnThread.getByRole("link", { exact: true, name: "Open" }),
    "census drawer Open"
  ).toHaveAttribute("href", new RegExp(seed.threadIssue));
  await expect(
    drawnThread.getByRole("button", { exact: true, name: "Mark read" }),
    "census drawer Mark read"
  ).toBeVisible();
  await drawnThread.getByRole("button", { exact: true, name: "Mark read" }).click();
  await expect(
    drawnThread.getByRole("button", { name: /^Move to Inbox:/ }),
    "census drawer Move to Inbox"
  ).toBeVisible();
  await drawnThread.getByRole("button", { name: /^Move to Inbox:/ }).click();
  await expect(drawnThread).toHaveCount(0);
  // Answered by you, read in each window, which the page's own link opens there; its ← Inbox
  // brings the Inbox back for the next window, and for local Done below.
  await page.goto("/");
  const card = page.locator(`[data-answer-card="${seed.answered}"]`);
  for (const size of sizes) {
    await page.setViewportSize(size);
    await expect(inboxRow(page, seed.open)).toBeVisible();
    await openAnsweredByYou(page);
    await expect(page.getByRole("heading", { exact: true, name: "Answered by you" })).toBeVisible();
    await page
      .locator(`[data-answer-row="${seed.answered}"]`)
      .getByRole("button", { exact: true, name: "Change answer" })
      .click();
    await expect(
      card.getByRole("button", { exact: true, name: "Save answer" }),
      "census Answered by you Change answer form"
    ).toBeVisible();
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await page.getByRole("link", { exact: true, name: "← Inbox" }).click();
  }
  // Local Done keeps its own Change answer form and its way back to the Inbox.
  await showDone(page, true);
  await expect(page).toHaveURL(/show=done/);
  await selectRow(page, seed.answered);
  await card
    .locator("[data-done-record]")
    .getByRole("button", { exact: true, name: "Change answer" })
    .click();
  await expect(
    card.getByRole("button", { exact: true, name: "Save answer" }),
    "census Change answer form"
  ).toBeVisible();
  await card.getByRole("button", { exact: true, name: "Cancel" }).click();
  await backToList(page);
  await showDone(page, false);
  await expect(page).not.toHaveURL(/show=done/);
  // The old Dismissed page's 200-row read and Answers page's 50-row read both keep Show more.
  const paged = await createIssue({ project: "ACT", title: "Paged dismissals" });
  await seedDismissedThreads({
    count: INBOX_DISMISSED_PAGE + 1,
    issueKey: paged.key,
    prefix: "census-paged",
  });
  for (let index = 0; index < 51; index++) {
    const ask = await createAsk(
      seed.answeredIssue,
      { options: OPTIONS, question: `Paged answer ${index}?` },
      SESSION
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  }
  await page.goto("/?show=done");
  const threadsMore = page.locator('[data-inbox-show-more="dismissed"]');
  const answersMore = page.locator('[data-inbox-show-more="answers"]');
  // Only the read behind the merge boundary offers Show more. These newer answers run out
  // first; loading them then exposes the next page of the older dismissed threads.
  await expect(answersMore, "census answers Show more").toBeVisible();
  await answersMore.click();
  await expect(answersMore).toHaveCount(0);
  await expect(threadsMore, "census dismissed threads Show more").toBeVisible();
  await threadsMore.click();
  await expect(threadsMore).toHaveCount(0);
});
