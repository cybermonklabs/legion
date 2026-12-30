import { expect, test } from "bun:test";
import { memberKeyedSessions } from "../sources/queries";
import type {
  ClaimRecord,
  LinkCoverage,
  MembershipRecord,
  ReadCut,
  RejectedLink,
  Sources,
} from "../sources/types";
import { type Model, openModel } from "./index";

const signal = () => new AbortController().signal;
const host = "fixture-host";
const c0 = { from: 0, to: 100, observedAt: 200 };
const c1 = { from: 20, to: 150, observedAt: 300 };
const c2 = { from: 40, to: 200, observedAt: 400 };
const c3 = { from: 60, to: 250, observedAt: 500 };

type Link = {
  issueKey: string;
  host: string;
  sessionId: string;
  startedAt: number;
  endedAt: number | null;
  version: number;
  deleted?: true;
  claimPeriods?: { from: number; to: number | null }[];
};
type Transcript = { sessionId: string; startedAt: number; endedAt: number; loadedAt: number };
const fixtureLinks: Link[] = [
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "kept",
    startedAt: 30,
    endedAt: 190,
    version: 10,
    claimPeriods: [{ from: 40, to: 60 }],
  },
  { issueKey: "DEMO-1", host, sessionId: "leaves", startedAt: 5, endedAt: 15, version: 10 },
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "transcript-only",
    startedAt: 0,
    endedAt: 10,
    version: 10,
  },
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "transcript-leaves",
    startedAt: 0,
    endedAt: 10,
    version: 10,
  },
  { issueKey: "DEMO-1", host, sessionId: "span-leaves", startedAt: 25, endedAt: 35, version: 10 },
  { issueKey: "DEMO-1", host, sessionId: "changed", startedAt: 30, endedAt: 90, version: 10 },
  { issueKey: "DEMO-1", host, sessionId: "changed", startedAt: 30, endedAt: 140, version: 120 },
  { issueKey: "DEMO-1", host, sessionId: "deleted", startedAt: 30, endedAt: 90, version: 10 },
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "deleted",
    startedAt: 30,
    endedAt: 90,
    version: 130,
    deleted: true,
  },
  { issueKey: "DEMO-2", host, sessionId: "fresh", startedAt: 120, endedAt: 140, version: 140 },
  { issueKey: "DEMO-3", host, sessionId: "claimed", startedAt: 30, endedAt: 190, version: 10 },
  {
    issueKey: "DEMO-007",
    host: "rejected-host",
    sessionId: "bad-key",
    startedAt: 30,
    endedAt: 190,
    version: 10,
  },
  { issueKey: "DEMO-1", host: "", sessionId: "hostless", startedAt: 30, endedAt: 190, version: 10 },
];
const transcripts: Transcript[] = [
  { sessionId: "transcript-only", startedAt: 5, endedAt: 60, loadedAt: 50 },
  { sessionId: "transcript-only", startedAt: 5, endedAt: 180, loadedAt: 80 },
  { sessionId: "transcript-leaves", startedAt: 5, endedAt: 30, loadedAt: 50 },
];
const claims: (ClaimRecord & { writtenAt: number })[] = [
  { issueKey: "DEMO-3", sessionId: "claimed", at: 50, writtenAt: 210 },
];

function store(links: readonly Link[] = fixtureLinks, extra = 0, hidden: readonly string[] = []) {
  const loading = (sessionId: string) => hidden.includes(sessionId) && now >= 140;
  const asked: (string[] | "every link")[] = [];
  const coverage: (LinkCoverage | undefined)[] = [];
  let now = 0;
  const visible = <T extends { version?: number; writtenAt?: number }>(rows: readonly T[]) =>
    rows.filter((row) => (row.version ?? row.writtenAt ?? 0) <= now);
  const transcriptTo = (sessionId: string, cut: ReadCut) => {
    const ends = transcripts
      .filter(
        (row) =>
          row.sessionId === sessionId &&
          row.loadedAt < (cut.observedAt ?? cut.to) &&
          row.loadedAt <= now &&
          row.startedAt < cut.to
      )
      .map((row) => row.endedAt);
    return ends.length > 0 ? Math.max(...ends) : null;
  };
  async function* memberships(
    cut: ReadCut,
    onRejected?: (link: RejectedLink) => void
  ): AsyncGenerator<MembershipRecord> {
    const keys = [
      ...new Set(
        visible(links).map((row) => `${row.issueKey}\u0000${row.host}\u0000${row.sessionId}`)
      ),
    ].sort();
    for (const key of keys) {
      const [issueKey = "", linkHost = "", sessionId = ""] = key.split("\u0000");
      if (
        cut.sessions &&
        !cut.sessions.some((s) => s.host === linkHost && s.sessionId === sessionId)
      )
        continue;
      const newest = visible(links)
        .filter(
          (row) => row.issueKey === issueKey && row.host === linkHost && row.sessionId === sessionId
        )
        .sort((a, b) => a.version - b.version)
        .at(-1);
      if (!newest || newest.deleted || loading(sessionId)) continue;
      const ended = transcriptTo(sessionId, cut);
      const inWindow =
        (newest.startedAt < cut.to && (newest.endedAt === null || newest.endedAt > cut.from)) ||
        (ended !== null && ended > cut.from);
      if (!inWindow) continue;
      const end = cut.sessions ? { transcriptTo: ended } : {};
      const invalidKey = !/^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(issueKey);
      const noHost = linkHost === "";
      const span = { startedAt: newest.startedAt, endedAt: newest.endedAt };
      if (invalidKey || noHost) {
        onRejected?.({
          issueKey,
          host: linkHost,
          sessionId,
          invalidKey,
          noHost,
          unreadable: false,
          ...span,
          ...end,
        });
        continue;
      }
      const claimPeriods = newest.claimPeriods ?? [];
      const evidence: MembershipRecord["evidence"] =
        claimPeriods.length > 0 ? ["claim"] : ["title"];
      yield {
        issueKey,
        host: linkHost,
        sessionId,
        title: null,
        role: null,
        ...span,
        evidence,
        claimPeriods,
        ...end,
      };
    }
  }
  const sources: Sources = {
    async *issues() {},
    async *claims(cut) {
      for (const { writtenAt, ...claim } of visible(claims))
        if (cut.previous === null || writtenAt >= cut.previous) yield claim;
    },
    async *memberships(cut, _signal, onRejected) {
      asked.push(cut.sessions?.map(({ sessionId }) => sessionId).sort() ?? "every link");
      yield* memberships(cut, onRejected);
    },
    async *changedSessions(cut) {
      const since = cut.previous ?? 0;
      const named = new Set<string>();
      for (const row of visible(links))
        if (row.version >= since) named.add(`${row.host}\u0000${row.sessionId}`);
      for (const row of transcripts)
        if (row.loadedAt >= since && row.loadedAt <= now)
          named.add(`${host}\u0000${row.sessionId}`);
      for (let index = 0; index < extra; index++) named.add(`${host}\u0000extra-${index}`);
      for (const sessionId of hidden)
        if (since <= 140 && now >= 140) named.add(`${host}\u0000${sessionId}`);
      for (const key of [...named].sort()) {
        const [keyHost = "", sessionId = ""] = key.split("\u0000");
        yield { host: keyHost, sessionId };
      }
    },
    async *activity(cut) {
      for (const sessionId of hidden)
        if (!cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId))
          for (const at of [90, 130, 170, 210])
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
    },
    async *visibleSessions(cut) {
      for (const key of cut.sessions ?? []) if (!loading(key.sessionId)) yield key;
    },
    async *intervals() {},
    async *markers() {},
    async coverage(_cut, _signal, given) {
      coverage.push(given);
      return [];
    },
    async transcript() {
      return [];
    },
  };
  const at = (time: number) => {
    now = time;
  };
  return { sources, asked, coverage, at };
}

type Row = { session_id: string } & Record<string, unknown>;
type Published = Record<
  "memberships" | "claims" | "rejected" | "waiting" | "waitingClaims" | "held",
  Row[]
>;
const published = (model: Model): Published => {
  const all = (table: string, order: string) =>
    model.db.query<Row, []>(`SELECT * FROM ${table} ORDER BY ${order}`).all();
  return {
    memberships: all("memberships", "issue_key, host, session_id"),
    claims: all("membership_claims", "issue_key, host, session_id, from_at"),
    rejected: all("rejected_links", "issue_key, host, session_id"),
    waiting: all("waiting_memberships", "issue_key, host, session_id"),
    waitingClaims: all("waiting_membership_claims", "issue_key, host, session_id, from_at"),
    held: all("held_sessions", "host, session_id"),
  };
};
const sessions = (rows: readonly Row[] = []) => rows.map((row) => row.session_id);

async function compare(
  options: { newMemberLimit?: number } = {},
  links: readonly Link[] = fixtureLinks,
  hidden: readonly string[] = []
) {
  const keyed = openModel(":memory:");
  const reference = openModel(":memory:");
  const keyedStore = store(links, 0, hidden);
  const referenceStore = store(links, 0, hidden);
  const states: Published[] = [];
  try {
    for (const [cut, time] of [
      [c0, 100],
      [c1, 300],
      [c2, 400],
      [c3, 500],
    ] as const) {
      keyedStore.at(time);
      referenceStore.at(time);
      await keyed.refresh(keyedStore.sources, cut, signal(), [], options);
      reference.db.run("UPDATE generation SET link_rows_generation_id = NULL");
      await reference.refresh(referenceStore.sources, cut, signal(), [], options);
      expect(published(keyed)).toEqual(published(reference));
      states.push(published(keyed));
    }
    expect(referenceStore.asked).toEqual(Array(4).fill("every link"));
    return { asked: keyedStore.asked, states };
  } finally {
    keyed.close();
    reference.close();
  }
}

test("a refresh after one that kept its links reads only the sessions a write moved", async () => {
  const { asked, states } = await compare();
  expect(sessions(states.at(-1)?.memberships ?? [])).toEqual([
    "changed",
    "kept",
    "transcript-only",
    "fresh",
    "claimed",
  ]);
  expect(sessions(states.at(-1)?.claims ?? [])).toEqual(["kept"]);
  expect(sessions(states.at(-1)?.rejected ?? [])).toEqual(["bad-key", "hostless"]);
  expect(asked).toEqual([
    "every link",
    ["changed", "claimed", "deleted", "fresh", "leaves", "transcript-leaves", "transcript-only"],
    ["span-leaves"],
    [],
  ]);
});

test("a session that waits to be added keeps its links until a write moves it", async () => {
  const { asked, states } = await compare({ newMemberLimit: 0 });
  expect(states.map((state) => sessions(state.waiting))).toEqual([
    [],
    ["fresh"],
    ["fresh"],
    ["fresh"],
  ]);
  expect(asked.slice(2)).toEqual([["span-leaves"], []]);
});

test("a held session is read again at each refresh until it leaves", async () => {
  const hidden: Link = {
    issueKey: "DEMO-4",
    host,
    sessionId: "held",
    startedAt: 30,
    endedAt: 240,
    version: 10,
  };
  const { asked, states } = await compare({}, [...fixtureLinks, hidden], ["held"]);
  expect(states.map((state) => sessions(state.held))).toEqual([[], ["held"], ["held"], []]);
  expect(asked.slice(1).map((names) => names.includes("held"))).toEqual([true, true, true]);
});

test.each(["link_rows_generation_id", "waiting_rows_generation_id", "issue_claims_generation_id"])(
  "a generation without %s makes the next refresh read every link",
  async (stamp) => {
    const model = openModel(":memory:");
    const { sources, asked, at } = store();
    try {
      at(100);
      await model.refresh(sources, c0, signal());
      model.db.run(`UPDATE generation SET ${stamp} = NULL`);
      at(300);
      await model.refresh(sources, c1, signal());
      expect(asked).toEqual(["every link", "every link"]);
    } finally {
      model.close();
    }
  }
);

test.each([
  [memberKeyedSessions - 7, "by name"],
  [memberKeyedSessions - 6, "every link"],
])("a refresh that would name %i more sessions reads %s", async (extra, expected) => {
  const model = openModel(":memory:");
  const { sources, asked, at } = store(fixtureLinks, extra);
  try {
    at(100);
    await model.refresh(sources, c0, signal());
    at(300);
    await model.refresh(sources, c1, signal());
    expect(asked[1] === "every link" ? "every link" : "by name").toBe(expected);
  } finally {
    model.close();
  }
});

test("the coverage read gets the window's rejected links and hosts from the links the writer keeps", async () => {
  const model = openModel(":memory:");
  const { sources, asked, coverage, at } = store();
  try {
    at(100);
    await model.refresh(sources, c0, signal());
    at(300);
    await model.refresh(sources, c1, signal());
    expect(asked[1]).not.toContain("bad-key");
    const account = { invalidKey: 1, noHost: 1, unreadable: 0, hosts: [host, "rejected-host"] };
    expect(coverage).toEqual([account, account]);
  } finally {
    model.close();
  }
});
