/** @stack real */

import {
  badgeOf,
  keptRewrite,
  rewriteRule,
  type Seeded,
  seedProject,
  seedSurface,
} from "./ask-card";
import {
  type HeightMotion,
  movementWithHeightTransition,
  observeAskHeight,
} from "./ask-card-height";
import { setModelRules } from "./fake-model-helpers";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const VIEWPORT = { height: 900, width: 1440 };
const STEP_PX = 16;
const AFTER_PRESS_MS = 3_000;
const CUT_OFF_MS = 600;

const PARAGRAPHS = [
  "The flip audit compares each ledger row with its mirror before a move, and it stops the move when a row and its mirror disagree. Today it runs after the nightly export, so a move that starts while the export is still writing is checked against rows that are up to an hour old, and a stale row can pass the check.",
  "Should the flip audit run before the ledger moves, or should the move go first and the audit check it after the export lets go of its lock? The second way keeps the export on time but lets a bad move stand until the audit reaches it, which on a busy night can be the next morning.",
] as const;

const REWRITTEN_PARAGRAPHS = [
  "Before any ledger row moves, the flip audit compares that row with its mirror, and it stops the move when the two disagree. At present the audit runs only after the nightly export ends, so a move that starts while the export is still writing is checked against rows that can be as much as an hour old, and a stale row can then pass the check without anyone noticing it was never fresh.",
  "So the choice is this: should the flip audit run before the ledger moves, or should the move go first and the audit check it once the export has let go of its lock? The second way keeps the export on its schedule, but it lets a bad move stand until the audit reaches that row, which on a busy night will not be before the next morning.",
] as const;

function rewritten(question: string): string {
  let text = question;
  let replaced = 0;
  PARAGRAPHS.forEach((paragraph, index) => {
    if (!text.includes(paragraph)) return;
    text = text.replace(paragraph, () => REWRITTEN_PARAGRAPHS[index] ?? paragraph);
    replaced += 1;
  });
  if (replaced === 0)
    throw new Error(`the recorded question holds no seeded paragraph: ${JSON.stringify(text)}`);
  return text;
}

interface Sample {
  readonly t: number;
  readonly top: number | null;
  readonly place: number | null;
  readonly heightMotion: HeightMotion;
  readonly drawn: number | null;
  readonly scrollHeight: number | null;
  readonly options: number | null;
  readonly answer: number | null;
  readonly asked: string;
  readonly wording: string | null;
}

declare global {
  interface Window {
    __wPressedAt?: number;
    __wSamples?: Sample[];
  }
}

async function startSampler(page: Page, cardSelector: string): Promise<void> {
  await observeAskHeight(page);
  return page.evaluate((selector) => {
    const samples: Sample[] = [];
    window.__wSamples = samples;
    function markPress(event: KeyboardEvent) {
      if (event.key !== "w") return;
      window.__wPressedAt = event.timeStamp;
      window.removeEventListener("keydown", markPress, true);
    }
    window.addEventListener("keydown", markPress, true);
    const tenths = (value: number) => Math.round(value * 10) / 10;
    const sample = (t: number) => {
      const card = document.querySelector(selector);
      const question = card?.querySelector("[data-ask-question]");
      const inner = question?.firstElementChild;
      const options = [...(card?.querySelectorAll("fieldset") ?? [])].find(
        (set) => set.querySelector("[data-ask-option]") !== null
      );
      const pane = document.querySelector('[data-testid="inbox-pane-scroller"]');
      const down = window.scrollY + (pane?.scrollTop ?? 0);
      const pageTop = (element: Element | null | undefined) =>
        element == null ? null : tenths(element.getBoundingClientRect().top + down);
      const box = question?.getBoundingClientRect();
      samples.push({
        answer: pageTop(card?.querySelector("[data-ask-answer]")),
        asked: question?.textContent?.trim() ?? "",
        drawn: inner == null ? null : tenths(inner.getBoundingClientRect().height),
        heightMotion: window.__askHeightMotion(question ?? undefined),
        options: pageTop(options),
        place: box === undefined ? null : tenths(box.height),
        scrollHeight: question == null ? null : question.scrollHeight,
        t,
        top: box === undefined ? null : tenths(box.top + down),
        wording: question?.getAttribute("data-ask-wording") ?? null,
      });
      requestAnimationFrame(sample);
    };
    return new Promise<void>((resolve) =>
      requestAnimationFrame((t) => {
        sample(t);
        requestAnimationFrame(() => resolve());
      })
    );
  }, cardSelector);
}

function note(type: string, description: string): void {
  test.info().annotations.push({ description, type });
}

async function seedCard(): Promise<Seeded> {
  return seedSurface("reading pane", { question: PARAGRAPHS.join("\n\n") });
}

// SLOW(>=2s): a rewrite in 50 ms pieces, then `w` on the settled card, read frame by frame.
test("pressing w on a settled Rewrite keeps the question inside its place", async ({ browser }) => {
  await seedProject();
  const seeded = await seedCard();
  await setModelRules([
    rewriteRule(await keptRewrite(seeded.askId, rewritten), { chunkMs: 50, delayMs: 1_000 }),
  ]);
  const alice = await asUser(browser, "alice", { viewport: VIEWPORT });
  try {
    const page = await alice.newPage();
    await page.goto(`/?item=${seeded.askId}`);
    const cardSelector = `[data-testid="inbox-pane"] [data-ask-card="${seeded.askId}"]`;
    const card = page.locator(cardSelector);
    await expect(card, "the reading pane draws the ask's card").toBeVisible();
    const option = card.locator("[data-ask-option]").first();
    await option.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
    await expect(option).toBeFocused();
    await page.keyboard.press("r");
    await expect(badgeOf(card)).toHaveText("Rewritten", { timeout: 30_000 });
    const question = card.locator("[data-ask-question]");
    await expect(question).toContainText(REWRITTEN_PARAGRAPHS[0].slice(0, 60));
    await expect
      .poll(() =>
        question.evaluate((question: HTMLElement) => ({
          clipped: question.style.overflow === "clip",
          resizing: question
            .getAnimations()
            .some(
              (animation) =>
                animation instanceof CSSTransition && animation.transitionProperty === "height"
            ),
        }))
      )
      .toEqual({ clipped: false, resizing: false });

    await startSampler(page, cardSelector);
    await page.keyboard.press("w");
    await page.waitForFunction((windowMs) => {
      const pressedAt = window.__wPressedAt;
      const last = window.__wSamples?.at(-1);
      return pressedAt !== undefined && last !== undefined && last.t >= pressedAt + windowMs;
    }, AFTER_PRESS_MS);
    const { samples, pressedAt } = await page.evaluate(() => ({
      samples: window.__wSamples ?? [],
      pressedAt: window.__wPressedAt,
    }));
    if (pressedAt === undefined) throw new Error("The sampler missed the w press.");
    expect(samples.length, "the sampler recorded a baseline and later frames").toBeGreaterThan(1);

    const changed = samples.findIndex((each) => each.asked !== (samples[0]?.asked ?? ""));
    expect(changed, "a frame drew the original wording after the press").toBeGreaterThan(0);
    note(
      "the frame that drew the original wording",
      `frame ${changed}, ${Math.round((samples[changed]?.t ?? pressedAt) - pressedAt)} ms after the press`
    );

    let clipped: Sample | undefined;
    let widest = 0;
    let widestAt = 0;
    for (const [index, each] of samples.entries()) {
      if (
        clipped === undefined &&
        each.scrollHeight !== null &&
        each.place !== null &&
        each.scrollHeight > each.place + 1
      )
        clipped = each;
      const before = samples[index - 1];
      if (before === undefined) continue;
      for (const measure of ["options", "answer"] as const) {
        const from = before[measure];
        const to = each[measure];
        if (from === null || to === null) continue;
        const step = movementWithHeightTransition(to - from, each.heightMotion);
        const move = Math.round(step * 10) / 10;
        if (Math.abs(move) > Math.abs(widest)) {
          widest = move;
          widestAt = Math.round(each.t - pressedAt);
        }
      }
    }
    note(
      "largest movement per step below the question after w",
      `${widest} px, ${widestAt} ms after the press`
    );
    const places = [...new Set(samples.map((each) => each.place))];
    const drawings = [...new Set(samples.map((each) => each.drawn))];
    note("the place's heights after w", places.join(", "));
    note("its drawing's heights after w", drawings.join(", "));
    note(
      "the question's text against its place",
      clipped === undefined
        ? "every frame holds the text inside the place"
        : `the text needs ${clipped.scrollHeight} px inside a place of ${clipped.place} px`
    );

    const settled = samples.at(-1);
    note(
      "the question's text against its place once it settles",
      settled === undefined
        ? "no frame was read"
        : `${settled.scrollHeight} px of text inside a place of ${settled.place} px`
    );
    expect(settled, "a frame was read after the press").toBeDefined();
    expect(
      Math.max(0, (settled?.scrollHeight ?? 0) - (settled?.place ?? 0)),
      `once it settles, the question's text is cut off by its place: ${settled?.scrollHeight} px of text inside ${settled?.place} px`
    ).toBeLessThanOrEqual(1);
    const hidden = samples.filter(
      (each) => (each.scrollHeight ?? 0) - (each.place ?? 0) > 1 && each.t - pressedAt > CUT_OFF_MS
    );
    expect(
      hidden.length,
      `the question's text stayed cut off past ${CUT_OFF_MS} ms, in ${hidden.length} frames`
    ).toBe(0);
    expect(samples.length, "frames were read after the press").toBeGreaterThan(0);
    expect(
      Math.abs(widest),
      `what is below the question moves ${widest} px per step, ${widestAt} ms after the press`
    ).toBeLessThanOrEqual(STEP_PX);
  } finally {
    await alice.close();
  }
});
