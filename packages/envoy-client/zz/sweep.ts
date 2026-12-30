// bun zz/sweep.ts <workers> <test files...>: which of the listed changes no test of these files sees
import { cpSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename } from "node:path";
import { editsOf, mutants, mutated } from "./mutants";

const root = new URL("..", import.meta.url).pathname;
const [workers = "8", ...files] = process.argv.slice(2);
const { found, missing } = mutants(root);
console.log(`SWEEP found ${found.length}, missing ${missing.map(({ n }) => n).join(",")}`);
const out: { n: number; text: string }[] = [];
const data: unknown[] = [];
function blocks(text: string): { name: string; expects?: string }[] {
  const fails: { name: string; expects?: string }[] = [];
  let frame: string | undefined;
  let expects: string | undefined;
  for (const line of text.split("\n")) {
    const code = /^\s*\d+ \| (.*)$/.exec(line)?.[1];
    if (code !== undefined) {
      if (code.includes("expect(")) frame = code.trim();
      continue;
    }
    if (line.startsWith("error: expect(")) expects ??= frame;
    const name = /^\((fail|pass)\) (.*?)(?: \[[\d.]+ms\])?$/.exec(line);
    if (name === null) continue;
    if (name[1] === "fail") fails.push({ name: name[2] ?? "", expects });
    frame = undefined;
    expects = undefined;
  }
  return fails;
}
const names = [...new Set(found.map(({ file }) => file))];
const fresh = names.flatMap((file) => {
  const old = editsOf(`${root}zz/old`, file).map(({ what }) => what);
  return editsOf(root, file).filter(({ what }) => {
    const at = old.indexOf(what);
    if (at !== -1) old.splice(at, 1);
    return at === -1;
  });
});
console.log(`and ${fresh.length} of lines that changed`);
const only = process.env.ONLY?.split(",").map(Number);
const own = [
  { n: 2084, file: "src/native/session-answers.ts", from: "const isMoved = old !== page.mailbox_id;", to: "const isMoved = true;", what: "own: a page always counts as one of another mailbox" },
  { n: 2134, file: "src/native/session-calls.ts", from: "until: turn.state.mailbox.otherStores === undefined ? turn.state.hostPause : undefined,", to: "until: turn.state.hostPause,", what: "own: the pause holds a read for a mailbox that was left too" },
  { n: 2154, file: "src/native/session-calls.ts", from: "if (turn.now >= end.sendAt) {", to: "if (true) {", what: "own: a program that stops sends its refusals and its receipt before a list that is due" },
  { n: 2093, file: "src/native/session-answers.ts", from: "    hostPause: undefined,", to: "    hostPause: turn.state.hostPause,", what: "own: a page never ends the pause" },
].map(({ from, ...edit }) => {
  const text = readFileSync(`${root}${edit.file}`, "utf8");
  const at = text.indexOf(from);
  if (at === -1 || text.indexOf(from, at + 1) !== -1) throw new Error(`not once: ${from}`);
  return { ...edit, at, end: at + from.length, line: text.slice(0, at).split("\n").length, was: 0 };
});
const queue = [...found, ...fresh.map((edit, i) => ({ ...edit, n: 1001 + i, was: 0 })), ...own].filter(
  ({ n }) => only === undefined || only.includes(n)
);
type One = (typeof queue)[number];
const run = async (m: One | undefined): Promise<{ failed: string[]; passed: string | undefined; fails: ReturnType<typeof blocks> }> => {
    const dir = `${root}zz/m${m?.n ?? 0}`;
    mkdirSync(`${dir}/src/__tests__`, { recursive: true });
    cpSync(`${root}src`, `${dir}/src`, { recursive: true, filter: (from) => !from.includes("__tests__") });
    cpSync(`${root}test/native`, `${dir}/test/native`, { recursive: true });
    for (const file of files) cpSync(`${root}${file}`, `${dir}/src/__tests__/${basename(file)}`);
    if (m !== undefined) writeFileSync(`${dir}/${m.file}`, mutated(readFileSync(`${root}${m.file}`, "utf8"), m));
    const run = Bun.spawn(["bun", "test", "--timeout", "60000", ...files.map((f) => `./src/__tests__/${basename(f)}`)], {
      cwd: dir,
      stdout: "pipe",
      stderr: "pipe",
    });
    const [a, b] = await Promise.all([new Response(run.stdout).text(), new Response(run.stderr).text()]);
    await run.exited;
    const failed = [...(a + b).matchAll(/^\(fail\) (.*?)(?: \[[\d.]+ms\])?$/gm)].map(([, name = ""]) => name);
    const passed = /^\s*(\d+) pass/m.exec(a + b)?.[1];
    rmSync(dir, { recursive: true });
    return { failed, passed, fails: blocks(b + a) };
};
const base = new Set((await run(undefined)).failed);
console.log(`fail without a change: ${base.size}`);
const play = async (): Promise<void> => {
  for (let m = queue.shift(); m !== undefined; m = queue.shift()) {
    const { failed: all, passed, fails } = await run(m);
    data.push({ n: m.n, file: m.file, at: m.at, end: m.end, to: m.to, what: m.what, fails });
    const failed = all.filter((name) => !base.has(name));
    const what = failed.length > 0 ? `SEEN by ${failed.length}: ${failed.slice(0, 3).map((name) => name.slice(0, 90)).join(" ## ")}` : passed === undefined ? "BROKEN" : "NOT SEEN";
    out.push({ n: m.n, text: `#${m.n} ${m.file.replace("src/native/", "")}:${m.line} ${what} | ${m.what.slice(0, 90)}` });
  }
};
await Promise.all(Array.from({ length: Number(workers) }, play));
out.sort((x, y) => x.n - y.n);
for (const { text } of out) console.log(text);

writeFileSync("/tmp/sweep.json", JSON.stringify(data));
