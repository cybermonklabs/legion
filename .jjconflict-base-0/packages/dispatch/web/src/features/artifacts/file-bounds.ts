// The limits of the file views. Each one's reason is in INFRA-3895's spec, Design, "Text, Markdown,
// tables and PDF".

/** The largest text, CSV, TSV, JSON, SVG or BMP file a view reads and draws. */
export const TEXT_FILE_BYTES = 5 * 1024 * 1024;
/** The largest Markdown file drawn formatted, a Dispatch Markdown document's own limit. */
export const MARKDOWN_FORMATTED_BYTES = 1024 * 1024;
/** The most rows a table view draws. */
export const TABLE_ROWS = 100_000;
/** The most columns a table view draws. */
export const TABLE_COLUMNS = 1_000;
