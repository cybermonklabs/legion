import type { Sources } from "../server/sources/types";
import type { Selection } from "../shared/contract";
import { workTimeClassification } from "../shared/timeline";

/** Prefix of the fixture's readiness line consumed by Playwright. */
export const browserOriginPrefix = "Activity browser origin: ";

const experimentId = "demo-experiment";

/** Selection with a summary link to Experiment on the Overview. */
export const experimentScope = {
  kind: "experiments",
  ids: [experimentId],
} satisfies Selection["scope"];

/** All browser fixture sessions belong to this project. */
export const projectScope = { kind: "project", project: "DEMO" } satisfies Selection["scope"];

/** One session with activity in two buckets and membership in one issue and one experiment. */
export function browserSources(_from: number, to: number): Sources {
  const hour = 3_600_000;
  const session = { host: "fixture-host", sessionId: "demo-session" };
  const record = {
    ...session,
    title: "Demo session",
    role: "worker",
    startedAt: to - 3 * hour,
    endedAt: to - hour,
  };
  const issueKey = "DEMO-1";
  const revision = "1";
  return {
    experimentHosts: { modern: session.host, legacy: null },
    async *issues() {
      yield {
        key: issueKey,
        project: projectScope.project,
        title: "Demo issue",
        status: "in_progress",
        ancestors: [],
      };
    },
    async *memberships() {
      yield { ...record, issueKey, evidence: ["title"] };
    },
    async *experiments() {
      yield { ...record, experimentId, evidence: "experiment_path" };
    },
    async *intervalRevisions() {
      yield { ...session, revision, certified: true };
    },
    async *activity() {
      yield { ...session, at: record.startedAt, count: 1 };
      yield { ...session, at: record.endedAt - 1, count: 1 };
    },
    async *intervals() {
      const bounds = { from: record.startedAt, to: record.endedAt };
      yield {
        ...session,
        classified: bounds,
        intervals: [
          {
            ...bounds,
            state: "model",
            classifier: workTimeClassification.classifierVersion,
            revision,
          },
        ],
      };
    },
    async *markers() {},
    async coverage() {
      return ["transcripts", "intervals"].map((source) => ({
        source,
        host: session.host,
        through: to,
        state: "complete",
        detail: null,
      }));
    },
    async transcript() {
      return [];
    },
  };
}
