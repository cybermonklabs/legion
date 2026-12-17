/** How `textarea-undo.e2e.ts` types into a box a step at a time, waiting between two steps for
 *  what the page shows (`typeThroughList`), and the plays of its rows that type through a list
 *  that narrows, closes or opens again beside the box. */
import { publishAgentStreamFrame } from "./api";
import { isKeywords, pickerRows, refPicker } from "./ref-picker";
import { type Browser, expect, type Locator, type Page } from "./test";
import { at, chords, commentBox, liveComposer, type Reading, undoAndRead } from "./undo-reading";
import {
  type ClaimedRun,
  type InputTimes,
  inputClock,
  settled,
  withinRunPause,
} from "./undo-timing";
import { DOOR_ROWS, QUERY, SESSION, seedWritingBoxes } from "./writing-boxes";

/** A box that draws the reference list, which `listBox` opens empty. */
export type ListBox = "comment" | "agent live composer";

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
export async function listBox(page: Page, box: ListBox): Promise<Locator> {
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
export interface TypedRun {
  /** When each step's inputs came: none for a step that made no input. */
  readonly inputs: InputTimes;
  /** The box after the typing, then after each undo. */
  readonly readings: readonly Reading[];
  /** The box after each step's edit, before its wait. */
  readonly steps: readonly Reading[];
}

/** A `TypedRun` whose run went on while a change landed: the letters `typeWhileLanding` typed. */
export interface LandedRun extends TypedRun {
  readonly landing: string;
}

/** Types `steps` into `field`, each step's edit then its wait, and undoes `undos` times, once
 *  unless a row asks otherwise, in the chord the box reads (`chords`). */
export async function typeThroughList(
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
export async function expectPlainRun(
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

/** One play of the row of `box` and `door`: the door, the query and `Z` until the list says it
 *  is empty, Backspace until it shows the door's rows again, End, then `Z`, which empties the
 *  list, and `e`, undone once. For `[[` and `#`, which search, the first `Z`'s keyword answer is
 *  in the page's search cache before Backspace, so the list draws its note after the second `Z`
 *  once the keystroke's debounce has passed, with no search round trip: a search the server
 *  answers slowly would otherwise put the note, and `e` behind it, past a run's pause from `Z`.
 *  `@` filters the parties it already holds, and takes the same steps. */
export function throughEmptiedList(
  box: ListBox,
  door: "[[" | "@" | "#"
): (page: Page) => Promise<TypedRun> {
  const typed = `${door}${QUERY}`;
  return async (page) => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const rows = () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS[door]);
    const empty = list.filter({
      has: page.getByTestId("ref-picker-empty"),
      hasNot: page.locator('[role="row"][aria-selected]'),
    });
    // The note alone does not show the keyword answer is in: past the pause the list can draw the
    // meaning answer's, and Backspace would then abort the keyword search before it answers.
    const warmed =
      door === "@"
        ? Promise.resolve()
        : page.waitForResponse(
            (response) => response.ok() && isKeywords(response.url(), `${QUERY}Z`)
          );
    const run = await typeThroughList(field, [
      {
        keys: `${typed}Z`,
        until: async () => {
          await warmed;
          await expect(empty).toBeVisible();
        },
      },
      { by: "press", keys: "Backspace", until: rows },
      { by: "press", keys: "End" },
      {
        keys: "Z",
        // The note in place of the last row, read in one look so the wait between `Z` and `e`
        // costs one round trip once the page shows it.
        until: () => settled((within) => expect(empty).toBeVisible(within)),
      },
      { keys: "e" },
    ]);
    expect(run.steps).toEqual([
      at(`${typed}Z`),
      at(typed),
      at(typed),
      at(`${typed}Z`),
      at(`${typed}Ze`),
    ]);
    return run;
  };
}

/** One play of the row of `box`: `@` and the query until the list shows their rows, End, then
 *  ` q`, which closes the list, and ` #` and the query, which open it again, undone once. */
export function throughReopenedList(box: ListBox): (page: Page) => Promise<TypedRun> {
  const opened = `@${QUERY}`;
  return async (page) => {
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
}

/** One play of the row of `box`: `@` and the query until the list shows their rows, then ↓, which
 *  the list takes to move its highlight, and `i`, undone once. */
export function throughListArrow(box: ListBox): (page: Page) => Promise<TypedRun> {
  const opened = `@${QUERY}`;
  return async (page) => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const run = await typeThroughList(field, [
      {
        keys: opened,
        // Read every 16 ms, as `shows` reads: the wait sits inside the claimed run.
        until: async () => {
          await expect.poll(() => pickerRows(list), { intervals: [16] }).toEqual(DOOR_ROWS["@"]);
          await page.keyboard.press("ArrowDown");
        },
      },
      { keys: "i" },
    ]);
    expect(run.steps).toEqual([at(opened), at(`${opened}i`)]);
    return run;
  };
}

/** One play of the `/` list row: `/com` until the list shows both commands, End, then `p`, which
 *  narrows it, `Q`, which closes it, and `e`, undone once. */
export async function throughSlashList(page: Page): Promise<TypedRun> {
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
