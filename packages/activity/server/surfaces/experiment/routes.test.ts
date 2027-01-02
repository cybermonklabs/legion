import { describe, expect, test } from "bun:test";
import {
  replicaStatusUnavailable,
  type Scope,
  selectionParams,
  sessionsBeingAddedSource,
  workRemeasurementSource,
} from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { callerHeader, createHandler, routeRunner } from "../../http";
import type { Model } from "../../model";
import { workHours } from "../../model/work-sums";
import { experimentScopeSql, iso } from "../../selection";
import {
  type Experiment,
  type ExperimentList,
  modelCostUnverified,
  noToolHistory,
} from "./contract";
import { routes } from "./index";
import * as experimentRead from "./read";
import {
  day,
  experimentModel,
  fixtureProject,
  hour,
  measured,
  mergesRead,
  proofMerged,
  roleOf,
  sessionOf,
  standalone,
  uncounted,
  workHour,
} from "./read.fixture";
import { withSettings } from "./settings.fixture";

type Answered<T> = {
  status: number;
  body: T & { error?: { code: string; message: string; field?: string } };
};

async function answer<T>(
  model: Model,
  path: string,
  query: Record<string, string>
): Promise<Answered<T>> {
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    routeRunner(routes({ model }))
  );
  const result = await runner.run(
    new Request(`http://activity.test${path}?${new URLSearchParams(query)}`),
    "tester",
    new AbortController().signal
  );
  return { status: result.status, body: JSON.parse(result.body) };
}

type ListAnswer = ExperimentList;
const item = (model: Model, query: Record<string, string>, experiment = "forest-exp-a") =>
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

  test("both routes return the exact fixed window, including fractional seconds", async () => {
    const window = { from: "2026-12-26T19:09:00.123Z", to: "2026-12-27T00:09:00.456Z" };
    using overnight = experimentModel({ ...eightDays, to: Date.parse("2026-12-27T02:00:00Z") });
    for (const name of ["item", "list"] as const) {
      const read = await routesByName[name](overnight, window);
      expect([name, read.status, windowOf(name, read)]).toEqual([name, 200, window]);
    }
  });

  test("both routes give the same result for RFC 3339 offsets and lowercase separators", async () => {
    using model = experimentModel();
    const { db } = model;
    db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    mergesRead(model);
    proofMerged(model, 7, day.from + 1_000);

    const from = "2026-12-26T00:00:00.999750001Z";
    const to = "2026-12-26T00:00:01.000250001Z";
    for (const name of ["item", "list"] as const) {
      const read = routesByName[name];
      const utc = await read(model, { from, to });
      expect([utc.status, windowOf(name, utc)]).toEqual([200, { from, to }]);
      for (const offset of [
        { from: from.replace("Z", "+00:00"), to: to.replace("Z", "-00:00") },
        { from: from.replace("T", "t"), to: to.replace("Z", "z") },
        { from: from.toLowerCase(), to: to.toLowerCase() },
        {
          from: "2026-12-26T05:30:00.999750001+05:30",
          to: "2026-12-26T05:30:01.000250001+05:30",
        },
        {
          from: "2026-12-26T05:30:00.999750001+05:30",
          to: "2026-12-25T16:00:01.000250001-08:00",
        },
      ]) {
        expect(await read(model, offset)).toEqual(utc);
      }
    }
  });

  test.each([
    ["from", { from: "2026-02-30T00:00:00+05:30", to: "2026-03-02T00:00:00Z" }],
    ["to", { from: "2026-04-29T00:00:00Z", to: "2026-04-31T00:00:00-08:00" }],
  ] as const)("both routes identify an invalid calendar bound in %s", async (field, bounds) => {
    using model = experimentModel();
    for (const name of ["item", "list"] as const) {
      expect(refusal(await routesByName[name](model, bounds))).toEqual({
        status: 400,
        code: "invalid_selection",
        field,
      });
    }
  });

  test("both routes check the calendar before leap seconds and fractional precision", async () => {
    using model = experimentModel();
    const bounds = { from: "2026-11-16T09:00:00Z", to: "2026-11-18T09:00:00Z" };
    for (const read of Object.values(routesByName)) {
      for (const field of ["from", "to"] as const) {
        const invalid = await read(model, {
          ...bounds,
          [field]: "2026-02-30T23:59:60.1234567891Z",
        });
        expect({ ...refusal(invalid), message: invalid.body.error?.message }).toEqual({
          status: 400,
          code: "invalid_selection",
          field,
          message: "The date 2026-02-30 has an invalid day 30.",
        });
      }
    }
  });

  test.each([
    "2026-11-17T09:00:00+24:00",
    "2026-11-17T09:00:00+00:60",
    "2026-11-17T9:00:00Z",
    "2026-11-17 09:00:00Z",
    "2026-11-17T24:00:60Z",
    "2026-11-17T23:60:60.1234567891Z",
    "2026-11-17T23:59:60.1234567891+24:00",
    "2026-11-17T23:59:60+00:60",
  ])("both routes reject the malformed RFC 3339 bound %s", async (value) => {
    const bounds = { from: "2026-11-16T09:00:00.000Z", to: "2026-11-18T09:00:00.000Z" };
    using model = experimentModel({
      from: Date.parse("2026-11-15T00:00:00Z"),
      to: Date.parse("2026-11-19T00:00:00Z"),
    });
    for (const name of ["item", "list"] as const) {
      const read = routesByName[name];
      const valid = await read(model, bounds);
      expect([valid.status, windowOf(name, valid)]).toEqual([200, bounds]);
      for (const field of ["from", "to"] as const) {
        const invalid = await read(model, { ...bounds, [field]: value });
        expect(refusal(invalid)).toEqual({ status: 400, code: "invalid_selection", field });
        expect(invalid.body.error?.message).toBe(
          "Use an RFC 3339 timestamp with seconds and an offset."
        );
      }
    }
  });

  test.each(["2016-12-31T23:59:60Z", "2026-11-17T09:13:60Z", "2026-11-17t09:00:60.125+05:30"])(
    "both routes explain why they refuse the leap second in %s",
    async (value) => {
      using model = experimentModel();
      const bounds = { from: "2026-11-16T09:00:00Z", to: "2026-11-18T09:00:00Z" };
      for (const read of Object.values(routesByName)) {
        for (const field of ["from", "to"] as const) {
          const invalid = await read(model, { ...bounds, [field]: value });
          expect({ ...refusal(invalid), message: invalid.body.error?.message }).toEqual({
            status: 400,
            code: "invalid_selection",
            field,
            message: "leap seconds are not supported",
          });
        }
      }
    }
  );

  describe("fractional seconds beyond nine digits", () => {
    const bounds = { from: "2026-11-16T09:00:00.000Z", to: "2026-11-18T09:00:00.000Z" };
    for (const name of ["item", "list"] as const) {
      const read = routesByName[name];
      for (const field of ["from", "to"] as const) {
        test.each(["2026-11-17T09:00:00.0000000010Z", "2026-11-17t09:00:00.000000001000000z"])(
          `${name} normalizes zero padding at ${field} in %s`,
          async (value) => {
            using model = experimentModel({
              from: Date.parse(bounds.from),
              to: Date.parse(bounds.to),
            });
            const expected = { ...bounds, [field]: "2026-11-17T09:00:00.000000001Z" };
            const canonical = await read(model, expected);
            expect([canonical.status, windowOf(name, canonical)]).toEqual([200, expected]);
            expect(await read(model, { ...bounds, [field]: value })).toEqual(canonical);
          }
        );

        test.each([
          ["2016-12-31T23:59:60.1234567890Z", "leap seconds are not supported"],
          ["2016-12-31T23:59:60.1234567891Z", "leap seconds are not supported"],
          ["2026-11-17T09:00:00.0000000001Z", "fractional seconds must be exact to a nanosecond"],
          ["2026-11-17T09:00:00.00000000101Z", "fractional seconds must be exact to a nanosecond"],
        ] as const)(
          `${name} gives the timestamp error at ${field} in %s`,
          async (value, message) => {
            using model = experimentModel({
              from: Date.parse(bounds.from),
              to: Date.parse(bounds.to),
            });
            const invalid = await read(model, { ...bounds, [field]: value });
            expect({ ...refusal(invalid), message: invalid.body.error?.message }).toEqual({
              status: 400,
              code: "invalid_selection",
              field,
              message,
            });
          }
        );
      }
    }
  });

  test("the fractional upper bound includes the merge at the millisecond just inside it", async () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    mergesRead(model);
    const milliseconds = [999, 1000, 1001];
    for (const millisecond of milliseconds) proofMerged(model, millisecond, day.from + millisecond);
    const fromNs = 999_750_000n;
    const toNs = 1_000_250_000n;
    const included = milliseconds.filter((millisecond) => {
      const atNs = BigInt(millisecond) * 1_000_000n;
      return fromNs <= atNs && atNs < toNs;
    });
    const result = await item(model, {
      from: "2026-12-26T00:00:00.99975Z",
      to: "2026-12-26T00:00:01.00025Z",
    });
    expect(result.status).toBe(200);
    expect(result.body.delivered.pulls.map(({ number }) => number)).toEqual(included);
  });

  test.each([
    ["start", "00:00:00.0006Z", "01:00:00.000Z"],
    ["end", "00:00:00.000Z", "00:59:59.9994Z"],
  ] as const)(
    "a trimmed %s at an hour boundary uses the timed work rows",
    async (_edge, from, to) => {
      using model = experimentModel();
      const { db } = model;
      db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
      db.run("DELETE FROM uncounted_work");
      db.run("DELETE FROM work_hours");
      for (const row of workHours([day.from], [day.from + hour], day.from)) {
        db.run("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
          ...measured,
          row.hour,
          "message_wait",
          workTimeClassification.classifierVersion,
          row.ms,
          row.slope,
          row.edges,
        ]);
      }
      const result = await item(model, { from: `2026-12-26T${from}`, to: `2026-12-26T${to}` });
      expect(result.status).toBe(200);
      expect(result.body.total.parts?.waiting).toBe(3_599_999);
    }
  );

  test("rounds role states after adding fractional work from its sessions", async () => {
    using model = experimentModel();
    const { db } = model;
    db.run(
      "DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'no-coverage')"
    );
    db.run("DELETE FROM uncounted_work");
    db.run("DELETE FROM work_hours");
    db.run("INSERT INTO session_work_coverage VALUES ('box-1', 'no-coverage', ?)", [day.to]);
    for (const session of ["measured", "no-coverage"]) {
      for (const row of workHours([day.from], [day.from + 1_000], day.from)) {
        db.run("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
          "box-1",
          session,
          row.hour,
          "message_wait",
          workTimeClassification.classifierVersion,
          row.ms,
          row.slope,
          row.edges,
        ]);
      }
    }
    const result = await item(model, {
      from: "2026-12-26T00:00:00.0005Z",
      to: "2026-12-26T00:00:00.001Z",
    });
    expect(result.status).toBe(200);
    expect(result.body.roles.find(({ role }) => role === "prover")).toMatchObject({
      sessions: 2,
      parts: { waiting: 1 },
      states: { message_wait: 1 },
    });
  });

  test("narrowing the window preserves the original work states", async () => {
    using model = experimentModel();
    const { db } = model;
    db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    db.run("DELETE FROM uncounted_work");
    db.run("DELETE FROM work_hours");
    for (const [from, to, state] of [
      [0, 600, "model"],
      [600, 1_200, "message_wait"],
    ] as const) {
      for (const row of workHours([day.from + from], [day.from + to], day.from)) {
        db.run("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
          ...measured,
          row.hour,
          state,
          workTimeClassification.classifierVersion,
          row.ms,
          row.slope,
          row.edges,
        ]);
      }
    }
    const values = async (from: string, to: string) => {
      const result = await item(model, { from, to });
      expect(result.status).toBe(200);
      const { total } = result.body;
      return { work: total.parts?.work, waiting: total.parts?.waiting };
    };
    const wide = await values("2026-12-26T00:00:00Z", "2026-12-26T00:00:01.200Z");
    expect(wide).toEqual({ work: 600, waiting: 600 });
    const narrow = await values("2026-12-26T00:00:00.700000001Z", "2026-12-26T00:00:00.950Z");
    expect(narrow).toEqual({ work: 0, waiting: 250 });
    const belowHalfMs = await values("2026-12-26T00:00:00.700000001Z", "2026-12-26T00:00:00.7005Z");
    expect(belowHalfMs).toEqual({ work: 0, waiting: 0 });
  });

  test.each(["item", "list"] as const)(
    "%s keeps a positive window wholly inside one millisecond",
    async (name) => {
      using model = experimentModel();
      const window = {
        from: "2026-12-26T00:00:01.000000001Z",
        to: "2026-12-26T00:00:01.000000002Z",
      };
      const read = await routesByName[name](model, window);
      expect([read.status, windowOf(name, read)]).toEqual([200, window]);
    }
  );

  test("both routes refuse a fixed window longer than 168 hours with 400 INVALID_QUERY, and read exactly 168 whole hours as asked", async () => {
    using model = experimentModel(eightDays);
    const weekStart = day.to - 168 * hour;
    const week = { from: iso(weekStart), to: iso(day.to) };
    const longer = { ...week, from: iso(weekStart - hour) };
    const overByOneNanosecond = { ...week, to: `${week.to.slice(0, -1)}000001Z` };
    for (const name of ["item", "list"] as const) {
      const refused = await routesByName[name](model, longer);
      const exactRefusal = await routesByName[name](model, overByOneNanosecond);
      expect([exactRefusal.status, exactRefusal.body.error?.code]).toEqual([400, "INVALID_QUERY"]);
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

  test("both routes measure a rolling window back from the exact data cut", async () => {
    using model = experimentModel({ from: day.from - 7 * 24 * hour, to: day.to + 37 * 60_000 });
    for (const name of ["item", "list"] as const)
      for (const [hours, from] of [
        ["24", "2026-12-26T00:37:00.000Z"],
        ["168", "2026-12-20T00:37:00.000Z"],
      ] as const) {
        const read = await routesByName[name](model, { hours });
        expect({ name, hours, status: read.status, window: windowOf(name, read) }).toEqual({
          name,
          hours,
          status: 200,
          window: { from, to: "2026-12-27T00:37:00.000Z" },
        });
      }
  });

  test("the receipt preserves the exact read-model limit when a request crosses it", async () => {
    using model = experimentModel({ from: day.from + 20 * 60_000, to: day.to });
    const read = await item(model, {
      from: "2026-12-25T23:00:00.000Z",
      to: "2026-12-26T06:00:00.000Z",
    });
    expect(read.body.receipt.window).toEqual({
      from: "2026-12-26T00:20:00.000Z",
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

  test("both routes read the available part of an hour", async () => {
    using model = experimentModel({
      from: Date.parse("2026-12-26T00:20:00Z"),
      to: Date.parse("2026-12-26T00:50:00Z"),
    });
    const fixed = { from: "2026-12-26T00:22:00.001Z", to: "2026-12-26T00:22:00.003Z" };
    for (const name of ["item", "list"] as const) {
      const read = await routesByName[name](model, fixed);
      expect([name, read.status, windowOf(name, read)]).toEqual([name, 200, fixed]);
    }
  });
});

const fullWindow = { from: iso(day.from), to: iso(day.to) };

test("the item distinguishes an older work-sums generation from genuinely absent work", async () => {
  using model = experimentModel();
  model.db.run("DELETE FROM uncounted_work");
  const absent = (await item(model, fullWindow)).body;
  workHour(model, measured, day.from + hour);
  const current = (await item(model, fullWindow)).body;
  model.db.run("UPDATE generation SET work_sums_generation_id = 'older'");
  const older = (await item(model, fullWindow)).body;
  expect([absent.total.parts, current.total.parts?.work, older.total.parts]).toEqual([
    null,
    hour,
    null,
  ]);
  expect(older.total.workMsReason).toMatch(/\S/);
  expect(older.total.workMsReason).not.toBe(absent.total.workMsReason);
  expect(roleOf(older, "prover")?.workMsReason).not.toBe(roleOf(absent, "prover")?.workMsReason);
  expect(older.sources.sessions).toEqual(current.sources.sessions);
});

test("the item shows retained work of a session being measured again", async () => {
  using model = experimentModel();
  model.db.run("DELETE FROM uncounted_work");
  for (const start of [1, 2, 3, 4, 5, 6, 7]) workHour(model, measured, day.from + start * hour);
  const current = (await item(model, fullWindow)).body;
  model.db.run(
    `INSERT INTO session_work_history
     VALUES ('g', 'box-1', 'measured', ?, ?, 1, 'old-revision', 'new-revision')`,
    [day.from, day.to]
  );
  const refreshed = (await item(model, fullWindow)).body;
  const source = (body: Experiment) =>
    body.receipt.coverage.find(({ source }) => source === workRemeasurementSource);
  expect(source(current)).toBeUndefined();
  const receipt = source(refreshed);
  expect(receipt?.state).toBe("partial");
  expect(receipt?.detail).toMatch(standalone(7));
  expect(receipt?.detail).toMatch(standalone(1));
  expect(refreshed.total).toEqual(current.total);
});

test("the Experiment item reports incomplete work when a host has no committed transcript cutoff", async () => {
  using model = experimentModel();
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  model.db.run("DELETE FROM uncounted_work");
  model.db.run(
    "DELETE FROM experiment_memberships WHERE session_id IN ('no-coverage', 'unmeasured')"
  );
  for (const [member, start, duration] of [
    [measured, 2, 3],
    [uncounted, 1, 1],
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
    expect(body.perProof).toMatchObject({ usd: null, usdReason: modelCostUnverified, proofs: 1 });
    expect(sessionOf(body, "measured")).toMatchObject({ host: "box-1" });
    expect(roleOf(body, "reviewer")).toMatchObject({ parts: { work: hour }, workMsReason: null });
    expect(sessionOf(body, "uncounted")).toMatchObject({
      host: "box-2",
      workMs: hour,
      workMsReason: null,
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
  const scope = experimentScopeSql(
    model.db,
    "g",
    { kind: "experiments", ids: ["forest-exp-a"] },
    day.from,
    day.to
  );
  const gaps = () =>
    experimentRead.readWorkGaps(
      model.db,
      `WITH ${scope.members} SELECT * FROM scoped_experiment_members`,
      scope.bindings
    );
  const held = await readAt(previous, null, "A transcript load has not committed.");
  expect(gaps()).toEqual([
    { role: "prover", host: "box-1", sessionId: "measured", gap: "transcript" },
  ]);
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
  expect(roleOf(restored, "prover")?.states).toEqual({ model: 3 * hour });
  expect(roleOf(held, "reviewer")?.states).toEqual({ model: hour });
  const prover = roleOf(held, "prover");
  const session = sessionOf(held, "measured");
  expect({
    total: held.total.parts,
    prover: prover?.parts,
    states: prover?.states,
    session: session?.workMs,
    sessionParts: session?.parts,
    perProof: held.perProof.workMs,
  }).toEqual({
    total: null,
    prover: null,
    states: null,
    session: null,
    sessionParts: null,
    perProof: null,
  });

  expect(held.perProof.workMsReason).toBe<string | null | undefined>(held.total.workMsReason);
  const contexts = (body: Experiment) => [
    body.total.workMsReason,
    roleOf(body, "prover")?.workMsReason,
    sessionOf(body, "measured")?.workMsReason,
  ];
  model.db.run("UPDATE session_work_coverage SET complete_through = ? WHERE host = 'box-1'", [
    day.from + 4 * hour,
  ]);
  const short = (await item(model, window)).body;
  expect(gaps()).toEqual([{ role: "prover", host: "box-1", sessionId: "measured", gap: "short" }]);
  model.db.run("INSERT INTO uncounted_work VALUES ('box-1', 'measured', 'recovery_unavailable')");
  const recovery = (await item(model, window)).body;
  expect(gaps()).toEqual([
    { role: "prover", host: "box-1", sessionId: "measured", gap: "recovery" },
  ]);
  for (const reasons of [contexts(held), contexts(short), contexts(recovery)]) {
    expect(reasons[0]).toMatch(standalone(1));
    expect(reasons[1]).toMatch(standalone(1));
    expect(reasons[2]).toMatch(/\S/);
  }
  for (const [index, reason] of contexts(held).entries())
    expect(new Set([reason, contexts(short)[index], contexts(recovery)[index]]).size).toBe(3);
});

function measuredPair() {
  const model = experimentModel();
  model.db.run("DELETE FROM uncounted_work");
  model.db.run(
    "DELETE FROM experiment_memberships WHERE session_id IN ('no-coverage', 'unmeasured')"
  );
  model.db.run(
    "INSERT INTO coverage VALUES ('intervals','box-1',?1,'complete',NULL,?1), ('intervals','box-2',?1,'complete',NULL,?1)",
    [day.to]
  );
  for (const member of [measured, uncounted]) workHour(model, member, day.from + hour);
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  return model;
}

test.each([
  ["approximate", "approximate", null, /could not prove.*at the cut/i],
  ["held", "membership", day.to - hour, /membership.*could not be proved/i],
  ["unknown", "rowless", null, /holds no session row.*unknown/i],
] as const)(
  "the Experiment top row reports unknown work for %s session coverage",
  async (state, reason, dataAt, detail) => {
    using model = measuredPair();
    const before = await item(model, fullWindow);
    expect(before.status).toBe(200);
    expect(sessionOf(before.body, "measured")).toMatchObject({
      workMs: hour,
      parts: { work: hour },
    });

    model.db.run("INSERT INTO session_cut_notes VALUES ('box-1', 'measured', 'g', ?, ?, ?)", [
      state,
      reason,
      dataAt,
    ]);
    const { status, body } = await item(model, fullWindow);
    expect(status).toBe(200);
    const affected = sessionOf(body, "measured");
    expect(affected).toMatchObject({
      workMs: null,
      workMsReason: expect.stringMatching(detail),
      parts: null,
    });
    expect(affected).not.toHaveProperty("cutCoverage");
    expect(sessionOf(body, "uncounted")).toMatchObject({
      workMs: hour,
      workMsReason: null,
      parts: { work: hour },
    });
  }
);

function shortWork(model: Model) {
  model.db.run("UPDATE session_spans SET to_at = ? WHERE session_id = 'uncounted'", [
    day.to - hour,
  ]);
  model.db.run("UPDATE session_work_coverage SET complete_through = ? WHERE host = 'box-2'", [
    day.to - 30 * 60_000,
  ]);
}
const recovery = (model: Model) =>
  model.db.run("INSERT INTO uncounted_work VALUES ('box-2','uncounted','recovery_unavailable')");
const knownWork = [2 * hour, hour, hour, hour];
const unknownWork = [null, null, null, hour];

test.each([
  ["short certificate", shortWork, unknownWork, 0, 1],
  ["recovery with certificate", recovery, unknownWork, 0, 1],
  [
    "recovery without certificate",
    (model: Model) => {
      recovery(model);
      model.db.run("DELETE FROM session_work_coverage WHERE host = 'box-2'");
    },
    [null, null, undefined, hour],
    1,
    1,
  ],
  [
    "waiting",
    (model: Model) => {
      model.db.run(
        "INSERT INTO experiment_memberships VALUES ('forest-exp-a','box-2','waiting',NULL,'reviewer',?,NULL,'[\"experiment_path\"]')",
        [day.from]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-2','waiting',?,?)", [day.from, day.to]);
      model.db.run("INSERT INTO uncounted_work VALUES ('box-2','waiting','waiting')");
    },
    knownWork,
    1,
    1,
  ],
  [
    "held transcript",
    (model: Model) => {
      model.db.run(
        "UPDATE coverage SET complete_through = NULL WHERE source = 'transcripts' AND host = 'box-2'"
      );
    },
    unknownWork,
    0,
    1,
  ],
  [
    "unknown proof count",
    (model: Model) => model.db.run("DELETE FROM experiment_merge_reads"),
    knownWork,
    0,
    null,
  ],
  [
    "no work for the reviewer",
    (model: Model) => model.db.run("DELETE FROM work_hours WHERE host = 'box-2'"),
    [hour, null, undefined, hour],
    0,
    1,
  ],
  [
    "lagged cutoff",
    (model: Model) =>
      model.db.run(
        "UPDATE coverage SET complete_through = ? WHERE source = 'transcripts' AND host = 'box-1'",
        [day.to - 4 * hour]
      ),
    knownWork,
    0,
    1,
  ],
] as const)(
  "each cause reaches exactly the figures of its scope: %s",
  async (cause, change, work, unmeasured, proofs) => {
    using model = measuredPair();
    const before = await item(model, fullWindow);
    expect(before.status).toBe(200);
    expect(before.body.total.parts?.work).toBe(2 * hour);
    await change(model);
    const { status, body } = await item(model, fullWindow);
    expect(status).toBe(200);
    const reviewer = roleOf(body, "reviewer");
    const affected = sessionOf(body, "uncounted");
    const prover = roleOf(body, "prover");
    const covered = sessionOf(body, "measured");
    expect([
      body.total.parts?.work ?? null,
      reviewer?.parts?.work ?? null,
      affected?.workMs,
      covered?.workMs,
    ]).toEqual([...work]);
    expect(prover?.states).toEqual({ model: hour });
    expect(reviewer?.states).toEqual(work[1] === null ? null : { model: hour });
    expect(body.delivered.proofs).toBe(proofs);
    expect(body.perProof.workMs).toBe(proofs === null ? null : work[0]);
    expect(body.total.unmeasured).toBe(unmeasured);
    expect(reviewer?.unmeasured).toBe(unmeasured);
    expect(body.tools).toEqual({ state: "notRead", hosts: [], reason: noToolHistory });
    expect(body.cost).toMatchObject({ usd: null, usdReason: modelCostUnverified });
    expect(body.others).toBeNull();
    for (const [amount, reason] of [
      [work[0], body.total.workMsReason],
      [work[1], reviewer?.workMsReason],
      [work[2], affected?.workMsReason],
      [work[3], covered?.workMsReason],
    ] as const) {
      if (amount === null) expect(reason).toMatch(/\S/);
      else expect(reason).toBe(amount === undefined ? undefined : null);
    }
    for (const figure of [prover, reviewer, affected, covered].filter(
      (entry) => entry !== undefined
    ))
      expect(figure).toMatchObject({ usd: null, usdReason: modelCostUnverified });
    expect(body.perProof.usd).toBeNull();
    expect(body.perProof.usdReason).toBe<string | null | undefined>(
      proofs === null ? body.delivered.reason : modelCostUnverified
    );
    if (proofs === null || work[0] === null) expect(body.perProof.workMsReason).toMatch(/\S/);
    expect(body.perProof.workMsReason).toBe<string | null | undefined>(
      proofs === null ? body.delivered.reason : body.total.workMsReason
    );
    expect(body.sources.sessions).toEqual(before.body.sources.sessions);
    const cutoff = cause === "lagged cutoff" ? "2026-12-26T20:00:00.000Z" : null;
    expect([
      body.total.workMeasuredThrough,
      prover?.workMeasuredThrough,
      covered?.workMeasuredThrough,
      reviewer?.workMeasuredThrough,
    ]).toEqual([cutoff, cutoff, cutoff, null]);
    const receipt = (source: string) =>
      body.receipt.coverage.find((entry) => entry.host === "box-2" && entry.source === source);
    expect(receipt("transcripts")?.state).toBe(
      cause === "held transcript" ? "partial" : "complete"
    );
    expect(receipt("intervals")?.state).toBe(
      [
        "short certificate",
        "recovery with certificate",
        "recovery without certificate",
        "waiting",
        "held transcript",
      ].includes(cause)
        ? "partial"
        : "complete"
    );
  }
);

describe("the experiment list", () => {
  const whole = { from: iso(day.from), to: iso(day.to) };

  test.each([
    ["root", "FOREST-1"],
    ["related", "FOREST-2"],
    ["project", "FOREST"],
    ["experiment", "forest-exp-a"],
  ])("refuses the experiment list with a %s selector", async (field, value) => {
    using model = experimentModel();
    const unscoped = await list(model, { ...whole, scope: "all" });
    expect(unscoped.status).toBe(200);
    expect(unscoped.body.items.length).toBeGreaterThan(0);
    expect(refusal(await list(model, { ...whole, [field]: value }))).toEqual({
      status: 400,
      code: "invalid_selection",
      field,
    });
  });

  test("the chooser's OpenAPI parameters agree with requests to the real routes", async () => {
    using model = experimentModel();
    const handle = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
      createHandler(routes({ model }))
    );
    const get = (path: string, query = new URLSearchParams()) =>
      handle(
        new Request(`http://activity.test${path}?${query}`, {
          headers: { [callerHeader]: "tester" },
        })
      );
    const response = await get("/api/openapi.json");
    expect(response.status).toBe(200);
    const { paths } = await response.json();
    const advertised = (path: string): string[] =>
      paths[path].get.parameters.map(({ name }: { name: string }) => name);
    const listPath = "/api/experiment/list";
    const detailPath = "/api/experiment";
    const all = { kind: "all" } as const;
    const fixed = selectionParams({ scope: all, window: whole });
    fixed.set("limit", "1");
    fixed.set("offset", "0");
    const accepted = new Set<string>();
    for (const query of [selectionParams({ scope: all, window: { hours: 24 } }), fixed]) {
      const result = await get(listPath, query);
      expect(result.status).toBe(200);
      expect((await result.json()).items.length).toBeGreaterThan(0);
      for (const name of query.keys()) accepted.add(name);
    }
    const documented = advertised(listPath);
    expect(documented.sort()).toEqual([...accepted].sort());

    const experiment: Scope = { kind: "experiments", ids: ["forest-exp-a"] };
    const narrower: Scope[] = [
      { kind: "roots", roots: ["FOREST-1", "FOREST-2"] },
      { kind: "project", project: "FOREST" },
      experiment,
    ];
    for (const scope of narrower) {
      const fields = [...selectionParams({ scope, window: whole })].filter(
        ([name]) => !accepted.has(name)
      );
      expect(fields.length).toBeGreaterThan(0);
      for (const [name, value] of fields) {
        const probe = new URLSearchParams(whole);
        probe.set(name, value);
        const refused = await get(listPath, probe);
        expect(refusal({ status: refused.status, body: await refused.json() })).toEqual({
          status: 400,
          code: "invalid_selection",
          field: name,
        });
        expect(documented).not.toContain(name);
      }
    }

    const detail = selectionParams({ scope: experiment, window: whole });
    expect((await get(detailPath, detail)).status).toBe(200);
    for (const name of detail.keys()) expect(advertised(detailPath)).toContain(name);
  });

  const manyExperiments = (model: Model) => {
    const counts = new Map<string, number>([
      ["forest-exp-a", 4],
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
      .map(([experiment, sessions]) => ({
        label: `experiment:${experiment}`,
        experiment,
        sessions,
        sessions_unknown: null,
      }));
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
        body.total_unknown,
        body.limit,
        body.offset,
        body.items?.length,
        body.window,
      ])
    ).toEqual(
      offsets.map((offset) => [
        200,
        207,
        null,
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
    const earlier = { from: iso(day.from), to: window.from };
    const earlierList = await list(model, earlier);
    const earlierItem = await item(model, earlier, "linux-exp-b");
    expect(
      earlierList.body.items.find(({ experiment }) => experiment === "linux-exp-b")?.sessions
    ).toBe(2);
    expect(earlierItem.body.total.sessions).toBe(2);
    const listed = await list(model, window);
    const counts: [string, number | null][] = [];
    for (const { experiment } of listed.body.items)
      counts.push([
        experiment,
        (await item(model, window, experiment)).body.total?.sessions ?? null,
      ]);
    expect(listed.body.items.map(({ experiment, sessions }) => [experiment, sessions])).toEqual(
      counts
    );
    expect(counts).toEqual([
      ["forest-exp-a", 4],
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
          {
            label: "experiment:forest-exp-a",
            experiment: "forest-exp-a",
            sessions: 4,
            sessions_unknown: null,
          },
          {
            label: "experiment:linux-exp-b",
            experiment: "linux-exp-b",
            sessions: 1,
            sessions_unknown: null,
          },
        ],
      },
      {
        total: 2,
        items: [
          {
            label: "experiment:forest-exp-a",
            experiment: "forest-exp-a",
            sessions: null,
            sessions_unknown: detail,
          },
          {
            label: "experiment:linux-exp-b",
            experiment: "linux-exp-b",
            sessions: null,
            sessions_unknown: detail,
          },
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

  test("an empty chooser total is unknown only for membership-replica problems", async () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships");
    for (const [source, detail] of [
      ["events.graded_runs", replicaStatusUnavailable],
      ["transcripts.usage", replicaStatusUnavailable],
      ["legacy trial membership", "Legacy trials are not configured for this service."],
    ] as const) {
      model.db.run("INSERT INTO coverage VALUES (?, NULL, NULL, 'unknown', ?, NULL)", [
        source,
        detail,
      ]);
    }
    const coveredEmpty = await list(model, whole);
    model.db.run("INSERT INTO coverage VALUES (?, NULL, NULL, 'unknown', ?, NULL)", [
      "transcripts.sessions",
      replicaStatusUnavailable,
    ]);
    const refused = await list(model, whole);
    expect(coveredEmpty).toMatchObject({
      status: 200,
      body: { items: [], total: 0, total_unknown: null },
    });
    expect(refused).toMatchObject({
      status: 200,
      body: {
        items: [],
        total: null,
        total_unknown: {
          reason: "membership_refused",
          detail: "transcripts.sessions. Replica status unavailable. Results may be incomplete.",
        },
      },
    });
  });

  test("a rowless member's last event on the inclusive start keeps the experiment selectable", async () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships");
    model.db.run(
      `INSERT INTO experiment_memberships VALUES
        ('trial-edge','edge-host','last-event',NULL,'prover',?,?,'["experiment_path"]')`,
      [day.from, day.from + hour]
    );
    model.db.run(
      "INSERT INTO session_cut_notes VALUES ('edge-host','last-event','g','unknown','rowless',NULL)"
    );
    const equal = await list(model, { ...whole, from: "2026-12-26T01:00:00.000Z" });
    const after = await list(model, { ...whole, from: "2026-12-26T01:00:00.000000001Z" });
    expect(equal).toMatchObject({
      status: 200,
      body: {
        total: 1,
        items: [
          {
            label: "experiment:trial-edge",
            experiment: "trial-edge",
            sessions: null,
            sessions_unknown: expect.stringContaining("last-event"),
          },
        ],
      },
    });
    expect(after).toMatchObject({ status: 200, body: { total: 0, items: [] } });
  });

  test("offset paging reads the current generation and refuses a generation parameter", async () => {
    using model = experimentModel();
    const first = await list(model, { ...whole, limit: "1" });
    expect(first).toEqual({
      status: 200,
      body: {
        items: [
          {
            label: "experiment:forest-exp-a",
            experiment: "forest-exp-a",
            sessions: 4,
            sessions_unknown: null,
          },
        ],
        total: 2,
        total_unknown: null,
        sessions_partial: null,
        limit: 1,
        offset: 0,
        window: whole,
      },
    });
    const continuation = { ...whole, limit: "1", offset: "1" };
    const same = await list(model, continuation);
    expect(same.body.items.map(({ experiment }) => experiment)).toEqual(["linux-exp-b"]);
    model.db.run("UPDATE generation SET id = 'f', session_spans_generation_id = 'f'");
    model.db.run("DELETE FROM experiment_memberships WHERE experiment_id = 'linux-exp-b'");
    const refreshed = await list(model, continuation);
    expect([refreshed.status, refreshed.body.total, refreshed.body.items]).toEqual([200, 1, []]);
    expect(refusal(await list(model, { ...continuation, generation: "g" }))).toEqual({
      status: 400,
      code: "invalid_selection",
      field: "generation",
    });
  });

  test("list entries identify the counted experiments and disclose no repository or owner", async () => {
    using model = experimentModel();
    const { status, body } = await list(model, whole);
    expect(status).toBe(200);
    expect(body.items.map(({ experiment, sessions }) => [experiment, sessions])).toEqual([
      ["forest-exp-a", 4],
      ["linux-exp-b", 1],
    ]);
    for (const entry of body.items ?? [])
      expect(Object.keys(entry).filter((key) => /repo|owner/i.test(key))).toEqual([]);
  });
});
