/** What the credential-protection test (`outside-agent-acceptance.test.ts`) and its stand-ins
 *  share: where the tailnet leg is, the public leg's P and C rows, and the helpers that copy a
 *  leg, make a PATH of text tools, give a leg its HOME and TMPDIR, and read a TSV. It runs no leg
 *  and imports no `bounded-subprocess.ts`: `runPreparedLeg` of
 *  `outside-agent-tailnet-stand-ins.ts` runs the tailnet leg, through `runBounded`. `textToolPath`
 *  can still run `mise which` through `hostTool`, and `blankFreeScratch` runs one probe script
 *  through `Bun.spawnSync`, to tell whether a script runs under a base. Each helper that makes a
 *  directory takes a maker of the test file's own, whose directories that file's hooks remove. */

import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const acceptance = fileURLToPath(new URL("../acceptance/", import.meta.url));
export const tailnetLeg = join(acceptance, "outside-agent-tailnet.sh");
/** The support files the legs source from beside them: a leg copied elsewhere takes them along. */
const supportFiles = [
  "outside-agent-lib.sh",
  "outside-agent-codex-install.sh",
  "outside-agent-peer.sh",
  "outside-agent-sweep.sh",
  "outside-agent-pins.sh",
  "outside-agent-grants.sh",
];

/** The Codex leg's rows, in order, which the public leg prints after P10. */
const codexRows = ["C0", "C1", "C2", "C3", "C4", "C5", "C6", "C7"];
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

/** The brand only `blankFreeScratch` gives, for the type checker alone: no value carries it. */
declare const holdsNoBlank: unique symbol;
/** A `Scratch` whose directories' paths hold no whitespace, for every script a leg names in a
 *  command line it splits on blanks by design (each `OUTSIDE_*_COMMAND`): a blank in its path
 *  would split it into two words. */
export type BlankFreeScratch = Scratch & { readonly [holdsNoBlank]: true };

/** Whitespace, which a leg splits each command line it is given on. */
const whitespace = /\s/;

/** `root`'s nearest existing ancestor whose resolved path holds no whitespace, or undefined. */
function cleanAncestor(root: string): string | undefined {
  for (let directory = dirname(resolve(root)); ; directory = dirname(directory)) {
    try {
      const real = realpathSync(directory);
      if (!whitespace.test(real)) return real;
    } catch {
      // An ancestor that does not exist: the next one up may.
    }
    if (directory === dirname(directory)) return undefined;
  }
}

/** Why `base`, a resolved path, takes no blank-free scratch, or undefined where it does: it is no
 *  directory, its path holds whitespace, or a script in it does not run, as on a `noexec` mount
 *  such as some `/dev/shm`. The probe script sits in a directory of its own, made with a unique
 *  name so concurrent runs never meet, and that directory is gone again when this returns. */
function whyNotBlankFree(base: string): string | undefined {
  if (whitespace.test(base)) return `its resolved path ${JSON.stringify(base)} holds whitespace`;
  let probe: string | undefined;
  try {
    probe = mkdtempSync(join(base, "blank-free-probe-"));
    const ran = Bun.spawnSync([script(join(probe, "runs"), "#!/bin/sh\nexit 0\n")], {
      stdin: "ignore",
      stdout: "ignore",
      stderr: "ignore",
    });
    return ran.success ? undefined : `a script there exits ${ran.signalCode ?? ran.exitCode}`;
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return `a script there cannot be made or run: ${why}`;
  } finally {
    if (probe !== undefined) rmSync(probe, { recursive: true, force: true });
  }
}

/** Reuses `scratch` when its `root` and resolved path hold no whitespace and its scripts run.
 *  Otherwise makes a separate maker under `root`'s nearest clean ancestor (only when `root`
 *  holds whitespace), then `/tmp`. It throws, naming each candidate and why it was passed over,
 *  where none passes. Call it where `temporaryDirectories` is called, at module scope. */
export function blankFreeScratch(scratch: Scratch, root: string, prefix: string): BlankFreeScratch {
  let realRoot: string | undefined;
  let rootProblem: string;
  if (whitespace.test(root)) {
    rootProblem = "its path holds whitespace";
  } else {
    try {
      realRoot = realpathSync(root);
      const why = whyNotBlankFree(realRoot);
      if (why === undefined) return scratch as BlankFreeScratch;
      rootProblem = why;
    } catch (error) {
      rootProblem = error instanceof Error ? error.message : String(error);
    }
  }
  const passedOver = [`${root}: ${rootProblem}`];
  const seen = new Set<string>();
  if (realRoot !== undefined) seen.add(realRoot);
  const ancestor = whitespace.test(root) ? cleanAncestor(root) : undefined;
  for (const candidate of ancestor === undefined ? ["/tmp"] : [ancestor, "/tmp"]) {
    let base: string;
    try {
      base = realpathSync(candidate);
    } catch (error) {
      const why = error instanceof Error ? error.message : String(error);
      passedOver.push(`${candidate}: ${why}`);
      continue;
    }
    if (seen.has(base)) continue;
    seen.add(base);
    const why = whyNotBlankFree(base);
    if (why === undefined) return temporaryDirectories(prefix, { root: base }) as BlankFreeScratch;
    passedOver.push(`${candidate}: ${why}`);
  }
  throw new Error(
    `blankFreeScratch(${JSON.stringify(prefix)}): no base holds no whitespace and runs a script: ${passedOver.join("; ")}`
  );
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
 *  real_tools, which the legs' children find their programs through. */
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
