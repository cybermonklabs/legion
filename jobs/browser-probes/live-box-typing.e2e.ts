/** @stack real
 * A probe, not a row: how long after its keydown the box draws a typed `x` and the newline key at
 * the end of a text of the box's size, in the comment box and the live view's box, each pressed
 * ten times and undone after each press. It prints the times as `LIVE_BOX_TIMES <box> {json}` and
 * asserts none of them, so the same probe served `main`'s client and the head's compares the two. */
import { expect, test } from "./textarea-list-test";
import { type Box, caret, openBox, sendsOnEnter } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

/** The timing row's text of 31,990 characters (`textarea-list-continue.e2e.ts`). */
const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

const PRESSES = 10;

for (const box of ["comment", "agent live composer"] as const satisfies readonly Box[]) {
  test(`live box typing: ${box}, a typed x and the newline key at the end of a long text`, async ({
    page,
  }) => {
    test.setTimeout(240_000);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    // Each press's keydown time, caught in the capture phase before the box sees the key, and the
    // time of a task queued in the first animation frame after the box's text changed, which runs
    // once that frame is drawn, as the timing row reads them. The load and each undo change the
    // text too, so only the change a press makes counts.
    const answers = await field.evaluateHandle((textarea) => {
      const record = {
        newline: { pressed: [] as number[], shown: [] as number[] },
        typed: { pressed: [] as number[], shown: [] as number[] },
      };
      let pressed: { pressed: number[]; shown: number[] } | undefined;
      window.addEventListener(
        "keydown",
        (event) => {
          if (event.target !== textarea) return;
          const kind =
            event.key === "x" ? record.typed : event.key === "Enter" ? record.newline : undefined;
          if (kind === undefined) return;
          kind.pressed.push(event.timeStamp);
          pressed = kind;
        },
        { capture: true }
      );
      textarea.addEventListener("input", () => {
        const kind = pressed;
        if (kind === undefined) return;
        pressed = undefined;
        requestAnimationFrame(() => setTimeout(() => kind.shown.push(performance.now()), 0));
      });
      return record;
    });
    await field.evaluate((textarea, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
        textarea,
        value
      );
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    }, LONG_TEXT);
    await expect(field).toHaveValue(LONG_TEXT);
    // End ends the box's typed run, so the first press is an undo step of its own and not part of
    // the load's, on a client whose newline key is the browser's own as on one whose is the list
    // key's. Each later press follows an undo, which closes the step before it.
    await field.press("End");
    const keys = [
      ["newline", sendsOnEnter(box) ? "Shift+Enter" : "Enter"],
      ["typed", "x"],
    ] as const;
    for (const [kind, key] of keys) {
      for (let press = 1; press <= PRESSES; press += 1) {
        await caret(field, LONG_TEXT.length);
        await field.press(key);
        await expect
          .poll(() => answers.evaluate((record, name) => record[name].shown.length, kind), {
            message: `${kind} press ${press} landed in the box`,
            timeout: 15_000,
          })
          .toBe(press);
        await field.press("ControlOrMeta+z");
        await expect(field, `one undo takes back ${kind} press ${press}`).toHaveValue(LONG_TEXT);
      }
    }
    const record = await answers.jsonValue();
    const times = ({ pressed, shown }: { pressed: number[]; shown: number[] }) =>
      shown.map((at, index) => Math.round(at - (pressed[index] ?? at)));
    console.log(
      "LIVE_BOX_TIMES",
      box,
      JSON.stringify({ typed: times(record.typed), newline: times(record.newline) })
    );
  });
}
