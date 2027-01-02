// compare.ts <repository> <pairs.jsonl> <report> : counts on stdout, differences in <report>
import { appendFileSync, createReadStream, readFileSync, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
const [, , root, pairs, report] = process.argv;
const { createServerText } = await import(root + "/packages/proof-editor/src/server-text.ts");
const schema = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
const text = await createServerText(schema);
const MODES: Record<string, string> = { comment: "body", message: "body", version: "version", ask: "latest", answer: "answer" };
writeFileSync(report, "");
const specs: any = { ...text.editor.schema.nodes };
const marks: any = { ...text.editor.schema.marks };
const typed = new Set(schema.types.map((t: any) => t.name));
function filled(node: any): any {
  const attrsOf = (type: any, attrs: any) => {
    const all = { ...Object.fromEntries(Object.entries(type?.spec.attrs ?? {}).map(([k, a]: any) => [k, a.default])), ...attrs };
    return Object.fromEntries(Object.entries(all).filter(([k, v]) => !(k === "blockId" && !typed.has(type?.name)) && v !== null && v !== undefined && v !== "none").sort(([a], [b]) => (a < b ? -1 : 1)));
  };
  return {
    type: node.type, text: node.text, attrs: attrsOf(specs[node.type], node.attrs),
    marks: (node.marks ?? []).map((m: any) => ({ type: m.type, attrs: attrsOf(marks[m.type], m.attrs) })).sort((a: any, b: any) => (a.type < b.type ? -1 : 1)),
    content: (node.content ?? []).map(filled),
  };
}
const counts: Record<string, Record<string, number>> = {};
let line = 0, bytes = 0;
const began = performance.now();
for await (const raw of createInterface({ input: createReadStream(pairs) })) {
  line++;
  if (line < Number(process.env.FROM ?? 1)) continue;
  if (line > Number(process.env.TO ?? Infinity)) break;
  const { kind, markdown, tree } = JSON.parse(raw);
  const mode = process.env[`MODE_${kind.split(".")[0]}`] ?? MODES[kind.split(".")[0]];
  const count = (counts[kind] ??= { compared: 0, different: 0, exact: 0, threw: 0 });
  count.compared++; bytes += markdown.length;
  let got: string;
  try { [got] = text.displayTrees([{ markdown, mode }]); } catch (error: any) { count.threw++; appendFileSync(report, `THREW ${kind} line ${line}: ${error.message}\n`); continue; }
  const own = JSON.parse(got);
  if (Number(process.env.EVERY ?? 1) > 1 && line % Number(process.env.EVERY) !== 0) continue;
  if (Bun.deepEquals(own, tree)) { count.exact++; continue; }
  const [a, b] = [filled(own), filled(tree)];
  if (Bun.deepEquals(a, b)) continue;
  count.different++;
  const [x, y] = [JSON.stringify(a), JSON.stringify(b)];
  let at = 0; while (x[at] === y[at]) at++;
  appendFileSync(report, `DIFF ${kind} line ${line} of ${markdown.length}\n  ed ${x.slice(Math.max(0, at - 160), at + 260)}\n  go ${y.slice(Math.max(0, at - 160), at + 260)}\n`);
}
console.log(JSON.stringify(counts));
process.exit(0);
