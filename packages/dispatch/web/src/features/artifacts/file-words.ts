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

/** A size and its limit as a line prints them: in byte counts where the short forms are alike, so
 *  a file one byte over its limit never reads as the size of its limit. */
function sizes(size: number, limit: number): readonly [string, string] {
  const [shown, bound] = [formatArtifactBytes(size), formatArtifactBytes(limit)];
  return shown === bound ? [`${count(size)} bytes`, `${count(limit)} bytes`] : [shown, bound];
}

export const loading = (name: string) => `Loading ${name}…`;
export const otherType = (type: string) => `Dispatch does not show a file of type ${type}.`;
export function textTooLarge(size: number, limit: number): string {
  const [shown, bound] = sizes(size, limit);
  return `This file is ${shown}. Dispatch shows text files up to ${bound}.`;
}
export function markdownAsText(size: number, limit: number): string {
  const [shown, bound] = sizes(size, limit);
  return `This Markdown file is ${shown}. Dispatch formats Markdown files up to ${bound}, so it shows the text.`;
}
export function tableTooLarge(size: number, limit: number): string {
  const [shown, bound] = sizes(size, limit);
  return `This file is ${shown}. Dispatch draws tables from files up to ${bound}.`;
}
export function pictureTooLarge(size: number, limit: number): string {
  const [shown, bound] = sizes(size, limit);
  return `This picture is ${shown}. Dispatch draws SVG and BMP pictures up to ${bound}.`;
}
export const tooManyRows = (rows: number) =>
  `This table has ${count(rows)} rows. Dispatch draws tables of up to 100,000 rows.`;
export const tooManyColumns = (columns: number) =>
  `This table has ${count(columns)} columns. Dispatch draws tables of up to 1,000 columns.`;
export const notUtf8 = "This file is not UTF-8 text.";
export const unreadableDelimited = (format: string, row: number) =>
  `Dispatch cannot read this file as ${format}: row ${count(row)} has a quote that does not close.`;
export const unreadablePicture = "Dispatch could not draw this picture.";
export const unreadablePdf = "Dispatch could not read this PDF.";
export const unplayable = "Dispatch could not play this file.";
export const readFailed = (status: number | string) =>
  `Dispatch could not read this file (${status}).`;
