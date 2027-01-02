import { expect, test } from "bun:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import {
  namedSessionsSchema,
  rolesSchema,
  sessionMembershipProofSource,
  timelineSchema,
  workTimeClassification,
} from "../../../shared/timeline";
import { CoverageNotice } from "../../../web/src/receipt";
import { timelineCoverage } from "../../../web/src/surfaces/timeline/present";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { githubCommitSessions, type NamedCommit } from "../../sources/named-sessions";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { migrations, refresh, routes } from "./index";
import { namedHostHolds, namedSessionRefresh } from "./named-sessions";

const day = 86_400_000;
const from = Date.UTC(2026, 2, 15);
const to = from + day;
const hour = day / 24;
const workerId = "00000000-0000-4000-8000-000000000001";
const absentId = "00000000-0000-4000-8000-000000000002";
const rowlessId = "00000000-0000-4000-8000-000000000003";
const outsideId = "00000000-0000-4000-8000-000000000004";
const hiddenId = "00000000-0000-4000-8000-000000000005";
const selection = { issueKey: "DEMO-1", project: "DEMO" };
const member = { host: "worker-box", sessionId: workerId };
const actor = (id: string, machine: string) => ({ kind: "session", id, origin: { machine } });
const claim = (holder: ReturnType<typeof actor>, at: number) => ({
  at: new Date(at).toISOString(),
  actor: holder,
});

const fixture: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: "Selected", status: "doing", ancestors: [] };
    yield { key: "DEMO-2", project: "DEMO", title: "Other", status: "doing", ancestors: [] };
  },
  async visibleProjects() {
    return [{ project: "DEMO", issueKey: "DEMO-1" }];
  },
  async *memberships() {
    yield {
      ...member,
      issueKey: "DEMO-1",
      title: null,
      role: "worker",
      startedAt: from,
      endedAt: to,
      evidence: ["title"],
    };
  },
  async *activity() {
    yield { ...member, at: from + hour, count: 1 };
  },
  async *transcriptSpans() {
    yield { ...member, from, to: to - 1 };
  },
  async *intervalRevisions() {
    yield { ...member, revision: "1", certified: true };
  },
  async *intervals() {
    yield {
      ...member,
      classified: { from, to },
      intervals: [
        {
          from,
          to: from + 3 * hour,
          state: "model",
          classifier: workTimeClassification.classifierVersion,
          revision: "1",
        },
      ],
    };
  },
  async *markers() {},
  async coverage() {
    return [
      {
        source: "memberships",
        host: null,
        through: to,
        state: "unknown",
        detail: "The source has no completeness watermark.",
      },
      {
        source: "transcripts",
        host: member.host,
        through: to,
        completeThrough: to,
        state: "complete",
        detail: null,
      },
    ];
  },
  async transcript() {
    return [];
  },
};

const primary = actor(workerId, member.host);
const absent = actor(absentId, "held-box");
const rowless = actor(rowlessId, "held-box");

function event(
  eventId: string,
  kind: string,
  at: number,
  payload: object,
  options: { issueKey?: string; writtenAt?: number; withheld?: string[]; actorId?: string } = {}
) {
  const { writtenAt = at, withheld = [], actorId = workerId, ...scope } = options;
  return {
    ...selection,
    ...scope,
    eventId,
    kind,
    at,
    writtenAt,
    actorId,
    actorKind: "session",
    payload: JSON.stringify(payload),
    withheld,
  };
}

const evidenceStore: StoreReader = async function* (sql, _params, decode) {
  const firstClaim = claim(primary, from - hour);
  const nextClaim = claim(absent, from + 2 * hour);
  const rows = sql.includes("/* named session Dispatch events */")
    ? [
        event("1", "issue.claimed", from - hour, { reason: "claimed", claim: firstClaim }),
        event("2", "comment.created", from + hour, { author: primary, id: "worker-comment" }),
        event(
          "3",
          "issue.claimed",
          from + 2 * hour,
          {
            reason: "takeover",
            claim: nextClaim,
            previous_claim: { ...firstClaim, actor: { kind: "system", id: "dispatch" } },
          },
          { actorId: absentId, withheld: ["payload.previous_claim"] }
        ),
        event(
          "4",
          "issue.released",
          from + 4 * hour,
          { reason: "released", previous_claim: nextClaim },
          { actorId: absentId }
        ),
        event(
          "5",
          "comment.created",
          from + 5 * hour,
          { author: absent, id: "second-author" },
          { actorId: absentId }
        ),
        event(
          "6",
          "comment.created",
          from + 5 * hour,
          { author: rowless, id: "rowless" },
          { actorId: rowlessId }
        ),
        event(
          "7",
          "comment.created",
          from + hour,
          { author: actor(outsideId, "outside-box"), id: "outside" },
          { actorId: outsideId, issueKey: "DEMO-2" }
        ),
        event(
          "8",
          "comment.created",
          from + hour,
          { author: actor(hiddenId, "hidden-box"), id: "withheld" },
          { actorId: hiddenId, withheld: ["payload.author"] }
        ),
        event(
          "9",
          "comment.created",
          from + hour,
          { author: actor(hiddenId, "hidden-box"), id: "late" },
          { actorId: hiddenId, writtenAt: to }
        ),
      ]
    : sql.includes("/* named session transcript rows */")
      ? [
          { ...member, state: "exact", from, to },
          {
            host: "held-box",
            sessionId: absentId,
            state: "exact",
            from: from + hour,
            to: from + 6 * hour,
          },
          { host: "held-box", sessionId: rowlessId, state: "rowless", from: null, to: null },
        ]
      : sql.includes("/* named session host loads */")
        ? [
            { host: member.host, loadedAt: to - 1, heldSince: null },
            { host: "held-box", loadedAt: from + 7 * hour, heldSince: from + 8 * hour },
          ]
        : [];
  for (const row of rows) yield decode(row);
};

test("Timeline exposes named sessions separately from existing membership and holds issue attribution with incomplete ties", async () => {
  // The store publishes no cut for the issue ties, so each figure they decide stays unknown.
  const heldReason =
    "The store cannot verify that every session was linked to its issue through the selected time.";
  const model = openModel(":memory:", migrations);
  try {
    const steps = refresh(evidenceStore);
    await model.refresh(
      fixture,
      { from: from - day, to, observedAt: to },
      AbortSignal.timeout(4_000),
      steps
    );
    const handle = createHandler(routes({ model, sources: fixture }));
    const response = await handle(
      new Request("http://localhost/api/timeline?root=DEMO-1&hours=24", {
        headers: { "Tailscale-User-Login": "test@example.com" },
      })
    );
    expect(response.status).toBe(200);
    const result = await response.json();
    expect(result.totals.sessions).toBeNull();
    expect(result.namedSessions).toBeDefined();
    expect(
      result.namedSessions.rows.map(({ sessionId }: { sessionId: string }) => sessionId)
    ).toEqual([workerId, absentId, rowlessId]);
    const [worker, outside, unverified] = result.namedSessions.rows;
    expect(worker).toMatchObject({ inActivity: true, transcript: "committed" });
    expect(worker.evidence).toContainEqual(
      expect.objectContaining({
        kind: "claim",
        from: new Date(from).toISOString(),
        to: new Date(from + 2 * hour).toISOString(),
        verified: true,
      })
    );
    expect(worker.ownWork[0].timeByPart.work).toBe(3 * hour);
    expect(worker.issueAttribution[0]).toMatchObject({ issueKey: "DEMO-1", activeMs: null });
    expect(worker.issueAttribution[0].reason).toBe(heldReason);
    expect(outside).toMatchObject({ inActivity: false, transcript: "committed" });
    expect(outside.evidence.filter(({ kind }: { kind: string }) => kind === "claim")).toEqual([
      expect.objectContaining({
        from: new Date(from + 2 * hour).toISOString(),
        to: new Date(from + 4 * hour).toISOString(),
        verified: true,
      }),
    ]);
    expect(unverified).toMatchObject({ inActivity: false, transcript: "unverified" });
    expect(result.namedSessions.hosts).toContainEqual(
      expect.objectContaining({
        host: "held-box",
        state: "held",
        since: new Date(from + 8 * hour).toISOString(),
        through: new Date(from + 7 * hour).toISOString(),
      })
    );
    expect(result.namedSessions.absentFromActivity).toBeNull();
    expect(result.namedSessions.withoutCommittedTranscript).toBeNull();
    expect(result.namedSessions.sources.mergedCommits.reason).toContain("commit");
    const roles = await handle(
      new Request(
        `http://localhost/api/timeline/roles?root=DEMO-1&hours=24&issue=DEMO-1&generation=${result.receipt.generation}`,
        { headers: { "Tailscale-User-Login": "test@example.com" } }
      )
    );
    expect(roles.status).toBe(200);
    const grouped = rolesSchema.parse(await roles.json());
    expect(grouped.total).toBeNull();
    expect(grouped.roles.rows).toMatchObject([
      { role: "worker", sessions: null, timeByPart: null },
    ]);
    const held =
      grouped.receipt.coverage.find(({ source }) => source === sessionMembershipProofSource)
        ?.detail ?? expect.unreachable("The roles receipt names no membership proof.");
    expect(held).toBe(heldReason);
    expect(grouped.issueHours).toEqual({
      own: null,
      ownReason: held,
      subagents: null,
      subagentsReason: held,
      sharedSessionMs: 0,
    });
  } finally {
    model.close();
  }
});

test.each([
  { publicMask: true, completeTies: true },
  { publicMask: true, completeTies: false },
  { publicMask: false, completeTies: true },
])(
  "Timeline counts observed differences and isolates claim work (public mask: $publicMask, proved ties: $completeTies)",
  async ({ publicMask, completeTies }) => {
    const revision = "a".repeat(40);
    const merge = {
      ...selection,
      repo: "example/fixture",
      number: 42,
      nativeAt: from + hour,
      observedAt: from + hour + 1,
      revision,
      issueKeys: ["DEMO-1"],
      mentions: [],
    };
    const keyedReads: string[][] = [];
    let commitsRead = 0;
    const store: StoreReader = async function* (sql, params, decode, signal) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: Number(publicMask) });
      } else if (sql.includes("/* named session merge receipts */")) {
        yield decode(merge);
      } else if (sql.includes("/* named session Dispatch events */")) {
        if (params.since === undefined) {
          yield decode(event("1", "comment.created", from + hour, { author: primary, id: "one" }));
          yield decode(
            event(
              "2",
              "comment.created",
              from + hour,
              { author: rowless, id: "two" },
              { actorId: rowlessId }
            )
          );
          const overlappingClaim = claim(primary, from - hour);
          yield decode(
            event("3", "issue.claimed", from - hour, { reason: "claimed", claim: overlappingClaim })
          );
          yield decode(
            event("4", "issue.released", from + 2 * hour, { previous_claim: overlappingClaim })
          );
        }
      } else if (sql.includes("/* named session transcript rows */")) {
        const ids = params.sessions as string[];
        keyedReads.push([...ids].sort());
        for (const row of [
          { ...member, state: "exact", from, to },
          { host: "held-box", sessionId: absentId, state: "exact", from, to },
        ]) {
          if (ids.includes(row.sessionId)) yield decode(row);
        }
      } else if (sql.includes("/* named session transcript changes */")) {
        yield decode({ sessionId: rowlessId });
      } else {
        yield* evidenceStore(sql, params, decode, signal);
      }
    };
    const fn = async () => {
      commitsRead++;
      return [
        { sessionId: absentId, revision },
        { sessionId: workerId, revision },
      ];
    };
    const hold = {
      host: "held-box",
      since: new Date(from).toISOString(),
      reason: "Imports are held to preserve data.",
    };
    const withCompleteTies: Sources = {
      ...fixture,
      async coverage(cut, signal, links) {
        const records = await fixture.coverage(cut, signal, links);
        return records.map((row) =>
          row.source === "memberships"
            ? { ...row, through: cut.to, completeThrough: cut.to, detail: null, state: "complete" }
            : row
        );
      },
    };
    const model = openModel(":memory:", migrations);
    try {
      const handle = createHandler(routes({ model, sources: fixture }));
      const steps = [...refresh(), namedSessionRefresh(store, fn, [hold])];
      for (const end of [to, to + 1]) {
        await model.refresh(
          completeTies ? withCompleteTies : fixture,
          { from: from - day, to: end, observedAt: end },
          AbortSignal.timeout(4_000),
          steps
        );
        const response = await handle(
          new Request("http://localhost/api/timeline?project=DEMO&hours=24", {
            headers: { "Tailscale-User-Login": "test@example.com" },
          })
        );
        expect(response.status).toBe(200);
        const result = await response.json();
        expect(result.totals.sessions).toBe(completeTies ? 1 : null);
        expect(result.namedSessions).toMatchObject({
          named: 3,
          absentFromActivity: 2,
          withoutCommittedTranscript: 1,
        });
        expect(result.namedSessions.sources.dispatchComments.readable).toBe(true);
        expect(result.namedSessions.sources.dispatchComments.reason === null).toBe(publicMask);
        expect(result.namedSessions.sources.dispatchClaims.reason === null).toBe(publicMask);
        const [worker] = result.namedSessions.rows;
        expect(worker.ownWork[0].timeByPart.work).toBe(3 * hour - (end - to));
        const [issue] = worker.issueAttribution;
        if (publicMask && completeTies) {
          expect(issue).toMatchObject({
            issueKey: "DEMO-1",
            activeMs: 2 * hour - (end - to),
            role: "worker",
            usd: null,
          });
        } else {
          expect(issue).toMatchObject({
            issueKey: "DEMO-1",
            activeMs: null,
            role: null,
            usd: null,
          });
        }
        expect(result.namedSessions.hosts).toContainEqual(
          expect.objectContaining({
            ...hold,
            state: "held",
            through: new Date(from + 7 * hour).toISOString(),
          })
        );
      }
      expect(keyedReads).toEqual([[workerId, absentId, rowlessId], [rowlessId]]);
      expect(commitsRead).toBe(1);
    } finally {
      model.close();
    }
  }
);

test.each([false, true])(
  "Timeline keeps an empty observed total unknown with unproved disclosure (withheld claim: %s)",
  async (withheldClaim) => {
    const store: StoreReader = async function* (sql, _params, decode) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: Number(withheldClaim) });
      } else if (withheldClaim && sql.includes("/* named session Dispatch events */")) {
        yield decode(
          event(
            "1",
            "issue.claimed",
            from - hour,
            {
              reason: "claimed",
              claim: { ...claim(primary, from - hour), actor: { kind: "system", id: "dispatch" } },
            },
            { withheld: ["payload.claim"] }
          )
        );
      }
    };
    const model = openModel(":memory:", migrations);
    try {
      const steps = [...refresh(), namedSessionRefresh(store, async () => [], [])];
      await model.refresh(
        fixture,
        { from: from - day, to, observedAt: to },
        AbortSignal.timeout(4_000),
        steps
      );
      const handle = createHandler(routes({ model, sources: fixture }));
      const response = await handle(
        new Request("http://localhost/api/timeline?project=DEMO&hours=24", {
          headers: { "Tailscale-User-Login": "test@example.com" },
        })
      );
      expect(response.status).toBe(200);
      const result = await response.json();
      expect(result.namedSessions).toMatchObject({
        named: null,
        absentFromActivity: null,
        withoutCommittedTranscript: null,
        rows: [],
        sources: {
          [withheldClaim ? "dispatchClaims" : "dispatchComments"]: {
            readable: true,
            reason: expect.stringMatching(/omit/),
          },
        },
      });
    } finally {
      model.close();
    }
  }
);

test.each([true, false])(
  "a release before the window proves an empty claim scope only with the prior claim (present: %s)",
  async (hasPrior) => {
    const store: StoreReader = async function* (sql, _params, decode) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: 1 });
      } else if (sql.includes("/* named session Dispatch events */")) {
        yield decode(
          event("1", "issue.released", from - hour, {
            claim: null,
            ...(hasPrior && { previous_claim: claim(primary, from - 2 * hour) }),
          })
        );
      }
    };
    const model = openModel(":memory:", migrations);
    try {
      await model.refresh(fixture, { from, to, observedAt: to }, AbortSignal.timeout(4_000), [
        ...refresh(),
        namedSessionRefresh(store, async () => [], []),
      ]);
      const handle = createHandler(routes({ model, sources: fixture }));
      const response = await handle(
        new Request("http://localhost/api/timeline?project=DEMO&hours=24", {
          headers: { "Tailscale-User-Login": "test@example.com" },
        })
      );
      expect(response.status).toBe(200);
      const { namedSessions } = await response.json();
      const count = hasPrior ? 0 : null;
      expect(namedSessions).toMatchObject({
        named: count,
        absentFromActivity: count,
        withoutCommittedTranscript: count,
        rows: [],
        sources: {
          dispatchClaims: { readable: true, reason: hasPrior ? null : expect.any(String) },
        },
      });
    } finally {
      model.close();
    }
  }
);

test.each([
  [member.host, false, true, "committed", 0, 0, null],
  ["dispatch-machine", false, true, "committed", 0, 0, null],
  ["another-box", true, false, "committed", 1, 0, null],
  [null, true, null, "unverified", null, null, null],
  ["another-box", true, false, "committed", 1, 0, "dispatch-machine"],
  ["another-box", true, null, "unverified", null, null, member.host],
] as const)(
  "named sessions resolve the recorded ID across source machines (%s, multiple hosts: %s)",
  async (host, multipleHosts, inActivity, transcript, absent, missing, commentMachine) => {
    const holder = host === null ? { kind: "session", id: workerId } : actor(workerId, host);
    const store: StoreReader = async function* (sql, _params, decode) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: 1 });
      } else if (sql.includes("/* named session Dispatch events */")) {
        yield decode(
          event("1", "issue.claimed", from, {
            reason: "claimed",
            claim: { at: new Date(from).toISOString(), actor: holder },
          })
        );
        if (commentMachine !== null) {
          yield decode(
            event("2", "comment.created", from + hour, {
              author: actor(workerId, commentMachine),
              id: "worker-comment",
            })
          );
        }
      } else if (sql.includes("/* named session transcript rows */")) {
        yield decode({ ...member, state: "exact", from, to });
        if (multipleHosts)
          yield decode({ ...member, host: "another-box", state: "exact", from, to });
      }
    };
    const model = openModel(":memory:", migrations);
    try {
      await model.refresh(fixture, { from, to, observedAt: to }, AbortSignal.timeout(4_000), [
        ...refresh(),
        namedSessionRefresh(store, async () => [], []),
      ]);
      const handle = createHandler(routes({ model, sources: fixture }));
      const response = await handle(
        new Request("http://localhost/api/timeline?project=DEMO&hours=24", {
          headers: { "Tailscale-User-Login": "test@example.com" },
        })
      );
      expect(response.status).toBe(200);
      const { namedSessions } = await response.json();
      expect(namedSessions).toMatchObject({
        named: 1,
        absentFromActivity: absent,
        withoutCommittedTranscript: missing,
        rows: [{ sessionId: workerId, inActivity, transcript }],
      });
      if (inActivity === false)
        expect(namedSessions.rows[0].ownWork.map(({ host }: { host: string }) => host)).toEqual([
          "another-box",
        ]);
    } finally {
      model.close();
    }
  }
);

test("a moved public credit and a fresh merge receipt refresh only their pull keys", async () => {
  const repo = "example/fixture";
  const original = "a".repeat(40);
  const replacement = "b".repeat(40);
  const numbers = [41, 42, 43];
  const names = new Map([
    [41, workerId],
    [42, outsideId],
    [43, absentId],
  ]);
  const receiptReads: (number[] | null)[] = [];
  const commitReads: number[] = [];
  let step = 0;
  const store: StoreReader = async function* (sql, params, decode, signal) {
    if (sql.includes("/* named session author mask */")) {
      yield decode({ masks: 1 });
    } else if (sql.includes("/* named session merge authority */")) {
      if (step < 2) yield decode({ kind: "repo", repo });
      for (const number of step === 0 ? [42, 43] : step === 1 ? [42] : []) {
        yield decode({ kind: "credit", repo, number, issueKey: "DEMO-1", nativeAt: from + hour });
      }
    } else if (sql.includes("/* named session merge changes */")) {
      expect(typeof params.since).toBe("number");
      expect(params.previousTo).toBe(to);
      yield decode({ repo, number: 42 });
    } else if (sql.includes("/* named session merge receipt bounds */")) {
      expect([...(params.numbers as number[])].sort()).toEqual([42, 43]);
      yield decode({ firstReceipt: from + hour + 1 });
    } else if (sql.includes("/* named session merge receipts */")) {
      const requested = params.numbers === undefined ? null : (params.numbers as number[]);
      if (requested !== null) expect(params.firstReceipt).toBe(from + hour + 1);
      receiptReads.push(requested === null ? null : [...requested].sort());
      for (const number of requested ?? numbers) {
        if (step === 2 || (step === 1 && number === 43)) continue;
        yield decode({
          repo,
          number,
          nativeAt: from + hour,
          observedAt: from + hour + 1,
          revision: step === 1 && number === 42 ? replacement : original,
          issueKeys: number === 41 ? [] : ["DEMO-1"],
          mentions: number === 41 ? ["DEMO-1"] : [],
        });
      }
    } else if (sql.includes("/* named session merge title issues */")) {
      expect(params.issueKeys).toEqual(["DEMO-1"]);
      yield decode({ issueKey: "DEMO-1" });
    } else if (!sql.includes("/* named session Dispatch events */")) {
      yield* evidenceStore(sql, params, decode, signal);
    }
  };
  const loadCommits = async ({ number, revision }: NamedCommit) => {
    commitReads.push(number);
    const sessionId = revision === replacement ? rowlessId : names.get(number);
    if (!sessionId) throw new Error("Unknown fixture commit");
    return [{ sessionId, revision }];
  };
  const model = openModel(":memory:", migrations);
  try {
    const steps = [...refresh(), namedSessionRefresh(store, loadCommits, [])];
    const handle = createHandler(routes({ model, sources: fixture }));
    const wanted = [[workerId, absentId, outsideId], [workerId, rowlessId], []];
    for (step = 0; step < wanted.length; step++) {
      const end = to + step;
      await model.refresh(
        fixture,
        { from: from - day, to: end, observedAt: end },
        AbortSignal.timeout(4_000),
        steps
      );
      const response = await handle(
        new Request("http://localhost/api/timeline?project=DEMO&hours=24", {
          headers: { "Tailscale-User-Login": "test@example.com" },
        })
      );
      expect(response.status).toBe(200);
      const result = await response.json();
      expect(
        result.namedSessions.rows.map(({ sessionId }: { sessionId: string }) => sessionId)
      ).toEqual(wanted[step]);
      expect(result.namedSessions.named).toBe(wanted[step]?.length);
    }
    expect(receiptReads).toEqual([null, [42, 43], null]);
    expect(commitReads).toEqual([41, 42, 43, 42]);
  } finally {
    model.close();
  }
});

const creditedMerge = {
  repo: "example/fixture",
  number: 42,
  nativeAt: from + hour,
  observedAt: from + hour + 1,
  revision: "a".repeat(40),
  issueKeys: ["DEMO-1"],
};

const creditedMergeStore: StoreReader = async function* (sql, params, decode, signal) {
  if (sql.includes("/* named session author mask */")) {
    yield decode({ masks: 1 });
  } else if (sql.includes("/* named session merge authority */")) {
    const { repo, number, nativeAt } = creditedMerge;
    yield decode({ kind: "repo", repo });
    yield decode({ kind: "credit", repo, number, nativeAt, issueKey: "DEMO-1" });
  } else if (sql.includes("/* named session merge receipts */")) {
    yield decode({ ...creditedMerge, mentions: ["DEMO-1", "DEMO-2"] });
  } else if (sql.includes("/* named session merge title issues */")) {
    for (const issueKey of params.issueKeys as string[]) {
      if (issueKey === "DEMO-1" || issueKey === "DEMO-2") yield decode({ issueKey });
    }
  } else if (!sql.includes("/* named session Dispatch events */")) {
    yield* evidenceStore(sql, params, decode, signal);
  }
};

const workerLoadAt = from + 3 * hour;
const verifiedNamedStore: StoreReader = async function* (sql, _params, decode) {
  if (sql.includes("/* named session author mask */")) {
    yield decode({ masks: 1 });
  } else if (sql.includes("/* named session Dispatch events */")) {
    yield decode(event("1", "comment.created", from + hour, { author: primary, id: "linked" }));
    yield decode(
      event(
        "2",
        "comment.created",
        from + 2 * hour,
        { author: absent, id: "unlinked" },
        { actorId: absentId }
      )
    );
  } else if (sql.includes("/* named session transcript rows */")) {
    yield decode({ ...member, state: "exact", from, to });
  } else if (sql.includes("/* named session host loads */")) {
    yield decode({ host: member.host, loadedAt: workerLoadAt, heldSince: null });
    yield decode({ host: "held-box", loadedAt: from + hour, heldSince: null });
  }
};

function timelineRequest(model: Model, sources: Sources = fixture) {
  const handle = createHandler(routes({ model, sources }));
  return async (scope: string) => {
    const response = await handle(
      new Request(`http://localhost/api/timeline?${scope}&hours=24`, {
        headers: { "Tailscale-User-Login": "test@example.com" },
      })
    );
    expect(response.status).toBe(200);
    return timelineSchema.parse(await response.json());
  };
}

function readNamedTimeline(model: Model) {
  const read = timelineRequest(model);
  return async () => {
    const result = await read("project=DEMO");
    return {
      generation: result.receipt.generation,
      named: namedSessionsSchema.parse(result.namedSessions),
    };
  };
}

test("Timeline qualifies named-session counts across scopes when the issue tree is partial", async () => {
  const sources: Sources = {
    ...fixture,
    async issueTree() {
      return {
        state: "partial",
        reason: "pagination",
        checkpoint: null,
        base: null,
        issues: [
          { key: "DEMO-1", project: "DEMO", parent: null, title: "Selected", status: "doing" },
        ],
        removed: [],
      };
    },
    async coverage(cut, signal, links) {
      const coverage = await fixture.coverage(cut, signal, links);
      return coverage.map((row) =>
        row.source === "memberships" ? { ...row, state: "complete" as const, detail: null } : row
      );
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(sources, { from, to, observedAt: to }, AbortSignal.timeout(4_000), [
      ...refresh(),
      namedSessionRefresh(verifiedNamedStore, async () => [], []),
    ]);
    const read = timelineRequest(model, sources);
    const pages = await Promise.all([read("root=DEMO-1"), read("project=DEMO"), read("scope=all")]);
    expect(pages.map(({ receipt }) => receipt.scope.kind)).toEqual(["roots", "project", "all"]);
    const counts = pages.map(({ receipt, totals, namedSessions }) => {
      const tree = receipt.coverage.find(({ source }) => source === "issue tree");
      expect(tree?.state).toBe("partial");
      expect(tree?.through).toBe(new Date(to).toISOString());
      const detail = tree?.detail ?? expect.unreachable("The issue tree has no coverage detail");
      expect(detail).toMatch(/\S/);
      const browserCoverage = timelineCoverage(receipt, totals);
      const warning = renderToStaticMarkup(createElement(CoverageNotice, browserCoverage));
      expect(warning).toContain(detail);

      const named = namedSessions ?? expect.unreachable("The route omitted named sessions");
      expect(named.membershipReason).toBeNull();
      expect(named.rows).toMatchObject([
        {
          sessionId: workerId,
          inActivity: true,
          transcript: "committed",
          evidence: [{ kind: "comment", issueKey: "DEMO-1", eventId: "1" }],
        },
        {
          sessionId: absentId,
          inActivity: false,
          transcript: "missing",
          evidence: [{ kind: "comment", issueKey: "DEMO-1", eventId: "2" }],
        },
      ]);
      return {
        counts: [named.named, named.absentFromActivity, named.withoutCommittedTranscript],
        usesTreeReason: named.scopeReason === detail,
      };
    });
    expect(counts).toEqual([
      { counts: [null, null, null], usesTreeReason: true },
      { counts: [2, 1, 1], usesTreeReason: true },
      { counts: [2, 1, 1], usesTreeReason: true },
    ]);
  } finally {
    model.close();
  }
});

test("Timeline reports the operator hold enforcement time only in receipt detail", async () => {
  const since = "2026-03-15T05:16:10.000Z";
  const enforcedAt = "2026-03-15T13:43:09Z";
  const laterEnforcement = new Date(to + hour).toISOString();
  const reason = "The operator paused transcript intake.";
  const holds = namedHostHolds(
    JSON.stringify([
      { host: member.host, since, enforcedAt, reason },
      { host: "held-box", since, enforcedAt: laterEnforcement, reason },
    ])
  );
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(fixture, { from, to, observedAt: to }, AbortSignal.timeout(4_000), [
      ...refresh(),
      namedSessionRefresh(verifiedNamedStore, async () => [], holds),
    ]);
    const result = await timelineRequest(model)("project=DEMO");
    const named = result.namedSessions ?? expect.unreachable("The route omitted named sessions");
    expect(named.hosts).toContainEqual({
      host: member.host,
      state: "held",
      since,
      through: "2026-03-15T03:00:00.000Z",
      reason,
    });
    expect(named.hosts).toContainEqual({
      host: "held-box",
      state: "held",
      since,
      through: "2026-03-15T01:00:00.000Z",
      reason,
    });
    expect(JSON.stringify(named.hosts)).not.toContain(enforcedAt);
    const notes = result.receipt.coverage.filter(({ detail }) => detail?.includes(enforcedAt));
    expect(notes.map(({ host }) => host)).toEqual([member.host]);
    expect(JSON.stringify(result).split(enforcedAt)).toHaveLength(2);
    expect(JSON.stringify(result)).not.toContain(laterEnforcement);
  } finally {
    model.close();
  }
});

test.each([false, true])(
  "Timeline distinguishes no committed transcript from an unverified rowless batch (%s)",
  async (hasRowlessBatch) => {
    const store: StoreReader = async function* (sql, _params, decode) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: 1 });
      } else if (sql.includes("/* named session Dispatch events */")) {
        yield decode(
          event(
            "1",
            "comment.created",
            from + hour,
            { author: rowless, id: "named" },
            {
              actorId: rowlessId,
            }
          )
        );
      } else if (sql.includes("/* named session transcript rows */") && hasRowlessBatch) {
        yield decode({
          host: "held-box",
          sessionId: rowlessId,
          state: "rowless",
          from: null,
          to: null,
        });
      }
    };
    const model = openModel(":memory:", migrations);
    try {
      await model.refresh(fixture, { from, to, observedAt: to }, AbortSignal.timeout(4_000), [
        ...refresh(),
        namedSessionRefresh(store, async () => [], []),
      ]);
      const { named } = await readNamedTimeline(model)();
      expect(named).toMatchObject({
        named: 1,
        absentFromActivity: 1,
        withoutCommittedTranscript: hasRowlessBatch ? null : 1,
        rows: [
          {
            sessionId: rowlessId,
            inActivity: false,
            transcript: hasRowlessBatch ? "unverified" : "missing",
            transcriptReason: expect.any(String),
          },
        ],
      });
      expect(named.sources.transcripts.readable).toBe(!hasRowlessBatch);
    } finally {
      model.close();
    }
  }
);

test.each(["none", "author", "claimant"] as const)(
  "Timeline preserves visible evidence when the Dispatch mask omits a named session (%s)",
  async (masked) => {
    const store: StoreReader = async function* (sql, params, decode, signal) {
      if (sql.includes("/* named session author mask */")) {
        yield decode({ masks: 1 });
      } else if (sql.includes("/* named session Dispatch events */")) {
        yield decode(
          event("1", "comment.created", from + hour, { author: primary, id: "visible" })
        );
        yield decode(
          event(
            "2",
            "issue.claimed",
            from + hour,
            { reason: "claimed", claim: claim(rowless, from + hour) },
            { issueKey: "DEMO-2", actorId: rowlessId }
          )
        );
        if (masked === "author") {
          yield decode(
            event(
              "3",
              "comment.created",
              from + 2 * hour,
              {},
              {
                actorId: "",
                withheld: ["actor", "payload.author"],
              }
            )
          );
        } else if (masked === "claimant") {
          yield decode(
            event(
              "3",
              "issue.claimed",
              from - hour,
              { reason: "claimed" },
              {
                actorId: "",
                withheld: ["payload.claim"],
              }
            )
          );
        }
      } else if (sql.includes("/* named session transcript rows */")) {
        yield decode({ ...member, state: "exact", from, to });
      } else {
        yield* evidenceStore(sql, params, decode, signal);
      }
    };
    const model = openModel(":memory:", migrations);
    try {
      await model.refresh(
        fixture,
        { from: from - day, to, observedAt: to },
        AbortSignal.timeout(4_000),
        [...refresh(), namedSessionRefresh(store, async () => [], [])]
      );
      const { named } = await readNamedTimeline(model)();
      expect(named.rows.map(({ sessionId, evidence }) => ({ sessionId, evidence }))).toMatchObject([
        { sessionId: workerId, evidence: [{ kind: "comment", issueKey: "DEMO-1", eventId: "1" }] },
        {
          sessionId: rowlessId,
          evidence: [{ kind: "claim", issueKey: "DEMO-2", eventId: "2", verified: true }],
        },
      ]);
      expect(named.sources.dispatchComments).toEqual({
        readable: true,
        reason: masked === "author" ? expect.any(String) : null,
      });
      expect(named.sources.dispatchClaims).toEqual({
        readable: true,
        reason: masked === "claimant" ? expect.any(String) : null,
      });
      expect(named).toMatchObject({
        named: masked === "none" ? 2 : null,
        absentFromActivity: masked === "none" ? 1 : null,
        withoutCommittedTranscript: masked === "none" ? 1 : null,
      });
    } finally {
      model.close();
    }
  }
);

test("Timeline distinguishes pull request credit from a title mention and counts the session once", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const readCommits = async ({ revision }: NamedCommit) => [{ sessionId: workerId, revision }];
    await model.refresh(
      fixture,
      { from: from - day, to, observedAt: to },
      AbortSignal.timeout(4_000),
      [...refresh(), namedSessionRefresh(creditedMergeStore, readCommits, [])]
    );
    const { named } = await readNamedTimeline(model)();
    expect(named.named).toBe(1);
    expect(named.rows.map(({ sessionId }) => sessionId)).toEqual([workerId]);
    expect(named.rows[0]?.evidence).toMatchObject([
      { kind: "mergedCommit", issueKey: "DEMO-1", issueRelation: "credited", number: 42 },
      { kind: "mergedCommit", issueKey: "DEMO-2", issueRelation: "titleMention", number: 42 },
    ]);
  } finally {
    model.close();
  }
});

test("Timeline keeps saved merge evidence readable when its receipt predates issue provenance", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const readCommits = async ({ revision }: NamedCommit) => [{ sessionId: workerId, revision }];
    await model.refresh(
      fixture,
      { from: from - day, to, observedAt: to },
      AbortSignal.timeout(4_000),
      [...refresh(), namedSessionRefresh(creditedMergeStore, readCommits, [])]
    );
    expect(
      model.db.run("UPDATE timeline_named_commits SET row = ? WHERE number = ?", [
        JSON.stringify({ ...creditedMerge, issueKeys: ["DEMO-1", "DEMO-2"] }),
        42,
      ]).changes
    ).toBe(1);
    const { named } = await readNamedTimeline(model)();
    expect(named.named).toBe(1);
    expect(named.rows[0]?.evidence).toMatchObject([
      { kind: "mergedCommit", issueKey: "DEMO-1", issueRelation: "unverified" },
      { kind: "mergedCommit", issueKey: "DEMO-2", issueRelation: "unverified" },
    ]);
  } finally {
    model.close();
  }
});

test("Timeline withholds saved commit sessions after a refresh without a GitHub reader", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const readCommits = async ({ revision }: NamedCommit) => [{ sessionId: workerId, revision }];
    const read = readNamedTimeline(model);
    const commitSessions = () =>
      model.db
        .query<{ sessions: string | null }, [string, number, string]>(
          "SELECT sessions FROM timeline_named_commits WHERE repo = ? AND number = ? AND revision = ?"
        )
        .get(creditedMerge.repo, creditedMerge.number, creditedMerge.revision);
    await model.refresh(
      fixture,
      { from: from - day, to, observedAt: to },
      AbortSignal.timeout(4_000),
      [...refresh(), namedSessionRefresh(creditedMergeStore, readCommits, [])]
    );
    const retained = await read();
    expect(retained.named.named).toBe(1);
    expect(retained.named.rows.map(({ sessionId }) => sessionId)).toEqual([workerId]);
    const saved = commitSessions();
    expect(JSON.parse(saved?.sessions ?? "[]")).toMatchObject([{ sessionId: workerId }]);
    expect(retained.named.sources.mergedCommits).toEqual({ readable: true, reason: null });

    await model.refresh(
      fixture,
      { from: from - day, to: to + 1, observedAt: to + 1 },
      AbortSignal.timeout(4_000),
      [...refresh(), namedSessionRefresh(creditedMergeStore, undefined, [])]
    );
    const refreshed = await read();
    expect(refreshed.generation).not.toBe(retained.generation);
    expect(refreshed.named.rows).toEqual([]);
    expect(refreshed.named).toMatchObject({
      named: null,
      absentFromActivity: null,
      withoutCommittedTranscript: null,
    });
    expect(commitSessions()).toEqual({ sessions: null });
    expect(refreshed.named.sources.mergedCommits.readable).toBe(false);
    expect(refreshed.named.sources.mergedCommits.reason).toMatch(/\S/);
  } finally {
    model.close();
  }
});

test("the exact merged commit connection follows pagination and rejects a substituted merge", async () => {
  const first = "b".repeat(40);
  const second = "c".repeat(40);
  const receipt = creditedMerge;
  const pages: (string | null)[] = [];
  let mergeOid = receipt.revision;
  const reader = githubCommitSessions(
    async () => "fixture-access",
    async (url, options) => {
      expect(url).toBe("https://api.github.com/graphql");
      const { variables } = JSON.parse(String(options.body));
      expect(variables).toMatchObject({ owner: "example", name: "fixture", number: 42 });
      const { after } = variables;
      pages.push(after);
      return Response.json({
        data: {
          repository: {
            nameWithOwner: "example/fixture",
            pullRequest: {
              number: 42,
              mergedAt: new Date(receipt.nativeAt).toISOString(),
              mergeCommit: {
                oid: mergeOid,
                message: `Merged a change\n\nOmp-Session: ${workerId}`,
              },
              commits: {
                totalCount: 2,
                pageInfo: {
                  hasNextPage: after === null,
                  endCursor: after === null ? "page-2" : null,
                },
                nodes: [
                  {
                    commit:
                      after === null
                        ? { oid: first, message: `A body mention\nOmp-Session: ${outsideId}` }
                        : { oid: second, message: `A commit\n\nSession: ${absentId}` },
                  },
                ],
              },
            },
          },
        },
      });
    }
  );
  const signal = AbortSignal.timeout(2_000);
  expect(await reader(receipt, signal)).toEqual([
    { sessionId: absentId, revision: second },
    { sessionId: workerId, revision: receipt.revision },
  ]);
  expect(pages).toEqual([null, "page-2"]);
  mergeOid = second;
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(
      fixture,
      { from: from - day, to, observedAt: to },
      AbortSignal.timeout(4_000),
      [...refresh(), namedSessionRefresh(creditedMergeStore, reader, [])]
    );
    const { named } = await readNamedTimeline(model)();
    expect(named).toMatchObject({
      named: null,
      rows: [],
      scopeReason: null,
      sources: { mergedCommits: { readable: false, reason: expect.any(String) } },
    });
  } finally {
    model.close();
  }
});

test.each([
  ["complete", 1, false],
  ["omitted commit", 2, false],
  ["repeated commit", 1, true],
] as const)(
  "an exact merge requires the complete distinct commit connection (%s)",
  async (mode, totalCount, repeated) => {
    const revision = "b".repeat(40);
    const node = { commit: { oid: revision, message: `Prepare change\n\nSession: ${absentId}` } };
    const reader = githubCommitSessions(
      async () => "fixture-access",
      async () =>
        Response.json({
          data: {
            repository: {
              nameWithOwner: creditedMerge.repo,
              pullRequest: {
                number: creditedMerge.number,
                mergedAt: new Date(creditedMerge.nativeAt).toISOString(),
                mergeCommit: {
                  oid: creditedMerge.revision,
                  message: `Merge change\n\nOmp-Session: ${workerId}`,
                },
                commits: {
                  totalCount,
                  pageInfo: { hasNextPage: false, endCursor: null },
                  nodes: repeated ? [node, node] : [node],
                },
              },
            },
          },
        })
    );
    const sessions = reader(creditedMerge, AbortSignal.timeout(2_000));
    if (mode === "complete") {
      expect(await sessions).toEqual([
        { sessionId: absentId, revision },
        { sessionId: workerId, revision: creditedMerge.revision },
      ]);
    } else {
      await expect(sessions).rejects.toThrow();
    }
  }
);
