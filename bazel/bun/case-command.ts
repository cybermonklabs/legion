import { readFileSync } from "node:fs";

const DEFAULT_MS = 5_000;
const MAX_MS = 60_000;
const REJECTED = new Set(["--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd"]);
// This is an argument lexer, not a shell: no expansions, pipelines, redirects, or extra commands.
const ONE_BUN_TEST = /^bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'"\\]+)*$/;

const BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh ";
export function resolveCommand(command: string[], manifest: () => string) {
  if (command[0] !== "bun") throw new Error("expected a bun test command");
  let args = command.slice(2);
  let launcher = ["bun"];
  if (command[1] === "run") {
    const script = JSON.parse(manifest()).scripts?.[args[0]];
    const nested = typeof script === "string" && script.startsWith(BLACKHOLE);
    const literal = typeof script === "string" ? script.slice(nested ? BLACKHOLE.length : 0).trim() : "";
    if (!ONE_BUN_TEST.test(literal)) {
      throw new Error(`package script ${JSON.stringify(args[0])} is not one literal bun test command`);
    }
    if (nested) launcher = [...BLACKHOLE.trim().split(" "), "bun"];
    args = [...literal.split(/[ \t]+/).slice(2), ...args.slice(1)];
  } else if (command[1] !== "test") {
    throw new Error("expected bun test or bun run <test script>");
  }
  const normalized = [...launcher, "test"];
  const valueFlags = ["-t", "--test-name-pattern", "--preload", "--path-ignore-patterns", "--timings", "--shard", "--seed", "--max-concurrency"];
  let timeout = DEFAULT_MS;
  let timeoutIndex = -1;
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    const equals = arg.indexOf("=");
    const flag = equals === -1 ? arg : arg.slice(0, equals);
    if (REJECTED.has(flag) || flag === "--") throw new Error(`${flag} is not allowed in a capped Bun run`);
    if (flag !== "--timeout") {
      normalized.push(arg);
      if (equals === -1 && valueFlags.includes(flag)) normalized.push(args[++i] ?? "");
      continue;
    }
    const value = equals === -1 ? args[++i] : arg.slice(equals + 1);
    if (!value || !/^[1-9][0-9]{0,9}$/.test(value) || Number(value) >= 2 ** 32) {
      throw new Error(`--timeout must be a positive integer literal, got ${JSON.stringify(value)}`);
    }
    // Bun uses the last operand when a target's args override a package script.
    if (timeoutIndex !== -1) normalized.splice(timeoutIndex, 1);
    timeoutIndex = normalized.length;
    timeout = Math.min(Number(value), MAX_MS);
    normalized.push(`--timeout=${timeout}`);
  }
  return { timeout, command: normalized };
}

if (import.meta.main) {
  try {
    const { timeout, command } = resolveCommand(process.argv.slice(2), () => readFileSync("package.json", "utf8"));
    process.stdout.write([String(timeout / 1000), ...command, ""].join("\0"));
  } catch (error) {
    console.error(`Bun case caps: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 2;
  }
}
