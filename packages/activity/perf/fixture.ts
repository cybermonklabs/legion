import { cutGuardStatements, cutHostsSql } from "../server/sources/cut-guard";
import type { StoreReader } from "../server/sources/store";
import type { SessionKey, Sources } from "../server/sources/types";
import { visibleRepositoriesSql } from "../server/sources/visibility";
import { gradesSql } from "../server/surfaces/experiment/grades";
import { costHoursSql, hostLoadsSql, toolHoursSql } from "../server/surfaces/experiment/storage";
import { dispatch, epoch, sourceReader } from "../server/surfaces/overview/checkin/fixture";
import { checkinHistorySql, checkinWindowSql } from "../server/surfaces/overview/checkin/storage";
import { currentDeploysSql, mergeCommitsSql } from "../server/surfaces/overview/deploys";
import {
  workCommentsSql,
  workLivesKeyedSql,
  workLivesSql,
  workSnapshotsSql,
} from "../server/surfaces/overview/work/source";
import { queries as pullQueries } from "../server/surfaces/pulls/source";
import { credit } from "../server/surfaces/pulls/sql-fixture-store";
import { workTimeClassification } from "../shared/timeline";

const hour = 3_600_000;
const hosts = ["fixture-east", "fixture-west"] as const;
// The large project: sessions spread over its issues by `n % issueCount`, so the first
// `sessionCount % issueCount` issues hold one session more than the rest. Made-up sizes.
export const issueCount = 171;
export const sessionCount = 25_600;
export const outsiderCount = 8_192;
const issueKey = (n: number) => `PERF-${1000 + (n % issueCount)}`;
const outsiderKey = (n: number) => (n === 0 ? "DEMO-999998" : `DEMO-${n}`);
const revision = "1";
// Each session has one certified interval of model work that the current classifier counts as work.
const work = { state: "model", classifier: workTimeClassification.classifierVersion, revision };
export const intervalMs = 1_000;

function session(n: number): SessionKey {
  return { host: n % 2 === 0 ? hosts[0] : hosts[1], sessionId: `session-${Math.floor(n / 2)}` };
}

function outsider(n: number): SessionKey {
  return { host: hosts[0], sessionId: `outsider-${n}` };
}

function* sessions() {
  for (let n = 0; n < sessionCount; n++) yield session(n);
  for (let n = 0; n < outsiderCount; n++) yield outsider(n);
}

export function fixtureSources(from: number, to: number): Sources {
  const activityAt = (n: number) => from + (n % 168) * hour + 10 * 60_000;
  const outsiderAt = to - 2 * hour;
  return {
    async *issues() {
      for (let n = 0; n < issueCount; n++) {
        yield {
          key: issueKey(n),
          project: "PERF",
          title: `Fixture issue ${n + 1}`,
          status: "in_progress",
          ancestors: [],
        };
      }
      for (let n = 0; n < outsiderCount; n++) {
        yield {
          key: outsiderKey(n),
          project: "DEMO",
          title: `Outside project ${n + 1}`,
          status: null,
          ancestors: [],
        };
      }
    },
    async *memberships() {
      for (let n = 0; n < sessionCount; n++) {
        const at = activityAt(n);
        yield {
          ...session(n),
          issueKey: issueKey(n),
          title: `Fixture run ${n + 1}`,
          role: "worker",
          startedAt: at,
          endedAt: at + intervalMs,
          evidence: ["title"],
        };
      }
      // One host-qualified session belongs to two issues but counts once for the project.
      yield {
        ...session(0),
        issueKey: issueKey(1),
        title: "Fixture run 1",
        role: "worker",
        startedAt: activityAt(0),
        endedAt: activityAt(0) + intervalMs,
        evidence: ["claim"],
      };
      for (let n = 0; n < outsiderCount; n++) {
        yield {
          ...outsider(n),
          issueKey: outsiderKey(n),
          title: `Outside run ${n + 1}`,
          role: "worker",
          startedAt: outsiderAt,
          endedAt: outsiderAt + intervalMs,
          evidence: ["title"],
        };
      }
    },
    async *intervalRevisions() {
      for (const key of sessions()) yield { ...key, revision, certified: true };
    },
    async *activity() {
      for (let n = 0; n < sessionCount; n++) yield { ...session(n), at: activityAt(n), count: 1 };
      // Two events from one session in one bucket still count as one active session.
      yield { ...session(0), at: activityAt(0) + 1, count: 2 };
      for (let n = 0; n < outsiderCount; n++) yield { ...outsider(n), at: outsiderAt, count: 1 };
    },
    async *intervals() {
      for (let n = 0; n < sessionCount; n++) {
        const from = activityAt(n);
        const to = from + intervalMs;
        yield { ...session(n), classified: { from, to }, intervals: [{ from, to, ...work }] };
      }
      for (let n = 0; n < outsiderCount; n++) {
        const to = outsiderAt + intervalMs;
        yield {
          ...outsider(n),
          classified: { from: outsiderAt, to },
          intervals: [{ from: outsiderAt, to, ...work }],
        };
      }
    },
    async *markers() {},
    async coverage() {
      return hosts.flatMap((host) =>
        ["transcripts", "intervals"].map((source) => ({
          source,
          host,
          through: to,
          state: "complete" as const,
          detail: null,
        }))
      );
    },
    async transcript() {
      throw new Error("A Timeline summary must not fetch live transcripts");
    },
  };
}

/** The bounded store answers used to publish the preview fixture's surface tables. */
export function fixtureStore(from: number, to: number): StoreReader {
  const key = issueKey(0);
  const at = from + hour;
  const checkin = sourceReader([
    dispatch(
      "1",
      "issue.created",
      at - epoch,
      { title: "Fixture issue 1", status: "in_progress" },
      { issueKey: key }
    ),
  ]);
  const pull = credit(1, { issue: key });
  const emptyQueries = [
    workCommentsSql,
    workLivesSql,
    workLivesKeyedSql,
    mergeCommitsSql,
    visibleRepositoriesSql,
    pullQueries.changed,
    ...Object.values(pullQueries.partition),
    ...Object.values(pullQueries.listed),
    toolHoursSql,
    costHoursSql(false),
    costHoursSql(true),
    gradesSql,
    ...cutGuardStatements,
  ];
  const store: StoreReader = async function* (sql, params, decode, signal) {
    signal.throwIfAborted();
    if (sql === cutHostsSql) {
      // Each requested host has one load committed an hour before the cut and none open, so the
      // cut guard finds a baseline, and the same one when it checks again after the read.
      for (const host of (params as { hosts: readonly string[] }).hosts) {
        yield decode({
          host,
          state: "committed",
          loads: 1,
          batch: 1,
          at: to - hour,
          block: 1,
          hash: "1",
        });
      }
    } else if (sql === hostLoadsSql) {
      // The same single load, committed, before and after the Experiment read.
      for (const host of (params as { hosts: readonly string[] }).hosts) {
        yield decode({ host, starts: "1", latest: "1", open: 0 });
      }
    } else if (sql === checkinHistorySql || sql === checkinWindowSql) {
      yield* checkin(sql, params, decode, signal);
    } else if (sql === workSnapshotsSql) {
      yield decode({
        key,
        event: "1",
        at,
        observedAt: at + 1,
        project: "PERF",
        type: "issue.created",
        title: "Fixture issue 1",
        status: "in_progress",
        owner: null,
        priority: null,
        resolvedPriority: null,
        claimed: false,
        ancestors: [],
        blockers: [],
        labels: [],
      });
    } else if (sql === pullQueries.credits) {
      yield decode({
        repo: pull.repo,
        number: pull.number,
        issueKey: pull.issue,
        project: "PERF",
        terminal: null,
        terminalAt: null,
      });
    } else if (sql === pullQueries.newest || sql === pullQueries.newestListed) {
      yield decode({ repo: pull.repo, number: pull.number, newest: null });
    } else if (sql === currentDeploysSql) {
      yield decode({
        repo: pull.repo,
        program: "preview",
        commit: "a".repeat(40),
        deployedAt: to - hour,
      });
    } else if (!emptyQueries.includes(sql)) {
      throw new Error(`Unexpected preview fixture store query: ${sql}`);
    }
  };
  return store;
}
