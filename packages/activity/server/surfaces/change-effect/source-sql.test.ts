import { afterAll, expect, test } from "bun:test";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import type { Param, StoreReader } from "../../sources/store";
import type { EffectInput } from "./contract";
import { type EvidenceContext, readEvidence, readMerge } from "./source";
import { readHeads, readRunHeads, readTargets, type SliceRead } from "./storage";

function literal(value: Param): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string")
    return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
  return `[${value.map(literal).join(",")}]`;
}

const revision = "a".repeat(40);
// A revision from before the change: the fake mirror says it holds 9 of the 10 commits.
const earlier = "9".repeat(40);
const withoutChange = "d".repeat(40);
// A revision after the change: the fake mirror says it holds all 10.
const holder = "c".repeat(40);
// Revisions pushed by deliveries the branch-pushes query must not read.
const notRead = ["1".repeat(40), "2".repeat(40), "3".repeat(40)] as const;
// Revisions of `example/slice`, which only the refresh's slice reads read.
const sliced = (n: number) => `e${n}`.padEnd(40, "e");
const late = ".github/workflows/late.yaml";
const afterCutoff = ".github/workflows/after-cutoff.yaml";
const twin = ".github/workflows/twin.yaml";
const tipped = ".github/workflows/tipped.yaml";
const splitAb = ".github/workflows/split-ab.yaml";
const splitBa = ".github/workflows/split-ba.yaml";
const splitSame = ".github/workflows/split-same.yaml";
const splitRef = ".github/workflows/split-ref.yaml";
const workflow = ".github/workflows/check.yaml";
const sparse = ".github/workflows/sparse.yaml";
const branches = ".github/workflows/branches.yaml";
const retarget = ".github/workflows/retarget.yaml";
const bases = ".github/workflows/bases.yaml";
const deploys = ".github/workflows/deploys.yaml";
const input: EffectInput = {
  repository: "example/project",
  changeKind: "merge",
  changeAt: "2026-01-02T00:00:00Z",
  revision,
  destination: "refs/heads/main",
  metric: "workflow-duration",
  workflow,
  workflowEvent: "push",
  workflowBranch: "main",
  baseline: { from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z" },
  comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-03T00:00:00Z" },
  cutoff: "2026-01-03T00:10:00Z",
  criteria: {
    medianMinutes: 1,
    medianPercent: null,
    minSamples: 20,
    maxMissingPercent: 10,
    sourceKind: "reader",
    source: null,
  },
};

const nativeColumns =
  "repository String, path String, event String, head_branch String, head_sha String, run_id UInt64, run_attempt UInt32, workflow_id UInt64, action String, action_rank UInt8, status String, conclusion String, run_started_at Nullable(DateTime64(3,'UTC')), updated_at Nullable(DateTime64(3,'UTC')), created_at Nullable(DateTime64(3,'UTC')), received_at DateTime64(3,'UTC'), written_at DateTime64(3,'UTC'), delivery_id String, pull_requests Array(UInt64)";

function run(
  id: number,
  start: string,
  end: string,
  observed: string,
  args: {
    branch?: string;
    path?: string;
    event?: string;
    repository?: string;
    conclusion?: string;
    revision?: string;
    attempt?: number;
    delivery?: string;
    pulls?: number[];
    created?: string;
    action?: "requested" | "completed";
  } = {}
) {
  return `(${[
    args.repository ?? input.repository,
    args.path ?? workflow,
    args.event ?? "push",
    args.branch ?? "main",
    args.revision ?? "b".repeat(40),
    id,
    args.attempt ?? 1,
    8,
    args.action ?? "completed",
    args.action === "requested" ? 1 : 3,
    "completed",
    args.conclusion ?? "success",
    start,
    end,
    args.created ?? start,
    end,
    observed,
    args.delivery ?? String(id),
  ]
    .map(literal)
    .join(",")},${literal(args.pulls ?? [])})`;
}

const nativeRows = [
  run(1, "2026-01-01 23:55:00", "2026-01-01 23:55:02", "2026-01-01 23:55:03", {
    revision: earlier,
  }),
  run(1, "2026-01-01 23:55:00", "2026-01-01 23:55:02", "2026-01-01 23:55:04", {
    delivery: "redelivery",
    revision: earlier,
  }),
  run(2, "2026-01-02 00:00:05", "2026-01-02 00:01:05", "2026-01-02 00:01:06", { revision }),
  run(3, "2026-01-02 00:01:00", "2026-01-02 00:01:01", "2026-01-02 00:01:02"),
  run(3, "2026-01-02 00:02:00", "2026-01-02 00:02:03", "2026-01-02 00:02:04", { attempt: 2 }),
  run(4, "2026-01-02 00:03:00", "2026-01-02 00:03:01", "2026-01-02 00:03:02", {
    conclusion: "cancelled",
  }),
  run(5, "2026-01-02 00:05:00", "2026-01-02 00:05:01", "2026-01-03 00:10:01"),
  run(6, "2026-01-02 00:05:00", "2026-01-02 00:05:01", "2026-01-02 00:05:02", { branch: "wrong" }),
  run(7, "2026-01-02 00:05:00", "2026-01-02 00:05:01", "2026-01-02 00:05:02", {
    event: "pull_request",
    revision: "d".repeat(40),
    pulls: [25],
  }),
  run(14, "2026-01-01 22:00:00", "2026-01-01 22:00:04", "2026-01-01 22:00:05", {
    event: "pull_request",
    revision: earlier,
    pulls: [24],
  }),
  run(15, "2026-01-01 22:10:00", "2026-01-01 22:10:06", "2026-01-01 22:10:07", {
    event: "pull_request",
    revision: earlier,
    pulls: [25],
  }),
  // Around the five-minute edge after the 00:00 merge, and a re-run whose run GitHub created
  // before the merge: GitHub keeps a run's creation time on every attempt.
  run(16, "2026-01-02 00:04:00", "2026-01-02 00:04:07", "2026-01-02 00:04:08", {
    event: "pull_request",
    revision: "d".repeat(40),
    pulls: [25],
  }),
  run(17, "2026-01-02 00:06:00", "2026-01-02 00:06:08", "2026-01-02 00:06:09", {
    event: "pull_request",
    revision: "d".repeat(40),
    pulls: [25],
  }),
  run(18, "2026-01-02 00:10:00", "2026-01-02 00:10:09", "2026-01-02 00:10:10", {
    event: "pull_request",
    revision: "d".repeat(40),
    pulls: [25],
    attempt: 2,
    created: "2026-01-01 23:00:00",
  }),
  run(8, "2026-01-02 00:05:00", "2026-01-02 00:05:01", "2026-01-02 00:05:02", {
    repository: "example/other",
  }),
  run(9, "2026-01-03 00:00:00", "2026-01-03 00:00:01", "2026-01-03 00:00:02"),
  run(10, "2026-01-02 00:00:02", "2026-01-02 00:00:03", "2026-01-02 00:00:04"),
  run(11, "2026-01-02 00:00:03", "2026-01-02 00:00:04", "2026-01-02 00:00:05", {
    revision,
    branch: "release",
  }),
  run(12, "2026-01-02 00:06:00", "2026-01-02 00:06:09", "2026-01-02 00:06:10", {
    conclusion: "failure",
    revision: "d".repeat(40),
  }),
  run(13, "2025-12-31 23:30:00", "2025-12-31 23:30:01", "2025-12-31 23:30:02", {
    repository: "example/other",
  }),
  // Receipts of runs that started before both windows: they show the store was capturing this
  // population without adding an attempt to either window.
  ...[
    "2025-12-31 23:00:00",
    "2026-01-01 04:00:00",
    "2026-01-01 09:00:00",
    "2026-01-01 14:00:00",
    "2026-01-01 19:00:00",
    "2026-01-02 05:00:00",
    "2026-01-02 10:00:00",
    "2026-01-02 15:00:00",
    "2026-01-02 20:00:00",
  ].map((at, index) => run(100 + index, "2025-12-30 12:00:00", at, at, { revision: earlier })),
  ...[
    "2025-12-31 23:00:00",
    "2026-01-01 04:00:00",
    "2026-01-01 09:00:00",
    "2026-01-01 14:00:00",
    "2026-01-01 19:00:00",
    "2026-01-02 05:00:00",
    "2026-01-02 10:00:00",
    "2026-01-02 15:00:00",
    "2026-01-02 20:00:00",
    "2026-01-03 00:05:00",
  ].map((at, index) =>
    run(120 + index, "2025-12-30 12:00:00", at, at, {
      event: "pull_request",
      branch: "demo-99/work",
      revision: earlier,
    })
  ),
  ...[
    "2025-12-31 23:00:00",
    "2026-01-01 01:00:00",
    "2026-01-01 20:00:00",
    "2026-01-02 00:30:00",
  ].map((at, index) => run(200 + index, at, at, at, { path: sparse })),
  ...["2026-01-01 05:00:00", "2026-01-01 10:00:00", "2026-01-01 15:00:00"].map((at, index) =>
    run(300 + index, at, at, at, { path: sparse, repository: "example/other" })
  ),
  // The measured branch has an 8-hour gap that another branch's push runs, and pull request runs
  // on main, of the same workflow fill.
  ...[
    "2025-12-31 23:00:00",
    "2026-01-01 02:00:00",
    "2026-01-01 10:00:00",
    "2026-01-01 14:00:00",
    "2026-01-01 19:00:00",
    "2026-01-02 00:30:00",
  ].map((at, index) => run(400 + index, at, at, at, { path: branches, revision: earlier })),
  ...["2026-01-01 05:00:00", "2026-01-01 07:30:00"].map((at, index) =>
    run(410 + index, at, at, at, { path: branches, branch: "release", revision: earlier })
  ),
  ...["2026-01-01 04:00:00", "2026-01-01 08:00:00"].map((at, index) =>
    run(420 + index, at, at, at, {
      path: branches,
      event: "pull_request",
      revision: earlier,
      pulls: [41],
    })
  ),
  // Pull request runs around a 00:00 merge into main: #40 was retargeted from release to main
  // before it, #41 always targeted main.
  ...(
    [
      [500, "2026-01-01 17:00:00", 41, earlier],
      [501, "2026-01-01 19:00:00", 41, earlier],
      [502, "2026-01-01 23:00:00", 41, earlier],
      [503, "2026-01-02 00:00:30", 41, earlier],
      [504, "2026-01-02 00:20:00", 40, "d".repeat(40)],
      [505, "2026-01-02 03:00:00", 40, "d".repeat(40)],
      [506, "2026-01-02 05:00:00", 41, "d".repeat(40)],
      [507, "2026-01-02 06:30:00", 41, "d".repeat(40)],
    ] as const
  ).map(([id, at, number, head]) =>
    run(id, at, at, at, {
      path: retarget,
      event: "pull_request",
      branch: `demo-${number}/work`,
      revision: head,
      pulls: [number],
    })
  ),
  // After the 00:00 merge into main: #43 targets stable, which pushes show without the change at
  // 01:00, holding it at 02:00 and reset without it at 03:00; #42 has a delivery without a base.
  // Runs at 23:30 and 06:30 are the edges.
  ...(
    [
      [600, "2026-01-01 23:30:00", 41, earlier],
      [601, "2026-01-02 01:30:00", 43, withoutChange],
      [602, "2026-01-02 02:03:00", 43, withoutChange],
      [603, "2026-01-02 02:10:00", 43, withoutChange],
      [604, "2026-01-02 04:00:00", 42, withoutChange],
      [605, "2026-01-02 05:00:00", 42, withoutChange],
      [606, "2026-01-02 06:30:00", 41, withoutChange],
      [607, "2026-01-02 04:30:00", 43, withoutChange],
      [608, "2026-01-02 03:08:00", 43, withoutChange],
    ] as const
  ).map(([id, at, number, head]) =>
    run(id, at, at, at, {
      path: bases,
      event: "pull_request",
      branch: `demo-${number}/work`,
      revision: head,
      pulls: [number],
    })
  ),
  // A push workflow run of stable's holding revision created at 03:30, after stable's reset at
  // 03:00: runs are not read as the branch's state, so it changes nothing.
  run(617, "2026-01-02 03:30:00", "2026-01-02 03:30:00", "2026-01-02 03:30:00", {
    path: deploys,
    branch: "stable",
    revision: holder,
  }),
  // A comparison from 00:01 to 01:00 with the cutoff at 02:00. Each base has its own workflow,
  // so each case is its own test: pull request runs into `late`, `after-cutoff`, `twin` and
  // `tipped`, each with #41's runs at 23:50 and 01:20 as the window's edges.
  ...(
    [
      [
        late,
        [
          [701, "2026-01-02 00:40:00", 44],
          [702, "2026-01-02 00:55:00", 44],
        ],
      ],
      [afterCutoff, [[703, "2026-01-02 00:50:00", 45]]],
      [twin, [[704, "2026-01-02 00:55:00", 46]]],
      [tipped, [[705, "2026-01-02 00:45:00", 47]]],
      [splitAb, [[706, "2026-01-02 00:30:00", 48]]],
      [splitBa, [[707, "2026-01-02 00:30:00", 49]]],
      [splitSame, [[708, "2026-01-02 00:30:00", 50]]],
      [splitRef, [[709, "2026-01-02 00:30:00", 51]]],
    ] as const
  ).flatMap(([path, runs], index) =>
    [
      [710 + index * 2, "2026-01-01 23:50:00", 41, earlier] as const,
      ...runs.map(([id, at, number]) => [id, at, number, withoutChange] as const),
      [711 + index * 2, "2026-01-02 01:20:00", 41, withoutChange] as const,
    ].map(([id, at, number, head]) =>
      run(id, at, at, at, {
        path,
        event: "pull_request",
        branch: `demo-${number}/work`,
        revision: head,
        pulls: [number],
      })
    )
  ),
  // The refresh's slice reads of `example/slice`: one revision's receipts by runs and a push, a run
  // in a case window, one before the slice, one written after a read's cutoff, one written at the
  // next read's cutoff, and a run that names no head.
  ...(
    [
      [900, "2026-01-05 10:00:00", "2026-01-05 10:00:01", sliced(1)],
      [901, "2026-01-05 11:00:00", "2026-01-05 11:00:01", sliced(1)],
      [902, "2026-01-04 08:00:00", "2026-01-04 08:00:01", sliced(2)],
      [903, "2026-01-03 08:00:00", "2026-01-03 08:00:01", sliced(3)],
      [904, "2026-01-05 11:50:00", "2026-01-05 12:20:00", sliced(4)],
      [905, "2026-01-05 10:10:00", "2026-01-05 10:10:01", ""],
      [906, "2026-01-05 12:29:00", "2026-01-05 12:30:00", sliced(6)],
    ] as const
  ).map(([id, received, written, head]) =>
    run(id, "2026-01-03 00:00:00", received, written, {
      repository: "example/slice",
      revision: head,
    })
  ),
  run(903, "2026-01-03 00:00:00", "2026-01-05 10:01:00", "2026-01-05 11:00:00", {
    repository: "example/slice",
    revision: sliced(11),
    action: "requested",
  }),
  run(903, "2026-01-03 00:00:00", "2026-01-05 12:12:00", "2026-01-05 12:13:00", {
    repository: "example/slice",
    revision: sliced(12),
    action: "requested",
  }),
  run(900, "2026-01-05 12:12:00", "2026-01-05 12:13:00", "2026-01-05 12:14:00", {
    repository: "example/slice",
    revision: sliced(13),
    attempt: 2,
  }),
];

const deliveryColumns =
  "repository String, named_repository String, kind String, subject String, payload String, action String, delivery_id String, received_at DateTime64(3), written_at DateTime64(3), number UInt64, repository_id UInt64, fact_key String";

function deployment(id: number, environment: string, state: string, second: string) {
  const payload = JSON.stringify({
    deployment: { id: 5, environment, sha: revision },
    deployment_status: { id, environment, state, created_at: `2026-01-02T00:00:${second}Z` },
  });
  return (
    `('','example/project','deployment_status','',${literal(payload)},'','${id}',` +
    `'2026-01-02 00:01:00','2026-01-02 00:01:01',0,0,'')`
  );
}

function pull(
  number: number,
  action: string,
  observed: string,
  merge?: { base: string },
  base: string | null = "main"
) {
  const record = {
    title: `Change ${number}`,
    body: "Closes #19.",
    head_ref: `demo-${number}/work`,
  };
  const payload = JSON.stringify(
    merge
      ? {
          ...record,
          merged: "true",
          merged_at: "2026-01-02T00:00:00Z",
          merge_commit_sha: revision,
          base_ref: merge.base,
        }
      : { ...record, merged: "false", ...(base !== null && { base_ref: base }) }
  );
  return (
    `('example/project','example/project','pr','',${literal(payload)},${literal(action)},` +
    `'pr-${number}-${action}',${literal(observed)},${literal(observed)},${number},7,'pr-${number}-${action}')`
  );
}

function pushed(
  id: number,
  branch: string,
  before: string,
  after: string,
  at: string,
  {
    repository = "example/project",
    received = at,
    written = received,
    timed = true,
  }: { repository?: string; received?: string; written?: string; timed?: boolean } = {}
) {
  const payload = JSON.stringify({
    ref: `refs/heads/${branch}`,
    before,
    after,
    ...(timed && { pushed_at: `${at.replace(" ", "T")}Z` }),
  });
  return (
    `(${literal(repository)},${literal(repository)},'push','',${literal(payload)},'','push-${id}',` +
    `${literal(received)},${literal(written)},0,7,'push-${id}')`
  );
}

// A pull request of `example/slice` closed at `received`, merged into the revision unless `merged`
// is false.
function closed(
  number: number,
  revision: string,
  received: string,
  { written = received, merged = true }: { written?: string; merged?: boolean } = {}
) {
  const payload = JSON.stringify({
    merged: String(merged),
    merge_commit_sha: merged ? revision : "",
    base_ref: "main",
  });
  return (
    `('example/slice','example/slice','pr','',${literal(payload)},'closed','slice-${number}',` +
    `${literal(received)},${literal(written)},${number},8,'slice-${number}')`
  );
}

const fixtureTables: Record<string, string> = {
  ci_runs_public: `values(${literal(nativeColumns)},${nativeRows.join(",")})`,
  github_deliveries_public: `values(${literal(deliveryColumns)},
    ${deployment(10, "staging", "success", "01")}, ${deployment(11, "production", "failure", "02")},
    ${deployment(12, "production", "success", "03")},
    ${pull(24, "opened", "2026-01-01 12:00:00")},
    ${pull(24, "closed", "2026-01-02 00:00:01", { base: "main" })},
    ${pull(25, "opened", "2026-01-01 12:00:00")},
    ${pull(26, "closed", "2026-01-03 00:20:00", { base: "main" })},
    ${pull(40, "opened", "2026-01-01 12:00:00", undefined, "release")},
    ${pull(40, "edited", "2026-01-01 18:00:00")},
    ${pull(41, "opened", "2026-01-01 12:00:00")},
    ${pull(42, "opened", "2026-01-01 12:00:00")},
    ${pull(42, "labeled", "2026-01-01 13:00:00", undefined, null)},
    ${pull(43, "opened", "2026-01-01 12:00:00", undefined, "stable")},
    ${pull(44, "opened", "2026-01-01 12:00:00", undefined, "late")},
    ${pull(45, "opened", "2026-01-01 12:00:00", undefined, "after-cutoff")},
    ${pull(46, "opened", "2026-01-01 12:00:00", undefined, "twin")},
    ${pull(47, "opened", "2026-01-01 12:00:00", undefined, "tipped")},
    ${pull(48, "opened", "2026-01-01 12:00:00", undefined, "split-ab")},
    ${pull(49, "opened", "2026-01-01 12:00:00", undefined, "split-ba")},
    ${pull(50, "opened", "2026-01-01 12:00:00", undefined, "split-same")},
    ${pull(51, "opened", "2026-01-01 12:00:00", undefined, "split-ref")},
    ${
      // Pushes to main after the 00:00 merge: on from the merged revision at 00:10, which closes
      // the merge's state, and on again at 07:00.
      [
        pushed(10, "main", revision, "b".repeat(40), "2026-01-02 00:10:00"),
        pushed(11, "main", "b".repeat(40), holder, "2026-01-02 07:00:00"),
      ].join(",\n    ")
    },
    ${
      // Pushes to stable: without the change at 01:00, holding it at 02:00, and back without it at
      // 03:00. Between the first two, deliveries that must not be read, each to its own revision:
      // one the store wrote after the cutoff, another repository's push, and a push to another
      // branch whose name starts with stable.
      [
        pushed(1, "stable", withoutChange, earlier, "2026-01-02 01:00:00"),
        pushed(2, "stable", earlier, notRead[0], "2026-01-02 01:05:00", {
          written: "2026-01-02 08:30:00",
        }),
        pushed(3, "stable", earlier, notRead[1], "2026-01-02 01:10:00", {
          repository: "example/other",
        }),
        pushed(4, "stable-next", earlier, notRead[2], "2026-01-02 01:15:00"),
        pushed(5, "stable", earlier, holder, "2026-01-02 02:00:00"),
        // The push back is delivered 20 minutes late; its push time decides.
        pushed(6, "stable", holder, earlier, "2026-01-02 03:00:00", {
          received: "2026-01-02 03:20:00",
        }),
      ].join(",\n    ")
    },
    ${
      // `late` holds the change from 00:30; a push back at 00:45 reaches the store at 01:05, after
      // the comparison and before the cutoff. `after-cutoff` holds it from 00:30; its push back at
      // 01:30 reaches the store at 02:10, after the cutoff. `twin` has two pushes back without a
      // push time, with the same revisions, around a timed restoration; its first push is stored
      // twice under one delivery id. `tipped` holds it from 00:20, and the mirror's tip says so.
      [
        pushed(20, "late", withoutChange, holder, "2026-01-02 00:30:00"),
        pushed(21, "late", holder, earlier, "2026-01-02 00:45:00", {
          received: "2026-01-02 01:05:00",
        }),
        pushed(22, "after-cutoff", withoutChange, holder, "2026-01-02 00:30:00"),
        pushed(23, "after-cutoff", holder, earlier, "2026-01-02 01:30:00", {
          received: "2026-01-02 02:10:00",
        }),
        pushed(24, "twin", withoutChange, holder, "2026-01-02 00:10:00"),
        pushed(24, "twin", withoutChange, holder, "2026-01-02 00:10:00", {
          received: "2026-01-02 00:12:00",
        }),
        pushed(25, "twin", holder, earlier, "2026-01-02 00:20:00", { timed: false }),
        pushed(26, "twin", earlier, holder, "2026-01-02 00:30:00"),
        pushed(27, "twin", holder, earlier, "2026-01-02 00:40:00", { timed: false }),
        pushed(28, "tipped", withoutChange, holder, "2026-01-02 00:20:00"),
      ].join(",\n    ")
    },
    ${
      // Each `split` branch holds the change from 00:10, and a push at 00:50 moves it on. That
      // delivery is stored twice under one id: on `split-ab` and `split-ba` the copies disagree on
      // `before` (one says the branch was at the holding revision, the other not), listed in
      // opposite orders; on `split-same` they agree; on `split-ref` one copy names another branch.
      [
        pushed(30, "split-ab", withoutChange, holder, "2026-01-02 00:10:00"),
        pushed(31, "split-ab", holder, earlier, "2026-01-02 00:50:00"),
        pushed(31, "split-ab", withoutChange, earlier, "2026-01-02 00:50:00", {
          received: "2026-01-02 00:52:00",
        }),
        pushed(32, "split-ba", withoutChange, holder, "2026-01-02 00:10:00"),
        pushed(33, "split-ba", withoutChange, earlier, "2026-01-02 00:50:00", {
          received: "2026-01-02 00:52:00",
        }),
        pushed(33, "split-ba", holder, earlier, "2026-01-02 00:50:00"),
        pushed(34, "split-same", withoutChange, holder, "2026-01-02 00:10:00"),
        pushed(35, "split-same", holder, earlier, "2026-01-02 00:50:00"),
        pushed(35, "split-same", holder, earlier, "2026-01-02 00:50:00", {
          received: "2026-01-02 00:52:00",
        }),
        pushed(36, "split-ref", withoutChange, holder, "2026-01-02 00:10:00"),
        pushed(37, "split-ref", holder, earlier, "2026-01-02 00:50:00"),
        pushed(37, "split-other", holder, earlier, "2026-01-02 00:50:00", {
          received: "2026-01-02 00:52:00",
        }),
      ].join(",\n    ")
    },
    ${
      // The slice reads of `example/slice`: a push to the revision its runs name, later than them,
      // a push that names no revision, merges, one in a case window, one closed unmerged and one
      // written after a read's cutoff, and a push and a merge each stored twice under one delivery
      // with a different revision in each copy.
      [
        pushed(90, "main", sliced(0), sliced(5), "2026-01-05 10:30:00", {
          repository: "example/slice",
          written: "2026-01-05 10:30:01",
        }),
        pushed(91, "gone", sliced(5), "0".repeat(40), "2026-01-05 10:40:00", {
          repository: "example/slice",
        }),
        pushed(92, "main", sliced(5), sliced(1), "2026-01-05 11:30:00", {
          repository: "example/slice",
        }),
        closed(60, sliced(7), "2026-01-05 09:00:00"),
        closed(61, sliced(8), "2026-01-04 06:00:00"),
        closed(62, sliced(9), "2026-01-05 10:50:00", { merged: false }),
        closed(63, sliced(10), "2026-01-05 11:55:00", { written: "2026-01-05 12:10:00" }),
        pushed(93, "main", sliced(1), sliced(14), "2026-01-05 11:40:00", {
          repository: "example/slice",
          written: "2026-01-05 11:40:01",
        }),
        pushed(93, "main", sliced(1), sliced(15), "2026-01-05 11:40:00", {
          repository: "example/slice",
          written: "2026-01-05 11:40:02",
        }),
        closed(64, sliced(16), "2026-01-05 11:45:00"),
        closed(64, sliced(17), "2026-01-05 11:45:00", { written: "2026-01-05 11:45:01" }),
      ].join(",\n    ")
    })`,
  ci_markers_public: `values('repository String, event String, delivery_id String, received_at DateTime64(3), written_at DateTime64(3)',
    ('example/other','workflow_run','marker','2026-01-02 00:00:00','2026-01-02 00:00:00'))`,
  project_deploys_public: `values('repo String, program String, commit_sha String, deploy_id UInt64, deployed_at DateTime64(6), source String, url String, recorded_at DateTime64(6), written_at DateTime64(3)',
    ('example/project','api',${literal("b".repeat(40))},1,'2026-01-02 00:00:02','route','','2026-01-02 00:00:09','2026-01-02 00:00:09'),
    ('example/project','web',${literal(revision)},2,'2026-01-02 00:00:03','route','','2026-01-02 00:00:09','2026-01-02 00:00:09'),
    ('example/project','api',${literal(revision)},3,'2026-01-02 00:00:04','route','','2026-01-03 00:11:00','2026-01-03 00:11:00'),
    ('example/other','api',${literal(revision)},4,'2026-01-02 00:00:05','route','','2026-01-02 00:00:09','2026-01-02 00:00:09'),
    ('example/project','api',${literal(revision)},5,'2026-01-02 00:00:06','route','https://example.org/deploy/5','2026-01-02 00:00:09','2026-01-02 00:00:09'))`,
};

// Without ACTIVITY_SOURCE_SQL_TEST=1 the tests replay ClickHouse's answers from
// testdata/recorded-sql.json, keyed by the exact SQL text and parameters, so a changed query
// fails until it is recorded again against ClickHouse with ACTIVITY_RECORD_SYNTHETIC_SQL=1.
const recordingsFile = new URL("./testdata/recorded-sql.json", import.meta.url);
const live = process.env.ACTIVITY_SOURCE_SQL_TEST === "1";

async function runOnClickHouse(sql: string, params: BoundParameters) {
  const values = new Map(params);
  const query = sql
    .replace(/events\.(\w+)/g, (_, table) => {
      const fixture = fixtureTables[table];
      if (!fixture) throw new Error(`No SQL fixture for ${table}`);
      return fixture;
    })
    .replace(/\{(\w+):[^}]+\}/g, (_, name) => {
      const value = values.get(name);
      if (value === undefined) throw new Error(`Unbound query parameter ${name}`);
      return value;
    });
  const proc = Bun.spawn(
    [
      "tq",
      "sql",
      "--format",
      "JSONEachRow",
      `${query} SETTINGS max_memory_usage=1500000000,max_execution_time=15`,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [output, errors, status] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  if (status !== 0) throw new Error(errors);
  return output;
}

const recorder = recordSql(runOnClickHouse);
const replay = live ? null : replaySql((await Bun.file(recordingsFile).json()) as Recording[]);

const store: StoreReader = async function* (sql, params, decode) {
  const bound = Object.entries(params).map(([name, value]) => [name, literal(value)] as const);
  const ndjson = replay ? replay.read(sql, bound) : await recorder.read(sql, bound);
  for (const line of ndjson.trim().split("\n")) if (line) yield decode(JSON.parse(line));
};

let registered = 0;
let passed = 0;
function sqlTest(name: string, body: () => Promise<void>) {
  registered++;
  test(name, async () => {
    await body();
    passed++;
  }, 45_000);
}

afterAll(async () => {
  if (passed !== registered) return;
  if (replay) replay.assertUsed();
  else if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL === "1") {
    await Bun.write(recordingsFile, `${JSON.stringify(recorder.recordings(), null, 2)}\n`);
  }
});

// The fake mirror puts the change at commit 10 of 12 on main; "d…" and `earlier` hold only 9.
const context: EvidenceContext = {
  dispatchOrigin: "https://dispatch.example",
  mirror: (_repository, _change, heads) => ({
    branch: "main",
    length: 12,
    bytes: 1_048_576,
    fetchedAt: Date.parse("2026-01-02T00:30:00Z"),
    error: null,
    changeDepth: 10,
    changeChecked: false,
    heads: new Map(
      heads.map((head) => [
        head,
        {
          contained: head === withoutChange || head === earlier ? 9 : 10,
          checked: 12,
          current: true,
          present: true,
          holdsChange: false,
        },
      ])
    ),
  }),
};

sqlTest(
  "ClickHouse groups exact repository, path, trigger and head branch by run attempt before the cutoff",
  async () => {
    const evidence = await readEvidence(store, input, new AbortController().signal, context);
    expect(evidence.destination).toMatchObject({
      state: "observed",
      revision,
      at: "2026-01-02T00:00:05.000Z",
    });
    expect(evidence.baseline).toEqual({ total: 1, failed: 0, samples: [2000] });
    expect(evidence.containment).toEqual({ contains: 3, lacks: 1, unknown: 0 });
    expect(evidence.comparison.total).toBe(3);
    expect(evidence.comparison.failed).toBe(0);
    expect(evidence.comparison.samples.toSorted((a, b) => a - b)).toEqual([1000, 3000]);
  }
);

sqlTest(
  "a pull request run counts by its base and creation time, and the change's own runs leave the baseline",
  async () => {
    const evidence = await readEvidence(
      store,
      { ...input, number: 24, workflowEvent: "pull_request", workflowBranch: undefined },
      new AbortController().signal,
      context
    );
    expect(evidence.baseline).toEqual({ total: 1, failed: 0, samples: [6000] });
    // 00:04 is inside the five minutes (unknown), 00:05 and 00:06 count, and the re-run of a
    // run created at 23:00 lacks the change even though it started at 00:10.
    expect(evidence.containment).toEqual({ contains: 2, lacks: 1, unknown: 1 });
    expect(evidence.comparison.total).toBe(2);
    expect(evidence.comparison.samples.toSorted((a, b) => a - b)).toEqual([1000, 8000]);
  }
);

sqlTest("a window the store was not capturing has an unknown population", async () => {
  const evidence = await readEvidence(
    store,
    { ...input, baseline: { from: "2025-12-30T00:00:00Z", to: "2026-01-02T00:00:00Z" } },
    new AbortController().signal,
    context
  );
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison.total).toBe(3);
});

sqlTest(
  "a gap in the selected workflow's receipts stays a gap when another repository ran meanwhile",
  async () => {
    const evidence = await readEvidence(
      store,
      { ...input, workflow: sparse, destinationWorkflow: workflow },
      new AbortController().signal,
      context
    );
    expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
    expect(evidence.coverage[1]?.detail).toContain(
      "The longest gap between this workflow's captured runs, edges included, is 19 hours."
    );
  }
);

sqlTest("only a success at the named GitHub environment can verify deployment", async () => {
  const evidence = await readEvidence(
    store,
    { ...input, changeKind: "deploy", destination: "production", metric: "ci-wait" },
    new AbortController().signal,
    context
  );
  expect(evidence.destination).toMatchObject({
    state: "observed",
    revision,
    at: "2026-01-02T00:00:03.000Z",
    href: "https://api.github.com/repos/example/project/deployments/5/statuses/12",
  });
});

sqlTest(
  "Dispatch proves a deployed revision only for the named program, repository and cutoff",
  async () => {
    const signal = new AbortController().signal;
    const options = {
      ...input,
      changeKind: "deploy",
      destination: "program:api",
      metric: "ci-wait",
    } as const;
    const evidence = await readEvidence(store, options, signal, context);
    expect(evidence.destination).toMatchObject({
      state: "observed",
      revision,
      at: "2026-01-02T00:00:06.000Z",
      href: "https://example.org/deploy/5",
    });
    const early = await readEvidence(
      store,
      { ...options, cutoff: "2026-01-02T00:00:08Z" },
      signal,
      context
    );
    expect(early.destination.state).toBe("unknown");
  }
);

sqlTest(
  "a merge lookup finds the merge receipt and only the push workflows on its revision and base",
  async () => {
    const signal = new AbortController().signal;
    const cutoff = Date.parse(input.cutoff);
    expect(await readMerge(store, "example/project", 24, cutoff, signal)).toEqual({
      number: 24,
      revision,
      mergedAt: "2026-01-02T00:00:00.000Z",
      base: "main",
      href: "https://github.com/example/project/pull/24",
      workflows: [
        {
          path: workflow,
          at: "2026-01-02T00:00:05.000Z",
          href: "https://github.com/example/project/actions/runs/2",
        },
      ],
    });
    expect(await readMerge(store, "example/project", 25, cutoff, signal)).toBeNull();
    expect(await readMerge(store, "example/project", 26, cutoff, signal)).toBeNull();
  }
);

sqlTest(
  "a merged pull request's receipts give its revision, its record and an open one stays open",
  async () => {
    const evidence = await readEvidence(
      store,
      {
        ...input,
        number: 24,
        criteria: {
          ...input.criteria,
          sourceKind: "change-record",
          source: "https://dispatch.example/issues/DEMO-24/spec",
        },
      },
      new AbortController().signal,
      { ...context, changeNumbers: [24, 25] }
    );
    expect(evidence.changes).toEqual([
      {
        number: 24,
        state: "merged",
        at: "2026-01-02T00:00:00.000Z",
        revision,
        href: "https://github.com/example/project/pull/24",
      },
      {
        number: 25,
        state: "open",
        at: null,
        revision: null,
        href: "https://github.com/example/project/pull/25",
      },
    ]);
    expect(evidence.destination.state).toBe("observed");
    expect(evidence.criteriaRecord).toEqual({
      verified: true,
      detail: "Pull request #24 names DEMO-24.",
    });
  }
);

// A refresh's first read of the slice of `example/slice`, and a later one of what the store wrote
// from 12:10 until 12:30.
const sliceRead: SliceRead = {
  since: 0,
  to: Date.parse("2026-01-05T12:00:00Z"),
  recentFrom: Date.parse("2026-01-05T00:00:00Z"),
  windows: [{ from: Date.parse("2026-01-04T00:00:00Z"), to: Date.parse("2026-01-04T12:00:00Z") }],
};
const laterRead: SliceRead = {
  ...sliceRead,
  since: Date.parse("2026-01-05T12:10:00Z"),
  to: Date.parse("2026-01-05T12:30:00Z"),
};
const sliceRow = (revision: string, at: string, windowed = false) => ({
  repository: "example/slice",
  revision,
  received: Date.parse(at),
  windowed,
});
const receipt = (fact: string, revision: string, at: string, windowed = false) => ({
  ...sliceRow(revision, at, windowed),
  fact,
});

sqlTest(
  "the refresh reads one winning run receipt per touched attempt and the newest stored copy of each push delivery",
  async () => {
    const signal = new AbortController().signal;
    const repositories = ["example/slice"];
    const full = await readRunHeads(store, repositories, sliceRead, signal);
    expect(full.toSorted((a, b) => a.run.localeCompare(b.run))).toEqual([
      { ...sliceRow(sliced(1), "2026-01-05T10:00:00Z"), run: "900", attempt: 1 },
      { ...sliceRow(sliced(1), "2026-01-05T11:00:00Z"), run: "901", attempt: 1 },
      { ...sliceRow(sliced(2), "2026-01-04T08:00:00Z", true), run: "902", attempt: 1 },
    ]);
    const changed = await readRunHeads(store, repositories, laterRead, signal);
    expect(changed.toSorted((a, b) => a.run.localeCompare(b.run))).toEqual([
      { ...sliceRow(sliced(13), "2026-01-05T12:13:00Z"), run: "900", attempt: 2 },
      { ...sliceRow(sliced(3), "2026-01-03T08:00:00Z"), run: "903", attempt: 1 },
      { ...sliceRow(sliced(4), "2026-01-05T11:50:00Z"), run: "904", attempt: 1 },
    ]);
    const pushes = await readHeads(store, repositories, sliceRead, signal);
    expect(pushes.toSorted((a, b) => a.fact.localeCompare(b.fact))).toEqual([
      receipt("push-90", sliced(5), "2026-01-05T10:30:00Z"),
      receipt("push-91", "0".repeat(40), "2026-01-05T10:40:00Z"),
      receipt("push-92", sliced(1), "2026-01-05T11:30:00Z"),
      receipt("push-93", sliced(15), "2026-01-05T11:40:00Z"),
    ]);
    expect(await readHeads(store, repositories, laterRead, signal)).toEqual([]);
    expect(await readRunHeads(store, ["example/project"], sliceRead, signal)).toEqual([]);
  }
);

sqlTest(
  "a gap in the measured branch stays a gap when another branch's runs of the workflow fill it",
  async () => {
    const measured = await readEvidence(
      store,
      { ...input, workflow: branches, destinationWorkflow: workflow },
      new AbortController().signal,
      context
    );
    expect(measured.baseline).toEqual({ total: null, failed: null, samples: [] });
    expect(measured.coverage[1]?.detail).toContain(
      "The longest gap between this workflow's captured runs, edges included, is 8 hours."
    );
    // Control: measuring every branch takes the other branch's runs into the population, and
    // then they rightly close the gap.
    const everyBranch = await readEvidence(
      store,
      { ...input, workflow: branches, workflowBranch: undefined, destinationWorkflow: workflow },
      new AbortController().signal,
      context
    );
    expect(everyBranch.baseline.total).toBe(6);
  }
);

sqlTest(
  "a pull request retargeted before the merge cannot be placed by the base it has at the cutoff",
  async () => {
    const evidence = await readEvidence(
      store,
      {
        ...input,
        number: 24,
        workflow: retarget,
        workflowEvent: "pull_request",
        workflowBranch: undefined,
        destinationWorkflow: workflow,
        baseline: { from: "2026-01-01T18:00:00Z", to: "2026-01-02T00:00:00Z" },
        comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-02T06:00:00Z" },
        cutoff: "2026-01-02T08:00:00Z",
      },
      new AbortController().signal,
      context
    );
    // #40's two runs named release, then main: unknown. #41 always named main: counted.
    expect(evidence.containment).toEqual({ contains: 1, lacks: 0, unknown: 2 });
    expect(evidence.baseline.total).toBe(2);
  }
);

sqlTest(
  "a pull request run counts while every push to its base holds the change, and never with a missing base",
  async () => {
    const asked: string[] = [];
    const evidence = await readEvidence(
      store,
      {
        ...input,
        number: 24,
        workflow: bases,
        workflowEvent: "pull_request",
        workflowBranch: undefined,
        destinationWorkflow: workflow,
        baseline: { from: "2026-01-01T18:00:00Z", to: "2026-01-02T00:00:00Z" },
        comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-02T06:00:00Z" },
        cutoff: "2026-01-02T08:00:00Z",
      },
      new AbortController().signal,
      {
        ...context,
        mirror: (repository, change, heads) => {
          asked.push(...heads);
          return context.mirror(repository, change, heads);
        },
      }
    );
    // #43's runs at 01:30 and 02:03 come before stable held the change for five minutes, the one
    // at 02:10 after, and those at 03:08 and 04:30 after stable was pushed back without it at
    // 03:00 (delivered at 03:20; a workflow run of the holding revision at 03:30 is not a push);
    // #42's two runs have a delivery without a base.
    expect(evidence.containment).toEqual({ contains: 1, lacks: 0, unknown: 6 });
    expect(evidence.comparison.total).toBe(1);
    // The pushes read are stable's own, by the cutoff, in this repository.
    expect(asked).toContain(holder);
    expect(asked.filter((head) => notRead.includes(head as (typeof notRead)[number]))).toEqual([]);
  }
);

// Reads a round-7 case: the comparison runs from 00:01 to 01:00, the cutoff is at 02:00, and the
// mirror's tips, if any are given, come from a fetch that began at 01:00 and ended 30 s later.
async function readCase(path: string, tips: [string, string][] = []) {
  const pushes: Record<string, unknown>[] = [];
  const watched: StoreReader = async function* (sql, params, decode, signal) {
    const keep = sql.includes("change-effect: branch-pushes");
    for await (const row of store(sql, params, decode, signal)) {
      if (keep) pushes.push(row as Record<string, unknown>);
      yield row;
    }
  };
  const evidence = await readEvidence(
    watched,
    {
      ...input,
      number: 24,
      workflow: path,
      workflowEvent: "pull_request",
      workflowBranch: undefined,
      destinationWorkflow: workflow,
      baseline: { from: "2026-01-01T18:00:00Z", to: "2026-01-02T00:00:00Z" },
      comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-02T01:00:00Z" },
      cutoff: "2026-01-02T02:00:00Z",
    },
    new AbortController().signal,
    {
      ...context,
      mirror: (repository, change, heads, branches) => {
        const view = context.mirror(repository, change, heads, branches);
        return (
          view && {
            ...view,
            tipsAt: Date.parse("2026-01-02T01:00:00Z"),
            fetchedAt: Date.parse("2026-01-02T01:00:30Z"),
            tips: new Map(tips),
          }
        );
      },
    }
  );
  return { containment: evidence.containment, pushes };
}

sqlTest(
  "a push back received after the comparison window but by the cutoff stops placement",
  async () => {
    // `late` holds the change from 00:30; its push back at 00:45 reached the store at 01:05.
    // #44's run at 00:40 is before it and its run at 00:55 after it.
    const { containment, pushes } = await readCase(late, [["late", holder]]);
    expect(containment).toEqual({ contains: 1, lacks: 0, unknown: 1 });
    expect(pushes.filter((row) => row.branch === "late")).toHaveLength(2);
  }
);

sqlTest("a delivery received after the cutoff is ignored, so the state stays open", async () => {
  // `after-cutoff` holds the change from 00:30; its push back at 01:30 reached the store at 02:10,
  // after the 02:00 cutoff. #45's run at 00:50 cannot be placed: no evidence closes the state.
  const { containment, pushes } = await readCase(afterCutoff);
  expect(containment).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(pushes.filter((row) => row.branch === "after-cutoff")).toHaveLength(1);
});

sqlTest(
  "distinct deliveries are distinct rows, so two untimed resets with the same revisions both count",
  async () => {
    // `twin`: a push at 00:10 stored twice under one delivery id, an untimed reset at 00:20, a
    // timed restoration at 00:30, and a second untimed reset at 00:40 with the same revisions.
    // #46's run at 00:55 cannot be placed.
    const { containment, pushes } = await readCase(twin, [["twin", holder]]);
    expect(containment).toEqual({ contains: 0, lacks: 0, unknown: 1 });
    expect(pushes.filter((row) => row.branch === "twin")).toHaveLength(4);
    // The two without a push time are marked, and placed at their receipt.
    expect(
      pushes
        .filter((row) => row.branch === "twin" && row.untimed)
        .map((row) => new Date(Number(row.at)).toISOString())
    ).toEqual(["2026-01-02T00:20:00.000Z", "2026-01-02T00:40:00.000Z"]);
  }
);

sqlTest(
  "a delivery whose stored copies disagree closes nothing, in either order; agreeing copies count once",
  async () => {
    // Each `split` branch holds the change from 00:10 and a run of its pull request is at 00:30;
    // only the push at 00:50 can close the holding state.
    // On `split-ref` the copies agree except that one names another branch.
    for (const [path, branch] of [
      [splitAb, "split-ab"],
      [splitBa, "split-ba"],
      [splitRef, "split-ref"],
    ] as const) {
      const { containment, pushes } = await readCase(path);
      expect(containment).toEqual({ contains: 0, lacks: 0, unknown: 1 });
      expect(pushes.filter((row) => row.conflict).map((row) => row.branch)).toEqual([branch]);
    }
    // Control: copies that agree are one delivery, and it closes the state.
    const same = await readCase(splitSame);
    expect(same.containment).toEqual({ contains: 1, lacks: 0, unknown: 0 });
    expect(
      same.pushes
        .filter((row) => row.branch === "split-same")
        .map((row) => [row.after, row.conflict])
    ).toEqual([
      [holder, false],
      [earlier, false],
    ]);
  }
);

sqlTest("a mirror tip closes a branch's last state only when it matches", async () => {
  // `tipped` holds the change from 00:20 and has no later push; #47's run is at 00:45.
  const runs = async (tips: [string, string][]) => (await readCase(tipped, tips)).containment;
  expect(await runs([["tipped", holder]])).toEqual({ contains: 1, lacks: 0, unknown: 0 });
  expect(await runs([["tipped", earlier]])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(await runs([])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
});

sqlTest(
  "the refresh reads the newest stored copy of each closed pull request written within its read, with its merge revision",
  async () => {
    const signal = new AbortController().signal;
    // #60 merged at 09:00 and #61 in the case window; #62 closed unmerged and names no revision;
    // #63 was written after the cutoff; the newer copy of #64 names its revision.
    expect(
      (await readTargets(store, ["example/slice"], sliceRead, signal)).toSorted((a, b) =>
        a.fact.localeCompare(b.fact)
      )
    ).toEqual([
      receipt("slice-60", sliced(7), "2026-01-05T09:00:00Z"),
      receipt("slice-61", sliced(8), "2026-01-04T06:00:00Z", true),
      receipt("slice-62", "", "2026-01-05T10:50:00Z"),
      receipt("slice-64", sliced(17), "2026-01-05T11:45:00Z"),
    ]);
    // The later read takes #63, written at its start.
    expect(await readTargets(store, ["example/slice"], laterRead, signal)).toEqual([
      receipt("slice-63", sliced(10), "2026-01-05T11:55:00Z"),
    ]);
    // #24 merged at 00:00:01; #26's merge was written after the cutoff.
    const merges = await readTargets(
      store,
      ["example/project", "example/other"],
      {
        since: 0,
        to: Date.parse("2026-01-03T00:00:00Z"),
        recentFrom: Date.parse("2026-01-01T00:00:00Z"),
        windows: [],
      },
      signal
    );
    expect(merges).toEqual([
      {
        repository: "example/project",
        fact: "pr-24-closed",
        revision,
        received: Date.parse("2026-01-02T00:00:01Z"),
        windowed: false,
      },
    ]);
  }
);
