/**
 * What `c-daemons-first-read.sh` keeps of production for the check c-daemons-first, and the form
 * `c-daemons-first-judge.ts` reads: one JSON object a line, each a record of one `kind`, with every
 * project the issue's readers cannot see under its placeholder. The script makes every read past
 * this host and writes each answer into its work directory; each subcommand reads those files:
 *
 * - `inputs`: refuses an input of the wrong form, before the script reads anything.
 * - `clock <headers>`: Dispatch's clock, the Date header of an answer of Dispatch, in seconds since
 *   the epoch.
 * - `accounts <work>`: for each daemon DAEMONS names whose BROKER_EXCHANGE_ACCOUNTS entry fixes its
 *   session and names a Kubernetes ServiceAccount, `<namespace> <account>`.
 * - `runs <work>`: for each daemon's deploy record, `<repository> <run> <attempt>`.
 * - `commits <work>`: each commit whose carrying of a merge the look asks GitHub, `merge <commit>`
 *   for a commit a production Dispatch process ran and `contract <commit>` for a commit a daemon's
 *   deploy record names.
 * - `look <work> <out>` and `route <work> <out>`: the kept records of a look, or of one read of the
 *   hold's read route, appended to `<out>`, and a summary on stdout.
 *
 * A source that holds what this module cannot read ends it with exit 2 and the reason on stderr.
 */

import { createHmac } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";

/** A daemon's declared contract number as Dispatch's lines write it, or `none`. */
export type Contract = number | "none";

/** The span one look read, `from` inclusive and `to` exclusive, by each entry's timestamp; when it
 *  read, on Dispatch's clock; and the daemons legion_settings names, as the look's input gave them. */
export interface LookRecord {
  readonly kind: "look";
  readonly from: string;
  readonly to: string;
  readonly read_at: string;
  readonly named: readonly string[];
}

/** A holding daemon as the hold's read route names it (creationhold.ShownDaemon). */
export interface HeldDaemon {
  readonly project: string;
  readonly cause: "none" | "below" | "lapsed";
  readonly declared?: number;
}

/** The hold's one tagged form (creationhold.Shown). */
export type HoldAnswer =
  | { readonly state: "allowed" }
  | { readonly state: "unread" }
  | {
      readonly state: "held";
      readonly roll: boolean;
      readonly daemons: readonly HeldDaemon[];
      readonly hidden: boolean;
    };

/** One answer of GET /api/v2/block-schema/creation, at the Date Dispatch gave it. */
export interface RouteRecord {
  readonly kind: "route";
  readonly at: string;
  readonly answer: HoldAnswer;
}

/** A dispatch-daemon-declaration/v1 line: a change of a daemon's recorded declaration. */
export interface DeclarationRecord {
  readonly kind: "declaration";
  readonly at: string;
  readonly pod: string;
  readonly project: string;
  readonly old: Contract;
  readonly new: Contract;
  readonly revision: string;
}

/** A dispatch-first-widened-content/v1 line: a document's first widened content landed, with the
 *  named daemons and the declarations its judging read saw. */
export interface LandingRecord {
  readonly kind: "landing";
  readonly at: string;
  readonly pod: string;
  readonly writer: string;
  readonly rows: readonly {
    readonly project: string;
    readonly contract: Contract;
    readonly lapsed: boolean;
  }[];
  readonly declared: readonly { readonly project: string; readonly contract: Contract }[];
  readonly revision: string;
}

/** A dispatch-storage-guard-refused/v1 line, which c-production judges from the same looks. */
export interface GuardRefusalRecord {
  readonly kind: "guard-refusal";
  readonly at: string;
  readonly pod: string;
  readonly table: string;
  readonly revision: string;
}

/** A process's opening github-native-cost-receipt/v1 receipt: the pod started serving `revision`. */
export interface ProcessStartRecord {
  readonly kind: "process-start";
  readonly at: string;
  readonly pod: string;
  readonly revision: string;
}

/** An access line that carries the daemon note: a request Dispatch accepted as the daemon's. */
export interface AccessRecord {
  readonly kind: "access";
  readonly at: string;
  readonly pod: string;
  readonly status: number;
  readonly daemon_session: string;
  readonly daemon_contract: Contract;
}

/** The commits of the live server processes the process registry listed at `at`. */
export interface ProcessesRecord {
  readonly kind: "processes";
  readonly at: string;
  readonly commits: readonly string[];
}

/** Whether a daemon's BROKER_EXCHANGE_ACCOUNTS entry fixes the session legion-daemon:<project> for
 *  its own project, so that its token holds `legion-status` and Dispatch can accept its requests. */
export interface ExchangeRecord {
  readonly kind: "exchange";
  readonly at: string;
  readonly project: string;
  readonly legion_status: boolean;
}

/** One pod of a daemon, by its state and not its name, which names the daemon's project. */
export interface PodState {
  readonly phase: string;
  readonly ready: boolean;
  readonly running_since: string | null;
  readonly restarts: number;
  readonly deleting: boolean;
}

/** A daemon's pods at `at`, and whether one of them runs. */
export interface PodsRecord {
  readonly kind: "pods";
  readonly at: string;
  readonly project: string;
  readonly running: boolean;
  readonly pods: readonly PodState[];
}

/** A daemon's current deploy record at `at`, with the start of the attempt that applied it. */
export interface DeployRecord {
  readonly kind: "deploy";
  readonly at: string;
  readonly project: string;
  readonly commit: string;
  readonly deployed_at: string;
  readonly run: string;
  readonly attempt: number;
  readonly attempt_started_at: string;
}

/** Whether `commit` carries the merge MERGE_SHA names (`merge`) or CONTRACT_MERGE_SHA (`contract`),
 *  by GitHub's compare. */
export interface CommitRecord {
  readonly kind: "commit";
  readonly commit: string;
  readonly base: "merge" | "contract";
  readonly carries: boolean;
}

export type KeptRecord =
  | LookRecord
  | RouteRecord
  | DeclarationRecord
  | LandingRecord
  | GuardRefusalRecord
  | ProcessStartRecord
  | AccessRecord
  | ProcessesRecord
  | ExchangeRecord
  | PodsRecord
  | DeployRecord
  | CommitRecord;

/** What a source holds that this module cannot read: the script cannot measure (exit 2). */
export class Unreadable extends Error {}

export const declarationSchema = "dispatch-daemon-declaration/v1";
export const landingSchema = "dispatch-first-widened-content/v1";
export const guardRefusalSchema = "dispatch-storage-guard-refused/v1";
export const receiptSchema = "github-native-cost-receipt/v1";

/** The daemon session a daemon's requests act as (dispatch.DaemonSession). */
export const daemonSessionPrefix = "legion-daemon:";

/** The placeholder of a project the issue's readers cannot see: HMAC-SHA256 of its key under the
 *  placeholder key, so it is the same in every look and on the issue, and it gives away neither the
 *  key nor the project. */
export function placeholderOf(key: string, project: string): string {
  return `hidden-${createHmac("sha256", key).update(project).digest("hex").slice(0, 16)}`;
}

/** Each project under the name the kept records give it. */
export class Projects {
  constructor(
    private readonly visible: ReadonlySet<string>,
    private readonly key: string
  ) {}

  shown(project: string): string {
    return this.visible.has(project) ? project : placeholderOf(this.key, project);
  }
}

/** One daemon legion_settings names, and the program its deploy record is under. */
export interface Daemon {
  readonly project: string;
  readonly program: string;
}

/** The production stack's own lines: each kept entry's resource and log are these. */
export interface Stack {
  readonly project: string;
  readonly cluster: string;
  readonly namespace: string;
  readonly container: string;
  readonly log: string;
}

const projectKey = /^[A-Z][A-Z0-9_]*$/;
const time = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z$/;
const commitSha = /^[0-9a-f]{40}$/;
/** The shortest placeholder key taken: 32 bytes, SHA-256's own size, so no key is guessed by
 *  hashing project keys under short candidates. */
const shortestKey = 32;

function required(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") {
    throw new Unreadable(`required environment variable ${name} is unset`);
  }
  return value;
}

/** DAEMONS: `PROJECT=program` pairs, whitespace-separated, one for each daemon legion_settings
 *  names. */
export function daemonsOf(text: string): Daemon[] {
  const daemons: Daemon[] = [];
  for (const pair of text.split(/\s+/).filter((word) => word !== "")) {
    const match = /^([^=]+)=([a-z0-9][a-z0-9.-]*)$/.exec(pair);
    const project = match?.[1];
    const program = match?.[2];
    if (project === undefined || program === undefined || !projectKey.test(project)) {
      throw new Unreadable(`DAEMONS holds ${pair}, not PROJECT=program`);
    }
    if (daemons.some((daemon) => daemon.project === project)) {
      throw new Unreadable(`DAEMONS names ${project} twice`);
    }
    daemons.push({ project, program });
  }
  if (daemons.length === 0) throw new Unreadable("DAEMONS names no daemon");
  return daemons;
}

/** VISIBLE_PROJECTS: the project keys the issue's readers see, whitespace-separated, or `none`. */
export function visibleOf(text: string): Set<string> {
  if (text.trim() === "none") return new Set();
  const keys = text.split(/\s+/).filter((word) => word !== "");
  for (const key of keys) {
    if (!projectKey.test(key)) {
      throw new Unreadable(`VISIBLE_PROJECTS holds ${key}, not a project key`);
    }
  }
  return new Set(keys);
}

function projectsOf(): Projects {
  const key = required("PLACEHOLDER_KEY");
  if (key.length < shortestKey) {
    throw new Unreadable(
      `PLACEHOLDER_KEY holds ${key.length} characters, fewer than ${shortestKey}`
    );
  }
  return new Projects(visibleOf(required("VISIBLE_PROJECTS")), key);
}

function loggingStack(): Stack {
  return {
    project: required("LOGGING_PROJECT"),
    cluster: required("LOGGING_CLUSTER"),
    namespace: required("LOGGING_NAMESPACE"),
    container: required("LOGGING_CONTAINER"),
    log: required("LOGGING_LOG"),
  };
}

function timeIn(name: string): string {
  const value = required(name);
  if (!time.test(value) || Number.isNaN(Date.parse(value))) {
    throw new Unreadable(`${name} is ${value}, not a UTC time (YYYY-MM-DDTHH:MM:SSZ)`);
  }
  return value;
}

/** Every input of the script's mode (READ, `look` or `route`) in its form. */
function checkInputs(): void {
  const mode = process.env.READ ?? "look";
  if (mode !== "look" && mode !== "route") {
    throw new Unreadable(`READ is ${mode}, not look or route`);
  }
  daemonsOf(required("DAEMONS"));
  projectsOf();
  const evidence = required("EVIDENCE_PATH");
  if (!/^gs:\/\/[^/]+\/(.+\/)?$/.test(evidence)) {
    throw new Unreadable(`EVIDENCE_PATH is ${evidence}, not a gs:// folder ending in /`);
  }
  if (mode === "route") return;
  loggingStack();
  timeIn("FROM");
  for (const name of ["MERGE_SHA", "CONTRACT_MERGE_SHA"]) {
    const value = required(name);
    if (!commitSha.test(value))
      throw new Unreadable(`${name} is ${value}, not a commit's 40 hex digits`);
  }
}

/** The time of a Date header in `headers`, a response's header block as curl -D writes it, in
 *  seconds since the epoch: the last block's, since curl writes one block for each response. */
export function clockOf(headers: string): number {
  const dates = headers
    .split(/\r?\n/)
    .map((line) => /^date:\s*(.+?)\s*$/i.exec(line)?.[1])
    .filter((value) => value !== undefined);
  const date = dates.at(-1);
  if (date === undefined) throw new Unreadable("Dispatch's answer carries no Date header");
  const seconds = Date.parse(date) / 1000;
  if (
    !/^[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT$/.test(date) ||
    !Number.isFinite(seconds)
  ) {
    throw new Unreadable(`Dispatch's Date header is ${date}, not an HTTP date`);
  }
  return seconds;
}

function objectOf(value: unknown, where: string): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Unreadable(`${where} is not an object`);
  }
  return value as Record<string, unknown>;
}

function arrayOf(value: unknown, where: string): unknown[] {
  if (!Array.isArray(value)) throw new Unreadable(`${where} is not an array`);
  return value;
}

function textOf(value: unknown, where: string): string {
  if (typeof value !== "string" || value === "") {
    throw new Unreadable(`${where} is ${JSON.stringify(value)}, not a text`);
  }
  return value;
}

function timeOf(value: unknown, where: string): string {
  if (typeof value !== "string" || !time.test(value)) {
    throw new Unreadable(`${where} is ${JSON.stringify(value)}, not a UTC time`);
  }
  return value;
}

function contractOf(value: unknown, where: string): Contract {
  if (value === "none") return "none";
  if (typeof value === "number" && Number.isInteger(value) && value >= 0) return value;
  throw new Unreadable(`${where} is ${JSON.stringify(value)}, not a declared number or "none"`);
}

/** The commit a line or record names; an unstamped build names an empty one. */
function revisionOf(value: unknown, where: string): string {
  if (typeof value !== "string") throw new Unreadable(`${where} is not a text`);
  return value;
}

function readJson(path: string): unknown {
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    throw new Unreadable(`${path} cannot be read: ${(error as Error).message}`);
  }
  try {
    return JSON.parse(text);
  } catch {
    throw new Unreadable(`${path} holds no JSON: ${text.slice(0, 200)}`);
  }
}

const accessHead = /^time=(\S+) level=\S+ msg="dispatch: request" /;
const quotedValue = /"(?:[^"\\]|\\.)*"/g;
const handlerRun = / status=(\d+) elapsed_ms=\d+ bytes=\d+ /g;
const daemonNote = / daemon_session=(\S+) daemon_contract=(\S+)(?= |$)/;

/** An access line's time, status and daemon note, or undefined where it carries no daemon note.
 *  The log quotes every value that holds a space, a quote or an `=`, so a client's text (its user
 *  agent) can hold a note only inside quotes: each quoted value is blanked first. The handler's own
 *  `status elapsed_ms bytes` is the last such run, and the note follows it. */
export function accessFields(
  text: string,
  where: string
): { at: string; status: number; session: string; contract: Contract } | undefined {
  const head = accessHead.exec(text);
  if (head === null) throw new Unreadable(`${where} is no access line: ${text.slice(0, 200)}`);
  const at = timeOf(head[1], `${where}'s time`);
  const bare = ` ${text.slice(head[0].length).replace(quotedValue, '""')} `;
  const run = [...bare.matchAll(handlerRun)].at(-1);
  if (run === undefined) throw new Unreadable(`${where} holds no status: ${text.slice(0, 200)}`);
  const note = daemonNote.exec(bare.slice(run.index));
  if (note === null) return undefined;
  const session = note[1] ?? "";
  if (!session.startsWith(daemonSessionPrefix) || session === daemonSessionPrefix) {
    throw new Unreadable(`${where}'s daemon_session is ${session}, not a daemon's session`);
  }
  const contract =
    note[2] === "none" ? "none" : /^\d+$/.test(note[2] ?? "") ? Number(note[2]) : undefined;
  if (contract === undefined) {
    throw new Unreadable(`${where}'s daemon_contract is ${note[2]}, not a number or none`);
  }
  return { at, status: Number(run[1]), session, contract };
}

/** What a look keeps of its log read, and what it left out: entries of another stack, and access
 *  lines whose daemon note stood only inside a quoted value. */
export interface KeptLines {
  readonly records: KeptRecord[];
  readonly otherStacks: number;
  readonly unnoted: number;
}

/** What a look keeps of the log entries `gcloud logging read --format=json` gave. An entry Logging
 *  gave twice (by timestamp and insertId) counts once. */
export function keptLines(entries: unknown, stack: Stack, projects: Projects): KeptLines {
  const records: KeptRecord[] = [];
  const seen = new Set<string>();
  let otherStacks = 0;
  let unnoted = 0;
  const logName = `projects/${stack.project}/logs/${encodeURIComponent(stack.log)}`;
  for (const [index, item] of arrayOf(entries, "the log read's answer").entries()) {
    const entry = objectOf(item, `log entry ${index}`);
    const where = `log entry ${String(entry.insertId ?? index)}`;
    const identity = `${String(entry.timestamp)}\u0000${String(entry.insertId)}`;
    if (seen.has(identity)) continue;
    seen.add(identity);
    const resource = objectOf(entry.resource, `${where}'s resource`);
    const labels = objectOf(resource.labels, `${where}'s resource labels`);
    if (
      resource.type !== "k8s_container" ||
      labels.cluster_name !== stack.cluster ||
      labels.namespace_name !== stack.namespace ||
      labels.container_name !== stack.container ||
      entry.logName !== logName
    ) {
      otherStacks++;
      continue;
    }
    const pod = textOf(labels.pod_name, `${where}'s pod`);
    if (entry.jsonPayload !== undefined) {
      const line = objectOf(entry.jsonPayload, `${where}'s jsonPayload`);
      const kept = jsonLine(line, pod, where, projects);
      if (kept !== undefined) records.push(kept);
      continue;
    }
    const fields = accessFields(textOf(entry.textPayload, `${where}'s textPayload`), where);
    if (fields === undefined) {
      unnoted++;
      continue;
    }
    records.push({
      kind: "access",
      at: fields.at,
      pod,
      status: fields.status,
      daemon_session: `${daemonSessionPrefix}${projects.shown(fields.session.slice(daemonSessionPrefix.length))}`,
      daemon_contract: fields.contract,
    });
  }
  return { records, otherStacks, unnoted };
}

/** The record of one JSON line, or undefined for a receipt other than a process's opening one. */
function jsonLine(
  line: Record<string, unknown>,
  pod: string,
  where: string,
  projects: Projects
): KeptRecord | undefined {
  switch (line.schema) {
    case declarationSchema:
      return {
        kind: "declaration",
        at: timeOf(line.at, `${where}'s at`),
        pod,
        project: projects.shown(textOf(line.project, `${where}'s project`)),
        old: contractOf(line.old, `${where}'s old`),
        new: contractOf(line.new, `${where}'s new`),
        revision: revisionOf(line.revision, `${where}'s revision`),
      };
    case landingSchema:
      return {
        kind: "landing",
        at: timeOf(line.at, `${where}'s at`),
        pod,
        writer: textOf(line.writer, `${where}'s writer`),
        rows: arrayOf(line.rows, `${where}'s rows`).map((value, index) => {
          const row = objectOf(value, `${where}'s row ${index}`);
          if (typeof row.lapsed !== "boolean") {
            throw new Unreadable(`${where}'s row ${index} has no lapsed`);
          }
          return {
            project: projects.shown(textOf(row.project, `${where}'s row ${index}'s project`)),
            contract: contractOf(row.contract, `${where}'s row ${index}'s contract`),
            lapsed: row.lapsed,
          };
        }),
        declared: arrayOf(line.declared, `${where}'s declared`).map((value, index) => {
          const declared = objectOf(value, `${where}'s declaration ${index}`);
          return {
            project: projects.shown(
              textOf(declared.project, `${where}'s declaration ${index}'s project`)
            ),
            contract: contractOf(declared.contract, `${where}'s declaration ${index}'s contract`),
          };
        }),
        revision: revisionOf(line.revision, `${where}'s revision`),
      };
    case guardRefusalSchema:
      return {
        kind: "guard-refusal",
        at: timeOf(line.at, `${where}'s at`),
        pod,
        table: textOf(line.table, `${where}'s table`),
        revision: revisionOf(line.revision, `${where}'s revision`),
      };
    case receiptSchema:
      if (line.kind !== "open") return undefined;
      return {
        kind: "process-start",
        at: timeOf(line.at, `${where}'s at`),
        pod,
        revision: revisionOf(line.revision, `${where}'s revision`),
      };
    default:
      throw new Unreadable(
        `${where} is a JSON line of schema ${JSON.stringify(line.schema)}, which the read does not ask for`
      );
  }
}

/** One BROKER_EXCHANGE_ACCOUNTS entry: `<account>=<project>=<person>[=<session>[=<issuers>]]`. */
export interface ExchangeEntry {
  readonly account: string;
  readonly project: string;
  readonly session: string;
}

/** The entries of BROKER_EXCHANGE_ACCOUNTS in the broker's Deployment (kubectl -o json). */
export function exchangeEntries(deployment: unknown): ExchangeEntry[] {
  const spec = objectOf(
    objectOf(
      objectOf(objectOf(deployment, "the broker's Deployment").spec, "its spec").template,
      "its template"
    ).spec,
    "its pod spec"
  );
  const values = arrayOf(spec.containers, "its containers").flatMap((container) =>
    arrayOf(objectOf(container, "a container").env ?? [], "a container's env")
      .map((variable) => objectOf(variable, "an env variable"))
      .filter((variable) => variable.name === "BROKER_EXCHANGE_ACCOUNTS")
      .map((variable) => textOf(variable.value, "BROKER_EXCHANGE_ACCOUNTS"))
  );
  if (values.length !== 1) {
    throw new Unreadable(
      `the broker's Deployment sets BROKER_EXCHANGE_ACCOUNTS ${values.length} times, not once`
    );
  }
  return (values[0] ?? "")
    .split(/\s+/)
    .filter((entry) => entry !== "")
    .map((entry) => {
      const fields = entry.split("=");
      return { account: fields[0] ?? "", project: fields[1] ?? "", session: fields[3] ?? "" };
    });
}

/** The entry that fixes a daemon's session, and whether it is the daemon's own: it names the
 *  daemon's project, so the broker grants its token `legion-status`. */
function entryOf(
  entries: readonly ExchangeEntry[],
  project: string
): { entry: ExchangeEntry | undefined; legionStatus: boolean } {
  const entry = entries.find(
    (candidate) => candidate.session === `${daemonSessionPrefix}${project}`
  );
  return { entry, legionStatus: entry?.project === project };
}

/** The namespace and name of a Kubernetes ServiceAccount an entry names, if it names one. */
function serviceAccountOf(account: string): { namespace: string; name: string } | undefined {
  const match = /^system:serviceaccount:([^:]+):([^:]+)$/.exec(account);
  return match?.[1] === undefined || match[2] === undefined
    ? undefined
    : { namespace: match[1], name: match[2] };
}

/** The state of each pod of `pods` (kubectl get pods -o json) that runs as the ServiceAccount
 *  `name`, and whether one runs: in phase Running, not being deleted, every container ready and
 *  running. */
export function podsOf(pods: unknown, name: string): { running: boolean; pods: PodState[] } {
  const states = arrayOf(objectOf(pods, "the pod list").items, "the pod list's items")
    .map((item, index) => objectOf(item, `pod ${index}`))
    .filter((pod) => objectOf(pod.spec, "a pod's spec").serviceAccountName === name)
    .map((pod): PodState => {
      const metadata = objectOf(pod.metadata, "a pod's metadata");
      const status = objectOf(pod.status, "a pod's status");
      const containers = arrayOf(status.containerStatuses ?? [], "a pod's container statuses").map(
        (value) => objectOf(value, "a container status")
      );
      const starts = containers.map((container) => {
        const running = objectOf(container.state ?? {}, "a container's state").running;
        return running === undefined
          ? null
          : timeOf(objectOf(running, "a running state").startedAt, "a container's start");
      });
      return {
        phase: textOf(status.phase, "a pod's phase"),
        ready: containers.length > 0 && containers.every((container) => container.ready === true),
        running_since:
          starts.length === 0 || starts.includes(null)
            ? null
            : (starts as string[]).reduce((latest, start) => (start > latest ? start : latest)),
        restarts: containers.reduce(
          (sum, container) =>
            sum + (typeof container.restartCount === "number" ? container.restartCount : 0),
          0
        ),
        deleting: metadata.deletionTimestamp !== undefined && metadata.deletionTimestamp !== null,
      };
    });
  return {
    running: states.some(
      (state) =>
        state.phase === "Running" && state.ready && !state.deleting && state.running_since !== null
    ),
    pods: states,
  };
}

/** The deploy record of `program` in GET /api/v1/deploys's answer, if the answer holds one. */
function deployOf(deploys: unknown, program: string): Record<string, unknown> | undefined {
  return arrayOf(objectOf(deploys, "the deploys' answer").deploys, "the deploys")
    .map((value) => objectOf(value, "a deploy record"))
    .find((record) => record.program === program);
}

/** The run of the deploy workflow a deploy record names: its repository, run id and attempt. */
function runOf(
  record: Record<string, unknown>,
  program: string
): { repository: string; run: string; attempt: number } {
  const url = textOf(record.url, `the deploy record of ${program}'s url`);
  const match =
    /^https:\/\/github\.com\/([^/]+\/[^/]+)\/actions\/runs\/(\d+)(?:\/attempts\/(\d+))?$/.exec(url);
  const attempt =
    match?.[3] ?? (typeof record.run_attempt === "number" ? String(record.run_attempt) : undefined);
  if (match?.[1] === undefined || match[2] === undefined || attempt === undefined) {
    throw new Unreadable(
      `the deploy record of ${program} names ${url}, not a run attempt of a workflow`
    );
  }
  return { repository: match[1], run: match[2], attempt: Number(attempt) };
}

function daemonsIn(): Daemon[] {
  return daemonsOf(required("DAEMONS"));
}

/** Each daemon's exchange and pods records at `at`. */
function daemonStates(work: string, at: string, projects: Projects): KeptRecord[] {
  const entries = exchangeEntries(readJson(join(work, "broker.json")));
  return daemonsIn().flatMap((daemon): KeptRecord[] => {
    const shown = projects.shown(daemon.project);
    const { entry, legionStatus } = entryOf(entries, daemon.project);
    const exchange: KeptRecord = {
      kind: "exchange",
      at,
      project: shown,
      legion_status: legionStatus,
    };
    const account = serviceAccountOf(entry?.account ?? "");
    if (account === undefined) return [exchange];
    const state = podsOf(readJson(join(work, `pods-${account.namespace}.json`)), account.name);
    return [exchange, { kind: "pods", at, project: shown, ...state }];
  });
}

/** The commits each base's compares cover, from the script's `compares` file: one
 *  `<base> <commit> <status>` line each, the status GitHub's compare answered. */
function comparesOf(work: string): CommitRecord[] {
  return readFileSync(join(work, "compares"), "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => {
      const [base, commit, status] = line.split(" ");
      if (
        (base !== "merge" && base !== "contract") ||
        commit === undefined ||
        !commitSha.test(commit)
      ) {
        throw new Unreadable(`the compares file holds ${line}`);
      }
      if (status === "identical" || status === "ahead")
        return { kind: "commit", commit, base, carries: true };
      if (status === "behind" || status === "diverged")
        return { kind: "commit", commit, base, carries: false };
      throw new Unreadable(
        `GitHub's compare of ${commit} answered ${status}, which says neither way whether it carries the ${base} commit`
      );
    });
}

/** The commits of the process registry's answer. */
function registryOf(work: string): string[] {
  return arrayOf(
    objectOf(readJson(join(work, "processes.json")), "the registry's answer").items,
    "the registry's items"
  ).map((value) =>
    revisionOf(objectOf(value, "a registered process").commit, "a registered process's commit")
  );
}

/** Each commit a look asks GitHub about, as `<base> <commit>` lines. */
function commitsToCompare(work: string): string[] {
  const projects = projectsOf();
  const merge = new Set<string>(registryOf(work));
  const lines = keptLines(readJson(join(work, "entries.json")), loggingStack(), projects).records;
  for (const record of lines) {
    if ("revision" in record) merge.add(record.revision);
  }
  const contract = new Set<string>();
  const deploys = readJson(join(work, "deploys.json"));
  for (const daemon of daemonsIn()) {
    const record = deployOf(deploys, daemon.program);
    if (record !== undefined)
      contract.add(textOf(record.commit, `the deploy record of ${daemon.program}'s commit`));
  }
  return [
    ...[...merge].filter((commit) => commitSha.test(commit)).map((commit) => `merge ${commit}`),
    ...[...contract]
      .filter((commit) => commitSha.test(commit))
      .map((commit) => `contract ${commit}`),
  ];
}

/** Each daemon's deploy record, with its attempt's start from the script's `gh run view`. */
function deploysOf(work: string, at: string, projects: Projects): DeployRecord[] {
  const deploys = readJson(join(work, "deploys.json"));
  return daemonsIn().flatMap((daemon): DeployRecord[] => {
    const record = deployOf(deploys, daemon.program);
    if (record === undefined) return [];
    const { run, attempt } = runOf(record, daemon.program);
    const view = objectOf(readJson(join(work, `run-${run}-${attempt}.json`)), `run ${run}'s view`);
    if (String(view.databaseId) !== run || view.attempt !== attempt) {
      throw new Unreadable(
        `gh run view answered run ${String(view.databaseId)} attempt ${String(view.attempt)} for run ${run} attempt ${attempt}`
      );
    }
    return [
      {
        kind: "deploy",
        at,
        project: projects.shown(daemon.project),
        commit: textOf(record.commit, `the deploy record of ${daemon.program}'s commit`),
        deployed_at: timeOf(
          record.deployed_at,
          `the deploy record of ${daemon.program}'s deployed_at`
        ),
        run,
        attempt,
        attempt_started_at: timeOf(view.startedAt, `run ${run} attempt ${attempt}'s startedAt`),
      },
    ];
  });
}

/** A look's kept records, appended to `out`, and its summary. */
function keepLook(work: string, out: string): string[] {
  const projects = projectsOf();
  const at = timeIn("READ_AT");
  const lines = keptLines(readJson(join(work, "entries.json")), loggingStack(), projects);
  const look: LookRecord = {
    kind: "look",
    from: timeIn("FROM"),
    to: timeIn("TO"),
    read_at: at,
    named: daemonsIn().map((daemon) => projects.shown(daemon.project)),
  };
  const states = daemonStates(work, at, projects);
  const deploys = deploysOf(work, at, projects);
  const records: KeptRecord[] = [
    look,
    ...lines.records,
    { kind: "processes", at, commits: registryOf(work) },
    ...states,
    ...deploys,
    ...comparesOf(work),
  ];
  appendFileSync(out, records.map((record) => `${JSON.stringify(record)}\n`).join(""));
  const count = (kind: KeptRecord["kind"]) =>
    lines.records.filter((record) => record.kind === kind).length;
  return [
    `kept ${lines.records.length} lines from ${look.from} to ${look.to}: ${count("declaration")} declarations, ${count("landing")} landings, ${count("guard-refusal")} storage guard refusals, ${count("process-start")} process starts, ${count("access")} access lines with the daemon note`,
    `left out ${lines.otherStacks} lines of other stacks and ${lines.unnoted} access lines whose daemon note stood only inside a quoted value`,
    ...daemonSummary(states, deploys),
  ];
}

/** One line for each daemon: its pods, its exchange entry and its deploy. */
function daemonSummary(states: readonly KeptRecord[], deploys: readonly DeployRecord[]): string[] {
  return states
    .filter((record) => record.kind === "exchange")
    .map((exchange) => {
      const pods = states.find(
        (record) => record.kind === "pods" && record.project === exchange.project
      );
      const deploy = deploys.find((record) => record.project === exchange.project);
      const running =
        pods?.kind !== "pods"
          ? "no pod read: its exchange entry names no ServiceAccount"
          : pods.running
            ? "running"
            : "not running";
      const entry = exchange.legion_status
        ? "its exchange entry grants legion-status"
        : "its exchange entry grants no legion-status";
      const deployed =
        deploy === undefined
          ? "no deploy record"
          : `deployed ${deploy.commit} by run ${deploy.run} attempt ${deploy.attempt}, started ${deploy.attempt_started_at}`;
      return `${exchange.project}: ${running}, ${entry}, ${deployed}`;
    });
}

/** The hold's tagged form as the read route answered it, each daemon under its shown name. */
export function holdAnswerOf(value: unknown, projects: Projects): HoldAnswer {
  const answer = objectOf(value, "the read route's answer");
  if (answer.state === "allowed" || answer.state === "unread") return { state: answer.state };
  if (
    answer.state !== "held" ||
    typeof answer.roll !== "boolean" ||
    typeof answer.hidden !== "boolean"
  ) {
    throw new Unreadable(
      `the read route answered ${JSON.stringify(value)}, not the hold's tagged form`
    );
  }
  return {
    state: "held",
    roll: answer.roll,
    hidden: answer.hidden,
    daemons: arrayOf(answer.daemons, "the held answer's daemons").map((item, index) => {
      const daemon = objectOf(item, `held daemon ${index}`);
      const cause = daemon.cause;
      if (cause !== "none" && cause !== "below" && cause !== "lapsed") {
        throw new Unreadable(`held daemon ${index}'s cause is ${JSON.stringify(cause)}`);
      }
      const project = projects.shown(textOf(daemon.project, `held daemon ${index}'s project`));
      if (cause !== "below") return { project, cause };
      const declared = contractOf(daemon.declared, `held daemon ${index}'s declared`);
      if (declared === "none") throw new Unreadable(`held daemon ${index} is below with no number`);
      return { project, cause, declared };
    }),
  };
}

/** One read of the route's kept records, appended to `out`, and its summary. */
function keepRoute(work: string, out: string): string[] {
  const projects = projectsOf();
  const at = timeIn("READ_AT");
  const answer = holdAnswerOf(readJson(join(work, "route.json")), projects);
  const states = daemonStates(work, at, projects);
  const records: KeptRecord[] = [{ kind: "route", at, answer }, ...states];
  appendFileSync(out, records.map((record) => `${JSON.stringify(record)}\n`).join(""));
  const named =
    answer.state === "held"
      ? `${answer.roll ? " by the roll" : ""}${answer.daemons.map((daemon) => ` ${daemon.project} (${daemon.cause})`).join(",")}${answer.hidden ? ", and a daemon this credential does not see" : ""}`
      : "";
  return [`the hold's read route at ${at}: ${answer.state}${named}`, ...daemonSummary(states, [])];
}

function main(args: readonly string[]): string[] {
  const [command, first, second] = args;
  switch (command) {
    case "inputs":
      checkInputs();
      return [];
    case "clock":
      return [String(clockOf(readFileSync(textOf(first, "the headers file"), "utf8")))];
    case "accounts": {
      const entries = exchangeEntries(
        readJson(join(textOf(first, "the work directory"), "broker.json"))
      );
      return daemonsIn().flatMap((daemon) => {
        const account = serviceAccountOf(entryOf(entries, daemon.project).entry?.account ?? "");
        return account === undefined ? [] : [`${account.namespace} ${account.name}`];
      });
    }
    case "runs": {
      const deploys = readJson(join(textOf(first, "the work directory"), "deploys.json"));
      return daemonsIn().flatMap((daemon) => {
        const record = deployOf(deploys, daemon.program);
        if (record === undefined) return [];
        const { repository, run, attempt } = runOf(record, daemon.program);
        return [`${repository} ${run} ${attempt}`];
      });
    }
    case "commits":
      return commitsToCompare(textOf(first, "the work directory"));
    case "look":
      return keepLook(textOf(first, "the work directory"), textOf(second, "the kept file"));
    case "route":
      return keepRoute(textOf(first, "the work directory"), textOf(second, "the kept file"));
    default:
      throw new Unreadable(
        `c-daemons-first-keep.ts takes inputs, clock, accounts, runs, commits, look or route, not ${command}`
      );
  }
}

if (import.meta.main) {
  try {
    const printed = main(process.argv.slice(2));
    if (printed.length > 0) process.stdout.write(`${printed.join("\n")}\n`);
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    process.stderr.write(`${error.message}\n`);
    process.exit(2);
  }
}
