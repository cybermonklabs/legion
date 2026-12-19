/** The production mounts the task-comment drawing rows open, each opened as a reader reaches it
 *  and read at the element that mount draws into: one place for each, so the one-process rows
 *  and the pinned-build rows open the same thing the same way on either build. Every selector here
 *  is one the suite's own rows already use for that mount at the pinned baseline. */

import { connectedDot, documentEditor } from "../editor";
import { askCard, inboxRow } from "../inbox-pane";
import { commentField, openFresh } from "../ref-picker";
import { RENDERED_BODY } from "../reference-surfaces";
import { settledValue } from "../settled";
import { expect, type Locator, type Page } from "../test";
import { type EditorState, keepEditor, settledEditor, VERSION_EDITOR } from "./surfaces";

/** How a rendered body or preview finished: drawn from its parse or tree, still holding its own
 *  source while a parse is owed (`data-markdown-pending`), or holding its literal source because
 *  its drawing failed (`data-markdown-fallback`). */
export type RenderMode = "completed" | "pending-source" | "failed-source";

/** The render mode `root` is in now, read off the marks `useRenderedMarkdown`'s surfaces carry. */
export function renderMode(root: Locator): Promise<RenderMode> {
  return root.evaluate((element) =>
    element.hasAttribute("data-markdown-pending")
      ? "pending-source"
      : element.hasAttribute("data-markdown-fallback")
        ? "failed-source"
        : "completed"
  );
}

/** Waits until `root` has finished drawing from its tree or its parse: neither mark of a source
 *  fallback, and words drawn. A completed row that fell back to its literal source fails here,
 *  whatever its text. */
export async function expectCompleted(root: Locator, what: string): Promise<void> {
  await expect(root, `${what} is drawn`).not.toHaveText("");
  await expect(root, `${what} owes no parse`).not.toHaveAttribute("data-markdown-pending");
  await expect(root, `${what} did not fall back to its source`).not.toHaveAttribute(
    "data-markdown-fallback"
  );
  expect(await settledValue(`${what}'s render mode`, () => renderMode(root))).toBe("completed");
}

/** The live document of `issueKey`, connected, with its editor's state. */
export async function openLiveDocument(
  page: Page,
  issueKey: string
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await page.goto(`/issues/${issueKey}/spec`);
  const root = documentEditor(page);
  await expect(root).toBeVisible();
  await expect(connectedDot(page)).toHaveText("connected");
  await keepEditor(page, "document");
  return { root, state: await settledEditor(page, "document") };
}

/** The current document of a closed issue, which its page draws in an editor that takes no edit
 *  (`editorAccess`, `LiveDocumentBody.tsx`), with its editor's state. */
export async function openReadOnlyDocument(
  page: Page,
  issueKey: string
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await page.goto(`/issues/${issueKey}/spec`);
  const root = documentEditor(page);
  await expect(page.locator('.dispatch-doc[data-read-only="true"]').first()).toBeVisible();
  await expect(root).toHaveAttribute("contenteditable", "false");
  await keepEditor(page, "document");
  return { root, state: await settledEditor(page, "document") };
}

/** Version `version` of the issue's spec in its read-only version view (`VersionView`), with that
 *  editor's state. */
export async function openVersion(
  page: Page,
  issueKey: string,
  version: number
): Promise<{ readonly root: Locator; readonly state: EditorState }> {
  await page.goto(`/issues/${issueKey}/artifacts/spec?v=${version}`);
  const root = page.locator(VERSION_EDITOR);
  await expect(root).toBeVisible();
  await expect(root).toHaveAttribute("contenteditable", "false");
  await expect(page.getByTestId("version-view").getByRole("alert")).toHaveCount(0);
  await keepEditor(page, "version");
  return { root, state: await settledEditor(page, "version") };
}

/** The question body of the ask's card in the Inbox's reading column the page shows, picked from
 *  its row: `AskBody`'s `ask-card-question`, a block `MarkdownBody` (`reading-inbox-asks.e2e.ts`). */
export async function askCardQuestion(page: Page, askId: string): Promise<Locator> {
  const card = await askCard(page, askId);
  const body = card.locator(RENDERED_BODY).first();
  await expectCompleted(body, `the card question of ${askId}`);
  return body;
}

/** The ask's short row in the Inbox list the page shows, and the `MarkdownPreview` its question
 *  draws in, once that preview has finished drawing from its tree. */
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

/** What the Inbox's short row names its question by beside its words: the preview's `title`, the
 *  whole projected question a pointer reader hovers for, and the name of the row's mark
 *  checkbox (`useControlName`). */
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

/** The hover card of the reference to `targetKey` in the Conversation the page shows, and the
 *  `MarkdownPreview` it draws the target's spec in (`RefPreview`'s `reference-hover-card`). The
 *  card of the reference hovered before is closed first, as a reader moves off it. */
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

/** The search palette, opened from the rail of the settings page with `query` in its box. The
 *  settings page draws no ask, comment or document text, so each tree the probed functions are
 *  handed after it is one the palette drew: the Inbox, where `openSearchFromRail` opens it, draws
 *  each open ask's question from its own Markdown. */
export async function openSearch(page: Page, query: string): Promise<Locator> {
  await page.goto("/settings");
  await page.getByRole("button", { name: /^search/i }).click();
  const dialog = page.getByRole("dialog", { name: "Search" });
  await page.getByRole("combobox", { name: "Search" }).fill(query);
  return dialog;
}

/** The palette's option for the hit of `kind` and `id` (`optionId`), and the `MarkdownPreview`
 *  its snippet draws in: the option's first, since an ask hit's answer draws a second. */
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

/** The reference picker's rows for asks in the Comment box of the issue's Conversation, opened
 *  with `[[` and `query`, and the label of the row of the ask whose words hold `words`
 *  (`RefRowLabel`, drawn through `PlainText`). */
export async function openPickerAskRow(
  page: Page,
  issueKey: string,
  query: string,
  words: string
): Promise<{ readonly row: Locator; readonly label: Locator }> {
  await page.goto(`/issues/${issueKey}/conversation`);
  // The Comment box keeps an unsent draft across loads, so the door is opened in an emptied box.
  const list = await openFresh(commentField(page), `[[${query}`);
  const row = list.locator('[role="option"][data-ref-kind="ask"]').filter({ hasText: words });
  await expect(row).toHaveCount(1);
  const label = row.locator("span.truncate.font-medium").first();
  await expect(label).not.toHaveText("");
  return { label, row };
}
