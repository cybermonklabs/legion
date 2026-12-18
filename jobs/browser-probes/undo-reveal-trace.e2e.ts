/** @stack real
 * A probe, not a row: who moves the box's scroll, and to what, around one undo that restores a
 * long selection, in the live view's box and the issue page's line. */
import { expect, test } from "./textarea-list-test";
import { type Box, caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LINES = 30;
const draft = Array.from({ length: LINES }, (_, index) => `line ${index + 1}`).join("\n");

for (const box of ["agent live composer", "issue page composer", "comment"] as const satisfies readonly Box[]) {
  test(`trace: ${box} undo reveal`, async ({ page }) => {
    await page.setViewportSize({ height: 844, width: 1280 });
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, box);
    await field.evaluate((textarea, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(textarea, value);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    }, draft);
    await expect(field).toHaveValue(draft);
    const start = draft.indexOf("\nline 6\n") + 1;
    await caret(field, start);
    await field.evaluate((textarea) => {
      textarea.setSelectionRange(textarea.selectionStart, textarea.value.length, "forward");
    });
    await page.keyboard.type("x");
    await expect(field).toHaveValue(`${draft.slice(0, start)}x`);
    await page.evaluate(() => new Promise<void>((done) => requestAnimationFrame(() => setTimeout(done, 50))));
    await field.evaluate((textarea) => {
      const log: unknown[] = [];
      (window as unknown as { __trace: unknown[] }).__trace = log;
      const desc = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
      const state = (what: string) => [
        what,
        Math.round(textarea.scrollTop),
        textarea.scrollHeight,
        textarea.clientHeight,
        textarea.style.height,
        textarea.selectionStart,
        textarea.selectionEnd,
        textarea.value.length,
        performance.now().toFixed(1),
      ];
      Object.defineProperty(textarea, "scrollTop", {
        configurable: true,
        get() {
          return desc?.get?.call(this);
        },
        set(value: number) {
          log.push([...state(`set ${value}`), (new Error().stack ?? "").split("\n").slice(2, 6).join(" | ")]);
          desc?.set?.call(this, value);
          log.push(state("after set"));
        },
      });
      const select = HTMLTextAreaElement.prototype.setSelectionRange;
      textarea.setSelectionRange = function (...args: Parameters<typeof select>) {
        log.push([...state(`select ${args.join(",")}`), (new Error().stack ?? "").split("\n").slice(2, 5).join(" | ")]);
        select.apply(this, args);
        log.push(state("after select"));
      };
      for (const type of ["beforeinput", "input", "scroll", "keydown", "keyup", "select"]) {
        textarea.addEventListener(type, (event) => log.push(state(`${type}${event instanceof InputEvent ? ` ${event.inputType}` : ""}`)), true);
      }
      new ResizeObserver(() => log.push(state("resize"))).observe(textarea);
    });
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(draft);
    for (let frame = 0; frame < 6; frame++) {
      await page.evaluate(() => new Promise<void>((done) => requestAnimationFrame(() => done())));
    }
    const trace = await page.evaluate(() => (window as unknown as { __trace: unknown[] }).__trace);
    console.log(`UNDO_TRACE ${box}\n${trace.map((row) => JSON.stringify(row)).join("\n")}`);
  });
}
