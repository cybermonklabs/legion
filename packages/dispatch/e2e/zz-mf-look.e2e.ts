/** @stack real
 * scratch: sizes of the thread box with the old and the new classes */
import { test } from "./textarea-list-test";
import { openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";

for (const [size, width, height, hasTouch] of [
  ["1440-mouse", 1440, 900, false],
  ["1280-touch", 1280, 900, true],
  ["1024-mouse", 1024, 768, false],
  ["390-touch", 390, 844, true],
] as const) {
  test.describe(size, () => {
    test.use({ hasTouch, viewport: { height, width } });
    test(`thread box ${size}`, async ({ page }) => {
      const { field } = await openBox(page, await seedWritingBoxes(), "message");
      const read = () =>
        field.evaluate((node) => {
          const own = getComputedStyle(node);
          const box = node.closest("form")?.getBoundingClientRect();
          return `${node.getBoundingClientRect().height.toFixed(1)} high, font ${own.fontSize}/${own.lineHeight}, colour ${own.color}, outline ${own.outlineStyle}, form ${box?.height.toFixed(1)}`;
        });
      for (const look of ["new", "old"]) {
        if (look === "old")
          await field.evaluate((node) => {
            const around = node.parentElement;
            around?.classList.remove("text-sm");
            around?.classList.add("text-[15px]", "leading-6");
          });
        await field.fill("");
        const empty = await read();
        await field.fill("1\n2\n3\n4\n5\n6");
        const six = await read();
        await field.fill(Array.from({ length: 40 }, (_, at) => `line ${at}`).join("\n"));
        console.log(`LOOK ${size} ${look}: empty ${empty} | six ${six} | forty ${await read()}`);
      }
    });
  });
}
