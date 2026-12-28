import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type ExperimentMembership,
  experimentMembershipQuery,
  experimentSourceDefinition,
  parseLegacyExperimentConfig,
  readExperimentMemberships,
} from "./experiments";
import { fixtureQuery } from "./sql-controls";
import { at, experimentHost, legacyHost, legacyRoot, recordSql, replaySql } from "./sql-workload";
import { createReader, formFieldLimitBytes } from "./store";

const cut = {
  from: 1_900_000_000_000,
  to: 1_900_000_060_000,
  previous: null,
  observedAt: 1_900_000_120_000,
};
const legacy = { host: "fixture'host", root: "/fixture/trials[old]" };
const modernRow: ExperimentMembership = {
  experimentId: "a1-demo",
  host: "linux-experiments",
  sessionId: "same-session",
  title: null,
  role: "worker",
  startedAt: cut.from,
  endedAt: null,
  evidence: "experiment_path",
};
const legacyRow: ExperimentMembership = {
  experimentId: "Trial-A",
  host: legacy.host,
  sessionId: "same-session",
  title: "Fixture",
  role: null,
  startedAt: cut.from,
  endedAt: cut.from + 1,
  evidence: "trial_folder",
};

async function* collectHttp(raw: unknown[], requests: FormData[]) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests.push(await request.formData());
      return new Response(raw.map((row) => JSON.stringify(row)).join("\n"));
    },
  });
  try {
    const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    yield* readExperimentMemberships(store, cut, legacy, new AbortController().signal);
  } finally {
    await server.stop(true);
  }
}

test("streams separate host-qualified rows and binds the legacy and observation inputs", async () => {
  const requests: FormData[] = [];
  const actual = await Array.fromAsync(
    collectHttp(
      [
        { ...modernRow, startedAt: String(modernRow.startedAt), ignored: true },
        { ...legacyRow, endedAt: String(legacyRow.endedAt) },
      ],
      requests
    )
  );
  expect(actual).toEqual([modernRow, legacyRow]);
  expect(requests).toHaveLength(1);
  const form = requests[0];
  if (form === undefined) throw new Error("No experiment query reached the store.");
  const sql = String(form.get("query"));
  expect(sql).toContain("{legacyHost:String}");
  expect(sql).toContain("{legacyRoot:String}");
  expect(sql).not.toContain(legacy.host);
  expect(sql).not.toContain(legacy.root);
  expect(form.get("param_legacyHost")).toBe("fixture\\'host");
  expect(form.get("param_legacyRoot")).toBe(legacy.root);
  expect(form.get("param_from")).toBe(String(cut.from));
  expect(form.get("param_to")).toBe(String(cut.to));
  expect(form.get("param_observedAt")).toBe(String(cut.observedAt));
});

test("rejects an invalid membership row without returning its fields in the error", async () => {
  await expect(
    Array.fromAsync(collectHttp([{ ...modernRow, evidence: "title" }], []))
  ).rejects.toThrow("The activity store returned an invalid experiment membership row.");
});

test("returns the first membership before the HTTP response ends", async () => {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      return new Response(
        new ReadableStream({
          start(stream) {
            stream.enqueue(new TextEncoder().encode(`${JSON.stringify(modernRow)}\n`));
          },
        })
      );
    },
  });
  const reader = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
  const signal = AbortSignal.timeout(1_000);
  const rows = readExperimentMemberships(reader, cut, undefined, signal)[Symbol.asyncIterator]();
  try {
    expect(await rows.next()).toEqual({ value: modernRow, done: false });
  } finally {
    await rows.return?.();
    await server.stop(true);
  }
});

test("omits the legacy branch and parameters when no legacy source is configured", () => {
  const query = experimentMembershipQuery(cut, undefined);
  expect(query.sql).not.toContain("{legacyHost:String}");
  expect(query.sql).not.toContain("{legacyRoot:String}");
  expect(query.params).toEqual({ from: cut.from, to: cut.to, observedAt: cut.observedAt });
});

// The store refuses a request whose form field passes its limit, so a read of given sessions goes
// in parts that each fit, and together name every session once, in order. Fails if the parts are
// cut by a fixed number of sessions, which long keys push past the limit, or if a key is lost or
// repeated between parts.
test("a read of given sessions sends parts whose form fields fit the store's limit", async () => {
  // 2,048 of these keys pass the limit as one field.
  const sessions = Array.from({ length: 4_000 }, (_, i) => ({
    host: `legion-${i % 3}`,
    sessionId: `${String(i).padStart(6, "0")}-${"0".repeat(60)}`,
  }));
  const forms: FormData[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      forms.push(await request.formData());
      return new Response("");
    },
  });
  try {
    const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    await Array.fromAsync(
      readExperimentMemberships(store, { ...cut, sessions }, legacy, new AbortController().signal)
    );
  } finally {
    await server.stop(true);
  }
  expect(forms.length).toBeGreaterThan(1);
  const longest = Math.max(
    ...forms.flatMap((form) => [...form.values()].map((value) => Buffer.byteLength(String(value))))
  );
  expect(longest).toBeLessThanOrEqual(formFieldLimitBytes);
  const sent = (name: string) =>
    forms.flatMap((form) => [...String(form.get(name)).matchAll(/'([^']*)'/g)].map(([, v]) => v));
  expect(sent("param_sessions")).toEqual(sessions.map(({ sessionId }) => sessionId));
  expect(sent("param_hosts")).toEqual(sessions.map(({ host }) => host));
});

// A writer keeps experiment rows only from a read of the same definition, so the definition
// differs whenever the read's answer can for the same store rows: another legacy host, another
// legacy root, or other SQL. Fails if the definition leaves out the root (the old directory's
// members would stay).
test("the source definition names the legacy host and the legacy root", () => {
  const trials = { host: "trials-host", root: "/trials/old" };
  const old = experimentSourceDefinition(trials);
  const definitions = [
    experimentSourceDefinition(undefined),
    old,
    experimentSourceDefinition({ ...trials, root: "/trials/new" }),
    experimentSourceDefinition({ ...trials, host: "other-host" }),
  ];
  expect(new Set(definitions).size).toBe(definitions.length);
  expect(experimentSourceDefinition({ ...trials })).toBe(old);
});

test("a release whose experiment read has other SQL has another source definition, and one with the same SQL the same", async () => {
  const trials = { host: "trials-host", root: "/trials/old" };
  const source = await Bun.file(new URL("./experiments.ts", import.meta.url)).text();
  const queriesPath = Bun.resolveSync("./queries", import.meta.dir);
  const scratch = mkdtempSync(join(tmpdir(), "activity-experiment-release-"));
  const release = async (name: string, queriesModule: string) => {
    await Bun.write(join(scratch, name, "queries.ts"), queriesModule);
    await Bun.write(
      join(scratch, name, "experiments.ts"),
      source.replace(/from "([^"]+)"/g, (whole, specifier: string) =>
        specifier === "./queries" || specifier.startsWith("node:")
          ? whole
          : `from ${JSON.stringify(Bun.resolveSync(specifier, import.meta.dir))}`
      )
    );
    const loaded: {
      experimentMembershipQuery: typeof experimentMembershipQuery;
      experimentSourceDefinition: typeof experimentSourceDefinition;
    } = await import(join(scratch, name, "experiments.ts"));
    return loaded;
  };
  try {
    const same = await release("same", `export * from ${JSON.stringify(queriesPath)};`);
    const other = await release(
      "other",
      `import * as current from ${JSON.stringify(queriesPath)};
export * from ${JSON.stringify(queriesPath)};
export const latestVisibleSessions = (...args: Parameters<typeof current.latestVisibleSessions>) =>
  \`\${current.latestVisibleSessions(...args)}\\n\`;`
    );
    expect(same.experimentMembershipQuery(cut, trials).sql).toBe(
      experimentMembershipQuery(cut, trials).sql
    );
    expect(other.experimentMembershipQuery(cut, trials).sql).not.toBe(
      experimentMembershipQuery(cut, trials).sql
    );
    expect(same.experimentSourceDefinition(trials)).toBe(experimentSourceDefinition(trials));
    expect(other.experimentSourceDefinition(trials)).not.toBe(experimentSourceDefinition(trials));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

// The store fixture: transcript rows of sessions on the modern host, on two Legion hosts, on the
// legacy host and on a host no branch reads, each with the experiment its newest row loaded before
// the observation names (`member`), as the fixture states it. `dup` is one session ID on three
// hosts: named on `legion-b`, and unnamed on the modern host and on `legion-a`, which one branch
// reads with `legion-b`.
// Its answers are ClickHouse's, recorded over these inline rows (`testdata/experiment-sql.json`);
// `ACTIVITY_RECORD_SYNTHETIC_SQL=1 bun test server/sources/experiments.test.ts` with a signed-in
// `tq` records them again.
const fixtureCut = { from: at, to: at + 100_000, observedAt: at + 200_000, previous: null };
const modernRoot = "/linux-experiments/linux-experiments";
type FixtureRow = { batch: number; path?: string; cwd?: string };
const fixtureSessions: {
  host: string;
  sessionId: string;
  rows: FixtureRow[];
  member: string | null;
  named: boolean;
}[] = [
  {
    host: experimentHost,
    sessionId: "m-named",
    rows: [{ batch: 1, path: `${modernRoot}/exp-a/omp/run.jsonl` }],
    member: "exp-a",
    named: true,
  },
  {
    host: experimentHost,
    sessionId: "m-unnamed",
    rows: [{ batch: 1, path: `${modernRoot}/exp-b/omp/run.jsonl` }],
    member: "exp-b",
    named: false,
  },
  // A batch loaded before the observation moves it to another experiment.
  {
    host: experimentHost,
    sessionId: "m-moved",
    rows: [
      { batch: 1, path: `${modernRoot}/exp-a/omp/run.jsonl` },
      { batch: 2, path: `${modernRoot}/exp-c/codex/run.jsonl` },
    ],
    member: "exp-c",
    named: true,
  },
  // A batch loaded after the observation does not.
  {
    host: experimentHost,
    sessionId: "m-pending",
    rows: [
      { batch: 1, path: `${modernRoot}/exp-a/claude/run.jsonl` },
      { batch: 3, path: `${modernRoot}/exp-d/omp/run.jsonl` },
    ],
    member: "exp-a",
    named: true,
  },
  {
    host: experimentHost,
    sessionId: "dup",
    rows: [{ batch: 1, path: `${modernRoot}/exp-e/omp/run.jsonl` }],
    member: "exp-e",
    named: false,
  },
  {
    host: "legion-a",
    sessionId: "w-named",
    rows: [{ batch: 1, cwd: "/legion/workspaces/owner/linux-exp-one/ISSUE-1" }],
    member: "linux-exp-one",
    named: true,
  },
  {
    host: "legion-a",
    sessionId: "w-unnamed",
    rows: [{ batch: 1, cwd: "/legion/workspaces/owner/linux-exp-two/ISSUE-2" }],
    member: "linux-exp-two",
    named: false,
  },
  {
    host: "legion-a",
    sessionId: "dup",
    rows: [{ batch: 1, cwd: "/legion/workspaces/owner/linux-exp-five/ISSUE-5" }],
    member: "linux-exp-five",
    named: false,
  },
  {
    host: "legion-b",
    sessionId: "dup",
    rows: [{ batch: 1, cwd: "/legion/workspaces/owner/linux-exp-three/ISSUE-3" }],
    member: "linux-exp-three",
    named: true,
  },
  {
    host: legacyHost,
    sessionId: "l-named",
    rows: [{ batch: 1, cwd: `${legacyRoot}/Trial-1` }],
    member: "Trial-1",
    named: true,
  },
  {
    host: legacyHost,
    sessionId: "l-unnamed",
    rows: [{ batch: 1, cwd: `${legacyRoot}/Trial-2` }],
    member: "Trial-2",
    named: false,
  },
  {
    host: "fixture-plain",
    sessionId: "plain",
    rows: [
      {
        batch: 1,
        path: `${modernRoot}/exp-f/omp/run.jsonl`,
        cwd: "/legion/workspaces/owner/linux-exp-four/ISSUE-4",
      },
    ],
    member: null,
    named: true,
  },
];
const loadedAt: Record<number, number> = { 1: 10_000, 2: 150_000, 3: 250_000 };
const time = (offset: number) => `fromUnixTimestamp64Milli(${at + offset}, 'UTC')`;
const text = (value: string | undefined) => (value === undefined ? "NULL" : `'${value}'`);
const fixtureRelations = {
  "transcripts.sessions": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), path Nullable(String), role Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
    ${fixtureSessions
      .flatMap(({ host, sessionId, rows }) =>
        rows.map(
          ({ batch, path, cwd }) =>
            `('${host}','${sessionId}',${batch},NULL,${text(cwd)},${text(path)},NULL,${time(1_000)},${time(2_000)})`
        )
      )
      .join(",\n    ")})`,
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ${[
      ...new Set(
        fixtureSessions.flatMap(({ host, rows }) => rows.map(({ batch }) => `${host} ${batch}`))
      ),
    ]
      .map((key, i) => {
        const [host, batch] = key.split(" ");
        return `('${host}',${batch},${time(loadedAt[Number(batch)] ?? 0)},${i + 1})`;
      })
      .join(", ")})`,
};

/** The fixture's store: recorded ClickHouse answers, or with the record setting ClickHouse's own. */
async function fixtureStore() {
  const file = new URL("./testdata/experiment-sql.json", import.meta.url);
  if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL !== "1") {
    const replay = replaySql(await Bun.file(file).json());
    return { read: replay.read, done: async () => replay.assertUsed() };
  }
  const tq = Bun.which("tq");
  if (!tq) throw new Error("Install tq and sign in to the transcript store to record.");
  const recording = recordSql((sql, params) => {
    const run = Bun.spawnSync(
      [
        tq,
        "sql",
        "--format",
        "JSONEachRow",
        `${fixtureQuery(sql, params, fixtureRelations)} SETTINGS max_execution_time=10`,
      ],
      { stdout: "pipe", stderr: "pipe", timeout: 25_000 }
    );
    if (!run.success) throw new Error(`Synthetic ClickHouse read failed: ${run.stderr.toString()}`);
    return run.stdout.toString();
  });
  return {
    read: recording.read,
    done: async () => {
      await Bun.write(file, `${JSON.stringify(recording.recordings(), null, 2)}\n`);
      // The repository's pinned formatter, as the Overview recorder runs it.
      const formatted = Bun.spawnSync(
        ["bunx", "@biomejs/biome@2.5.15", "format", "--write", file.pathname],
        { stdout: "pipe", stderr: "pipe" }
      );
      if (!formatted.success) {
        throw new Error(`Biome could not format the recording: ${formatted.stderr.toString()}`);
      }
    },
  };
}

// A read of given sessions takes, in every branch, the newest row of exactly the sessions it
// names, on their own hosts, the row a read of every session takes. Fails if a branch drops its
// session filter (an unnamed member comes back), filters by session ID alone (an unnamed `dup`
// comes back), or takes a row other than the newest one loaded before the observation.
test("a read of given sessions answers for exactly those sessions, as a whole read does", async () => {
  const fixture = await fixtureStore();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      form.delete("query");
      const params = [...form].map(([key, value]): [string, string] => [
        key.slice(6),
        String(value),
      ]);
      return new Response(await fixture.read(sql, params));
    },
  });
  const config = { host: legacyHost, root: legacyRoot };
  const signal = new AbortController().signal;
  const members = (rows: ExperimentMembership[]) =>
    rows
      .map(({ host, sessionId, experimentId }) => ({ host, sessionId, experimentId }))
      .sort((a, b) => a.host.localeCompare(b.host) || a.sessionId.localeCompare(b.sessionId));
  const stated = (named: boolean) =>
    members(
      fixtureSessions.flatMap(({ host, sessionId, member, named: isNamed }) =>
        member !== null && (isNamed || !named)
          ? [{ ...modernRow, host, sessionId, experimentId: member }]
          : []
      )
    );
  try {
    const store = createReader({ TRANSCRIPT_STORE_URL: server.url.href });
    const whole = await Array.fromAsync(
      readExperimentMemberships(store, fixtureCut, config, signal)
    );
    const sessions = fixtureSessions
      .filter(({ named }) => named)
      .map(({ host, sessionId }) => ({ host, sessionId }));
    const keyed = await Array.fromAsync(
      readExperimentMemberships(store, { ...fixtureCut, sessions }, config, signal)
    );
    expect(members(whole)).toEqual(stated(false));
    expect(members(keyed)).toEqual(stated(true));
    const named = new Set(sessions.map(({ host, sessionId }) => `${host} ${sessionId}`));
    const byKey = (rows: ExperimentMembership[]) =>
      rows.sort((a, b) => a.host.localeCompare(b.host) || a.sessionId.localeCompare(b.sessionId));
    expect(byKey(keyed)).toEqual(
      byKey(whole.filter(({ host, sessionId }) => named.has(`${host} ${sessionId}`)))
    );
    await fixture.done();
  } finally {
    await server.stop(true);
  }
});

test("rejects a reversed event window or a fractional observation", () => {
  expect(() => experimentMembershipQuery({ ...cut, from: cut.to }, undefined)).toThrow(RangeError);
  expect(() => experimentMembershipQuery({ ...cut, observedAt: 0.5 }, undefined)).toThrow(
    RangeError
  );
});

test("reads both legacy values or neither and rejects incomplete or invalid configuration", () => {
  expect(parseLegacyExperimentConfig({})).toBeUndefined();
  expect(
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root,
    })
  ).toEqual(legacy);
  expect(() =>
    parseLegacyExperimentConfig({ ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({ ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: "",
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: legacy.root,
    })
  ).toThrow();
  expect(() =>
    parseLegacyExperimentConfig({
      ACTIVITY_LEGACY_EXPERIMENT_HOST: legacy.host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: "relative/trials",
    })
  ).toThrow();
});
