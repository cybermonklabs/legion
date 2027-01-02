import type { SessionKey, Sources } from "../server/sources/types";
import { workTimeClassification } from "../shared/timeline";

const hour = 3_600_000;
const hosts = ["fixture-east", "fixture-west"] as const;
const issueCount = 169;
const sessionCount = 25_583;
const outsiderCount = 8_192;
const issueKey = (n: number) => `LINUX-${1000 + (n % issueCount)}`;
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
          project: "LINUX",
          title: `Kernel experiment ${n + 1}`,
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
          title: `Kernel run ${n + 1}`,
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
        title: "Kernel run 1",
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
      return [
        {
          source: "memberships",
          host: null,
          through: to,
          completeThrough: to,
          state: "complete",
          detail: null,
        },
        ...hosts.flatMap((host) =>
          ["transcripts", "intervals"].map((source) => ({
            source,
            host,
            through: to,
            state: "complete" as const,
            detail: null,
          }))
        ),
      ];
    },
    async transcript() {
      throw new Error("A Timeline summary must not fetch live transcripts");
    },
  };
}
