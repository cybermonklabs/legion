/** @stack real Settings saves reader-specific shortcuts and a connected document exercises them after reload. */
import { createIssue, createProject } from "./api";
import { recordClipboard } from "./clipboard";
import { documentEditor, installEditorHandles, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";

for (const second of [undefined, "Alt+F9"]) {
  const first = "Alt+F8";
  const saved = second === undefined ? first : `${first} then ${second}`;

  // SLOW(>=2s): creates two issues, saves a shortcut and reconnects the editor after reload.
  test(`k-link-keys: the persisted replacement ${saved} opens the editor caret link after reload and displaces Alt+Enter @firefox`, async ({
    page,
  }) => {
    await createProject({ key: "KEYS", name: "Editor shortcuts" });
    const target = await createIssue({
      project: "KEYS",
      title: "Destination",
      spec: "Destination text.",
    });
    const host = await createIssue({
      project: "KEYS",
      title: "Editable spec",
      spec: `A paragraph without a link.\n\nRead [the other issue](dispatch://${target.key}) for details.\n`,
    });
    await installEditorHandles(page);
    await page.goto("/settings#keyboard-shortcuts");
    const shortcuts = page.getByRole("region", { name: "Keyboard shortcuts" });
    const filter = shortcuts.getByRole("searchbox", { name: "Filter actions" });
    await filter.fill("Open the link at the caret");
    await shortcuts.getByRole("button", { exact: true, name: "Change Alt+Enter" }).click();
    await page.keyboard.press("Alt+Shift+Z");
    await expect(shortcuts.getByRole("alert")).toBeVisible();
    await page.keyboard.press(first);
    if (second !== undefined) await page.keyboard.press(second);
    await filter.focus();
    await expect(shortcuts.getByRole("button", { exact: true, name: `Change ${saved}` })).toBeVisible();

    await openSpec(page, host.key, "the other issue");
    await page.reload();
    const editor = documentEditor(page);
    await expect(editor).toContainText("the other issue");
    await expect(page.getByRole("status", { name: "connected" })).toHaveText("connected");
    const source = page.url();
    const destination = new URL(`/issues/${target.key}`, source).href;
    const html = page.locator("html");
    await page.evaluate(() => {
      document.documentElement.dataset.remapProof = "same document";
      window.addEventListener("keydown", (event) => {
        if ((event.code === "F8" || event.code === "F9") && event.altKey) {
          document.documentElement.setAttribute(`data-remap-${event.code.toLowerCase()}`, String(event.defaultPrevented));
          document.documentElement.setAttribute(`data-time-${event.code.toLowerCase()}`, String(event.timeStamp));
        }
      });
    });
    const linkAtCaret = () =>
      editor.evaluate((element) => window.__dispatchEditorHandles?.get(element)?.linkAtCaret());
    const placeOnLink = async () => {
      await placeCaret(page, "before", "Read");
      for (let offset = 0; offset < 8; offset += 1) await page.keyboard.press("ArrowRight");
      await expect.poll(linkAtCaret).toBe(`dispatch://${target.key}`);
    };

    await placeCaret(page, "before", "A paragraph");
    await expect.poll(linkAtCaret).toBeNull();
    await page.keyboard.press(first);
    await expect(html).toHaveAttribute("data-remap-f8", "false");
    if (second !== undefined) {
      await page.keyboard.press(second);
      await expect(html).toHaveAttribute("data-remap-f9", "false");
    }
    await expect(page).toHaveURL(source);

    await placeOnLink();
    if (second !== undefined) {
      await page.keyboard.press(first);
      await expect(html).toHaveAttribute("data-remap-f8", "true");
      await placeCaret(page, "before", "A paragraph");
      expect(await linkAtCaret()).toBeNull();
      await page.keyboard.press(second);
      await expect(html).toHaveAttribute("data-remap-f9", "false");
      const interval = await html.evaluate((element) =>
        Number(element.getAttribute("data-time-f9")) - Number(element.getAttribute("data-time-f8"))
      );
      expect(interval).toBeGreaterThanOrEqual(0);
      expect(interval).toBeLessThan(1000);
      await expect(page).toHaveURL(source);
      await placeOnLink();
    }
    await page.keyboard.press("Alt+Enter");
    await expect(page).toHaveURL(source);
    await expect(editor).toBeFocused();
    await page.keyboard.press(first);
    if (second !== undefined) await page.keyboard.press(second);
    await expect(page).toHaveURL(destination);
    await expect(html).toHaveAttribute("data-remap-proof", "same document");
    await expect(html).toHaveAttribute("data-remap-f8", "true");
    if (second !== undefined) await expect(html).toHaveAttribute("data-remap-f9", "true");
  });
}

// SLOW(>=2s): writes a versioned document and waits for the rendered reference title.
// @firefox: covers the copied address of a focused rendered title in both desktop engines.
test("k-link-keys: copying a same-site web title gives its canonical Dispatch reference @firefox", async ({ page }) => {
  const reads = await recordClipboard(page);
  await page.goto("/");
  await createProject({ key: "KEYS", name: "Editor shortcuts" });
  const target = await createIssue({ project: "KEYS", title: "A served reference target" });
  const destination = new URL(`/issues/${target.key}/conversation?proof=kept`, page.url());
  const host = await createIssue({
    project: "KEYS",
    title: "A document with a web address",
    spec: `Read ${destination.href} for the decision.`,
  });
  await page.goto(`/issues/${host.key}/artifacts/spec?v=1`);
  const scope = documentEditor(page);
  await expect(scope).toHaveAttribute("contenteditable", "false");
  const title = scope.getByRole("link", { name: /A served reference target/ });
  await title.focus();
  await expect(title).toBeFocused();
  const source = page.url();
  await page.keyboard.press("y");
  await expect.poll(reads, { message: "copy uses the referenced Dispatch identity" }).toEqual([`dispatch://${target.key}`]);
  await expect(title).toHaveAttribute("data-dispatch-ref", `dispatch://${target.key}`);
  await expect(page).toHaveURL(source);
  await expect(title).toHaveAttribute("href", destination.href);
});
