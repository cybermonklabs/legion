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

export type ListBox = "comment" | "agent live composer";

interface ListStep {
  readonly by?: "fill" | "press";
  readonly keys: string;
  readonly until?: () => Promise<void>;
}

async function makeStep(field: Locator, { by, keys }: ListStep): Promise<void> {
  if (by === "press") await field.press(keys);
  else if (by === "fill") await field.fill(keys);
  else await field.pressSequentially(keys);
}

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

export interface TypedRun {
  readonly inputs: InputTimes;
  readonly readings: readonly Reading[];
  readonly steps: readonly Reading[];
}

export interface LandedRun extends TypedRun {
  readonly landing: string;
}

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

const PLAIN_RUN: readonly ListStep[] = [
  { keys: "abc" },
  { by: "press", keys: "End" },
  { keys: "Ze" },
];

const PLAIN_RUNS: readonly ClaimedRun[] = [
  [0, 0],
  [2, 2],
];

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
      hasNot: page.getByRole("option"),
    });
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

export function throughListArrow(box: ListBox): (page: Page) => Promise<TypedRun> {
  const opened = `@${QUERY}`;
  return async (page) => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const run = await typeThroughList(field, [
      {
        keys: opened,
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
