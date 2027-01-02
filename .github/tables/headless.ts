import { createHash } from "node:crypto";
import { createHeadlessProof } from "../../packages/proof-editor/src/lib-headless.ts";
const n = Number(process.argv[2]);
let seed = 7; const rnd = () => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed / 0x7fffffff; };
const pick = <T,>(x: T[]) => x[Math.floor(rnd() * x.length)]!;
const cells = ["a", "", " ", "b c", "`x\\|y`", "\\|", "**m**", "[l](u)", "![i](u)", "<br>", "é", "😀", "*", "https://e.org", "1. a", "> q", "$x$", "[^1]"];
const table = (rows: number) => { const c = 1 + Math.floor(rnd() * 6); const row = () => `| ${Array.from({ length: Math.max(1, c + pick([0, 0, 0, 0, 1, -1])) }, () => pick(cells)).join(" | ")} |`; return [row(), `| ${Array.from({ length: c }, () => pick(["-", ":-", "-:", ":-:"])).join(" | ")} |`, ...Array.from({ length: rows }, row)]; };
let count = 0;
const editor = await createHeadlessProof({ blockId: () => `b-${++count}` });
const h = createHash("sha256"); let tables = 0, rows = 0, threw = 0, bytes = 0;
for (let i = 0; i < n; i++) {
  const parts: string[] = [];
  for (let k = 1 + Math.floor(rnd() * 8); k > 0; k--) parts.push(rnd() < 0.75 ? (() => { const r = Math.floor(rnd() * (rnd() < 0.02 ? 300 : 12)); tables++; rows += r; const t = table(r); return (rnd() < 0.1 ? t.map((l) => `> ${l}`) : rnd() < 0.1 ? t.map((l, x) => `${x ? "  " : "- "}${l}`) : t).join("\n"); })() : pick(["p", "# h", "- i", "```\n| a |\n```", "[^1]: note"]));
  const text = `${parts.join(pick(["\n\n", "\n\n", "\n"]))}\n`; bytes += text.length;
  try { const doc = editor.parseMarkdown(text); h.update(JSON.stringify(doc.toJSON())); h.update(editor.serializeMarkdown(doc)); } catch (e) { threw++; h.update(String(e)); }
}
console.log(`HEADLESS ${n} texts, ${tables} tables, ${rows} rows, ${bytes} characters, ${threw} refused, ids ${count}: ${h.digest("hex")}`);
for (const r of [250, 500, 1000, 2000, 4000]) {
  const text = `| a | b | c | d |\n| - | - | - | - |\n${"| one | two | three | four |\n".repeat(r)}`;
  let best = Infinity; for (let i = 0; i < 4; i++) { const s = performance.now(); editor.parseMarkdown(text); best = Math.min(best, performance.now() - s); }
  console.log(`TIME ${r} rows, ${text.length} characters: ${best.toFixed(0)} ms`);
}
process.exit(0);
