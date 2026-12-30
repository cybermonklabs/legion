import { expect, test } from "bun:test";
import { pageSize } from "../../../shared/contract";
import { fixtureCut, overviewFixture } from "./claims-fixture";
import { stuckOverviewPath, stuckOverviewSchema } from "./stuck-contract";

const iso = (at: number) => new Date(at).toISOString();
const hour = 3_600_000;

function recordPullReview(fixture: Awaited<ReturnType<typeof overviewFixture>>) {
  const reviewedAt = fixtureCut.to - 3 * hour;
  const receivedAt = reviewedAt + 5_000;
  fixture.db.run(
    `INSERT INTO pulls_event (repo, number, undated, timeline, id, visible, received, kind, label, outcome)
      VALUES ('example/overview', 12, 0, ?, 'review:29', ?, ?, 'review', 'sample-reviewer', 'commented')`,
    [reviewedAt, receivedAt, receivedAt]
  );
  return reviewedAt;
}

for (const hours of [24, 168]) {
  test(`stuck work uses the selected issue tree at the same cutoff over ${hours} hours`, async () => {
    const fixture = await overviewFixture();
    try {
      const reviewedAt = recordPullReview(fixture);
      const response = await fixture.get("/api/overview/stuck", {
        root: "DEMO-2",
        from: iso(fixtureCut.to - hours * hour),
        to: iso(fixtureCut.to),
      });
      expect(response.status).toBe(200);
      expect(response.body).toMatchObject({
        receipt: {
          scope: { kind: "roots", roots: ["DEMO-2"] },
          window: { from: iso(fixtureCut.to - hours * hour), to: iso(fixtureCut.to) },
        },
        asOf: iso(fixtureCut.to),
        total: null,
        recordedCount: 2,
        rows: [
          {
            item: { kind: "issue", key: "DEMO-2" },
            waitsOn: { href: "dispatch://DEMO-6", since: iso(fixtureCut.from + hour) },
          },
          {
            item: { kind: "pull", number: 12, href: "https://github.com/example/overview/pull/12" },
            lastMovedAt: iso(reviewedAt),
          },
        ],
      });
    } finally {
      fixture.close();
    }
  });
}

test("a recorded issue step one millisecond inside two hours removes the issue from the list", async () => {
  const fixture = await overviewFixture();
  try {
    recordPullReview(fixture);
    const step = fixtureCut.to - 2 * hour;
    fixture.db.run(
      `INSERT INTO checkin_dispatch (issue_key, kind, at, observed, actor_kind, object_id, text, summary)
        VALUES ('DEMO-2', 'comment.created', ?, ?, 'user', 'boundary-comment', 'Investigated the failure.', 0)`,
      [step, step + 1_000]
    );
    const read = () => fixture.get("/api/overview/stuck", { root: "DEMO-2" });
    const atBoundary = await read();
    expect(atBoundary.status).toBe(200);
    expect(atBoundary.body).toMatchObject({
      rows: expect.arrayContaining([
        expect.objectContaining({
          item: expect.objectContaining({ kind: "issue", key: "DEMO-2" }),
          lastMovedAt: iso(step),
        }),
      ]),
    });

    fixture.db.run("UPDATE checkin_dispatch SET at = ? WHERE object_id = 'boundary-comment'", [
      step + 1,
    ]);
    const movedMoreRecently = await read();
    expect(movedMoreRecently.status).toBe(200);
    expect(movedMoreRecently.body).toMatchObject({
      rows: [{ item: { kind: "pull", number: 12 } }],
    });
  } finally {
    fixture.close();
  }
});

test("the actor who recorded a prerequisite claim does not establish the next actor", async () => {
  const fixture = await overviewFixture();
  try {
    const at = fixtureCut.to - 3 * hour;
    fixture.db.run(
      `INSERT INTO checkin_dispatch (issue_key, kind, at, observed, actor, actor_kind, text, summary)
        VALUES ('DEMO-6', 'issue.claimed', ?, ?, 'sample-operator', 'user', '', 0)`,
      [at, at]
    );
    const response = await fixture.get(stuckOverviewPath, { root: "DEMO-2" });
    expect(response.status).toBe(200);
    const page = stuckOverviewSchema.parse(response.body);
    expect(page.rows).toMatchObject([
      {
        item: { kind: "issue", key: "DEMO-2" },
        waitsOn: { href: "dispatch://DEMO-6" },
        nextActor: { label: null, href: null, reason: expect.any(String) },
      },
    ]);
  } finally {
    fixture.close();
  }
});

test("an experiment scope never widens the stuck-work list to issues from other scopes", async () => {
  const fixture = await overviewFixture();
  try {
    const response = await fixture.get("/api/overview/stuck", {
      root: null,
      experiment: "case-one",
    });
    expect(response.status).toBe(200);
    expect(response.body).toMatchObject({
      receipt: { scope: { kind: "experiments", ids: ["case-one"] } },
      rows: [],
      total: null,
      recordedCount: 0,
    });
  } finally {
    fixture.close();
  }
});

test("stuck work continues the same scope and observation without losing or repeating issues", async () => {
  const fixture = await overviewFixture();
  try {
    const keys = Array.from({ length: pageSize + 1 }, (_, index) => `DEMO-${1000 + index}`);
    for (const key of keys) {
      fixture.db.run("INSERT INTO issues VALUES (?, 'DEMO', 'Synthetic issue', 'todo')", [key]);
      fixture.db.run("INSERT INTO issue_ancestors VALUES ('DEMO-2', ?)", [key]);
      fixture.db.run(
        `INSERT INTO overview_work_snapshot
          (issue_key, at, event_id, observed_at, title, status, state, created, ancestors, source)
          VALUES (?, ?, 1, ?, 'Synthetic issue', 'todo', 'open', 1, '["DEMO-2"]', 'dispatch')`,
        [key, fixtureCut.from, fixtureCut.from]
      );
    }
    const query = {
      root: "DEMO-2",
      from: iso(fixtureCut.to - 24 * hour),
      to: iso(fixtureCut.to),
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
  } finally {
    fixture.close();
  }
});
