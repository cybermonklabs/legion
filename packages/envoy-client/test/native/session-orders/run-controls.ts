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
import results from "./control-results.json";
import { CONTROLS, type Control } from "./controls";

interface Finding {
  readonly fault: string;
  readonly order: string;
}

type Case = (typeof results.cases)[number];

const idOf = ({ name }: Pick<Control, "name">): string => name.split(" ")[0] ?? "";

const DEEPEST_SEARCH = 3;

function play(packageDir: string, { depth, start, order }: Case, isOneOrder: boolean) {
  const run = spawnSync(
    process.execPath,
    [
      join(packageDir, "test/native/session-orders/control-search.ts"),
      `${depth}`,
      start,
      ...(isOneOrder && order !== undefined ? [order] : []),
    ],
    { encoding: "utf8", timeout: 900_000 }
  );
  if (run.error !== undefined) throw run.error;
  if (run.status !== 0) throw new Error(run.stderr || `control search exited ${run.status}`);
  return JSON.parse(run.stdout) as readonly Finding[];
}

function copyTree(source: string, tree: string): string {
  rmSync(tree, { recursive: true, force: true });
  const packageDir = join(tree, "packages/envoy-client");
  mkdirSync(packageDir, { recursive: true });
  for (const part of ["src/native", "test/native", "package.json", "tsconfig.json"]) {
    cpSync(join(source, part), join(packageDir, part), { recursive: true });
  }
  for (const name of [
    "broker-credential",
    "errors",
    "nats-connection",
    "nats-credential",
    "task-subagent-address",
  ]) {
    const file = `src/${name}.ts`;
    if (existsSync(join(source, file))) cpSync(join(source, file), join(packageDir, file));
  }
  symlinkSync(resolve(source, "../contracts"), join(tree, "packages/contracts"));
  symlinkSync(join(source, "node_modules"), join(packageDir, "node_modules"));
  symlinkSync(resolve(source, "../../node_modules"), join(tree, "node_modules"));
  return packageDir;
}

function plants(packageDir: string, { name, edits }: Control): void {
  for (const [file, find, replacement] of edits) {
    const path = join(packageDir, "src/native", file);
    const text = readFileSync(path, "utf8");
    if (text.split(find).length !== 2) {
      throw new Error(`${name}: not exactly one planting site in ${file}`);
    }
    writeFileSync(
      path,
      text.replace(find, () => replacement)
    );
  }
}

/** @internal Whether the build is found as it has to be. It is planted in a fresh copy that is thrown away, and the same run
 * without it has to be clean: a fault of the baseline or a broken setup never counts as finding it. */
function isFound(source: string, tree: string, control: Control, isOneOrder: boolean): boolean {
  const id = idOf(control);
  const record = results.cases.find((entry) => entry.id === id);
  if (record === undefined) throw new Error(`${control.name}: no start and depth`);
  const isPlayed = isOneOrder || control.isAlone === true || record.depth > DEEPEST_SEARCH;
  const baseline = play(copyTree(source, tree), record, isPlayed);
  if (baseline.length > 0) {
    throw new Error(`${control.name}: the baseline fails: ${JSON.stringify(baseline)}`);
  }
  const packageDir = copyTree(source, tree);
  plants(packageDir, control);
  const found = play(packageDir, record, isPlayed);
  const hit = found.find(({ fault }) => control.expects.test(fault));
  const others = found.filter(({ fault }) => !control.expects.test(fault));
  console.log(`${control.name}\n  ${record.start}, ${isPlayed ? "one order" : record.depth}`);
  if (hit !== undefined && !(control.isAlone && others.length > 0)) {
    console.log(`  FOUND ${hit.fault}\n    ${hit.order}`);
    if (isPlayed && others.length > 0) console.log(`  BESIDE ${JSON.stringify(others)}`);
    return true;
  }
  console.log(`  ${hit === undefined ? "NOT FOUND" : "NOT ALONE"}: ${JSON.stringify(found)}`);
  return false;
}

/** @internal `run-controls.ts <numbers|all> [order]`: with `order` only the order that is on record is played, and not the
 * whole search. Ends with 1 where a build is not found by its own statement. No order of the search shows a build of
 * `withoutOrder`: the test that stands beside it does. */
const [which = "all", how] = process.argv.slice(2);
const only = which === "all" ? undefined : which.split(",").map((id) => id.padStart(2, "0"));
const chosen = CONTROLS.filter(({ name }) => only === undefined || only.includes(idOf({ name })));
if (chosen.length !== (only ?? CONTROLS).length) throw new Error(`no such build: ${which}`);
const scratch = mkdtempSync(join(tmpdir(), "envoy-session-controls-"));
let failures = 0;
try {
  for (const control of chosen) {
    const other = results.withoutOrder.find(({ id }) => id === idOf(control));
    try {
      const source = resolve(import.meta.dir, "../../..");
      if (other !== undefined) {
        plants(copyTree(source, join(scratch, "tree")), control);
        console.log(`${control.name}\n  WITHOUT AN ORDER, found by the test "${other.test}"`);
        continue;
      }
      if (!isFound(source, join(scratch, "tree"), control, how === "order")) failures += 1;
    } catch (error) {
      failures += 1;
      console.log(`${control.name}\n  BROKEN: ${error instanceof Error ? error.message : error}`);
    }
  }
} finally {
  rmSync(scratch, { recursive: true, force: true });
}
if (failures > 0) process.exitCode = 1;
