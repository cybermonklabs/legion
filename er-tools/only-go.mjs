import { readFileSync, writeFileSync } from "node:fs";
const [step, from, to] = process.argv.slice(2);
const examples = readFileSync(new URL("./only-go.txt", import.meta.url), "utf8")
  .split(/^ONLY GO TAKES /m)
  .slice(1)
  .map((part, at) => {
    const head = part.split("\n", 1)[0];
    const change = /^--- changed \[from (\d+) to (\d+) with ("(?:[^"\\]|\\.)*")/m.exec(part);
    const stored = part.slice(part.indexOf("--- stored\n") + 11).replace(/\n+$/, "\n");
    return { at, head, start: Number(change?.[1]), end: Number(change?.[2]), words: JSON.parse(change?.[3] ?? '"?"'), stored };
  })
  .filter(({ head }) => head.startsWith("edit "))
  .filter(({ at, stored }) => {
    const refused = /^ {0,3}<[a-z/!]/im.test(stored);
    if (refused && step === "documents") console.log(`left out: example ${at} holds block HTML, which Go refuses to read`);
    return !refused;
  });
const name = ({ at }) => `example ${at}`;
const guard = { deleteCount: 0 };
if (step === "documents") {
  const ops = [{ op: "insert", markdown: "w", after: "end" }];
  const rows = examples.map((example) => JSON.stringify({ name: name(example), markdown: example.stored, ops, guard }));
  writeFileSync(to, `${rows.join("\n")}\n`);
  console.log(`${rows.length} examples of edits`);
} else if (step === "edits") {
  const documents = new Map(readFileSync(from, "utf8").trim().split("\n").map((line) => JSON.parse(line)).map((row) => [row.name, row.document]));
  const textblocks = new Set(["paragraph", "heading", "code_block"]);
  const size = (node) => (node.type === "text" ? node.text.length : node.content || !/^(hardbreak|image|html|footnote_reference|hr)$/.test(node.type) ? 2 + sizes(node) : 1);
  const sizes = (node) => (node.content ?? []).reduce((sum, child) => sum + size(child), 0);
  const rows = [];
  const lost = [];
  for (const example of examples) {
    const found = [];
    const order = [];
    const walk = (node, start, inside) => {
      let pos = start;
      for (const child of node.content ?? []) {
        const open = pos + 1;
        if (textblocks.has(child.type)) {
          order.push(child);
          if (open === example.start && open + sizes(child) === example.end) found.push({ child, inside: [...inside, node.type] });
        } else if (child.type !== "text") walk(child, open, [...inside, node.type]);
        pos += size(child);
      }
    };
    const document = documents.get(name(example));
    walk(document, 0, []);
    if (found.length !== 1 || example.words !== "") {
      lost.push(`${name(example)} ${example.head} [${example.start}-${example.end}] ${JSON.stringify(example.words)}: ${found.length} paragraphs`);
      continue;
    }
    const [{ child, inside }] = found;
    const rendered = (child.content ?? []).map(({ text, type }) => text ?? (type === "hardbreak" ? "\n" : "")).join("");
    const lines = example.stored.split("\n").filter((line) => line.trim() !== "" && !/^\s*:::/.test(line));
    const source = lines.length === order.length ? lines[order.indexOf(child)].replace(/^(?:\s*(?:>|[-*+]|\d+[.)])\s+(?:\[[ x]\]\s)?)*\s*/, "") : undefined;
    for (const [written, find] of [["rendered", rendered], ["source", source]]) {
      if (find === undefined) continue;
      for (const ops of [[{ op: "replace", find, with: "" }], [{ op: "delete", find }]]) {
        rows.push(JSON.stringify({ name: `${name(example)} ${written} ${ops[0].op}`, document, ops, guard, shapes: [`${ops[0].op}: ${inside.at(-1)}: ${example.head.replace(/^edit blocks in an? /, "")}`] }));
      }
    }
  }
  writeFileSync(to, `${rows.join("\n")}\n`);
  console.log(`${rows.length} edits from ${examples.length - lost.length} examples; without a place: ${lost.length}`);
  for (const line of lost.slice(0, 12)) console.log(`  ${line}`);
} else {
  const taken = new Map();
  const refusals = new Map();
  const rows = readFileSync(from, "utf8").trim().split("\n").map((line) => JSON.parse(line));
  for (const row of rows) {
    const [, at, , op] = row.name.split(" ");
    const key = `${at} ${op}`;
    taken.set(key, taken.get(key) || row.answer.refusal === undefined);
    if (row.answer.refusal !== undefined) {
      const why = `${op}: ${JSON.parse(row.answer.refusal)[0]?.message?.replace(/"(?:[^"\\]|\\.)*"/g, '"…"').slice(0, 170)}`;
      refusals.set(why, (refusals.get(why) ?? 0) + 1);
    }
  }
  for (const op of ["replace", "delete"]) {
    const of = [...taken].filter(([key]) => key.endsWith(` ${op}`));
    console.log(`${op}: Go takes ${of.filter(([, ok]) => ok).length} of ${of.length} examples`);
  }
  for (const [why, count] of [...refusals].sort((a, b) => b[1] - a[1]).slice(0, 12)) console.log(`  ${count} refused, ${why}`);
}
