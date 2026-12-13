import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
export interface Turn {
  id: string;
  text: string;
  unread: boolean;
}
export interface Surface {
  turns: Turn[];
  actions: { name: string; disabled: boolean }[];
  folds: { name: string; expanded: boolean }[];
  quotes: string[];
}
export interface ConversationTurn {
  id: string;
  body: string;
  deleted: boolean;
  edited: boolean;
  withdrawn: boolean;
  unread: boolean;
}
export interface ConversationStage {
  key: string;
  authoritative: {
    reader: string;
    root: string;
    admitted: boolean;
    status: number;
    code: string | null;
    turns: ConversationTurn[];
  };
  drawn: {
    reader: string;
    root: string | null;
    selected: boolean;
    unavailable: boolean;
    pending: boolean;
    expanded: boolean;
    turns: ConversationTurn[];
  };
}
export interface SelectedAgentCorrection {
  kind: "selected-agent-current";
  reader: string;
  root: string;
  stages: ConversationStage[];
}
export interface ParityRecord {
  key: string;
  surface?: Surface;
  evidence?: { [key: string]: Json };
  legacy?: { source: string; members: string[] };
  correction?: SelectedAgentCorrection;
}
export interface ParitySnapshot {
  schema: 1;
  fixture: "inbox-thread-parity-1";
  records: ParityRecord[];
  updates: { key: string; milliseconds: number }[];
}
export const CONTROLS = [
  "drop-descendant",
  "drop-answer",
  "other-branch",
  "reader-excerpt",
  "own-refresh",
  "missing-action",
  "forbidden-action",
  "mount-read",
  "wrong-read-set",
  "selected-blank",
  "selected-stale",
  "selected-withdrawn",
  "selected-deleted",
  "selected-access",
  "selected-not-found",
  "selected-unavailable",
  "selected-reader",
  "selected-other-conversation",
  "selected-cross-reader",
] as const;
export type Control = (typeof CONTROLS)[number];

function unique<T extends { key: string }>(items: T[], what: string): Map<string, T> {
  const result = new Map<string, T>();
  for (const item of items) {
    if (typeof item.key !== "string" || result.has(item.key))
      throw new Error(`${what}: missing or duplicate key ${item.key}`);
    result.set(item.key, item);
  }
  return result;
}

function validate(snapshot: ParitySnapshot): void {
  if (
    snapshot.schema !== 1 ||
    snapshot.fixture !== "inbox-thread-parity-1" ||
    !Array.isArray(snapshot.records) ||
    snapshot.records.length === 0 ||
    !Array.isArray(snapshot.updates)
  ) {
    throw new Error("not a complete Inbox parity snapshot (schema 1)");
  }
  unique(snapshot.records, "records");
  unique(snapshot.updates, "updates");
  for (const update of snapshot.updates) {
    if (!Number.isFinite(update.milliseconds) || update.milliseconds < 0)
      throw new Error(`invalid update duration ${update.key}`);
  }
}

function differences(base: unknown, candidate: unknown, path: string, out: string[]): void {
  if (Object.is(base, candidate)) return;
  if (
    base === null ||
    candidate === null ||
    typeof base !== "object" ||
    typeof candidate !== "object"
  ) {
    out.push(`${path}: ${JSON.stringify(base)} -> ${JSON.stringify(candidate)}`);
    return;
  }
  if (Array.isArray(base) !== Array.isArray(candidate)) {
    out.push(`${path}: different value kinds`);
    return;
  }
  const left = base as Record<string, unknown>;
  const right = candidate as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  if (Array.isArray(base) && Array.isArray(candidate) && base.length !== candidate.length)
    out.push(`${path}.length: ${base.length} -> ${candidate.length}`);
  for (const key of keys) differences(left[key], right[key], `${path}.${key}`, out);
}

export function expectedCandidate(base: ParitySnapshot): ParitySnapshot {
  validate(base);
  const expected = structuredClone(base);
  const sources = unique(base.records, "records");
  for (const record of expected.records) {
    if (record.legacy !== undefined) {
      const source = sources.get(record.legacy.source)?.surface;
      if (source === undefined || record.surface === undefined)
        throw new Error(`legacy source missing: ${record.key}`);
      const drawn = record.surface.turns;
      record.surface.turns = source.turns.filter((turn) =>
        record.legacy?.members.includes(turn.id)
      );
      if (record.surface.turns.length !== record.legacy.members.length)
        throw new Error(`legacy members missing from reference surface: ${record.key}`);
      for (const turn of drawn) {
        const changed: string[] = [];
        differences(
          turn,
          record.surface.turns.find((recovered) => recovered.id === turn.id),
          `${record.key}.turn.${turn.id}`,
          changed
        );
        if (changed.length > 0)
          throw new Error(`legacy reference changes an already drawn turn: ${changed.join("; ")}`);
      }
      record.surface.folds = record.surface.turns.slice(1, -2).some((turn) => !turn.unread)
        ? [{ name: "Show fewer replies", expanded: true }]
        : [];
    }
    // Only reply-block data may differ between the shared owner list and the acting reader.
    if (record.key.startsWith("reader/") && record.evidence?.focused !== undefined) {
      record.evidence.used = record.evidence.focused;
    }
  }
  return expected;
}

const SELECTED_STAGES = [
  "selected",
  "read",
  "edit-refused",
  "withdrawn",
  "registry-updated",
  "other-reader",
] as const;

export function conversationStageDifferences(
  stage: ConversationStage,
  reader: string,
  root: string
): string[] {
  const out: string[] = [];
  const path = `selected-agent-current:${stage.key}`;
  const read = stage.authoritative;
  const drawn = stage.drawn;
  if (stage.key === "other-reader") {
    if (read.reader === reader) out.push(`${path}: the other reader is the selecting reader`);
  } else {
    differences(reader, read.reader, `${path}.authoritative.reader`, out);
    differences(true, read.admitted, `${path}.authoritative.admitted`, out);
  }
  differences(read.reader, drawn.reader, `${path}.drawn.reader`, out);
  differences(root, read.root, `${path}.authoritative.conversation`, out);
  if (read.status !== 200 && read.turns.length > 0)
    out.push(`${path}.authoritative: a refused or unavailable read exposes messages`);
  if (!read.admitted) {
    differences(false, drawn.selected, `${path}.drawn.selected`, out);
    differences(0, drawn.turns.length, `${path}.drawn.turns.length`, out);
    return out;
  }
  differences(true, drawn.selected, `${path}.drawn.selected`, out);
  differences(false, drawn.pending, `${path}.drawn.pending`, out);
  if (read.status !== 200) {
    differences(true, drawn.unavailable, `${path}.drawn.unavailable`, out);
    differences(0, drawn.turns.length, `${path}.drawn.turns.length`, out);
    return out;
  }
  if (read.turns[0]?.id !== root) out.push(`${path}.authoritative: the read misses its root`);
  differences(false, drawn.unavailable, `${path}.drawn.unavailable`, out);
  differences(true, drawn.expanded, `${path}.drawn.expanded`, out);
  differences(root, drawn.root, `${path}.drawn.conversation`, out);
  differences(read.turns.length, drawn.turns.length, `${path}.drawn.turns.length`, out);
  for (const [index, want] of read.turns.entries()) {
    const got = drawn.turns[index];
    const at = `${path}.drawn.turns.${index}`;
    if (got === undefined) continue;
    for (const field of ["id", "deleted", "edited", "withdrawn", "unread"] as const)
      differences(want[field], got[field], `${at}.${field}`, out);
    if (want.deleted) differences("", got.body, `${at}.body`, out);
    else if (want.body === "") out.push(`${at}: the authoritative message has no rendered words`);
    else if (got.body.replace(/\s+/g, "") !== want.body.replace(/\s+/g, ""))
      out.push(`${at}.body: ${JSON.stringify(got.body)} -> expected ${JSON.stringify(want.body)}`);
  }
  return out;
}

export function isThreadRegistryRead(url: URL, session: string): boolean {
  return (
    url.pathname === "/api/v1/agents" ||
    (url.pathname === "/api/v1/agents/states" && url.searchParams.getAll("id").includes(session))
  );
}

export function threadRegistryHasTitle(body: unknown, session: string, title: string): boolean {
  const rows = Array.isArray(body)
    ? body
    : body !== null && typeof body === "object" && "items" in body
      ? body.items
      : undefined;
  return (
    Array.isArray(rows) &&
    rows.some(
      (row: unknown) =>
        row !== null &&
        typeof row === "object" &&
        "session_id" in row &&
        row.session_id === session &&
        "title" in row &&
        row.title === title
    )
  );
}

/** One check of the candidate's page against the build before: which build the page's API was
 *  pinned to, the conversation read that build answered at the refresh the stage protects (null
 *  where the page made none there), and what the pane drew beside that build's authoritative read.
 */
export interface ReversePinStage {
  key: string;
  upstream: "a" | "b";
  answer: { path: string; upstream: "a" | "b"; holdsRoot: boolean } | null;
  release: boolean;
  stage: ConversationStage;
}

export function reversePinDifferences(entry: ReversePinStage, root: string): string[] {
  const out: string[] = [];
  const path = `new-client:${entry.key}`;
  if (entry.upstream === "b" && entry.answer === null)
    out.push(`${path}.answer: no observed base answer`);
  if (entry.answer !== null)
    differences(entry.upstream, entry.answer.upstream, `${path}.answer.upstream`, out);
  // The build before ignores `root` and answers its window: an omission there is no absence.
  if (entry.upstream === "b" && entry.answer?.holdsRoot === false) {
    differences(true, entry.release, `${path}.release`, out);
    differences(true, entry.stage.drawn.selected, `${path}.drawn.selected`, out);
    differences(false, entry.stage.drawn.pending, `${path}.drawn.pending`, out);
    differences(0, entry.stage.drawn.turns.length, `${path}.drawn.turns.length`, out);
    return out;
  }
  differences(false, entry.release, `${path}.release`, out);
  for (const failure of conversationStageDifferences(entry.stage, "alice", root))
    out.push(failure.replace(`selected-agent-current:${entry.stage.key}`, path));
  return out;
}

function withoutSelectedPresentation(record: ParityRecord): ParityRecord {
  const copy = structuredClone(record);
  delete copy.correction;
  const transitions = copy.evidence?.transitions;
  if (Array.isArray(transitions)) {
    for (const transition of transitions) {
      if (transition !== null && typeof transition === "object" && !Array.isArray(transition)) {
        delete transition.surface;
        delete transition.drawn;
      }
    }
  }
  return copy;
}

function selectedCorrectionDifferences(
  base: ParityRecord,
  candidate: ParityRecord | undefined,
  out: string[]
): void {
  differences(
    withoutSelectedPresentation(base),
    candidate === undefined ? undefined : withoutSelectedPresentation(candidate),
    base.key,
    out
  );
  const correction = candidate?.correction;
  if (correction?.kind !== "selected-agent-current") {
    out.push("selected-agent-current: missing authoritative correction evidence");
    return;
  }
  differences("alice", correction.reader, "selected-agent-current:reader", out);
  differences("agent/root", correction.root, "selected-agent-current:conversation", out);
  differences(
    SELECTED_STAGES,
    correction.stages.map((stage) => stage.key),
    "selected-agent-current:stages",
    out
  );
  for (const stage of correction.stages)
    out.push(...conversationStageDifferences(stage, correction.reader, correction.root));
  const withdrawn = correction.stages.find((stage) => stage.key === "withdrawn")?.authoritative;
  if (!withdrawn?.turns.some((turn) => turn.withdrawn))
    out.push("selected-agent-current:withdrawn: the recording withdrew no message");
  if (!withdrawn?.turns.some((turn) => turn.deleted))
    out.push("selected-agent-current:withdrawn: the recording deleted no message");
}

export function compareParity(
  base: ParitySnapshot,
  candidate: ParitySnapshot,
  mode: "base" | "candidate" | "selected-agent-current" = "candidate"
): string[] {
  validate(base);
  validate(candidate);
  const expected = mode === "base" ? structuredClone(base) : expectedCandidate(base);
  const result: string[] = [];
  const actual = unique(candidate.records, "records");
  for (const record of expected.records) {
    // The named R4 correction replaces the base's emptied pane with an authoritative read.
    if (mode === "selected-agent-current" && record.key === "agent/old-window")
      selectedCorrectionDifferences(record, actual.get(record.key), result);
    else differences(record, actual.get(record.key), record.key, result);
  }
  for (const key of actual.keys())
    if (!expected.records.some((record) => record.key === key))
      result.push(`unexpected record ${key}`);
  const updates = unique(candidate.updates, "updates");
  for (const update of expected.updates) {
    const changed = updates.get(update.key);
    if (changed === undefined) result.push(`missing update ${update.key}`);
    else if (changed.milliseconds > update.milliseconds)
      result.push(
        `updates.${update.key}: ${changed.milliseconds} ms exceeds base ${update.milliseconds} ms`
      );
  }
  for (const key of updates.keys())
    if (!base.updates.some((update) => update.key === key)) result.push(`unexpected update ${key}`);
  return result;
}

export function negativeControl(snapshot: ParitySnapshot, control: Control): ParitySnapshot {
  const copy = structuredClone(snapshot);
  const legacy = copy.records.find((record) => record.legacy !== undefined);
  const ordinary = copy.records.find(
    (record) => record.surface !== undefined && record.legacy === undefined
  );
  const need = <T>(value: T | undefined, what: string): T => {
    if (value === undefined) throw new Error(`control ${control} needs ${what}`);
    return value;
  };
  if (control.startsWith("selected-")) {
    const correction = need(
      copy.records.find((record) => record.key === "agent/old-window")?.correction,
      "a selected-agent-current recording"
    );
    const stage = (key: string) =>
      need(
        correction.stages.find((entry) => entry.key === key),
        `the ${key} stage`
      );
    const withdrawn = stage("withdrawn");
    if (control === "selected-blank") withdrawn.drawn.turns = [];
    else if (control === "selected-stale")
      withdrawn.drawn = structuredClone(stage("edit-refused").drawn);
    else if (control === "selected-withdrawn")
      need(
        withdrawn.drawn.turns.find((turn) => turn.withdrawn),
        "a withdrawn message"
      ).withdrawn = false;
    else if (control === "selected-deleted") {
      const deleted = need(
        withdrawn.drawn.turns.find((turn) => turn.deleted),
        "a deleted message"
      );
      deleted.deleted = false;
      deleted.body = "Words the deletion removed";
    } else if (control === "selected-reader") withdrawn.authoritative.reader = "another-reader";
    else if (control === "selected-other-conversation")
      withdrawn.drawn.root = "another-conversation";
    else if (control === "selected-cross-reader")
      stage("other-reader").drawn = {
        ...structuredClone(withdrawn.drawn),
        reader: stage("other-reader").authoritative.reader,
      };
    else {
      const refused = {
        "selected-access": [403, "THREAD_FORBIDDEN"],
        "selected-not-found": [404, "MESSAGE_NOT_FOUND"],
        "selected-unavailable": [503, "ENVOY_UNAVAILABLE"],
      } as const;
      const [status, code] = refused[control as keyof typeof refused];
      withdrawn.authoritative = { ...withdrawn.authoritative, status, code, turns: [] };
    }
    return copy;
  }
  if (control === "drop-descendant" || control === "drop-answer") {
    const surface = need(legacy?.surface, "a legacy subtree");
    const member = surface.turns.findIndex((turn) =>
      turn.id.includes(control === "drop-answer" ? "answer" : "descendant")
    );
    if (member < 0) throw new Error(`control ${control} found no matching member`);
    surface.turns.splice(member, 1);
  } else if (control === "other-branch") {
    need(legacy?.surface, "a legacy subtree").turns.push({
      id: "other-branch",
      text: "An unrelated branch",
      unread: false,
    });
  } else if (control === "reader-excerpt") {
    const record = need(
      copy.records.find((record) => record.key.startsWith("reader/") && record.key.includes("bob")),
      "reader bob"
    );
    need(record.evidence, "reader evidence").used = { reply_block: { text: "Alice-only passage" } };
  } else if (control === "own-refresh") {
    const record = need(
      copy.records.find((record) => record.key.endsWith("/own-send")),
      "an own-send record"
    );
    need(record.evidence, "own-send evidence").refreshed = false;
  } else if (control === "missing-action") {
    const surface = need(ordinary?.surface, "an open surface");
    if (surface.actions.length === 0) throw new Error("control missing-action needs a base action");
    surface.actions.shift();
  } else if (control === "forbidden-action") {
    need(
      copy.records.find((record) => record.key.endsWith("/closed"))?.surface,
      "a closed surface"
    ).actions.push({ name: "Forbidden reply", disabled: false });
  } else {
    const record = need(
      copy.records.find((record) => record.key.endsWith("/read")),
      "a read-mark record"
    );
    const evidence = need(record.evidence, "read-mark evidence");
    evidence[control === "mount-read" ? "mount" : "sustained"] = [
      { read_through: "2099-01-01T00:00:00Z", read_replies: ["another-thread"] },
    ];
  }
  return copy;
}

async function snapshots(path: string): Promise<ParitySnapshot> {
  const found: ParitySnapshot[] = [];
  async function visit(at: string): Promise<void> {
    for (const entry of await readdir(at, { withFileTypes: true })) {
      const name = join(at, entry.name);
      if (entry.isDirectory()) await visit(name);
      else if (entry.name === "parity.json")
        found.push(JSON.parse(await readFile(name, "utf8")) as ParitySnapshot);
    }
  }
  if (path.endsWith(".json")) return JSON.parse(await readFile(path, "utf8")) as ParitySnapshot;
  await visit(path);
  if (found.length === 0) throw new Error(`no parity.json snapshots under ${path}`);
  for (const snapshot of found) validate(snapshot);
  return {
    schema: 1,
    fixture: "inbox-thread-parity-1",
    records: found.flatMap((snapshot) => snapshot.records),
    updates: found.flatMap((snapshot) => snapshot.updates),
  };
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    const corrections = args.filter((arg) => arg.startsWith("--correction="));
    if (corrections.some((arg) => arg !== "--correction=selected-agent-current"))
      throw new Error(`unknown correction ${corrections.join(" ")}`);
    const [basePath, candidatePath, option, output] = args.filter(
      (arg) => !arg.startsWith("--correction=")
    );
    if (basePath === undefined || candidatePath === undefined)
      throw new Error(
        "usage: bun e2e/acceptance/inbox-thread-parity-compare.ts <base.json|directory> <candidate.json|directory> [--correction=selected-agent-current] [--base|--expected-candidate <output.json>|--control=<name> <output.json>]"
      );
    const base = await snapshots(basePath);
    let candidate = await snapshots(candidatePath);
    if (option?.startsWith("--control=")) {
      const control = option.slice("--control=".length) as Control;
      if (!CONTROLS.includes(control) || output === undefined)
        throw new Error(`unknown control or missing output: ${option}`);
      candidate = negativeControl(candidate, control);
      await writeFile(output, `${JSON.stringify(candidate, null, 2)}\n`);
    } else if (option === "--expected-candidate") {
      if (output === undefined) throw new Error("--expected-candidate requires an output path");
      candidate = expectedCandidate(candidate);
      await writeFile(output, `${JSON.stringify(candidate, null, 2)}\n`);
      console.log("CONTROL DATA: base-derived expected candidate; not a candidate recording");
    } else if (option !== undefined && option !== "--base") {
      throw new Error(`unknown option ${option}`);
    }
    const mode =
      option === "--base"
        ? "base"
        : corrections.length > 0
          ? "selected-agent-current"
          : "candidate";
    const failures = compareParity(base, candidate, mode);
    for (const failure of failures) console.error(`FAIL: ${failure}`);
    console.log(
      `${failures.length === 0 ? "PASS" : "FAIL"}: Inbox parity, ${base.records.length} records, ${base.updates.length} live updates`
    );
    process.exitCode = failures.length === 0 ? 0 : 1;
  } catch (error) {
    console.error(`ERROR: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 2;
  }
}
