/** @stack stub The sweep moves focus through a recorded priority without changing its description. */
import { expect } from "@playwright/test";
import { createIssue, createPriority, createProject, patchIssue } from "./api";
import { walkFocus } from "./design-pages";
import { placeCaretIn } from "./editor";
import { listItems, selectionInEditor } from "./list-items";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  const priority = await createPriority({
    description: "- Parent\n- Target\n",
    owner: "alice",
    title: "Keyboard exit",
  });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Check the next focus stop" });
  await patchIssue(issue.key, { advances: [priority.id], status: "in_progress" });
  return { id: priority.id };
});

test("the navigation sweep leaves Description without indenting Target", async ({
  page,
  scene,
}) => {
  const path = `/priorities/${scene.id}`;
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(path);
  const editor = page.getByRole("textbox", { name: "Description", exact: true });
  await expect(editor).toContainText("Target");
  const nextStop = page.getByRole("link", { name: "Open in CORE", exact: true });
  await expect(nextStop).toBeVisible();
  await expect(page.getByRole("link", { name: "CORE-1", exact: true })).toBeVisible();
  const description = page.locator(".dispatch-description").filter({ has: editor });
  const text = await editor.innerText();
  const flat = [
    ["Parent", null],
    ["Target", null],
  ];
  expect(await listItems(editor)).toEqual(flat);
  const result = await walkFocus(
    page,
    {
      name: "Priority",
      path,
      focusRoots: ['[data-slot="nav-surface"]'],
    },
    {
      async enter() {
        await expect(editor).toBeFocused();
        await expect
          .soft(description, "Description needs a visible forced-colors outline")
          .toHaveCSS("outline-style", "solid");
        await expect.soft(description).toHaveCSS("outline-width", "2px");
        await placeCaretIn(editor, "after", "Tar");
        expect(await selectionInEditor(editor)).toEqual({
          anchor: ["Target", 3],
          focus: ["Target", 3],
        });
      },
      async leave() {
        const items = await listItems(editor);
        const next = await page.evaluate(() => document.activeElement?.getAttribute("title"));
        console.log("DESCRIPTION_EXIT", JSON.stringify({ items, next }));
        expect(items, "Tab must not indent Target underneath Parent").toEqual(flat);
        await expect(
          nextStop,
          "Control+M, Tab must move from Description to Open in CORE"
        ).toBeFocused();
        await expect
          .soft(nextStop, "Open in CORE needs a visible forced-colors outline")
          .toHaveCSS("outline-style", "solid");
        await expect.soft(nextStop).toHaveCSS("outline-width", "2px");
        await expect.soft(description).toHaveCSS("outline-style", "none");
      },
    }
  );
  expect(result.editor).toBeGreaterThan(0);
  const descriptionIndex = await editor.evaluate((node) => [...window.__walkSeen].indexOf(node));
  const nextIndex = await nextStop.evaluate((node) => [...window.__walkSeen].indexOf(node));
  expect(descriptionIndex).toBeGreaterThanOrEqual(0);
  expect(nextIndex).toBe(descriptionIndex + 1);
  expect(result.steps).toBeGreaterThan(result.editor);
  await expect(editor).not.toBeFocused();
  expect(await listItems(editor)).toEqual(flat);
  expect(await editor.innerText()).toEqual(text);
});
