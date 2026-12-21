/** @stack real Times the painted answer on a model-backed test stack, never against production. */
import { createIssue, createProject } from "./api";
import { setModelRules } from "./fake-model-helpers";
import { modKey } from "./keyboard-palette";
import {
  armPress,
  delayWordReads,
  figuresOf,
  type Press,
  pressEnded,
  reportFigures,
} from "./model-aid-latency-lib";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const CARD_FIRST_WORD_BAR_MS = 5_000;

test.describe.configure({ retries: 0 });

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

test("delaying the card stream by six seconds breaks the first-word assertion", async ({
  browser,
}, info) => {
  test.skip(!process.env.DISPATCH_E2E_MODELS, "requires a configured command bar model");
  if (process.env.DISPATCH_E2E_MODELS === "fake") {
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
  }
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const held = await delayWordReads(page, 6_000, (path) =>
      /^\/api\/v2\/going-requests\/[^/]+\/stream$/u.test(path)
    );
    const bar = await openCardBar(page);
    const box = bar.getByRole("combobox");
    await box.fill("When does the quasar observation log say the team meets");
    await armPress(page, bar, watch);
    held.start();
    await box.press("?");
    const press = await pressEnded(page, 35_000);
    await reportFigures(info, "six-second delivery hold", figuresOf([press]));
    expect(press.outcome).toBe("shown");
    if (press.outcome === "shown") {
      expect(press.firstWordMs).toBeGreaterThan(6_000);
      expect(() => expect(press.firstWordMs).toBeLessThanOrEqual(CARD_FIRST_WORD_BAR_MS)).toThrow();
    }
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
    for (const question of questions) {
      const press = await askAtLastKey(page, question);
      if (press.outcome === "shown" && (await page.getByTestId("going-answer-replaced").count()))
        replaced++;
      else presses.push(press);
    }
    info.annotations.push({ description: String(replaced), type: "replaced answers" });
    const figures = figuresOf(presses);
    await reportFigures(info, "card first words", figures);
    expect(figures.failed).toBe(0);
    expect(figures.shown).toBeGreaterThan(0);
    expect(figures.firstWord.p90).toBeLessThanOrEqual(CARD_FIRST_WORD_BAR_MS);
    expect(figures.shown + replaced).toBe(questions.length);
    await info.attach("command bar with a real model answer", {
      body: await page.getByRole("dialog", { name: "Search" }).screenshot(),
      contentType: "image/png",
    });
  } finally {
    await session.close();
  }
});

test("a key press with the bar open, twenty presses", async ({ browser }) => {
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const bar = await openCardBar(page);
    const box = bar.getByRole("combobox");
    const times: number[] = [];
    for (let i = 0; i < 20; i++) {
      const expected = "q".repeat(i + 1);
      await box.evaluate((input, value) => {
        if (!(input instanceof HTMLInputElement))
          throw new Error("The command bar is not an input.");
        delete input.dataset.keyPaintMs;
        input.addEventListener(
          "keydown",
          (event) => {
            const frame = () => {
              if (input.value === value) {
                input.dataset.keyPaintMs = String(performance.now() - event.timeStamp);
              } else {
                requestAnimationFrame(frame);
              }
            };
            requestAnimationFrame(frame);
          },
          { once: true }
        );
      }, expected);
      await box.press("q");
      await expect(box).toHaveValue(expected);
      await expect(box).toHaveAttribute("data-key-paint-ms", /^\d/u);
      times.push(Number(await box.getAttribute("data-key-paint-ms")));
    }
    times.sort((left, right) => left - right);
    console.log(`command bar keypress: ${times.length} presses; p90 ${times[17]} ms`);
    expect(times[17]).toBeLessThanOrEqual(200);
  } finally {
    await session.close();
  }
});

test("a burst of three questions in ten seconds, four times", async ({ browser }, info) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "real", "uses the real command bar model");
  test.setTimeout(480_000);
  const sessions = await Promise.all(
    ["alice", "bob", "carol"].map((login) => asUser(browser, login))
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
      const replacements = await Promise.all(
        pages.map((page) => page.getByTestId("going-answer-replaced").count())
      );
      await reportFigures(
        info,
        `burst ${burst} (${replacements.filter(Boolean).length} replaced)`,
        figuresOf(presses.filter((_, index) => !replacements[index]))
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
