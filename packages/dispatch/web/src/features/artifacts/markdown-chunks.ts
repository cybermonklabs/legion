const CHUNK_BYTES = 24 * 1024;
const FENCE = /^(?: {0,3})(?:`{3,}|~{3,})/u;
const CONTINUES_A_BLOCK = /^(?:\s|>|\||[-*+] |\d+[.)] )/u;

/**
 * A chunk ends only where the next line starts a block that cannot continue the
 * one before it, so a list, a quote, a table or a fenced block stays in one
 * chunk and renders as its author wrote it. A paragraph longer than one chunk
 * is the single exception: its lines keep their order, and the cut reads as a
 * paragraph break.
 */
export function markdownChunks(text: string): string[] {
  const lines = text.split("\n");
  const chunks: string[] = [];
  let start = 0;
  let size = 0;
  let fenced = false;
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index] ?? "";
    size += line.length + 1;
    if (FENCE.test(line)) fenced = !fenced;
    if (fenced || size < CHUNK_BYTES) continue;
    const next = lines[index + 1];
    if (next === undefined || next.trim() === "" || CONTINUES_A_BLOCK.test(next)) continue;
    chunks.push(lines.slice(start, index + 1).join("\n"));
    start = index + 1;
    size = 0;
  }
  if (start < lines.length) chunks.push(lines.slice(start).join("\n"));
  return chunks.length === 0 ? [text] : chunks;
}

export function chunkLines(chunk: string): number {
  let lines = 1;
  for (const character of chunk) if (character === "\n") lines += 1;
  return lines;
}
