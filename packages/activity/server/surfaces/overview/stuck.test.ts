import { expect, test } from "bun:test";
import { pageSize } from "../../../shared/contract";
import { pullCreditCoverageReason } from "../pulls/contract";
import { fixtureCut, type OverviewFixture, overviewFixture } from "./claims-fixture";
import { type StuckOverview, stuckOverviewPath, stuckOverviewSchema } from "./stuck-contract";
import {
  dispatchEvent,
  pullEvent,
  pullQueue,
  pullSnapshot,
  seedIssue,
  seedPull,
  seedSnapshot,
  sessionStep,
} from "./stuck-fixture";

const iso = (at: number) => new Date(at).toISOString();
const hour = 3_600_000;
const { from, to } = fixtureCut;
const pullHref = "https://github.com/example/overview/pull/12";
const noAuthor = "The saved pull records do not name the pull request's author.";

function recordPullReview(fixture: OverviewFixture) {
  const reviewedAt = to - 3 * hour;
  const receivedAt = reviewedAt + 5_000;
  fixture.db.run(
    `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, kind, label, outcome)
      VALUES ('example/overview', 12, 0, ?, 'review:29', ?, ?, 'review', 'sample-reviewer', 'commented')`,
    [reviewedAt, receivedAt, receivedAt]
  );
  return reviewedAt;
}

async function stuck(fixture: OverviewFixture, query: Record<string, string | null> = {}) {
  const response = await fixture.get(stuckOverviewPath, { root: "DEMO-2", ...query });
  expect(response.status).toBe(200);
  return stuckOverviewSchema.parse(response.body);
}

function issueRow(page: StuckOverview, key: string) {
  return page.rows.find(({ item }) => item.kind === "issue" && item.key === key);
}

function pullRow(page: StuckOverview, number: number) {
  return page.rows.find(({ item }) => item.kind === "pull" && item.number === number);
}

async function withFixture(run: (fixture: OverviewFixture) => Promise<void>) {
  const fixture = await overviewFixture();
  try {
    await run(fixture);
  } finally {
    fixture.close();
  }
}

for (const hours of [24, 168]) {
  test(`stuck work uses the selected issue tree at the same cutoff over ${hours} hours`, async () => {
    await withFixture(async (fixture) => {
      const reviewedAt = recordPullReview(fixture);
      const response = await fixture.get("/api/overview/stuck", {
        root: "DEMO-2",
        from: iso(to - hours * hour),
        to: iso(to),
      });
      expect(response.status).toBe(200);
      expect(response.body).toMatchObject({
        receipt: {
          scope: { kind: "roots", roots: ["DEMO-2"] },
          window: { from: iso(to - hours * hour), to: iso(to) },
        },
        asOf: iso(to),
        total: null,
        recordedCount: 2,
        rows: [
          {
            item: { kind: "issue", key: "DEMO-2" },
            waitsOn: { href: "dispatch://DEMO-6", since: iso(from + hour) },
          },
          {
            item: { kind: "pull", number: 12, href: pullHref },
            lastMovedAt: iso(reviewedAt),
            lastMovedBy: "Review",
          },
        ],
      });
    });
  });
}

test("a recorded issue step one millisecond inside two hours removes the issue from the list", async () => {
  await withFixture(async (fixture) => {
    recordPullReview(fixture);
    const step = to - 2 * hour;
    fixture.db.run(
      `INSERT INTO checkin_dispatch (issue_key, kind, at, observed, actor_kind, object_id, text, summary)
        VALUES ('DEMO-2', 'comment.created', ?, ?, 'user', 'boundary-comment', 'Investigated the failure.', 0)`,
      [step, step + 1_000]
    );
    const atBoundary = await stuck(fixture);
    expect(issueRow(atBoundary, "DEMO-2")).toMatchObject({
      lastMovedAt: iso(step),
      lastMovedBy: "Comment in Dispatch",
    });

    fixture.db.run("UPDATE checkin_dispatch SET at = ? WHERE object_id = 'boundary-comment'", [
      step + 1,
    ]);
    const movedMoreRecently = await stuck(fixture);
    expect(movedMoreRecently.rows).toMatchObject([{ item: { kind: "pull", number: 12 } }]);
  });
});

test("a line that waits on a prerequisite names the prerequisite's claim holder, else its assignee", async () => {
  await withFixture(async (fixture) => {
    dispatchEvent(fixture, "DEMO-6", "issue.claimed", to - 40 * hour, { actor: "holder-six" });
    dispatchEvent(fixture, "DEMO-2", "issue.claimed", to - 30 * hour, {
      actor: "lead@example.com",
      actorKind: "user",
    });
    const claimed = await stuck(fixture);
    expect(issueRow(claimed, "DEMO-2")).toMatchObject({
      waitsOn: {
        kind: "blocker",
        label: "Blocked by DEMO-6",
        since: iso(from + hour),
        sinceBasis: "When both issues were open with this prerequisite.",
        href: "dispatch://DEMO-6",
      },
      nextActor: {
        label: "Session holder-six",
        href: "dispatch://agent/holder-six",
        basis: "Holds the claim on DEMO-6.",
        reason: null,
      },
    });

    dispatchEvent(fixture, "DEMO-6", "issue.released", to - 39 * hour, { actor: "holder-six" });
    const released = await stuck(fixture);
    expect(issueRow(released, "DEMO-2")?.nextActor).toEqual({
      label: "reader@example.com",
      href: "dispatch://person/reader@example.com",
      basis: "Assignee of DEMO-6. No recorded claim names a holder.",
      reason: null,
    });
  });
});

test("a prerequisite wait starts when the issue, its prerequisite and the link are all open", async () => {
  await withFixture(async (fixture) => {
    seedIssue(fixture, "DEMO-80", { at: from + hour });
    seedIssue(fixture, "DEMO-81", { at: from + 3 * hour });
    seedSnapshot(fixture, "DEMO-80", from + 5 * hour, { event: 2 });
    fixture.db.run(
      "INSERT INTO overview_work_edge (issue_key, at, event_id, observed_at, blocker) VALUES ('DEMO-80', ?, 2, ?, 'DEMO-81')",
      [from + 5 * hour, from + 5 * hour + 500]
    );
    const wait = async () => issueRow(await stuck(fixture), "DEMO-80")?.waitsOn;
    expect(await wait()).toMatchObject({ kind: "blocker", since: iso(from + 5 * hour) });
    // The prerequisite closes and opens again after the link: the wait starts at the reopening.
    fixture.db.run(
      `INSERT INTO overview_work_snapshot
        (issue_key, at, event_id, observed_at, title, status, owner, state, created, ancestors, source, claimed)
        VALUES ('DEMO-81', ?, 2, ?, 'Synthetic DEMO-81', 'done', NULL, 'done', 0, '["DEMO-1","DEMO-2"]', 'dispatch', 0)`,
      [from + 6 * hour, from + 6 * hour + 500]
    );
    seedSnapshot(fixture, "DEMO-81", from + 7 * hour, { event: 3 });
    expect(await wait()).toMatchObject({ kind: "blocker", since: iso(from + 7 * hour) });
  });
});

/** Adds a pull request event with its own receipt and visibility time. */
function rawPullEvent(
  fixture: OverviewFixture,
  number: number,
  row: {
    undated: 0 | 1;
    timeline: number;
    received: number;
    id: string;
    kind: string;
    label: string;
    outcome?: string | null;
    revision?: string | null;
    runId?: string | null;
    attempt?: number | null;
  }
) {
  fixture.db.run(
    `INSERT INTO pulls_event
      (repo, number, undated, timeline, id, visible, received, kind, label, outcome, revision, run_id, attempt)
      VALUES ('example/overview', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    [
      number,
      row.undated,
      row.timeline,
      row.id,
      row.received,
      row.received,
      row.kind,
      row.label,
      row.outcome ?? null,
      row.revision ?? null,
      row.runId ?? null,
      row.attempt ?? null,
    ]
  );
}

test("records received after the observation move no item, and an undated credited step is named", async () => {
  await withFixture(async (fixture) => {
    const late = fixtureCut.observedAt + 60_000;
    seedPull(fixture, 18, "DEMO-2", { head: "head-18", updated: to - 30 * hour });
    const beforePage = await stuck(fixture);
    const before = issueRow(beforePage, "DEMO-2");
    const beforePull = pullRow(beforePage, 18);
    expect(before).toBeDefined();
    expect(beforePull).toBeDefined();
    dispatchEvent(fixture, "DEMO-2", "comment.created", to - hour, { observed: late });
    rawPullEvent(fixture, 12, {
      undated: 0,
      timeline: to - hour,
      received: late,
      id: "review:4200",
      kind: "review",
      label: "sample-reviewer",
    });
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-2")?.lastMovedAt).toBe(before?.lastMovedAt);
    expect(issueRow(page, "DEMO-2")?.lastMovedReason).toBeNull();
    rawPullEvent(fixture, 18, {
      undated: 0,
      timeline: to - hour,
      received: late,
      id: "review:4218",
      kind: "review",
      label: "sample-reviewer",
    });
    expect(pullRow(await stuck(fixture), 18)).toEqual(beforePull);

    rawPullEvent(fixture, 12, {
      undated: 1,
      timeline: to - hour,
      received: to - hour,
      id: "review:4201",
      kind: "review",
      label: "sample-reviewer",
    });
    expect(issueRow(await stuck(fixture), "DEMO-2")).toMatchObject({
      lastMovedAt: before?.lastMovedAt,
      lastMovedReason:
        "A step on example/overview#12 has only a receipt time, so it does not count as movement.",
    });
  });
});

test("a pull request is listed only in the scopes of the issues it is credited to", async () => {
  await withFixture(async (fixture) => {
    seedPull(fixture, 16, "DEMO-3", { head: "head-16" });
    expect(pullRow(await stuck(fixture), 16)).toBeUndefined();
    expect(pullRow(await stuck(fixture, { root: "DEMO-1" }), 16)).toMatchObject({
      item: { issueKeys: ["DEMO-3"] },
    });
    expect(pullRow(await stuck(fixture, { root: null, project: "DEMO" }), 16)).toBeDefined();
  });
});

test("an open pull request with no hold waits on review from its head, or on a merge once approved", async () => {
  await withFixture(async (fixture) => {
    dispatchEvent(fixture, "DEMO-2", "issue.claimed", to - 30 * hour, {
      actor: "lead@example.com",
      actorKind: "user",
    });
    const href = "https://github.com/example/overview/pull/15";
    seedPull(fixture, 15, "DEMO-2", { head: "head-15", updated: to - 30 * hour });
    const line = async () => pullRow(await stuck(fixture), 15);
    // With no dated step, the first saved record stands for the last movement.
    expect(await line()).toMatchObject({
      lastMovedAt: iso(to - 30 * hour),
      lastMovedBy: "First saved record of the pull request",
      lastMovedReason:
        "No head change, review or check on this pull request is dated, so its first saved record stands for its last movement.",
    });
    pullEvent(fixture, 15, to - 20 * hour, {
      id: "job:5015",
      kind: "job",
      label: "unit tests",
      outcome: "success",
      revision: "head-15",
      runId: "915",
      attempt: 1,
    });
    expect(await line()).toMatchObject({
      lastMovedAt: iso(to - 20 * hour),
      lastMovedBy: "Check",
      lastMovedReason: null,
      waitsOn: {
        kind: "review",
        label: "No approval recorded",
        since: iso(to - 30 * hour),
        sinceBasis:
          "The first saved record of the current head commit. No earlier head is saved, so the commit can be older.",
        href,
        reason: null,
      },
      nextActor: {
        label: null,
        reason: "The saved pull records do not name a requested reviewer.",
      },
    });
    pullEvent(fixture, 15, to - 15 * hour, {
      id: "review:6015",
      kind: "decision",
      label: "sample-reviewer",
      outcome: "approved",
      revision: "head-15",
    });
    pullSnapshot(fixture, 15, to - 10 * hour, "head-15b");
    expect((await line())?.waitsOn).toMatchObject({
      kind: "review",
      label: "Approved on an older commit",
      since: iso(to - 10 * hour),
      sinceBasis: "When the current head commit replaced the previous one.",
      reason:
        "The newest approval names commit head-15, not the current head. The saved records do not show whether this repository needs a new approval.",
    });
    pullEvent(fixture, 15, to - 5 * hour, {
      id: "review:6016",
      kind: "decision",
      label: "sample-reviewer",
      outcome: "approved",
      revision: "head-15b",
    });
    expect(await line()).toMatchObject({
      waitsOn: {
        kind: "merge",
        label: "Approved, not in GitHub's merge queue",
        since: iso(to - 5 * hour),
        sinceBasis: "When the approval was submitted.",
        href: `${href}#pullrequestreview-6016`,
        reason: "Activity reads GitHub's merge queue and auto-merge only, not a merge bot's queue.",
      },
      nextActor: {
        label: "lead@example.com",
        basis: "Holds the claim on DEMO-2, which this pull request is credited to.",
        reason: null,
      },
    });
    for (const review of ["6016", "6015"])
      pullEvent(fixture, 15, to - 4 * hour, {
        id: `dismissed:${review}`,
        kind: "decision",
        label: "sample-reviewer",
        outcome: "dismissed",
      });
    expect((await line())?.waitsOn).toMatchObject({
      kind: "review",
      label: "No approval recorded",
      reason: "A dismissal cancelled each review decision in the saved records.",
    });
    pullEvent(fixture, 15, to - 3 * hour, {
      id: "review:6017",
      kind: "decision",
      label: "sample-reviewer",
      outcome: "approved",
      revision: null,
    });
    expect((await line())?.waitsOn).toMatchObject({
      kind: "review",
      label: "Approval names no commit",
      reason:
        "The newest approval record does not name the commit it approved, so it may be for an older head.",
    });
    fixture.db.run("UPDATE pulls_snapshot SET state = 'draft' WHERE number = 15");
    expect((await line())?.waitsOn).toMatchObject({
      kind: "none",
      label: "Draft",
      reason: "A draft waits on its author to mark it ready for review.",
    });
  });
});

test("a failed check with only a receipt time waits from that receipt, at or before which it began", async () => {
  await withFixture(async (fixture) => {
    seedPull(fixture, 17, "DEMO-2", { head: "head-17" });
    rawPullEvent(fixture, 17, {
      undated: 1,
      timeline: to - 6 * hour,
      received: to - 6 * hour,
      id: "job:5017",
      kind: "job",
      label: "lint",
      outcome: "failure",
      revision: "head-17",
      runId: "917",
      attempt: 1,
    });
    expect(pullRow(await stuck(fixture), 17)).toMatchObject({
      lastMovedReason:
        "No head change, review or check on this pull request is dated, so its first saved record stands for its last movement. A step on this pull request has only a receipt time, so it does not count as movement.",
      waitsOn: {
        kind: "check",
        label: "lint",
        since: iso(to - 6 * hour),
        sinceBasis:
          "When Activity received GitHub's record of the failed check. GitHub gave no time for it, so the wait began at or before this.",
      },
    });
  });
});

test("a pull request that fails a check on its head waits on the check, and the credited issue's claim holder acts next", async () => {
  await withFixture(async (fixture) => {
    const failedAt = to - 4 * hour;
    fixture.db.run("UPDATE pulls_snapshot SET head_sha = 'head-12' WHERE number = 12");
    pullEvent(fixture, 12, failedAt, {
      id: "job:4012",
      kind: "job",
      label: "unit tests",
      outcome: "failure",
      revision: "head-12",
      runId: "812",
      attempt: 1,
    });
    dispatchEvent(fixture, "DEMO-2", "issue.claimed", to - 30 * hour, {
      actor: "lead@example.com",
      actorKind: "user",
    });
    const claimed = await stuck(fixture);
    expect(pullRow(claimed, 12)).toMatchObject({
      lastMovedAt: iso(failedAt),
      lastMovedBy: "Check",
      waitsOn: {
        kind: "check",
        label: "unit tests",
        since: iso(failedAt),
        sinceBasis: "When the failed check started.",
        href: "https://github.com/example/overview/actions/runs/812/job/4012",
        reason: null,
      },
      nextActor: {
        label: "lead@example.com",
        href: "dispatch://person/lead@example.com",
        basis: "Holds the claim on DEMO-2, which this pull request is credited to.",
        reason: noAuthor,
      },
    });

    fixture.db.run(
      "DELETE FROM checkin_dispatch WHERE issue_key = 'DEMO-2' AND kind = 'issue.claimed'"
    );
    const unclaimed = await stuck(fixture);
    expect(pullRow(unclaimed, 12)?.nextActor).toEqual({
      label: null,
      href: null,
      basis: null,
      reason: `${noAuthor} No credited issue has a recorded claim.`,
    });
  });
});

test("a change request on a pull request names the reviewer, and the credited issue's claim holder acts next", async () => {
  await withFixture(async (fixture) => {
    const requestedAt = to - 4 * hour;
    pullEvent(fixture, 12, requestedAt, {
      id: "review:4013",
      kind: "decision",
      label: "sample-reviewer",
      outcome: "changes_requested",
    });
    dispatchEvent(fixture, "DEMO-2", "issue.claimed", to - 30 * hour, { actor: "fixer-session" });
    const page = await stuck(fixture);
    expect(pullRow(page, 12)).toMatchObject({
      lastMovedAt: iso(requestedAt),
      lastMovedBy: "Review",
      waitsOn: {
        kind: "changes_requested",
        label: "Changes requested by sample-reviewer",
        since: iso(requestedAt),
        sinceBasis: "When the change request was submitted.",
        href: `${pullHref}#pullrequestreview-4013`,
      },
      nextActor: {
        label: "Session fixer-session",
        href: "dispatch://agent/fixer-session",
        basis: "Holds the claim on DEMO-2, which this pull request is credited to.",
        reason: noAuthor,
      },
    });
  });
});

test("a pull request in the merge queue waits on the queue from the receipt of the newest queue action", async () => {
  await withFixture(async (fixture) => {
    recordPullReview(fixture);
    const queuedAt = to - 2.5 * hour;
    pullQueue(fixture, 12, queuedAt, "enqueued");
    // A dequeue received earlier, whose own update time is older, is not the newest action.
    pullQueue(fixture, 12, queuedAt - 2 * hour, "dequeued", "Merge conflict");
    fixture.db.run("UPDATE pulls_queue SET native = ? WHERE number = 12 AND action = 'enqueued'", [
      queuedAt - 3 * hour,
    ]);
    fixture.db.run("UPDATE pulls_queue SET native = ? WHERE number = 12 AND action = 'dequeued'", [
      queuedAt - 4 * hour,
    ]);
    const page = await stuck(fixture);
    expect(pullRow(page, 12)).toMatchObject({
      waitsOn: {
        kind: "queue",
        label: "In the merge queue",
        since: iso(queuedAt),
        sinceBasis:
          "When Activity received GitHub's record of the queue action. GitHub gave no time for it, so the wait began at or before this.",
        href: pullHref,
        timeReason: null,
      },
      nextActor: {
        label: "Merge queue",
        href: pullHref,
        basis: "GitHub's merge queue acts next on this pull request, not a person.",
        reason: null,
      },
    });
    // Ordered by receipt alone, the dequeue would be newest when its receipt is later.
    fixture.db.run(
      "UPDATE pulls_queue SET received = ? WHERE number = 12 AND action = 'dequeued'",
      [queuedAt + 1]
    );
    expect(pullRow(await stuck(fixture), 12)?.waitsOn.label).toBe("In the merge queue");
  });
});

function seedAsk(
  fixture: OverviewFixture,
  key: string,
  at: number,
  askedOf: string | null,
  { owner = "owner@example.com" }: { owner?: string | null } = {}
) {
  seedIssue(fixture, key, { owner });
  dispatchEvent(fixture, key, "ask.opened", at, {
    actor: "asker-session",
    objectId: `ask-${key}`,
    state: "open",
    askedOf,
  });
}

test("an open ask with no named recipient waits on the issue's assignee", async () => {
  await withFixture(async (fixture) => {
    const askedAt = to - 5 * hour;
    seedAsk(fixture, "DEMO-70", askedAt, "");
    seedAsk(fixture, "DEMO-77", askedAt, "", { owner: null });
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-70")).toMatchObject({
      lastMovedAt: iso(askedAt),
      lastMovedBy: "Ask opened in Dispatch",
      waitsOn: {
        kind: "ask",
        label: "Open ask",
        since: iso(askedAt),
        sinceBasis: "When the ask opened.",
        href: "dispatch://DEMO-70/ask/ask-DEMO-70",
      },
      nextActor: {
        label: "owner@example.com",
        href: "dispatch://person/owner@example.com",
        basis:
          "Assignee of DEMO-70. The ask names no recipient, so it waits on the issue's assignee.",
        reason: null,
      },
    });
    expect(issueRow(page, "DEMO-77")?.nextActor).toEqual({
      label: null,
      href: null,
      basis: null,
      reason:
        "The ask names no recipient and DEMO-77 has no assignee. The saved records do not name the project's default assignee.",
    });
  });
});

test("an open ask names its recipient, and a record saved without the recipient names nobody", async () => {
  await withFixture(async (fixture) => {
    seedAsk(fixture, "DEMO-70", to - 5 * hour, "asked@example.com");
    seedAsk(fixture, "DEMO-77", to - 5 * hour, null);
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-70")?.nextActor).toEqual({
      label: "asked@example.com",
      href: "dispatch://person/asked@example.com",
      basis: "The ask names this person as its recipient.",
      reason: null,
    });
    expect(issueRow(page, "DEMO-77")?.nextActor).toEqual({
      label: null,
      href: null,
      basis: null,
      reason:
        "The saved ask records do not give the ask's recipient, so the person asked is not named.",
    });
  });
});

test("a hand-back or a hand-on starts the person's wait again and names the current recipient", async () => {
  await withFixture(async (fixture) => {
    const openedAt = to - 10 * hour;
    const handedBackAt = to - 4 * hour;
    const replyAt = to - 7 * hour;
    seedAsk(fixture, "DEMO-70", openedAt, "asked@example.com");
    dispatchEvent(fixture, "DEMO-70", "comment.created", replyAt, {
      actor: "asked@example.com",
      actorKind: "user",
      objectId: "reply-70",
      askId: "ask-DEMO-70",
    });
    dispatchEvent(fixture, "DEMO-70", "ask.handed_back", handedBackAt, {
      actor: "asker-session",
      objectId: "ask-DEMO-70",
      state: "open",
      askedOf: "asked@example.com",
    });
    seedAsk(fixture, "DEMO-77", openedAt, "");
    dispatchEvent(fixture, "DEMO-77", "ask.asked_of", handedBackAt, {
      actor: "owner@example.com",
      actorKind: "user",
      objectId: "ask-DEMO-77",
      state: "open",
      askedOf: "other@example.com",
    });
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-70")).toMatchObject({
      waitsOn: {
        since: iso(handedBackAt),
        sinceBasis: "When the ask was handed back to the person asked.",
      },
      nextActor: { label: "asked@example.com", reason: null },
    });
    expect(issueRow(page, "DEMO-77")).toMatchObject({
      waitsOn: {
        since: iso(handedBackAt),
        sinceBasis: "When the ask was handed to its current recipient.",
      },
      nextActor: {
        label: "other@example.com",
        basis: "The ask names this person as its recipient.",
      },
    });
    // A reply after the newest start may have passed the turn to the asker.
    fixture.db.run("DELETE FROM checkin_dispatch WHERE kind = 'ask.handed_back'");
    expect(issueRow(await stuck(fixture), "DEMO-70")).toMatchObject({
      waitsOn: { since: iso(openedAt), sinceBasis: "When the ask opened." },
      nextActor: {
        label: "asked@example.com",
        reason:
          "A reply in the ask's thread at 2026-12-23 14:00 UTC may have passed the turn to the asker. The saved records do not keep whose turn it is.",
      },
    });
  });
});

test("an issue in review waits on review, and the line says no reviewer is named", async () => {
  await withFixture(async (fixture) => {
    const reviewAt = to - 6 * hour;
    seedIssue(fixture, "DEMO-71");
    seedSnapshot(fixture, "DEMO-71", reviewAt, { status: "needs_review", event: 2 });
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-71")).toMatchObject({
      lastMovedAt: iso(reviewAt),
      lastMovedBy: "Status change in Dispatch",
      waitsOn: {
        kind: "review",
        label: "Needs review",
        since: iso(reviewAt),
        sinceBasis: "When the issue entered review.",
        href: "dispatch://DEMO-71",
      },
      nextActor: {
        label: null,
        href: null,
        basis: null,
        reason: "The saved records do not name a requested reviewer.",
      },
    });
  });
});

test("an issue whose claim was released waits for a claim, and its assignee acts next", async () => {
  await withFixture(async (fixture) => {
    const releasedAt = to - 7 * hour;
    seedIssue(fixture, "DEMO-72");
    dispatchEvent(fixture, "DEMO-72", "issue.claimed", releasedAt - hour, {
      actor: "gone-session",
    });
    dispatchEvent(fixture, "DEMO-72", "issue.released", releasedAt, { actor: "gone-session" });
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-72")).toMatchObject({
      lastMovedAt: iso(releasedAt),
      lastMovedBy: "Claim released in Dispatch",
      waitsOn: {
        kind: "unclaimed",
        label: "No claim recorded",
        since: iso(releasedAt),
        sinceBasis: "When the last claim was released.",
        href: "dispatch://DEMO-72",
      },
      nextActor: {
        label: "owner@example.com",
        href: "dispatch://person/owner@example.com",
        basis: "Assignee of DEMO-72. No recorded claim names a holder.",
        reason: null,
      },
    });
  });
});

test("an issue claimed by a session that stopped names the session, its last recorded step and a link", async () => {
  await withFixture(async (fixture) => {
    const claimedAt = to - 9 * hour;
    const stepAt = to - 5 * hour;
    seedIssue(fixture, "DEMO-73");
    dispatchEvent(fixture, "DEMO-73", "issue.claimed", claimedAt, { actor: "stopped-agent" });
    sessionStep(fixture, "stopped-agent", stepAt);
    seedIssue(fixture, "DEMO-74");
    dispatchEvent(fixture, "DEMO-74", "issue.claimed", claimedAt, { actor: "unread-agent" });
    const agent = {
      label: "Session stopped-agent",
      href: "dispatch://agent/stopped-agent",
      basis: "Holds the claim on DEMO-73.",
      reason: null,
    };
    const page = await stuck(fixture);
    expect(issueRow(page, "DEMO-73")).toMatchObject({
      lastMovedAt: iso(stepAt),
      lastMovedReason: null,
      lastMovedBy: "Transcript step of session stopped-agent, which holds the claim",
      waitsOn: {
        kind: "agent",
        label: "Agent stopped: session stopped-agent",
        since: iso(stepAt),
        sinceBasis: "The session's last transcript step that Activity read.",
        href: "dispatch://agent/stopped-agent",
        reason: null,
      },
      nextActor: agent,
    });
    expect(issueRow(page, "DEMO-74")).toMatchObject({
      lastMovedAt: iso(claimedAt),
      lastMovedBy: "Claim in Dispatch",
      lastMovedReason:
        "A transcript step of session unread-agent, which holds the claim, may be missing. No issue link in the read model's window names this session, so Activity did not read its transcript.",
      waitsOn: {
        kind: "agent",
        label: "Claimed by session unread-agent; transcript not read",
        since: iso(claimedAt),
        sinceBasis: "The session's last Dispatch record on this issue.",
        href: "dispatch://agent/unread-agent",
        reason:
          "Session not read: No issue link in the read model's window names this session, so Activity did not read its transcript.",
      },
      nextActor: { label: "Session unread-agent", basis: "Holds the claim on DEMO-74." },
    });

    const earlier = await stuck(fixture, { observedAt: iso(fixtureCut.observedAt - 1) });
    expect(issueRow(earlier, "DEMO-73")).toMatchObject({
      lastMovedAt: iso(claimedAt),
      lastMovedReason:
        "A transcript step of session stopped-agent, which holds the claim, may be missing. Transcript steps carry no receipt time, so Activity does not read them at an earlier observation.",
      waitsOn: {
        kind: "agent",
        label: "Claimed by session stopped-agent; transcript not read",
        since: iso(claimedAt),
        reason:
          "Session not read: Transcript steps carry no receipt time, so Activity does not read them at an earlier observation.",
      },
      nextActor: agent,
    });

    // A step after the end of the window is not movement inside it.
    sessionStep(fixture, "stopped-agent", to + 10 * 60_000);
    expect(issueRow(await stuck(fixture), "DEMO-73")).toMatchObject({
      lastMovedAt: iso(stepAt),
      waitsOn: { since: iso(stepAt) },
    });
    sessionStep(fixture, "stopped-agent", to - hour);
    const working = await stuck(fixture);
    expect(issueRow(working, "DEMO-73")).toBeUndefined();
    expect(issueRow(working, "DEMO-74")).toBeDefined();
    // The holder's record received after the observation does not start its wait.
    dispatchEvent(fixture, "DEMO-74", "comment.created", to - 3 * hour, {
      actor: "unread-agent",
      observed: fixtureCut.observedAt + 60_000,
    });
    expect(issueRow(await stuck(fixture), "DEMO-74")).toMatchObject({
      lastMovedAt: iso(claimedAt),
      waitsOn: { since: iso(claimedAt) },
    });
  });
});

test("an issue with no recorded wait names its claim holder, else its assignee, else the reason", async () => {
  await withFixture(async (fixture) => {
    seedIssue(fixture, "DEMO-76");
    dispatchEvent(fixture, "DEMO-76", "issue.claimed", to - 30 * hour, {
      actor: "person@example.com",
      actorKind: "user",
    });
    seedIssue(fixture, "DEMO-77");
    seedIssue(fixture, "DEMO-78", { owner: null });
    const page = await stuck(fixture);
    const none = {
      kind: "none",
      label: "No wait recorded",
      since: null,
      sinceBasis: null,
      href: null,
      reason: "The issue records do not establish a current wait.",
      timeReason: "The record does not give a wait start.",
    };
    expect(issueRow(page, "DEMO-76")).toMatchObject({
      lastMovedAt: iso(to - 30 * hour),
      lastMovedBy: "Claim in Dispatch",
      waitsOn: none,
      nextActor: {
        label: "person@example.com",
        href: "dispatch://person/person@example.com",
        basis: "Holds the claim on DEMO-76.",
        reason: null,
      },
    });
    expect(issueRow(page, "DEMO-77")).toMatchObject({
      lastMovedAt: iso(from + hour),
      lastMovedBy: "Issue created in Dispatch",
      waitsOn: none,
      nextActor: {
        label: "owner@example.com",
        href: "dispatch://person/owner@example.com",
        basis: "Assignee of DEMO-77. No recorded claim names a holder.",
        reason: null,
      },
    });
    expect(issueRow(page, "DEMO-78")?.nextActor).toEqual({
      label: null,
      href: null,
      basis: null,
      reason: "DEMO-78 has no recorded claim and no assignee.",
    });
  });
});

test("an issue line moves when a pull request credited to it moves, and names that record", async () => {
  await withFixture(async (fixture) => {
    const reviewedAt = to - 2.2 * hour;
    pullEvent(fixture, 12, reviewedAt, {
      id: "review:4100",
      kind: "review",
      label: "sample-reviewer",
      outcome: "commented",
    });
    expect(issueRow(await stuck(fixture), "DEMO-2")).toMatchObject({
      lastMovedAt: iso(reviewedAt),
      lastMovedBy: "Review on example/overview#12",
      lastMovedReason: null,
    });

    const pushedAt = to - 2.1 * hour;
    pullSnapshot(fixture, 12, to - 30 * hour, "head-a");
    pullSnapshot(fixture, 12, pushedAt, "head-b");
    const undo = fixture.flip.pullsRowsBehind(12, to - 3 * hour);
    expect(issueRow(await stuck(fixture), "DEMO-2")).toMatchObject({
      lastMovedAt: iso(pushedAt),
      lastMovedBy: "New head commit on example/overview#12",
      lastMovedReason:
        "The saved records of example/overview#12 are behind GitHub, so a newer step may be missing.",
    });
    undo();

    pullEvent(fixture, 12, to - hour, {
      id: "job:4101",
      kind: "job",
      label: "unit tests",
      outcome: "failure",
      revision: "head-b",
      runId: "901",
      attempt: 1,
    });
    expect(issueRow(await stuck(fixture), "DEMO-2")).toBeUndefined();
  });
});

test("the page states the movement rule and gives the reasons for the count beside it", async () => {
  await withFixture(async (fixture) => {
    const undo = fixture.flip.pullsBehind(fixtureCut.observedAt);
    const page = await stuck(fixture, { root: "DEMO-1" });
    undo();
    expect(page.movement.issues).toContain("a transcript step of the session that holds its claim");
    expect(page.movement.issues).toContain("a pull request credited to it");
    expect(page.movement.pulls).toContain("a new head commit, review or check");
    expect(page.total).toBeNull();
    expect(page.countReason).toContain(pullCreditCoverageReason);
    expect(page.countReason).toContain(
      "1 selected issue has no recorded state or movement time, so it is not listed."
    );
    expect(page.countReason).toContain(
      "1 open pull request has no dated record, so it is not listed."
    );
    expect(page.notes).toEqual([
      "The last pull request refresh is older than this read model's generation, so newer pull request records may be missing.",
    ]);
    const shown = JSON.stringify([page.rows, page.countReason, page.notes, page.movement]);
    expect(shown).not.toMatch(/unknown/i);
  });
});

test("an experiment scope never widens the stuck-work list to issues from other scopes", async () => {
  await withFixture(async (fixture) => {
    const response = await fixture.get("/api/overview/stuck", {
      root: null,
      experiment: "case-one",
    });
    expect(response.status).toBe(200);
    expect(response.body).toMatchObject({
      receipt: { scope: { kind: "experiments", ids: ["case-one"] } },
      rows: [],
      total: null,
      recordedCount: null,
      countReason: "Issue and pull records do not establish which work belongs to this experiment.",
    });
  });
});

test("stuck work continues the same scope and observation without losing or repeating issues", async () => {
  await withFixture(async (fixture) => {
    const keys = Array.from({ length: pageSize + 1 }, (_, index) => `DEMO-${1000 + index}`);
    for (const key of keys) {
      fixture.db.run("INSERT INTO issues VALUES (?, 'DEMO', 'Synthetic issue', 'todo')", [key]);
      fixture.db.run("INSERT INTO issue_ancestors VALUES ('DEMO-2', ?)", [key]);
      fixture.db.run(
        `INSERT INTO overview_work_snapshot
          (issue_key, at, event_id, observed_at, title, status, state, created, ancestors, source)
          VALUES (?, ?, 1, ?, 'Synthetic issue', 'todo', 'open', 1, '["DEMO-2"]', 'dispatch')`,
        [key, from, from]
      );
    }
    const query = {
      root: "DEMO-2",
      from: iso(to - 24 * hour),
      to: iso(to),
      observedAt: iso(fixtureCut.observedAt),
    };
    const start = await fixture.get(stuckOverviewPath, query);
    expect(start.status).toBe(200);
    const first = stuckOverviewSchema.parse(start.body);
    const cursor = first.next ?? expect.unreachable();
    expect(first.rows).toHaveLength(pageSize);
    const continuation = { ...query, cursor, generation: first.receipt.generation };
    const end = await fixture.get(stuckOverviewPath, continuation);
    expect(end.status).toBe(200);
    const second = stuckOverviewSchema.parse(end.body);
    expect(second.next).toBeNull();
    const links = [...first.rows, ...second.rows].map(({ item }) => item.href).sort();
    expect(links).toEqual(["DEMO-2", ...keys].map((key) => `dispatch://${key}`).sort());
    expect(second.recordedCount).toBe(links.length);
    expect(second.total).toBeNull();
    const changedScope = await fixture.get(stuckOverviewPath, { ...continuation, root: "DEMO-1" });
    expect(changedScope.status).toBe(400);
    const changedObservation = await fixture.get(stuckOverviewPath, {
      ...continuation,
      observedAt: iso(fixtureCut.observedAt - 1),
    });
    expect(changedObservation.status).toBe(400);
  });
});
