import caseFile from "../../../../server/sources/mlflow-record-cases.json";
import { type Experiment, experimentSchema } from "../../../../server/surfaces/experiment/contract";

export const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
  record: "the record read did not finish",
} as const;
export type SourceName = keyof typeof reasons;
export const sourceNames = Object.keys(reasons) as SourceName[];
export const hour = 3_600_000;
export const mergesNotRead = "the merge facts were never read";
export const coverageDetail = "the classifier has not read some sessions of box-1";
export const repo = "acme/linux-exp-wren-one";
export const repositoryId = 731104;
export const runKey = "wren-one";
export const recordRunId = "5e0b7c3d9a1f42d8b6c0e7a9d3f15b84";
export const recordRunName = "Wren one";
export const recordRepository = "fixture-orchard/pear-lab";
export const recordNoReading = "the fixture's run holds no reading in this window";
/** The record's six metrics, from the shared cases' expected record, not from the page's code. */
export const recordMetricKeys = experimentSchema.shape.record.shape.metrics.parse(
  caseFile.cases[0]?.record.metrics
);

export const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
export const sha = (digit: string) => digit.repeat(40);
const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
export const gradesUnavailable = "the scoped grade read is not available to this fixture";
export const callsNotRead = "the call archive has no window answer for fixture batch 61";
export const callsPartial = "the call archive covers 23 Dec, 03:00 UTC to 25 Dec, 18:00 UTC";

export function fixture({
  old = null,
  neverRead = null,
  kindsUnknown = false,
  mergesUnknown = false,
  noRepository = false,
  noProofs = false,
  unmeasured = 0,
  perProof = null,
  toolsState = "costed",
  unreadHosts = [],
  commits = [],
  recordUnknown = false,
}: {
  old?: SourceName | null;
  neverRead?: SourceName | null;
  kindsUnknown?: boolean;
  mergesUnknown?: boolean;
  noRepository?: boolean;
  noProofs?: boolean;
  unmeasured?: number | null;
  perProof?: Partial<Experiment["perProof"]> | null;
  toolsState?: Experiment["tools"]["state"];
  unreadHosts?: string[];
  commits?: Experiment["delivered"]["commits"];
  recordUnknown?: boolean;
} = {}) {
  const proofs = noProofs ? 0 : 9;
  const countsKnown = !kindsUnknown && !mergesUnknown;
  const costed = toolsState === "costed";
  const callsReason = costed
    ? null
    : toolsState === "partial"
      ? callsPartial
      : unreadHosts.length > 0
        ? `the calls archive is missing an import for ${unreadHosts.join(", ")}`
        : callsNotRead;
  const kindsReason = "the store holds no changed files of these merges";
  const changedPaths = (path: string) =>
    kindsUnknown
      ? { changedPaths: null, changedPathsReason: "comparison_unavailable" as const }
      : { changedPaths: [{ path, reason: null }] };
  const experiment: Experiment = {
    receipt: {
      scope: { kind: "experiments", ids: ["wren-one"] },
      window,
      label: "wren-one experiment",
      generation: "7",
      publishedAt: ago(2),
      dataThrough: ago(2),
      ageLimitSeconds: 600,
      coverage: [
        { source: "transcripts", host: "box-1", through: null, state: "complete", detail: null },
        {
          source: "intervals",
          host: "box-1",
          through: null,
          state: "partial",
          detail: coverageDetail,
        },
      ],
      refreshError: null,
    },
    graded: {
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason: gradesUnavailable,
    },
    record: {
      metrics: recordMetricKeys,
      runs: [
        {
          experiment: "wren-one",
          runId: recordRunId,
          runName: recordRunName,
          repository: recordRepository,
          readings: recordUnknown
            ? []
            : [
                {
                  at: "2026-12-21T09:00:00.000Z",
                  step: 11,
                  values: { "checked.points": 0, "total.points": 12 },
                },
                {
                  at: "2026-12-21T12:00:00.000Z",
                  step: 17,
                  values: { "checked.built.proofs": 31, "total.functions": 480 },
                },
              ],
          reason: recordUnknown ? recordNoReading : null,
          version: recordUnknown ? null : "2026-12-21T12:00:00.000Z",
        },
      ],
      reason: recordUnknown ? recordNoReading : null,
    },
    delivered: mergesUnknown
      ? {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: noRepository ? [] : [{ repo, repositoryId, runKey }],
          merges: null,
          proofs: null,
          proofChanges: null,
          unknown: null,
          reason: mergesNotRead,
          days: [],
          pulls: [],
          commits: [],
        }
      : {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: [{ repo, repositoryId, runKey }],
          merges: 53,
          proofs: kindsUnknown ? null : proofs,
          proofChanges: kindsUnknown ? null : 4,
          unknown: kindsUnknown ? 53 : 0,
          reason: kindsUnknown ? kindsReason : null,
          days: [
            {
              day: "2026-12-21T00:00:00.000Z",
              merges: 5,
              proofs: kindsUnknown ? null : noProofs ? 0 : 2,
              proofChanges: kindsUnknown ? null : 1,
            },
          ],
          pulls: [
            {
              repo,
              repositoryId,
              runKey,
              number: 41,
              sha: sha("a"),
              mergedAt: "2026-12-21T09:00:00.000Z",
              kind: kindsUnknown ? "unknown" : noProofs ? "other" : "proof",
              ...changedPaths("Wren/Read/Proof.lean"),
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 42,
              sha: sha("b"),
              mergedAt: "2026-12-21T12:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "proofChange",
              ...changedPaths("Wren/Write/Proof.lean"),
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 43,
              sha: sha("d"),
              mergedAt: "2026-12-21T15:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "other",
              ...changedPaths("flake.lock"),
            },
          ],
          commits,
        },
    roles: [
      {
        role: "prover",
        sessions: 4,
        parts: {
          work: 22.5 * hour,
          waiting: 1_800_000,
          stalled: 0,
          interrupted: 0,
          outsideClassifier: 0,
          residualGap: 0,
          unknown: 0,
        },
        states: { model: 3_600_000, tool_work: 3_600_000 },
        top: [
          {
            host: "box-1",
            sessionId: "s-1",
            role: "prover",
            issueKey: "FIXTURE-1",
            title: "Prove wren_read",
            workMs: 3_600_000,
            parts: null,
            usd: 12.5,
            usdReason: null,
            workMsReason: null,
            tools: [{ class: "bash", ms: 600_000 }],
          },
        ],
        usd: 48,
        usdReason: null,
        workMsReason: null,
        unmeasured,
      },
    ],
    total: {
      sessions: 4,
      parts: {
        work: 22.5 * hour,
        waiting: 1_800_000,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      unmeasured,
      workMsReason: null,
    },
    perProof: {
      ...(countsKnown
        ? noProofs
          ? {
              workMs: null,
              workMsReason: "no delivered proof in the window",
              usd: null,
              usdReason: "no delivered proof in the window",
              proofs: 0,
            }
          : {
              workMs: 2.5 * hour,
              workMsReason: null,
              usd: costed ? 6 : null,
              usdReason: callsReason,
              proofs: 9,
            }
        : {
            workMs: null,
            workMsReason: mergesUnknown ? mergesNotRead : kindsReason,
            usd: null,
            usdReason: mergesUnknown ? mergesNotRead : kindsReason,
            proofs: null,
          }),
      ...perProof,
    },
    tools:
      toolsState === "costed"
        ? {
            state: "costed",
            from: window.from,
            through: window.to,
            classes: [{ class: "bash", ms: 600_000, calls: 120, byRole: { prover: 600_000 } }],
          }
        : toolsState === "partial"
          ? {
              state: "partial",
              from: "2026-12-23T03:00:00.000Z",
              through: "2026-12-25T18:00:00.000Z",
              reason: callsPartial,
            }
          : { state: "notRead", hosts: unreadHosts, reason: callsReason ?? callsNotRead },
    cost: costed
      ? { usd: 54, usdReason: null, unpriced: 0, uncosted: 0 }
      : { usd: null, usdReason: callsReason ?? callsNotRead, unpriced: null, uncosted: null },
    others: costed
      ? {
          hosts: ["box-1"],
          sessions: 2,
          usd: 6,
          usdReason: null,
          tools: [{ class: "bash", ms: 60_000 }],
        }
      : null,
    sources: {
      sessions: { observedAt: ago(2), reason: reasons.sessions },
      calls: { observedAt: ago(2), reason: reasons.calls },
      merges: { observedAt: ago(2), reason: reasons.merges },
      grades: { observedAt: ago(2), reason: reasons.grades },
      // The record's reason shows whenever it is set, so a fresh record here has none.
      record: {
        observedAt: ago(2),
        version: recordUnknown ? null : "2026-12-21T12:00:00.000Z",
        reason: old === "record" || neverRead === "record" ? reasons.record : null,
      },
    },
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  };
  if (old) experiment.sources[old].observedAt = ago(190);
  if (neverRead) experiment.sources[neverRead].observedAt = null;
  return experimentSchema.parse(experiment);
}
