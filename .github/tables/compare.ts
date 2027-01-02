import { createHash } from "node:crypto";
const load = async (v: string) => {
  const at = `${import.meta.dir}/${v}`;
  const [{ parse }, { postprocess }, { preprocess }, { gfmTable }, { gfmTableToMarkdown, gfmTableFromMarkdown }, { fromMarkdown }] = await Promise.all(
    ["micromark/lib/parse.js", "micromark/lib/postprocess.js", "micromark/lib/preprocess.js", "micromark-extension-gfm-table", "mdast-util-gfm-table", "mdast-util-from-markdown"].map((n) => import(n.includes("/lib/") ? `${at}/node_modules/${n}` : Bun.resolveSync(n, at)))
  );
  void gfmTableToMarkdown;
  return {
    events: (text: string) => JSON.stringify(postprocess(parse({ extensions: [gfmTable()] }).document().write(preprocess()(text, undefined, true))).map(([k, t]: any) => [k, t.type, t.start.offset, t.end.offset, t.start.line, t.start.column, t.end.line, t.end.column, t._align])),
    tree: (text: string) => JSON.stringify(fromMarkdown(text, { extensions: [gfmTable()], mdastExtensions: [gfmTableFromMarkdown()] })),
  };
};
const [a, b] = [await load("old"), await load("new")];
let seed = Number(process.argv[2] ?? 1); const n = Number(process.argv[3] ?? 2000);
const rnd = () => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed / 0x7fffffff; };
const pick = <T,>(x: T[]) => x[Math.floor(rnd() * x.length)]!;
const cells = ["a", "", " ", "b c", "`x|y`", "\\|", "**m**", "[l](u)", "![i](u)", "<br>", "a\\\\", "\t", "é", "😀", "`", "*", "https://e.org", "x  ", "---", ":-:", "1. a", "> q"];
const row = (c: number) => { const k = Math.max(1, c + pick([0, 0, 0, 0, 1, -1])); return pick(["| ", "|", ""]) + Array.from({ length: k }, () => pick(cells)).join(pick([" | ", "|", " |"])) + pick([" |", "|", ""]); };
const rule = (c: number) => pick(["|", "| "]) + Array.from({ length: Math.max(1, c + pick([0, 0, 0, 0, 0, 0, 1])) }, () => pick(["-", "---", ":-", "-:", ":-:", " --- "])).join("|") + "|";
const table = (rows: number) => { const c = 1 + Math.floor(rnd() * 6); return [row(c), rule(c), ...Array.from({ length: rows }, () => row(c))]; };
const other = () => pick([["p"], ["# h"], [""], ["- i", "  | n | m |", "  | - | - |", "  | 1 | 2 |"], ["> | q | r |", "> | - | - |", "> | 1 | 2 |"], ["```", "| a |", "```"], ["| a |"], ["| - |"], ["a | b", "- | -"]]);
let differ = 0, tables = 0, rows = 0, bytes = 0; const h = createHash("sha256");
for (let i = 0; i < n; i++) {
  const lines: string[] = [];
  for (let k = 1 + Math.floor(rnd() * 12); k > 0; k--) {
    if (rnd() < 0.7) { const r = Math.floor(rnd() * (rnd() < 0.02 ? 400 : 12)); lines.push(...table(r)); tables++; rows += r; } else lines.push(...other());
    if (rnd() < 0.7) lines.push("");
  }
  const text = lines.join(pick(["\n", "\n", "\n", "\r\n"])); bytes += text.length;
  const [x, y] = [a.events(text), b.events(text)];
  h.update(x);
  if (x !== y || a.tree(text) !== b.tree(text)) { differ++; if (differ < 4) console.log("DIFFERS", JSON.stringify(text.slice(0, 300))); }
}
console.log(`seed ${process.argv[2]}: ${n} texts, ${tables} tables written, ${rows} rows, ${bytes} characters, ${differ} differ`);
