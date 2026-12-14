import { expect, test } from "bun:test";
import { hashKey, onlineManager, type QueryKey } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { tick } from "../../__tests__/fake-clock";
import type { ServedListViews } from "../../__tests__/live-socket-harness";
import { NOW, page, session } from "../../__tests__/registry-page";
import { stateRow } from "../../__tests__/registry-states";
import { ApiError } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import {
  type AgentRow,
  type AgentsRead,
  agentStatesQuery,
  namesValues,
  type RegistryNames,
  readAgentStates,
  registryOf,
  useAgentRegistry,
  useAgentRows,
} from "./agent-registry";

function Reader({ sessions }: { sessions: readonly string[] }): ReactNode {
  const registry = useAgentRegistry({ sessions });
  return (
    <p data-testid="states">
      {sessions
        .map((id) => `${id}:${registry.state(id)}:${registry.lastSeen(id) ?? "-"}`)
        .join(" ")}
    </p>
  );
}

function FullReader(): null {
  useAgentRows();
  return null;
}

async function pressedChunks(names: RegistryNames, held: boolean) {
  const view = page(() => []);
  const release = held ? registryOf(view.client).page.awaitHold() : undefined;
  try {
    await act(async () => {
      const pending = readAgentStates(view.client, names);
      await tick(0);
      await pending;
    });
    expect(view.states).not.toHaveBeenCalled();
    expect(view.full).not.toHaveBeenCalled();
    return {
      keys: view.client
        .getQueryCache()
        .findAll({ queryKey: ["agent-states"] })
        .map((query) => query.queryKey),
      addresses: view.views.agents
        .subscribes()
        .map(({ view }) => ("query" in view ? view.query : "all")),
    };
  } finally {
    release?.();
    view.end();
  }
}

test("one set of names in either order has one chunk query key and subscription query, including names outside a held cut", async () => {
  const ids = Array.from({ length: 101 }, (_, index) => `s-${String(index).padStart(3, "0")}`);
  const oneWay = { roles: ["reviewer", "implementer"], sessions: ids };
  const otherWay = {
    roles: ["implementer", "reviewer"],
    sessions: [...ids.slice(0, 100).reverse(), ...ids.slice(100)],
  };
  const cut = await pressedChunks(oneWay, false);
  expect(cut.keys).toHaveLength(2);
  expect(cut.addresses).toHaveLength(2);
  expect(await pressedChunks(otherWay, false)).toEqual(cut);
  const outside = await pressedChunks(oneWay, true);
  expect(outside.keys).toHaveLength(2);
  expect(outside.addresses).toHaveLength(2);
  expect(await pressedChunks(otherWay, true)).toEqual(outside);
});

test("a 102nd name changes only the second scoped chunk, keeping the sorted first 100 names", async () => {
  const ids = Array.from({ length: 102 }, (_, index) => `s-${String(index).padStart(3, "0")}`);
  const view = page(() => ids.map((id) => session(id)));
  try {
    await view.show(<Reader sessions={ids.slice(0, 101)} />);
    expect(view.reads.map(({ sessions }) => sessions.length)).toEqual([100, 1]);
    expect(view.reads[0]?.sessions).toEqual(ids.slice(0, 100));
    expect(view.reads[1]?.sessions).toEqual(["s-100"]);
    expect(screen.getByTestId("states").textContent).toContain("s-000:running:-");
    expect(screen.getByTestId("states").textContent).toContain("s-100:running:-");
    await view.send();
    expect(view.reads.slice(2).map(({ sessions }) => sessions.length)).toEqual([100, 1]);
    const before = view.reads.length;
    await view.show(<Reader sessions={ids} />);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-100", "s-101"]]);
    expect(screen.getByTestId("states").textContent).toContain("s-101:running:-");
  } finally {
    view.end();
  }
});

for (const outcome of ["answer", "failure"] as const) {
  test(`an older chunk's late ${outcome} cannot replace the state a newer subscription settled`, async () => {
    const seen = NOW - 20 * 60_000;
    const ids = ["s-1", "s-2", "s-3"];
    const listed = ids.map((id) => session(id, { last_seen: seen, state: "unresponsive" }));
    const view = page(() => listed);
    const held = Promise.withResolvers<AgentsRead<AgentStateRow>>();
    const failure = new ApiError(503, {
      code: "ENVOY_UNAVAILABLE",
      error: "Listener unavailable.",
    });
    let old!: Promise<unknown>;
    try {
      act(() => {
        old = view.client
          .fetchQuery({
            queryKey: ["agent-states", namesValues({ sessions: ids.slice(0, 2) })],
            queryFn: () => held.promise,
            retry: false,
          })
          .catch((error: unknown) => error);
      });
      await view.show(<Reader sessions={ids} />);
      const expected = ids.map((id) => `${id}:unresponsive:${seen}`).join(" ");
      expect(screen.getByTestId("states").textContent).toBe(expected);
      await act(async () => {
        if (outcome === "failure") held.reject(failure);
        else {
          held.resolve({
            complete: true,
            rows: ids.slice(0, 2).map((id) => ({
              capabilities: ["steer"],
              dir: "/w",
              host: "host",
              last_seen: null,
              machine_id: "host",
              roles: [],
              session_id: id,
              state: "live",
              title: `Title of ${id}`,
            })),
          });
        }
        await old;
      });
      await tick(0);
      expect(screen.getByTestId("states").textContent).toBe(expected);
    } finally {
      view.end();
    }
  });
}

test("a press awaits unread parties, then releases its transient names and holds only the drawn reader's view", async () => {
  const view = page(() => [session("pressed", { roles: ["reviewer"] }), session("drawn")]);
  view.views.agents.hold();
  try {
    let answered = false;
    let pending!: Promise<readonly AgentRow[]>;
    act(() => {
      pending = readAgentStates(view.client, { roles: ["reviewer"], sessions: ["pressed"] });
      void pending.then(() => {
        answered = true;
      });
    });
    await tick(0);
    expect(answered).toBe(false);
    expect(view.views.agents.subscribes().map(({ view }) => view)).toEqual([
      { kind: "agents", query: "id=pressed&role=reviewer" },
    ]);
    await view.views.agents.release();
    await tick(0);
    await act(async () =>
      expect((await pending).map((row) => row.session_id)).toEqual(["pressed"])
    );
    await view.show(<Reader sessions={["drawn"]} />);
    await view.send();
    expect(view.reads.slice(-2).map(({ sessions }) => sessions)).toEqual([["drawn"], ["drawn"]]);
    expect(view.fullReads).toEqual([]);
    expect(view.states).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("a press reuses answered states and the open full view without another subscription or route read", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader sessions={["s-1"]} />);
    expect((await readAgentStates(view.client, { sessions: ["s-1"] }))[0]?.session_id).toBe("s-1");
    expect(view.reads).toHaveLength(1);
    await view.show(<FullReader />);
    let rows: readonly AgentRow[] = [];
    await act(async () => {
      rows = await readAgentStates(view.client, { sessions: ["s-2"] });
    });
    expect(rows[1]?.session_id).toBe("s-2");
    expect(view.fullReads).toHaveLength(1);
    expect(view.reads).toHaveLength(1);
    expect(view.full).not.toHaveBeenCalled();
    expect(view.states).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("a press awaits the pending full view instead of starting a scoped view beside it", async () => {
  const view = page(() => [session("s-1", { capabilities: ["aside"] })]);
  view.views.agents.hold();
  try {
    await view.show(<FullReader />);
    let answered = false;
    let pending!: Promise<readonly AgentRow[]>;
    act(() => {
      pending = readAgentStates(view.client, { sessions: ["s-1"] });
      void pending.then(() => {
        answered = true;
      });
    });
    await tick(0);
    expect(answered).toBe(false);
    expect(view.fullReads).toHaveLength(1);
    expect(view.reads).toEqual([]);
    await view.views.agents.release();
    await tick(0);
    await act(async () => expect((await pending)[0]?.capabilities).toEqual(["aside"]));
    expect(view.fullReads).toHaveLength(1);
    expect(view.states).not.toHaveBeenCalled();
    expect(view.full).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("a press whose scoped view reports a listener failure rejects instead of treating it as an empty roster", async () => {
  const view = page(() => []);
  view.failWith(new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Listener unavailable." }));
  try {
    await act(async () => {
      const pending = readAgentStates(view.client, { roles: ["reviewer"] });
      const rejected = expect(pending).rejects.toMatchObject({ status: 503 });
      await tick(0);
      await rejected;
    });
    expect(view.reads).toHaveLength(1);
    expect(view.fullReads).toEqual([]);
    expect(view.states).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

/** Refuses the page's latest agents subscription, as a process of an older build that does not
 *  serve the kind refuses it (`INVALID_FRAME`). */
async function refuseLatest({ agents, sockets }: ServedListViews): Promise<void> {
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

/** What a press settles with, its rows or its failure, observed from the press on. */
type Pressed = { readonly rows: readonly AgentRow[] } | { readonly error: unknown };

// A process of an older build refuses a chunk's view at its first load, and the chunk's one route
// read answers in its place (`api/live-list-projection.ts`). A press whose chunk no reader held
// before it resolves with the rows that route read brought, which stay in the chunk's read and in
// the states its names read, not current.
test("a press whose new chunk's view is refused resolves with the rows of the chunk's one route read, which its read keeps", async () => {
  const view = page(() => []);
  view.views.agents.hold();
  const routed = stateRow(session("s-1", { capabilities: ["aside"] }));
  view.states.mockResolvedValue([routed]);
  const chunk = ["session:s-1"];
  try {
    let pressed!: Promise<Pressed>;
    act(() => {
      pressed = readAgentStates(view.client, { sessions: ["s-1"] }).then(
        (rows) => ({ rows }),
        (error: unknown) => ({ error })
      );
    });
    await tick(0);
    expect(view.views.agents.subscribes().map(({ view }) => view)).toEqual([
      { kind: "agents", query: "id=s-1" },
    ]);

    await refuseLatest(view.views);
    await act(async () => expect(await pressed).toEqual({ rows: [routed] }));
    expect(view.states.mock.calls).toEqual([[["s-1"], []]]);
    expect(view.client.getQueryState(agentStatesQuery(chunk).queryKey)).toMatchObject({
      data: { complete: false, rows: [routed] },
      status: "error",
    });
    expect(registryOf(view.client).ledger.snapshot().entry("session:s-1")?.answer).toEqual({
      complete: false,
      rows: [routed],
    });
    expect(view.full).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

// A process of an older build refuses the open view of every session, and its one route read
// lands in the view's read, which fails with the refusal until the view's next frame. A press
// answers from the rows that route read brought, and asks neither the view nor the route again.
test("a press while a refusal of the open full view stands answers from the rows of its one route read, and reads nothing again", async () => {
  const listed = [session("s-1", { capabilities: ["aside"] })];
  const view = page(() => listed);
  view.views.agents.hold();
  view.full.mockResolvedValue(listed);
  try {
    await view.show(<FullReader />);
    await refuseLatest(view.views);
    await tick(0);
    const refused = view.client.getQueryState(["agents"]);
    expect(refused).toMatchObject({ fetchStatus: "idle", status: "error" });

    let pressed!: Promise<Pressed>;
    act(() => {
      pressed = readAgentStates(view.client, { sessions: ["s-1"] }).then(
        (rows) => ({ rows }),
        (error: unknown) => ({ error })
      );
    });
    await act(async () =>
      expect(await pressed).toMatchObject({
        rows: [{ capabilities: ["aside"], session_id: "s-1" }],
      })
    );
    expect(view.client.getQueryState(["agents"])?.errorUpdateCount).toBe(refused?.errorUpdateCount);
    expect(view.full).toHaveBeenCalledTimes(1);
    expect(view.views.agents.subscribes()).toHaveLength(1);
    expect(view.states).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

// A view let go and held again while its refusal's route read is out, and refused again, is a new
// hold: the rows that earlier read brings never answer it. A press made once they have come, while
// the new hold's own route read is out, answers with the rows of that read.
test("a press between the route reads of a full view refused, held again and refused again answers with the new hold's rows, never the earlier one's", async () => {
  const view = page(() => []);
  view.views.agents.hold();
  const earlier = Promise.withResolvers<Agent[]>();
  const later = Promise.withResolvers<Agent[]>();
  view.full.mockReturnValueOnce(earlier.promise).mockReturnValueOnce(later.promise);
  try {
    await view.show(<FullReader />);
    await refuseLatest(view.views);
    await tick(0);
    expect(view.full, "route reads of the first refusal").toHaveBeenCalledTimes(1);
    await view.show(null);
    await view.show(<FullReader />);
    await refuseLatest(view.views);
    await act(async () => earlier.resolve([session("s-1", { title: "Before" })]));
    await tick(0);

    let pressed!: Promise<Pressed>;
    act(() => {
      pressed = readAgentStates(view.client, { sessions: ["s-1"] }).then(
        (rows) => ({ rows }),
        (error: unknown) => ({ error })
      );
    });
    await tick(0);
    await act(async () => later.resolve([session("s-1", { title: "After" })]));
    await act(async () =>
      expect(await pressed).toMatchObject({ rows: [{ session_id: "s-1", title: "After" }] })
    );
    expect(view.full).toHaveBeenCalledTimes(2);
    expect(view.views.agents.subscribes()).toHaveLength(2);
  } finally {
    view.end();
  }
});

test.each(["new", "states", "full"] as const)(
  "offline, a press rejects through its %s live source instead of leaving a paused preparation",
  async (source) => {
    const online = onlineManager.isOnline();
    const view = page(() => []);
    view.views.agents.hold();
    const chunk = namesValues({ sessions: ["s-1"] });
    // Offline, TanStack holds every read's first load until the network returns, a mounted
    // reader's view and the read it lands in among them, so that view subscribes nothing yet. The
    // press must reject rather than wait on its source's paused read, and pause no read of its own.
    const sources: Record<typeof source, readonly QueryKey[]> = {
      new: [],
      states: [
        ["live", "agents", chunk],
        ["agent-states", chunk],
      ],
      full: [["live", "agents", "all", "seen"], ["agents"]],
    };
    const sourceReads = sources[source].map(hashKey).sort();
    const paused = () =>
      view.client
        .getQueryCache()
        .getAll()
        .filter((query) => query.state.fetchStatus === "paused")
        .map((query) => query.queryHash)
        .sort();
    try {
      act(() => onlineManager.setOnline(false));
      if (source === "states") await view.show(<Reader sessions={["s-1"]} />);
      if (source === "full") await view.show(<FullReader />);
      expect(paused()).toEqual(sourceReads);
      await act(async () => {
        await expect(readAgentStates(view.client, { sessions: ["s-1"] })).rejects.toMatchObject({
          name: "NetworkError",
        });
      });
      expect(paused()).toEqual(sourceReads);
      expect(view.states).not.toHaveBeenCalled();
      expect(view.full).not.toHaveBeenCalled();
      expect(view.views.agents.subscribes()).toEqual([]);
    } finally {
      view.end();
      onlineManager.setOnline(online);
    }
  }
);
