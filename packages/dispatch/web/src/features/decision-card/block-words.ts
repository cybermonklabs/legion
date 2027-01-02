import { headRefs } from "../refs/head-refs";

const BLOCK_CHARACTERS = 480;
const DIRECTIVE_OPENER = /^:{3,}[a-z_]/;
const DIRECTIVE_FENCE = /^:{3,}\s*$/;

export function blockWords(text: string): string {
  const head = headRefs(text, BLOCK_CHARACTERS, "");
  const lines = head.trimEnd().split("\n");
  if (!DIRECTIVE_OPENER.test(lines[0] ?? "")) return head;
  lines.shift();
  if (DIRECTIVE_FENCE.test(lines.at(-1) ?? "")) lines.pop();
  return lines.join("\n").trim();
}
