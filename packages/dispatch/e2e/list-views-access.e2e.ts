/** @stack real access changes through the server's access hook move each reader's live lists,
 *  and signing out revokes the reader's already-open socket */
import type {
  AgentsLiveBody,
  AgentsLiveView,
  DeliveryLiveBody,
  LiveServerFrame,
} from "@legion/contracts";
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts/dispatch-api-limits";

import { listViewName } from "../web/src/api/live-socket";
import type { Ask, Issue } from "../web/src/api/types";
import { agentIn, writer } from "./agent-name";
import { boxSession, setLiveSessions } from "./agents";
import {
  accessHook,
  claimIssue,
  createAsk,
  createIssue,
  createProject,
  mintAgentToken,
  patchIssue,
} from "./api";
import type { FakePendingRequest } from "./fake-broker";
import { brokerMoment, setPendingCredentialRequests } from "./fake-broker-helpers";
import {
  agentsBody,
  atLeastOne,
  byDeadline,
  type ListFrames,
  listFrames,
  quietFor,
  reportedListViews,
} from "./list-views";
import { connect, isLiveSocketUrl, watchFrameTexts } from "./live-socket-watch";
import { tmuxPlace } from "./machines";
import { type BrowserContext, expect, test } from "./test";
import { asUser } from "./users";

// The callers are synthetic test identities, never a person's login.
const R = "reader-r@example.com";
const M = "reader-m@example.com";
const S = "00000000-7334-4000-8000-000000000001";
const T = "00000000-7334-4000-8000-000000000002";
const scopes = {
  both: { query: `id=${S}&id=${T}`, seen: true },
  t: { query: `id=${T}`, seen: true },
  whole: { all: true, seen: true },
} as const;
const maps = ["last_seen", "last_activity", "open_asks", "tmux_place"] as const;
const LOAD_MS = 30_000;
const AGENTS_MS = 10_000;
const INBOX_MS = 5_000;

interface Setup {
  a: Issue;
  askA: Ask;
  askB: Ask;
}

function request(recordId: string, approver: string): FakePendingRequest {
  return {
    approve_url: `https://secrets.internal.example/approve/${recordId}`,
    approver,
    dispatch_scopes: null,
    expires_at: brokerMoment(Date.now() + 3_600_000),
    identifiers: [recordId.toUpperCase().replaceAll("-", "_")],
    kind: "agent_secret",
    reason: "",
    record_id: recordId,
    requested_at: brokerMoment(Date.now()),
    session: { enrollment: null, request: null },
    state: "pending",
  };
}

/** Every run starts independently: only run 1 writes the pairs and their fill marker. */
async function seedAccess(mode: "pairs" | "no pairs" | "public"): Promise<Setup> {
  await createProject({ key: "AAA", name: "A" });
  await createProject({ key: "BBB", name: "B" });
  const a = await createIssue({ project: "AAA", title: "Question in A" });
  const b = await createIssue({ project: "BBB", title: "Question in B" });
  const askA = await createAsk(a.key, { question: "A's question?" }, writer(T, "T"));
  const askB = await createAsk(b.key, { question: "B's question?" }, writer(S, "S"));
  await setLiveSessions([
    boxSession(S, "S", { tmux_place: tmuxPlace({ pane_id: "%1", pane_index: 1 }) }),
    boxSession(T, "T", { tmux_place: tmuxPlace() }),
  ]);
  for (const project of ["AAA", "BBB"]) {
    await accessHook({ kind: "person", op: "add", principal: M, project }, { login: M });
  }
  await accessHook({ kind: "person", op: "add", principal: R, project: "AAA" }, { login: M });
  for (const project of ["AAA", "BBB"]) {
    await accessHook(
      { op: "visibility", project, visibility: mode === "public" ? "public" : "private" },
      { login: M }
    );
  }
  if (mode === "pairs") {
    await accessHook({ op: "session_project", project: "BBB", session: S }, { login: M });
    await accessHook({ op: "session_project", project: "AAA", session: T }, { login: M });
    await accessHook({ op: "session_projects_filled" }, { login: M });
  }
  await setPendingCredentialRequests([request("request-r", R), request("request-m", M)]);
  return { a, askA, askB };
}

/** A browser socket without the app's own subscriptions, so all three agents scopes stand on
 *  the same authenticated socket. Frames are recorded by the suite's normal list recorder. */
async function openViews(context: BrowserContext) {
  const page = await context.newPage();
  const frames = listFrames(page);
  const texts = watchFrameTexts(page);
  const closed: { code: number | undefined; frames: number }[] = [];
  await page.routeWebSocket(isLiveSocketUrl, (route) =>
    connect(route, (code) => closed.push({ code, frames: texts.length }))
  );
  // A real loopback navigation establishes the document's address space. Fulfilling a blank
  // HTML route makes Chromium reject its loopback websocket as Local Network Access.
  await page.goto("/auth/whoami");
  const views: readonly (
    | { sub: string; view: AgentsLiveView }
    | {
        sub: string;
        view: { kind: "inbox" | "credential_requests" };
      }
  )[] = [
    ...Object.entries(scopes).map(([sub, scope]) => ({
      sub,
      view: { kind: "agents" as const, ...scope },
    })),
    { sub: "inbox", view: { kind: "inbox" } },
    { sub: "credentials", view: { kind: "credential_requests" } },
  ];
  const loaded = Date.now();
  await page.evaluate(
    async ({ subscriptions, webBuildParam }) => {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      const url = new URL("/ws/live", location.href);
      url.searchParams.set(webBuildParam, "dev");
      const socket = new WebSocket(url);
      socket.addEventListener("error", () => reject(new Error("the access socket failed")));
      socket.addEventListener("open", () => {
        for (const { sub, view } of subscriptions) {
          socket.send(JSON.stringify({ sub, type: "subscribe", view }));
        }
        resolve();
      });
      await promise;
    },
    { subscriptions: views, webBuildParam: LIVE_SOCKET_WEB_BUILD_PARAM }
  );
  await byDeadline(
    "UNKNOWN: all five access views must answer their first snapshot",
    loaded,
    LOAD_MS,
    () =>
      views.every(({ sub }) =>
        texts.some((text) => {
          const frame = JSON.parse(text) as { sub?: string; type: string };
          return frame.sub === sub && frame.type === "snapshot";
        })
      ),
    Boolean
  );
  expect(frames.faults).toEqual([]);
  return { closed, frames, page, texts };
}

function agents(frames: ListFrames, scope: (typeof scopes)[keyof typeof scopes]): AgentsLiveBody {
  const body = frames.body("agents", scope);
  if (body === undefined || !("agents" in body)) throw new Error("UNKNOWN: no agents body");
  return body;
}

function ids(body: AgentsLiveBody): string[] {
  return body.agents.map((row) => row.session_id).sort();
}

function assertAgents(body: AgentsLiveBody, sessions: readonly string[], complete: boolean): void {
  if (sessions.length > 0) atLeastOne(body.agents.length, "the access control's visible agents");
  expect(ids(body)).toEqual([...sessions].sort());
  expect(body.total).toBe(sessions.length);
  expect(body.complete).toBe(complete);
  for (const map of maps) expect(Object.keys(body[map]).sort(), map).toEqual([...sessions].sort());
}

function listIds(body: DeliveryLiveBody | undefined, key: "asks" | "pending"): string[] {
  if (body === undefined) throw new Error(`UNKNOWN: no ${key} body`);
  if (key === "asks" && "asks" in body) return body.asks.map((row) => row.id).sort();
  if (key === "pending" && "pending" in body)
    return (body.pending ?? []).map((row) => row.record_id).sort();
  throw new Error(`not a ${key} body`);
}

function assertReader(frames: ListFrames, setup: Setup, member: boolean): void {
  for (const [name, scope] of Object.entries(scopes)) {
    assertAgents(
      agents(frames, scope),
      member && name !== "t" ? [S, T] : [T],
      member || name === "t"
    );
  }
  expect(listIds(frames.body("inbox"), "asks")).toEqual(
    (member ? [setup.askA.id, setup.askB.id] : [setup.askA.id]).sort()
  );
  expect(listIds(frames.body("credential_requests"), "pending")).toEqual([
    member ? "request-m" : "request-r",
  ]);
}

test.describe("access: run 1, with pairs", () => {
  let setup: Setup;
  test.beforeEach(async () => {
    setup = await seedAccess("pairs");
  });

  // SLOW(>=2s): two readers' snapshots, two access changes with 5 s Inbox and 10 s roster bounds,
  // and the server's credential-revocation socket check.
  test("each scope filters rows and seen keys, access changes move them, and sign-out closes 1008", async ({
    browser,
  }) => {
    test.setTimeout(75_000);
    const r = await asUser(browser, R);
    const m = await asUser(browser, M);
    try {
      const reader = await openViews(r);
      const member = await openViews(m);
      assertReader(reader.frames, setup, false);
      // The positive access control.
      assertReader(member.frames, setup, true);
      atLeastOne(reader.texts.length, "R's recorded access frames");
      for (const text of reader.texts) {
        expect(text).not.toContain(S);
        expect(text).not.toContain(setup.askB.id);
        expect(text).not.toContain("request-m");
        expect(text).not.toContain(R);
      }

      for (const op of ["add", "remove"] as const) {
        const changed = Date.now();
        await accessHook({ kind: "person", op, principal: R, project: "BBB" }, { login: M });
        const included = op === "add";
        const visibleSessions = (included ? [S, T] : [T]).sort();
        const visibleAsks = (included ? [setup.askA.id, setup.askB.id] : [setup.askA.id]).sort();
        await byDeadline(
          `step 3: B's ask ${op}`,
          changed,
          INBOX_MS,
          () => listIds(reader.frames.body("inbox"), "asks"),
          (listed) => listed.join() === visibleAsks.join()
        );
        await byDeadline(
          `step 3: S and all its seen keys ${op}`,
          changed,
          AGENTS_MS,
          () =>
            [scopes.both, scopes.whole].every((scope) => {
              const body = agents(reader.frames, scope);
              return (
                ids(body).join() === visibleSessions.join() &&
                body.total === visibleSessions.length &&
                body.complete === included &&
                maps.every((map) => Object.keys(body[map]).sort().join() === visibleSessions.join())
              );
            }),
          Boolean
        );
        assertAgents(agents(reader.frames, scopes.t), [T], true);
      }

      // The real sign-out route revokes the credential of the open socket.
      const heard = reader.texts.length;
      const signedOut = Date.now();
      const response = await reader.page.evaluate(() =>
        fetch("/auth/logout", { method: "POST" }).then((reply) => reply.status)
      );
      expect(response).toBe(200);
      // Revocation is checked on the next server heartbeat, not on the roster's 10 s delay.
      await byDeadline(
        "step 4: the server checks the signed-out socket on its next heartbeat",
        signedOut,
        LOAD_MS,
        () =>
          reader.closed.length > 0 ||
          reader.texts.slice(heard).some((text) => {
            const frame = JSON.parse(text) as LiveServerFrame;
            return frame.type === "heartbeat";
          }),
        Boolean
      );
      await byDeadline(
        "step 4: the revoked socket closes 1008",
        Date.now(),
        10_000,
        () => reader.closed.at(-1)?.code,
        (code) => code === 1008
      );
      const closedAt = reader.closed.at(-1);
      if (closedAt === undefined) throw new Error("UNKNOWN: no socket close");
      // A socket Dispatch closed carries nothing more, and nothing here opens another; a frame
      // heard after the close could only be one the route took before it, which the route hands
      // on at once: 1 s holds that many times over.
      await quietFor(
        "step 4: no frame follows the policy close",
        1_000,
        () => reader.texts.length,
        (count) => count === closedAt.frames
      );
      expect(reader.frames.faults).toEqual([]);
      expect(member.frames.faults).toEqual([]);
    } finally {
      await r.close();
      await m.close();
    }
  });
});

test.describe("access: run 2, with no pairs", () => {
  let setup: Setup;
  test.beforeEach(async () => {
    setup = await seedAccess("no pairs");
  });

  // SLOW(>=2s): the three incomplete roster scopes and the issue page's claim chip load.
  test("an unfinished session-project fill withholds sessions and the claim remains unknown, not lapsed", async ({
    browser,
  }) => {
    test.setTimeout(45_000);
    await patchIssue(setup.a.key, { status: "todo" }, { login: M });
    const token = await mintAgentToken("access-claim", M);
    await claimIssue(setup.a.key, { ...writer(T, "T"), token });
    const r = await asUser(browser, R);
    try {
      const reader = await openViews(r);
      for (const scope of Object.values(scopes))
        assertAgents(agents(reader.frames, scope), [], false);
      const page = await r.newPage();
      await page.clock.install();
      // The issue page's own list frames, from its load: its chip reads T's state from the page's
      // scoped view of the chunk that names T.
      const pageFrames = listFrames(page);
      const opened = Date.now();
      await page.goto(`/issues/${setup.a.key}/conversation`);
      const chip = page.getByTestId("issue-claim");
      await expect(chip).toBeVisible();
      // Every build reads T as unknown before that view answers, so first wait for the page's
      // own answer naming T. The socket reports a frame's seq after handing it to the projection;
      // the queued query notifications are drained below before the chip is judged.
      const landed = await byDeadline(
        "UNKNOWN: the issue page must apply its scoped agents view's answer naming T",
        opened,
        LOAD_MS,
        async () => {
          const taken = pageFrames
            .of("agents")
            .filter(
              ({ view }) =>
                "query" in view && new URLSearchParams(view.query).getAll("id").includes(T)
            )
            .at(-1);
          if (taken === undefined || taken.frame.type === "error" || !("query" in taken.view))
            throw new Error("the issue page holds no answer of a scoped view naming T");
          const name = listViewName(taken.view);
          return {
            body: agentsBody(taken.body),
            report: (await reportedListViews(page))[name],
            seq: Number(taken.frame.seq),
          };
        },
        ({ report, seq }) => report?.seq === seq
      );
      // The page's own view withheld a session and lists none, and the page's body and the read it
      // projects that body into hold what it lists.
      expect(landed.body.complete, "complete, of the issue page's view naming T").toBe(false);
      expect(ids(landed.body), "the sessions the issue page's view naming T lists").toEqual([]);
      expect(landed.report, "what the page reports of its view naming T").toMatchObject({
        projected: landed.body.agents.length,
        rows: landed.body.agents.length,
      });
      await page.clock.runFor(1);
      await expect(agentIn(chip, T)).toHaveAttribute("data-agent-state", "unknown");
      await expect(
        agentIn(chip, T).getByRole("img", { name: "Running state unknown", exact: true })
      ).toBeVisible();
      await expect(chip.getByTestId("issue-claim-lapsed")).toHaveCount(0);
      await expect(chip.getByText("not running", { exact: true })).toHaveCount(0);
    } finally {
      await r.close();
    }
  });
});

test.describe("access: run 3, with no private project", () => {
  test.beforeEach(async () => {
    await seedAccess("public");
  });

  // SLOW(>=2s): the independent public-project control opens all five views.
  test("the public-project control sees S and T in a complete full view", async ({ browser }) => {
    test.setTimeout(40_000);
    const r = await asUser(browser, R);
    try {
      const reader = await openViews(r);
      assertAgents(agents(reader.frames, scopes.whole), [S, T], true);
    } finally {
      await r.close();
    }
  });
});
