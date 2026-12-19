/** `bun packages/dispatch/e2e/referenced-by-reading.ts`: how long the first page of an issue's
 * Referenced by list takes the server that answers it, read from that server's own access log.
 *
 *    bun packages/dispatch/e2e/referenced-by-reading.ts <address> <KEY>... [--warmups <n>] \
 *      [--reads <n>] [--login <login> | --production-token] [--withheld-project <KEY>]... \
 *      [--log-wait <seconds>] -- <access-log command>...
 *
 * `<address>` is the Dispatch read (a preview's Service address, or production's). The
 * credential is a person's on a preview, `--login <login>` (`reader` when neither is named),
 * signed in by the preview's development sign-in (`/auth/_dev/signin?login=<login>`), or with
 * `--production-token` the token of this pod, read from the file `DISPATCH_TOKEN_FILE` names and
 * sent only to `DISPATCH_URL`, whose origin `<address>` must be; the token is never printed. Each
 * `--withheld-project` names a project the reader may not read: the rows of its sources are no
 * rows of the reader's list, whether today's whole read answers them or not, and the count of the
 * list of one of its issues is read once as the reader, which must answer 404, as the paged reads
 * answer an issue of a project their reader may not read (an issue read by its key answers alike
 * for every person). After
 * `--` comes the command that prints the server's access log, which the script starts before its
 * first read and stops after its last once every read's line has come or `--log-wait` seconds
 * (60) have passed: on a preview `kubectl -n <namespace> logs pod/<the preview's pod>`, on
 * production `kubectl -n <namespace> logs deploy/<deployment> --all-pods=true --all-containers=true
 * -f`. While a
 * read's line has not come and the command has ended, as one that prints the log once ends, or a
 * follow whose stream dropped, it runs the command again a second later, and a line it prints
 * again is read once.
 * Each line the command prints is read whole or skipped: a request line (`msg="dispatch:
 * request"`), with or without the `[pod/<pod>/<container>]` prefix `--all-pods` writes, and every
 * other line, another message's or another container's.
 *
 * For each issue: `--warmups` (5) warm-up reads, then `--reads` (30) timed reads, of the first
 * page of today's header (`GET /api/v1/reference-rows?surface=header`, alone, as that header sends
 * no count read), then the same of the new page's Details (`surface=details`, each sent at the
 * same time as its count read, `GET /api/v1/reference-row-count`, as the new page sends them),
 * each page with the kinds the page draws (`drawnKinds()`) and `Dispatch-Trees: 1`; then today's
 * whole read, `GET /api/v1/references?to=dispatch://<KEY>` with `Dispatch-Trees: 1`, as many
 * times. Every read carries a user agent of its own, `referenced-by-reading/<run> <route>
 * <surface> <KEY> #<n>` (the warm-ups numbered up to 0, the timed reads from 1), and is matched to
 * the one access-log line that carries it, since a line's `path` holds no query string and other
 * readers send the same routes. One more count read, `#probe`, is sent before them, and the
 * reading starts only once its line has come.
 *
 * It prints, for each issue and surface, `FIRST-PAGE <KEY> <surface> median=<ms> p90=<ms>
 * max=<ms> ...` over the timed reads' `elapsed_ms`, with how many answered 200 and how many hold
 * the surface's first 20 rows of today's whole answer (its rows as `ReferencedBy.tsx` takes them:
 * the edges it draws, without the issue's own conversation on `details`, source by source, less
 * the rows of a withheld project), read by the same reader in the same run, with their sources and
 * `more`; a line `SLOW <KEY> <surface> #<n> elapsed_ms=<ms>` for each timed read above 200 ms; for
 * each issue `COUNT-READ <KEY> median=<ms> p90=<ms> max=<ms>` over the timed count reads, and
 * `COUNT-READ-OVER-200 <KEY> p90=<ms>` where that p90 is over 200 ms; `WHOLE-READ <KEY> ...` for
 * today's whole read; and a last line `REFERENCED-BY-READING <json>` with every figure and every
 * read's
 * line. Figures are the median, the 90th percentile by nearest rank (the 27th of 30) and the
 * maximum.
 *
 * It exits 0 when every read matched its one line, answered 200 and, for a page or a count, held
 * what today's whole answer gives; 1 otherwise, each such read named on a line of its own
 * (`UNMATCHED`, `FAILED`, `ROWS-NOT-AS-WHOLE`, `COUNT-NOT-AS-WHOLE`, `WITHHELD-READ`); 2 on a usage
 * error. */
import { parseArgs } from "node:util";

import type { GraphEdge } from "../web/src/api/types";
import { drawnKinds, drawsEdge } from "../web/src/features/refs/referenced-by-kinds";
import {
  citesFromIssueConversation,
  edgesBySource,
  sourceKey,
} from "../web/src/features/refs/referenced-by-sources";
import { issueProject } from "../web/src/lib/issue-key";
import { median } from "./shard-split";

/** The access log's message of a served request. Matched whole: the previous-shared-token
 *  warning's message starts with the same words. */
const ACCESS_LOG_MESSAGE = "dispatch: request";

/** The rows the dashboard draws of a list at a time, and asks a page for. */
const FIRST_PAGE_ROWS = 20;

/** The time a read above which is named. */
const SLOW_MS = 200;

/** The p90 of the count read above which the record says so: the read that gives Show more its
 *  number is held to 200 ms, as the first page is. */
const COUNT_READ_LIMIT_MS = 200;

/** How many bytes of a user agent the access log keeps (`accesslog.fieldBytes`). */
const USER_AGENT_BYTES = 256;

export type Surface = "header" | "details";
const SURFACES: readonly Surface[] = ["header", "details"];

/** The route a read sends, by its last path segment. */
type Route = "reference-rows" | "reference-row-count" | "references";

/** A request line of Dispatch's access log: the fields a reading reads, and the pod and container
 *  of its prefix where the log writer wrote one. */
export interface AccessLogLine {
  readonly pod?: string;
  readonly container?: string;
  readonly time: string;
  readonly method: string;
  readonly route: string;
  readonly path: string;
  readonly user_agent: string;
  readonly status: number;
  readonly elapsed_ms: number;
  readonly bytes: number;
  readonly db_ms: number;
  readonly db_calls: number;
  readonly db_wait_ms: number;
  readonly roster_wait_ms: number;
}

const TEXT_FIELDS = ["time", "method", "route", "path", "user_agent"] as const;
const NUMBER_FIELDS = [
  "status",
  "elapsed_ms",
  "bytes",
  "db_ms",
  "db_calls",
  "db_wait_ms",
  "roster_wait_ms",
] as const;

/** `kubectl logs --prefix`' prefix, which `--all-pods` and `--all-containers` write. */
const POD_PREFIX = /^\[pod\/([^/\]]+)\/([^\]]+)\] /;

/** The end of the Go-quoted value that opens at `open`, a `"`: the index of its closing quote, or
 *  -1 where the line ends first. */
function quotedEnd(text: string, open: number): number {
  for (let at = open + 1; at < text.length; at++) {
    if (text[at] === "\\") at++;
    else if (text[at] === '"') return at;
  }
  return -1;
}

const SIMPLE_ESCAPES: Record<string, number> = {
  '"': 0x22,
  "'": 0x27,
  "\\": 0x5c,
  a: 0x07,
  b: 0x08,
  f: 0x0c,
  n: 0x0a,
  r: 0x0d,
  t: 0x09,
  v: 0x0b,
};

/** The hex digits of each of Go's hex escapes: a byte, and a code point of 4 or 8 digits. */
const HEX_ESCAPES: Record<string, number> = { U: 8, u: 4, x: 2 };

/** `inner`, the text between the quotes of a value slog's text handler quoted with Go's
 *  `strconv.Quote`, read back: undefined where an escape is none Go writes. A `\x` escape is a
 *  byte, so the text is read as bytes and decoded once at the end. */
function unquote(inner: string): string | undefined {
  if (!inner.includes("\\")) return inner;
  const encoder = new TextEncoder();
  const bytes: number[] = [];
  let at = 0;
  while (at < inner.length) {
    const slash = inner.indexOf("\\", at);
    const plain = slash < 0 ? inner.slice(at) : inner.slice(at, slash);
    bytes.push(...encoder.encode(plain));
    if (slash < 0) break;
    const escaped = inner[slash + 1] ?? "";
    const simple = SIMPLE_ESCAPES[escaped];
    const hex = HEX_ESCAPES[escaped];
    if (simple !== undefined) {
      bytes.push(simple);
      at = slash + 2;
    } else if (hex !== undefined) {
      const digits = inner.slice(slash + 2, slash + 2 + hex);
      if (!/^[0-9a-fA-F]+$/.test(digits) || digits.length !== hex) return undefined;
      const value = Number.parseInt(digits, 16);
      if (escaped === "x") bytes.push(value);
      else if (value > 0x10ffff) return undefined;
      else bytes.push(...encoder.encode(String.fromCodePoint(value)));
      at = slash + 2 + hex;
    } else if (/^[0-7]{3}$/.test(inner.slice(slash + 1, slash + 4))) {
      bytes.push(Number.parseInt(inner.slice(slash + 1, slash + 4), 8));
      at = slash + 4;
    } else {
      return undefined;
    }
  }
  return new TextDecoder().decode(Uint8Array.from(bytes));
}

/** The `key=value` fields of a line slog's text handler wrote, each value bare or Go-quoted (a
 *  value that holds a space, a quote or an `=`, or none at all); undefined where the text is no
 *  such line. */
function logfmtFields(text: string): Map<string, string> | undefined {
  const fields = new Map<string, string>();
  let at = 0;
  while (at < text.length) {
    if (text[at] === " ") {
      at++;
      continue;
    }
    const equals = text.indexOf("=", at);
    const key = equals < 0 ? "" : text.slice(at, equals);
    if (key === "" || key.includes(" ")) return undefined;
    let value: string | undefined;
    if (text[equals + 1] === '"') {
      const end = quotedEnd(text, equals + 1);
      if (end < 0) return undefined;
      value = unquote(text.slice(equals + 2, end));
      at = end + 1;
    } else {
      const end = text.indexOf(" ", equals + 1);
      value = text.slice(equals + 1, end < 0 ? text.length : end);
      at = end < 0 ? text.length : end;
    }
    if (value === undefined) return undefined;
    if (!fields.has(key)) fields.set(key, value);
  }
  return fields;
}

/** The request line `line` holds, or undefined for any other line: another message's, another
 *  container's (a JSON line of the database proxy), or one that is no line of slog's text handler.
 *  A prefix before the line's `time=` is read as the pod and container it names where it is
 *  `kubectl logs --prefix`', and passed over where it is any other. */
export function parseAccessLogLine(line: string): AccessLogLine | undefined {
  const prefix = POD_PREFIX.exec(line);
  const rest = (prefix === null ? line : line.slice(prefix[0].length)).trimEnd();
  const start = rest.startsWith("time=") ? 0 : rest.indexOf(" time=");
  if (start < 0) return undefined;
  const fields = logfmtFields(start === 0 ? rest : rest.slice(start + 1));
  if (fields?.get("msg") !== ACCESS_LOG_MESSAGE) return undefined;
  const read: Record<string, string | number> = {};
  if (prefix !== null) {
    read.pod = prefix[1] as string;
    read.container = prefix[2] as string;
  }
  for (const field of TEXT_FIELDS) {
    const value = fields.get(field);
    if (value === undefined) return undefined;
    read[field] = value;
  }
  for (const field of NUMBER_FIELDS) {
    const value = fields.get(field);
    if (value === undefined || !/^-?[0-9]+$/.test(value)) return undefined;
    read[field] = Number(value);
  }
  return read as unknown as AccessLogLine;
}

/** The request lines by their user agent, each agent's in the order they came. */
export function linesByUserAgent(lines: Iterable<AccessLogLine>): Map<string, AccessLogLine[]> {
  const byAgent = new Map<string, AccessLogLine[]>();
  for (const line of lines) {
    const held = byAgent.get(line.user_agent);
    if (held === undefined) byAgent.set(line.user_agent, [line]);
    else held.push(line);
  }
  return byAgent;
}

export interface Figures {
  readonly median: number;
  readonly p90: number;
  readonly max: number;
}

/** The median, the 90th percentile by nearest rank and the maximum of `values`, as the record of
 *  today's read figures them (the 27th of 30 sorted values is the p90); undefined for none. */
export function figures(values: readonly number[]): Figures | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  return {
    max: sorted.at(-1) as number,
    median: median(sorted),
    p90: sorted[Math.ceil((9 * sorted.length) / 10) - 1] as number,
  };
}

/** The user agent of one read, by which the script finds its access-log line. */
export function readUserAgent(
  run: string,
  route: Route,
  surface: Surface | "whole",
  key: string,
  n: number | "probe"
): string {
  return `referenced-by-reading/${run} ${route} ${surface} ${key} #${n}`;
}

/** `edges` as a list of graph edges, each with the kind, the node kind and the node id the reading
 *  reads; it throws, naming what it lacks, where `edges` is none. */
function readEdges(edges: unknown, what: string): GraphEdge[] {
  if (!Array.isArray(edges)) throw new Error(`${what} is no list of edges`);
  for (const [index, edge] of edges.entries()) {
    const node: unknown =
      typeof edge === "object" && edge !== null && "node" in edge ? edge.node : undefined;
    if (
      !(
        typeof edge === "object" &&
        edge !== null &&
        "kind" in edge &&
        typeof edge.kind === "string"
      ) ||
      !(
        typeof node === "object" &&
        node !== null &&
        "kind" in node &&
        typeof node.kind === "string"
      ) ||
      !("id" in node && typeof node.id === "string")
    ) {
      throw new Error(`${what}'s edge ${index} has no kind, node kind or node id`);
    }
  }
  return edges as GraphEdge[];
}

/** The edges of an answer of `GET /api/v1/references`, newest first as the server orders them; a
 *  null list is none. It throws where the answer is none. */
export function parseReferencesAnswer(body: unknown): GraphEdge[] {
  if (typeof body !== "object" || body === null || !("edges" in body)) {
    throw new Error("the answer holds no edges");
  }
  return body.edges === null ? [] : readEdges(body.edges, "the answer");
}

const DRAWN = drawnKinds();

/** The project of the source `edge` is a link from: its node's project, else its issue's, else
 *  none (`-`), as a person's or a session's node has none. */
export function sourceProject(edge: GraphEdge): string {
  return (
    edge.node.project ??
    (edge.node.issue_key === undefined ? "-" : issueProject(edge.node.issue_key))
  );
}

/** The rows `surface` draws of the issue `issueKey`'s list from `edges`, today's whole answer, as
 *  `ReferencedBy.tsx` draws them: the edges whose kind and node kind it draws (`drawsEdge`), on
 *  `details` without those of the issue's own asks, comments and messages (`listedEdges` with
 *  `page`), source by source (`groupBySource`), each source in the place of its first edge; and
 *  none of a source of a project in `withheld`, which the reader may not read. */
export function surfaceRows<E extends GraphEdge>(
  edges: readonly E[],
  issueKey: string,
  surface: Surface,
  withheld: ReadonlySet<string> = new Set()
): E[] {
  const drawn = edges.filter((edge) => drawsEdge(edge) && !withheld.has(sourceProject(edge)));
  const listed =
    surface === "details"
      ? drawn.filter((edge) => !citesFromIssueConversation(edge, issueKey))
      : drawn;
  return [...edgesBySource(listed).values()].flatMap((group) => group.edges);
}

/** One source a page holds rows of, as the page read answers it in `sources`. */
export interface PageSource {
  readonly key: string;
  readonly nodes: number;
}

/** What the first page of `limit` rows of a surface whose rows are `rows` answers: its rows, each
 *  source it holds rows of in the order of its first row there, with the distinct citing nodes of
 *  all of that source's rows, whether rows follow it, and how many rows the surface holds. */
export function expectedFirstPage<E extends GraphEdge>(
  rows: readonly E[],
  limit: number
): { items: E[]; sources: PageSource[]; more: boolean; count: number } {
  const groups = edgesBySource(rows);
  const items = rows.slice(0, limit);
  const sources = [...new Set(items.map(sourceKey))].map((key) => ({
    key,
    nodes: groups.get(key)?.nodes.size ?? 0,
  }));
  return { count: rows.length, items, more: rows.length > limit, sources };
}

/** `value` as JSON with each object's keys sorted, so two answers that hold the same fields
 *  compare equal whatever order their writer wrote them in. */
function canonical(value: unknown): string {
  return JSON.stringify(value, (_, held: unknown) =>
    held !== null && typeof held === "object" && !Array.isArray(held)
      ? Object.fromEntries(Object.entries(held).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : held
  );
}

/** A first page as it is compared: its rows, sources and `more` as one text, and its rows'
 *  labels (`<edge kind>:<node kind>:<node id>`), by which a difference is named. */
interface PageShape {
  readonly shape: string;
  readonly labels: readonly string[];
}

function pageShape(items: readonly GraphEdge[], sources: unknown, more: boolean): PageShape {
  return {
    labels: items.map((edge) => `${edge.kind}:${edge.node.kind}:${edge.node.id}`),
    shape: canonical({ items, more, sources }),
  };
}

class UsageError extends Error {}

/** The preview person the reading signs in as where the command names no credential: a person on
 *  no access list of the preview's private stand-in project (`preview-links-seed.ts`). */
export const DEFAULT_READER = "reader";

const USAGE = `usage: bun packages/dispatch/e2e/referenced-by-reading.ts <address> <KEY>... \\
         [--warmups <n>] [--reads <n>] [--login <login> | --production-token] \\
         [--withheld-project <KEY>]... [--log-wait <seconds>] -- <access-log command>...
  --warmups <n>        warm-up reads of each surface and of today's whole read (default 5)
  --reads <n>          timed reads of each (default 30)
  --login <login>      read as the person a preview's development sign-in signs in
                       (default ${DEFAULT_READER})
  --production-token   read with this pod's token: DISPATCH_TOKEN_FILE, sent only to
                       DISPATCH_URL, whose origin <address> must be
  --withheld-project <KEY>
                       a project the reader may not read, whose sources' rows are no rows of
                       the reader's lists (repeatable)
  --log-wait <seconds> how long to wait for the probe's access-log line, and for each read's
                       after the last read (default 60)
  -- <command>...      prints the server's access log: started before the first read, and run
                       again while a read's line has not come and it has ended, so a command
                       that prints the log once serves as one that follows it does:
                       kubectl -n <namespace> logs pod/<the preview's pod>, or
                       kubectl -n <namespace> logs deploy/<deployment> --all-pods=true --all-containers=true -f`;

interface Options {
  readonly base: URL;
  readonly keys: readonly string[];
  readonly warmups: number;
  readonly reads: number;
  readonly login?: string;
  readonly withheld: ReadonlySet<string>;
  readonly logWaitMs: number;
  readonly logCommand: readonly string[];
}

/** Whether `key` is a Dispatch issue key as the scripts read one. */
export function isIssueKey(key: string): boolean {
  return /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(key);
}

/** Compact UTC timestamp for one run of a script, safe in document names and user agents. */
export function runStamp(now = new Date()): string {
  return now
    .toISOString()
    .replace(/[-:]/g, "")
    .replace(/\.[0-9]+Z$/, "Z");
}

/** The refusal's error code from a response body, never the rest of the body, which can quote
 *  what was read or written. */
export function refusalCode(body: string): string | undefined {
  return /"code"\s*:\s*"([A-Z_]+)"/.exec(body)?.[1];
}

/** Signs `login` in through a preview's development sign-in and answers the `dsession=` cookie. */
export async function devSignInCookie(base: URL, login: string): Promise<string> {
  const url = new URL("/auth/_dev/signin", base);
  url.searchParams.set("login", login);
  url.searchParams.set("next", "/");
  const response = await fetch(url, { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .map((line) => line.split(";")[0] ?? "")
    .find((pair) => pair.startsWith("dsession="));
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`the development sign-in of ${login} answered ${response.status}`);
  }
  return cookie;
}

function count(flag: string, raw: string | undefined, fallback: number, least: number): number {
  if (raw === undefined) return fallback;
  const value = Number(raw);
  if (!Number.isInteger(value) || value < least) {
    throw new UsageError(`${flag} is a whole number of at least ${least}, not ${raw}`);
  }
  return value;
}

/** The flags and positionals before `--`, as `parseArgs` reads them; a refusal is a usage
 *  error. */
function readArgs(args: string[]) {
  try {
    return parseArgs({
      allowPositionals: true,
      args,
      options: {
        help: { short: "h", type: "boolean" },
        login: { type: "string" },
        "log-wait": { type: "string" },
        "production-token": { type: "boolean" },
        reads: { type: "string" },
        warmups: { type: "string" },
        "withheld-project": { multiple: true, type: "string" },
      },
      strict: true,
    });
  } catch (error) {
    throw new UsageError(error instanceof Error ? error.message : String(error));
  }
}

function parseOptions(argv: readonly string[]): Options | "help" {
  const split = argv.indexOf("--");
  const { positionals, values } = readArgs(split < 0 ? [...argv] : argv.slice(0, split));
  if (values.help) return "help";
  const [address, ...keys] = positionals;
  if (address === undefined || keys.length === 0)
    throw new UsageError("name the address and each issue");
  let base: URL;
  try {
    base = new URL(address);
  } catch {
    throw new UsageError(`${address} is no address`);
  }
  for (const key of keys) {
    if (!isIssueKey(key)) throw new UsageError(`${key} is no issue key`);
  }
  if (new Set(keys).size !== keys.length) throw new UsageError("name each issue once");
  if (values.login !== undefined && values["production-token"] === true) {
    throw new UsageError("name one credential: --login <login> or --production-token");
  }
  const withheld = values["withheld-project"] ?? [];
  for (const project of withheld) {
    if (!/^[A-Z][A-Z0-9]*$/.test(project)) throw new UsageError(`${project} is no project key`);
  }
  const logCommand = split < 0 ? [] : argv.slice(split + 1);
  if (logCommand.length === 0) throw new UsageError("name the access-log command after --");
  return {
    base,
    keys,
    logCommand,
    logWaitMs: count("--log-wait", values["log-wait"], 60, 1) * 1000,
    login: values["production-token"] === true ? undefined : (values.login ?? DEFAULT_READER),
    reads: count("--reads", values.reads, 30, 1),
    warmups: count("--warmups", values.warmups, 5, 0),
    withheld: new Set(withheld),
  };
}

/** The headers that carry the reader's credential: a person's session cookie from a preview's
 *  development sign-in, or this pod's token, which goes to `DISPATCH_URL`'s origin alone. */
async function credentialHeaders(options: Options): Promise<Record<string, string>> {
  if (options.login !== undefined) {
    return { Cookie: await devSignInCookie(options.base, options.login) };
  }
  const production = process.env.DISPATCH_URL ?? "";
  const tokenFile = process.env.DISPATCH_TOKEN_FILE ?? "";
  if (production === "" || tokenFile === "") {
    throw new UsageError("--production-token reads DISPATCH_URL and DISPATCH_TOKEN_FILE: set both");
  }
  if (new URL(production).origin !== options.base.origin) {
    throw new UsageError(
      `--production-token sends the token to DISPATCH_URL alone, not to ${options.base.origin}`
    );
  }
  return { Authorization: `Bearer ${(await Bun.file(tokenFile).text()).trim()}` };
}

/** How long after the access-log command ended it is run again while a line is owed. */
const LOG_AGAIN_MS = 1000;

/** One run of the access-log command: its process, the reading of its output, and whether that
 *  output has ended. */
interface LogRun {
  readonly process: Bun.Subprocess<"ignore", "pipe", "inherit">;
  readonly pumped: Promise<void>;
  readonly output: { ended: boolean };
}

/** The access log, as the command that prints it prints it: the request lines of this run's reads
 *  by their user agent, kept as they come, each line once however often the command prints it. */
class AccessLogFollower {
  private readonly lines = new Map<string, AccessLogLine[]>();
  private readonly seen = new Set<string>();
  private run: LogRun;
  private wake: (() => void) | undefined;

  constructor(
    private readonly command: readonly string[],
    private readonly prefix: string
  ) {
    this.run = this.start();
  }

  private start(): LogRun {
    const process = Bun.spawn([...this.command], {
      stderr: "inherit",
      stdin: "ignore",
      stdout: "pipe",
    });
    const output = { ended: false };
    return { output, process, pumped: this.pump(process, output) };
  }

  private async pump(process: LogRun["process"], output: LogRun["output"]): Promise<void> {
    const decoder = new TextDecoder();
    let partial = "";
    const reader = process.stdout.getReader();
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      const lines = (partial + decoder.decode(value, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) this.see(line);
    }
    this.see(partial + decoder.decode());
    output.ended = true;
    this.wake?.();
  }

  private see(line: string): void {
    // Production's log holds every reader's lines: only a line of this run's is read whole, and a
    // line a command run again prints again is read once.
    if (!line.includes(this.prefix) || this.seen.has(line)) return;
    this.seen.add(line);
    const read = parseAccessLogLine(line);
    if (read === undefined || !read.user_agent.startsWith(this.prefix)) return;
    const held = this.lines.get(read.user_agent);
    if (held === undefined) this.lines.set(read.user_agent, [read]);
    else held.push(read);
    this.wake?.();
  }

  linesOf(agent: string): readonly AccessLogLine[] {
    return this.lines.get(agent) ?? [];
  }

  /** Waits until each of `agents` has a line or `until` (a time) passes, running the command
   *  again, `LOG_AGAIN_MS` after it ends, while a line is owed. */
  async waitFor(agents: readonly string[], until: number): Promise<void> {
    while (Date.now() < until && agents.some((agent) => !this.lines.has(agent))) {
      if (this.run.output.ended) {
        await Bun.sleep(Math.min(LOG_AGAIN_MS, Math.max(0, until - Date.now())));
        await this.run.pumped;
        this.run = this.start();
        continue;
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      const timer = setTimeout(resolve, Math.max(0, until - Date.now()));
      this.wake = resolve;
      await promise;
      clearTimeout(timer);
      this.wake = undefined;
    }
  }

  async stop(): Promise<void> {
    if (!this.run.output.ended) this.run.process.kill();
    await this.run.process.exited;
    await this.run.pumped;
  }
}

/** One read the script sent, and what its answer held. */
interface Read {
  readonly agent: string;
  readonly key: string;
  readonly route: Route;
  readonly surface: Surface | "whole";
  readonly n: number;
  status?: number;
  error?: string;
  page?: PageShape;
  count?: number;
}

/** What today's whole answers of one issue give each surface: the first page of each distinct
 *  answer, and the number of rows the surface holds. */
interface WholeShapes {
  readonly pages: Record<Surface, Map<string, PageShape>>;
  readonly counts: Record<Surface, Set<number>>;
  /** An issue of each withheld project whose rows the whole answer held, which the reader is
   *  asked for once to show that it may not read the project. */
  readonly withheldIssues: Map<string, string>;
}

async function send(
  options: Options,
  credential: Record<string, string>,
  read: Read,
  params: URLSearchParams,
  take: (body: unknown) => void
): Promise<void> {
  const url = new URL(`/api/v1/${read.route}?${params}`, options.base);
  try {
    const response = await fetch(url, {
      headers: { ...credential, "Dispatch-Trees": "1", "User-Agent": read.agent },
    });
    read.status = response.status;
    const text = await response.text();
    if (response.status !== 200) {
      // The refusal's code, never the rest of its body, which can quote what was read.
      const code = refusalCode(text);
      read.error =
        code === undefined ? `answered ${response.status}` : `answered ${response.status} ${code}`;
      return;
    }
    take(JSON.parse(text));
  } catch (error) {
    read.error = error instanceof Error ? error.message : String(error);
  }
}

/** The query of a page's read and of its count's: the issue, the surface and the kinds the page
 *  draws, and for a page its first `FIRST_PAGE_ROWS` rows. */
function listParams(key: string, surface: Surface, page: boolean): URLSearchParams {
  const params = new URLSearchParams({ surface, to: `dispatch://${key}` });
  for (const kind of DRAWN.edgeKinds) params.append("kind", kind);
  for (const kind of DRAWN.nodeKinds) params.append("node_kind", kind);
  if (page) {
    params.set("limit", String(FIRST_PAGE_ROWS));
    params.set("offset", "0");
  }
  return params;
}

function takePage(read: Read): (body: unknown) => void {
  return (body) => {
    if (
      typeof body !== "object" ||
      body === null ||
      !("items" in body) ||
      !("sources" in body && Array.isArray(body.sources)) ||
      !("more" in body && typeof body.more === "boolean")
    ) {
      throw new Error("the page holds no items, sources or more");
    }
    read.page = pageShape(readEdges(body.items, "the page"), body.sources, body.more);
  };
}

function takeCount(read: Read): (body: unknown) => void {
  return (body) => {
    if (
      typeof body !== "object" ||
      body === null ||
      !("count" in body) ||
      typeof body.count !== "number" ||
      !Number.isInteger(body.count)
    ) {
      throw new Error("the count holds no count");
    }
    read.count = body.count;
  };
}

function takeWhole(
  key: string,
  whole: WholeShapes,
  withheld: ReadonlySet<string>
): (body: unknown) => void {
  return (body) => {
    const edges = parseReferencesAnswer(body);
    for (const edge of edges) {
      const project = sourceProject(edge);
      if (withheld.has(project) && edge.node.issue_key !== undefined) {
        whole.withheldIssues.set(project, edge.node.issue_key);
      }
    }
    for (const surface of SURFACES) {
      const page = expectedFirstPage(surfaceRows(edges, key, surface, withheld), FIRST_PAGE_ROWS);
      const shape = pageShape(page.items, page.sources, page.more);
      whole.pages[surface].set(shape.shape, shape);
      whole.counts[surface].add(page.count);
    }
  };
}

/** The numbers of one surface's reads: the warm-ups up to 0, then the timed ones from 1. */
function readNumbers(options: Options): number[] {
  return Array.from(
    { length: options.warmups + options.reads },
    (_, index) => index + 1 - options.warmups
  );
}

async function readIssue(
  options: Options,
  credential: Record<string, string>,
  run: string,
  key: string
): Promise<{ reads: Read[]; whole: WholeShapes }> {
  const reads: Read[] = [];
  const whole: WholeShapes = {
    counts: { details: new Set(), header: new Set() },
    pages: { details: new Map(), header: new Map() },
    withheldIssues: new Map(),
  };
  const make = (route: Route, surface: Surface | "whole", n: number): Read => {
    const read: Read = {
      agent: readUserAgent(run, route, surface, key, n),
      key,
      n,
      route,
      surface,
    };
    reads.push(read);
    return read;
  };
  console.error(`referenced-by-reading: ${key} header`);
  for (const n of readNumbers(options)) {
    const page = make("reference-rows", "header", n);
    await send(options, credential, page, listParams(key, "header", true), takePage(page));
  }
  console.error(`referenced-by-reading: ${key} details, beside its count`);
  for (const n of readNumbers(options)) {
    const page = make("reference-rows", "details", n);
    const count = make("reference-row-count", "details", n);
    await Promise.all([
      send(options, credential, page, listParams(key, "details", true), takePage(page)),
      send(options, credential, count, listParams(key, "details", false), takeCount(count)),
    ]);
  }
  console.error(`referenced-by-reading: ${key} today's whole read`);
  for (const n of readNumbers(options)) {
    const read = make("references", "whole", n);
    await send(
      options,
      credential,
      read,
      new URLSearchParams({ to: `dispatch://${key}` }),
      takeWhole(key, whole, options.withheld)
    );
  }
  return { reads, whole };
}

function figureWords(values: readonly number[]): string {
  const held = figures(values);
  return held === undefined
    ? "median=none p90=none max=none"
    : `median=${held.median} p90=${held.p90} max=${held.max}`;
}

/** Where `page` first differs from `whole`, as a line names it. */
function difference(page: PageShape, whole: PageShape | undefined): string {
  if (whole === undefined) return "no whole answer to compare";
  const at = page.labels.findIndex((label, index) => label !== whole.labels[index]);
  if (at >= 0) return `at=${at} page=${page.labels[at]} whole=${whole.labels[at] ?? "none"}`;
  if (page.labels.length !== whole.labels.length) {
    return `rows=${page.labels.length} whole_rows=${whole.labels.length}`;
  }
  return "same rows, other fields, sources or more";
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options;
  let credential: Record<string, string>;
  try {
    const parsed = parseOptions(argv);
    if (parsed === "help") {
      console.log(USAGE);
      return 0;
    }
    options = parsed;
    credential = await credentialHeaders(options);
  } catch (error) {
    if (error instanceof UsageError) {
      console.error(`referenced-by-reading: ${error.message}\n${USAGE}`);
      return 2;
    }
    console.error(
      `referenced-by-reading: ${error instanceof Error ? error.message : String(error)}`
    );
    return 1;
  }
  const run = runStamp();
  // The longest user agent a read carries: the longest route and surface, and the widest number.
  const agentBytes = options.keys.flatMap((key) =>
    (["probe", 1 - options.warmups, options.reads] as const).map(
      (n) =>
        new TextEncoder().encode(readUserAgent(run, "reference-row-count", "details", key, n))
          .length
    )
  );
  if (Math.max(...agentBytes) > USER_AGENT_BYTES) {
    console.error(
      "referenced-by-reading: a key this long makes a user agent longer than the access log keeps"
    );
    return 2;
  }
  const log = new AccessLogFollower(options.logCommand, `referenced-by-reading/${run} `);
  const [first] = options.keys as [string, ...string[]];
  const probe: Read = {
    agent: readUserAgent(run, "reference-row-count", "details", first, "probe"),
    key: first,
    n: 0,
    route: "reference-row-count",
    surface: "details",
  };
  await send(options, credential, probe, listParams(first, "details", false), takeCount(probe));
  await log.waitFor([probe.agent], Date.now() + options.logWaitMs);
  if (probe.error !== undefined || log.linesOf(probe.agent).length === 0) {
    await log.stop();
    console.log(
      probe.error !== undefined
        ? `FAILED ${probe.agent} ${probe.error}`
        : `PROBE-UNMATCHED ${probe.agent}: the access-log command printed no line of it in ${options.logWaitMs / 1000} s`
    );
    return 1;
  }
  const issues: { key: string; reads: Read[]; whole: WholeShapes }[] = [];
  for (const key of options.keys)
    issues.push({ key, ...(await readIssue(options, credential, run, key)) });
  const every = issues.flatMap((issue) => issue.reads);
  await log.waitFor(
    every.map((read) => read.agent),
    Date.now() + options.logWaitMs
  );
  await log.stop();

  let failed = false;
  // Each withheld project the whole answer held a row of: the reader may not read its issue's list,
  // or the rows left out of the reader's list are rows the reader reads.
  const probed = new Map(issues.flatMap(({ whole }) => [...whole.withheldIssues]));
  for (const [project, issue] of probed) {
    const response = await fetch(
      new URL(`/api/v1/reference-row-count?${listParams(issue, "details", false)}`, options.base),
      { headers: credential }
    );
    await response.body?.cancel();
    if (response.status !== 404) {
      failed = true;
      console.log(`WITHHELD-READ ${project} ${issue} answered ${response.status}, not 404`);
    }
  }
  const elapsedOf = (read: Read) => log.linesOf(read.agent)[0]?.elapsed_ms;
  for (const read of every) {
    const lines = log.linesOf(read.agent).length;
    if (lines !== 1) {
      failed = true;
      console.log(`UNMATCHED ${read.agent} lines=${lines}`);
    }
    if (read.error !== undefined) {
      failed = true;
      console.log(`FAILED ${read.agent} ${read.error}`);
    }
  }
  const report: Record<string, unknown> = {};
  for (const { key, reads, whole } of issues) {
    const issueReport: Record<string, unknown> = {};
    for (const surface of SURFACES) {
      const pages = reads.filter(
        (read) => read.route === "reference-rows" && read.surface === surface
      );
      const timed = pages.filter((read) => read.n >= 1);
      const shapes = whole.pages[surface];
      let asWhole = 0;
      for (const read of pages) {
        if (read.page === undefined) continue;
        if (shapes.has(read.page.shape)) {
          if (read.n >= 1) asWhole += 1;
          continue;
        }
        failed = true;
        console.log(
          `ROWS-NOT-AS-WHOLE ${key} ${surface} #${read.n} ${difference(read.page, shapes.values().next().value)}`
        );
      }
      const elapsed = timed.flatMap((read) => elapsedOf(read) ?? []);
      const answered = timed.filter((read) => read.status === 200).length;
      console.log(
        `FIRST-PAGE ${key} ${surface} ${figureWords(elapsed)} reads=${timed.length} matched=${elapsed.length}/${timed.length} answered_200=${answered}/${timed.length} rows_as_whole=${asWhole}/${timed.length} whole_answers=${shapes.size}`
      );
      const slow = timed.flatMap((read) => {
        const ms = elapsedOf(read);
        return ms !== undefined && ms > SLOW_MS ? [{ elapsed_ms: ms, n: read.n }] : [];
      });
      for (const { elapsed_ms, n } of slow)
        console.log(`SLOW ${key} ${surface} #${n} elapsed_ms=${elapsed_ms}`);
      issueReport[surface] = {
        answered_200: answered,
        figures: figures(elapsed) ?? null,
        reads: timed.length,
        rows_as_whole: asWhole,
        slow,
      };
    }
    const counts = reads.filter((read) => read.route === "reference-row-count");
    const wholeCounts = whole.counts.details;
    for (const read of counts) {
      if (read.count === undefined || wholeCounts.has(read.count)) continue;
      failed = true;
      console.log(
        `COUNT-NOT-AS-WHOLE ${key} #${read.n} count=${read.count} whole=${[...wholeCounts].join(",") || "none"}`
      );
    }
    const countElapsed = counts
      .filter((read) => read.n >= 1)
      .flatMap((read) => elapsedOf(read) ?? []);
    const countFigures = figures(countElapsed);
    console.log(`COUNT-READ ${key} ${figureWords(countElapsed)}`);
    if (countFigures !== undefined && countFigures.p90 > COUNT_READ_LIMIT_MS) {
      console.log(`COUNT-READ-OVER-${COUNT_READ_LIMIT_MS} ${key} p90=${countFigures.p90}`);
    }
    const wholeReads = reads.filter((read) => read.route === "references" && read.n >= 1);
    const wholeElapsed = wholeReads.flatMap((read) => elapsedOf(read) ?? []);
    const wholeAnswered = wholeReads.filter((read) => read.status === 200).length;
    console.log(
      `WHOLE-READ ${key} ${figureWords(wholeElapsed)} answered_200=${wholeAnswered}/${wholeReads.length}`
    );
    issueReport.count = { counts: [...wholeCounts], figures: countFigures ?? null };
    issueReport.whole = {
      answered_200: wholeAnswered,
      figures: figures(wholeElapsed) ?? null,
      reads: wholeReads.length,
    };
    report[key] = issueReport;
  }
  console.log(
    `REFERENCED-BY-READING ${JSON.stringify({
      address: options.base.origin,
      credential: options.login === undefined ? "production token" : `login ${options.login}`,
      issues: report,
      keys: options.keys,
      ok: !failed,
      reads: every.map((read) => ({
        agent: read.agent,
        error: read.error ?? null,
        line: log.linesOf(read.agent)[0] ?? null,
        status: read.status ?? null,
      })),
      run,
      timed_reads: options.reads,
      warmups: options.warmups,
      withheld_projects: [...options.withheld],
    })}`
  );
  return failed ? 1 : 0;
}

// The test imports the parsers from this file: the command line runs only when bun runs the
// script itself.
if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
