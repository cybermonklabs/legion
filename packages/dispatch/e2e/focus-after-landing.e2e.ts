/**
 * The real Dispatch server supplies the Inbox rows and answers the writes that change them.
 * The harness holds each write so Chromium can check focus before and after the answer,
 * without replacing the server's reads or writes with recorded answers.
 *
 * @stack real each row holds a real write's answer and the read it brings, and reads where the
 * focus lands once that read takes the row away
 */
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createIssue,
  createProject,
  dismissInbox,
  getAsk,
  getIssue,
  patchIssue,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import { row } from "./dismissed-view";
import { listOf, listTrigger, pickFromList } from "./filters";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
  untilRoutesSeeRequests,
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
  selectRow,
} from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { answerTo, pendingWrites, runClockUntil } from "./keyed-writes";
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";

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

/** The list's scroll and the window's, which a hand-off leaves where they were. */
interface InboxScroll {
  readonly list: number;
  readonly window: number;
}

function scrollPositions(page: Page): Promise<InboxScroll> {
  return inboxList(page).evaluate((list) => ({ list: list.scrollTop, window: window.scrollY }));
}

/** Where the reader changes the answer of an ask whose thread holds the session's reply: in Done,
 *  once they dismissed that thread, or in the Inbox, which lists the thread beside an open ask. */
type ChangeIn = "done" | "inbox";

/** The ask's answer write, which Save answer and a kept Save's Retry send: the request as
 *  `pressAndRead` holds it, and its path. */
function answerWrite(askId: string) {
  const pathname = `/api/v1/asks/${askId}/answer`;
  return { method: "POST", path: new RegExp(`${pathname}$`), pathname };
}

/** A change of the answer of an ask, opened on its thread's row (`openThreadChange`). */
interface ThreadChange {
  readonly askId: string;
  readonly at: ChangeIn;
  readonly box: Locator;
  readonly cancel: Locator;
  readonly card: Locator;
  readonly form: Locator;
  readonly issue: string;
  readonly movesTo: string;
  readonly moveToInbox: Locator;
  readonly save: Locator;
  readonly thread: string;
}

/** Dismisses the reader's threads on `issue` through the real API, as another page of theirs
 *  would: the ask's one thread there leaves the Inbox for Done. */
async function dismissThreadsOf(issue: string) {
  const { dismissed } = await dismissInbox({ dismiss_through: new Date().toISOString(), issue });
  expect(dismissed, "the dismissal takes the ask's one thread out of the Inbox").toBe(1);
}

/**
 * An ask the reader answered, with the session's reply in its thread, listed under the thread's
 * row id: in Done once the reader dismissed the thread, or in the Inbox beside an open ask. Opens
 * the thread's row, presses its Change answer from the keyboard (`pressThreadChange`) and types
 * into the change form's box. Answers the ask, the change form, its box, Save answer and Cancel,
 * the thread's card, which the reading column draws again in place of the ask's card once the
 * change ends, the column's Move to Inbox, the thread's row id, and the row the column moves to
 * once the thread's row has gone (`keepChange`): in Done the ask's own, which Done lists once the
 * thread is back in the Inbox, and in the Inbox the open ask.
 */
async function openThreadChange(page: Page, at: ChangeIn): Promise<ThreadChange> {
  await seedProject();
  const next = at === "inbox" ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  const askId = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const thread = replyRowId(askId);
  if (at === "done") await dismissThreadsOf(issue.key);
  await page.goto(at === "done" ? DONE : "/");
  await expect(row(page, thread), "the list holds the ask under its thread").toHaveCount(1);
  await expect(row(page, askId)).toHaveCount(0);
  const form = await pressThreadChange(page, at, askId);
  const box = form.getByLabel("Your answer");
  await box.fill(CHANGED_WORDS);
  await expect(box).toHaveValue(CHANGED_WORDS);
  const moveToInbox = inboxPane(page).getByRole("button", { name: /^Move to Inbox/ });
  await expect(
    moveToInbox,
    "the column shows Done's dismissed thread with its Move to Inbox, and no Inbox row has one"
  ).toHaveCount(at === "done" ? 1 : 0);
  return {
    askId,
    at,
    box,
    cancel: form.getByRole("button", { exact: true, name: "Cancel" }),
    card: inboxPane(page).locator(`[data-inbox-thread="${askId}"]`),
    form,
    issue: issue.key,
    movesTo: next?.ask.id ?? askId,
    moveToInbox,
    save: form.getByRole("button", { exact: true, name: "Save answer" }),
    thread,
  };
}

/** Presses Change answer of the ask `askId`'s thread from the keyboard: in Done its row's own, in
 *  the Inbox its card's, in the column of the row the pointer opens and then leaves. Answers the
 *  change form once it offers Save answer. */
async function pressThreadChange(page: Page, at: ChangeIn, askId: string): Promise<Locator> {
  const thread = replyRowId(askId);
  if (at === "done") {
    await row(page, thread).locator(`button[data-done-change="${askId}"]`).press("Enter");
  } else {
    await selectRow(page, thread);
    // Off the row, which the Inbox keeps drawn under the pointer after the list drops it.
    await page.mouse.move(0, 0);
    await inboxPane(page)
      .locator(`[data-inbox-thread="${askId}"] [data-ask-change-answer]`)
      .press("Enter");
  }
  const form = inboxPane(page).locator(`form[data-ask-answer-form="${askId}"]`);
  await expect(form.getByRole("button", { exact: true, name: "Save answer" })).toBeVisible();
  return form;
}

/**
 * Another page of the reader's moves the thread of `change` through the real API: in Done back
 * into the Inbox, after which Done lists the ask under its own id, and in the Inbox out of it. The
 * thread's row leaves the list, and the column keeps the change form with its words.
 */
async function keepChange(page: Page, change: ThreadChange) {
  const { askId, at, box, form, issue, moveToInbox, thread } = change;
  if (at === "done") await dismissInbox({ restore: true, threads: [thread] });
  else await dismissThreadsOf(issue);
  await expect(
    row(page, askId),
    "Done lists the ask under its own id, and the Inbox lists no answered ask"
  ).toHaveCount(at === "done" ? 1 : 0);
  await expect(row(page, thread), "the thread's row leaves the list").toHaveCount(0);
  await expect(form, "the column keeps the change form of the dropped row").toBeVisible();
  await expect(box).toHaveValue(CHANGED_WORDS);
  await expect(moveToInbox, "the kept row draws no Move to Inbox").toHaveCount(0);
}

/** When Save answer of a change takes the focus: while the change's row is still listed, or once
 *  the column keeps it. */
type SaveFocused = "listed" | "kept";

/**
 * An open ask's own row in the Inbox, listed above another open ask, which another page of the
 * reader's answers through the real API while the Inbox's read is held: the card's own read of the
 * ask lands first, so the listed row draws the answer and its Change answer. Presses that Change
 * answer from the keyboard and types into the change form's box while the row is listed, and puts
 * the focus on Save answer then (`listed`), or leaves it in the box (`kept`). Then lets the held
 * read land, which leaves the answered ask out, and the column keeps the change form with its
 * words and the focus. Answers the ask, the form, its Save answer and the open ask the column moves
 * to once the row has gone.
 */
async function keepAskChange(
  page: Page,
  saveFocused: SaveFocused
): Promise<Pick<ThreadChange, "askId" | "form" | "movesTo" | "save">> {
  await seedProject();
  const next = await seedAsk("Replay mirror", "Which mirror?");
  const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
  await page.goto("/");
  await selectRow(page, ask.id);
  // Off the row, which the Inbox keeps drawn under the pointer after the list drops it.
  await page.mouse.move(0, 0);
  const form = inboxPane(page).locator(`form[data-ask-answer-form="${ask.id}"]`);
  const box = form.getByLabel("Your answer");
  const save = form.getByRole("button", { exact: true, name: "Save answer" });
  const read = await holdRequests(page, "GET", /\/api\/v1\/inbox(?:\?|$)/);
  try {
    await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Ship it." });
    await inboxPane(page)
      .locator(`[data-ask-record="${ask.id}"] [data-ask-change-answer]`)
      .press("Enter");
    await box.fill(CHANGED_WORDS);
    if (saveFocused === "listed") await save.focus();
    await expect(row(page, ask.id), "the held read still lists the answered ask").toHaveCount(1);
  } finally {
    await read.release();
  }
  await expect(row(page, ask.id), "the read leaves the answered ask out").toHaveCount(0);
  await expect(form, "the column keeps the change form of the dropped row").toBeVisible();
  await expect(box).toHaveValue(CHANGED_WORDS);
  await expect(
    saveFocused === "listed" ? save : box,
    "the focus stays where it was through the keep"
  ).toBeFocused();
  return { askId: ask.id, form, movesTo: next.ask.id, save };
}

/** The words the reader types into an open ask's answer box and never sends. */
const UNSENT_WORDS = "Ship it after the freeze.";

/**
 * An open ask's own row in the Inbox, listed above another open ask, into whose answer box the
 * reader types words they do not send, and which another page of theirs then answers through the
 * real API: the read leaves the answered ask out, and the column keeps its row for those words,
 * drawn under the answer with its Change answer. Presses that Change answer from the keyboard and
 * types into the change form's box. Answers the ask, the form and its Save answer.
 */
async function keepAskDraftChange(
  page: Page
): Promise<Pick<ThreadChange, "askId" | "form" | "save">> {
  await seedProject();
  await seedAsk("Replay mirror", "Which mirror?");
  const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
  await page.goto("/");
  const card = await askCard(page, ask.id);
  // Off the row, which the Inbox keeps drawn under the pointer after the list drops it.
  await page.mouse.move(0, 0);
  await card.getByLabel("Your answer").fill(UNSENT_WORDS);
  await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Ship it." });
  await expect(row(page, ask.id), "the read leaves the answered ask out").toHaveCount(0);
  const pane = inboxPane(page);
  await expect(
    pane.getByTestId("ask-unsent-answer"),
    "the column keeps the row for the unsent words"
  ).toContainText(UNSENT_WORDS);
  await pane.locator(`[data-ask-record="${ask.id}"] [data-ask-change-answer]`).press("Enter");
  const form = pane.locator(`form[data-ask-answer-form="${ask.id}"]`);
  await form.getByLabel("Your answer").fill(CHANGED_WORDS);
  return {
    askId: ask.id,
    form,
    save: form.getByRole("button", { exact: true, name: "Save answer" }),
  };
}

/** A press `pressAndRead` made: the list's and the window's scroll from just before it, and
 *  whether the pressed control is still in the page. */
interface Pressed {
  readonly before: InboxScroll;
  readonly connected: () => Promise<boolean>;
}

/** Presses `control` from the keyboard. With `write`, the press sends that write, held until the
 *  focus is read on the control and `beforeRelease` has run (`pressAndRelease`). */
async function pressAndRead(
  control: Locator,
  write?: { method: string; path: RegExp; beforeRelease?: () => Promise<unknown> }
): Promise<Pressed> {
  const page = control.page();
  const pressed = await captureControl(control, "the pressed control");
  await pressed.focus();
  await expect(control).toBeFocused();
  const before = await scrollPositions(page);
  if (write === undefined) await page.keyboard.press("Enter");
  else {
    await pressAndRelease(control, write.method, write.path, {
      beforeRelease: write.beforeRelease,
    });
  }
  return { before, connected: () => pressed.evaluate((node) => node.isConnected) };
}

/** The focus the press lost is on `target`, not on the body, and the list and the window are where
 *  they were before the press (`before`). */
async function expectHandoffInPlace(
  page: Page,
  before: InboxScroll,
  target: Locator,
  name: string
) {
  await expectHandoff(target, name);
  await afterPress(page);
  const after = await scrollPositions(page);
  expect(after, "the hand-off scrolls neither the list nor the window").toEqual(before);
}

/** The press ended `change`, and the row the column kept went with its form: the focus the pressed
 *  control lost is on the row `change.movesTo`, or with `to` on the reading pane's scroller, with
 *  nothing scrolled, and the column moved to that row, which the address names. */
async function expectMovedOn(
  page: Page,
  change: Pick<ThreadChange, "form" | "movesTo">,
  { before, connected }: Pressed,
  to: "row" | "scroller" = "row"
) {
  await expect(change.form).toHaveCount(0);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    to === "row" ? row(page, change.movesTo) : paneScroller(page),
    to === "row" ? "the row the column moved to" : "the reading pane scroller of the row moved to"
  );
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(change.movesTo);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", change.movesTo);
}

/** Below the column's width, the reading view moved on to the row `id`, which the address names
 *  beside what it `keeps`, and the focus is on that row's scroller. The page says no row left. */
async function expectViewMovedOn(page: Page, id: string, keeps: Record<string, string>) {
  await expect
    .poll(() => Object.fromEntries(new URL(page.url()).searchParams), {
      message: "the address names the next row",
    })
    .toEqual({ ...keeps, item: id });
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", id);
  await expectHandoff(paneScroller(page), "the next row's reading pane scroller");
  await expect(page.getByText(/^This item left /)).toHaveCount(0);
}

/** Dispatch recorded the words typed into the change form as the ask's answer. */
async function expectSaved(askId: string) {
  await expect.poll(async () => (await getAsk(askId)).ask.answer?.text).toBe(CHANGED_WORDS);
}

/** The change's Save dismissed the reader's thread again, as any answer of theirs does, so Done
 *  lists the ask under the thread's id once more: the row its change moves to in the end. */
async function movedBackUnderThread(page: Page, change: ThreadChange): Promise<ThreadChange> {
  await expect(row(page, change.thread), "Done lists the ask under its thread again").toHaveCount(
    1
  );
  return { ...change, movesTo: change.thread };
}

// While the reader changes an answer, the column keeps the row it is in after the list drops
// it. Their own Cancel ends that keep and takes the row away, so the focus goes on as from any
// press of theirs that takes its item.
// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back and redraw.
test("Cancel of Change answer pressed from the keyboard in a row the column keeps after the list dropped it hands the focus on", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  await expectMovedOn(page, change, await pressAndRead(change.cancel));
});

// The same Cancel on a row the list still holds closes only the form, and Done draws the thread
// again in place of the ask's card: the row stays, and the focus goes to the card's Change answer.
// SLOW(>=2s): seed an answered ask, open its change in Done and wait for the redraw.
test("Cancel of Change answer pressed from the keyboard in a listed Done row whose thread stays dismissed hands the focus on", async ({
  page,
}) => {
  const { cancel, card, form, moveToInbox, thread } = await openThreadChange(page, "done");
  const { before, connected } = await pressAndRead(cancel);

  await expect(form).toHaveCount(0);
  await expect(card, "the row stays in the column").toHaveCount(1);
  await expect(row(page, thread)).toHaveCount(1);
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", thread);
  await expect(moveToInbox).toHaveCount(1);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    card.locator("[data-ask-change-answer]"),
    "the card's Change answer"
  );
});

// Their Save of the change ends the keep as their Cancel does, once it lands, and the read after
// it lists the ask under its thread again: the column and the focus follow it to that row.
// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back and wait for the
// real Save and redraw.
test("Save answer of Change answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  const pressed = await pressAndRead(change.save, answerWrite(change.askId));
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

// In the Inbox the column keeps an answered ask's thread row the same way while its answer
// changes, and a key's press that takes a thread item hands the focus to the row now at its place.
// SLOW(>=2s): seed an answered ask's thread beside an open ask, open its change, dismiss the thread
// elsewhere and wait for the real Save and redraw.
test("Save answer of Change answer pressed from the keyboard in an Inbox thread row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  const change = await openThreadChange(page, "inbox");
  await keepChange(page, change);
  await expectMovedOn(page, change, await pressAndRead(change.save, answerWrite(change.askId)));
  await expectSaved(change.askId);
});

for (const saveFocused of ["listed", "kept"] as const) {
  const when = saveFocused === "listed" ? "while its row was listed" : "once the row is kept";
  // An open ask's own row draws Change answer too, once another page of the reader's answered it
  // and the card's read of the ask landed before the Inbox's read, which then drops the row: the
  // column keeps it while the answer changes, as it keeps a thread's. The item a key's press takes
  // away is an ask whenever Save answer took the focus, so the focus goes to the next item's
  // scroller.
  // SLOW(>=2s): seed two open asks, answer one elsewhere under a held Inbox read, open its change,
  // let the read drop the row and wait for the real Save and redraw.
  test(`Save answer of Change answer focused ${when} and pressed from the keyboard in an Inbox ask row the column keeps after the list dropped it hands the focus on once its write lands`, async ({
    page,
  }) => {
    const change = await keepAskChange(page, saveFocused);
    const pressed = await pressAndRead(change.save, answerWrite(change.askId));
    await expectMovedOn(page, change, pressed, "scroller");
    await expectSaved(change.askId);
  });
}

// The column keeps an open ask's row for the words the reader was writing when another page of
// theirs answered it, until they pick another row, so their change of that answer saved there
// leaves the row in the column, and the focus the closed form took goes to the row's scroller.
// SLOW(>=2s): seed two open asks, type into one, answer it elsewhere, open its change and wait for
// the real Save and redraw.
test("Save answer of Change answer pressed from the keyboard in an Inbox ask row the column keeps for its unsent answer after the list dropped it hands the focus to the row's scroller once its write lands", async ({
  page,
}) => {
  const { askId, form, save } = await keepAskDraftChange(page);
  const { before, connected } = await pressAndRead(save, answerWrite(askId));
  await expect(form).toHaveCount(0);
  expect(await connected()).toBe(false);
  await expectHandoffInPlace(
    page,
    before,
    paneScroller(page),
    "the kept row's reading pane scroller"
  );
  await expect(
    inboxPane(page).locator(`[data-ask-record="${askId}"]`),
    "the column still shows the kept row"
  ).toBeVisible();
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(askId);
  await expect(row(page, askId)).toHaveCount(0);
  await expectSaved(askId);
});

// A refusal of their Save that closes the form ends the change by that Save's press, as its
// landing would: here another session of theirs changed the answer while the Save was out. That
// answer dismisses their thread again, so Done lists the ask under the thread's id once more, and
// the column and the focus follow it there.
// SLOW(>=2s): seed an answered ask, open its change in Done, move its thread back, change the
// answer elsewhere and wait for the real refusal and redraw.
test("Save answer of Change answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once Dispatch refuses it for an answer changed elsewhere", async ({
  page,
}) => {
  const change = await openThreadChange(page, "done");
  await keepChange(page, change);
  const answer = answerWrite(change.askId);
  const refusal = answerTo(page, answer.method, answer.pathname);
  const pressed = await pressAndRead(change.save, {
    ...answer,
    beforeRelease: async () => {
      const { ask } = await getAsk(change.askId);
      await answerAsk(change.askId, {
        expected_answer_at: ask.answer?.at,
        expected_edited_at: null,
        selected: ["Hold"],
      });
    },
  });
  const refused = await refusal;
  expect(refused.status()).toBe(409);
  expect(await refused.json()).toMatchObject({ code: "ASK_ANSWER_CHANGED" });
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
});

// A Save still out when the page reloads, pressed longer ago than the page makes one again on its
// own, comes back as a kept write of the ask, which the change form, opened again, offers to Retry.
// That Retry is the reader's own act, as the Save was, and ends the change once it lands; the read
// after it lists the ask under its thread again.
// SLOW(>=2s): a Save the network loses, run past the resume window on the page's clock, a reload,
// the change opened and kept again, and the real Retry and redraw.
test("Retry of a kept Save answer pressed from the keyboard in a Done row the column keeps after the list dropped it hands the focus on once its write lands", async ({
  page,
}) => {
  // The Save ages on the page's own clock, which jumps past the resume window rather than
  // spending it: installed before the page's first load, so the reload reads the same clock.
  await page.clock.install();
  const change = await openThreadChange(page, "done");
  const answer = answerWrite(change.askId);
  let tried = 0;
  const lost = (route: Route) => {
    tried += 1;
    return route.abort("failed");
  };
  await page.route(answer.path, lost);
  await untilRoutesSeeRequests(page);
  await change.save.press("Enter");
  await expect.poll(() => tried, { message: "the network lost the Save" }).toBeGreaterThan(0);
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1);
  await page.reload();
  await pressThreadChange(page, "done", change.askId);
  const retry = change.form.getByRole("button", { exact: true, name: "Retry" });
  await expect(change.form, "the change form opened again says the Save is kept").toContainText(
    "Dispatch has not confirmed your answer"
  );
  await expect(retry, "the change form opened again offers the kept Save's Retry").toBeVisible();
  await page.unroute(answer.path, lost);
  await change.box.fill(CHANGED_WORDS);
  await keepChange(page, change);
  const pressed = await pressAndRead(retry);
  await expectMovedOn(page, await movedBackUnderThread(page, change), pressed);
  await expectSaved(change.askId);
});

for (const end of ["Cancel", "Save answer"] as const) {
  const lands = end === "Cancel" ? "" : " once its write lands";
  // Below the column's width the reading view keeps the row as the column does, and the reader's
  // own end of the change hands the view on to the next row, as their write that takes a row does.
  // A Save's read lists the ask under its thread again, and the view follows it there.
  // SLOW(>=2s): seed an answered ask, open its change in Done's reading view, move its thread back
  // and redraw.
  test(`below 1280 px ${end} of Change answer pressed from the keyboard in a Done row the reading view keeps after the list dropped it moves the view to the next row and hands the focus to its scroller${lands}`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1024 });
    const change = await openThreadChange(page, "done");
    await keepChange(page, change);
    if (end === "Cancel") {
      await pressAndRead(change.cancel);
      await expectViewMovedOn(page, change.movesTo, { show: "done" });
      return;
    }
    await pressAndRead(change.save, answerWrite(change.askId));
    const { movesTo } = await movedBackUnderThread(page, change);
    await expectViewMovedOn(page, movesTo, { show: "done" });
    await expectSaved(change.askId);
  });
}

// The reader's question back hands the turn to the asker, which takes the open row out of Blocked
// on you by their own act: the view goes on to the next row rather than back to the list.
// SLOW(>=2s): seed two asks, open one in Blocked on you and wait for the real question back.
test("below 1280 px the reader's own question back from the keyboard in Blocked on you moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1024 });
  await seedProject();
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const next = await seedAsk("Replay mirror", "Which mirror?", options);
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?", options);
  await page.goto("/");
  await page.getByRole("button", { name: /^Blocked on you: 2 items/ }).click();
  await expect(page).toHaveURL(/\/\?section=needs-you$/);
  const card = await askCard(page, ask.id);
  await card.locator("[data-ask-answer]").fill("Which lease moves first?");
  const askBack = card.locator("[data-ask-action]");
  await expect(askBack, "no option is picked, so the action asks back").toHaveText("Ask back");
  await pressAndRelease(askBack, "POST", new RegExp(`/api/v1/issues/${issue.key}/comments$`));

  await expectViewMovedOn(page, next.ask.id, { section: "needs-you" });
});

// The reader's own Priority pick takes the open row out of the list's priority filter, though it
// stays in their Inbox: the view goes on to the next row of the filter.
// SLOW(>=2s): seed two asks on P1 issues, open one under the P1 filter and wait for the real pick.
test("below 1280 px the reader's own Priority pick that takes the open row out of the priority filter moves the view to the next row and hands the focus to its scroller", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1024 });
  await seedProject();
  const next = await seedAsk("Replay mirror", "Which mirror?");
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  for (const key of [next.issue.key, issue.key]) await patchIssue(key, { priority: 1 });
  await page.goto("/?priority=P1");
  await selectRow(page, ask.id);
  const picker = listTrigger(await headControls(page), `Priority of ${issue.key}`);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  await pickFromList(picker, "P2");

  await expectViewMovedOn(page, next.ask.id, { priority: "P1" });
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
});

// The pointer resting on the open row keeps it in the list past the reader's own Priority pick
// from the keyboard, which takes it out of the priority filter, so the row goes only once the
// pointer leaves, after the pick landed. It was the filter's last row, so the record of the landed
// pick is what makes its going the reader's own: the focus goes to the list's own stop.
// SLOW(>=2s): seed an ask on a P1 issue, open it under the P1 filter, hold and land the real pick,
// then move the pointer off.
test("at 1280 px the reader's own Priority pick that takes the open last row out of the priority filter while the pointer rests on it hands the focus to the Inbox list once the pointer leaves after the pick landed", async ({
  page,
}) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  await patchIssue(issue.key, { priority: 1 });
  await page.goto("/?priority=P1");
  // The click that opens the row leaves the pointer on it.
  await selectRow(page, ask.id);
  const picker = listTrigger(await headControls(page), `Priority of ${issue.key}`);
  await expect(picker).toHaveAccessibleName(`Priority of ${issue.key} P1`);
  const held = await holdRequests(page, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`));
  try {
    await picker.focus();
    await page.keyboard.press("ArrowDown");
    const search = listOf(picker).getByRole("combobox");
    await expect(search).toBeFocused();
    await search.pressSequentially("P2");
    await page.keyboard.press("Enter");
    await expect.poll(held.count, { message: "Enter sends one pick" }).toBe(1);
    await expect(pendingWrites(page).getByRole("status")).toHaveText("Saving 1 change…");
  } finally {
    await held.release();
  }
  await expect(pendingWrites(page), "the pick landed").toHaveCount(0);
  await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
  await expect(
    inboxRow(page, ask.id),
    "the pointer keeps the row the pick took out of the filter"
  ).toHaveCount(1);
  await expect(picker).toBeFocused();

  await page.mouse.move(0, 0);
  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  await expect(paneScroller(page)).toHaveCount(0);
  const name = "Inbox list";
  await expectHandoff(page.getByRole("region", { exact: true, name }), name);
});

// A Send of a thread's reply that the reader stopped offers Discard draft beside its Retry. Their
// press of it takes the stopped send and its draft away, and the focus goes to the box it was in.
// SLOW(>=2s): seed a comment thread, refuse its reply on the page's clock until the send stops, and
// discard it.
test("Discard draft of a stopped Send pressed from the keyboard in a listed Inbox comment thread at 1280 px hands the focus to the thread box's field", async ({
  page,
}) => {
  await seedProject();
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  const thread = await seedCommentThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  // A 5xx is no verdict, so the send is tried again under its key until it goes late on the page's
  // clock, which runs past the deadline (`runClockUntil`) rather than spending it.
  await page.route(`**/api/v1/issues/${issue.key}/comments`, (route) =>
    route.request().method() === "POST"
      ? route.fulfill({
          body: JSON.stringify({ code: "UNAVAILABLE", error: "Dispatch is down." }),
          contentType: "application/json",
          status: 500,
        })
      : route.fallback()
  );
  await page.clock.install();
  await page.goto("/");
  await selectRow(page, replyRowId(thread));
  const pane = inboxPane(page);
  const field = pane.getByRole("textbox", { name: "Reply" });
  await field.fill(CHANGED_WORDS);
  await pane.getByRole("button", { exact: true, name: "Send" }).press("Enter");
  const stop = pane.getByRole("button", { exact: true, name: "Stop trying" });
  await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
  await stop.press("Enter");
  const discard = pane.getByRole("button", { exact: true, name: "Discard draft" });
  const { before, connected } = await pressAndRead(discard);

  await expect(field).toHaveValue("");
  expect(await connected()).toBe(false);
  await expect(row(page, replyRowId(thread)), "the thread stays listed").toHaveCount(1);
  await expectHandoffInPlace(page, before, field, "the thread box's field");
});
