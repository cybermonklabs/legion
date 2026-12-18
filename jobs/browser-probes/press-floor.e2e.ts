/** @stack real
 * A probe, not a row: in each writing box, two rounds, each in a page of its own, the timing row's ten undone newline key
 * presses on its 31,990-character text (the list's edit), beside ten presses of the same key on a
 * text of the same length whose last line is no list item (the browser's own new line), with the
 * page's layout, style and script time over each ten from `Performance.getMetrics`. */
import { expect, test } from "./textarea-list-test";
import { type Box, boxes, caret, openBox, sendsOnEnter } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;
const PLAIN_TEXT = `${LONG_TEXT.slice(0, LONG_TEXT.lastIndexOf("\n") + 1)}\nend`;

const METRICS = ["LayoutDuration", "RecalcStyleDuration", "ScriptDuration", "TaskDuration"];

for (const round of [1, 2]) {
  for (const box of boxes) {
    for (const [name, text] of [
      ["list", LONG_TEXT],
      ["plain", PLAIN_TEXT],
    ] as const) {
    test(`floor round ${round}: ${box} ${name}`, async ({ page }) => {
      test.setTimeout(300_000);
      const world = await seedWritingBoxes();
      const { field } = await openBox(page, world, box as Box);
      const key = sendsOnEnter(box as Box) ? "Shift+Enter" : "Enter";
      const cdp = await page.context().newCDPSession(page);
      await cdp.send("Performance.enable");
      const metrics = async () => {
        const { metrics: all } = (await cdp.send("Performance.getMetrics")) as {
          metrics: { name: string; value: number }[];
        };
        return Object.fromEntries(all.filter((m) => METRICS.includes(m.name)).map((m) => [m.name, m.value]));
      };
      await field.evaluate((textarea) => {
        const record = { pressed: [] as number[], shown: [] as number[] };
        (window as unknown as { __rec: typeof record }).__rec = record;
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
      const results: string[] = [];
      {
        await field.evaluate((textarea, value) => {
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
            textarea,
            value
          );
          textarea.dispatchEvent(new Event("input", { bubbles: true }));
        }, text);
        await expect(field).toHaveValue(text);
        const before = await page.evaluate(
          () => (window as unknown as { __rec: { shown: number[] } }).__rec.shown.length
        );
        const start = await metrics();
        for (let press = 1; press <= 10; press++) {
          await caret(field, text.length);
          await field.press(key);
          await expect
            .poll(() =>
              page.evaluate(
                () => (window as unknown as { __rec: { shown: number[] } }).__rec.shown.length
              )
            )
            .toBe(before + press);
          await field.press("ControlOrMeta+z");
          await expect(field).toHaveValue(text);
        }
        const end = await metrics();
        const record = await page.evaluate(
          () => (window as unknown as { __rec: { pressed: number[]; shown: number[] } }).__rec
        );
        const answers = record.shown
          .slice(before)
          .map((at, index) => Math.round(at - (record.pressed[before + index] ?? at)));
        const ninth = [...answers].sort((a, b) => a - b)[8];
        const spent = METRICS.map(
          (m) => `${m.replace("Duration", "")} ${Math.round(((end[m] ?? 0) - (start[m] ?? 0)) * 1000)}`
        ).join(" ");
        results.push(`${name} ninth ${ninth} ${JSON.stringify(answers)} [20 keys: ${spent} ms]`);
      }
      console.log(`FLOOR round ${round} ${box}: ${results.join(" || ")}`);
    });
    }
  }
}
