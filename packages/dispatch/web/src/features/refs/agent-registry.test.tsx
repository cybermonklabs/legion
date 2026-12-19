import { expect, spyOn, test } from "bun:test";
import { Query, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import {
  FakeLiveSocket,
  type ServedListViews,
  serveListViews,
} from "../../__tests__/live-socket-harness";
import { api } from "../../__tests__/shared-api";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Agent,
  AgentStateRow,
  DeliveryLiveDelta,
  DeliveryLiveSnapshot,
  TmuxPlace,
} from "../../api/types";
import { applyRevs } from "../delivery/lib/applyDelta";
import { useCachedAgentText } from "./AgentName";
import {
  AgentRegistryViews,
  type AgentsRead,
  agentStatesQuery,
  namesValues,
  useAgentRegistry,
  useAgentRows,
  useAgentSeen,
  useAgentStateRows,
  useAgentTitles,
} from "./agent-registry";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { roleHolders } from "./role-holders";

const NOW = Date.parse("2026-12-06T12:00:00Z");
function session(sessionId: string, overrides: Partial<Agent> = {}): Agent {
  return {
    capabilities: ["steer"],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: NOW - 180_000,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title: `Title of ${sessionId}`,
    ...overrides,
  };
}

function Reader({
  ids,
  name = "state",
  roles = [],
  keep = true,
}: {
  ids: readonly string[];
  name?: string;
  roles?: readonly string[];
  keep?: boolean;
}): ReactNode {
  const registry = useAgentRegistry({ sessions: ids, roles }, true, { keep });
  return (
    <p data-testid={name}>
      {JSON.stringify({
        states: ids.map((id) => registry.state(id)),
        absent: ids.map((id) => registry.absent(id)),
        titles: ids.map((id) => registry.title(id)),
        refilling: registry.refilling,
        error: registry.isError,
        roles: [...roleHolders(registry.rows ?? []).keys()],
      })}
    </p>
  );
}

function FullReader({ seen = true }: { seen?: boolean }): ReactNode {
  const full = useAgentRows(seen);
  const states = useAgentStateRows(!seen);
  const list = seen ? full : states;
  return <p data-testid="full">{JSON.stringify(list)}</p>;
}

function SeenReader(): ReactNode {
  return <p data-testid="seen">{JSON.stringify(useAgentSeen("s-1"))}</p>;
}

function page(listed: readonly Agent[] = []) {
  const views = serveListViews();
  views.agents.serve(listed);
  const fullRoute = spyOn(api, "listAgents").mockResolvedValue([...listed]);
  const statesRoute = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let navigate: NavigateFunction;
  function Navigation(): ReactNode {
    navigate = useNavigate();
    return null;
  }
  const tree = (children: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Navigation />
        <AgentRegistryViews />
        {children}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const rendered = render(tree(null));
  return {
    views,
    client,
    fullRoute,
    statesRoute,
    async show(children: ReactNode) {
      await act(async () => rendered.rerender(tree(children)));
    },
    async route(path: string) {
      await act(async () => navigate(path));
    },
    end() {
      rendered.unmount();
      liveSocketFor(client).close();
      client.clear();
      views.restore();
      fullRoute.mockRestore();
      statesRoute.mockRestore();
    },
  };
}

function reading(name = "state") {
  return JSON.parse(screen.getByTestId(name).textContent ?? "null");
}

test("a states reader mounts: one scoped view and no route request", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", query: "id=s-1" },
    ]);
    expect(view.fullRoute).not.toHaveBeenCalled();
    expect(view.statesRoute).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("a second reader adds an id: a new sub resumes the held rows before the old sub's unsubscribe", async () => {
  const view = page([session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    const first = view.views.agents.subscribes()[0];
    await view.show(<Reader ids={["s-1", "s-2"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running", "running"]));
    const second = view.views.agents.subscribes().at(-1);
    expect(second).toMatchObject({
      view: { kind: "agents", query: "id=s-1&id=s-2" },
      resume: {
        seq: "1",
        revs: { items: { agents: { "s-1": expect.any(String) } } },
      },
    });
    expect(second?.sub).not.toBe(first.sub);
    const sent = view.views.sockets.latest().sent;
    expect(
      sent.findIndex((frame) => frame.type === "subscribe" && frame.sub === second?.sub)
    ).toBeLessThan(
      sent.findIndex((frame) => frame.type === "unsubscribe" && frame.sub === first.sub)
    );
  } finally {
    view.end();
  }
});

test("a frame of the old sub after the new subscribe is dropped", async () => {
  const view = page([session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    const old = view.views.agents.subscribes()[0];
    await view.show(<Reader ids={["s-1", "s-2"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running", "running"]));
    await act(async () =>
      view.views.sockets.latest().receive({
        type: "delta",
        sub: old.sub,
        seq: "2",
        changed_at: null,
        items: { agents: { upsert: [], remove: ["s-1"] } },
        maps: {},
        counts: {},
        set: {},
        revs: {},
      })
    );
    expect(reading().states).toEqual(["running", "running"]);
  } finally {
    view.end();
  }
});

test("a route change starts the set again and receives one resumed delta", async () => {
  const view = page([session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader ids={["s-1", "s-2"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running", "running"]));
    await view.show(<Reader ids={["s-2"]} />);
    const before = view.views.agents.frames();
    await view.route("/next");
    await waitFor(() =>
      expect(view.views.agents.subscribes().at(-1)?.view).toEqual({
        kind: "agents",
        query: "id=s-2",
      })
    );
    expect(view.views.agents.subscribes().at(-1)).toHaveProperty("resume");
    expect(view.views.agents.frames() - before).toBe(1);
    expect(reading().states).toEqual(["running"]);
  } finally {
    view.end();
  }
});

test("a reader unmounts: its id stays in the view until a route change", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const both = (
    <>
      <Reader name="a" ids={["s-1"]} />
      <Reader name="b" ids={["s-2"]} />
    </>
  );
  try {
    await view.show(both);
    await waitFor(() => expect(reading("b").states).toEqual(["running"]));
    const subscribes = view.views.agents.subscribes();
    expect(subscribes.at(-1)?.view).toEqual({ kind: "agents", query: "id=s-1&id=s-2" });
    // The second reader scrolls out, and back in: the view still names it, so nothing is sent.
    await view.show(<Reader name="a" ids={["s-1"]} />);
    await view.show(both);
    expect(reading("b").states).toEqual(["running"]);
    expect(view.views.agents.subscribes()).toHaveLength(subscribes.length);
    expect(view.views.sockets.latest().unsubscribes()).toEqual([]);
  } finally {
    view.end();
  }
});

// A card far off the screen holds its references' reads (`ReferenceReadsHeld`): its registry
// reader names nothing in the page's set, counts as no states reader and follows no answer, and
// reads at each render what the client holds - a session another reader's view answered, and an
// unread one as `unknown`, never absent. Once the hold ends it names its sessions as a mount does.
test("a reader under a hold names nothing and follows no answer, reads what the client holds as it renders, and names its sessions once the hold ends", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const tree = (held: boolean, near: boolean) => (
    <>
      {near ? <Reader name="near" ids={["s-1"]} /> : null}
      <ReferenceReadsHeld.Provider value={held}>
        <Reader name="far" ids={["s-1", "s-2"]} />
      </ReferenceReadsHeld.Provider>
    </>
  );
  try {
    // Alone on the page, the held reader holds no view.
    await view.show(tree(true, false));
    expect(reading("far").states).toEqual(["unknown", "unknown"]);
    expect(view.views.agents.subscribes()).toEqual([]);

    // Another reader's view answers for s-1 alone, and the held reader is not drawn again by it.
    await view.show(tree(true, true));
    await waitFor(() => expect(reading("near").states).toEqual(["running"]));
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", query: "id=s-1" },
    ]);
    expect(reading("far").states).toEqual(["unknown", "unknown"]);

    // Drawn again, it reads that answer, and s-2, which no answer names, stays unknown.
    await view.show(tree(true, true));
    expect(reading("far")).toMatchObject({
      absent: [false, false],
      states: ["running", "unknown"],
      titles: ["Title of s-1", null],
    });

    await view.show(tree(false, true));
    await waitFor(() => expect(reading("far").states).toEqual(["running", "running"]));
    expect(view.views.agents.subscribes().at(-1)?.view).toEqual({
      kind: "agents",
      query: "id=s-1&id=s-2",
    });
  } finally {
    view.end();
  }
});

function TitleReader({ ids, name }: { ids: readonly string[]; name: string }): ReactNode {
  const titles = useAgentTitles(ids.join("\n"));
  for (const id of ids) titles.name(id);
  return (
    <p data-testid={name}>{JSON.stringify(ids.map((id) => titles.registry.title(id) ?? null))}</p>
  );
}

// A card far off the screen beside a reader of every session reads that view's answer once the
// view has answered since it was held, as a mount does - its states and titles, through
// `useAgentRegistry` and `useAgentTitles` - but only as the card is drawn: no frame of the view
// draws it again, and its next draw reads the latest answer.
test("a reader under a hold reads the answered view of every session as it is drawn, and no frame of that view draws it again", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const tree = () => (
    <>
      <FullReader />
      <ReferenceReadsHeld.Provider value={true}>
        <Reader name="far" ids={["s-1", "s-2"]} />
        <TitleReader name="far-titles" ids={["s-1", "s-2"]} />
      </ReferenceReadsHeld.Provider>
    </>
  );
  try {
    await view.show(tree());
    await waitFor(() => expect(reading("full")).toMatchObject({ current: true }));
    // The view's first answer draws neither held reader.
    expect(reading("far").states).toEqual(["unknown", "unknown"]);
    expect(reading("far-titles")).toEqual([null, null]);

    // Drawn again, both read that answer, and the page holds no scoped view for them.
    await view.show(tree());
    expect(reading("far")).toMatchObject({
      absent: [false, false],
      states: ["running", "running"],
      titles: ["Title of s-1", "Title of s-2"],
    });
    expect(reading("far-titles")).toEqual(["Title of s-1", "Title of s-2"]);
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", all: true, seen: true },
    ]);

    // s-1 is renamed and s-2 ends: the view's frame draws its own reader alone.
    await view.views.agents.send([session("s-1", { title: "Renamed" })]);
    await waitFor(() => expect(reading("full").agents).toHaveLength(1));
    expect(reading("far")).toMatchObject({
      states: ["running", "running"],
      titles: ["Title of s-1", "Title of s-2"],
    });
    expect(reading("far-titles")).toEqual(["Title of s-1", "Title of s-2"]);

    // Drawn again, both read the frame's answer.
    await view.show(tree());
    expect(reading("far")).toMatchObject({
      absent: [false, true],
      states: ["running", "not-running"],
      titles: ["Renamed", null],
    });
    expect(reading("far-titles")).toEqual(["Renamed", null]);
  } finally {
    view.end();
  }
});

function RoleReader(): ReactNode {
  const registry = useAgentRegistry({ roles: ["implementer"] });
  const holder = roleHolders(registry.rows ?? []).get("implementer");
  return <p data-testid="role">{holder?.session_id ?? "nobody"}</p>;
}

test("a role reference names the role alone, and a delta moves its holder", async () => {
  const view = page([session("s-1", { roles: ["implementer"] }), session("s-2")]);
  try {
    await view.show(<RoleReader />);
    await waitFor(() => expect(screen.getByTestId("role").textContent).toBe("s-1"));
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", query: "role=implementer" },
    ]);
    // Another session takes the role up: the same view's next delta follows it.
    await view.views.agents.send([session("s-1"), session("s-2", { roles: ["implementer"] })]);
    expect(screen.getByTestId("role").textContent).toBe("s-2");
    expect(view.views.agents.subscribes()).toHaveLength(1);
    expect(view.statesRoute).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("101 ids hold two scoped views, with at most 100 values in each", async () => {
  const ids = Array.from({ length: 101 }, (_, index) => `s-${index}`);
  const view = page(ids.map((id) => session(id)));
  try {
    await view.show(<Reader ids={ids} />);
    await waitFor(() =>
      expect(reading().states.every((state: string) => state === "running")).toBe(true)
    );
    expect(
      view.views.agents
        .subscribes()
        .map((frame) =>
          "query" in frame.view ? new URLSearchParams(frame.view.query).getAll("id").length : 0
        )
    ).toEqual([100, 1]);
  } finally {
    view.end();
  }
});

test("a full-list seen reader subscribes while mounted and unsubscribes when it closes", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(<FullReader />);
    await waitFor(() => expect(reading("full").agents).toHaveLength(1));
    const full = view.views.agents.subscribes().find((frame) => "all" in frame.view);
    if (full === undefined) throw new Error("the full-list view was not subscribed");
    expect(full?.view).toEqual({ kind: "agents", all: true, seen: true });
    await view.show(null);
    await waitFor(() =>
      expect(view.views.sockets.latest().unsubscribes()).toContainEqual({
        type: "unsubscribe",
        sub: full.sub,
      })
    );
    expect(view.fullRoute).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

/** The list frames Dispatch sent the page's sockets since `listFrames` began recording them. */
interface ListFrames {
  /** Each snapshot and delta of `sub`, in order. */
  of(sub: string): (DeliveryLiveSnapshot | DeliveryLiveDelta)[];
  restore(): void;
}

/** Records what Dispatch sends every socket the page opens from now on, the one a reconnect or
 *  an idle socket's replacement opens too. */
function listFrames(): ListFrames {
  const spied = spyOn(FakeLiveSocket.prototype, "receive");
  return {
    of: (sub) =>
      spied.mock.calls
        .map(([frame]) => frame)
        .filter(
          (frame): frame is DeliveryLiveSnapshot | DeliveryLiveDelta =>
            (frame.type === "snapshot" || frame.type === "delta") && frame.sub === sub
        ),
    restore: () => spied.mockRestore(),
  };
}

/** The rows of the chunk read of the sessions `sessions` names, which their scoped view is
 *  projected into. */
function chunkRead(client: QueryClient, sessions: readonly string[]) {
  return client.getQueryData<AgentsRead<AgentStateRow>>(
    agentStatesQuery(namesValues({ sessions })).queryKey
  )?.rows;
}

// While a view of every session supplies the page's names, the chunks' scoped views are let go,
// and when it closes each resumes with the cursor it held, so Dispatch answers one delta of what
// changed meanwhile.
test("a scoped view a full-list reader paused resumes with its cursor and one delta when it closes", async () => {
  const view = page([session("s-1"), session("s-2")]);
  view.views.agents.hold();
  let frames: ListFrames | undefined;
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(1));
    const socket = view.views.sockets.latest();
    const sent = listFrames();
    frames = sent;
    await view.views.agents.release();
    await waitFor(() => expect(reading().titles).toEqual(["Title of s-1"]));
    // A cursor past the snapshot: one delta renames the session.
    await view.views.agents.send([session("s-1", { title: "Planner" }), session("s-2")]);
    await waitFor(() => expect(reading().titles).toEqual(["Planner"]));
    const scoped = view.views.agents.subscribes()[0];
    const [snapshot, delta] = sent.of(scoped.sub);
    if (snapshot?.type !== "snapshot" || delta?.type !== "delta") {
      throw new Error("the scoped view took no snapshot and delta");
    }
    const held = { seq: delta.seq, revs: applyRevs(snapshot.revs, delta.revs) };

    // A full-list reader opens: names read from it at once, and the scoped view is let go.
    await view.show(
      <>
        <Reader ids={["s-1"]} />
        <FullReader />
      </>
    );
    await waitFor(() =>
      expect(socket.unsubscribes()).toContainEqual({ type: "unsubscribe", sub: scoped.sub })
    );
    // The session is renamed while the scoped view is paused: the full view's name is the one read.
    await view.views.agents.send([session("s-1", { title: "Planner renamed" }), session("s-2")]);
    await waitFor(() => expect(reading().titles).toEqual(["Planner renamed"]));

    // The full-list reader closes: the scoped view resumes from the cursor it held, and the one
    // delta that answers it brings its rows to the rename.
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(3));
    const resumed = view.views.agents.subscribes()[2];
    expect(resumed.view).toEqual({ kind: "agents", query: "id=s-1" });
    expect(resumed.resume).toEqual(held);
    await waitFor(() => expect(sent.of(resumed.sub)).toHaveLength(1));
    expect(sent.of(resumed.sub)[0]?.type).toBe("delta");
    await waitFor(() =>
      expect(chunkRead(view.client, ["s-1"])?.[0]?.title).toBe("Planner renamed")
    );
    expect(reading().titles).toEqual(["Planner renamed"]);
    expect(view.fullRoute).not.toHaveBeenCalled();
    expect(view.statesRoute).not.toHaveBeenCalled();
  } finally {
    frames?.restore();
    view.end();
  }
});

// A route change whose readers mount after the last ones went: the old chunk's view is let go
// with nothing holding it, and the chunk at its place on the next page resumes from the cursor it
// left, so Dispatch answers one delta that takes the old names' rows out.
test("a chunk let go with no reader resumes its cursor as the next route's readers mount, 6 to 2", async () => {
  const ids = ["s-1", "s-2", "s-3", "s-4", "s-5", "s-6"];
  const view = page(ids.map((id) => session(id)));
  view.views.agents.hold();
  let frames: ListFrames | undefined;
  try {
    await view.show(<Reader ids={ids.slice(0, 3)} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(1));
    const socket = view.views.sockets.latest();
    const sent = listFrames();
    frames = sent;
    await view.views.agents.release();
    await waitFor(() => expect(reading().states).toEqual(["running", "running", "running"]));
    // 3 to 6: the chunk's next set takes the view over, and one delta answers it.
    await view.show(<Reader ids={ids} />);
    await waitFor(() => expect(reading().states).toEqual(ids.map(() => "running")));
    const [three, six] = view.views.agents.subscribes();
    const [snapshot] = sent.of(three.sub);
    const [delta] = sent.of(six.sub);
    if (snapshot?.type !== "snapshot" || delta?.type !== "delta") {
      throw new Error("the chunk took no snapshot and then no delta");
    }
    const held = { seq: delta.seq, revs: applyRevs(snapshot.revs, delta.revs) };

    // Every reader goes, and with them the chunk's view, before the route changes.
    await view.show(null);
    await waitFor(() =>
      expect(socket.unsubscribes()).toContainEqual({ type: "unsubscribe", sub: six.sub })
    );
    await view.route("/next");
    // The next page draws two of the old names: its chunk resumes the six's cursor.
    await view.show(<Reader ids={["s-1", "s-2"]} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(3));
    const two = view.views.agents.subscribes()[2];
    expect(two.view).toEqual({ kind: "agents", query: "id=s-1&id=s-2" });
    expect(two.resume).toEqual(held);
    await waitFor(() => expect(sent.of(two.sub)).toHaveLength(1));
    const answer = sent.of(two.sub)[0];
    if (answer?.type !== "delta") throw new Error("the resumed chunk was answered with no delta");
    expect([...(answer.items.agents?.remove ?? [])].sort()).toEqual(["s-3", "s-4", "s-5", "s-6"]);
    await waitFor(() =>
      expect(chunkRead(view.client, ["s-1", "s-2"])?.map((row) => row.session_id)).toEqual([
        "s-1",
        "s-2",
      ])
    );
    expect(reading().states).toEqual(["running", "running"]);

    // A late frame of the six's subscription changes nothing.
    await act(async () =>
      view.views.sockets.latest().receive({
        type: "delta",
        sub: six.sub,
        seq: "3",
        changed_at: null,
        items: { agents: { upsert: [], remove: ["s-1"] } },
        maps: {},
        counts: {},
        set: {},
        revs: {},
      })
    );
    expect(reading().states).toEqual(["running", "running"]);
    expect(view.fullRoute).not.toHaveBeenCalled();
    expect(view.statesRoute).not.toHaveBeenCalled();
  } finally {
    frames?.restore();
    view.end();
  }
});

// A sign-out removes every query but who is signed in (a clear removes them all): a cursor a slot
// kept goes with the read its rows are projected into, so the next reader's view starts from a
// snapshot of its own rows rather than resuming the last reader's.
test("a sign-out's removal of every query drops a kept cursor, so the next view starts from a snapshot", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    const first = view.views.agents.subscribes()[0];
    await view.show(null);
    await waitFor(() =>
      expect(view.views.sockets.latest().unsubscribes()).toContainEqual({
        type: "unsubscribe",
        sub: first.sub,
      })
    );
    act(() => {
      view.client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
    });
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(2));
    expect(view.views.agents.subscribes()[1]).not.toHaveProperty("resume");
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    expect(view.statesRoute).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

// The cache also reports the removal of a query it no longer holds, as when `gcTime` 0 collects
// the body query a render built before its observer took the one built in its place. While the
// cache holds a body under the key, the view is held, and its list stays answered.
test("a removal the cache reports for a view's query it no longer holds leaves the list answered", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(<FullReader />);
    await waitFor(() => expect(reading("full")).toMatchObject({ current: true, isPending: false }));
    const cache = view.client.getQueryCache();
    const held = cache.find({ exact: true, queryKey: ["live", "agents", "all", "seen"] });
    if (held === undefined) throw new Error("the view of every session holds no body");
    const replaced = new Query({
      client: view.client,
      options: { ...held.options, gcTime: 0 },
      queryHash: held.queryHash,
      queryKey: held.queryKey,
    });
    act(() => cache.remove(replaced));
    expect(cache.find({ exact: true, queryKey: held.queryKey })).toBe(held);
    expect(reading("full")).toMatchObject({ current: true, isPending: false });
    expect(view.views.sockets.latest().unsubscribes()).toEqual([]);
  } finally {
    view.end();
  }
});

test("a reader without seen gets state rows under the all states key", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(<FullReader seen={false} />);
    await waitFor(() => expect(reading("full").agents).toHaveLength(1));
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", all: true },
    ]);
    const rows = view.client.getQueryData<AgentsRead<AgentStateRow>>(["agent-states", "all"])?.rows;
    expect(rows?.[0].last_seen).toBeNull();
    expect(rows?.[0]).not.toHaveProperty("open_asks");
    expect(rows?.[0]).not.toHaveProperty("tmux_place");
  } finally {
    view.end();
  }
});

for (const complete of [false, true]) {
  test(`${complete ? "a complete" : "an incomplete"} view's unlisted id reads ${complete ? "not-running" : "unknown"}`, async () => {
    const view = page([session("s-1")]);
    view.views.agents.complete(complete);
    try {
      await view.show(<Reader ids={["s-1", "s-missing"]} />);
      await waitFor(() =>
        expect(reading().states).toEqual(["running", complete ? "not-running" : "unknown"])
      );
      view.views.agents.complete(!complete);
      await view.views.agents.send();
      expect(reading().states).toEqual(["running", complete ? "unknown" : "not-running"]);
    } finally {
      view.end();
    }
  });
}

// Whether an answer withheld a session belongs to the answer, not to the array of its rows: a
// writer's patch of the read, which hands it another array of rows for the same answer, leaves a
// session the view withheld unknown, never not running.
test("a session an incomplete answer withheld reads unknown through a patched copy of its rows", async () => {
  const view = page([session("s-1")]);
  view.views.agents.complete(false);
  try {
    await view.show(
      <>
        <FullReader seen={false} />
        <Reader ids={["s-1", "s-missing"]} />
      </>
    );
    await waitFor(() => expect(reading().states).toEqual(["running", "unknown"]));
    act(() => {
      view.client.setQueryData<AgentsRead<AgentStateRow>>(["agent-states", "all"], (answer) =>
        answer === undefined
          ? answer
          : { ...answer, rows: answer.rows.map((row) => ({ ...row, title: "Renamed" })) }
      );
    });
    expect(reading().titles).toEqual(["Renamed", null]);
    expect(reading().states).toEqual(["running", "unknown"]);
    expect(reading("full")).toMatchObject({ complete: false, current: false });
  } finally {
    view.end();
  }
});

// A view of every session held again over the rows its last hold left in its read: a session
// that started since is not in those rows, so until the new hold's own answer names read what the
// chunks' views last said, and the list reads pending. Its answer then names them.
test("a second hold of the view of every session names nothing from the rows its first hold left", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(
      <>
        <Reader ids={["s-1", "s-2"]} />
        <FullReader seen={false} />
      </>
    );
    await waitFor(() => expect(reading().states).toEqual(["running", "not-running"]));
    const full = view.views.agents.subscribes().find((frame) => "all" in frame.view);
    if (full === undefined) throw new Error("the view of every session was not subscribed");
    await view.show(<Reader ids={["s-1", "s-2"]} />);
    await waitFor(() =>
      expect(view.views.sockets.latest().unsubscribes()).toContainEqual({
        type: "unsubscribe",
        sub: full.sub,
      })
    );
    await waitFor(() =>
      expect(view.client.getQueryState(["live", "agents", "all"])).toBeUndefined()
    );
    // s-2 starts: the chunks' view, held again, says so.
    await view.views.agents.send([session("s-1"), session("s-2")]);
    await waitFor(() => expect(reading().states).toEqual(["running", "running"]));

    view.views.agents.hold();
    // A reader under a hold is drawn beside them, and drawn again while the new hold has no
    // answer: it too reads what the chunks' views last said, never the first hold's rows.
    const again = () => (
      <>
        <Reader ids={["s-1", "s-2"]} />
        <FullReader seen={false} />
        <ReferenceReadsHeld.Provider value={true}>
          <Reader name="far" ids={["s-1", "s-2"]} />
        </ReferenceReadsHeld.Provider>
      </>
    );
    await view.show(again());
    await waitFor(() =>
      expect(view.views.agents.subscribes().filter((frame) => "all" in frame.view)).toHaveLength(2)
    );
    await view.show(again());
    expect(reading().states).toEqual(["running", "running"]);
    expect(reading("far").states).toEqual(["running", "running"]);
    expect(reading("full")).toMatchObject({ current: false, isPending: true });

    await view.views.agents.release();
    await waitFor(() => expect(reading("full")).toMatchObject({ current: true, isPending: false }));
    expect(reading("full").agents).toHaveLength(2);
    expect(reading().states).toEqual(["running", "running"]);
    // Names read the view of every session now: s-2 ends, and only that view says so.
    await view.views.agents.send([session("s-1")]);
    await waitFor(() => expect(reading().states).toEqual(["running", "not-running"]));
    // Drawn again, the held reader reads the new hold's answer.
    await view.show(again());
    expect(reading("far").states).toEqual(["running", "not-running"]);
  } finally {
    view.end();
  }
});

// Dispatch cuts the view of every session at its bound (5,000 rows; 2 here), and its `total`
// counts the sessions past the cut: one of those is unknown, never not running, although the
// access rule withheld no session, while the rows the view holds keep their seen times.
test("a session past the bound of the view of every session reads unknown until the view holds every session", async () => {
  const view = page([session("s-1"), session("s-2"), session("s-3")]);
  view.views.agents.bound(2);
  try {
    await view.show(
      <>
        <FullReader />
        <Reader ids={["s-1", "s-3", "s-missing"]} />
      </>
    );
    await waitFor(() => expect(reading().states).toEqual(["running", "unknown", "unknown"]));
    expect(reading("full")).toMatchObject({ complete: false, current: false, isError: false });
    const held: Agent[] = reading("full").agents;
    expect(held.map((row) => [row.session_id, row.last_seen])).toEqual([
      ["s-1", NOW - 180_000],
      ["s-2", NOW - 180_000],
    ]);
    view.views.agents.bound(Number.POSITIVE_INFINITY);
    await view.views.agents.send();
    await waitFor(() => expect(reading().states).toEqual(["running", "running", "not-running"]));
    expect(reading("full")).toMatchObject({ complete: true, current: true });
  } finally {
    view.end();
  }
});

test("a listener refilling keeps titles and rows, makes states unknown and sets the refilling flag", async () => {
  const view = page([session("s-1")]);
  try {
    await view.show(
      <>
        <Reader ids={["s-1"]} />
        <FullReader />
      </>
    );
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    view.views.agents.listener("refilling");
    await view.views.agents.send();
    await waitFor(() => expect(reading().refilling).toBe(true));
    expect(reading().states).toEqual(["unknown"]);
    expect(reading().titles).toEqual(["Title of s-1"]);
    expect(reading("full").agents).toHaveLength(1);
    expect(reading("full").refilling).toBe(true);
    await view.show(
      <>
        <Reader ids={["s-1"]} />
        <Reader name="late" ids={["s-1"]} />
        <FullReader />
      </>
    );
    expect(reading("late").refilling).toBe(true);
    view.views.agents.listener("answered");
    await view.views.agents.send();
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    await waitFor(() => expect(reading("full").refilling).toBe(false));
  } finally {
    view.end();
  }
});

/** Refuses the page's latest agents subscription on its current socket, as a process of an older
 *  build that does not serve the kind refuses it (`INVALID_FRAME`). */
async function refuseAgents({ agents, sockets }: ServedListViews): Promise<void> {
  const latest = agents.subscribes().at(-1);
  if (latest === undefined) throw new Error("no agents subscription was sent");
  await act(async () =>
    sockets.latest().receive({
      type: "error",
      sub: latest.sub,
      code: "INVALID_FRAME",
      message: "view kind agents is unknown",
    })
  );
}

/** The page's socket is lost (1006), as a network drop loses it: the page reconnects through its
 *  backoff, and the next socket sends every view the page holds again. */
async function loseSocket({ sockets }: ServedListViews): Promise<void> {
  await act(async () => sockets.latest().drop(1006));
}

test("an INVALID_FRAME refusal reads the scoped route once for a run of refusals, and again after an accepted frame", async () => {
  // Each reconnect waits the least of its draw: none for the first, 1 s for the next.
  const random = spyOn(Math, "random").mockReturnValue(0);
  const view = page([session("s-1")]);
  view.views.agents.hold();
  const row: AgentStateRow = { ...session("s-1"), last_seen: null, state: "live" };
  view.statesRoute.mockResolvedValue([row]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(1));
    await refuseAgents(view.views);
    // The route's rows land in the chunk's read, which fails with the refusal: the name draws the
    // route's title, and its state is unknown, since those rows are not current.
    await waitFor(() =>
      expect(reading()).toMatchObject({
        states: ["unknown"],
        titles: ["Title of s-1"],
        error: true,
      })
    );
    expect(view.statesRoute.mock.calls).toEqual([[["s-1"], []]]);

    // The socket is lost; the next one reaches another process of the older build: the same run.
    await loseSocket(view.views);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(2));
    await refuseAgents(view.views);
    await loseSocket(view.views);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(3));
    expect(view.statesRoute, "route reads in one run of refusals").toHaveBeenCalledTimes(1);

    // This process serves the view: its snapshot ends the run, and a refusal after it is the
    // first of another.
    await view.views.agents.release();
    await waitFor(() => expect(reading().states).toEqual(["running"]));
    await refuseAgents(view.views);
    await waitFor(() =>
      expect(view.statesRoute, "route reads in two runs of refusals").toHaveBeenCalledTimes(2)
    );
    expect(view.fullRoute).not.toHaveBeenCalled();
  } finally {
    random.mockRestore();
    view.end();
  }
});

// A name the view answered keeps a title through a refusal of that view on a later socket: the
// title of the route read in the view's place, which lists the session as renamed since, with its
// state unknown, since those rows are not current.
test("a name keeps a title through a refusal: the route's, its state unknown", async () => {
  // The lost socket reconnects at the least of its draw: at once.
  const random = spyOn(Math, "random").mockReturnValue(0);
  const view = page([session("s-1", { title: "Planner" })]);
  view.statesRoute.mockResolvedValue([
    { ...session("s-1", { title: "Planner, renamed" }), last_seen: null, state: "live" },
  ]);
  try {
    await view.show(<Reader ids={["s-1"]} />);
    await waitFor(() =>
      expect(reading()).toMatchObject({ states: ["running"], titles: ["Planner"], error: false })
    );

    // The socket is lost, and the next one reaches a process of an older build, which refuses
    // the view's resume.
    view.views.agents.hold();
    await loseSocket(view.views);
    await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(2));
    await refuseAgents(view.views);
    await waitFor(() =>
      expect(reading()).toMatchObject({
        states: ["unknown"],
        titles: ["Planner, renamed"],
        error: true,
      })
    );
    expect(view.statesRoute, "route reads after the refusal").toHaveBeenCalledTimes(1);
  } finally {
    random.mockRestore();
    view.end();
  }
});

// The route read in a refused view's place says nothing of who is absent: a session it does not
// list may have ended, or not, and nothing current says which. So that session reads unknown, not
// not-running, until a frame of the view says it is absent. Refused at its first load, or after the
// view served an answer listing both sessions.
for (const served of [false, true]) {
  test(`a refusal ${served ? "after a served answer" : "of the first load"} makes no session absent that the route does not list, until a frame says so`, async () => {
    // Each reconnect waits the least of its draw: none for the first, 1 s for the next.
    const random = spyOn(Math, "random").mockReturnValue(0);
    const view = page(served ? [session("s-1"), session("t-1")] : [session("s-1")]);
    view.statesRoute.mockResolvedValue([{ ...session("s-1"), last_seen: null, state: "live" }]);
    try {
      if (served) {
        await view.show(<Reader ids={["s-1", "t-1"]} />);
        await waitFor(() =>
          expect(reading()).toMatchObject({
            states: ["running", "running"],
            absent: [false, false],
          })
        );
        // The socket is lost, and the next one reaches a process of an older build.
        view.views.agents.hold();
        await loseSocket(view.views);
        await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(2));
      } else {
        view.views.agents.hold();
        await view.show(<Reader ids={["s-1", "t-1"]} />);
        await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(1));
      }
      await refuseAgents(view.views);
      await waitFor(() =>
        expect(reading()).toMatchObject({
          states: ["unknown", "unknown"],
          absent: [false, false],
          error: true,
        })
      );
      expect(view.statesRoute, "route reads after the refusal").toHaveBeenCalledTimes(1);

      // The next socket's process serves the view, which lists s-1 alone: t-1 is absent.
      view.views.agents.serve([session("s-1")]);
      await loseSocket(view.views);
      await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(served ? 3 : 2));
      await view.views.agents.release();
      await waitFor(() =>
        expect(reading()).toMatchObject({
          states: ["running", "not-running"],
          absent: [false, true],
          error: false,
        })
      );
    } finally {
      random.mockRestore();
      view.end();
    }
  });
}

for (const seen of [false, true]) {
  test(`an INVALID_FRAME refusal of the view of every session${seen ? " with seen" : ""} reads GET /api/v1/agents once for a run, in the view's order`, async () => {
    const random = spyOn(Math, "random").mockReturnValue(0);
    const view = page();
    view.views.agents.hold();
    // The route's order: the newest seen time first.
    view.fullRoute.mockResolvedValue([
      session("s-2", { last_seen: NOW }),
      session("s-1", { last_seen: NOW - 300_000 }),
    ]);
    try {
      await view.show(<FullReader seen={seen} />);
      await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(1));
      await refuseAgents(view.views);
      await waitFor(() => expect(reading("full").agents).toHaveLength(2));
      // The full rows keep the route's order; the state rows take the view's, by session id.
      expect(reading("full").agents.map((agent: AgentStateRow) => agent.session_id)).toEqual(
        seen ? ["s-2", "s-1"] : ["s-1", "s-2"]
      );

      await loseSocket(view.views);
      await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(2));
      await refuseAgents(view.views);
      await loseSocket(view.views);
      await waitFor(() => expect(view.views.agents.subscribes()).toHaveLength(3));
      expect(view.fullRoute, "route reads in one run of refusals").toHaveBeenCalledTimes(1);
      expect(view.statesRoute).not.toHaveBeenCalled();
    } finally {
      random.mockRestore();
      view.end();
    }
  });
}

test("a tmux_place delta joins the full row, removes absent places, and orders rows by seen time then id", async () => {
  const place: TmuxPlace = {
    pane_id: "%1",
    pane_index: 1,
    server_pid: "1",
    session_name: "work",
    socket: "/socket",
    window_id: "@1",
    window_index: 1,
    window_name: "edit",
    zoomed: false,
  };
  const view = page([session("s-1", { tmux_place: place }), session("s-2", { last_seen: NOW })]);
  try {
    await view.show(<FullReader />);
    await waitFor(() => expect(reading("full").agents).toHaveLength(2));
    expect(reading("full").agents.map((row: Agent) => row.session_id)).toEqual(["s-2", "s-1"]);
    expect(reading("full").agents[1].tmux_place).toEqual(place);
    expect(reading("full").agents[0]).not.toHaveProperty("tmux_place");
    await view.views.agents.send([
      session("s-1", { last_seen: NOW }),
      session("s-2", { last_seen: NOW, tmux_place: { ...place, pane_id: "%2" } }),
    ]);
    expect(reading("full").agents.map((row: Agent) => row.session_id)).toEqual(["s-1", "s-2"]);
    expect(reading("full").agents[0]).not.toHaveProperty("tmux_place");
    expect(reading("full").agents[1].tmux_place.pane_id).toBe("%2");
  } finally {
    view.end();
  }
});

test("a conversation reader holds its own scoped seen view", async () => {
  const view = page([session("s-1"), session("s-2")]);
  try {
    await view.show(<SeenReader />);
    await waitFor(() => expect(reading("seen").agents).toHaveLength(1));
    expect(view.views.agents.subscribes().map((frame) => frame.view)).toEqual([
      { kind: "agents", query: "id=s-1", seen: true },
    ]);
    expect(reading("seen").agents[0].last_seen).toBe(NOW - 180_000);
  } finally {
    view.end();
  }
});

// A browser check reads each list view the socket holds by its kind and scope
// (`window.__dispatchLiveViews.listViews`), so two `agents` views of one page are told apart.
test("the socket reports each agents view under its scope", async () => {
  const view = page([session("s-1"), session("s-2")]);
  try {
    await view.show(
      <>
        <SeenReader />
        <FullReader seen={false} />
      </>
    );
    await waitFor(() => expect(reading("full").agents).toHaveLength(2));
    await waitFor(() => expect(reading("seen").agents).toHaveLength(1));
    expect(window.__dispatchLiveViews?.listViews).toEqual({
      "agents all": { seq: 1, rows: 2, projected: 2 },
      "agents id=s-1 seen": { seq: 1, rows: 1, projected: 1 },
    });
  } finally {
    view.end();
    window.__dispatchLiveViews = undefined;
  }
});

// A page draws an agent's name wherever the agent wrote - two hundred of them under one long
// thread - and each name is a reader of its own session. A frame that moves one session's state
// draws that session's names again and no other name, since drawing every name at each frame
// holds the page at every change of any agent.
test("a frame that changes one session's state draws that session's readers again and no other", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const drawn: string[] = [];
  function Name({ id }: { readonly id: string }): ReactNode {
    const registry = useAgentRegistry({ sessions: [id] });
    drawn.push(`${id}:${registry.state(id)}`);
    return null;
  }
  try {
    await view.show(
      <>
        <Name id="s-1" />
        <Name id="s-2" />
      </>
    );
    await waitFor(() => expect(drawn).toContain("s-2:running"));
    expect(drawn).toContain("s-1:running");
    drawn.length = 0;
    await view.views.agents.send([session("s-1"), session("s-2", { state: "unresponsive" })]);
    await waitFor(() => expect(drawn).toContain("s-2:unresponsive"));
    expect([...new Set(drawn)]).toEqual(["s-2:unresponsive"]);
  } finally {
    view.end();
  }
});

// Every body cites sessions by their titles (`useCachedAgentText`, `useAgentText`), and a page
// draws hundreds of bodies: a frame that moves only a state leaves every title as it was and
// draws none of them again, while one that renames a session draws them with its new title.
test("a titles reader is drawn again when a title changes, never when only a state does", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const drawn: string[] = [];
  function Titles(): ReactNode {
    drawn.push(useCachedAgentText().sessionText("s-1", undefined));
    return null;
  }
  try {
    await view.show(
      <>
        <Reader name="names" ids={["s-1", "s-2"]} />
        <Titles />
      </>
    );
    await waitFor(() => expect(drawn.at(-1)).toBe("Title of s-1"));
    drawn.length = 0;
    await view.views.agents.send([session("s-1"), session("s-2", { state: "unresponsive" })]);
    await waitFor(() => expect(reading("names").states).toEqual(["running", "unresponsive"]));
    expect(drawn).toEqual([]);
    await view.views.agents.send([
      session("s-1", { title: "Renamed" }),
      session("s-2", { state: "unresponsive" }),
    ]);
    await waitFor(() => expect(drawn).toEqual(["Renamed"]));
  } finally {
    view.end();
  }
});

// Every body on a page reads agent titles, each for the agents it cites. Renaming one agent, or
// the first answer for an agent the page names now, draws again the bodies that cite that agent
// and no other, since every body drawn at once holds a long page while it draws.
test("a title change of one session draws again only the titles readers that look that session up", async () => {
  const view = page([session("s-1"), session("s-2")]);
  const drawn: string[] = [];
  function Cites({ id }: { readonly id: string }): ReactNode {
    drawn.push(useCachedAgentText().sessionText(id, undefined));
    return null;
  }
  try {
    await view.show(
      <>
        <Reader name="names" ids={["s-1", "s-2"]} />
        <Cites id="s-1" />
        <Cites id="s-2" />
      </>
    );
    await waitFor(() => expect(drawn).toContain("Title of s-2"));
    drawn.length = 0;
    await view.views.agents.send([session("s-1"), session("s-2", { title: "Renamed" })]);
    await waitFor(() => expect(drawn).toContain("Renamed"));
    expect([...new Set(drawn)]).toEqual(["Renamed"]);
  } finally {
    view.end();
  }
});
