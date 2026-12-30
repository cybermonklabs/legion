import { createIssue, createProject, patchIssue } from "./api";
import { nextFrames } from "./frames";
import { openIssueDetails } from "./issue-details";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const editor of ["route", "parent"] as const) {
  for (const key of ["Escape", "/", "s"] as const) {
    test(`probe ${editor} ${key} @webkit`, async ({ browser, browserName }) => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Closed under its editor" });
      const context = await asUser(browser, "alice");
      try {
        const page = await context.newPage();
        await page.setViewportSize({ width: 1280, height: 900 });
        await page.goto(`/issues/${issue.key}`);
        const details = await openIssueDetails(page);
        const opener = details.getByRole("button", {
          name: editor === "route" ? "Messages default to no route" : "None, set parent issue",
        });
        await opener.press("Enter");
        const box = page.getByRole("textbox", {
          exact: true,
          name: editor === "route" ? "Message route" : "Parent",
        });
        await expect(box).toBeFocused();
        const draft = editor === "route" ? "role:reviewer" : "CORE-12";
        await page.keyboard.type(draft);
        await patchIssue(issue.key, { status: "done" });
        await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
        await nextFrames(page, 3);
        const read = async (when: string) => {
          const active = await page.evaluate(() => {
            const at = document.activeElement;
            const name = at?.getAttribute("aria-label") ?? (at as HTMLInputElement)?.labels?.[0]?.textContent ?? at?.textContent?.slice(0, 40);
            return at === document.body ? "BODY" : `${at?.tagName} "${name}"`;
          });
          const boxes = await box.count();
          const value = boxes === 0 ? "-" : await box.inputValue();
          const state = boxes === 0 ? "-" : await box.evaluate((at) => `disabled=${(at as HTMLInputElement).disabled} readOnly=${(at as HTMLInputElement).readOnly} tabIndex=${(at as HTMLInputElement).tabIndex}`);
          const dialogs = await page.getByRole("dialog").count();
          console.log(
            `LOOK ${browserName} ${editor} ${key} | ${when} | focus ${active} | box ${boxes} "${value}" ${state} | details ${await details.isVisible()} | dialogs ${dialogs}`
          );
        };
        await read("closed");
        await page.keyboard.press(key);
        await nextFrames(page, 5);
        await page.waitForTimeout(400);
        await read(`after ${key}`);
        if (key === "Escape") {
          await patchIssue(issue.key, { status: "backlog" });
          await expect(page.getByRole("button", { name: "Reopen" })).toHaveCount(0);
          await nextFrames(page, 3);
          await read("open again");
          if ((await box.count()) === 0) {
            await opener.click();
            await expect(box).toBeVisible();
            await read("opened by hand");
          }
        }
      } finally {
        await context.close();
      }
    });
  }
}
