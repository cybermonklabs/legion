import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { type Model, openModel } from "../../model";
import {
  prepareSurfaces,
  type RefreshStep,
  surfaceGenerationRead,
  writeSurfaces,
} from "../../model/surface-steps";
import { nullPairSessions, nullPairs } from "../../model/unlisted.fixture";
import { cutHostsSql, cutSessionsSql } from "../../sources/cut-guard";
import { type Params, StoreIncompleteError, type StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import {
  dropUnkeptSessionsSql,
  experimentMessageMigrations,
  experimentMessageRefresh,
  experimentMessageSurface,
  idleModelCostSql,
  messageReadKeys,
  messagesInWindowSql,
} from "./message-presence";
import { migrations } from "./storage";

const hour = 3_600_000;
const minute = 60_000;
const at = (iso: string) => Date.parse(iso);
const dayStart = at("2030-05-06T00:00:00Z");
const cutTo = at("2030-05-07T00:00:00Z");
const window = { from: at("2030-05-06T10:00:00Z"), to: at("2030-05-06T14:00:00Z") };

interface StoredMessage {
  host: string;
  sessionId: string;
  ts: number | null;
  batch: number;
}

class TranscriptStore {
  messages: StoredMessage[] = [];
  loads: { host: string; batch: number; loadedAt: number }[] = [];
  batches: { host: string; batch: number; sessionId: string }[] = [];
  resets: { host: string; batch: number; sessionId: string; scope: string | null }[] = [];
  asked: { tag: string; params: Params }[] = [];
  short: { tag: string; after: number } | null = null;

  message(host: string, sessionId: string, ts: number | null, batch: number, loadedAt: number) {
    this.messages.push({ host, sessionId, ts, batch });
    this.batches.push({ host, batch, sessionId });
    if (!this.loads.some((load) => load.host === host && load.batch === batch))
      this.loads.push({ host, batch, loadedAt });
  }

  reader: StoreReader = async function* (this: TranscriptStore, sql, params, decode) {
    // The cut guard finds every host committed and no session changed, so these tests see only
    // the message reads; the guard's refusals have their own tests.
    if (sql === cutHostsSql) {
      for (const host of params.hosts as string[])
        yield decode({ host, state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" });
      return;
    }
    if (sql === cutSessionsSql({ messages: true })) return;
    const tag = /\/\* (experiment:messages:\w+) \*\//.exec(sql)?.[1];
    if (tag === undefined) throw new Error(`Unexpected store read: ${sql.slice(0, 60)}`);
    this.asked.push({ tag, params });
    const hosts = params.hosts as string[];
    const observedAt = params.observedAt as number;
    let sent = 0;
    const send = (row: unknown) => {
      if (this.short?.tag === tag && sent >= this.short.after)
        throw new StoreIncompleteError(sent + 1, sent);
      sent++;
      return decode(row);
    };
    if (tag === "experiment:messages:changed") {
      const previous = params.previous as number;
      const loaded = new Set(
        this.loads
          .filter(
            (l) => hosts.includes(l.host) && l.loadedAt >= previous && l.loadedAt < observedAt
          )
          .map((l) => `${l.host}/${l.batch}`)
      );
      const changed = new Set(
        [
          ...this.batches.filter((b) => loaded.has(`${b.host}/${b.batch}`)),
          ...this.resets.filter((r) => loaded.has(`${r.host}/${r.batch}`) && r.scope !== "usage"),
        ].map((row) => JSON.stringify([row.host, row.sessionId]))
      );
      for (const key of [...changed].sort()) {
        const [host, sessionId] = JSON.parse(key) as [string, string];
        yield send({ host, sessionId });
      }
      return;
    }
    const sessions = params.sessions as string[];
    const wanted = new Set(hosts.map((host, i) => JSON.stringify([host, sessions[i]])));
    const committed = new Set(
      this.loads.filter((l) => l.loadedAt < observedAt).map((l) => `${l.host}/${l.batch}`)
    );
    const rows = new Set<string>();
    for (const m of this.messages)
      if (
        wanted.has(JSON.stringify([m.host, m.sessionId])) &&
        committed.has(`${m.host}/${m.batch}`) &&
        (m.ts === null || m.ts >= (params.from as number))
      )
        rows.add(
          JSON.stringify([
            m.host,
            m.sessionId,
            m.ts === null ? null : Math.floor(m.ts / hour) * hour,
          ])
        );
    for (const row of [...rows].sort()) {
      const [host, sessionId, h] = JSON.parse(row) as [string, string, number | null];
      yield send({ host, sessionId, hour: h === null ? null : String(h) });
    }
  };

  constructor() {
    this.reader = this.reader.bind(this) as StoreReader;
  }
}

const member = (db: Database, experiment: string, host: string, sessionId: string) =>
  db.run(
    "INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
    [experiment, host, sessionId, dayStart]
  );

type HostCoverage = Record<string, number | null>;

async function publish(
  model: Model,
  id: string,
  observedAt: number,
  steps: readonly RefreshStep[],
  coverage: HostCoverage,
  budgetMs = 60_000,
  from = dayStart
) {
  const cut: ReadCut = { from, to: cutTo, observedAt, previous: null };
  const prepared = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    steps,
    cut,
    new AbortController().signal,
    budgetMs
  );
  model.db.transaction(() => {
    model.db.run(
      "UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?, published_at = ?",
      [id, cut.from, cut.to, observedAt, observedAt]
    );
    model.db.run("DELETE FROM coverage");
    for (const [host, through] of Object.entries(coverage))
      model.db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, ?, NULL, ?)", [
        host,
        through,
        through !== null && through >= cut.to ? "complete" : "partial",
        through,
      ]);
    writeSurfaces(model.db, prepared, id, observedAt, budgetMs);
  })();
}

const proof =
  (db: Database, sql: (db: Database, alias: string) => string) =>
  (host: string, session: string, from = window.from, to = window.to) =>
    db
      .query<{ v: number }, Record<string, string | number>>(
        `SELECT ${sql(db, "k")} AS v FROM (SELECT $host AS host, $session AS session_id) k`
      )
      .get({ host, session, from, to })?.v;

const observed1 = cutTo + 4 * minute;
const complete = cutTo;

function scene() {
  const model = openModel(":memory:", [...migrations, ...experimentMessageMigrations]);
  const store = new TranscriptStore();
  for (const session of ["quiet", "chatty", "edge-end", "edge-start", "untimed", "late"])
    member(model.db, "exp-trial-a", "rig-a", session);
  member(model.db, "exp-trial-a", "rig-b", "quiet-b");
  member(model.db, "exp-trial-a", "rig-c", "quiet-c");
  member(model.db, "exp-trial-a", "rig-e", "held");
  member(model.db, "exp-trial-b", "rig-d", "quiet");
  const loaded = at("2030-05-06T15:00:00Z");
  store.message("rig-a", "chatty", at("2030-05-06T11:30:00Z"), 1, loaded);
  store.message("rig-a", "edge-end", window.to, 1, loaded);
  store.message("rig-a", "edge-start", window.from - 1, 1, loaded);
  store.message("rig-a", "untimed", null, 1, loaded);
  store.message("rig-a", "neighbour", at("2030-05-06T11:00:00Z"), 1, loaded);
  store.message("rig-d", "quiet", at("2030-05-06T11:00:00Z"), 1, loaded);
  store.message("rig-a", "late", at("2030-05-06T12:00:00Z"), 2, observed1 + minute);
  store.messages.push({
    host: "rig-e",
    sessionId: "held",
    ts: at("2030-05-06T12:30:00Z"),
    batch: 1,
  });
  const coverage: HostCoverage = {
    "rig-a": complete,
    "rig-b": window.to - hour,
    "rig-d": complete,
    "rig-e": null,
  };
  return {
    model,
    store,
    coverage,
    step: [experimentMessageRefresh(store.reader, { openLoadWait: null })],
  };
}

describe("the proof that a member with no model call and no tool call was idle", () => {
  test("holds for a member with no committed message under complete host coverage, and for no member with one", async () => {
    const { model, store, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const idle = proof(model.db, idleModelCostSql);
    const messages = proof(model.db, messagesInWindowSql);
    expect({
      quiet: idle("rig-a", "quiet"),
      chatty: idle("rig-a", "chatty"),
      untimed: idle("rig-a", "untimed"),
      sameIdOtherHost: idle("rig-d", "quiet"),
    }).toEqual({ quiet: 1, chatty: 0, untimed: 0, sameIdOtherHost: 0 });
    expect([
      messages("rig-a", "quiet"),
      messages("rig-a", "chatty"),
      messages("rig-a", "untimed"),
    ]).toEqual([0, 1, 1]);
    expect(store.asked.map(({ tag }) => tag)).toEqual(["experiment:messages:hours"]);
    model.close();
  });

  test("a message at the window's end or just before its start leaves it idle, and the window that holds the message does not", async () => {
    const { model, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const idle = proof(model.db, idleModelCostSql);
    expect([
      idle("rig-a", "edge-end"),
      idle("rig-a", "edge-end", window.from, window.to + hour),
      idle("rig-a", "edge-start"),
      idle("rig-a", "edge-start", window.from - hour, window.to),
    ]).toEqual([1, 0, 1, 0]);
    model.close();
  });

  test("a host whose transcripts are complete only before the window's end, or with a load not committed, or with no coverage row, proves nothing", async () => {
    const { model, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const idle = proof(model.db, idleModelCostSql);
    expect([
      idle("rig-b", "quiet-b"),
      idle("rig-b", "quiet-b", window.from, window.to - hour),
      idle("rig-e", "held"),
      idle("rig-c", "quiet-c"),
    ]).toEqual([0, 1, 0, 0]);
    model.close();
  });

  test("a window that ends after the read's window end, even on a host covered past it, or starts before the census read, proves nothing", async () => {
    const { model, coverage, step } = scene();
    await publish(model, "g1", observed1, step, { ...coverage, "rig-a": observed1 - minute });
    const idle = proof(model.db, idleModelCostSql);
    expect([
      idle("rig-a", "quiet", window.from, cutTo),
      idle("rig-a", "quiet", window.from, cutTo + 2 * minute),
      idle("rig-a", "quiet", dayStart - hour, window.to),
    ]).toEqual([1, 0, 0]);
    model.close();
  });

  test("a message committed after the cut is not in that cut's read, and makes the member unknown from the next one, which reads only the sessions the new batches change", async () => {
    const { model, store, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const first = proof(model.db, idleModelCostSql)("rig-a", "late");
    store.asked = [];
    const observed2 = observed1 + 10 * minute;
    await publish(model, "g2", observed2, step, coverage);
    expect([first, proof(model.db, idleModelCostSql)("rig-a", "late")]).toEqual([1, 0]);
    expect(store.asked).toEqual([
      {
        tag: "experiment:messages:changed",
        params: {
          hosts: ["rig-a", "rig-b", "rig-c", "rig-d", "rig-e"],
          previous: observed1,
          observedAt: observed2,
        },
      },
      {
        tag: "experiment:messages:hours",
        params: { hosts: ["rig-a"], sessions: ["late"], from: dayStart, observedAt: observed2 },
      },
    ]);
    expect(proof(model.db, idleModelCostSql)("rig-a", "quiet")).toBe(1);
    model.close();
  });

  test("a reset rereads the session without treating a retained committed message as absent", async () => {
    const { model, store, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const before = proof(model.db, idleModelCostSql)("rig-a", "chatty");
    store.loads.push({ host: "rig-a", batch: 5, loadedAt: observed1 + minute });
    store.resets.push({ host: "rig-a", batch: 5, sessionId: "chatty", scope: null });
    store.asked = [];
    await publish(model, "g2", observed1 + 10 * minute, step, coverage);
    const afterReset = proof(model.db, idleModelCostSql)("rig-a", "chatty");
    const reread = store.asked.flatMap(({ params }) =>
      Array.isArray(params.sessions) ? params.sessions : []
    );
    expect(reread).toContain("chatty");
    expect([before, afterReset]).toEqual([0, 0]);
    model.close();
  });

  test("an answer of either read that ends short fails the step, so a member idle by the last kept read is unknown, and the next refresh reads every batch since that kept read", async () => {
    for (const tag of ["experiment:messages:changed", "experiment:messages:hours"]) {
      const { model, store, coverage, step } = scene();
      const observed2 = observed1 + 10 * minute;
      const observed3 = observed2 + 10 * minute;
      await publish(model, "g1", observed1, step, coverage);
      const kept = proof(model.db, idleModelCostSql)("rig-a", "quiet");
      store.message("rig-a", "chatty", at("2030-05-06T12:00:00Z"), 6, observed1 + minute);
      store.short = { tag, after: 1 };
      await publish(model, "g2", observed2, step, coverage);
      const failed = model.db
        .query<{ generation: string | null; reason: string | null }, [string]>(
          "SELECT generation_id AS generation, reason FROM surface_preparations WHERE surface = ?"
        )
        .get(experimentMessageSurface);
      const short = proof(model.db, idleModelCostSql)("rig-a", "quiet");
      store.short = null;
      store.asked = [];
      await publish(model, "g3", observed3, step, coverage);
      expect({
        tag,
        idle: [kept, short, proof(model.db, idleModelCostSql)("rig-a", "quiet")],
      }).toEqual({
        tag,
        idle: [1, 0, 1],
      });
      expect(failed?.generation).toBe("g1");
      expect(failed?.reason).not.toBeNull();
      expect(store.asked[0]?.params).toMatchObject({ previous: observed1, observedAt: observed3 });
      model.close();
    }
  });

  test("a member that a new batch changes and that the budget leaves unread leaves the census, so its last read proves nothing", async () => {
    const { model, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage);
    const before = proof(model.db, idleModelCostSql)("rig-a", "late");
    await publish(model, "g2", observed1 + 10 * minute, step, coverage, 15_000);
    const after = proof(model.db, idleModelCostSql);
    expect([before, after("rig-a", "late"), after("rig-a", "quiet")]).toEqual([1, 0, 1]);
    model.close();
  });

  test("a member the census has not read yet, as when the budget ends first or the member is new, proves nothing", async () => {
    const { model, coverage, step } = scene();
    await publish(model, "g1", observed1, step, coverage, 15_000);
    const unread = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    await publish(model, "g2", observed1 + minute, step, coverage);
    const read = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    member(model.db, "exp-trial-a", "rig-a", "newcomer");
    const fresh = proof(model.db, idleModelCostSql)("rig-a", "newcomer");
    await publish(model, "g3", observed1 + 2 * minute, step, coverage);
    expect([unread, read, fresh, proof(model.db, idleModelCostSql)("rig-a", "newcomer")]).toEqual([
      0, 1, 0, 1,
    ]);
    model.close();
  });

  test("members past one read's limit are read in further reads of the same refresh", async () => {
    const { model, store, coverage, step } = scene();
    for (let i = 0; i < messageReadKeys + 3; i++)
      member(model.db, "exp-trial-c", "rig-a", `extra-${i}`);
    store.message("rig-a", `extra-${messageReadKeys + 2}`, at("2030-05-06T11:00:00Z"), 1, 0);
    await publish(model, "g1", observed1, step, coverage);
    const idle = proof(model.db, idleModelCostSql);
    expect(store.asked.filter(({ tag }) => tag === "experiment:messages:hours")).toHaveLength(2);
    expect([idle("rig-a", "extra-0"), idle("rig-a", `extra-${messageReadKeys + 2}`)]).toEqual([
      1, 0,
    ]);
    model.close();
  });

  test("a read observed after the cut is not carried back to it: the census is read again at the earlier cut", async () => {
    const { model, store, coverage, step } = scene();
    const observed2 = observed1 + 10 * minute;
    await publish(model, "g2", observed2, step, coverage);
    const later = proof(model.db, idleModelCostSql)("rig-a", "late");
    store.asked = [];
    await publish(model, "g1", observed1, step, coverage);
    expect([later, proof(model.db, idleModelCostSql)("rig-a", "late")]).toEqual([0, 1]);
    expect(store.asked.map(({ tag }) => tag)).toEqual(["experiment:messages:hours"]);
    model.close();
  });

  test("when the window starts earlier, a member read from a later hour is read again, or stays unknown before that hour while the budget allows no read", async () => {
    const { model, store, coverage, step } = scene();
    const laterStart = dayStart + 6 * hour;
    member(model.db, "exp-trial-a", "rig-a", "early");
    store.message("rig-a", "early", dayStart + 3 * hour, 7, dayStart + 4 * hour);
    await publish(model, "g1", observed1, step, coverage, 60_000, laterStart);
    const idle = () => proof(model.db, idleModelCostSql);
    const first = [
      idle()("rig-a", "early", laterStart, window.to),
      idle()("rig-a", "early", dayStart + 2 * hour, window.to),
    ];
    await publish(model, "g2", observed1 + minute, step, coverage, 15_000);
    const waiting = [
      idle()("rig-a", "quiet", dayStart, window.to),
      idle()("rig-a", "quiet", laterStart, window.to),
    ];
    await publish(model, "g3", observed1 + 2 * minute, step, coverage);
    const reread = [
      idle()("rig-a", "quiet", dayStart, window.to),
      idle()("rig-a", "early", dayStart + 2 * hour, window.to),
      idle()("rig-a", "early", laterStart, window.to),
    ];
    expect({ first, waiting, reread }).toEqual({
      first: [1, 0],
      waiting: [0, 1],
      reread: [1, 0, 1],
    });
    model.close();
  });

  test("with no kept read, an older one, no preparation, or a read model without its tables, nothing is proved", async () => {
    const { model, coverage, step } = scene();
    const never = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    await publish(model, "g1", observed1, step, coverage);
    const kept = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    await publish(model, "g2", observed1 + minute, [], coverage);
    const older = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    model.db.run("UPDATE generation SET id = 'g1'");
    const again = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    model.db.run("DELETE FROM surface_preparations WHERE surface = ?", [experimentMessageSurface]);
    const unprepared = proof(model.db, idleModelCostSql)("rig-a", "quiet");
    model.db.run("ALTER TABLE experiment_message_read RENAME COLUMN through TO until_at");
    const replaced = idleModelCostSql(model.db, "k");
    model.close();
    const bare = openModel(":memory:", migrations);
    expect([
      never,
      kept,
      older,
      again,
      unprepared,
      replaced,
      idleModelCostSql(bare.db, "k"),
    ]).toEqual([0, 1, 0, 1, 0, "0", "0"]);
    bare.close();
  });
});

test("the unkept-session delete keeps each session a kept pair with a null could name, as NOT IN does", () => {
  const model = openModel(":memory:", [...migrations, ...experimentMessageMigrations]);
  try {
    const add = model.db.query("INSERT INTO experiment_message_sessions VALUES (?, ?, 0, 0)");
    for (const [host, session] of nullPairSessions) add.run(host, session);
    model.db.run(dropUnkeptSessionsSql, [nullPairs]);
    expect(
      model.db
        .query("SELECT host, session_id FROM experiment_message_sessions ORDER BY host, session_id")
        .values()
    ).toEqual([
      ["box-1", "listed"],
      ["box-1", "named-by-null"],
      ["box-9", "any"],
    ]);
  } finally {
    model.close();
  }
});
