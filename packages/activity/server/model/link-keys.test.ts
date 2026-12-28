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

// Each stored row of a link, of which the store answers the newest by `version` (the time the store
// wrote it), and the transcript rows of a session with the time each batch loaded.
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
  // In every window by its stored span, and never written again: kept, not read again.
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "kept",
    startedAt: 30,
    endedAt: 190,
    version: 10,
    claimPeriods: [{ from: 40, to: 60 }],
  },
  // Its stored span leaves the second window, and it has no transcript.
  { issueKey: "DEMO-1", host, sessionId: "leaves", startedAt: 5, endedAt: 15, version: 10 },
  // In the later windows by its transcript only.
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "transcript-only",
    startedAt: 0,
    endedAt: 10,
    version: 10,
  },
  // In the second window by its transcript only, which ends before the third starts.
  {
    issueKey: "DEMO-1",
    host,
    sessionId: "transcript-leaves",
    startedAt: 0,
    endedAt: 10,
    version: 10,
  },
  // Its stored span leaves the third window.
  { issueKey: "DEMO-1", host, sessionId: "span-leaves", startedAt: 25, endedAt: 35, version: 10 },
  // Written again after the first refresh: a longer span, and a deleted link.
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
  // First written after the first refresh.
  { issueKey: "DEMO-2", host, sessionId: "fresh", startedAt: 120, endedAt: 140, version: 140 },
  // Claimed after the first refresh: its evidence gains the word `claim`.
  { issueKey: "DEMO-3", host, sessionId: "claimed", startedAt: 30, endedAt: 190, version: 10 },
  // Rejected in every window: an invalid issue key, and no host.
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

/**
 * The store at the time `at` sets: the membership read gives each link's newest row when it is
 * live and in the window by its stored span or by a transcript row from a batch loaded before the
 * observation, for every link or for `cut.sessions` only, which also gives each session's
 * transcript end; the change read names the sessions with a link written or a batch loaded since
 * `cut.previous`; the claims read gives the claims written since `cut.previous`. `extra` more
 * sessions, linked to nothing, have a batch loaded at every refresh. Each session in `hidden` has
 * work through the windows and a batch that starts to load at 140, after which the store shows
 * no row for it and the membership read misses it, as it misses a session whose newest batch is
 * still loading.
 */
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

/**
 * Refreshes a writer that keys its link reads and one that reads every link at each cut; the
 * second reads every other source as the first does, so the two differ only in the link read.
 */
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

// A refresh after one that kept its links reads only the sessions whose links a write can have
// moved: those the change read names, those whose claims changed, and those it keeps whose stored
// span is out of the window and whose transcript end it does not know. Every other link it keeps,
// with its claim periods and its transcript end, while its stored span or its known transcript end
// is in the window, and drops when both are out, so its rows equal those of a writer that reads
// every link at the same cut. Fails if the writer reads every link again, reads a session it can
// keep, keeps a link that left the window, keeps a link whose claims or rows changed, or loses a
// kept link's claim periods or transcript end.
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
    // Written since, claimed since, and out of the window by span with no known transcript end.
    ["changed", "claimed", "deleted", "fresh", "leaves", "transcript-leaves", "transcript-only"],
    // Out by span with no known transcript end: `transcript-leaves` leaves and
    // `transcript-only` stays by the transcript end the last read gave.
    ["span-leaves"],
    // `transcript-only` stays by the transcript end the refresh before kept.
    [],
  ]);
});

// A session that waits to be added keeps the rows the refresh that found it read, as a member
// does. Fails if the writer drops a waiting session's links or claim periods, or reads it again.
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

// A held session keeps its last rows while the store shows no row for it, and leaves after three
// refreshes; each refresh reads it again to see whether the store shows it. Fails if a refresh
// keeps a held session's links as if the store gave them.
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

// The rejected links, transcript ends, waiting rows and claims are kept with the generation; a
// writer from before them publishes without them, so the next refresh reads every link. Fails if
// the writer keys its read on a generation whose writer kept one of them not.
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

// Each part of a read by name costs about the same whatever its size, so past
// `memberKeyedSessions` sessions a read of every link costs less. The fixture's second refresh
// names 7 sessions of its own (as the first test shows), and each extra changed session one more.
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

// The coverage read counts the window's rejected links and names every link's host. The writer
// gives both from the links it read and kept, also after a refresh that read only some sessions.
// Fails if the writer gives no account, or one of the sessions it read only.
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
