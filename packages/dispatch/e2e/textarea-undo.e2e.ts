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
import { expect, type Page, test } from "./test";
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
import { busyPage, hides, queuedKeys, RUN_PAUSE, shows, withinRunPause } from "./undo-timing";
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
import {
  DOOR_ROWS,
  OFF_ISSUE_PERSON,
  QUERY,
  SESSION,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

async function fixTypingClock(page: Page): Promise<() => Promise<void>> {
  const first = await page.evaluate(() => Date.now());
  await page.clock.setFixedTime(first);
  await page.evaluate(() => {
    const stamp = (event: Event) => {
      if (event.target instanceof HTMLTextAreaElement) {
        Object.defineProperty(event, "timeStamp", { value: Date.now() - performance.timeOrigin });
      }
    };
    window.addEventListener("keydown", stamp, true);
    window.addEventListener("input", stamp, true);
  });
  return () => page.clock.setFixedTime(first + RUN_PAUSE + 100);
}

test("comment: a typed run is one undo step that redo gives back, and a caret key, a pause or Select All ends it @webkit @firefox", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const { redo, undo } = await chords(page);
  await field.focus();
  const advancePastPause = await fixTypingClock(page);
  const first = await readKeys(page, field, [
    ..."abc",
    "End",
    ..."Ze",
    undo,
    undo,
    redo,
    SELECT_ALL,
    "Delete",
    ..."abc",
  ]);
  await advancePastPause();
  const second = await readKeys(page, field, [
    ..."de",
    undo,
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
  ]);
  expect([...first, ...second]).toEqual([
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

test("comment: Chromium's own Undo command takes back a typed run as Ctrl+Z does", async ({
  page,
}) => {
  const field = await listBox(page, "comment");
  const { redo } = await chords(page);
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
  const advancePastPause = await fixTypingClock(page);
  const first = await readKeys(page, field, [..."abc"]);
  await advancePastPause();
  const second = await readKeys(page, field, [..."de"]);
  expect([...first, ...second]).toEqual([at("a"), at("ab"), at("abc"), at("abcd"), at("abcde")]);
  const undone = [await browserUndo(), ...(await readKeys(page, field, [redo]))];
  undone.push(await browserUndo(), await browserUndo());
  expect(undone).toEqual([at("abc"), at("abcde"), at("abc"), at("")]);
  const command = { cancelable: true, type: "historyUndo" };
  expect(await sent.jsonValue()).toEqual([command, command, command]);
});

// SLOW(>=2s): opens the issue's Conversation and keeps the page busy for 800 ms between two keys.
// If this test fails because it is brittle, delete it.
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
  expect([dKey.typed - c.typed, eKey.typed - dKey.typed].map((gap) => gap <= RUN_PAUSE)).toEqual([
    true,
    true,
  ]);
  expect(dKey.taken - c.taken).toBeGreaterThan(RUN_PAUSE);
  expect([b.typed - a.typed, c.typed - b.typed].map((gap) => gap <= RUN_PAUSE)).toEqual([
    true,
    true,
  ]);
  expect(await readKeys(page, field, [undo])).toEqual([at("")]);
});

// SLOW(>=2s): opens the issue's Conversation and keeps the page busy for 1 s across two runs.
// If this test fails because it is brittle, delete it.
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
  expect([dKey.typed - cKey.typed > RUN_PAUSE, eKey.typed - dKey.typed <= RUN_PAUSE]).toEqual([
    true,
    true,
  ]);
  expect(dKey.taken - cKey.taken).toBeLessThan(RUN_PAUSE);
  expect(await readKeys(page, field, [undo])).toEqual([at("abc")]);
});

for (const detour of ["names", "names no"] as const) {
  // SLOW(>=2s): opens the issue's Conversation, types across a scripted focus detour and undoes
  // If this test fails because it is brittle, delete it.
  test(`comment: a focus detour to another control that ${detour} element between two keys ends the typed run @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const played = await withinRunPause(browser, page, [[0, 0]], async (page) => {
      const field = await listBox(page, "comment");
      const detoured = await field.evaluateHandle((node, named) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        const seen = { at: "" };
        const page = node.ownerDocument;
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
  // SLOW(>=2s): opens the frame, types beside a real update banner, and undoes once, in up to
  // If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens the Agents page's broadcast, then types and undoes in it.
// If this test fails because it is brittle, delete it.
test("broadcast: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, broadcastBox);
});

// SLOW(>=2s): opens Request changes on an approval request, then types and undoes in its reason.
// If this test fails because it is brittle, delete it.
test("approval reason: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, approvalReasonBox);
});

// SLOW(>=2s): opens the session's live view, then types and undoes in its composer.
// If this test fails because it is brittle, delete it.
test("agent live composer: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, liveComposerBox);
});

// SLOW(>=2s): opens the session's live view and presses Send with nothing typed before typing.
// If this test fails because it is brittle, delete it.
test("agent live composer: a typed run after a refused Send is one undo step", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedLiveComposer);
});

// SLOW(>=2s): opens the issue page, presses its Send with nothing typed, then types and undoes.
// If this test fails because it is brittle, delete it.
test("issue page composer: a typed run after a refused Send is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedIssueComposer);
});

for (const send of ["Answer over options", "Ask back", "Reply"] as const) {
  // SLOW(>=2s): opens the ask's box in the Inbox, presses its refused send, then types and undoes.
  // If this test fails because it is brittle, delete it.
  test(`${send === "Reply" ? "ask reply" : "ask answer"}: a typed run after a refused ${send} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await expectPlainRun(browser, page, refusedAskBox(send));
  });
}

// SLOW(>=2s): opens a free-text ask's box in the Inbox, then types and undoes in it.
// If this test fails because it is brittle, delete it.
test("ask answer: a typed run that ends a free-text Answer's refusal is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, freeTextAnswerBox);
});

// SLOW(>=2s): opens the issue's Conversation beside its margin, then types, deletes and undoes a
// If this test fails because it is brittle, delete it.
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

test("ask answer shared with the margin: an undo in either box takes back the draft's newest typed run @webkit @firefox", async ({
  page,
}) => {
  const { other, typed } = await sharedAnswerBoxes(page);
  const { undo } = await chords(page);
  await typed.focus();
  const advancePastPause = await fixTypingClock(page);
  const first = await readKeys(page, typed, [..."abc"]);
  await advancePastPause();
  const second = await readKeys(page, typed, [..."de"]);
  expect([...first, ...second]).toEqual([at("a"), at("ab"), at("abc"), at("abcd"), at("abcde")]);
  const [inTyped] = await readKeys(page, typed, [undo]);
  await expect(other).toHaveValue(inTyped.value);
  await other.focus();
  const [inOther] = await readKeys(page, other, [undo]);
  await expect(other).toBeFocused();
  await expect(typed).toHaveValue(inOther.value);
  expect([inTyped, inOther]).toEqual([at("abc"), at("")]);
});

for (const box of ["comment", "agent live composer"] as const) {
  for (const door of ["[[", "@", "#"] as const) {
    const typed = `${door}${QUERY}`;
    // SLOW(>=2s): opens the box's page, types until its list empties, deletes back to its rows,
    // If this test fails because it is brittle, delete it.
    test(`${box}: a typed run through a ${door} list that empties is one undo step @webkit @firefox`, async ({
      browser,
      page,
    }) => {
      const run = await withinRunPause(browser, page, [[3, 4]], throughEmptiedList(box, door));
      expect(run.readings).toEqual([at(`${typed}Ze`), at(typed)]);
    });
  }

  const opened = `@${QUERY}`;
  // SLOW(>=2s): opens the box's page, types until its list closes and opens, and undoes once, in up
  // If this test fails because it is brittle, delete it.
  test(`${box}: a typed run through a list that closes and opens again is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const run = await withinRunPause(browser, page, [[2, 3]], throughReopenedList(box));
    expect(run.readings).toEqual([at(`${opened} q #${QUERY}`), at(opened)]);
  });

  // SLOW(>=2s): opens the box's page, types until its list shows its rows, presses ↓, types once
  // If this test fails because it is brittle, delete it.
  test(`${box}: a typed run across an arrow key the open list takes is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const run = await withinRunPause(browser, page, [[0, 1]], throughListArrow(box));
    expect(run.readings).toEqual([at(`${opened}i`), at("")]);
  });
}

// SLOW(>=2s): opens the live view with two commands, types until its list closes, and undoes, in
// If this test fails because it is brittle, delete it.
test("agent live composer: a typed run through the / list as it narrows and closes is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[2, 4]], throughSlashList);
  expect(run.readings).toEqual([at("/compQe"), at("/com")]);
});

// SLOW(>=2s): opens the session's live view, then holds each of three turn changes, types across
// If this test fails because it is brittle, delete it.
test("agent live composer: a typed run while the agent's turn starts, streams and ends is one undo step @webkit @firefox", async ({
  page,
}) => {
  const { answer, field, hold, last, nextAnswer, stop, turn, writing } = await liveTurns(page, [
    { at: 1_000, id: "turn-ask", role: "user", text: "Run the builds." },
    { at: 2_000, id: "turn-first", role: "assistant", text: "Starting them now." },
  ]);
  const bold = "**Checking** the builds";
  const list = "- Checking\n- the builds";
  await typeAcrossUpdate(field, hold, {
    landed: () => shows(stop),
    reset: async () => {
      await turn(false);
      await expect(stop).toBeHidden();
    },
    write: () => turn(true),
  });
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

// SLOW(>=2s): opens the issue's Conversation, then up to five times holds an update, types across
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens the issue's Conversation, replaces a written mention and undoes once.
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens the issue's Conversation, takes one of two references out and undoes once.
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens the issue's Conversation, types an issue's address while its summary is held,
// If this test fails because it is brittle, delete it.
test("comment: a typed run through a reference whose target answers between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const { address, readings } = await withinRunPause(browser, page, [[0, 2]], throughAnswer);
  expect(readings).toEqual([at(`See ${address} now please`), at("")]);
});

// SLOW(>=2s): opens the issue's Conversation over a comment citing another issue, waits out its
// If this test fails because it is brittle, delete it.
test("comment: a typed run while a cited issue's status moves between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 2]], acrossStatusMove);
  expect(run.readings).toEqual([at(`abcd${run.landing}e`), at("")]);
});

// SLOW(>=2s): opens the issue's Conversation with its cards unread, lets the read mark through
// If this test fails because it is brittle, delete it.
test("comment: a typed run while the Conversation's New marks clear is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 1]], acrossNewMarks);
  expect(run.readings).toEqual([at(`abc${run.landing}Ze`), at("")]);
});

// SLOW(>=2s): opens the issue's Conversation over a comment embedding a picture whose bytes are
// If this test fails because it is brittle, delete it.
test("comment: a typed run while a body's picture fails between two keys is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const run = await withinRunPause(browser, page, [[0, 2]], acrossFailedPicture);
  expect(run.readings).toEqual([at("abcde"), at("")]);
});

for (const box of ["comment", "agent live composer"] as const) {
  // SLOW(>=2s): opens the box's page, types a trigger, picks a person and undoes the pick, in up to
  // If this test fails because it is brittle, delete it.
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
      const run = await typeThroughList(field, [{ keys: "next" }], 2);
      return { ...run, picked };
    });
    expect(play.readings.slice(1).map(({ value }) => value)).toEqual([play.picked, typed]);
  });
}

// SLOW(>=2s): opens the issue's Conversation, types words and a session's name, picks the session
// If this test fails because it is brittle, delete it.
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
    const run = await typeThroughList(
      field,
      [...typed].map((keys) => ({ keys })),
      0
    );
    expect(run.steps).toEqual([...typed].map((_, index) => at(typed.slice(0, index + 1))));
    const list = refPicker(page);
    await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
    await expect(highlightedRow(list)).toContainText(SESSION.title);
    const before = await reading(field);
    return {
      inputs: run.inputs,
      readings: [before, ...(await readKeys(page, field, ["Enter", undo, redo, undo, undo]))],
    };
  });
  expect(play.readings).toEqual([at(typed), at(picked), at(typed), at(picked), at(typed), at("")]);
});

const PERSON_PICKED = `[${PERSON_TRIGGER}](dispatch://person/${OFF_ISSUE_PERSON})`;

for (const box of ["comment", "agent live composer"] as const) {
  for (const after of [" tail", "tail"] as const) {
    const typed = `${PERSON_TRIGGER}${after}`;
    const picked = box === "comment" ? `${PERSON_PICKED}${after}` : `${PERSON_PICKED} tail`;
    const caret = box === "comment" ? PERSON_PICKED.length : picked.length;
    // SLOW(>=2s): opens the box's page, types text and then a trigger and a name before it, picks
    // If this test fails because it is brittle, delete it.
    test(`${box}: a pick before ${after === " tail" ? "a space and text" : "text"} is an undo step whose redo puts back its caret @webkit @firefox`, async ({
      page,
    }) => {
      const field = await triggerBeforeText(page, box, after);
      const { redo, undo } = await chords(page);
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
  // SLOW(>=2s): opens the issue's Conversation, types a list, selects its last word and indents
  // If this test fails because it is brittle, delete it.
  test(`comment: a list Tab over a ${direction} selection undoes to that selection and redoes to the one it carried @webkit @firefox`, async ({
    page,
  }) => {
    const field = await selectedListItem(page, direction);
    const { redo, undo } = await chords(page);
    const indented = "- one\n  - two";
    expect(await directedReading(field)).toEqual(selected(TWO_ITEMS, 8, 11, direction));
    expect(await readDirectedKeys(page, field, ["Tab", undo, redo])).toEqual([
      selected(indented, 10, 13, direction),
      selected(TWO_ITEMS, 8, 11, direction),
      selected(indented, 10, 13, direction),
    ]);
  });
}

// SLOW(>=2s): opens the session's live view, types a command's start, picks it and undoes the pick.
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens the session's live view, types a mode's start, picks it with Enter and undoes.
// If this test fails because it is brittle, delete it.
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
  // SLOW(>=2s): opens the live composer, types around a mode trigger, then picks, undoes and redoes.
  // If this test fails because it is brittle, delete it.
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
  // SLOW(>=2s): uploads to a real draft, undoes the append, then loads the saved draft again.
  // If this test fails because it is brittle, delete it.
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
    const picture = box === "comment" || box === "agent live composer";
    const name = picture ? "undo-shot.png" : "undo-notes.md";
    const owner = box === "agent live composer" ? `agent/${SESSION.session_id}` : world.host;
    const reference = `dispatch://${owner}/artifact/${picture ? "undo-shot-png" : "undo-notes-md"}`;
    const added = picture ? `![${name}](${reference}@v1)` : reference;
    const pane = box === "ask answer" ? paneScroller(page) : undefined;
    try {
      if (picture) await pastePicture(field, name);
      else await pasteFile(field, name, "Notes for the review.\n");
      await expect.poll(held.posts).toBe(1);
      await expect(field).toBeFocused();
      if (pane !== undefined) await expect(pane).toHaveAttribute(MARK_ATTRIBUTE);
      await field.evaluate((node) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        node.setSelectionRange(2, 2);
      });
      held.release();
      await expect(field).toHaveValue(`${typed} ${added}`);
      if (pane !== undefined) await expect(pane).not.toHaveAttribute(MARK_ATTRIBUTE);
      const edited = await reading(field);
      await field.press(undo);
      expect([edited, await reading(field)]).toEqual([at(`${typed} ${added}`), at(typed, 2)]);
      await expect(await open()).toHaveValue(typed);
    } finally {
      held.release();
    }
  });
}

for (const focus of ["another control", "none"] as const) {
  // SLOW(>=2s): holds a real upload while focus leaves its box, undoes it, then reloads its draft.
  // If this test fails because it is brittle, delete it.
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
      expect(await reading(field)).toEqual(at(""));
      await page.reload();
      await expect(field).toHaveValue("");
    } finally {
      held.release();
    }
  });
}

// SLOW(>=2s): opens a requirement row's editor in the outline and uploads a real file into it.
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): opens a requirement row's editor in the outline and types a list into its box.
// If this test fails because it is brittle, delete it.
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
  await page.keyboard.type("b");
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
  // SLOW(>=2s): quotes twice into a real box, undoes, then loads its saved draft, in up to three
  // If this test fails because it is brittle, delete it.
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
        await field.pressSequentially("Z");
        const undone = await readKeys(page, field, [undo, undo, undo]);
        return { before, field, inputs: words.inputs, page, target, undo, undone };
      },
      async ({ before, field, page, target, undo, undone }) => {
        expect(undone).toEqual([at(target.quoted), before, at("")]);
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

// SLOW(>=2s): puts a typed reply away, opens its box with a quote, undoes, then loads the draft.
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): replies to a session's comment on the Conversation tab, quotes it, then undoes.
// If this test fails because it is brittle, delete it.
test("comment: a quote after a reply's prefilled mention is one undo step @webkit @firefox", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  const agent = asSession(SESSION);
  const words = "Ready to ship.";
  await createComment(world.host, { body: words }, agent);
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

// SLOW(>=2s): opens an issue whose spec holds a decision block, types and undoes in its answer,
// If this test fails because it is brittle, delete it.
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

// SLOW(>=2s): seeds a thread of three unread replies, opens it in the Inbox's pane, types across
// If this test fails because it is brittle, delete it.
test("inbox thread: a typed run while its read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, foldedThreadReply);
});

// SLOW(>=2s): seeds an answered ask with three unread replies, opens it in the Inbox's pane,
// If this test fails because it is brittle, delete it.
test("ask reply: a typed run while the ask's read folds an earlier reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, foldedAskReply);
});

// SLOW(>=2s): seeds an ended session with an unread reply, opens a live session's composer on the
// If this test fails because it is brittle, delete it.
test("agent row composer: a typed run while another session reads an ended agent's reply is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, endedAgentReply);
});

// SLOW(>=2s): seeds two unread threads on one issue, opens today's Dashboard, types in one item's
// If this test fails because it is brittle, delete it.
test("dashboard thread item: a typed run while another session reads another item's thread is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, dashboardThreadRead);
});

// SLOW(>=2s): seeds an unread thread, opens it from Waiting on me in the new page's Threads view,
// If this test fails because it is brittle, delete it.
test("threads record reply: a typed run while its read takes its row out of Waiting on me is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, recordThreadRead);
});

// SLOW(>=2s): seeds one unread thread, opens it in the Inbox's pane at 1280x720, types across its
// If this test fails because it is brittle, delete it.
test("inbox thread: a typed run while its read empties the wide bar's More is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await typeAcrossRead(browser, page, wideBarRead);
});

for (const place of ["past the window", "into a closed group"] as const) {
  // SLOW(>=2s): seeds thirty-four sessions with a question, a reply and thirty-two comments, opens
  // If this test fails because it is brittle, delete it.
  test(`agent row composer: a typed run while another row moves out of Needs you ${place} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await typeAcrossRead(browser, page, movedOutOfNeedsYou(place));
  });
}
