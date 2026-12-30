/** @stack real Times the painted answer on a model-backed test stack, never against production. */
import { setTimeout as sleep } from "node:timers/promises";
import { createIssue, createProject } from "./api";
import { setModelRules } from "./fake-model-helpers";
import { modKey } from "./keyboard-palette";
import {
  armPress,
  armRun,
  figuresOf,
  type Press,
  pressEnded,
  type RunPress,
  type RunWatch,
  reportFigures,
  reportRunFigures,
  runEnded,
  runFiguresOf,
  stageStreamEvents,
} from "./model-aid-latency-lib";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const CARD_FIRST_WORD_BAR_MS = 5_000;
const RUN_FIRST_STEP_BAR_MS = 2_000;
const RUN_FIRST_WORD_BAR_MS = 8_000;
const PLAN_FIRST_ROW_BAR_MS = 9_000;

const RUN_EVENTS = /\/api\/v2\/going-runs\/[^/]+\/events/u;
const CARD_STREAM = /\/api\/v2\/going-requests\/[^/]+\/stream/u;

// The card control's holds: its first word, then its end, each in its own window.
const CARD_WORD_HOLD_MS = 6_000;
const CARD_WHOLE_HOLD_MS = 9_000;
// The run control's holds: its first step, its first word, then its whole answer, each in its own
// window, so a step timed at the first word, or a word timed at the whole answer, falls outside.
const RUN_STEP_HOLD_MS = 9_000;
const RUN_WORD_HOLD_MS = 12_000;
const RUN_WHOLE_HOLD_MS = 15_000;
// The plan control's holds: the frames before the plan, then the plan, so a first row timed at an
// earlier frame falls before the plan's hold.
const PLAN_BEFORE_HOLD_MS = 3_000;
const PLAN_ROW_HOLD_MS = 10_000;
const PANEL = '[data-testid="going-side-panel"]';
const BAR = '[role="dialog"][aria-label="Search"]';

const runInPanel: RunWatch = {
  ended: `${PANEL} [data-testid="plan-run"]:not(:has([data-plan-working])) [data-plan-answer]`,
  failed: `${PANEL} [data-plan-end], ${PANEL} [role="alert"]`,
  step: `${PANEL} [data-plan-steps] li`,
  words: `${PANEL} [data-plan-answer]`,
};

const planInBar: RunWatch = {
  ended: `${BAR} section[aria-label="Plan"] [data-plan-row]`,
  failed: `${BAR} [data-plan-end], ${BAR} [data-plan-answer]`,
  row: `${BAR} section[aria-label="Plan"] [data-plan-row]`,
};

const QUESTIONS = [
  "When are quasar observations scheduled",
  "What day is the primary quasar observation",
  "What time of day is the quasar session",
  "Where does the quasar team observe",
  "Which platform is used for the quasar",
  "Which camera does the quasar team use first",
  "What color is the first quasar camera",
  "What color is the spare quasar camera",
  "Where are quasar results recorded",
  "What notebook keeps the quasar results",
  "What happens to quasar work if it rains",
  "When is the quasar rain backup",
  "What are the primary and backup days for quasar work",
  "Does the quasar team meet at dusk or dawn",
  "Does the quasar team use the east or west platform",
  "Is the blue camera primary or spare for the quasar",
  "Is the red camera the spare for the quasar",
  "Where are the results of each quasar session kept",
  "Which day does the quasar team retry a missed session",
  "What does the quasar log say about rain",
];

const CHANGED = [
  "Hull plating survey",
  "Sextant calibration",
  "Rigging inspection",
  "Galley inventory",
  "Anchor chain check",
  "Bilge pump service",
  "Chart room cleanup",
  "Compass swing",
  "Deck lighting repair",
  "Engine log review",
  "Fuel filter change",
  "Hatch seal test",
  "Life raft inspection",
  "Mast step survey",
  "Navigation light test",
  "Propeller shaft check",
  "Radio licence renewal",
  "Sail locker tidy",
  "Steering cable check",
  "Water tank flush",
];

const ANCHOR = "Dry dock booking";

function changeWords(index: number, key: string, title: string, anchor: string): string {
  const asks = [
    `set the priority of ${key} to P0`,
    `make ${key} P1`,
    `set the priority of the ${title} issue to P2`,
    `change ${title} to priority P3`,
    `close ${key}`,
    `start the ${title} issue`,
    `assign ${key} to bob`,
    `give the ${title} issue to bob`,
    `add the label rigging to ${key}`,
    `add the label survey to the ${title} issue`,
    `set the due date of ${key} to 2027-01-29`,
    `rename ${key} to "${title}, port side"`,
    `make ${key} block ${anchor}`,
    `${key} waits for ${anchor}`,
    `${key} blocks ${anchor}`,
    `put ${key} under ${anchor}`,
    `move the ${title} issue under ${anchor}`,
    `split a checklist off ${key}`,
    `set ${key} to P1 and assign it to bob`,
    `make ${key} P2 and block it on ${anchor}`,
  ];
  return asks[index % asks.length] ?? "";
}

function needsRealModels(): void {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "real" || process.env.DISPATCH_E2E_DECISIONS !== "real",
    "a run decides and writes with the real models: DISPATCH_E2E_MODELS=real DISPATCH_E2E_DECISIONS=real"
  );
}

async function askInThePanel(page: Page, question: string): Promise<RunPress> {
  const bar = await openCardBar(page);
  await bar.getByRole("combobox").fill(question);
  await expect(bar.locator("#search-option-ask"), "the Ask line on top").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await armRun(page, runInPanel);
  await page.keyboard.press("Enter");
  return runEnded(page, 90_000);
}

async function planInTheBar(page: Page, words: string): Promise<RunPress> {
  const bar = await openCardBar(page);
  await bar.getByRole("combobox").fill(words);
  const doLine = bar.locator("#search-option-do");
  await expect(doLine, "the Do line for a change").toBeVisible();
  for (let move = 0; move < 5 && (await doLine.getAttribute("aria-selected")) !== "true"; move++) {
    await page.keyboard.press("ArrowDown");
  }
  await expect(doLine, "the Do line chosen for Enter").toHaveAttribute("aria-selected", "true");
  await armRun(page, planInBar);
  await page.keyboard.press("Enter");
  return runEnded(page, 60_000);
}

const watch = {
  failed: { selector: '[data-testid="going-answer"][data-state="failed"]' },
  whole: '[data-testid="going-answer"][data-state="ended"]',
  words: '[data-testid="going-answer-text"]',
};

async function openCardBar(page: Page) {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar observation log/u })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const bar = page.getByRole("dialog", { name: "Search" });
  await expect(bar.getByRole("combobox")).toBeFocused();
  return bar;
}

async function askAtLastKey(page: Page, question: string): Promise<Press> {
  const bar = await openCardBar(page);
  const box = bar.getByRole("combobox");
  await box.fill(question);
  await armPress(page, bar, watch);
  await box.press("?");
  return pressEnded(page, 35_000);
}

test.beforeEach(async () => {
  test.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "never sends trial questions to production");
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({
    project: "CORE",
    spec: "The team observes the quasar each Tuesday at dawn from the east platform. The first session uses the blue camera; the spare camera is red. The results go in the field notebook. If rain blocks a session, the team tries again on Thursday.",
    title: "Quasar observation log",
  });
});

test("holding the card's first word six seconds and its end nine breaks the first-word assertion", async ({
  browser,
}, info) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake" || process.env.DISPATCH_E2E_DECISIONS !== "fake",
    "control holds delivery from the stand-in stack, whose bar asks only with a decision model: DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake"
  );
  await setModelRules([
    {
      model: "stand-in-command-bar",
      reply: {
        text: JSON.stringify({
          answer: "The log records the observations.",
          block: { kind: "none" },
        }),
      },
    },
  ]);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    await stageStreamEvents(page, CARD_STREAM, {
      end: CARD_WHOLE_HOLD_MS,
      text: CARD_WORD_HOLD_MS,
    });
    const bar = await openCardBar(page);
    const box = bar.getByRole("combobox");
    await box.fill("quasar observation lo");
    await armPress(page, bar, watch);
    await box.press("s");
    const press = await pressEnded(page, 30_000);
    await reportFigures(info, "six-second word hold, nine-second end hold", figuresOf([press]));
    expect(press.outcome).toBe("shown");
    if (press.outcome === "shown") {
      expect(press.firstWordMs, "the first word, after its hold").toBeGreaterThan(
        CARD_WORD_HOLD_MS
      );
      expect(press.firstWordMs, "the first word, before the end's hold").toBeLessThan(
        CARD_WHOLE_HOLD_MS
      );
      expect(press.wholeMs, "the whole answer, after the end's hold").toBeGreaterThan(
        CARD_WHOLE_HOLD_MS
      );
      expect(() => expect(press.firstWordMs).toBeLessThanOrEqual(CARD_FIRST_WORD_BAR_MS)).toThrow();
    }
  } finally {
    await session.close();
  }
});

test("holding the run's first step nine seconds, its first word twelve and its whole answer fifteen breaks the first-step and first-word bars", async ({
  browser,
}, info) => {
  needsRealModels();
  test.setTimeout(180_000);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    await stageStreamEvents(page, RUN_EVENTS, {
      call: RUN_STEP_HOLD_MS,
      end: RUN_WHOLE_HOLD_MS,
      replace: RUN_WORD_HOLD_MS,
      reply: RUN_WHOLE_HOLD_MS,
      text: RUN_WORD_HOLD_MS,
    });
    const run = await askInThePanel(page, "When are quasar observations scheduled");
    const figures = runFiguresOf([run]);
    await reportRunFigures(info, "nine, twelve and fifteen second event holds", figures, [
      "first_step_ms",
      "first_word_ms",
      "whole_ms",
    ]);
    expect(run.outcome, "the held run still answers").toBe("shown");
    const { first_step_ms: step, first_word_ms: word, whole_ms: whole } = figures.times;
    expect([step.n, word.n, whole.n], "the run's step, word and whole answer").toEqual([1, 1, 1]);
    expect(step.p90, "the first step, after its hold").toBeGreaterThan(RUN_STEP_HOLD_MS);
    expect(step.p90, "the first step, before the word's hold").toBeLessThan(RUN_WORD_HOLD_MS);
    expect(word.p90, "the first word, after its hold").toBeGreaterThan(RUN_WORD_HOLD_MS);
    expect(word.p90, "the first word, before the whole answer's hold").toBeLessThan(
      RUN_WHOLE_HOLD_MS
    );
    expect(whole.p90, "the whole answer, after its hold").toBeGreaterThan(RUN_WHOLE_HOLD_MS);
    expect(() =>
      expect(figures.times.first_step_ms.p90).toBeLessThanOrEqual(RUN_FIRST_STEP_BAR_MS)
    ).toThrow();
    expect(() =>
      expect(figures.times.first_word_ms.p90).toBeLessThanOrEqual(RUN_FIRST_WORD_BAR_MS)
    ).toThrow();
  } finally {
    await session.close();
  }
});

test("holding the run's plan frame ten seconds, and its event stream before it three, breaks the first-row bar", async ({
  browser,
}, info) => {
  needsRealModels();
  test.setTimeout(180_000);
  const key = (await createIssue({ project: "CORE", title: CHANGED[0] ?? "" })).key;
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    await stageStreamEvents(page, RUN_EVENTS, {
      call: PLAN_BEFORE_HOLD_MS,
      plan: PLAN_ROW_HOLD_MS,
      reply: PLAN_BEFORE_HOLD_MS,
      text: PLAN_BEFORE_HOLD_MS,
    });
    const run = await planInTheBar(page, changeWords(0, key, CHANGED[0] ?? "", key));
    const figures = runFiguresOf([run]);
    await reportRunFigures(info, "three and ten second event holds", figures, ["first_row_ms"]);
    expect(run.outcome, "the held request still draws a plan").toBe("shown");
    expect(figures.times.first_row_ms.n, "the request's first row").toBe(1);
    expect(figures.times.first_row_ms.p90, "the first row, after the plan's hold").toBeGreaterThan(
      PLAN_ROW_HOLD_MS
    );
    expect(() =>
      expect(figures.times.first_row_ms.p90).toBeLessThanOrEqual(PLAN_FIRST_ROW_BAR_MS)
    ).toThrow();
  } finally {
    await session.close();
  }
});

test("the card's first word with the real model, twenty questions", async ({ browser }, info) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "real", "uses the real command bar model");
  test.setTimeout(840_000);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const presses: Press[] = [];
    let replaced = 0;
    const questions = [
      "When are quasar observations scheduled",
      "What day is the primary quasar observation",
      "What time of day is the quasar session",
      "Where does the quasar team observe",
      "Which platform is used for the quasar",
      "Which camera does the quasar team use first",
      "What color is the first quasar camera",
      "What color is the spare quasar camera",
      "Where are quasar results recorded",
      "What notebook keeps the quasar results",
      "What happens to quasar work if it rains",
      "When is the quasar rain backup",
      "What are the primary and backup days for quasar work",
      "Does the quasar team meet at dusk or dawn",
      "Does the quasar team use the east or west platform",
      "Is the blue camera primary or spare for the quasar",
      "Is the red camera the spare for the quasar",
      "Where are the results of each quasar session kept",
      "Which day does the quasar team retry a missed session",
      "What does the quasar log say about rain",
    ];
    for (const [index, question] of questions.entries()) {
      if (index > 0) await sleep(20_000);
      const press = await askAtLastKey(page, question);
      if (press.outcome === "shown" && (await page.getByTestId("going-answer-replaced").count())) {
        replaced++;
      } else {
        presses.push(press);
      }
    }
    info.annotations.push({ description: String(replaced), type: "replaced answers" });
    const figures = figuresOf(presses);
    await reportFigures(info, "card first words", figures);
    expect(figures.failed).toBe(0);
    expect(figures.shown).toBeGreaterThan(0);
    expect(figures.shown + replaced).toBe(questions.length);
    expect(figures.firstWord.p90).toBeLessThanOrEqual(CARD_FIRST_WORD_BAR_MS);
  } finally {
    await session.close();
  }
});

const KEY_PAINT_BAR_MS = 200;

/**
 * Presses q twenty times in the open bar and gives each press's time from the key event to the
 * animation frame that draws it, sorted. The time ends in that frame's requestAnimationFrame
 * callback, once the box holds the new letter, which runs just before the browser paints the
 * frame: it leaves out the paint itself. holdMs blocks that frame for so long before the time is
 * taken, as a slow render would, so a time taken before the frame would leave the hold out.
 */
async function keyPaintTimes(page: Page, holdMs: number): Promise<number[]> {
  const bar = await openCardBar(page);
  const box = bar.getByRole("combobox");
  const times: number[] = [];
  for (let i = 0; i < 20; i++) {
    const expected = "q".repeat(i + 1);
    await box.evaluate(
      (input, { hold, value }) => {
        if (!(input instanceof HTMLInputElement) && !(input instanceof HTMLTextAreaElement))
          throw new Error("The command bar takes no typing.");
        delete input.dataset.keyPaintMs;
        input.addEventListener(
          "keydown",
          (event) => {
            if (hold > 0) {
              requestAnimationFrame(() => {
                const until = performance.now() + hold;
                while (performance.now() < until) {
                  // A slow render: the frame draws nothing while it runs.
                }
              });
            }
            const frame = () => {
              if (input.value === value)
                input.dataset.keyPaintMs = String(performance.now() - event.timeStamp);
              else requestAnimationFrame(frame);
            };
            requestAnimationFrame(frame);
          },
          { once: true }
        );
      },
      { hold: holdMs, value: expected }
    );
    await box.press("q");
    await expect(box).toHaveValue(expected);
    await expect(box).toHaveAttribute("data-key-paint-ms", /^\d/u);
    times.push(Number(await box.getAttribute("data-key-paint-ms")));
  }
  return times.sort((left, right) => left - right);
}

function reportKeyPaint(label: string, times: readonly number[]): void {
  console.log(
    `${label}: presses ${times.length}; p50 ${Math.round(times[9] ?? Number.NaN)} p90 ${Math.round(times[17] ?? Number.NaN)} ms`
  );
}

test("blocking the frame of each key press for 300 ms breaks the key-press bar", async ({
  browser,
}) => {
  const session = await asUser(browser, "alice");
  try {
    const times = await keyPaintTimes(await session.newPage(), 300);
    reportKeyPaint("300 ms key hold, to the frame before its paint", times);
    expect(times[17]).toBeGreaterThan(300);
    expect(() => expect(times[17]).toBeLessThanOrEqual(KEY_PAINT_BAR_MS)).toThrow();
  } finally {
    await session.close();
  }
});

test("a key press with the bar open, twenty presses", async ({ browser }) => {
  const session = await asUser(browser, "alice");
  try {
    const times = await keyPaintTimes(await session.newPage(), 0);
    reportKeyPaint("key press, to the frame before its paint", times);
    expect(times[17]).toBeLessThanOrEqual(KEY_PAINT_BAR_MS);
  } finally {
    await session.close();
  }
});

test("a burst of three questions in ten seconds, four times", async ({ browser }, info) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "real", "uses the real command bar model");
  test.setTimeout(480_000);
  const sessions = await Promise.all(
    ["alice", "bob", "carol"].map(async (login) => {
      const session = await asUser(browser, login);
      return session;
    })
  );
  try {
    const pages = await Promise.all(sessions.map((session) => session.newPage()));
    const questions = [
      "When does the quasar team meet",
      "Which camera does the quasar team use first",
      "Where are the quasar observations recorded",
    ];
    for (let burst = 1; burst <= 4; burst++) {
      const presses = await Promise.all(
        pages.map((page, index) => askAtLastKey(page, questions[index] ?? ""))
      );
      const replaced = await Promise.all(
        pages.map((page) => page.getByTestId("going-answer-replaced").count())
      );
      await reportFigures(
        info,
        `burst ${burst} (${replaced.filter(Boolean).length} replaced)`,
        figuresOf(presses.filter((_, index) => !replaced[index]))
      );
      const submitted = presses.flatMap((press) =>
        press.outcome === "shown" ? [press.pressedAt] : []
      );
      expect(submitted).toHaveLength(3);
      expect(Math.max(...submitted) - Math.min(...submitted)).toBeLessThanOrEqual(10_000);
    }
  } finally {
    await Promise.all(sessions.map((session) => session.close()));
  }
});

test("a run's first step and first word with the real model, twenty Ask runs", async ({
  browser,
}, info) => {
  needsRealModels();
  test.setTimeout(2_400_000);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const runs: RunPress[] = [];
    for (const [index, question] of QUESTIONS.entries()) {
      if (index > 0) await sleep(20_000);
      runs.push(await askInThePanel(page, question));
    }
    const figures = runFiguresOf(runs);
    await reportRunFigures(info, "run first step and word", figures, [
      "first_step_ms",
      "first_word_ms",
      "whole_ms",
    ]);
    expect(figures.failed, "runs that failed").toBe(0);
    expect(figures.times.first_step_ms.n, "runs that painted a step").toBe(QUESTIONS.length);
    expect(figures.times.first_word_ms.n, "runs that painted a word").toBe(QUESTIONS.length);
    expect(figures.times.whole_ms.n, "runs that painted a whole answer").toBe(QUESTIONS.length);
    for (const [index, run] of runs.entries()) {
      if (run.outcome !== "shown") continue;
      expect(
        run.first_word_ms ?? Number.NaN,
        `run ${index + 1}: its first word, no later than its whole answer`
      ).toBeLessThanOrEqual(run.whole_ms);
      expect(
        run.first_step_ms ?? Number.NaN,
        `run ${index + 1}: its first step, no later than its whole answer`
      ).toBeLessThanOrEqual(run.whole_ms);
    }
    expect.soft(figures.times.first_step_ms.p90).toBeLessThanOrEqual(RUN_FIRST_STEP_BAR_MS);
    expect.soft(figures.times.first_word_ms.p90).toBeLessThanOrEqual(RUN_FIRST_WORD_BAR_MS);
  } finally {
    await session.close();
  }
});

test("a plan's first row with the real model, twenty change requests", async ({
  browser,
}, info) => {
  needsRealModels();
  test.setTimeout(1_800_000);
  const anchor = (await createIssue({ project: "CORE", title: ANCHOR })).key;
  const requests: string[] = [];
  for (const [index, title] of CHANGED.entries()) {
    const issue = await createIssue({ project: "CORE", title });
    expect(issue.priority ?? null, `the priority ${title} holds before its request`).toBeNull();
    expect(issue.assignee ?? null, `the assignee ${title} holds before its request`).not.toBe(
      "bob"
    );
    expect(issue.labels ?? [], `the labels ${title} holds before its request`).toEqual([]);
    requests.push(changeWords(index, issue.key, title, anchor));
  }
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const runs: RunPress[] = [];
    for (const [index, words] of requests.entries()) {
      if (index > 0) await sleep(20_000);
      runs.push(await planInTheBar(page, words));
    }
    const figures = runFiguresOf(runs);
    await reportRunFigures(info, "plan first row", figures, ["first_row_ms"]);
    expect(figures.failed, "requests that drew no plan").toBe(0);
    expect(figures.times.first_row_ms.n, "requests that drew a plan").toBe(requests.length);
    expect(figures.times.first_row_ms.p90).toBeLessThanOrEqual(PLAN_FIRST_ROW_BAR_MS);
  } finally {
    await session.close();
  }
});
