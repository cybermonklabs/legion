import { parseArgs } from "node:util";

import type { GraphEdge } from "@legion/contracts";
import { edgeCase } from "../web/src/features/refs/edge-names";
import {
  citesFromIssueConversation,
  edgesBySource,
  sourceKey,
} from "../web/src/features/refs/referenced-by-keys";
import { drawnKinds, drawsEdge } from "../web/src/features/refs/referenced-by-kinds";
import { issueProject } from "../web/src/lib/issue-key";
import { median } from "./shard-split";
import { parseServerLine } from "./tools/excerpt-log-lines";

const ACCESS_LOG_MESSAGE = "dispatch: request";

const FIRST_PAGE_ROWS = 20;

const SLOW_MS = 200;

const COUNT_READ_LIMIT_MS = 200;

const USER_AGENT_BYTES = 256;

export type Surface = "header" | "details";
const SURFACES: readonly Surface[] = ["header", "details"];

const ADDRESS = {
  "reference-row-count": "/api/v2/reference-row-count",
  "reference-rows": "/api/v2/reference-rows",
  references: "/api/v1/references",
} as const;

type Route = keyof typeof ADDRESS;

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

const POD_PREFIX = /^\[pod\/([^/\]]+)\/([^\]]+)\] /;
const RECORD_START = /(?:^| )(?:time=|\{)/;

export function parseAccessLogLine(line: string): AccessLogLine | undefined {
  const prefix = POD_PREFIX.exec(line);
  const rest = prefix === null ? line : line.slice(prefix[0].length);
  const start = RECORD_START.exec(rest);
  if (start === null) return undefined;
  const record = parseServerLine(rest.slice(start.index + (start[0].startsWith(" ") ? 1 : 0)));
  if (record?.msg !== ACCESS_LOG_MESSAGE) return undefined;
  const read: Record<string, string | number> = {};
  if (prefix !== null) {
    read.pod = prefix[1] as string;
    read.container = prefix[2] as string;
  }
  for (const field of TEXT_FIELDS) {
    const value = record.fields[field];
    if (value === undefined) return undefined;
    read[field] = value;
  }
  for (const field of NUMBER_FIELDS) {
    const value = record.fields[field];
    if (value === undefined || !/^-?[0-9]+$/.test(value)) return undefined;
    read[field] = Number(value);
  }
  return read as unknown as AccessLogLine;
}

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

export function figures(values: readonly number[]): Figures | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  return {
    max: sorted.at(-1) as number,
    median: median(sorted),
    p90: sorted[Math.ceil((9 * sorted.length) / 10) - 1] as number,
  };
}

function timedFailure(
  check: string,
  subject: string,
  values: readonly number[],
  judge: (p90: number) => string | undefined
): string | undefined {
  const held = figures(values);
  if (held === undefined || values.some((ms) => !Number.isFinite(ms) || ms < 0)) {
    return `${check}-UNTIMED ${subject} elapsed_ms=${values.join(",") || "none"}`;
  }
  return judge(held.p90);
}

export function p90Failure(
  check: string,
  subject: string,
  values: readonly number[],
  limitMs: number
): string | undefined {
  return timedFailure(check, subject, values, (p90) =>
    p90 > limitMs ? `${check}-OVER-${limitMs} ${subject} p90=${p90}` : undefined
  );
}

export function p90NotOverFailure(
  check: string,
  subject: string,
  values: readonly number[],
  floorMs: number
): string | undefined {
  return timedFailure(check, subject, values, (p90) =>
    p90 > floorMs ? undefined : `${check}-NOT-OVER-${floorMs} ${subject} p90=${p90}`
  );
}

export function readUserAgent(
  run: string,
  route: Route,
  surface: Surface | "whole",
  key: string,
  n: number | "probe"
): string {
  return `referenced-by-reading/${run} ${route} ${surface} ${key} #${n}`;
}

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

export function parseReferencesAnswer(body: unknown): GraphEdge[] {
  if (typeof body !== "object" || body === null || !("edges" in body)) {
    throw new Error("the answer holds no edges");
  }
  return body.edges === null ? [] : readEdges(body.edges, "the answer");
}

const DRAWN = drawnKinds();

export function sourceProject(edge: GraphEdge): string {
  return (
    edge.node.project ??
    (edge.node.issue_key === undefined ? "-" : issueProject(edge.node.issue_key))
  );
}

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

export interface PageSource {
  readonly key: string;
  readonly nodes: number;
  readonly rows: number;
}

export function expectedFirstPage<E extends GraphEdge>(
  rows: readonly E[],
  limit: number
): { items: E[]; sources: PageSource[]; more: boolean; count: number } {
  const groups = edgesBySource(rows);
  const items = rows.slice(0, limit);
  const sources = [...new Set(items.map(sourceKey))].map((key) => ({
    key,
    nodes: groups.get(key)?.nodes.size ?? 0,
    rows: groups.get(key)?.edges.length ?? 0,
  }));
  return { count: rows.length, items, more: rows.length > limit, sources };
}

function canonical(value: unknown): string {
  return JSON.stringify(value, (_, held: unknown) =>
    held !== null && typeof held === "object" && !Array.isArray(held)
      ? Object.fromEntries(Object.entries(held).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : held
  );
}

interface PageShape {
  readonly shape: string;
  readonly labels: readonly string[];
}

function pageShape(items: readonly GraphEdge[], sources: unknown, more: boolean): PageShape {
  const named = items.map((edge) => ({ ...edge, kind: edgeCase(edge.kind, edge.node.kind) }));
  return {
    labels: named.map((edge) => `${edge.kind}:${edge.node.kind}:${edge.node.id}`),
    shape: canonical({ items: named, more, sources }),
  };
}

class UsageError extends Error {}

export const DEFAULT_READER = "reader";

const USAGE = `usage: bun packages/dispatch/e2e/referenced-by-reading.ts <address> <KEY>... --control <KEY> \\
         [--warmups <n>] [--reads <n>] [--login <login> | --production-token] \\
         [--withheld-project <KEY>]... [--log-wait <seconds>] -- <access-log command>...
  --control <KEY>      the control: one of the issues read, whose whole read today must take
                       over ${SLOW_MS} ms at p90, else the reading fails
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
  readonly control: string;
  readonly warmups: number;
  readonly reads: number;
  readonly login?: string;
  readonly withheld: ReadonlySet<string>;
  readonly logWaitMs: number;
  readonly logCommand: readonly string[];
}

export function isIssueKey(key: string): boolean {
  return /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(key);
}

export function runStamp(now = new Date()): string {
  return now
    .toISOString()
    .replace(/[-:]/g, "")
    .replace(/\.[0-9]+Z$/, "Z");
}

export function refusalCode(body: string): string | undefined {
  return /"code"\s*:\s*"([A-Z_]+)"/.exec(body)?.[1];
}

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

function readArgs(args: string[]) {
  try {
    return parseArgs({
      allowPositionals: true,
      args,
      options: {
        control: { type: "string" },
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
  const { control } = values;
  if (control === undefined) {
    throw new UsageError("name the control issue: --control <KEY>, one of the issues read");
  }
  if (!keys.includes(control)) {
    throw new UsageError(`--control ${control} is none of the issues read`);
  }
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
    control,
    keys,
    logCommand,
    logWaitMs: count("--log-wait", values["log-wait"], 60, 1) * 1000,
    login: values["production-token"] === true ? undefined : (values.login ?? DEFAULT_READER),
    reads: count("--reads", values.reads, 30, 1),
    warmups: count("--warmups", values.warmups, 5, 0),
    withheld: new Set(withheld),
  };
}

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

const LOG_AGAIN_MS = 1000;

interface LogRun {
  readonly process: Bun.Subprocess<"ignore", "pipe", "inherit">;
  readonly pumped: Promise<void>;
  readonly output: { ended: boolean };
}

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

interface WholeShapes {
  readonly pages: Record<Surface, Map<string, PageShape>>;
  readonly counts: Record<Surface, Set<number>>;
  readonly withheldIssues: Map<string, string>;
}

async function send(
  options: Options,
  credential: Record<string, string>,
  read: Read,
  params: URLSearchParams,
  take: (body: unknown) => void
): Promise<void> {
  const url = new URL(`${ADDRESS[read.route]}?${params}`, options.base);
  try {
    const response = await fetch(url, {
      headers: { ...credential, "Dispatch-Trees": "1", "User-Agent": read.agent },
    });
    read.status = response.status;
    const text = await response.text();
    if (response.status !== 200) {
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
  for (const surface of SURFACES) {
    console.error(`referenced-by-reading: ${key} ${surface}, beside its count`);
    for (const n of readNumbers(options)) {
      const page = make("reference-rows", surface, n);
      const count = make("reference-row-count", surface, n);
      await Promise.all([
        send(options, credential, page, listParams(key, surface, true), takePage(page)),
        send(options, credential, count, listParams(key, surface, false), takeCount(count)),
      ]);
    }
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
  const probed = new Map(issues.flatMap(({ whole }) => [...whole.withheldIssues]));
  for (const [project, issue] of probed) {
    const response = await fetch(
      new URL(
        `${ADDRESS["reference-row-count"]}?${listParams(issue, "details", false)}`,
        options.base
      ),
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
      const firstPageFailure = p90Failure("FIRST-PAGE", `${key} ${surface}`, elapsed, SLOW_MS);
      if (firstPageFailure !== undefined) {
        failed = true;
        console.log(firstPageFailure);
      }
      const counts = reads.filter(
        (read) => read.route === "reference-row-count" && read.surface === surface
      );
      const wholeCounts = whole.counts[surface];
      for (const read of counts) {
        if (read.count === undefined || wholeCounts.has(read.count)) continue;
        failed = true;
        console.log(
          `COUNT-NOT-AS-WHOLE ${key} ${surface} #${read.n} count=${read.count} whole=${[...wholeCounts].join(",") || "none"}`
        );
      }
      const countElapsed = counts
        .filter((read) => read.n >= 1)
        .flatMap((read) => elapsedOf(read) ?? []);
      console.log(`COUNT-READ ${key} ${surface} ${figureWords(countElapsed)}`);
      const countFailure = p90Failure(
        "COUNT-READ",
        `${key} ${surface}`,
        countElapsed,
        COUNT_READ_LIMIT_MS
      );
      if (countFailure !== undefined) {
        failed = true;
        console.log(countFailure);
      }
      issueReport[surface] = {
        answered_200: answered,
        count: { counts: [...wholeCounts], figures: figures(countElapsed) ?? null },
        figures: figures(elapsed) ?? null,
        reads: timed.length,
        rows_as_whole: asWhole,
        slow,
      };
    }
    const wholeReads = reads.filter((read) => read.route === "references" && read.n >= 1);
    const wholeElapsed = wholeReads.flatMap((read) => elapsedOf(read) ?? []);
    const wholeAnswered = wholeReads.filter((read) => read.status === 200).length;
    console.log(
      `WHOLE-READ ${key} ${figureWords(wholeElapsed)} answered_200=${wholeAnswered}/${wholeReads.length}`
    );
    if (key === options.control) {
      const controlFailure = p90NotOverFailure("WHOLE-READ", key, wholeElapsed, SLOW_MS);
      console.log(
        `WHOLE-READ-CONTROL ${key} p90=${figures(wholeElapsed)?.p90 ?? "none"} over-${SLOW_MS}=${controlFailure === undefined}`
      );
      if (controlFailure !== undefined) {
        failed = true;
        console.log(controlFailure);
      }
    }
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

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
