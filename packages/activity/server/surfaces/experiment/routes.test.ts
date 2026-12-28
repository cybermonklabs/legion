import { describe, expect, test } from "bun:test";
import { sessionsBeingAddedSource } from "../../../shared/contract";
import { routeRunner } from "../../http";
import type { Model } from "../../model";
import { iso } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { routes } from "./index";
import * as experimentRead from "./read";
import {
  costHour,
  day,
  experimentModel,
  hour,
  measured,
  mergesRead,
  prepared,
  proofMerged,
  roleOf,
  sessionOf,
  uncounted,
  workHour,
} from "./read.fixture";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";

type Answered<T> = {
  status: number;
  body: T & { error?: { code: string; message: string; field?: string } };
};

async function answer<T>(
  model: Model,
  path: string,
  query: Record<string, string>
): Promise<Answered<T>> {
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "LINUX" }, () =>
    routeRunner(routes({ model } as unknown as SurfaceDependencies))
  );
  const result = await runner.run(
    new Request(`http://activity.test${path}?${new URLSearchParams(query)}`),
    "tester",
    new AbortController().signal
  );
  return { status: result.status, body: JSON.parse(result.body) };
}

type ListAnswer = {
  items: { id: string; sessions: number | null; sessionsReason: string | null }[];
  total: number;
  limit: number;
  offset: number;
  window: { from: string; to: string };
};
const item = (model: Model, query: Record<string, string>, experiment = "linux-exp-a") =>
  answer<Experiment>(model, "/api/experiment", { experiment, ...query });
const list = (model: Model, query: Record<string, string>) =>
  answer<ListAnswer>(model, "/api/experiment/list", query);
const refusal = ({ status, body }: Answered<unknown>) => ({
  status,
  code: body.error?.code,
  field: body.error?.field,
});
const windowOf = (path: "item" | "list", answered: Answered<unknown>) =>
  path === "item"
    ? (answered.body as Experiment).receipt?.window
    : (answered.body as ListAnswer).window;

describe("the Experiment routes' windows", () => {
  const eightDays = { from: day.to - 192 * hour, to: day.to };
  const routesByName = { item, list } as const;

  test("both routes refuse a fixed bound that is not a whole UTC hour with 400 INVALID_QUERY, naming the bound", async () => {
    using model = experimentModel(eightDays);
    for (const [name, route] of Object.entries(routesByName))
      expect({
        name,
        from: refusal(
          await route(model, { from: "2026-12-26T00:09:00.000Z", to: "2026-12-26T06:00:00.000Z" })
        ),
        to: refusal(
          await route(model, { from: "2026-12-26T00:00:00.000Z", to: "2026-12-26T06:00:30.000Z" })
        ),
      }).toEqual({
        name,
        from: { status: 400, code: "INVALID_QUERY", field: "from" },
        to: { status: 400, code: "INVALID_QUERY", field: "to" },
      });
  });

  test("both routes refuse a fixed window longer than 168 hours with 400 INVALID_QUERY, and read exactly 168 whole hours as asked", async () => {
    using model = experimentModel(eightDays);
    const week = { from: iso(day.to - 168 * hour), to: iso(day.to) };
    const longer = { from: iso(day.to - 169 * hour), to: iso(day.to) };
    for (const name of ["item", "list"] as const) {
      const refused = await routesByName[name](model, longer);
      const read = await routesByName[name](model, week);
      expect({ name, refused: [refused.status, refused.body.error?.code] }).toEqual({
        name,
        refused: [400, "INVALID_QUERY"],
      });
      expect({ name, status: read.status, window: windowOf(name, read) }).toEqual({
        name,
        status: 200,
        window: week,
      });
    }
  });

  test("its control: both routes read a fixed window of whole hours as it is", async () => {
    using model = experimentModel(eightDays);
    const window = { from: "2026-12-26T01:00:00.000Z", to: "2026-12-26T06:00:00.000Z" };
    for (const name of ["item", "list"] as const) {
      const read = await routesByName[name](model, window);
      expect({ name, status: read.status, window: windowOf(name, read) }).toEqual({
        name,
        status: 200,
        window,
      });
    }
  });

  test("both routes set a rolling window's bounds down to their whole UTC hours, and answer them", async () => {
    using model = experimentModel({ from: day.from - 7 * 24 * hour, to: day.to + 37 * 60_000 });
    for (const name of ["item", "list"] as const)
      for (const [hours, from] of [
        ["24", "2026-12-26T00:00:00.000Z"],
        ["168", "2026-12-20T00:00:00.000Z"],
      ] as const) {
        const read = await routesByName[name](model, { hours });
        expect({ name, hours, status: read.status, window: windowOf(name, read) }).toEqual({
          name,
          hours,
          status: 200,
          window: { from, to: "2026-12-27T00:00:00.000Z" },
        });
      }
  });

  test("a start the read model's coverage cut is set up to the next whole hour, so no hour before the data counts", async () => {
    using model = experimentModel({ from: day.from + 20 * 60_000, to: day.to });
    const read = await item(model, {
      from: "2026-12-25T23:00:00.000Z",
      to: "2026-12-26T06:00:00.000Z",
    });
    expect(read.body.receipt.window).toEqual({
      from: "2026-12-26T01:00:00.000Z",
      to: "2026-12-26T06:00:00.000Z",
    });
  });

  test("repository membership answers session figures but cannot supply a merge scope", async () => {
    using model = experimentModel();
    mergesRead(model);
    const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-26T06:00:00Z" };
    const id = "linux-exp-b";
    const historical = await item(model, window, id);
    const { total, roles, delivered, sources } = historical.body;
    expect(historical.status).toBe(200);
    expect(total.sessions).toBe(1);
    expect(roles.map((role) => [role.role, role.sessions])).toEqual([["prover", 1]]);
    expect(delivered.merges).toBeNull();
    expect(delivered.repositories).toEqual([]);
    expect(delivered.reason ?? "").toContain(id);
    expect(sources.merges.reason ?? "").toContain(id);

    model.db.run("UPDATE experiment_memberships SET evidence = ? WHERE experiment_id = ?", [
      '["experiment_path"]',
      id,
    ]);
    const bound = await item(model, window, id);
    expect(bound.status).toBe(200);
    expect(bound.body.total.sessions).toBe(1);
    expect(bound.body.delivered.merges).toBeNull();
    expect(bound.body.delivered.reason ?? "").toContain(id);
    expect(bound.body.delivered.reason).not.toBe(delivered.reason);
  });

  test("a window that holds no whole UTC hour of the read model is not available", async () => {
    const held = { from: day.from + 20 * 60_000, to: day.from + 50 * 60_000 };
    using model = experimentModel(held);
    const read = await item(model, { from: iso(day.from), to: iso(day.from + hour) });
    const message = read.body.error?.message ?? "";
    expect({
      status: read.status,
      code: read.body.error?.code,
      bounds: [iso(held.from), iso(held.to)].map((bound) => message.includes(bound)),
      wholeHour: /\b(whole|complete|full)\b.*\bhours?\b/i.test(message),
    }).toEqual({ status: 416, code: "window_unavailable", bounds: [true, true], wholeHour: true });
  });
});

test("the Experiment item reports incomplete work when a host has no committed transcript cutoff", async () => {
  using model = experimentModel();
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("DELETE FROM uncounted_work");
  model.db.run(
    "DELETE FROM experiment_memberships WHERE session_id IN ('no-coverage', 'unmeasured')"
  );
  for (const [member, start, duration, usd] of [
    [measured, 2, 3, 12],
    [uncounted, 1, 1, 7],
  ] as const) {
    const from = day.from + start * hour;
    const to = from + duration * hour;
    model.db.run(
      "UPDATE session_spans SET from_at = ?, to_at = ? WHERE (host, session_id) = (?, ?)",
      [from, to, ...member]
    );
    model.db.run(
      "UPDATE session_work_coverage SET complete_through = ? WHERE (host, session_id) = (?, ?)",
      [to + 2 * hour, ...member]
    );
    for (let at = from; at < to; at += hour) workHour(model, member, at);
    costHour(model, member, from, usd);
  }
  model.db.run("DELETE FROM coverage WHERE host IN ('box-1', 'box-2')");
  for (const source of ["transcripts", "intervals"])
    model.db.run(
      `INSERT INTO coverage VALUES (?1, 'box-1', ?2, 'complete', NULL, ?2),
        (?1, 'box-2', ?2, 'complete', NULL, ?2)`,
      [source, day.to]
    );

  const window = { from: iso(day.from), to: iso(day.to) };
  const readAt = async (through: number, cutoff: number | null, detail: string | null) => {
    model.db.run(
      `UPDATE coverage SET through = ?, complete_through = ?, detail = ?, state = ?
       WHERE host = 'box-1'`,
      [through, cutoff, detail, cutoff === day.to ? "complete" : "partial"]
    );
    const { status, body } = await item(model, window);
    expect(status).toBe(200);
    expect(body.total).toMatchObject({ sessions: 2, unmeasured: 0 });
    expect(body.delivered).toMatchObject({ merges: 1, proofs: 1 });
    expect(body.cost).toMatchObject({ usd: 19, usdReason: null });
    expect(body.perProof).toMatchObject({ usd: 19, usdReason: null, proofs: 1 });
    expect(roleOf(body, "prover")).toMatchObject({ usd: 12, usdReason: null });
    expect(sessionOf(body, "measured")).toMatchObject({ host: "box-1", usd: 12, usdReason: null });
    expect(roleOf(body, "reviewer")).toMatchObject({
      parts: { work: hour },
      workMsReason: null,
      usd: 7,
      usdReason: null,
    });
    expect(sessionOf(body, "uncounted")).toMatchObject({
      host: "box-2",
      workMs: hour,
      workMsReason: null,
      usd: 7,
      usdReason: null,
    });
    expect(body.receipt.coverage.filter((entry) => entry.host !== null)).toEqual(
      ["intervals", "transcripts"].flatMap((source) => [
        {
          source,
          host: "box-1",
          state: cutoff === day.to ? "complete" : "partial",
          through: iso(through),
          detail,
        },
        { source, host: "box-2", state: "complete", through: window.to, detail: null },
      ])
    );
    return body;
  };

  const previous = day.to - hour;
  const held = await readAt(previous, null, "A transcript load has not committed.");
  const lagged = await readAt(previous, previous, null);
  const restored = await readAt(day.to, day.to, null);
  for (const known of [lagged, restored]) {
    expect(known.total).toMatchObject({ parts: { work: 4 * hour }, workMsReason: null });
    expect(roleOf(known, "prover")).toMatchObject({
      parts: { work: 3 * hour },
      workMsReason: null,
    });
    expect(sessionOf(known, "measured")).toMatchObject({ workMs: 3 * hour, workMsReason: null });
    expect(known.perProof).toMatchObject({ workMs: 4 * hour, workMsReason: null });
  }
  const prover = roleOf(held, "prover");
  const session = sessionOf(held, "measured");
  expect({
    total: held.total.parts,
    prover: prover?.parts,
    session: session?.workMs,
    sessionParts: session?.parts,
    perProof: held.perProof.workMs,
  }).toEqual({ total: null, prover: null, session: null, sessionParts: null, perProof: null });

  const reason = experimentRead.workGapText({ short: 0, recovery: 0, transcript: 1 });
  const sessionReason = experimentRead.workSessionGapText("transcript");
  expect(reason).toBeTruthy();
  expect(reason).not.toBe(experimentRead.workGapText({ short: 1, recovery: 0, transcript: 0 }));
  expect(reason).not.toBe(experimentRead.workGapText({ short: 0, recovery: 1, transcript: 0 }));
  expect(sessionReason).toBeTruthy();
  expect(sessionReason).not.toBe(experimentRead.workSessionGapText("short"));
  expect(sessionReason).not.toBe(experimentRead.workSessionGapText("recovery"));
  expect([
    held.total.workMsReason,
    prover?.workMsReason,
    held.perProof.workMsReason,
    session?.workMsReason,
  ]).toEqual([reason, reason, reason, sessionReason]);
});

describe("the experiment list", () => {
  const whole = { from: iso(day.from), to: iso(day.to) };
  const manyExperiments = (model: Model) => {
    const counts = new Map<string, number>([
      ["linux-exp-a", 4],
      ["linux-exp-b", 1],
    ]);
    for (let index = 0; index < 205; index++) {
      const id = `trial-${String(index).padStart(3, "0")}`;
      const sessions = ((index * 5) % 7) + 1;
      counts.set(id, sessions);
      for (let n = 0; n < sessions; n++) {
        model.db.run(
          `INSERT INTO experiment_memberships VALUES (?, 'box-9', ?, NULL, 'prover', ?, NULL, '["experiment_path"]')`,
          [id, `${id}-${n}`, day.from]
        );
        model.db.run("INSERT INTO session_spans VALUES ('box-9', ?, ?, ?)", [
          `${id}-${n}`,
          day.from,
          day.to,
        ]);
      }
    }
    return [...counts]
      .sort(([a, m], [b, n]) => n - m || (a < b ? -1 : 1))
      .map(([id, sessions]) => ({ id, sessions, sessionsReason: null }));
  };

  test("offset pages of the default 50 hold each of 207 experiments once, in one order, beside the exact total", async () => {
    using model = experimentModel();
    const expected = manyExperiments(model);
    const offsets = [0, 50, 100, 150, 200, 250];
    const pages: Answered<ListAnswer>[] = [];
    for (const offset of offsets)
      pages.push(await list(model, { ...whole, offset: String(offset) }));
    expect(
      pages.map(({ status, body }) => [
        status,
        body.total,
        body.limit,
        body.offset,
        body.items?.length,
        body.window,
      ])
    ).toEqual(
      offsets.map((offset) => [
        200,
        207,
        50,
        offset,
        Math.max(0, Math.min(50, 207 - offset)),
        whole,
      ])
    );
    expect(pages.flatMap(({ body }) => body.items ?? [])).toEqual(expected);
    expect((await list(model, whole)).body).toEqual(pages[0]?.body as ListAnswer);
    const widest = await list(model, { ...whole, limit: "200" });
    expect([widest.body.limit, widest.body.items]).toEqual([200, expected.slice(0, 200)]);
  });

  test("a limit above 200, below 1 or not whole, or an offset below 0 or not whole, is refused with 400 INVALID_QUERY naming the key", async () => {
    using model = experimentModel();
    const cases = [
      ["limit", "201"],
      ["limit", "0"],
      ["limit", "2.5"],
      ["limit", "ten"],
      ["offset", "-1"],
      ["offset", "2.5"],
    ] as const;
    const refused: ReturnType<typeof refusal>[] = [];
    for (const [key, value] of cases)
      refused.push(refusal(await list(model, { ...whole, [key]: value })));
    expect(refused).toEqual(
      cases.map(([key]) => ({ status: 400, code: "INVALID_QUERY", field: key }))
    );
  });

  test("each experiment's count is the item route's session count for the same window", async () => {
    using model = experimentModel();
    const window = { from: iso(day.from + 6 * hour), to: iso(day.from + 12 * hour) };
    model.db.run(
      `INSERT INTO experiment_memberships VALUES ('linux-exp-b', 'box-3', 'ended', NULL, 'prover', ?, ?, '["experiment_path"]')`,
      [day.from, day.from + 6 * hour]
    );
    model.db.run("INSERT INTO session_spans VALUES ('box-3', 'ended', ?, ?)", [
      day.from,
      day.from + 6 * hour,
    ]);
    const listed = await list(model, window);
    const counts: [string, number | null][] = [];
    for (const { id } of listed.body.items ?? [])
      counts.push([id, (await item(model, window, id)).body.total?.sessions ?? null]);
    expect((listed.body.items ?? []).map(({ id, sessions }) => [id, sessions])).toEqual(counts);
    expect(counts).toEqual([
      ["linux-exp-a", 4],
      ["linux-exp-b", 1],
    ]);
  });

  test("while new sessions are being added, each count is unknown with that coverage's reason, and the total stays exact", async () => {
    using model = experimentModel();
    const complete = await list(model, whole);
    const detail = "Three made-up sessions wait for a later refresh.";
    model.db.run("INSERT INTO coverage VALUES (?, NULL, NULL, 'partial', ?, NULL)", [
      sessionsBeingAddedSource,
      detail,
    ]);
    const adding = await list(model, whole);
    expect([complete.body, adding.body].map(({ total, items }) => ({ total, items }))).toEqual([
      {
        total: 2,
        items: [
          { id: "linux-exp-a", sessions: 4, sessionsReason: null },
          { id: "linux-exp-b", sessions: 1, sessionsReason: null },
        ],
      },
      {
        total: 2,
        items: [
          { id: "linux-exp-a", sessions: null, sessionsReason: detail },
          { id: "linux-exp-b", sessions: null, sessionsReason: detail },
        ],
      },
    ]);
  });

  test("with no experiment membership read in the data set, the list is refused with 503 source_unavailable, not answered empty", async () => {
    using model = experimentModel();
    const read = await list(model, whole);
    model.db.run("DELETE FROM coverage WHERE source = 'experiment membership'");
    const unread = await list(model, whole);
    expect([
      [read.status, read.body.total],
      [unread.status, unread.body.error?.code],
    ]).toEqual([
      [200, 2],
      [503, "source_unavailable"],
    ]);
  });

  test("a page asked for another generation is refused with 409 stale_generation", async () => {
    using model = experimentModel();
    const same = await list(model, { ...whole, generation: "g" });
    const other = await list(model, { ...whole, generation: "f" });
    expect([same.status, other.status, other.body.error?.code]).toEqual([
      200,
      409,
      "stale_generation",
    ]);
  });

  test("list entries identify the counted experiments and disclose no repository or owner", async () => {
    using model = experimentModel();
    const { status, body } = await list(model, whole);
    expect(status).toBe(200);
    expect((body.items ?? []).map(({ id, sessions }) => [id, sessions])).toEqual([
      ["linux-exp-a", 4],
      ["linux-exp-b", 1],
    ]);
    for (const entry of body.items ?? [])
      expect(Object.keys(entry).filter((key) => /repo|owner/i.test(key))).toEqual([]);
  });
});
