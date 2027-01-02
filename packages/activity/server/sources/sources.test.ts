import { expect, spyOn, test } from "bun:test";
import { cutHostsSql, cutSessionsSql } from "./cut-guard";
import {
  createSources,
  droppedMembershipLimit,
  revisionPartSessions,
  revisionRangeSessions,
  stagePartIssues,
  TranscriptObservationError,
} from "./index";
import { queries } from "./queries";
import {
  formFieldLimitBytes,
  type Params,
  type StoreReader,
  StoreResponseError,
  statementLabel,
  UnreadIssuesError,
  UnreadSessionsError,
} from "./store";
import { storeAnswer } from "./store.fixture";
import type { ReadCut, RejectedLink, Sources } from "./types";

const cut = { from: 1_900_000_000_000, to: 1_900_000_060_000, previous: null };
const incremental = {
  ...cut,
  to: cut.to + 900_000,
  observedAt: cut.to + 900_000,
  previous: cut.to,
  previousTo: cut.to - 1,
};
const visibilityDelayInFixtureMs = 392_000;
const host = "fixture-host";
const sessionId = "fixture-session";

async function collect<T>(rows: AsyncIterable<T>) {
  const out: T[] = [];
  for await (const row of rows) out.push(row);
  return out;
}

test("looks for new public issue witnesses only in projects whose saved issue disappeared", async () => {
  const calls: Params[] = [];
  const read: StoreReader = async function* (_sql, params, decode) {
    calls.push(params);
    yield decode(
      "keptProjects" in params
        ? { project: "OPEN", issueKey: "OPEN-1" }
        : { project: "DEMO", issueKey: "DEMO-2" }
    );
  };
  const source = createSources({}, read);
  const kept = [
    { project: "DEMO", issueKey: "DEMO-1" },
    { project: "GONE", issueKey: "GONE-1" },
    { project: "OPEN", issueKey: "OPEN-1" },
  ] as const;
  const signal = new AbortController().signal;
  expect(await source.visibleProjects?.(kept, signal)).toEqual([
    { project: "DEMO", issueKey: "DEMO-2" },
    { project: "OPEN", issueKey: "OPEN-1" },
  ]);
  expect(await source.visibleProjects?.([kept[2]], signal)).toEqual([kept[2]]);
  expect(calls).toEqual([
    { keptProjects: ["DEMO", "GONE", "OPEN"], keptIssues: ["DEMO-1", "GONE-1", "OPEN-1"] },
    { projects: ["DEMO", "GONE"] },
    { keptProjects: ["OPEN"], keptIssues: ["OPEN-1"] },
  ]);
});

// How many rows the fake store adds to its membership answer that the schema refuses.
let brokenMembershipRows = 0;

test("batches classifier interval reads without dropping or duplicating session keys", async () => {
  await fixture(async (source, requests) => {
    const sessions = Array.from({ length: 1025 }, (_, index) => ({
      host,
      sessionId: `session-${index}`,
    }));
    await collect(source.intervals({ ...cut, sessions }, AbortSignal.timeout(2_000)));
    const queried = requests
      .filter(isIntervalDataRequest)
      .map((request) => String(request.get("param_sessions")).match(/session-\d+/g) ?? []);
    expect(queried.map((batch) => batch.length)).toEqual([...Array(16).fill(64), 1]);
    expect(queried.flat()).toEqual(sessions.map((row) => row.sessionId));
  });
});

function isIntervalDataRequest(form: FormData): boolean {
  return String(form.get("query")).replaceAll("\r\n", "\n") === queries.intervals;
}

test("packs classifier keys by estimated stored interval count as well as key count", async () => {
  const sessions = Array.from({ length: 5 }, (_, index) => ({
    host: `host-${index}`,
    sessionId: `session-${index}`,
  }));
  await fixture(
    async (source, requests) => {
      await collect(source.intervals({ ...cut, sessions }, AbortSignal.timeout(2_000)));
      const partitions = requests
        .filter(isIntervalDataRequest)
        .map((form) => String(form.get("param_sessions")).match(/session-\d+/g) ?? []);
      expect(partitions).toEqual([
        ["session-0", "session-1"],
        ["session-2"],
        ["session-3", "session-4"],
      ]);
    },
    [],
    [],
    undefined,
    [
      { ...sessions[0], intervals: "540000" },
      { ...sessions[1], intervals: "400000" },
      { ...sessions[2], intervals: "1070000" },
      { ...sessions[4], intervals: "660000" },
    ]
  );
});

test("splits a memory-refused interval batch without dropping or repeating sessions", async () => {
  const sessions = Array.from({ length: 5 }, (_, index) => ({
    host: `host-${index}`,
    sessionId: `session-${index}`,
  }));
  const sizes: number[] = [];
  await fixture(
    async (source) => {
      const rows = await collect(
        source.intervals({ ...cut, sessions }, AbortSignal.timeout(2_000))
      );
      expect(sizes).toEqual([5, 2, 3, 1, 2]);
      expect(rows.map(({ host, sessionId }) => ({ host, sessionId }))).toEqual(sessions);
    },
    [],
    [],
    (form) => {
      const hosts = String(form.get("param_hosts")).match(/host-\d+/g) ?? [];
      const ids = String(form.get("param_sessions")).match(/session-\d+/g) ?? [];
      sizes.push(ids.length);
      if (ids.length > 2)
        return new Response("Memory limit", {
          status: 500,
          headers: { "X-ClickHouse-Exception-Code": "241" },
        });
      return storeAnswer(
        ids
          .map((sessionId, index) =>
            JSON.stringify({
              host: hosts[index],
              sessionId,
              from: cut.from,
              to: cut.to,
              state: "model",
              classifier: "fixture",
              revision: "19000000000000001",
              classifiedFrom: cut.from,
              classifiedTo: cut.to,
            })
          )
          .join("\n")
      );
    }
  );
});

test.each([
  ["241", 1],
  ["164", 5],
])("does not split an irreducible or unrelated store refusal (%s)", async (code, count) => {
  const sessions = Array.from({ length: count }, (_, index) => ({
    host,
    sessionId: `session-${index}`,
  }));
  await fixture(
    async (source, requests) => {
      await expect(
        collect(source.intervals({ ...cut, sessions }, AbortSignal.timeout(2_000)))
      ).rejects.toThrow(`ClickHouse ${code}`);
      expect(requests.filter(isIntervalDataRequest)).toHaveLength(1);
    },
    [],
    [],
    () => new Response("Refused", { status: 500, headers: { "X-ClickHouse-Exception-Code": code } })
  );
});

test("does not replay an interval batch after delivering part of it", async () => {
  let reads = 0;
  const read: StoreReader = async function* (_sql, _params, decode) {
    if (_sql === queries.intervalSizes) return;
    reads++;
    yield decode({
      host,
      sessionId,
      from: cut.from,
      to: cut.to,
      state: "model",
      classifier: "fixture",
      revision: "19000000000000001",
      classifiedFrom: cut.from,
      classifiedTo: cut.to,
    });
    throw new StoreResponseError(500, 241);
  };
  const sessions = [
    { host, sessionId },
    { host, sessionId: "second" },
  ];
  const groups = createSources({}, read)
    .intervals({ ...cut, sessions }, new AbortController().signal)
    [Symbol.asyncIterator]();
  await expect(groups.next()).rejects.toThrow("ClickHouse 241");
  expect(reads).toBe(1);
});

test("regroups interleaved store rows so each session arrives once with all its intervals", async () => {
  const row = (session: string, from: number, classifiedFrom: number, classifiedTo: number) => ({
    host,
    sessionId: session,
    from,
    to: from + 10,
    state: "model",
    classifier: "fixture",
    revision: "19000000000000001",
    classifiedFrom,
    classifiedTo,
  });
  const read: StoreReader = async function* (sql, _params, decode) {
    if (sql === queries.intervalSizes) return;
    for (const raw of [
      row(sessionId, 0, -50, 40),
      row("second", 5, 5, 15),
      row(sessionId, 20, 0, 90),
    ])
      yield decode(raw);
  };
  const groups = await collect(
    createSources({}, read).intervals(
      {
        ...cut,
        sessions: [
          { host, sessionId },
          { host, sessionId: "second" },
        ],
      },
      new AbortController().signal
    )
  );
  expect(
    groups.map((group) => [
      group.sessionId,
      group.classified,
      group.intervals.map(({ from }) => from),
    ])
  ).toEqual([
    [sessionId, { from: -50, to: 90 }, [0, 20]],
    ["second", { from: 5, to: 15 }, [5]],
  ]);
  // A bound inside the row's own interval means a decoder drifted from the query.
  const drifted = createSources({}, async function* (sql, _params, decode) {
    if (sql !== queries.intervalSizes) yield decode(row(sessionId, 0, 3, 40));
  }).intervals({ ...cut, sessions: [{ host, sessionId }] }, new AbortController().signal);
  await expect(collect(drifted)).rejects.toThrow("invalid interval row");
});

// How many `claim_periods` columns the fake store reports for `events.issue_sessions`.
let claimColumns = 0;

async function fixture(
  run: (source: Sources, requests: FormData[]) => Promise<void>,
  issues: unknown[] = [],
  revisions: unknown[] = [],
  intervals?: (form: FormData) => Response,
  intervalSizes: unknown[] = []
) {
  const requests: FormData[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      requests.push(form);
      const sql = String(form.get("query"));
      if (sql.replaceAll("\r\n", "\n") === queries.claimPeriodsColumn)
        return storeAnswer(`${JSON.stringify({ n: String(claimColumns) })}\n`);
      if (sql.replaceAll("\r\n", "\n") === queries.membersWithClaimPeriods)
        return storeAnswer(
          `${JSON.stringify({
            issueKey: "DEMO-1",
            host,
            sessionId,
            title: null,
            role: "implementer",
            startedAt: cut.from,
            endedAt: cut.to,
            claimFrom: cut.from,
            claimTo: cut.to,
            evidence: ["claim"],
            claimPeriods: [
              [String(cut.from + 10), String(cut.from + 20)],
              [String(cut.from + 30), null],
            ],
          })}\n`
        );
      if (sql.replaceAll("\r\n", "\n") === queries.issues)
        return storeAnswer(issues.map((row) => JSON.stringify(row)).join("\n"));
      if (
        sql.replaceAll("\r\n", "\n") === queries.selectedIntervalRevisions ||
        sql.replaceAll("\r\n", "\n") === queries.memberRangeIntervalRevisions
      )
        return storeAnswer(revisions.map((row) => JSON.stringify(row)).join("\n"));
      if (sql.replaceAll("\r\n", "\n") === queries.intervalSizes)
        return storeAnswer(intervalSizes.map((row) => JSON.stringify(row)).join("\n"));
      if (sql.replaceAll("\r\n", "\n") === queries.intervals)
        return (
          intervals?.(form) ??
          storeAnswer(
            JSON.stringify({
              host,
              sessionId,
              from: cut.from,
              to: cut.to,
              state: "model",
              classifier: "fixture",
              revision: "19000000000000001",
              classifiedFrom: cut.from - 5,
              classifiedTo: cut.to,
            })
          )
        );
      const rows = sql.includes("events.session_intervals_cuts")
        ? [
            {
              host,
              loaded: cut.to - 1,
              classified: cut.to,
              heldSince: null,
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "2",
            },
            {
              host: "fixture-no-coverage",
              loaded: null,
              classified: null,
              heldSince: null,
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "0",
            },
            {
              host: "fixture-lagging",
              loaded: cut.to,
              classified: cut.to,
              heldSince: null,
              aboveCut: "2",
              invalidations: "0",
              unverifiedIssueLinks: "3",
            },
            {
              host: "fixture-held",
              loaded: cut.to,
              classified: cut.to,
              heldSince: cut.to - 1,
              aboveCut: "0",
              invalidations: "0",
              unverifiedIssueLinks: "0",
            },
          ]
        : sql.includes("transcripts.messages") && form.has("param_session")
          ? form.get("param_session") === "changed"
            ? [{ at: 0, id: "", kind: "source.snapshot_changed", text: "" }]
            : [{ at: cut.from, id: "message-4", kind: "assistant", text: "Synthetic reply." }]
          : sql.includes("events.issue_sessions")
            ? [
                {
                  issueKey: "DEMO-1",
                  host,
                  sessionId,
                  title: null,
                  role: "implementer",
                  startedAt: cut.from,
                  endedAt: null,
                  claimFrom: cut.from,
                  claimTo: null,
                  evidence: ["title", "folder", "parent", "claim"],
                },
                // Rows the schema refuses: no evidence word at all, and a start of the wrong shape.
                ...Array.from({ length: brokenMembershipRows }, (_, index) => ({
                  issueKey: "DEMO-1",
                  host,
                  sessionId: `refused-${index}`,
                  title: null,
                  role: null,
                  startedAt: index % 2 === 0 ? cut.from : "soon",
                  endedAt: null,
                  claimFrom: cut.from,
                  claimTo: null,
                  evidence: index % 2 === 0 ? [] : ["title"],
                })),
              ]
            : null;
      return rows === null
        ? new Response("Unexpected query", { status: 400 })
        : storeAnswer(`${rows.map((row) => JSON.stringify(row)).join("\n")}\n`);
    },
  });
  try {
    await run(createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href }), requests);
  } finally {
    await server.stop(true);
  }
}

const eventOrder = (issuedAt: number, eventId: number, writtenAt: number) =>
  `${String(issuedAt).padStart(15, "0")}${String(eventId).padStart(20, "0")}${String(writtenAt).padStart(15, "0")}`;

test("distinguishes no snapshot from known empty ancestors", async () => {
  const newest = eventOrder(cut.from, 7, cut.from + 1);
  await fixture(
    async (source) => {
      expect(await collect(source.issues(cut, new AbortController().signal))).toEqual([
        {
          key: "DEMO-1",
          project: "DEMO",
          title: "Root",
          status: "todo",
          ancestors: [],
          order: { newest, snapshot: newest },
        },
        {
          key: "FARM-DEMO-9",
          project: "FARM-DEMO",
          title: null,
          status: null,
          ancestors: null,
          order: { newest, snapshot: null },
        },
      ]);
    },
    [
      {
        key: "DEMO-1",
        project: "DEMO",
        title: "Root",
        status: "todo",
        ancestors: [],
        hasSnapshot: true,
        newestEvent: newest,
        snapshotEvent: newest,
      },
      {
        key: "FARM-DEMO-9",
        project: "FARM-DEMO",
        title: null,
        status: null,
        ancestors: [],
        hasSnapshot: false,
        newestEvent: newest,
        snapshotEvent: "",
      },
    ]
  );
});

test("reads the issue events written or issued since the previous refresh", async () => {
  await fixture(async (source, requests) => {
    const read = async (issueCut: ReadCut) => {
      await collect(source.issues(issueCut, new AbortController().signal));
      const form = requests.at(-1);
      return [Number(form?.get("param_previous")), Number(form?.get("param_previousTo"))];
    };
    expect(await read(cut)).toEqual([0, 0]);
    const [previous, previousTo] = await read(incremental);
    expect(previousTo).toBe(incremental.previousTo);
    expect(previous).toBeGreaterThan(0);
    expect(previous).toBeLessThanOrEqual(incremental.previous - visibilityDelayInFixtureMs);
  });
});

test("reads the Dispatch marks of the events written or issued since the previous refresh", async () => {
  const seen: [string, unknown, unknown][] = [];
  // biome-ignore lint/correctness/useYield: the test reads the parameters only, so the store answers no row.
  const read: StoreReader = async function* (sql, params) {
    if (sql === queries.markers || sql === queries.changedMarkers)
      seen.push([
        sql === queries.markers ? "window" : "changed",
        params.previous,
        params.previousTo,
      ]);
  };
  const source = createSources({}, read);
  await collect(source.markers(cut, new AbortController().signal));
  await collect(source.markers(incremental, new AbortController().signal));
  expect(seen.map(([read, , previousTo]) => [read, previousTo])).toEqual([
    ["window", undefined],
    ["changed", incremental.previousTo],
  ]);
});

test("reads the claims written or issued since the previous refresh", async () => {
  const seen: unknown[][] = [];
  // biome-ignore lint/correctness/useYield: the test reads the parameters only, so the store answers no row.
  const read: StoreReader = async function* (sql, params) {
    if (sql === queries.claims) seen.push([params.previous, params.previousTo]);
  };
  const { claims } = createSources({}, read);
  if (!claims) throw new Error("The source reads no claims.");
  await collect(claims(cut, new AbortController().signal));
  await collect(claims(incremental, new AbortController().signal));
  expect(seen.map(([, previousTo]) => previousTo)).toEqual([0, incremental.previousTo]);
  expect(seen[0]?.[0]).toBe(0);
});

test("reads each named issue's parent and the newest snapshot that says it, from every snapshot or those since the previous refresh, and refuses rows that disagree", async () => {
  const event = eventOrder(cut.from, 7, cut.from + 1);
  const older = eventOrder(cut.from, 3, cut.from + 1);
  const rows = [
    {
      key: "DEMO-1",
      parent: null,
      parentKnown: true,
      event,
      owner: "DEMO-3",
      knownParent: null,
      knownEvent: event,
      knownOwner: "DEMO-3",
    },
    {
      key: "DEMO-2",
      parent: null,
      parentKnown: false,
      event,
      owner: "DEMO-4",
      knownParent: "DEMO-1",
      knownEvent: older,
      knownOwner: "DEMO-2",
    },
    {
      key: "DEMO-9",
      parent: null,
      parentKnown: false,
      event,
      owner: "DEMO-4",
      knownParent: null,
      knownEvent: null,
      knownOwner: null,
    },
  ];
  let answer: Record<string, unknown>[] = rows;
  const seen: unknown[] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql !== queries.issueParents) return;
    seen.push(params.previousTo);
    for (const row of answer) yield decode(row);
  };
  const { issueParents } = createSources({}, read);
  if (!issueParents) throw new Error("The source reads no issue parents.");
  const signal = new AbortController().signal;
  expect(await collect(issueParents(cut, signal))).toEqual([
    {
      key: "DEMO-1",
      parent: null,
      parentKnown: true,
      event,
      owner: "DEMO-3",
      known: { parent: null, event, owner: "DEMO-3" },
    },
    {
      key: "DEMO-2",
      parent: null,
      parentKnown: false,
      event,
      owner: "DEMO-4",
      known: { parent: "DEMO-1", event: older, owner: "DEMO-2" },
    },
    { key: "DEMO-9", parent: null, parentKnown: false, event, owner: "DEMO-4", known: null },
  ]);
  await collect(issueParents(incremental, signal));
  expect(seen).toEqual([0, incremental.previousTo]);
  for (const wrong of [
    { ...rows[2], parent: "DEMO-1" },
    { ...rows[0], knownOwner: null, knownEvent: null },
    { ...rows[2], knownParent: "DEMO-1" },
    { ...rows[1], knownEvent: null },
  ]) {
    answer = [wrong];
    await expect(collect(issueParents(cut, signal))).rejects.toThrow(
      "The activity store returned an invalid issue parent row."
    );
  }
});

test("each incremental read bounded by a store stamp overlaps the previous cut", async () => {
  const starts = new Map<string, number>();
  const names = new Map(Object.entries(queries).map(([name, sql]) => [sql, name]));
  const read: StoreReader = async function* (sql, params, decode) {
    const name = names.get(sql);
    if (name !== undefined && "previous" in params) starts.set(name, Number(params.previous));
    if (Array.isArray(params.since))
      starts.set(`${name}.since`, Math.max(...params.since.map(Number)));
    if (sql === queries.epochChanges) yield decode({ n: 0 });
    if (sql === queries.revisionRunFloor) yield decode({ run: "0" });
  };
  const source = createSources({}, read);
  const signal = new AbortController().signal;
  if (
    !source.claims ||
    !source.changedSessions ||
    !source.revisionChanges ||
    !source.workReplacements
  )
    throw new Error("The source lacks an incremental read.");
  await collect(source.issues(incremental, signal));
  await collect(source.claims(incremental, signal));
  await collect(source.markers(incremental, signal));
  await collect(source.changedSessions(incremental, signal));
  await source.revisionChanges(incremental, "1", signal);
  const candidate = { host, sessionId, completeThrough: incremental.to };
  await collect(
    source.workReplacements(
      incremental,
      [candidate, { ...candidate, since: incremental.previous }],
      signal
    )
  );
  expect([...starts.keys()].sort()).toEqual(
    [
      "changedMarkers",
      "changes",
      "claims",
      "epochChanges",
      "revisionChanges",
      "revisionRunFloor",
      "issues",
      "workReplacements",
      "workReplacements.since",
    ].sort()
  );
  for (const [name, start] of starts) {
    expect([name, start > 0]).toEqual([name, true]);
    expect([name, start <= incremental.previous - visibilityDelayInFixtureMs]).toEqual([
      name,
      true,
    ]);
  }
});

test("the classifier change read fails unless the store answers its epoch and run reads with exactly one row", async () => {
  const one = new Map<string, unknown>([
    [queries.epochChanges, { n: 0 }],
    [queries.revisionRunFloor, { run: "0" }],
  ]);
  const answer = (answered: string, rows: readonly unknown[]) =>
    createSources({}, async function* (sql, _params, decode) {
      const answers = sql === answered ? rows : one.has(sql) ? [one.get(sql)] : [];
      for (const row of answers) yield decode(row);
    }).revisionChanges?.(incremental, "1", new AbortController().signal);
  await expect(answer("", [])).resolves.toEqual([]);
  for (const [answered, rows] of [
    [queries.epochChanges, []],
    [queries.epochChanges, [{ n: 0 }, { n: 0 }]],
    [queries.revisionRunFloor, []],
    [queries.revisionRunFloor, [{ run: "0" }, { run: "0" }]],
  ] as const)
    await expect(answer(answered, rows)).rejects.toThrow("without exactly one row");
});

test("rejects malformed projects reported by a public event", async () => {
  await fixture(
    async (source) => {
      await expect(collect(source.issues(cut, new AbortController().signal))).rejects.toThrow(
        "The activity store returned an invalid issue row."
      );
    },
    [
      {
        key: "DEMO-1",
        project: "bad project",
        title: null,
        status: null,
        ancestors: [],
        hasSnapshot: false,
        newestEvent: eventOrder(cut.from, 1, cut.from),
        snapshotEvent: "",
      },
    ]
  );
});

test("reads the canonical membership identity and preserves each evidence kind", async () => {
  await fixture(async (source, requests) => {
    expect(await collect(source.memberships(cut, new AbortController().signal))).toEqual([
      {
        issueKey: "DEMO-1",
        host,
        sessionId,
        title: null,
        role: "implementer",
        startedAt: cut.from,
        endedAt: null,
        evidence: ["title", "folder", "parent", "claim"],
        claimPeriods: [],
        claimSpan: { from: cut.from, to: null },
      },
    ]);
    // Before the store has `claim_periods`, the reader does not name it.
    expect(requests.map((form) => String(form.get("query")).replaceAll("\r\n", "\n"))).toEqual([
      queries.claimPeriodsColumn,
      queries.members,
    ]);
  });
});

test("drops the membership rows it cannot read, counts them, and keeps the others", async () => {
  brokenMembershipRows = 2;
  const said: string[] = [];
  const log = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
  try {
    await fixture(async (source) => {
      const rows = await collect(source.memberships(cut, new AbortController().signal));
      expect(rows.map((row) => row.sessionId)).toEqual([sessionId]);
    });
  } finally {
    log.mockRestore();
    brokenMembershipRows = 0;
  }
  expect(said).toEqual([
    "Activity dropped 2 membership rows it could not read; the first failed at evidence.",
  ]);
});

test("says nothing when every membership row reads", async () => {
  const said: string[] = [];
  const log = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
  try {
    await fixture(async (source) => {
      expect((await collect(source.memberships(cut, new AbortController().signal))).length).toEqual(
        1
      );
    });
  } finally {
    log.mockRestore();
  }
  expect(said).toEqual([]);
});

test("a read that refuses exactly the cap keeps going", async () => {
  brokenMembershipRows = droppedMembershipLimit;
  const said: string[] = [];
  const log = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
  try {
    await fixture(async (source) => {
      const rows = await collect(source.memberships(cut, new AbortController().signal));
      expect(rows.map((row) => row.sessionId)).toEqual([sessionId]);
    });
  } finally {
    log.mockRestore();
    brokenMembershipRows = 0;
  }
  expect(said).toEqual([
    `Activity dropped ${droppedMembershipLimit} membership rows it could not read; the first failed at evidence.`,
  ]);
});

test("a read that refuses more rows than the cap fails, and says the count before it does", async () => {
  brokenMembershipRows = droppedMembershipLimit + 1;
  const said: string[] = [];
  const log = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
  try {
    await fixture(async (source) => {
      await expect(collect(source.memberships(cut, new AbortController().signal))).rejects.toThrow(
        "invalid membership row"
      );
    });
  } finally {
    log.mockRestore();
    brokenMembershipRows = 0;
  }
  expect(said).toEqual([
    `Activity dropped ${droppedMembershipLimit + 1} membership rows it could not read; the first failed at evidence.`,
  ]);
});

test("the issue-link coverage names the membership rows this version could not read", async () => {
  brokenMembershipRows = 2;
  const log = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    await fixture(async (source) => {
      await collect(source.memberships(cut, new AbortController().signal));
      const links = (await source.coverage(cut, new AbortController().signal)).find(
        (row) => row.source === "issue links"
      );
      expect(links?.detail).toContain("Membership rows this version could not read: 2.");
    });
  } finally {
    log.mockRestore();
    brokenMembershipRows = 0;
  }
});

test("reads each claim period of a root claim row once the store has the column", async () => {
  claimColumns = 1;
  try {
    await fixture(async (source, requests) => {
      expect(await collect(source.memberships(cut, new AbortController().signal))).toEqual([
        {
          issueKey: "DEMO-1",
          host,
          sessionId,
          title: null,
          role: "implementer",
          startedAt: cut.from,
          endedAt: cut.to,
          evidence: ["claim"],
          claimPeriods: [
            { from: cut.from + 10, to: cut.from + 20 },
            { from: cut.from + 30, to: null },
          ],
          claimSpan: { from: cut.from, to: cut.to },
        },
      ]);
      expect(String(requests.at(-1)?.get("query")).replaceAll("\r\n", "\n")).toBe(
        queries.membersWithClaimPeriods
      );
    });
  } finally {
    claimColumns = 0;
  }
});

test("binds transcript scope and a tie-breaking cursor as typed parameters", async () => {
  await fixture(async (source, requests) => {
    const requestHost = "fixture'host";
    const rows = await source.transcript(
      requestHost,
      sessionId,
      cut.from,
      cut.to,
      { at: cut.from, id: "message-3" },
      5,
      new AbortController().signal,
      cut.to + 100
    );
    expect(rows).toEqual([
      { at: cut.from, id: "message-4", kind: "assistant", text: "Synthetic reply." },
    ]);
    const [form] = requests;
    if (!form) throw new Error("The transcript reader issued no request.");
    const sql = String(form.get("query"));
    expect(sql).toContain("{host:String}");
    expect(sql).toContain("{session:String}");
    expect(sql).toContain("{afterId:String}");
    expect(sql).not.toContain(requestHost);
    expect(form.get("param_host")).toBe("fixture\\'host");
    expect(form.get("param_afterId")).toBe("message-3");
    expect(form.get("param_limit")).toBe("5");
    expect(form.get("param_observedAt")).toBe(String(cut.to + 100));
  });
});

test("an abort after a yielded row prevents iteration from continuing", async () => {
  await fixture(async (source) => {
    const controller = new AbortController();
    const items = source.memberships(cut, controller.signal)[Symbol.asyncIterator]();
    expect((await items.next()).done).toBe(false);
    const reason = new Error("cancel fixture");
    controller.abort(reason);
    await expect(items.next()).rejects.toBe(reason);
  });
});

test("a changed transcript cannot return an empty page under the old observation", async () => {
  await fixture(async (source) => {
    await expect(
      source.transcript(
        host,
        "changed",
        cut.from,
        cut.to,
        null,
        1,
        new AbortController().signal,
        cut.to
      )
    ).rejects.toBeInstanceOf(TranscriptObservationError);
  });
});

test("a committed transcript load certifies its clean frontier even before the selected end", async () => {
  await fixture(async (source) => {
    const rows = (await source.coverage(cut, new AbortController().signal)).filter(
      (row) => row.source === "transcripts"
    );
    expect(
      rows.map(({ host, state, completeThrough }) => ({ host, state, completeThrough }))
    ).toEqual([
      { host, state: "partial", completeThrough: cut.to - 1 },
      { host: "fixture-no-coverage", state: "unknown", completeThrough: undefined },
      { host: "fixture-lagging", state: "complete", completeThrough: cut.to },
      { host: "fixture-held", state: "partial", completeThrough: undefined },
    ]);
  });
});

test("only a clean interval frontier can certify a historical selection", async () => {
  await fixture(async (source) => {
    const rows = (await source.coverage(cut, new AbortController().signal)).filter(
      (row) => row.source === "intervals"
    );
    expect(
      rows.map(({ host, state, completeThrough }) => ({ host, state, completeThrough }))
    ).toEqual([
      { host, state: "partial", completeThrough: cut.to - 1 },
      { host: "fixture-no-coverage", state: "unknown", completeThrough: undefined },
      { host: "fixture-lagging", state: "partial", completeThrough: undefined },
      { host: "fixture-held", state: "partial", completeThrough: undefined },
    ]);
  });
});

test("keeps per-session certification distinct from host lag", async () => {
  const lagging = "fixture-lagging";
  await fixture(
    async (source, requests) => {
      const signal = new AbortController().signal;
      const coverage = await source.coverage(cut, signal);
      expect(
        coverage.find((row) => row.source === "intervals" && row.host === lagging)?.state
      ).toBe("partial");
      const revisions = source.intervalRevisions;
      if (!revisions) throw new Error("The source does not report interval revisions.");
      const observedAt = cut.to + 100;
      expect(await collect(revisions({ ...cut, observedAt }, signal))).toEqual([
        { host: lagging, sessionId: "current", revision: "10", certified: true, refused: false },
        {
          host: lagging,
          sessionId: "stale-load",
          revision: "11",
          certified: false,
          refused: false,
        },
        { host: lagging, sessionId: "refused", revision: "12", certified: false, refused: true },
      ]);
      expect(requests.at(-1)?.get("param_observedAt")).toBe(String(observedAt));
    },
    [],
    [
      { host: lagging, sessionId: "current", revision: "10", certified: 1, refused: 0 },
      { host: lagging, sessionId: "stale-load", revision: "11", certified: 0, refused: 0 },
      { host: lagging, sessionId: "refused", revision: "12", certified: 0, refused: 1 },
    ]
  );
});

test("an interval revision row with no session or no certification decision is left out, and the read goes on", async () => {
  await fixture(
    async (source) => {
      const revisions = source.intervalRevisions;
      if (!revisions) throw new Error("The source does not report interval revisions.");
      expect(await collect(revisions(cut, new AbortController().signal))).toEqual([
        { host, sessionId, revision: "12", certified: true, refused: false },
      ]);
    },
    [],
    [
      { host, sessionId, revision: "10" },
      { host, sessionId: "", revision: "11", certified: 1, refused: 0 },
      { host, sessionId, revision: "12", certified: 1, refused: 0 },
    ]
  );
});

test("a member key with an empty session is left out, and the reads of every member go on", async () => {
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql === queries.sessionKeys) {
      yield decode({ host, sessionId: "" });
      yield decode({ host, sessionId });
    } else if (sql === queries.memberRangeIntervalRevisions) {
      expect([params.lowSession, params.highSession]).toEqual([sessionId, sessionId]);
      yield decode({ host, sessionId, revision: "7", certified: 1, refused: 0 });
    } else throw new Error("Unexpected query.");
  };
  const source = createSources({}, read);
  const signal = new AbortController().signal;
  expect(await Array.fromAsync(source.changedSessions?.(cut, signal) ?? [])).toEqual([
    { host, sessionId },
  ]);
  expect(await Array.fromAsync(source.intervalRevisions?.(cut, signal) ?? [])).toEqual([
    { host, sessionId, revision: "7", certified: true, refused: false },
  ]);
});

test("a changed session row with an empty session is left out, and the change read goes on", async () => {
  const read: StoreReader = async function* (sql, _params, decode) {
    expect(sql).toBe(queries.changes);
    yield decode({ host, sessionId: "" });
    yield decode({ host: "", sessionId });
    yield decode({ host, sessionId });
  };
  const changed = createSources({}, read).changedSessions?.(
    incremental,
    new AbortController().signal
  );
  expect(await Array.fromAsync(changed ?? [])).toEqual([
    { host: "", sessionId },
    { host, sessionId },
  ]);
});

test("a classifier change row with an empty session is left out, and the change read goes on", async () => {
  const read: StoreReader = async function* (sql, _params, decode) {
    if (sql === queries.epochChanges) yield decode({ n: "0" });
    else if (sql === queries.revisionRunFloor) yield decode({ run: "5" });
    else if (sql === queries.revisionChanges) {
      yield decode({ host, sessionId: "", revision: "6" });
      yield decode({ host, sessionId, revision: null });
    } else throw new Error("Unexpected query.");
  };
  const source = createSources({}, read);
  expect(await source.revisionChanges?.(incremental, "7", new AbortController().signal)).toEqual([
    { host, sessionId },
  ]);
});

test("a transcript span row with an empty session or no span is left out, and the span read goes on", async () => {
  const read: StoreReader = async function* (sql, _params, decode) {
    expect(sql).toBe(queries.allTranscriptSpans);
    yield decode({ host, sessionId: "", from: cut.from, to: cut.from + 1, state: "exact" });
    yield decode({ host, sessionId: "same-ms", from: cut.from, to: cut.from, state: "exact" });
    yield decode({ host, sessionId, from: cut.from, to: cut.from + 1, state: "exact" });
  };
  const spans = createSources({}, read).transcriptSpans?.(cut, new AbortController().signal);
  expect(await Array.fromAsync(spans ?? [])).toEqual([
    { host, sessionId, from: cut.from, to: cut.from + 1 },
  ]);
});

test("a compaction mark with an empty session is left out, and the mark read goes on", async () => {
  const mark = { issueKey: "DEMO-1", at: cut.from, label: "Context compacted", href: null };
  const read: StoreReader = async function* (sql, _params, decode) {
    if (sql === queries.markers)
      yield decode({ ...mark, id: "dispatch-1", kind: "issue.created", label: "issue.created" });
    else if (sql === queries.allCompactions) {
      yield decode({ ...mark, id: "compaction-a", kind: "compaction", host, sessionId: "" });
      yield decode({ ...mark, id: "compaction-b", kind: "compaction", host, sessionId });
    } else throw new Error("Unexpected query.");
  };
  const marks = await collect(createSources({}, read).markers(cut, new AbortController().signal));
  expect(marks.map(({ id }) => id)).toEqual(["dispatch-1", "compaction-b"]);
});

test("T15 prior interval reads bind an exact revision for each host-qualified session", async () => {
  const pairs = [
    { host, sessionId, revision: "19000000000000000" },
    { host: "other-host", sessionId, revision: "19000000000000001" },
  ];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql === queries.intervalSizes) return;
    expect(sql).toBe(queries.previousIntervals);
    expect(params.hosts).toEqual([host, "other-host"]);
    expect(params.sessions).toEqual([sessionId, sessionId]);
    expect(params.revisions).toEqual(["19000000000000000", "19000000000000001"]);
    yield decode({
      ...pairs[1],
      from: cut.from,
      to: cut.to,
      state: "model",
      classifier: "fixture",
      classifiedFrom: cut.from,
      classifiedTo: cut.to,
    });
  };
  const source = createSources({}, read);
  const previousIntervals = source.previousIntervals;
  if (!previousIntervals) throw new Error("The source cannot read a prior interval revision.");
  const [match] = await collect(previousIntervals(cut, pairs, new AbortController().signal));
  expect(match?.host).toBe("other-host");
  expect(match?.intervals.map(({ revision }) => revision)).toEqual(["19000000000000001"]);
});

test("T15 replacement reads take a change the store stamped before the prior cut and showed after it, and refuse reversed cuts", async () => {
  const changes = [
    { host, sessionId, stamp: cut.from - 60_000 },
    { host: "other-host", sessionId, stamp: cut.from + 1 - 60_000 },
  ];
  const source = createSources({}, async function* (sql, params, decode) {
    expect(sql).toBe(queries.workReplacements);
    expect(params.observedAt).toBe(cut.to);
    expect(params.hosts).toEqual([host, "other-host"]);
    expect(params.sessions).toEqual([sessionId, sessionId]);
    expect(params.completeThrough).toEqual([cut.to - 30, cut.to - 10]);
    const since = params.since as readonly number[];
    for (const [index, change] of changes.entries())
      if (
        change.stamp >= Number(params.previous) &&
        change.stamp >= Number(since[index]) &&
        change.stamp < Number(params.observedAt)
      )
        yield decode({ host: change.host, sessionId: change.sessionId });
  });
  const workReplacements = source.workReplacements;
  if (!workReplacements) throw new Error("The source cannot read work replacements.");
  const candidates = [
    { host, sessionId, completeThrough: cut.to - 30 },
    { host: "other-host", sessionId, completeThrough: cut.to - 10, since: cut.from + 1 },
  ];
  const signal = new AbortController().signal;
  expect(
    await collect(workReplacements({ ...cut, previous: cut.from }, candidates, signal))
  ).toEqual([
    { host, sessionId },
    { host: "other-host", sessionId },
  ]);
  await expect(
    collect(workReplacements({ ...cut, previous: cut.to + 1 }, candidates, signal))
  ).rejects.toThrow("Use valid source checkpoints in observation order.");
});

test("interval groups carry the exact classifier revision and result bounds", async () => {
  await fixture(async (source) => {
    const rows = await collect(
      source.intervals({ ...cut, sessions: [{ host, sessionId }] }, new AbortController().signal)
    );
    expect(rows).toEqual([
      {
        host,
        sessionId,
        classified: { from: cut.from - 5, to: cut.to },
        intervals: [
          {
            from: cut.from,
            to: cut.to,
            state: "model",
            classifier: "fixture",
            revision: "19000000000000001",
          },
        ],
      },
    ]);
  });
});

test("recovery keeps the historical revisions aligned when a read splits at the memory limit", async () => {
  const sessions = [
    { host: "first", sessionId: "same", revision: "19000000000000001" },
    { host: "second", sessionId: "same", revision: "19000000000000004" },
  ] as const;
  const reads: unknown[] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql === queries.intervalSizes) return;
    expect(sql).toBe(queries.recoverableWork);
    reads.push([params.hosts, params.sessions, params.revisions, params.observedAt]);
    if (Array.isArray(params.hosts) && params.hosts.length > 1)
      throw new StoreResponseError(500, 241);
    if (Array.isArray(params.hosts) && params.hosts[0] === "first") {
      yield decode({
        host: "first",
        sessionId: "same",
        from: "1900000000001",
        to: "1900000000005",
        classifiedFrom: "1900000000000",
        classifiedTo: "1900000000006",
        completeThrough: "1900000000006",
        state: "model",
        classifier: "fixture",
        revision: "19000000000000001",
      });
    }
  };
  const source = createSources({}, read);
  if (!source.recoverableWork) throw new Error("Missing recoverable work source.");
  const signal = new AbortController().signal;
  const groups = await collect(source.recoverableWork({ ...cut, sessions }, signal));
  expect(groups).toEqual([
    {
      host: "first",
      sessionId: "same",
      classified: { from: 1_900_000_000_000, to: 1_900_000_000_006 },
      completeThrough: 1_900_000_000_006,
      intervals: [
        {
          from: 1_900_000_000_001,
          to: 1_900_000_000_005,
          state: "model",
          classifier: "fixture",
          revision: "19000000000000001",
        },
      ],
    },
  ]);
  expect(reads).toEqual([
    [["first", "second"], ["same", "same"], ["19000000000000001", "19000000000000004"], cut.to],
    [["first"], ["same"], ["19000000000000001"], cut.to],
    [["second"], ["same"], ["19000000000000004"], cut.to],
  ]);
  await expect(
    collect(
      source.recoverableWork({ ...cut, sessions: [{ ...sessions[0], revision: "bogus" }] }, signal)
    )
  ).rejects.toThrow("Invalid classifier revision");
  expect(reads).toHaveLength(3);
});

test("recovery proof reads batch metadata without opening interval reads", async () => {
  const sessions = Array.from({ length: 1025 }, (_, index) => ({
    host: "fixture",
    sessionId: `session-${index}`,
    revision: String(index + 1),
  }));
  const batches: unknown[] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    expect(sql).toBe(queries.recoverableWorkProofs);
    const keys = params.sessions;
    const revisions = params.revisions;
    if (!Array.isArray(keys) || !Array.isArray(revisions))
      throw new Error("Missing proof parameters.");
    batches.push([keys.length, keys[0], revisions[0], keys.at(-1), revisions.at(-1)]);
    if (keys[0] === "session-0")
      yield decode({
        host: "fixture",
        sessionId: "session-0",
        revision: "1",
        completeThrough: "1900000000006",
      });
  };
  const source = createSources({}, read);
  if (!source.recoverableWorkProofs) throw new Error("Missing recoverable work proofs.");
  const rows = await collect(
    source.recoverableWorkProofs({ ...cut, sessions }, new AbortController().signal)
  );
  expect(rows).toEqual([
    { host: "fixture", sessionId: "session-0", revision: "1", completeThrough: 1_900_000_000_006 },
  ]);
  expect(batches).toEqual([
    [1024, "session-0", "1", "session-1023", "1024"],
    [1, "session-1024", "1025", "session-1024", "1025"],
  ]);
});

test.each(["proofs", "sizes", "payload"] as const)(
  "splits memory-refused recovery %s over HTTP and reports only failed leaves",
  async (kind) => {
    const sessions = [
      { host, sessionId: "session-0", revision: "7" },
      { host, sessionId: "session-1", revision: "8" },
    ];
    const target = {
      proofs: queries.recoverableWorkProofs,
      sizes: queries.intervalSizes,
      payload: queries.recoverableWork,
    }[kind];
    const reads: string[][] = [];
    const failed: string[][] = [];
    let failLeaf = false;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const ids = String(form.get("param_sessions")).match(/session-\d+/g) ?? [];
        if (sql === target) {
          reads.push(ids);
          if (ids.length > 1 || (failLeaf && ids[0] === "session-0"))
            return new Response("Memory limit", {
              status: 500,
              headers: { "X-ClickHouse-Exception-Code": "241" },
            });
        }
        return storeAnswer(
          ids
            .map((sessionId) => {
              const revision = sessionId === "session-0" ? "7" : "8";
              if (sql === queries.intervalSizes) return { host, sessionId, intervals: 1 };
              if (sql === queries.recoverableWorkProofs)
                return { host, sessionId, revision, completeThrough: cut.to - 1 };
              expect(sql).toBe(queries.recoverableWork);
              return {
                host,
                sessionId,
                from: cut.from,
                to: cut.to - 1,
                classifiedFrom: cut.from,
                classifiedTo: cut.to - 1,
                completeThrough: cut.to - 1,
                revision,
                state: "model",
                classifier: "fixture",
              };
            })
            .map((row) => JSON.stringify(row))
            .join("\n")
        );
      },
    });
    try {
      const source = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
      const read = kind === "proofs" ? source.recoverableWorkProofs : source.recoverableWork;
      if (!read) throw new Error("Missing recovery source.");
      const scoped = {
        ...cut,
        sessions,
        onReadFailure: (keys: readonly { sessionId: string }[]) =>
          failed.push(keys.map((key) => key.sessionId)),
      };
      const signal = new AbortController().signal;
      const ids = async () =>
        (await collect<{ sessionId: string }>(read(scoped, signal))).map((row) => row.sessionId);
      const pieces = [["session-0", "session-1"], ["session-0"], ["session-1"]];
      expect(await ids()).toEqual(["session-0", "session-1"]);
      expect(reads).toEqual(pieces);
      expect(failed).toEqual([]);
      reads.length = 0;
      failLeaf = true;
      expect(await ids()).toEqual(["session-1"]);
      expect(reads).toEqual(pieces);
      expect(failed).toEqual([["session-0"]]);
    } finally {
      await server.stop(true);
    }
  }
);

test.each([false, true])(
  "reports remaining recovery keys when a 241 split expires (refresh budget: %s)",
  async (sharedBudget) => {
    const sessions = [
      { host, sessionId },
      { host, sessionId: "another" },
    ];
    const deadline = new AbortController();
    const timeout = spyOn(AbortSignal, "timeout").mockReturnValueOnce(deadline.signal);
    const failed: unknown[] = [];
    const reads: unknown[] = [];
    const refused = new StoreResponseError(500, 241);
    const read: StoreReader = async function* (sql, params, _decode, signal) {
      expect(sql).toBe(queries.recoverableWorkProofs);
      reads.push(params.sessions);
      if (reads.length === 1) throw refused;
      deadline.abort(new Error("Split deadline expired."));
      signal.throwIfAborted();
      yield* [];
    };
    try {
      const source = createSources({}, read);
      if (!source.recoverableWorkProofs) throw new Error("Missing recovery source.");
      expect(
        await collect(
          source.recoverableWorkProofs(
            {
              ...cut,
              sessions,
              ...(sharedBudget ? { recoveryDeadline: deadline.signal } : {}),
              onReadFailure: (keys, cause, operation, budgetExpired) =>
                failed.push([keys, cause, operation, budgetExpired]),
            },
            new AbortController().signal
          )
        )
      ).toEqual([]);
      expect(timeout).toHaveBeenCalledTimes(sharedBudget ? 0 : 1);
      expect(reads).toEqual([[sessionId, "another"], [sessionId]]);
      expect(failed).toEqual([
        [[sessions[0]], refused, "proofs", sharedBudget],
        [[sessions[1]], refused, "proofs", sharedBudget],
      ]);
    } finally {
      timeout.mockRestore();
    }
  }
);

test("discards a partially read recovery piece without replaying it", async () => {
  const sessions = [
    { host, sessionId },
    { host, sessionId: "another" },
  ];
  const failed: unknown[] = [];
  let payloads = 0;
  const read: StoreReader = async function* (sql, _params, decode) {
    if (sql === queries.intervalSizes) return;
    expect(sql).toBe(queries.recoverableWork);
    payloads++;
    yield decode({
      host,
      sessionId,
      from: cut.from,
      to: cut.to - 1,
      classifiedFrom: cut.from,
      classifiedTo: cut.to - 1,
      completeThrough: cut.to - 1,
      state: "model",
      classifier: "fixture",
      revision: "1",
    });
    throw new StoreResponseError(500, 241);
  };
  const source = createSources({}, read);
  if (!source.recoverableWork) throw new Error("Missing recovery source.");
  const rows = await collect(
    source.recoverableWork(
      { ...cut, sessions, onReadFailure: (keys) => failed.push(keys) },
      new AbortController().signal
    )
  );
  expect(rows).toEqual([]);
  expect(payloads).toBe(1);
  expect(failed).toEqual([sessions]);
});

test.each(["keys", "interval estimates"] as const)(
  "drains completed recovery packets and defers the next packet bounded by %s",
  async (limit) => {
    const count = limit === "keys" ? 80 : 5;
    const sessions = Array.from({ length: count }, (_, i) => ({
      host,
      sessionId: `session-${i}`,
      revision: "1",
    }));
    const deadline = new AbortController();
    const expired = new Error("recovery budget expired");
    const received: string[] = [];
    const requested: string[][] = [];
    const deferred: unknown[] = [];
    const read: StoreReader = async function* (sql, params, decode) {
      const ids = params.sessions;
      if (!Array.isArray(ids)) throw new Error("Missing fixture sessions.");
      if (sql === queries.intervalSizes) {
        for (const sessionId of ids)
          yield decode({ host, sessionId, intervals: limit === "keys" ? 1 : 160_000 });
      } else {
        expect(sql).toBe(queries.recoverableWork);
        requested.push(ids);
        for (const sessionId of ids)
          yield decode({
            host,
            sessionId,
            from: cut.from,
            to: cut.to - 1,
            classifiedFrom: cut.from,
            classifiedTo: cut.to - 1,
            completeThrough: cut.to - 1,
            state: "model",
            classifier: "fixture",
            revision: "1",
          });
      }
    };
    const source = createSources({}, read);
    if (!source.recoverableWork) throw new Error("Missing recovery source.");
    for await (const group of source.recoverableWork(
      {
        ...cut,
        sessions,
        recoveryDeadline: deadline.signal,
        onReadFailure: (keys, cause, stage) => deferred.push([keys, cause, stage]),
      },
      new AbortController().signal
    )) {
      received.push(group.sessionId);
      if (received.length === 1) deadline.abort(expired);
    }
    expect(received.length).toBeGreaterThan(0);
    expect(received.length).toBeLessThan(sessions.length);
    expect(received).toEqual(sessions.slice(0, received.length).map(({ sessionId }) => sessionId));
    expect(requested).toEqual([received]);
    const remaining = deferred.flatMap((report) => {
      if (!Array.isArray(report)) throw new Error("Missing deferred recovery report.");
      const [keys, cause, stage] = report;
      expect(cause).toBe(expired);
      expect(stage).toBe("intervals");
      return keys;
    });
    expect(remaining).toEqual(
      sessions.slice(received.length).map(({ host, sessionId }) => ({ host, sessionId }))
    );
  }
);

test.each(["schema", "cancelled"] as const)(
  "keeps a %s recovery proof read fatal",
  async (kind) => {
    const controller = new AbortController();
    const aborted = new Error("Caller cancelled recovery.");
    const failed: unknown[] = [];
    const read: StoreReader = async function* (_sql, _params, decode, signal) {
      if (kind === "cancelled") controller.abort(aborted);
      signal.throwIfAborted();
      yield decode({ host, sessionId, revision: "invalid", completeThrough: cut.to - 1 });
    };
    const source = createSources({}, read);
    if (!source.recoverableWorkProofs) throw new Error("Missing recovery source.");
    const rows = collect(
      source.recoverableWorkProofs(
        { ...cut, sessions: [{ host, sessionId }], onReadFailure: (keys) => failed.push(keys) },
        controller.signal
      )
    );
    if (kind === "cancelled") await expect(rows).rejects.toBe(aborted);
    else await expect(rows).rejects.toThrow("invalid recoverable work proof row");
    expect(failed).toEqual([]);
  }
);

test("a non-host source receipt reports the observation without claiming complete data", async () => {
  await fixture(async (source) => {
    const observedAt = cut.to + 100;
    const rows = (
      await source.coverage({ ...cut, observedAt }, new AbortController().signal)
    ).filter((row) => row.host === null && row.source !== "issue links");
    expect(rows.map((row) => row.source)).toEqual([
      "dispatch",
      "memberships",
      "stage_visits",
      "pull_requests",
    ]);
    for (const row of rows) {
      expect(row.state).toBe("unknown");
      expect(row.through).toBeNull();
      expect(row.detail).toContain(new Date(observedAt).toISOString());
    }
  });
});

test("issue link coverage counts the links the membership read rejected, and sends the coverage read their hosts", async () => {
  const link = (issueKey: string, linkHost: string, sessionId: string) => ({
    issueKey,
    host: linkHost,
    sessionId,
    title: null,
    role: null,
    startedAt: cut.from,
    endedAt: null,
    evidence: ["title"],
    claimFrom: cut.from,
    claimTo: null,
  });
  const coverageReads: { sql: string; params: Record<string, unknown> }[] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql === queries.claimPeriodsColumn) yield decode({ n: 0 });
    if (sql === queries.members) {
      yield decode(link("DEMO-1", host, "kept"));
      yield decode(link("DEMO-007", "fixture-only-rejected", "bad-key"));
      yield decode(link("DEMO-1", "", "no-host"));
      yield decode(link("demo-2", "", "both"));
    }
    if (sql === queries.coverage) coverageReads.push({ sql, params });
  };
  const source = createSources({}, read);
  const signal = new AbortController().signal;
  expect(
    (await collect(source.memberships(cut, signal))).map(({ sessionId }) => sessionId)
  ).toEqual(["kept"]);
  const rows = await source.coverage(cut, signal);
  expect(rows.find((row) => row.source === "issue links")?.detail).toBe(
    "Rejected membership rows with invalid issue keys: 2. Rejected membership rows without a transcript host: 2. Membership rows this version could not read: 0. Claim-linked session coverage depends on the store."
  );
  expect(coverageReads.map(({ params }) => params.linkHosts)).toEqual([
    [host, "fixture-only-rejected"],
  ]);
});

test("reads only the named sessions' links, in parts within the store's form-field limit", async () => {
  await fixture(async (source, requests) => {
    const sessions = Array.from({ length: 4_000 }, (_, index) => ({
      host,
      sessionId: `${"s".repeat(30)}-${index}`,
    }));
    await collect(source.memberships({ ...incremental, sessions }, new AbortController().signal));
    const queried = (form: FormData) => String(form.get("query")).replaceAll("\r\n", "\n");
    const parts = requests.filter((form) => queried(form) === queries.namedMembers);
    expect(parts.length).toBeGreaterThan(1);
    for (const form of parts)
      for (const field of ["param_hosts", "param_sessions"])
        expect(Buffer.byteLength(String(form.get(field)))).toBeLessThanOrEqual(formFieldLimitBytes);
    expect(parts.flatMap((form) => String(form.get("param_sessions")).match(/s+-\d+/g))).toEqual(
      sessions.map((row) => row.sessionId)
    );
    expect(
      requests.filter((form) =>
        [queries.members, queries.membersWithClaimPeriods].includes(queried(form))
      )
    ).toEqual([]);
  });
});

test("a read of no named sessions reads no link", async () => {
  await fixture(async (source, requests) => {
    expect(
      await collect(
        source.memberships({ ...incremental, sessions: [] }, AbortSignal.timeout(2_000))
      )
    ).toEqual([]);
    expect(
      requests.filter((form) => String(form.get("query")).includes("events.issue_sessions"))
    ).toEqual([]);
  });
});

test("tells the writer each link it does not publish, why, and when it was live", async () => {
  const link = (issueKey: string, linkHost: string, linkSession: string) => ({
    issueKey,
    host: linkHost,
    sessionId: linkSession,
    title: null,
    role: null,
    startedAt: cut.from,
    endedAt: null,
    evidence: ["title"],
    claimFrom: cut.from,
    claimTo: null,
    transcriptTo: cut.from + 7,
  });
  const read: StoreReader = async function* (sql, _params, decode) {
    if (sql === queries.claimPeriodsColumn) yield decode({ n: 0 });
    if (sql === queries.members || sql === queries.namedMembers) {
      yield decode(link("DEMO-1", host, "kept"));
      yield decode({
        ...link("DEMO-007", "fixture-only-rejected", "bad-key"),
        endedAt: String(cut.from + 9),
      });
      yield decode(link("DEMO-1", "", "no-host"));
      yield decode(link("demo-2", "", "both"));
      yield decode({ ...link("DEMO-1", host, "unreadable"), evidence: [] });
    }
  };
  const source = createSources({}, read);
  const signal = new AbortController().signal;
  const log = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const named = { ...incremental, sessions: [{ host, sessionId: "kept" }] };
    for (const readCut of [cut, named] as ReadCut[]) {
      const rejected: RejectedLink[] = [];
      const rows = await collect(source.memberships(readCut, signal, (row) => rejected.push(row)));
      expect(rows.map((row) => row.sessionId)).toEqual(["kept"]);
      const flags = {
        invalidKey: false,
        noHost: false,
        unreadable: false,
        startedAt: cut.from,
        endedAt: null,
        ...(readCut === named ? { transcriptTo: cut.from + 7 } : {}),
      };
      expect(rejected).toEqual([
        {
          ...flags,
          issueKey: "DEMO-007",
          host: "fixture-only-rejected",
          sessionId: "bad-key",
          invalidKey: true,
          endedAt: cut.from + 9,
        },
        { ...flags, issueKey: "DEMO-1", host: "", sessionId: "no-host", noHost: true },
        {
          ...flags,
          issueKey: "demo-2",
          host: "",
          sessionId: "both",
          invalidKey: true,
          noHost: true,
        },
        { ...flags, issueKey: "DEMO-1", host, sessionId: "unreadable", unreadable: true },
      ]);
    }
  } finally {
    log.mockRestore();
  }
});

test("the coverage read takes the writer's account of the window's links when it gives one", async () => {
  const linkHosts: unknown[] = [];
  // biome-ignore lint/correctness/useYield: the test reads the parameters only, so the store answers no row.
  const read: StoreReader = async function* (sql, params) {
    if (sql === queries.coverage) linkHosts.push(params.linkHosts);
  };
  const rows = await createSources({}, read).coverage(incremental, new AbortController().signal, {
    invalidKey: 3,
    noHost: 1,
    unreadable: 2,
    hosts: ["kept-host", "rejected-host"],
  });
  expect(rows.find((row) => row.source === "issue links")?.detail).toBe(
    "Rejected membership rows with invalid issue keys: 3. Rejected membership rows without a transcript host: 1. Membership rows this version could not read: 2. Claim-linked session coverage depends on the store."
  );
  expect(linkHosts).toEqual([["kept-host", "rejected-host"]]);
});

test("a coverage read before any membership read says the window's rejected links are unknown, not zero", async () => {
  const linkHosts: unknown[] = [];
  // biome-ignore lint/correctness/useYield: the test reads the parameters only, so the store answers no row.
  const read: StoreReader = async function* (sql, params) {
    if (sql === queries.coverage) linkHosts.push(params.linkHosts);
  };
  const rows = await createSources({}, read).coverage(cut, new AbortController().signal);
  const links = rows.find((row) => row.source === "issue links");
  expect(links?.state).toBe("unknown");
  expect(links?.detail).toContain("unknown");
  expect(links?.detail).not.toMatch(/\d+\./);
  expect(linkHosts).toEqual([[]]);
});

test("an empty replacement set does not open heavy reads", async () => {
  await fixture(async (source, requests) => {
    const emptyCut = { ...cut, sessions: [] };
    const signal = new AbortController().signal;
    expect(await collect(source.activity(emptyCut, signal))).toEqual([]);
    expect(await collect(source.intervals(emptyCut, signal))).toEqual([]);
    expect(requests).toHaveLength(0);
  });
});

test("a lone signal aborts an outstanding store request", async () => {
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch() {
      entered.resolve();
      await release.promise;
      return new Response("");
    },
  });
  const controller = new AbortController();
  try {
    const source = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
    const read = collect(source.issues(cut, controller.signal));
    await entered.promise;
    const reason = new Error("abort active request");
    controller.abort(reason);
    await expect(read).rejects.toBe(reason);
  } finally {
    release.resolve();
    await server.stop(true);
  }
});

/** One request of a classifier revisions read: its form, its first member's index, its size. */
type RevisionPart = { form: "range" | "list"; start: number; size: number };

/**
 * A store whose member keys are `count` sessions, the first half on one host and the rest on
 * another, and whose revisions reads answer one row for each member that the request selects,
 * after `fail(part, attempt)` refuses it with a ClickHouse code or not.
 */
function revisionStore(
  count: number,
  fail: (part: RevisionPart, attempt: number) => number | null = () => null
) {
  const keys = Array.from({ length: count }, (_, index) => ({
    host: index < count / 2 ? "host-a" : "host-b",
    sessionId: `s${String(index).padStart(6, "0")}`,
  }));
  const order = (a: (typeof keys)[number], b: (typeof keys)[number]) =>
    a.host === b.host
      ? a.sessionId.localeCompare(b.sessionId, "en")
      : a.host.localeCompare(b.host, "en");
  const parts: RevisionPart[] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql === queries.sessionKeys) {
      for (const key of keys) yield decode(key);
      return;
    }
    let form: RevisionPart["form"];
    let selected: typeof keys;
    if (sql === queries.memberRangeIntervalRevisions) {
      // A part of any size is a short request: it names no session list.
      if ("sessions" in params || "hosts" in params) throw new Error("A range names a list.");
      const low = { host: String(params.lowHost), sessionId: String(params.lowSession) };
      const high = { host: String(params.highHost), sessionId: String(params.highSession) };
      form = "range";
      selected = keys.filter((key) => order(key, low) >= 0 && order(key, high) <= 0);
    } else if (sql === queries.selectedIntervalRevisions) {
      const hosts = params.hosts as string[];
      form = "list";
      selected = (params.sessions as string[]).map((sessionId, i) => ({
        host: hosts[i] ?? "",
        sessionId,
      }));
    } else throw new Error("Unexpected query.");
    const first = selected[0]?.sessionId;
    const part = {
      form,
      start: keys.findIndex(({ sessionId }) => sessionId === first),
      size: selected.length,
    };
    const attempt = parts.filter(
      (seen) => seen.form === form && seen.start === part.start && seen.size === part.size
    ).length;
    parts.push(part);
    const code = fail(part, attempt);
    if (code !== null) throw new StoreResponseError(500, code);
    for (const key of selected) yield decode({ ...key, revision: "7", certified: 1, refused: 0 });
  };
  const source = createSources({}, read, { revisionRetryDelays: [1, 1] });
  return { source, parts, keys };
}
const holds = (part: RevisionPart, index: number) =>
  part.start <= index && index < part.start + part.size;
/** Every row the read yields, and the failure that ends it, if any. */
async function readRevisions(source: Sources, readCut: ReadCut = cut) {
  const rows: { host: string; sessionId: string }[] = [];
  let failure: unknown = null;
  try {
    for await (const row of source.intervalRevisions?.(readCut, new AbortController().signal) ?? [])
      rows.push(row);
  } catch (error) {
    failure = error;
  }
  return { rows, failure, unique: new Set(rows.map((row) => `${row.host} ${row.sessionId}`)) };
}

test("the classifier revisions of every member are read in key ranges", async () => {
  const count = 2 * revisionRangeSessions + 5;
  const { source, parts } = revisionStore(count);
  const { rows, failure, unique } = await readRevisions(source);
  expect(failure).toBeNull();
  expect(rows).toHaveLength(count);
  expect(unique.size).toBe(count);
  expect(parts).toEqual([
    { form: "range", start: 0, size: revisionRangeSessions },
    { form: "range", start: revisionRangeSessions, size: revisionRangeSessions },
    { form: "range", start: 2 * revisionRangeSessions, size: 5 },
  ]);
});

test("the range read filters the members and every table it scans by the range", () => {
  const sql = queries.memberRangeIntervalRevisions;
  const range = String.raw`\(host, session_id\) >= \(\{lowHost:String\}, \{lowSession:String\}\)\s+AND \(host, session_id\) <= \(\{highHost:String\}, \{highSession:String\}\)`;
  expect(sql).not.toContain("{sessions:");
  for (const table of [
    "events.session_batches",
    "events.session_invalidations",
    "events.session_state_sets FINAL",
  ])
    expect(sql).toMatch(
      new RegExp(
        String.raw`FROM ${table.replaceAll(".", "\\.")}\s+WHERE ${range} AND \(host, session_id\) IN \(SELECT host, session_id FROM events\.issue_sessions FINAL WHERE [^]*? AND host != '' AND ${range}\)`
      )
    );
  // Three scanned tables, and the members that each of them is joined to.
  expect(sql.split("{lowHost:String}")).toHaveLength(7);
  expect(sql.split("{highSession:String}")).toHaveLength(7);
});

test("a range the store stops at its time or memory limit is cut in half, down to 2,048", async () => {
  for (const code of [159, 241]) {
    const { source, parts } = revisionStore(revisionRangeSessions, (part) =>
      holds(part, 5_000) && part.size > 2 * revisionPartSessions ? code : null
    );
    const { rows, failure, unique } = await readRevisions(source);
    expect(failure).toBeNull();
    expect(rows).toHaveLength(revisionRangeSessions);
    expect(unique.size).toBe(revisionRangeSessions);
    expect(parts.map(({ form, start, size }) => [form, start, size])).toEqual([
      ["range", 0, 32_768],
      ["range", 0, 16_384],
      ["range", 0, 8_192],
      ["range", 0, 4_096],
      ["range", 4_096, 4_096],
      ["range", 8_192, 8_192],
      ["range", 16_384, 16_384],
    ]);
  }
});

test("a range of 2,048 the store stops is tried again after the others before it", async () => {
  const { source, parts } = revisionStore(revisionRangeSessions, (part, attempt) =>
    holds(part, 3_000) && (part.size > revisionPartSessions || attempt < 2) ? 159 : null
  );
  const { rows, failure } = await readRevisions(source);
  expect(failure).toBeNull();
  expect(rows).toHaveLength(revisionRangeSessions);
  expect(parts.filter((part) => part.start === 2_048).map(({ size }) => size)).toEqual([
    2_048, 2_048, 2_048,
  ]);
});

test("a range of 2,048 that still fails names its sessions after the other parts were read", async () => {
  const { source, parts, keys } = revisionStore(revisionRangeSessions, (part) =>
    holds(part, 3_000) ? 159 : null
  );
  const { rows, failure } = await readRevisions(source);
  expect(rows).toHaveLength(revisionRangeSessions - revisionPartSessions);
  expect(failure).toBeInstanceOf(UnreadSessionsError);
  const unread = failure as UnreadSessionsError;
  expect(unread.clickHouseCode).toBe(159);
  expect(unread.sessions).toEqual(keys.slice(2_048, 4_096));
  expect(parts.at(-1)).toEqual({ form: "range", start: 16_384, size: 16_384 });
});

test("another failure of a range still fails the read at once", async () => {
  const { source, parts } = revisionStore(revisionRangeSessions, () => 62);
  const { failure } = await readRevisions(source);
  expect(String(failure)).toContain("ClickHouse 62");
  expect(failure).not.toBeInstanceOf(UnreadSessionsError);
  expect(parts).toHaveLength(1);
});

/**
 * A store whose stage visits read answers a part with one mark for each issue in it, after
 * `fail(issueKeys, attempt)` refuses that part or not.
 */
function stageStore(
  count: number,
  fail: (issueKeys: readonly string[], attempt: number) => number | null
) {
  const parts: string[][] = [];
  const read: StoreReader = async function* (sql, params, decode) {
    if (sql !== queries.stageMarkers) throw new Error("Unexpected query.");
    const issueKeys = params.issueKeys as string[];
    const attempt = parts.filter((seen) => String(seen) === String(issueKeys)).length;
    parts.push([...issueKeys]);
    const code = fail(issueKeys, attempt);
    if (code !== null) throw new StoreResponseError(500, code);
    for (const issueKey of issueKeys)
      yield decode({
        issueKey,
        id: `stage-${issueKey}`,
        at: 10,
        kind: "stage.review",
        label: "done",
        href: null,
      });
  };
  const source = createSources({}, read, { revisionRetryDelays: [1, 1] });
  const issueKeys = Array.from(
    { length: count },
    (_, index) => `DEMO-${String(index).padStart(4, "0")}`
  );
  return { source, parts, issueKeys };
}
const allMarks = (source: Sources, issueKeys: readonly string[]) =>
  Array.fromAsync(
    source.stageMarkers?.({ ...cut, issueKeys }, "DEMO", new AbortController().signal) ?? []
  );

test("the reader reports an issue the store refused for memory as it refuses it, before the read ends", async () => {
  const refusals: [string, number][] = [];
  const { source, issueKeys } = stageStore(2, (keys) => (keys.includes("DEMO-0000") ? 241 : null));
  await expect(
    Array.fromAsync(
      source.stageMarkers?.(
        { ...cut, issueKeys },
        "DEMO",
        new AbortController().signal,
        (key, at) => refusals.push([key, at])
      ) ?? []
    )
  ).rejects.toThrow("did not answer the read of 1 issue");
  expect(refusals.map(([key]) => key)).toEqual(["DEMO-0000"]);
  expect(refusals[0]?.[1]).toBeGreaterThan(0);
});

test("a stage visits read of an empty issue list is refused, because the query would read the whole project", async () => {
  const { source, parts } = stageStore(1, () => null);
  await expect(allMarks(source, [])).rejects.toThrow(
    "A stage visits read needs at least one issue key."
  );
  expect(parts).toEqual([]);
});

test("the stage visits of a project are read in parts of its issue keys", async () => {
  const count = 2 * stagePartIssues + 5;
  const { source, parts, issueKeys } = stageStore(count, () => null);
  expect(await allMarks(source, issueKeys)).toHaveLength(count);
  expect(parts.map((part) => part.length)).toEqual([stagePartIssues, stagePartIssues, 5]);
  expect(parts.flat()).toEqual(issueKeys);
});

test("a part the store stops is halved down to one issue, and the other issues keep their marks", async () => {
  for (const code of [159, 241]) {
    const { source, parts, issueKeys } = stageStore(stagePartIssues, (keys) =>
      keys.includes("DEMO-0000") && keys.length > 1 ? code : null
    );
    const marks = await allMarks(source, issueKeys);
    expect(marks.map((row) => row.issueKey)).toEqual(issueKeys);
    // 32, then the halves 16, 8, 4, 2 that hold the issue, then its half and the issue.
    expect(parts.map((part) => part.length)).toEqual([32, 16, 8, 4, 2, 1, 1, 2, 4, 8, 16]);
  }
});

test("one issue the store stops at its time limit is tried twice more, and one it refuses for memory is not", async () => {
  const slow = stageStore(1, (_keys, attempt) => (attempt < 2 ? 159 : null));
  expect(await allMarks(slow.source, slow.issueKeys)).toHaveLength(1);
  expect(slow.parts).toHaveLength(3);
  const tooBig = stageStore(1, (_keys, attempt) => (attempt < 2 ? 241 : null));
  await expect(allMarks(tooBig.source, tooBig.issueKeys)).rejects.toThrow("ClickHouse 241");
  expect(tooBig.parts).toHaveLength(1);
});

test("the issues the store has no marks for are named after the other parts were read", async () => {
  const count = 3 * stagePartIssues;
  const key = (index: number) => `DEMO-${String(index).padStart(4, "0")}`;
  const { source, issueKeys } = stageStore(count, (keys) =>
    keys.every((k) => k >= key(stagePartIssues) && k < key(2 * stagePartIssues)) ? 241 : null
  );
  const marks: { issueKey: string }[] = [];
  let failure: unknown = null;
  try {
    for await (const row of source.stageMarkers?.(
      { ...cut, issueKeys },
      "DEMO",
      new AbortController().signal
    ) ?? [])
      marks.push(row);
  } catch (error) {
    failure = error;
  }
  expect(marks).toHaveLength(2 * stagePartIssues);
  expect(failure).toBeInstanceOf(UnreadIssuesError);
  const unread = failure as UnreadIssuesError;
  expect(unread.clickHouseCode).toBe(241);
  expect(unread.issueKeys).toEqual(issueKeys.slice(stagePartIssues, 2 * stagePartIssues));
  expect(unread.message).toContain(`${stagePartIssues} issues`);
});

test("another failure of a stage visits part fails the read at once", async () => {
  const { source, parts, issueKeys } = stageStore(2 * stagePartIssues, () => 62);
  await expect(allMarks(source, issueKeys)).rejects.toThrow("ClickHouse 62");
  expect(parts).toHaveLength(1);
});

test("given sessions are named in lists of 2,048, each tried again, then named", async () => {
  const count = 3 * revisionPartSessions + 5;
  const { source, parts, keys } = revisionStore(count, (part, attempt) =>
    part.start === revisionPartSessions && attempt < 2
      ? 241
      : part.start === 2 * revisionPartSessions
        ? 159
        : null
  );
  const { rows, failure } = await readRevisions(source, { ...cut, sessions: keys });
  expect(rows).toHaveLength(count - revisionPartSessions);
  expect(parts.map(({ form, start, size }) => [form, start, size])).toEqual([
    ["list", 0, 2_048],
    ["list", 2_048, 2_048],
    ["list", 2_048, 2_048],
    ["list", 2_048, 2_048],
    ["list", 4_096, 2_048],
    ["list", 4_096, 2_048],
    ["list", 4_096, 2_048],
    ["list", 6_144, 5],
  ]);
  expect((failure as UnreadSessionsError).sessions).toEqual(keys.slice(4_096, 6_144));
});

test("a failed read's operator line names each source and cut guard statement by its name", () => {
  for (const [name, sql] of Object.entries(queries)) expect(statementLabel(sql)).toBe(name);
  expect(statementLabel(cutHostsSql)).toBe("cutHosts");
  for (const toolCalls of [false, true])
    for (const sessionsLatest of [false, true])
      expect(statementLabel(cutSessionsSql({ toolCalls, sessionsLatest }))).toBe("cutSessions");
});
