// The control run of google/gvisor#15504's TypeScript readers (INFRA-8839). run.sh copies this
// file to packages/pi-legion/src/ and runs it under `setsid bun test`. A reader a test file keeps
// to itself is read from its file's own text and run as it stands there.
import { spyOn, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import * as fsPromises from "node:fs/promises";
import { processChannel } from "../scripts/skill-scenarios/visible-world";
import { readStallProcesses } from "./stall-evidence";

const repo = process.env.CTL_REPO ?? "";
const parent = Number(process.env.CTL_PARENT);
const transpiler = new Bun.Transpiler({ loader: "ts" });

/** The text in `file` from `start` to the brace that closes the block it opens. */
function block(file: string, start: string): string {
  const text = readFileSync(`${repo}/${file}`, "utf8");
  const at = text.indexOf(start);
  if (at < 0) throw new Error(`${file} holds no ${start}`);
  let depth = 0;
  for (let i = text.indexOf("{", at); i < text.length; i++) {
    if (text[i] === "{") depth++;
    else if (text[i] === "}" && --depth === 0) return text.slice(at, i + 1);
  }
  throw new Error(`${file}: ${start} never closes`);
}

/** The function `name` that `source` declares, run with node:fs's reads in scope. */
function reader<T>(source: string, name: string): T {
  const js = transpiler.transformSync(`${source}\nglobalThis.__control15504 = ${name};`);
  new Function("readdirSync", "readFileSync", "existsSync", js)(readdirSync, readFileSync, existsSync);
  return (globalThis as unknown as { __control15504: T }).__control15504;
}

function list(name: string, xs: readonly unknown[]): void {
  console.log(`CONTROL ${name}: ${xs.length} listed, ${new Set(xs).size} distinct`);
}

test("CONTROL 15504", async () => {
  const shared = "packages/claude-envoy/tests/codex-shared.test.ts";
  const childrenOf = reader<(p: number) => number[]>(block(shared, "function childrenOf("), "childrenOf");
  list("claude-envoy childrenOf (codex-shared.test)", childrenOf(parent));
  const standbysOf = reader<(p: number, s: string) => number[]>(block(shared, "function standbysOf("), "standbysOf");
  list("claude-envoy standbysOf (codex-shared.test)", standbysOf(4242, "777"));

  // others counts the live processes of this process's group, which setsid made it lead.
  const others = reader<() => number>(
    block("packages/envoy-client/src/__tests__/process-group.test.ts", "const others = () =>"),
    "others"
  );
  const sleeps = Array.from({ length: 300 }, () =>
    Bun.spawn(["sleep", "100000"], { stdout: "ignore", stderr: "ignore" })
  );
  await Bun.sleep(2000);
  console.log(`CONTROL envoy-client others (process-group.test): ${others()} for 300 started`);
  for (const sleep of sleeps) sleep.kill(9);

  const stop = "scripts/e2e/lib/live-stop-claude.ts";
  const childrenByParent = reader<() => Map<number, number[]>>(
    `${block(stop, "function readPresent(")}\n${block(stop, "function childrenByParent(")}`,
    "childrenByParent"
  );
  list("e2e childrenByParent (live-stop-claude)", childrenByParent().get(parent) ?? []);

  list("pi-legion processChannel (visible-world)", processChannel("/proc", "CTL_MARK=1", []));

  const reads = spyOn(fsPromises, "readFile");
  try {
    const scan = await readStallProcesses();
    const stats = reads.mock.calls
      .map(([file]) => String(file))
      .filter((file) => /^\/proc\/\d+\/stat$/.test(file));
    console.log(
      `CONTROL pi-legion readStallProcesses (product): ${stats.length} stat reads, ${new Set(stats).size} distinct, read ${scan.read}`
    );
  } finally {
    reads.mockRestore();
  }
}, 600_000);
