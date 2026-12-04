/**
 * What the specs of a file's delete share (`e2e/file-delete.e2e.ts` and
 * `e2e/file-delete-list-read.e2e.ts`): the bytes of a file the server stores as a file, their
 * upload as an issue file, the file page's header, and the confirmation its Delete opens.
 */
import { expect, type Locator, type Page } from "@playwright/test";

import { uploadIssueFile } from "./api";

/** The bytes of a file the server stores as a file and not a picture: `%PDF-` is no picture's
 *  signature (`download-names.e2e.ts`). Each version holds words of its own, so a read of
 *  version 2 after version 1's delete tells the two apart. */
export function pdf(text: string): Uint8Array<ArrayBuffer> {
  return new Uint8Array(Buffer.from(`%PDF-1.4\n% ${text}\n`));
}

/** Uploads `bytes` as the issue file `name`, as alice, through the multipart form the file picker
 *  posts: a new file, or the next version of the file the name finds. */
export function uploadPdf(issue: string, name: string, text: string) {
  return uploadIssueFile(issue, { bytes: pdf(text), contentType: "application/pdf", name });
}

/** The file page's header, where Delete and Delete version are. */
export function header(page: Page): Locator {
  return page.getByTestId("artifact-header");
}

/** Presses `button` of the file page's header and answers the confirmation it opens, named
 *  `title`, once its linked items are read: the count line or "Nothing links to this file.". */
export async function openConfirmation(
  page: Page,
  button: string,
  title: string
): Promise<Locator> {
  await header(page).getByRole("button", { exact: true, name: button }).click();
  const dialog = page.getByRole("dialog", { name: title });
  await expect(dialog).toBeVisible();
  await expect(
    dialog.getByText(/items? links? to this file:$|^Nothing links to this file\.$/u)
  ).toBeVisible();
  return dialog;
}
