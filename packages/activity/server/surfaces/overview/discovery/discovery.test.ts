import { Database } from "bun:sqlite";
import { expect, setSystemTime, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { errorSchema, type Scope } from "../../../../shared/contract";
import { callerHeader, createHandler } from "../../../http";
import { openReadModel, type ReadModel } from "../../../model";
import { migrate } from "../../../model/schema";
import { iso, withSelection } from "../../../selection";
import type { StoreReader } from "../../../sources/store";
import {
  type DiscoveryCandidate,
  discoveryCheckSchema,
  discoveryDecisionSchema,
  discoveryPageSize,
  discoverySchema,
} from "./contract";
import { discoveryDecisionRoute, discoveryPageRoute, readDiscovery } from "./index";
import { runDiscovery } from "./scan";
import { latestLeads, recordControllerResponse, saveDecision } from "./storage";

const directories = temporaryDirectories("activity-discovery", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
const to = Date.parse("2030-03-02T21:00:24.364Z");
const from = to - 86_400_000;
const at = to - 600_000;
const fifteenMinutes = 900_000;
const dispatchOrigin = "https://dispatch.example.com";
const roots: Scope = { kind: "roots", roots: ["DEMO-1"] };
const trial: Scope = { kind: "experiments", ids: ["trial-a"] };
const senders = {
  inScope: "0c1b2a39-4d5e-4f60-8a71-92b3c4d5e6f7",
  outOfScope: "1d2c3b4a-5e6f-4a70-9b81-a2c3d4e5f607",
};
const scopedLeadsBesideReviews = 3;

function fixture() {
  const dir = directories();
  const modelPath = join(dir, "model.sqlite");
  {
    using writer = new Database(modelPath, { create: true });
    migrate(writer);
    writer.run(
      "UPDATE generation SET id='gen', start_at=?, end_at=?, observed_at=?, published_at=?",
      [from, to, to, to]
    );
    writer.run(
      "INSERT INTO issues VALUES ('DEMO-1','DEMO','Root','in_progress'), ('DEMO-2','DEMO','Child','in_progress'), ('OTHER-1','OTHER','Elsewhere','in_progress')"
    );
    writer.run("INSERT INTO issue_ancestors VALUES ('DEMO-1','DEMO-2')");
    writer.run(
      `INSERT INTO memberships VALUES ('DEMO-2','right','same',NULL,NULL,?1,?2,'["parent"]'),
      ('OTHER-1','wrong','same',NULL,NULL,?1,?2,'["folder"]')`,
      [from, to]
    );
    writer.run(
      `INSERT INTO experiment_memberships VALUES
      ('trial-a','right','same',NULL,NULL,?1,?2,'["experiment_path"]'),
      ('trial-a','farm-1','free',NULL,NULL,?1,?2,'["experiment_path"]'),
      ('trial-b','wrong','same',NULL,NULL,?1,?2,'["experiment_path"]')`,
      [from, to]
    );
    writer.run(
      `INSERT INTO session_spans VALUES ('right','same',?1,?2), ('farm-1','free',?1,?2),
      ('wrong','same',?1,?2)`,
      [from, to]
    );
  }
  return { model: openReadModel(modelPath), modelPath, dbPath: join(dir, "discovery.sqlite") };
}

function publish(modelPath: string, id: string, ties: [string, string, string][] = []) {
  using writer = new Database(modelPath);
  writer.transaction(() => {
    writer.run("UPDATE generation SET id = ?", [id]);
    for (const [issue, host, session] of ties)
      writer.run(`INSERT INTO memberships VALUES (?, ?, ?, NULL, NULL, ?, ?, '["folder"]')`, [
        issue,
        host,
        session,
        from,
        to,
      ]);
  })();
}

function flood(sender: string, bucket: number, issueKeys: string[], first = bucket + 1_000) {
  return {
    sender,
    at: bucket,
    messages: 1879,
    recipients: 101,
    hosts: 7,
    first,
    last: bucket + 899_000,
    host: "farm-1",
    sessionId: "receiver",
    issueKeys,
  };
}

function span(host: string, sessionId: string) {
  return { host, sessionId, at: to - 1_000, elapsedMs: 4 * 3_600_000 };
}

function answer(ask: string, answeredAt: number) {
  return { issue: "DEMO-2", ask, at: answeredAt, elapsedMs: to - answeredAt };
}

function sources({ reviews = 1, floodAt = at - fifteenMinutes } = {}): Record<string, object[]> {
  return {
    "review-receipts": Array.from({ length: reviews }, (_, index) => ({
      repo: "demo/repo",
      number: index + 1,
      reviews: 8,
      first: "1",
      last: "8",
      at,
      issueKeys: ["DEMO-2"],
    })),
    "estimated-cost-input": ["right", "wrong"].map((host) => ({ host, sessionId: "same" })),
    "estimated-cost": ["right", "wrong"].map((host) => ({
      host,
      sessionId: "same",
      previous: 3,
      estimate: 12,
      at,
      hour: at - 1_000,
      unpriced: 0,
      issueKeys: ["DEMO-2"],
    })),
    "check-gap": [
      {
        repo: "demo/repo",
        runId: "42",
        attempt: 2,
        at,
        previousEnd: at - 17_366_250,
        issueKeys: ["DEMO-2"],
      },
    ],
    "message-flood": [
      flood(senders.inScope, floodAt, ["DEMO-2"]),
      flood(senders.outOfScope, floodAt, ["OTHER-1"]),
    ],
  };
}

function reader({
  rows = {},
  calls = [],
  fail = {},
  before = {},
}: {
  rows?: Record<string, object[]>;
  calls?: string[];
  fail?: Record<string, string>;
  before?: Record<string, () => void>;
}): StoreReader {
  return async function* (sql, _params, decode) {
    const name = /^-- discovery: ([\w-]+)/.exec(sql)?.[1] ?? "unknown";
    calls.push(name);
    before[name]?.();
    for (const row of rows[name] ?? []) yield decode(row);
    const fault = fail[name];
    if (fault) throw new Error(fault);
  };
}

function scan(model: ReadModel, dbPath: string, store: StoreReader) {
  return runDiscovery({ model, dbPath, store, dispatchOrigin });
}

function selection({ scope = roots, start = from, end = to } = {}) {
  return { scope, window: { from: iso(start), to: iso(end) } };
}

function view(model: ReadModel, dbPath: string, options: Parameters<typeof selection>[0] = {}) {
  return withSelection(model, selection(options), (read) => readDiscovery(model, read, { dbPath }));
}

function saved(dbPath: string, check: DiscoveryCandidate["check"]) {
  using db = new Database(dbPath, { readonly: true });
  return latestLeads(db)
    .filter((lead) => lead.check === check)
    .map(({ host, sessionId }) => [host, sessionId]);
}

function selectionQuery(scope: Scope, window: { from: string; to: string }) {
  const params = new URLSearchParams(window);
  if (scope.kind === "roots") for (const root of scope.roots) params.append("root", root);
  if (scope.kind === "experiments") for (const id of scope.ids) params.append("experiment", id);
  return params;
}

async function outcome(response: Response) {
  const error = errorSchema.safeParse(await response.json());
  return [response.status, error.success ? error.data.error.code : null];
}

test("a failed unlinked read does not hide other scoped leads or turn an unknown pending total into zero", async () => {
  const { model, dbPath } = fixture();
  try {
    const calls: string[] = [];
    const result = await scan(
      model,
      dbPath,
      reader({
        rows: sources(),
        calls,
        fail: { "unlinked-session": "Injected session source failure." },
      })
    );
    expect(result.checks.map(({ check }) => check).sort()).toEqual(
      [...discoveryCheckSchema.options].sort()
    );
    for (const { check } of result.checks) expect(calls).toContain(check);
    expect(result.checks.filter(({ error }) => error !== null)).toEqual([
      expect.objectContaining({
        check: "unlinked-session",
        error: "Injected session source failure.",
        hits: null,
      }),
    ]);
    const current = view(model, dbPath);
    expect(current.state).toBe("partial");
    expect(current.pending).toBeNull();
    expect(current.leads.map(({ check, host }) => [check, host]).sort()).toEqual(
      [
        ["review-receipts", null],
        ["estimated-cost", "right"],
        ["check-gap", null],
        ["message-flood", null],
      ].sort()
    );
    expect(current.leads.filter(({ check }) => check !== "review-receipts")).toHaveLength(
      scopedLeadsBesideReviews
    );
    const flooded = current.leads.find(({ check }) => check === "message-flood");
    expect(flooded).toMatchObject({ issueKeys: ["DEMO-2"], elapsedSeconds: 898 });
    for (const value of [senders.inScope, "1879", "101", "7"])
      expect(flooded?.text).toMatch(new RegExp(`(?:^|\\s)${value}(?:\\s|$)`));
    expect(current.leads.find(({ check }) => check === "check-gap")?.elapsedSeconds).toBe(
      17_366.25
    );
    expect(view(model, dbPath, { end: to - 1_000 })).toMatchObject({
      state: "not_scanned",
      scan: null,
      pending: null,
      leads: [],
    });
  } finally {
    model.close();
  }
});

test("a check that fails after it returned rows saves none of them", async () => {
  const { model, dbPath } = fixture();
  try {
    const result = await scan(
      model,
      dbPath,
      reader({ rows: sources(), fail: { "review-receipts": "Injected review failure." } })
    );
    expect(result.checks.find(({ check }) => check === "review-receipts")).toMatchObject({
      hits: null,
      error: "Injected review failure.",
    });
    expect(saved(dbPath, "review-receipts")).toEqual([]);
    expect(saved(dbPath, "check-gap")).toHaveLength(1);
  } finally {
    model.close();
  }
});

test("a message flood in the partial first 15-minute bucket is kept at the scan start, beside a later flood", async () => {
  const { model, dbPath } = fixture();
  try {
    const early = Math.floor(from / fifteenMinutes) * fifteenMinutes;
    const later = early + 4 * fifteenMinutes;
    expect(early).toBeLessThan(from);
    const result = await scan(
      model,
      dbPath,
      reader({
        rows: {
          "message-flood": [
            flood(senders.inScope, early, ["DEMO-2"], from + 1_000),
            flood(senders.inScope, later, ["DEMO-2"]),
          ],
        },
      })
    );
    expect(result.checks.find(({ check }) => check === "message-flood")).toMatchObject({
      error: null,
      hits: 2,
    });
    const floods = view(model, dbPath).leads.filter(({ check }) => check === "message-flood");
    expect(floods.map(({ occurredAt }) => occurredAt).sort()).toEqual([iso(from), iso(later)]);
  } finally {
    model.close();
  }
});

test("an ask answered again after a decision makes a new lead that shows it came back; another ask does not", async () => {
  const { model, dbPath } = fixture();
  try {
    const asks = {
      repeated: "6f1c041c-a1b2-4c3d-8e4f-0123456789ab",
      other: "2e3d4c5b-6a7f-4b81-8c92-b3d4e5f60718",
    };
    const waits = () => view(model, dbPath).leads.filter(({ check }) => check === "answered-wait");
    await scan(
      model,
      dbPath,
      reader({ rows: { "answered-wait": [answer(asks.repeated, at - 3_600_000)] } })
    );
    const [first] = waits();
    if (!first) throw new Error("The first scan saved no answered-wait lead.");
    {
      using db = new Database(dbPath, { readwrite: true });
      saveDecision(
        db,
        { leadId: first.id, action: "dismiss", reason: "The wait was released." },
        "reader@example.com"
      );
    }
    await scan(
      model,
      dbPath,
      reader({
        rows: {
          "answered-wait": [
            answer(asks.repeated, at - 1_800_000),
            answer(asks.other, at - 1_800_000),
          ],
        },
      })
    );
    const later = waits();
    const again = later.find(({ subject }) => subject?.includes(asks.repeated));
    expect(again?.id).not.toBe(first.id);
    expect(again).toMatchObject({
      occurredAt: iso(at - 1_800_000),
      decision: null,
      cameBack: {
        leadId: first.id,
        occurredAt: iso(at - 3_600_000),
        outcome: "dismissed",
        by: "reader@example.com",
      },
    });
    expect(later.find(({ subject }) => subject?.includes(asks.other))?.cameBack).toBeNull();
  } finally {
    model.close();
  }
});

test("a span the read model ties to an issue is not saved as unlinked; an untied one is", async () => {
  const { model, dbPath } = fixture();
  try {
    const result = await scan(
      model,
      dbPath,
      reader({ rows: { "unlinked-session": [span("right", "same"), span("farm-1", "free")] } })
    );
    expect(saved(dbPath, "unlinked-session")).toEqual([["farm-1", "free"]]);
    expect(result.checks.find(({ check }) => check === "unlinked-session")).toMatchObject({
      hits: 1,
      error: null,
      membershipGeneration: "gen",
    });
  } finally {
    model.close();
  }
});

test("a generation published during the scan screens unlinked spans against that generation and records it", async () => {
  const { model, modelPath, dbPath } = fixture();
  try {
    const result = await scan(
      model,
      dbPath,
      reader({
        rows: { "unlinked-session": [span("farm-1", "late-tie"), span("farm-1", "free")] },
        before: {
          "unlinked-session": () => publish(modelPath, "gen2", [["DEMO-2", "farm-1", "late-tie"]]),
        },
      })
    );
    expect(result.generation).toBe("gen");
    expect(result.checks.find(({ check }) => check === "unlinked-session")).toMatchObject({
      hits: 1,
      error: null,
      membershipGeneration: "gen2",
    });
    expect(saved(dbPath, "unlinked-session")).toEqual([["farm-1", "free"]]);
  } finally {
    model.close();
  }
});

test("the Needs attention count stays known for a newer generation and another window, keeps its scan time, and says when the scan covered another window", async () => {
  const { model, modelPath, dbPath } = fixture();
  try {
    const result = await scan(model, dbPath, reader({ rows: sources() }));
    const first = view(model, dbPath);
    expect(first).toMatchObject({ state: "complete", scan: { finishedAt: result.finishedAt } });
    expect(first.pending).toBe(first.leads.length);
    const narrower = view(model, dbPath, { start: at - 60_000 });
    expect(narrower).toMatchObject({ state: "partial", scan: { finishedAt: result.finishedAt } });
    expect(narrower.detail).toContain(`${result.from} to ${result.to}`);
    expect(narrower.pending).toBe(
      first.leads.filter(({ occurredAt }) => Date.parse(occurredAt) >= at - 60_000).length
    );
    publish(modelPath, "gen2");
    const newer = view(model, dbPath);
    expect(newer).toMatchObject({
      state: "complete",
      pending: first.pending,
      scan: { generation: "gen", finishedAt: result.finishedAt },
    });
    expect(newer.detail).not.toBeNull();
  } finally {
    model.close();
  }
});

test("a decision uses the edge caller, requires a dismissal reason, keeps the first decision and persists separately from the controller answer", async () => {
  const { model, dbPath } = fixture();
  try {
    await scan(model, dbPath, reader({ rows: sources() }));
    const lead = view(model, dbPath).leads.find(({ check }) => check === "review-receipts");
    if (!lead) throw new Error("Expected a scoped review receipt.");
    const handle = createHandler([discoveryDecisionRoute(model, dbPath)]);
    const post = (root: string, body: object, caller?: string) =>
      handle(
        new Request(
          `http://localhost/api/overview/discovery/decision?${selectionQuery(
            { kind: "roots", roots: [root] },
            selection().window
          )}&generation=gen`,
          {
            method: "POST",
            headers: {
              "Content-Type": "application/json",
              ...(caller ? { [callerHeader]: caller } : {}),
            },
            body: JSON.stringify(body),
          }
        )
      );
    expect((await post("DEMO-1", { leadId: lead.id, action: "confirm" })).status).toBe(401);
    expect(
      (await post("DEMO-1", { leadId: lead.id, action: "dismiss" }, "edge@example.com")).status
    ).toBe(400);
    expect(
      (
        await post(
          "DEMO-1",
          { leadId: lead.id, action: "confirm", maker: "spoof" },
          "edge@example.com"
        )
      ).status
    ).toBe(400);
    expect(
      (await post("OTHER-1", { leadId: lead.id, action: "confirm" }, "edge@example.com")).status
    ).toBe(404);
    const result = await post(
      "DEMO-1",
      { leadId: lead.id, action: "dismiss", reason: "Routine review." },
      "edge@example.com"
    );
    expect(result.status).toBe(200);
    const decision = discoveryDecisionSchema.parse(await result.json());
    expect(decision).toMatchObject({
      leadId: lead.id,
      maker: "edge@example.com",
      action: "dismiss",
      reason: "Routine review.",
    });
    expect(
      (await post("DEMO-1", { leadId: lead.id, action: "confirm" }, "other@example.com")).status
    ).toBe(409);
    const answeredAt = iso(at);
    const response = {
      leadId: lead.id,
      controllerSession: "test-controller",
      outcome: "acted",
      answer: "Inspected the review.",
      evidenceRef: "https://example.com/reply",
      answeredAt,
    } as const;
    recordControllerResponse(dbPath, response);
    expect(() =>
      recordControllerResponse(dbPath, { ...response, controllerSession: "another-controller" })
    ).toThrow();
    await scan(model, dbPath, reader({ rows: sources() }));
    expect(view(model, dbPath).leads.find(({ id }) => id === lead.id)).toMatchObject({
      decision,
      controllerResponse: {
        outcome: "acted",
        controllerSession: "test-controller",
        evidenceRef: "https://example.com/reply",
        answeredAt,
      },
    });
  } finally {
    model.close();
  }
});

test("a continuation keeps the scope; a cursor from another selection answers 400, and one from another scan, list or generation answers 409", async () => {
  const { model, modelPath, dbPath } = fixture();
  try {
    const reviews = discoveryPageSize + 2;
    const pending = reviews + scopedLeadsBesideReviews;
    await scan(model, dbPath, reader({ rows: sources({ reviews }) }));
    const initial = view(model, dbPath);
    expect(initial.pending).toBe(pending);
    expect(initial.leads).toHaveLength(discoveryPageSize);
    if (!initial.next) throw new Error("The first page has no next cursor.");
    const handle = createHandler([discoveryPageRoute(model, dbPath)]);
    const get = (cursor: string, query: Record<string, string> = {}, scope: Scope = roots) => {
      const params = selectionQuery(scope, selection().window);
      params.set("cursor", cursor);
      for (const [name, value] of Object.entries(query)) params.set(name, value);
      return handle(
        new Request(`http://localhost/api/overview/discovery?${params}`, {
          headers: { [callerHeader]: "edge@example.com" },
        })
      );
    };
    expect(
      await outcome(await get(initial.next, {}, { kind: "roots", roots: ["OTHER-1"] }))
    ).toEqual([400, "invalid_cursor"]);
    expect(await outcome(await get(initial.next, { observedAt: iso(to - 1_000) }))).toEqual([
      400,
      "invalid_cursor",
    ]);
    expect(await outcome(await get("not-a-cursor"))).toEqual([400, "invalid_cursor"]);
    expect(await outcome(await get(initial.next, { observedAt: iso(to + 1_000) }))).toEqual([
      409,
      "observation_not_ready",
    ]);
    const second = discoverySchema.parse(await (await get(initial.next)).json());
    expect(second.pending).toBe(pending);
    expect(second.leads).toHaveLength(pending - discoveryPageSize);
    expect(second.next).toBeNull();
    expect(new Set([...initial.leads, ...second.leads].map(({ id }) => id)).size).toBe(pending);
    const [decided] = initial.leads;
    if (!decided) throw new Error("The first page has no lead.");
    {
      using db = new Database(dbPath, { readwrite: true });
      saveDecision(db, { leadId: decided.id, action: "confirm" }, "edge@example.com");
    }
    expect(await outcome(await get(initial.next))).toEqual([409, "stale_generation"]);
    const current = view(model, dbPath).next;
    if (!current) throw new Error("The first page has no next cursor.");
    setSystemTime(Date.now() + 60_000);
    await scan(model, dbPath, reader({ rows: sources({ reviews }) }));
    setSystemTime();
    expect(await outcome(await get(current))).toEqual([409, "stale_generation"]);
    const latest = view(model, dbPath).next;
    if (!latest) throw new Error("The first page has no next cursor.");
    publish(modelPath, "gen2");
    expect(await outcome(await get(latest))).toEqual([409, "stale_generation"]);
  } finally {
    setSystemTime();
    model.close();
  }
});

test("an experiment selection shows the leads whose session belongs to the set, and none without a session", async () => {
  const { model, dbPath } = fixture();
  try {
    await scan(
      model,
      dbPath,
      reader({
        rows: {
          ...sources(),
          "unlinked-session": [span("farm-1", "free"), span("farm-1", "elsewhere")],
        },
      })
    );
    const leads = view(model, dbPath, { scope: trial }).leads;
    expect(leads.map(({ check, host, sessionId }) => [check, host, sessionId]).sort()).toEqual(
      [
        ["estimated-cost", "right", "same"],
        ["unlinked-session", "farm-1", "free"],
      ].sort()
    );
    expect(leads.find(({ check }) => check === "estimated-cost")?.issueKeys).toEqual(["DEMO-2"]);
    const window = selection().window;
    const page = await createHandler([discoveryPageRoute(model, dbPath)])(
      new Request(`http://localhost/api/overview/discovery?${selectionQuery(trial, window)}`, {
        headers: { [callerHeader]: "edge@example.com" },
      })
    );
    expect(page.status).toBe(200);
    expect(discoverySchema.parse(await page.json()).leads.map(({ id }) => id)).toEqual(
      leads.map(({ id }) => id)
    );
    const unlinked = leads.find(({ check }) => check === "unlinked-session");
    if (!unlinked) throw new Error("Expected the experiment's unlinked span.");
    const decision = await createHandler([discoveryDecisionRoute(model, dbPath)])(
      new Request(
        `http://localhost/api/overview/discovery/decision?${selectionQuery(trial, window)}`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json", [callerHeader]: "edge@example.com" },
          body: JSON.stringify({ leadId: unlinked.id, action: "confirm" }),
        }
      )
    );
    expect(decision.status).toBe(200);
  } finally {
    model.close();
  }
});

test("a lead about a subject that already has an answer shows that it came back; another subject does not", async () => {
  const { model, dbPath } = fixture();
  try {
    const flooded = () =>
      view(model, dbPath).leads.find(
        ({ check, text }) => check === "message-flood" && text.includes(senders.inScope)
      );
    await scan(model, dbPath, reader({ rows: sources({ floodAt: at - 2 * fifteenMinutes }) }));
    const first = flooded();
    if (!first) throw new Error("The first scan saved no flood lead.");
    expect(first.cameBack).toBeNull();
    {
      using db = new Database(dbPath, { readwrite: true });
      saveDecision(
        db,
        { leadId: first.id, action: "dismiss", reason: "A planned restart." },
        "reader@example.com"
      );
    }
    await scan(model, dbPath, reader({ rows: sources({ floodAt: at - fifteenMinutes }) }));
    const later = view(model, dbPath);
    const again = flooded();
    expect(again?.id).not.toBe(first.id);
    expect(again?.cameBack).toMatchObject({
      leadId: first.id,
      occurredAt: iso(at - 2 * fifteenMinutes),
      outcome: "dismissed",
      by: "reader@example.com",
    });
    expect(later.leads.find(({ check }) => check === "review-receipts")?.cameBack).toBeNull();
    expect(discoverySchema.parse(later).leads.length).toBeGreaterThan(1);
  } finally {
    model.close();
  }
});
