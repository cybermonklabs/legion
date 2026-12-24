import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import {
  ARM_PLAN,
  ARMS,
  type Arm,
  type BlockPairs,
  type BlockRecord,
  chosenPairs,
  HOOK_MARKERS,
  type JobBuilds,
  judgeLaunch,
  type LaunchRecord,
  PAIRING_KEYS,
  type Pairing,
  type PairingKey,
  type PairSummary,
  type ParityLaunchConfig,
  pairingKey,
  rowKinds,
  type StartedBlock,
} from "./acceptance/inbox-thread-parity-judge";

const configText = readFileSync(
  fileURLToPath(new URL("./acceptance/inbox-thread-parity-launch.json", import.meta.url)),
  "utf8"
);
const config = JSON.parse(configText) as ParityLaunchConfig;
const REFRESH = "selected-conversation/refresh";
const WITHDRAWAL = "selected-conversation/withdrawal";

const UNIFORM: ParityLaunchConfig = {
  ...config,
  pairs: Object.fromEntries(PAIRING_KEYS.map((key) => [key, 270])) as Record<PairingKey, number>,
};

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

type First = "selected" | "control";
type Outcomes = (
  arm: Arm,
  pairing: Pairing,
  kind: string,
  first: First
) => { later?: number; earlier?: number; chosen?: true };

const healthy: Outcomes = (arm, _pairing, kind) =>
  arm === "delay-control" && kind === WITHDRAWAL
    ? { later: 135 }
    : arm === "positive-control" && kind === REFRESH
      ? { chosen: true }
      : { later: 2 };

const SELECTED = "selected-conversation/";

function startedOf(blocks: readonly BlockPairs[]): StartedBlock[] {
  return blocks.map(({ block: { exit: _exit, ...block } }) => block);
}

function launchOf(
  outcomes: Outcomes,
  options: {
    pairs?: Partial<Record<PairingKey, number>>;
    split?: [number, number];
    config?: ParityLaunchConfig;
    laterAt?: (arm: Arm, kind: string, index: number) => boolean;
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

const lastPairs = (blocks: BlockPairs[], arm: Arm, pairing: Pairing, kind: string) =>
  blocks
    .filter(({ block }) => block.arm === arm && block.pairing === pairing)
    .flatMap(({ pairs }) => pairs.filter((pair) => pair.kind === kind).reverse());

describe("the parity judge's witness safeguard", () => {
  test("passes a healthy launch, every kind's witness read in each pairing", () => {
    const { launch, blocks } = launchOf(healthy);
    const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
    expect(report.findings).toEqual([]);
    expect(report.verdict).toBe("pass");
  });

  test.each([
    ["ab", "candidate/base"],
    ["bb", "base/base"],
  ] as const)(
    "decides nothing of a kind none of whose %s pairs recorded the frame both pages painted in, so its witness test read nothing",
    (pairing, name) => {
      const { launch, blocks } = launchOf(healthy);
      for (const pair of lastPairs(blocks, "candidate", pairing, "issue-comment/add"))
        pair.witness = null;
      const report = judgeLaunch(launch, blocks, BUILDS, startedOf(blocks));
      expect(report.findings).toEqual([
        {
          step: "instrument",
          reason: `issue-comment/add: no ${name} pair recorded the frame both pages had painted in, so the witness safeguard decides nothing of it`,
        },
      ]);
      expect(report.verdict).toBe("no pass");
    }
  );
});
