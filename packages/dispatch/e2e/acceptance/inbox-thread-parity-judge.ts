/** The judge of the thread comparison's launch (`inbox-open-press.md`, "The two-build rule"). For
 *  each update kind of the fixed list (`inbox-thread-parity-launch.json`), it counts the pairs in
 *  which the selected page paints in a later commanded frame than its partner, and tests the
 *  candidate/base count against the base/base count of the same launch by a one-sided Fisher
 *  exact test, with Holm's correction across the list at the fixed family level. A pair with no
 *  usable answer counts as later in candidate/base and leaves the count elsewhere. A pair whose
 *  pages drew different content is judged on its content: in base/base the run is no pass, and in
 *  candidate/base or candidate/candidate the candidate fails the kind. Candidate/candidate frames
 *  decide nothing. The same test, against the same base/base counts, must fail the full-frame
 *  delay control's kind and the positive control's kind, the positive control's hook must have
 *  delayed exactly the pairs its seed chose and drawn enough of them exactly one frame late, and
 *  every Job must have built the same bundles with no hook in the candidate's, or the run is no
 *  pass. */
import { createHash } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join, relative } from "node:path";
import { seededDelay } from "../../web/src/lib/seeded-delay";
import {
  type PaintedPair,
  type PairSeats,
  type ParitySnapshot,
  paintFramesFromRelease,
  relativeUpdateContentDifferences,
  relativeUpdateDifferences,
  replyPairContentDifferences,
  replyPairDifferences,
} from "./inbox-thread-parity-compare";

/** The pairings a launch counts, each with its own fixed pair count. */
export const PAIRING_KEYS = [
  "candidate/base",
  "base/base",
  "candidate/candidate",
  "delay-control",
  "positive-control",
] as const;
export type PairingKey = (typeof PAIRING_KEYS)[number];

/** The positive control: the candidate's web app built to draw the refresh update one frame late
 *  in the one pair of each `1 / rate` that `seed` picks (`web/src/lib/seeded-delay.ts`). At least
 *  `exactLagShare` of those chosen pairs must paint exactly one frame later than their partner,
 *  or the hook did not produce the lag it claims. */
export interface PositiveControl {
  form: "seeded-refresh-delay";
  kind: string;
  event: string;
  rate: number;
  seed: number;
  exactLagShare: number;
}

/** The inputs fixed before a launch, as `inbox-thread-parity-launch.json` holds them. */
export interface ParityLaunchConfig {
  kinds: string[];
  pairs: Record<PairingKey, number>;
  familyLevel: number;
  /** The share of any pairing's pairs, over the run (`pairing`) and in any one kind (`kind`),
   *  that may be unavailable; more makes the run no pass. */
  unavailableCaps: { pairing: number; kind: number };
  delayControl: { kind: string; event: string };
  positiveControl: PositiveControl;
}

export const ARMS = ["candidate", "delay-control", "positive-control"] as const;
/** Which build A is in a block: the candidate itself, the candidate's web app built with one
 *  frame of delay on the delay control's event, or the positive control's build. */
export type Arm = (typeof ARMS)[number];
/** The selected page's build, then its partner's: `a` is the arm's A and `b` the frozen base. */
export type Pairing = "ab" | "bb" | "aa";
/** The rows a block runs: the selected-conversation row and every reply-pair row, or the
 *  selected-conversation row alone. */
export type Rows = "all" | "selected-conversation";

const SELECTED_CONVERSATION = "selected-conversation/";

/** Each arm's rows and pairings. Base/base and candidate/candidate run in the candidate's arm
 *  only: a control is judged against the candidate arm's base/base pairs. */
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
  /** The pairing's index of the block's first pair; its runs take the indices after it. */
  offset: number;
}

/** A block as its Job ran it, written beside the block's Playwright output. */
export interface BlockRecord extends PlannedBlock {
  job: number;
  configSha256: string;
  exit: number;
}

/** One measured pair: its pairing's index where the run recorded one, its first paint frames
 *  from the release, how many draws the delay controls' hook held on the selected page where
 *  the run recorded it, and either its content result or the reasons it has no usable answer.
 *  `mismatch` holds where the pages' drawn state, read after the change, differs
 *  (`*ContentDifferences` in `inbox-thread-parity-compare.ts`); such a pair is judged on its
 *  content, never counted as unavailable. `unavailable` holds why any other pair cannot be
 *  counted: no paint frame, no record, or a failed delivery or paint check. */
export interface PairSummary {
  kind: string;
  run: string;
  index: number | null;
  frames: { selected: number; control: number } | null;
  hookDelays: number | null;
  mismatch: string[];
  unavailable: string[];
}

export interface BlockPairs {
  block: BlockRecord;
  pairs: PairSummary[];
}

/** What the launcher records of a launch, beside its blocks' pairs. */
export interface LaunchRecord {
  schema: 1;
  id: string;
  ref: string;
  jobs: number;
  rounds: number;
  pairs: Record<PairingKey, number>;
  configText: string;
}

/** The strings the delay controls' hook (`web/src/lib/e2e-delay.ts`) puts in a bundle, and the
 *  ones each build must hold: none in the candidate's, and each control's own, which shows the
 *  check can see them. */
export const HOOK_MARKERS = ["__dispatchE2EDelays", "__dispatchE2EPairIndex"] as const;
const REQUIRED_MARKERS: Record<Arm, readonly string[]> = {
  candidate: [],
  "delay-control": ["__dispatchE2EDelays"],
  "positive-control": HOOK_MARKERS,
};

/** What one Job built, as its `builds.json` records it. */
export interface JobBuilds {
  job: number;
  ref: string;
  /** Each web bundle's digest: the sha256 of its files' sorted `sha256sum` lines. */
  web: Record<Arm | "base", string>;
  /** The frozen base's server binary's sha256. */
  baseServer: string;
  /** Each control's hook: the commit whose source holds it, those sources' blob ids, and the
   *  build settings that turn it on in that control's bundle alone. */
  hooks: Record<
    "delay-control" | "positive-control",
    { commit: string; sources: Record<string, string>; env: Record<string, string> }
  >;
  /** The `HOOK_MARKERS` each build's bundle holds. */
  markers: Record<Arm, string[]>;
}

/** The seeded positive control's `1 / rate`: one delayed pair in each run of that many. */
export function seededOneIn(control: PositiveControl): number {
  return Math.round(1 / control.rate);
}

/** The indices, of `pairs` positive-control pairs, whose refresh the seed chooses to delay. */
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

/** The kinds a block of `rows` measures, in the fixed list's order. */
export function rowKinds(config: ParityLaunchConfig, rows: Rows): string[] {
  return rows === "all"
    ? config.kinds
    : config.kinds.filter((kind) => kind.startsWith(SELECTED_CONVERSATION));
}

/** Job `job`'s blocks of a launch of `pairs` pairs for each pairing over `jobs` Jobs of `rounds`
 *  rounds. Every Job runs every arm, pairing and first page in each round, in an order that
 *  turns by one each round and each Job, so no arm runs at one end of every Job. Each pairing's
 *  pairs are indexed in Job, round and first-page order. */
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

/** The pairs of one block: every pair its `parity.json` snapshots hold, each with the reasons it
 *  cannot be counted, and one unavailable pair for each run that recorded none of a kind. */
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
        });
      for (const { kind, at, pair, check, content } of measured) {
        if (
          pair.seats?.selected !== seats.selected ||
          pair.seats.control !== seats.control ||
          pair.seats.first !== seats.first
        )
          throw new Error(
            `${path}: ${at} records seats ${JSON.stringify(pair.seats)}, not its block's ${JSON.stringify(seats)}`
          );
        const failures = check();
        const frames = paintFramesFromRelease(pair);
        // A recorded pair holds what each page drew, read after the change whether or not its
        // paint witness matched: content is judged wherever that state was read, and a page that
        // never drew the change differs in it. Only a pair the run never recorded has no answer.
        const mismatch = content();
        pairs.push({
          kind,
          run: `${path}#${at}`,
          index: pair.pairIndex ?? null,
          frames,
          hookDelays: pair.hookDelays?.[0] ?? null,
          mismatch,
          unavailable:
            mismatch.length > 0
              ? []
              : frames === null && failures.length === 0
                ? [`${at}: no whole paint frame`]
                : failures,
        });
      }
    }
  for (const kind of rowKinds(config, block.rows)) {
    const found = pairs.filter((pair) => pair.kind === kind).length;
    if (found > block.runs)
      throw new Error(`the block holds ${found} ${kind} pairs, more than its ${block.runs} runs`);
    for (let missing = found; missing < block.runs; missing += 1)
      pairs.push({
        kind,
        run: `run ${missing + 1} of ${block.runs}`,
        index: null,
        frames: null,
        hookDelays: null,
        mismatch: [],
        unavailable: ["the run recorded no pair"],
      });
  }
  return pairs;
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

/** The one-sided Fisher exact test of a first pairing's `later1` of `n1` against a second's
 *  `later2` of `n2`: the chance, with the two pairings' later pairs pooled, that the first holds
 *  `later1` or more of them. */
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

/** The two-sided exact binomial test of `k` of `n` at even odds. */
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

/** Holm's step-down correction of `pValues` at family level `level`: the k-th smallest p meets
 *  `level / (m - k + 1)`, and the hypotheses are rejected in that order until one is not. Equal
 *  p values keep the list's order. */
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
  /** Measured pairs in which the selected page painted in a later, an earlier or the same
   *  commanded frame as its partner. */
  later: number;
  earlier: number;
  equal: number;
  /** Pairs with no usable answer (`tested` says how each test counts them). */
  unavailable: number;
  /** Pairs whose pages drew different content, which no frame count holds. */
  mismatched: number;
  /** Pairs with the selected page in the first browser, and with its partner there. */
  selectedFirst: number;
  controlFirst: number;
  /** Measured pairs in which the first browser's page painted later, and the second's. */
  firstLater: number;
  secondLater: number;
}

/** The pairs a test counts, and those of them it counts as later. In candidate/base
 *  (`unavailableLater`) each pair with no usable answer counts as later, so a candidate that
 *  never paints cannot drop out. Elsewhere it leaves the count: in base/base it cannot raise the
 *  bar the candidate is tested against, and a control fails only on frames it drew later. */
export function tested(
  counts: PairingCounts,
  unavailableLater: boolean
): { later: number; of: number } {
  const measured = counts.later + counts.earlier + counts.equal;
  return unavailableLater
    ? { later: counts.later + counts.unavailable, of: measured + counts.unavailable }
    : { later: counts.later, of: measured };
}

export function allPairs(counts: PairingCounts): number {
  return counts.later + counts.earlier + counts.equal + counts.unavailable + counts.mismatched;
}

export interface KindJudgement {
  kind: string;
  pairings: Partial<Record<Pairing, PairingCounts>>;
  /** The test of the arm's `ab` later count against the candidate arm's base/base count; null
   *  where the arm runs no row of the kind, which then enters Holm's correction at p = 1. */
  p: number | null;
  rank: number;
  threshold: number;
  /** Holm's correction rejects the kind: its selected page paints later than chance allows. */
  later: boolean;
}

export interface PositionJudgement {
  kind: string;
  firstLater: number;
  secondLater: number;
  p: number;
  threshold: number;
  beyondChance: boolean;
  balanced: boolean;
}

/** A pair the report lists with its reasons: one with no usable answer, or one whose pages drew
 *  different content. */
export interface ListedPair {
  arm: Arm;
  pairing: Pairing;
  /** Null for runs the launch holds no block of, whose first page is not known. */
  first: PairSeats["first"] | null;
  kind: string;
  run: string;
  reasons: string[];
}

export interface JudgeReport {
  schema: 1;
  verdict: "pass" | "fail" | "no pass";
  reasons: string[];
  /** Every cause of no pass the judge found, whichever decided the verdict: content that
   *  differs in base/base, the builds, the pair counts, the controls, the caps and seat balance. */
  noPassCauses: string[];
  /** Every cause of fail: content the candidate drew unlike its partner's, and kinds it paints
   *  later beyond chance. */
  failCauses: string[];
  fixed: ParityLaunchConfig;
  configSha256: string;
  launch: Omit<LaunchRecord, "configText">;
  arms: { arm: Arm; kinds: KindJudgement[] }[];
  position: PositionJudgement[];
  /** The seeded positive control: each pair its seed chose, with the hook's own count of the
   *  draws it held there and the pair's first paint frames; how many chosen pairs painted exactly
   *  one frame later than their partner, and how many two or more frames later, a count that
   *  decides nothing (dispatch://LINUX-3826/comment/92bd4342-0727-4fca-b763-695e6a2c9461); and
   *  the unchosen pairs the hook delayed. */
  seeded: {
    seed: number;
    oneIn: number;
    chosen: {
      index: number;
      hookDelays: number | null;
      frames: { selected: number; control: number } | null;
    }[];
    exactLag: number;
    exactLagShare: number | null;
    laterByTwoOrMore: number;
    delayedUnchosen: number[];
  };
  builds: JobBuilds[];
  outsideKinds: string[];
  unavailable: ListedPair[];
  mismatched: ListedPair[];
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** Judges a launch from its record, every block's pairs and every Job's builds. */
export function judgeLaunch(
  launch: LaunchRecord,
  blocks: readonly BlockPairs[],
  builds: readonly JobBuilds[]
): JudgeReport {
  const config = JSON.parse(launch.configText) as ParityLaunchConfig;
  validateConfig(config);
  const configSha256 = sha256(launch.configText);
  for (const key of PAIRING_KEYS)
    if (!Number.isInteger(launch.pairs?.[key]) || launch.pairs[key] <= 0 || launch.pairs[key] % 2)
      throw new Error(`the launch's ${key} pair count cannot be split by seat`);
  const kinds = new Set(config.kinds);
  const counts = new Map<string, PairingCounts>();
  const ran = new Map<string, number>();
  const unavailable: ListedPair[] = [];
  const mismatched: ListedPair[] = [];
  const outsideKinds = new Set<string>();
  const key = (arm: Arm, pairing: Pairing, kind: string) => `${arm} ${pairing} ${kind}`;
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings)
      for (const kind of rowKinds(config, ARM_PLAN[arm].rows))
        counts.set(key(arm, pairing, kind), {
          declared: launch.pairs[pairingKey(arm, pairing)],
          later: 0,
          earlier: 0,
          equal: 0,
          unavailable: 0,
          mismatched: 0,
          selectedFirst: 0,
          controlFirst: 0,
          firstLater: 0,
          secondLater: 0,
        });
  for (const { block, pairs } of blocks) {
    if (block.configSha256 !== configSha256)
      throw new Error(
        `Job ${block.job}'s ${block.arm} ${block.pairing} block ran with another fixed input file`
      );
    if (!ARM_PLAN[block.arm]?.pairings.includes(block.pairing))
      throw new Error(`no launch runs a ${block.arm} ${block.pairing} block`);
    const seat = `${block.arm} ${block.pairing} ${block.first}`;
    ran.set(seat, (ran.get(seat) ?? 0) + block.runs);
    for (const pair of pairs) {
      const counted = counts.get(key(block.arm, block.pairing, pair.kind));
      if (counted === undefined) {
        if (!kinds.has(pair.kind)) outsideKinds.add(pair.kind);
        continue;
      }
      if (block.first === "selected") counted.selectedFirst += 1;
      else counted.controlFirst += 1;
      const listed = {
        arm: block.arm,
        pairing: block.pairing,
        first: block.first,
        kind: pair.kind,
        run: `job ${block.job} round ${block.round}: ${pair.run}`,
      };
      if (pair.mismatch.length > 0) {
        counted.mismatched += 1;
        mismatched.push({ ...listed, reasons: pair.mismatch });
        continue;
      }
      if (pair.frames === null || pair.unavailable.length > 0) {
        counted.unavailable += 1;
        unavailable.push({ ...listed, reasons: pair.unavailable });
        continue;
      }
      const { selected, control } = pair.frames;
      if (selected > control) counted.later += 1;
      else if (selected < control) counted.earlier += 1;
      else counted.equal += 1;
      const [first, second] =
        block.first === "selected" ? [selected, control] : [control, selected];
      if (first > second) counted.firstLater += 1;
      else if (second > first) counted.secondLater += 1;
    }
  }
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings) {
      const declared = launch.pairs[pairingKey(arm, pairing)];
      const runs =
        (ran.get(`${arm} ${pairing} selected`) ?? 0) + (ran.get(`${arm} ${pairing} control`) ?? 0);
      if (runs > declared)
        throw new Error(`${arm} ${pairing} ran ${runs} runs, more than its ${declared} pairs`);
      if (runs === declared) continue;
      for (const kind of rowKinds(config, ARM_PLAN[arm].rows)) {
        const counted = counts.get(key(arm, pairing, kind));
        if (counted === undefined) continue;
        counted.unavailable += declared - runs;
        unavailable.push({
          arm,
          pairing,
          first: null,
          kind,
          run: `${declared - runs} runs`,
          reasons: ["the launch holds no block of these runs"],
        });
      }
    }
  const reasons: string[] = [];
  const arms = ARMS.map((arm) => {
    const measured = new Set(rowKinds(config, ARM_PLAN[arm].rows));
    const pValues = config.kinds.map((kind) => {
      if (!measured.has(kind)) return null;
      const selected = counts.get(key(arm, "ab", kind));
      const reference = counts.get(key("candidate", "bb", kind));
      if (selected === undefined || reference === undefined) return null;
      const test = tested(selected, arm === "candidate");
      const bar = tested(reference, false);
      return fisherOneSided(test.later, test.of, bar.later, bar.of);
    });
    const steps = holm(
      pValues.map((p) => p ?? 1),
      config.familyLevel
    );
    const judged = config.kinds.map(
      (kind, index): KindJudgement => ({
        kind,
        pairings: Object.fromEntries(
          (arm === "candidate" ? ARM_PLAN.candidate.pairings : (["ab", "bb"] as const)).flatMap(
            (pairing) => {
              // A control's reference is the candidate arm's base/base, beside the control's own.
              const counted = counts.get(key(pairing === "ab" ? arm : "candidate", pairing, kind));
              return counted === undefined ? [] : [[pairing, counted]];
            }
          )
        ),
        p: pValues[index],
        rank: steps[index].rank,
        threshold: steps[index].threshold,
        later: steps[index].rejected,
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
  const verdictOf = (arm: Arm, kind: string) =>
    arms.find((entry) => entry.arm === arm)?.kinds.find((entry) => entry.kind === kind);
  // Content that differs is judged before any frame count, and needs no statistic: in base/base
  // it is the harness's fault, and in the candidate's pairings it fails the kind. A control's
  // pairs that differ leave its count, as its unavailable pairs do.
  const harness: string[] = [];
  const differing: string[] = [];
  for (const kind of config.kinds) {
    const reference = counts.get(key("candidate", "bb", kind))?.mismatched ?? 0;
    if (reference > 0)
      harness.push(
        `base/base ${kind}: ${reference} of its pairs drew different content, a fault of the harness`
      );
    const against = counts.get(key("candidate", "ab", kind))?.mismatched ?? 0;
    const itself = counts.get(key("candidate", "aa", kind))?.mismatched ?? 0;
    if (against + itself > 0)
      differing.push(
        `${kind}: the candidate drew content unlike its partner's in ${against} candidate/base and ${itself} candidate/candidate pairs`
      );
  }
  reasons.push(...harness, ...differing);
  const changed = PAIRING_KEYS.filter((pairing) => launch.pairs[pairing] !== config.pairs[pairing]);
  const notDecisive = changed.length > 0;
  const miscounted = changed.map(
    (pairing) =>
      `the launch ran ${launch.pairs[pairing]} ${pairing} pairs, not the fixed ${config.pairs[pairing]}`
  );
  reasons.push(...miscounted);
  const positive = config.positiveControl;
  const oneIn = seededOneIn(positive);
  const controls: string[] = [];
  if (verdictOf("delay-control", config.delayControl.kind)?.later !== true)
    controls.push(`the full-frame delay control did not fail ${config.delayControl.kind}`);
  if (verdictOf("positive-control", positive.kind)?.later !== true)
    controls.push(
      `the positive control (seed ${positive.seed}, one pair in ${oneIn}) did not fail ${positive.kind}: the instrument is not strong enough at this pair count`
    );
  // The hook's own count, not the frames, says which pairs it delayed: a chosen pair whose base
  // paints late by chance still shows the hook's delay.
  const seededPairs = new Map<number, PairSummary>();
  for (const { block, pairs } of blocks)
    if (block.arm === "positive-control")
      for (const pair of pairs)
        if (pair.kind === positive.kind && pair.index !== null) {
          if (seededPairs.has(pair.index))
            throw new Error(
              `the positive control holds two ${positive.kind} pairs of index ${pair.index}`
            );
          seededPairs.set(pair.index, pair);
        }
  const chosen = chosenPairs(positive, launch.pairs["positive-control"]);
  const chosenSet = new Set(chosen);
  const unmeasured = chosen.filter(
    (index) => (seededPairs.get(index)?.hookDelays ?? null) === null
  );
  const undelayed = chosen.filter((index) => seededPairs.get(index)?.hookDelays === 0);
  const delayedUnchosen = [...seededPairs.values()]
    .filter((pair) => !chosenSet.has(pair.index ?? -1) && (pair.hookDelays ?? 0) > 0)
    .map((pair) => pair.index ?? -1)
    .sort((left, right) => left - right);
  for (const [indices, what] of [
    [unmeasured, "chosen pairs with no record of the hook"],
    [undelayed, "chosen pairs the hook did not delay"],
    [delayedUnchosen, "unchosen pairs the hook delayed"],
  ] as const)
    if (indices.length > 0)
      controls.push(
        `the positive control's hook did not delay exactly the pairs its seed chose: ${what}: ${indices.join(", ")}`
      );
  // How many frames later each chosen pair with a usable answer and no content difference
  // painted; the share's denominator stays every chosen pair.
  const lagOf = (index: number) => {
    const pair = seededPairs.get(index);
    if (
      pair === undefined ||
      pair.frames === null ||
      pair.unavailable.length > 0 ||
      pair.mismatch.length > 0
    )
      return null;
    return pair.frames.selected - pair.frames.control;
  };
  const exactLag = chosen.filter((index) => lagOf(index) === 1).length;
  if (exactLag < positive.exactLagShare * chosen.length)
    controls.push(
      `the positive control's hook did not produce the claimed lag: ${exactLag} of ${chosen.length} chosen pairs (${(exactLag / chosen.length).toFixed(3)}) painted exactly one frame later than the base, fewer than ${positive.exactLagShare}`
    );
  reasons.push(...controls);
  const built: string[] = [];
  for (let job = 1; job <= launch.jobs; job += 1)
    if (!builds.some((entry) => entry.job === job)) built.push(`Job ${job} recorded no builds`);
  for (const entry of builds) {
    if (entry.ref !== launch.ref)
      built.push(`Job ${entry.job} built ${entry.ref}, not the launch's ref`);
    for (const arm of ARMS) {
      const found = entry.markers[arm] ?? [];
      if (arm === "candidate" && found.length > 0)
        built.push(
          `Job ${entry.job}'s candidate bundle holds the hook's markers ${found.join(", ")}`
        );
      const lacking = REQUIRED_MARKERS[arm].filter((marker) => !found.includes(marker));
      if (lacking.length > 0)
        built.push(
          `Job ${entry.job}'s ${arm} bundle lacks the hook's markers ${lacking.join(", ")}, so the marker check sees nothing`
        );
    }
  }
  for (const name of [...ARMS, "base"] as const) {
    const digests = [...new Set(builds.map((entry) => entry.web[name]))];
    if (digests.length > 1)
      built.push(`the Jobs built different ${name} bundles: ${digests.join(", ")}`);
  }
  const servers = [...new Set(builds.map((entry) => entry.baseServer))];
  if (servers.length > 1)
    built.push(`the Jobs built different base servers: ${servers.join(", ")}`);
  reasons.push(...built);
  // The caps make a run no pass before its verdict: past them a broken instrument, not the
  // builds, would decide, whichever way a pairing counts its unavailable pairs. They hold for
  // every pairing, candidate/candidate included. A control's pairs whose content differs leave
  // its count as unavailable ones do, and count toward its caps
  // (dispatch://LINUX-3826/comment/977d4d95-7293-41d6-a646-c0e256b0eab6).
  const capped: string[] = [];
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings) {
      const declared = launch.pairs[pairingKey(arm, pairing)];
      const lost = (counted: PairingCounts) =>
        counted.unavailable + (arm === "candidate" ? 0 : counted.mismatched);
      const what = arm === "candidate" ? "unavailable" : "unavailable or with other content";
      const measured = rowKinds(config, ARM_PLAN[arm].rows).flatMap((kind) => {
        const counted = counts.get(key(arm, pairing, kind));
        return counted === undefined ? [] : [{ kind, counted }];
      });
      const missing = measured.reduce((sum, { counted }) => sum + lost(counted), 0);
      if (missing > config.unavailableCaps.pairing * declared * measured.length)
        capped.push(
          `${PAIRING_NAMES[arm][pairing]}: ${missing} of ${declared * measured.length} pairs ${what}, more than ${config.unavailableCaps.pairing * 100}%`
        );
      for (const { kind, counted } of measured)
        if (lost(counted) > config.unavailableCaps.kind * declared)
          capped.push(
            `${PAIRING_NAMES[arm][pairing]} ${kind}: ${lost(counted)} of ${declared} pairs ${what}, more than ${config.unavailableCaps.kind * 100}%`
          );
    }
  reasons.push(...capped);
  const failing = (arms.find((entry) => entry.arm === "candidate")?.kinds ?? []).filter(
    (entry) => entry.later
  );
  const later = failing.map(
    (entry) =>
      `${entry.kind}: the candidate paints later than the base beyond chance (p ${figure(entry.p)} at Holm threshold ${figure(entry.threshold)})`
  );
  reasons.push(...later);
  const placed = position.filter((entry) => !entry.balanced && entry.beyondChance);
  const unbalanced = placed.map(
    (entry) =>
      `${entry.kind}: the pairs are not balanced by seat, and base/base's position effect is beyond chance (p ${figure(entry.p)})`
  );
  reasons.push(...unbalanced);
  const verdict =
    harness.length > 0 || built.length > 0
      ? "no pass"
      : differing.length > 0
        ? "fail"
        : notDecisive || controls.length > 0 || capped.length > 0
          ? "no pass"
          : failing.length > 0
            ? "fail"
            : placed.length > 0
              ? "no pass"
              : "pass";
  const { configText: _configText, ...launchFields } = launch;
  return {
    schema: 1,
    verdict,
    reasons,
    noPassCauses: [...harness, ...built, ...miscounted, ...controls, ...capped, ...unbalanced],
    failCauses: [...differing, ...later],
    fixed: config,
    configSha256,
    launch: launchFields,
    arms,
    position,
    seeded: {
      seed: positive.seed,
      oneIn,
      chosen: chosen.map((index) => ({
        index,
        hookDelays: seededPairs.get(index)?.hookDelays ?? null,
        frames: seededPairs.get(index)?.frames ?? null,
      })),
      exactLag,
      exactLagShare: chosen.length === 0 ? null : exactLag / chosen.length,
      laterByTwoOrMore: chosen.filter((index) => (lagOf(index) ?? 0) >= 2).length,
      delayedUnchosen,
    },
    builds: [...builds].sort((left, right) => left.job - right.job),
    outsideKinds: [...outsideKinds].sort(),
    unavailable,
    mismatched,
  };
}

function cell(counts: PairingCounts | undefined): string {
  return counts === undefined
    ? ""
    : `${counts.later} (+${counts.unavailable} unavailable) / ${counts.earlier} / ${counts.equal}${counts.mismatched > 0 ? ` (+${counts.mismatched} other content)` : ""} of ${allPairs(counts)}`;
}

function figure(value: number | null): string {
  return value === null ? "not run" : value.toPrecision(3);
}

const ARM_TITLES: Record<Arm, string> = {
  candidate: "The candidate",
  "delay-control": "The full-frame delay control",
  "positive-control": "The positive control",
};

/** The report for a person: the verdict and its reasons, the fixed inputs, and per kind the
 *  counts of every pairing, p, Holm's threshold and the verdict. */
export function judgeMarkdown(report: JudgeReport): string {
  const { fixed, launch } = report;
  const lines = [
    "# The thread comparison's two-build judge",
    "",
    `Verdict: **${report.verdict}**.`,
    "",
    `No-pass causes found:${report.noPassCauses.length === 0 ? " none" : ""}`,
    ...report.noPassCauses.map((cause) => `- ${cause}`),
    "",
    `Fail causes found:${report.failCauses.length === 0 ? " none" : ""}`,
    ...report.failCauses.map((cause) => `- ${cause}`),
    "",
    `Fixed before the launch (sha256 ${report.configSha256}): ${PAIRING_KEYS.map((pairing) => `${fixed.pairs[pairing]} ${pairing}`).join(", ")} pairs, family level ${fixed.familyLevel}, Holm's correction over the ${fixed.kinds.length} kinds below; an unavailable pair counts as later in candidate/base and leaves the count elsewhere, and more than ${fixed.unavailableCaps.pairing * 100}% of any pairing's pairs, or ${fixed.unavailableCaps.kind * 100}% of one kind's, makes the run no pass.`,
    `The full-frame delay control delays \`${fixed.delayControl.event}\` by one frame and must fail ${fixed.delayControl.kind}; the positive control draws ${fixed.positiveControl.kind} one frame late in the one pair of each ${report.seeded.oneIn} that seed ${report.seeded.seed} chooses, and must fail it.`,
    `Launch ${launch.id} at ${launch.ref}: ${launch.jobs} Jobs of ${launch.rounds} rounds, ${PAIRING_KEYS.map((pairing) => `${launch.pairs[pairing]} ${pairing}`).join(", ")} pairs.`,
    "Each count is later / earlier / equal: the pairs in which the selected page painted in a later, earlier or the same commanded frame as its partner. Unavailable pairs count as later in candidate/base and leave the count elsewhere; pairs whose pages drew other content are judged on their content alone.",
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
    "| Pair | Hook delays | Selected frame | Base frame | Difference |",
    "| --- | --- | --- | --- | --- |",
    ...seeded.chosen.map(
      ({ index, hookDelays, frames }) =>
        `| ${index} | ${hookDelays ?? "not recorded"} | ${frames?.selected ?? "none"} | ${frames?.control ?? "none"} | ${frames === null ? "none" : frames.selected - frames.control} |`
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
    `Unavailable pairs: ${report.unavailable.length}; pairs whose pages drew different content: ${report.mismatched.length}; \`judge.json\` lists each.`,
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

/** The fixed pair counts, or `override` pairs for every pairing in a smoke launch. */
export function smokePairs(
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
    } else if (args[0] === "--pairs-of") {
      const directory = args[1];
      const line = option(args, "--block")?.split(" ");
      if (directory === undefined || line?.length !== 7)
        throw new Error(
          "--pairs-of takes a block directory, --job, --block '<arm> <pairing> <first> <round> <runs> <rows> <offset>' and --exit"
        );
      const configText = await readFile(CONFIG_PATH, "utf8");
      const config = JSON.parse(configText) as ParityLaunchConfig;
      validateConfig(config);
      const [arm, pairing, first, round, runs, rows, offset] = line;
      const block: BlockRecord = {
        job: Number(option(args, "--job")),
        arm: arm as Arm,
        pairing: pairing as Pairing,
        first: first as PairSeats["first"],
        round: Number(round),
        runs: Number(runs),
        rows: rows as Rows,
        offset: Number(offset),
        configSha256: sha256(configText),
        exit: Number(option(args, "--exit")),
      };
      if (
        !ARM_PLAN[block.arm]?.pairings.includes(block.pairing) ||
        (block.first !== "selected" && block.first !== "control") ||
        block.rows !== ARM_PLAN[block.arm].rows ||
        ![block.job, block.round, block.runs, block.offset, block.exit].every(Number.isInteger)
      )
        throw new Error(`no launch runs the block ${line.join(" ")} of Job ${block.job}`);
      await writeFile(join(directory, "block.json"), `${JSON.stringify(block, null, 2)}\n`);
      const measured = await Promise.all(
        (await filesNamed(directory, "parity.json")).map(async (path) => ({
          path: relative(directory, path),
          snapshot: await readJson<ParitySnapshot>(path),
        }))
      );
      const pairs = summarizeBlock(config, block, measured);
      await writeFile(
        join(directory, "pairs.json"),
        `${JSON.stringify({ block, pairs } satisfies BlockPairs, null, 2)}\n`
      );
      console.log(
        `${block.arm} ${block.pairing} ${block.first} round ${block.round}: ${pairs.length} pairs, ${pairs.filter((pair) => pair.unavailable.length > 0).length} unavailable, ${pairs.filter((pair) => pair.mismatch.length > 0).length} with different content`
      );
    } else {
      const directory = args[0];
      if (directory === undefined || directory.startsWith("--"))
        throw new Error(
          "usage: bun e2e/acceptance/inbox-thread-parity-judge.ts <launch-dir> [--out <dir>] | --plan --job <j> --jobs <n> --rounds <r> [--pairs <p>] | --pairs-of <block-dir> --job <j> --block '<plan line>' --exit <status> | --chosen [--config <file>] [--pairs <p>] | --markers"
        );
      const out = option(args, "--out") ?? directory;
      const launch = await readJson<LaunchRecord>(join(directory, "launch.json"));
      const blocks = await Promise.all(
        (await filesNamed(directory, "pairs.json")).map((path) => readJson<BlockPairs>(path))
      );
      const builds = await Promise.all(
        (await filesNamed(directory, "builds.json")).map((path) => readJson<JobBuilds>(path))
      );
      const report = judgeLaunch(launch, blocks, builds);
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
