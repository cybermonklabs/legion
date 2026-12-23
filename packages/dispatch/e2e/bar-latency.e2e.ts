/** @stack real Times the painted answer on a model-backed test stack, never against production. */
import { setTimeout as sleep } from "node:timers/promises";
import { createIssue, createProject } from "./api";
import { setModelRules } from "./fake-model-helpers";
import { modKey } from "./keyboard-palette";
import { armPress, figuresOf, type Press, pressEnded, reportFigures } from "./model-aid-latency-lib";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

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

test.beforeEach(async () => {
  test.skip(Boolean(process.env.PLAYWRIGHT_BASE_URL), "never sends trial questions to production");
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Quasar observation log" });
});

test("delaying the card stream by six seconds breaks the first-word assertion", async ({ browser }, info) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "fake", "control holds delivery from the stand-in stack");
  await setModelRules([{ model: "stand-in-command-bar", reply: {
    text: JSON.stringify({ answer: "The log records the observations.", block: { kind: "none" } }),
  } }]);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    let holdStream = false;
    await page.route(/\/api\/v2\/going-requests\/[^/]+\/stream$/u, async (route) => {
      if (holdStream && route.request().method() === "GET") await sleep(6_000);
      await route.continue();
    });
    const bar = await openCardBar(page);
    const box = bar.getByRole("combobox");
    await box.fill("quasar observation lo");
    await armPress(page, bar, watch);
    holdStream = true;
    await box.press("s");
    const press = await pressEnded(page, 20_000);
    await reportFigures(info, "six-second delivery hold", figuresOf([press]));
    expect(press.outcome).toBe("shown");
    if (press.outcome === "shown") expect(press.firstWordMs).toBeGreaterThan(6_000);
  } finally {
    await session.close();
  }
});

test("the card's first word with the real model, twenty questions", async ({ browser }, info) => {
  test.skip(process.env.DISPATCH_E2E_MODELS !== "real", "uses the real command bar model");
  test.setTimeout(480_000);
  const session = await asUser(browser, "alice");
  try {
    const page = await session.newPage();
    const presses: Press[] = [];
    let replaced = 0;
    for (let i = 0; i < 20; i++) {
      const bar = await openCardBar(page);
      const box = bar.getByRole("combobox");
      await box.fill(`What is in the quasar observation log? Row ${i + 1}`);
      await armPress(page, bar, watch);
      await box.press("?");
      const press = await pressEnded(page, 20_000);
      if (await bar.getByTestId("going-answer-replaced").count()) replaced++;
      else presses.push(press);
    }
    info.annotations.push({ description: String(replaced), type: "replaced answers" });
    const figures = figuresOf(presses);
    await reportFigures(info, "card first words", figures);
    expect(figures.failed).toBe(0);
    expect(figures.shown).toBeGreaterThan(0);
    expect(figures.firstWord.p90).toBeLessThanOrEqual(5_000);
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
      await box.evaluate((input) => {
        input.addEventListener("keydown", () => {
          const start = performance.now();
          requestAnimationFrame(() => {
            input.dataset.keyPaintMs = String(performance.now() - start);
          });
        }, { once: true });
        delete input.dataset.keyPaintMs;
      });
      await box.press("q");
      await expect(box).toHaveAttribute("data-key-paint-ms", /^\d/u);
      times.push(Number(await box.getAttribute("data-key-paint-ms")));
    }
    times.sort((left, right) => left - right);
    expect(times[17]).toBeLessThanOrEqual(200);
  } finally {
    await session.close();
  }
});
