import { readFileSync } from "node:fs";
import inspector from "node:inspector";
import vm from "node:vm";

const source = readFileSync(process.argv[2], "utf8");
vm.runInThisContext(source, { filename: "engine.js" });
const engine = globalThis.dispatchEngine;
engine.install(readFileSync("packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
await new Promise((done) => setTimeout(done, 50));
if (!engine.ready()) throw new Error("not ready");
const ask = (request) => {
  const answer = JSON.parse(engine.call(JSON.stringify(request)));
  if (answer.error) throw new Error(answer.error.message);
  return answer;
};
const words = ["amber_river", "bell_gate", "stone__lamp", "market", "__rain__", "dry_bench_2"];
const levels = ["INFO", "WARN", "DEBUG", "ERROR"];
const two = (n) => String(n).padStart(2, "0");
const log = (size) => {
  let text = "";
  for (let line = 0; text.length < size; line++)
    text += `2031-04-05 06:${two(Math.floor(line / 60) % 60)}:${two(line % 60)}.${String((line * 7) % 1000).padStart(3, "0")} ${levels[line % 4]} [${words[line % 6]}:${line % 97}] open /var/${words[(line * 5) % 6]}/${words[(line * 7) % 5]}.log: took ${(line * 13) % 999} ms\n`;
  return text;
};
const of = (unit) => (size) => `${unit.repeat(Math.floor(size / unit.length))}end\n`;
const shapes = {
  log,
  "log without underscores": (size) => log(size).replaceAll("_", "-"),
  "log without brackets": (size) => log(size).replaceAll(/[[\]]/g, "!"),
  "escaped brackets": of("some quiet words \\[a] and more "),
  "escaped underscores": of("some quiet words \\_a and more "),
  "escaped stars": of("some quiet words \\*a and more "),
  "bare underscores": of("some quiet words _a and more "),
  "bare brackets": of("some quiet words [a] and more "),
};
const timed = (act) => {
  const began = performance.now();
  act();
  return ((performance.now() - began) / 1000).toFixed(2);
};
for (const [name, make] of Object.entries(shapes)) {
  const times = [];
  for (const size of [1 << 17, 1 << 18, 1 << 19]) {
    const text = make(size);
    const pasted = timed(() => ask({ op: "read", markdown: text }));
    const stored = ask({ op: "write", doc: ask({ op: "read", markdown: text }).doc }).markdown;
    times.push(`${size >> 10} KiB ${pasted} s, stored ${timed(() => ask({ op: "read", markdown: stored }))} s`);
  }
  console.log(`TIME ${name.padEnd(26)} ${times.join(" | ")}`);
}
const stored = ask({ op: "write", doc: ask({ op: "read", markdown: log(1 << 19) }).doc }).markdown;
console.log(`TIME the stored text begins ${JSON.stringify(stored.slice(0, 200))}`);
const session = new inspector.Session();
session.connect();
const post = (method, params) => new Promise((done, fail) => session.post(method, params, (error, value) => (error ? fail(error) : done(value))));
await post("Profiler.enable");
await post("Profiler.start");
ask({ op: "read", markdown: stored });
const { profile } = await post("Profiler.stop");
const lines = source.split("\n");
const own = new Map();
const ticks = new Map();
const took = new Map();
profile.samples.forEach((id, at) => took.set(id, (took.get(id) ?? 0) + profile.timeDeltas[at]));
for (const node of profile.nodes) {
  const { functionName, lineNumber } = node.callFrame;
  const key = `${functionName || "(anonymous)"}:${lineNumber + 1}`;
  own.set(key, (own.get(key) ?? 0) + (took.get(node.id) ?? 0));
  for (const { line, ticks: count } of node.positionTicks ?? []) ticks.set(line, (ticks.get(line) ?? 0) + count);
}
const top = (map, count) => [...map].sort((a, b) => b[1] - a[1]).slice(0, count);
for (const [key, time] of top(own, 14)) console.log(`PROFILE ${(time / 1e6).toFixed(2)} s ${key}`);
for (const [line, count] of top(ticks, 14)) console.log(`LINE ${count} ${line}: ${lines[line - 1]?.trim().slice(0, 150)}`);
const [hottest] = top(ticks, 1)[0];
console.log(lines.slice(Math.max(0, hottest - 30), hottest + 20).map((line) => `SOURCE ${line.slice(0, 160)}`).join("\n"));
