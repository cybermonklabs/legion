/** @stack stub */
import { expect } from "@playwright/test";
import { createPriority } from "./api";
import { sweepPageFocus } from "./design-pages";
import { placeCaretIn } from "./editor";
import { navRoot } from "./nav-column";
import { seedNavColumn } from "./nav-seed";
import { stubbed } from "./stub/stub-test";

const test = stubbed(async () => {
  await seedNavColumn();
  const { id } = await createPriority({ description: "- Parent\n- Target", owner: "alice", title: "Keyboard sweep" });
  return { path: `/priorities/${id}` };
});

test("the focus sweep leaves the Description list without changing its text", async ({ page, scene }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(scene.path);
  const description = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(description).toContainText("Target");
  await expect(page.locator(`${navRoot} a[href="/projects/NAV"]`)).toBeVisible();
  const before = await description.innerHTML();
  await placeCaretIn(description, "after", "Target");
  await description.blur();
  const reading = await sweepPageFocus(page, { focusRoots: [navRoot], name: "Priority Description" });
  const editor = reading.stops.findIndex((stop) => stop.editor && stop.name.includes("Description"));
  expect(editor, "a preceding stop and the Description editor").toBeGreaterThan(0);
  expect(reading.stops[editor]?.escaped, "the editor's own Tab exit").toBe(true);
  expect(reading.stops[editor + 1], "the stop immediately after Description").toBeDefined();
  expect(reading.checked).toBeGreaterThan(0);
  expect(reading.complete).toBe(true);
  await expect.poll(() => description.innerHTML()).toBe(before);
});
