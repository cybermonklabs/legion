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
const supportFiles = [
  "outside-agent-lib.sh",
  "outside-agent-codex-install.sh",
  "outside-agent-peer.sh",
  "outside-agent-sweep.sh",
  "outside-agent-pins.sh",
  "outside-agent-grants.sh",
];

const codexRows = ["C0", "C1", "C2", "C3", "C4", "C5", "C6", "C7"];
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

export type Scratch = (label: string) => string;

declare const holdsNoBlank: unique symbol;
export type BlankFreeScratch = Scratch & { readonly [holdsNoBlank]: true };

const whitespace = /\s/;

function cleanAncestor(root: string): string | undefined {
  for (let directory = dirname(resolve(root)); ; directory = dirname(directory)) {
    try {
      const real = realpathSync(directory);
      if (!whitespace.test(real)) return real;
    } catch {}
    if (directory === dirname(directory)) return undefined;
  }
}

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

export function legDirectories(scratch: Scratch): { HOME: string; TMPDIR: string } {
  const home = resolve(scratch("home"));
  const caller = process.env.TMPDIR ?? "";
  const characters = [" ", "'", '"', "?", "\\"].filter((char) => caller.includes(char)).join("");
  const tmp = join(home, `tmp${characters}`);
  mkdirSync(tmp);
  return { HOME: home, TMPDIR: tmp };
}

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

export function textToolPath(scratch: Scratch, more: readonly string[] = []): string {
  const bin = join(scratch("bin"), "bin");
  mkdirSync(bin);
  for (const tool of [...textTools, ...more]) {
    const found = hostTool(tool);
    if (found !== null) symlinkSync(found, join(bin, tool));
  }
  return bin;
}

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

export function script(path: string, text: string): string {
  writeFileSync(path, text);
  chmodSync(path, 0o755);
  return path;
}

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

export function verdictsOf(stdout: string): Record<string, string> {
  return Object.fromEntries([...rowsOf(stdout)].map(([name, row]) => [name, row.verdict]));
}
