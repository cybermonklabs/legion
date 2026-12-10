/** @stack real a run of typing in a Dispatch box comes back in one step of the browser's own
 *  undo, as in a plain textarea in the same browser, also while a list beside the box changes,
 *  closes or opens again: the reference and slash lists it types through, and who its mentions
 *  name, while another box showing the same ask draft follows it, and while a read folds, hides
 *  or moves a node of the page between two keys. A picked reference, slash command, focused
 *  attachment append or Quote reply is a step of its own, and undo updates the saved draft. An
 *  attachment that arrives without focus leaves focus and native history alone. */
import { CONTROL } from "../web/src/components/control-names";
import { SHARED_DRAFT_GUARD_ATTRIBUTE } from "../web/src/features/conversation/shared-draft-guard";
import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import {
  agentGroupToggle,
  agentRow,
  listedSession,
  openAgents,
  seedUnreadReply,
  setLiveSessions,
  setSessionLive,
  toggleAgentGroup,
} from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  listMyReplies,
  markThreadRead,
  patchIssue,
  publishAgentStreamFrame,
  putAgentState,
  requestApproval,
} from "./api";
import { selectWords, startAskBack } from "./ask-card";
import { countOf, itemOf, waitingOf } from "./dashboard-support";
import { holdFirstRequest } from "./editor";
import { control, controlRow } from "./filters";
import { routeFloats, seedRefusedMove, updateBanner } from "./foot-floats";
import { askCard, inboxPane, paneScroller, selectRow } from "./inbox-pane";
import {
  asSession,
  COMPACT_VIEWPORT_WIDTH,
  holdReadMarks,
  openThread,
  replyRowId,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { viewportAt } from "./issue-page";
import { composerField, composerForm } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import {
  choiceButton,
  loadThreads,
  openRow,
  pickChoice,
  recordBox,
  threadRow,
} from "./issue-page-threads";
import { pickerRows, refPicker } from "./ref-picker";
import { holdPosts, pasteFile, pastePicture } from "./sends";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import {
  DOOR_ROWS,
  OFF_ISSUE_PERSON,
  QUERY,
  SESSION,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

/** Undo, in either platform's chord. */
const UNDO = "ControlOrMeta+z";

/** Where a box stands: its text and its selection. */
interface Reading {
  readonly end: number;
  readonly start: number;
  readonly value: string;
}

function reading(field: Locator): Promise<Reading> {
  return field.evaluate((node) => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return { end: node.selectionEnd, start: node.selectionStart, value: node.value };
  });
}

/** An edit of `[start, end)` that writes `text`. */
interface Edit {
  readonly end: number;
  readonly start: number;
  readonly text: string;
}

/** Runs `run` on a plain textarea, on a blank page no script touches, in a context of its own in
 *  the same browser, and closes that context after. */
async function withPlainTextarea<T>(
  browser: Browser,
  run: (field: Locator, page: Page) => Promise<T>
): Promise<T> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.setContent('<!doctype html><textarea id="plain"></textarea>');
    return await run(page.locator("#plain"), page);
  } finally {
    await context.close();
  }
}

/** `field` read now, then after each of `undos` undos. */
async function undoAndRead(field: Locator, undos: number): Promise<Reading[]> {
  const readings = [await reading(field)];
  for (let undo = 0; undo < undos; undo += 1) {
    await field.press(UNDO);
    readings.push(await reading(field));
  }
  return readings;
}

/** The keys `expectPlainUndo` presses: `abc` a key at a time, End, `Ze` a key at a time, then two
 *  undos, the box read after the typing and after each undo. */
async function typeAndUndo(field: Locator): Promise<Reading[]> {
  await field.focus();
  await field.pressSequentially("abc");
  await field.press("End");
  await field.pressSequentially("Ze");
  const typed = await reading(field);
  await field.press(UNDO);
  const once = await reading(field);
  await field.press(UNDO);
  return [typed, once, await reading(field)];
}

/** The same keys in a plain textarea, on a page no script touches, in the same browser. Chromium
 *  and WebKit end the run at End, so one undo takes back `Ze` and the second `abc`; Firefox keeps
 *  one run, so the first undo takes back all of it. Either way the second leaves the box empty. */
async function inPlainTextarea(browser: Browser): Promise<Reading[]> {
  return withPlainTextarea(browser, async (field) => {
    const readings = await typeAndUndo(field);
    expect([readings[0]?.value, readings[2]?.value]).toEqual(["abcZe", ""]);
    return readings;
  });
}

async function expectPlainUndo(browser: Browser, field: Locator): Promise<void> {
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const plain = await inPlainTextarea(browser);
  expect(await typeAndUndo(field)).toEqual(plain);
}

/** The edit a pick makes, made in a plain textarea on a blank page with no script of its own, in
 *  the same browser: `typed` a key at a time, then the browser's own `insertText` of `text` over
 *  `[start, end)`, then one undo, the box read after the edit and after the undo. */
async function plainEdit(browser: Browser, typed: string, edit: Edit): Promise<Reading[]> {
  return withPlainTextarea(browser, async (field) => {
    await field.pressSequentially(typed);
    await field.evaluate((node, { end, start, text }) => {
      if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      node.setSelectionRange(start, end);
      if (!node.ownerDocument.execCommand("insertText", false, text)) {
        throw new Error("The browser made no insertText edit");
      }
    }, edit);
    const edited = await reading(field);
    await field.press(UNDO);
    const undone = await reading(field);
    expect(undone.value).toBe(typed);
    return [edited, undone];
  });
}

function commentBox(page: Page): Locator {
  return page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { exact: true, name: "Comment" });
}

/** The Conversation's `New` marks that show. A card's mark stays on the page, hidden, once the
 *  read mark clears it (`ConversationCards`'s `UnreadMark`), so a count of every `New` counts it. */
function shownNewMarks(page: Page): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .getByText("New", { exact: true })
    .filter({ visible: true });
}

function liveComposer(page: Page): Locator {
  return page.getByTestId("agent-composer").locator("textarea");
}

/** One step of a row that types through a list: its edit, then what the row waits for the page
 *  to show before the next step. */
interface ListStep {
  /** How the step makes its edit: `keys` typed a key at a time (the default), pressed as one key
   *  (`press`), or written over the whole box as one edit (`fill`). */
  readonly by?: "fill" | "press";
  readonly keys: string;
  readonly until?: () => Promise<void>;
}

/** Makes `step`'s edit in `field`, as both boxes of a row make it. */
async function makeStep(field: Locator, { by, keys }: ListStep): Promise<void> {
  if (by === "press") await field.press(keys);
  else if (by === "fill") await field.fill(keys);
  else await field.pressSequentially(keys);
}

/** Opens `box` on its page in the shared world, empty. */
async function listBox(page: Page, box: "comment" | "agent live composer"): Promise<Locator> {
  const world = await seedWritingBoxes();
  await page.goto(
    box === "comment" ? `/issues/${world.host}/conversation` : `/agents/${SESSION.session_id}/live`
  );
  const field = box === "comment" ? commentBox(page) : liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  return field;
}

/** Types `steps` into `field`, each step's keys then its wait, and undoes `undos` times, once
 *  unless a row asks for more: the box read after the typing and after each undo, and how long
 *  each step's wait took. */
async function typeThroughList(
  field: Locator,
  steps: readonly ListStep[],
  undos = 1
): Promise<{ readonly pauses: readonly number[]; readonly readings: readonly Reading[] }> {
  await field.focus();
  const pauses: number[] = [];
  for (const step of steps) {
    await makeStep(field, step);
    const started = Date.now();
    await step.until?.();
    pauses.push(Date.now() - started);
  }
  return { pauses, readings: await undoAndRead(field, undos) };
}

/** The same steps in a plain textarea, on a page no script touches, in the same browser: each
 *  step's keys, then the pause its wait took in Dispatch, then `undos` undos, once unless a row
 *  asks for more, the box read after the typing and after each undo. */
async function plainThroughList(
  browser: Browser,
  steps: readonly ListStep[],
  pauses: readonly number[],
  undos = 1
): Promise<Reading[]> {
  return withPlainTextarea(browser, async (field, page) => {
    await field.focus();
    for (const [index, step] of steps.entries()) {
      await makeStep(field, step);
      // The plain box waits as long as Dispatch's list took to change after the same keys, so the
      // two boxes get the same keys and the same pauses, whatever an engine makes of a pause.
      await page.waitForTimeout(pauses[index] ?? 0);
    }
    return undoAndRead(field, undos);
  });
}

// React wrote a controlled textarea's defaultValue on every change, which replaced its text node.
// SLOW(>=2s): opens the issue's Conversation, then types and undoes in it and in a plain textarea.
test("comment: a typed run is one undo step, as in a plain textarea", async ({ browser, page }) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  await expectPlainUndo(browser, commentBox(page));
});

for (const pass of ["takes room", "releases room", "resizes with room"] as const) {
  // Firefox drops descendant textarea history when an ancestor's ::after appears or goes.
  // A resize unmarks and marks the column again; its spacer must remain present in that pass too.
  // SLOW(>=2s): opens the frame, types beside a real update banner, and compares native undo.
  test(`issue page composer: a typed run survives when its column ${pass} @firefox`, async ({
    browser,
    browserName,
    page,
  }) => {
    // Chromium ends a typed run whenever a node leaves the page, which the banner does when it
    // goes, whatever the clearance does; the clearance's own cause is Firefox's alone.
    test.skip(
      browserName !== "firefox",
      "Only Firefox drops the history with an ancestor's ::after"
    );
    const issue = await seedRefusedMove();
    const plain = (await inPlainTextarea(browser)).slice(0, 2);
    await withIssuePage(page.context(), "alice");
    await routeFloats(page, issue.key);
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = composerField(page);
    const column = page.getByTestId("issue-column");
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    await expect(updateBanner(page)).toHaveCount(0);
    await expect(column).not.toHaveAttribute(MARK_ATTRIBUTE);
    if (pass !== "takes room") {
      // The same build check as reloadWithBanner, without a navigation that would lose the box.
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      // A document column only takes `after` through footHeldAbove, above its sticky composer.
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    }
    // The reader is outside any room that a disappearing float would otherwise leave held.
    await page.evaluate(() => window.scrollTo(0, 0));
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
    await field.focus();
    await field.pressSequentially("abc");
    await field.press("End");
    await field.pressSequentially("Z");
    const content = await column.evaluate((box) => getComputedStyle(box, "::after").content);
    if (pass === "takes room") {
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    } else if (pass === "releases room") {
      // Dispatch the notice's own dismissal without a focus change splitting the typed run.
      await updateBanner(page)
        .getByRole("button", { name: "Dismiss update notice" })
        .dispatchEvent("click");
      await expect(updateBanner(page)).toHaveCount(0);
      await expect(column).not.toHaveAttribute(MARK_ATTRIBUTE);
    } else {
      const resize = await column.evaluateHandle((box, mark) => {
        const changes: (string | null)[] = [];
        const observer = new MutationObserver((records) => {
          changes.push(...records.map((record) => record.oldValue));
        });
        observer.observe(box, { attributeFilter: [mark], attributeOldValue: true });
        return { changes, observer };
      }, MARK_ATTRIBUTE);
      try {
        await page.setViewportSize({ height: 640, width: 1280 });
        // Both halves of the resize pass ran, even when the room's final height is unchanged.
        await expect
          .poll(() =>
            resize.evaluate(({ changes }) => changes.includes("after") && changes.includes(null))
          )
          .toBe(true);
        await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
      } finally {
        await resize.evaluate(({ observer }) => observer.disconnect());
        await resize.dispose();
      }
    }
    expect(await column.evaluate((box) => getComputedStyle(box, "::after").content)).toBe(content);
    if (pass !== "releases room") {
      await expect
        .poll(() =>
          column.evaluate(
            (box, property) => Number.parseFloat(box.style.getPropertyValue(property)) || 0,
            CLEARANCE_PROPERTY
          )
        )
        .toBeGreaterThan(0);
    }
    await expect(field).toBeFocused();
    await field.pressSequentially("e");
    const typed = await reading(field);
    await field.press(UNDO);
    expect([typed, await reading(field)]).toEqual(plain);
  });
}

// Send's own reason line, "Type a message first.", left the page at the first key.
// SLOW(>=2s): opens the Agents page's broadcast, then types and undoes in it and in a plain textarea.
test("broadcast: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto("/agents");
  await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
  const region = page.getByRole("region", { name: "Broadcast" });
  await expectPlainUndo(browser, region.getByRole("textbox", { name: "Broadcast message" }));
});

// The dialog's refusal line, "Say what needs to change.", left the page at the first key.
// SLOW(>=2s): opens Request changes on an approval request, then types and undoes in its reason.
test("approval reason: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await requestApproval(world.spec, {}, asSession(SESSION));
  await page.goto(`/issues/${world.host}`);
  await page.getByRole("button", { name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  await expectPlainUndo(browser, dialog.getByRole("textbox", { name: "Reason" }));
});

// `react-textarea-autosize` wrote a hidden textarea's value on every change to measure the box.
// SLOW(>=2s): opens the session's live view, then types and undoes in its composer.
test("agent live composer: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  await expectPlainUndo(browser, liveComposer(page));
});

// After a refused Send, the line under the box lost its reason's text node at the first key.
// SLOW(>=2s): opens the session's live view and presses Send with nothing typed before typing.
test("agent live composer: a typed run after a refused Send is one undo step", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const composer = page.getByTestId("agent-composer");
  await composer.getByRole("button", { exact: true, name: "Send" }).click({ force: true });
  await expect(composer.getByTestId("agent-composer-hint")).toHaveText("Type a message first.");
  await expectPlainUndo(browser, liveComposer(page));
});

// After a refused Send, the issue page line's reason line lost its words' Text node at the first
// key, and Chromium ended the run of typing there; each engine ends a run by its own rules.
// SLOW(>=2s): opens the issue page, presses its Send with nothing typed, then types and undoes.
test("issue page composer: a typed run after a refused Send is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${world.host}/conversation`);
  const field = composerField(page);
  await expect(field).toBeVisible();
  const form = composerForm(page);
  const send = form.getByRole("button", { exact: true, name: "Send" });
  await send.click({ force: true });
  const line = form.getByText("Type a message first.", { exact: true });
  await expect(line).toBeVisible();
  await expect(line).not.toHaveClass(/\bsr-only\b/);
  await expect(send).toHaveAccessibleDescription("Type a message first.");
  await expectPlainUndo(browser, field);
});

/** Why the open ask's Answer refuses an empty box while no option is picked. */
const EMPTY_ANSWER_REFUSAL = "Pick an option or write an answer.";
/** Why Ask back and Reply refuse an empty box. */
const EMPTY_DRAFT_REFUSAL = "Write something first.";
/** The options of the ask a row answers over options: none of them picked, Answer refuses any
 *  text that asks nothing. */
const ASK_OPTIONS = [{ label: "Ship" }, { label: "Hold" }];

/** An ask's box in the Inbox, empty, and the send under it, which refuses the box so. */
interface AskSend {
  /** The send: the card's split button's action, or the answered ask's Reply. */
  readonly button: Locator;
  /** What draws the box and the line under it: the ask's card, or the answered ask's thread. */
  readonly card: Locator;
  readonly field: Locator;
  /** Why the send refuses the empty box. */
  readonly reason: string;
}

/** Seeds one ask on an issue of its own and opens its box in the Inbox: the open ask's Answer
 *  over two options, which stays refused as the box fills, or over none, whose refusal the first
 *  key ends; its Ask back; or the Reply under an answered ask. */
async function askSend(
  page: Page,
  send: "Answer over options" | "free-text Answer" | "Ask back" | "Reply"
): Promise<AskSend> {
  const issue = await readIssue("Refused sends");
  if (send === "Reply") {
    const id = await seedAskThread(issue, "Ship the replay change?", "Shipping it tonight.");
    const thread = (await openThread(page, id)).getByTestId(`thread-${id}`);
    return {
      button: thread.getByRole("button", { exact: true, name: "Reply" }),
      card: thread,
      field: thread.getByRole("textbox", { exact: true, name: "Reply" }),
      reason: EMPTY_DRAFT_REFUSAL,
    };
  }
  const options = send === "Answer over options" ? ASK_OPTIONS : undefined;
  const ask = await createAsk(issue, { options, question: "Which way does it go?" }, asSession());
  await holdReadMarks(page);
  await page.goto("/");
  const card = await askCard(page, ask.id);
  await expect(card.locator("[data-ask-option]")).toHaveCount(options?.length ?? 0);
  if (send === "Ask back") await startAskBack(card);
  return {
    button: card.locator("[data-ask-action]"),
    card,
    field: card.locator("[data-ask-answer]"),
    reason: send === "Ask back" ? EMPTY_DRAFT_REFUSAL : EMPTY_ANSWER_REFUSAL,
  };
}

for (const send of ["Answer over options", "Ask back", "Reply"] as const) {
  // After a refused press, the line under the box left the page at the first key, and Chromium
  // ended the run of typing there. Over options Answer stays refused as the box fills, so the
  // line alone left; that key ends Ask back's and Reply's refusal as well. Each engine ends a run
  // of typing by its own rules.
  // SLOW(>=2s): opens the ask's box in the Inbox, presses its refused send, then types and undoes.
  test(`${send === "Reply" ? "ask reply" : "ask answer"}: a typed run after a refused ${send} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const { button, card, field, reason } = await askSend(page, send);
    await button.focus();
    await button.scrollIntoViewIfNeeded();
    await button.click({ force: true });
    await expect(button).toBeFocused();
    const line = card.getByText(reason, { exact: true });
    await expect(line).toBeVisible();
    await expect(line).not.toHaveClass(/\bsr-only\b/);
    await expectPlainUndo(browser, field);
  });
}

// Answer's own hidden reason left the page at the first key, which ends a free-text ask's
// refusal, and Chromium ended the run of typing there; each engine ends a run by its own rules.
// SLOW(>=2s): opens a free-text ask's box in the Inbox, then types and undoes in it.
test("ask answer: a typed run that ends a free-text Answer's refusal is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const { button, field, reason } = await askSend(page, "free-text Answer");
  await expect(button).toHaveAccessibleDescription(reason);
  await expectPlainUndo(browser, field);
});

/** The plain run of the shared-draft row: `abc` a key at a time, End, `Ze`, then two undos. */
const TYPED_RUN = [..."abc", "End", ..."Ze", UNDO, UNDO];

/** The run after it, which its deletions empty before typing resumes: `abc`, a Backspace for each
 *  letter, `x`, then four undos. Each deletion empties the draft's other box before it runs, and
 *  the last one empties the box typed in as well. */
const EMPTIED_RUN = [..."abc", "Backspace", "Backspace", "Backspace", "x", UNDO, UNDO, UNDO, UNDO];

/** Presses `key` in whatever holds the page's focus, moving no focus first: a character as typed,
 *  any other key as pressed. */
async function pressKey(page: Page, key: string): Promise<void> {
  if (key.length === 1) await page.keyboard.type(key);
  else await page.keyboard.press(key);
}

/** `keys` in a plain textarea, on a page no script touches, in the same browser, the box read
 *  after each key. */
async function plainKeys(browser: Browser, keys: readonly string[]): Promise<Reading[]> {
  return withPlainTextarea(browser, async (field, page) => {
    await field.focus();
    const readings: Reading[] = [];
    for (const key of keys) {
      await pressKey(page, key);
      readings.push(await reading(field));
    }
    return readings;
  });
}

// Each key typed in one box of an ask's draft wrote the value of the draft's other box, and
// Chromium ended the run of typing there; Firefox and WebKit keep the run, and their startup
// probe leaves the guard off, so this row is Chromium's alone. The guard (`shared-draft-guard.ts`)
// writes the other box inside a selection the box typed in cancels, and empties it before a
// deletion: a Chromium release that stops honoring either fails this row.
// SLOW(>=2s): opens the issue's Conversation beside its margin, then types, deletes and undoes a
// key at a time in the card's box and in a plain textarea.
test("ask answer shared with the margin: a typed run and a deletion to empty undo as in a plain textarea while the margin's box follows", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.setViewportSize(viewportAt(1440));
  await page.goto(`/issues/${world.host}/conversation`);
  const typed = page
    .locator(`[data-turn="ask:${world.ask}"]`)
    .getByTestId(`ask-${world.ask}`)
    .locator("[data-ask-answer]");
  const other = page
    .getByTestId("margin-sheet")
    .locator(`[data-margin-item="${world.ask}"][data-margin-section="needs-you"]`)
    .getByTestId(`ask-${world.ask}`)
    .locator("[data-ask-answer]");
  // One box on the Conversation's card and one on the margin's Needs you card, both shown and
  // empty, each registered under the ask's answer draft with the guard on.
  for (const box of [typed, other]) {
    await expect(box).toHaveCount(1);
    await expect(box).toBeVisible();
    await expect(box).toHaveValue("");
    await expect(box).toHaveAttribute(SHARED_DRAFT_GUARD_ATTRIBUTE, "on");
  }
  const keys = [...TYPED_RUN, ...EMPTIED_RUN];
  const plain = await plainKeys(browser, keys);
  await typed.focus();
  const steps: { focused: boolean; key: string; other: string; typed: Reading }[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    steps.push({
      focused: await typed.evaluate((node) => node.ownerDocument.activeElement === node),
      key,
      other: (await reading(other)).value,
      typed: await reading(typed),
    });
  }
  expect(steps.map((step) => step.typed)).toEqual(plain);
  // The margin's box held the draft after every key, and the focus never left the card's box.
  expect(steps.filter((step) => !step.focused || step.other !== step.typed.value)).toEqual([]);
});

for (const box of ["comment", "agent live composer"] as const) {
  for (const door of ["[[", "@", "#"] as const) {
    // A key that filtered the list's last row out took the row off the page and drew the note in
    // its place, and Chromium ended the run of typing at that key.
    // SLOW(>=2s): opens the box's page, types until its list empties, and undoes once.
    test(`${box}: a typed run through a ${door} list that empties is one undo step @webkit @firefox`, async ({
      browser,
      page,
    }) => {
      const field = await listBox(page, box);
      const list = refPicker(page);
      const steps: ListStep[] = [
        {
          keys: `${door}${QUERY}`,
          until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS[door]),
        },
        { by: "press", keys: "End" },
        {
          keys: "Z",
          until: async () => {
            await expect(list.getByRole("option")).toHaveCount(0);
            await expect(list.getByTestId("ref-picker-empty")).toBeVisible();
          },
        },
        { keys: "e" },
      ];
      const run = await typeThroughList(field, steps);
      expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
    });
  }

  // A list that closed took its rows and notes off the page, and Chromium ended the run of typing
  // at the key that closed it.
  // SLOW(>=2s): opens the box's page, types until its list closes and opens, and undoes once.
  test(`${box}: a typed run through a list that closes and opens again is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const steps: ListStep[] = [
      {
        keys: `@${QUERY}`,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]),
      },
      { by: "press", keys: "End" },
      // `@` keeps a space in its query, and the list shuts once nothing it lists matches it.
      { keys: " q", until: () => expect(list).toHaveCount(0) },
      {
        keys: ` #${QUERY}`,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]),
      },
    ];
    const run = await typeThroughList(field, steps);
    expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
  });
}

// A key that narrowed the `/` list took a command's row off the page, and the key that closed it
// took the list, and Chromium ended the run of typing at each.
// SLOW(>=2s): opens the live view with two commands, types until its list closes, and undoes.
test("agent live composer: a typed run through the / list as it narrows and closes is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await publishAgentStreamFrame(
    SESSION.session_id,
    {
      frames: [
        {
          commands: [
            { description: "Compact the context", name: "compact", source: "builtin" },
            { description: "Commit the staged changes", name: "commit", source: "builtin" },
          ],
          kind: "commands",
          seq: 1,
          v: 1,
        },
      ],
      session_id: SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  const steps: ListStep[] = [
    {
      keys: "/com",
      until: () => expect(list.getByRole("option")).toHaveText([/^\/compact/, /^\/commit/]),
    },
    { by: "press", keys: "End" },
    { keys: "p", until: () => expect(list.getByRole("option")).toHaveText([/^\/compact/]) },
    { keys: "Q", until: () => expect(list).toHaveCount(0) },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// The live view draws its session's turn state beside the composer only while each part applies:
// the note that the session reports no turns, the Stop control, and an answer's `writing…` line.
// The turn's start and end took those nodes off the page, and Chromium ended the run of typing in
// the composer at the key after each. The frames are the session's own, published between keys.
// SLOW(>=2s): opens the session's live view, starts and ends a turn between keys, undoes twice.
test("agent live composer: a typed run while the agent's turn starts and ends is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  const answer = (seq: number, id: string, text: string, streaming: boolean) => ({
    kind: "message",
    message: { at: 1_000 * seq, id, parts: [{ text, type: "text" }], role: "assistant", streaming },
    seq,
    v: 1,
  });
  // The session's conversation so far, which the live view replays before it draws its state.
  await publishAgentStreamFrame(
    SESSION.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "turn-ask",
            parts: [{ text: "Run the builds.", type: "text" }],
            role: "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
        answer(2, "turn-first", "Starting them now.", false),
      ],
      session_id: SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const composer = page.getByTestId("agent-composer");
  const stop = composer.getByRole("button", { exact: true, name: "Stop" });
  const writing = page.getByTestId("agent-message-running");
  const last = page.getByTestId("agent-message-assistant").last();
  await expect(last).toContainText("Starting them now.");
  // Before any turn frame, the composer says that the session reports no turns.
  await expect(page.getByTestId("agent-stop-unavailable")).toBeVisible();
  const steps: ListStep[] = [
    {
      keys: "abc",
      until: async () => {
        await publishAgentStreamFrame(SESSION.session_id, {
          kind: "turn",
          running: true,
          seq: 10,
          stoppable: true,
          turnId: "turn-1",
          v: 1,
        });
        await publishAgentStreamFrame(
          SESSION.session_id,
          answer(11, "turn-answer", "Checking", true)
        );
        await expect(stop).toBeVisible();
        await expect(writing).toBeVisible();
      },
    },
    {
      keys: "d",
      until: async () => {
        await publishAgentStreamFrame(
          SESSION.session_id,
          answer(12, "turn-answer", "Both pass.", false)
        );
        await publishAgentStreamFrame(SESSION.session_id, {
          kind: "turn",
          reason: "No turn is running.",
          running: false,
          seq: 13,
          stoppable: false,
          v: 1,
        });
        await expect(last).toContainText("Both pass.");
        await expect(stop).toBeHidden();
        await expect(writing).toBeHidden();
      },
    },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps, 2);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses, 2));
});

// Removing the last written mention took its target list off the page and split the native
// replacement group between the deletion and the next typed key.
// SLOW(>=2s): opens the issue's Conversation, replaces a written mention and undoes once.
test("comment: a typed run that replaces a written mention is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const field = await listBox(page, "comment");
  const targets = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("list", { name: "Mention targets" });
  const steps: ListStep[] = [
    {
      by: "fill",
      keys: `Ask ${SESSION_MENTION}`,
      until: () => expect(targets.getByRole("listitem")).toHaveCount(1),
    },
    { by: "press", keys: "ControlOrMeta+a" },
    { by: "press", keys: "Backspace", until: () => expect(targets).toHaveCount(0) },
    { keys: "x" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// Taking the first of two references out of the draft took its pill off the page once the pills
// read the draft again, and Chromium ended the run of typing there; each engine ends a run by its
// own rules. The run starts once both pills are drawn with their targets' answers.
// SLOW(>=2s): opens the issue's Conversation, takes one of two references out and undoes once.
test("comment: a typed run that takes one of two references out is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const pills = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("region", { name: "References" });
  // The issue's pill is named by its key, its status and its title once its summary is read.
  const issuePill = pills.getByRole("link", { name: new RegExp(`^${world.target}, `) });
  const sessionPill = pills.getByRole("link", { name: `@${SESSION.title}` });
  const steps: ListStep[] = [
    {
      by: "fill",
      keys: `${world.target}\n${SESSION_MENTION}`,
      until: async () => {
        await expect(pills.getByRole("link")).toHaveCount(2);
        await expect(issuePill).toBeVisible();
        await expect(sessionPill).toBeVisible();
      },
    },
    // The first line, the issue's key, selected whole.
    { by: "press", keys: "Control+Home" },
    { by: "press", keys: "Shift+End" },
    {
      by: "press",
      keys: "Backspace",
      until: async () => {
        await expect(pills.getByRole("link")).toHaveCount(1);
        await expect(sessionPill).toBeVisible();
      },
    },
    { keys: "x" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// A pill draws the words the draft wrote until its target answers, then the target's name after
// its status mark: the answer took the words' node out of the pill, and Chromium ended the run of
// typing at the key after it; each engine ends a run by its own rules. The answer is the server's
// own, held until the address is typed and let through between two keys.
// SLOW(>=2s): opens the issue's Conversation, types an issue's address while its summary is held,
// lets the summary through between two keys and undoes once.
test("comment: a typed run through a reference whose target answers between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  const address = `dispatch://${world.target}`;
  const answer = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(`**/api/v1/issues/${world.target}/summary`, async (route) => {
    asked += 1;
    await answer.promise;
    await route.continue();
  });
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const pill = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("region", { name: "References" })
    .getByRole("link");
  const steps: ListStep[] = [
    {
      keys: `See ${address}`,
      // An address needs no read to be a pill, which draws it as written while its summary waits.
      until: async () => {
        await expect(pill).toHaveAccessibleName(address);
        await expect.poll(() => asked).toBeGreaterThan(0);
      },
    },
    {
      keys: " now",
      // The issue's pill is named by its key, its status and its title once its summary is read.
      until: async () => {
        answer.resolve();
        await expect(pill).toHaveAccessibleName(new RegExp(`^${world.target}, `));
      },
    },
    { keys: " please" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// A stored reference's status mark swapped its shape's own nodes when its issue's status moved
// into another group, and Chromium ended the run of typing in the box below at the key after it;
// each engine ends a run by its own rules. The move is the server's own, written between two keys,
// from a group whose shape holds a part the next one lacks. The run starts once the read mark has
// cleared the Conversation's `New` marks, so the status move is the one change between two keys.
// SLOW(>=2s): opens the issue's Conversation over a comment citing another issue, waits out its
// read mark, moves that issue's status between two keys and undoes once.
test("comment: a typed run while a cited issue's status moves between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await patchIssue(world.target, { status: "in_progress" });
  const citing = await createComment(world.host, {
    body: `Blocked on dispatch://${world.target}.`,
  });
  // Alice has read nothing of the host, so the dwell on its newest card writes her read mark.
  const readMark = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname === `/api/v1/me/issues/${world.host}/state`
  );
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  // The cited issue is named by its key, its status and its title once its summary is read.
  const cited = page
    .locator(`[data-turn="comment:${citing.id}"]`)
    .getByRole("link", { name: new RegExp(`^${world.target}, `) });
  await expect(cited).toHaveAccessibleName(new RegExp(`^${world.target}, In progress, `));
  await readMark;
  await expect(shownNewMarks(page)).toHaveCount(0);
  const steps: ListStep[] = [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        await patchIssue(world.target, { status: "todo" });
        await expect(cited).toHaveAccessibleName(new RegExp(`^${world.target}, Todo, `));
      },
    },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// The read mark clears each unread card's `New` about a second after the Conversation is on
// screen: that took the marks off the page, and Chromium ended the run of typing in the box at
// the key after it; each engine ends a run by its own rules. The mark's write is the page's own,
// held until the run is under way and let through between two keys.
// SLOW(>=2s): opens the issue's Conversation with its cards unread, lets the read mark through
// between two keys and undoes once.
test("comment: a typed run while the Conversation's New marks clear is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  // Alice has read nothing of the host, whose cards the session and other people wrote.
  const world = await seedWritingBoxes();
  const { held } = await holdFirstRequest(page, /\/api\/v1\/me\/issues\/[^/]+\/state$/, {
    method: "PUT",
  });
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const marks = shownNewMarks(page);
  await expect(marks.first()).toBeVisible();
  const steps: ListStep[] = [
    {
      keys: "abc",
      until: async () => {
        await (await held).continue();
        await expect(marks).toHaveCount(0);
      },
    },
    { keys: "Ze" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// A picture a body embeds draws its version's bytes, and the reference it names in their place
// once those bytes fail: the failure took the picture's node out of the page, and Chromium ended
// the run of typing in the box below at the key after it; each engine ends a run by its own
// rules. The failure is the server's own answer for a version it does not hold, held until the
// run is under way and let through between two keys.
// SLOW(>=2s): opens the issue's Conversation over a comment embedding a picture whose bytes are
// held, lets their answer through between two keys and undoes once.
test("comment: a typed run while a body's picture fails between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  const slug = "absent-layout-png";
  const embedding = await createComment(world.host, {
    body: `![The absent layout](dispatch://${world.host}/artifact/${slug}@v1)`,
  });
  const answer = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(
    new RegExp(`/api/v1/issues/${world.host}/artifacts/${slug}/versions/1(\\?|$)`),
    async (route) => {
      asked += 1;
      await answer.promise;
      await route.continue();
    }
  );
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const pictures = page
    .locator(`[data-turn="comment:${embedding.id}"]`)
    .locator(`img[src*="/artifacts/${slug}/versions/1"]`);
  await expect.poll(() => pictures.count()).toBeGreaterThan(0);
  await expect.poll(() => asked).toBeGreaterThan(0);
  // Every picture of the version is off the page or hidden once its bytes have failed.
  const failed = () =>
    pictures.evaluateAll((drawn) => drawn.every((picture) => picture.closest("[hidden]") !== null));
  expect(await failed()).toBe(false);
  const steps: ListStep[] = [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        answer.resolve();
        await expect.poll(failed).toBe(true);
      },
    },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

for (const box of ["comment", "agent live composer"] as const) {
  // A pick was a write of the box's value, which the browser's undo cannot take back.
  // SLOW(>=2s): opens the box's page, types a trigger, picks a person and undoes the pick.
  test(`${box}: a picked person is an undo step of its own`, async ({ page }) => {
    const world = await seedWritingBoxes();
    let field: Locator;
    if (box === "comment") {
      await page.goto(`/issues/${world.host}/conversation`);
      field = commentBox(page);
    } else {
      await page.goto(`/agents/${SESSION.session_id}/live`);
      field = liveComposer(page);
    }
    await expect(field).toBeVisible();
    const typed = `@${OFF_ISSUE_PERSON}`;
    await field.pressSequentially(typed);
    const row = refPicker(page)
      .locator('[data-ref-kind="person"]')
      .filter({ hasText: OFF_ISSUE_PERSON })
      .first();
    await row.click();
    await expect(field).toHaveValue(new RegExp(`dispatch://person/${OFF_ISSUE_PERSON}\\)`));
    const picked = await field.inputValue();
    await field.pressSequentially("next");
    await field.press(UNDO);
    await expect(field).toHaveValue(picked);
    await field.press(UNDO);
    await expect(field).toHaveValue(typed);
  });
}

// A pick wrote the composer's text from script, which the browser's undo cannot take back.
// SLOW(>=2s): opens the session's live view, types a command's start, picks it and undoes the pick.
test("agent live composer: a picked command is an undo step of its own", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await publishAgentStreamFrame(
    SESSION.session_id,
    {
      frames: [
        {
          commands: [{ description: "Compact the context", name: "compact", source: "builtin" }],
          kind: "commands",
          seq: 1,
          v: 1,
        },
      ],
      session_id: SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await field.pressSequentially("/com");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await list.getByRole("option", { name: /^\/compact/ }).click();
  await expect(field).toHaveValue("/compact ");
  const edited = await reading(field);
  await field.press(UNDO);
  const plain = await plainEdit(browser, "/com", { end: 4, start: 0, text: "/compact " });
  expect([edited, await reading(field)]).toEqual(plain);
});

// A mode pick dropped the typed `/name` from script, which the browser's undo cannot take back.
// SLOW(>=2s): opens the session's live view, types a mode's start, picks it with Enter and undoes.
test("agent live composer: a picked delivery mode is an undo step of its own", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  const mode = page.getByRole("combobox", { name: "Delivery mode" });
  await expect(mode).toHaveValue("steer");
  await field.pressSequentially("/bt");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await expect(list.getByRole("option")).toHaveText([/^BTW/]);
  await field.press("Enter");
  await expect(mode).toHaveValue("btw");
  await expect(field).toHaveValue("");
  const edited = await reading(field);
  await field.press(UNDO);
  const plain = await plainEdit(browser, "/bt", { end: 3, start: 0, text: "" });
  expect([edited, await reading(field)]).toEqual(plain);
});

for (const box of ["comment", "agent live composer", "ask answer", "ask reply"] as const) {
  // Native insertText, historyUndo and React's recognition of that undo differ by engine.
  // SLOW(>=2s): uploads to a real draft, compares native undo, then loads the saved draft again.
  test(`${box}: focused attachment undo survives reload @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const world = await seedWritingBoxes();
    if (box === "ask reply") {
      await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
    }
    const open = async () => {
      if (box === "agent live composer") {
        await page.goto(`/agents/${SESSION.session_id}/live`);
        return liveComposer(page);
      }
      if (box === "ask answer") {
        await page.goto("/");
        return (await askCard(page, world.ask)).locator("[data-ask-answer]");
      }
      await page.goto(`/issues/${world.host}/conversation`);
      if (box === "comment") return commentBox(page);
      const turn = page.locator(`[data-turn="ask:${world.ask}"]`);
      await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
      return turn.getByRole("textbox", { exact: true, name: "Reply" });
    };
    const field = await open();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const typed = "See these notes.";
    await field.pressSequentially(typed);
    const path =
      box === "agent live composer"
        ? `/api/v1/agents/${SESSION.session_id}/artifacts`
        : `/api/v1/issues/${world.host}/artifacts`;
    const held = await holdPosts(page, `**${path}`);
    // An agent's conversation refuses a Markdown document (`agentOwnsFilesOnly`) and takes a
    // picture, so the live composer uploads one, as the comment box does.
    const picture = box === "comment" || box === "agent live composer";
    const name = picture ? "undo-shot.png" : "undo-notes.md";
    const owner = box === "agent live composer" ? `agent/${SESSION.session_id}` : world.host;
    const reference = `dispatch://${owner}/artifact/${picture ? "undo-shot-png" : "undo-notes-md"}`;
    const added = picture ? `![${name}](${reference}@v1)` : reference;
    // The held upload lays a float over the Inbox's reading pane, so its scroller takes room and
    // gives it back; in Firefox an `::after` that came or went with that room dropped the undo.
    const pane = box === "ask answer" ? paneScroller(page) : undefined;
    const spacer = () =>
      pane?.evaluate((scroller) => getComputedStyle(scroller, "::after").content) ?? "";
    const before = await spacer();
    try {
      if (picture) await pastePicture(field, name);
      else await pasteFile(field, name, "Notes for the review.\n");
      await expect.poll(held.posts).toBe(1);
      await expect(field).toBeFocused();
      if (pane !== undefined) {
        await expect(pane).toHaveAttribute(MARK_ATTRIBUTE);
        expect(await spacer()).toBe(before);
      }
      // A native append undoes to its insertion point, not this earlier caret.
      await field.evaluate((node) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        node.setSelectionRange(2, 2);
      });
      held.release();
      await expect(field).toHaveValue(`${typed} ${added}`);
      if (pane !== undefined) {
        // Undo runs only after the pane has given its room back with its `::after` as it was.
        await expect(pane).not.toHaveAttribute(MARK_ATTRIBUTE);
        expect(await spacer()).toBe(before);
      }
      const edited = await reading(field);
      await field.press(UNDO);
      const undone = await reading(field);
      expect(undone.value).toBe(typed);
      const plain = await plainEdit(browser, typed, {
        end: typed.length,
        start: typed.length,
        text: ` ${added}`,
      });
      expect([edited, undone]).toEqual(plain);
      // This loads the actual saved draft, not a textarea whose DOM alone undid the append.
      await expect(await open()).toHaveValue(typed);
    } finally {
      held.release();
    }
  });
}

for (const focus of ["another control", "none"] as const) {
  // A background append must not enter another control's native history in any engine.
  // SLOW(>=2s): holds a real upload while focus leaves its box, then reloads its saved draft.
  test(`attachment: ${focus} keeps focus and undo @webkit @firefox`, async ({ page }) => {
    await seedWritingBoxes();
    await page.goto(`/agents/${SESSION.session_id}/live`);
    const field = liveComposer(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const held = await holdPosts(page, `**/api/v1/agents/${SESSION.session_id}/artifacts`);
    try {
      await field.focus();
      // A picture, since an agent's conversation refuses a Markdown document.
      await pastePicture(field, "background.png");
      await expect.poll(held.posts).toBe(1);
      const mode = page.getByRole("combobox", { name: "Delivery mode" });
      const modeBefore = await mode.inputValue();
      if (focus === "another control") await mode.focus();
      else await field.blur();
      const before = await page.evaluateHandle(() => {
        const snapshot = { active: document.activeElement, events: [] as string[] };
        const record = (event: Event) => snapshot.events.push(event.type);
        document.addEventListener("focusin", record);
        document.addEventListener("focusout", record);
        return snapshot;
      });
      held.release();
      const stored = `dispatch://agent/${SESSION.session_id}/artifact/background-png@v1`;
      const reference = `![background.png](${stored})`;
      await expect(field).toHaveValue(reference);
      expect(
        await before.evaluate((snapshot) => ({
          events: snapshot.events,
          sameFocus: snapshot.active === document.activeElement,
        }))
      ).toEqual({ events: [], sameFocus: true });
      await expect(mode).toHaveValue(modeBefore);
      await before.dispose();
      await field.focus();
      await field.press(UNDO);
      // The background append was a write of the draft and no edit of the box's own, so with no
      // typed run before it the undo takes nothing back.
      await expect(field).toHaveValue(reference);
      await page.reload();
      await expect(field).toHaveValue(reference);
    } finally {
      held.release();
    }
  });
}

/** What a quote row types before it quotes: words, then the white space the quote writes over. */
const BEFORE_QUOTE = "Ship it.  ";

/** A box Quote reply writes into, as a row reaches it. The quote is of `words`, the first text
 *  under `source` that holds them, and makes `edit` of BEFORE_QUOTE (`quoteEdit`): a blank line
 *  over the white space the typed words end with, then the quote and a blank line. */
interface QuoteBox {
  readonly edit: Edit;
  /** Draws the box on its page, after a reload too. */
  readonly open: () => Promise<Locator>;
  readonly source: Locator;
  /** The control that puts the box away with its draft kept, and opens it, where one does. */
  readonly toggle?: Locator;
  readonly words: string;
}

/** Seeds the world `box` is drawn in, and says how a row reaches the box and what it quotes. */
async function quoteBox(
  page: Page,
  box: "comment reply" | "ask reply" | "message reply" | "ask answer"
): Promise<QuoteBox> {
  const world = await seedWritingBoxes();
  // A box that holds a draft makes the page ask before it is left, and each row reloads it.
  page.on("dialog", (dialog) => void dialog.accept());
  const conversation = `/issues/${world.host}/conversation`;
  let reached: Omit<QuoteBox, "edit">;
  if (box === "comment reply") {
    const turn = page.locator(`[data-turn="comment:${world.comment}"]`);
    reached = {
      open: async () => {
        await page.goto(conversation);
        await turn.getByRole("button", { exact: true, name: "Expand thread" }).click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn,
      words: "A thread to answer.",
    };
  } else if (box === "ask reply") {
    const words = "Hold it a day.";
    const ask = await seedAskThread(world.host, "Which build ships first?", words);
    const turn = page.locator(`[data-turn="ask:${ask}"]`);
    const toggle = turn.getByRole("button", { exact: true, name: "Write a reply" });
    reached = {
      open: async () => {
        await page.goto(conversation);
        await toggle.click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn.locator("[data-ask-thread]"),
      toggle,
      words,
    };
  } else if (box === "message reply") {
    await withIssuePage(page.context(), "alice");
    const record = page.locator(`[data-thread-record="${world.message}"]`);
    reached = {
      open: async () => {
        await page.goto(`/issues/${world.host}/threads/${world.message}`);
        return record.locator('[data-thread-box="foot"] textarea');
      },
      source: record,
      words: "The session answers it.",
    };
  } else {
    reached = {
      open: async () => {
        await page.goto("/");
        return (await askCard(page, world.ask)).locator("[data-ask-answer]");
      },
      source: inboxPane(page).getByTestId(`ask-${world.ask}`).locator("[data-ask-question]"),
      words: "Which way does it go?",
    };
  }
  const start = BEFORE_QUOTE.trimEnd().length;
  const text = `\n\n> ${reached.words}\n\n`;
  return { ...reached, edit: { end: BEFORE_QUOTE.length, start, text } };
}

/** Quotes `words`, the first text under `source` that holds them, with `q`, the focus off every
 *  field as a reader's selection leaves it, and reads `field` once it holds `value` and the
 *  focus. */
async function quoteWords(
  page: Page,
  { source, words }: { readonly source: Locator; readonly words: string },
  field: Locator,
  value: string
): Promise<Reading> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
  await selectWords(source, words);
  await expect(page.locator("[data-selection-bar]")).toBeVisible();
  await page.keyboard.press("q");
  await expect(field).toHaveValue(value);
  await expect(field).toBeFocused();
  return reading(field);
}

for (const box of ["comment reply", "ask reply", "message reply", "ask answer"] as const) {
  // Native insertText, historyUndo and React's recognition of that undo differ by engine.
  // SLOW(>=2s): quotes twice into a real box, compares native undo, then loads its saved draft.
  test(`${box}: a quote after typed words is an undo step of its own @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const target = await quoteBox(page, box);
    const plain = await plainEdit(browser, BEFORE_QUOTE, target.edit);
    const quoted = BEFORE_QUOTE.trimEnd() + target.edit.text;
    const field = await target.open();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    await field.pressSequentially(BEFORE_QUOTE);
    const edited = await quoteWords(page, target, field, quoted);
    // A key typed after the quote is a step of its own.
    await field.pressSequentially("Z");
    await field.press(UNDO);
    await expect(field).toHaveValue(quoted);
    await field.press(UNDO);
    expect([edited, await reading(field)]).toEqual(plain);
    // The words typed before the quote are still in the box's history.
    await field.press(UNDO);
    const earlier = await field.inputValue();
    expect(earlier.length).toBeLessThan(BEFORE_QUOTE.length);
    expect(BEFORE_QUOTE.slice(0, earlier.length)).toBe(earlier);
    // An undo that follows the quote straight away reaches the saved draft, not the box alone.
    await field.fill("");
    await field.pressSequentially(BEFORE_QUOTE);
    const again = await quoteWords(page, target, field, quoted);
    await field.press(UNDO);
    expect([again, await reading(field)]).toEqual(plain);
    await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
  });
}

// Native insertText, historyUndo and React's recognition of that undo differ by engine.
// SLOW(>=2s): puts a typed reply away, opens its box with a quote, undoes, then loads the draft.
test("ask reply: a quote that opens the box is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const target = await quoteBox(page, "ask reply");
  const plain = await plainEdit(browser, BEFORE_QUOTE, target.edit);
  const field = await target.open();
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  await field.pressSequentially(BEFORE_QUOTE);
  await target.toggle?.click();
  await expect(field).toHaveCount(0);
  const edited = await quoteWords(page, target, field, BEFORE_QUOTE.trimEnd() + target.edit.text);
  await field.press(UNDO);
  expect([edited, await reading(field)]).toEqual(plain);
  await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
});

// Native insertText, historyUndo and React's recognition of that undo differ by engine.
// SLOW(>=2s): replies to a session's comment on the Conversation tab, quotes it, then undoes.
test("comment: a quote after a reply's prefilled mention is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  const agent = asSession(SESSION);
  const words = "Ready to ship.";
  await createComment(world.host, { body: words }, agent);
  // The reply's mention names the session by its live title, which the agents list brings after
  // the turns render, and a collapsed comment card shows no author. The session's message heads
  // its turn with that title from the same render the Reply button reads, so the press waits.
  await createMessage(world.host, { body: "Build is green." }, agent);
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const turns = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
  const message = turns.filter({ has: page.getByText("Build is green.", { exact: true }) });
  await expect(message).toContainText(SESSION.title);
  const source = turns.filter({ has: page.getByText(words, { exact: true }) });
  // Reply on a session's comment starts the docked composer's reply with the session's mention
  // (`replyPrefill`), and opens the card, whose own reply box stands down for that composer: a
  // quote of the comment's words then goes to the docked composer, after the mention.
  await source.getByRole("button", { name: "Reply" }).click();
  const prefill = `${SESSION_MENTION} `;
  await expect(field).toHaveValue(prefill);
  await expect(source.getByRole("button", { exact: true, name: "Collapse thread" })).toBeVisible();
  const text = `\n\n> ${words}\n\n`;
  const edited = await quoteWords(page, { source, words }, field, SESSION_MENTION + text);
  await field.press(UNDO);
  const undone = await reading(field);
  const plain = await plainEdit(browser, prefill, {
    end: prefill.length,
    start: SESSION_MENTION.length,
    text,
  });
  expect([edited, undone]).toEqual(plain);
});

// ---------------------------------------------------------------------------------------------
// A read between two keys. Chromium ends a box's run of typing whenever a node leaves the page
// between two keys, and a read takes nodes away with no press of the reader's: a thread's own
// read mark once it has dwelled, or another of the reader's sessions reading it. The page keeps
// each such node mounted and hidden (`components/kept.tsx`), and the Agents page holds its rows'
// node order while a box holds the focus (`AgentsPage.tsx`'s `WindowedList`). Each row types
// `abc`, End and `Z`, lets the read go, waits until the node is out of view, types `e` and undoes
// twice, against a plain textarea of the same browser given the same keys and pauses; each engine
// ends a run by its own rules.
// ---------------------------------------------------------------------------------------------

/** The page's read mark of one thread (`useMarkThreadRead`). */
const THREAD_READ = /\/api\/v1\/me\/threads\/[^/?]+\/read(?:\?|$)/;

/** The width the Inbox draws its reading column and its wide bar at. */
const WIDE = { height: 720, width: COMPACT_VIEWPORT_WIDTH };

/** Holds the page's first thread read mark, installed before the page loads. Answers a wait for
 *  the mark's route once the page has sent it, which the row lets through between two keys: a
 *  function, since an async function answering the promise itself would wait for it here. */
async function holdThreadRead(page: Page) {
  const { held } = await holdFirstRequest(page, THREAD_READ, { method: "PUT" });
  return () => held;
}

/** One issue on a project of its own, with the session that answers every seeded thread live. */
async function readIssue(title: string): Promise<string> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title })).key;
}

/** The unread rows `me/replies` lists for the reader, of `issue` where one is named. */
async function unreadRows(issue?: string) {
  const rows = await listMyReplies(
    issue === undefined ? { state: "unread" } : { issue, state: "unread" }
  );
  return rows.rows ?? [];
}

/** Fails the row unless `me/replies` lists each of `threads` unread for the reader: what decides
 *  the row's scope, a thread its read takes out of a list. */
async function expectUnread(threads: readonly string[], issue?: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const rows = await unreadRows(issue);
        return threads.every((thread) => rows.some((row) => row.thread_id === thread));
      },
      { message: `me/replies never listed ${threads.join(", ")} unread` }
    )
    .toBe(true);
}

/** What a read row's read takes out of view, and how. */
interface ReadScene {
  /** The box the keys go to. */
  readonly field: Locator;
  /** The node the read takes out of view, which is in view before the keys. */
  readonly target: Locator;
  /** Lets the read go: the page's held mark, or another session's read through the API. */
  readonly read: () => Promise<unknown>;
  /** Waits for what the page shows once the read has landed. */
  readonly landed?: () => Promise<void>;
  /** How the node stands once the read has landed: mounted and hidden, or moved by the list's
   *  order to a place no longer in view, its node still where it stood. */
  readonly kept: "hidden" | "moved";
}

/** The read row's run: `abc` a key at a time, End, `Z`, the read let go and waited out, `e`, two
 *  undos, against a plain textarea given the same keys and pauses. Once the read has landed the
 *  node is still in the page, as `kept` says. */
async function typeAcrossRead(browser: Browser, scene: ReadScene): Promise<void> {
  const { field, target } = scene;
  await expect(field).toBeVisible();
  await field.click();
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("");
  await expect(target.first(), "the node is not in view before the keys").toBeVisible();
  // The wait above found the node in view, so the handle taken is of that node, which the read's
  // landing then asks whether it is still on the page.
  const node = await target.first().elementHandle();
  if (node === null) throw new Error("the node is not in the page before the keys");
  const steps: ListStep[] = [
    { keys: "abc" },
    { by: "press", keys: "End" },
    {
      keys: "Z",
      until: async () => {
        await scene.read();
        await scene.landed?.();
        if (scene.kept === "hidden") {
          await expect(
            target.filter({ visible: true }),
            "the node is in view after the read"
          ).toHaveCount(0);
        }
        const stands = await node.evaluate((element) => ({
          connected: element.isConnected,
          hidden: element.closest("[hidden]") !== null,
        }));
        const shown = scene.kept === "hidden" ? "hidden" : "shown";
        expect(stands, `the node is not on the page and ${shown}`).toEqual({
          connected: true,
          hidden: scene.kept === "hidden",
        });
      },
    },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps, 2);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses, 2));
}

/** Three replies of one thread, oldest first: once the thread is read the oldest folds. */
const THREAD_REPLIES = [
  "Reply one: the replay goes back an hour.",
  "Reply two: then it gives up.",
  "Reply three: and says so in the log.",
] as const;

// A read reply left the shown list for the closed fold, which draws its replies only while it is
// open: the thread's read mark took the oldest reply's node off the page between two keys.
// Native textarea editing and undo: the read rows.
// SLOW(>=2s): seeds a thread of three unread replies, opens it in the Inbox's pane, types across
// its held read mark, undoes twice, then repeats the keys in a plain textarea.
test("inbox thread: a typed run while its read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const issue = await readIssue("Replay window");
  const [oldest, ...later] = THREAD_REPLIES;
  const root = await seedCommentThread(issue, "How far back does a replay go?", oldest);
  for (const body of later) await createComment(issue, { body, reply_to: root }, asSession());
  await expectUnread([root]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const pane = inboxPane(page);
  const target = pane.locator("[data-inbox-thread-turn]").filter({ hasText: oldest });
  await expect(target).toBeVisible();
  const route = await held();
  await typeAcrossRead(browser, {
    field: pane.getByRole("textbox", { name: "Reply" }),
    kept: "hidden",
    landed: () => expect(pane.getByRole("button", { name: "Show 1 earlier reply" })).toBeVisible(),
    read: () => route.continue(),
    target,
  });
});

// The same fold in an answered ask's thread: the ask's read took its oldest reply's node off the
// page between two keys. Native textarea editing and undo: the read rows.
// SLOW(>=2s): seeds an answered ask with three unread replies, opens it in the Inbox's pane,
// types across its held read mark, undoes twice, then repeats the keys in a plain textarea.
test("ask reply: a typed run while the ask's read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const issue = await readIssue("Replay change");
  const [oldest, ...later] = THREAD_REPLIES;
  const ask = await seedAskThread(issue, "Ship the replay change?", oldest);
  for (const body of later) await createComment(issue, { ask_id: ask, body }, asSession());
  await expectUnread([ask]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(ask));
  const thread = inboxPane(page).getByTestId(`thread-${ask}`);
  const target = thread.locator("[data-reply]").filter({ hasText: oldest });
  await expect(target).toBeVisible();
  const route = await held();
  await typeAcrossRead(browser, {
    field: thread.getByRole("textbox", { exact: true, name: "Reply" }),
    kept: "hidden",
    landed: () =>
      expect(thread.getByRole("button", { name: "Show 1 earlier reply" })).toBeVisible(),
    read: () => route.continue(),
    target,
  });
});

/** The Agents page's sessions of the read rows, each a UUID, which Dispatch's agent routes
 *  require. */
const HOLDER = "01a03326-0c07-7000-8000-000000000003";
const LEAVER = "01a03326-0c07-7000-8000-000000000004";
const KEEPER = "01a03326-0c07-7000-8000-000000000011";
const REPLIER = "01a03326-0c07-7000-8000-000000000012";

// An ended session's row under Replied, no longer connected left the page once another of the
// reader's sessions read its reply, and its section with it. Native textarea editing and undo:
// the read rows.
// SLOW(>=2s): seeds an ended session with an unread reply, opens a live session's composer on the
// Agents page, types across another session's read, undoes twice, then repeats the keys in a
// plain textarea.
test("agent row composer: a typed run while another session reads an ended agent's reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const holder = listedSession(HOLDER, "Holder");
  await setLiveSessions([holder, listedSession(LEAVER, "Leaver")]);
  const reply = await seedUnreadReply(LEAVER);
  await setSessionLive(LEAVER, false);
  await openAgents(page);
  const target = page
    .getByRole("region", { name: "Replied, no longer connected" })
    .locator("article")
    .filter({ has: page.locator(`[data-agent-name="${LEAVER}"]`) });
  await expect(target).toBeVisible();
  const holderRow = agentRow(page, HOLDER);
  await holderRow.getByRole("button", { exact: true, name: holder.title }).click();
  await typeAcrossRead(browser, {
    field: holderRow.getByRole("textbox", { name: "Comment" }),
    kept: "hidden",
    read: () => putAgentState(LEAVER, { read_through: reply.created_at }),
    target,
  });
});

// A thread item of today's Dashboard left the list once another of the reader's sessions read its
// thread, while another item's box held the focus. Native textarea editing and undo: the read
// rows.
// SLOW(>=2s): seeds two unread threads on one issue, opens today's Dashboard, types in one item's
// box across another session's read of the other, undoes twice, then repeats the keys in a plain
// textarea.
test("dashboard thread item: a typed run while another session reads another item's thread is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const issue = await readIssue("Ledger rollout");
  const kept = await seedCommentThread(
    issue,
    "Which build ships first?",
    "The ledger ships first."
  );
  const read = await seedCommentThread(issue, "And the mirror?", "The mirror ships after it.");
  await expectUnread([kept, read], issue);
  const readThrough = (await unreadRows(issue)).find((row) => row.thread_id === read)?.reply
    .created_at;
  if (readThrough === undefined) throw new Error("me/replies lists no unread row of the thread");
  await page.goto(`/issues/${issue}/dashboard`);
  const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
  await expect(countOf(waiting)).toHaveText("2");
  await typeAcrossRead(browser, {
    field: itemOf(waiting, { id: kept, kind: "thread" }).getByRole("textbox", { name: "Reply" }),
    kept: "hidden",
    landed: () => expect(countOf(waiting)).toHaveText("1"),
    read: () => markThreadRead(read, readThrough),
    target: itemOf(waiting, { id: read, kind: "thread" }),
  });
});

// The opened record's row left Waiting on me once the record's own read mark landed, while the
// record's foot Reply held the focus; the record stays open. Native textarea editing and undo:
// the read rows.
// SLOW(>=2s): seeds an unread thread, opens it from Waiting on me in the new page's Threads view,
// types in the record's foot across its held read mark, undoes twice, then repeats the keys in a
// plain textarea.
test("threads record reply: a typed run while its read takes its row out of Waiting on me is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const issue = await readIssue("Mirror replay");
  const root = await seedCommentThread(
    issue,
    "Does the mirror replay on a cold start?",
    "Yes, window by window."
  );
  await expectUnread([root], issue);
  await withIssuePage(page.context(), "alice");
  const held = await holdThreadRead(page);
  await loadThreads(page, issue);
  await pickChoice(page, "waiting");
  const target = threadRow(page, root);
  await expect(target).toBeVisible();
  await openRow(page, issue, root);
  await expect(choiceButton(page, "waiting")).toHaveAttribute("aria-pressed", "true");
  const route = await held();
  await typeAcrossRead(browser, {
    field: recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" }),
    kept: "hidden",
    read: () => route.continue(),
    target,
  });
});

// The Inbox's wide bar draws More while it holds Mark all read, its one item there, and More
// left the page with it once the last unread thread's pane read landed. Native textarea editing
// and undo: the read rows.
// SLOW(>=2s): seeds one unread thread, opens it in the Inbox's pane at 1280x720, types across its
// held read mark, undoes twice, then repeats the keys in a plain textarea.
test("inbox thread: a typed run while its read empties the wide bar's More is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const issue = await readIssue("Replay budget");
  const root = await seedCommentThread(
    issue,
    "How many attempts does a lease get?",
    "Three attempts per lease."
  );
  await expectUnread([root]);
  await page.setViewportSize(WIDE);
  const held = await holdThreadRead(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const route = await held();
  await typeAcrossRead(browser, {
    field: inboxPane(page).getByRole("textbox", { name: "Reply" }),
    kept: "hidden",
    landed: () => expect(page.locator("[data-inbox-row] [aria-label='Unread']")).toHaveCount(0),
    read: () => route.continue(),
    target: control(controlRow(page), CONTROL.moreMenu),
  });
});

/** How many sessions stand in Active before the Replier once it leaves Needs you: enough that its
 *  new place is past the rows the window draws under a 720 px screen, the screen's rows and the
 *  twelve past its edge (`features/delivery/lib/rowWindow.ts`'s `OVERSCAN_ROWS`). */
const WORKERS = 32;

/** The Keeper, first in Needs you for its question waiting on the reader; the Replier after it
 *  for its unread reply; and `WORKERS` sessions in Active, each heard from after that reply, so
 *  the Replier's place in Active once its reply is read is after all of them. Answers the reply's
 *  time, which the read names. */
async function seedNeedsYouMove(): Promise<string> {
  const workers = Array.from({ length: WORKERS }, (_, index) =>
    listedSession(
      `01a03326-0c08-7000-8000-${String(index).padStart(12, "0")}`,
      `Worker ${String(index).padStart(2, "0")}`
    )
  );
  const keeper = listedSession(KEEPER, "Keeper");
  await setLiveSessions([keeper, listedSession(REPLIER, "Replier"), ...workers]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await createAsk(issue.key, { question: "Which build ships first?" }, asSession(keeper));
  const reply = await seedUnreadReply(REPLIER, "Halfway through the ledger.");
  await Promise.all(
    workers.map((worker) =>
      createComment(issue.key, { body: `${worker.title} checking in.` }, asSession(worker))
    )
  );
  return reply.created_at;
}

/** Presses Tab in `field`, which lets the Agents list's hold go before the browser moves the focus
 *  (`AgentsPage.tsx`), and checks the focus moved in the order the page shows: the list's nodes
 *  stand in its own order again, and the control the focus lands on, in view, is the one
 *  Shift+Tab leaves back into `field`, so the two are next to each other in that order. */
async function tabInShownOrder(page: Page, field: Locator): Promise<void> {
  await field.press("Tab");
  await expect(field).not.toBeFocused();
  await expect(page.locator(":focus")).toBeVisible();
  const places = await page
    .locator("[data-agents-list] > li[aria-posinset]")
    .evaluateAll((items) => items.map((item) => Number(item.getAttribute("aria-posinset"))));
  expect(places).toEqual([...places].sort((left, right) => left - right));
  await page.keyboard.press("Shift+Tab");
  await expect(field).toBeFocused();
}

for (const place of ["past the window", "into a closed group"] as const) {
  // React moved a row that left Needs you with `insertBefore`, which takes its node out of the
  // page for a moment, and the window or a closed group then took it away; both ended the run of
  // typing in another row's composer. The list holds its nodes' order while the box holds the
  // focus, and puts them in its own order before the browser acts on Tab. Native textarea editing
  // and undo: the read rows.
  // SLOW(>=2s): seeds thirty-four sessions with a question, a reply and thirty-two comments, opens
  // a row's composer on the Agents page, types across another session's read, undoes twice,
  // repeats the keys in a plain textarea, then Tabs out and back.
  test(`agent row composer: a typed run while another row moves out of Needs you ${place} is one undo step, and Tab follows the shown order @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const readThrough = await seedNeedsYouMove();
    await page.setViewportSize(WIDE);
    await openAgents(page);
    const needsYou = agentGroupToggle(page, "needs-you");
    const keeperRow = agentRow(page, KEEPER);
    const replierRow = agentRow(page, REPLIER);
    await expect(needsYou).toHaveAccessibleName(/^Needs you \(2[,)]/);
    await expect(keeperRow).toHaveAttribute("data-agent-section", "needs-you");
    await expect(replierRow).toHaveAttribute("data-agent-section", "needs-you");
    if (place === "into a closed group") await toggleAgentGroup(page, "active");
    await keeperRow.getByRole("button", { exact: true, name: "Keeper" }).click();
    const field = keeperRow.getByRole("textbox", { name: "Comment" });
    await typeAcrossRead(browser, {
      field,
      kept: place === "into a closed group" ? "hidden" : "moved",
      landed: () => expect(needsYou).toHaveAccessibleName(/^Needs you \(1[,)]/),
      read: () => putAgentState(REPLIER, { read_through: readThrough }),
      target: replierRow,
    });
    await tabInShownOrder(page, field);
    // What decides the row's scope: once the box let the list go, the moved row is in no part of
    // the page - past the rows the window draws, or in its closed group.
    await expect(replierRow).toHaveCount(0);
  });
}
