/** What the outside agent's acceptance test files share: where the legs are, the rows each prints,
 *  and the helpers that copy a leg, make a PATH of text tools, give a leg its HOME and TMPDIR,
 *  and read a TSV. It runs no leg and imports no `bounded-subprocess.ts`: each test file runs its
 *  legs itself, through `runBounded`. `textToolPath` can run `mise which` through `hostTool`, and
 *  `blankFreeScratch` probes whether a script runs under a base. Each helper takes a directory
 *  maker of the test file's own, whose directories that file's hooks remove. */

import { chmodSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  baseWithout,
  cleanAncestor,
  moduleRoot,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";

export const acceptance = fileURLToPath(new URL("../acceptance/", import.meta.url));
export const publicLeg = join(acceptance, "outside-agent-public.sh");
export const tailnetLeg = join(acceptance, "outside-agent-tailnet.sh");
export const codexLeg = join(acceptance, "outside-agent-codex.sh");
/** The support files the legs source from beside them: a leg copied elsewhere takes them along. */
export const supportFiles = [
  "outside-agent-lib.sh",
  "outside-agent-peer.sh",
  "outside-agent-sweep.sh",
  "outside-agent-pins.sh",
  "outside-agent-grants.sh",
];

/** The Codex leg's rows, in order, which the public leg prints after P10. */
export const codexRows = ["C0", "C1", "C2", "C3", "C4", "C5", "C6", "C7"];
/** The public leg's P rows and its Codex leg's C rows, in order. */
export const publicRows = [
  "P1",
  "P2",
  "P3",
  "P4",
  "P5",
  "P6",
  "P7",
  "P8",
  "P9",
  "P10",
  ...codexRows,
];

/** A directory maker of a test file's own: `temporaryDirectories(...)`'s answer. */
export type Scratch = (label: string) => string;

declare const holdsNoBlank: unique symbol;
/** Paths read as blank-separated command words or pins entries hold no whitespace. */
export type BlankFreeScratch = Scratch & { readonly [holdsNoBlank]: true };

/** Why a script cannot run under this base, or undefined; noexec bases must be refused. */
function runsScripts(directory: string): string | undefined {
  const probe = script(join(directory, "runs"), "#!/bin/sh\nexit 0\n");
  try {
    const ran = Bun.spawnSync([probe]);
    return ran.success ? undefined : `a script there exits ${ran.exitCode}`;
  } finally {
    rmSync(probe, { force: true });
  }
}

/** A maker for blank-separated command paths and pins, registered at the test's module scope. */
export function blankFreeScratch(prefix: string, root: string): BlankFreeScratch {
  return temporaryDirectories(prefix, {
    root: baseWithout(/\s/g, [root, ...cleanAncestor(root, /\s/g), "/tmp"], runsScripts),
  }) as BlankFreeScratch;
}

declare const holdsNoModulePathRefusal: unique symbol;
/** A `Scratch` whose directories' paths hold no `?` or literal backslash `\`, so Bun can load
 *  the modules a leg runs beside it. */
export type ModuleScratch = Scratch & { readonly [holdsNoModulePathRefusal]: true };

/** The maker of a test file's directories whose paths hold no `?` or literal backslash `\`,
 *  under `root` where its path holds neither, else its closest ancestor that holds neither, else
 *  /tmp. Call it where `temporaryDirectories` is called, at the test file's module scope. */
export function moduleScratch(prefix: string, root: string): ModuleScratch {
  return temporaryDirectories(prefix, { root: moduleRoot(root) }) as ModuleScratch;
}

export interface LegRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

/** A leg's HOME and TMPDIR, removed with its file's scratch. The TMPDIR leaf keeps one of each
 *  space, single quote, double quote, `?` and `\`, in that order, when present in the caller's TMPDIR.
 *  It does not copy the caller's whole basename, so the leaf stays short. */
export function legDirectories(scratch: Scratch): { HOME: string; TMPDIR: string } {
  const home = resolve(scratch("home"));
  const caller = process.env.TMPDIR ?? "";
  const characters = [" ", "'", '"', "?", "\\"].filter((char) => caller.includes(char)).join("");
  const tmp = join(home, `tmp${characters}`);
  mkdirSync(tmp);
  return { HOME: home, TMPDIR: tmp };
}

/** The shell tools the legs read text and lay out their scratch with: `ln` makes the links of
 *  real_tools, which the legs' children find their programs through. PATH holds these alone in the
 *  absent-target runs, so no tool the legs drive (`omp`, `tmux`, `bun`, `gh`, `git`, `crane`,
 *  `agent-secrets`, `agent-secrets-helper`) is there. */
const textTools = [
  "bash",
  "curl",
  "sleep",
  "date",
  "mktemp",
  "rm",
  "mkdir",
  "cat",
  "ls",
  "ln",
  "od",
  "tr",
  "chmod",
  "wc",
  "env",
  "kill",
];

/** A directory holding a link to each text tool this host has, and to each of `more`, for PATH. */
export function textToolPath(scratch: Scratch, more: readonly string[] = []): string {
  const bin = join(scratch("bin"), "bin");
  mkdirSync(bin);
  for (const tool of [...textTools, ...more]) {
    const found = hostTool(tool);
    if (found !== null) symlinkSync(found, join(bin, tool));
  }
  return bin;
}

/** A copy of `leg` in a directory of its own, with the support files it sources beside it, each
 *  through `change`; nothing else it runs beside it (the probe, the sweep, the reach check) is
 *  there. */
export function copyLeg(
  scratch: Scratch,
  leg: string,
  change: (text: string) => string = (text) => text
): string {
  const dir = scratch("leg");
  for (const file of [leg, ...supportFiles.map((name) => join(acceptance, name))]) {
    const copy = join(dir, file.split("/").pop() ?? "leg.sh");
    writeFileSync(copy, change(readFileSync(file, "utf8")));
    chmodSync(copy, 0o755);
  }
  return join(dir, leg.split("/").pop() ?? "leg.sh");
}

/** An executable file at `path` holding `text`. */
export function script(path: string, text: string): string {
  writeFileSync(path, text);
  chmodSync(path, 0o755);
  return path;
}

/** Each row of a leg's TSV by name: its `got` and its verdict. */
export function rowsOf(
  stdout: string
): Map<string, { readonly got: string; readonly verdict: string }> {
  const rows = new Map<string, { got: string; verdict: string }>();
  for (const line of stdout.split("\n").slice(1)) {
    const [name = "", , got = "", verdict = ""] = line.split("\t");
    if (name !== "") rows.set(name, { got, verdict });
  }
  return rows;
}

/** Each row's verdict by name. */
export function verdictsOf(stdout: string): Record<string, string> {
  return Object.fromEntries([...rowsOf(stdout)].map(([name, row]) => [name, row.verdict]));
}
