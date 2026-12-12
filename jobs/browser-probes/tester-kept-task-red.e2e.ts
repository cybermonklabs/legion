/** @stack real */
import { gfmItems } from "../web/src/__tests__/markdown-list-items";
import { expect, test } from "./test";
import { caret, openBox } from "./textarea-lists";
import { seedWritingBoxes } from "./writing-boxes";
for (const [family, before, at, parent, depth] of [
 ["blank box", "- [ ] Zero\n  - [ ] Alpha\n  - [x] \n\n    more\n- [x] Bravo", 25, "Zero", 2],
 ["checked no space", "- [x]\n\n  more", 5, null, 1],
 ["unchecked no space", "- [ ]\n\n  more", 0, null, 1],
 ["nested no space", "- [ ] Zero\n  - [x]\n\n    more\n- [ ] Bravo", 18, "Zero", 2],
 ["quoted no space", "> - [x]\n>\n>   more", 7, null, 1],
] as const) {
 // SLOW(>=2s): Opens a real comment box, presses Enter on a kept empty task and types in the item above it.
 test(`tester-red: new item above a kept task stays a task: ${family}`, async ({page}) => {
  const world = await seedWritingBoxes();
  const {field} = await openBox(page, world, "comment");
  await field.fill(before);
  await caret(field, at);
  await field.press("Enter");
  const result = await field.inputValue();
  const selection = await field.evaluate((e:HTMLTextAreaElement)=>e.selectionStart);
  const keptLine = result.lastIndexOf("\n",selection - 1) + 1;
  const newItemEnd = keptLine - 1;
  await caret(field, newItemEnd);
  await field.pressSequentially("Zed");
  const actual = await field.inputValue();
  console.log("KEPT_TASK_RED " + JSON.stringify({family,before,afterKey:result,selection,typed:actual,items:gfmItems(actual)}));
  await expect(field).toBeFocused();
  expect(gfmItems(actual).find(([w])=>w==="Zed")).toEqual(["Zed",parent,depth,false]);
 });
}
