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
import { boxes, caret, expectCaret, load, newlineKey, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

declare global {
  interface Window {
    __newlineAnswers?: number[];
  }
}

const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

const ANSWER_MS = 200;
const PRESSES = 10;
const PRESS_MS = 2_000;

async function pressWithin(field: Locator, key: string, press: number): Promise<void> {
  const timeUp = Promise.withResolvers<boolean>();
  const timer = setTimeout(() => timeUp.resolve(false), PRESS_MS);
  const returned = await Promise.race([field.press(key).then(() => true), timeUp.promise]);
  clearTimeout(timer);
  expect(returned, `the newline key's press ${press} returned within ${PRESS_MS / 1000} s`).toBe(
    true
  );
}

for (const box of [...boxes, "issue page composer"] as const) {
  // SLOW(>=2s): Opens the real writing box, loads a text of the box's size and presses its newline key ten times at its end, undoing each press.
  test(`${box}: the newline key at the end of a long text's last list item answers within ${ANSWER_MS} ms at the ninth-fastest of ${PRESSES} presses`, async ({
    page,
  }, info) => {
    test.setTimeout(180_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    const newline = newlineKey(box);
    await field.evaluate((textarea) => {
      const answers: number[] = [];
      window.__newlineAnswers = answers;
      let pressedAt: number | undefined;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.key !== "Enter" || event.target !== textarea) return;
          pressedAt = event.timeStamp;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        const sentAt = pressedAt;
        if (sentAt === undefined) return;
        pressedAt = undefined;
        requestAnimationFrame(() => setTimeout(() => answers.push(performance.now() - sentAt), 0));
      });
    });
    const ended = `${LONG_TEXT.slice(0, LONG_TEXT.lastIndexOf("\n") + 1)}\n`;
    await load(field, LONG_TEXT);
    const results: boolean[] = [];
    for (let press = 1; press <= PRESSES; press += 1) {
      await caret(field, LONG_TEXT.length);
      await page.evaluate(() => {
        const { promise, resolve } = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        return promise;
      });
      await pressWithin(field, newline, press);
      await expect
        .poll(() => page.evaluate(() => window.__newlineAnswers?.length ?? 0), {
          message: `the newline key's press ${press} landed in the box`,
          timeout: 15_000,
        })
        .toBe(press);
      results.push((await field.inputValue()) === ended);
      await expectCaret(field, ended.length);
      await field.press("ControlOrMeta+z");
      await expect(field, `one undo takes back press ${press}`).toHaveValue(LONG_TEXT);
      await expectCaret(field, LONG_TEXT.length);
    }
    const answers = await page.evaluate(() => window.__newlineAnswers ?? []);
    expect(answers, "one timing sample per measured press").toHaveLength(PRESSES);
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
