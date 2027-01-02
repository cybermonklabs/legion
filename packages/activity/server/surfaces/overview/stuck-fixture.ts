import { fixtureCut, type OverviewFixture } from "./claims-fixture";

const hour = 3_600_000;
const { from, to } = fixtureCut;
/** The repository of the claims fixture's pull requests. */
export const pullRepo = "example/overview";

/** Adds a snapshot of issue `key` at `at`, received half a second later. */
export function seedSnapshot(
  fixture: OverviewFixture,
  key: string,
  at: number,
  {
    status = "todo",
    owner = "owner@example.com",
    claimed = false,
    created = false,
    event = 1,
  }: {
    status?: string;
    owner?: string | null;
    claimed?: boolean;
    created?: boolean;
    event?: number;
  } = {}
) {
  fixture.db.run(
    `INSERT INTO overview_work_snapshot
      (issue_key, at, event_id, observed_at, title, status, owner, state, created, ancestors, source, claimed)
      VALUES (?, ?, ?, ?, ?, ?, ?, 'open', ?, '["DEMO-1","DEMO-2"]', 'dispatch', ?)`,
    [key, at, event, at + 500, `Synthetic ${key}`, status, owner, Number(created), Number(claimed)]
  );
}

/** Adds an open issue under DEMO-1 and DEMO-2, created at `at` with one Dispatch record. */
export function seedIssue(
  fixture: OverviewFixture,
  key: string,
  {
    at = from + hour,
    status = "todo",
    owner = "owner@example.com",
  }: { at?: number; status?: string; owner?: string | null } = {}
) {
  fixture.db.run("INSERT INTO issues VALUES (?, 'DEMO', ?, ?)", [key, `Synthetic ${key}`, status]);
  fixture.db.run("INSERT INTO issue_ancestors VALUES ('DEMO-1', ?), ('DEMO-2', ?)", [key, key]);
  seedSnapshot(fixture, key, at, { status, owner, created: true });
  dispatchEvent(fixture, key, "issue.created", at, { actor: owner, actorKind: "user" });
}

/**
 * Adds a Dispatch record of issue `key`, received at `observed` (a second after `at`). `askedOf`
 * is the recipient an ask record names ("" for none); null saves it as not read.
 */
export function dispatchEvent(
  fixture: OverviewFixture,
  key: string,
  kind: string,
  at: number,
  {
    actor = null,
    actorKind = "session",
    objectId = null,
    state = null,
    askedOf = null,
    askId = null,
    observed = at + 1_000,
  }: {
    actor?: string | null;
    actorKind?: string;
    objectId?: string | null;
    state?: string | null;
    askedOf?: string | null;
    askId?: string | null;
    observed?: number;
  } = {}
) {
  fixture.db.run(
    `INSERT INTO checkin_dispatch (issue_key, kind, at, observed, actor, actor_kind, object_id, text,
      state, summary, asked_of, ask_id)
      VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, 0, ?, ?)`,
    [key, kind, at, observed, actor, actorKind, objectId, state, askedOf, askId]
  );
}

/** Adds one transcript step of a session to Activity's per-session points. */
export function sessionStep(
  fixture: OverviewFixture,
  sessionId: string,
  at: number,
  host = "alpha"
) {
  fixture.db.run("INSERT INTO activity (host, session_id, at, count) VALUES (?, ?, ?, 1)", [
    host,
    sessionId,
    at,
  ]);
}

/** Credits pull request `number` to `key`, open with head `head` since `updated`. */
export function seedPull(
  fixture: OverviewFixture,
  number: number,
  key: string,
  { head = null, updated = to - 30 * hour }: { head?: string | null; updated?: number } = {}
) {
  fixture.db.run(
    `INSERT INTO pulls_credit (repo, number, issue_key, project, terminal, terminal_at)
      VALUES (?, ?, ?, 'DEMO', NULL, NULL)`,
    [pullRepo, number, key]
  );
  pullSnapshot(fixture, number, updated, head);
}

/** Adds a snapshot of open pull request `number` with head `head`, updated at `updated`. */
export function pullSnapshot(
  fixture: OverviewFixture,
  number: number,
  updated: number,
  head: string | null
) {
  fixture.db.run(
    `INSERT INTO pulls_snapshot (repo, number, id, title, search, state, updated, received, head_sha)
      VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?)`,
    [
      pullRepo,
      number,
      `fact-${number}-${updated}`,
      `Change ${number}`,
      `${pullRepo}#${number} change ${number}`,
      updated,
      updated + 5_000,
      head,
    ]
  );
}

/** Adds a dated pull request event at `at`, received five seconds later. */
export function pullEvent(
  fixture: OverviewFixture,
  number: number,
  at: number,
  {
    id,
    kind,
    label,
    outcome = null,
    revision = null,
    runId = null,
    attempt = null,
  }: {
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
      VALUES (?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
    [
      pullRepo,
      number,
      at,
      id,
      at + 5_000,
      at + 5_000,
      kind,
      label,
      outcome,
      revision,
      runId,
      attempt,
    ]
  );
}

/** Adds a merge queue action on pull request `number`, received at `received`. */
export function pullQueue(
  fixture: OverviewFixture,
  number: number,
  received: number,
  action: string,
  reason = ""
) {
  fixture.db.run(
    `INSERT INTO pulls_queue (repo, number, received, id, action, reason, native)
      VALUES (?, ?, ?, ?, ?, ?, NULL)`,
    [pullRepo, number, received, `queue-${number}-${received}`, action, reason]
  );
}

/** Seed times of `seedStuckWork`, so tests can state the expected values. */
export const stuckSeed = {
  blockerClaimAt: to - 40 * hour,
  leadClaimAt: to - 30 * hour,
  askAt: to - 5 * hour,
  reviewAt: to - 6 * hour,
  releasedAt: to - 7 * hour,
  agentStepAt: to - 5 * hour,
  agentClaimAt: to - 9 * hour,
  unreadClaimAt: to - 8 * hour,
  oldIssueAt: from - 2 * hour,
  checkAt: to - 4 * hour,
  changesAt: to - 4 * hour,
  queueStepAt: to - 4 * hour,
  approvedAt: to - 4 * hour,
  passedAt: to - 6 * hour,
  pullOpenedAt: to - 30 * hour,
};

/**
 * One stuck line for each wait in the selection of root DEMO-2: the fixture's DEMO-2 waits on
 * DEMO-6, whose claim a session holds; DEMO-70 on an ask that names no recipient; DEMO-71 on
 * review; DEMO-72 has no claim; DEMO-73 waits on a stopped session that Activity read, DEMO-74 on
 * one it did not read; DEMO-75, created before the kept comment window, waits on nothing and a
 * person holds its claim. Pull request 12 fails a check on its head, 13 has a change request, 14
 * is in the merge queue, 15 is approved on its head and 16 passes its check with no approval; all
 * are credited to DEMO-2, whose claim a person holds.
 */
export function seedStuckWork(fixture: OverviewFixture) {
  const s = stuckSeed;
  dispatchEvent(fixture, "DEMO-6", "issue.claimed", s.blockerClaimAt, { actor: "holder-six" });
  dispatchEvent(fixture, "DEMO-2", "issue.claimed", s.leadClaimAt, {
    actor: "lead@example.com",
    actorKind: "user",
  });
  seedIssue(fixture, "DEMO-70");
  dispatchEvent(fixture, "DEMO-70", "ask.opened", s.askAt, {
    actor: "asker-session",
    objectId: "ask-70",
    state: "open",
    askedOf: "",
  });
  seedIssue(fixture, "DEMO-71");
  seedSnapshot(fixture, "DEMO-71", s.reviewAt, { status: "needs_review", event: 2 });
  seedIssue(fixture, "DEMO-72");
  dispatchEvent(fixture, "DEMO-72", "issue.claimed", s.releasedAt - hour, {
    actor: "gone-session",
  });
  dispatchEvent(fixture, "DEMO-72", "issue.released", s.releasedAt, { actor: "gone-session" });
  seedIssue(fixture, "DEMO-73");
  dispatchEvent(fixture, "DEMO-73", "issue.claimed", s.agentClaimAt, { actor: "stopped-agent" });
  sessionStep(fixture, "stopped-agent", s.agentStepAt);
  seedIssue(fixture, "DEMO-74");
  dispatchEvent(fixture, "DEMO-74", "issue.claimed", s.unreadClaimAt, { actor: "unread-agent" });
  seedIssue(fixture, "DEMO-75", { at: s.oldIssueAt });
  fixture.db.run("DELETE FROM checkin_dispatch WHERE issue_key = 'DEMO-75'");
  dispatchEvent(fixture, "DEMO-75", "issue.claimed", s.oldIssueAt, {
    actor: "person@example.com",
    actorKind: "user",
  });
  fixture.db.run("UPDATE pulls_snapshot SET head_sha = 'head-12' WHERE number = 12");
  pullEvent(fixture, 12, s.checkAt, {
    id: "job:4012",
    kind: "job",
    label: "unit tests",
    outcome: "failure",
    revision: "head-12",
    runId: "812",
    attempt: 1,
  });
  seedPull(fixture, 13, "DEMO-2", { head: "head-13" });
  pullEvent(fixture, 13, s.changesAt, {
    id: "review:4013",
    kind: "decision",
    label: "sample-reviewer",
    outcome: "changes_requested",
    revision: "head-13",
  });
  seedPull(fixture, 14, "DEMO-2", { head: "head-14" });
  pullEvent(fixture, 14, s.queueStepAt, {
    id: "review:4014",
    kind: "decision",
    label: "sample-reviewer",
    outcome: "approved",
    revision: "head-14",
  });
  pullQueue(fixture, 14, s.queueStepAt + hour, "enqueued");
  seedPull(fixture, 15, "DEMO-2", { head: "head-15", updated: s.pullOpenedAt });
  pullEvent(fixture, 15, s.approvedAt, {
    id: "review:4015",
    kind: "decision",
    label: "sample-reviewer",
    outcome: "approved",
    revision: "head-15",
  });
  seedPull(fixture, 16, "DEMO-2", { head: "head-16", updated: s.pullOpenedAt });
  pullEvent(fixture, 16, s.passedAt, {
    id: "job:4016",
    kind: "job",
    label: "unit tests",
    outcome: "success",
    revision: "head-16",
    runId: "816",
    attempt: 1,
  });
}
