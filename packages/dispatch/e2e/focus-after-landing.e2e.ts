/**
 * The real Dispatch server supplies the Inbox rows and answers the writes that change them.
 * The harness holds each write so Chromium can check focus before and after the answer,
 * without replacing the server's reads or writes with recorded answers.
 *
 * @stack real each row holds a real write's answer and the read it brings, and reads where the
 * focus lands once that read takes the row away
 */
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  dismissInbox,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { listOf, listTrigger } from "./filters";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
} from "./held-press";
import {
  askCard,
  askControls,
  DONE,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
} from "./inbox-pane";
import { asSession, replyRowId, seedAskThread, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

async function seedProject() {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
}

async function seedAsk(title: string, question: string, options?: { label: string }[]) {
  const issue = await createIssue({ project: "CORE", title });
  const ask = await createAsk(issue.key, { options, question }, asSession());
  return { ask, issue };
}

async function pressAndRelease(
  control: Locator,
  method: string,
  path: RegExp,
  {
    beforeRelease,
    key = "Enter",
    whileHeld,
  }: {
    beforeRelease?: () => Promise<unknown>;
    key?: string;
    whileHeld?: Locator;
  } = {}
) {
  const page = control.page();
  const pressed = await captureControl(control, "before the write");
  const held = await holdRequests(page, method, path);
  try {
    await pressed.focus();
    await expect(control).toBeFocused();
    await page.keyboard.press(key);
    await expect.poll(held.count, { message: `${key} sends one write` }).toBe(1);
    await afterPress(page);
    if (whileHeld === undefined) {
      await expectRetainedFocus(pressed, "while the write is held");
    } else {
      await expect(whileHeld).toHaveAttribute("aria-disabled", "true");
      await expect(whileHeld).toBeFocused();
    }
    await beforeRelease?.();
  } finally {
    await held.release();
  }
  return pressed;
}

async function expectHandoff(target: Locator, name: string) {
  await expectFocus(target, {
    message: `focus goes to ${name}, not BODY`,
    timeout: 1000,
  });
}

test("Un-snooze hands the focus on once its write lands", async ({ page }) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  await snoozeAsk(ask.id, new Date(Date.now() + 24 * 3_600_000).toISOString());
  await page.goto("/");
  const later = page.getByRole("button", { name: /^Snoozed \(1\)/ });
  const state = await settledState("Snoozed band", [
    ["open", later.and(page.locator('[aria-expanded="true"]'))],
    ["closed", later.and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (state === "closed") await later.press("Enter");
  const head = await askControls(page, ask.id);
  const unsnooze = head.getByRole("button", { name: new RegExp(`^Un-snooze ${issue.key}:`) });
  const pressed = await pressAndRelease(
    unsnooze,
    "DELETE",
    new RegExp(`/api/v1/me/asks/${ask.id}/snooze$`)
  );

  await expect(listTrigger(head, /^Snooze /)).toBeVisible();
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  const copy = `Copy reference dispatch://${issue.key}/ask/${ask.id}`;
  await expectHandoff(head.getByRole("button", { exact: true, name: copy }), copy);
});

test("Assign to me in the Unassigned view hands the focus on once its write lands", async ({
  page,
}) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Replay budget", "How far back?");
  const other = await seedAsk("Replay mirror", "Which mirror?");
  // The API gives each project a default assignee. Seed blank issue assignees so the real
  // Inbox read shows two unassigned questions. The blank hand-on on the first question keeps
  // the optimistic assignment from removing its pane before the PATCH reaches the server.
  await sql(
    `UPDATE issues SET assignee = '' WHERE key IN (${sqlLiteral(issue.key)}, ${sqlLiteral(other.issue.key)})`,
    `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
  );
  await page.goto("/?assignee=unassigned");
  const otherRow = inboxRow(page, other.ask.id);
  await expect(otherRow).toBeVisible();
  const head = await askControls(page, ask.id);
  const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
  const pressed = await pressAndRelease(
    assign,
    "PATCH",
    new RegExp(`/api/v1/issues/${issue.key}$`),
    {
      // Remove the fixture's hand-on before the real PATCH. The ask still waits on nobody until
      // the server sets the issue assignee, so the assignment is what removes it from the view.
      beforeRelease: () => sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
    }
  );

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expect(otherRow).toHaveAttribute("data-inbox-selected", "true");
  await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
});

const inboxWrites = [
  ["button", "Answer pressed from the keyboard"],
  ["box", "Answer by Ctrl+Enter (Cmd+Enter on macOS) in the answer box"],
  ["option", "Answer by Enter in an option"],
  ["decline", "Decline to answer through its confirmation"],
  ["snooze", "Snooze selected from the keyboard with Later folded"],
] as const;

async function openWrite(page: Page, askId: string, write: (typeof inboxWrites)[number][0]) {
  const card = await askCard(page, askId);
  if (write === "snooze") {
    const head = await headControls(page);
    const trigger = listTrigger(head, /^Snooze /);
    // ArrowDown opens the list on its text box, and the typed word leaves Tomorrow, which Enter
    // picks. The pick puts the focus back on the trigger, held while the write is out.
    await trigger.focus();
    await page.keyboard.press("ArrowDown");
    const search = listOf(trigger).getByRole("combobox");
    await expect(search).toBeFocused();
    await search.pressSequentially("Tomorrow");
    return {
      control: search,
      key: "Enter",
      method: "PUT",
      path: new RegExp(`/api/v1/me/asks/${askId}/snooze$`),
      whileHeld: trigger,
    };
  }
  if (write === "decline") {
    // The card's menu holds Decline to answer, which opens its confirmation.
    await card.getByRole("button", { exact: true, name: "More actions" }).press("Enter");
    await page.getByRole("menuitem", { name: "Decline to answer" }).press("Enter");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    return {
      control: dialog.getByRole("button", { name: "Decline to answer" }),
      method: "POST",
      path: new RegExp(`/api/v1/asks/${askId}/decline$`),
    };
  }

  const ship = card.getByRole("radio", { exact: true, name: "Ship" });
  const field = card.getByLabel("Your answer");
  await ship.check();
  if (write === "box") await field.fill("Ship it on Friday.");
  const controls = {
    box: field,
    button: card.getByRole("button", { exact: true, name: "Answer" }),
    option: ship,
  };
  return {
    control: controls[write],
    key: write === "box" ? "ControlOrMeta+Enter" : "Enter",
    method: "POST",
    path: new RegExp(`/api/v1/asks/${askId}/answer$`),
  };
}

for (const [write, title] of inboxWrites) {
  for (const width of [READING_PANE_WIDTH, 1024]) {
    for (const another of [true, false]) {
      const items = another ? "with another ask left" : "as the last item";
      // SLOW(>=2s): seed the Inbox, open the ask in its pane and wait for the real write and redraw.
      test(`${title} at ${width} px ${items} hands the focus on once its write lands`, async ({
        page,
      }) => {
        await page.setViewportSize({ height: 900, width });
        await seedProject();
        const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
        const { ask } = await seedAsk("Lease handover", "Ship the lease handover?", [
          { label: "Ship" },
          { label: "Hold" },
        ]);
        await page.goto("/");
        const { control, key, method, path, whileHeld } = await openWrite(page, ask.id, write);
        await pressAndRelease(control, method, path, { key, whileHeld });

        await expectInboxLanding(page, ask.id, next?.ask.id, width);
        if (write === "snooze") {
          await expect(
            inboxList(page).getByRole("button", { includeHidden: true, name: /^Snoozed \(1\)/ })
          ).toHaveAttribute("aria-expanded", "false");
        }
      });
    }
  }
}

for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
    test(`Request changes on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const artifact = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
      await page.goto("/");
      const head = await askControls(page, ask.id);
      await head.getByRole("button", { exact: true, name: "Request changes" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await expect(dialog).toBeVisible();
      await dialog.getByRole("textbox").fill("Name the rollback step.");
      const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
      // On the narrow last-item path, the review closes its view before the Inbox read answers.
      // Focus already placed on outer Inbox then stays there; it is not a new empty-list loss.
      const read =
        width === 1024 && !another
          ? await holdRequests(page, "GET", /\/api\/v1\/inbox(?:\?|$)/)
          : undefined;
      try {
        await pressAndRelease(submit, "POST", new RegExp(`/api/v1/artifacts/${artifact}/reviews$`));
        if (read === undefined) {
          await expectInboxLanding(page, ask.id, next?.ask.id, width, dialog);
        } else {
          await expect.poll(read.count).toBeGreaterThan(0);
          await expect(dialog).toHaveCount(0);
          await expect(readingView(page)).toHaveCount(0);
          await expect(
            inboxRow(page, ask.id),
            "the held read still lists the reviewed ask"
          ).toHaveCount(1);
          const inbox = page.getByRole("region", { exact: true, name: "Inbox" });
          await expect(
            inbox,
            "focus is already on Inbox before its empty read answers"
          ).toBeFocused();
          const retainedInbox = await captureControl(inbox, "Inbox before the read answers");
          await read.release();
          await expect(inboxRow(page, ask.id)).toHaveCount(0);
          await expect(paneScroller(page)).toHaveCount(0);
          await afterPress(page);
          await expectFocus(retainedInbox, {
            expected: "the same outer Inbox node",
            message: "the empty read preserves focus that was not lost",
          });
        }
      } finally {
        await read?.release();
      }
    });
  }
}

async function expectInboxLanding(
  page: Page,
  askId: string,
  nextId: string | undefined,
  width: number,
  closed = inboxPane(page).getByTestId(`ask-${askId}`)
) {
  await expect(inboxRow(page, askId)).toHaveCount(0);
  await expect(closed).toHaveCount(0);
  const inColumns = width === READING_PANE_WIDTH;
  if (nextId !== undefined) {
    if (inColumns) {
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextId);
    } else {
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", nextId);
    }
    await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
  } else {
    await expect(paneScroller(page)).toHaveCount(0);
    const name = "Inbox list";
    await expectHandoff(page.getByRole("region", { exact: true, name }), name);
  }
}

for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed the Unassigned view, open the ask and wait for the real assignment.
    test(`Assign to me at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask, issue } = await seedAsk("Replay budget", "How far back?");
      const unassigned = next === undefined ? [issue.key] : [issue.key, next.issue.key];
      // A blank hand-on keeps the open pane in Unassigned until the real PATCH lands.
      await sql(
        `UPDATE issues SET assignee = '' WHERE key IN (${unassigned.map(sqlLiteral).join(", ")})`,
        `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
      );
      await page.goto("/?assignee=unassigned");
      const head = await askControls(page, ask.id);
      const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
      await pressAndRelease(assign, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`), {
        // Let the ask follow the assignee that the server sets.
        beforeRelease: () =>
          sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
      });

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    // SLOW(>=2s): open the real ask, read the picker's people and wait for the hand-on and redraw.
    test(`Hand to at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
      await page.goto("/");
      const card = await askCard(page, ask.id);
      // The reset seeds Alice and Bob. The card hands its ask on from its menu: Hand this
      // question to… opens the people with the focus in their text box, the typed word leaves
      // Bob, and Enter there picks him. The pick gives the focus back to More actions, which
      // keeps it while the hand-on is out.
      const more = card.getByRole("button", { exact: true, name: "More actions" });
      await more.press("Enter");
      await page.getByRole("menuitem", { name: "Hand this question to…" }).press("Enter");
      const people = page.getByRole("dialog", { name: "Hand this question to" });
      const search = people.getByRole("textbox", { name: "Hand this question to" });
      await expect(search).toBeFocused();
      await search.pressSequentially("bob");
      await expect(people.getByRole("button", { name: /^bob(?: · assignee)?$/ })).toHaveCount(1);
      const held = await holdRequests(page, "PUT", new RegExp(`/api/v1/asks/${ask.id}/asked-of$`));
      try {
        await page.keyboard.press("Enter");
        await expect.poll(held.count, { message: "Enter sends one hand-on" }).toBe(1);
        await afterPress(page);
        await expect(more).toBeFocused();
      } finally {
        await held.release();
      }

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
    test(`Approve on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const { ask } = withOpenedAsk(
        await requestApproval(issue.primary_artifact_id, {}, asSession())
      );
      await page.goto("/");
      const head = await askControls(page, ask.id);
      const approve = head
        .getByRole("button", { exact: true, name: "Approve" })
        .and(head.locator("[data-approval-request-approve]"));
      await pressAndRelease(approve, "POST", new RegExp(`/api/v1/asks/${ask.id}/answer$`));

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });
  }
}

/** The words typed into the change form's box, where the recorded answer has none. */
const CHANGED_WORDS = "Hold it for the mirror review.";

/** A row of the list, by the id it is drawn under (`data-inbox-row`). */
function listedRow(page: Page, id: string): Locator {
  return inboxList(page).locator(`[data-inbox-row="${id}"]`);
}

/** The list's scroll and the window's, which a hand-off leaves where they were. */
interface InboxScroll {
  readonly list: number;
  readonly window: number;
}

function scrollPositions(page: Page): Promise<InboxScroll> {
  return inboxList(page).evaluate((list) => ({ list: list.scrollTop, window: window.scrollY }));
}

/**
 * An ask the reader answered, whose thread they dismissed after the session's reply in it, so
 * Done lists the ask under the thread's row id. Opens Done, presses that row's Change answer from
 * the keyboard and types into the change form's box. Answers the ask, the change form's box, the
 * thread's card, which the reading column draws again in place of the ask's card once the change
 * ends, the change form, the column's Move to Inbox and the thread's row id.
 */
async function openDismissedThreadChange(page: Page) {
  await seedProject();
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  const askId = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const { dismissed } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: issue.key,
  });
  expect(dismissed, "the dismissal takes the ask's one thread out of the Inbox").toBe(1);
  const thread = replyRowId(askId);
  await page.goto(DONE);
  await expect(listedRow(page, thread), "Done lists the ask under its thread").toHaveCount(1);
  await expect(listedRow(page, askId)).toHaveCount(0);
  await listedRow(page, thread).locator(`button[data-done-change="${askId}"]`).press("Enter");
  const card = inboxPane(page).locator(`[data-inbox-thread="${askId}"]`);
  const form = inboxPane(page).locator(`form[data-ask-answer-form="${askId}"]`);
  await expect(form.getByRole("button", { exact: true, name: "Save answer" })).toBeVisible();
  const box = form.getByLabel("Your answer");
  await box.fill(CHANGED_WORDS);
  await expect(box).toHaveValue(CHANGED_WORDS);
  const moveToInbox = inboxPane(page).getByRole("button", { name: /^Move to Inbox/ });
  await expect(moveToInbox, "the column shows the dismissed thread's row").toHaveCount(1);
  return { askId, box, card, form, moveToInbox, thread };
}

/** Presses the change form's Cancel from the keyboard. Answers the pressed control, and the
 *  list's and the window's scroll from just before the press. */
async function pressCancel(form: Locator) {
  const page = form.page();
  const cancel = form.getByRole("button", { exact: true, name: "Cancel" });
  const pressed = await captureControl(cancel, "Cancel");
  await pressed.focus();
  await expect(cancel).toBeFocused();
  const before = await scrollPositions(page);
  await page.keyboard.press("Enter");
  return { before, pressed };
}

/** The focus Cancel lost is on `target`, not on the body, and the list and the window are where
 *  they were before the press (`before`). */
async function expectCancelHandoff(page: Page, before: InboxScroll, target: Locator, name: string) {
  await expectHandoff(target, name);
  await afterPress(page);
  const after = await scrollPositions(page);
  expect(after, "the hand-off scrolls neither the list nor the window").toEqual(before);
}

// While the reader changes an answer, the column keeps the row it is in after the list drops
// it. Their own Cancel ends that keep and takes the row away, so the focus goes on as from any
// press of theirs that takes its item.
// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back and redraw.
test("Cancel of Change answer pressed from the keyboard in a row the column keeps after the list dropped it hands the focus on", async ({
  page,
}) => {
  const { askId, box, form, moveToInbox, thread } = await openDismissedThreadChange(page);
  // Move to Inbox through the real API, as another page of the reader's would: Done then lists
  // the ask under its own id, and the thread's row leaves the list.
  await dismissInbox({ restore: true, threads: [thread] });
  await expect(listedRow(page, askId), "Done lists the ask under its own id").toHaveCount(1);
  await expect(listedRow(page, thread), "the thread's row leaves the list").toHaveCount(0);
  await expect(form, "the column keeps the change form of the dropped row").toBeVisible();
  await expect(box).toHaveValue(CHANGED_WORDS);
  await expect(moveToInbox, "the kept row draws no Move to Inbox").toHaveCount(0);
  const { before, pressed } = await pressCancel(form);

  await expect(form).toHaveCount(0);
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(askId);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expectCancelHandoff(page, before, listedRow(page, askId), "the row the column moved to");
});

// The same Cancel on a row the list still holds closes only the form, and Done draws the thread
// again in place of the ask's card: the row stays, and the focus goes to the card's Change answer.
// SLOW(>=2s): seed an answered ask, open its change in Done and wait for the redraw.
test("Cancel of Change answer pressed from the keyboard in a listed Done row whose thread stays dismissed hands the focus on", async ({
  page,
}) => {
  const { card, form, moveToInbox, thread } = await openDismissedThreadChange(page);
  const { before, pressed } = await pressCancel(form);

  await expect(form).toHaveCount(0);
  await expect(card, "the row stays in the column").toHaveCount(1);
  await expect(listedRow(page, thread)).toHaveCount(1);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", thread);
  await expect(moveToInbox).toHaveCount(1);
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expectCancelHandoff(
    page,
    before,
    card.locator("[data-ask-change-answer]"),
    "the card's Change answer"
  );
});
