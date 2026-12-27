const CHUNK_BYTES = 24 * 1024;
const FENCE = /^(?: {0,3})(?:`{3,}|~{3,})/u;
const CONTINUES_A_BLOCK = /^(?:\s|>|\||[-*+] |\d+[.)] )/u;
const DEFINITION = /^ {0,3}\[[^\]]+\]:/u;

/**
 * A chunk ends only where the next line starts a block that cannot continue the
 * one before it, so a list, a quote, a table or a fenced block stays in one
 * chunk and renders as its author wrote it. A paragraph is never cut, so the
 * drawn document holds the paragraph breaks of the file and no others. Every
 * chunk carries the file's link definitions, so a reference reaches its
 * definition wherever the file writes it, before or after the reference.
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
    if (fenced || size < CHUNK_BYTES || line.trim() !== "") continue;
    const next = lines[index + 1];
    if (next === undefined || next.trim() === "" || CONTINUES_A_BLOCK.test(next)) continue;
    chunks.push(lines.slice(start, index + 1).join("\n"));
    start = index + 1;
    size = 0;
  }
  if (start < lines.length) chunks.push(lines.slice(start).join("\n"));
  if (chunks.length <= 1) return [text];
  const definitions = lines.filter((line) => DEFINITION.test(line));
  if (definitions.length === 0) return chunks;
  const trailer = `\n\n${definitions.join("\n")}\n`;
  return chunks.map((chunk) => chunk + trailer);
}

export function chunkLines(chunk: string): number {
  let lines = 1;
  for (const character of chunk) if (character === "\n") lines += 1;
  return lines;
}
