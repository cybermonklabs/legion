import { createHash } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join, relative } from "node:path";
import { seededDelay } from "../../web/src/lib/seeded-delay";
import { SETTLE_BOUND_MS } from "../inbox-thread-pair-observations";
import {
  type PaintedPair,
  type PairSeats,
  type ParitySnapshot,
  paintFramesFromRelease,
  relativeUpdateContentDifferences,
  relativeUpdateDifferences,
  relativeUpdateSettled,
  relativeUpdateWitnessDifferences,
  replyPairContentDifferences,
  replyPairDifferences,
  replyPairSettled,
  replyPairWitnessDifferences,
  SEAT_CHECK,
} from "./inbox-thread-parity-compare";

export const PAIRING_KEYS = [
  "candidate/base",
  "base/base",
  "candidate/candidate",
  "delay-control",
  "positive-control",
] as const;
export type PairingKey = (typeof PAIRING_KEYS)[number];

export interface PositiveControl {
  form: "seeded-refresh-delay";
  kind: string;
  event: string;
  rate: number;
  seed: number;
  exactLagShare: number;
}

export interface ParityLaunchConfig {
  kinds: string[];
  pairs: Record<PairingKey, number>;
  familyLevel: number;
  witnessFamilyLevel: number;
  unavailableCaps: { pairing: number; kind: number };
  delayControl: { kind: string; event: string };
  positiveControl: PositiveControl;
}

export const ARMS = ["candidate", "delay-control", "positive-control"] as const;
export type Arm = (typeof ARMS)[number];
export type Pairing = "ab" | "bb" | "aa";
export type Rows = "all" | "selected-conversation";

const SELECTED_CONVERSATION = "selected-conversation/";

export const ARM_PLAN: Record<Arm, { rows: Rows; pairings: readonly Pairing[] }> = {
  candidate: { rows: "all", pairings: ["ab", "bb", "aa"] },
  "delay-control": { rows: "selected-conversation", pairings: ["ab"] },
  "positive-control": { rows: "selected-conversation", pairings: ["ab"] },
};

export function pairingKey(arm: Arm, pairing: Pairing): PairingKey {
  if (arm !== "candidate") return arm;
  return pairing === "ab"
    ? "candidate/base"
    : pairing === "bb"
      ? "base/base"
      : "candidate/candidate";
}

const PAIRING_NAMES: Record<Arm, Record<Pairing, string>> = {
  candidate: { ab: "candidate/base", bb: "base/base", aa: "candidate/candidate" },
  "delay-control": { ab: "delay/base", bb: "base/base", aa: "delay/delay" },
  "positive-control": { ab: "positive/base", bb: "base/base", aa: "positive/positive" },
};

export interface PlannedBlock {
  arm: Arm;
  pairing: Pairing;
  first: PairSeats["first"];
  round: number;
  runs: number;
  rows: Rows;
  offset: number;
}

export interface StartedBlock extends PlannedBlock {
  job: number;
  configSha256: string;
}

export interface BlockRecord extends StartedBlock {
  exit: number;
}

export interface PairSummary {
  kind: string;
  run: string;
  index: number | null;
  recorded: boolean;
  frames: { selected: number; control: number } | null;
  hookDelays: number | null;
  partnerHookDelays: number | null;
  content: string[];
  unsettled: boolean;
  witness: string[] | null;
  oracle: string[];
  crashedAfterRead: string | null;
  checks: string[];
}

export interface BlockPairs {
  block: BlockRecord;
  pairs: PairSummary[];
  refused?: string;
}

export const COLUMNS = [
  "candidate/base",
  "base/base",
  "candidate/candidate",
  "delay control",
  "seeded chosen",
  "seeded unchosen",
] as const;
export type Column = (typeof COLUMNS)[number];

export const PAIR_STATES = [
  "no record",
  "hook count wrong",
  "content differs",
  "unpainted, content differs",
  "unsettled",
  "oracle unread",
  "crash after read",
  "paint not captured",
  "check failed",
  "later by one frame",
  "later by two or more frames",
  "not later",
] as const;
export type PairState = (typeof PAIR_STATES)[number];

export const STATE_PHRASES: Record<PairState, string> = {
  "no record": "with no record: a crash or error before the drawn state was read, or no run",
  "hook count wrong": "whose hook count the build and the seed do not explain",
  "content differs": "whose painted pages drew different content",
  "unpainted, content differs":
    "with a page that never painted the change, whose drawn states differ",
  unsettled: `whose pages' reads did not settle within ${SETTLE_BOUND_MS / 1_000} s of the release, or whose retention page applied no registry answer requested after it, so its content has no usable answer`,
  "oracle unread": "whose frozen oracle read holds nothing to compare the page with",
  "crash after read": "whose run failed after the drawn state was read, with equal content",
  "paint not captured": "with equal content but a first paint the capture did not hold",
  "check failed": "with equal content but a failed delivery, setup or paint check",
  "later by one frame": "painted exactly one frame later than the partner",
  "later by two or more frames": "painted two or more frames later than the partner",
  "not later": "painted in the partner's frame or earlier",
};

const VERDICT_STEPS = [
  { step: "harness", verdict: "no pass" },
  { step: "content", verdict: "fail" },
  { step: "instrument", verdict: "no pass" },
  { step: "frames", verdict: "fail" },
  { step: "witness", verdict: "fail" },
  { step: "seats", verdict: "no pass" },
] as const;
type VerdictStep = (typeof VERDICT_STEPS)[number]["step"];

type Cell =
  | { outcome: "later" | "not later"; cap: boolean; lag?: "exact" | "two or more" }
  | { outcome: "excluded"; cap: boolean }
  | { outcome: "fail"; cap: boolean }
  | { outcome: "no pass"; cap: boolean; step: "harness" | "instrument" };

const LATER: Cell = { outcome: "later", cap: false };
const NOT_LATER: Cell = { outcome: "not later", cap: false };
const LATER_CAPPED: Cell = { outcome: "later", cap: true };
const EXCLUDED: Cell = { outcome: "excluded", cap: true };
const FAIL: Cell = { outcome: "fail", cap: false };
const HARNESS: Cell = { outcome: "no pass", cap: false, step: "harness" };
const INSTRUMENT: Cell = { outcome: "no pass", cap: false, step: "instrument" };
const EXACT_LAG: Cell = { outcome: "later", cap: false, lag: "exact" };
const TWO_OR_MORE: Cell = { outcome: "later", cap: false, lag: "two or more" };

function row(...cells: [Cell, Cell, Cell, Cell, Cell, Cell]): Record<Column, Cell> {
  return Object.fromEntries(COLUMNS.map((column, index) => [column, cells[index]])) as Record<
    Column,
    Cell
  >;
}

const SCORING: Record<PairState, Record<Column, Cell>> = {
  "no record": row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "hook count wrong": row(HARNESS, HARNESS, HARNESS, INSTRUMENT, INSTRUMENT, INSTRUMENT),
  "content differs": row(FAIL, HARNESS, FAIL, EXCLUDED, INSTRUMENT, EXCLUDED),
  "unpainted, content differs": row(FAIL, HARNESS, FAIL, EXCLUDED, INSTRUMENT, EXCLUDED),
  unsettled: row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "oracle unread": row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "crash after read": row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "paint not captured": row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "check failed": row(LATER_CAPPED, EXCLUDED, EXCLUDED, EXCLUDED, INSTRUMENT, EXCLUDED),
  "later by one frame": row(LATER, LATER, LATER, LATER, EXACT_LAG, LATER),
  "later by two or more frames": row(LATER, LATER, LATER, LATER, TWO_OR_MORE, LATER),
  "not later": row(NOT_LATER, NOT_LATER, NOT_LATER, NOT_LATER, NOT_LATER, NOT_LATER),
};

export interface LaunchRecord {
  schema: 1;
  id: string;
  ref: string;
  jobs: number;
  rounds: number;
  pairs: Record<PairingKey, number>;
  configText: string;
}

export const HOOK_MARKERS = ["__dispatchE2EDelays", "__dispatchE2EPairIndex"] as const;
const REQUIRED_MARKERS: Record<Arm, readonly string[]> = {
  candidate: [],
  "delay-control": ["__dispatchE2EDelays"],
  "positive-control": HOOK_MARKERS,
};

export interface JobBuilds {
  job: number;
  ref: string;
  web: Record<Arm | "base", string>;
  baseServer: string;
  hooks: Record<
    "delay-control" | "positive-control",
    { commit: string; sources: Record<string, string>; env: Record<string, string> }
  >;
  markers: Record<Arm, string[]>;
}

function seededOneIn(control: PositiveControl): number {
  return Math.round(1 / control.rate);
}

export function chosenPairs(control: PositiveControl, pairs: number): number[] {
  const oneIn = seededOneIn(control);
  return Array.from({ length: pairs }, (_, index) => index).filter((index) =>
    seededDelay(control.seed, index, oneIn)
  );
}

export function validateConfig(config: ParityLaunchConfig): void {
  const kinds = new Set(config.kinds);
  if (config.kinds.length === 0 || kinds.size !== config.kinds.length)
    throw new Error("the fixed kind list is empty or names a kind twice");
  for (const key of PAIRING_KEYS) {
    const pairs = config.pairs[key];
    if (!Number.isInteger(pairs) || pairs <= 0 || pairs % 2 !== 0)
      throw new Error(`the ${key} pair count cannot put each page first in half its pairs`);
  }
  if (!(config.familyLevel > 0 && config.familyLevel < 1))
    throw new Error("the family level is not between 0 and 1");
  if (
    typeof config.witnessFamilyLevel !== "number" ||
    !(config.witnessFamilyLevel > 0 && config.witnessFamilyLevel < 1)
  )
    throw new Error("the witness family level is missing or not a number between 0 and 1");
  for (const cap of [config.unavailableCaps.pairing, config.unavailableCaps.kind])
    if (!(cap >= 0 && cap < 1)) throw new Error("an unavailable-pair cap is not in [0, 1)");
  for (const [name, kind] of [
    ["delay", config.delayControl.kind],
    ["positive", config.positiveControl.kind],
  ] as const)
    if (!kinds.has(kind) || !kind.startsWith(SELECTED_CONVERSATION))
      throw new Error(
        `the ${name} control's kind ${kind} is no selected-conversation kind of the list`
      );
  if (config.delayControl.event === "") throw new Error("the delay control names no event");
  const positive = config.positiveControl;
  if (positive.form !== "seeded-refresh-delay")
    throw new Error("the positive control's form is seeded-refresh-delay");
  const oneIn = seededOneIn(positive);
  if (
    positive.event === "" ||
    !Number.isInteger(positive.seed) ||
    !(positive.rate > 0 && positive.rate < 1) ||
    Math.abs(oneIn * positive.rate - 1) > 1e-9 ||
    config.pairs["positive-control"] % oneIn !== 0
  )
    throw new Error(
      "the seeded positive control needs an event, a whole seed, and a rate of one in a whole number that divides its pair count"
    );
  if (!(positive.exactLagShare > 0 && positive.exactLagShare <= 1))
    throw new Error("the positive control's exact-lag share is not in (0, 1]");
}

export function rowKinds(config: ParityLaunchConfig, rows: Rows): string[] {
  return rows === "all"
    ? config.kinds
    : config.kinds.filter((kind) => kind.startsWith(SELECTED_CONVERSATION));
}

export function planJob(
  job: number,
  launch: { jobs: number; rounds: number; pairs: Record<PairingKey, number> }
): PlannedBlock[] {
  const { jobs, rounds, pairs } = launch;
  if (![job, jobs, rounds].every((value) => Number.isInteger(value) && value > 0))
    throw new Error("the Job, Jobs and rounds are positive whole numbers");
  if (job > jobs) throw new Error(`Job ${job} is not one of ${jobs}`);
  const orders = ARMS.flatMap((arm) =>
    ARM_PLAN[arm].pairings.flatMap((pairing) => {
      const key = pairingKey(arm, pairing);
      const runs = pairs[key] / 2 / (jobs * rounds);
      if (!Number.isInteger(runs) || runs <= 0)
        throw new Error(
          `${pairs[key]} ${key} pairs, each page first in half, do not split into ${jobs} Jobs of ${rounds} rounds`
        );
      return (["selected", "control"] as const).map((first) => ({
        arm,
        pairing,
        first,
        runs,
        rows: ARM_PLAN[arm].rows,
      }));
    })
  );
  return Array.from({ length: rounds }, (_, round) => {
    const shift = (round + job - 1) % orders.length;
    return [...orders.slice(shift), ...orders.slice(0, shift)].map((order) => ({
      ...order,
      round: round + 1,
      offset:
        ((job - 1) * rounds + round) * 2 * order.runs +
        (order.first === "selected" ? 0 : order.runs),
    }));
  }).flat();
}

export function summarizeBlock(
  config: ParityLaunchConfig,
  block: BlockRecord,
  runs: readonly { path: string; snapshot: ParitySnapshot }[]
): PairSummary[] {
  const seats: PairSeats = {
    selected: block.pairing[0] as PairSeats["selected"],
    control: block.pairing[1] as PairSeats["control"],
    first: block.first,
  };
  const pairs: PairSummary[] = [];
  for (const { path, snapshot } of runs)
    for (const record of snapshot.records) {
      const measured: {
        kind: string;
        at: string;
        pair: PaintedPair;
        check: () => string[];
        content: () => string[];
        witness: () => string[] | null;
        unsettled: boolean;
        oracle: string[];
        crashedAfterRead: string | null;
      }[] = [];
      if (record.selectedProof?.kind === "retention")
        for (const update of record.selectedProof.updates ?? []) {
          const at = `${record.key}.${update.kind}`;
          measured.push({
            kind: `${SELECTED_CONVERSATION}${update.kind}`,
            at,
            pair: update,
            check: () => relativeUpdateDifferences(update, "alice", at),
            content: () => relativeUpdateContentDifferences(update, at),
            witness: () => relativeUpdateWitnessDifferences(update, at),
            unsettled: !relativeUpdateSettled(update),
            oracle: update.oracleFailure ?? [],
            crashedAfterRead: update.crashedAfterRead ?? null,
          });
        }
      const reply = record.replyPair;
      if (reply !== undefined)
        measured.push({
          kind: `${reply.thread}/${reply.update}`,
          at: record.key,
          pair: reply,
          check: () => replyPairDifferences(reply, record.key, seats.selected === seats.control),
          content: () => replyPairContentDifferences(reply, record.key),
          witness: () => replyPairWitnessDifferences(reply, record.key),
          unsettled: !replyPairSettled(reply),
          oracle: [],
          crashedAfterRead: reply.crashedAfterRead ?? null,
        });
      for (const {
        kind,
        at,
        pair,
        check,
        content,
        witness,
        unsettled,
        oracle,
        crashedAfterRead,
      } of measured) {
        if (
          pair.seats?.selected !== seats.selected ||
          pair.seats.control !== seats.control ||
          pair.seats.first !== seats.first
        )
          throw new Error(
            `${path}: ${at} records seats ${JSON.stringify(pair.seats)}, not its block's ${JSON.stringify(seats)}`
          );
        pairs.push({
          kind,
          run: `${path}#${at}`,
          index: pair.pairIndex ?? null,
          recorded: true,
          frames: paintFramesFromRelease(pair),
          hookDelays: pair.hookDelays?.[0] ?? null,
          partnerHookDelays: pair.hookDelays?.[1] ?? null,
          content: [...content(), ...(record.row?.content ?? [])],
          unsettled,
          witness: witness(),
          oracle: [...oracle, ...(record.row?.oracle ?? [])],
          crashedAfterRead,
          checks: [...check(), ...(record.row?.checks ?? [])],
        });
      }
    }
  for (const kind of rowKinds(config, block.rows)) {
    const found = pairs.filter((pair) => pair.kind === kind);
    if (found.length > block.runs)
      throw new Error(
        `the block holds ${found.length} ${kind} pairs, more than its ${block.runs} runs`
      );
    const missing = found.every((pair) => pair.index !== null)
      ? Array.from({ length: block.runs }, (_, run) => block.offset + run).filter(
          (index) => !found.some((pair) => pair.index === index)
        )
      : Array.from({ length: block.runs - found.length }, () => null);
    if (missing.length !== block.runs - found.length)
      throw new Error(`the block's ${kind} pairs hold indices outside its runs, or one twice`);
    for (const [at, index] of missing.entries())
      pairs.push({
        kind,
        run: index === null ? `run ${found.length + at + 1} of ${block.runs}` : `pair ${index}`,
        index,
        recorded: false,
        frames: null,
        hookDelays: null,
        partnerHookDelays: null,
        content: [],
        unsettled: false,
        witness: null,
        oracle: [],
        crashedAfterRead: null,
        checks: [],
      });
  }
  return pairs;
}

export async function blockPairsOf(
  config: ParityLaunchConfig,
  block: BlockRecord,
  read: () => Promise<readonly { path: string; snapshot: ParitySnapshot }[]>
): Promise<BlockPairs> {
  try {
    return { block, pairs: summarizeBlock(config, block, await read()) };
  } catch (error) {
    return { block, pairs: [], refused: error instanceof Error ? error.message : String(error) };
  }
}

const logFactorials = [0];
function logFactorial(n: number): number {
  for (let index = logFactorials.length; index <= n; index += 1)
    logFactorials.push(logFactorials[index - 1] + Math.log(index));
  return logFactorials[n];
}

function logChoose(n: number, k: number): number {
  return logFactorial(n) - logFactorial(k) - logFactorial(n - k);
}

function checkCount(count: number, of: number): void {
  if (!Number.isInteger(count) || !Number.isInteger(of) || count < 0 || count > of)
    throw new Error(`${count} of ${of} is not a count of pairs`);
}

export function fisherOneSided(later1: number, n1: number, later2: number, n2: number): number {
  checkCount(later1, n1);
  checkCount(later2, n2);
  if (n1 === 0 || n2 === 0) return 1;
  const later = later1 + later2;
  const pairs = n1 + n2;
  const all = logChoose(pairs, n1);
  let p = 0;
  for (let k = later1; k <= Math.min(n1, later); k += 1)
    p += Math.exp(logChoose(later, k) + logChoose(pairs - later, n1 - k) - all);
  return Math.min(1, p);
}

export function binomialTwoSided(k: number, n: number): number {
  checkCount(k, n);
  let tail = 0;
  for (let index = 0; index <= Math.min(k, n - k); index += 1)
    tail += Math.exp(logChoose(n, index) - n * Math.LN2);
  return Math.min(1, 2 * tail);
}

export interface HolmStep {
  rank: number;
  threshold: number;
  rejected: boolean;
}

export function holm(pValues: readonly number[], level: number): HolmStep[] {
  const order = pValues
    .map((p, index) => ({ p, index }))
    .sort((left, right) => left.p - right.p || left.index - right.index);
  const steps: HolmStep[] = new Array(pValues.length);
  let rejecting = true;
  for (const [position, { p, index }] of order.entries()) {
    const threshold = level / (pValues.length - position);
    rejecting = rejecting && p <= threshold;
    steps[index] = { rank: position + 1, threshold, rejected: rejecting };
  }
  return steps;
}

export interface PairingCounts {
  declared: number;
  later: number;
  notLater: number;
  excluded: number;
  failing: number;
  noPass: number;
  earlier: number;
  capped: number;
  selectedFirst: number;
  controlFirst: number;
  firstLater: number;
  secondLater: number;
  witnessRead: number;
  witnessDiffers: number;
  unavailable: Partial<Record<PairState, number>>;
}

function allPairs(counts: PairingCounts): number {
  return counts.later + counts.notLater + counts.excluded + counts.failing + counts.noPass;
}

interface KindJudgement {
  kind: string;
  pairings: Partial<Record<Pairing, PairingCounts>>;
  p: number | null;
  rank: number;
  threshold: number;
  later: boolean;
  witness: { p: number | null; rank: number; threshold: number; differs: boolean };
}

interface PositionJudgement {
  kind: string;
  firstLater: number;
  secondLater: number;
  p: number;
  threshold: number;
  beyondChance: boolean;
  balanced: boolean;
}

interface ListedPair {
  arm: Arm;
  pairing: Pairing;
  column: Column;
  first: PairSeats["first"] | null;
  kind: string;
  run: string;
  index: number | null;
  state: PairState;
  outcome: Cell["outcome"];
  reasons: string[];
}

interface Finding {
  step: VerdictStep;
  reason: string;
}

export interface JudgeReport {
  schema: 2;
  verdict: "pass" | "fail" | "no pass";
  reasons: string[];
  findings: Finding[];
  noPassCauses: string[];
  failCauses: string[];
  fixed: ParityLaunchConfig;
  configSha256: string;
  launch: Omit<LaunchRecord, "configText">;
  arms: { arm: Arm; kinds: KindJudgement[] }[];
  position: PositionJudgement[];
  states: Record<Column, Partial<Record<PairState, number>>>;
  seeded: {
    seed: number;
    oneIn: number;
    chosen: {
      index: number;
      hookDelays: number | null;
      frames: { selected: number; control: number } | null;
      state: PairState;
    }[];
    exactLag: number;
    exactLagShare: number | null;
    laterByTwoOrMore: number;
    delayedUnchosen: number[];
  };
  builds: JobBuilds[];
  outsideKinds: string[];
  capsExceeded: string[];
  unmeasured: ListedPair[];
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

export const COLUMN_NAMES: Record<Column, string> = {
  "candidate/base": "candidate/base",
  "base/base": "base/base",
  "candidate/candidate": "candidate/candidate",
  "delay control": "the full-frame delay control",
  "seeded chosen": "the positive control's chosen pairs",
  "seeded unchosen": "the positive control's unchosen pairs",
};

export function expectedHook(
  config: ParityLaunchConfig,
  column: Column,
  kind: string
): "some" | "none" {
  switch (column) {
    case "candidate/base":
    case "base/base":
    case "candidate/candidate":
      return "none";
    case "delay control":
      return kind === config.delayControl.kind ? "some" : "none";
    case "seeded chosen":
      return "some";
    case "seeded unchosen":
      return "none";
  }
}

export function pairState(pair: PairSummary, hook: "some" | "none"): PairState {
  if (!pair.recorded) return "no record";
  const held = pair.hookDelays ?? 0;
  if ((hook === "some" ? held < 1 : held > 0) || (pair.partnerHookDelays ?? 0) > 0)
    return "hook count wrong";
  if (pair.content.length > 0)
    return pair.frames === null ? "unpainted, content differs" : "content differs";
  if (pair.unsettled) return "unsettled";
  if (pair.oracle.length > 0) return "oracle unread";
  if (pair.crashedAfterRead !== null) return "crash after read";
  if (pair.frames === null) return "paint not captured";
  if (pair.checks.length > 0) return "check failed";
  const lag = pair.frames.selected - pair.frames.control;
  return lag === 1 ? "later by one frame" : lag > 1 ? "later by two or more frames" : "not later";
}

export function columnOf(
  config: ParityLaunchConfig,
  chosen: ReadonlySet<number>,
  arm: Arm,
  pairing: Pairing,
  kind: string,
  index: number | null
): Column {
  if (arm === "candidate")
    return pairing === "ab"
      ? "candidate/base"
      : pairing === "bb"
        ? "base/base"
        : "candidate/candidate";
  if (arm === "delay-control") return "delay control";
  return kind === config.positiveControl.kind && index !== null && chosen.has(index)
    ? "seeded chosen"
    : "seeded unchosen";
}

const MEASURED_STATES: readonly PairState[] = [
  "later by one frame",
  "later by two or more frames",
  "not later",
];

const UNAVAILABLE_STATES: readonly PairState[] = [
  "no record",
  "unsettled",
  "oracle unread",
  "crash after read",
  "paint not captured",
  "check failed",
];

export function capsExcessLine(exceeded: readonly string[]): string {
  const candidate = exceeded.includes("candidate/base");
  const base = exceeded.includes("base/base");
  const others = exceeded.filter((name) => name !== "candidate/base" && name !== "base/base");
  const where = candidate
    ? base
      ? "in candidate/base and also in base/base"
      : "in candidate/base alone, not in base/base"
    : base
      ? "in base/base, not in candidate/base"
      : "in neither candidate/base nor base/base";
  return `The excess toward the caps is ${where}${others.length === 0 ? "" : `; other pairings past a cap: ${others.join(", ")}`}.`;
}

function stateReasons(pair: PairSummary, state: PairState): string[] {
  switch (state) {
    case "hook count wrong":
      return [
        `the hook's own count: ${pair.hookDelays ?? "not recorded"} on the selected page, ${pair.partnerHookDelays ?? "not recorded"} on its partner`,
      ];
    case "content differs":
    case "unpainted, content differs":
      return pair.content;
    case "oracle unread":
      return pair.oracle;
    case "crash after read":
      return [pair.crashedAfterRead ?? ""];
    case "unsettled":
    case "paint not captured":
    case "check failed":
      return pair.checks;
    default:
      return [];
  }
}

function blockName(block: PlannedBlock & { job: number }): string {
  return `Job ${block.job}'s ${block.arm} ${block.pairing} ${block.first}-first round ${block.round} block`;
}

export function judgeLaunch(
  launch: LaunchRecord,
  blocks: readonly BlockPairs[],
  builds: readonly JobBuilds[],
  started: readonly StartedBlock[]
): JudgeReport {
  const config = JSON.parse(launch.configText) as ParityLaunchConfig;
  validateConfig(config);
  const configSha256 = sha256(launch.configText);
  for (const key of PAIRING_KEYS)
    if (!Number.isInteger(launch.pairs?.[key]) || launch.pairs[key] <= 0 || launch.pairs[key] % 2)
      throw new Error(`the launch's ${key} pair count cannot be split by seat`);
  const kinds = new Set(config.kinds);
  const positive = config.positiveControl;
  const oneIn = seededOneIn(positive);
  const chosen = chosenPairs(positive, launch.pairs["positive-control"]);
  const chosenSet = new Set(chosen);
  const key = (arm: Arm, pairing: Pairing, kind: string) => `${arm} ${pairing} ${kind}`;
  const counts = new Map<string, PairingCounts>();
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings)
      for (const kind of rowKinds(config, ARM_PLAN[arm].rows))
        counts.set(key(arm, pairing, kind), {
          declared: launch.pairs[pairingKey(arm, pairing)],
          later: 0,
          notLater: 0,
          excluded: 0,
          failing: 0,
          noPass: 0,
          earlier: 0,
          capped: 0,
          selectedFirst: 0,
          controlFirst: 0,
          firstLater: 0,
          secondLater: 0,
          witnessRead: 0,
          witnessDiffers: 0,
          unavailable: {},
        });
  const states = Object.fromEntries(COLUMNS.map((column) => [column, {}])) as Record<
    Column,
    Partial<Record<PairState, number>>
  >;
  const decided = new Map<
    string,
    {
      step: VerdictStep;
      outcome: "fail" | "no pass";
      column: Column;
      kind: string;
      state: PairState;
      count: number;
      indices: number[];
    }
  >();
  const unmeasured: ListedPair[] = [];
  const seededPairs = new Map<number, { pair: PairSummary; state: PairState; cell: Cell }>();
  const delayedUnchosen: number[] = [];
  const outsideKinds = new Set<string>();
  const blockFindings: Finding[] = [];
  const score = (
    arm: Arm,
    pairing: Pairing,
    first: PairSeats["first"] | null,
    run: string,
    pair: PairSummary
  ) => {
    const counted = counts.get(key(arm, pairing, pair.kind));
    if (counted === undefined) {
      if (kinds.has(pair.kind))
        blockFindings.push({
          step: "instrument",
          reason: `${PAIRING_NAMES[arm][pairing]} ${pair.kind}: ${run} is a pair of a kind its arm does not run`,
        });
      else outsideKinds.add(pair.kind);
      return undefined;
    }
    const column = columnOf(config, chosenSet, arm, pairing, pair.kind, pair.index);
    const state = pairState(pair, expectedHook(config, column, pair.kind));
    const cell = SCORING[state][column];
    states[column][state] = (states[column][state] ?? 0) + 1;
    if (first === "selected") counted.selectedFirst += 1;
    else if (first === "control") counted.controlFirst += 1;
    if (cell.cap) counted.capped += 1;
    if (UNAVAILABLE_STATES.includes(state))
      counted.unavailable[state] = (counted.unavailable[state] ?? 0) + 1;
    if (pair.witness !== null) {
      counted.witnessRead += 1;
      if (pair.witness.length > 0) counted.witnessDiffers += 1;
    }
    if (cell.outcome === "later") counted.later += 1;
    else if (cell.outcome === "not later") {
      counted.notLater += 1;
      if (pair.frames !== null && pair.frames.selected < pair.frames.control) counted.earlier += 1;
    } else if (cell.outcome === "excluded") counted.excluded += 1;
    else if (cell.outcome === "fail") counted.failing += 1;
    else counted.noPass += 1;
    if (cell.outcome === "fail" || cell.outcome === "no pass") {
      const step = cell.outcome === "fail" ? "content" : cell.step;
      const id = `${step} ${column} ${pair.kind} ${state}`;
      const entry = decided.get(id) ?? {
        step,
        outcome: cell.outcome,
        column,
        kind: pair.kind,
        state,
        count: 0,
        indices: [] as number[],
      };
      entry.count += 1;
      if (pair.index !== null) entry.indices.push(pair.index);
      decided.set(id, entry);
    }
    const measured = MEASURED_STATES.includes(state);
    if (measured && pair.frames !== null) {
      const { selected, control } = pair.frames;
      const [inFirst, inSecond] = first === "selected" ? [selected, control] : [control, selected];
      if (inFirst > inSecond) counted.firstLater += 1;
      else if (inSecond > inFirst) counted.secondLater += 1;
    }
    if (arm === "positive-control" && pair.kind === positive.kind && pair.index !== null) {
      if (seededPairs.has(pair.index))
        throw new Error(
          `the positive control holds two ${positive.kind} pairs of index ${pair.index}`
        );
      seededPairs.set(pair.index, { pair, state, cell });
      if (column === "seeded unchosen" && state === "hook count wrong")
        delayedUnchosen.push(pair.index);
    }
    if (!measured)
      unmeasured.push({
        arm,
        pairing,
        column,
        first,
        kind: pair.kind,
        run,
        index: pair.index,
        state,
        outcome: cell.outcome,
        reasons: stateReasons(pair, state),
      });
    return state;
  };
  const covered = new Map<string, Set<number>>();
  for (const { block, pairs, refused } of blocks) {
    if (block.configSha256 !== configSha256)
      throw new Error(
        `Job ${block.job}'s ${block.arm} ${block.pairing} block ran with another fixed input file`
      );
    if (!ARM_PLAN[block.arm]?.pairings.includes(block.pairing))
      throw new Error(`no launch runs a ${block.arm} ${block.pairing} block`);
    const indices = covered.get(`${block.arm} ${block.pairing}`) ?? new Set<number>();
    for (let run = 0; run < block.runs; run += 1) {
      if (indices.has(block.offset + run))
        throw new Error(
          `${block.arm} ${block.pairing} runs pair ${block.offset + run} in two blocks`
        );
      indices.add(block.offset + run);
    }
    covered.set(`${block.arm} ${block.pairing}`, indices);
    const name = blockName(block);
    if (refused !== undefined)
      blockFindings.push({
        step: "instrument",
        reason: `${name}: the summary refused its records, so its pairs were read but not scored: ${refused}`,
      });
    const scored = pairs.map((pair) =>
      score(
        block.arm,
        block.pairing,
        block.first,
        `job ${block.job} round ${block.round}: ${pair.run}`,
        pair
      )
    );
    if (
      refused === undefined &&
      block.exit !== 0 &&
      scored.every((state) => state === undefined || MEASURED_STATES.includes(state))
    )
      blockFindings.push({
        step: "instrument",
        reason: `${name} exited ${block.exit} with no failure recorded in its pairs`,
      });
    const offSeat = new Set(
      pairs.flatMap((pair) => pair.checks.filter((check) => check.startsWith(SEAT_CHECK)))
    );
    for (const check of offSeat)
      blockFindings.push({
        step: "harness",
        reason: `${name}: ${check.slice(SEAT_CHECK.length + 1)}, so the pairing did not read its own builds`,
      });
  }
  const stored = new Set(blocks.map(({ block }) => blockName(block)));
  const lost = new Map<string, Set<number>>();
  for (const block of started) {
    const name = blockName(block);
    if (stored.has(name)) continue;
    blockFindings.push({
      step: "instrument",
      reason: `${name} started but stored no pairs.json, so its pairs were run but not scored`,
    });
    const indices = lost.get(`${block.arm} ${block.pairing}`) ?? new Set<number>();
    for (let run = 0; run < block.runs; run += 1) indices.add(block.offset + run);
    lost.set(`${block.arm} ${block.pairing}`, indices);
  }
  const begun = new Set([...stored, ...started.map(blockName)]);
  const unstarted = new Map<string, Set<number>>();
  for (const job of new Set(builds.map((entry) => entry.job).filter((job) => job <= launch.jobs)))
    for (const planned of planJob(job, launch)) {
      const name = blockName({ ...planned, job });
      if (begun.has(name)) continue;
      blockFindings.push({
        step: "instrument",
        reason: `${name} never started: its Job stopped before it`,
      });
      const indices = unstarted.get(`${planned.arm} ${planned.pairing}`) ?? new Set<number>();
      for (let run = 0; run < planned.runs; run += 1) indices.add(planned.offset + run);
      unstarted.set(`${planned.arm} ${planned.pairing}`, indices);
    }
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings) {
      const declared = launch.pairs[pairingKey(arm, pairing)];
      const indices = covered.get(`${arm} ${pairing}`) ?? new Set<number>();
      for (const index of indices)
        if (index >= declared)
          throw new Error(`${arm} ${pairing} ran pair ${index}, beyond its ${declared} pairs`);
      for (let index = 0; index < declared; index += 1) {
        if (indices.has(index)) continue;
        const run = lost.get(`${arm} ${pairing}`)?.has(index)
          ? `pair ${index}: its block started but stored no pairs`
          : unstarted.get(`${arm} ${pairing}`)?.has(index)
            ? `pair ${index}: its Job stopped before its block`
            : `pair ${index}: no block ran it`;
        for (const kind of rowKinds(config, ARM_PLAN[arm].rows))
          score(arm, pairing, null, run, {
            kind,
            run: `pair ${index}`,
            index,
            recorded: false,
            frames: null,
            hookDelays: null,
            partnerHookDelays: null,
            content: [],
            unsettled: false,
            witness: null,
            oracle: [],
            crashedAfterRead: null,
            checks: [],
          });
      }
    }
  const arms = ARMS.map((arm) => {
    const measured = new Set(rowKinds(config, ARM_PLAN[arm].rows));
    const familyOf = (sample: (counted: PairingCounts) => [number, number], level: number) => {
      const pValues = config.kinds.map((kind) => {
        if (!measured.has(kind)) return null;
        const selected = counts.get(key(arm, "ab", kind));
        const reference = counts.get(key("candidate", "bb", kind));
        if (selected === undefined || reference === undefined) return null;
        return fisherOneSided(...sample(selected), ...sample(reference));
      });
      const steps = holm(
        pValues.map((p) => p ?? 1),
        level
      );
      return config.kinds.map((_, index) => ({ p: pValues[index], ...steps[index] }));
    };
    const frames = familyOf(
      (counted) => [counted.later, counted.later + counted.notLater],
      config.familyLevel
    );
    const witness = familyOf(
      (counted) => [counted.witnessDiffers, counted.witnessRead],
      config.witnessFamilyLevel
    );
    const judged = config.kinds.map(
      (kind, index): KindJudgement => ({
        kind,
        pairings: Object.fromEntries(
          (arm === "candidate" ? ARM_PLAN.candidate.pairings : (["ab", "bb"] as const)).flatMap(
            (pairing) => {
              const counted = counts.get(key(pairing === "ab" ? arm : "candidate", pairing, kind));
              return counted === undefined ? [] : [[pairing, counted]];
            }
          )
        ),
        p: frames[index].p,
        rank: frames[index].rank,
        threshold: frames[index].threshold,
        later: frames[index].rejected,
        witness: {
          p: witness[index].p,
          rank: witness[index].rank,
          threshold: witness[index].threshold,
          differs: witness[index].rejected,
        },
      })
    );
    return { arm, kinds: judged };
  });
  const positionP = config.kinds.map((kind) => {
    const reference = counts.get(key("candidate", "bb", kind));
    if (reference === undefined) return 1;
    return binomialTwoSided(reference.firstLater, reference.firstLater + reference.secondLater);
  });
  const positionSteps = holm(positionP, config.familyLevel);
  const position = config.kinds.map((kind, index): PositionJudgement => {
    const reference = counts.get(key("candidate", "bb", kind));
    const deciding = ARMS.flatMap((arm) =>
      (arm === "candidate" ? (["ab", "bb"] as const) : (["ab"] as const)).flatMap((pairing) => {
        const counted = counts.get(key(arm, pairing, kind));
        return counted === undefined ? [] : [counted];
      })
    );
    return {
      kind,
      firstLater: reference?.firstLater ?? 0,
      secondLater: reference?.secondLater ?? 0,
      p: positionP[index],
      threshold: positionSteps[index].threshold,
      beyondChance: positionSteps[index].rejected,
      balanced: deciding.every((counted) => counted.selectedFirst === counted.controlFirst),
    };
  });
  const findings: Finding[] = [...blockFindings];
  for (const entry of decided.values())
    findings.push({
      step: entry.step,
      reason: `${COLUMN_NAMES[entry.column]} ${entry.kind}: ${entry.count} ${entry.count === 1 ? "pair" : "pairs"} ${STATE_PHRASES[entry.state]}${entry.indices.length === 0 ? "" : ` (index ${entry.indices.sort((left, right) => left - right).join(", ")})`}, ${entry.outcome === "fail" ? "which fails the candidate's kind" : "so the run does not count"}`,
    });
  for (let job = 1; job <= launch.jobs; job += 1)
    if (!builds.some((entry) => entry.job === job))
      findings.push({ step: "harness", reason: `Job ${job} recorded no builds` });
  for (const entry of builds) {
    if (entry.ref !== launch.ref)
      findings.push({
        step: "harness",
        reason: `Job ${entry.job} built ${entry.ref}, not the launch's ref`,
      });
    for (const arm of ARMS) {
      const found = entry.markers[arm] ?? [];
      if (arm === "candidate" && found.length > 0)
        findings.push({
          step: "harness",
          reason: `Job ${entry.job}'s candidate bundle holds the hook's markers ${found.join(", ")}`,
        });
      const lacking = REQUIRED_MARKERS[arm].filter((marker) => !found.includes(marker));
      if (lacking.length > 0)
        findings.push({
          step: "harness",
          reason: `Job ${entry.job}'s ${arm} bundle lacks the hook's markers ${lacking.join(", ")}, so the marker check sees nothing`,
        });
    }
  }
  for (const name of [...ARMS, "base"] as const) {
    const digests = [...new Set(builds.map((entry) => entry.web[name]))];
    if (digests.length > 1)
      findings.push({
        step: "harness",
        reason: `the Jobs built different ${name} bundles: ${digests.join(", ")}`,
      });
  }
  const servers = [...new Set(builds.map((entry) => entry.baseServer))];
  if (servers.length > 1)
    findings.push({
      step: "harness",
      reason: `the Jobs built different base servers: ${servers.join(", ")}`,
    });
  for (const pairing of PAIRING_KEYS)
    if (launch.pairs[pairing] !== config.pairs[pairing])
      findings.push({
        step: "instrument",
        reason: `the launch ran ${launch.pairs[pairing]} ${pairing} pairs, not the fixed ${config.pairs[pairing]}`,
      });
  const verdictOf = (arm: Arm, kind: string) =>
    arms.find((entry) => entry.arm === arm)?.kinds.find((entry) => entry.kind === kind);
  if (verdictOf("delay-control", config.delayControl.kind)?.later !== true)
    findings.push({
      step: "instrument",
      reason: `the full-frame delay control did not fail ${config.delayControl.kind}`,
    });
  if (verdictOf("positive-control", positive.kind)?.later !== true)
    findings.push({
      step: "instrument",
      reason: `the positive control (seed ${positive.seed}, one pair in ${oneIn}) did not fail ${positive.kind}: the instrument is not strong enough at this pair count`,
    });
  const lagOf = (index: number) => {
    const cell = seededPairs.get(index)?.cell;
    return cell !== undefined && "lag" in cell ? cell.lag : undefined;
  };
  const exactLag = chosen.filter((index) => lagOf(index) === "exact").length;
  if (exactLag < positive.exactLagShare * chosen.length)
    findings.push({
      step: "instrument",
      reason: `the positive control's hook did not produce the claimed lag: ${exactLag} of ${chosen.length} chosen pairs (${(exactLag / chosen.length).toFixed(3)}) painted exactly one frame later than the base, fewer than ${positive.exactLagShare}`,
    });
  const overCaps = new Set<string>();
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings) {
      const declared = launch.pairs[pairingKey(arm, pairing)];
      const measured = rowKinds(config, ARM_PLAN[arm].rows).flatMap((kind) => {
        const counted = counts.get(key(arm, pairing, kind));
        return counted === undefined ? [] : [{ kind, counted }];
      });
      const capped = measured.reduce((sum, { counted }) => sum + counted.capped, 0);
      if (capped > config.unavailableCaps.pairing * declared * measured.length) {
        overCaps.add(PAIRING_NAMES[arm][pairing]);
        findings.push({
          step: "instrument",
          reason: `${PAIRING_NAMES[arm][pairing]}: ${capped} of ${declared * measured.length} pairs count toward the caps, more than ${config.unavailableCaps.pairing * 100}%`,
        });
      }
      for (const { kind, counted } of measured)
        if (counted.capped > config.unavailableCaps.kind * declared) {
          overCaps.add(PAIRING_NAMES[arm][pairing]);
          findings.push({
            step: "instrument",
            reason: `${PAIRING_NAMES[arm][pairing]} ${kind}: ${counted.capped} of ${declared} pairs count toward the caps, more than ${config.unavailableCaps.kind * 100}%`,
          });
        }
    }
  const candidateKinds = arms.find((item) => item.arm === "candidate")?.kinds ?? [];
  for (const entry of candidateKinds)
    if (entry.later)
      findings.push({
        step: "frames",
        reason: `${entry.kind}: the candidate paints later than the base beyond chance (p ${figure(entry.p)} at Holm threshold ${figure(entry.threshold)})`,
      });
  for (const entry of candidateKinds)
    if (entry.witness.differs)
      findings.push({
        step: "witness",
        reason: `${entry.kind}: the candidate's and the base's pages drew different content in the frame both had painted in more often than two base pages beyond chance (p ${figure(entry.witness.p)} at Holm threshold ${figure(entry.witness.threshold)})`,
      });
  for (const entry of candidateKinds) {
    const unread = (["ab", "bb"] as const).filter(
      (pairing) => entry.pairings[pairing]?.witnessRead === 0
    );
    if (unread.length > 0)
      findings.push({
        step: "instrument",
        reason: `${entry.kind}: no ${unread.map((pairing) => PAIRING_NAMES.candidate[pairing]).join(" and no ")} pair recorded the frame both pages had painted in, so the witness safeguard decides nothing of it`,
      });
  }
  for (const entry of position)
    if (!entry.balanced && entry.beyondChance)
      findings.push({
        step: "seats",
        reason: `${entry.kind}: the pairs are not balanced by seat, and base/base's position effect is beyond chance (p ${figure(entry.p)})`,
      });
  const order: readonly VerdictStep[] = VERDICT_STEPS.map(({ step }) => step);
  findings.sort((left, right) => order.indexOf(left.step) - order.indexOf(right.step));
  const stepVerdict = (step: VerdictStep) =>
    VERDICT_STEPS.find((entry) => entry.step === step)?.verdict ?? "no pass";
  const { configText: _configText, ...launchFields } = launch;
  return {
    schema: 2,
    verdict: findings.length === 0 ? "pass" : stepVerdict(findings[0].step),
    reasons: findings.map(({ reason }) => reason),
    findings,
    noPassCauses: findings
      .filter(({ step }) => stepVerdict(step) === "no pass")
      .map(({ reason }) => reason),
    failCauses: findings
      .filter(({ step }) => stepVerdict(step) === "fail")
      .map(({ reason }) => reason),
    fixed: config,
    configSha256,
    launch: launchFields,
    arms,
    position,
    states,
    seeded: {
      seed: positive.seed,
      oneIn,
      chosen: chosen.map((index) => {
        const seeded = seededPairs.get(index);
        return {
          index,
          hookDelays: seeded?.pair.hookDelays ?? null,
          frames: seeded?.pair.frames ?? null,
          state: seeded?.state ?? "no record",
        };
      }),
      exactLag,
      exactLagShare: chosen.length === 0 ? null : exactLag / chosen.length,
      laterByTwoOrMore: chosen.filter((index) => lagOf(index) === "two or more").length,
      delayedUnchosen: delayedUnchosen.sort((left, right) => left - right),
    },
    builds: [...builds].sort((left, right) => left.job - right.job),
    outsideKinds: [...outsideKinds].sort(),
    capsExceeded: [...overCaps],
    unmeasured,
  };
}

function cell(counts: PairingCounts | undefined): string {
  return counts === undefined
    ? ""
    : `${counts.later} / ${counts.notLater} (${counts.earlier} earlier) / ${counts.excluded}${counts.failing + counts.noPass > 0 ? ` (+${counts.failing} fail, ${counts.noPass} no pass)` : ""} of ${allPairs(counts)}; ${counts.capped} toward the caps`;
}

function figure(value: number | null): string {
  return value === null ? "not run" : value.toPrecision(3);
}

const ARM_TITLES: Record<Arm, string> = {
  candidate: "The candidate",
  "delay-control": "The full-frame delay control",
  "positive-control": "The positive control",
};

export function judgeMarkdown(report: JudgeReport): string {
  const { fixed, launch } = report;
  const lines = [
    "# The thread comparison's two-build judge",
    "",
    `Verdict: **${report.verdict}**.`,
    "",
    `No-pass causes found:${report.noPassCauses.length === 0 ? " none" : ""}`,
    ...report.noPassCauses.map((cause) => `- ${cause}`),
    ...(report.verdict === "no pass" && report.capsExceeded.length > 0
      ? ["", capsExcessLine(report.capsExceeded)]
      : []),
    "",
    `Fail causes found:${report.failCauses.length === 0 ? " none" : ""}`,
    ...report.failCauses.map((cause) => `- ${cause}`),
    "",
    `Fixed before the launch (sha256 ${report.configSha256}): ${PAIRING_KEYS.map((pairing) => `${fixed.pairs[pairing]} ${pairing}`).join(", ")} pairs, family level ${fixed.familyLevel}, Holm's correction over the ${fixed.kinds.length} kinds below, and caps of ${fixed.unavailableCaps.pairing * 100}% of any pairing's pairs and ${fixed.unavailableCaps.kind * 100}% of one kind's.`,
    `The full-frame delay control delays \`${fixed.delayControl.event}\` by one frame and must fail ${fixed.delayControl.kind}; the positive control draws ${fixed.positiveControl.kind} one frame late in the one pair of each ${report.seeded.oneIn} that seed ${report.seeded.seed} chooses, and must fail it.`,
    `Launch ${launch.id} at ${launch.ref}: ${launch.jobs} Jobs of ${launch.rounds} rounds, ${PAIRING_KEYS.map((pairing) => `${launch.pairs[pairing]} ${pairing}`).join(", ")} pairs.`,
    'Each pair counts as its state\'s cell of the scoring table (`inbox-open-press.md`, "Scoring each pair") says. Each count is later / not later (of them earlier) / excluded, then the pairs that fail the kind or make the run no pass, and the pairs toward the caps.',
    `The ${SETTLE_BOUND_MS / 1_000} s settle bound (\`SETTLE_BOUND_MS\`) is the instrument's limit, not a deadline on the product, and it holds both builds alike: base/base shows how often two base pages miss it, and the judge compares rates, never one pair's time. A pair that misses it counts as later on the build that missed it: the record reads the bound for both pages together, so a candidate/base pair that misses it counts as later for the candidate, and a base/base pair that misses it leaves the count and is listed as unavailable.`,
    "",
    "## Pair states",
    "",
    `| State | ${COLUMNS.join(" | ")} |`,
    `| --- | ${COLUMNS.map(() => "---").join(" | ")} |`,
    ...PAIR_STATES.map(
      (state) =>
        `| ${state} | ${COLUMNS.map((column) => report.states[column][state] ?? 0).join(" | ")} |`
    ),
  ];
  for (const { arm, kinds } of report.arms) {
    const pairings: Pairing[] = arm === "candidate" ? ["ab", "bb", "aa"] : ["ab", "bb"];
    lines.push(
      "",
      `## ${ARM_TITLES[arm]}`,
      "",
      `| Kind | ${pairings.map((pairing) => PAIRING_NAMES[arm][pairing]).join(" | ")} | p | Holm threshold | Verdict |`,
      `| --- | ${pairings.map(() => "---").join(" | ")} | --- | --- | --- |`
    );
    for (const entry of kinds) {
      if (entry.p === null) continue;
      lines.push(
        `| ${entry.kind} | ${pairings.map((pairing) => cell(entry.pairings[pairing])).join(" | ")} | ${figure(entry.p)} | ${figure(entry.threshold)} | ${entry.later ? "later" : "not later beyond chance"} |`
      );
    }
  }
  const unavailableColumns = report.arms.flatMap(({ arm, kinds }) =>
    (arm === "candidate" ? ARM_PLAN.candidate.pairings : (["ab"] as const)).map((pairing) => ({
      name: PAIRING_NAMES[arm][pairing],
      counts: new Map(kinds.map(({ kind, pairings }) => [kind, pairings[pairing]])),
    }))
  );
  lines.push(
    "",
    "## Unavailable pairs",
    "",
    `Each count is the pairs of the kind with no usable answer in the pairing, by state (${UNAVAILABLE_STATES.join(", ")}).`,
    "",
    `| Kind | ${unavailableColumns.map(({ name }) => name).join(" | ")} |`,
    `| --- | ${unavailableColumns.map(() => "---").join(" | ")} |`,
    ...fixed.kinds.map(
      (kind) =>
        `| ${kind} | ${unavailableColumns
          .map(({ counts }) => {
            const counted = counts.get(kind);
            if (counted === undefined) return "";
            const entries = UNAVAILABLE_STATES.flatMap((state) => {
              const count = counted.unavailable[state] ?? 0;
              return count === 0 ? [] : [`${count} ${state}`];
            });
            const total = Object.values(counted.unavailable).reduce(
              (sum, count) => sum + (count ?? 0),
              0
            );
            return entries.length === 0 ? "0" : `${total} (${entries.join(", ")})`;
          })
          .join(" | ")} |`
    )
  );
  const candidate = report.arms.find(({ arm }) => arm === "candidate")?.kinds ?? [];
  const witnessPairings = ARM_PLAN.candidate.pairings;
  lines.push(
    "",
    "## The witness safeguard",
    "",
    `Each count is the pairs whose pages drew different content in the frame both had painted in, of the pairs that recorded that frame. Its test and Holm's correction over the ${fixed.kinds.length} kinds at family level ${fixed.witnessFamilyLevel} are a family apart from the frame counts', which are at ${fixed.familyLevel}.`,
    "",
    `| Kind | ${witnessPairings.map((pairing) => PAIRING_NAMES.candidate[pairing]).join(" | ")} | p | Holm threshold | Verdict |`,
    `| --- | ${witnessPairings.map(() => "---").join(" | ")} | --- | --- | --- |`,
    ...candidate.flatMap(({ kind, pairings, witness }) =>
      witness.p === null
        ? []
        : [
            `| ${kind} | ${witnessPairings
              .map((pairing) => {
                const counted = pairings[pairing];
                return counted === undefined
                  ? ""
                  : `${counted.witnessDiffers} of ${counted.witnessRead}`;
              })
              .join(
                " | "
              )} | ${figure(witness.p)} | ${figure(witness.threshold)} | ${witness.differs ? "differs" : "within chance"} |`,
          ]
    )
  );
  lines.push(
    "",
    "## Position effect in base/base",
    "",
    "| Kind | First browser later | Second browser later | p | Holm threshold | Balanced by seat | Verdict |",
    "| --- | --- | --- | --- | --- | --- | --- |",
    ...report.position.map(
      (entry) =>
        `| ${entry.kind} | ${entry.firstLater} | ${entry.secondLater} | ${figure(entry.p)} | ${figure(entry.threshold)} | ${entry.balanced ? "yes" : "no"} | ${entry.beyondChance ? "beyond chance" : "within chance"} |`
    )
  );
  const { seeded } = report;
  lines.push(
    "",
    "## The positive control's chosen pairs",
    "",
    `Seed ${seeded.seed} chose ${seeded.chosen.length} pairs, one of each ${seeded.oneIn}. Each row is the hook's own count of the refresh draws it held on the selected page, and the first paint frames from the release.`,
    "",
    "| Pair | Hook delays | Selected frame | Base frame | Difference | State |",
    "| --- | --- | --- | --- | --- | --- |",
    ...seeded.chosen.map(
      ({ index, hookDelays, frames, state }) =>
        `| ${index} | ${hookDelays ?? "not recorded"} | ${frames?.selected ?? "none"} | ${frames?.control ?? "none"} | ${frames === null ? "none" : frames.selected - frames.control} | ${state} |`
    ),
    "",
    `Of the ${seeded.chosen.length} chosen pairs, ${seeded.exactLag}${seeded.exactLagShare === null ? "" : ` (${seeded.exactLagShare.toFixed(3)})`} painted exactly one frame later than the base, ${seeded.laterByTwoOrMore} two or more frames later, and ${seeded.chosen.length - seeded.exactLag - seeded.laterByTwoOrMore} otherwise; the fixed least share of the first is ${fixed.positiveControl.exactLagShare}.`,
    "",
    `Unchosen pairs the hook delayed: ${seeded.delayedUnchosen.length === 0 ? "none" : seeded.delayedUnchosen.join(", ")}.`,
    "",
    "## Builds",
    "",
    "Each web bundle's digest is the sha256 of its files' sorted `sha256sum` lines.",
    "",
    "| Job | Candidate | Delay control | Positive control | Base | Base server | Hook markers in the candidate |",
    "| --- | --- | --- | --- | --- | --- | --- |",
    ...report.builds.map(
      (entry) =>
        `| ${entry.job} | ${entry.web.candidate} | ${entry.web["delay-control"]} | ${entry.web["positive-control"]} | ${entry.web.base} | ${entry.baseServer} | ${entry.markers.candidate.length === 0 ? "none" : entry.markers.candidate.join(", ")} |`
    ),
    "",
    ...(["delay-control", "positive-control"] as const).flatMap((control) => {
      const hook = report.builds[0]?.hooks[control];
      return hook === undefined
        ? []
        : [
            `The ${ARM_TITLES[control].toLowerCase().replace(/^the /, "")}'s hook is in ${hook.commit} (${Object.entries(
              hook.sources
            )
              .map(([path, blob]) => `${path} ${blob}`)
              .join(", ")}), turned on by ${Object.entries(hook.env)
              .map(([name, value]) => `${name}=${value}`)
              .join(" ")}.`,
          ];
    })
  );
  if (report.outsideKinds.length > 0)
    lines.push(
      "",
      `Kinds outside the fixed list, counted in no test: ${report.outsideKinds.join(", ")}.`
    );
  lines.push(
    "",
    `Pairs in a state the frame count does not measure: ${report.unmeasured.length}; \`judge.json\` lists each with its reasons.`,
    ""
  );
  return lines.join("\n");
}

async function filesNamed(directory: string, name: string): Promise<string[]> {
  const found: string[] = [];
  for (const entry of await readdir(directory, { withFileTypes: true, recursive: true }))
    if (entry.isFile() && entry.name === name) found.push(join(entry.parentPath, entry.name));
  return found.sort();
}

const CONFIG_PATH = join(import.meta.dir, "inbox-thread-parity-launch.json");

async function readJson<T>(path: string): Promise<T> {
  return JSON.parse(await readFile(path, "utf8")) as T;
}

function smokePairs(
  config: ParityLaunchConfig,
  override: string | undefined
): Record<PairingKey, number> {
  if (override === undefined) return config.pairs;
  return Object.fromEntries(PAIRING_KEYS.map((key) => [key, Number(override)])) as Record<
    PairingKey,
    number
  >;
}

function option(args: readonly string[], name: string): string | undefined {
  const index = args.indexOf(name);
  return index < 0 ? undefined : args[index + 1];
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    if (args[0] === "--chosen") {
      const configText = await readFile(option(args, "--config") ?? CONFIG_PATH, "utf8");
      const config = JSON.parse(configText) as ParityLaunchConfig;
      validateConfig(config);
      const positive = config.positiveControl;
      const pairs = smokePairs(config, option(args, "--pairs"))["positive-control"];
      console.log(
        JSON.stringify(
          {
            configSha256: sha256(configText),
            kind: positive.kind,
            event: positive.event,
            seed: positive.seed,
            rate: positive.rate,
            oneIn: seededOneIn(positive),
            pairs,
            chosen: chosenPairs(positive, pairs),
          },
          null,
          2
        )
      );
    } else if (args[0] === "--markers") {
      console.log(HOOK_MARKERS.join("\n"));
    } else if (args[0] === "--plan") {
      const config = await readJson<ParityLaunchConfig>(CONFIG_PATH);
      validateConfig(config);
      const blocks = planJob(Number(option(args, "--job")), {
        jobs: Number(option(args, "--jobs")),
        rounds: Number(option(args, "--rounds")),
        pairs: smokePairs(config, option(args, "--pairs")),
      });
      for (const block of blocks)
        console.log(
          [
            block.arm,
            block.pairing,
            block.first,
            block.round,
            block.runs,
            block.rows,
            block.offset,
          ].join(" ")
        );
    } else if (args[0] === "--started" || args[0] === "--pairs-of") {
      const directory = args[1];
      const line = option(args, "--block")?.split(" ");
      if (directory === undefined || line?.length !== 7)
        throw new Error(
          `${args[0]} takes a block directory, --job, --block '<arm> <pairing> <first> <round> <runs> <rows> <offset>'${args[0] === "--pairs-of" ? " and --exit" : ""}`
        );
      const configText = await readFile(CONFIG_PATH, "utf8");
      const config = JSON.parse(configText) as ParityLaunchConfig;
      validateConfig(config);
      const [arm, pairing, first, round, runs, rows, offset] = line;
      const started: StartedBlock = {
        job: Number(option(args, "--job")),
        arm: arm as Arm,
        pairing: pairing as Pairing,
        first: first as PairSeats["first"],
        round: Number(round),
        runs: Number(runs),
        rows: rows as Rows,
        offset: Number(offset),
        configSha256: sha256(configText),
      };
      if (
        !ARM_PLAN[started.arm]?.pairings.includes(started.pairing) ||
        (started.first !== "selected" && started.first !== "control") ||
        started.rows !== ARM_PLAN[started.arm].rows ||
        ![started.job, started.round, started.runs, started.offset].every(Number.isInteger)
      )
        throw new Error(`no launch runs the block ${line.join(" ")} of Job ${started.job}`);
      if (args[0] === "--started")
        await writeFile(join(directory, "started.json"), `${JSON.stringify(started, null, 2)}\n`);
      else {
        const block: BlockRecord = { ...started, exit: Number(option(args, "--exit")) };
        if (!Number.isInteger(block.exit))
          throw new Error(
            `--pairs-of takes the block's exit status, not ${option(args, "--exit")}`
          );
        await writeFile(join(directory, "block.json"), `${JSON.stringify(block, null, 2)}\n`);
        const summary = await blockPairsOf(config, block, async () =>
          Promise.all(
            (await filesNamed(directory, "parity.json")).map(async (path) => ({
              path: relative(directory, path),
              snapshot: await readJson<ParitySnapshot>(path),
            }))
          )
        );
        await writeFile(join(directory, "pairs.json"), `${JSON.stringify(summary, null, 2)}\n`);
        const { pairs } = summary;
        console.log(
          summary.refused !== undefined
            ? `${block.arm} ${block.pairing} ${block.first} round ${block.round}: records refused: ${summary.refused}`
            : `${block.arm} ${block.pairing} ${block.first} round ${block.round}: ${pairs.length} pairs, ${pairs.filter((pair) => !pair.recorded).length} with no record, ${pairs.filter((pair) => pair.content.length > 0).length} with different content, ${pairs.filter((pair) => pair.oracle.length > 0 || pair.crashedAfterRead !== null).length} with an unread oracle or a crash after the read, ${pairs.filter((pair) => pair.frames === null).length} without a captured paint`
        );
      }
    } else {
      const directory = args[0];
      if (directory === undefined || directory.startsWith("--"))
        throw new Error(
          "usage: bun e2e/acceptance/inbox-thread-parity-judge.ts <launch-dir> [--out <dir>] | --plan --job <j> --jobs <n> --rounds <r> [--pairs <p>] | --started <block-dir> --job <j> --block '<plan line>' | --pairs-of <block-dir> --job <j> --block '<plan line>' --exit <status> | --chosen [--config <file>] [--pairs <p>] | --markers"
        );
      const out = option(args, "--out") ?? directory;
      const launch = await readJson<LaunchRecord>(join(directory, "launch.json"));
      const blocks = await Promise.all(
        (await filesNamed(directory, "pairs.json")).map((path) => readJson<BlockPairs>(path))
      );
      const builds = await Promise.all(
        (await filesNamed(directory, "builds.json")).map((path) => readJson<JobBuilds>(path))
      );
      const started = await Promise.all(
        (await filesNamed(directory, "started.json")).map((path) => readJson<StartedBlock>(path))
      );
      const report = judgeLaunch(launch, blocks, builds, started);
      await writeFile(join(out, "judge.json"), `${JSON.stringify(report, null, 2)}\n`);
      await writeFile(join(out, "judge.md"), judgeMarkdown(report));
      for (const reason of report.reasons) console.log(`REASON: ${reason}`);
      console.log(
        `${report.verdict.toUpperCase()}: the thread comparison, ${blocks.length} blocks; ${join(out, "judge.md")}`
      );
      process.exitCode = report.verdict === "pass" ? 0 : report.verdict === "fail" ? 1 : 3;
    }
  } catch (error) {
    console.error(`ERROR: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 2;
  }
}
