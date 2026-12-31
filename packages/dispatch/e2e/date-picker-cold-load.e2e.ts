/** @stack real a stored issue exercises the first Date chunk in Conversation, the Conversation Tree, and the document editor */
import { createComment, createIssue, createProject } from "./api";
import { documentEditor, openSpec } from "./editor";
import { nextFrames } from "./frames";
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

// SLOW(>=2s): the browser opens a stored issue and holds the first Date download.
test("Enter leaves the Conversation draft unchanged while Date is loading", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Date picker pending Enter" });
  const release = Promise.withResolvers<void>();
  const intercepted = Promise.withResolvers<void>();
  await page.route(dateChunk, async (route) => {
    intercepted.resolve();
    await release.promise;
    await route.continue();
  });

  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = commentField(page);
    const dialog = dateDialog(field);
    await field.fill("Handoff ");
    const option = await openDateMention(field);
    await field.press("Enter");
    await intercepted.promise;
    await expect(option).toHaveCount(0);
    await expect(dialog).toHaveCount(0);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("Handoff @date");
    const compositionContinued = await field.evaluate((element) =>
      element.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          isComposing: true,
          bubbles: true,
          cancelable: true,
        })
      )
    );
    expect(compositionContinued).toBe(true);
    await page.keyboard.press("Enter");
    await nextFrames(page);
    await expect(field).toHaveValue("Handoff @date");
    release.resolve();
    await expect(dialog.getByLabel("Date", { exact: true })).toBeFocused();
    await expect(field).toHaveValue("Handoff @date");
  } finally {
    release.resolve();
  }
});

// SLOW(>=2s): a real Tree draft opens its first Date dialog and saves through the issue API.
test("a second Enter cannot save a new Tree row while Date is loading", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Date picker pending Tree save" });
  const post = await createComment(issue.key, {
    body: "- The existing post.",
    under: `dispatch://${issue.key}`,
  });
  const release = Promise.withResolvers<void>();
  const intercepted = Promise.withResolvers<void>();
  await page.route(dateChunk, async (route) => {
    intercepted.resolve();
    await release.promise;
    await route.continue();
  });
  const saves: unknown[] = [];
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v2/issues/${issue.key}/comments`
    ) {
      saves.push(request.postDataJSON());
    }
  });

  try {
    await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
    const row = page.locator(`[data-tree-row="comment/${post.id}"]`);
    await row.click();
    await row.press("Enter");
    const draft = page.locator("[data-tree-line]").getByRole("textbox", { name: "Row words" });
    await draft.fill("Handoff ");
    const option = await openDateMention(draft);
    await draft.press("Enter");
    await intercepted.promise;
    await expect(option).toHaveCount(0);
    const dialog = dateDialog(draft);
    await expect(dialog).toHaveCount(0);

    await page.keyboard.press("Enter");
    await nextFrames(page);
    expect(saves, "comment writes while the Date chunk is held").toEqual([]);
    await expect(draft).toBeFocused();
    await expect(draft).toHaveValue("Handoff @date");

    release.resolve();
    const day = dialog.getByLabel("Date", { exact: true });
    await expect(day).toBeFocused();
    await day.fill("2026-10-08");
    await dialog.getByRole("button", { name: "Insert date" }).click();
    await expect(draft).toBeFocused();
    await draft.press("Enter");
    await expect
      .poll(() => saves)
      .toEqual([
        expect.objectContaining({ body: expect.stringContaining("dispatch-time:2026-10-08") }),
      ]);
  } finally {
    release.resolve();
  }
});

for (const offline of [false, true]) {
  // SLOW(>=2s): a real Tree editor survives a failed first Date download.
  test(`a failed Date download leaves the Tree draft active ${offline ? "offline" : "online"}`, async ({
    context,
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Date picker download failure" });
    const post = await createComment(issue.key, {
      body: "- The existing post.",
      under: `dispatch://${issue.key}`,
    });
    const release = Promise.withResolvers<void>();
    const intercepted = Promise.withResolvers<void>();
    await page.route(dateChunk, async (route) => {
      intercepted.resolve();
      await release.promise;
      if (offline) await route.continue();
      else await route.abort();
    });
    const documents: string[] = [];
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.resourceType() === "document") {
        documents.push(request.url());
      }
    });

    try {
      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const issueUrl = page.url();
      expect(documents).toEqual([issueUrl]);
      const row = page.locator(`[data-tree-row="comment/${post.id}"]`);
      await row.click();
      await row.press("e");
      const editor = row.getByRole("textbox", { name: "Row words" });
      await expect(editor).toBeFocused();
      const original = await editor.elementHandle();
      await editor.fill("Handoff ");
      const option = await openDateMention(editor);
      const failed = page.waitForEvent("requestfailed", (request) => dateChunk.test(request.url()));
      await editor.press("Enter");
      await intercepted.promise;
      await expect(option).toHaveCount(0);
      await expect(editor).toHaveValue("Handoff @date");
      await expect(dateDialog(editor)).toHaveCount(0);
      if (offline) await context.setOffline(true);
      await expect.poll(() => page.evaluate(() => navigator.onLine)).toBe(!offline);
      release.resolve();
      const request = await failed;
      expect(request.failure()?.errorText).toBe(
        offline ? "net::ERR_INTERNET_DISCONNECTED" : "net::ERR_FAILED"
      );
      await nextFrames(page);

      expect(documents, "document requests after the optional chunk failed").toEqual([issueUrl]);
      await expect(page).toHaveURL(issueUrl);
      await expect(editor).toBeFocused();
      await expect(editor).toHaveValue("Handoff @date");
      expect(
        await original.evaluate(
          (node) => node.isConnected && node.ownerDocument.activeElement === node
        )
      ).toBe(true);
      await expect(dateDialog(editor)).toHaveCount(0);

      await page.keyboard.press("Shift+Enter");
      await expect(editor).toHaveValue("Handoff @date\n");
      if (offline) await context.setOffline(false);
      await nextFrames(page);
      expect(documents).toEqual([issueUrl]);
      await expect(page).toHaveURL(issueUrl);
    } finally {
      release.resolve();
      if (offline) await context.setOffline(false);
    }
  });
}

for (const outcome of ["Escape", "failure", "success"]) {
  // SLOW(>=2s): the browser opens a real document and its version form during a held Date download.
  test(`a pending document Date picker yields to Name version on ${outcome}`, async ({ page }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "Planning notes.\n",
      title: "Date pending while naming a version",
    });
    const release = Promise.withResolvers<void>();
    const intercepted = Promise.withResolvers<string>();
    await page.route(dateChunk, async (route) => {
      intercepted.resolve(route.request().url());
      await release.promise;
      if (outcome === "failure") await route.abort();
      else await route.continue();
    });

    try {
      await openSpec(page, issue.key, "Planning notes.");
      const editor = documentEditor(page);
      await editor.press("Control+End");
      await editor.press("Enter");
      await editor.pressSequentially("Handoff ");
      const date = await openDateMention(editor);
      await editor.press("Enter");
      const url = await intercepted.promise;
      await expect(date).toHaveCount(0);
      await expect(editor).toBeFocused();
      await expect(dateDialog(editor)).toHaveCount(0);

      const nameVersion = page.getByRole("button", { exact: true, name: "Name version" });
      await nameVersion.click();
      const version = page.getByRole("dialog", { exact: true, name: "Name this version" });
      const summary = version.getByLabel("What changed?");
      await expect(summary).toBeFocused();
      await summary.fill("Version draft");

      if (outcome === "Escape") {
        await page.keyboard.press("Escape");
        await expect(version).toHaveCount(0);
        await expect(nameVersion).toBeFocused();
      }
      if (outcome === "failure") {
        const failed = page.waitForEvent("requestfailed", (request) => request.url() === url);
        release.resolve();
        expect((await failed).failure()?.errorText).toBe("net::ERR_FAILED");
      } else {
        release.resolve();
        await page.evaluate(async (src) => {
          await import(src);
        }, url);
      }
      await nextFrames(page);
      if (outcome === "Escape") {
        await expect(nameVersion).toBeFocused();
      } else {
        await expect(summary).toBeFocused();
        await expect(summary).toHaveValue("Version draft");
      }
      await expect(
        page.getByRole("textbox", { includeHidden: true, name: "Document editor" }),
        "the document keeps its words, also while the open dialog hides the page"
      ).toContainText("Handoff @date");
      await expect(
        page.getByRole("dialog", { exact: true, includeHidden: true, name: "Pick a date" })
      ).toHaveCount(0);
    } finally {
      release.resolve();
    }
  });
}
