import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createIssueArtifact, createProject, getArtifactText } from "./api";
import {
  documentEditor,
  documentTransport,
  placeCaretAtEnd,
  type DocumentTransport,
} from "./editor";
import { keptEditEntry, keptEditsPanel } from "./kept-edits";
import { expect, type Locator, type Page } from "./test";

export const SIZE_WARNING =
  "Your last edit was not saved: with it, this document would be over its limit of 1 MB. It is kept in this browser. To add more, shorten the text or split the document.";

export const LAST_PARAGRAPH = "After insertion.";
export const SAVED_TEN = "0123456789";
export const PASTE = `Refused paste ${"p".repeat(4096)}`;

export function nearLimitMarkdown(): string {
  const paragraph = fixture("editor-frames-plain").markdown.split("\n\n")[0] ?? "";
  if (paragraph === "") throw new Error("the plain corpus fixture holds no first paragraph");
  const chunk = `${paragraph.repeat(Math.floor(8000 / paragraph.length))}\n\n`;
  const end = `\n\n${LAST_PARAGRAPH}\n`;
  const bytes = 1_047_000 - end.length;
  return `${chunk.repeat(Math.floor(bytes / chunk.length))}${paragraph.repeat(Math.ceil((bytes % chunk.length) / paragraph.length)).slice(0, bytes % chunk.length)}${end}`;
}

export async function seedSizeDocument(tab: "spec" | "verification") {
  await createProject({ key: "SIZE", name: "Document sizes" });
  const markdown = nearLimitMarkdown();
  const issue = await createIssue({
    force: true,
    project: "SIZE",
    spec: markdown,
    title: "A document near its size limit",
  });
  const id =
    tab === "spec"
      ? issue.primary_artifact_id
      : (
          await createIssueArtifact(issue.key, {
            content: markdown,
            name: "verification.md",
          })
        ).artifact.id;
  const stored = (await getArtifactText(id)).markdown;
  expect(Buffer.byteLength(stored), "the real stored document is near the limit").toBeGreaterThan(
    1_046_000
  );
  expect(Buffer.byteLength(stored)).toBeLessThan(1_048_576);
  return { id, key: issue.key, stored, tab };
}

export async function openSizeDocument(
  page: Page,
  document: { key: string; tab: "spec" | "verification" }
): Promise<DocumentTransport> {
  const transport = await documentTransport(page);
  await page.goto(`/issues/${document.key}/${document.tab}`);
  await expect(documentEditor(page)).toContainText(LAST_PARAGRAPH);
  await expect(page.getByRole("status", { name: "connected", exact: true })).toBeVisible();
  await placeCaretAtEnd(documentEditor(page));
  await documentEditor(page).getByText(LAST_PARAGRAPH, { exact: true }).scrollIntoViewIfNeeded();
  await expect(documentEditor(page).getByText(LAST_PARAGRAPH, { exact: true })).toBeInViewport();
  return transport;
}

export async function pasteText(page: Page, text: string): Promise<void> {
  await placeCaretAtEnd(documentEditor(page));
  await documentEditor(page).evaluate((editor, text) => {
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/plain", text);
    editor.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, clipboardData }));
  }, text);
}

export function sizeWarning(page: Page): Locator {
  return page.getByRole("status").filter({ hasText: SIZE_WARNING });
}

export async function expectRefusedOnce(
  transport: DocumentTransport,
  reason: "DOC_TOO_LARGE" | "DOC_UPDATE_REFUSED"
): Promise<void> {
  await expect
    .poll(() => transport.closes().filter((close) => close.code === 4413))
    .toEqual([{ by: "server", code: 4413, reason, socket: 0 }]);
}

export async function expectKeptPaste(page: Page, id: string, text: string): Promise<void> {
  await page.goto(`/unsent-edits/${id}`);
  await expect(keptEditEntry(keptEditsPanel(page), text)).toBeVisible();
}
