export type DelimitedResult =
  | { ok: true; header: string[]; rows: string[][] }
  | { ok: false; row: number; reason: "unclosed-quote" | "invalid-quoting" | "invalid-line-ending" };

export function parseDelimited(text: string, separator: "," | "\t"): DelimitedResult {
  const lines: string[][] = [];
  let row: string[] = [];
  let pieces: string[] = [];
  let start = 0;
  let line = 1;
  let quoted = false;
  let closedQuote = false;
  let quoteLine = 0;

  function finishField(end: number): void {
    pieces.push(text.slice(start, end));
    row.push(pieces.join(""));
    pieces = [];
    closedQuote = false;
  }

  for (let index = 0; index < text.length; index += 1) {
    const character = text[index];
    if (quoted) {
      if (character === '"') {
        pieces.push(text.slice(start, index));
        if (text[index + 1] === '"') {
          pieces.push('"');
          index += 1;
        } else {
          quoted = false;
          closedQuote = true;
        }
        start = index + 1;
      } else if (character === "\n" || (character === "\r" && text[index + 1] !== "\n")) {
        line += 1;
      }
      continue;
    }
    if (character === separator) {
      finishField(index);
      start = index + 1;
      continue;
    }
    if (character === "\n" || character === "\r") {
      if (character === "\r" && text[index + 1] !== "\n") {
        return { ok: false, row: line, reason: "invalid-line-ending" };
      }
      const next = index + (character === "\r" ? 2 : 1);
      const emptyLine = row.length === 0 && start === index && !closedQuote;
      if (next < text.length || !emptyLine) {
        finishField(index);
        lines.push(row);
        row = [];
      }
      index = next - 1;
      start = next;
      line += 1;
      continue;
    }
    if (closedQuote || (character === '"' && index !== start)) {
      return { ok: false, row: line, reason: "invalid-quoting" };
    }
    if (character === '"') {
      quoted = true;
      quoteLine = line;
      start = index + 1;
    }
  }
  if (quoted) return { ok: false, row: quoteLine, reason: "unclosed-quote" };
  if (start < text.length || row.length > 0 || pieces.length > 0) {
    finishField(text.length);
    lines.push(row);
  }
  return { ok: true, header: lines[0] ?? [], rows: lines.slice(1) };
}

export function tableColumns(
  header: readonly string[],
  rows: readonly (readonly string[])[],
  pad = true
): { header: string[]; rows: string[][] } {
  let width = header.length;
  for (const row of rows) width = Math.max(width, row.length);
  const names = Array.from({ length: width }, (_, index) => header[index] || `Column ${index + 1}`);
  return {
    header: names,
    rows: rows.map((row) =>
      pad ? Array.from({ length: width }, (_, index) => row[index] ?? "") : Array.from(row)
    ),
  };
}
