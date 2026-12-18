/** @stack real
 * A probe, not a row: the cost of each way to write the newline key's edit at the end of the
 * timing row's 31,990-character text, called in the page on the box, in the comment box and the
 * live view's box: the call itself (with the box's own input handlers) and the time to the next
 * drawn frame. */
import { expect, test } from "./textarea-list-test";
import { type Box, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

const LONG_BLOCK = "\n  *\n   > - -\n\ta\n\t1)";
const LONG_BLOCKS = LONG_BLOCK.repeat(Math.floor((31_990 - "* a".length) / LONG_BLOCK.length));
const LONG_TEXT = `* ${"a".repeat(31_990 - "* ".length - LONG_BLOCKS.length)}${LONG_BLOCKS}`;

const SHAPES = [
  "insertText at the caret",
  "insertLineBreak at the caret",
  "select the line, insertText",
  "select the line, insertText, select again",
  "select the line only",
  "select the line, delete, insertText",
  "setRangeText and input",
] as const;

for (const box of ["comment", "agent live composer"] as const satisfies readonly Box[]) {
  for (const shape of SHAPES) {
    for (const run of [1, 2, 3, 4, 5]) {
      test(`edit shapes: ${box}: ${shape}: ${run}`, async ({ page }) => {
        const world = await seedWritingBoxes();
        const { field } = await openBox(page, world, box);
        await field.focus();
        await field.evaluate((textarea, value) => {
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
            textarea,
            value
          );
          textarea.dispatchEvent(new Event("input", { bubbles: true }));
        }, LONG_TEXT);
        await expect(field).toHaveValue(LONG_TEXT);
        await page.evaluate(
          () => new Promise<void>((done) => requestAnimationFrame(() => setTimeout(done, 200)))
        );
        const [call, frame, after] = await field.evaluate(
          (textarea, which) =>
            new Promise<[number, number, string]>((done) => {
              const box = textarea as HTMLTextAreaElement;
              box.focus();
              const end = box.value.length;
              const lineStart = box.value.lastIndexOf("\n") + 1;
              box.setSelectionRange(end, end);
              const started = performance.now();
              if (which === "insertText at the caret") {
                document.execCommand("insertText", false, "\n");
              } else if (which === "insertLineBreak at the caret") {
                document.execCommand("insertLineBreak");
              } else if (which === "select the line, insertText") {
                box.setSelectionRange(lineStart, end);
                document.execCommand("insertText", false, "\n");
              } else if (which === "select the line, insertText, select again") {
                box.setSelectionRange(lineStart, end);
                document.execCommand("insertText", false, "\n");
                box.setSelectionRange(lineStart + 1, lineStart + 1, "none");
              } else if (which === "select the line only") {
                box.setSelectionRange(lineStart, end);
              } else if (which === "select the line, delete, insertText") {
                box.setSelectionRange(lineStart, end);
                document.execCommand("delete");
                document.execCommand("insertText", false, "\n");
              } else {
                box.setRangeText("\n", lineStart, end, "end");
                box.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: "\n" }));
              }
              const called = performance.now();
              requestAnimationFrame(() =>
                setTimeout(
                  () => done([called - started, performance.now() - started, JSON.stringify(box.value.slice(-12))]),
                  0
                )
              );
            }),
          shape
        );
        console.log(`EDIT_SHAPE ${box} | ${shape} | run ${run} | call ${Math.round(call)} | frame ${Math.round(frame)} | ends ${after}`);
      });
    }
  }
}
