import { readFileSync } from "node:fs";
import { Session } from "node:inspector/promises";
import { runInThisContext } from "node:vm";
const [, , bundle, schema, mode] = process.argv;
globalThis.engineClock = () => performance.now();
runInThisContext(readFileSync(bundle, "utf8"), { filename: "engine.js" });
const engine = globalThis.dispatchEngine;
engine.install(readFileSync(schema, "utf8"));
await new Promise((done) => setTimeout(done, 0));
if (!engine.ready()) throw new Error("not ready");
const vocabulary = "amber river stones carry quiet lanterns through the early market while a patient gardener counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain can find a dry bench a warm cup and an honest answer about the long road north where orchards lean over low walls".split(" ");
let state = 7;
const below = (n) => { state = (state * 48271) % 2147483647; return state % n; };
const word = () => vocabulary[below(vocabulary.length)];
const words = (n) => Array.from({ length: n }, word).join(" ");
const address = () => `dispatch://ITEM-${below(9000)}/comment/${String(below(1e9)).padStart(8, "0").slice(0, 8)}-0000-4000-8000-${String(below(1e9)).padStart(12, "0")}`;
const marks = {
  "code spans": () => `\`${word()}_${word()}\``,
  links: () => `[${words(3)}](${address()})`,
  addresses: () => `(${address()})`,
  bold: () => `**${words(5)}**`,
};
const signs = { "[word]": () => `[${word()}]`, "word[0]": () => `${word()}[0]`, "a_b": () => `${word()}_${word()}`, "_a": () => `_${word()}`, "2*3": () => "2*3", "* a": () => `* ${word()}`, "**a b**": () => `**${words(2)}**`, "`a_b`": () => `\`${word()}_${word()}\`` };
const markup = () => { const at = below(23); return at < 13 ? marks["code spans"]() : at < 15 ? marks.links() : at < 17 ? marks.addresses() : marks.bold(); };
const stretch = (size, mark) => { const out = []; let length = 0, next = below(310); while (length < size) { let one; if (mark && length >= next) { one = mark(); next = length + below(310); } else one = word(); out.push(one); length += one.length + 1; } return out; };
const signed = (list, sign) => { for (let at = 5; at < list.length; at += 20) list[at] = sign(); return list; };
const anySign = () => { const all = Object.values(signs); return all[below(all.length)](); };
const kinds = {
  "plain words": (n) => stretch(n),
  "their marks": (n) => stretch(n, markup),
  "their marks and signs": (n) => signed(stretch(n, markup), anySign),
  ...Object.fromEntries(Object.entries(marks).map(([name, mark]) => [`only ${name}`, (n) => stretch(n, mark)])),
  ...Object.fromEntries(Object.entries(signs).map(([name, sign]) => [`only ${name}`, (n) => signed(stretch(n), sign)])),
};
const ids = Array.from({ length: 50 }, (_, at) => `b-${at}`);
const call = (request) => { const text = JSON.stringify(request); const began = performance.now(); const answer = engine.call(text); const took = performance.now() - began; const read = JSON.parse(answer); if (read.error) throw new Error(read.error.message.slice(0, 120)); return [took, read]; };
const text = (kind, size) => { state = 7; return `${kinds[kind](size).join(" ")}.\n`; };
for (let at = 0; at < 60; at++) call({ op: "write", doc: call({ op: "read", markdown: text("their marks and signs", 3000), ids })[1].doc });
if (mode === "times") {
  for (const kind of Object.keys(kinds)) {
    const rows = [];
    for (const size of [64, 192, 260, 640, 695]) {
      const markdown = text(kind, size << 10);
      const [read, { doc }] = call({ op: "read", markdown, ids });
      const [write] = call({ op: "write", doc });
      rows.push(`${size} KB ${read.toFixed(0)} + ${write.toFixed(0)}`);
      if (read + write > 15000) break;
    }
    console.log(`TIME ${kind.padEnd(24)} read + write in ms: ${rows.join(" | ")}`);
  }
} else {
  for (const kind of ["their marks", "their marks and signs", "only [word]", "only _a", "only bold", "only links"]) {
    const markdown = text(kind, 256 << 10);
    const session = new Session(); session.connect();
    await session.post("Profiler.enable"); await session.post("Profiler.setSamplingInterval", { interval: 500 }); await session.post("Profiler.start");
    const { doc } = call({ op: "read", markdown, ids })[1]; call({ op: "write", doc });
    const { profile } = await session.post("Profiler.stop"); session.disconnect();
    const byId = new Map(profile.nodes.map((node) => [node.id, node])), parent = new Map();
    for (const node of profile.nodes) for (const child of node.children ?? []) parent.set(child, node);
    const self = new Map();
    for (const [at, id] of profile.samples.entries()) {
      const node = byId.get(id), name = (one) => `${one.callFrame.functionName || "anonymous"}:${one.callFrame.lineNumber + 1}`;
      const key = `${name(node)} < ${parent.has(id) ? name(parent.get(id)) : ""}`;
      self.set(key, (self.get(key) ?? 0) + profile.timeDeltas[at] / 1000);
    }
    console.log(`PROFILE ${kind}, 256 KB, ms of its own:`);
    for (const [key, ms] of [...self].sort((a, b) => b[1] - a[1]).slice(0, 9)) console.log(`PROFILE   ${ms.toFixed(0).padStart(6)}  ${key}`);
  }
}
