import { describe, expect, test } from "bun:test";
import type { ReadModel } from "../../model";
import { withSelection } from "../../selection";
import { readPullHolds } from "./holds";
import { routes } from "./index";
import { detailOf, listOf } from "./route-fixture";
import { preparePulls } from "./schema";
import { queries } from "./source";
import { pullsWriter } from "./sql-fixture-store";

const repository = "example/cedar-tools";
const neighbor = "example/spruce-tools";
const number = 43;
const head = "ac8a77";
const earlierHead = "bc1240";
const checkId = "65081";
const stamp = (minute: number) =>
  Date.parse(`2026-03-08T10:${String(minute).padStart(2, "0")}:00Z`);
const iso = (minute: number) => new Date(stamp(minute)).toISOString();

const pull = { repo: repository, number };
const credit = { issueKey: "DEMO-2", project: "DEMO", terminal: null, terminalAt: null };
const credited = [pull, { ...pull, number: 44 }, { ...pull, repo: neighbor }];
const snapshot = {
  ...pull,
  kind: "pr",
  id: "cedar-opened",
  action: "opened",
  label: "Preserve seed order",
  outcome: "open",
  revision: head,
  reason: "",
  at: stamp(1),
  mergedAt: null,
  receivedAt: stamp(2),
  availableAt: stamp(2),
};
const review = {
  ...snapshot,
  kind: "review",
  id: "3271",
  action: "submitted",
  label: "orchard-reviewer",
  outcome: "approved",
  at: stamp(4),
  receivedAt: stamp(5),
  availableAt: stamp(5),
};
const run = {
  repo: repository,
  id: "6197",
  attempt: 1,
  label: "Seed verification",
  revision: head,
  outcome: "in_progress",
  at: stamp(6),
  start: stamp(6),
  receivedAt: stamp(7),
  linkedAt: null,
  pulls: [number],
};
const running = {
  repo: repository,
  id: checkId,
  runId: run.id,
  attempt: 1,
  label: "Validate seed order",
  revision: head,
  outcome: "in_progress",
  at: stamp(8),
  start: stamp(7),
  startedAt: stamp(8),
  completedAt: null as number | null,
  receivedAt: stamp(9),
  availableAt: stamp(10),
};
const completed = {
  ...running,
  outcome: "failure",
  completedAt: stamp(18),
  receivedAt: stamp(19),
  availableAt: stamp(38),
};
const check = {
  ...pull,
  id: checkId,
  label: "Validate seed order",
  revision: head,
  outcome: "",
  receivedAt: stamp(11),
  availableAt: stamp(12),
};
const corrected = {
  ...check,
  outcome: "failure",
  receivedAt: stamp(25),
  availableAt: stamp(27),
};

function fixture({
  jobs = [running],
  checks = [check],
  github = [snapshot],
  githubReview,
}: {
  jobs?: (typeof running)[];
  checks?: (typeof check)[];
  github?: (typeof snapshot)[];
  githubReview?: (url: string, options: RequestInit) => Promise<Response>;
} = {}) {
  let model: ReadModel | undefined;
  const writer = pullsWriter(
    () => (sql, params) => {
      const cutoff = Number(params.find(([name]) => name === "observedAt")?.[1]);
      const visibleChecks = checks.filter(({ availableAt }) => availableAt <= cutoff);
      const newestJobs = [...new Map(jobs.map((row) => [row.id, row])).values()];
      const newest = credited.map((key) => ({
        ...key,
        newest: Math.max(snapshot.receivedAt, ...github.map(({ receivedAt }) => receivedAt)),
      }));
      const answers = new Map<string, unknown[]>([
        [queries.credits, credited.map((key) => ({ ...key, ...credit }))],
        [queries.newest, newest],
        [
          queries.newestListed,
          newest.filter(({ repo, number }) => repo === pull.repo && number === pull.number),
        ],
        [queries.changed, [{ ...pull, kind: "pull" }]],
        [queries.listed.github, github],
        [queries.listed.runs, [run]],
        [queries.listed.checks, visibleChecks],
        [queries.listed.jobs, newestJobs],
      ]);
      const answer = answers.get(sql);
      if (!answer) throw new Error("The Pulls fixture has no rows for this query.");
      return answer.map((row) => JSON.stringify(row)).join("\n");
    },
    (deps) => {
      model = deps.model;
      return routes(deps);
    },
    { githubReview, reviewObservedAt: () => stamp(22) }
  );
  let generation = "";
  let end = 0;
  const get = (path: string, observed: number, params: Record<string, string> = {}) => {
    const query = new URLSearchParams({
      root: "DEMO-1",
      from: iso(0),
      to: iso(end),
      generation,
      observedAt: iso(observed),
      ...params,
    });
    return writer.fetch(
      new Request(`http://localhost/api/pulls${path}?${query}`, {
        headers: { "Tailscale-User-Login": "orchard@example.com" },
      })
    );
  };
  return {
    db: writer.db,
    close: writer.close,
    async publish(minute: number, windowEnd = minute, pullsFails = false) {
      end = windowEnd;
      const next = await writer.publish({
        state: "cedar",
        cut: { from: stamp(0), to: stamp(end), observedAt: stamp(minute) },
        pullsFails,
      });
      generation = next.id;
      return next;
    },
    detail(observed: number, view = "all", params: Record<string, string> = {}) {
      return get("/detail", observed, {
        repo: repository,
        number: String(number),
        view,
        ...params,
      }).then(detailOf);
    },
    list(observed: number) {
      return get("", observed).then(listOf);
    },
    hold(observed: number) {
      if (!model) throw new Error("The fixture did not register the read model.");
      return withSelection(
        model,
        {
          scope: { kind: "roots", roots: ["DEMO-1"] },
          window: { from: iso(0), to: iso(end) },
        },
        (read) =>
          readPullHolds(writer.db, read, { observedAt: stamp(observed) }).open.rows.find(
            (row) => row.repo === repository && row.number === number
          )?.hold ?? null
      );
    },
  };
}

describe("Pulls receipt facts", () => {
  test("reports a terminal job at its native completion with separate start, receipt and store write", async () => {
    const data = fixture({ jobs: [completed] });
    try {
      await data.publish(46);
      const detail = await data.detail(46, "findings");
      expect(detail.events).toMatchObject([
        {
          id: "job:65081",
          outcome: "failure",
          at: iso(18),
          startedAt: iso(8),
          receivedAt: iso(19),
          availableAt: iso(38),
        },
      ]);
    } finally {
      await data.close();
    }
  });

  test("a terminal job with no completion retains its verdict and leaves the completion unknown", async () => {
    const data = fixture({ jobs: [{ ...completed, completedAt: null }] });
    try {
      await data.publish(46);
      const { events, pull } = await data.detail(46, "findings");
      expect(events).toMatchObject([
        {
          id: "job:65081",
          outcome: "failure",
          at: null,
          startedAt: iso(8),
          receivedAt: iso(19),
          timeReason: expect.stringMatching(/completion/i),
        },
      ]);
      expect(pull.failedJobs).toBeNull();
    } finally {
      await data.close();
    }
  });

  test("a saved terminal job with a coalesced clock has no verified completion", async () => {
    const data = fixture({ jobs: [completed] });
    try {
      const generation = await data.publish(46);
      data.db.run("UPDATE pulls_newest_cut SET eligibility_version = 1");
      const saved = data.db.run(
        `UPDATE pulls_event SET timeline = ?, visible = received,
          started_at = NULL, available_at = NULL, unknown_until = NULL
        WHERE repo = ? AND number = ? AND id = 'job:65081'`,
        [stamp(8), repository, number]
      );
      expect(saved.changes).toBe(1);
      preparePulls(
        data.db,
        { generation: generation.id, captured: stamp(46), observedAt: stamp(46) },
        "all"
      );
      await data.publish(50, 50, true);

      expect((await data.detail(18, "findings")).events).toEqual([]);
      const atReceipt = await data.detail(19, "findings");
      expect(atReceipt.events).toMatchObject([
        {
          id: "job:65081",
          outcome: "failure",
          at: null,
          receivedAt: iso(19),
          timeReason: expect.stringMatching(/completion/i),
        },
      ]);
      expect(atReceipt.events[0]).not.toHaveProperty("startedAt");
      expect(atReceipt.events[0]).not.toHaveProperty("availableAt");
      expect(atReceipt.pull.failedJobs).toBeNull();

      const receiptWindow = await data.detail(50, "findings", { from: iso(17), to: iso(21) });
      expect(receiptWindow.observedAt).toBe(iso(46));
      expect(receiptWindow.events).toEqual(atReceipt.events);
      expect(receiptWindow.pull.counts.unresolved).toBe(1);

      for (const [from, to] of [
        [7, 10],
        [7, 19],
        [10, 19],
      ] as const) {
        const result = await data.detail(50, "findings", { from: iso(from), to: iso(to) });
        expect(result.pull.counts.jobs).toBeNull();
        expect(result.pull.failedJobs).toBeNull();
        expect(result.pull.counts.unresolved).toBe(0);
        expect(result.events).toEqual([]);
      }

      for (const [from, to] of [
        [1, 7],
        [20, 30],
      ] as const) {
        const result = await data.detail(50, "findings", { from: iso(from), to: iso(to) });
        expect(result.pull.counts.jobs).toBe(0);
        expect(result.pull.failedJobs).toBe(0);
        expect(result.events).toEqual([]);
      }
    } finally {
      await data.close();
    }
  });

  test("the latest visible check supplies a verdict before the workflow job supplies its time", async () => {
    const data = fixture({
      jobs: [completed],
      checks: [
        check,
        { ...check, outcome: "timed_out", receivedAt: stamp(20), availableAt: stamp(22) },
        corrected,
        { ...corrected, outcome: "", receivedAt: stamp(28), availableAt: stamp(29) },
        { ...check, outcome: "timed_out", receivedAt: stamp(23), availableAt: stamp(32) },
      ],
    });
    try {
      await data.publish(46);
      const findings = async (cut: number) => (await data.detail(cut, "findings")).events;
      const before = await data.detail(19);
      expect(before.events.find(({ id }) => id === "job:65081")).toMatchObject({
        kind: "job_unknown",
        outcome: null,
        at: iso(7),
      });
      expect(await findings(19)).toEqual([]);
      expect(await findings(21)).toEqual([]);
      expect(await findings(22)).toMatchObject([
        { outcome: "timed_out", at: null, receivedAt: iso(20), availableAt: iso(22) },
      ]);
      expect(await findings(26)).toMatchObject([
        { outcome: "timed_out", at: null, receivedAt: iso(20), availableAt: iso(22) },
      ]);
      expect(await findings(37)).toMatchObject([
        {
          outcome: "failure",
          at: null,
          receivedAt: iso(25),
          availableAt: iso(27),
          timeReason: expect.stringMatching(/completion/i),
        },
      ]);
      expect(await findings(38)).toMatchObject([
        {
          outcome: "failure",
          at: iso(18),
          startedAt: iso(8),
          receivedAt: iso(19),
          availableAt: iso(38),
        },
      ]);
    } finally {
      await data.close();
    }
  });

  test("an exact terminal check replaces a running job when the check is available", async () => {
    const data = fixture({ checks: [check, corrected] });
    try {
      await data.publish(26);
      expect((await data.detail(26)).events.find(({ id }) => id === "job:65081")).toMatchObject({
        outcome: "in_progress",
        startedAt: iso(8),
      });
      expect(data.hold(26)).toBeNull();
      await data.publish(34);
      expect((await data.detail(34)).events.some(({ id }) => id === "job:65081")).toBe(false);
      expect((await data.detail(34, "findings")).events).toMatchObject([
        { id: "check:65081", outcome: "failure", at: null, receivedAt: iso(25) },
      ]);
      for (const cut of [27, 34]) {
        expect(data.hold(cut)).toMatchObject({
          kind: "check",
          outcome: "failure",
          at: null,
          startedAt: iso(8),
          receivedAt: iso(25),
          availableAt: iso(27),
          timeReason: expect.stringMatching(/completion/i),
        });
      }
    } finally {
      await data.close();
    }
  });

  test("a failed check with no workflow job does not hold a pull after a new check succeeds", async () => {
    const retry = {
      ...corrected,
      id: "65082",
      outcome: "success",
      receivedAt: stamp(31),
      availableAt: stamp(32),
    };
    const data = fixture({ jobs: [], checks: [corrected, retry] });
    try {
      await data.publish(34);
      const observations = (await data.detail(34)).events.filter(({ id }) =>
        id.startsWith("check:")
      );
      expect(observations.map(({ id, outcome }) => [id, outcome])).toEqual([
        [`check:${retry.id}`, "success"],
        [`check:${corrected.id}`, "failure"],
      ]);
      expect(data.hold(34)).toBeNull();
      expect(data.hold(28)).toBeNull();
      expect(observations.map(({ kind }) => kind)).toEqual(["unresolved", "unresolved"]);
    } finally {
      await data.close();
    }
  });

  test.each([
    ["repository", { ...corrected, repo: neighbor }],
    ["pull request", { ...corrected, number: 44 }],
    ["head", { ...corrected, revision: earlierHead }],
    ["check ID", { ...corrected, id: "65082" }],
  ] as const)(
    "a terminal check with a different %s leaves the running job intact",
    async (_field, other) => {
      const data = fixture({ checks: [check, other] });
      try {
        await data.publish(34);
        const { events } = await data.detail(34);
        expect(events.find(({ id }) => id === "job:65081")).toMatchObject({
          kind: "job",
          outcome: "in_progress",
          revision: head,
          receivedAt: iso(9),
        });
      } finally {
        await data.close();
      }
    }
  );

  test("a review verdict and submission become visible at the store write", async () => {
    const data = fixture({ github: [snapshot, { ...review, availableAt: stamp(22) }] });
    try {
      await data.publish(34);
      const reviewsAt = async (observedAt: number) => {
        const { events, pull } = await data.detail(observedAt);
        return {
          decision: pull.decision,
          events: events.filter(({ kind }) => kind === "review" || kind === "decision"),
        };
      };
      expect(await reviewsAt(20)).toEqual({ decision: null, events: [] });
      expect(await reviewsAt(22)).toMatchObject({
        decision: "approved",
        events: [
          {
            id: "decision:3271",
            outcome: "approved",
            at: iso(4),
            receivedAt: iso(5),
            availableAt: iso(22),
          },
          {
            id: "review:3271",
            outcome: "approved",
            at: iso(4),
            receivedAt: iso(5),
            availableAt: iso(22),
          },
        ],
      });
    } finally {
      await data.close();
    }
  });

  test("a refused upgrade keeps the current review but withholds its unproved historical write", async () => {
    const data = fixture({
      github: [
        snapshot,
        review,
        {
          ...review,
          id: "3272",
          action: "dismissed",
          outcome: "dismissed",
          receivedAt: stamp(6),
          availableAt: stamp(6),
        },
      ],
    });
    try {
      await data.publish(34);
      data.db.run("UPDATE pulls_newest_cut SET eligibility_version = 2");
      data.db.run(
        "UPDATE pulls_event SET available_at = NULL WHERE kind IN ('review', 'decision')"
      );
      data.db.run("UPDATE pulls_pull SET decided_through = NULL");
      await data.publish(40, 40, true);

      const past = await data.detail(20);
      expect(past.pull).toMatchObject({
        state: "open",
        decision: "unknown",
        counts: { reviews: null, decisions: null, jobs: 1, unresolved: null },
      });
      expect(past.events.filter(({ kind }) => kind === "review" || kind === "decision")).toEqual(
        []
      );
      expect(past.events.find(({ id }) => id === "job:65081")).toMatchObject({
        receivedAt: iso(9),
        availableAt: iso(10),
      });
      expect(past.receipt.coverage.find(({ source }) => source === "GitHub reviews")).toMatchObject(
        {
          state: "unknown",
          through: null,
          detail: expect.stringMatching(/write time/i),
        }
      );
      const listed = (await data.list(20)).rows.find(
        (row) => row.repo === repository && row.number === number
      );
      expect(listed).toMatchObject({ state: "open", decision: "unknown" });

      const current = await data.detail(40);
      expect(current.observedAt).toBe(iso(34));
      expect(current.pull.counts.unresolved).toBe(1);
      expect(current.pull.decision).toBe("approved");
      const decision = current.events.find(({ id }) => id === "decision:3271");
      expect(decision).toMatchObject({ outcome: "approved", at: iso(4), receivedAt: iso(5) });
      expect(decision).not.toHaveProperty("availableAt");
    } finally {
      await data.close();
    }
  });

  test("exposes an exact GitHub REST review only from when it was observed", async () => {
    const requests: string[] = [];
    const data = fixture({
      github: [
        { ...snapshot, revision: "1".repeat(40) },
        { ...review, revision: "1".repeat(40) },
        {
          ...snapshot,
          id: "cedar-synchronized",
          action: "synchronize",
          revision: "2".repeat(40),
          at: stamp(6),
          receivedAt: stamp(7),
        },
        { ...review, number: 58, id: "3272" },
      ],
      async githubReview(url) {
        requests.push(url);
        return Response.json({
          id: 3271,
          pull_request_url: "https://api.github.com/repos/example/cedar-tools/pulls/43",
          commit_id: "3".repeat(40),
          submitted_at: "2026-03-08T10:03:30Z",
          state: "DISMISSED",
        });
      },
    });
    try {
      const decision = async (cut: number) => {
        const result = await data.detail(cut);
        return result.events.find(({ id }) => id === "decision:3271");
      };
      await data.publish(20, 18);
      expect(await decision(20)).toMatchObject({ outcome: "approved", receivedAt: iso(5) });
      await data.publish(34, 18);
      expect(await decision(22)).toMatchObject({
        outcome: "approved",
        at: iso(4),
        receivedAt: iso(5),
        revision: null,
        reviewProvenance: {
          githubRest: {
            reviewedCommit: "3333333333333333333333333333333333333333",
            submittedAt: "2026-03-08T10:03:30Z",
            observedAt: iso(22),
          },
          webhookHead: null,
          reviewedCommitMatchesWebhookHead: null,
        },
      });
      expect(await decision(21)).toMatchObject({
        outcome: "approved",
        receivedAt: iso(5),
        reviewProvenance: { githubRest: null },
      });
      const { pull, events } = await data.detail(34);
      expect(pull).toMatchObject({ decision: "approved", headApproval: { approved: null } });
      expect(events.find(({ id }) => id === "review:3271")).toMatchObject({
        reviewProvenance: {
          githubRest: { reviewedCommit: "3333333333333333333333333333333333333333" },
        },
      });
      expect(requests).toEqual([
        "https://api.github.com/repos/example/cedar-tools/pulls/43/reviews/3271",
      ]);
    } finally {
      await data.close();
    }
  });

  test.each([
    [403, 3271, 43],
    [404, 3271, 43],
    [200, 3272, 43],
    [200, 3271, 44],
  ] as const)(
    "an unusable GitHub REST review (%i, review %i, pull %i) leaves its provenance unknown",
    async (status, id, pullNumber) => {
      const requests: string[] = [];
      const data = fixture({
        github: [snapshot, { ...review, revision: head }],
        async githubReview(url) {
          requests.push(url);
          return Response.json(
            {
              id,
              pull_request_url: `https://api.github.com/repos/example/cedar-tools/pulls/${pullNumber}`,
              commit_id: "4".repeat(40),
              submitted_at: "2026-03-08T10:04:00Z",
            },
            { status }
          );
        },
      });
      try {
        await data.publish(34);
        const { pull, events } = await data.detail(34);
        expect(requests).toEqual([
          "https://api.github.com/repos/example/cedar-tools/pulls/43/reviews/3271",
        ]);
        expect(pull).toMatchObject({ decision: "approved", headApproval: { approved: null } });
        expect(events.find(({ id }) => id === "decision:3271")).toMatchObject({
          outcome: "approved",
          receivedAt: iso(5),
          revision: null,
          reviewProvenance: {
            githubRest: null,
            webhookHead: null,
            reviewedCommitMatchesWebhookHead: null,
          },
        });
      } finally {
        await data.close();
      }
    }
  );

  test("preserves approval and receipt while withholding the unverified review revision, even from older rows", async () => {
    const data = fixture({ github: [snapshot, review] });
    try {
      await data.publish(34);
      expect((await data.detail(4)).pull.decision).toBeNull();
      const assertion = async () => {
        const result = await data.detail(34);
        expect(result.pull.decision).toBe("approved");
        expect(result.pull.headApproval).toMatchObject({
          approved: null,
          reason: expect.stringMatching(/head/i),
        });
        const reviews = result.events.filter(
          ({ kind }) => kind === "review" || kind === "decision"
        );
        expect(reviews.map(({ id }) => id)).toEqual(["decision:3271", "review:3271"]);
        for (const row of reviews) {
          expect(row).toMatchObject({
            outcome: "approved",
            at: iso(4),
            receivedAt: iso(5),
            revision: null,
            revisionReason: expect.any(String),
            reviewProvenance: {
              githubRest: null,
              webhookHead: null,
              reviewedCommitMatchesWebhookHead: null,
            },
          });
        }
      };
      await assertion();
      data.db.run("UPDATE pulls_event SET revision = ? WHERE kind IN ('review', 'decision')", [
        head,
      ]);
      await assertion();
    } finally {
      await data.close();
    }
  });
});
