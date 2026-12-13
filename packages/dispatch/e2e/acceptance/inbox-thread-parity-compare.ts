import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
export const FROZEN_THREAD_BASE = "d74020d5b382d8832dd4d0c84ea2475bffa7722f";

export function conversationNameSelector(session: string): string {
  return `[data-agent-name="${session}"] > a[href="/agents/${session}/live"]`;
}

export interface FrozenConversationSource {
  commit: string;
  process: "a" | "b";
  path: string;
  membershipPath: string;
}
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
    source?: FrozenConversationSource;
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

export function aliasConversationDrawn(
  drawn: ConversationStage["drawn"],
  aliases: Record<string, string>
): ConversationStage["drawn"] {
  return {
    ...drawn,
    root: drawn.root === null ? null : (aliases[drawn.root] ?? drawn.root),
    turns: drawn.turns.map((turn) => ({ ...turn, id: aliases[turn.id] ?? turn.id })),
  };
}
export interface SelectedAgentCorrection {
  kind: "selected-agent-current";
  reader: string;
  root: string;
  stages: ConversationStage[];
}
export interface BrowserRequestTiming {
  startedAt: number | null;
  sentAt: number | null;
  responseAt: number | null;
  finishedAt: number | null;
}

export function browserRequestTiming(timing: {
  startTime: number;
  requestStart: number;
  responseStart: number;
  responseEnd: number;
}): BrowserRequestTiming {
  const startedAt =
    Number.isFinite(timing.startTime) && timing.startTime >= 0 ? timing.startTime : null;
  const at = (offset: number) =>
    startedAt !== null && Number.isFinite(offset) && offset >= 0 ? startedAt + offset : null;
  return {
    startedAt,
    sentAt: at(timing.requestStart),
    responseAt: at(timing.responseStart),
    finishedAt: at(timing.responseEnd),
  };
}

export interface ConversationRequest {
  method: string;
  path: string;
  status: number;
  roots: string[];
  members: string[];
  timing?: BrowserRequestTiming;
  upstream?: string | null;
  registryTitle?: string | null;
}
export interface ConversationReadScope {
  session: string;
  root: string;
  members: string[];
  windows: string[][];
  requests: ConversationRequest[];
  registryRequests?: ConversationRequest[];
}
export interface ConversationInteraction {
  draft: string | null;
  focused: boolean;
  start: number | null;
  end: number | null;
}
export interface ConversationObservation {
  at: number;
  drawn: ConversationStage["drawn"];
  title?: string;
  interaction?: ConversationInteraction;
  frame?: boolean;
}
export interface StaleConversationResponse {
  old: ConversationStage["authoritative"];
  current: ConversationStage["authoritative"];
  returned: ConversationTurn[];
  listRoots: string[];
  oldUnread: boolean;
  computedAt: number;
  markedAt: number;
  changedAt: number;
  appliedAt: number;
  releasedAt: number;
  deliveredAt: number;
  finishedAt: number;
  before: ConversationInteraction;
  after: ConversationInteraction;
  expectedParent: string;
  actualParent: string;
  observations: ConversationObservation[];
}
export interface RelativeConversationUpdate {
  kind: "refresh" | "withdrawal" | "registry-rename";
  reader: string;
  selected: { startedAt: number; contentAt?: number; appliedAt: number };
  control: { startedAt: number; contentAt?: number; appliedAt: number };
  selectedContent: ConversationStage["authoritative"];
  controlContent: ConversationStage["authoritative"];
  selectedEvents: string[];
  controlEvents: string[];
  selectedResponsePolicy: "unheld" | "held";
  controlResponsePolicy: "unheld" | "held";
  titles?: { expected: string; selected: string; control: string };
}
export interface SelectedConversationProof {
  kind: "retention" | "stale-selected" | "stale-list";
  reader: string;
  root: string;
  stages: ConversationStage[];
  scope: ConversationReadScope;
  stale?: StaleConversationResponse;
  updates?: RelativeConversationUpdate[];
}
export interface ParityRecord {
  key: string;
  surface?: Surface;
  evidence?: { [key: string]: Json };
  legacy?: { source: string; members: string[] };
  correction?: SelectedAgentCorrection;
  selectedProof?: SelectedConversationProof;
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
  "proof-oracle",
  "proof-extra-page",
  "proof-larger-limit",
  "proof-unrelated-read",
  "proof-stale-selected",
  "proof-stale-list",
  "proof-slower-refresh",
  "proof-slower-withdrawal",
  "proof-slower-rename",
] as const;
export type Control = (typeof CONTROLS)[number];

export const CONVERSATION_TEXT_BLOCKS: readonly string[] = [
  "paragraph",
  "p",
  "blockquote",
  "codeblock",
  "code_block",
  "pre",
  "heading",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "listitem",
  "list_item",
  "li",
  "ul",
  "ol",
  "tablecell",
  "table_cell",
  "tableheader",
  "table_header",
  "td",
  "th",
  "tr",
  "hardbreak",
  "hard_break",
  "br",
];

export function conversationTreeText(node: unknown): string {
  const read = (value: unknown): string => {
    if (value === null || typeof value !== "object") return "";
    const type = "type" in value && typeof value.type === "string" ? value.type : "";
    if (type === "text") return "text" in value && typeof value.text === "string" ? value.text : "";
    const content =
      "content" in value && Array.isArray(value.content) ? value.content.map(read).join("") : "";
    return CONVERSATION_TEXT_BLOCKS.includes(type.toLowerCase()) ? `${content}\n` : content;
  };
  return read(node).replace(/\s+/g, " ").trim();
}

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
    else if (got.body !== want.body)
      out.push(`${at}.body: ${JSON.stringify(got.body)} -> expected ${JSON.stringify(want.body)}`);
  }
  return out;
}

function frozenOracleDifferences(
  read: ConversationStage["authoritative"],
  path: string,
  out: string[]
): void {
  differences(FROZEN_THREAD_BASE, read.source?.commit, `${path}.oracle.commit`, out);
  differences("b", read.source?.process, `${path}.oracle.process`, out);
  differences(`/api/v1/messages/${read.root}`, read.source?.path, `${path}.oracle.path`, out);
  differences(
    "/api/v1/me/replies?kind=agent&state=inbox",
    read.source?.membershipPath,
    `${path}.oracle.membership`,
    out
  );
}

export function conversationReadDifferences(scope: ConversationReadScope): string[] {
  const out: string[] = [];
  if (scope.requests.length === 0 || scope.windows.length === 0)
    out.push("selected-proof:reads: missing observed requests or frozen window");
  for (const [index, read] of scope.requests.entries()) {
    const path = `selected-proof:reads.${index}`;
    const url = new URL(read.path, "http://fixture");
    const sessionPath = `/api/v1/agents/${scope.session}/messages`;
    differences("GET", read.method, `${path}.method`, out);
    if (read.status <= 0) out.push(`${path}: the observed conversation response did not complete`);
    if (url.pathname === sessionPath && url.search === "") {
      if (!scope.windows.some((roots) => JSON.stringify(roots) === JSON.stringify(read.roots)))
        out.push(`${path}: ordinary window membership differs from every frozen window`);
      continue;
    }
    const selected =
      (url.pathname === sessionPath &&
        [...url.searchParams.keys()].length === 1 &&
        url.searchParams.get("root") === scope.root) ||
      (scope.members.some((id) => url.pathname === `/api/v1/messages/${id}`) && url.search === "");
    if (!selected) {
      out.push(`${path}: extra page, larger limit or unrelated conversation read ${read.path}`);
      continue;
    }
    if (read.roots.some((root) => root !== scope.root))
      out.push(`${path}: selected read hydrated another root`);
    if (read.members.some((member) => !scope.members.includes(member)))
      out.push(`${path}: selected read hydrated an unrelated member`);
  }
  return out;
}

function selectedProofChecks(proofs: SelectedConversationProof[], complete: boolean): string[] {
  const out: string[] = [];
  if (complete)
    differences(
      ["retention", "stale-list", "stale-selected"],
      proofs.map((proof) => proof.kind).sort(),
      "selected-proof:coverage",
      out
    );
  for (const proof of proofs) {
    const path = `selected-proof:${proof.kind}`;
    differences("alice", proof.reader, `${path}.reader`, out);
    differences("agent/root", proof.root, `${path}.root`, out);
    differences(proof.root, proof.scope.root, `${path}.reads.root`, out);
    out.push(...conversationReadDifferences(proof.scope));
    if (proof.stages.length === 0) out.push(`${path}: missing content stages`);
    for (const stage of proof.stages) {
      frozenOracleDifferences(stage.authoritative, `${path}.${stage.key}`, out);
      out.push(...conversationStageDifferences(stage, proof.reader, proof.root));
    }
    if (proof.kind === "retention") {
      differences(
        [
          "selected",
          "read",
          "edit-refused",
          "refresh",
          "withdrawn",
          "registry-updated",
          "other-reader",
        ],
        proof.stages.map((stage) => stage.key),
        `${path}.stages`,
        out
      );
      const initial = proof.stages.find((stage) => stage.key === "selected")?.authoritative;
      const read = proof.stages.find((stage) => stage.key === "read")?.authoritative;
      const withdrawn = proof.stages.find((stage) => stage.key === "withdrawn")?.authoritative;
      if (!initial?.turns.some((turn) => turn.unread))
        out.push(`${path}: the selected fixture has no unread content`);
      if (read?.turns.some((turn) => turn.unread))
        out.push(`${path}: eligible read marks did not clear the selected unread set`);
      if (!withdrawn?.turns.some((turn) => turn.withdrawn))
        out.push(`${path}: the frozen oracle observed no withdrawal`);
      if (!withdrawn?.turns.some((turn) => turn.deleted))
        out.push(`${path}: the frozen oracle observed no deletion`);
      differences(
        ["refresh", "withdrawal", "registry-rename"],
        proof.updates?.map((update) => update.kind),
        `${path}.updates`,
        out
      );
      for (const update of proof.updates ?? []) {
        const at = `${path}.${update.kind}`;
        frozenOracleDifferences(update.selectedContent, `${at}.selected`, out);
        frozenOracleDifferences(update.controlContent, `${at}.control`, out);
        differences(proof.reader, update.reader, `${at}.reader`, out);
        differences(proof.reader, update.selectedContent.reader, `${at}.selected.reader`, out);
        differences(proof.reader, update.controlContent.reader, `${at}.control.reader`, out);
        differences(
          update.selectedContent.turns.map(({ id: _id, ...turn }) => turn),
          update.controlContent.turns.map(({ id: _id, ...turn }) => turn),
          `${at}.control-content`,
          out
        );
        differences(update.selectedEvents, update.controlEvents, `${at}.delivery.events`, out);
        if (update.kind !== "registry-rename" && update.selectedEvents.length === 0)
          out.push(`${at}: missing equal live-event delivery`);
        differences("unheld", update.selectedResponsePolicy, `${at}.delivery.selected`, out);
        differences("unheld", update.controlResponsePolicy, `${at}.delivery.control`, out);
        differences(
          update.selected.startedAt,
          update.control.startedAt,
          `${at}.delivery.start`,
          out
        );
        const selected = update.selected.appliedAt - update.selected.startedAt;
        const control = update.control.appliedAt - update.control.startedAt;
        if (!Number.isFinite(selected) || !Number.isFinite(control) || selected < 0 || control < 0)
          out.push(`${at}: missing update application`);
        else if (selected > control)
          out.push(`${at}: selected update is slower than the nonempty base control`);
        if (update.controlContent.turns.length === 0) out.push(`${at}: empty base control`);
        if (update.kind === "registry-rename") {
          if (update.titles === undefined || update.titles.expected === "")
            out.push(`${at}: missing registry name evidence`);
          else {
            differences(
              update.titles.expected,
              update.titles.selected,
              `${at}.selected-title`,
              out
            );
            differences(update.titles.expected, update.titles.control, `${at}.control-title`, out);
          }
        }
      }
      continue;
    }
    const stale = proof.stale;
    if (stale === undefined) {
      out.push(`${path}: missing computed stale response`);
      continue;
    }
    frozenOracleDifferences(stale.old, `${path}.old`, out);
    frozenOracleDifferences(stale.current, `${path}.current`, out);
    differences(stale.old.turns, stale.returned, `${path}.old-response`, out);
    if (
      ![
        stale.computedAt,
        stale.markedAt,
        stale.changedAt,
        stale.appliedAt,
        stale.releasedAt,
        stale.deliveredAt,
        stale.finishedAt,
      ].every(Number.isFinite) ||
      stale.computedAt >= stale.changedAt ||
      stale.changedAt > stale.appliedAt ||
      stale.appliedAt > stale.releasedAt ||
      stale.releasedAt > stale.deliveredAt ||
      stale.deliveredAt > stale.finishedAt
    )
      out.push(`${path}: invalid computed-response delivery order`);
    if (
      proof.kind === "stale-list" &&
      (stale.computedAt >= stale.markedAt ||
        stale.markedAt > stale.changedAt ||
        !stale.listRoots.includes(proof.root) ||
        !stale.oldUnread ||
        !stale.old.turns.some((turn) => turn.unread))
    )
      out.push(`${path}: old-list did not preserve the selected root and pre-mark unread state`);
    if (JSON.stringify(stale.old.turns) === JSON.stringify(stale.current.turns))
      out.push(`${path}: old and new states are indistinguishable`);
    differences(stale.before, stale.after, `${path}.interaction`, out);
    differences(stale.expectedParent, stale.actualParent, `${path}.delivery-target`, out);
    const observations = stale.observations.filter(
      (observation) => observation.at >= stale.releasedAt && observation.at <= stale.finishedAt
    );
    if (observations.length === 0) out.push(`${path}: no observation after late delivery`);
    for (const observation of observations) {
      const failures = conversationStageDifferences(
        {
          key: "late-response",
          authoritative: stale.current,
          drawn: { ...observation.drawn, pending: false },
        },
        proof.reader,
        proof.root
      );
      if (failures.length > 0) out.push(`${path}: stale overwrite: ${failures.join("; ")}`);
      if (observation.interaction !== undefined)
        differences(
          stale.before,
          observation.interaction,
          `${path}.interaction-after-delivery`,
          out
        );
    }
  }
  return out;
}

export function selectedProofDifferences(proofs: SelectedConversationProof[]): string[] {
  return selectedProofChecks(proofs, true);
}

export function selectedProofPartDifferences(proof: SelectedConversationProof): string[] {
  return selectedProofChecks([proof], false);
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

export function compareFrozenParity(base: ParitySnapshot, candidate: ParitySnapshot): string[] {
  // The original base row records the defect; only the paired frozen proof judges its correction.
  const ordinary = (snapshot: ParitySnapshot): ParitySnapshot => ({
    ...snapshot,
    records: snapshot.records.filter(
      (record) => record.key !== "agent/old-window" && record.selectedProof === undefined
    ),
  });
  return [
    ...compareParity(ordinary(base), ordinary(candidate)),
    ...selectedProofDifferences(
      candidate.records.flatMap((record) =>
        record.selectedProof === undefined ? [] : [record.selectedProof]
      )
    ),
  ];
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
  if (control.startsWith("proof-")) {
    const proofs = copy.records.flatMap((record) =>
      record.selectedProof === undefined ? [] : [record.selectedProof]
    );
    const retention = need(
      proofs.find((proof) => proof.kind === "retention"),
      "retention proof"
    );
    if (control === "proof-oracle") {
      const stage = need(
        retention.stages.find((stage) => stage.key === "withdrawn"),
        "withdrawn stage"
      );
      stage.authoritative.source = {
        commit: "candidate",
        process: "a",
        path: "/api/v1/agents/session/messages?root=agent/root",
        membershipPath: "/api/v1/me/replies?kind=agent&state=inbox",
      };
      stage.authoritative.turns = [
        {
          id: retention.root,
          body: "Common wrong answer",
          deleted: false,
          edited: false,
          withdrawn: false,
          unread: false,
        },
      ];
      stage.drawn.turns = structuredClone(stage.authoritative.turns);
    } else if (
      control === "proof-extra-page" ||
      control === "proof-larger-limit" ||
      control === "proof-unrelated-read"
    ) {
      retention.scope.requests.push({
        method: "GET",
        path:
          control === "proof-unrelated-read"
            ? "/api/v1/messages/unrelated"
            : `/api/v1/agents/${retention.scope.session}/messages?${control === "proof-extra-page" ? "offset=50" : "limit=200"}`,
        status: 200,
        roots: ["unrelated"],
        members: ["unrelated"],
      });
    } else if (control === "proof-stale-selected" || control === "proof-stale-list") {
      const kind = control === "proof-stale-list" ? "stale-list" : "stale-selected";
      const stale = need(proofs.find((proof) => proof.kind === kind)?.stale, kind);
      const observation = need(
        stale.observations.find(
          (entry) => entry.at >= stale.releasedAt && entry.at <= stale.finishedAt
        ),
        "an observation after stale delivery"
      );
      observation.drawn.turns = structuredClone(stale.old.turns);
    } else {
      const kind =
        control === "proof-slower-refresh"
          ? "refresh"
          : control === "proof-slower-withdrawal"
            ? "withdrawal"
            : "registry-rename";
      const update = need(
        retention.updates?.find((entry) => entry.kind === kind),
        kind
      );
      update.selected.appliedAt = update.control.appliedAt + 1;
    }
    return copy;
  }
  if (control.startsWith("selected-")) {
    const correction = need(
      copy.records.find((record) => record.key === "agent/old-window")?.correction ??
        copy.records.find((record) => record.selectedProof?.kind === "retention")?.selectedProof,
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
    const proofPaths = args.filter((arg) => arg.startsWith("--selected-proof="));
    if (proofPaths.length > 1 || (proofPaths.length > 0 && corrections.length === 0))
      throw new Error("--selected-proof requires the named selected-agent-current correction");
    const [basePath, candidatePath, option, output] = args.filter(
      (arg) => !arg.startsWith("--correction=") && !arg.startsWith("--selected-proof=")
    );
    if (basePath === undefined || candidatePath === undefined)
      throw new Error(
        "usage: bun e2e/acceptance/inbox-thread-parity-compare.ts <base.json|directory> <candidate.json|directory> [--correction=selected-agent-current --selected-proof=<two-build-results>] [--base|--expected-candidate <output.json>|--control=<name> <output.json>]"
      );
    const base = await snapshots(basePath);
    let candidate = await snapshots(candidatePath);
    if (proofPaths[0] !== undefined) {
      const paired = await snapshots(proofPaths[0].slice("--selected-proof=".length));
      candidate.records.push(
        ...paired.records.filter((record) => record.selectedProof !== undefined)
      );
    }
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
    const failures =
      mode === "selected-agent-current"
        ? compareFrozenParity(base, candidate)
        : compareParity(base, candidate, mode);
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
