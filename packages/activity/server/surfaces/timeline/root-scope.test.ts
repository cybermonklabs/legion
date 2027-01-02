import { expect, spyOn, test } from "bun:test";
import assert from "node:assert/strict";
import {
  timelineMoreSchema,
  timelineSchema,
  workTimeClassification,
} from "../../../shared/timeline";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import type { IssueRecord, MarkerRecord, MembershipRecord, Sources } from "../../sources/types";
import { migrations, refresh, routes } from "./index";
import { preparedTargets } from "./target-work";

const start = Date.UTC(2025, 3, 6);
const hour = 3_600_000;
const day = 24 * hour;
const end = start + 7 * day + 37;
const cut = { from: start, to: end, observedAt: end + 1_000 };
const root = "SAMPLE-1";
const outsider = "SAMPLE-90";
const child = (index: number) => `SAMPLE-${index + 100}`;
const issue = (key: string, ancestors: string[] = []): IssueRecord => ({
  key,
  project: "SAMPLE",
  title: key,
  status: "done",
  ancestors,
});

type FixtureMembership = MembershipRecord & { endedAt: number };

function link(
  issueKey: string,
  sessionId: string,
  startedAt: number,
  endedAt: number,
  host = "fixture-east"
): FixtureMembership {
  return {
    issueKey,
    host,
    sessionId,
    startedAt,
    endedAt,
    title: null,
    role: "worker",
    evidence: ["title"],
  };
}

function sources(
  issues: IssueRecord[],
  memberships: FixtureMembership[],
  markers: MarkerRecord[] = [],
  measured = true
): Sources {
  const sessions = [
    ...new Map(memberships.map((row) => [JSON.stringify([row.host, row.sessionId]), row])).values(),
  ];
  return {
    async *issues() {
      yield* issues;
    },
    async *memberships() {
      yield* memberships;
    },
    async *transcriptSpans() {
      for (const { host, sessionId, startedAt, endedAt } of sessions)
        yield { host, sessionId, from: startedAt, to: endedAt - 1 };
    },
    async *activity() {
      for (const { host, sessionId, startedAt } of sessions)
        yield { host, sessionId, at: startedAt, count: 1 };
    },
    async *intervalRevisions() {
      if (!measured) return;
      for (const { host, sessionId } of sessions)
        yield { host, sessionId, revision: "1", certified: true };
    },
    async *intervals() {
      if (!measured) return;
      for (const { host, sessionId, startedAt: from, endedAt: to } of sessions) {
        const interval = {
          from,
          to,
          state: "model",
          classifier: workTimeClassification.classifierVersion,
          revision: "1",
        };
        yield { host, sessionId, classified: interval, intervals: [interval] };
      }
    },
    async *markers() {
      yield* markers;
    },
    async coverage() {
      const state = measured ? ("complete" as const) : ("partial" as const);
      const through = measured ? end : start + hour;
      return [
        // The store proves which sessions belong to each issue through the cut.
        ...["issue links", "memberships"].map((source) => ({
          source,
          host: null,
          through: end,
          completeThrough: end,
          state: "complete" as const,
          detail: null,
        })),
        ...[...new Set(sessions.map(({ host }) => host))].flatMap((host) => [
          { source: "intervals", host, through: end, state: "complete" as const, detail: null },
          { source: "transcripts", host, through, state, detail: null },
        ]),
      ];
    },
    async transcript() {
      throw new Error("A scoped Timeline read must not query the live transcript");
    },
  };
}

async function exercise(
  inputs: Sources,
  run: (model: Model, get: (params: Record<string, string>) => Promise<Response>) => Promise<void>
) {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(inputs, cut, new AbortController().signal, refresh());
    const handle = createHandler(routes({ model, sources: inputs }));
    await run(model, (params) =>
      handle(
        new Request(`http://localhost/api/timeline?${new URLSearchParams(params)}`, {
          headers: { "Tailscale-User-Login": "fixture@example.test" },
        })
      )
    );
  } finally {
    model.close();
  }
}

function mark(issueKey: string, id: string, at: number, sessionId: string): MarkerRecord {
  return {
    issueKey,
    id,
    at,
    kind: "compaction",
    label: "Context compacted",
    href: null,
    sessionId,
    host: "fixture-east",
  };
}

const markerWindow = {
  from: new Date(start + hour).toISOString(),
  to: new Date(start + 2 * hour).toISOString(),
};

test("reports a paged-away descendant's compactions once per event across the current root tree", async () => {
  const descendants = Array.from({ length: 54 }, (_, index) => issue(child(index), [root]));
  const hidden = "SAMPLE-153";
  const alsoHidden = "SAMPLE-152";
  const compactionAt = start + hour;
  const inputs = sources(
    [issue(root), ...descendants, issue(outsider)],
    [hidden, alsoHidden, outsider].map((key) => link(key, "shared", start, start + 3 * hour)),
    [
      mark(hidden, "first-event", compactionAt, "shared"),
      mark(alsoHidden, "first-event", compactionAt, "shared"),
      mark(hidden, "second-event", compactionAt, "shared"),
      mark(hidden, "before-window", compactionAt - 1, "shared"),
      mark(hidden, "at-window-end", start + 2 * hour, "shared"),
      mark(outsider, "outside-tree", compactionAt, "shared"),
    ],
    false
  );
  await exercise(inputs, async (_model, get) => {
    const legacy = timelineSchema.parse(await (await get({ root, ...markerWindow })).json());
    expect(legacy).not.toHaveProperty("recordedCompactions");
    expect(legacy.issues.rows.some(({ key }) => key === hidden || key === alsoHidden)).toBe(false);
    const response = await get({ root, ...markerWindow, compactions: "1" });
    expect(response.status).toBe(200);
    const body = await response.json();
    expect(body).toMatchObject({ recordedCompactions: 2 });
    const first = timelineSchema.parse(body);
    const cursor = first.issues.next;
    assert(cursor);
    const continuation = { root, ...markerWindow, cursor, generation: first.receipt.generation };
    const later = await get({ ...continuation, compactions: "1" });
    expect(later.status).toBe(200);
    const laterBody = await later.json();
    expect(laterBody).not.toHaveProperty("recordedCompactions");
    expect(timelineMoreSchema.parse(laterBody).issues.rows.some(({ key }) => key === hidden)).toBe(
      true
    );
    const withoutOptIn = await get(continuation);
    expect(withoutOptIn.status).toBe(200);
    expect(await withoutOptIn.json()).toEqual(laterBody);
  });
});

test("reports a scoped compaction when a pull takes its lane's bucket", async () => {
  const descendant = child(0);
  const at = start + hour + 1;
  const inputs = sources(
    [issue(root), issue(descendant, [root])],
    [link(descendant, "worker", start, start + 3 * hour)],
    [
      mark(descendant, "compacted", at, "worker"),
      {
        issueKey: descendant,
        id: "delivery",
        kind: "pull.merged",
        at,
        label: "Pull merged",
        href: null,
      },
    ],
    false
  );
  await exercise(inputs, async (_model, get) => {
    const legacy = await (await get({ root, ...markerWindow })).json();
    expect(legacy).not.toHaveProperty("recordedCompactions");
    expect(
      timelineSchema.parse(legacy).issues.rows.find(({ key }) => key === descendant)?.marks
    ).toEqual([{ bucket: 0, kind: "pull.merged" }]);
    const response = await get({ root, ...markerWindow, compactions: "1" });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({ recordedCompactions: 1 });
  });
});

test.each(["prepared", "fallback"] as const)(
  "counts only compactions attributed to a descendant at the event time (%s)",
  async (selection) => {
    const descendant = child(0);
    const claimStart = start + hour + 1;
    const claimRelease = claimStart + 2;
    const membership: FixtureMembership = {
      ...link(descendant, "worker", start, start + 3 * hour),
      evidence: ["claim"],
      claimPeriods: [{ from: claimStart, to: claimRelease }],
    };
    const inputs = sources(
      [issue(root), issue(descendant, [root])],
      [membership],
      [
        mark(descendant, "before-claim", claimStart - 1, "worker"),
        mark(descendant, "on-claim-start", claimStart, "worker"),
        mark(descendant, "on-claim-release", claimRelease, "worker"),
        {
          issueKey: descendant,
          id: "no-session",
          at: claimStart + 1,
          kind: "compaction",
          label: "Context compacted",
          href: null,
        },
      ],
      false
    );
    await exercise(inputs, async (model, get) => {
      const generation = model.current();
      assert(generation);
      if (selection === "fallback")
        model.db.run("UPDATE timeline_work_generation SET generation_id = 'previous'");
      expect(preparedTargets(model.db, generation.id, claimStart - 1)).toBe(
        selection === "prepared"
      );

      async function countAt(at: number) {
        const response = await get({
          root,
          from: new Date(at).toISOString(),
          to: new Date(at + 1).toISOString(),
          compactions: "1",
        });
        expect(response.status).toBe(200);
        return timelineSchema.parse(await response.json()).recordedCompactions;
      }

      expect({
        beforeClaim: await countAt(claimStart - 1),
        atClaimStart: await countAt(claimStart),
        withoutSession: await countAt(claimStart + 1),
        atRelease: await countAt(claimRelease),
      }).toEqual({ beforeClaim: 0, atClaimStart: 1, withoutSession: 0, atRelease: 0 });
    });
  }
);

test.each([false, true])("reads a root week within the row cap (shared: %s)", async (shared) => {
  const descendants = Array.from({ length: 56 }, (_, index) => issue(child(index), [root]));
  const memberships = Array.from({ length: 224 }, (_, index) => {
    const from = start + Math.floor(index / 32) * day;
    return link(
      child(index % 56),
      `worker-${Math.floor(index / 2)}`,
      from,
      from + day + 137,
      index % 2 === 0 ? "fixture-east" : "fixture-west"
    );
  });
  if (shared) {
    const repeated = memberships[0];
    assert(repeated);
    memberships.push({ ...repeated, issueKey: child(1) });
  }
  const inputs = sources(
    [issue(root), ...descendants, issue(outsider)],
    [...memberships, link(outsider, "outside", start, end)]
  );
  await exercise(inputs, async (model, get) => {
    const query = model.db.query.bind(model.db);
    const rowBudget = 2_500;
    let transferred = 0;
    let workRowsTransferred = 0;
    const meter = spyOn(model.db, "query").mockImplementation(((sql: string) => {
      const readsWork = /\b(?:timeline_target_hours|work_hours)\b/.test(sql);
      function countRows(count: number) {
        transferred += count;
        if (readsWork) workRowsTransferred += count;
      }
      return new Proxy(query(sql), {
        get(statement, key) {
          if (key === "all" || key === "values") {
            return (...args: Parameters<typeof statement.all>) => {
              const rows = statement[key](...args);
              countRows(rows.length);
              return rows;
            };
          }
          if (key === "get") {
            return (...args: Parameters<typeof statement.get>) => {
              const row = statement.get(...args);
              if (row !== null) countRows(1);
              return row;
            };
          }
          if (key === "iterate") {
            return function* (...args: Parameters<typeof statement.iterate>) {
              for (const row of statement.iterate(...args)) {
                countRows(1);
                yield row;
              }
            };
          }
          const value = Reflect.get(statement, key, statement);
          return typeof value === "function" ? value.bind(statement) : value;
        },
      });
    }) as typeof model.db.query);
    try {
      const rawWork = model.db
        .query("SELECT * FROM work_hours WHERE session_id LIKE 'worker-%'")
        .all();
      expect(rawWork).toHaveLength(5_600);
      expect(workRowsTransferred).toBe(rawWork.length);
      expect(transferred).toBeGreaterThanOrEqual(rowBudget);
      transferred = 0;
      workRowsTransferred = 0;

      const response = await get({ root, hours: "168", compactions: "1" });
      expect(response.status).toBe(200);
      const week = timelineSchema.parse(await response.json());
      expect(week.receipt.window).toEqual({
        from: "2025-04-06T00:00:00.037Z",
        to: "2025-04-13T00:00:00.037Z",
      });
      expect(week.totals).toMatchObject({
        issues: 57,
        sessions: 224,
        timeByPart: { work: 19_353_626_304 },
        partialWorkSessions: 0,
      });
      expect(week.issues.rows.some(({ key }) => key === outsider)).toBe(false);
      expect(workRowsTransferred).toBeGreaterThan(0);
      expect(transferred).toBeLessThan(rowBudget);
      const dayResponse = await get({ root, hours: "24" });
      expect(dayResponse.status).toBe(200);
      const lastDay = timelineSchema.parse(await dayResponse.json());
      expect(lastDay.totals).toMatchObject({ sessions: 64, timeByPart: { work: 2_764_803_200 } });
    } finally {
      meter.mockRestore();
    }
  });
});

test("a root week uses the union of overlapping claims on different descendants", async () => {
  const first = child(0);
  const second = child(1);
  const memberships = [
    [first, start + 1, start + 3 * hour],
    [second, start + 2 * hour, start + 4 * hour + 11],
  ] as const;
  const links = memberships.map(
    ([key, from, to]): FixtureMembership => ({
      ...link(key, "shared", start, end),
      evidence: ["claim"],
      claimPeriods: [{ from, to }],
    })
  );
  const inputs = sources([issue(root), issue(first, [root]), issue(second, [root])], links);
  await exercise(inputs, async (_model, get) => {
    const response = await get({ root, hours: "168" });
    expect(response.status).toBe(200);
    const week = timelineSchema.parse(await response.json());
    expect(week.totals).toMatchObject({ sessions: 1, timeByPart: { work: 14_399_974 } });
    expect(
      week.issues.rows.slice(0, 2).map(({ key, timeByPart }) => [key, timeByPart?.work])
    ).toEqual([
      [first, 10_799_963],
      [second, 7_200_011],
    ]);
  });
});
