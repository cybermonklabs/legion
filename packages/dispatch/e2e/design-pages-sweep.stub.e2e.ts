/** @stack stub The sweep moves focus through a recorded priority without changing its description. */
import { expect } from "@playwright/test";
import { createPriority } from "./api";
import { walkFocus } from "./design-pages";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  const priority = await createPriority({description:"- Parent\n- Target\n", owner:"alice", title:"Keyboard exit"});
  return { id: priority.id };
});

test("the navigation sweep leaves Description without indenting Target", async ({page,scene}) => {
  const path=`/priorities/${scene.id}`;
  await page.setViewportSize({width:1440,height:900});
  await page.goto(path);
  const editor=page.getByRole("textbox",{name:"Description",exact:true});
  await expect(editor).toContainText("Target");
  const text=await editor.innerText();
  const result=await walkFocus(page,{ name:"Priority",path,focusRoots:['[data-slot="nav-surface"]'] });
  expect(result.editor).toBeGreaterThan(0);
  expect(result.steps).toBeGreaterThan(result.editor);
  await expect(editor).not.toBeFocused();
  expect(await editor.innerText()).toEqual(text);
});
