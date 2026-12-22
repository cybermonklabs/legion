// Run with Bun; this fixture generator is not part of the harness.
import { mock } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { configuredRefusal } from "./configured-refusal";
import { type ConfiguredCase, configuredSample } from "./configured-sample";

const bunVersion = readFileSync(
  new URL("../../../../../../../.bun-version", import.meta.url),
  "utf8"
).trim();
if (Bun.version !== bunVersion)
  throw new Error(`Loaded Bun ${Bun.version}, expected ${bunVersion}`);

const pin = "18.18.6";
function locate(subpath: string): string {
  const specifier = `@oh-my-pi/pi-coding-agent@${pin}/${subpath}`;
  const result = Bun.spawnSync(
    [
      process.execPath,
      "-e",
      `console.log(Bun.resolveSync(${JSON.stringify(specifier)}, process.cwd()))`,
    ],
    {
      cwd: import.meta.dir,
    }
  );
  if (result.exitCode !== 0)
    throw new Error(`Cannot resolve ${specifier}: ${result.stderr.toString()}`);
  return result.stdout.toString().trim();
}

function loadedVersion(file: string): string {
  for (let dir = dirname(file); dir !== dirname(dir); dir = dirname(dir)) {
    const manifest = join(dir, "package.json");
    if (existsSync(manifest)) return JSON.parse(readFileSync(manifest, "utf8")).version;
  }
  throw new Error(`Cannot find the package manifest for ${file}`);
}

const interceptorPath = locate("tools/bash-interceptor");
const version = loadedVersion(interceptorPath);
if (version !== pin) throw new Error(`Loaded omp ${version}, expected ${pin}`);
// Bun resolves the pinned package's dependency to a different path than its workspace copy.
const utilsPath = Bun.resolveSync(
  "@oh-my-pi/pi-utils",
  join(dirname(interceptorPath), "../config")
);
mock.module(utilsPath, () => ({
  logger: { debug() {}, warn() {}, error() {} },
  parseFlag: (value: string) => ["1", "y", "yes", "true"].includes(value.toLowerCase()),
}));
// The pinned package's cache paths are selected by Bun at runtime, not known to static imports.
const { checkBashInterception } = await import(interceptorPath);
const { extractFlatShellCommandSegments, extractLeadingCdTarget } = await import(
  locate("tools/shell-tokenize")
);
const { DEFAULT_BASH_INTERCEPTOR_RULES } = await import(locate("exec/settings"));

type Rule = { pattern: string; flags?: string; tool: string; message: string };

function checkBashTool(command: string, tools: string[], rules: Rule[]) {
  const initial = checkBashInterception(command, tools, rules);
  if (initial.block) return initial;
  const rest = extractLeadingCdTarget(command)?.rest;
  return rest !== undefined && rest !== command
    ? checkBashInterception(rest, tools, rules, command)
    : initial;
}

const toolSets = [
  ["bash", "read", "write", "edit"],
  ["bash", "read", "grep", "glob", "edit", "write"],
];
const commands = readFileSync(join(import.meta.dir, "corpus.txt"), "utf8")
  .split("\n")
  .filter((line) => line && !line.startsWith("#"))
  .map((line) => JSON.parse(line) as string);
if (commands.length === 0 || new Set(commands).size !== commands.length)
  throw new Error("Expected a nonempty corpus without duplicates");

console.log(JSON.stringify({ version }));
if (Bun.argv.includes("--configured")) {
  const curated = readFileSync(join(import.meta.dir, "configured-corpus.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((row) => JSON.parse(row) as ConfiguredCase);
  for (const [pattern, flags, command] of [...curated, ...configuredSample()]) {
    let compiles = true;
    try {
      new RegExp(pattern, flags);
    } catch {
      compiles = false;
    }
    const { block } = checkBashTool(
      command,
      ["read"],
      [{ pattern, flags, tool: "read", message: "Read instead." }]
    );
    const refusal = configuredRefusal(pattern, flags, compiles);
    console.log(JSON.stringify({ pattern, flags, command, compiles, block, refusal }));
  }
  process.exit(0);
}
const bashAdvice: Record<string, string> = {
  "Use `bash` with `name` instead of nohup or background shell syntax so the service stays observable and managed.":
    "Run the command in the foreground within the `bash` tool's `timeout`.",
  "Use `bash` with `name` for services, watchers, and debuggers; inspect with `read proc://<name>`.":
    "Use a finite check, or run the service in the foreground within the `bash` tool's `timeout`.",
  "Use `bash` with `name` for watch mode so its output, input, and lifecycle stay managed.":
    "Run a single pass without watch mode, within the `bash` tool's `timeout`.",
};
for (const command of commands) {
  const segments = extractFlatShellCommandSegments(command);
  for (const tools of toolSets) {
    const decision = checkBashTool(command, tools, DEFAULT_BASH_INTERCEPTOR_RULES);
    const { block, message = "", suggestedTool: tool = "" } = decision;
    const end = message.indexOf("\n\nOriginal command: ");
    const originalAdvice = message.slice("Blocked: ".length, end);
    const advice = tool === "bash" ? bashAdvice[originalAdvice] : undefined;
    const reason = advice === undefined ? message : `Blocked: ${advice}${message.slice(end)}`;
    console.log(JSON.stringify({ command, tools, block, message: reason, tool, segments }));
  }
}
