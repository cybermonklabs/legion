/** @stack real a task item emptied of its words over a block: the live document stores it and loads for every reader */
import type { Browser, Locator, Page } from "@playwright/test";

import { createIssue, createProject, getArtifactText, injectEmptiedTask } from "./api";
import { deleteEditorText, documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser, withAlice } from "./users";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

const STORED_LIST = "- [ ] []()\n  - [ ] B\n";

async function storedText(artifactId: string): Promise<string> {
  try {
    return (await getArtifactText(artifactId)).markdown;
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

function emptiedItem(page: Page): Locator {
  return documentEditor(page).locator(":scope > ul > li").first();
}

function topLevelItems(page: Page): Promise<{ first: string; under: string[] }[]> {
  return documentEditor(page)
    .locator(":scope > ul > li")
    .evaluateAll((items) => {
      const textOf = (element: Element | null): string => {
        if (element === null) return "";
        const copy = element.cloneNode(true) as Element;
        for (const cursor of copy.querySelectorAll(".proof-collab-cursor")) cursor.remove();
        return copy.textContent ?? "";
      };
      return items.map((item) => ({
        first: textOf(item.querySelector(":scope > p")),
        under: [...item.querySelectorAll(":scope > ul > li")].map(textOf),
      }));
    });
}

async function expectEmptiedItemOverB(page: Page): Promise<void> {
  await expect.poll(() => topLevelItems(page)).toEqual([{ first: "", under: ["B"] }]);
}

async function expectSecondReaderLoads(browser: Browser, issueKey: string): Promise<void> {
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await openSpec(page, issueKey, "B");
    await expectEmptiedItemOverB(page);
  } finally {
    await bob.close();
  }
}

// SLOW(>=2s): a live document edited with two keys, its stored text read back from Node, and a
test("Backspace over a task's words, then Tab, keeps its box in the stored text and the document loads", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "- [ ] P\n- [ ] B\n",
    title: "Emptied task, then Tab",
  });
  await withAlice(browser, async (page) => {
    await openSpec(page, issue.key, "B");
    await placeCaret(page, "after", "P");
    await page.keyboard.press("Backspace");
    await expect
      .poll(() => topLevelItems(page))
      .toEqual([
        { first: "", under: [] },
        { first: "B", under: [] },
      ]);
    await placeCaret(page, "after", "B");
    await page.keyboard.press("Tab");
    await expectEmptiedItemOverB(page);
    await expect(emptiedItem(page)).toHaveAttribute("data-item-type", "task");

    await expect.poll(() => storedText(issue.primary_artifact_id), PROBE).toBe(STORED_LIST);
    await expectSecondReaderLoads(browser, issue.key);
  });
});

// SLOW(>=2s): a live document edited with one key, its stored text read back from Node, and a
test("Backspace over a checked task's words above its sublist keeps its box in the stored text and the document loads", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "- [x] P\n  - [ ] B\n",
    title: "Emptied checked task over a sublist",
  });
  await withAlice(browser, async (page) => {
    await openSpec(page, issue.key, "B");
    await deleteEditorText(page, "P");
    await expectEmptiedItemOverB(page);
    await expect(emptiedItem(page)).toHaveAttribute("data-checked", "true");

    await expect
      .poll(() => storedText(issue.primary_artifact_id), PROBE)
      .toBe("- [x] []()\n  - [ ] B\n");
    await expectSecondReaderLoads(browser, issue.key);
  });
});

// SLOW(>=2s): a stored tree written by the test hook, its text read from Node, and two readers'
test("a document whose stored tree already holds an emptied task over a list loads with no edit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n",
    title: "Stored emptied task",
  });
  await injectEmptiedTask(issue.primary_artifact_id);
  const stored = `Intro.\n\n${STORED_LIST}`;
  expect(await storedText(issue.primary_artifact_id)).toBe(stored);

  await withAlice(browser, async (page) => {
    await openSpec(page, issue.key, "Intro.");
    await expectEmptiedItemOverB(page);
    await expect(documentEditor(page).locator(":scope > p")).toHaveText("Intro.");
    expect(await storedText(issue.primary_artifact_id)).toBe(stored);

    await expectSecondReaderLoads(browser, issue.key);
  });
});
