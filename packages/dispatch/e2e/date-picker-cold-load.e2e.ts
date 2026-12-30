/** @stack real the Conversation composer opens the first Date chunk for a stored issue */
import { createIssue, createProject } from "./api";
import { commentField } from "./ref-picker";
import { expect, test } from "./test";
import { dateDialog, openDateMention } from "./writing-boxes";

const dateChunk = /\/assets\/DateMentionPicker-[^/]+\.js$/u;

// SLOW(>=2s): the browser opens a stored issue and loads the Date dialog twice.
test("Escape cancels Date while the picker bundle is still loading", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Date picker cancellation" });
  const release = Promise.withResolvers<void>();
  const intercepted = Promise.withResolvers<string>();
  await page.route(dateChunk, async (route) => {
    intercepted.resolve(route.request().url());
    await release.promise;
    await route.continue();
  });

  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = commentField(page);
    const dialog = dateDialog(field);
    await openDateMention(field);
    await field.press("Enter");
    const chunkUrl = await intercepted.promise;
    await expect(dialog).toHaveCount(0);
    const compositionContinued = await field.evaluate((element) =>
      element.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          isComposing: true,
          bubbles: true,
          cancelable: true,
        })
      )
    );
    expect(compositionContinued).toBe(true);
    await field.press("Escape");
    release.resolve();
    await page.evaluate(async (url) => {
      // Wait for the actual production chunk URL selected by the app.
      await import(url);
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frame.resolve()));
      await frame.promise;
    }, chunkUrl);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("@date");
    await expect(dialog).toBeHidden();

    await field.clear();
    await openDateMention(field);
    await field.press("Enter");
    await expect(dialog.getByLabel("Date", { exact: true })).toBeFocused();
  } finally {
    release.resolve();
  }
});
