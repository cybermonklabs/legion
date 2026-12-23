import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { masked } from "./bounded-subprocess";

export const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

export const mergeSha = "4f1c2b9e8d7a6c5b4a39281706f5e4d3c2b1a090";
export const fleetSha = "9a8b7c6d5e4f30211203f4e5d6c7b8a9f0e1d2c3";
export const dispatchUrl = "https://dispatch.internal.example";
export const fleetCompare = `api repos/cybermonklabs/legion/compare/${mergeSha}...${fleetSha} --jq .status`;
const loggingProject = "example-logging-project";

export const requiredInputs: Readonly<Record<string, string>> = {
  DISPATCH_URL: dispatchUrl,
  DISPATCH_TOKEN: "not-a-real-bearer",
  MERGE_SHA: mergeSha,
  LOGGING_PROJECT: loggingProject,
};

export const nonce = "0123456789abcdef";

export interface Printed {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly lines: readonly string[];
}

export function printed(run: {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}): Printed {
  return {
    code: run.code,
    stdout: run.stdout,
    stderr: run.stderr,
    lines: run.stdout.split("\n").filter((line) => line !== ""),
  };
}

export function said({ code, stdout, stderr }: Printed): string {
  return ` The script exited ${code}. Its stdout read:\n${stdout || "(nothing)"}\nIts stderr read:\n${masked(stderr) || "(nothing)"}`;
}

export const probeLine =
  /^PROBE_ID=([0-9a-f]{40}\/[0-9a-f]{16}) PROBE_AT=(\S+) PROBE_STOPPED=(\S+)$/;
export function probeOf(run: Printed): { id: string; at: string; stopped: string } {
  const match = run.lines.map((line) => probeLine.exec(line)).find((found) => found !== null);
  if (match === undefined) throw new Error(`no PROBE_ID line.${said(run)}`);
  return { id: match[1] ?? "", at: match[2] ?? "", stopped: match[3] ?? "" };
}

export function lookEnv(
  label: string,
  standIns: Readonly<Record<string, string>>,
  inputs: Readonly<Record<string, string | undefined>>
): Record<string, string> {
  const env: Record<string, string> = {
    DISPATCH_E2E_CASE: label,
    HOME: process.env.HOME ?? "",
    ...standIns,
    ...(process.env.TMPDIR === undefined ? {} : { TMPDIR: process.env.TMPDIR }),
  };
  for (const [name, value] of Object.entries(inputs)) {
    if (value !== undefined) env[name] = value;
  }
  return env;
}

export function healthz(fleetCommit: string | null | undefined): string {
  const fleet = fleetCommit === undefined ? fleetSha : fleetCommit;
  return JSON.stringify({ ok: true, commit: fleet, fleet_commit: fleet });
}

export const curlArguments: readonly string[] = [
  "local out='' agent='' url=''",
  'while [ "$#" -gt 0 ]; do',
  "  case $1 in",
  "    -o) out=$2; shift ;;",
  "    -A) agent=$2; shift ;;",
  "    -w | -H | --max-time) shift ;;",
  "    -*) ;;",
  "    *) url=$1 ;;",
  "  esac",
  "  shift",
  "done",
];

export function gh(
  dir: string,
  compare: string | undefined,
  before: readonly string[] = []
): string[] {
  return [
    `printf '%s\\n' "$*" >>'${join(dir, "gh-calls")}'`,
    ...before,
    compare === "unanswered"
      ? "echo 'HTTP 502: Bad Gateway (https://api.github.com/repos/cybermonklabs/legion/compare)' >&2; return 1"
      : `echo '${compare ?? "ahead"}'`,
  ];
}

export function gcloudRecord(dir: string): string {
  return `{ printf 'call\\0'; printf '%s\\0' "$@"; } >>'${join(dir, "gcloud-calls")}'`;
}

export function curlRecord(dir: string): string {
  return `printf '%s %s\\n' "$agent" "$url" >>'${join(dir, "curl-calls")}'`;
}

export function probeLogAnswer(
  dir: string,
  agent: string,
  lateReads = 0,
  log = "log",
  after = "/"
): string[] {
  const field = `user_agent=${agent}/`;
  const probeId = `${"[0-9a-f]".repeat(40)}/${"[0-9a-f]".repeat(16)}`;
  const count = join(dir, "probe-reads");
  return [
    "local reads=0 probe='' argument='' text=''",
    'for argument in "$@"; do',
    `  if [[ $argument == *${field}${probeId}${after}* ]]; then`,
    `    probe=\${argument#*${field}}`,
    `    probe=\${probe:0:57}`,
    "  fi",
    "done",
    "if [[ -n $probe ]]; then",
    `  read -r reads 2>/dev/null <'${count}' || reads=0`,
    "  reads=$((reads + 1))",
    `  printf '%s\\n' "$reads" >'${count}'`,
    `  ((reads > ${lateReads})) || return 0`,
    `  IFS= read -r -d '' text <'${join(dir, log)}' || true`,
    `  printf '%s' "\${text//@PROBE@/"$probe"}"`,
    "  return 0",
    "fi",
  ];
}

export function standInFunctions(
  dir: string,
  bodies: Readonly<Record<string, readonly string[]>>,
  log: readonly string[] = []
): Record<string, string> {
  const bin = join(dir, "bin");
  mkdirSync(bin, { recursive: true });
  const unreached = [
    "#!/bin/sh",
    `echo "$0: this row's stand-in function of that name did not reach the script's shell" >&2`,
    "exit 127",
    "",
  ].join("\n");
  const env: Record<string, string> = { PATH: `${bin}:${process.env.PATH ?? ""}` };
  for (const [name, body] of Object.entries(bodies)) {
    writeFileSync(join(bin, name), unreached, { mode: 0o755 });
    env[`BASH_FUNC_${name}%%`] = ["() {", ...body.map((line) => `  ${line}`), "}"].join("\n");
  }
  writeFileSync(join(dir, "log"), log.map((line) => `${line}\n`).join(""));
  return env;
}

function recordedText(dir: string, name: string): string {
  try {
    return readFileSync(join(dir, name), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}

export function recorded(dir: string, name: string): string[] {
  return recordedText(dir, name).split("\n").slice(0, -1);
}

export function gcloudCalls(dir: string): string[][] {
  return recordedText(dir, "gcloud-calls")
    .split("call\0")
    .slice(1)
    .map((call) => call.split("\0").slice(0, -1));
}

export function curlRequests(dir: string): { agent: string; url: string }[] {
  return recorded(dir, "curl-calls").map((line) => {
    const space = line.indexOf(" ");
    return { agent: line.slice(0, space), url: line.slice(space + 1) };
  });
}

export function probeLogRead(agent: string, id: string, at: string): string[] {
  return accessLogRead(
    `textPayload:"user_agent=${agent}/${id}/"`,
    `timestamp>="${at}"`,
    `timestamp<="${stamp(secondsOf(at) + 7200)}"`
  );
}

export function containerLogRead(flags: readonly string[], ...terms: readonly string[]): string[] {
  const resource = ['resource.type="k8s_container"', 'resource.labels.namespace_name="dispatch"'];
  const filter = [...resource, ...terms].join(" AND ");
  return ["logging", "read", filter, "--project", loggingProject, ...flags];
}

export function accessLogRead(...terms: readonly string[]): string[] {
  return containerLogRead(
    ["--format=value(textPayload)"],
    'textPayload:"msg=\\"dispatch: request\\""',
    ...terms
  );
}

export function requestLine(line: {
  readonly method: string;
  readonly route: string;
  readonly path: string;
  readonly callerKind: string;
  readonly caller: string;
  readonly agent: string;
  readonly status: number;
  readonly elapsed: number;
  readonly bytes: number;
}): string {
  return `time=2026-11-25T09:00:00.000Z level=INFO msg="dispatch: request" method=${line.method} route=${line.route} path=${line.path} caller_kind=${line.callerKind} caller=${line.caller} address=203.0.113.9 peer=10.8.0.12 user_agent=${line.agent} status=${line.status} elapsed_ms=${line.elapsed} bytes=${line.bytes} db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0`;
}

export function times<T>(count: number, value: T): T[] {
  return Array.from({ length: count }, () => value);
}

export const distinct = Array.from({ length: 200 }, (_, index) => 200 - index);

export function secondsOf(time: string): number {
  return Date.parse(time) / 1000;
}
export function stamp(seconds: number): string {
  return new Date(seconds * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

export const anotherSha = "1234567890abcdef1234567890abcdef12345678";

export const announcedMsg =
  'msg="dispatch: every live server process serves one build; announced it"';

export const announcedMsgEscaped = announcedMsg.replaceAll('"', '\\"');

const announcedTerm = `textPayload:"${announcedMsgEscaped}"`;

export const announcementRead = containerLogRead(
  ["--freshness=7d", "--order=desc", "--limit=1", "--format=value(timestamp,textPayload)"],
  announcedTerm
);

export function entryTime(seconds: number, nanoseconds = 0): string {
  const whole = stamp(seconds);
  return nanoseconds === 0
    ? whole
    : `${whole.slice(0, -1)}.${String(nanoseconds).padStart(9, "0")}Z`;
}

export function announcementEntry(seconds: number, commit: string, nanoseconds = 0): string {
  const written = `${stamp(seconds).slice(0, -1)}.${String(Math.floor(nanoseconds / 1e6)).padStart(3, "0")}Z`;
  return `${entryTime(seconds, nanoseconds)}\ttime=${written} level=INFO ${announcedMsg} commit=${commit} seq=31 processes=2`;
}

const refusal =
  "ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views.";

export const logReadRefused: readonly string[] = [`echo '${refusal}' >&2`, "return 1"];
export const logReadRefusedReason = `gcloud logging read failed: ${refusal}`;

export type Announcement = readonly string[] | "refused";

export function announcementAnswer(announcement: Announcement | undefined): string[] {
  return [
    `if [[ "$*" == *'${announcedTerm}'* ]]; then`,
    ...(announcement === "refused"
      ? logReadRefused.map((line) => `  ${line}`)
      : [...(announcement ?? []).map((entry) => `  printf '%s\\n' '${entry}'`), "  return 0"]),
    "fi",
  ];
}
