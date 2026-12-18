import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { seededDelay } from "../../web/src/lib/seeded-delay";
import {
  type PaintedPair,
  type ParitySnapshot,
  paintFramesFromRelease,
  type RelativeConversationUpdate,
  relativeUpdateSettled,
  replyPairKeys,
  SEAT_CHECK,
} from "../acceptance/inbox-thread-parity-compare";
import {
  ARM_PLAN,
  ARMS,
  type Arm,
  type BlockPairs,
  type BlockRecord,
  binomialTwoSided,
  blockPairsOf,
  COLUMN_NAMES,
  COLUMNS,
  type Column,
  capsExcessLine,
  chosenPairs,
  columnOf,
  expectedHook,
  fisherOneSided,
  HOOK_MARKERS,
  holm,
  type JobBuilds,
  type JudgeReport,
  judgeLaunch,
  judgeMarkdown,
  type LaunchRecord,
  PAIR_STATES,
  PAIRING_KEYS,
  type Pairing,
  type PairingCounts,
  type PairingKey,
  type PairState,
  type PairSummary,
  type ParityLaunchConfig,
  pairingKey,
  pairState,
  planJob,
  rowKinds,
  STATE_PHRASES,
  type StartedBlock,
  summarizeBlock,
  validateConfig,
} from "../acceptance/inbox-thread-parity-judge";

const configText = readFileSync(
  fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
  "utf8"
);
const config = JSON.parse(configText) as ParityLaunchConfig;
const configSha256 = createHash("sha256").update(configText).digest("hex");

const REFRESH = "selected-conversation/refresh";
const WITHDRAWAL = "selected-conversation/withdrawal";
const REPLY = "selected-conversation/reply";

/** The fixed inputs with every pairing at 270 pairs, which the judge's rows below were written
 *  for: the rules do not depend on the counts. */
const UNIFORM: ParityLaunchConfig = {
  ...config,
  pairs: Object.fromEntries(PAIRING_KEYS.map((key) => [key, 270])) as Record<PairingKey, number>,
};

/** The fixed inputs with the seeded positive control's rate or seed changed. */
function seededConfig(change: { rate?: number; seed?: number } = {}): ParityLaunchConfig {
  return {
    ...config,
    positiveControl: {
      ...config.positiveControl,
      rate: change.rate ?? config.positiveControl.rate,
      seed: change.seed ?? config.positiveControl.seed,
    },
  };
}

/** One Job's builds, as a Job that built every bundle with its hook in the controls alone
 *  records them. */
const BUILDS: JobBuilds[] = [
  {
    job: 1,
    ref: "a".repeat(40),
    web: {
      candidate: "c".repeat(64),
      "delay-control": "d".repeat(64),
      "positive-control": "e".repeat(64),
      base: "f".repeat(64),
    },
    baseServer: "0".repeat(64),
    hooks: {
      "delay-control": {
        commit: "a".repeat(40),
        sources: { "packages/dispatch/web/src/lib/e2e-delay.ts": "1".repeat(40) },
        env: { DISPATCH_E2E_DELAYED_EVENT: "message.withdrawn" },
      },
      "positive-control": {
        commit: "a".repeat(40),
        sources: { "packages/dispatch/web/src/lib/e2e-delay.ts": "1".repeat(40) },
        env: {
          DISPATCH_E2E_DELAYED_EVENT: "message.created",
          DISPATCH_E2E_DELAY_ONE_IN: "10",
          DISPATCH_E2E_DELAY_SEED: "3826",
        },
      },
    },
    markers: {
      candidate: [],
      "delay-control": ["__dispatchE2EDelays"],
      "positive-control": [...HOOK_MARKERS],
    },
  },
];

describe("the fixed inputs", () => {
  test("hold every compared update kind, the approved pair counts, a family level of 0.05 and the seeded positive control", () => {
    validateConfig(config);
    expect(config.kinds).toEqual([
      REFRESH,
      WITHDRAWAL,
      "selected-conversation/registry-rename",
      REPLY,
      ...replyPairKeys(),
    ]);
    expect(config.pairs).toEqual({
      "candidate/base": 450,
      "base/base": 450,
      "candidate/candidate": 90,
      "delay-control": 90,
      "positive-control": 450,
    });
    expect(config.familyLevel).toBe(0.05);
    expect(config.unavailableCaps).toEqual({ pairing: 0.02, kind: 0.05 });
    expect(config.delayControl).toEqual({ kind: WITHDRAWAL, event: "message.withdrawn" });
    expect(config.positiveControl).toEqual({
      form: "seeded-refresh-delay",
      kind: REFRESH,
      event: "message.created",
      rate: 0.1,
      seed: 3826,
      exactLagShare: 0.75,
    });
    expect(chosenPairs(config.positiveControl, 450)).toHaveLength(45);
  });

  test("refuse a control kind outside the list, an odd pair count, a level outside (0, 1), another positive-control form, a seeded rate that is not one in a whole number or an exact-lag share outside (0, 1]", () => {
    expect(() =>
      validateConfig({
        ...config,
        positiveControl: { ...config.positiveControl, kind: "agent/edit" },
      })
    ).toThrow();
    expect(() =>
      validateConfig({
        ...config,
        positiveControl: {
          ...config.positiveControl,
          form: "unrepaired-head",
        } as unknown as ParityLaunchConfig["positiveControl"],
      })
    ).toThrow();
    expect(() =>
      validateConfig({ ...config, delayControl: { kind: "issue-comment/add", event: "x" } })
    ).toThrow();
    expect(() =>
      validateConfig({ ...config, pairs: { ...config.pairs, "base/base": 271 } })
    ).toThrow();
    expect(() => validateConfig({ ...config, familyLevel: 1 })).toThrow();
    expect(config.witnessFamilyLevel).toBe(0.01);
    const { witnessFamilyLevel: _level, ...unlevelled } = config;
    expect(() => validateConfig(unlevelled as ParityLaunchConfig)).toThrow(
      "the witness family level"
    );
    for (const witnessFamilyLevel of [0, 1, "0.01"])
      expect(() =>
        validateConfig({ ...config, witnessFamilyLevel } as unknown as ParityLaunchConfig)
      ).toThrow("the witness family level");
    expect(() =>
      validateConfig({ ...config, unavailableCaps: { pairing: 1, kind: 0.05 } })
    ).toThrow();
    expect(() => validateConfig({ ...config, kinds: [...config.kinds, REFRESH] })).toThrow();
    expect(() => validateConfig(seededConfig({ rate: 0.3 }))).toThrow();
    expect(() => validateConfig(seededConfig({ seed: 1.5 }))).toThrow();
    expect(() =>
      validateConfig({ ...config, pairs: { ...config.pairs, "positive-control": 454 } })
    ).toThrow();
    for (const exactLagShare of [0, 1.5])
      expect(() =>
        validateConfig({
          ...config,
          positiveControl: { ...config.positiveControl, exactLagShare },
        })
      ).toThrow();
    validateConfig(seededConfig({ seed: 7 }));
    validateConfig(UNIFORM);
  });
});

describe("the one-sided Fisher exact test", () => {
  test("gives the known p values of the earlier launch's refresh counts and of 270 pairs", () => {
    expect(fisherOneSided(8, 90, 1, 90)).toBeCloseTo(0.017221886830869164, 12);
    expect(fisherOneSided(8, 90, 4, 90)).toBeCloseTo(0.18548807855562308, 12);
    expect(fisherOneSided(20, 270, 5, 270)).toBeCloseTo(0.0016513303059739381, 12);
    expect(fisherOneSided(12, 270, 4, 270)).toBeCloseTo(0.036248862494817506, 12);
    expect(fisherOneSided(5, 270, 5, 270)).toBeCloseTo(0.6242011851476245, 10);
    expect(fisherOneSided(270, 270, 4, 270) / 1.8599462123983027e-153).toBeCloseTo(1, 9);
  });

  test("is one-sided: fewer later pairs than the reference give a p near 1", () => {
    expect(fisherOneSided(1, 90, 8, 90)).toBeCloseTo(0.9984168220626332, 12);
    expect(fisherOneSided(0, 270, 0, 270)).toBe(1);
  });

  test("gives 1 for a pairing with no pairs, and refuses a count above its pairs", () => {
    expect(fisherOneSided(0, 0, 3, 270)).toBe(1);
    expect(() => fisherOneSided(3, 2, 0, 270)).toThrow();
    expect(() => fisherOneSided(1.5, 2, 0, 270)).toThrow();
  });
});

describe("Holm's correction", () => {
  test("holds the smallest p to the level over m, then steps down and stops at the first that fails", () => {
    expect(holm([0.04, 0.001, 0.03], 0.05)).toEqual([
      { rank: 3, threshold: 0.05, rejected: false },
      { rank: 1, threshold: 0.05 / 3, rejected: true },
      { rank: 2, threshold: 0.025, rejected: false },
    ]);
  });

  test("rejects every hypothesis while each p meets its own threshold", () => {
    expect(holm([0.04, 0.01, 0.02], 0.05).map((step) => step.rejected)).toEqual([true, true, true]);
  });

  test("keeps the list's order for equal p values", () => {
    expect(holm([0.5, 0.5], 0.05).map((step) => step.rank)).toEqual([1, 2]);
  });
});

describe("the two-sided binomial test of a position effect", () => {
  test("gives the known p values at even odds, the same for either seat", () => {
    expect(binomialTwoSided(20, 25)).toBeCloseTo(0.004077315330505371, 12);
    expect(binomialTwoSided(5, 25)).toBeCloseTo(0.004077315330505371, 12);
    expect(binomialTwoSided(36, 50)).toBeCloseTo(0.0026021714567221466, 12);
    expect(binomialTwoSided(30, 50)).toBeCloseTo(0.20263875106454066, 12);
    expect(binomialTwoSided(12, 25)).toBe(1);
    expect(binomialTwoSided(0, 0)).toBe(1);
  });
});

describe("the launch plan", () => {
  /** Every Job's blocks of a launch, each with its Job. */
  const launchPlan = (jobs: number, rounds: number, pairs: Record<PairingKey, number>) =>
    Array.from({ length: jobs }, (_, index) =>
      planJob(index + 1, { jobs, rounds, pairs }).map((block) => ({ ...block, job: index + 1 }))
    ).flat();

  for (const [name, jobs, rounds, pairs] of [
    ["270 for each pairing over 27 Jobs of 5 rounds", 27, 5, UNIFORM.pairs],
    ["the fixed 450 and 90 over 45 Jobs of 1 round", 45, 1, config.pairs],
    ["the fixed 450 and 90 over 15 Jobs of 3 rounds", 15, 3, config.pairs],
  ] as const)
    test(`puts each page first in half of every pairing's pairs, every pairing in every round of every Job, and indexes each pair once: ${name}`, () => {
      const blocks = launchPlan(jobs, rounds, pairs);
      for (const arm of ARMS)
        for (const pairing of ARM_PLAN[arm].pairings) {
          const declared = pairs[pairingKey(arm, pairing)];
          const own = blocks.filter((block) => block.arm === arm && block.pairing === pairing);
          for (const first of ["selected", "control"] as const)
            expect(
              own
                .filter((block) => block.first === first)
                .reduce((runs, block) => runs + block.runs, 0),
              `${arm} ${pairing} ${first}`
            ).toBe(declared / 2);
          const indices = own
            .flatMap((block) => Array.from({ length: block.runs }, (_, run) => block.offset + run))
            .sort((left, right) => left - right);
          expect(indices).toEqual(Array.from({ length: declared }, (_, index) => index));
        }
      for (let job = 1; job <= jobs; job += 1)
        for (let round = 1; round <= rounds; round += 1)
          expect(blocks.filter((block) => block.job === job && block.round === round)).toHaveLength(
            10
          );
      expect(planJob(1, { jobs, rounds, pairs })[0]).not.toEqual(
        planJob(2, { jobs, rounds, pairs })[0]
      );
    });

  test("refuses a pair count that does not split into the Jobs and rounds", () => {
    expect(() => planJob(1, { jobs: 4, rounds: 3, pairs: UNIFORM.pairs })).toThrow();
    expect(() => planJob(1, { jobs: 27, rounds: 5, pairs: config.pairs })).toThrow();
    expect(() => planJob(2, { jobs: 1, rounds: 1, pairs: UNIFORM.pairs })).toThrow();
  });
});

describe("the seeded positive control's pairs", () => {
  test("are one in each run of 1 / rate indices, the same for the build and the judge", () => {
    for (const oneIn of [2, 10]) {
      const delayed = Array.from({ length: 450 }, (_, index) => index).filter((index) =>
        seededDelay(3826, index, oneIn)
      );
      expect(delayed).toHaveLength(450 / oneIn);
      for (let start = 0; start < 450; start += oneIn)
        expect(delayed.filter((index) => index >= start && index < start + oneIn)).toHaveLength(1);
    }
    const picks = (seed: number) =>
      Array.from({ length: 40 }, (_, index) => index).filter((index) =>
        seededDelay(seed, index, 10)
      );
    expect(picks(3826)).toEqual(picks(3826));
    expect(picks(3826)).not.toEqual(picks(3827));
    // The judge's list is the build's: the hook delays exactly the pairs `seededDelay` picks.
    expect(picks(3826)).toEqual([5, 15, 27, 38]);
    expect(chosenPairs(config.positiveControl, 40)).toEqual(picks(3826));
    expect(chosenPairs(config.positiveControl, 450)).toEqual(
      Array.from({ length: 450 }, (_, index) => index).filter((index) =>
        seededDelay(3826, index, 10)
      )
    );
  });
});

type First = "selected" | "control";
/** The pairs of a kind in which the selected page paints one frame later (the first `later` of
 *  each half, or with `chosen`, exactly the positive control's chosen pairs) or earlier (the
 *  `earlier` after them). */
type Outcomes = (
  arm: Arm,
  pairing: Pairing,
  kind: string,
  first: First
) => { later?: number; earlier?: number; chosen?: true };

/** A healthy launch: every pairing paints its selected page later in 2 pairs of each half, the
 *  full-frame delay control later in every withdrawal pair, and the positive control exactly one
 *  frame later in its chosen refresh pairs. */
const healthy: Outcomes = (arm, _pairing, kind) =>
  arm === "delay-control" && kind === WITHDRAWAL
    ? { later: 135 }
    : arm === "positive-control" && kind === REFRESH
      ? { chosen: true }
      : { later: 2 };

const SELECTED = "selected-conversation/";

/** The started marker each Job stores for each block it ran. */
function startedOf(blocks: readonly BlockPairs[]): StartedBlock[] {
  return blocks.map(({ block: { exit: _exit, ...block } }) => block);
}

/** A launch of one Job and one round whose pairs are as their run records them: retention pairs
 *  with their index and the hook's own count (none in the candidate's arm, one draw in each delay
 *  control withdrawal and each chosen refresh), reply pairs with neither. */
function launchOf(
  outcomes: Outcomes,
  options: {
    /** Each pairing's pair count where it is not the fixed one. */
    pairs?: Partial<Record<PairingKey, number>>;
    split?: [number, number];
    config?: ParityLaunchConfig;
    laterAt?: (arm: Arm, kind: string, index: number) => boolean;
    /** The hook's count of the refresh draws it held in the positive control's pair `index`;
     *  one in each pair the seed chose and none elsewhere unless given. */
    hookDelaysAt?: (index: number) => number | null;
  } = {}
): { launch: LaunchRecord; blocks: BlockPairs[] } {
  const fixed = options.config ?? UNIFORM;
  const text = fixed === config ? configText : `${JSON.stringify(fixed)}\n`;
  const pairs = { ...fixed.pairs, ...options.pairs };
  const chosen = new Set(chosenPairs(fixed.positiveControl, pairs["positive-control"]));
  const hookDelaysAt = options.hookDelaysAt ?? ((index: number) => (chosen.has(index) ? 1 : 0));
  const launch: LaunchRecord = {
    schema: 1,
    id: "thread-parity-test",
    ref: "a".repeat(40),
    jobs: 1,
    rounds: 1,
    pairs,
    configText: text,
  };
  const blocks: BlockPairs[] = [];
  for (const arm of ARMS)
    for (const pairing of ARM_PLAN[arm].pairings) {
      const half = pairs[pairingKey(arm, pairing)] / 2;
      for (const [first, runs, offset] of [
        ["selected", options.split?.[0] ?? half, 0],
        ["control", options.split?.[1] ?? half, options.split?.[0] ?? half],
      ] as const) {
        const block: BlockRecord = {
          job: 1,
          arm,
          pairing,
          first,
          round: 1,
          runs,
          rows: ARM_PLAN[arm].rows,
          offset,
          configSha256: createHash("sha256").update(text).digest("hex"),
          exit: 0,
        };
        blocks.push({
          block,
          pairs: rowKinds(fixed, block.rows).flatMap((kind) => {
            const {
              later = 0,
              earlier = 0,
              chosen: onChosen = false,
            } = outcomes(arm, pairing, kind, first);
            return Array.from({ length: runs }, (_, run): PairSummary => {
              const index = offset + run;
              const late =
                options.laterAt !== undefined
                  ? options.laterAt(arm, kind, index)
                  : onChosen
                    ? chosen.has(index)
                    : run < later;
              return {
                kind,
                run: `run ${run + 1}`,
                index: kind.startsWith(SELECTED) ? index : null,
                recorded: true,
                hookDelays: !kind.startsWith(SELECTED)
                  ? null
                  : arm === "positive-control" && kind === fixed.positiveControl.kind
                    ? hookDelaysAt(index)
                    : arm === "delay-control" && kind === fixed.delayControl.kind
                      ? 1
                      : 0,
                partnerHookDelays: kind.startsWith(SELECTED) ? 0 : null,
                frames: {
                  selected: late
                    ? 3
                    : options.laterAt === undefined && run < later + earlier
                      ? 1
                      : 2,
                  control: 2,
                },
                content: [],
                unsettled: false,
                witness: [],
                oracle: [],
                crashedAfterRead: null,
                checks: [],
              };
            });
          }),
        });
      }
    }
  return { launch, blocks };
}

const judged = (report: JudgeReport, arm: Arm, kind: string) => {
  const entry = report.arms
    .find((item) => item.arm === arm)
    ?.kinds.find((item) => item.kind === kind);
  if (entry === undefined) throw new Error(`no ${arm} ${kind} judgement`);
  return entry;
};

/** The pairs of `kind` in `arm`'s `pairing`, from the end of the selected-first block, then of
 *  the control-first block. */
const lastPairs = (blocks: BlockPairs[], arm: Arm, pairing: Pairing, kind: string) =>
  blocks
    .filter(({ block }) => block.arm === arm && block.pairing === pairing)
    .flatMap(({ pairs }) => pairs.filter((pair) => pair.kind === kind).reverse());

/** Marks the last `count` pairs of each of `kinds` in `arm`'s `pairing` as runs that recorded
 *  no pair. */
const markNoRecord = (
  blocks: BlockPairs[],
  arm: Arm,
  pairing: Pairing,
  kinds: readonly string[],
  count: number
) => {
  for (const kind of kinds)
    for (const pair of lastPairs(blocks, arm, pairing, kind).slice(0, count)) {
      pair.recorded = false;
      pair.frames = null;
      pair.hookDelays = null;
    }
};

/** Marks the last `count` pairs of `kind` in `arm`'s `pairing` as drawing different content. */
const markContent = (
  blocks: BlockPairs[],
  arm: Arm,
  pairing: Pairing,
  kind: string,
  count: number
) => {
  for (const pair of lastPairs(blocks, arm, pairing, kind).slice(0, count))
    pair.content = [`${kind}.after: other turns`];
};

/** Marks the last `count` pairs of `kind` in `arm`'s `pairing` as drawing different content in
 *  the frame both pages had painted in, and the same content once settled. */
const markWitness = (
  blocks: BlockPairs[],
  arm: Arm,
  pairing: Pairing,
  kind: string,
  count: number
) => {
  for (const pair of lastPairs(blocks, arm, pairing, kind).slice(0, count))
    pair.witness = [`${kind}.witness: other turns`];
};

describe("the scoring table", () => {
  /** Each state's expected cell in each column, in `COLUMNS` order, as the approved rules give
   *  it: `later`, `not later`, `excluded`, `fail` or `no pass@<step>`, with `+cap` for a pair
   *  that counts toward the caps and `~<lag>` for a chosen seeded pair's lag. */
  const EXPECTED: Record<PairState, readonly string[]> = {
    "no record": [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "hook count wrong": [
      "no pass@harness",
      "no pass@harness",
      "no pass@harness",
      "no pass@instrument",
      "no pass@instrument",
      "no pass@instrument",
    ],
    "content differs": [
      "fail",
      "no pass@harness",
      "fail",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "unpainted, content differs": [
      "fail",
      "no pass@harness",
      "fail",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    unsettled: [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "oracle unread": [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "crash after read": [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "paint not captured": [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "check failed": [
      "later+cap",
      "excluded+cap",
      "excluded+cap",
      "excluded+cap",
      "no pass@instrument",
      "excluded+cap",
    ],
    "later by one frame": ["later", "later", "later", "later", "later~exact", "later"],
    "later by two or more frames": [
      "later",
      "later",
      "later",
      "later",
      "later~two or more",
      "later",
    ],
    "not later": ["not later", "not later", "not later", "not later", "not later", "not later"],
  };
  const parse = (code: string) => {
    const [, outcome, step, cap, lag] =
      /^(later|not later|excluded|fail|no pass)(?:@(\w+))?(\+cap)?(?:~(.+))?$/.exec(code) ?? [];
    return { outcome, step, cap: cap !== undefined, lag };
  };

  const chosen = chosenPairs(UNIFORM.positiveControl, 270);
  const unchosen = Array.from({ length: 135 }, (_, index) => index).find(
    (index) => !chosen.includes(index)
  );
  /** One pair of each column in the healthy launch, and the state it is in there. */
  const PLACES: Record<
    Column,
    { arm: Arm; pairing: Pairing; kind: string; index: number; was: PairState }
  > = {
    "candidate/base": {
      arm: "candidate",
      pairing: "ab",
      kind: REFRESH,
      index: 100,
      was: "not later",
    },
    "base/base": { arm: "candidate", pairing: "bb", kind: REFRESH, index: 100, was: "not later" },
    "candidate/candidate": {
      arm: "candidate",
      pairing: "aa",
      kind: REFRESH,
      index: 100,
      was: "not later",
    },
    "delay control": {
      arm: "delay-control",
      pairing: "ab",
      kind: WITHDRAWAL,
      index: 100,
      was: "later by one frame",
    },
    "seeded chosen": {
      arm: "positive-control",
      pairing: "ab",
      kind: REFRESH,
      index: chosen[3],
      was: "later by one frame",
    },
    "seeded unchosen": {
      arm: "positive-control",
      pairing: "ab",
      kind: REFRESH,
      index: unchosen ?? -1,
      was: "not later",
    },
  };
  /** Puts a healthy pair of `column` into `state`. */
  const PUT_IN: Record<PairState, (pair: PairSummary, column: Column) => void> = {
    "no record": (pair) => {
      pair.recorded = false;
      pair.frames = null;
      pair.hookDelays = null;
    },
    "hook count wrong": (pair, column) => {
      pair.hookDelays = column === "delay control" || column === "seeded chosen" ? 0 : 1;
    },
    "content differs": (pair) => {
      pair.content = ["after: other turns"];
    },
    "unpainted, content differs": (pair) => {
      pair.content = ["after: other turns"];
      pair.frames = null;
    },
    unsettled: (pair) => {
      pair.unsettled = true;
      pair.checks = ["at: the pages' reads did not settle within 15000 ms of the release"];
    },
    "oracle unread": (pair) => {
      pair.oracle = ["authoritative.admitted: true -> false"];
    },
    "crash after read": (pair) => {
      pair.crashedAfterRead = "Error: the written ask has no conversation";
    },
    "paint not captured": (pair) => {
      pair.frames = null;
      pair.checks = ["selected: missing visible paint frame"];
    },
    "check failed": (pair) => {
      pair.checks = ['delivery.events: [] -> ["message.created"]'];
    },
    "later by one frame": (pair) => {
      pair.frames = { selected: 3, control: 2 };
    },
    "later by two or more frames": (pair) => {
      pair.frames = { selected: 4, control: 2 };
    },
    "not later": (pair) => {
      pair.frames = { selected: 2, control: 2 };
    },
  };
  const countsOf = (report: JudgeReport, place: (typeof PLACES)[Column]): PairingCounts => {
    const counted = judged(report, place.arm, place.kind).pairings[place.pairing];
    if (counted === undefined) throw new Error(`no ${place.arm} ${place.pairing} counts`);
    return counted;
  };
  const contribution = (code: string) => {
    const { outcome, cap } = parse(code);
    return {
      later: outcome === "later" ? 1 : 0,
      notLater: outcome === "not later" ? 1 : 0,
      excluded: outcome === "excluded" ? 1 : 0,
      failing: outcome === "fail" ? 1 : 0,
      noPass: outcome === "no pass" ? 1 : 0,
      capped: cap ? 1 : 0,
    };
  };
  const base = launchOf(healthy);
  const baseline = judgeLaunch(base.launch, base.blocks, BUILDS, startedOf(base.blocks));

  test("covers every state, and the healthy launch it is read against passes with each column's pair in its column", () => {
    expect(Object.keys(EXPECTED)).toEqual([...PAIR_STATES]);
    expect(Object.keys(PUT_IN)).toEqual([...PAIR_STATES]);
    expect(baseline.verdict).toBe("pass");
    for (const column of COLUMNS) {
      const place = PLACES[column];
      expect(
        columnOf(UNIFORM, new Set(chosen), place.arm, place.pairing, place.kind, place.index)
      ).toBe(column);
    }
    expect(baseline.states["seeded chosen"]).toEqual({ "later by one frame": chosen.length });
  });

  /** The state a row moves its pair from: its state in the healthy launch, or, where that is the
   *  state under test, a state with another cell, so every row moves its pair between two cells
   *  and turns red on its own cell. */
  const startOf = (state: PairState, place: (typeof PLACES)[Column]): PairState =>
    state === place.was ? "check failed" : place.was;
  const placed = (column: Column, state: PairState | null) => {
    const place = PLACES[column];
    const { launch, blocks } = launchOf(healthy);
    const pair = blocks
      .filter(({ block }) => block.arm === place.arm && block.pairing === place.pairing)
      .flatMap(({ pairs }) => pairs)
      .find((entry) => entry.kind === place.kind && entry.index === place.index);
    if (pair === undefined) throw new Error(`no ${column} pair ${place.index}`);
    if (state !== null) PUT_IN[state](pair, column);
    return { pair, report: judgeLaunch(launch, blocks, BUILDS, startedOf(blocks)) };
  };

  for (const state of PAIR_STATES)
    for (const [at, column] of COLUMNS.entries())
      test(`scores a pair that is ${state} in ${column} as ${EXPECTED[state][at]}`, () => {
        const place = PLACES[column];
        const from = startOf(state, place);
        const code = EXPECTED[state][at];
        const expected = parse(code);
        const start = from === place.was ? baseline : placed(column, from).report;
        const { pair, report } = placed(column, state === place.was ? null : state);
        expect(pairState(pair, expectedHook(UNIFORM, column, place.kind))).toBe(state);
        expect((report.states[column][state] ?? 0) - (start.states[column][state] ?? 0)).toBe(1);
        const was = contribution(EXPECTED[from][at]);
        const now = contribution(code);
        const before = countsOf(start, place);
        const after = countsOf(report, place);
        for (const field of [
          "later",
          "notLater",
          "excluded",
          "failing",
          "noPass",
          "capped",
        ] as const)
          expect(after[field] - before[field], field).toBe(now[field] - was[field]);
        const decided = report.findings.filter(({ reason }) =>
          reason.startsWith(`${COLUMN_NAMES[column]} ${place.kind}: 1 pair ${STATE_PHRASES[state]}`)
        );
        if (expected.outcome === "fail" || expected.outcome === "no pass")
          expect(decided.map(({ step }): string => step)).toEqual([
            expected.outcome === "fail" ? "content" : (expected.step ?? ""),
          ]);
        else expect(decided).toEqual([]);
        expect(report.verdict).toBe(
          expected.outcome === "fail" ? "fail" : expected.outcome === "no pass" ? "no pass" : "pass"
        );
        const lagWas = column === "seeded chosen" ? parse(EXPECTED[from][at]).lag : undefined;
        expect(report.seeded.exactLag - start.seeded.exactLag).toBe(
          (expected.lag === "exact" ? 1 : 0) - (lagWas === "exact" ? 1 : 0)
        );
        expect(report.seeded.laterByTwoOrMore - start.seeded.laterByTwoOrMore).toBe(
          (expected.lag === "two or more" ? 1 : 0) - (lagWas === "two or more" ? 1 : 0)
        );
      });

  test("reads a pair's state in order: no record, the hook's count, content, the settle, the oracle, a crash after the read, the paint, the checks, then the frames", () => {
    const pair: PairSummary = {
      kind: REFRESH,
      run: "run 1",
      index: 0,
      recorded: false,
      frames: null,
      hookDelays: 1,
      partnerHookDelays: 1,
      content: ["after: other turns"],
      unsettled: true,
      witness: ["witness: other turns"],
      oracle: ["authoritative.admitted: true -> false"],
      crashedAfterRead: "Error: a later step failed",
      checks: ['delivery.events: [] -> ["message.created"]'],
    };
    const steps: [PairState, Partial<PairSummary>][] = [
      ["no record", { recorded: true }],
      ["hook count wrong", { hookDelays: 0 }],
      ["hook count wrong", { partnerHookDelays: 0 }],
      ["unpainted, content differs", { frames: { selected: 4, control: 2 } }],
      ["content differs", { content: [], frames: null }],
      ["unsettled", { unsettled: false }],
      ["oracle unread", { oracle: [] }],
      ["crash after read", { crashedAfterRead: null }],
      ["paint not captured", { frames: { selected: 4, control: 2 } }],
      ["check failed", { checks: [] }],
      ["later by two or more frames", { frames: { selected: 3, control: 2 } }],
      ["later by one frame", { frames: { selected: 1, control: 2 } }],
      ["not later", {}],
    ];
    for (const [state, next] of steps) {
      expect(pairState(pair, "none"), state).toBe(state);
      Object.assign(pair, next);
    }
  });

  test("reads the hook's count on both pages, each update's own: a draw on the selected page in the delay control's kind and each chosen pair, none anywhere else", () => {
    for (const column of ["candidate/base", "base/base", "candidate/candidate"] as const)
      expect(expectedHook(UNIFORM, column, REFRESH)).toBe("none");
    expect(expectedHook(UNIFORM, "delay control", WITHDRAWAL)).toBe("some");
    expect(expectedHook(UNIFORM, "delay control", REFRESH)).toBe("none");
    expect(expectedHook(UNIFORM, "seeded chosen", REFRESH)).toBe("some");
    expect(expectedHook(UNIFORM, "seeded unchosen", REFRESH)).toBe("none");
    expect(expectedHook(UNIFORM, "seeded unchosen", WITHDRAWAL)).toBe("none");
    const { launch, blocks } = launchOf(healthy);
    const [delayRefresh] = lastPairs(blocks, "delay-control", "ab", REFRESH);
    delayRefresh.hookDelays = 1;
    const [partner] = lastPairs(blocks, "candidate", "aa", REFRESH);
    partner.partnerHookDelays = 1;
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.states["delay control"]["hook count wrong"]).toBe(1);
    expect(report.states["candidate/candidate"]["hook count wrong"]).toBe(1);
    expect(report.verdict).toBe("no pass");
  });

  test("puts each pairing's pairs in its column, a positive-control pair in the chosen column only for the seeded kind and a chosen index", () => {
    const chosenSet = new Set(chosen);
    expect(columnOf(UNIFORM, chosenSet, "candidate", "ab", REFRESH, 1)).toBe("candidate/base");
    expect(columnOf(UNIFORM, chosenSet, "candidate", "bb", REFRESH, 1)).toBe("base/base");
    expect(columnOf(UNIFORM, chosenSet, "candidate", "aa", REFRESH, 1)).toBe("candidate/candidate");
    expect(columnOf(UNIFORM, chosenSet, "delay-control", "ab", REFRESH, 1)).toBe("delay control");
    expect(columnOf(UNIFORM, chosenSet, "positive-control", "ab", REFRESH, chosen[0])).toBe(
      "seeded chosen"
    );
    expect(columnOf(UNIFORM, chosenSet, "positive-control", "ab", WITHDRAWAL, chosen[0])).toBe(
      "seeded unchosen"
    );
    expect(columnOf(UNIFORM, chosenSet, "positive-control", "ab", REFRESH, unchosen ?? -1)).toBe(
      "seeded unchosen"
    );
  });
});

describe("the two-build judge", () => {
  test("passes a candidate no later than base/base when both controls fail their kinds", () => {
    const { launch, blocks } = launchOf(healthy);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.reasons).toEqual([]);
    expect(report.verdict).toBe("pass");
    expect(report.seeded.chosen).toHaveLength(27);
    expect(report.seeded.chosen.every(({ hookDelays }) => hookDelays === 1)).toBe(true);
    expect(report.builds).toEqual(BUILDS);
    expect(judged(report, "delay-control", WITHDRAWAL).later).toBe(true);
    expect(judged(report, "positive-control", REFRESH).later).toBe(true);
    expect(judged(report, "candidate", REFRESH).pairings).toMatchObject({
      ab: { later: 4, notLater: 266, earlier: 0, excluded: 0, capped: 0 },
      bb: { later: 4, notLater: 266, earlier: 0, excluded: 0, capped: 0 },
      aa: { later: 4, notLater: 266, earlier: 0, excluded: 0, capped: 0 },
    });
    const markdown = judgeMarkdown(report);
    expect(markdown).toContain("Verdict: **pass**.");
    expect(markdown).toContain("## Pair states");
    expect(markdown).toContain(
      `| later by one frame | ${4 * config.kinds.length} | ${4 * config.kinds.length} | ${4 * config.kinds.length} | 282 | 27 | 12 |`
    );
    expect(markdown).toContain("## The positive control's chosen pairs");
    expect(markdown).toContain(`| 1 | ${"c".repeat(64)} |`);
  });

  test("fails a candidate whose later count beats base/base beyond Holm's correction", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "ab" && kind === "issue-comment/add"
        ? { later: 15 }
        : healthy(arm, pairing, kind, first)
    );
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("fail");
    const entry = judged(report, "candidate", "issue-comment/add");
    expect(entry.p).toBeCloseTo(1.6119303852577013e-6, 15);
    expect(entry.threshold).toBeCloseTo(0.05 / config.kinds.length, 15);
    expect(entry.later).toBe(true);
    expect(report.findings.map(({ step }) => step)).toEqual(["frames"]);
  });

  test("passes a kind that beats base/base only before the correction across the fixed list", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "ab" && kind === "issue-comment/edit"
        ? { later: 6 }
        : healthy(arm, pairing, kind, first)
    );
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const entry = judged(report, "candidate", "issue-comment/edit");
    expect(entry.p).toBeCloseTo(0.036248862494817506, 12);
    expect(entry.p ?? 1).toBeLessThan(config.familyLevel);
    expect(entry.later).toBe(false);
    expect(report.verdict).toBe("pass");
  });

  test("scores a pair whose pages differ only in the frame both painted in as measured", () => {
    const { launch, blocks } = launchOf(healthy);
    markWitness(blocks, "candidate", "ab", "issue-comment/add", 1);
    const [pair] = lastPairs(blocks, "candidate", "ab", "issue-comment/add");
    expect(pairState(pair, "none")).toBe("not later");
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(judged(report, "candidate", "issue-comment/add").pairings.ab).toMatchObject({
      later: 4,
      notLater: 266,
      witnessRead: 270,
      witnessDiffers: 1,
    });
    expect(report.verdict).toBe("pass");
  });

  test("fails a kind whose candidate/base pages differ in the frame both painted in more often than base/base's, by Holm's correction at the witness family's own level 0.01, apart from the frame counts'", () => {
    const { launch, blocks } = launchOf(healthy);
    markWitness(blocks, "candidate", "ab", "issue-comment/add", 12);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const entry = judged(report, "candidate", "issue-comment/add");
    expect(entry.witness.p).toBeCloseTo(0.00021547673040392003, 15);
    expect(entry.witness.threshold).toBeCloseTo(0.01 / config.kinds.length, 15);
    expect(entry.witness.p ?? 1).toBeGreaterThan(0.01 / (2 * config.kinds.length));
    expect(entry.witness.differs).toBe(true);
    expect(entry.later).toBe(false);
    expect(report.findings).toEqual([
      {
        step: "witness",
        reason:
          "issue-comment/add: the candidate's and the base's pages drew different content in the frame both had painted in more often than two base pages beyond chance (p 0.000215 at Holm threshold 0.000263)",
      },
    ]);
    expect(report.verdict).toBe("fail");
    expect(judgeMarkdown(report)).toContain(
      "| issue-comment/add | 12 of 270 | 0 of 270 | 0 of 270 | 0.000215 | 0.000263 | differs |"
    );
  });

  test("scores a retention row's reply to the selected conversation in a kind of its own, where a launch without it in its fixed list counted it in no test", () => {
    const { launch, blocks } = launchOf(healthy);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(rowKinds(UNIFORM, "selected-conversation")).toEqual([
      REFRESH,
      WITHDRAWAL,
      "selected-conversation/registry-rename",
      REPLY,
    ]);
    expect(report.outsideKinds).toEqual([]);
    expect(judged(report, "candidate", REPLY).pairings.ab).toMatchObject({
      later: 4,
      notLater: 266,
    });
    expect(report.verdict).toBe("pass");
    const unlisted = { ...UNIFORM, kinds: UNIFORM.kinds.filter((kind) => kind !== REPLY) };
    const earlier = launchOf(healthy, { config: unlisted });
    const [first] = earlier.blocks;
    first.pairs.push({ ...first.pairs[0], kind: REPLY, run: "reply" });
    const unscored = judgeLaunch(earlier.launch, earlier.blocks, BUILDS, startedOf(earlier.blocks));
    expect(unscored.outsideKinds).toEqual([REPLY]);
  });

  test("passes a witness count that the frame tests' level 0.05 would fail but the witness family's 0.01 does not", () => {
    const { launch, blocks } = launchOf(healthy);
    markWitness(blocks, "candidate", "ab", "issue-comment/add", 10);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const entry = judged(report, "candidate", "issue-comment/add");
    expect(entry.witness.p).toBeCloseTo(0.0008971370790516979, 15);
    expect(entry.witness.p ?? 1).toBeLessThan(0.05 / config.kinds.length);
    expect(entry.witness.threshold).toBeCloseTo(0.01 / config.kinds.length, 15);
    expect(entry.witness.differs).toBe(false);
    expect(report.verdict).toBe("pass");
  });

  test("passes a kind whose candidate/base and base/base pages differ in the frame both painted in equally often, or more often only before the correction", () => {
    const equal = launchOf(healthy);
    markWitness(equal.blocks, "candidate", "ab", "issue-comment/add", 20);
    markWitness(equal.blocks, "candidate", "bb", "issue-comment/add", 20);
    const even = judgeLaunch(equal.launch, equal.blocks, BUILDS, startedOf(equal.blocks));
    expect(judged(even, "candidate", "issue-comment/add").witness.p).toBeCloseTo(
      0.5651421075110294,
      12
    );
    expect(even.verdict).toBe("pass");
    const few = launchOf(healthy);
    markWitness(few.blocks, "candidate", "ab", "issue-comment/add", 9);
    const uncorrected = judgeLaunch(few.launch, few.blocks, BUILDS, startedOf(few.blocks));
    const entry = judged(uncorrected, "candidate", "issue-comment/add");
    expect(entry.witness.p).toBeCloseTo(0.0018252099194494204, 12);
    expect(entry.witness.p ?? 1).toBeLessThan(config.witnessFamilyLevel);
    expect(entry.witness.differs).toBe(false);
    expect(uncorrected.verdict).toBe("pass");
  });

  test("lets candidate/candidate differences in the frame both painted in decide nothing", () => {
    const { launch, blocks } = launchOf(healthy);
    markWitness(blocks, "candidate", "aa", "issue-comment/add", 40);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(judged(report, "candidate", "issue-comment/add").pairings.aa?.witnessDiffers).toBe(40);
    expect(report.verdict).toBe("pass");
  });

  test("lets candidate/candidate frames decide nothing, however often it paints later", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "aa" && kind === REFRESH
        ? { later: 40 }
        : healthy(arm, pairing, kind, first)
    );
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(judged(report, "candidate", REFRESH).pairings.aa?.later).toBe(80);
    expect(report.verdict).toBe("pass");
  });

  test("reports no pass when the positive control does not fail refresh, even beside a failing candidate", () => {
    const outcomes: Outcomes = (arm, pairing, kind, first) =>
      arm === "positive-control" && kind === REFRESH
        ? { later: 6 }
        : arm === "candidate" && pairing === "ab" && kind === "issue-comment/add"
          ? { later: 15 }
          : healthy(arm, pairing, kind, first);
    const { launch, blocks } = launchOf(outcomes);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    // 12 later of 270 against 4 is p 0.036: below the family level, not below Holm's threshold.
    expect(judged(report, "positive-control", REFRESH).p).toBeCloseTo(0.036248862494817506, 12);
    expect(judged(report, "positive-control", REFRESH).later).toBe(false);
    expect(report.verdict).toBe("no pass");
    expect(report.reasons[0]).toStartWith(
      `the positive control (seed 3826, one pair in 10) did not fail ${REFRESH}`
    );
  });

  test("reports no pass when the full-frame delay control does not fail its kind", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "delay-control" && kind === WITHDRAWAL
        ? { later: 2 }
        : healthy(arm, pairing, kind, first)
    );
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([`the full-frame delay control did not fail ${WITHDRAWAL}`]);
  });

  test("counts each candidate/base pair with no record as later and keeps it in the report", () => {
    const { launch, blocks } = launchOf(healthy);
    markNoRecord(blocks, "candidate", "ab", ["issue-comment/add"], 13);
    markNoRecord(blocks, "candidate", "aa", [REFRESH], 13);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const entry = judged(report, "candidate", "issue-comment/add");
    expect(entry.pairings.ab).toMatchObject({ later: 17, notLater: 253, capped: 13 });
    // 4 + 13 of 270 later against 4: a candidate that never paints cannot drop out.
    expect(entry.p).toBeCloseTo(0.003080252119910532, 12);
    expect(judged(report, "candidate", REFRESH).pairings.aa).toMatchObject({
      excluded: 13,
      capped: 13,
    });
    expect(report.unmeasured).toHaveLength(26);
    expect(report.unmeasured[0]).toMatchObject({ state: "no record", outcome: "later" });
    expect(report.verdict).toBe("pass");
  });

  test("leaves a base/base pair with no record out of the reference count, so it cannot raise the bar", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "ab" && kind === "issue-comment/add"
        ? { later: 10 }
        : healthy(arm, pairing, kind, first)
    );
    markNoRecord(blocks, "candidate", "bb", ["issue-comment/add"], 13);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const entry = judged(report, "candidate", "issue-comment/add");
    // 20 later of 270 against 4 of the 257 measured: counted as later, the 13 would make it 17
    // of 270 and p 0.367.
    expect(entry.p).toBeCloseTo(0.0009158771851259653, 12);
    expect(entry.later).toBe(true);
    expect(report.verdict).toBe("fail");
  });

  test("leaves a control's pairs with no record out of its count, so it fails only on frames it drew later", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "delay-control" && kind === WITHDRAWAL
        ? { later: 3 }
        : healthy(arm, pairing, kind, first)
    );
    markNoRecord(blocks, "delay-control", "ab", [WITHDRAWAL], 13);
    markNoRecord(blocks, "positive-control", "ab", [WITHDRAWAL], 13);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    // 6 later of the 257 measured against 4: counted as later, the 13 would make it 19 of 270
    // and p 0.00106, under Holm's threshold.
    expect(judged(report, "delay-control", WITHDRAWAL).p).toBeCloseTo(0.3455919455111483, 12);
    expect(judged(report, "positive-control", WITHDRAWAL).p).toBeCloseTo(
      fisherOneSided(4, 257, 4, 270),
      15
    );
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([`the full-frame delay control did not fail ${WITHDRAWAL}`]);
  });

  test("reports no pass for content that differs in base/base, before a candidate that fails", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "ab" && kind === "issue-comment/add"
        ? { later: 15 }
        : healthy(arm, pairing, kind, first)
    );
    markContent(blocks, "candidate", "bb", "issue-comment/edit", 1);
    markContent(blocks, "candidate", "ab", "issue-comment/edit", 1);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(judged(report, "candidate", "issue-comment/add").later).toBe(true);
    expect(judged(report, "candidate", "issue-comment/edit").pairings.bb?.noPass).toBe(1);
    expect(report.verdict).toBe("no pass");
    expect(report.findings[0]).toEqual({
      step: "harness",
      reason:
        "base/base issue-comment/edit: 1 pair whose painted pages drew different content, so the run does not count",
    });
    expect(report.noPassCauses).toEqual([report.reasons[0]]);
    expect(report.failCauses).toEqual([
      "candidate/base issue-comment/edit: 1 pair whose painted pages drew different content, which fails the candidate's kind",
      expect.stringContaining(
        "issue-comment/add: the candidate paints later than the base beyond chance"
      ),
    ]);
  });

  test("names a candidate's content failure in the report when a missing build record makes the run no pass", () => {
    const { launch, blocks } = launchOf(healthy);
    markContent(blocks, "candidate", "ab", "issue-comment/edit", 1);
    const report = judgeLaunch(launch, blocks, [], startedOf(blocks));
    const content =
      "candidate/base issue-comment/edit: 1 pair whose painted pages drew different content, which fails the candidate's kind";
    expect(report.verdict).toBe("no pass");
    expect(report.noPassCauses).toEqual(["Job 1 recorded no builds"]);
    expect(report.failCauses).toEqual([content]);
    expect(judgeMarkdown(report)).toContain(`Fail causes found:\n- ${content}\n`);
  });

  test("names a control's no-pass cause in the report when a candidate's content failure decides the verdict", () => {
    const { launch, blocks } = launchOf((arm, pairing, kind, first) =>
      arm === "delay-control" && kind === WITHDRAWAL ? {} : healthy(arm, pairing, kind, first)
    );
    markContent(blocks, "candidate", "ab", "issue-comment/edit", 1);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const control = `the full-frame delay control did not fail ${WITHDRAWAL}`;
    expect(report.verdict).toBe("fail");
    expect(report.noPassCauses).toEqual([control]);
    expect(report.failCauses).toEqual([
      "candidate/base issue-comment/edit: 1 pair whose painted pages drew different content, which fails the candidate's kind",
    ]);
    expect(judgeMarkdown(report)).toContain(`No-pass causes found:\n- ${control}\n`);
  });

  for (const kind of ["issue-comment/edit", REFRESH])
    for (const pairing of ["ab", "aa"] as const)
      test(`fails the candidate on ${kind} where its ${pairing === "ab" ? "candidate/base" : "candidate/candidate"} pages drew different content, painted or not`, () => {
        for (const painted of [true, false]) {
          const { launch, blocks } = launchOf(healthy);
          const [pair] = lastPairs(blocks, "candidate", pairing, kind);
          pair.content = [`${kind}.after: other turns`];
          if (!painted) pair.frames = null;
          const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
          expect(judged(report, "candidate", kind).later).toBe(false);
          expect(report.verdict).toBe("fail");
          expect(report.reasons).toEqual([
            `${pairing === "ab" ? "candidate/base" : "candidate/candidate"} ${kind}: 1 pair ${painted ? STATE_PHRASES["content differs"] : STATE_PHRASES["unpainted, content differs"]}${pair.index === null ? "" : ` (index ${pair.index})`}, which fails the candidate's kind`,
          ]);
        }
      });

  test("counts a control's pairs that drew different content toward its caps, beside its pairs with no record", () => {
    const launched = (differing: number) => {
      const { launch, blocks } = launchOf(healthy);
      markNoRecord(blocks, "delay-control", "ab", [WITHDRAWAL], 7);
      const controlFirst = blocks
        .filter(({ block }) => block.arm === "delay-control" && block.first === "control")
        .flatMap(({ pairs }) => pairs.filter((pair) => pair.kind === WITHDRAWAL));
      for (const pair of controlFirst.slice(0, differing))
        pair.content = [`${WITHDRAWAL}: other turns`];
      return judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    };
    const within = launched(6);
    expect(judged(within, "delay-control", WITHDRAWAL).pairings.ab).toMatchObject({
      excluded: 13,
      capped: 13,
    });
    expect(within.verdict).toBe("pass");
    const over = launched(7);
    expect(judged(over, "delay-control", WITHDRAWAL).later).toBe(true);
    expect(over.verdict).toBe("no pass");
    expect(over.reasons).toEqual([
      `delay/base ${WITHDRAWAL}: 14 of 270 pairs count toward the caps, more than 5%`,
    ]);
  });

  test("reports no pass when more than 5% of one kind's pairs in a pairing count toward the caps", () => {
    const within = launchOf(healthy);
    markNoRecord(within.blocks, "candidate", "bb", ["agent/add"], 13);
    expect(
      judgeLaunch(within.launch, within.blocks, BUILDS, startedOf(within.blocks)).verdict
    ).toBe("pass");
    const over = launchOf(healthy);
    markNoRecord(over.blocks, "candidate", "bb", ["agent/add"], 14);
    const report = judgeLaunch(over.launch, over.blocks, BUILDS, startedOf(over.blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([
      "base/base agent/add: 14 of 270 pairs count toward the caps, more than 5%",
    ]);
  });

  test("counts each pairing's unavailable pairs of a kind by state, and says on a no pass whether the excess toward the caps is in candidate/base alone or also in base/base", () => {
    const { launch, blocks } = launchOf(healthy);
    markNoRecord(blocks, "candidate", "ab", [REFRESH], 14);
    const [unsettled] = lastPairs(blocks, "candidate", "ab", REFRESH).slice(14);
    unsettled.unsettled = true;
    const alone = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(judged(alone, "candidate", REFRESH).pairings.ab?.unavailable).toEqual({
      "no record": 14,
      unsettled: 1,
    });
    expect(judged(alone, "candidate", REFRESH).pairings.bb?.unavailable).toEqual({});
    expect(alone.verdict).toBe("no pass");
    expect(alone.capsExceeded).toEqual(["candidate/base"]);
    const aloneText = judgeMarkdown(alone);
    expect(aloneText).toContain(
      "The excess toward the caps is in candidate/base alone, not in base/base."
    );
    expect(aloneText).toContain("## Unavailable pairs");
    expect(aloneText).toContain(`| ${REFRESH} | 15 (14 no record, 1 unsettled) | 0 | 0 |`);
    markNoRecord(blocks, "candidate", "bb", [REFRESH], 14);
    const both = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(both.capsExceeded).toEqual(["candidate/base", "base/base"]);
    expect(judgeMarkdown(both)).toContain(
      "The excess toward the caps is in candidate/base and also in base/base."
    );
    expect(capsExcessLine(["base/base", "delay/base"])).toBe(
      "The excess toward the caps is in base/base, not in candidate/base; other pairings past a cap: delay/base."
    );
    expect(
      judgeMarkdown(
        judgeLaunch(
          launchOf(healthy).launch,
          launchOf(healthy).blocks,
          BUILDS,
          startedOf(launchOf(healthy).blocks)
        )
      )
    ).not.toContain("The excess toward the caps");
  });

  test("reports no pass when more than 2% of a pairing's pairs over the run count toward the caps", () => {
    const within = launchOf(healthy);
    markNoRecord(within.blocks, "candidate", "ab", config.kinds, 5);
    expect(
      judgeLaunch(within.launch, within.blocks, BUILDS, startedOf(within.blocks)).verdict
    ).toBe("pass");
    const over = launchOf(healthy);
    markNoRecord(over.blocks, "candidate", "ab", config.kinds, 6);
    const report = judgeLaunch(over.launch, over.blocks, BUILDS, startedOf(over.blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([
      `candidate/base: ${6 * config.kinds.length} of ${270 * config.kinds.length} pairs count toward the caps, more than 2%`,
    ]);
  });

  test("caps candidate/candidate pairs as every pairing's, though they decide nothing", () => {
    const within = launchOf(healthy);
    markNoRecord(within.blocks, "candidate", "aa", ["agent/add"], 13);
    expect(
      judgeLaunch(within.launch, within.blocks, BUILDS, startedOf(within.blocks)).verdict
    ).toBe("pass");
    const over = launchOf(healthy);
    markNoRecord(over.blocks, "candidate", "aa", ["agent/add"], 14);
    const kind = judgeLaunch(over.launch, over.blocks, BUILDS, startedOf(over.blocks));
    expect(kind.verdict).toBe("no pass");
    expect(kind.reasons).toEqual([
      "candidate/candidate agent/add: 14 of 270 pairs count toward the caps, more than 5%",
    ]);
    const run = launchOf(healthy);
    markNoRecord(run.blocks, "candidate", "aa", config.kinds, 6);
    const pairing = judgeLaunch(run.launch, run.blocks, BUILDS, startedOf(run.blocks));
    expect(pairing.verdict).toBe("no pass");
    expect(pairing.reasons).toEqual([
      `candidate/candidate: ${6 * config.kinds.length} of ${270 * config.kinds.length} pairs count toward the caps, more than 2%`,
    ]);
  });

  test("scores each pair of a block that never ran as a pair with no record, a chosen seeded one as no pass", () => {
    const { launch, blocks } = launchOf(healthy);
    const kept = blocks.filter(
      ({ block }) => !(block.arm === "positive-control" && block.first === "control")
    );
    const report = judgeLaunch(launch, kept, BUILDS, startedOf(kept));
    const missedChosen = chosenPairs(UNIFORM.positiveControl, 270).filter((index) => index >= 135);
    expect(judged(report, "positive-control", REFRESH).pairings.ab).toMatchObject({
      excluded: 135 - missedChosen.length,
      noPass: missedChosen.length,
    });
    expect(report.verdict).toBe("no pass");
    expect(report.findings).toContainEqual({
      step: "instrument",
      reason: `the positive control's chosen pairs ${REFRESH}: ${missedChosen.length} pairs ${STATE_PHRASES["no record"]} (index ${missedChosen.join(", ")}), so the run does not count`,
    });
    expect(report.findings).toContainEqual({
      step: "instrument",
      reason:
        "Job 1's positive-control ab control-first round 1 block never started: its Job stopped before it",
    });
  });

  test("reports a launch of another pair count as no pass", () => {
    const { launch, blocks } = launchOf((arm) => (arm === "candidate" ? {} : { later: 2 }), {
      pairs: Object.fromEntries(PAIRING_KEYS.map((key) => [key, 4])),
    });
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toContain("the launch ran 4 candidate/base pairs, not the fixed 270");
  });

  test("reports no pass when any one pairing, even one that decides nothing, ran another count", () => {
    const { launch, blocks } = launchOf(healthy, { pairs: { "candidate/candidate": 90 } });
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([
      "the launch ran 90 candidate/candidate pairs, not the fixed 270",
    ]);
  });

  /** The approved launch: no pairing paints later but the full-frame delay control, in every
   *  withdrawal pair, and the seeded control in refresh pairs where `late`. */
  const seededLaunch = (
    late: (index: number) => boolean,
    hookDelaysAt?: (index: number) => number | null
  ) =>
    launchOf(() => ({}), {
      config,
      laterAt: (arm, kind, index) =>
        (arm === "delay-control" && kind === WITHDRAWAL) ||
        (arm === "positive-control" && kind === REFRESH && late(index)),
      hookDelaysAt,
    });
  const chosen = chosenPairs(config.positiveControl, 450);
  const isChosen = (index: number) => chosen.includes(index);

  test("passes when the seeded positive control's hook delays, and refresh paints later in, exactly its chosen pairs", () => {
    const { launch, blocks } = seededLaunch(isChosen);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(chosen).toHaveLength(45);
    expect(report.seeded.seed).toBe(3826);
    expect(report.seeded.oneIn).toBe(10);
    expect(report.seeded.chosen.map(({ index }) => index)).toEqual(chosen);
    expect(
      report.seeded.chosen.every(
        ({ hookDelays, frames, state }) =>
          hookDelays === 1 &&
          frames?.selected === 3 &&
          frames.control === 2 &&
          state === "later by one frame"
      )
    ).toBe(true);
    expect(report.seeded.delayedUnchosen).toEqual([]);
    // 45 later of 450 against none of base/base's 450.
    expect(judged(report, "positive-control", REFRESH).p).toBeCloseTo(
      fisherOneSided(45, 450, 0, 450),
      15
    );
    expect(judged(report, "positive-control", REFRESH).later).toBe(true);
    expect(report.reasons).toEqual([]);
    expect(report.verdict).toBe("pass");
  });

  test("reports no pass when the seeded positive control does not fail refresh", () => {
    const { launch, blocks } = seededLaunch((index) => index % 90 === 0);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(
      report.seeded.chosen.filter(
        ({ frames }) => frames !== null && frames.selected > frames.control
      ).length
    ).toBe([0, 90, 180, 270, 360].filter(isChosen).length);
    expect(judged(report, "positive-control", REFRESH).later).toBe(false);
    expect(report.verdict).toBe("no pass");
    expect(report.reasons).toEqual([
      `the positive control (seed 3826, one pair in 10) did not fail ${REFRESH}: the instrument is not strong enough at this pair count`,
      "the positive control's hook did not produce the claimed lag: 0 of 45 chosen pairs (0.000) painted exactly one frame later than the base, fewer than 0.75",
    ]);
  });

  /** The seeded launch as its Jobs store it: each block's `pairs.json` as `--pairs-of` writes it,
   *  read back as the judge reads it, with the first `count` candidate/base refresh pairs as a
   *  record whose candidate page painted no frame of the refresh and whose reads did not settle
   *  within the bound summarizes them: no frames, unsettled, no witness, the settle check failed. */
  const neverPaintedLaunch = (count: number) => {
    const { launch, blocks } = seededLaunch(isChosen);
    const stored = blocks.map(
      (entry) => JSON.parse(`${JSON.stringify(entry, null, 2)}\n`) as BlockPairs
    );
    const never = stored
      .filter(({ block }) => block.arm === "candidate" && block.pairing === "ab")
      .flatMap(({ pairs }) => pairs)
      .filter((pair) => pair.kind === REFRESH)
      .slice(0, count);
    for (const pair of never) {
      pair.frames = null;
      pair.unsettled = true;
      pair.witness = null;
      pair.checks = [`${pair.run}: the pages' reads did not settle within 15000 ms of the release`];
    }
    return { launch, blocks: stored, never };
  };

  test("fails refresh on a stored launch whose candidate/base refresh pairs never paint and never settle, each counted later for the candidate, within the caps", () => {
    const record = {
      selected: { paintedFrame: null, releaseFrame: 4 },
      control: { paintedFrame: 6, releaseFrame: 4 },
      settledMs: null,
    };
    expect(paintFramesFromRelease(record as unknown as PaintedPair)).toBeNull();
    expect(relativeUpdateSettled(record as unknown as RelativeConversationUpdate)).toBe(false);
    const { launch, blocks, never } = neverPaintedLaunch(12);
    expect(never).toHaveLength(12);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(never.map((pair) => pairState(pair, "none"))).toEqual(Array(12).fill("unsettled"));
    expect(judged(report, "candidate", REFRESH).pairings.ab).toMatchObject({
      later: 12,
      notLater: 438,
      excluded: 0,
      capped: 12,
      unavailable: { unsettled: 12 },
    });
    expect(
      report.unmeasured
        .filter((pair) => pair.kind === REFRESH && pair.column === "candidate/base")
        .map(({ state, outcome }) => `${state}: ${outcome}`)
    ).toEqual(Array(12).fill("unsettled: later"));
    // 12 later of 450 against none of base/base's 450, under the 22 pairs one kind's cap allows.
    expect(judged(report, "candidate", REFRESH).p).toBeCloseTo(fisherOneSided(12, 450, 0, 450), 15);
    expect(judged(report, "candidate", REFRESH).later).toBe(true);
    expect(report.capsExceeded).toEqual([]);
    expect(report.verdict).toBe("fail");
    expect(report.findings.map(({ step }) => step)).toEqual(["frames"]);
    expect(report.reasons[0]).toStartWith(
      `${REFRESH}: the candidate paints later than the base beyond chance`
    );
  });

  test("says in its report that the settle bound is the instrument's limit for both builds, that base/base shows its rate, that it compares rates, and that a pair missing it counts as later on the build that missed it", () => {
    const { launch, blocks } = neverPaintedLaunch(1);
    expect(judgeMarkdown(judgeLaunch(launch, blocks, BUILDS, startedOf(blocks)))).toContain(
      "The 15 s settle bound (`SETTLE_BOUND_MS`) is the instrument's limit, not a deadline on the product, and it holds both builds alike: base/base shows how often two base pages miss it, and the judge compares rates, never one pair's time. A pair that misses it counts as later on the build that missed it: the record reads the bound for both pages together, so a candidate/base pair that misses it counts as later for the candidate, and a base/base pair that misses it leaves the count and is listed as unavailable."
    );
  });

  /** The seeded launch with the first `other` chosen pairs painting in the base's frame and the
   *  next `far` two frames later; every other chosen pair paints exactly one frame later. */
  const offLagLaunch = (other: number, far: number) => {
    const launched = seededLaunch(isChosen);
    const off = new Map(
      chosen.slice(0, other + far).map((index, at) => [index, at < other ? 2 : 4])
    );
    for (const { block, pairs } of launched.blocks)
      if (block.arm === "positive-control")
        for (const pair of pairs)
          if (pair.kind === REFRESH && pair.frames !== null && off.has(pair.index ?? -1))
            pair.frames.selected = off.get(pair.index ?? -1) ?? pair.frames.selected;
    return launched;
  };
  const offLag = (other: number, far: number) => {
    const launched = offLagLaunch(other, far);
    return judgeLaunch(launched.launch, launched.blocks, BUILDS, startedOf(launched.blocks));
  };

  test("reports no pass when fewer than three quarters of the chosen pairs paint exactly one frame later, and lists the share", () => {
    const within = offLag(6, 5);
    expect(within.seeded.exactLag).toBe(34);
    expect(within.seeded.exactLagShare).toBeCloseTo(34 / 45, 15);
    expect(within.verdict).toBe("pass");
    const under = offLag(6, 6);
    expect(under.seeded.exactLag).toBe(33);
    expect(judged(under, "positive-control", REFRESH).later).toBe(true);
    expect(under.verdict).toBe("no pass");
    expect(under.reasons).toEqual([
      "the positive control's hook did not produce the claimed lag: 33 of 45 chosen pairs (0.733) painted exactly one frame later than the base, fewer than 0.75",
    ]);
  });

  test("reports no pass for a chosen seeded pair with no usable answer or other content, which also leaves the exact-lag share", () => {
    for (const [state, spoil] of [
      [
        "check failed",
        (pair: PairSummary) => {
          pair.checks = [`${REFRESH}.paint-schedule: [] -> [[1, 2]]`];
        },
      ],
      [
        "content differs",
        (pair: PairSummary) => {
          pair.content = [`${REFRESH}: other turns`];
        },
      ],
    ] as const) {
      const launched = offLagLaunch(6, 5);
      const [spoiled] = launched.blocks
        .filter(({ block }) => block.arm === "positive-control")
        .flatMap(({ pairs }) => pairs)
        .filter((pair) => pair.kind === REFRESH && pair.index === chosen[11]);
      expect(spoiled.frames).toEqual({ selected: 3, control: 2 });
      spoil(spoiled);
      const report = judgeLaunch(
        launched.launch,
        launched.blocks,
        BUILDS,
        startedOf(launched.blocks)
      );
      expect(report.seeded.exactLag).toBe(33);
      expect(report.verdict).toBe("no pass");
      expect(report.reasons).toEqual([
        `the positive control's chosen pairs ${REFRESH}: 1 pair ${STATE_PHRASES[state]} (index ${chosen[11]}), so the run does not count`,
        "the positive control's hook did not produce the claimed lag: 33 of 45 chosen pairs (0.733) painted exactly one frame later than the base, fewer than 0.75",
      ]);
    }
  });

  test("records the chosen pairs that painted two or more frames later as their own count, which decides nothing", () => {
    const far = offLag(8, 3);
    expect(far.seeded).toMatchObject({ exactLag: 34, laterByTwoOrMore: 3 });
    expect(judgeMarkdown(far)).toContain(
      "Of the 45 chosen pairs, 34 (0.756) painted exactly one frame later than the base, 3 two or more frames later, and 8 otherwise; the fixed least share of the first is 0.75."
    );
    const near = offLag(8, 0);
    expect(near.seeded).toMatchObject({ exactLag: 37, laterByTwoOrMore: 0 });
    expect(far.verdict).toBe("pass");
    expect(far.verdict).toBe(near.verdict);
    expect(far.reasons).toEqual(near.reasons);
  });

  test("reports no pass when the hook delayed more or fewer pairs than its seed chose, by its own count", () => {
    const unchosen =
      Array.from({ length: 450 }, (_, index) => index).find((index) => !isChosen(index)) ?? -1;
    for (const [hookDelaysAt, column, index] of [
      [
        (index: number) => (index === chosen[0] ? 0 : isChosen(index) ? 1 : 0),
        "the positive control's chosen pairs",
        chosen[0],
      ],
      [
        (index: number) => (index === unchosen || isChosen(index) ? 1 : 0),
        "the positive control's unchosen pairs",
        unchosen,
      ],
      [
        (index: number) => (index === chosen[1] ? null : isChosen(index) ? 1 : 0),
        "the positive control's chosen pairs",
        chosen[1],
      ],
    ] as const) {
      const { launch, blocks } = seededLaunch(isChosen, hookDelaysAt);
      const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
      expect(judged(report, "positive-control", REFRESH).later).toBe(true);
      expect(report.verdict).toBe("no pass");
      expect(report.reasons).toEqual([
        `${column} ${REFRESH}: 1 pair ${STATE_PHRASES["hook count wrong"]} (index ${index}), so the run does not count`,
      ]);
      expect(report.seeded.delayedUnchosen).toEqual(index === unchosen ? [unchosen] : []);
    }
  });

  test("reports no pass when a Job's builds are missing or another ref's, the candidate's bundle holds the hook, a control's lacks it, or the Jobs built different bundles", () => {
    const { launch, blocks } = launchOf(healthy);
    const [built] = BUILDS;
    const cases: [JobBuilds[], string[]][] = [
      [[], ["Job 1 recorded no builds"]],
      [
        [{ ...built, ref: "9".repeat(40) }],
        [`Job 1 built ${"9".repeat(40)}, not the launch's ref`],
      ],
      [
        [{ ...built, markers: { ...built.markers, candidate: ["__dispatchE2EDelays"] } }],
        ["Job 1's candidate bundle holds the hook's markers __dispatchE2EDelays"],
      ],
      [
        [{ ...built, markers: { ...built.markers, "positive-control": ["__dispatchE2EDelays"] } }],
        [
          "Job 1's positive-control bundle lacks the hook's markers __dispatchE2EPairIndex, so the marker check sees nothing",
        ],
      ],
      [
        [built, { ...built, job: 2, web: { ...built.web, candidate: "9".repeat(64) } }],
        [`the Jobs built different candidate bundles: ${"c".repeat(64)}, ${"9".repeat(64)}`],
      ],
      [
        [built, { ...built, job: 2, baseServer: "9".repeat(64) }],
        [`the Jobs built different base servers: ${"0".repeat(64)}, ${"9".repeat(64)}`],
      ],
    ];
    for (const [builds, reasons] of cases) {
      const report = judgeLaunch(launch, blocks, builds, startedOf(blocks));
      expect(report.verdict).toBe("no pass");
      expect(report.reasons).toEqual(reasons);
      expect(report.findings.every(({ step }) => step === "harness")).toBe(true);
    }
  });

  test("passes balanced seats whatever base/base's position effect, and records it", () => {
    const bias: Outcomes = (arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "bb" && kind === "issue-comment/delete"
        ? first === "selected"
          ? { later: 20 }
          : { earlier: 20 }
        : healthy(arm, pairing, kind, first);
    const { launch, blocks } = launchOf(bias);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    const position = report.position.find((entry) => entry.kind === "issue-comment/delete");
    expect(position).toMatchObject({ firstLater: 40, secondLater: 0, balanced: true });
    expect(position?.beyondChance).toBe(true);
    expect(report.verdict).toBe("pass");
  });

  test("passes unbalanced seats only when base/base's position effect is within chance", () => {
    const split: [number, number] = [145, 125];
    const even = launchOf(healthy, { split });
    expect(judgeLaunch(even.launch, even.blocks, BUILDS, startedOf(even.blocks)).verdict).toBe(
      "pass"
    );
    const bias: Outcomes = (arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "bb" && kind === "issue-comment/delete"
        ? first === "selected"
          ? { later: 20 }
          : { earlier: 20 }
        : healthy(arm, pairing, kind, first);
    const biased = launchOf(bias, { split });
    const report = judgeLaunch(biased.launch, biased.blocks, BUILDS, startedOf(biased.blocks));
    expect(report.position.find((entry) => entry.kind === "issue-comment/delete")).toMatchObject({
      balanced: false,
      beyondChance: true,
    });
    expect(report.verdict).toBe("no pass");
    expect(report.findings[0].step).toBe("seats");
    expect(report.reasons[0]).toStartWith(
      "issue-comment/delete: the pairs are not balanced by seat, and base/base's position effect is beyond chance"
    );
  });

  test("fails a candidate that paints later beyond chance before reporting unbalanced seats as no pass", () => {
    const both: Outcomes = (arm, pairing, kind, first) =>
      arm === "candidate" && pairing === "bb" && kind === "issue-comment/delete"
        ? first === "selected"
          ? { later: 20 }
          : { earlier: 20 }
        : arm === "candidate" && pairing === "ab" && kind === "issue-comment/add"
          ? { later: 15 }
          : healthy(arm, pairing, kind, first);
    const { launch, blocks } = launchOf(both, { split: [145, 125] });
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.findings.map(({ step }) => step)).toEqual(["frames", "seats"]);
    expect(report.verdict).toBe("fail");
    expect(report.noPassCauses).toEqual([report.reasons[1]]);
  });

  test("refuses blocks of another fixed input file, a pair run in two blocks, or one beyond a pairing's pairs", () => {
    const changed = launchOf(healthy);
    changed.blocks[0].block.configSha256 = "0".repeat(64);
    expect(() =>
      judgeLaunch(changed.launch, changed.blocks, BUILDS, startedOf(changed.blocks))
    ).toThrow("another fixed input file");
    const doubled = launchOf(healthy);
    doubled.blocks.push(structuredClone(doubled.blocks[0]));
    expect(() =>
      judgeLaunch(doubled.launch, doubled.blocks, BUILDS, startedOf(doubled.blocks))
    ).toThrow("runs pair 0 in two blocks");
    const beyond = launchOf(healthy);
    beyond.blocks[1].block.offset = 270;
    expect(() =>
      judgeLaunch(beyond.launch, beyond.blocks, BUILDS, startedOf(beyond.blocks))
    ).toThrow("beyond its 270 pairs");
  });

  test("lists a kind outside the fixed list and counts it in no test", () => {
    const { launch, blocks } = launchOf(healthy);
    blocks[0].pairs.push({
      kind: "agent/edit",
      run: "extra",
      index: null,
      recorded: true,
      hookDelays: null,
      partnerHookDelays: null,
      frames: { selected: 9, control: 2 },
      content: [],
      unsettled: false,
      witness: [],
      oracle: [],
      crashedAfterRead: null,
      checks: [],
    });
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.outsideKinds).toEqual(["agent/edit"]);
    expect(report.verdict).toBe("pass");
  });

  test("reports no pass for a pair of a listed kind its arm does not run, never dropping it", () => {
    const { launch, blocks } = launchOf(healthy);
    const delay = blocks.find(({ block }) => block.arm === "delay-control");
    if (delay === undefined) throw new Error("no delay-control block");
    delay.pairs.push({ ...delay.pairs[0], kind: "agent/add", run: "stray" });
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.findings).toEqual([
      {
        step: "instrument",
        reason:
          "delay/base agent/add: job 1 round 1: stray is a pair of a kind its arm does not run",
      },
    ]);
  });

  test("reports no pass for a block whose records the summary refused, naming the refusal", () => {
    const { launch, blocks } = launchOf(healthy);
    blocks[0].pairs = [];
    blocks[0].refused = "run/parity.json: x records seats {}, not its block's {}";
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.findings).toEqual([
      {
        step: "instrument",
        reason:
          "Job 1's candidate ab selected-first round 1 block: the summary refused its records, so its pairs were read but not scored: run/parity.json: x records seats {}, not its block's {}",
      },
    ]);
  });

  test("reports no pass for a block that started but stored no pairs.json, apart from a block that never ran", () => {
    const { launch, blocks } = launchOf(healthy);
    const started = startedOf(blocks);
    expect(judgeLaunch(launch, blocks, BUILDS, started).verdict).toBe("pass");
    const [lost, ...stored] = blocks;
    const finding = {
      step: "instrument" as const,
      reason:
        "Job 1's candidate ab selected-first round 1 block started but stored no pairs.json, so its pairs were run but not scored",
    };
    const report = judgeLaunch(launch, stored, BUILDS, started);
    expect(report.verdict).toBe("no pass");
    expect(report.findings).toContainEqual(finding);
    const runs = report.unmeasured.filter(
      (pair) =>
        pair.arm === "candidate" && pair.pairing === "ab" && pair.index === lost.block.offset
    );
    expect(runs.length).toBeGreaterThan(0);
    expect(
      runs.every(
        (pair) => pair.run === `pair ${lost.block.offset}: its block started but stored no pairs`
      )
    ).toBe(true);
    const stopped = judgeLaunch(launch, stored, BUILDS, started.slice(1));
    expect(stopped.findings).not.toContainEqual(finding);
    expect(stopped.findings).toContainEqual({
      step: "instrument",
      reason:
        "Job 1's candidate ab selected-first round 1 block never started: its Job stopped before it",
    });
    expect(
      stopped.unmeasured.some(
        (pair) => pair.run === `pair ${lost.block.offset}: its Job stopped before its block`
      )
    ).toBe(true);
    const neverRan = judgeLaunch(launch, stored, [], started.slice(1));
    expect(neverRan.findings).toContainEqual({
      step: "harness",
      reason: "Job 1 recorded no builds",
    });
    expect(neverRan.findings.some(({ reason }) => reason.includes("never started"))).toBe(false);
    expect(
      neverRan.unmeasured.some((pair) => pair.run === `pair ${lost.block.offset}: no block ran it`)
    ).toBe(true);
  });

  test("reports no pass at the harness step for a block whose other reader's page served another build than its selected seat's", () => {
    const { launch, blocks } = launchOf(healthy);
    const entry = blocks.find(({ block }) => block.arm === "candidate" && block.pairing === "bb");
    if (entry === undefined) throw new Error("no base/base block");
    const check = `${SEAT_CHECK} the other reader's page loaded /assets/index-a.js, not build b's /assets/index-b.js`;
    for (const pair of entry.pairs) if (pair.kind.startsWith(SELECTED)) pair.checks = [check];
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.verdict).toBe("no pass");
    expect(report.findings).toContainEqual({
      step: "harness",
      reason: `Job 1's candidate bb ${entry.block.first}-first round 1 block: the other reader's page loaded /assets/index-a.js, not build b's /assets/index-b.js, so the pairing did not read its own builds`,
    });
    expect(report.findings.filter(({ step }) => step === "harness")).toHaveLength(1);
  });

  test("reports no pass for a block that exited non-zero with every pair measured, and leaves a block whose pairs record its failure to the table", () => {
    const failed = launchOf(healthy);
    failed.blocks[0].block.exit = 1;
    const unexplained = judgeLaunch(failed.launch, failed.blocks, BUILDS, startedOf(failed.blocks));
    expect(unexplained.verdict).toBe("no pass");
    expect(unexplained.findings).toEqual([
      {
        step: "instrument",
        reason:
          "Job 1's candidate ab selected-first round 1 block exited 1 with no failure recorded in its pairs",
      },
    ]);
    const recorded = launchOf(healthy);
    recorded.blocks[0].block.exit = 1;
    recorded.blocks[0].pairs[0].checks = ["row: the pages reloaded 1 times"];
    const explained = judgeLaunch(
      recorded.launch,
      recorded.blocks,
      BUILDS,
      startedOf(recorded.blocks)
    );
    expect(explained.findings).toEqual([]);
    expect(explained.states["candidate/base"]["check failed"]).toBe(1);
    expect(explained.verdict).toBe("pass");
  });
});

describe("a block's pairs", () => {
  const block: BlockRecord = {
    job: 1,
    arm: "candidate",
    pairing: "ab",
    first: "control",
    round: 1,
    runs: 2,
    rows: "selected-conversation",
    offset: 4,
    configSha256,
    exit: 1,
  };

  test("hold one unrecorded pair for each run that recorded none of a kind, at that run's index", () => {
    const pairs = summarizeBlock(config, block, []);
    expect(pairs).toHaveLength(8);
    expect(pairs.every((pair) => !pair.recorded && pair.frames === null)).toBe(true);
    expect(pairs.filter((pair) => pair.kind === REFRESH).map((pair) => pair.index)).toEqual([4, 5]);
  });

  test("refuse a pair recorded in other seats than its block's", () => {
    const snapshot = {
      schema: 1,
      fixture: "inbox-thread-parity-1",
      updates: [],
      records: [
        {
          key: "reply-pair/agent/add",
          replyPair: {
            thread: "agent",
            update: "add",
            seats: { selected: "a", control: "b", first: "selected" },
          },
        },
      ],
    } as unknown as ParitySnapshot;
    expect(() => summarizeBlock(config, block, [{ path: "run/parity.json", snapshot }])).toThrow(
      "not its block's"
    );
  });

  test("write a block whose records cannot be read or summarized as refused, with the reason", async () => {
    const refused = await blockPairsOf(config, block, async () => {
      throw new Error("run/parity.json: unexpected end of JSON input");
    });
    expect(refused).toEqual({
      block,
      pairs: [],
      refused: "run/parity.json: unexpected end of JSON input",
    });
    const read = await blockPairsOf(config, block, async () => []);
    expect(read.refused).toBeUndefined();
    expect(read.pairs).toHaveLength(8);
  });
});
