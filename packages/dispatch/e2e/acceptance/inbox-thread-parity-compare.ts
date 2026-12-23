import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { createInflate, deflateSync, inflateSync } from "node:zlib";
import { PARITY_KINDS } from "../inbox-open-press-record";
import {
  eventReceipt,
  type PairBrowserObservation,
  type PairReceipt,
  type RegistryAnswer,
  SETTLE_BOUND_MS,
} from "../inbox-thread-pair-observations";
import {
  assertBaseStages,
  compareStages,
  differences,
  stageKey,
  withMarkStages,
} from "./inbox-thread-parity-stage-rules";

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };

/** Build B's commit, the frozen base the run's refs name. A launch gives it, so the harness holds
 *  no commit of its own, and it is read where it is used, so a module that imports this one, or a
 *  listing of the specs, needs no such variable. */
export function frozenThreadBase(): string {
  const base = process.env.DISPATCH_E2E_THREAD_BASE;
  if (base === undefined || !/^[0-9a-f]{40}$/.test(base))
    throw new Error(
      `DISPATCH_E2E_THREAD_BASE names build B's 40-hex commit, the base the run's refs name; it is ${base === undefined ? "unset" : JSON.stringify(base)}`
    );
  return base;
}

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
  responseStartAt: number | null;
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
    responseStartAt: at(timing.responseStart),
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

export interface ConversationReadActivity {
  inFlight: number;
  lastObservedAt: number | null;
  requests: {
    path: string;
    observedAt: number;
    timing: BrowserRequestTiming;
    upstream: string | null;
    status: number;
  }[];
}

export interface PairedPressSetup {
  preparedAt: number;
  dispatchedAt: number;
  finishedAt: number;
  targets: {
    row: string;
    readyAt: number;
    x: number;
    y: number;
    selectedBefore: string;
  }[];
}

/** One paired page's RUM at the release: whether the page holds the configuration its server
 *  writes (`dispatch-rum-config`) and whether the RUM SDK has loaded (`window.DD_RUM`). The SDK
 *  works on every read a page makes, so two pages that load it unequally do not get the same
 *  update under the same conditions. */
export interface PairRumState {
  config: boolean;
  sdk: boolean;
}

export interface ConversationReadSetup {
  readStart: "quiescent" | "scheduled";
  minimumIntervalMs: number;
  checkedAt: number;
  selected: ConversationReadActivity;
  control: ConversationReadActivity;
  press?: PairedPressSetup;
  rum?: { selected: PairRumState; control: PairRumState };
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
export interface PaintedApplication {
  releasedAt: number;
  releaseFrame: number;
  receipt: PairReceipt | null;
  receiptFrame: number | null;
  contentAt: number | null;
  paintedAt: number | null;
  paintedFrame: number | null;
  framePeriodMs: number;
  focusVisible: boolean;
}
export interface RegistryDeliveryRead {
  path: string;
  requestedAt: number;
  arrivedAt: number;
  hasTitle: boolean;
  held: boolean;
  forwardedAt: number;
}
export interface RegistrySideDelivery {
  pollIntervalBeforeMs: number | null;
  pollIntervalAfterMs: number | null;
  reads: RegistryDeliveryRead[];
}
/** A pair page's build: `a` the candidate, this tree's, and `b` the frozen base. */
export type PairBuild = "a" | "b";
/** Which build each page of a pair runs, and which page took the first browser. `selected` is the
 *  page the pair judges and `control` its partner: in a candidate/base pair the candidate's page
 *  and the base's. The first browser is the one launched first; its page also gets each frame
 *  command, the paired press and the held update's release before the other page. */
export interface PairSeats {
  selected: PairBuild;
  control: PairBuild;
  first: "selected" | "control";
}
/** One change delivered to a pair's two pages at one common release, with the first native frame
 *  each painted it in. */
export interface PaintedPair {
  releasedAt: number;
  seats: PairSeats;
  selected: PaintedApplication;
  control: PaintedApplication;
  selectedEvents: string[];
  controlEvents: string[];
  observations: {
    selected: PairBrowserObservation;
    control: PairBrowserObservation;
  };
  nativePaint?: {
    selected: NativePaintEvidence;
    control: NativePaintEvidence;
  };
  readSetup?: ConversationReadSetup;
  /** The pair's index in its pairing's launch (`DISPATCH_E2E_PAIR_OFFSET` plus the run's repeat
   *  index), by which the seeded positive control's build picks the pairs it delays. */
  pairIndex?: number;
  /** How many draws the delay controls' hook (`web/src/lib/e2e-delay.ts`) held one frame on the
   *  selected page, then the control page, while this update landed: its own marker of the pairs
   *  it delayed, 0 on a build without it. */
  hookDelays?: [number, number];
  /** How long after the release both pages' reads settled (`readsSettled`) with none in flight
   *  at the content read; null, missing or over `SETTLE_BOUND_MS` where they did not settle in
   *  time, so the pair has no usable answer and its content is not judged. */
  settledMs?: number | null;
}
export interface RelativeConversationUpdate extends PaintedPair {
  kind: "refresh" | "withdrawal" | "registry-rename" | "reply";
  reader: string;
  mutatedAt?: number;
  selectedContent: ConversationStage["authoritative"];
  controlContent: ConversationStage["authoritative"];
  selectedResponsePolicy: "unheld" | "held";
  controlResponsePolicy: "unheld" | "held";
  /** The name each page drew for the renamed session once both pages' reads settled. */
  titles?: { expected: string; selected: string; control: string };
  /** What each page drew, ids aliased, in the frame in which both pages had painted the change,
   *  before they settled: what only the witness safeguard reads. */
  witness?: { selected: WitnessDrawn; control: WitnessDrawn };
  /** Each page's last registry poll answer requested after the release that landed before its
   *  content was read (`freshRegistryAnswer`), null where none did: the poll is the read that
   *  carries a rename, so a page with none has no usable answer. */
  registryAnswers?: { selected: RegistryAnswer | null; control: RegistryAnswer | null };
  registryDelivery?: {
    selected: RegistrySideDelivery;
    control: RegistrySideDelivery;
  };
  /** Where the selected page's conversation, as the retention proof's stage after this update
   *  read it, differs from the frozen oracle (`stageContentDifferences`): the pair's content
   *  result, recorded apart from a crash or a missing paint. */
  mismatch?: string[];
  /** Where the stage after this update disagreed with the frozen oracle only because the
   *  oracle's read holds nothing to compare the page with: refused, not admitted, failed, or for
   *  another reader or conversation. The pair has no content result, and no usable answer. */
  oracleFailure?: string[];
  /** Where the control page's conversation, as its own stage after this update read it, differs
   *  from the frozen oracle: the control page's half of the pair's content result. */
  controlMismatch?: string[];
  /** The error of the control page's stage read after the selected page's was read: the pair
   *  keeps the selected page's content result. */
  crashedAfterRead?: string;
}

/** A page's conversation and session name as drawn in the frame both pages had painted in. */
export interface WitnessDrawn {
  drawn: ConversationStage["drawn"];
  title: string | null;
}

/** Where the two pages of a retention pair drew different content in the frame in which both
 *  had painted the change, apart from ids, which differ between the two conversations; null
 *  where the pair recorded no such frame. Only the witness safeguard reads it. */
export function relativeUpdateWitnessDifferences(
  update: RelativeConversationUpdate,
  at: string
): string[] | null {
  if (
    update.witness === undefined ||
    update.selected.paintedFrame === null ||
    update.control.paintedFrame === null
  )
    return null;
  const comparable = ({ drawn, title }: WitnessDrawn) => ({
    ...drawn,
    root: drawn.root !== null,
    turns: drawn.turns.map(({ id: _id, ...turn }) => turn),
    title,
  });
  const out: string[] = [];
  differences(
    comparable(update.witness.control),
    comparable(update.witness.selected),
    `${at}.witness`,
    out
  );
  return out;
}

export type ReplyUpdate = "add" | "edit" | "delete";
/** Every compared thread kind whose open Inbox thread takes another client's replies, with the
 *  updates those replies take: the single-build row's measured `<kind>/<update>` keys, and the
 *  early-stage kinds beside them. An agent conversation refuses an edit or a deletion of a reply
 *  (409 NOT_AN_ISSUE_MESSAGE), so it takes additions only. */
export const REPLY_PAIR_UPDATES = {
  "issue-comment": ["add", "edit", "delete"],
  "spec-comment": ["add", "edit", "delete"],
  "document-comment": ["add", "edit", "delete"],
  "unanchored-document-comment": ["add", "edit", "delete"],
  "answered-ask": ["add", "edit", "delete"],
  "issue-message": ["add", "edit", "delete"],
  agent: ["add"],
  "open-ask": ["add", "edit", "delete"],
  approval: ["add", "edit", "delete"],
  decision: ["add", "edit", "delete"],
  "decision-reply": ["add", "edit", "delete"],
  "retired-decision": ["add", "edit", "delete"],
} as const satisfies Record<string, readonly ReplyUpdate[]>;
export type ReplyPairKind = keyof typeof REPLY_PAIR_UPDATES;
export type ReplyPairKey = `${ReplyPairKind}/${ReplyUpdate}`;
export const REPLY_PAIR_KINDS = Object.keys(REPLY_PAIR_UPDATES) as ReplyPairKind[];

export function replyPairKeys(): ReplyPairKey[] {
  return REPLY_PAIR_KINDS.flatMap((kind) =>
    REPLY_PAIR_UPDATES[kind].map((update): ReplyPairKey => `${kind}/${update}`)
  );
}

/** Another client's reply change in one reader's open thread, drawn on a candidate page and a
 *  base page that hold the same stored thread. `text` is the words the change shows (add, edit)
 *  or removes (delete); `before` and `after` are each page's settled turns around the change. */
export interface ReplyUpdatePair extends PaintedPair {
  thread: ReplyPairKind;
  update: ReplyUpdate;
  reader: string;
  reply: string;
  text: string;
  mutatedAt: number;
  answeredAt: number;
  arrivals: { selected: number[]; control: number[] };
  before: { selected: Turn[]; control: Turn[] };
  /** Each page's turns once both pages' reads settled after the change: the content judged. */
  after: { selected: Turn[]; control: Turn[] };
  /** Each page's turns in the frame in which both pages had painted the change, before they
   *  settled: what only the witness safeguard reads. */
  witness?: { selected: Turn[]; control: Turn[] };
  /** How long after the wait before the change began both pages' reads settled with none in
   *  flight at the read of the turns before it; null, missing or over `SETTLE_BOUND_MS` where they
   *  did not, so the pair has no usable answer. */
  beforeSettledMs?: number | null;
  /** How many times each page's main frame navigated from the thread's open to the settle after
   *  this change: a reload, or a navigation away and back, neither of which the change may need. */
  navigations?: { selected: number; control: number };
  retired?: RetiredTimingProof;
  /** The error of a step after both pages' drawn turns were read (the retired oracle after the
   *  change, the stored reply's check): the pair keeps its content result. */
  crashedAfterRead?: string;
}

export interface RetiredQuestionState {
  reader: string;
  question: string;
  options: string[];
  state: string;
  replies: { id: string; body: string; deleted: boolean; edited: boolean }[];
  menu: { action: string; disabled: boolean }[];
  primary: { name: string; disabled: boolean } | null;
  replyComposer: boolean;
}

export interface RetiredQuestionStage {
  source: {
    commit: string;
    process: string;
    paths: string[];
    rules: string[];
  };
  facts: {
    retiredAt: string | null;
    retiredHeader: string | null;
    blockValid: boolean;
    blockId: string;
    ownBlock: boolean;
    member: boolean;
    ownerOpen: boolean;
    waitingOnPerson: string;
    answer: Json;
    readThrough: string | null;
    schema: {
      pageVersion: number;
      pageCreatable: number;
      frozenVersion: number;
      fleet: { version: number; creatable: number }[];
    };
    read: Json;
  };
  expected: RetiredQuestionState;
  drawn: Omit<RetiredQuestionState, "menu"> & {
    menu: RetiredQuestionState["menu"] | null;
    retiredNotice: boolean;
    retiredContextDrawn: boolean;
  };
}

/** The retired-decision timing pair: the retired candidate against the frozen base's live control,
 *  or a pair of one build, both pages on the live control (B/B) or on the retired document (A/A). */
export interface RetiredTimingProof {
  kind: "retired-versus-live" | "live-control-calibration" | "retired-calibration";
  selectedRoot: string;
  controlRoot: string;
  before?: RetiredQuestionStage;
  after?: RetiredQuestionStage;
  writes: { selected: string; control: string };
}
export interface NativePaintFrame {
  index: number;
  frameTimeTicks: number;
  commandedAt: number;
  completedAt: number;
  chromiumPostCompletionTimestamp: number;
  hasDamage: boolean;
  witness: boolean;
  pngSHA256: string;
}
export interface NativePaintEvidence {
  baselineWitness: boolean;
  verifiedFrames: number;
  frames: NativePaintFrame[];
  crop: { before: string; after: string; changedPixels: boolean } | null;
}

interface CalibrationRecord {
  fixture: number;
  complete: boolean;
  instrumentFailures: string[];
  error: string | null;
  reads?: ConversationReadScope[];
}
export interface ConversationCalibrationPair extends CalibrationRecord {
  kind: RelativeConversationUpdate["kind"];
  bothRootsInWindow: boolean;
  update: RelativeConversationUpdate | null;
}
export interface ReplyCalibrationPair extends CalibrationRecord {
  kind: ReplyPairKey;
  update: ReplyUpdatePair | null;
}
export type CalibrationPair = ConversationCalibrationPair | ReplyCalibrationPair;
export interface CalibrationKindSummary {
  declared: number;
  completed: number;
  incomplete: number;
  rejected: number;
  deltasFrames: number[];
  minFrames: number | null;
  medianFrames: number | null;
  maxFrames: number | null;
}
export interface CalibrationSummary {
  comparativeProofAvailable: boolean;
  byKind: Record<string, CalibrationKindSummary>;
}
/** The forms of a selected conversation's current read that fail: its reads by root
 *  answered `503 ENVOY_UNAVAILABLE`; its root soft-deleted; the reader's Inbox admission of it
 *  removed, which leaves the read itself as it was; or its reads answered with the refusal the
 *  route writes for a reader it no longer knows (`401 NO_IDENTITY`). */
export const SELECTED_FAILURES = [
  "unavailable",
  "deleted",
  "admission-removed",
  "access-lost",
] as const;
export type SelectedFailure = (typeof SELECTED_FAILURES)[number];
export interface SelectedConversationProof {
  kind: "retention" | "stale-selected" | "stale-list" | SelectedFailure;
  reader: string;
  root: string;
  stages: ConversationStage[];
  scope: ConversationReadScope;
  stale?: StaleConversationResponse;
  updates?: RelativeConversationUpdate[];
  failure?: SelectedFailureResponse;
}
/** What a failure proof compares of a drawn conversation: whether it waits, whether it says the
 *  conversation could not be drawn, and how many messages it draws. */
export interface ConversationFailureView {
  pending: boolean;
  unavailable: boolean;
  turns: number;
}
export function conversationFailureView(
  drawn: ConversationStage["drawn"]
): ConversationFailureView {
  return { pending: drawn.pending, unavailable: drawn.unavailable, turns: drawn.turns.length };
}
/** One page's refresh of its conversation, held while the test read the server's whole answer:
 *  the proxy's id for the request and the process that answered it (its response attribution),
 *  the answer's status, when the test had that answer and when the page's response finished,
 *  and every other read of the same query the page sent from the hold to the end, each with when
 *  it was sent and the status it was answered with (null where it was not answered). */
export interface HeldConversationRead {
  id: string;
  process: string | null;
  path: string;
  status: number;
  computedAt: number;
  deliveredAt: number;
  reads: { sentAt: number; status: number | null }[];
}
/** The selected conversation's read failing, in one of `SELECTED_FAILURES`, on the candidate's
 *  page and on a base page holding the same reader's control conversation. Each page's refresh
 *  is held while its older answer is computed, the failure is made current and a refresh is
 *  queued, and the older answer is then delivered last. Both builds' query client holds a refetch
 *  while a read of the same query is out (`DispatchQueryClient`, `web/src/api/query-client.ts`),
 *  so a page reads the failure only in the follow-up read that delivery lets go. */
export interface SelectedFailureResponse {
  /** Each page's drawn conversation and interaction while its read was held unanswered. */
  held: { selected: ConversationObservation; control: ConversationObservation };
  heldReads: { selected: HeldConversationRead; control: HeldConversationRead };
  /** The selected page's last answer of the session's list before the failure was made current,
   *  with when it came: the page draws the conversation from its read by root, which it reads
   *  only while the list leaves the root out (`AgentThreadBody`'s `byRoot`). */
  listed: { at: number; roots: string[] };
  /** The messages of the older answer each page's held read computed before the failure. */
  old: { selected: ConversationTurn[]; control: ConversationTurn[] };
  /** The frozen oracle's read of each page's conversation once the failure was current. */
  oracle: {
    selected: ConversationStage["authoritative"];
    control: ConversationStage["authoritative"];
  };
  /** What the frozen base answered the selected root's read by root once the failure was
   *  current. */
  rootAnswer: { status: number; roots: string[] };
  /** What each page drew once its follow-up reads of the failure were answered. */
  answered: { selected: ConversationFailureView; control: ConversationFailureView };
  changedAt: number;
  /** When both pages had been handed the live event of the refresh queued behind the hold. */
  queuedAt: number;
  releasedAt: number;
  finishedAt: number;
  /** Each page's draft, caret and focus once both pages drew the failure, and once each drew the
   *  read after recovery. */
  interaction: {
    failed: { selected: ConversationInteraction; control: ConversationInteraction };
    recovered: { selected: ConversationInteraction; control: ConversationInteraction };
  };
  /** Each page's observations from its held sample to the end. */
  observations: { selected: ConversationObservation[]; control: ConversationObservation[] };
}
/** A row's own failures after its pairs were measured, recorded on each of its records:
 *  `content` where a drawn state the row read differs, `oracle` where a stage's frozen oracle
 *  read holds no answer to compare the page with, `checks` where the instrument failed. */
export interface RowResult {
  content: string[];
  oracle: string[];
  checks: string[];
}
export interface ParityRecord {
  key: string;
  surface?: Surface;
  evidence?: { [key: string]: Json };
  legacy?: { source: string; members: string[] };
  correction?: SelectedAgentCorrection;
  selectedProof?: SelectedConversationProof;
  replyPair?: ReplyUpdatePair;
  anchoredOpen?: AnchoredOpenGeometry;
  row?: RowResult;
}
export interface ParitySnapshot {
  schema: 1;
  fixture: "inbox-thread-parity-1";
  records: ParityRecord[];
  updates: { key: string; milliseconds: number }[];
}
const CONTROLS = [
  "drop-descendant",
  "drop-answer",
  "other-branch",
  "reader-excerpt",
  "own-refresh",
  "missing-action",
  "forbidden-action",
  "mount-read",
  "wrong-read-set",
  "failed-read",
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
  "selected-deselected",
  "proof-oracle",
  "proof-extra-page",
  "proof-larger-limit",
  "proof-unrelated-read",
  "proof-window-roots",
  "proof-stale-selected",
  "proof-stale-list",
  "proof-lost-interaction",
  "proof-missing-reply-pair",
  "proof-retired-missing-content",
  "proof-retired-stale-content",
  "proof-retired-actions",
  "proof-retired-empty-control",
] as const;
export type Control = (typeof CONTROLS)[number];
/** The controls that change one record, which a kind narrows to that kind's records. */
const KIND_CONTROLS: readonly Control[] = [
  "missing-action",
  "forbidden-action",
  "mount-read",
  "wrong-read-set",
  "failed-read",
];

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
  unique(
    snapshot.records.map((record) => ({ key: stageKey(record) })),
    "records"
  );
  unique(snapshot.updates, "updates");
  for (const update of snapshot.updates) {
    if (!Number.isFinite(update.milliseconds) || update.milliseconds < 0)
      throw new Error(`invalid update duration ${update.key}`);
  }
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

/** Whether a settle time is one: recorded, and within `SETTLE_BOUND_MS`. */
function settledInTime(ms: number | null | undefined): boolean {
  return typeof ms === "number" && ms <= SETTLE_BOUND_MS;
}

/** A pair whose pages did not settle within `SETTLE_BOUND_MS` of the release, a check. */
function settleDifferences(pair: PaintedPair, at: string): string[] {
  return settledInTime(pair.settledMs)
    ? []
    : [`${at}: the pages' reads did not settle within ${SETTLE_BOUND_MS} ms of the release`];
}

/** Whether a reply pair's content can be judged: both pages' reads settled within
 *  `SETTLE_BOUND_MS` before the change, from the start of that wait, and after it, from the
 *  release. */
export function replyPairSettled(pair: ReplyUpdatePair): boolean {
  return settledInTime(pair.beforeSettledMs) && settledInTime(pair.settledMs);
}

/** Whether the frozen oracle's read at `stage` holds an answer to compare the page with. The
 *  selecting reader's read must be admitted, answered and for this conversation, with its root
 *  first. The other reader is not admitted and its page draws nothing, so for it a refused or
 *  unadmitted read is the answer; its read holds none where it was answered for the selecting
 *  reader or another conversation, where a refusal exposes messages, or where an admitted read
 *  misses its root. */
export function oracleHoldsAnswer(stage: ConversationStage, reader: string, root: string): boolean {
  const read = stage.authoritative;
  if (read.root !== root) return false;
  if (stage.key === "other-reader")
    return (
      read.reader !== reader &&
      (read.status === 200 ? !read.admitted || read.turns[0]?.id === root : read.turns.length === 0)
    );
  return (
    read.admitted && read.status === 200 && read.reader === reader && read.turns[0]?.id === root
  );
}

/** The differences of `stage` in what the page drew of the conversation, against a frozen oracle
 *  read that holds an answer to compare it with (`oracleHoldsAnswer`): the content result a
 *  retention update records for its pair. An oracle read that holds none gives no content result:
 *  its pair has no usable answer. An oracle message with no rendered words is the oracle's fault,
 *  not the page's; every other difference is in what the page drew. */
export function stageContentDifferences(
  stage: ConversationStage,
  reader: string,
  root: string
): string[] {
  if (!oracleHoldsAnswer(stage, reader, root)) return [];
  return conversationStageDifferences(stage, reader, root).filter(
    (failure) => !failure.endsWith("the authoritative message has no rendered words")
  );
}

export function firstWitnessFrame(
  frames: readonly NativePaintFrame[],
  deliveryFrame: number
): NativePaintFrame | undefined {
  return frames.find((frame) => frame.index >= deliveryFrame && frame.witness);
}

export interface PaneEdges {
  top: number;
  bottom: number;
}

/** An anchored comment thread's open once its placement settles and before the reader acts, in
 *  one layout: the edges, in the page's pixels, of the pane's scroller, of the comment's mark in
 *  the document (the union of its drawn spans), of the thread's root, and of its first unread
 *  reply. */
export interface AnchoredOpenGeometry {
  layout: "desktop" | "intermediate" | "phone";
  viewport: { width: number; height: number };
  scroller: PaneEdges | null;
  mark: PaneEdges | null;
  root: PaneEdges | null;
  firstUnread: (PaneEdges & { id: string }) | null;
}

/** The column scrolls by whole pixels while the rectangles it holds stand at fractions of one. */
const PANE_EDGE_PX = 1;

/**
 * The placed stage of an anchored thread (the same thread at its anchor) shows the first unread
 * reply with its start inside the column, and, wherever the comment's mark and that start fit in
 * the column together, the mark in view as well; only where both cannot be in view does the reply
 * win.
 */
export function anchoredOpenDifferences(
  geometry: AnchoredOpenGeometry | undefined,
  path: string
): string[] {
  if (geometry === undefined) return [`${path}: no anchored open was measured`];
  const { scroller, mark, firstUnread } = geometry;
  const at = `${path} (${geometry.layout}, ${geometry.viewport.width}x${geometry.viewport.height})`;
  if (scroller === null) return [`${at}: the pane has no scroller`];
  if (firstUnread === null) return [`${at}: no unread reply is drawn`];
  const out: string[] = [];
  const startsInColumn = (y: number) => y >= scroller.top - PANE_EDGE_PX && y < scroller.bottom;
  if (!startsInColumn(firstUnread.top))
    out.push(
      `${at}: the first unread reply ${firstUnread.id} starts at ${firstUnread.top}, outside the column ${scroller.top}..${scroller.bottom}`
    );
  if (mark === null) {
    out.push(`${at}: the comment's mark is not drawn`);
    return out;
  }
  const fit =
    Math.max(mark.bottom, firstUnread.top) - Math.min(mark.top, firstUnread.top) <=
    scroller.bottom - scroller.top;
  const markInView =
    mark.top >= scroller.top - PANE_EDGE_PX && mark.bottom <= scroller.bottom + PANE_EDGE_PX;
  if (fit && !markInView)
    out.push(
      `${at}: the comment's mark at ${mark.top}..${mark.bottom} is out of the column ${scroller.top}..${scroller.bottom}, where it and the first unread reply's start fit together`
    );
  return out;
}

function registrySideDifferences(
  side: RegistrySideDelivery,
  app: PaintedApplication,
  releasedAt: number,
  path: string,
  out: string[]
): void {
  if (
    side.pollIntervalBeforeMs !== null &&
    side.pollIntervalAfterMs !== null &&
    side.pollIntervalBeforeMs !== side.pollIntervalAfterMs
  )
    out.push(
      `${path}: registry poll cadence changed (${side.pollIntervalBeforeMs} -> ${side.pollIntervalAfterMs})`
    );
  const titled = side.reads.filter((read) => read.hasTitle);
  if (titled.length === 0) {
    out.push(`${path}: registry delivery captured no title-bearing response`);
    return;
  }
  const first = titled[0];
  if (!first.held) out.push(`${path}: first title-bearing registry response was not held`);
  if (first.arrivedAt > releasedAt)
    out.push(`${path}: held registry response arrived after common release`);
  if (first.forwardedAt < releasedAt || first.forwardedAt < app.releasedAt)
    out.push(`${path}: held registry response forwarded before common release`);
  for (const read of titled.slice(1)) {
    if (!read.held && read.arrivedAt < releasedAt)
      out.push(`${path}: unheld title-bearing registry response arrived before common release`);
  }
}

function pairDeliveryDifferences(pair: PaintedPair, at: string, out: string[]): void {
  differences(pair.selectedEvents, pair.controlEvents, `${at}.delivery.events`, out);
  const press = pair.readSetup?.press;
  if (press === undefined) out.push(`${at}: missing two-phase press setup`);
  else {
    if (
      press.targets.length !== 2 ||
      !(
        press.preparedAt <= press.dispatchedAt &&
        press.dispatchedAt <= press.finishedAt &&
        press.finishedAt <= pair.releasedAt
      ) ||
      press.targets.some(
        (target) =>
          !Number.isFinite(target.readyAt) ||
          target.readyAt > press.preparedAt ||
          !Number.isFinite(target.x) ||
          !Number.isFinite(target.y) ||
          target.row === "" ||
          target.selectedBefore === "" ||
          target.selectedBefore === target.row
      )
    )
      out.push(`${at}: invalid two-phase press setup`);
    for (const [index, side] of ["selected", "control"].entries()) {
      const target = press.targets[index];
      const observed = pair.observations[side as "selected" | "control"];
      if (
        target === undefined ||
        !observed.inputs.some(
          (input) =>
            input.kind === "pointerdown" &&
            input.row === target.row &&
            input.at >= press.dispatchedAt &&
            input.at <= press.finishedAt
        )
      )
        out.push(`${at}.${side}: prepared row has no matching real pointer input`);
    }
  }
  const rum = pair.readSetup?.rum;
  if (rum === undefined)
    out.push(`${at}: comparative proof unavailable: missing each page's RUM state at the release`);
  else if (rum.selected.config !== rum.control.config || rum.selected.sdk !== rum.control.sdk)
    out.push(
      `${at}: comparative proof unavailable: the pages load RUM unequally (selected ${JSON.stringify(rum.selected)}, control ${JSON.stringify(rum.control)})`
    );
  if (
    !Number.isFinite(pair.releasedAt) ||
    pair.selected.releasedAt !== pair.releasedAt ||
    pair.control.releasedAt !== pair.releasedAt
  )
    out.push(`${at}.delivery.release: selected and control do not share a common release instant`);
  for (const [label, app] of [
    ["selected", pair.selected],
    ["control", pair.control],
  ] as const) {
    if (!Number.isFinite(app.framePeriodMs) || app.framePeriodMs <= 0)
      out.push(`${at}.${label}: missing frame period`);
    if (!Number.isInteger(app.releaseFrame) || !Number.isInteger(app.receiptFrame))
      out.push(`${at}.${label}: missing browser receipt frame`);
    else if (app.receiptFrame !== null && app.receiptFrame < app.releaseFrame)
      out.push(`${at}.${label}: browser receipt precedes common release frame`);
    if (
      app.receipt === null ||
      app.receipt === undefined ||
      !Number.isFinite(app.receipt.at) ||
      app.receipt.ids.length === 0
    )
      out.push(`${at}.${label}: missing browser receipt`);
    else if (app.receipt.at < app.releasedAt)
      out.push(`${at}.${label}: browser receipt precedes common release instant`);
    const observed = pair.observations?.[label];
    if (
      observed === undefined ||
      !observed.inputs.some(
        (input) => input.row !== null && Number.isFinite(input.at) && input.at <= pair.releasedAt
      ) ||
      !observed.fetches.some(
        (fetch) => Number.isFinite(fetch.calledAt) && fetch.calledAt <= pair.releasedAt
      )
    )
      out.push(`${at}.${label}: missing original input or query-start observations`);
    if (observed !== undefined && app.receipt != null) {
      const receipt = app.receipt;
      const backed =
        receipt.kind === "websocket-message"
          ? eventReceipt(observed, receipt.ids, pair.releasedAt)?.at === receipt.at
          : receipt.kind === "fetch-promise" &&
            observed.fetches.some(
              (fetch) =>
                receipt.ids.includes(`${fetch.path}:${fetch.calledAt}`) &&
                fetch.fetchFulfilledAt === receipt.at
            );
      if (!backed) out.push(`${at}.${label}: receipt is not backed by browser observations`);
    }
  }
  if (
    Number.isFinite(pair.selected.framePeriodMs) &&
    Number.isFinite(pair.control.framePeriodMs) &&
    Math.abs(pair.selected.framePeriodMs - pair.control.framePeriodMs) > 0.5
  )
    out.push(`${at}: mismatched frame schedules between selected and control`);
}

export function relativeUpdateDeliveryDifferences(
  update: RelativeConversationUpdate,
  at: string
): string[] {
  const out: string[] = [];
  pairDeliveryDifferences(update, at, out);
  if (update.kind !== "registry-rename" && update.selectedEvents.length === 0)
    out.push(`${at}: missing equal live-event delivery`);
  const expectedPolicy = update.kind === "registry-rename" ? "held" : "unheld";
  differences(expectedPolicy, update.selectedResponsePolicy, `${at}.delivery.selected`, out);
  differences(expectedPolicy, update.controlResponsePolicy, `${at}.delivery.control`, out);
  if (update.kind === "registry-rename") {
    if (update.registryDelivery === undefined)
      out.push(`${at}: missing registry delivery control record`);
    else {
      registrySideDifferences(
        update.registryDelivery.selected,
        update.selected,
        update.releasedAt,
        `${at}.registry.selected`,
        out
      );
      registrySideDifferences(
        update.registryDelivery.control,
        update.control,
        update.releasedAt,
        `${at}.registry.control`,
        out
      );
    }
  }
  return out;
}

export function relativeUpdatePaintDifferences(update: PaintedPair, at: string): string[] {
  const out: string[] = [];
  for (const [label, app] of [
    ["selected", update.selected],
    ["control", update.control],
  ] as const) {
    if (
      app.paintedFrame === null ||
      app.paintedAt === null ||
      !Number.isInteger(app.paintedFrame) ||
      !Number.isFinite(app.paintedAt)
    )
      out.push(`${at}.${label}: missing visible paint frame`);
    else if (app.receiptFrame !== null && app.paintedFrame < app.receiptFrame)
      out.push(`${at}.${label}: painted frame precedes browser receipt frame`);
    if (app.receipt != null && app.paintedAt !== null && app.paintedAt < app.receipt.at)
      out.push(`${at}.${label}: paint precedes actual browser receipt`);
    if (!app.focusVisible) out.push(`${at}.${label}: changed update was not visible in the pane`);
    const evidence = update.nativePaint?.[label];
    if (evidence === undefined) {
      out.push(`${at}.${label}: comparative proof unavailable: missing native paint evidence`);
      continue;
    }
    if (evidence.baselineWitness) out.push(`${at}.${label}: update painted before common delivery`);
    if (evidence.verifiedFrames !== evidence.frames.length + 1)
      out.push(`${at}.${label}: missing full PNG verification for every sampled frame`);
    const first = firstWitnessFrame(evidence.frames, app.receiptFrame ?? Number.POSITIVE_INFINITY);
    if (first === undefined) out.push(`${at}.${label}: no PNG witness proves visible paint`);
    else {
      differences(first.index, app.paintedFrame, `${at}.${label}.painted-frame`, out);
      differences(first.completedAt, app.paintedAt, `${at}.${label}.painted-at`, out);
    }
    for (const [index, frame] of evidence.frames.entries()) {
      if (
        !Number.isInteger(frame.index) ||
        !Number.isFinite(frame.frameTimeTicks) ||
        !Number.isFinite(frame.chromiumPostCompletionTimestamp) ||
        frame.completedAt < frame.commandedAt ||
        !/^[a-f0-9]{64}$/.test(frame.pngSHA256) ||
        (index > 0 && frame.index !== evidence.frames[index - 1].index + 1)
      )
        out.push(`${at}.${label}.frame[${index}]: invalid native paint record`);
    }
    if (evidence.crop === null || !evidence.crop.changedPixels)
      out.push(`${at}.${label}: witness frame has no changed-element paint crop`);
  }
  const selectedFrames = update.nativePaint?.selected.frames ?? [];
  const controlFrames = update.nativePaint?.control.frames ?? [];
  differences(
    selectedFrames.map((frame) => [frame.index, frame.frameTimeTicks]),
    controlFrames.map((frame) => [frame.index, frame.frameTimeTicks]),
    `${at}.paint-schedule`,
    out
  );
  const frames = paintFramesFromRelease(update);
  if (frames !== null && (frames.selected < 0 || frames.control < 0))
    out.push(`${at}: painted frame precedes common release frame`);
  return out;
}

/** Each page's first paint frame, counted from the common release, or null where either page has
 *  no whole frame count. Whether a selected page paints later than its partner is judged over a
 *  launch of pairs against identical-build pairs (`inbox-thread-parity-judge.ts`), never by one
 *  pair: two identical builds paint an update a frame apart in some pairs. */
export function paintFramesFromRelease(
  pair: PaintedPair
): { selected: number; control: number } | null {
  const { selected, control } = pair;
  if (
    selected.paintedFrame === null ||
    control.paintedFrame === null ||
    ![
      selected.paintedFrame,
      control.paintedFrame,
      selected.releaseFrame,
      control.releaseFrame,
    ].every(Number.isInteger)
  )
    return null;
  return {
    selected: selected.paintedFrame - selected.releaseFrame,
    control: control.paintedFrame - control.releaseFrame,
  };
}

export function retiredQuestionDifferences(stage: RetiredQuestionStage, at: string): string[] {
  const out: string[] = [];
  differences(frozenThreadBase(), stage.source.commit, `${at}.oracle.commit`, out);
  differences("b", stage.source.process, `${at}.oracle.process`, out);
  if (stage.source.paths.length < 5 || stage.source.rules.length < 8)
    out.push(`${at}: incomplete independent question sources`);
  const facts = stage.facts;
  if (facts.retiredAt === null || facts.retiredHeader !== "?1")
    out.push(`${at}: missing actual retirement evidence`);
  if (
    !facts.blockValid ||
    !facts.ownBlock ||
    !facts.member ||
    !facts.ownerOpen ||
    facts.waitingOnPerson !== "alice" ||
    facts.answer !== null
  )
    out.push(`${at}: unknown or ineligible retired-question facts grant no controls`);
  const schema = facts.schema;
  const minVersion = Math.min(...schema.fleet.map((process) => process.version));
  const maxCreatable = Math.max(...schema.fleet.map((process) => process.creatable));
  if (
    schema.fleet.length === 0 ||
    !Number.isInteger(schema.pageVersion) ||
    !Number.isInteger(schema.pageCreatable) ||
    schema.pageCreatable < 1 ||
    schema.frozenVersion < 1 ||
    schema.fleet.some(
      (process) => process.version !== schema.frozenVersion || process.creatable < 1
    ) ||
    schema.pageVersion < Math.max(schema.frozenVersion, maxCreatable) ||
    schema.pageCreatable > Math.min(minVersion, maxCreatable)
  )
    out.push(`${at}: unknown or read-only schema disposition grants no controls`);
  const member = (value: Json, key: string): Json | undefined =>
    value !== null && typeof value === "object" && !Array.isArray(value) ? value[key] : undefined;
  const readiness = member(facts.read, "readiness");
  if (readiness === undefined) out.push(`${at}: missing observed retirement admission`);
  else {
    differences(
      { state: "refused", code: "DOCUMENT_RETIRED", otherwise: "writable" },
      member(readiness, "admission"),
      `${at}.admission`,
      out
    );
    const token = member(readiness, "document");
    if (typeof token !== "string" || !/^sha256:[0-9a-f]{64}$/.test(token))
      out.push(`${at}: missing coherent retired-document token`);
    const node = member(readiness, "node");
    const attrs = node === undefined ? undefined : member(node, "attrs");
    if (
      node === undefined ||
      member(node, "type") !== "ask" ||
      attrs === undefined ||
      member(attrs, "blockId") !== facts.blockId ||
      (member(attrs, "invalid") != null && member(attrs, "invalid") !== "")
    )
      out.push(`${at}: readiness does not describe the independently validated selected block`);
  }
  retiredDrawnDifferences(stage, at, out);
  return out;
}

/** Where the retired document the page drew differs from its independent oracle. */
function retiredDrawnDifferences(stage: RetiredQuestionStage, at: string, out: string[]): void {
  const { retiredNotice, retiredContextDrawn, menu, ...drawn } = stage.drawn;
  const { menu: expectedMenu, ...expected } = stage.expected;
  if (!retiredNotice || !retiredContextDrawn)
    out.push(`${at}: the real retired context was not drawn`);
  differences(expected, drawn, `${at}.content-and-actions`, out);
  if (menu !== null) differences(expectedMenu, menu, `${at}.menu`, out);
}

/** One page's open thread of a retired question at one stage of a row, read as a parity capture
 *  reads a result: its turns, each reply with its New mark, and its folds. */
export interface RetiredThreadStage {
  stage: string;
  turns: Turn[];
  folds: Surface["folds"];
}

/**
 * Where a retired question's open thread differs from the base's live control of the same thread,
 * stage by stage: its folds, and its replies with their New marks. The retired correction changes
 * how the question is presented, never the thread its open card draws, so at each stage the live
 * control's thread is the one the retired card must draw. A live control that draws no fold at
 * any stage would let any retired folds pass, so it fails too.
 */
export function retiredThreadDifferences(
  retired: readonly RetiredThreadStage[],
  live: readonly RetiredThreadStage[],
  at: string
): string[] {
  const out: string[] = [];
  if (!live.some((stage) => stage.folds.length > 0))
    out.push(
      `${at}: the base live control draws no fold at any stage, so no retired fold is held to it`
    );
  differences(
    live.map((stage) => stage.stage),
    retired.map((stage) => stage.stage),
    `${at}.stages`,
    out
  );
  for (const expected of live) {
    const drawn = retired.find((stage) => stage.stage === expected.stage);
    if (drawn === undefined) continue;
    differences(expected.folds, drawn.folds, `${at}.${expected.stage}.folds`, out);
    differences(expected.turns, drawn.turns, `${at}.${expected.stage}.turns`, out);
  }
  return out;
}

/** Where a reply pair's pages drew different content once their reads settled: the thread before
 *  and after the change, and a retired document against its independent oracle. These are the
 *  pair's content result, which no frame count judges (`inbox-thread-parity-judge.ts`). A pair
 *  whose pages did not settle has none. */
export function replyPairContentDifferences(pair: ReplyUpdatePair, at: string): string[] {
  const out: string[] = [];
  if (!replyPairSettled(pair)) return out;
  pairTurnDifferences(pair, at, out);
  const proof = pair.retired;
  if (
    pair.thread === "retired-decision" &&
    (proof?.kind === "retired-versus-live" || proof?.kind === "retired-calibration")
  )
    for (const key of ["before", "after"] as const) {
      const stage = proof[key];
      if (stage !== undefined) retiredDrawnDifferences(stage, `${at}.retired.${key}`, out);
    }
  return out;
}

function pairTurnDifferences(pair: ReplyUpdatePair, at: string, out: string[]): void {
  differences(pair.before.control, pair.before.selected, `${at}.before`, out);
  differences(pair.after.control, pair.after.selected, `${at}.after`, out);
}

/** Where a reply pair's pages drew different turns in the frame in which both had painted the
 *  change, before their reads settled; null where the pair recorded no such turns. Only the
 *  witness safeguard reads it. */
export function replyPairWitnessDifferences(pair: ReplyUpdatePair, at: string): string[] | null {
  if (
    pair.witness === undefined ||
    pair.selected.paintedFrame === null ||
    pair.control.paintedFrame === null
  )
    return null;
  const out: string[] = [];
  differences(pair.witness.control, pair.witness.selected, `${at}.witness`, out);
  return out;
}

/** A reply pair's equal delivery, the same content on both pages before and after the change, a
 *  control page that shows the change, and each page's native paint evidence. `calibration` names
 *  a pair of one build, whose retired-decision pair cannot stand for the retired result. */
export function replyPairDifferences(
  pair: ReplyUpdatePair,
  at: string,
  calibration = false
): string[] {
  const out: string[] = [];
  differences("alice", pair.reader, `${at}.reader`, out);
  pairDeliveryDifferences(pair, at, out);
  if (pair.selectedEvents.length === 0) out.push(`${at}: missing equal live-event delivery`);
  if (!(pair.mutatedAt <= pair.answeredAt && pair.answeredAt <= pair.releasedAt))
    out.push(`${at}.delivery: the change was not stored before the common release`);
  for (const side of ["selected", "control"] as const) {
    const arrivals = pair.arrivals?.[side];
    const events = side === "selected" ? pair.selectedEvents : pair.controlEvents;
    if (
      arrivals === undefined ||
      arrivals.length !== events.length ||
      arrivals.some(
        (arrivedAt) =>
          !Number.isFinite(arrivedAt) || arrivedAt < pair.mutatedAt || arrivedAt > pair.releasedAt
      )
    )
      out.push(`${at}.delivery.${side}: the change's events were not held before release`);
  }
  if (pair.before.control.length === 0) out.push(`${at}: empty base control`);
  pairTurnDifferences(pair, at, out);
  const shows = (turns: readonly Turn[]) =>
    pair.text !== "" && turns.some((turn) => turn.text.includes(pair.text));
  const removes = pair.update === "delete";
  if (shows(pair.before.control) !== removes || shows(pair.after.control) === removes)
    out.push(`${at}: the base control does not show the ${pair.update}`);
  if (pair.thread === "retired-decision") {
    const proof = pair.retired;
    if (proof === undefined) out.push(`${at}: missing independent retired-question oracle`);
    else if (proof.kind !== "retired-versus-live") {
      if (!calibration) out.push(`${at}: a ${proof.kind} cannot prove the retired result`);
    } else {
      if (
        proof.selectedRoot === proof.controlRoot ||
        proof.writes.selected === proof.writes.control ||
        proof.selectedRoot === "" ||
        proof.controlRoot === "" ||
        proof.writes.selected === "" ||
        proof.writes.control === ""
      )
        out.push(`${at}: retired timing needs separate real threads and paired writes`);
      for (const key of ["before", "after"] as const) {
        const stage = proof[key];
        if (stage === undefined)
          out.push(`${at}.${key}: missing independent retired-question oracle`);
        else out.push(...retiredQuestionDifferences(stage, `${at}.retired.${key}`));
      }
      if (proof.before !== undefined && proof.after !== undefined)
        differences(
          proof.before.facts.readThrough,
          proof.after.facts.readThrough,
          `${at}.retired.read-mark`,
          out
        );
      if (pair.update === "delete" && proof.after?.drawn.menu == null)
        out.push(`${at}: missing retired-action census after the update sequence`);
    }
  }
  if (pair.crashedAfterRead !== undefined)
    out.push(`${at}: a step after the drawn turns were read failed: ${pair.crashedAfterRead}`);
  if (pair.navigations === undefined)
    out.push(`${at}: the pages' navigations from the open to the settle were not counted`);
  else
    for (const side of ["selected", "control"] as const)
      differences(0, pair.navigations[side], `${at}.navigations.${side}`, out);
  if (!settledInTime(pair.beforeSettledMs))
    out.push(
      `${at}: the pages' reads before the change did not settle within ${SETTLE_BOUND_MS} ms of the wait's start`
    );
  out.push(...settleDifferences(pair, at));
  out.push(...relativeUpdatePaintDifferences(pair, at));
  return out;
}

function calibrationFailures(pair: CalibrationPair): string[] {
  if ("bothRootsInWindow" in pair) {
    if (pair.update === null) return ["missing update"];
    return [
      ...relativeUpdateDeliveryDifferences(pair.update, pair.kind),
      ...relativeUpdatePaintDifferences(pair.update, pair.kind),
    ];
  }
  return pair.update === null
    ? ["missing update"]
    : replyPairDifferences(pair.update, pair.kind, true);
}

export function summarizeCalibration(pairs: readonly CalibrationPair[]): CalibrationSummary {
  const byKind: CalibrationSummary["byKind"] = {};
  let available = pairs.length > 0;
  for (const kind of new Set(pairs.map((pair) => pair.kind))) {
    const matching = pairs.filter((pair) => pair.kind === kind);
    const deltas: number[] = [];
    let completed = 0;
    let incomplete = 0;
    let rejected = 0;
    for (const pair of matching) {
      const update = pair.update;
      const frames = update === null ? null : paintFramesFromRelease(update);
      if (
        !pair.complete ||
        ("bothRootsInWindow" in pair && !pair.bothRootsInWindow) ||
        pair.error !== null ||
        pair.instrumentFailures.length > 0 ||
        calibrationFailures(pair).length > 0 ||
        frames === null
      ) {
        incomplete += 1;
        available = false;
        continue;
      }
      completed += 1;
      const delta = frames.selected - frames.control;
      deltas.push(delta);
      if (delta > 0) {
        rejected += 1;
        available = false;
      }
    }
    const sorted = [...deltas].sort((left, right) => left - right);
    const mid = Math.floor(sorted.length / 2);
    const median =
      sorted.length === 0
        ? null
        : sorted.length % 2 === 1
          ? sorted[mid]
          : (sorted[mid - 1] + sorted[mid]) / 2;
    byKind[kind] = {
      declared: matching.length,
      completed,
      incomplete,
      rejected,
      deltasFrames: deltas,
      minFrames: sorted.length === 0 ? null : sorted[0],
      medianFrames: median,
      maxFrames: sorted.length === 0 ? null : sorted[sorted.length - 1],
    };
  }
  return { comparativeProofAvailable: available, byKind };
}

function frozenOracleDifferences(
  read: ConversationStage["authoritative"],
  path: string,
  out: string[]
): void {
  differences(frozenThreadBase(), read.source?.commit, `${path}.oracle.commit`, out);
  differences("b", read.source?.process, `${path}.oracle.process`, out);
  differences(`/api/v1/messages/${read.root}`, read.source?.path, `${path}.oracle.path`, out);
  differences(
    "/api/v1/me/replies?kind=agent&state=inbox",
    read.source?.membershipPath,
    `${path}.oracle.membership`,
    out
  );
}

function conversationReadDifferences(scope: ConversationReadScope): string[] {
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

/** One measured selected-conversation update: both pages' frozen reads as `reader`, the same
 *  content on both pages, a nonempty control, equal delivery and each page's native paint
 *  evidence. */
export function relativeUpdateDifferences(
  update: RelativeConversationUpdate,
  reader: string,
  at: string
): string[] {
  const out: string[] = [];
  frozenOracleDifferences(update.selectedContent, `${at}.selected`, out);
  frozenOracleDifferences(update.controlContent, `${at}.control`, out);
  differences(reader, update.reader, `${at}.reader`, out);
  differences(reader, update.selectedContent.reader, `${at}.selected.reader`, out);
  differences(reader, update.controlContent.reader, `${at}.control.reader`, out);
  differences(
    update.selectedContent.turns.map(({ id: _id, ...turn }) => turn),
    update.controlContent.turns.map(({ id: _id, ...turn }) => turn),
    `${at}.control-content`,
    out
  );
  out.push(...relativeUpdateDeliveryDifferences(update, at));
  out.push(...relativeUpdatePaintDifferences(update, at));
  if (update.controlContent.turns.length === 0) out.push(`${at}: empty base control`);
  if (update.kind === "registry-rename") {
    if (update.titles === undefined || update.titles.expected === "")
      out.push(`${at}: missing registry name evidence`);
    else {
      differences(update.titles.expected, update.titles.selected, `${at}.selected-title`, out);
      differences(update.titles.expected, update.titles.control, `${at}.control-title`, out);
    }
  }
  out.push(
    ...(update.mismatch ?? []),
    ...(update.controlMismatch ?? []),
    ...(update.oracleFailure ?? [])
  );
  if (update.crashedAfterRead !== undefined)
    out.push(`${at}: the control page's stage read failed: ${update.crashedAfterRead}`);
  out.push(...settleDifferences(update, at));
  for (const side of ["selected", "control"] as const)
    if ((update.registryAnswers?.[side] ?? null) === null)
      out.push(
        `${at}: the ${side} page applied no registry answer requested after the release before its content was read`
      );
  return out;
}

/** Whether a retention pair's content can be judged: its pages' reads settled within
 *  `SETTLE_BOUND_MS` of the release, and each page applied a registry poll answer requested after
 *  the release before its content was read; a missing record of either is no answer. */
export function relativeUpdateSettled(update: RelativeConversationUpdate): boolean {
  return (
    settledInTime(update.settledMs) &&
    (update.registryAnswers?.selected ?? null) !== null &&
    (update.registryAnswers?.control ?? null) !== null
  );
}

/** Where a selected-conversation update's pages drew different content: what each page drew
 *  after the update against the frozen oracle, as each page's stage recorded it (`mismatch` and
 *  `controlMismatch`), and the name each page drew for the renamed session. A page that drew no
 *  name records an empty name, which differs from a drawn one. This is the pair's content
 *  result, which no frame count judges (`inbox-thread-parity-judge.ts`). */
export function relativeUpdateContentDifferences(
  update: RelativeConversationUpdate,
  at: string
): string[] {
  if (!relativeUpdateSettled(update)) return [];
  const out = [...(update.mismatch ?? []), ...(update.controlMismatch ?? [])];
  if (update.titles !== undefined)
    differences(update.titles.control, update.titles.selected, `${at}.title`, out);
  return out;
}

const RETENTION_UPDATE_PATHS = [
  "selected-proof:retention.refresh",
  "selected-proof:retention.withdrawal",
  "selected-proof:retention.registry-rename",
  "selected-proof:retention.reply",
  "selected-agent-current:refresh",
  "selected-agent-current:withdrawn",
  "selected-agent-current:registry-updated",
  "selected-agent-current:replied",
];

/** The retention proof's failures that belong to its row, not to one update's pair: each
 *  update's stage and checks are its pair's own result. */
export function retentionRowFailures(proof: SelectedConversationProof): string[] {
  return selectedProofPartDifferences(proof).filter(
    (failure) =>
      !RETENTION_UPDATE_PATHS.some(
        (path) => failure.startsWith(`${path}.`) || failure.startsWith(`${path}:`)
      )
  );
}

/** Splits a row's failures by rule 1, each by the stage it names in `stages`. Where that stage's
 *  frozen oracle read holds no answer (`oracleHoldsAnswer`), its failures are the oracle's, and
 *  the pair has no usable answer. Otherwise a difference in what a page drew is content, and any
 *  other failure, the oracle's source included, is a check. */
export function splitRowFailures(
  failures: readonly string[],
  stages: readonly ConversationStage[],
  reader: string,
  root: string
): RowResult {
  const unanswered = new Set(
    stages.filter((stage) => !oracleHoldsAnswer(stage, reader, root)).map((stage) => stage.key)
  );
  const isOracle = (failure: string) =>
    unanswered.has(/^selected-agent-current:([\w-]+)[.:]/.exec(failure)?.[1] ?? "");
  const isContent = (failure: string) =>
    !isOracle(failure) &&
    /^selected-agent-current:[\w-]+\.drawn\.(?!reader)/.test(failure) &&
    !failure.endsWith("the authoritative message has no rendered words");
  return {
    content: failures.filter(isContent),
    oracle: failures.filter(isOracle),
    checks: failures.filter((failure) => !isContent(failure) && !isOracle(failure)),
  };
}

/** The start of every row check `seatDifferences` writes, which the judge reads. */
export const SEAT_CHECK = "row: off its seat:";

/** Where a read the row makes on the selected seat's `build` reached another build: `what`
 *  answered with `actual` (an entry chunk, a process) where that build's own is `expected`. Each
 *  pairing reads the other reader and the edit attempt on its own selected build, so another
 *  build's answer is a row check. */
export function seatDifferences(
  what: string,
  build: PairBuild,
  expected: string,
  actual: string | null
): string[] {
  return actual === expected
    ? []
    : [`${SEAT_CHECK} ${what} ${actual ?? "nothing"}, not build ${build}'s ${expected}`];
}

/** The check every pair of a row whose record was written before the row finished carries, so
 *  a row cut off after its pairs were recorded leaves none of them measured. */
export const ROW_UNFINISHED = "row: the row did not finish";

/** The record of `row` as written before the row finished (`finished` false) or after. */
export function rowRecord(row: RowResult, finished: boolean): RowResult {
  return finished ? row : { ...row, checks: [...row.checks, ROW_UNFINISHED] };
}

/** Records on `row` a failure after its pairs were recorded, so each of them carries it as a
 *  check and none is scored as measured. */
export function failRow(row: RowResult, error: unknown): void {
  row.checks.push(`row: the row failed after its pairs were recorded: ${String(error)}`);
}

/** A failure proof's own rules: while each page's read was held, the candidate drew what the base
 *  control drew; once the read failed, both frozen oracle reads gave the same outcome, the form
 *  took (a root read as deleted, a reader no longer admitted), and the candidate drew what the
 *  control drew. The selected page's last list answer before the failure left the root out, so it
 *  drew the conversation from its read by root. Each page's older answer was computed before the
 *  failure and delivered after the refresh was queued, the page sent no other read of its
 *  conversation until that delivery, and then sent a follow-up read that was answered. From each
 *  page's first observation that draws its failure on, every observation draws that failure; the
 *  candidate's sequence of distinct views from its held sample on is the control's; and the
 *  candidate's draft, caret and focus are the control's while held, once failed and after
 *  recovery. The stage read after recovery is judged with every other stage. */
function selectedFailureDifferences(
  proof: SelectedConversationProof,
  form: SelectedFailure,
  path: string
): string[] {
  const failure = proof.failure;
  if (failure === undefined) return [`${path}: missing failure evidence`];
  const out: string[] = [];
  const held = (observation: ConversationObservation) => ({
    pending: observation.drawn.pending,
    unavailable: observation.drawn.unavailable,
    turns: observation.drawn.turns.map(({ id: _id, ...turn }) => turn),
    interaction: observation.interaction ?? null,
  });
  differences(held(failure.held.control), held(failure.held.selected), `${path}.held`, out);
  if (failure.old.selected.length === 0 || failure.old.control.length === 0)
    out.push(`${path}: an older answer computed before the failure holds no messages`);
  frozenOracleDifferences(failure.oracle.selected, `${path}.oracle.selected`, out);
  frozenOracleDifferences(failure.oracle.control, `${path}.oracle.control`, out);
  const outcome = ({ admitted, status, code }: ConversationStage["authoritative"]) => ({
    admitted,
    status,
    code,
  });
  differences(
    outcome(failure.oracle.control),
    outcome(failure.oracle.selected),
    `${path}.oracle`,
    out
  );
  if (
    form === "deleted" &&
    failure.oracle.selected.status === 200 &&
    failure.oracle.selected.turns[0]?.deleted !== true
  )
    out.push(`${path}: the frozen oracle does not read the root as deleted`);
  if (form === "admission-removed" && failure.oracle.selected.admitted)
    out.push(`${path}: the frozen oracle still admits the reader`);
  differences(failure.answered.control, failure.answered.selected, `${path}.answered`, out);
  const sides = ["selected", "control"] as const;
  const inOrder = sides.every((side) => {
    const times = [
      failure.changedAt,
      failure.queuedAt,
      failure.releasedAt,
      failure.heldReads[side].deliveredAt,
      failure.finishedAt,
    ];
    return (
      Number.isFinite(failure.heldReads[side].computedAt) &&
      times.every(Number.isFinite) &&
      failure.heldReads[side].computedAt < failure.changedAt &&
      times.every((time, index) => index === 0 || times[index - 1] <= time)
    );
  });
  if (!inOrder) out.push(`${path}: invalid failure delivery order`);
  if (!(failure.listed.at < failure.changedAt))
    out.push(
      `${path}: no answer of the session's list reached the selected page before the failure`
    );
  else if (failure.listed.roots.includes(proof.root))
    out.push(
      `${path}: the selected page's list answer before the failure holds the root, so the page draws it from the list and never reads the failure`
    );
  type Run = { view: string; first: number; last: number };
  const runs: Record<(typeof sides)[number], Run[]> = { selected: [], control: [] };
  const views: Record<(typeof sides)[number], string[]> = { selected: [], control: [] };
  for (const side of sides) {
    const read = failure.heldReads[side];
    if (read.id === "") out.push(`${path}.${side}: the held read has no proxy id`);
    if (read.reads.some((later) => later.sentAt < read.deliveredAt))
      out.push(`${path}.${side}: the page read its conversation again while its held read was out`);
    // A dismissal leaves the conversation's read as it was, so a page owes no read
    // of it after its held answer; the row records whether each sent one.
    if (form !== "admission-removed" && !read.reads.some((later) => later.status !== null))
      out.push(`${path}.${side}: no follow-up read was answered after the held answer`);
    const start = failure.held[side];
    const samples = [
      start,
      ...failure.observations[side].filter(
        (observation) => observation.at > start.at && observation.at <= failure.finishedAt
      ),
    ];
    views[side] = samples.map((observation) =>
      JSON.stringify(conversationFailureView(observation.drawn))
    );
    for (const [index, view] of views[side].entries()) {
      const run = runs[side].at(-1);
      if (run?.view === view) run.last = samples[index].at;
      else runs[side].push({ view, first: samples[index].at, last: samples[index].at });
    }
    const failed = JSON.stringify(failure.answered[side]);
    const first = views[side].indexOf(failed);
    if (first === -1) out.push(`${path}.${side}: no observation draws the failure ${failed}`);
    for (const view of new Set(views[side].slice(first === -1 ? views[side].length : first)))
      if (view !== failed) out.push(`${path}.${side}: ${view} drawn after the failure ${failed}`);
  }
  // Admission-removed only: either build may drop the dismissed thread through a pending view of
  // one frame or none, so such a view between two settled views the other side drew is no fault.
  if (form === "admission-removed")
    for (const [side, other] of [
      ["selected", "control"],
      ["control", "selected"],
    ] as const) {
      const settled = runs[other]
        .map((run) => run.view)
        .filter((view) => !(JSON.parse(view) as ConversationFailureView).pending);
      runs[side] = runs[side].filter((run, index, all) => {
        const before = all[index - 1];
        const after = all[index + 1];
        const bracketed =
          before !== undefined &&
          after !== undefined &&
          settled.some((view, at) => view === before.view && settled[at + 1] === after.view);
        return !(
          (JSON.parse(run.view) as ConversationFailureView).pending &&
          run.last - run.first <= 34 &&
          bracketed
        );
      });
    }
  const [candidate, control] = sides.map((side) =>
    runs[side]
      .map((run) => run.view)
      .filter((view, index, all) => index === 0 || view !== all[index - 1])
  );
  if (JSON.stringify(candidate) !== JSON.stringify(control))
    out.push(
      `${path}.views: the candidate drew ${candidate.join(", ")} where the control drew ${control.join(", ")}`
    );
  for (const stage of ["failed", "recovered"] as const)
    differences(
      failure.interaction[stage].control,
      failure.interaction[stage].selected,
      `${path}.interaction.${stage}`,
      out
    );
  if (!proof.stages.some((stage) => stage.key === "recovered"))
    out.push(`${path}: missing recovered stage`);
  return out;
}

function selectedProofChecks(proofs: SelectedConversationProof[], complete: boolean): string[] {
  const out: string[] = [];
  if (complete)
    differences(
      ["retention", "stale-list", "stale-selected", ...SELECTED_FAILURES].sort(),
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
          "replied",
          "other-reader",
        ],
        proof.stages.map((stage) => stage.key),
        `${path}.stages`,
        out
      );
      const initial = proof.stages.find((stage) => stage.key === "selected")?.authoritative;
      const read = proof.stages.find((stage) => stage.key === "read")?.authoritative;
      const withdrawn = proof.stages.find((stage) => stage.key === "withdrawn")?.authoritative;
      const renamed = proof.stages.find((stage) => stage.key === "registry-updated")?.authoritative;
      const replied = proof.stages.find((stage) => stage.key === "replied")?.authoritative;
      if (!initial?.turns.some((turn) => turn.unread))
        out.push(`${path}: the selected fixture has no unread content`);
      if (read?.turns.some((turn) => turn.unread))
        out.push(`${path}: eligible read marks did not clear the selected unread set`);
      if (!withdrawn?.turns.some((turn) => turn.withdrawn))
        out.push(`${path}: the frozen oracle observed no withdrawal`);
      if (!withdrawn?.turns.some((turn) => turn.deleted))
        out.push(`${path}: the frozen oracle observed no deletion`);
      if ((replied?.turns.length ?? 0) <= (renamed?.turns.length ?? 0))
        out.push(`${path}: the frozen oracle observed no reply`);
      differences(
        ["refresh", "withdrawal", "registry-rename", "reply"],
        proof.updates?.map((update) => update.kind),
        `${path}.updates`,
        out
      );
      for (const update of proof.updates ?? [])
        out.push(...relativeUpdateDifferences(update, proof.reader, `${path}.${update.kind}`));
      continue;
    }
    if (proof.kind !== "stale-selected" && proof.kind !== "stale-list") {
      out.push(...selectedFailureDifferences(proof, proof.kind, path));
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

/** The differences of `candidate` from `base`; `kinds`, the kinds whose base completes an open,
 *  or those a narrow run recorded, are each held by one of the two recordings. */
export function compareParity(
  base: ParitySnapshot,
  candidate: ParitySnapshot,
  mode: "base" | "candidate" | "selected-agent-current" = "candidate",
  kinds: readonly string[] = PARITY_KINDS
): string[] {
  validate(base);
  validate(candidate);
  assertBaseStages(base);
  const staged = compareStages(
    mode === "base" ? structuredClone(base) : expectedCandidate(base),
    candidate,
    mode
  );
  const expected = staged.expected;
  const result = [...staged.failures];
  const actual = unique(staged.candidate.records, "records");
  for (const record of expected.records) {
    // A selected conversation outside the list window needs its focused read as the oracle.
    if (mode === "selected-agent-current" && record.key === "agent/old-window")
      selectedCorrectionDifferences(record, actual.get(record.key), result);
    // Where an anchored open stands is held to the placed stage's rule; the base's own offset is
    // no oracle for it, since the base has no unread placement.
    else if (mode !== "base" && record.anchoredOpen !== undefined)
      result.push(...anchoredOpenDifferences(actual.get(record.key)?.anchoredOpen, record.key));
    else differences(record, actual.get(record.key), record.key, result);
  }
  for (const key of actual.keys())
    if (!expected.records.some((record) => record.key === key))
      result.push(`unexpected record ${key}`);
  const updates = unique(candidate.updates, "updates");
  for (const update of expected.updates)
    if (!updates.has(update.key)) result.push(`missing update ${update.key}`);
  for (const key of updates.keys())
    if (!base.updates.some((update) => update.key === key)) result.push(`unexpected update ${key}`);
  // A kind the comparison needs that neither recording holds compared nothing of it.
  for (const kind of kinds)
    if (
      ![...base.records, ...candidate.records].some((record) => record.key.startsWith(`${kind}/`))
    )
      result.push(`${kind}: neither recording holds a record of this kind`);
  return result;
}

/** Live update times from the two single-build recordings. They come from separate runs, so
 *  they are diagnostics: the equal-delivery reply pairs (`replyPairDifferences`) judge whether
 *  a candidate update paints later. */
export function liveUpdateDiagnostics(base: ParitySnapshot, candidate: ParitySnapshot): string[] {
  const updates = unique(candidate.updates, "updates");
  return base.updates.flatMap((update) => {
    const changed = updates.get(update.key);
    return changed === undefined
      ? []
      : [
          `updates.${update.key}: candidate ${changed.milliseconds} ms, base ${update.milliseconds} ms, from separate runs`,
        ];
  });
}

function replyPairCoverageDifferences(records: readonly ParityRecord[]): string[] {
  const out: string[] = [];
  const expected = replyPairKeys().map((key) => `reply-pair/${key}`);
  for (const record of records) {
    if (record.replyPair === undefined) continue;
    if (!expected.includes(record.key)) {
      out.push(`unexpected reply pair ${record.key}`);
      continue;
    }
    differences(
      record.key,
      `reply-pair/${record.replyPair.thread}/${record.replyPair.update}`,
      `${record.key}.update`,
      out
    );
    out.push(...replyPairDifferences(record.replyPair, record.key));
  }
  for (const key of expected)
    if (!records.some((record) => record.key === key && record.replyPair !== undefined))
      out.push(`${key}: missing equal-delivery reply pair`);
  return out;
}

export function compareFrozenParity(
  base: ParitySnapshot,
  candidate: ParitySnapshot,
  kinds: readonly string[] = PARITY_KINDS
): string[] {
  // Selected conversations and reply updates need the independent paired proof, not ordinary
  // snapshot parity.
  const ordinary = (snapshot: ParitySnapshot): ParitySnapshot => ({
    ...snapshot,
    records: snapshot.records.filter(
      (record) =>
        record.key !== "agent/old-window" &&
        record.selectedProof === undefined &&
        record.replyPair === undefined
    ),
  });
  return [
    ...compareParity(ordinary(base), ordinary(candidate), "candidate", kinds),
    ...selectedProofDifferences(
      candidate.records.flatMap((record) =>
        record.selectedProof === undefined ? [] : [record.selectedProof]
      )
    ),
    ...replyPairCoverageDifferences(candidate.records),
  ];
}

/** The faulty candidate `control` makes of `snapshot`. A control that changes one record changes
 *  the first that fits it; given `kind`, the first of that kind's records (`KIND_CONTROLS`). */
export function negativeControl(
  snapshot: ParitySnapshot,
  control: Control,
  kind?: string
): ParitySnapshot {
  if (kind !== undefined && !KIND_CONTROLS.includes(control))
    throw new Error(`control ${control} takes no kind`);
  const copy = structuredClone(snapshot);
  const ofKind = (record: ParityRecord) => kind === undefined || record.key.startsWith(`${kind}/`);
  const legacy = copy.records.find((record) => record.legacy !== undefined);
  const ordinary = copy.records.find(
    (record) => record.surface !== undefined && record.legacy === undefined && ofKind(record)
  );
  const what = (thing: string) => (kind === undefined ? thing : `${thing} of ${kind}`);
  const need = <T>(value: T | undefined, thing: string): T => {
    if (value === undefined) throw new Error(`control ${control} needs ${what(thing)}`);
    return value;
  };
  if (control.startsWith("proof-")) {
    if (control.startsWith("proof-retired-")) {
      const update =
        control === "proof-retired-stale-content"
          ? "edit"
          : control === "proof-retired-actions"
            ? "delete"
            : "add";
      const pair = need(
        copy.records.find(
          (record) =>
            record.replyPair?.thread === "retired-decision" && record.replyPair.update === update
        )?.replyPair,
        `a retired ${update} pair`
      );
      const proof = need(pair.retired, "the actual retired host's proof");
      const after = need(proof.after, "the retired after-stage");
      if (control === "proof-retired-missing-content") after.drawn.replies.pop();
      else if (control === "proof-retired-stale-content")
        after.drawn.replies = structuredClone(
          need(proof.before, "the retired before-stage").drawn.replies
        );
      else if (control === "proof-retired-actions")
        need(after.drawn.menu ?? undefined, "the retired action census").push({
          action: "rewrite",
          disabled: false,
        });
      else pair.before.control = [];
      return copy;
    }
    if (control === "proof-missing-reply-pair") {
      const index = copy.records.findIndex((record) => record.replyPair !== undefined);
      if (index < 0) throw new Error(`control ${control} needs a reply pair`);
      copy.records.splice(index, 1);
      return copy;
    }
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
    } else if (control === "proof-window-roots") {
      const session = `/api/v1/agents/${retention.scope.session}/messages`;
      const window = need(
        retention.scope.requests.find((read) => {
          const url = new URL(read.path, "http://fixture");
          return url.pathname === session && url.search === "";
        }),
        "an ordinary window read"
      );
      window.roots = [...window.roots, "another-root"];
    } else if (control === "proof-lost-interaction") {
      const stale = need(
        proofs.find((proof) => proof.kind === "stale-selected")?.stale,
        "stale-selected"
      );
      const lost = { draft: null, focused: false, start: null, end: null };
      stale.after = { ...lost };
      for (const observation of stale.observations)
        if (observation.at >= stale.releasedAt && observation.at <= stale.finishedAt)
          observation.interaction = { ...lost };
    } else {
      const stale = need(
        proofs.find(
          (proof) =>
            proof.kind === (control === "proof-stale-list" ? "stale-list" : "stale-selected")
        )?.stale,
        control === "proof-stale-list" ? "stale-list" : "stale-selected"
      );
      const observation = need(
        stale.observations.find(
          (entry) => entry.at >= stale.releasedAt && entry.at <= stale.finishedAt
        ),
        "an observation after stale delivery"
      );
      observation.drawn.turns = structuredClone(stale.old.turns);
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
    else if (control === "selected-deselected") withdrawn.drawn.selected = false;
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
      copy.records.find(
        (record) =>
          record.key.startsWith("reader/") &&
          record.key.includes("bob") &&
          record.evidence !== undefined
      ),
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
      copy.records.find((record) => record.key.endsWith("/closed") && ofKind(record))?.surface,
      "a closed surface"
    ).actions.push({ name: "Forbidden reply", disabled: false });
  } else if (control === "failed-read") {
    need(
      copy.records.find(
        (record) =>
          record.key.includes("/failed/") && record.surface !== undefined && ofKind(record)
      )?.surface,
      "a failed-read surface"
    ).turns.push({ id: "unresolved", text: "Opening the document", unread: false });
  } else {
    const record = need(
      copy.records.find((record) => record.key.endsWith("/read") && ofKind(record)),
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
    const kindArguments = args.filter((arg) => arg.startsWith("--kinds="));
    const kinds =
      kindArguments.length === 0
        ? PARITY_KINDS
        : (kindArguments.at(-1)?.slice("--kinds=".length).split(",") ?? []);
    const unknown = kinds.filter((kind) => !(PARITY_KINDS as readonly string[]).includes(kind));
    if (kindArguments.length > 1 || kinds.length === 0 || unknown.length > 0)
      throw new Error(
        `--kinds takes one comma-separated list of kinds whose base completes an open (${PARITY_KINDS.join(", ")}), not ${kindArguments.join(" ")}`
      );
    const [basePath, candidatePath, option, output] = args.filter(
      (arg) =>
        !arg.startsWith("--correction=") &&
        !arg.startsWith("--selected-proof=") &&
        !arg.startsWith("--kinds=")
    );
    if (basePath === undefined || candidatePath === undefined)
      throw new Error(
        "usage: bun e2e/acceptance/inbox-thread-parity-compare.ts <base.json|directory> <candidate.json|directory> [--kinds=<kind>,...] [--correction=selected-agent-current --selected-proof=<two-build-results>] [--base|--expected-candidate <output.json>|--control=<name>[:<kind>] <output.json>]"
      );
    const base = await snapshots(basePath);
    let candidate = await snapshots(candidatePath);
    if (proofPaths[0] !== undefined) {
      const paired = await snapshots(proofPaths[0].slice("--selected-proof=".length));
      candidate.records.push(
        ...paired.records.filter(
          (record) => record.selectedProof !== undefined || record.replyPair !== undefined
        )
      );
    }
    if (option?.startsWith("--control=")) {
      const [control, kind] = option.slice("--control=".length).split(":") as [
        Control,
        string | undefined,
      ];
      if (!CONTROLS.includes(control) || output === undefined)
        throw new Error(`unknown control or missing output: ${option}`);
      candidate = negativeControl(candidate, control, kind);
      await writeFile(output, `${JSON.stringify(candidate, null, 2)}\n`);
    } else if (option === "--expected-candidate") {
      if (output === undefined) throw new Error("--expected-candidate requires an output path");
      candidate = withMarkStages(expectedCandidate(candidate));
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
        ? compareFrozenParity(base, candidate, kinds)
        : compareParity(base, candidate, mode, kinds);
    for (const line of liveUpdateDiagnostics(base, candidate)) console.log(`DIAGNOSTIC: ${line}`);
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

export interface PaintImage {
  width: number;
  height: number;
  channels: number;
  pixels: Buffer;
}

function paintPNGData(png: Uint8Array): {
  width: number;
  height: number;
  channels: number;
  compressed: Buffer;
} {
  const bytes = Buffer.from(png.buffer, png.byteOffset, png.byteLength);
  if (bytes.subarray(0, 8).toString("hex") !== "89504e470d0a1a0a")
    throw new Error("native paint evidence is not PNG");
  let width = 0;
  let height = 0;
  let channels = 0;
  const compressed: Buffer[] = [];
  for (let at = 8; at + 12 <= bytes.length; ) {
    const length = bytes.readUInt32BE(at);
    if (at + length + 12 > bytes.length) throw new Error("truncated native paint PNG");
    const kind = bytes.toString("ascii", at + 4, at + 8);
    const data = bytes.subarray(at + 8, at + 8 + length);
    if (kind === "IHDR") {
      width = data.readUInt32BE(0);
      height = data.readUInt32BE(4);
      channels = data[9] === 6 ? 4 : data[9] === 2 ? 3 : 0;
      if (data[8] !== 8 || data[12] !== 0 || channels === 0)
        throw new Error("native paint PNG requires non-interlaced 8-bit RGB or RGBA");
    } else if (kind === "IDAT") compressed.push(data);
    at += length + 12;
  }
  if (width < 1 || height < 1 || channels === 0 || width * height > 16_000_000)
    throw new Error("native paint PNG has invalid dimensions");
  return { width, height, channels, compressed: Buffer.concat(compressed) };
}

function reconstructPaintRows(
  raw: Uint8Array,
  width: number,
  channels: number,
  height: number,
  columns = width
): PaintImage {
  const rawStride = width * channels;
  const stride = columns * channels;
  if (raw.length < (rawStride + 1) * height) throw new Error("invalid native paint PNG scanlines");
  const pixels = Buffer.allocUnsafe(stride * height);
  const paeth = (left: number, up: number, corner: number) => {
    const prediction = left + up - corner;
    const a = Math.abs(prediction - left);
    const b = Math.abs(prediction - up);
    const c = Math.abs(prediction - corner);
    return a <= b && a <= c ? left : b <= c ? up : corner;
  };
  for (let y = 0; y < height; y += 1) {
    const offset = y * (rawStride + 1);
    const filter = raw[offset];
    if (filter > 4) throw new Error(`unknown native paint PNG filter ${filter}`);
    for (let x = 0; x < stride; x += 1) {
      const target = y * stride + x;
      const left = x >= channels ? pixels[target - channels] : 0;
      const up = y > 0 ? pixels[target - stride] : 0;
      const corner = y > 0 && x >= channels ? pixels[target - stride - channels] : 0;
      const add =
        filter === 0
          ? 0
          : filter === 1
            ? left
            : filter === 2
              ? up
              : filter === 3
                ? Math.floor((left + up) / 2)
                : paeth(left, up, corner);
      pixels[target] = (raw[offset + 1 + x] + add) & 255;
    }
  }
  return { width: columns, height, channels, pixels };
}

export function decodePaintPNG(png: Uint8Array): PaintImage {
  const { width, height, channels, compressed } = paintPNGData(png);
  const raw = inflateSync(compressed);
  if (raw.length !== (width * channels + 1) * height)
    throw new Error("invalid native paint PNG scanlines");
  return reconstructPaintRows(raw, width, channels, height);
}

function inflatePaintPrefix(compressed: Buffer, length: number): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const stream = createInflate();
    const chunks: Buffer[] = [];
    let size = 0;
    let done = false;
    stream.on("data", (chunk: Buffer) => {
      if (done) return;
      const taken = chunk.subarray(0, length - size);
      chunks.push(taken);
      size += taken.length;
      if (size === length) {
        done = true;
        stream.destroy();
        resolve(Buffer.concat(chunks, size));
      }
    });
    stream.on("error", (error) => {
      if (!done) {
        done = true;
        reject(error);
      }
    });
    stream.on("end", () => {
      if (!done) {
        done = true;
        reject(new Error("invalid native paint PNG scanlines"));
      }
    });
    stream.end(compressed);
  });
}

export async function paintWitnessGreenPrefix(png: Uint8Array): Promise<boolean> {
  try {
    const { width, height, channels, compressed } = paintPNGData(png);
    if (width < 3 || height < 3) throw new Error("native paint image has no witness pixel");
    const prefix = await inflatePaintPrefix(compressed, (width * channels + 1) * 3);
    return paintWitnessGreen(reconstructPaintRows(prefix, width, channels, 3, 3));
  } catch (error) {
    throw new Error(`comparative proof unavailable: native PNG prefix: ${String(error)}`, {
      cause: error,
    });
  }
}

export function verifyPaintWitnessPNG(png: Uint8Array, fast: boolean): PaintImage {
  try {
    const image = decodePaintPNG(png);
    const full = paintWitnessGreen(image);
    if (fast !== full) throw new Error(`fast witness ${fast} disagrees with full witness ${full}`);
    return image;
  } catch (error) {
    throw new Error(`comparative proof unavailable: native PNG verification: ${String(error)}`, {
      cause: error,
    });
  }
}

export function paintWitnessGreen(image: PaintImage): boolean {
  if (image.width < 3 || image.height < 3)
    throw new Error("native paint image has no witness pixel");
  const at = (2 * image.width + 2) * image.channels;
  return image.pixels[at] === 0 && image.pixels[at + 1] === 255 && image.pixels[at + 2] === 0;
}

export function cropPaintPNG(
  image: PaintImage,
  rect: { x: number; y: number; width: number; height: number }
): Buffer {
  const x = Math.max(0, Math.floor(rect.x));
  const y = Math.max(0, Math.floor(rect.y));
  const width = Math.min(image.width - x, Math.ceil(rect.width));
  const height = Math.min(image.height - y, Math.ceil(rect.height));
  if (width < 1 || height < 1) throw new Error("changed element has no visible native paint crop");
  const rows = Buffer.alloc((width * image.channels + 1) * height);
  for (let row = 0; row < height; row += 1)
    image.pixels.copy(
      rows,
      row * (width * image.channels + 1) + 1,
      ((y + row) * image.width + x) * image.channels,
      ((y + row) * image.width + x + width) * image.channels
    );
  const chunk = (name: string, data: Buffer) => {
    const label = Buffer.from(name, "ascii");
    const out = Buffer.alloc(data.length + 12);
    out.writeUInt32BE(data.length, 0);
    label.copy(out, 4);
    data.copy(out, 8);
    let crc = 0xffffffff;
    for (const byte of Buffer.concat([label, data])) {
      crc ^= byte;
      for (let bit = 0; bit < 8; bit += 1) crc = (crc >>> 1) ^ (crc & 1 ? 0xedb88320 : 0);
    }
    out.writeUInt32BE((crc ^ 0xffffffff) >>> 0, data.length + 8);
    return out;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = image.channels === 4 ? 6 : 2;
  return Buffer.concat([
    Buffer.from("89504e470d0a1a0a", "hex"),
    chunk("IHDR", header),
    chunk("IDAT", deflateSync(rows)),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

export async function withPaintDeadline<T>(
  stage: string,
  operation: () => Promise<T>,
  milliseconds: number,
  lastObserved: () => unknown
): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    if (milliseconds <= 0) throw new Error("native-paint observation budget exhausted");
    return await Promise.race([
      Promise.resolve().then(operation),
      new Promise<never>((_, reject) => {
        timer = setTimeout(
          () => reject(new Error(`no answer in ${milliseconds} ms`)),
          milliseconds
        );
      }),
    ]);
  } catch (error) {
    throw new Error(
      `native paint ${stage}: ${String(error)}; last=${JSON.stringify(lastObserved())}`,
      { cause: error }
    );
  } finally {
    clearTimeout(timer);
  }
}

export function refetchIntervalWaitMs(
  lastStartedAt: readonly (number | null)[],
  now: number,
  intervalMs: number
): number {
  let wait = 0;
  for (const startedAt of lastStartedAt)
    if (startedAt !== null) wait = Math.max(wait, startedAt + intervalMs - now);
  return wait;
}

export function browserReceiptFrame(
  receipt: PairReceipt | null,
  frames: readonly NativePaintFrame[]
): number | null {
  if (receipt === null) return null;
  let frame = 0;
  for (const candidate of frames) if (candidate.commandedAt <= receipt.at) frame = candidate.index;
  return frame;
}
