/** What `priorities-production.test.ts`, `priority-list-production.test.ts` and
 *  `priority-page-production.test.ts` share, the tests of the three looks at production whose
 *  common steps `e2e/acceptance/lib.sh` holds: the commits and the Dispatch every row names, the
 *  inputs every look requires, the stand-in `gh` and the parts of the stand-ins of `curl` and
 *  `gcloud` the files write alike, the answer of the stand-in `gcloud` to a read of a probe's
 *  lines, the bash functions every stand-in runs as, an access log line in either encoding and the
 *  entries Logging makes of a log, the entry of the fleet's announcement and the message it
 *  carries, the `gcloud logging read` a look runs, the line that ends a probe, the reads of what
 *  the stand-ins recorded, and the environment a look runs in. It starts no process; each test
 *  file runs its look itself, through `runBounded`. Each helper that writes takes a directory of
 *  the test file's own `temporaryDirectories`, whose hooks remove it. */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { masked } from "./bounded-subprocess";

/** The directory each look runs from. */
export const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** MERGE_SHA, and the commit production's fleet serves in every row that names none of its own. */
export const mergeSha = "4f1c2b9e8d7a6c5b4a39281706f5e4d3c2b1a090";
export const fleetSha = "9a8b7c6d5e4f30211203f4e5d6c7b8a9f0e1d2c3";
/** DISPATCH_URL in every row: a host no row reaches. */
export const dispatchUrl = "https://dispatch.internal.example";
/** The arguments of `gh` for GitHub's compare of MERGE_SHA with `fleetSha`. */
export const fleetCompare = `api repos/cybermonklabs/legion/compare/${mergeSha}...${fleetSha} --jq .status`;
/** LOGGING_PROJECT in every row, a made-up project. */
const loggingProject = "example-logging-project";

/** The inputs the looks require, the bearer made up. */
export const requiredInputs: Readonly<Record<string, string>> = {
  DISPATCH_URL: dispatchUrl,
  DISPATCH_TOKEN: "not-a-real-bearer",
  MERGE_SHA: mergeSha,
  LOGGING_PROJECT: loggingProject,
};

/** The 16 hex digits of a probe id a row that replays a probe makes up. */
export const nonce = "0123456789abcdef";

/** What one look printed: its exit code and output, and the lines of its stdout but the empty
 *  ones. */
export interface Printed {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly lines: readonly string[];
}

/** What `run`, one look's run, printed. */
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

/** What a row's failure says of a look: its exit code and all it printed. */
export function said({ code, stdout, stderr }: Printed): string {
  return ` The script exited ${code}. Its stdout read:\n${stdout || "(nothing)"}\nIts stderr read:\n${masked(stderr) || "(nothing)"}`;
}

/** The line that ends a probe, and the values it names. */
export const probeLine =
  /^PROBE_ID=([0-9a-f]{40}\/[0-9a-f]{16}) PROBE_AT=(\S+) PROBE_STOPPED=(\S+)$/;
export function probeOf(run: Printed): { id: string; at: string; stopped: string } {
  const match = run.lines.map((line) => probeLine.exec(line)).find((found) => found !== null);
  if (match === undefined) throw new Error(`no PROBE_ID line.${said(run)}`);
  return { id: match[1] ?? "", at: match[2] ?? "", stopped: match[3] ?? "" };
}

/** The environment of one look: the stand-ins `standIns` carries (`standInFunctions`), this
 *  process's HOME and TMPDIR, each of `inputs` but an undefined one, and `label` as
 *  DISPATCH_E2E_CASE, which the script never reads and which tells the cost lines apart. */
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

/** /healthz's answer: its `fleet_commit` is `fleetCommit`, `fleetSha` where that is undefined,
 *  and null where no one build serves. */
export function healthz(fleetCommit: string | null | undefined): string {
  const fleet = fleetCommit === undefined ? fleetSha : fleetCommit;
  return JSON.stringify({ ok: true, commit: fleet, fleet_commit: fleet });
}

/** The head of a stand-in `curl`: it reads its arguments into `out` (-o), `agent` (-A) and `url`,
 *  each local to the call, and skips the value of each other option a look passes with one. */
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

/** A stand-in `gh` that records its arguments in `dir`/gh-calls, runs `before`, and answers
 *  GitHub's compare with `compare`, `ahead` where that is undefined, or fails as a 502 of GitHub's
 *  does where it is `unanswered`. */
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

/** The line of a stand-in `gcloud` that records its arguments in `dir`/gcloud-calls: `call`,
 *  then each argument, each ended by a NUL, which `gcloudCalls` reads back. */
export function gcloudRecord(dir: string): string {
  return `{ printf 'call\\0'; printf '%s\\0' "$@"; } >>'${join(dir, "gcloud-calls")}'`;
}

/** The line of a stand-in `curl` that records the request it was asked for in `dir`/curl-calls:
 *  its User-Agent and its URL, as `curlArguments` read them, which `curlRequests` reads back. */
export function curlRecord(dir: string): string {
  return `printf '%s %s\\n' "$agent" "$url" >>'${join(dir, "curl-calls")}'`;
}

/** The lines of a stand-in `gcloud` that answer a read of a probe's lines, one whose filter names
 *  the User-Agent `<agent>/<probe id>` with `after` after it (`/`, before a form, unless given; the
 *  page's probe names no form) in its textPayload term, with the text of `dir`/`log`,
 *  the entries Logging makes of a log (`loggedEntries`), with that probe id in place of each
 *  `@PROBE@`, and return; the first `lateReads` such reads answer nothing, as a log the lines have
 *  not reached yet does. A read whose filter names no probe goes on past these lines. The probe
 *  id, a commit's 40 hex digits, a slash and 16 hex digits, is read with a glob and not a regular
 *  expression, which would set the script's own BASH_REMATCH. The log is read whole and written
 *  back with the probe id in it, its last newline or the lack of one kept. */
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

/** Writes into `dir`/log what `gcloud logging read --format=json` prints for `log`, the lines a
 *  server wrote (`loggedEntries`), and answers the environment that carries each stand-in of
 *  `bodies`, which is the lines of a bash function: a `BASH_FUNC_<name>%%` variable, the form in
 *  which bash exports a function, so the script's bash imports it and runs it in place of the
 *  program of that name, in the shell that calls it, starting no process. So a body ends with
 *  `return`, never `exit`, which would end the script's own shell, and declares `local` each
 *  variable it sets. Executables of the same names, in `dir`/bin, come first on PATH and only fail,
 *  so a shell that did not import a function reaches nothing past this host. */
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
  writeFileSync(join(dir, "log"), `${loggedEntries(log)}\n`);
  return env;
}

/** What `gcloud logging read --format=json` prints for the entries Logging makes of `lines`, the
 *  lines a server wrote on stderr, in order: a line that is a JSON object is a structured entry,
 *  its `severity` the entry's own and every other member its jsonPayload's, and any other line an
 *  entry whose textPayload is the line. */
export function loggedEntries(lines: readonly string[]): string {
  const entries = lines.map((line) => {
    let written: unknown;
    try {
      written = JSON.parse(line);
    } catch {
      return { textPayload: line };
    }
    if (typeof written !== "object" || written === null || Array.isArray(written)) {
      return { textPayload: line };
    }
    const { severity, ...jsonPayload } = written as Record<string, unknown>;
    return { jsonPayload, severity };
  });
  return JSON.stringify(entries, null, 2);
}

/** The text of a file of `dir`, empty where the file is missing. Any other failure to read it
 *  throws. */
function recordedText(dir: string, name: string): string {
  try {
    return readFileSync(join(dir, name), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}

/** The lines a file of `dir` holds, none where the file is missing. */
export function recorded(dir: string, name: string): string[] {
  return recordedText(dir, name).split("\n").slice(0, -1);
}

/** The arguments of each run of the stand-in `gcloud` of `dir`, as `gcloudRecord` wrote them. */
export function gcloudCalls(dir: string): string[][] {
  return recordedText(dir, "gcloud-calls")
    .split("call\0")
    .slice(1)
    .map((call) => call.split("\0").slice(0, -1));
}

/** Each request the stand-in `curl` of `dir` was asked for, as `curlRecord` wrote it. */
export function curlRequests(dir: string): { agent: string; url: string }[] {
  return recorded(dir, "curl-calls").map((line) => {
    const space = line.indexOf(" ");
    return { agent: line.slice(0, space), url: line.slice(space + 1) };
  });
}

/** The `gcloud` arguments of a look's read of the lines of probe `id`, whose User-Agent starts
 *  `<agent>/<id>/`, in either encoding, from `at` to two hours after it. */
export function probeLogRead(agent: string, id: string, at: string): string[] {
  return accessLogRead(
    `(textPayload:"user_agent=${agent}/${id}/" OR jsonPayload.user_agent:"${agent}/${id}/")`,
    `timestamp>="${at}"`,
    `timestamp<="${stamp(secondsOf(at) + 7200)}"`
  );
}

/** The arguments of the `gcloud logging read` a look runs, with each of `flags`, for the entries of
 *  the container logs in Dispatch's namespace that each of `terms` matches, as `container_log` of
 *  `e2e/acceptance/lib.sh` builds them. */
export function containerLogRead(flags: readonly string[], ...terms: readonly string[]): string[] {
  const resource = ['resource.type="k8s_container"', 'resource.labels.namespace_name="dispatch"'];
  const filter = [...resource, ...terms].join(" AND ");
  return ["logging", "read", filter, "--project", loggingProject, ...flags];
}

/** The arguments of the `gcloud logging read` a look runs for the access log lines that each of
 *  `terms` matches as well, as `access_log` of `e2e/acceptance/lib.sh` builds its filter: the
 *  entries in JSON, of the lines of either encoding. */
export function accessLogRead(...terms: readonly string[]): string[] {
  return containerLogRead(
    ["--format=json"],
    '(textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.message="dispatch: request")',
    ...terms
  );
}

/** The two encodings of an access log line: `text`, as the build before the JSON line wrote it
 *  through slog's text handler and a rollback writes it again (the example of "Access log" in
 *  `packages/envoy/cmd/dispatch/README.md` at that build), and `json`, one JSON object, as the
 *  server writes it now (`logging.NewCloudHandler`). */
export type Encoding = "text" | "json";

/** The lines `lines` builds in `encoding`, or under `both` the lines of a window across a
 *  rollout: each line at an even place in the text encoding, and each at an odd one in JSON. */
export function encoded(
  encoding: Encoding | "both",
  lines: (encoding: Encoding) => string[]
): string[] {
  if (encoding !== "both") return lines(encoding);
  const json = lines("json");
  return lines("text").map((line, index) => (index % 2 === 0 ? line : (json[index] ?? line)));
}

/** The encodings of a log a row reads, each with the label its row names: the text lines of the
 *  build before the JSON line, this build's JSON lines, and a window across the rollout that holds
 *  both (`encoded`). */
export const encodings = [
  ["the text lines of the build before", "text"],
  ["the JSON lines the server writes now", "json"],
  ["a window that holds both", "both"],
] as const;

/** `value` as slog's text handler writes a field's value: quoted, as JSON quotes printable text,
 *  where it is empty or holds a space, a quote, an equals sign or a control character, and as it
 *  is otherwise. */
function textValue(value: string): string {
  return value === "" || /[\s"=\p{Cc}]/u.test(value) ? JSON.stringify(value) : value;
}

/** One access log line as Dispatch's server writes it in `encoding`, `text` unless given, each
 *  member as the request named it (`agent` is its User-Agent). */
export function requestLine(
  line: {
    readonly method: string;
    readonly route: string;
    readonly path: string;
    readonly callerKind: string;
    readonly caller: string;
    readonly agent: string;
    readonly status: number;
    readonly elapsed: number;
    readonly bytes: number;
  },
  encoding: Encoding = "text"
): string {
  if (encoding === "json") {
    return JSON.stringify({
      time: "2026-11-25T09:00:00Z",
      severity: "INFO",
      message: "dispatch: request",
      method: line.method,
      route: line.route,
      path: line.path,
      caller_kind: line.callerKind,
      caller: line.caller,
      host: new URL(dispatchUrl).host,
      address: "203.0.113.9",
      peer: "10.8.0.12",
      user_agent: line.agent,
      status: line.status,
      elapsed_ms: line.elapsed,
      bytes: line.bytes,
      db_ms: 6,
      db_calls: 4,
      db_wait_ms: 0,
      roster_wait_ms: 0,
    });
  }
  return `time=2026-11-25T09:00:00.000Z level=INFO msg="dispatch: request" method=${line.method} route=${line.route} path=${line.path} caller_kind=${line.callerKind} caller=${textValue(line.caller)} address=203.0.113.9 peer=10.8.0.12 user_agent=${textValue(line.agent)} status=${line.status} elapsed_ms=${line.elapsed} bytes=${line.bytes} db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0`;
}

/** `count` of `value`. */
export function times<T>(count: number, value: T): T[] {
  return Array.from({ length: count }, () => value);
}

/** 200 distinct times from 200 down to 1 ms: their p90, the 180th in ascending order, is 180. */
export const distinct = Array.from({ length: 200 }, (_, index) => 200 - index);

/** The epoch seconds of a time as a look prints one, and the reverse. */
export function secondsOf(time: string): number {
  return Date.parse(time) / 1000;
}
export function stamp(seconds: number): string {
  return new Date(seconds * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

/** A commit that is not the fleet's. */
export const anotherSha = "1234567890abcdef1234567890abcdef12345678";

/** The message Dispatch's server writes once, when every live server process serves one build
 *  (`packages/envoy/internal/dispatch/startup/started.go`), as slog's text handler writes it. */
export const announcedMsg =
  'msg="dispatch: every live server process serves one build; announced it"';

/** That message with each of its quotes escaped: as a term of a Logging filter holds it, and as
 *  the quoted text of another line's field does. */
export const announcedMsgEscaped = announcedMsg.replaceAll('"', '\\"');

/** The term of the Logging filter a look reads the newest such line with. */
const announcedTerm = `textPayload:"${announcedMsgEscaped}"`;

/** The arguments of the `gcloud logging read` a look runs for the newest such line of the 7 days
 *  before now: the entry's own time, then its line. */
export const announcementRead = containerLogRead(
  ["--freshness=7d", "--order=desc", "--limit=1", "--format=value(timestamp,textPayload)"],
  announcedTerm
);

/** The time of a log entry as Logging writes it: the whole second `seconds` after the epoch, and
 *  the fraction of a second `nanoseconds` after it where that is not 0. */
export function entryTime(seconds: number, nanoseconds = 0): string {
  const whole = stamp(seconds);
  return nanoseconds === 0
    ? whole
    : `${whole.slice(0, -1)}.${String(nanoseconds).padStart(9, "0")}Z`;
}

/** One entry of the read of the fleet's announcement as gcloud prints it: the entry's own time
 *  (`entryTime`), a tab, and the line as the server writes it through slog's text handler, whose
 *  own time holds the milliseconds of the entry's and whose `commit` field names `commit`. */
export function announcementEntry(seconds: number, commit: string, nanoseconds = 0): string {
  const written = `${stamp(seconds).slice(0, -1)}.${String(Math.floor(nanoseconds / 1e6)).padStart(3, "0")}Z`;
  return `${entryTime(seconds, nanoseconds)}\ttime=${written} level=INFO ${announcedMsg} commit=${commit} seq=31 processes=2`;
}

/** What a `gcloud logging read` over logs the look's account may not read prints on stderr. */
const refusal =
  "ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views.";

/** The lines of a stand-in `gcloud` whose `logging read` is refused, and the reason the look then
 *  prints. */
export const logReadRefused: readonly string[] = [`echo '${refusal}' >&2`, "return 1"];
export const logReadRefusedReason = `gcloud logging read failed: ${refusal}`;

/** What `gcloud logging read` answers the read of the fleet's announcement in one row: the
 *  entries it prints (`announcementEntry`), none where a row names none, or `refused` where that
 *  read fails as a refused read does. */
export type Announcement = readonly string[] | "refused";

/** The lines of a stand-in `gcloud` that answer the read of the fleet's announcement with
 *  `announcement` and return, so no row's count of the reads after it holds that one. */
export function announcementAnswer(announcement: Announcement | undefined): string[] {
  return [
    `if [[ "$*" == *'${announcedTerm}'* ]]; then`,
    ...(announcement === "refused"
      ? logReadRefused.map((line) => `  ${line}`)
      : [...(announcement ?? []).map((entry) => `  printf '%s\\n' '${entry}'`), "  return 0"]),
    "fi",
  ];
}
