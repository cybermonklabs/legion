import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createIssueArtifact, createProject, getArtifactText } from "./api";
import { admittedSocket, socketAnswers } from "./document-checks";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  paste,
  placeCaretAtEnd,
} from "./editor";
import { keptEditEntry, keptEditsPanel, pendingEditRows } from "./kept-edits";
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
  const remainder = bytes % chunk.length;
  const tail = paragraph.repeat(Math.ceil(remainder / paragraph.length)).slice(0, remainder);
  return `${chunk.repeat(Math.floor(bytes / chunk.length))}${tail}${end}`;
}

export async function seedTabDocument(
  tab: "spec" | "verification",
  markdown: string,
  title: string
) {
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({ force: true, project: "SIZE", spec: markdown, title });
  const id =
    tab === "spec"
      ? issue.primary_artifact_id
      : (
          await createIssueArtifact(issue.key, {
            content: markdown,
            name: "verification.md",
          })
        ).artifact.id;
  return { id, key: issue.key, stored: (await getArtifactText(id)).markdown, tab };
}

export async function seedSizeDocument(tab: "spec" | "verification") {
  const document = await seedTabDocument(
    tab,
    nearLimitMarkdown(),
    "A document near its size limit"
  );
  const size = Buffer.byteLength(document.stored);
  expect(size, "the real stored document is near the limit").toBeGreaterThan(1_046_000);
  expect(size).toBeLessThan(1_048_576);
  return document;
}

export async function openSizeDocument(
  page: Page,
  document: { key: string; tab: "spec" | "verification" }
): Promise<DocumentTransport> {
  await page.clock.install();
  const transport = await documentTransport(page);
  await page.goto(`/issues/${document.key}/${document.tab}`);
  await expect(documentEditor(page)).toContainText(LAST_PARAGRAPH);
  await admittedSocket(transport);
  await expect(documentEditor(page)).toBeEditable();
  await placeCaretAtEnd(documentEditor(page));
  await documentEditor(page).getByText(LAST_PARAGRAPH, { exact: true }).scrollIntoViewIfNeeded();
  await expect(documentEditor(page).getByText(LAST_PARAGRAPH, { exact: true })).toBeInViewport();
  return transport;
}

export async function settledSizeSocket(
  page: Page,
  transport: DocumentTransport,
  artifactId: string,
  after: number
): Promise<number> {
  const socket = await admittedSocket(transport, after);
  await expect
    .poll(() => {
      const answers = socketAnswers(transport, socket);
      return (
        transport
          .serverFrames()
          .some((frame) => frame.socket === socket && frame.auth?.scope === "read-write") &&
        answers.some(({ frame, status }) => frame.sync === "step2" && status === 1) &&
        answers.every(({ status }) => status === 1)
      );
    })
    .toBe(true);
  await expect
    .poll(async () => (await pendingEditRows(page, artifactId)).filter((row) => !row.parked).length)
    .toBe(0);
  return socket;
}

export async function pasteText(page: Page, text: string): Promise<void> {
  await placeCaretAtEnd(documentEditor(page));
  await paste(page, { html: "", text });
}

export function sizeWarning(page: Page): Locator {
  return page.getByRole("status").filter({
    hasText:
      "Your last edit was not saved: with it, this document would be over its limit of 1 MB.",
  });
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
