import { type Experiment, experimentSchema } from "../../../../server/surfaces/experiment/contract";

export const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
} as const;
export type SourceName = keyof typeof reasons;
export const sourceNames = Object.keys(reasons) as SourceName[];
export const hour = 3_600_000;
export const mergesNotRead = "the merge facts were never read";
export const coverageDetail = "the classifier has not read some sessions of box-1";
export const repo = "acme/linux-exp-wren-one";
export const repositoryId = 731104;
export const runKey = "wren-one";

export const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
export const sha = (digit: string) => digit.repeat(40);
export const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };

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
  unregisteredGrade = null,
  commits = [],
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
  unregisteredGrade?: string | null;
  commits?: Experiment["delivered"]["commits"];
} = {}) {
  const proofs = noProofs ? 0 : 9;
  const countsKnown = !kindsUnknown && !mergesUnknown;
  const costed = toolsState === "costed";
  const kindsReason = "the store holds no changed files of these merges";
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
      repositories: [
        {
          repo,
          before: null,
          grades: [
            {
              commit: "a1b2c3d4e5",
              pushedAt: "2026-12-22T10:00:00.000Z",
              gradedAt: "2026-12-22T11:00:00.000Z",
              ...(unregisteredGrade === null
                ? { functions: 117, proofs: 120, links: 118, points: 9, reason: null }
                : {
                    functions: null,
                    proofs: null,
                    links: null,
                    points: null,
                    reason: unregisteredGrade,
                  }),
            },
          ],
          added: {
            functions: unregisteredGrade === null ? 4 : null,
            points: unregisteredGrade === null ? 1 : null,
            from: "2026-12-20T00:00:00.000Z",
            through: "2026-12-22T10:00:00.000Z",
            coversWindow: true,
          },
        },
      ],
      functionsAdded: unregisteredGrade === null ? 4 : null,
      pointsAdded: unregisteredGrade === null ? 1 : null,
      coversWindow: true,
      reason:
        unregisteredGrade === null ? null : `the registry does not vouch: ${unregisteredGrade}`,
    },
    delivered: mergesUnknown
      ? {
          rule: "A merge adds a proof when a proof declaration loses placeholders or a new one has none.",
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
          rule: "A merge adds a proof when a proof declaration loses placeholders or a new one has none.",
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
              changedPaths:
                kindsUnknown || noProofs ? null : [{ path: "Wren/Read/Facts.lean", reason: null }],
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 42,
              sha: sha("b"),
              mergedAt: "2026-12-21T12:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "proofChange",
              changedPaths: kindsUnknown ? null : [{ path: "Wren/Write/Facts.lean", reason: null }],
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 43,
              sha: sha("d"),
              mergedAt: "2026-12-21T15:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "other",
              changedPaths: null,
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
            issueKey: "LINUX-1",
            title: "Prove wren_read",
            workMs: 3_600_000,
            parts: null,
            usd: 12.5,
            tools: [{ class: "bash", ms: 600_000 }],
          },
        ],
        usd: 48,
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
              usdReason: costed
                ? null
                : toolsState === "partial"
                  ? "tool time and model cost are read only in part, from 23 Dec, 03:00 UTC to 25 Dec, 18:00 UTC"
                  : "tool time and model cost are not read yet for this window",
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
            classes: [{ class: "bash", ms: 600_000, calls: 120, byRole: { prover: 600_000 } }],
          }
        : toolsState === "partial"
          ? {
              state: "partial",
              from: "2026-12-23T03:00:00.000Z",
              through: "2026-12-25T18:00:00.000Z",
            }
          : { state: "notRead", hosts: unreadHosts },
    cost: costed ? { usd: 54, unpriced: 0, uncosted: 0 } : null,
    others: costed
      ? { hosts: ["box-1"], sessions: 2, usd: 6, tools: [{ class: "bash", ms: 60_000 }] }
      : null,
    sources: {
      sessions: { observedAt: ago(2), reason: reasons.sessions },
      calls: { observedAt: ago(2), reason: reasons.calls },
      merges: { observedAt: ago(2), reason: reasons.merges },
      grades: { observedAt: ago(2), reason: reasons.grades },
    },
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  };
  if (old) experiment.sources[old].observedAt = ago(190);
  if (neverRead) experiment.sources[neverRead].observedAt = null;
  return experimentSchema.parse(experiment);
}
