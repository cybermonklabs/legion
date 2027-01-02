import { createHash } from "node:crypto";
import { pathToFileURL } from "node:url";
import { signs, texts } from "./text.mjs";
const root = process.argv[2]; const mode = process.argv[3];
const { readdirSync, realpathSync } = await import("node:fs");
const load = (path) => import(pathToFileURL(path));
const user = { micromark: "mdast-util-from-markdown", "micromark-extension-gfm": "remark-gfm" };
const nm = (name) => {
  const held = readdirSync(`${root}/node_modules/.bun`).filter((dir) => dir.startsWith(`${user[name]}@`));
  if (held.length !== 1) throw new Error(`${user[name]}: ${held.join(", ")}`);
  const path = realpathSync(`${root}/node_modules/.bun/${held[0]}/node_modules/${name}`);
  console.log(`uses ${path.slice(root.length)}`);
  return path;
};
const core = nm("micromark"), ofGfm = nm("micromark-extension-gfm");
const { parse } = await load(`${core}/lib/parse.js`), { postprocess } = await load(`${core}/lib/postprocess.js`), { preprocess } = await load(`${core}/lib/preprocess.js`), { gfm } = await load(`${ofGfm}/index.js`);
const events = (t) => postprocess(parse({ extensions: [gfm()] }).document().write(preprocess()(t, undefined, true)));
if (mode === "hash") {
  const h = createHash("sha256"); let n = 0, chars = 0, count = 0;
  for (const seed of [1, 2, 3, 4]) texts(seed, 5000, (t) => { n++; chars += t.length; const e = events(t); count += e.length; h.update(JSON.stringify(e.map(([k, x]) => [k, x.type, x.start, x.end]))); });
  for (const seed of [21, 22, 23]) signs(seed, 30000, (t) => { n++; chars += t.length; const e = events(t); count += e.length; h.update(JSON.stringify(e.map(([k, x]) => [k, x.type, x.start, x.end]))); });
  console.log(`EVENTS ${n} texts, ${chars} characters, ${count} events: ${h.digest("hex")}`);
} else for (const [name, unit] of [["lines", "some words of a line\n"], ["lines with a blank at the end", "some words of a line \n"], ["links", "[some](/words) of text "], ["breaks", "some words\\\n"], ["escapes", "some\\*words "], ["code spans", "`some` words "], ["marks", "**some** words "], ["lines of one quote", "> some words of a quote\n"], ["quotes", "> some words of a quote\n\n"], ["nested items", "- some words\n  - more words\n"], ["paragraphs", "some **bold** words of a paragraph\n\n"], ["rows of one table", "| a | b |\n"], ["slanted words", "some *slanted* words "], ["struck words", "some ~~struck~~ words "], ["stars that close nothing", "a* "], ["tildes that close nothing", "a~~ "], ["open stars", "*a "], ["their signs", "[a] b[0] a_b _a 2*3 * a **a b** `a_b` some words of a text "]]) {
  const took = [1000, 5000, 20000].map((n) => { const t = unit.repeat(n); let b = 1e9; for (let i = 0; i < (n > 5000 ? 1 : 4); i++) { const s = performance.now(); events(t); b = Math.min(b, performance.now() - s); } return b.toFixed(0); });
  console.log(`TIME ${name}: 1,000 / 5,000 / 20,000 take ${took.join(" / ")} ms`);
}
