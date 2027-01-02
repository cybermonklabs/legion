import { type DpopKey, importDpopKey } from "@legion/cipher-client/dpop";
import { z } from "zod";
import { issueKeySchema, projectKeySchema } from "../../shared/contract";
import { partsWithinFieldLimit, type StoreReader } from "./store";

export interface IssueTreeCut {
  to: number;
  observedAt: number;
  visibleProjects?: readonly string[];
  changedIssueKeys?: readonly string[];
}

export interface IssueTreeCheckpoint {
  to: number;
  observedAt: number;
  cursor: number;
  visibilityEpoch: string | null;
  projects?: readonly string[];
}

export interface IssueTreeIssue {
  key: string;
  project: string;
  title: string | null;
  status: string | null;
  parent: string | null;
  withheld?: readonly string[];
}

export type IssueTreeProblem =
  | "unavailable"
  | "pagination"
  | "limit"
  | "visibility"
  | "changes"
  | "references";

export interface IssueTreeRead {
  state: "complete" | "partial" | "unknown";
  reason?: IssueTreeProblem;
  checkpoint: IssueTreeCheckpoint | null;
  base: number | null;
  issues: readonly IssueTreeIssue[];
  removed: readonly string[];
  freshAuthorizedKeys?: readonly string[];
}

export type IssueTreeSource = (
  cut: IssueTreeCut,
  previous: IssueTreeCheckpoint | null,
  signal: AbortSignal,
  previousIssues?: readonly IssueTreeIssue[]
) => Promise<IssueTreeRead>;

const pageSize = 250;
const maxListingRows = 50_000;
const maxListingPages = 256;
const maxListingBytes = 64 * 1024 * 1024;
const maxPageBytes = 4 * 1024 * 1024;
const requestTimeoutMs = 10_000;
const nativeIssue = z.object({
  key: issueKeySchema,
  title: z.string().min(1).nullable().optional(),
  status: z.string().min(1).nullable().optional(),
  parent: z.string().nullable().optional(),
  created_at: z.string(),
  updated_at: z.string().optional(),
});
const nativePage = z.object({
  items: z.array(z.unknown()).max(pageSize).nullable(),
  limit: z.literal(pageSize),
  offset: z.int().nonnegative(),
  total: z.int().nonnegative(),
  next: z.string().nullable(),
});
const publicKey = z.object({ project: projectKeySchema, key: issueKeySchema });
export const publicIssueTreeIssues = `/* issue tree authorized keys */
SELECT DISTINCT project, issue_key AS key FROM events.issue_lives_public
WHERE issue_key IN {keys:Array(String)} AND filed_at < fromUnixTimestamp64Milli({to:Int64}, 'UTC')`;
export const publicIssueTreeWitnesses = `/* issue tree authorized witnesses */
SELECT project, min(issue_key) AS key FROM events.issue_lives_public
WHERE project IN {projects:Array(String)} AND filed_at < fromUnixTimestamp64Milli({to:Int64}, 'UTC')
GROUP BY project`;

function projectOf(key: string): string {
  return key.slice(0, key.lastIndexOf("-"));
}

function exclusiveNativeCut(to: number): string {
  return new Date(to - 1).toISOString().replace(/Z$/, "999Z");
}

function absentOnRow(fields: string[], path: string, member: string): boolean {
  const wildcard = path.replace(/\/\d+$/, "/*");
  return fields.some(
    (field) =>
      field === path ||
      field === wildcard ||
      field === `${path}/${member}` ||
      field === `${wildcard}/${member}`
  );
}

interface ListedIssue {
  row: z.infer<typeof nativeIssue>;
  project: string;
  fields: string[];
  path: string;
}

function decodeIssue({ row, project, fields, path }: ListedIssue): IssueTreeIssue {
  const withheld = new Set<string>();
  for (const member of ["title", "status", "parent"] as const) {
    if (row[member] === undefined || absentOnRow(fields, path, member))
      withheld.add(`payload.${member}`);
  }
  const parent = issueKeySchema.safeParse(row.parent);
  if (row.parent !== null && (!parent.success || parent.data === row.key))
    withheld.add("payload.parent");
  return {
    key: row.key,
    project,
    title: withheld.has("payload.title") ? null : (row.title ?? null),
    status: withheld.has("payload.status") ? null : (row.status ?? null),
    parent: withheld.has("payload.parent") ? null : (parent.data ?? null),
    ...(withheld.size > 0 && { withheld: [...withheld] }),
  };
}

interface NativeAnswer {
  body: unknown;
  absent: string[];
}

type ReadNative = (path: string, params: Record<string, string>) => Promise<NativeAnswer>;

class NativeIssueReadError extends Error {
  constructor(readonly reason: IssueTreeProblem) {
    super("Dispatch did not return the required historical issue evidence.");
  }
}

class ListingBudget {
  rowsLeft = maxListingRows;
  pagesLeft = maxListingPages;
  bytesLeft = maxListingBytes;

  async readBody(response: Response): Promise<unknown> {
    if (response.body === null) throw new NativeIssueReadError("pagination");
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let remaining = Math.min(this.bytesLeft, maxPageBytes);
    let text = "";
    while (true) {
      const { done, value } = await reader.read();
      if (done) return JSON.parse(text + decoder.decode());
      if (value.byteLength > remaining) {
        await reader.cancel();
        throw new NativeIssueReadError("limit");
      }
      remaining -= value.byteLength;
      this.bytesLeft -= value.byteLength;
      text += decoder.decode(value, { stream: true });
    }
  }
}

async function readToken(file: string): Promise<string> {
  const token = await Bun.file(file)
    .text()
    .then(
      (text) => text.trim(),
      () => ""
    );
  if (!token || /\s/.test(token)) throw new NativeIssueReadError("unavailable");
  return token;
}

function nativeReader(
  origin: URL,
  tokenFile: string,
  dpopKey: DpopKey | null,
  cut: string,
  signal: AbortSignal,
  budget: ListingBudget
): ReadNative {
  return async (path, params) => {
    if (budget.pagesLeft <= 0 || budget.bytesLeft <= 0) throw new NativeIssueReadError("limit");
    budget.pagesLeft--;
    const url = new URL(path, origin);
    for (const [key, value] of Object.entries(params)) url.searchParams.set(key, value);
    url.searchParams.set("as_of", cut);
    const token = await readToken(tokenFile);
    const headers = new Headers({ Accept: "application/json" });
    if (dpopKey === null) {
      headers.set("Authorization", `Bearer ${token}`);
    } else {
      headers.set("Authorization", `DPoP ${token}`);
      headers.set(
        "DPoP",
        await dpopKey.proof({
          method: "GET",
          url: `${url.origin}${url.pathname}`,
          accessToken: token,
        })
      );
    }
    const response = await fetch(url, {
      headers,
      redirect: "error",
      signal: AbortSignal.any([signal, AbortSignal.timeout(requestTimeoutMs)]),
    });
    if (response.status !== 200 || response.headers.get("Dispatch-As-Of") !== cut) {
      await response.body?.cancel();
      if (response.status === 401 || response.status === 403)
        throw new NativeIssueReadError("visibility");
      throw new NativeIssueReadError(response.status === 200 ? "pagination" : "unavailable");
    }
    const absent = (response.headers.get("Dispatch-As-Of-Absent") ?? "")
      .split(",")
      .map((field) => field.trim())
      .filter(Boolean);
    return { body: await budget.readBody(response), absent };
  };
}

async function listProject(
  read: ReadNative,
  project: string,
  to: number,
  collected: Map<string, ListedIssue>,
  budget: ListingBudget,
  updatedFrom?: string
): Promise<boolean> {
  let total: number | undefined;
  let missing = false;
  for (let offset = 0; total === undefined || offset < total; offset += pageSize) {
    const response = await read("/api/v2/issues", {
      project,
      sort: "created",
      limit: String(pageSize),
      offset: String(offset),
      ...(updatedFrom !== undefined && { updated_from: updatedFrom }),
    });
    const page = nativePage.parse(response.body);
    const items = page.items ?? [];
    if (total === undefined) {
      if (page.total > budget.rowsLeft) throw new NativeIssueReadError("limit");
      budget.rowsLeft -= page.total;
      total = page.total;
    }
    if (
      page.offset !== offset ||
      page.total !== total ||
      items.length !== Math.min(pageSize, total - offset) ||
      (page.next === null) !== offset + items.length >= total
    )
      throw new Error("Dispatch changed the historical issue listing during pagination.");
    const rows = new Map<string, ListedIssue>();
    for (const [index, raw] of items.entries()) {
      const path = `/items/${index}`;
      if (absentOnRow(response.absent, path, "key")) {
        missing = true;
        continue;
      }
      const row = nativeIssue.parse(raw);
      const created = Date.parse(row.created_at);
      if (!Number.isFinite(created) || created >= to)
        throw new Error("Issue date is outside the cut.");
      if (projectOf(row.key) !== project || collected.has(row.key) || rows.has(row.key))
        throw new Error("Dispatch returned an unexpected issue in the historical listing.");
      rows.set(row.key, { row, project, fields: response.absent, path });
    }
    for (const [key, issue] of rows) collected.set(key, issue);
  }
  return !missing;
}

async function authorizedKeys(
  collected: ReadonlyMap<string, ListedIssue>,
  projects: ReadonlySet<string>,
  cut: IssueTreeCut,
  store: StoreReader,
  signal: AbortSignal
): Promise<Set<string>> {
  const visible = new Set<string>();
  const keys = [...collected.keys()];
  for (const part of partsWithinFieldLimit(keys, (key) => key)) {
    for await (const row of store(
      publicIssueTreeIssues,
      { keys: part, to: cut.to },
      (raw) => publicKey.parse(raw),
      signal,
      30,
      "activity-issue-tree-authorized-keys"
    )) {
      if (projects.has(row.project) && collected.get(row.key)?.project === row.project)
        visible.add(row.key);
    }
  }
  return visible;
}

function authorizedIssue(listing: ListedIssue, visible: ReadonlySet<string>): IssueTreeIssue {
  const issue = decodeIssue(listing);
  if (issue.parent === null || visible.has(issue.parent)) return issue;
  return { ...issue, parent: null, withheld: [...(issue.withheld ?? []), "payload.parent"] };
}

async function listChanges(
  read: ReadNative,
  projects: readonly string[],
  to: number,
  previousTo: number,
  budget: ListingBudget,
  signal: AbortSignal
): Promise<Map<string, ListedIssue> | null> {
  const changed = new Map<string, ListedIssue>();
  const since = new Date(previousTo).toISOString();
  try {
    for (const project of projects) {
      if (!(await listProject(read, project, to, changed, budget, since))) return null;
    }
    return changed;
  } catch {
    signal.throwIfAborted();
    return null;
  }
}

function changedStructure(
  changed: ReadonlyMap<string, ListedIssue>,
  census: ReadonlyMap<string, ListedIssue>,
  visible: ReadonlySet<string>,
  prior: readonly IssueTreeIssue[],
  previous: IssueTreeCheckpoint,
  checkpoint: IssueTreeCheckpoint
): IssueTreeRead | null {
  const saved = new Map(prior.map((issue) => [issue.key, issue]));
  const issues: IssueTreeIssue[] = [];
  const structuralFields = ["title", "status", "parent"] as const;
  for (const key of changed.keys()) if (!visible.has(key)) return null;
  for (const [key, { row, project, fields, path }] of census) {
    const replacement = changed.get(key);
    const retained = saved.get(key);
    const issue = replacement ? authorizedIssue(replacement, visible) : retained;
    const updated = Date.parse(row.updated_at ?? "");
    if (
      !issue ||
      issue.project !== project ||
      !Number.isFinite(updated) ||
      updated >= checkpoint.to ||
      (replacement === undefined && updated >= previous.to) ||
      absentOnRow(fields, path, "updated_at") ||
      (replacement !== undefined &&
        (replacement.row.updated_at !== row.updated_at ||
          absentOnRow(replacement.fields, replacement.path, "updated_at"))) ||
      (issue.parent !== null && !visible.has(issue.parent))
    )
      return null;
    for (const member of structuralFields) {
      if (
        absentOnRow(fields, path, member) ||
        issue.withheld?.includes(`payload.${member}`) ||
        row[member] !== issue[member]
      )
        return null;
    }
    if (!retained || structuralFields.some((member) => retained[member] !== issue[member]))
      issues.push(issue);
  }
  return {
    state: "complete",
    checkpoint,
    base: previous.cursor,
    freshAuthorizedKeys: [...visible],
    issues,
    removed: [...saved.keys()].filter((key) => !visible.has(key)),
  };
}

function failedRead(reason: IssueTreeProblem): IssueTreeRead {
  return { state: "unknown", reason, checkpoint: null, base: null, issues: [], removed: [] };
}

/** @internal Native historical issue reads for the background writer. */
export function createIssueTreeSource(
  env: NodeJS.ProcessEnv,
  store: StoreReader
): IssueTreeSource | undefined {
  const tokenFile = env.ACTIVITY_DISPATCH_TOKEN_FILE;
  const keyFile = env.ACTIVITY_DISPATCH_DPOP_KEY_FILE;
  const address = env.ACTIVITY_DISPATCH_URL;
  if (!tokenFile || !address) return undefined;
  const origin = new URL(address);
  const loopback = origin.hostname === "[::1]" || /^127(?:\.\d{1,3}){3}$/.test(origin.hostname);
  if (
    origin.username ||
    origin.password ||
    (origin.protocol !== "https:" && !(origin.protocol === "http:" && loopback))
  )
    throw new Error("Use a Dispatch HTTPS origin or a loopback HTTP address, without credentials.");
  return async (cut, previous, signal, previousIssues) => {
    signal.throwIfAborted();
    const projects = [...new Set(cut.visibleProjects ?? [])].sort();
    if (projects.length === 0) return failedRead("visibility");
    if (projects.length > maxListingPages) return failedRead("limit");
    try {
      await readToken(tokenFile);
      const dpopKey =
        keyFile === undefined
          ? null
          : await importDpopKey(await Bun.file(keyFile).text(), "Activity's Dispatch proof key");
      const nativeCut = exclusiveNativeCut(cut.to);
      const censusBudget = new ListingBudget();
      const read = nativeReader(origin, tokenFile, dpopKey, nativeCut, signal, censusBudget);
      const reuse =
        previousIssues !== undefined &&
        previousIssues.length > 0 &&
        previous?.visibilityEpoch === null &&
        previous.to < cut.to &&
        previous.observedAt <= cut.observedAt &&
        previous.projects?.length === projects.length &&
        projects.every((project, index) => previous.projects?.[index] === project)
          ? { previous, previousIssues }
          : null;
      let changed: Map<string, ListedIssue> | null = null;
      if (reuse !== null) {
        const budget = new ListingBudget();
        const readChanges = nativeReader(origin, tokenFile, dpopKey, nativeCut, signal, budget);
        changed = await listChanges(
          readChanges,
          projects,
          cut.to,
          reuse.previous.to,
          budget,
          signal
        );
      }
      const issues = new Map<string, ListedIssue>();
      let problem: IssueTreeProblem | undefined;
      const projectKeys = new Set(projects);
      for (const project of projects) {
        try {
          if (!(await listProject(read, project, cut.to, issues, censusBudget)))
            problem ??= "visibility";
        } catch (cause) {
          signal.throwIfAborted();
          if (cause instanceof NativeIssueReadError && cause.reason === "limit") {
            problem = "limit";
            break;
          }
          problem ??= cause instanceof NativeIssueReadError ? cause.reason : "pagination";
          if (problem === "visibility" || problem === "unavailable") break;
        }
      }
      const witnessed = new Set<string>();
      for await (const { project, key } of store(
        publicIssueTreeWitnesses,
        { projects, to: cut.to },
        (raw) => publicKey.parse(raw),
        signal,
        30,
        "activity-issue-tree-authorized-witnesses"
      )) {
        if (issues.get(key)?.project === project) witnessed.add(project);
      }
      if (projects.some((project) => !witnessed.has(project))) problem ??= "visibility";
      const visible = await authorizedKeys(issues, projectKeys, cut, store, signal);
      if (visible.size !== issues.size) problem ??= "visibility";
      const checkpoint = {
        to: cut.to,
        observedAt: cut.observedAt,
        cursor: cut.to,
        visibilityEpoch: null,
        projects,
      };
      if (problem === undefined && reuse !== null && changed !== null) {
        const delta = changedStructure(
          changed,
          issues,
          visible,
          reuse.previousIssues,
          reuse.previous,
          checkpoint
        );
        if (delta !== null) return delta;
      }
      const authorized = [...issues.values()]
        .filter(({ row }) => visible.has(row.key))
        .map((issue) => authorizedIssue(issue, visible));
      if (authorized.some(({ withheld }) => withheld?.includes("payload.parent")))
        problem ??= "references";
      return {
        state: problem === undefined ? "complete" : authorized.length > 0 ? "partial" : "unknown",
        ...(problem !== undefined && { reason: problem }),
        checkpoint: problem === undefined ? checkpoint : null,
        base: null,
        issues: authorized,
        removed: [],
      };
    } catch {
      signal.throwIfAborted();
      return failedRead("unavailable");
    }
  };
}
