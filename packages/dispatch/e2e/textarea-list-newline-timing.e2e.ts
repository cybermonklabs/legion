/** @stack real
 * The newline key's answer time on a text of the boxes' size, in each textarea where a person
 * writes: ten presses at the end of a long text's last list item, each read from its keydown to
 * the frame that draws its edit. The rows read the wall clock, so this is a wall-clock file
 * (`clockSpecNames` in `e2e/configurations.ts`): it runs in `chromium-alone`, with the machine to
 * itself, one worker and no retry:
 *
 *   bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 \
 *     e2e/textarea-list-newline-timing.e2e.ts
 */
import { expect, type Locator, test } from "./textarea-list-test";
import { boxes, caret, load, newlineKey, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

declare global {
  interface Window {
    /** Each press of the newline key the timing row makes: its keydown's time, and the time of a
     *  task queued in the first animation frame after the press changed the box's text. */
    __newlineAnswers?: { pressed: number[]; shown: number[] };
  }
}

/** A made-up text of 31,990 characters, which leaves room under the boxes' 32,000 for what the key
 *  writes: an item `* a…` and then a block of lines again and again, its last line `\t1)` an empty
 *  list item. The key on that line reads it alone, however much text stands above it. */
const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

/** The key answers within this long at the ninth-fastest of `PRESSES` presses. */
const ANSWER_MS = 200;
const PRESSES = 10;
/** The longest a press of the newline key may take to return. The browser answers a press once
 *  the page's handlers for it have run, so a handler that runs longer holds the page, and the
 *  timing row fails at its own assertion rather than at its timeout (`pressWithin`). */
const PRESS_MS = 2_000;

/** Presses `key` in `field`, and fails the row where the press has not returned within
 *  `PRESS_MS`. A press left running when the row fails ends with its page. */
async function pressWithin(field: Locator, key: string, press: number): Promise<void> {
  const timeUp = Promise.withResolvers<boolean>();
  const timer = setTimeout(() => timeUp.resolve(false), PRESS_MS);
  const returned = await Promise.race([field.press(key).then(() => true), timeUp.promise]);
  clearTimeout(timer);
  expect(returned, `the newline key's press ${press} returned within ${PRESS_MS / 1000} s`).toBe(
    true
  );
}

for (const box of boxes) {
  // SLOW(>=2s): Opens the real writing box, loads a text of the box's size and presses its newline key ten times at its end, undoing each press.
  test(`${box}: the newline key at the end of a long text's last list item answers within ${ANSWER_MS} ms at the ninth-fastest of ${PRESSES} presses`, async ({
    page,
  }, info) => {
    test.setTimeout(180_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const newline = newlineKey(box);
    // Each press's keydown time, caught in the capture phase before the box sees the key, and
    // the time of a task queued in the first animation frame after the box's text changed, which
    // runs once that frame is drawn. Both are the page's clock. The load and the undo between
    // presses change the text too, so only the change a press makes counts.
    await field.evaluate((textarea) => {
      const record = { pressed: [] as number[], shown: [] as number[] };
      window.__newlineAnswers = record;
      let pressed = false;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.key !== "Enter" || event.target !== textarea) return;
          record.pressed.push(event.timeStamp);
          pressed = true;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        if (!pressed) return;
        pressed = false;
        requestAnimationFrame(() => setTimeout(() => record.shown.push(performance.now()), 0));
      });
    });
    const ended = `${LONG_TEXT.slice(0, LONG_TEXT.lastIndexOf("\n") + 1)}\n`;
    await load(field, LONG_TEXT);
    const results: boolean[] = [];
    for (let press = 1; press <= PRESSES; press += 1) {
      await caret(field, LONG_TEXT.length);
      await pressWithin(field, newline, press);
      await expect
        .poll(() => page.evaluate(() => window.__newlineAnswers?.shown.length ?? 0), {
          message: `the newline key's press ${press} landed in the box`,
          timeout: 15_000,
        })
        .toBe(press);
      results.push((await field.inputValue()) === ended);
      await field.press("ControlOrMeta+z");
      await expect(field, `one undo takes back press ${press}`).toHaveValue(LONG_TEXT);
    }
    const record = await page.evaluate(() => window.__newlineAnswers);
    const answers = (record?.shown ?? []).map((at, index) => at - (record?.pressed[index] ?? at));
    await info.attach("newline key answers in ms", {
      body: JSON.stringify(answers),
      contentType: "application/json",
    });
    const ninthFastest = [...answers].sort((one, two) => one - two)[PRESSES - 2];
    expect(
      ninthFastest,
      `the newline key answered within ${ANSWER_MS} ms at the ninth-fastest of ${PRESSES} presses: ${answers.map(Math.round).join(", ")} ms`
    ).toBeLessThanOrEqual(ANSWER_MS);
    expect(results, "each press ended the list on the text's last line").toEqual(
      Array(PRESSES).fill(true)
    );
  });
}
