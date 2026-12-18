/** @stack real each Dispatch box that is a textarea keeps its own undo history
 *  (`features/conversation/textarea-history.ts`), so one undo takes back a typed run and leaves
 *  the text and caret as they stood before it, alike in Chromium, Firefox and WebKit, whatever the
 *  page changes between two keys: a list beside the box that narrows, closes or opens again, a
 *  refusal line, a reference's answer, a status, a read mark, a turn of the session's, a read that
 *  folds, hides or moves a node. A pause longer than 500 ms, a caret key, Select All and a deletion
 *  of a selection end a run; a pick, a list key's edit, a Quote reply and an attachment's
 *  reference are steps of their own, whose undo puts back the text and, for an already drawn box,
 *  the selection it held just before them; redo gives back what undo took, with the selection the
 *  step left; two boxes of one ask's draft keep one history, a write of the whole draft leaves
 *  nothing to undo or redo, and Chromium's own Undo command acts as the key does. A row that
 *  claims a typed run as one undo step times its direct keyboard inputs by their key events and
 *  plays again until each input of the run came within 500 ms of the one before, failing when no
 *  play of a bounded few does; the two rows of a busy page type through Chromium's DevTools
 *  protocol and assert each pause they rest on instead. Rows assert text and, where checked, caret
 *  or selection after edits and undo. What a row reads of a box is in `undo-reading.ts`; the run's
 *  timing and its bounded plays in `undo-timing.ts`; the typing a step at a time in
 *  `undo-writing.ts`; the boxes the rows open in `undo-boxes.ts`; the page updates landed between
 *  two keys in `undo-updates.ts`; and the read rows' scenes in `undo-reads.ts`. */
import { setTimeout as sleep } from "node:timers/promises";
import { MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import {
  answerAsk,
  createComment,
  createMessage,
  patchIssue,
  publishAgentStreamFrame,
} from "./api";
import { askCard, paneScroller } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { highlightedRow, pickerRows, refPicker } from "./ref-picker";
import { holdPosts, pasteFile, pastePicture } from "./sends";
import { type BrowserContext, test as dispatchTest, expect, type Page } from "./test";
import {
  approvalReasonBox,
  BEFORE_QUOTE,
  broadcastBox,
  freeTextAnswerBox,
  liveComposerBox,
  otherAnswer,
  PERSON_TRIGGER,
  pressQuote,
  quoteBox,
  refusedAskBox,
  refusedIssueComposer,
  refusedLiveComposer,
  SHARED_RUNS,
  selectedListItem,
  selectToQuote,
  sharedAnswerBoxes,
  sharedDraftKeys,
  stagedAnswerBox,
  TWO_ITEMS,
  triggerBeforeText,
} from "./undo-boxes";
import {
  at,
  chords,
  commentBox,
  directedReading,
  liveComposer,
  readDirectedKeys,
  reading,
  readKeys,
  SELECT_ALL,
  selected,
} from "./undo-reading";
import {
  dashboardThreadRead,
  endedAgentReply,
  foldedAskReply,
  foldedThreadReply,
  movedOutOfNeedsYou,
  recordThreadRead,
  typeAcrossRead,
  wideBarRead,
} from "./undo-reads";
import {
  busyPage,
  type ClaimedRun,
  hides,
  queuedKeys,
  RUN_PAUSE,
  readTimedKeys,
  shows,
  withinRunPause,
} from "./undo-timing";
import {
  acrossFailedPicture,
  acrossNewMarks,
  acrossRoom,
  acrossStatusMove,
  citingConversation,
  holdReads,
  liveTurns,
  throughAnswer,
  typeAcrossUpdate,
} from "./undo-updates";
import {
  expectPlainRun,
  listBox,
  throughEmptiedList,
  throughListArrow,
  throughReopenedList,
  throughSlashList,
  typeThroughList,
} from "./undo-writing";
import { signIn } from "./users";
import {
  DOOR_ROWS,
  OFF_ISSUE_PERSON,
  QUERY,
  SESSION,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

/** Empties what the origin keeps across a context's pages, from a document of the origin that runs
 *  no script of the app (its icon), before the row's first load: local storage, and each IndexedDB
 *  database, where the app keeps an upload held for a later send (`kept-files.ts`) and the editor
 *  its unsent document edits (`pending-edits.ts`). Session storage is the page's own. */
async function emptyOriginStorage(page: Page): Promise<void> {
  await page.goto("/favicon.svg");
  const left = await page.evaluate(async () => {
    window.localStorage.clear();
    for (const { name } of await window.indexedDB.databases()) {
      if (name === undefined) continue;
      const { promise, reject, resolve } = Promise.withResolvers<void>();
      const request = window.indexedDB.deleteDatabase(name);
      request.onsuccess = () => resolve();
      request.onerror = () => reject(request.error);
      request.onblocked = () => reject(new Error(`a page still holds IndexedDB ${name}`));
      await promise;
    }
    return { databases: await window.indexedDB.databases(), stored: window.localStorage.length };
  });
  expect(left, "the origin keeps nothing an earlier row stored").toEqual({
    databases: [],
    stored: 0,
  });
}

/** One browser context for each worker that runs this file's rows, where Playwright's own fixture
 *  makes and closes one for each row: in WebKit that pair took 1.2 s of each row (shard 20's four
 *  merge-group runs of 2026-12-18). Each row still starts from what a new context gives it: a
 *  page of its own, so its routes, viewport, scripts, listeners and session storage are its own;
 *  the context's cookies cleared, and alice signed in again after the row's reset
 *  (`freshDatabase`); and the origin's storage emptied before the row's first load
 *  (`emptyOriginStorage`). What the context keeps from row to row is the browser's cache of the
 *  page's assets. */
const test = dispatchTest.extend<Record<never, never>, { rowContext: BrowserContext }>({
  rowContext: [
    async ({ browser }, use) => {
      const context = await browser.newContext();
      await use(context);
      await context.close();
    },
    { scope: "worker" },
  ],
  context: async ({ rowContext, signedIn, freshDatabase: _resetFirst }, use) => {
    await rowContext.clearCookies();
    if (signedIn !== false) await signIn(rowContext, signedIn);
    await use(rowContext);
  },
  page: async ({ context }, use) => {
    const page = await context.newPage();
    await emptyOriginStorage(page);
    await use(page);
    await page.close();
  },
});

/** The typed runs of the plain-run row, by key: `abc` and `Ze` of its first part, `abc` after the
 *  deletion, `de` after the pause, and `xyz` and `abc` of its last part. */
const PLAIN_ROW_RUNS: readonly ClaimedRun[] = [
  [0, 2],
  [4, 5],
  [11, 13],
  [14, 15],
  [19, 21],
  [23, 25],
];

// The plain run, key by key: one undo takes back a typed run with the caret where it began, and
// redo gives it back. A caret key, a pause longer than a run's and Select All each end a run, and
// a deletion of the selection, which empties the box between the runs, is a step of its own.
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, then types and undoes three runs a key at a time, in
// up to three plays.
test("comment: a typed run is one undo step that redo gives back, and a caret key, a pause or Select All ends it @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, PLAIN_ROW_RUNS, async (page) => {
    const world = await seedWritingBoxes();
    await page.goto(`/issues/${world.host}/conversation`);
    const field = commentBox(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const { redo, undo } = await chords(page);
    await field.focus();
    const parts = [
      await readTimedKeys(page, field, [..."abc", "End", ..."Ze", undo, undo, redo]),
      await readTimedKeys(page, field, [SELECT_ALL, "Delete", ..."abc"]),
    ];
    // A pause longer than a run's, on purpose: it ends the typed run, so `de` is a run of its own
    // (R1). The wait is the row's boundary, not a wait for the page.
    await page.waitForTimeout(RUN_PAUSE + 100);
    parts.push(await readTimedKeys(page, field, [..."de", undo]));
    parts.push(
      await readTimedKeys(page, field, [
        SELECT_ALL,
        "Delete",
        ..."xyz",
        "Home",
        ..."abc",
        SELECT_ALL,
        "q",
        undo,
        undo,
        undo,
      ])
    );
    return {
      inputs: parts.flatMap((part) => part.inputs),
      readings: parts.flatMap((part) => part.readings),
    };
  });
  expect(run.readings).toEqual([
    at("a"),
    at("ab"),
    at("abc"),
    at("abc"),
    at("abcZ"),
    at("abcZe"),
    at("abc"),
    at(""),
    at("abc"),
    at("abc", 0, 3),
    at(""),
    at("a"),
    at("ab"),
    at("abc"),
    at("abcd"),
    at("abcde"),
    at("abc"),
    at("abc", 0, 3),
    at(""),
    at("x"),
    at("xy"),
    at("xyz"),
    at("xyz", 0),
    at("axyz", 1),
    at("abxyz", 2),
    at("abcxyz", 3),
    at("abcxyz", 0, 6),
    at("q"),
    at("abcxyz", 0, 6),
    at("xyz", 0),
    at(""),
  ]);
});

/** The typed runs of a row that types `abc`, pauses longer than a run's pause on purpose and types
 *  `de`, by key: `abc`, and `de`. */
const SPLIT_RUNS: readonly ClaimedRun[] = [
  [0, 2],
  [3, 4],
];

// The browser's own Undo, as its Edit menu sends it: Chromium's DevTools protocol runs the editing
// command, which sends the box a cancelable `historyUndo`, and the box answers it from its own
// history as it answers Ctrl+Z, so the pause longer than a run's splits `abcde` in two (R1). A
// redo by the key between two of them comes from the same history. Chromium alone takes the
// command from the protocol. `abc` and `de` are each one typed run, in a play whose keys each
// came within a run's pause of the one before (`withinRunPause`).
// SLOW(>=2s): opens the issue's Conversation, types two runs, then undoes them by the command, in
// up to three plays.
test("comment: Chromium's own Undo command takes back a typed run as Ctrl+Z does", async ({
  browser,
  page,
}) => {
  const play = await withinRunPause(browser, page, SPLIT_RUNS, async (page) => {
    const field = await listBox(page, "comment");
    const { redo } = await chords(page);
    // Each `historyUndo` the page is sent, read before any handler of the box's.
    const sent = await field.evaluateHandle((node) => {
      const commands: { cancelable: boolean; type: string }[] = [];
      node.ownerDocument.addEventListener(
        "beforeinput",
        (event) => {
          if (event instanceof InputEvent && event.inputType === "historyUndo") {
            commands.push({ cancelable: event.cancelable, type: event.inputType });
          }
        },
        true
      );
      return commands;
    });
    const cdp = await page.context().newCDPSession(page);
    const browserUndo = async () => {
      await cdp.send("Input.dispatchKeyEvent", { commands: ["undo"], type: "rawKeyDown" });
      return reading(field);
    };
    await field.focus();
    const runs = [await readTimedKeys(page, field, [..."abc"])];
    // A pause longer than a run's, on purpose: it ends the typed run, so the command takes back
    // `de` alone (R1). The wait is the row's boundary, not a wait for the page.
    await page.waitForTimeout(RUN_PAUSE + 100);
    runs.push(await readTimedKeys(page, field, [..."de"]));
    expect(runs.flatMap((run) => run.readings)).toEqual([
      at("a"),
      at("ab"),
      at("abc"),
      at("abcd"),
      at("abcde"),
    ]);
    const undone = [await browserUndo(), ...(await readKeys(page, field, [redo]))];
    undone.push(await browserUndo(), await browserUndo());
    return { inputs: runs.flatMap((run) => run.inputs), sent: await sent.jsonValue(), undone };
  });
  expect(play.undone).toEqual([at("abc"), at("abcde"), at("abc"), at("")]);
  const command = { cancelable: true, type: "historyUndo" };
  expect(play.sent).toEqual([command, command, command]);
});

// A typed run is timed by when its keys were typed, not by when the page took them (R1). Keys
// typed within a run's pause of each other stay one run while the page is busy for longer than
// that between them, as when a live update lands, and keys typed further apart than a run's pause
// are two runs where the page, busy before the first of them, takes both close together. The
// keys go in through Chromium's DevTools protocol (`queuedKeys`), which alone takes keys with their
// own time, and each row reads both clocks of each key, so it fails where the keys or the page did
// not keep its timing. The pauses between keys are timed on the test side: a wait in the page
// would wait for the busy page too.
// SLOW(>=2s): opens the issue's Conversation and keeps the page busy for 800 ms between two keys.
test("comment: a run typed while the page is busy is one undo step, timed by its keys", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const { undo } = await chords(page);
  const keys = await queuedKeys(page, field);
  await field.focus();
  for (const key of "abc") await Promise.all(keys.type(key));
  await expect(field).toHaveValue("abc");
  const busy = busyPage(page, 800);
  // Time for the page to start its 800 ms hold, so it takes `d` more than a run's pause after
  // `c`, though `d` is typed within a run's pause of `c`; the scope check below asserts both.
  await sleep(100);
  const d = keys.type("d");
  // `e` follows `d` by 100 ms, within a run's pause, which the scope check asserts, and is meant
  // to reach the page while the 800 ms hold still runs.
  await sleep(100);
  const e = keys.type("e");
  await Promise.all([busy, ...d, ...e]);
  await expect(field).toHaveValue("abcde");
  const [a, b, c, dKey, eKey] = await keys.read([..."abcde"]);
  // The row's scope: the keys came within a run's pause of each other, and the page took `d` more
  // than a run's pause after `c`.
  expect([dKey.typed - c.typed, eKey.typed - dKey.typed].map((gap) => gap <= RUN_PAUSE)).toEqual([
    true,
    true,
  ]);
  expect(dKey.taken - c.taken).toBeGreaterThan(RUN_PAUSE);
  // `a`, `b` and `c`, typed before the hold, came within a run's pause of each other too, since
  // the one undo below takes back all five keys.
  expect([b.typed - a.typed, c.typed - b.typed].map((gap) => gap <= RUN_PAUSE)).toEqual([
    true,
    true,
  ]);
  expect(await readKeys(page, field, [undo])).toEqual([at("")]);
});

// SLOW(>=2s): opens the issue's Conversation and keeps the page busy for 1 s across two runs.
test("comment: a pause typed while the page is busy ends the run, timed by its keys", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const { undo } = await chords(page);
  const keys = await queuedKeys(page, field);
  await field.focus();
  for (const key of "ab") await Promise.all(keys.type(key));
  await expect(field).toHaveValue("ab");
  // The page is busy before `c`, so it takes `c`, `d` and `e` together once it is free.
  const busy = busyPage(page, 1000);
  // Time for the page to start its 1 s hold, so it takes `c` late, together with `d`; the scope
  // check below asserts the page took `c` and `d` within a run's pause of each other.
  await sleep(50);
  const c = keys.type("c");
  // A pause longer than a run's, on purpose: it ends the typed run although the busy page takes
  // `c` and `d` together (R1). The wait is the row's boundary, not a wait for the page.
  await sleep(RUN_PAUSE + 100);
  const d = keys.type("d");
  // `e` follows `d` by 100 ms, within a run's pause, which the scope check asserts, and is meant
  // to reach the page while the 1 s hold still runs.
  await sleep(100);
  const e = keys.type("e");
  await Promise.all([busy, ...c, ...d, ...e]);
  await expect(field).toHaveValue("abcde");
  const [cKey, dKey, eKey] = await keys.read(["c", "d", "e"]);
  // The row's scope: a run's pause and more was typed between `c` and `d`, none between `d` and
  // `e`, and the page took `c` and `d` within a run's pause of each other.
  expect([dKey.typed - cKey.typed > RUN_PAUSE, eKey.typed - dKey.typed <= RUN_PAUSE]).toEqual([
    true,
    true,
  ]);
  expect(dKey.taken - cKey.taken).toBeLessThan(RUN_PAUSE);
  expect(await readKeys(page, field, [undo])).toEqual([at("abc")]);
});

for (const detour of ["names", "names no"] as const) {
  // A focus that leaves the box for another control and comes back in one task is the reader's
  // change of focus, which ends the typed run (R1): with the box's blur and focus naming the other
  // control, or with both naming none, where only the other control's own focus shows the move.
  // The detour runs inside `c`'s own input task, once the page has handled that input, so it comes
  // after `c` and before `d` however the keys are scheduled, and the detour alone splits `abcde`.
  // Native textarea editing and undo.
  // SLOW(>=2s): opens the issue's Conversation, types across a scripted focus detour and undoes
  // twice, in up to three plays.
  test(`comment: a focus detour to another control that ${detour} element between two keys ends the typed run @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const played = await withinRunPause(browser, page, [[0, 0]], async (page) => {
      const field = await listBox(page, "comment");
      // What the box held when the detour ran, read back after the keys.
      const detoured = await field.evaluateHandle((node, named) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        const seen = { at: "" };
        const page = node.ownerDocument;
        // The document's bubble listener runs after the box's own listeners and React's root.
        const afterC = (event: Event) => {
          if (event.target !== node || !(event instanceof InputEvent) || event.data !== "c") return;
          page.removeEventListener("input", afterC);
          const other = page.createElement("button");
          other.textContent = "Elsewhere";
          page.body.append(other);
          if (!named) node.blur();
          other.focus();
          if (!named) other.blur();
          node.focus();
          other.remove();
          seen.at = node.value;
        };
        page.addEventListener("input", afterC);
        return seen;
      }, detour === "names");
      const run = await typeThroughList(field, [{ keys: "abcde" }], 2);
      const seenAt = await detoured.evaluate((seen) => seen.at);
      await detoured.dispose();
      return { ...run, detouredAt: seenAt };
    });
    expect(played.detouredAt, "the detour ran between `c` and `d`").toBe("abc");
    expect(played.steps).toEqual([at("abcde")]);
    expect(played.readings).toEqual([at("abcde"), at("abc"), at("")]);
  });
}

for (const pass of ["takes room", "releases room", "resizes with room"] as const) {
  // Firefox's layout reconstruction discards a box's native history when an ancestor's `::after`
  // appears or goes, as the column's spacer does with its room; the box's own history still takes
  // the typed run back. A resize unmarks and marks the column again. End ends the first typed run,
  // and `Ze` is one across the change of room, in a play whose `Z` and `e` came within a run's
  // pause (`withinRunPause`).
  // SLOW(>=2s): opens the frame, types beside a real update banner, and undoes once, in up to
  // three plays.
  test(`issue page composer: a typed run survives when its column ${pass} @firefox`, async ({
    browser,
    browserName,
    page,
  }) => {
    test.skip(
      browserName !== "firefox",
      "Only Firefox discards a box's native history with an ancestor's ::after"
    );
    const run = await withinRunPause(browser, page, [[2, 3]], acrossRoom(pass));
    expect(run.readings).toEqual([at("abcZe"), at("abc")]);
  });
}

// Send's own reason line, "Type a message first.", leaves the page at the first key.
// SLOW(>=2s): opens the Agents page's broadcast, then types and undoes in it.
test("broadcast: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, broadcastBox);
});

// The dialog's refusal line, "Say what needs to change.", leaves the page at the first key.
// SLOW(>=2s): opens Request changes on an approval request, then types and undoes in its reason.
test("approval reason: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, approvalReasonBox);
});

// `react-textarea-autosize` writes a hidden textarea's value on every change to measure the box.
// SLOW(>=2s): opens the session's live view, then types and undoes in its composer.
test("agent live composer: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, liveComposerBox);
});

// After a refused Send, the line under the box loses its reason's text node at the first key.
// SLOW(>=2s): opens the session's live view and presses Send with nothing typed before typing.
test("agent live composer: a typed run after a refused Send is one undo step", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedLiveComposer);
});

// After a refused Send, the issue page line's reason line loses its words' Text node at the first
// key. Native textarea editing and undo.
// SLOW(>=2s): opens the issue page, presses its Send with nothing typed, then types and undoes.
test("issue page composer: a typed run after a refused Send is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedIssueComposer);
});

for (const send of ["Answer over options", "Ask back", "Reply"] as const) {
  // After a refused press, the line under the box leaves the page at the first key, which ends
  // the refusal: Answer's over options with Other picked, the one-press Ask back's over options
  // with none picked, and Reply's. Native textarea editing and undo.
  // SLOW(>=2s): opens the ask's box in the Inbox, presses its refused send, then types and undoes.
  test(`${send === "Reply" ? "ask reply" : "ask answer"}: a typed run after a refused ${send} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await expectPlainRun(browser, page, refusedAskBox(send));
  });
}

// Answer's own hidden reason leaves the page at the first key, which ends a free-text ask's
// refusal. Native textarea editing and undo.
// SLOW(>=2s): opens a free-text ask's box in the Inbox, then types and undoes in it.
test("ask answer: a typed run that ends a free-text Answer's refusal is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, freeTextAnswerBox);
});

// Each key typed in one box of an ask's draft writes the draft's other box. The two boxes keep one
// history, so a typed run, and a run whose deletions empty the box, come back as in a box of its
// own, the margin's box holds the draft after every key, and the card's box holds the focus after
// every key, in a play whose typed runs each came within a run's pause (`withinRunPause`).
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation beside its margin, then types, deletes and undoes a
// key at a time in the card's box, in up to three plays.
test("ask answer shared with the margin: a typed run and a deletion to empty undo key by key while the margin's box follows @webkit @firefox", async ({
  browser,
  page,
}) => {
  const { typed } = await withinRunPause(browser, page, SHARED_RUNS, sharedDraftKeys);
  expect(typed).toEqual([
    at("a"),
    at("ab"),
    at("abc"),
    at("abc"),
    at("abcZ"),
    at("abcZe"),
    at("abc"),
    at(""),
    at("a"),
    at("ab"),
    at("abc"),
    at("ab"),
    at("a"),
    at(""),
    at("x"),
    at(""),
    at(""),
    at(""),
    at(""),
  ]);
});

// An undo in either box of an ask's draft takes back the draft's newest step, with the caret in
// the box that holds the focus, and the other box takes the text. `abc` and `de` are each one
// typed run, in a play whose keys each came within a run's pause of the one before
// (`withinRunPause`).
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation beside its margin, types two runs in the card's box,
// then undoes one in each box, in up to three plays.
test("ask answer shared with the margin: an undo in either box takes back the draft's newest typed run @webkit @firefox", async ({
  browser,
  page,
}) => {
  const play = await withinRunPause(browser, page, SPLIT_RUNS, async (page) => {
    const { other, typed } = await sharedAnswerBoxes(page);
    const { undo } = await chords(page);
    await typed.focus();
    const runs = [await readTimedKeys(page, typed, [..."abc"])];
    // A pause longer than a run's, on purpose: it ends the typed run, so `de` is the draft's newest
    // step (R1). The wait is the row's boundary, not a wait for the page.
    await page.waitForTimeout(RUN_PAUSE + 100);
    runs.push(await readTimedKeys(page, typed, [..."de"]));
    expect(runs.flatMap((run) => run.readings)).toEqual([
      at("a"),
      at("ab"),
      at("abc"),
      at("abcd"),
      at("abcde"),
    ]);
    const [inTyped] = await readKeys(page, typed, [undo]);
    await expect(other).toHaveValue(inTyped.value);
    await other.focus();
    const [inOther] = await readKeys(page, other, [undo]);
    await expect(other).toBeFocused();
    await expect(typed).toHaveValue(inOther.value);
    return { inputs: runs.flatMap((run) => run.inputs), undone: [inTyped, inOther] };
  });
  expect(play.undone).toEqual([at("abc"), at("")]);
});

for (const box of ["comment", "agent live composer"] as const) {
  for (const door of ["[[", "@", "#"] as const) {
    const typed = `${door}${QUERY}`;
    // A key that filters the list's last row out takes the row off the page and draws the note in
    // its place. End ends the first typed run, and `Ze` is one across the note, in a play whose `Z`
    // and `e` came within a run's pause (`withinRunPause`). Native textarea editing and undo.
    // SLOW(>=2s): opens the box's page, types until its list empties, deletes back to its rows,
    // types until it empties again, and undoes once, in up to three plays.
    test(`${box}: a typed run through a ${door} list that empties is one undo step @webkit @firefox`, async ({
      browser,
      page,
    }) => {
      const run = await withinRunPause(browser, page, [[3, 4]], throughEmptiedList(box, door));
      expect(run.readings).toEqual([at(`${typed}Ze`), at(typed)]);
    });
  }

  const opened = `@${QUERY}`;
  // A list that closes takes its rows and notes off the page. End ends the first typed run, and
  // the keys after it are one across the list's closing and opening, in a play whose keys each came
  // within a run's pause of the one before (`withinRunPause`). Native textarea editing and undo.
  // SLOW(>=2s): opens the box's page, types until its list closes and opens, and undoes once, in up
  // to three plays.
  test(`${box}: a typed run through a list that closes and opens again is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const run = await withinRunPause(browser, page, [[2, 3]], throughReopenedList(box));
    expect(run.readings).toEqual([at(`${opened} q #${QUERY}`), at(opened)]);
  });

  // An open list takes ↓ to move its highlight and prevents its default, so the caret stays and the
  // typed run goes on across the key, in a play whose keys each came within a run's pause of the
  // one before (`withinRunPause`). Native textarea editing and undo.
  // SLOW(>=2s): opens the box's page, types until its list shows its rows, presses ↓, types once
  // more and undoes once, in up to three plays.
  test(`${box}: a typed run across an arrow key the open list takes is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const run = await withinRunPause(browser, page, [[0, 1]], throughListArrow(box));
    expect(run.readings).toEqual([at(`${opened}i`), at("")]);
  });
}

// A key that narrows the `/` list takes a command's row off the page, and the key that closes it
// takes the list. End ends the first typed run, and the keys after it are one across both changes,
// in a play whose keys each came within a run's pause of the one before (`withinRunPause`).
// Native textarea editing and undo.
// SLOW(>=2s): opens the live view with two commands, types until its list closes, and undoes, in
// up to three plays.
test("agent live composer: a typed run through the / list as it narrows and closes is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[2, 4]], throughSlashList);
  expect(run.readings).toEqual([at("/compQe"), at("/com")]);
});

// The live view draws its session's turn state beside the composer only while each part applies:
// the note that the session reports no turns, the Stop control and an answer's `writing…` line,
// and it draws a streaming answer anew as the answer grows, its formatting included. Each turn
// change below is held on the live socket until `abc` is typed, let through, and seen on the page
// before `d`: the turn's start, a streaming answer whose bold text becomes a list, and the turn's
// end with the answer done. One undo then empties the box (R1). Native textarea editing and undo.
// SLOW(>=2s): opens the session's live view, then holds each of three turn changes, types across
// it and undoes once, up to five times each.
test("agent live composer: a typed run while the agent's turn starts, streams and ends is one undo step @webkit @firefox", async ({
  page,
}) => {
  // The session's conversation so far, which the live view replays before it draws its state.
  const { answer, field, hold, last, nextAnswer, stop, turn, writing } = await liveTurns(page, [
    { at: 1_000, id: "turn-ask", role: "user", text: "Run the builds." },
    { at: 2_000, id: "turn-first", role: "assistant", text: "Starting them now." },
  ]);
  const bold = "**Checking** the builds";
  const list = "- Checking\n- the builds";
  // The turn starts: the note that the session reports no turns leaves the page, and Stop shows.
  await typeAcrossUpdate(field, hold, {
    landed: () => shows(stop),
    reset: async () => {
      await turn(false);
      await expect(stop).toBeHidden();
    },
    write: () => turn(true),
  });
  // The answer streams in bold, and its next frame draws it as a list.
  await answer(bold, true);
  await expect(last.locator("strong")).toHaveText("Checking");
  await expect(writing).toBeVisible();
  await typeAcrossUpdate(field, hold, {
    landed: () => shows(last.getByRole("listitem").first()),
    reset: async () => {
      await answer(bold, true);
      await expect(last.locator("strong")).toHaveText("Checking");
    },
    write: () => answer(list, true),
  });
  // The turn ends with its answer done: Stop and the `writing…` line leave the page.
  await typeAcrossUpdate(field, hold, {
    landed: async () => {
      await hides(stop);
      await hides(writing);
    },
    reset: async () => {
      nextAnswer();
      await turn(true);
      await answer(list, true);
      await expect(stop).toBeVisible();
      await expect(writing).toBeVisible();
    },
    write: async () => {
      await answer("Both pass.", false);
      await turn(false);
    },
  });
});

// A page update that lands between two keys of a typed run, held back until `abc` is typed and let
// through then: a cited issue's status moves into another group, which swaps its mark's nodes. The
// live composer's such update, its session's turn start, is the first step of the turn row above.
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, then up to five times holds an update, types across
// it and undoes once.
test("comment: a typed run across a page update that lands between two keys is one undo step @webkit @firefox", async ({
  page,
}) => {
  const hold = await holdReads(page);
  const { cited, field, target } = await citingConversation(page);
  const move = (attempt: number) =>
    attempt % 2 === 0
      ? ({ shown: "Todo", status: "todo" } as const)
      : ({ shown: "In progress", status: "in_progress" } as const);
  await typeAcrossUpdate(field, hold, {
    landed: (attempt) => shows(cited(move(attempt).shown)),
    write: (attempt) => patchIssue(target, { status: move(attempt).status }),
  });
});

// Removing the last written mention takes its target list off the page. A deletion of the
// selection is a step of its own, so the key after it is a run of its own whose undo leaves the
// box as the deletion left it. Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, replaces a written mention and undoes once.
test("comment: a typed run that replaces a written mention is one undo step @webkit @firefox", async ({
  page,
}) => {
  const field = await listBox(page, "comment");
  const targets = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("list", { name: "Mention targets" });
  const written = `Ask ${SESSION_MENTION}`;
  const run = await typeThroughList(field, [
    {
      by: "fill",
      keys: written,
      until: () => expect(targets.getByRole("listitem")).toHaveCount(1),
    },
    { by: "press", keys: SELECT_ALL },
    { by: "press", keys: "Backspace", until: () => expect(targets).toHaveCount(0) },
    { keys: "x" },
  ]);
  expect(run.steps).toEqual([at(written), at(written, 0, written.length), at(""), at("x")]);
  expect(run.readings).toEqual([at("x"), at("")]);
});

// Taking the first of two references out of the draft takes its pill off the page once the pills
// read the draft again. The deletion of the selected line is a step of its own, so the key after
// it is a run of its own. The run starts once both pills are drawn with their targets' answers.
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, takes one of two references out and undoes once.
test("comment: a typed run that takes one of two references out is one undo step @webkit @firefox", async ({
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
  const written = `${world.target}\n${SESSION_MENTION}`;
  const rest = `\n${SESSION_MENTION}`;
  const run = await typeThroughList(field, [
    {
      by: "fill",
      keys: written,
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
  ]);
  expect(run.steps).toEqual([
    at(written),
    at(written, 0),
    at(written, 0, world.target.length),
    at(rest, 0),
    at(`x${rest}`, 1),
  ]);
  expect(run.readings).toEqual([at(`x${rest}`, 1), at(rest, 0)]);
});

// A pill draws the words the draft wrote until its target answers, then the target's name after
// its status mark: the answer takes the words' node out of the pill. The answer is the server's
// own, held until the address is typed and let through between two keys. The steps are one typed
// run, in a play whose keys each came within a run's pause of the one before (`withinRunPause`).
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, types an issue's address while its summary is held,
// lets the summary through between two keys and undoes once, in up to three plays.
test("comment: a typed run through a reference whose target answers between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const { address, readings } = await withinRunPause(browser, page, [[0, 2]], throughAnswer);
  expect(readings).toEqual([at(`See ${address} now please`), at("")]);
});

// A stored reference's status mark swaps its shape's own nodes when its issue's status moves into
// another group. The move is the server's own, written between two keys, from a group whose shape
// holds a part the next one lacks. The run starts once the read mark has cleared the
// Conversation's `New` marks, so the status move is the one change between two keys. The run
// goes on while the move lands, so its keys are one typed run, in a play whose keys each came
// within a run's pause of the one before (`withinRunPause`). Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation over a comment citing another issue, waits out its
// read mark, moves that issue's status between two keys and undoes once, in up to three plays.
test("comment: a typed run while a cited issue's status moves between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 2]], acrossStatusMove);
  expect(run.readings).toEqual([at(`abcd${run.landing}e`), at("")]);
});

// The read mark clears each unread card's `New` about a second after the Conversation is on
// screen, which takes the marks off the page. The mark's write is the page's own, held until the
// run is under way and let through between two keys. The run goes on while the marks clear, so
// its keys are one typed run, in a play whose keys each came within a run's pause of the one
// before (`withinRunPause`).
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation with its cards unread, lets the read mark through
// between two keys and undoes once, in up to three plays.
test("comment: a typed run while the Conversation's New marks clear is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 1]], acrossNewMarks);
  expect(run.readings).toEqual([at(`abc${run.landing}Ze`), at("")]);
});

// A picture a body embeds draws its version's bytes, and the reference it names in their place
// once those bytes fail: the failure takes the picture's node out of the page. The failure is the
// server's own answer for a version it does not hold, held until the run is under way and let
// through between two keys. The keys are one typed run, in a play whose keys each came within a
// run's pause of the one before (`withinRunPause`). Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation over a comment embedding a picture whose bytes are
// held, lets their answer through between two keys and undoes once, in up to three plays.
test("comment: a typed run while a body's picture fails between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 2]], acrossFailedPicture);
  expect(run.readings).toEqual([at("abcde"), at("")]);
});

for (const box of ["comment", "agent live composer"] as const) {
  // A pick is a programmatic edit of the box's own, and a step of its own. `next`, typed after
  // it, is one typed run, in a play whose keys each came within a run's pause of the one before
  // (`withinRunPause`).
  // SLOW(>=2s): opens the box's page, types a trigger, picks a person and undoes the pick, in up to
  // three plays.
  test(`${box}: a picked person is an undo step of its own`, async ({ browser, page }) => {
    const typed = PERSON_TRIGGER;
    const play = await withinRunPause(browser, page, [[0, 0]], async (page) => {
      const field = await listBox(page, box);
      await field.pressSequentially(typed);
      const row = refPicker(page)
        .locator('[data-ref-kind="person"]')
        .filter({ hasText: OFF_ISSUE_PERSON })
        .first();
      await row.click();
      await expect(field).toHaveValue(new RegExp(`dispatch://person/${OFF_ISSUE_PERSON}\\)`));
      const picked = await field.inputValue();
      // `next` a key at a time, then one undo for it and one for the pick.
      const run = await typeThroughList(field, [{ keys: "next" }], 2);
      return { ...run, picked };
    });
    expect(play.readings.slice(1).map(({ value }) => value)).toEqual([play.picked, typed]);
  });
}

// A pick after typed words is a programmatic edit of the box's own (R2): a step of its own, apart
// from the typed run before it, whose undo puts back the text and caret the box held just before
// the pick, and which redo gives back. The pick is the list's Enter, so the focus stays in the box.
// The words before it are one typed run across the list's opening, in a play whose keys each came
// within a run's pause of the one before (`withinRunPause`). Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation, types words and a session's name, picks the session
// and undoes and redoes the pick, in up to three plays.
test("comment: a pick after typed words is an undo step of its own that redo gives back @webkit @firefox", async ({
  browser,
  page,
}) => {
  const typed = `Ask @${QUERY}`;
  const picked = `Ask ${SESSION_MENTION}`;
  const play = await withinRunPause(browser, page, [[0, typed.length - 1]], async (page) => {
    const world = await seedWritingBoxes();
    await page.goto(`/issues/${world.host}/conversation`);
    const field = commentBox(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const { redo, undo } = await chords(page);
    // The words a key at a time, the box read after each key, and no undo yet.
    const run = await typeThroughList(
      field,
      [...typed].map((keys) => ({ keys })),
      0
    );
    expect(run.steps).toEqual([...typed].map((_, index) => at(typed.slice(0, index + 1))));
    const list = refPicker(page);
    await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
    await expect(highlightedRow(list)).toContainText(SESSION.title);
    // The box just before the pick, then after the list's Enter, an undo, a redo and two undos.
    const before = await reading(field);
    return {
      inputs: run.inputs,
      readings: [before, ...(await readKeys(page, field, ["Enter", undo, redo, undo, undo]))],
    };
  });
  expect(play.readings).toEqual([at(typed), at(picked), at(typed), at(picked), at(typed), at("")]);
});

/** What a pick of the person PERSON_TRIGGER names writes in place of the trigger and the name. */
const PERSON_PICKED = `[${PERSON_TRIGGER}](dispatch://person/${OFF_ISSUE_PERSON})`;

for (const box of ["comment", "agent live composer"] as const) {
  for (const after of [" tail", "tail"] as const) {
    const typed = `${PERSON_TRIGGER}${after}`;
    // The live composer's pick puts a space after the reference where none follows it and leaves
    // the caret at the end of the box, as assistant-ui's own write of its text does; the comment
    // box's keeps the text after the reference as it was and leaves the caret at the reference's
    // end.
    const picked = box === "comment" ? `${PERSON_PICKED}${after}` : `${PERSON_PICKED} tail`;
    const caret = box === "comment" ? PERSON_PICKED.length : picked.length;
    // A pick with text after it is a programmatic edit of the box's own (R2): a step of its own,
    // whose undo puts back the text and the caret the box held just before the pick, after the
    // typed name, and whose redo puts back the text and the caret the pick left, not a caret an
    // earlier step left. The pick is the list's Enter, so the focus stays in the box.
    // Native textarea editing and undo.
    // SLOW(>=2s): opens the box's page, types text and then a trigger and a name before it, picks
    // the person and undoes and redoes the pick.
    test(`${box}: a pick before ${after === " tail" ? "a space and text" : "text"} is an undo step whose redo puts back its caret @webkit @firefox`, async ({
      page,
    }) => {
      const field = await triggerBeforeText(page, box, after);
      const { redo, undo } = await chords(page);
      // The row's scope: the trigger and the name typed before the text, the caret after the name.
      expect(await reading(field)).toEqual(at(typed, PERSON_TRIGGER.length));
      expect(await readKeys(page, field, ["Enter", undo, redo])).toEqual([
        at(picked, caret),
        at(typed, PERSON_TRIGGER.length),
        at(picked, caret),
      ]);
    });
  }
}

for (const direction of ["forward", "backward"] as const) {
  // A list Tab is an edit the box makes itself (R2), a step of its own, which carries the
  // reader's selection through the edit: its undo puts back the text and the selection the box
  // held just before it, in its direction, and its redo puts back the selection the edit carried,
  // in that direction, where an engine's own redo of the same edit leaves a caret after the text
  // the edit wrote. Native textarea editing and undo.
  // SLOW(>=2s): opens the issue's Conversation, types a list, selects its last word and indents
  // its item, then undoes and redoes.
  test(`comment: a list Tab over a ${direction} selection undoes to that selection and redoes to the one it carried @webkit @firefox`, async ({
    page,
  }) => {
    const field = await selectedListItem(page, direction);
    const { redo, undo } = await chords(page);
    const indented = "- one\n  - two";
    // The row's scope: `two` selected, in the reader's direction, before the Tab.
    expect(await directedReading(field)).toEqual(selected(TWO_ITEMS, 8, 11, direction));
    expect(await readDirectedKeys(page, field, ["Tab", undo, redo])).toEqual([
      selected(indented, 10, 13, direction),
      selected(TWO_ITEMS, 8, 11, direction),
      selected(indented, 10, 13, direction),
    ]);
  });
}

// A pick of a command writes the composer's text, a programmatic edit of the box's own: a step of
// its own, whose undo puts back the typed start and the caret after it.
// SLOW(>=2s): opens the session's live view, types a command's start, picks it and undoes the pick.
test("agent live composer: a picked command is an undo step of its own", async ({ page }) => {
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
  const { undo } = await chords(page);
  await field.pressSequentially("/com");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await list.getByRole("option", { name: /^\/compact/ }).click();
  await expect(field).toHaveValue("/compact ");
  const edited = await reading(field);
  await field.press(undo);
  expect([edited, await reading(field)]).toEqual([at("/compact "), at("/com")]);
});

// A mode pick drops the typed `/name`, a programmatic edit of the box's own: a step of its own,
// whose undo puts back the typed name and the caret after it.
// SLOW(>=2s): opens the session's live view, types a mode's start, picks it with Enter and undoes.
test("agent live composer: a picked delivery mode is an undo step of its own", async ({ page }) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  const { undo } = await chords(page);
  const mode = page.getByRole("combobox", { name: "Delivery mode" });
  await expect(mode).toHaveValue("steer");
  await field.pressSequentially("/bt");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await expect(list.getByRole("option")).toHaveText([/^BTW/]);
  await field.press("Enter");
  await expect(mode).toHaveValue("btw");
  await expect(field).toHaveValue("");
  const edited = await reading(field);
  await field.press(undo);
  expect([edited, await reading(field)]).toEqual([at(""), at("/bt")]);
});

/** Takes `document.execCommand` away in `page`, so a pick has no native edit and the composer's
 *  own write stands in for it, and answers the function that puts it back. */
async function withoutExecCommand(page: Page): Promise<() => Promise<void>> {
  const restore = await page.evaluateHandle(() => {
    const descriptor = Object.getOwnPropertyDescriptor(document, "execCommand");
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: undefined,
      writable: true,
    });
    return () => {
      if (descriptor === undefined) Reflect.deleteProperty(document, "execCommand");
      else Object.defineProperty(document, "execCommand", descriptor);
    };
  });
  return async () => {
    await restore.evaluate((putBack) => putBack());
    await restore.dispose();
  };
}

for (const command of ["native edit", "unavailable command"] as const) {
  // A mode pick removes its token and one space and leaves the caret at the end of the box, also
  // with text on both sides of the token. The pick alone is one undo step: its undo puts back the
  // token and the caret after it, and its redo the end.
  // Native textarea editing and undo, including the host write when execCommand is unavailable.
  // SLOW(>=2s): opens the live composer, types around a mode trigger, then picks, undoes and redoes.
  test(`agent live composer: a mode pick between words undoes and redoes its caret through ${command} @webkit @firefox`, async ({
    page,
  }) => {
    const field = await listBox(page, "agent live composer");
    const { redo, undo } = await chords(page);
    const mode = page.getByRole("combobox", { name: "Delivery mode" });
    await expect(mode).toHaveValue("steer");
    await field.pressSequentially("hello  tail");
    await field.press("Home");
    for (let key = 0; key < 6; key += 1) await page.keyboard.press("ArrowRight");
    await field.pressSequentially("/bt");
    const list = page.getByRole("listbox", { name: "Slash commands" });
    await expect(list.getByRole("option")).toHaveText([/^BTW/]);
    const before = await reading(field);
    expect(before).toEqual(at("hello /bt tail", 9));
    await expect(field).toBeFocused();
    expect(await page.evaluate(() => typeof document.execCommand)).toBe("function");
    const unavailable = command === "unavailable command";
    const restore = unavailable ? await withoutExecCommand(page) : async () => {};
    try {
      if (unavailable) {
        expect(await page.evaluate(() => typeof document.execCommand)).toBe("undefined");
      }
      const readings = [before];
      for (const key of ["Enter", undo, redo]) {
        readings.push(...(await readKeys(page, field, [key])));
        await expect(mode).toHaveValue("btw");
        await expect(field).toBeFocused();
      }
      expect(readings).toEqual([
        at("hello /bt tail", 9),
        at("hello tail", 10),
        at("hello /bt tail", 9),
        at("hello tail", 10),
      ]);
    } finally {
      await restore();
    }
  });
}

for (const box of ["comment", "agent live composer", "ask answer", "ask reply"] as const) {
  // An attachment's reference that lands while its box holds the focus is an edit the box makes
  // itself, a step of its own (R2), whose undo puts back the text and the selection the box held
  // just before the append, a script's move of the caret among them, and reaches the saved draft.
  // Native textarea editing and undo.
  // SLOW(>=2s): uploads to a real draft, undoes the append, then loads the saved draft again.
  test(`${box}: focused attachment undo survives reload @webkit @firefox`, async ({ page }) => {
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
    const { undo } = await chords(page);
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
    // gives it back.
    const pane = box === "ask answer" ? paneScroller(page) : undefined;
    try {
      if (picture) await pastePicture(field, name);
      else await pasteFile(field, name, "Notes for the review.\n");
      await expect.poll(held.posts).toBe(1);
      await expect(field).toBeFocused();
      if (pane !== undefined) await expect(pane).toHaveAttribute(MARK_ATTRIBUTE);
      // A script moves the caret just before the append lands, so the append's undo puts the
      // caret back there, where it stood just before the append, not where the typing left it.
      await field.evaluate((node) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        node.setSelectionRange(2, 2);
      });
      held.release();
      await expect(field).toHaveValue(`${typed} ${added}`);
      // Undo runs only after the pane has given its room back.
      if (pane !== undefined) await expect(pane).not.toHaveAttribute(MARK_ATTRIBUTE);
      const edited = await reading(field);
      await field.press(undo);
      expect([edited, await reading(field)]).toEqual([at(`${typed} ${added}`), at(typed, 2)]);
      // This loads the actual saved draft, not a textarea whose DOM alone undid the append.
      await expect(await open()).toHaveValue(typed);
    } finally {
      held.release();
    }
  });
}

for (const focus of ["another control", "none"] as const) {
  // An attachment's reference that lands while its box lacks the focus moves no focus and changes
  // nothing in the element that holds it, and it is one undo step of the box's own history (R2),
  // which the saved draft follows. Native textarea editing and undo.
  // SLOW(>=2s): holds a real upload while focus leaves its box, undoes it, then reloads its draft.
  test(`attachment: an append that lands while ${focus === "none" ? "nothing" : "another control"} holds the focus moves no focus and is one undo step @webkit @firefox`, async ({
    page,
  }) => {
    await seedWritingBoxes();
    await page.goto(`/agents/${SESSION.session_id}/live`);
    const field = liveComposer(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const { undo } = await chords(page);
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
      await field.press(undo);
      // The box was empty before the append, which is its one step.
      expect(await reading(field)).toEqual(at(""));
      await page.reload();
      await expect(field).toHaveValue("");
    } finally {
      held.release();
    }
  });
}

// An attachment's reference that lands in an ask's answer box drawn in a row's document editor
// moves no focus, and where the box holds the focus one undo and one redo take the append back and
// give it back, moving none either (R2). The row's editor puts its caret back in its block at each
// move of the page's selection, which WebKit reports for a box's own native edit, so such a box
// takes its host's write (`textarea-edit.ts`'s `HOST_WRITES_ATTRIBUTE`): the focus leaving the box
// at all, even to come back, is the fault, so the row records every focus move. A press on the box
// leaves the focus in it in Firefox and WebKit; in Chromium the row's editor takes the focus back
// from the press, and the box holds none to undo in.
// Native textarea editing and undo.
// SLOW(>=2s): opens a requirement row's editor in the outline and uploads a real file into it.
test("staged row's ask answer: an attachment append after a press on the box moves no focus @webkit @firefox", async ({
  browserName,
  page,
}) => {
  const field = await stagedAnswerBox(page);
  const holds = browserName !== "chromium";
  if (holds) await expect(field).toBeFocused();
  const { redo, undo } = await chords(page);
  const held = await holdPosts(page, "**/api/v1/issues/CORE-1/artifacts");
  try {
    await pasteFile(field, "staged-notes.md", "Notes for the review.\n");
    await expect.poll(held.posts).toBe(1);
    const focus = await page.evaluateHandle(() => {
      const seen = { active: document.activeElement, moves: [] as string[] };
      for (const type of ["focusin", "focusout"]) {
        const record = (event: Event) =>
          seen.moves.push(`${type} ${(event.target as Element).tagName}`);
        document.addEventListener(type, record, true);
      }
      return seen;
    });
    const unmoved = () =>
      focus.evaluate((seen) => ({
        moves: seen.moves,
        same: seen.active === document.activeElement,
      }));
    held.release();
    const reference = "dispatch://CORE-1/artifact/staged-notes-md";
    await expect(field).toHaveValue(reference);
    expect(await unmoved()).toEqual({ moves: [], same: true });
    if (holds) {
      expect(await reading(field)).toEqual(at(reference));
      await page.keyboard.press(undo);
      expect(await reading(field)).toEqual(at(""));
      await page.keyboard.press(redo);
      expect(await reading(field)).toEqual(at(reference));
      expect(await unmoved()).toEqual({ moves: [], same: true });
    }
    await focus.dispose();
  } finally {
    held.release();
  }
});

// A list key in an ask's answer box drawn in a row's document editor is the browser's own edit
// (`textarea-edit.ts`'s `replaceNatively`), though the box takes its host's write for its other
// edits: a key the box does not answer goes on to the browser's Tab, which takes the focus out of
// the row and ends its editing. Each key is one undo step that redo gives back, and the focus stays
// in the box throughout. Firefox alone: Chromium's row editor takes a press on the box back, and
// WebKit types no letter into it. Native textarea editing and undo.
// SLOW(>=2s): opens a requirement row's editor in the outline and types a list into its box.
test("staged row's ask answer: Tab and Shift+Tab in a list indent in place and keep the focus @firefox", async ({
  browserName,
  page,
}) => {
  test.skip(browserName === "chromium", "Chromium's row editor takes the press on the box back");
  const field = await stagedAnswerBox(page);
  await expect(field).toBeFocused();
  const { redo, undo } = await chords(page);
  await page.keyboard.type("- a");
  await page.keyboard.press("Enter");
  await page.keyboard.type("- b");
  expect(await reading(field)).toEqual(at("- a\n- b"));
  const focus = await page.evaluateHandle(() => {
    const seen = { active: document.activeElement, moves: [] as string[] };
    for (const type of ["focusin", "focusout"]) {
      const record = (event: Event) =>
        seen.moves.push(`${type} ${(event.target as Element).tagName}`);
      document.addEventListener(type, record, true);
    }
    return seen;
  });
  await page.keyboard.press("Tab");
  expect(await reading(field)).toEqual(at("- a\n  - b"));
  await page.keyboard.press("Shift+Tab");
  expect(await reading(field)).toEqual(at("- a\n- b"));
  await page.keyboard.press(undo);
  expect(await reading(field)).toEqual(at("- a\n  - b"));
  await page.keyboard.press(undo);
  expect(await reading(field)).toEqual(at("- a\n- b"));
  await page.keyboard.press(redo);
  expect(await reading(field)).toEqual(at("- a\n  - b"));
  await page.keyboard.press(redo);
  expect(await reading(field)).toEqual(at("- a\n- b"));
  expect(
    await focus.evaluate((seen) => ({
      moves: seen.moves,
      same: seen.active === document.activeElement,
    }))
  ).toEqual({ moves: [], same: true });
  await focus.dispose();
});

for (const box of ["comment reply", "ask reply", "message reply", "ask answer"] as const) {
  // A Quote reply after typed words moves the focus to the box and is a step of its own (R2),
  // apart from the typed run before it and the key after it, with the caret on the line under the
  // quote. Its undo puts back the text and the selection the box held just before `q`, once the
  // reader's selection of the page's words was made, which an engine may move in a box that lacks
  // the focus, and reaches the saved draft. The words before the quote are one typed run, in a
  // play whose keys each came within a run's pause of the one before (`withinRunPause`).
  // Native textarea editing and undo.
  // SLOW(>=2s): quotes twice into a real box, undoes, then loads its saved draft, in up to three
  // plays.
  test(`${box}: a quote after typed words is an undo step of its own @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await withinRunPause(
      browser,
      page,
      [[0, 0]],
      async (page) => {
        const target = await quoteBox(page, box);
        const field = await target.open();
        await expect(field).toBeVisible();
        await expect(field).toHaveValue("");
        const { undo } = await chords(page);
        const words = await typeThroughList(field, [{ keys: BEFORE_QUOTE }], 0);
        await selectToQuote(page, target);
        const before = await reading(field);
        expect(before.value).toBe(BEFORE_QUOTE);
        expect(await pressQuote(page, field, target.quoted)).toEqual(at(target.quoted));
        // A key typed after the quote is a run of its own, and the words typed before it are one
        // more.
        await field.pressSequentially("Z");
        const undone = await readKeys(page, field, [undo, undo, undo]);
        return { before, field, inputs: words.inputs, page, target, undo, undone };
      },
      async ({ before, field, page, target, undo, undone }) => {
        expect(undone).toEqual([at(target.quoted), before, at("")]);
        // An undo that follows the quote straight away reaches the saved draft, not the box alone.
        await field.pressSequentially(BEFORE_QUOTE);
        await selectToQuote(page, target);
        const again = await reading(field);
        expect(again.value).toBe(BEFORE_QUOTE);
        expect(await pressQuote(page, field, target.quoted)).toEqual(at(target.quoted));
        await field.press(undo);
        expect(await reading(field)).toEqual(again);
        await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
      }
    );
  });
}

// A Quote reply that opens a box put away with its draft is one step of its own (R2). The box the
// quote opens is not drawn before it, so it holds no selection to put back, and the undo gives
// back the words alone: where its caret then stands is the engine's for a box drawn with text.
// Native textarea editing and undo.
// SLOW(>=2s): puts a typed reply away, opens its box with a quote, undoes, then loads the draft.
test("ask reply: a quote that opens the box is one undo step @webkit @firefox", async ({
  page,
}) => {
  const target = await quoteBox(page, "ask reply");
  const field = await target.open();
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const { undo } = await chords(page);
  await field.pressSequentially(BEFORE_QUOTE);
  await target.toggle?.click();
  await expect(field).toHaveCount(0);
  await selectToQuote(page, target);
  expect(await pressQuote(page, field, target.quoted)).toEqual(at(target.quoted));
  await field.press(undo);
  await expect(field).toHaveValue(BEFORE_QUOTE);
  await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
});

// A Quote reply after a reply's prefilled mention writes over the white space the mention ends
// with, a step of its own (R2), whose undo puts back the prefill and the selection the box held
// just before `q`, once the reader's selection of the page's words was made.
// Native textarea editing and undo.
// SLOW(>=2s): replies to a session's comment on the Conversation tab, quotes it, then undoes.
test("comment: a quote after a reply's prefilled mention is one undo step @webkit @firefox", async ({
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
  const { undo } = await chords(page);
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
  const quoted = `${SESSION_MENTION}\n\n> ${words}\n\n`;
  await selectToQuote(page, { source, words });
  const before = await reading(field);
  expect(before.value).toBe(prefill);
  expect(await pressQuote(page, field, quoted)).toEqual(at(quoted));
  await field.press(undo);
  expect(await reading(field)).toEqual(before);
});

// Unchecking Other on a decision block that takes several answers empties the reader's own words,
// a write of the whole draft, which starts the box's history afresh (R2) though an undo had
// emptied the box already: Ctrl+Shift+Z gives back nothing the undo took, and Ctrl+Z takes back
// nothing. The box stays on the card once Other is unchecked, and the reader comes back to it.
// `abc` is one typed run, in a play whose keys each came within a run's pause of the one before
// (`withinRunPause`). Native textarea editing and undo.
// SLOW(>=2s): opens an issue whose spec holds a decision block, types and undoes in its answer,
// unchecks Other, then redoes and undoes, in up to three plays.
test("decision block answer: unchecking Other after an undo emptied the answer leaves nothing to redo or undo @webkit @firefox", async ({
  browser,
  page,
}) => {
  await withinRunPause(
    browser,
    page,
    [[0, 0]],
    async (page) => {
      const { field, other } = await otherAnswer(page);
      await other.check();
      // `abc` a key at a time, then one undo.
      const run = await typeThroughList(field, [{ keys: "abc" }]);
      expect(run.steps).toEqual([at("abc")]);
      return { ...run, field, other };
    },
    async ({ field, other, readings }) => {
      expect(readings).toEqual([at("abc"), at("")]);
      await other.uncheck();
      await expect(other).not.toBeChecked();
      await expect(field).toHaveCount(1);
      await expect(field).toHaveValue("");
      await field.focus();
      await expect(field).toBeFocused();
      const { redo, undo } = await chords(field.page());
      expect(await readKeys(field.page(), field, [redo, undo])).toEqual([at(""), at("")]);
    }
  );
});

// ---------------------------------------------------------------------------------------------
// A read between two keys takes a node out of view with no press of the reader's: a thread's own
// read mark once it has dwelled, or another of the reader's sessions reading it, folds the node,
// takes it off the page or moves it past the Agents list's window. Each row types `abc`, End and
// `Z`, lets the read go and keeps typing while the node leaves view, then types `e` and undoes
// twice: End ends the first typed run, and the keys after it are one more, in a play whose typed
// runs each came within a run's pause (`withinRunPause`).
// ---------------------------------------------------------------------------------------------

// A read reply leaves the shown list for the closed fold, which draws its replies only while it is
// open: the thread's read mark takes the oldest reply out of view between two keys.
// Native textarea editing and undo.
// SLOW(>=2s): seeds a thread of three unread replies, opens it in the Inbox's pane, types across
// its held read mark and undoes twice, in up to three plays.
test("inbox thread: a typed run while its read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, foldedThreadReply);
});

// The same fold in an answered ask's thread: the ask's read takes its oldest reply out of view
// between two keys. Native textarea editing and undo.
// SLOW(>=2s): seeds an answered ask with three unread replies, opens it in the Inbox's pane,
// types across its held read mark and undoes twice, in up to three plays.
test("ask reply: a typed run while the ask's read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, foldedAskReply);
});

// An ended session's row under Replied, no longer connected leaves the page once another of the
// reader's sessions reads its reply, and its section with it. Native textarea editing and undo.
// SLOW(>=2s): seeds an ended session with an unread reply, opens a live session's composer on the
// Agents page, types across another session's read and undoes twice, in up to three plays.
test("agent row composer: a typed run while another session reads an ended agent's reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, endedAgentReply);
});

// A thread item of today's Dashboard leaves the list once another of the reader's sessions reads
// its thread, while another item's box holds the focus. Native textarea editing and undo.
// SLOW(>=2s): seeds two unread threads on one issue, opens today's Dashboard, types in one item's
// box across another session's read of the other and undoes twice, in up to three plays.
test("dashboard thread item: a typed run while another session reads another item's thread is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, dashboardThreadRead);
});

// The opened record's row leaves Waiting on me once the record's own read mark lands, while the
// record's foot Reply holds the focus; the record stays open. Native textarea editing and undo.
// SLOW(>=2s): seeds an unread thread, opens it from Waiting on me in the new page's Threads view,
// types in the record's foot across its held read mark and undoes twice, in up to three plays.
test("threads record reply: a typed run while its read takes its row out of Waiting on me is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, recordThreadRead);
});

// The Inbox's wide bar draws More while it holds Mark all read, its one item there, and More
// leaves the page with it once the last unread thread's pane read lands.
// Native textarea editing and undo.
// SLOW(>=2s): seeds one unread thread, opens it in the Inbox's pane at 1280x720, types across its
// held read mark and undoes twice, in up to three plays.
test("inbox thread: a typed run while its read empties the wide bar's More is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, wideBarRead);
});

for (const place of ["past the window", "into a closed group"] as const) {
  // A row that leaves Needs you moves past the rows the Agents list's window draws, or into a
  // closed group, and either way off the page, while another row's composer holds the focus.
  // Native textarea editing and undo.
  // SLOW(>=2s): seeds thirty-four sessions with a question, a reply and thirty-two comments, opens
  // a row's composer on the Agents page, types across another session's read and undoes twice, in
  // up to three plays.
  test(`agent row composer: a typed run while another row moves out of Needs you ${place} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await typeAcrossRead(browser, page, movedOutOfNeedsYou(place));
  });
}
