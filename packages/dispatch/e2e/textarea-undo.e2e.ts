/** @stack real each Dispatch box that is a textarea keeps its own undo history
 *  (`features/conversation/textarea-history.ts`), so one undo takes back a typed run and leaves
 *  the text and caret as they stood before it, alike in Chromium, Firefox and WebKit, whatever the
 *  page changes between two keys: a list beside the box that narrows, closes or opens again, a
 *  refusal line, a reference's answer, a status, a read mark, a turn of the session's, a read that
 *  folds, hides or moves a node. A pause longer than 500 ms, a caret key, Select All and a deletion
 *  of a selection end a run; a pick, a Quote reply and an attachment's reference are steps of their
 *  own, whose undo puts back the text and, for an already drawn box, the selection it held just
 *  before them; redo gives back what undo took, two boxes of one ask's draft keep one history,
 *  and Chromium's own Undo command acts as the key does. A row that holds a run whole across a
 *  page change times its direct keyboard inputs by their key events and plays again until each
 *  input of the run came within 500 ms of the one before, failing when no play of a bounded few
 *  does. Rows assert text and, where checked, caret or selection after edits and undo. */
import { setTimeout as sleep } from "node:timers/promises";
import { CONTROL } from "../web/src/components/control-names";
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
import { expectTimeout } from "./expect-timeout";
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
import { modKey } from "./keyboard-palette";
import { isLiveSocketUrl } from "./live-socket-watch";
import { highlightedRow, pickerRows, refPicker } from "./ref-picker";
import { resetDatabase } from "./seed";
import { holdPosts, pasteFile, pastePicture } from "./sends";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import {
  DOOR_ROWS,
  OFF_ISSUE_PERSON,
  QUERY,
  SESSION,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

/** Select All, the engine's own command, in the chord of the machine the browser runs on, which
 *  `ControlOrMeta` picks. */
const SELECT_ALL = "ControlOrMeta+a";

/** Undo's and Redo's chords as a Dispatch box reads them (`undoKeyOf`): Cmd where the page's user
 *  agent names a Mac, as Playwright's WebKit's does on any machine, and Ctrl elsewhere (`modKey`).
 *  `ControlOrMeta` picks by the machine instead, so in that WebKit it presses Ctrl, which reaches
 *  the box only through WebKit's own Undo and Redo commands, and only while WebKit holds an edit
 *  of its own to take back or give back. */
async function chords(page: Page): Promise<{ readonly redo: string; readonly undo: string }> {
  const mod = await modKey(page);
  return { redo: `${mod}+Shift+z`, undo: `${mod}+z` };
}

/** The longest pause between two keys of one typed run (R1): prosemirror-history's
 *  `newGroupDelay`, by which the box's history groups its inputs, each timed when its key was
 *  typed (`inputClock`). */
const RUN_PAUSE = 500;

/** A typed run a row claims whole: the indexes of its first and last steps, or keys, both
 *  included. */
type ClaimedRun = readonly [first: number, last: number];

/** When the inputs of each step, or key, of a row's typing were typed (`inputClock`). */
type InputTimes = readonly (readonly number[])[];

/** The longest pause, by `inputs`, between two inputs of one of the `claimed` runs: a typed run
 *  (R1) has none longer than RUN_PAUSE. Fails on a claimed step that made no input, since no pause
 *  could be read of it. */
function longestPause(inputs: InputTimes, claimed: readonly ClaimedRun[]): number {
  let longest = 0;
  for (const [first, last] of claimed) {
    const steps = inputs.slice(first, last + 1);
    if (steps.length !== last - first + 1 || steps.some((step) => step.length === 0)) {
      throw new Error(`a step from ${first} to ${last} of a claimed run made no input`);
    }
    const times = steps.flat();
    for (let index = 1; index < times.length; index += 1) {
      longest = Math.max(longest, times[index] - times[index - 1]);
    }
  }
  return longest;
}

/** How many fresh scenarios `withinRunPause` plays before it fails for want of one whose claimed
 *  runs each came within a run's pause. */
const SCENARIO_TRIES = 3;

/** Plays `scenario` until a play types each of its `claimed` runs with no pause longer than
 *  RUN_PAUSE between two inputs, and answers what that play typed. A slower play typed no run by
 *  R1's own terms, so what its undo did shows nothing of R1, and it is read neither as a pass nor
 *  as a fault. The first play is on the row's own page; each later one closes the page before it,
 *  empties the database (`resetDatabase`) and plays on the page of a context of its own signed in
 *  as alice (`asUser`), so its seed, its page and its box's history are all new. Fails when none
 *  of SCENARIO_TRIES plays does, naming the longest pause of each. */
async function withinRunPause<T extends { readonly inputs: InputTimes }>(
  browser: Browser,
  page: Page,
  claimed: readonly ClaimedRun[],
  scenario: (page: Page) => Promise<T>
): Promise<T> {
  const pauses: number[] = [];
  let context: BrowserContext | undefined;
  let current = page;
  try {
    for (let play = 0; play < SCENARIO_TRIES; play += 1) {
      if (play > 0) {
        if (context === undefined) await current.close();
        else await context.close();
        await resetDatabase();
        context = await asUser(browser, "alice");
        current = await context.newPage();
      }
      const typed = await scenario(current);
      const longest = longestPause(typed.inputs, claimed);
      if (longest <= RUN_PAUSE) return typed;
      pauses.push(longest);
    }
  } finally {
    await context?.close();
  }
  throw new Error(
    `no play of ${SCENARIO_TRIES} typed its runs with each input within ${RUN_PAUSE} ms of the one before: ${pauses.join(", ")} ms`
  );
}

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

/** A reading of `value` with the caret at `start`, its end unless given, or `[start, end)`
 *  selected. */
function at(value: string, start = value.length, end = start): Reading {
  return { end, start, value };
}

/** Presses `key` in whatever holds the page's focus, moving no focus first: a character as typed,
 *  any other key as pressed. */
async function pressKey(page: Page, key: string): Promise<void> {
  if (key.length === 1) await page.keyboard.type(key);
  else await page.keyboard.press(key);
}

/** What a row types, a letter a key, while it waits for a change to land between two keys. */
const LANDING_KEYS = "fghijklmnopqrstuvwxy".repeat(3);

/** Starts `land` and types at most 60 letters (`LANDING_KEYS.length`) into whatever holds the focus
 *  while the action and its settled page assertions are pending. Answers the letters typed once
 *  both have finished; the caller then types its next key after the observed change. The caller
 *  records input times with `inputClock`, and `withinRunPause` checks the gaps against RUN_PAUSE.
 *  Fails if the change is still pending after the last letter, joining both promises on failure
 *  too, so neither an action nor a key is left running. */
async function typeWhileLanding(page: Page, land: () => Promise<void>): Promise<string> {
  let finished = false;
  const landing = land().finally(() => {
    finished = true;
  });
  const typing = (async () => {
    let typed = "";
    for (const letter of LANDING_KEYS) {
      if (finished) return typed;
      // Pace real keys so the finite supply covers a server round trip without a typing pause.
      await page.keyboard.type(letter, { delay: 50 });
      typed += letter;
    }
    if (finished) return typed;
    throw new Error(`the change had not landed after ${LANDING_KEYS.length} keys`);
  })();
  // Observe rejection at once; `finished` stops typing after the current key even on failure.
  const [changed, typed] = await Promise.allSettled([landing, typing]);
  if (changed.status === "rejected") throw changed.reason;
  if (typed.status === "rejected") throw typed.reason;
  return typed.value;
}

/** Presses each of `keys` as `pressKey` does, and reads `field` after each. */
async function readKeys(page: Page, field: Locator, keys: readonly string[]): Promise<Reading[]> {
  const readings: Reading[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    readings.push(await reading(field));
  }
  return readings;
}

/** What `readTimedKeys` read: when each key's inputs were typed, and the box after each key. */
interface TimedKeys {
  readonly inputs: InputTimes;
  readonly readings: readonly Reading[];
}

/** Times the direct keyboard inputs used in the claimed runs. The first input after the latest
 *  keydown, before keyup, takes that keydown's `timeStamp` if it was not cancelled; any other input
 *  takes its own. Each stamp is converted with the page's fixed time origin. This recorder does
 *  not reproduce `typedTime`'s input matching or focus rules in
 *  `features/conversation/textarea-history.ts`. A busy page can handle keys late; these runs are
 *  timed by when their keys were typed (R1). `times` holds each time read since the caller last
 *  emptied it, `stop` takes the listeners off, and `node` is the box itself, which a row reads
 *  through the handle rather than by looking the box up again: in a large page the look-up's
 *  accessibility query can take longer than a run's pause. */
function inputClock(field: Locator) {
  return field.evaluateHandle((node) => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const times: number[] = [];
    let pressed: KeyboardEvent | undefined;
    const down = (event: Event) => {
      pressed = event instanceof KeyboardEvent ? event : undefined;
    };
    const up = () => {
      pressed = undefined;
    };
    const record = (event: Event) => {
      const key = pressed !== undefined && !pressed.defaultPrevented ? pressed : undefined;
      pressed = undefined;
      times.push(performance.timeOrigin + (key ?? event).timeStamp);
    };
    const listeners = [
      ["keydown", down],
      ["keyup", up],
      ["input", record],
    ] as const;
    for (const [type, listener] of listeners) node.addEventListener(type, listener, true);
    const stop = () => {
      for (const [type, listener] of listeners) node.removeEventListener(type, listener, true);
    };
    const read = () => ({
      box: { end: node.selectionEnd, start: node.selectionStart, value: node.value },
      focused: node.ownerDocument.activeElement === node,
      made: times.splice(0),
    });
    return { node, read, stop, times };
  });
}

/** Presses each of `keys` as `readKeys` does, reading `field` and when each input the key made
 *  was typed (`inputClock`), in one read. */
async function readTimedKeys(
  page: Page,
  field: Locator,
  keys: readonly string[]
): Promise<TimedKeys> {
  const clock = await inputClock(field);
  const inputs: number[][] = [];
  const readings: Reading[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    const { box, made } = await clock.evaluate(({ read }) => read());
    inputs.push(made);
    readings.push(box);
  }
  await clock.evaluate(({ stop }) => stop());
  await clock.dispose();
  return { inputs, readings };
}

/** `field` read now, then after each of `undos` presses of `undo`. */
async function undoAndRead(field: Locator, undos: number, undo: string): Promise<Reading[]> {
  const readings = [await reading(field)];
  for (let pressed = 0; pressed < undos; pressed += 1) {
    await field.press(undo);
    readings.push(await reading(field));
  }
  return readings;
}

function commentBox(page: Page): Locator {
  return page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { exact: true, name: "Comment" });
}

/** The Conversation's `New` marks that show. */
function shownNewMarks(page: Page): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .getByText("New", { exact: true })
    .filter({ visible: true });
}

function liveComposer(page: Page): Locator {
  return page.getByTestId("agent-composer").locator("textarea");
}

/** One step of a row's typing: its edit, then what the row waits for the page to show before the
 *  next step. */
interface ListStep {
  /** How the step makes its edit: `keys` typed a key at a time (the default), pressed as one key
   *  (`press`), or written over the whole box as one edit (`fill`). */
  readonly by?: "fill" | "press";
  readonly keys: string;
  readonly until?: () => Promise<void>;
}

/** Makes `step`'s edit in `field`. */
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

/** What `typeThroughList` read of a box. */
interface TypedRun {
  /** When each step's inputs came: none for a step that made no input. */
  readonly inputs: InputTimes;
  /** The box after the typing, then after each undo. */
  readonly readings: readonly Reading[];
  /** The box after each step's edit, before its wait. */
  readonly steps: readonly Reading[];
}

/** A `TypedRun` whose run went on while a change landed: the letters `typeWhileLanding` typed. */
interface LandedRun extends TypedRun {
  readonly landing: string;
}

/** Types `steps` into `field`, each step's edit then its wait, and undoes `undos` times, once
 *  unless a row asks otherwise, in the chord the box reads (`chords`). */
async function typeThroughList(
  field: Locator,
  steps: readonly ListStep[],
  undos = 1
): Promise<TypedRun> {
  await field.focus();
  const clock = await inputClock(field);
  const inputs: number[][] = [];
  const edited: Reading[] = [];
  let focused = true;
  for (const step of steps) {
    // Keys typed a key at a time go to the box while it holds the focus, with no look-up of it.
    if (step.by === undefined && focused) await field.page().keyboard.type(step.keys);
    else await makeStep(field, step);
    const after = await clock.evaluate(({ read }) => read());
    inputs.push(after.made);
    edited.push(after.box);
    focused = after.focused;
    if (step.until !== undefined) {
      await step.until();
      // Whatever the wait typed stays in `times`, for the next step's read.
      focused = await clock.evaluate(({ node }) => node.ownerDocument.activeElement === node);
    }
  }
  await clock.evaluate(({ stop }) => stop());
  await clock.dispose();
  const { undo } = await chords(field.page());
  return { inputs, readings: await undoAndRead(field, undos, undo), steps: edited };
}

/** The steps of a box's plain run: `abc` a key at a time, End, then `Ze`. */
const PLAIN_RUN: readonly ListStep[] = [
  { keys: "abc" },
  { by: "press", keys: "End" },
  { keys: "Ze" },
];

/** The typed runs of the plain run: `abc`, and `Ze`. */
const PLAIN_RUNS: readonly ClaimedRun[] = [
  [0, 0],
  [2, 2],
];

/** Types the plain run into the box `open` draws on its page, empty, and undoes twice, in a play
 *  whose typed runs each came within a run's pause (`withinRunPause`): End ends the first typed
 *  run, so the first undo takes back `Ze` and the second `abc` (R1). */
async function expectPlainRun(
  browser: Browser,
  page: Page,
  open: (page: Page) => Promise<Locator>
): Promise<void> {
  const run = await withinRunPause(browser, page, PLAIN_RUNS, async (page) => {
    const field = await open(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const run = await typeThroughList(field, PLAIN_RUN, 2);
    expect(run.steps).toEqual([at("abc"), at("abc"), at("abcZe")]);
    return run;
  });
  expect(run.readings).toEqual([at("abcZe"), at("abc"), at("")]);
}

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

// The browser's own Undo, as its Edit menu sends it: Chromium's DevTools protocol runs the editing
// command, which sends the box a cancelable `historyUndo`, and the box answers it from its own
// history as it answers Ctrl+Z, so the pause longer than a run's splits `abcde` in two (R1). A
// redo by the key between two of them comes from the same history. Chromium alone takes the
// command from the protocol.
// SLOW(>=2s): opens the issue's Conversation, types two runs, then undoes them by the command.
test("comment: Chromium's own Undo command takes back a typed run as Ctrl+Z does", async ({
  page,
}) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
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
  expect(await readKeys(page, field, [..."abc"])).toEqual([at("a"), at("ab"), at("abc")]);
  // A pause longer than a run's, on purpose: it ends the typed run, so the command takes back `de`
  // alone (R1). The wait is the row's boundary, not a wait for the page.
  await page.waitForTimeout(RUN_PAUSE + 100);
  expect(await readKeys(page, field, [..."de"])).toEqual([at("abcd"), at("abcde")]);
  expect(await browserUndo()).toEqual(at("abc"));
  expect(await readKeys(page, field, [redo])).toEqual([at("abcde")]);
  expect([await browserUndo(), await browserUndo()]).toEqual([at("abc"), at("")]);
  const command = { cancelable: true, type: "historyUndo" };
  expect(await sent.jsonValue()).toEqual([command, command, command]);
});

/** One key a test types through Chromium's DevTools protocol, and the page's two clocks of it. */
interface QueuedKey {
  readonly key: string;
  /** When the page took the keydown, by `performance.now()`. */
  readonly taken: number;
  /** When the key was typed: the keydown's own `timeStamp`, on the same clock. */
  readonly typed: number;
}

/** Types keys into what holds the page's focus through Chromium's DevTools protocol, each stamped
 *  with when it was sent and none waiting for the page, so keys typed while the page is busy queue
 *  behind it as a person's keys do; and reads each keydown's two clocks off `field`. */
async function queuedKeys(page: Page, field: Locator) {
  const seen = await field.evaluateHandle((node) => {
    const keys: QueuedKey[] = [];
    node.addEventListener("keydown", (event) => {
      if (event instanceof KeyboardEvent) {
        keys.push({ key: event.key, taken: performance.now(), typed: event.timeStamp });
      }
    });
    return keys;
  });
  const cdp = await page.context().newCDPSession(page);
  return {
    /** The keydown of each of `keys`, in that order. */
    read: async (keys: readonly string[]): Promise<QueuedKey[]> => {
      const found = await seen.evaluate(
        (all, wanted) => wanted.map((key) => all.find((entry) => entry.key === key)),
        keys
      );
      return found.map((entry, index) => {
        if (entry === undefined) throw new Error(`${keys[index]} made no keydown`);
        return entry;
      });
    },
    /** Sends `key` now, and answers the sends, which settle once the page has taken it. */
    type: (key: string): Promise<unknown>[] => {
      const code = `Key${key.toUpperCase()}`;
      const windowsVirtualKeyCode = key.toUpperCase().charCodeAt(0);
      const timestamp = Date.now() / 1000;
      return [
        cdp.send("Input.dispatchKeyEvent", {
          code,
          key,
          text: key,
          timestamp,
          type: "keyDown",
          unmodifiedText: key,
          windowsVirtualKeyCode,
        }),
        cdp.send("Input.dispatchKeyEvent", {
          code,
          key,
          timestamp,
          type: "keyUp",
          windowsVirtualKeyCode,
        }),
      ];
    },
  };
}

/** Holds the page's main thread for `ms`, as a long render holds it; the row does not wait for it
 *  before its next keys. */
function busyPage(page: Page, ms: number): Promise<void> {
  return page.evaluate((busy) => {
    const start = performance.now();
    while (performance.now() - start < busy) {
      // The page's main thread is held.
    }
  }, ms);
}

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
  const [c, dKey, eKey] = await keys.read(["c", "d", "e"]);
  // The row's scope: the keys came within a run's pause of each other, and the page took `d` more
  // than a run's pause after `c`.
  expect([dKey.typed - c.typed, eKey.typed - dKey.typed].map((gap) => gap <= RUN_PAUSE)).toEqual([
    true,
    true,
  ]);
  expect(dKey.taken - c.taken).toBeGreaterThan(RUN_PAUSE);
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
  /** One play of the row: `abc`, End, then `Z` and `e` with the column's room changed between
   *  them, undone once. */
  const acrossRoom = async (page: Page): Promise<TypedRun> => {
    const issue = await seedRefusedMove();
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
    const changeRoom = async () => {
      if (pass === "takes room") {
        await page.evaluate(() => window.dispatchEvent(new Event("focus")));
        await settled((within) => expect(updateBanner(page)).toBeVisible(within));
        await settled((within) => expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after", within));
      } else if (pass === "releases room") {
        // Dispatch the notice's own dismissal without a focus change splitting the typed run.
        await updateBanner(page)
          .getByRole("button", { name: "Dismiss update notice" })
          .dispatchEvent("click");
        await settled((within) => expect(updateBanner(page)).toHaveCount(0, within));
        await settled((within) => expect(column).not.toHaveAttribute(MARK_ATTRIBUTE, within));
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
          const bothHalves = () =>
            resize.evaluate(({ changes }) => changes.includes("after") && changes.includes(null));
          await expect.poll(bothHalves, { intervals: [16] }).toBe(true);
          await settled((within) =>
            expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after", within)
          );
        } finally {
          await resize.evaluate(({ observer }) => observer.disconnect());
          await resize.dispose();
        }
      }
      if (pass !== "releases room") {
        const clearance = () =>
          column.evaluate(
            (box, property) => Number.parseFloat(box.style.getPropertyValue(property)) || 0,
            CLEARANCE_PROPERTY
          );
        await expect.poll(clearance, { intervals: [16] }).toBeGreaterThan(0);
      }
      await settled((within) => expect(field).toBeFocused(within));
    };
    const run = await typeThroughList(field, [
      { keys: "abc" },
      { by: "press", keys: "End" },
      { keys: "Z", until: changeRoom },
      { keys: "e" },
    ]);
    expect(run.steps).toEqual([at("abc"), at("abc"), at("abcZ"), at("abcZe")]);
    return run;
  };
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
    const run = await withinRunPause(browser, page, [[2, 3]], acrossRoom);
    expect(run.readings).toEqual([at("abcZe"), at("abc")]);
  });
}

/** Opens the Agents page's broadcast with the session picked, and answers its box. */
async function broadcastBox(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto("/agents");
  await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
  const region = page.getByRole("region", { name: "Broadcast" });
  return region.getByRole("textbox", { name: "Broadcast message" });
}

// Send's own reason line, "Type a message first.", leaves the page at the first key.
// SLOW(>=2s): opens the Agents page's broadcast, then types and undoes in it.
test("broadcast: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, broadcastBox);
});

/** Opens Request changes on an approval request, and answers its reason's box. */
async function approvalReasonBox(page: Page): Promise<Locator> {
  const world = await seedWritingBoxes();
  await requestApproval(world.spec, {}, asSession(SESSION));
  await page.goto(`/issues/${world.host}`);
  await page.getByRole("button", { name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  return dialog.getByRole("textbox", { name: "Reason" });
}

// The dialog's refusal line, "Say what needs to change.", leaves the page at the first key.
// SLOW(>=2s): opens Request changes on an approval request, then types and undoes in its reason.
test("approval reason: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, approvalReasonBox);
});

/** Opens the session's live view, and answers its composer. */
async function liveComposerBox(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  return liveComposer(page);
}

// `react-textarea-autosize` writes a hidden textarea's value on every change to measure the box.
// SLOW(>=2s): opens the session's live view, then types and undoes in its composer.
test("agent live composer: a typed run is one undo step", async ({ browser, page }) => {
  await expectPlainRun(browser, page, liveComposerBox);
});

/** Opens the session's live view and presses Send with nothing typed, and answers its composer. */
async function refusedLiveComposer(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const composer = page.getByTestId("agent-composer");
  await composer.getByRole("button", { exact: true, name: "Send" }).click({ force: true });
  await expect(composer.getByTestId("agent-composer-hint")).toHaveText("Type a message first.");
  return liveComposer(page);
}

// After a refused Send, the line under the box loses its reason's text node at the first key.
// SLOW(>=2s): opens the session's live view and presses Send with nothing typed before typing.
test("agent live composer: a typed run after a refused Send is one undo step", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedLiveComposer);
});

/** Opens the issue page and presses its Send with nothing typed, until its reason line shows, and
 *  answers its composer. */
async function refusedIssueComposer(page: Page): Promise<Locator> {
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
  return field;
}

// After a refused Send, the issue page line's reason line loses its words' Text node at the first
// key. Native textarea editing and undo.
// SLOW(>=2s): opens the issue page, presses its Send with nothing typed, then types and undoes.
test("issue page composer: a typed run after a refused Send is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await expectPlainRun(browser, page, refusedIssueComposer);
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
  /** Opens the ask's box in the Inbox and presses its send with the box empty, until the line
   *  under the box gives the refusal's reason, and answers the box. */
  const refusedAskBox = async (page: Page): Promise<Locator> => {
    const { button, card, field, reason } = await askSend(page, send);
    await button.focus();
    await button.scrollIntoViewIfNeeded();
    await button.click({ force: true });
    await expect(button).toBeFocused();
    const line = card.getByText(reason, { exact: true });
    await expect(line).toBeVisible();
    await expect(line).not.toHaveClass(/\bsr-only\b/);
    return field;
  };
  // After a refused press, the line under the box leaves the page at the first key. Over options
  // Answer stays refused as the box fills, so the line alone leaves; that key ends Ask back's and
  // Reply's refusal as well. Native textarea editing and undo.
  // SLOW(>=2s): opens the ask's box in the Inbox, presses its refused send, then types and undoes.
  test(`${send === "Reply" ? "ask reply" : "ask answer"}: a typed run after a refused ${send} is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    await expectPlainRun(browser, page, refusedAskBox);
  });
}

/** Opens a free-text ask's box in the Inbox, whose Answer gives its refusal's reason, and answers
 *  the box. */
async function freeTextAnswerBox(page: Page): Promise<Locator> {
  const { button, field, reason } = await askSend(page, "free-text Answer");
  await expect(button).toHaveAccessibleDescription(reason);
  return field;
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

/** The two boxes of the host's ask's answer draft, at a width that draws the margin: one on the
 *  Conversation's card and one on the margin's Needs you card, each shown and empty. */
async function sharedAnswerBoxes(
  page: Page
): Promise<{ readonly other: Locator; readonly typed: Locator }> {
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
  for (const box of [typed, other]) {
    await expect(box).toHaveCount(1);
    await expect(box).toBeVisible();
    await expect(box).toHaveValue("");
  }
  return { other, typed };
}

/** The typed runs of the shared draft's key-by-key row, each by its first and last keys: `abc`,
 *  `Ze`, and `abc` with a Backspace for each letter and `x`. */
const SHARED_RUNS: readonly ClaimedRun[] = [
  [0, 2],
  [4, 5],
  [8, 14],
];

/** One play of the shared draft's key-by-key row: `abc`, End and `Ze`, then two undos; then `abc`,
 *  a Backspace for each letter and `x`, which are one typed run, then four undos, the last three
 *  with nothing left to take back. After each key one read of the page takes both boxes, whether
 *  the card's box holds the focus and when the key's inputs came, so no read between two keys of
 *  a run holds the next key back. Fails unless the margin's box held the draft after every key and
 *  the focus never left the card's box. Answers the card's box after each key. */
async function sharedDraftKeys(page: Page) {
  const { other, typed } = await sharedAnswerBoxes(page);
  const { undo } = await chords(page);
  const keys = [
    ..."abc",
    "End",
    ..."Ze",
    undo,
    undo,
    ..."abc",
    "Backspace",
    "Backspace",
    "Backspace",
    "x",
    undo,
    undo,
    undo,
    undo,
  ];
  await typed.focus();
  const clock = await inputClock(typed);
  const inputs: number[][] = [];
  const steps: { focused: boolean; key: string; other: string; typed: Reading }[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    const { made, ...step } = await typed.or(other).evaluateAll((boxes, { node, times }) => {
      const peer = boxes.find((box) => box !== node);
      if (boxes.length !== 2 || !boxes.includes(node) || !(peer instanceof HTMLTextAreaElement)) {
        throw new Error("The card's box and the margin's box are not the two boxes drawn");
      }
      if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return {
        focused: node.ownerDocument.activeElement === node,
        made: times.splice(0),
        other: peer.value,
        typed: { end: node.selectionEnd, start: node.selectionStart, value: node.value },
      };
    }, clock);
    inputs.push(made);
    steps.push({ ...step, key });
  }
  await clock.evaluate(({ stop }) => stop());
  await clock.dispose();
  expect(steps.filter((step) => !step.focused || step.other !== step.typed.value)).toEqual([]);
  return { inputs, typed: steps.map((step) => step.typed) };
}

// Each key typed in one box of an ask's draft writes the draft's other box. The two boxes keep one
// history, so a typed run, and a run whose deletions empty the box, come back as in a box of its
// own, the margin's box holds the draft after every key, and the focus never leaves the card's
// box, in a play whose typed runs each came within a run's pause (`withinRunPause`).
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
// the box that holds the focus, and the other box takes the text.
// Native textarea editing and undo.
// SLOW(>=2s): opens the issue's Conversation beside its margin, types two runs in the card's box,
// then undoes one in each box.
test("ask answer shared with the margin: an undo in either box takes back the draft's newest typed run @webkit @firefox", async ({
  page,
}) => {
  const { other, typed } = await sharedAnswerBoxes(page);
  const { undo } = await chords(page);
  await typed.focus();
  expect(await readKeys(page, typed, [..."abc"])).toEqual([at("a"), at("ab"), at("abc")]);
  // A pause longer than a run's, on purpose: it ends the typed run, so `de` is the draft's newest
  // step (R1). The wait is the row's boundary, not a wait for the page.
  await page.waitForTimeout(RUN_PAUSE + 100);
  expect(await readKeys(page, typed, [..."de", undo])).toEqual([
    at("abcd"),
    at("abcde"),
    at("abc"),
  ]);
  await expect(other).toHaveValue("abc");
  await other.focus();
  expect(await readKeys(page, other, [undo])).toEqual([at("")]);
  await expect(other).toBeFocused();
  await expect(typed).toHaveValue("");
});

for (const box of ["comment", "agent live composer"] as const) {
  for (const door of ["[[", "@", "#"] as const) {
    const typed = `${door}${QUERY}`;
    /** One play of the row: the door and the query until the list shows their rows, End, then `Z`,
     *  which empties the list, and `e`, undone once. */
    const throughEmptiedList = async (page: Page): Promise<TypedRun> => {
      const field = await listBox(page, box);
      const list = refPicker(page);
      const run = await typeThroughList(field, [
        {
          keys: typed,
          until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS[door]),
        },
        { by: "press", keys: "End" },
        {
          keys: "Z",
          // The note in place of the last row, read in one look so the wait between `Z` and `e`
          // costs one round trip once the page shows it.
          until: () =>
            settled((within) =>
              expect(
                list.filter({
                  has: page.getByTestId("ref-picker-empty"),
                  hasNot: page.getByRole("option"),
                })
              ).toBeVisible(within)
            ),
        },
        { keys: "e" },
      ]);
      expect(run.steps).toEqual([at(typed), at(typed), at(`${typed}Z`), at(`${typed}Ze`)]);
      return run;
    };
    // A key that filters the list's last row out takes the row off the page and draws the note in
    // its place. End ends the first typed run, and `Ze` is one across the note, in a play whose `Z`
    // and `e` came within a run's pause (`withinRunPause`). Native textarea editing and undo.
    // SLOW(>=2s): opens the box's page, types until its list empties, and undoes once, in up to
    // three plays.
    test(`${box}: a typed run through a ${door} list that empties is one undo step @webkit @firefox`, async ({
      browser,
      page,
    }) => {
      const run = await withinRunPause(browser, page, [[2, 3]], throughEmptiedList);
      expect(run.readings).toEqual([at(`${typed}Ze`), at(typed)]);
    });
  }

  const opened = `@${QUERY}`;
  /** One play of the row: `@` and the query until the list shows their rows, End, then ` q`, which
   *  closes the list, and ` #` and the query, which open it again, undone once. */
  const throughReopenedList = async (page: Page): Promise<TypedRun> => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const run = await typeThroughList(field, [
      {
        keys: opened,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]),
      },
      { by: "press", keys: "End" },
      // `@` keeps a space in its query, and the list shuts once nothing it lists matches it.
      { keys: " q", until: () => settled((within) => expect(list).toHaveCount(0, within)) },
      {
        keys: ` #${QUERY}`,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]),
      },
    ]);
    expect(run.steps).toEqual([
      at(opened),
      at(opened),
      at(`${opened} q`),
      at(`${opened} q #${QUERY}`),
    ]);
    return run;
  };
  // A list that closes takes its rows and notes off the page. End ends the first typed run, and
  // the keys after it are one across the list's closing and opening, in a play whose keys each came
  // within a run's pause of the one before (`withinRunPause`). Native textarea editing and undo.
  // SLOW(>=2s): opens the box's page, types until its list closes and opens, and undoes once, in up
  // to three plays.
  test(`${box}: a typed run through a list that closes and opens again is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const run = await withinRunPause(browser, page, [[2, 3]], throughReopenedList);
    expect(run.readings).toEqual([at(`${opened} q #${QUERY}`), at(opened)]);
  });
}

/** One play of the `/` list row: `/com` until the list shows both commands, End, then `p`, which
 *  narrows it, `Q`, which closes it, and `e`, undone once. */
async function throughSlashList(page: Page): Promise<TypedRun> {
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
  const run = await typeThroughList(field, [
    {
      keys: "/com",
      until: () => expect(list.getByRole("option")).toHaveText([/^\/compact/, /^\/commit/]),
    },
    { by: "press", keys: "End" },
    {
      keys: "p",
      until: () =>
        settled((within) => expect(list.getByRole("option")).toHaveText([/^\/compact/], within)),
    },
    { keys: "Q", until: () => settled((within) => expect(list).toHaveCount(0, within)) },
    { keys: "e" },
  ]);
  expect(run.steps).toEqual([at("/com"), at("/com"), at("/comp"), at("/compQ"), at("/compQe")]);
  return run;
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
  await seedWritingBoxes();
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
        {
          kind: "message",
          message: {
            at: 2_000,
            id: "turn-first",
            parts: [{ text: "Starting them now.", type: "text" }],
            role: "assistant",
            streaming: false,
          },
          seq: 2,
          v: 1,
        },
      ],
      session_id: SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  const hold = await holdLiveSocket(page);
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const last = page.getByTestId("agent-message-assistant").last();
  await expect(last).toContainText("Starting them now.");
  const stop = page
    .getByTestId("agent-composer")
    .getByRole("button", { exact: true, name: "Stop" });
  const writing = page.getByTestId("agent-message-running");
  // Before any turn frame, the composer says that the session reports no turns.
  await expect(page.getByTestId("agent-stop-unavailable")).toBeVisible();
  // Each frame takes the session's next sequence number, as a live session's frames do, and each
  // turn and answer an id of its own.
  let seq = 2;
  let answerId = "turn-answer-3";
  const turn = (running: boolean) => {
    seq += 1;
    return publishAgentStreamFrame(
      SESSION.session_id,
      running
        ? { kind: "turn", running, seq, stoppable: true, turnId: `turn-${seq}`, v: 1 }
        : { kind: "turn", reason: "No turn is running.", running, seq, stoppable: false, v: 1 }
    );
  };
  const answer = (text: string, streaming: boolean) => {
    seq += 1;
    return publishAgentStreamFrame(SESSION.session_id, {
      kind: "message",
      message: {
        at: 10_000,
        id: answerId,
        parts: [{ text, type: "text" }],
        role: "assistant",
        streaming,
      },
      seq,
      v: 1,
    });
  };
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
      answerId = `turn-answer-${seq + 1}`;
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

/** What a row holds back from the page until it lets it through. */
interface Hold {
  /** How many messages or answers wait in the hold now. */
  readonly held: () => number;
  /** Holds everything that comes from now on. */
  readonly hold: () => void;
  /** Hands the page everything held, at once, and holds nothing more. */
  readonly release: () => Promise<void>;
}

/** Holds what Dispatch sends the page over its live socket (`Hold`), installed before the page
 *  loads. */
async function holdLiveSocket(page: Page): Promise<Hold> {
  const waiting: (() => void)[] = [];
  let holding = false;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    server.onMessage((message) => {
      if (holding) waiting.push(() => route.send(message));
      else route.send(message);
    });
  });
  return {
    held: () => waiting.length,
    hold: () => {
      holding = true;
    },
    release: async () => {
      holding = false;
      for (const send of waiting.splice(0)) send();
    },
  };
}

/** Holds the answers to the page's API reads (`Hold`): each read goes to Dispatch at once, and
 *  its answer waits, so the page takes it with no server time once let through. */
async function holdReads(page: Page): Promise<Hold> {
  const waiting: (() => Promise<void>)[] = [];
  let holding = false;
  await page.route(/\/api\/v1\//, async (route) => {
    if (!holding || route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const response = await route.fetch();
    // A read whose answer came after the release goes to the page at once.
    if (holding) waiting.push(() => route.fulfill({ response }));
    else await route.fulfill({ response });
  });
  return {
    held: () => waiting.length,
    hold: () => {
      holding = true;
    },
    release: async () => {
      holding = false;
      await Promise.all(waiting.splice(0).map((answer) => answer()));
    },
  };
}

/** Waits until `locator` shows, read every 16 ms rather than on Playwright's web-first schedule,
 *  whose waits grow to 500 ms: the read decides how soon the row's next key goes. */
async function shows(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(true);
}

/** Waits until `locator` no longer shows, read every 16 ms as `shows` reads it: the read decides
 *  how soon the row's next key goes. */
async function hides(locator: Locator): Promise<void> {
  await expect.poll(() => locator.isVisible(), { intervals: [16] }).toBe(false);
}

/** Runs `check`, a web-first assertion given a short timeout of its own, until it passes, every
 *  16 ms rather than on Playwright's web-first schedule, whose waits grow to 500 ms: the check
 *  decides how soon the row's next key goes. Gives up where the suite's own assertions do. */
async function settled(check: (within: { timeout: number }) => Promise<unknown>): Promise<void> {
  await expect(async () => {
    await check({ timeout: 50 });
  }).toPass({ intervals: [16], timeout: expectTimeout });
}

/** A page update a row lands between two keys of a typed run. */
interface PageUpdate {
  /** Makes the write whose update the hold keeps, the row's `attempt`-th. */
  readonly write: (attempt: number) => Promise<unknown>;
  /** Waits until the page shows the `attempt`-th update. */
  readonly landed: (attempt: number) => Promise<void>;
  /** Puts the page back where the next write changes it again, before a later attempt. */
  readonly reset?: () => Promise<void>;
}

/** How many times `typeAcrossUpdate` arms its update and types across it before it fails for want
 *  of a try typed within a run's pause. */
const UPDATE_TRIES = 5;

/** Holds `update`'s write in `hold`, types `abc` into `field`, lets the update through and waits
 *  until it shows, types `de` and undoes once: one undo empties the box once each key of `abcde`
 *  came within a run's pause of the one before, the update landing between `c` and `d` (R1). Arms
 *  afresh until a try types so, and fails when none of `UPDATE_TRIES` does, naming the longest
 *  pause of each. */
async function typeAcrossUpdate(field: Locator, hold: Hold, update: PageUpdate): Promise<void> {
  const page = field.page();
  const tries: number[] = [];
  for (let attempt = 0; attempt < UPDATE_TRIES; attempt += 1) {
    if (attempt > 0) {
      // A deletion of the selection is a step of its own, so the next try's run starts afresh.
      await field.focus();
      await page.keyboard.press(SELECT_ALL);
      await page.keyboard.press("Delete");
      await expect(field).toHaveValue("");
      await update.reset?.();
    }
    hold.hold();
    await update.write(attempt);
    await expect.poll(hold.held, { intervals: [20] }).toBeGreaterThan(0);
    // Whatever else the write has the server send waits in the hold too.
    await page.waitForTimeout(1_000);
    const run = await typeThroughList(field, [
      {
        keys: "abc",
        until: async () => {
          await hold.release();
          await update.landed(attempt);
        },
      },
      { keys: "de" },
    ]);
    expect(run.steps).toEqual([at("abc"), at("abcde")]);
    const longest = longestPause(run.inputs, [[0, 1]]);
    tries.push(longest);
    if (longest > RUN_PAUSE) continue;
    expect(run.readings).toEqual([at("abcde"), at("")]);
    return;
  }
  throw new Error(
    `no try typed abcde across the update with each key within ${RUN_PAUSE} ms of the one before in ${UPDATE_TRIES} tries: ${tries.join(", ")} ms`
  );
}

for (const box of ["comment", "agent live composer"] as const) {
  // A page update that lands between two keys of a typed run, held back until `abc` is typed and
  // let through then: in the live composer the session's turn starts, which takes the note that
  // it reports no turns off the page and draws Stop; in the comment box a cited issue's status
  // moves into another group, which swaps its mark's nodes. Native textarea editing and undo.
  // SLOW(>=2s): opens the box's page, then up to five times holds an update, types across it and
  // undoes once.
  test(`${box}: a typed run across a page update that lands between two keys is one undo step @webkit @firefox`, async ({
    page,
  }) => {
    if (box === "agent live composer") {
      await seedWritingBoxes();
      await publishAgentStreamFrame(
        SESSION.session_id,
        {
          frames: [
            {
              kind: "message",
              message: {
                at: 1_000,
                id: "earlier",
                parts: [{ text: "Starting them now.", type: "text" }],
                role: "assistant",
                streaming: false,
              },
              seq: 1,
              v: 1,
            },
          ],
          session_id: SESSION.session_id,
          v: 1,
        },
        "replay"
      );
      const hold = await holdLiveSocket(page);
      await page.goto(`/agents/${SESSION.session_id}/live`);
      const field = liveComposer(page);
      await expect(field).toBeVisible();
      await expect(field).toHaveValue("");
      await expect(page.getByTestId("agent-message-assistant").last()).toContainText(
        "Starting them now."
      );
      await expect(page.getByTestId("agent-stop-unavailable")).toBeVisible();
      const stop = page
        .getByTestId("agent-composer")
        .getByRole("button", { exact: true, name: "Stop" });
      let seq = 1;
      const turn = (running: boolean) => {
        seq += 1;
        return publishAgentStreamFrame(
          SESSION.session_id,
          running
            ? { kind: "turn", running, seq, stoppable: true, turnId: `turn-${seq}`, v: 1 }
            : { kind: "turn", reason: "No turn is running.", running, seq, stoppable: false, v: 1 }
        );
      };
      await typeAcrossUpdate(field, hold, {
        landed: () => shows(stop),
        reset: async () => {
          await turn(false);
          await expect(stop).toBeHidden();
        },
        write: () => turn(true),
      });
      return;
    }
    const world = await seedWritingBoxes();
    await patchIssue(world.target, { status: "in_progress" });
    const citing = await createComment(world.host, {
      body: `Blocked on dispatch://${world.target}.`,
    });
    const hold = await holdReads(page);
    // Alice has read nothing of the host, so the dwell on its newest card writes her read mark,
    // which lands before the keys.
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
    const cited = (status: string) =>
      page
        .locator(`[data-turn="comment:${citing.id}"]`)
        .getByRole("link", { name: new RegExp(`^${world.target}, ${status}, `) });
    await expect(cited("In progress")).toBeVisible();
    await readMark;
    await expect(shownNewMarks(page)).toHaveCount(0);
    const move = (attempt: number) =>
      attempt % 2 === 0
        ? ({ shown: "Todo", status: "todo" } as const)
        : ({ shown: "In progress", status: "in_progress" } as const);
    await typeAcrossUpdate(field, hold, {
      landed: (attempt) => shows(cited(move(attempt).shown)),
      write: (attempt) => patchIssue(world.target, { status: move(attempt).status }),
    });
  });
}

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

/** One play of the reference row: an issue's address while its target's summary is held, ` now`
 *  with the summary let through, and ` please`, undone once. Answers the run and the address. */
async function throughAnswer(page: Page): Promise<TypedRun & { readonly address: string }> {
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
  const run = await typeThroughList(field, [
    {
      keys: `See ${address}`,
      // An address needs no read to be a pill, which draws it as written while its summary waits.
      until: async () => {
        await settled((within) => expect(pill).toHaveAccessibleName(address, within));
        await expect.poll(() => asked, { intervals: [16] }).toBeGreaterThan(0);
      },
    },
    {
      keys: " now",
      // The issue's pill is named by its key, its status and its title once its summary is read.
      until: async () => {
        answer.resolve();
        await settled((within) =>
          expect(pill).toHaveAccessibleName(new RegExp(`^${world.target}, `), within)
        );
      },
    },
    { keys: " please" },
  ]);
  expect(run.steps).toEqual([
    at(`See ${address}`),
    at(`See ${address} now`),
    at(`See ${address} now please`),
  ]);
  return { ...run, address };
}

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

/** One play of the cited issue's row: `abc` and `d`, then the cited issue's status moved while
 *  letters are typed until its mark shows the move (`typeWhileLanding`), and `e`, undone once. */
async function acrossStatusMove(page: Page): Promise<LandedRun> {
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
  await expect(
    page
      .locator(`[data-turn="comment:${citing.id}"]`)
      .getByRole("link", { name: new RegExp(`^${world.target}, In progress, `) })
  ).toBeVisible();
  await readMark;
  await expect(shownNewMarks(page)).toHaveCount(0);
  // The cited issue's link once its mark shows the move.
  const moved = page
    .locator(`[data-turn="comment:${citing.id}"]`)
    .getByRole("link", { name: new RegExp(`^${world.target}, Todo, `) });
  let landing = "";
  const run = await typeThroughList(field, [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        landing = await typeWhileLanding(page, async () => {
          await patchIssue(world.target, { status: "todo" });
          await settled((within) => expect(moved).toBeVisible(within));
        });
      },
    },
    { keys: "e" },
  ]);
  expect(run.steps).toEqual([at("abc"), at("abcd"), at(`abcd${landing}e`)]);
  return { ...run, landing };
}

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

/** One play of the `New` marks row: `abc`, then the held read mark let through while letters are
 *  typed until the marks are gone (`typeWhileLanding`), and `Ze`, undone once. */
async function acrossNewMarks(page: Page): Promise<LandedRun> {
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
  // The page sends its read mark about a second after the Conversation is on screen: the write is
  // held before the keys, so it lands once let through between two keys.
  const route = await held;
  let landing = "";
  const run = await typeThroughList(field, [
    {
      keys: "abc",
      until: async () => {
        landing = await typeWhileLanding(page, async () => {
          await route.continue();
          await settled((within) => expect(marks).toHaveCount(0, within));
        });
      },
    },
    { keys: "Ze" },
  ]);
  expect(run.steps).toEqual([at("abc"), at(`abc${landing}Ze`)]);
  return { ...run, landing };
}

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

/** One play of the picture's row: `abc`, then `d` with the held bytes' failure let through, and
 *  `e`, undone once. */
async function acrossFailedPicture(page: Page): Promise<TypedRun> {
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
  const run = await typeThroughList(field, [
    { keys: "abc" },
    {
      keys: "d",
      until: async () => {
        answer.resolve();
        await expect.poll(failed, { intervals: [16] }).toBe(true);
      },
    },
    { keys: "e" },
  ]);
  expect(run.steps).toEqual([at("abc"), at("abcd"), at("abcde")]);
  return run;
}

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
  // A pick is a programmatic edit of the box's own, and a step of its own.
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
    const { undo } = await chords(page);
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
    await field.press(undo);
    await expect(field).toHaveValue(picked);
    await field.press(undo);
    await expect(field).toHaveValue(typed);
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

/** What a quote row types before it quotes: words, then the white space the quote writes over. */
const BEFORE_QUOTE = "Ship it.  ";

/** A box Quote reply writes into, as a row reaches it. The quote is of `words`, the first text
 *  under `source` that holds them, and leaves `quoted` in a box that held BEFORE_QUOTE
 *  (`quoteEdit`): a blank line over the white space the typed words end with, then the quote and
 *  a blank line. */
interface QuoteBox {
  /** Draws the box on its page, after a reload too. */
  readonly open: () => Promise<Locator>;
  readonly quoted: string;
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
  let reached: Omit<QuoteBox, "quoted">;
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
  return { ...reached, quoted: `${BEFORE_QUOTE.trimEnd()}\n\n> ${reached.words}\n\n` };
}

/** Selects `words`, the first text under `source` that holds them, with the focus off every field
 *  as a reader's selection leaves it, until the selection bar shows: the page as it stands just
 *  before `q`. */
async function selectToQuote(
  page: Page,
  { source, words }: { readonly source: Locator; readonly words: string }
): Promise<void> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
  await selectWords(source, words);
  await expect(page.locator("[data-selection-bar]")).toBeVisible();
}

/** Quotes the selection with `q`, and reads `field` once it holds `value` and the focus. */
async function pressQuote(page: Page, field: Locator, value: string): Promise<Reading> {
  await page.keyboard.press("q");
  await expect(field).toHaveValue(value);
  await expect(field).toBeFocused();
  return reading(field);
}

for (const box of ["comment reply", "ask reply", "message reply", "ask answer"] as const) {
  // A Quote reply after typed words moves the focus to the box and is a step of its own (R2),
  // apart from the typed run before it and the key after it, with the caret on the line under the
  // quote. Its undo puts back the text and the selection the box held just before `q`, once the
  // reader's selection of the page's words was made, which an engine may move in a box that lacks
  // the focus, and reaches the saved draft.
  // Native textarea editing and undo.
  // SLOW(>=2s): quotes twice into a real box, undoes, then loads its saved draft.
  test(`${box}: a quote after typed words is an undo step of its own @webkit @firefox`, async ({
    page,
  }) => {
    const target = await quoteBox(page, box);
    const field = await target.open();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const { undo } = await chords(page);
    await field.pressSequentially(BEFORE_QUOTE);
    await selectToQuote(page, target);
    const before = await reading(field);
    expect(before.value).toBe(BEFORE_QUOTE);
    expect(await pressQuote(page, field, target.quoted)).toEqual(at(target.quoted));
    // A key typed after the quote is a run of its own, and the words typed before it are one more.
    await field.pressSequentially("Z");
    expect(await readKeys(page, field, [undo, undo, undo])).toEqual([
      at(target.quoted),
      before,
      at(""),
    ]);
    // An undo that follows the quote straight away reaches the saved draft, not the box alone.
    await field.pressSequentially(BEFORE_QUOTE);
    await selectToQuote(page, target);
    const again = await reading(field);
    expect(again.value).toBe(BEFORE_QUOTE);
    expect(await pressQuote(page, field, target.quoted)).toEqual(at(target.quoted));
    await field.press(undo);
    expect(await reading(field)).toEqual(again);
    await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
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

// ---------------------------------------------------------------------------------------------
// A read between two keys takes a node out of view with no press of the reader's: a thread's own
// read mark once it has dwelled, or another of the reader's sessions reading it, folds the node,
// takes it off the page or moves it past the Agents list's window. Each row types `abc`, End and
// `Z`, lets the read go and keeps typing while the node leaves view, then types `e` and undoes
// twice: End ends the first typed run, and the keys after it are one more, in a play whose typed
// runs each came within a run's pause (`withinRunPause`).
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
  /** Waits for any further page state that shows the read has taken effect, alongside the node
   *  leaving view while the row keeps typing (`typeWhileLanding`). */
  readonly landed?: () => Promise<void>;
}

/** The typed runs of a read row: `abc`, and `Ze` with the letters typed while the read lands. */
const READ_RUNS: readonly ClaimedRun[] = [
  [0, 0],
  [2, 3],
];

/** The read row's run: `abc` a key at a time, End, `Z`, the read let go and letters typed until
 *  the node is out of view (`typeWhileLanding`), `e`, then two undos, in a play of the scene
 *  `setUp` draws whose typed runs each came within a run's pause (`withinRunPause`). */
async function typeAcrossRead(
  browser: Browser,
  page: Page,
  setUp: (page: Page) => Promise<ReadScene>
): Promise<void> {
  const run = await withinRunPause(browser, page, READ_RUNS, async (page) => {
    const scene = await setUp(page);
    const { field, target } = scene;
    await expect(field).toBeVisible();
    await field.click();
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("");
    await expect(target.first(), "the node is not in view before the keys").toBeVisible();
    const shown = target.filter({ visible: true });
    let landing = "";
    const run = await typeThroughList(
      field,
      [
        { keys: "abc" },
        { by: "press", keys: "End" },
        {
          keys: "Z",
          until: async () => {
            landing = await typeWhileLanding(page, async () => {
              await scene.read();
              await settled((within) => expect(shown).toHaveCount(0, within));
              await scene.landed?.();
            });
          },
        },
        { keys: "e" },
      ],
      2
    );
    expect(run.steps).toEqual([at("abc"), at("abc"), at("abcZ"), at(`abcZ${landing}e`)]);
    return { ...run, landing };
  });
  expect(run.readings).toEqual([at(`abcZ${run.landing}e`), at("abc"), at("")]);
}

/** Three replies of one thread, oldest first: once the thread is read the oldest folds. */
const THREAD_REPLIES = [
  "Reply one: the replay goes back an hour.",
  "Reply two: then it gives up.",
  "Reply three: and says so in the log.",
] as const;

/** The scene of the Inbox thread's fold row: a thread of three unread replies open in the Inbox's
 *  pane, whose held read mark folds the oldest reply. */
async function foldedThreadReply(page: Page): Promise<ReadScene> {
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
  const earlier = pane.getByRole("button", { name: "Show 1 earlier reply" });
  return {
    field: pane.getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(earlier).toBeVisible(within)),
    read: () => route.continue(),
    target,
  };
}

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

/** The scene of the answered ask's fold row: an answered ask with three unread replies open in
 *  the Inbox's pane, whose held read mark folds the oldest reply. */
async function foldedAskReply(page: Page): Promise<ReadScene> {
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
  const earlier = thread.getByRole("button", { name: "Show 1 earlier reply" });
  return {
    field: thread.getByRole("textbox", { exact: true, name: "Reply" }),
    landed: () => settled((within) => expect(earlier).toBeVisible(within)),
    read: () => route.continue(),
    target,
  };
}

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

/** The Agents page's sessions of the read rows, each a UUID, which Dispatch's agent routes
 *  require. */
const HOLDER = "01a03326-0c07-7000-8000-000000000003";
const LEAVER = "01a03326-0c07-7000-8000-000000000004";
const KEEPER = "01a03326-0c07-7000-8000-000000000011";
const REPLIER = "01a03326-0c07-7000-8000-000000000012";

/** The scene of the ended agent's row: an ended session with an unread reply under Replied, no
 *  longer connected, and a live session's composer open on the Agents page. */
async function endedAgentReply(page: Page): Promise<ReadScene> {
  const holder = listedSession(HOLDER, "Holder");
  await setLiveSessions([holder, listedSession(LEAVER, "Leaver")]);
  const readThrough = await seedUnreadReply(LEAVER);
  await setSessionLive(LEAVER, false);
  await openAgents(page);
  const target = page
    .getByRole("region", { name: "Replied, no longer connected" })
    .locator("article")
    .filter({ has: page.locator(`[data-agent-name="${LEAVER}"]`) });
  await expect(target).toBeVisible();
  const holderRow = agentRow(page, HOLDER);
  await holderRow.getByRole("button", { exact: true, name: holder.title }).click();
  return {
    field: holderRow.getByRole("textbox", { name: "Comment" }),
    read: () => putAgentState(LEAVER, { read_through: readThrough }),
    target,
  };
}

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

/** The scene of the Dashboard row: two unread threads of one issue on today's Dashboard, the keys
 *  going to one item's box while another session reads the other item's thread. */
async function dashboardThreadRead(page: Page): Promise<ReadScene> {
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
  return {
    field: itemOf(waiting, { id: kept, kind: "thread" }).getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(countOf(waiting)).toHaveText("1", within)),
    read: () => markThreadRead(read, readThrough),
    target: itemOf(waiting, { id: read, kind: "thread" }),
  };
}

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

/** The scene of the Threads record row: an unread thread opened from Waiting on me in the new
 *  page's Threads view, whose held read mark takes its row out of Waiting on me. */
async function recordThreadRead(page: Page): Promise<ReadScene> {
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
  return {
    field: recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" }),
    read: () => route.continue(),
    target,
  };
}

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

/** The scene of the wide bar's row: one unread thread open in the Inbox's pane at 1280x720, whose
 *  held read mark empties the wide bar's More. */
async function wideBarRead(page: Page): Promise<ReadScene> {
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
  const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
  return {
    field: inboxPane(page).getByRole("textbox", { name: "Reply" }),
    landed: () => settled((within) => expect(unread).toHaveCount(0, within)),
    read: () => route.continue(),
    target: control(controlRow(page), CONTROL.moreMenu),
  };
}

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
  const readThrough = await seedUnreadReply(REPLIER, "Halfway through the ledger.");
  await Promise.all(
    workers.map((worker) =>
      createComment(issue.key, { body: `${worker.title} checking in.` }, asSession(worker))
    )
  );
  return readThrough;
}

for (const place of ["past the window", "into a closed group"] as const) {
  /** The scene of the row: thirty-four sessions on the Agents page and the Keeper's composer open,
   *  where another session's read of the Replier's reply moves the Replier's row out of Needs you,
   *  past the window or into a closed group. */
  const movedOutOfNeedsYou = async (page: Page): Promise<ReadScene> => {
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
    return {
      field: keeperRow.getByRole("textbox", { name: "Comment" }),
      // What decides the row's scope: the moved row is in no part of the page - past the rows the
      // window draws, or in its closed group - once Needs you counts one.
      landed: () =>
        settled(async (within) => {
          await expect(needsYou).toHaveAccessibleName(/^Needs you \(1[,)]/, within);
          await expect(replierRow).toHaveCount(0, within);
        }),
      read: () => putAgentState(REPLIER, { read_through: readThrough }),
      target: replierRow,
    };
  };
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
    await typeAcrossRead(browser, page, movedOutOfNeedsYou);
  });
}
