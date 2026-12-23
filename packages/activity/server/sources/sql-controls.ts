import assert from "node:assert/strict";
import { markersSchema, summarySchema, timelineSchema } from "../../shared/timeline";
import { createHandler } from "../http";
import { openModel } from "../model";
import { routes } from "../surfaces/timeline";
import { createSources } from "./index";
import { queries } from "./queries";

const at = 1_900_000_020_000;
const from = at + 5;
const to = at + 120_000;
const time = (offset: number) => `fromUnixTimestamp64Milli(${at + offset}, 'UTC')`;
const json = (value: unknown) => quote(JSON.stringify(value));
function quote(value: string): string {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}
const h = "fixture-a";
const other = "fixture-b";
const s = "same-id";
const tables: Record<string, string> = {
  "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64',
    ('DEMO-1','${h}','${s}',${time(8)},${time(1000)},'parent','worker','',0,1),
    ('DEMO-1','${other}','${s}',${time(1000)},${time(2000)},'parent','worker','',0,1),
    ('DEMO-1','${h}','deleted',${time(10)},${time(500)},'title','','worker',1,${(at + 10) * 1000}),
    ('DEMO-1','${h}','left-edge',${time(0)},${time(5)},'title','','worker',0,1),
    ('DEMO-1','${h}','right-edge',${time(120_000)},NULL,'title','','worker',0,1),
    ('DEMO-1','uncovered','farm',${time(10)},NULL,'cwd','','worker',0,1))`,
  "transcripts.sessions_latest": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
    ('${h}','${s}',1,'Legion worker · DEMO-1','/legion/workspaces/example/job/demo-1',${time(6)},${time(990)}),
    ('${other}','${s}',1,NULL,'/legion/workspaces/example/job/demo-2',${time(1002)},${time(1997)}),
    ('uncovered','farm',1,NULL,'/example/agents/farm/demo-1-implementer',${time(11)},NULL))`,
  "events.dispatch_events_public": `values('issue_key String, project String, event_id UInt64, type String, actor_id String, actor_kind String, issued_at DateTime64(3), written_at DateTime64(3), payload String',
    ('DEMO-1','DEMO',1,'issue.created','','user',${time(-30)},${time(-30)},${json({ title: "Child", status: "todo", parent: "DEMO-2", ancestors: ["DEMO-2"] })}),
    ('DEMO-1','DEMO',2,'issue.claimed','${s}','session',${time(20)},${time(25)},'{}'),
    ('DEMO-1','DEMO',3,'issue.updated','','user',${time(30)},${time(130_000)},${json({ title: "Unobserved", status: "done" })}),
    ('DEMO-1','DEMO',4,'comment.created','','user',${time(120_000)},${time(35)},${json({ body: "Outside the window" })}),
    ('DEMO-1','DEMO',5,'artifact.created','','user',${time(55)},${time(50)},${json({ body: "Current label", slug: "fixture" })}),
    ('DEMO-1','DEMO',5,'artifact.created','','user',${time(55)},${time(40)},${json({ body: "Older label", slug: "fixture" })}))`,
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3)',
    ('${h}',1,${time(0)}),('${h}',2,${time(125_000)}),('${other}',1,${time(130_000)}))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${h}',2,'reset',NULL), ('${h}',2,'${s}','usage'), ('${other}',1,'future-reset',NULL))`,
  "events.session_batches": `values('host String, batch Int32, session_id String', ('${h}',2,'corrected'), ('${other}',1,'future'))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3)',
    ('${h}','invalidated',${time(115_000)}))`,
  "transcripts.load_starts": `values('host String, batch Int32, started_at DateTime64(3)',
    ('${h}',2,${time(124_000)}), ('uncovered',1,${time(2)}))`,
  "transcripts.messages": `values('host String, session_id String, batch Int32, seq Int64, ts Nullable(DateTime64(3)), role String, kind String, text String',
    ('${h}','${s}',1,1,${time(4)},'assistant','assistant','too early'),
    ('${h}','${s}',1,2,${time(8)},'assistant','assistant','first'),
    ('${h}','${s}',1,3,${time(8)},'assistant','assistant','second'),
    ('${other}','${s}',1,4,${time(8)},'assistant','assistant','wrong host'),
    ('${h}','${s}',1,5,${time(120_000)},'assistant','assistant','right edge'),
    ('${h}','${s}',1,6,${time(60_010)},'compaction','system','included marker'),
    ('${other}','${s}',1,7,${time(60_010)},'compaction','system','not yet imported'),
    ('${h}','${s}',1,8,${time(60_002)},'assistant','assistant','before display bucket boundary'))`,
  "transcripts.calls": `values('host String, session_id String, batch Int32, call_id String, started_at Nullable(DateTime64(3)), tool Nullable(String), intent Nullable(String), command Nullable(String)',
    ('${h}','${s}',1,'call',${time(120_000)},'tool',NULL,'outside'))`,
  "events.session_state_sets": `values('host String, session_id String, classifier String, outcome String, version UInt64, intervals Array(Tuple(state String, started_at DateTime64(3), ended_at DateTime64(3), clock String, counted UInt8))',
    ('${h}','${s}','r-old','ok',1,[('model',${time(8)},${time(900)},'whole',1)]),
    ('${h}','${s}','r-current','ok',2,[('stalled',${time(8)},${time(900)},'whole',1),('tool_work',${time(900)},${time(1000)},'120',1)]),
    ('${other}','${s}','r-current','ok',1,[('model',${time(1000)},${time(2000)},'whole',1)]),
    ('${other}','${s}','r-current','refused',2,[]))`,
  "events.session_intervals_lag": `values('host String, cut_taken_at Nullable(DateTime64(3)), held_since Nullable(DateTime64(3)), pending_sessions UInt64, refused_sessions UInt64, commits_above_cut UInt64, invalidations_above_cut UInt64',
    ('${h}',${time(125_000)},NULL,2,0,1,0))`,
  "events.stage_visits_public": `values('issue_key String, vid String, stage String, started_at Nullable(DateTime64(3)), result String',
    ('DEMO-1','visit-id','review',${time(123)},'done'))`,
  "events.issue_pull_requests_public": `values('issue_key String, repo String, number UInt64, opened_at Nullable(DateTime64(3)), merged_at Nullable(DateTime64(3)), closed_at Nullable(DateTime64(3))',
    ('DEMO-1','example/example',1,${time(100)},${time(200)},NULL))`,
};

type Parameter = string | number | string[];
function literal(value: Parameter): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string") return quote(value);
  return `[${value.map(quote).join(",")}]`;
}

function read(name: keyof typeof queries, overrides: Record<string, Parameter> = {}) {
  const params: Record<string, Parameter> = {
    from,
    to,
    observedAt: at + 130_000,
    previous: at,
    previousTo: to,
    issueKeys: ["DEMO-1"],
    hosts: [h, other],
    sessions: [s, s],
    host: h,
    session: s,
    hasAfter: 1,
    afterAt: at + 8,
    afterId: "message-2",
    limit: 1,
    ...overrides,
  };
  return replay(name, (key) => {
    const value = params[key];
    assert(value !== undefined, `No fixture parameter for ${key}`);
    return literal(value);
  })
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

function replay(name: keyof typeof queries, boundValue: (key: string, type: string) => string) {
  const sql = queries[name]
    .replace(/\b(?:events|transcripts)\.\w+(?: AS b)?(?: FINAL)?/g, (relation) => {
      const key = relation.replace(/ .+$/, "");
      const table = tables[key];
      assert(table, `No fixture for ${key}`);
      return `(SELECT * FROM ${table})${relation.includes(" AS b") ? " AS b" : ""}`;
    })
    .replace(/\{(\w+):([^}]+)\}/g, (_, key, type) => `CAST(${boundValue(key, type)}, '${type}')`);
  const output = Bun.spawnSync(
    [
      "tq",
      "sql",
      "--format",
      "JSONEachRow",
      `${sql} SETTINGS max_execution_time=10,max_memory_usage=1500000000`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 25_000 }
  );
  assert(output.success, `${name}: tq exited ${output.exitCode}. ${output.stderr.toString()}`);
  return output.stdout.toString();
}

assert.deepEqual(read("members", { issueKeys: ["NOT-1"] }), []);
assert.deepEqual(
  read("members").map((r) => [r.host, r.sessionId, r.evidence]),
  [
    [h, s, ["title", "folder", "parent", "claim"]],
    [other, s, ["parent"]],
    ["uncovered", "farm", ["folder"]],
  ]
);
console.log("membership: host-qualified keys, overlap edges and four evidence kinds");
assert.deepEqual(read("issues"), [
  { key: "DEMO-1", project: "DEMO", title: "Child", status: "todo", ancestors: ["DEMO-2"] },
]);
console.log("issues: existing ancestor once, later unobserved update excluded");
assert.deepEqual(
  read("changes").map((r) => [r.host, r.sessionId]),
  [
    [h, "corrected"],
    [h, "deleted"],
    [h, "invalidated"],
    [h, "reset"],
  ]
);
console.log("corrections: new load, reset, deletion and exclusive observation boundary");
assert.deepEqual(
  read("activity").map((r) => [r.host, Number(r.at), Number(r.count)]),
  [
    [h, at + 8, 2],
    [h, at + 60_002, 1],
    [h, at + 60_010, 1],
  ]
);
console.log("activity: conserved minute count, native bucket-edge points and exclusive end");
assert.deepEqual(
  read("intervalRevisions").map((r) => [r.host, r.revision]),
  [
    [h, "2"],
    [other, "2"],
  ]
);
assert.deepEqual(
  read("intervals").map((r) => [r.host, r.state, r.classifier]),
  [[h, "stalled", "r-current"]]
);
console.log("intervals: newest revision, refused and alternate-clock controls");
for (const name of ["transcriptSpans", "allTranscriptSpans"] as const) {
  assert.deepEqual(
    read(name).map((r) => [r.host, r.sessionId, Number(r.from), Number(r.to)]),
    [[h, s, at + 6, at + 990]]
  );
}
console.log("transcript spans: native bounds from committed imports, no inferred end");
const publishedMarkers = read("markers");
assert.deepEqual(
  publishedMarkers.map((r) => r.kind),
  ["issue.claimed", "artifact.created", "pull.opened", "stage.review", "pull.merged"]
);
assert.equal(publishedMarkers[0]?.href, "dispatch://DEMO-1");
assert.equal(publishedMarkers[1]?.href, "dispatch://DEMO-1/artifact/fixture");
assert.equal(publishedMarkers[1]?.label, "Current label");
for (const name of ["compactions", "allCompactions"] as const) {
  assert.deepEqual(
    read(name).map((r) => [r.host, r.sessionId, r.kind, Number(r.at)]),
    [[h, s, "compaction", at + 60_010]]
  );
}
assert.deepEqual(read("compactions", { hosts: [other], sessions: [s] }), []);
console.log("markers: public source kinds and half-open event window");
assert.deepEqual(
  read("coverage").map((r) => [
    r.host,
    r.loaded === null,
    r.classified === null,
    Number(r.pending),
  ]),
  [
    [h, false, false, 2],
    [other, true, true, 0],
    ["uncovered", true, true, 0],
  ]
);
console.log("coverage: measured lag and missing host coverage stay distinct");
assert.deepEqual(read("transcript", { host: "wrong-host" }), []);
assert.deepEqual(
  read("transcript").map((r) => [r.id, r.text]),
  [["message-3", "second"]]
);
assert.equal(
  read("transcript", { session: "reset", observedAt: at + 120_000 })[0]?.kind,
  "source.snapshot_changed"
);
assert.equal(read("transcript", { host: "uncovered" })[0]?.kind, "source.snapshot_changed");
console.log("transcript: host scope and exclusive (time, id) continuation");

const fixtureStore = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const form = await request.formData();
    const sql = form.get("query");
    const name =
      typeof sql === "string" &&
      (Object.keys(queries) as (keyof typeof queries)[]).find(
        (key) => queries[key] === sql.replaceAll("\r\n", "\n")
      );
    assert(name, "Fixture store accepts only the activity source queries.");
    const data = replay(name, (key, type) => {
      const value = form.get(`param_${key}`);
      assert(typeof value === "string", `Missing bound fixture parameter ${key}`);
      if (type === "String") {
        assert(/^[a-zA-Z0-9_-]*$/.test(value), "Unexpected fixture string.");
        return quote(value);
      }
      if (type === "Array(String)") {
        assert(
          /^\[(?:'[a-zA-Z0-9_-]+'(?:,'[a-zA-Z0-9_-]+')*)?\]$/.test(value),
          "Unexpected fixture array."
        );
        return value;
      }
      assert(
        /^(?:U?Int(?:8|32|64))$/.test(type) && /^-?\d+$/.test(value),
        "Unexpected fixture integer."
      );
      return value;
    });
    return new Response(data, { headers: { "content-type": "application/x-ndjson" } });
  },
});
const model = openModel(":memory:");
try {
  const sources = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: fixtureStore.url.href });
  const generation = await model.refresh(
    sources,
    { from, to, observedAt: at + 130_000 },
    AbortSignal.timeout(60_000)
  );
  const app = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: createHandler(routes({ model, sources })),
  });
  try {
    const selection = new URLSearchParams({
      root: "DEMO-1",
      from: new Date(from).toISOString(),
      to: new Date(to).toISOString(),
    });
    const headers = { "Tailscale-User-Login": "fixture@example.com" };
    const timeline = await fetch(new URL(`/api/timeline?${selection}`, app.url), { headers });
    assert.equal(timeline.status, 200);
    const body = timelineSchema.parse(await timeline.json());
    assert.equal(body.receipt.generation, generation.id);
    assert.equal(body.totals.issues, 1);
    assert.equal(body.totals.sessions, 3);
    assert.equal(
      body.density.reduce((total, n) => total + n, 0),
      2
    );
    const overview = await fetch(new URL(`/api/overview?${selection}`, app.url), { headers });
    assert.equal(overview.status, 200);
    assert.deepEqual(summarySchema.parse(await overview.json()).totals, body.totals);
    const details = new URLSearchParams(selection);
    for (const [key, value] of Object.entries({
      issue: "DEMO-1",
      generation: generation.id,
      host: h,
      session: s,
    })) {
      details.set(key, value);
    }
    const markers = await fetch(new URL(`/api/timeline/markers?${details}`, app.url), { headers });
    assert.equal(markers.status, 200);
    assert.deepEqual(
      markersSchema.parse(await markers.json()).markers.rows.map((row) => row.kind),
      ["compaction"]
    );
    selection.set("root", "NOT-1");
    const wrong = await fetch(new URL(`/api/timeline?${selection}`, app.url), { headers });
    assert.equal(wrong.status, 200);
    assert.equal(timelineSchema.parse(await wrong.json()).totals.sessions, 0);
    console.log(
      "loopback HTTP: ClickHouse → reader → generation → Timeline, Overview and selected session markers; wrong root empty"
    );
  } finally {
    await app.stop(true);
  }
} finally {
  model.close();
  await fixtureStore.stop(true);
}
