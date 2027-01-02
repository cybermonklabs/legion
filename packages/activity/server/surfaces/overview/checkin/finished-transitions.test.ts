import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { checkinSchema } from "./contract";
import { dispatch, epoch, fixture, iso } from "./fixture";

function issueEvent(
  id: number,
  issueKey: string,
  at: number,
  kind: "issue.created" | "issue.updated" | "issue.closed",
  status: string,
  fields?: string[],
  options: {
    actor?: string;
    withheld?: string[];
    transaction_id?: string;
    resolvedPriority?: number;
  } = {}
) {
  return {
    ...dispatch(
      String(id),
      kind,
      at,
      { status },
      {
        issueKey,
        actor: options.actor ?? "editor@example.test",
        actorKind: "user",
      }
    ),
    changed: fields === undefined ? "" : JSON.stringify(fields),
    withheld: options.withheld,
    transaction_id: options.transaction_id,
    resolvedPriority: options.resolvedPriority?.toString(),
  };
}

async function checkin(
  get: (route: "", params: URLSearchParams) => Promise<Response>,
  from: number,
  to: number
) {
  const response = await get(
    "",
    new URLSearchParams({ project: "SPRUCE", from: iso(from), to: iso(to) })
  );
  expect(response.status).toBe(200);
  return checkinSchema.parse(await response.json());
}

function insertIssues(db: Database, keys: string[]) {
  const insert = db.query(
    "INSERT INTO issues (issue_key, project, title, status) VALUES (?, 'SPRUCE', ?, 'todo')"
  );
  for (const key of keys) insert.run(key, key);
}

test("finished transitions use proved history and count each issue once inside the window", async () => {
  const f = await fixture([
    issueEvent(1, "SPRUCE-1", -100, "issue.created", "todo"),
    issueEvent(2, "SPRUCE-1", 10, "issue.updated", "done", ["status"], {
      actor: "replacement@example.test",
      withheld: ["actor"],
    }),
    issueEvent(3, "SPRUCE-1", 20, "issue.closed", "done", ["status"]),
    issueEvent(4, "SPRUCE-1", 30, "issue.updated", "todo", ["status"]),
    issueEvent(5, "SPRUCE-1", 40, "issue.closed", "done", ["status"]),
    issueEvent(6, "SPRUCE-2", 12, "issue.updated", "done", ["resolved_priority"]),
    issueEvent(7, "SPRUCE-3", 15, "issue.created", "done"),
    issueEvent(8, "SPRUCE-4", 18, "issue.closed", "done", ["status"]),
    issueEvent(9, "SPRUCE-5", -100, "issue.created", "todo"),
    issueEvent(10, "SPRUCE-5", 90, "issue.closed", "done", ["status"]),
    issueEvent(11, "SPRUCE-6", -5, "issue.created", "in_progress"),
    issueEvent(12, "SPRUCE-6", 50, "issue.updated", "done", ["status"], {
      withheld: ["payload.status"],
    }),
    issueEvent(13, "SPRUCE-6", 51, "issue.closed", "done", ["status"]),
    issueEvent(14, "SPRUCE-7", -100, "issue.created", "todo"),
    issueEvent(15, "SPRUCE-7", 70, "issue.updated", "done", ["status"], {
      withheld: ["payload.changed"],
    }),
    issueEvent(16, "MAPLE-3001", -100, "issue.created", "todo"),
    issueEvent(17, "MAPLE-3001", 21, "issue.closed", "done", ["status"]),
  ]);
  try {
    insertIssues(f.db, [
      "SPRUCE-1",
      "SPRUCE-2",
      "SPRUCE-3",
      "SPRUCE-4",
      "SPRUCE-5",
      "SPRUCE-6",
      "SPRUCE-7",
      "SPRUCE-8",
    ]);
    f.db.run(
      `INSERT INTO checkin_dispatch (seq,issue_key,kind,at,observed,actor_kind,text,state,summary)
       VALUES (18,'SPRUCE-8','issue.updated',?,?,'user','','done',0)`,
      [epoch + 75, epoch + 76]
    );
    const result = await checkin(f.get, 10, 90);
    expect(result.counts?.finished).toBe(1);
    expect(result.doneByIssue?.rows.map(({ key }) => key)).toEqual(["SPRUCE-1"]);
    // Five changes have an unknown status change: SPRUCE-4 at 18, SPRUCE-6 at 50 and 51, SPRUCE-7
    // at 70 and SPRUCE-8 at 75. The route carries both unverified counts.
    expect(result.counts).toMatchObject({
      finishedUnverified: 4,
      stateChanges: 3,
      stateChangesUnverified: 5,
    });
    expect(result.claims.finished.state).toBe("partial");
    const changes = new Map(result.changes.rows.map((row) => [row.at, row]));
    expect(changes.get(iso(10))).toMatchObject({
      actor: null,
      issueChanges: [
        { issueKey: "SPRUCE-1", previousStatus: "todo", status: "done", statusChanged: true },
      ],
    });
    expect(changes.get(iso(20))).toMatchObject({
      issueChanges: [{ statusChanged: false, alreadyDone: true }],
    });
    expect(changes.get(iso(18))).toMatchObject({
      issueChanges: [{ previousStatus: null, statusChanged: null }],
    });
    expect(changes.get(iso(50))).toMatchObject({
      issueChanges: [{ status: null, statusChanged: null }],
    });
    expect(changes.get(iso(51))).toMatchObject({
      issueChanges: [{ previousStatus: null, statusChanged: null }],
    });
    expect(changes.get(iso(70))).toMatchObject({
      issueChanges: [{ changedFields: null, statusChanged: null }],
    });
    expect(changes.get(iso(75))).toMatchObject({
      issueChanges: [{ status: "done", statusChanged: null }],
    });
    expect(changes.has(iso(90))).toBe(false);
  } finally {
    f.close();
  }
});

test("finished transitions keep the issues in a bulk edit together and report each change", async () => {
  const f = await fixture([
    issueEvent(1, "SPRUCE-1", 60, "issue.updated", "done", ["priority", "resolved_priority"], {
      resolvedPriority: 3,
    }),
    issueEvent(2, "SPRUCE-2", 60, "issue.updated", "todo", ["priority_from", "resolved_priority"], {
      resolvedPriority: 3,
    }),
    issueEvent(3, "SPRUCE-3", 59, "issue.updated", "done", ["title"]),
    issueEvent(4, "SPRUCE-4", 61, "issue.updated", "done", ["resolved_priority"], {
      resolvedPriority: 3,
    }),
    issueEvent(5, "SPRUCE-5", 60, "issue.updated", "done", ["resolved_priority"], {
      actor: "another-editor@example.test",
      resolvedPriority: 3,
    }),
    issueEvent(6, "SPRUCE-6", 60, "issue.updated", "done", ["resolved_priority"], {
      withheld: ["actor"],
      resolvedPriority: 3,
    }),
    issueEvent(7, "SPRUCE-7", -5, "issue.created", "in_progress"),
    issueEvent(8, "SPRUCE-7", 62, "issue.closed", "done", ["status", "resolved_priority"], {
      transaction_id: "edit-1",
    }),
    issueEvent(9, "SPRUCE-8", -5, "issue.created", "todo"),
    issueEvent(10, "SPRUCE-8", 63, "issue.closed", "done", ["status"], {
      transaction_id: "edit-1",
    }),
    issueEvent(11, "SPRUCE-9", -5, "issue.created", "todo"),
    issueEvent(12, "SPRUCE-9", 62, "issue.closed", "done", ["status"], {
      transaction_id: "edit-2",
    }),
    issueEvent(13, "SPRUCE-1", -10, "issue.created", "done", undefined, { resolvedPriority: 2 }),
    issueEvent(14, "SPRUCE-10", 62, "issue.updated", "todo", ["resolved_priority"], {
      resolvedPriority: 1,
    }),
  ]);
  try {
    insertIssues(f.db, [
      "SPRUCE-1",
      "SPRUCE-2",
      "SPRUCE-3",
      "SPRUCE-4",
      "SPRUCE-5",
      "SPRUCE-6",
      "SPRUCE-7",
      "SPRUCE-8",
      "SPRUCE-9",
      "SPRUCE-10",
    ]);
    const result = await checkin(f.get, 0, 100);
    expect(result.counts?.changes).toBe(8);
    expect(result.counts).toMatchObject({ finished: 3, stateChanges: 3 });
    expect(result.counts?.finishedUnverified).toBeUndefined();
    expect(result.changes.rows.filter((row) => row.grouping !== undefined)).toMatchObject([
      {
        grouping: "inferred",
        issueCount: 2,
        actor: "editor@example.test",
        at: iso(60),
        issueChanges: [
          {
            issueKey: "SPRUCE-1",
            changedFields: ["priority", "resolved_priority"],
            alreadyDone: true,
            statusChanged: false,
            resolvedPriority: { from: 2, to: 3 },
          },
          {
            issueKey: "SPRUCE-2",
            changedFields: ["priority_from", "resolved_priority"],
            alreadyDone: false,
            statusChanged: false,
            resolvedPriority: { from: null, to: 3 },
          },
        ],
      },
      {
        grouping: "native",
        issueCount: 2,
        at: iso(62),
        fieldCounts: [
          { field: "resolved_priority", issueCount: 1 },
          { field: "status", issueCount: 2 },
        ],
        issueChanges: [
          {
            issueKey: "SPRUCE-7",
            changedFields: ["resolved_priority", "status"],
            previousStatus: "in_progress",
            statusChanged: true,
          },
          {
            issueKey: "SPRUCE-8",
            at: iso(63),
            changedFields: ["status"],
            previousStatus: "todo",
            statusChanged: true,
          },
        ],
      },
    ]);
    expect(
      result.changes.rows
        .filter((row) => row.grouping === undefined)
        .map(({ issueKey, actor, at }) => ({ issueKey, actor, at }))
    ).toEqual(
      expect.arrayContaining([
        { issueKey: "SPRUCE-4", actor: "editor@example.test", at: iso(61) },
        { issueKey: "SPRUCE-5", actor: "another-editor@example.test", at: iso(60) },
        { issueKey: "SPRUCE-6", actor: null, at: iso(60) },
        { issueKey: "SPRUCE-9", actor: "editor@example.test", at: iso(62) },
        { issueKey: "SPRUCE-10", actor: "editor@example.test", at: iso(62) },
      ])
    );
    expect(result.doneByIssue?.rows.map(({ key }) => key)).toEqual([
      "SPRUCE-7",
      "SPRUCE-8",
      "SPRUCE-9",
    ]);
  } finally {
    f.close();
  }
});

test("Check-in groups mixed-field edits without a transaction ID", async () => {
  const f = await fixture([
    issueEvent(1, "SPRUCE-1", 40, "issue.updated", "todo", ["priority"]),
    issueEvent(2, "SPRUCE-2", -5, "issue.created", "todo"),
    issueEvent(3, "SPRUCE-2", 40, "issue.updated", "in_progress", ["status", "priority"]),
    issueEvent(4, "SPRUCE-1", 140, "issue.updated", "todo", ["priority"]),
    issueEvent(5, "SPRUCE-2", 140, "issue.updated", "done", ["status", "priority"]),
    issueEvent(6, "SPRUCE-1", 140, "issue.updated", "todo", ["priority"]),
  ]);
  try {
    insertIssues(f.db, ["SPRUCE-1", "SPRUCE-2"]);
    for (const [from, to, at] of [
      [0, 100, 40],
      [100, 200, 140],
    ] as const) {
      const result = await checkin(f.get, from, to);
      expect(result.changes.rows.length).toBe(1);
      expect(result.counts?.changes).toBe(1);
      const [change] = result.changes.rows;
      expect(change).toMatchObject({
        actor: "editor@example.test",
        at: iso(at),
        grouping: "inferred",
        issueCount: 2,
      });
      expect(change?.fieldCounts).toEqual([
        { field: "priority", issueCount: 2 },
        { field: "status", issueCount: 1 },
      ]);
    }
  } finally {
    f.close();
  }
});

test("Check-in groups edits by known actor and time when one field list is withheld", async () => {
  const f = await fixture([
    issueEvent(1, "SPRUCE-1", 40, "issue.updated", "todo", ["priority"]),
    issueEvent(2, "SPRUCE-2", 40, "issue.updated", "todo", ["status"], {
      withheld: ["payload.changed"],
    }),
  ]);
  try {
    insertIssues(f.db, ["SPRUCE-1", "SPRUCE-2"]);
    const result = await checkin(f.get, 0, 100);
    expect(result.changes.rows).toHaveLength(1);
    expect(result.changes.rows[0]).toMatchObject({
      actor: "editor@example.test",
      at: iso(40),
      grouping: "inferred",
      issueCount: 2,
      issueChanges: [
        { issueKey: "SPRUCE-1", changedFields: ["priority"] },
        { issueKey: "SPRUCE-2", changedFields: null },
      ],
    });
    expect(result.changes.rows[0]?.fieldCounts).toBeUndefined();
  } finally {
    f.close();
  }
});

test("Check-in groups native edits with withheld evidence and omits unknown field totals", async () => {
  const f = await fixture([
    issueEvent(1, "SPRUCE-1", 40, "issue.updated", "todo", ["priority"], {
      transaction_id: "edit-1",
    }),
    issueEvent(2, "SPRUCE-2", 40, "issue.updated", "in_progress", ["status"], {
      transaction_id: "edit-1",
      withheld: ["actor", "payload.changed"],
    }),
  ]);
  try {
    insertIssues(f.db, ["SPRUCE-1", "SPRUCE-2"]);
    const result = await checkin(f.get, 0, 100);
    expect(result.changes.rows).toMatchObject([
      {
        actor: null,
        grouping: "native",
        issueCount: 2,
        issueChanges: [
          { issueKey: "SPRUCE-1", changedFields: ["priority"] },
          { issueKey: "SPRUCE-2", actor: null, changedFields: null },
        ],
      },
    ]);
    expect(result.changes.rows[0]?.fieldCounts).toBeUndefined();
  } finally {
    f.close();
  }
});
