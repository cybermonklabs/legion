// The words a file's view shows, from INFRA-3895's spec. The views and the browser rows that check
// them both read them here, so a row fails on the view's words and not on a copy of them.

export function formatArtifactBytes(bytes: number | undefined): string {
  if (bytes === undefined) {
    return "Size unavailable";
  }
  if (bytes < 1024) {
    return `${bytes} B`;
  }
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(1)} KB`;
  }
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

const count = (value: number) => value.toLocaleString("en-US");

export const loading = (name: string) => `Loading ${name}…`;
export const otherType = (type: string) => `Dispatch does not show a file of type ${type}.`;
export const textTooLarge = (size: number, limit: number) =>
  `This file is ${formatArtifactBytes(size)}. Dispatch shows text files up to ${formatArtifactBytes(limit)}.`;
export const markdownAsText = (size: number, limit: number) =>
  `This Markdown file is ${formatArtifactBytes(size)}. Dispatch formats Markdown files up to ${formatArtifactBytes(limit)}, so it shows the text.`;
export const tableTooLarge = (size: number, limit: number) =>
  `This file is ${formatArtifactBytes(size)}. Dispatch draws tables from files up to ${formatArtifactBytes(limit)}.`;
export const tooManyRows = (rows: number) =>
  `This table has ${count(rows)} rows. Dispatch draws tables of up to 100,000 rows.`;
export const tooManyColumns = (columns: number) =>
  `This table has ${count(columns)} columns. Dispatch draws tables of up to 1,000 columns.`;
export const notUtf8 = "This file is not UTF-8 text.";
export const unreadableDelimited = (format: string, row: number) =>
  `Dispatch cannot read this file as ${format}: row ${count(row)} has a quote that does not close.`;
export const unreadablePdf = "Dispatch could not read this PDF.";
export const unplayable = "Dispatch could not play this file.";
export const readFailed = (status: number | string) =>
  `Dispatch could not read this file (${status}).`;
