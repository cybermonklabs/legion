// The argv allowlist of POST /v1/query: the CodeGraph read commands that the omp tool runs, with the flags that
// pi-codegraph src/descriptors.ts builds for them. The service appends --path itself, so the caller never names a
// directory; every other command, flag or form is refused.

const INT = "int";
const TEXT = "text";
const FILE = "file";
const BOOL = "bool";

// positional: how many positional values the command takes ("symbol-or-file": node takes a symbol or --file).
const COMMANDS = {
  query: { positional: 1, flags: { "--limit": INT, "--kind": TEXT } },
  explore: { positional: 1, flags: { "--max-files": INT } },
  node: {
    positional: "symbol-or-file",
    flags: { "--file": FILE, "--offset": INT, "--limit": INT, "--symbols-only": BOOL },
  },
  callers: { positional: 1, flags: { "--limit": INT } },
  callees: { positional: 1, flags: { "--limit": INT } },
  impact: { positional: 1, flags: { "--depth": INT } },
  files: {
    positional: 0,
    flags: {
      "--filter": TEXT,
      "--format": TEXT,
      "--max-depth": INT,
      "--pattern": TEXT,
      "--no-metadata": BOOL,
    },
  },
};

export const ACTIONS = Object.keys(COMMANDS);
export const MAX_ARGS = 16;
export const MAX_BYTES = 4096;

const refuse = (reason) => ({ ok: false, reason });

function badValue(kind, value) {
  if (value.length === 0) return "is empty";
  if (value.startsWith("-")) return "starts with -";
  if (kind === INT && !/^[0-9]{1,9}$/.test(value)) return "is not a whole number";
  if (kind === FILE) {
    if (value.startsWith("/") || value.startsWith("\\") || /^[A-Za-z]:/.test(value))
      return "is absolute";
    if (value.split(/[\\/]/).includes("..")) return "has a .. segment";
  }
  return null;
}

// { ok: true, argv, action } or { ok: false, reason }.
export function validateArgv(argv) {
  if (!Array.isArray(argv)) return refuse("argv must be an array of strings");
  if (argv.length > MAX_ARGS) return refuse(`argv has more than ${MAX_ARGS} arguments`);
  if (!argv.every((a) => typeof a === "string")) return refuse("argv must be an array of strings");
  if (argv.reduce((n, a) => n + Buffer.byteLength(a, "utf8"), 0) > MAX_BYTES)
    return refuse("argv is larger than 4 KiB");
  if (argv.some((a) => a.includes("\u0000"))) return refuse("argv holds a NUL byte");
  const [action, ...rest] = argv;
  const spec = COMMANDS[action];
  if (!spec) return refuse(`the command must be one of ${ACTIONS.join(", ")}`);
  const seen = new Set();
  const positionals = [];
  for (let i = 0; i < rest.length; i++) {
    const arg = rest[i];
    if (!arg.startsWith("-")) {
      if (arg.length === 0) return refuse("a positional value is empty");
      positionals.push(arg);
      continue;
    }
    if (arg === "--path" || arg.startsWith("--path="))
      return refuse("--path is set by the service");
    const kind = spec.flags[arg];
    if (!kind)
      return refuse(
        `${action} takes no ${arg.startsWith("--") ? arg.split("=")[0] : "value starting with -"}`
      );
    if (seen.has(arg)) return refuse(`${arg} is given twice`);
    seen.add(arg);
    if (kind === BOOL) continue;
    if (i + 1 >= rest.length) return refuse(`${arg} needs a value`);
    const problem = badValue(kind, rest[++i]);
    if (problem) return refuse(`the value of ${arg} ${problem}`);
  }
  if (spec.positional === "symbol-or-file") {
    const given = positionals.length + (seen.has("--file") ? 1 : 0);
    if (positionals.length > 1 || given !== 1) return refuse("node takes one symbol or one --file");
  } else if (positionals.length !== spec.positional) {
    return refuse(
      `${action} takes ${spec.positional === 0 ? "no positional value" : "one positional value"}`
    );
  }
  return { ok: true, argv: [...argv], action };
}
