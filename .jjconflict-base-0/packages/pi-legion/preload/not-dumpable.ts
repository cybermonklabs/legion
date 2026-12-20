// The preload that makes a microVM pod's agent not dumpable. `legion worker-shim` starts the agent
// (Oh My Pi, a compiled Bun program) with `BUN_OPTIONS="--preload=<this file>"`, this file being
// `preload/not-dumpable.ts` under the package root (`files` ships it): in the worker image,
// `/opt/legion/pi-legion/preload/not-dumpable.ts`. Beside it the shim sets
// LEGION_NOT_DUMPABLE_PARENT to its own pid. Bun runs a preload inside the process before the
// program's own code, so the agent is not dumpable before it first connects to the session socket.
//
// Why: the launcher admits the agent's own connection with the session writer token, so no command
// the agent runs may act as the agent through ptrace access to it (`/proc/<pid>/mem`, `ptrace`,
// `pidfd_getfd`). On gVisor Yama's ptrace_scope refuses that; a microVM guest has no Yama. A
// process that is not dumpable refuses ptrace access to every caller without CAP_SYS_PTRACE in its
// user namespace, which the agent's commands lack, so the launcher's microVM check takes that state
// in Yama's place. The shim cannot set it for the agent: an exec makes a process dumpable again.
//
// Only the agent turns not dumpable: the process whose parent is the pid the variable names. A Bun
// child of the agent that runs this file too (a spawn with no `env` hands it Bun's startup copy of
// the environment, which still names both) stays dumpable: the memory guard raises such a child's
// oom_score_adj to 1000, so the guest's out-of-memory kill takes it before the agent, and it can
// write only a dumpable process's: a child left at the agent's score could get Oh My Pi killed in
// its place.
//
// Every process that loads this file removes its own `--preload` word from BUN_OPTIONS, keeping the
// other words, and removes LEGION_NOT_DUMPABLE_PARENT, so no command the agent's shell starts names
// either, and no later process can match by a reused pid. Each is removed from process.env and from
// the C environment: Bun's process.env is a copy, and Oh My Pi's shell starts each command from the
// C environment, with process.env laid over it, which adds keys and removes none.
//
// This file imports only Bun's and Node's built-in modules: it ships as source, outside the
// bundle, and the packed package has no `node_modules` to resolve anything else from.
import { dlopen, FFIType, type Library } from "bun:ffi";
import { realpathSync } from "node:fs";
import * as path from "node:path";

/** The variable `legion worker-shim` sets beside BUN_OPTIONS: its own pid, in decimal. */
export const NOT_DUMPABLE_PARENT = "LEGION_NOT_DUMPABLE_PARENT";

/** prctl(2)'s options, from <linux/prctl.h>. */
const PR_GET_DUMPABLE = 3;
const PR_SET_DUMPABLE = 4;

const SYMBOLS = {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  setenv: { args: [FFIType.ptr, FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
  unsetenv: { args: [FFIType.ptr], returns: FFIType.i32 },
} as const;

/** glibc's C library, else the generic name a musl system gives it. */
function openLibc(): Library<typeof SYMBOLS> {
  const failures: string[] = [];
  for (const soname of ["libc.so.6", "libc.so"]) {
    try {
      return dlopen(soname, SYMBOLS);
    } catch (error) {
      failures.push(`${soname}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  throw new Error(`not-dumpable preload: no C library loads (${failures.join("; ")})`);
}

/** The pid `value` names, or undefined where the variable is unset; any other value is refused. */
function parentPid(value: string | undefined): number | undefined {
  if (value === undefined) return undefined;
  if (!/^[1-9][0-9]*$/.test(value)) {
    throw new Error(`not-dumpable preload: ${NOT_DUMPABLE_PARENT} is "${value}", not a pid`);
  }
  return Number(value);
}

/** Sets `name` to `value` in process.env and in the C environment, or removes it from both. */
function setBoth(name: string, value: string | undefined): void {
  const cName = Buffer.from(`${name}\0`);
  if (value === undefined) {
    delete process.env[name];
    if (libc.symbols.unsetenv(cName) !== 0) {
      throw new Error(`not-dumpable preload: unsetenv(${name}) failed`);
    }
  } else {
    process.env[name] = value;
    if (libc.symbols.setenv(cName, Buffer.from(`${value}\0`), 1) !== 0) {
      throw new Error(`not-dumpable preload: setenv(${name}) failed`);
    }
  }
}

/** Whether a `--preload` value names this file. Bun resolves the value against the working
 *  directory and through any symlink before it loads it, and so does this. */
function namesThisFile(value: string | undefined): boolean {
  if (value === undefined) return false;
  try {
    return realpathSync(path.resolve(value)) === self;
  } catch {
    return false;
  }
}

/** One option word in BUN_OPTIONS with its original character span and unquoted value. */
interface OptionToken {
  readonly start: number;
  readonly end: number;
  readonly value: string;
}

/** Splits `options` into tokens with their original character spans, keeping `'...'` and `"..."`
 *  runs together so spaces inside a quoted value stay part of that word, as Bun reads them. */
function tokenizeOptions(options: string): OptionToken[] {
  const tokens: OptionToken[] = [];
  let index = 0;
  while (index < options.length) {
    while (index < options.length && /\s/.test(options[index])) index += 1;
    if (index >= options.length) break;
    const start = index;
    let value = "";
    let quote: "'" | '"' | undefined;
    while (index < options.length) {
      const char = options[index];
      if (quote !== undefined) {
        if (char === quote) quote = undefined;
        else value += char;
      } else if (char === "'" || char === '"') {
        quote = char;
      } else if (/\s/.test(char)) {
        break;
      } else {
        value += char;
      }
      index += 1;
    }
    tokens.push({ start, end: index, value });
  }
  return tokens;
}

/** `options` with only this file's `--preload=<path>` or `--preload <path>` spans and their
 *  separating whitespace removed, keeping every other character verbatim; `""` when nothing but
 *  whitespace remains; undefined where `options` is undefined or names no such option. */
function withoutThisPreload(options: string | undefined): string | undefined {
  if (options === undefined) return undefined;
  const tokens = tokenizeOptions(options);
  const removed: Array<{ readonly start: number; readonly end: number }> = [];
  for (let index = 0; index < tokens.length; index += 1) {
    const token = tokens[index];
    if (token.value === "--preload" && namesThisFile(tokens[index + 1]?.value)) {
      removed.push({ start: token.start, end: tokens[index + 1].end });
      index += 1;
    } else if (
      token.value.startsWith("--preload=") &&
      namesThisFile(token.value.slice("--preload=".length))
    ) {
      removed.push({ start: token.start, end: token.end });
    }
  }
  if (removed.length === 0) return undefined;
  let kept = options;
  for (let index = removed.length - 1; index >= 0; index -= 1) {
    const { start, end } = removed[index];
    let before = start;
    while (before > 0 && /\s/.test(kept[before - 1])) before -= 1;
    let after = end;
    while (after < kept.length && /\s/.test(kept[after])) after += 1;
    // Trim only the whitespace that separated the removed span from a neighboring token so every
    // other character (including runs of spaces inside quoted values or between kept options) stays
    // as the pod wrote it.
    kept =
      after < kept.length
        ? kept.slice(0, start) + kept.slice(after)
        : kept.slice(0, before) + kept.slice(end);
  }
  return kept.trim() === "" ? "" : kept;
}

const self = realpathSync(import.meta.path);
const parent = parentPid(process.env[NOT_DUMPABLE_PARENT]);
const libc = openLibc();
try {
  if (parent === process.ppid) {
    libc.symbols.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);
    const dumpable = libc.symbols.prctl(PR_GET_DUMPABLE, 0, 0, 0, 0);
    if (dumpable !== 0) {
      throw new Error(
        `not-dumpable preload: prctl(PR_GET_DUMPABLE) read ${dumpable} after prctl(PR_SET_DUMPABLE, 0) in process ${process.pid}, whose parent ${parent} is the agent's shim, so the launcher would refuse its session connection`
      );
    }
  }

  if (parent !== undefined) setBoth(NOT_DUMPABLE_PARENT, undefined);
  const kept = withoutThisPreload(process.env.BUN_OPTIONS);
  if (kept !== undefined) setBoth("BUN_OPTIONS", kept === "" ? undefined : kept);
} finally {
  // The module makes no native call after this one; the C library itself stays loaded.
  libc.close();
}
