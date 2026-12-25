import { connectedDot, documentEditor } from "../editor";
import { askCard, inboxRow } from "../inbox-pane";
import { commentField, openFresh } from "../ref-picker";
import { RENDERED_BODY } from "../reference-surfaces";
import { navigateInApp } from "../sends";
import { settledValue } from "../settled";
import { expect, type Locator, type Page } from "../test";
import { type EditorState, keepEditor, settledEditor, VERSION_EDITOR } from "./surfaces";

export type RenderMode = "completed" | "pending-source" | "failed-source";

export function renderMode(root: Locator): Promise<RenderMode> {
  return root.evaluate((element) =>
    element.hasAttribute("data-markdown-pending")
      ? "pending-source"
      : element.hasAttribute("data-markdown-fallback")
        ? "failed-source"
        : "completed"
  );
}

export async function expectCompleted(root: Locator, what: string): Promise<void> {
  await expect(root, `${what} is drawn`).not.toHaveText("");
  await expect(root, `${what} owes no parse`).not.toHaveAttribute("data-markdown-pending");
  await expect(root, `${what} did not fall back to its source`).not.toHaveAttribute(
    "data-markdown-fallback"
  );
  expect(await settledValue(`${what}'s render mode`, () => renderMode(root))).toBe("completed");
}

async function openDrawingRoute(page: Page, issueKey: string, view: string): Promise<void> {
  const issuePath = `/issues/${issueKey}/`;
  const path = `${issuePath}${view}`;
  const previous = new URL(page.url());
  // The same issue can keep its live editor mounted underneath its version view.
  if (previous.href === "about:blank" || previous.pathname.startsWith(issuePath)) {
    await page.goto(path);
    return;
  }
  // A request for the new route can leave the old editor visible.
  const leaving = "data-task-drawing-leaving";
  await documentEditor(page)
    .or(connectedDot(page))
    .or(page.locator(VERSION_EDITOR))
    .evaluateAll((elements, attribute) => {
      for (const element of elements) element.setAttribute(attribute, "");
    }, leaving);
  await navigateInApp(page, path);
  await expect(page).toHaveURL(path);
  await expect(page.locator(`[${leaving}]`)).toHaveCount(0);
}

export async function openLiveDocument(
  page: Page,
  issueKey: string
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await openDrawingRoute(page, issueKey, "spec");
  const root = documentEditor(page);
  await expect(root).toBeVisible();
  await expect(connectedDot(page)).toHaveText("connected");
  await keepEditor(page, "document");
  return { root, state: await settledEditor(page, "document") };
}

export async function openReadOnlyDocument(
  page: Page,
  issueKey: string
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await openDrawingRoute(page, issueKey, "spec");
  const root = documentEditor(page);
  await expect(page.locator('.dispatch-doc[data-read-only="true"]').first()).toBeVisible();
  await expect(root).toHaveAttribute("contenteditable", "false");
  await keepEditor(page, "document");
  return { root, state: await settledEditor(page, "document") };
}

export async function openVersion(
  page: Page,
  issueKey: string,
  version: number
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await openDrawingRoute(page, issueKey, `artifacts/spec?v=${version}`);
  const root = page.locator(VERSION_EDITOR);
  await expect(root).toBeVisible();
  await expect(root).toHaveAttribute("contenteditable", "false");
  await expect(page.getByTestId("version-view").getByRole("alert")).toHaveCount(0);
  await keepEditor(page, "version");
  return { root, state: await settledEditor(page, "version") };
}

export async function askCardQuestion(page: Page, askId: string): Promise<Locator> {
  const card = await askCard(page, askId);
  const body = card.locator(RENDERED_BODY).first();
  await expectCompleted(body, `the card question of ${askId}`);
  return body;
}

export async function inboxQuestion(
  page: Page,
  askId: string
): Promise<{ readonly row: Locator; readonly preview: Locator }> {
  const row = inboxRow(page, askId);
  const preview = row.locator("[data-markdown-preview]");
  await expect(preview).toHaveCount(1);
  await expectCompleted(preview, `the short row of ${askId}`);
  return { preview, row };
}

export async function inboxProjection(
  row: Locator,
  preview: Locator
): Promise<{ readonly title: string | null; readonly control: string | null }> {
  const box = row.getByRole("checkbox", { name: /^Select / });
  await expect(box).toHaveCount(1);
  return settledValue("the short row's title and control name", async () => ({
    control: await box.getAttribute("aria-label"),
    title: await preview.getAttribute("title"),
  }));
}

export async function hoverPreview(page: Page, targetKey: string): Promise<Locator> {
  await page.mouse.move(0, 0);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  const link = page
    .getByRole("list", { name: "Conversation turns" })
    .locator(`a[href="/issues/${targetKey}"]`)
    .first();
  await expect(link).toBeVisible();
  await link.hover();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  await expect(card).toContainText(targetKey);
  const preview = card.locator("[data-markdown-preview]");
  await expect(preview).toHaveCount(1);
  await expectCompleted(preview, `the hover card of ${targetKey}`);
  return preview;
}

export async function openSearch(page: Page, query: string): Promise<Locator> {
  await page.goto("/settings");
  await page.getByRole("button", { name: /^search/i }).click();
  const dialog = page.getByRole("dialog", { name: "Search" });
  await page.getByRole("combobox", { name: "Search" }).fill(query);
  return dialog;
}

export async function searchOption(
  dialog: Locator,
  kind: string,
  id: string
): Promise<{ readonly option: Locator; readonly preview: Locator }> {
  const option = dialog.locator(`[role="option"][id="search-option-${kind}-${id}"]`);
  await expect(option).toHaveCount(1);
  const preview = option.locator("[data-markdown-preview]").first();
  await expectCompleted(preview, `the ${kind} hit ${id}`);
  return { option, preview };
}

export async function openPickerAskRow(
  page: Page,
  issueKey: string,
  query: string,
  words: string
): Promise<{ readonly row: Locator; readonly label: Locator }> {
  await page.goto(`/issues/${issueKey}/conversation`);
  const list = await openFresh(commentField(page), `[[${query}`);
  const row = list.locator('[role="option"][data-ref-kind="ask"]').filter({ hasText: words });
  await expect(row).toHaveCount(1);
  const label = row.locator("span.truncate.font-medium").first();
  await expect(label).not.toHaveText("");
  return { label, row };
}
