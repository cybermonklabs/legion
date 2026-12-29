import { spawnSync } from "node:child_process";
import {
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { CONTROLS } from "./controls";
import results from "./control-results.json";

interface Finding {
  readonly fault: string;
  readonly order: string;
}

function play(packageDir: string, depth: number, start: string): readonly Finding[] {
  const run = spawnSync(
    process.execPath,
    [join(packageDir, "test/native/session-orders/control-search.ts"), String(depth), start],
    { encoding: "utf8", timeout: 900_000 }
  );
  if (run.error !== undefined) throw run.error;
  if (run.status !== 0) throw new Error(run.stderr || `control search exited ${run.status}`);
  return JSON.parse(run.stdout) as Finding[];
}

function copyTree(source: string, tree: string): string {
  rmSync(tree, { recursive: true, force: true });
  const packageDir = join(tree, "packages/envoy-client");
  mkdirSync(packageDir, { recursive: true });
  for (const part of ["src/native", "test/native", "package.json", "tsconfig.json"]) {
    cpSync(join(source, part), join(packageDir, part), { recursive: true });
  }
  for (const name of ["broker-credential", "errors", "nats-connection", "nats-credential"]) {
    const file = `src/${name}.ts`;
    if (existsSync(join(source, file))) cpSync(join(source, file), join(packageDir, file));
  }
  symlinkSync(resolve(source, "../contracts"), join(tree, "packages/contracts"));
  symlinkSync(join(source, "node_modules"), join(packageDir, "node_modules"));
  symlinkSync(resolve(source, "../../node_modules"), join(tree, "node_modules"));
  return packageDir;
}

/** @internal Each plant runs in a fresh temporary copy. A baseline fault or a broken setup is never counted as finding a
 * control. A timeout still restores the source, since the planted copy is discarded. */
function controls(only: ReadonlySet<string>): void {
  const source = resolve(import.meta.dir, "../../..");
  const scratch = mkdtempSync(join(tmpdir(), "envoy-session-controls-"));
  const tree = join(scratch, "tree");
  let failures = 0;
  try {
    for (const control of CONTROLS) {
      const id = control.name.slice(0, 2);
      if (only.size > 0 && !only.has(id)) continue;
      const record = results.cases.find((entry) => entry.id === id);
      if (record === undefined) throw new Error(`control ${id} has no start or depth`);
      let packageDir = copyTree(source, tree);
      const baseline = play(packageDir, record.depth, record.start);
      if (baseline.length > 0) {
        throw new Error(`control ${id} baseline fails: ${JSON.stringify(baseline)}`);
      }
      packageDir = copyTree(source, tree);
      for (const [file, find, replacement] of control.edits) {
        const path = join(packageDir, "src/native", file);
        const text = readFileSync(path, "utf8");
        if (text.split(find).length !== 2) {
          throw new Error(`control ${id} does not have exactly one planting site in ${file}`);
        }
        writeFileSync(
          path,
          text.replace(find, () => replacement)
        );
      }
      const found = play(packageDir, record.depth, record.start);
      const hit = found.find(({ fault }) => control.expects.test(fault));
      console.log(control.name);
      if (hit !== undefined) {
        console.log(`  FOUND ${hit.fault}\n    ${record.start}: ${hit.order}`);
      } else if (record.status === "not reached") {
        console.log(`  NOT REACHED: ${record.limit}`);
      } else {
        failures += 1;
        console.log(`  NOT FOUND: ${JSON.stringify(found)}`);
      }
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  if (failures > 0) process.exitCode = 1;
}

const args = process.argv.slice(2);
const only = args[0] === undefined || args[0] === "all" ? [] : args[0].split(",");
controls(new Set(only.map((id) => id.padStart(2, "0"))));
