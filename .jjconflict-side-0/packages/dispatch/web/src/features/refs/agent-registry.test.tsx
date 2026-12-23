import { expect, spyOn, test } from "bun:test";
import { onlineManager, QueryClient } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";
import { memo, type ReactNode, StrictMode, useMemo } from "react";
import { Route, Routes, useLocation } from "react-router-dom";
import { tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { NOW, page, session } from "../../__tests__/registry-page";
import { seedChunk, statesOf } from "../../__tests__/registry-states";
import { ApiError, api, createApiClient, NetworkError } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { CachedAuthor } from "../conversation/CachedAuthor";
import { actorLabelText, useAgentText, useCachedAgentText } from "./AgentName";
import {
  AGENT_REGISTRY_POLL_MS,
  CachedNaming,
  DraftNaming,
  namesValues,
  type RegistryNames,
  readAgentStates,
  useAgentRegistry,
  useAgentRows,
  useAgentStates,
} from "./agent-registry";
import { registryOf } from "./agent-registry-store";
import { mentionOptions } from "./party-options";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { roleHolders } from "./role-holders";
import { sessionMachine } from "./session-machine";

function Reader({
  name,
  roles = [],
  sessions = [],
  shown = sessions,
}: {
  readonly name: string;
  readonly roles?: readonly string[];
  readonly sessions?: readonly string[];
  /** The sessions it draws the state of, which it need not name itself. */
  readonly shown?: readonly string[];
}): ReactNode {
  const registry = useAgentRegistry({ roles, sessions });
  return (
    <p data-testid={name}>
      {shown.map((id) => `${id}:${registry.state(id)}:${registry.lastSeen(id) ?? "-"}`).join(" ")}
    </p>
  );
}

function FullReader(): ReactNode {
  useAgentRows();
  return null;
}

function Citation({
  name,
  sessions,
}: {
  readonly name: string;
  readonly sessions: readonly string[];
}): ReactNode {
  const text = useAgentText(sessions.join("\n"));
  return (
    <p data-testid={name}>{sessions.map((id) => text.author({ id, kind: "session" })).join(" ")}</p>
  );
}

function MachineReader({
  name,
  sessionId,
}: {
  readonly name: string;
  readonly sessionId: string;
}): ReactNode {
  const { agents } = useAgentStates({ sessions: [sessionId] });
  const row = agents.find((agent) => agent.session_id === sessionId);
  return <p data-testid={name}>{row === undefined ? "-" : sessionMachine(row)}</p>;
}

const text = (name: string) => screen.getByTestId(name).textContent;

test("a states reader mounts: its chunk is read once, then polled each 15 s", async () => {
  const listed = [session("s-1")];
  const view = page(() => listed);
  try {
    await view.show(<Reader name="a" sessions={["s-1"]} />);
    expect(view.reads).toEqual([{ at: expect.any(Number), roles: [], sessions: ["s-1"] }]);
    expect(text("a")).toBe("s-1:running:-");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1"]]);
    expect((view.reads[1]?.at ?? 0) - (view.reads[0]?.at ?? 0)).toBeGreaterThanOrEqual(
      AGENT_REGISTRY_POLL_MS
    );
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a second reader names another id: the chunk's request names both, sorted, and the old request is polled no more", async () => {
  const listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  try {
    await view.show(<Reader name="a" sessions={["s-1"]} />);
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Reader name="b" sessions={["s-2"]} />
      </>
    );
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1", "s-2"]]);
    expect(text("b")).toBe("s-2:running:-");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([
      ["s-1"],
      ["s-1", "s-2"],
      ["s-1", "s-2"],
    ]);
  } finally {
    view.end();
  }
});

test("a role reference names the role alone, and its holder comes from roleHolders over the chunk's rows", async () => {
  let listed = [session("s-1", { roles: ["implementer"] }), session("s-2")];
  const view = page(() => listed);
  function RoleReader(): ReactNode {
    const registry = useAgentRegistry({ roles: ["implementer"] });
    const holder = roleHolders(registry.rows ?? []).get("implementer");
    return <p data-testid="role">{holder === undefined ? "nobody" : holder.session_id}</p>;
  }
  try {
    await view.show(<RoleReader />);
    expect(view.reads).toEqual([{ at: expect.any(Number), roles: ["implementer"], sessions: [] }]);
    expect(text("role")).toBe("s-1");
    listed = [session("s-1"), session("s-2", { roles: ["implementer"] })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.roles).toEqual(["implementer"]);
    expect(view.reads.at(-1)?.sessions).toEqual([]);
    expect(text("role")).toBe("s-2");
  } finally {
    view.end();
  }
});

test("a reader unmounts: the set keeps its id until a route change", async () => {
  const listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  try {
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Reader name="b" sessions={["s-2"]} />
      </>
    );
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    const before = view.reads.length;
    await view.show(<Reader name="a" sessions={["s-1"]} />);
    expect(view.reads).toHaveLength(before);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    const polled = view.reads.length;
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Reader name="b" sessions={["s-2"]} />
      </>
    );
    expect(view.reads).toHaveLength(polled);
    expect(text("b")).toBe("s-2:running:-");
  } finally {
    view.end();
  }
});

test("the route changes: the set starts again from the names the page draws now", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  try {
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Routes>
          <Route element={<Reader name="b" sessions={["s-2"]} />} path="/issues/CORE-1" />
          <Route element={<Reader name="c" sessions={["s-3"]} />} path="/issues/CORE-2" />
        </Routes>
      </>
    );
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(text("c")).toBe("s-3:running:-");
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-3"]);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-3"]);
  } finally {
    view.end();
  }
});

test("the route changes: a text reader still naming its session keeps it in the set, so the change sends one read", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  try {
    await view.show(
      <>
        <Citation name="cite" sessions={["s-1"]} />
        <Routes>
          <Route element={<Reader name="b" sessions={["s-2"]} />} path="/issues/CORE-1" />
          <Route element={<Reader name="c" sessions={["s-3"]} />} path="/issues/CORE-2" />
        </Routes>
      </>
    );
    expect(text("cite")).toBe("Title of s-1");
    const before = view.reads.length;
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(text("c")).toBe("s-3:running:-");
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1", "s-3"]]);
  } finally {
    view.end();
  }
});

test("the route changes: the first read at the new route names no session a mounted text reader drew only at the route before", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  function RouteCitation(): ReactNode {
    const text = useAgentText("one source at every route");
    const id = useLocation().pathname === "/issues/CORE-2" ? "s-2" : "s-1";
    return <p data-testid="route-cite">{text.author({ id, kind: "session" })}</p>;
  }
  try {
    await view.show(
      <>
        <RouteCitation />
        <Routes>
          <Route element={<Reader name="b" sessions={["s-1"]} />} path="/issues/CORE-1" />
          <Route element={<Reader name="c" sessions={["s-3"]} />} path="/issues/CORE-2" />
        </Routes>
      </>
    );
    expect(text("route-cite")).toBe("Title of s-1");
    const before = view.reads.length;
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(text("route-cite")).toBe("Title of s-2");
    expect(text("c")).toBe("s-3:running:-");
    expect(view.reads.slice(before).map(({ sessions }) => [...sessions].sort())).toEqual([
      ["s-2", "s-3"],
    ]);
  } finally {
    view.end();
  }
});

test("101 ids are read in two chunks, the first of 100 and the second of one, and a 102nd id changes only the last chunk's request", async () => {
  const ids = Array.from({ length: 102 }, (_, index) => `s-${String(index).padStart(3, "0")}`);
  const listed = ids.map((id) => session(id));
  const first = ids.slice(0, 101);
  const view = page(() => listed);
  try {
    await view.show(<Reader name="all" sessions={first} shown={["s-000", "s-100"]} />);
    expect(view.reads.map(({ sessions }) => sessions.length)).toEqual([100, 1]);
    expect(view.reads[0]?.sessions).toEqual(ids.slice(0, 100));
    expect(view.reads[1]?.sessions).toEqual(["s-100"]);
    expect(text("all")).toBe("s-000:running:- s-100:running:-");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(2).map(({ sessions }) => sessions.length)).toEqual([100, 1]);
    const polled = view.reads.length;
    await view.show(
      <>
        <Reader name="all" sessions={first} shown={["s-000", "s-100"]} />
        <Reader name="last" sessions={["s-101"]} />
      </>
    );
    expect(view.reads.slice(polled).map(({ sessions }) => sessions)).toEqual([["s-100", "s-101"]]);
    expect(text("last")).toBe("s-101:running:-");
  } finally {
    view.end();
  }
});

/** A states reader that counts its draws in `draws` under `name`. Memoized, so only what it reads
 *  of the registry draws it again. */
const CountedReader = memo(function CountedReader({
  draws,
  name,
  sessions,
}: {
  readonly draws: Map<string, number>;
  readonly name: string;
  readonly sessions: readonly string[];
}): ReactNode {
  draws.set(name, (draws.get(name) ?? 0) + 1);
  useAgentRegistry({ sessions });
  return null;
});

test("a name added to the set sends the grown chunk's read and draws no reader again, of that chunk, of another or of nobody; a later reader of that chunk's view reads it as it stands now", async () => {
  const ids = Array.from({ length: 102 }, (_, index) => `s-${String(index).padStart(3, "0")}`);
  const listed = ids.map((id) => session(id));
  const view = page(() => listed);
  const draws = new Map<string, number>();
  const readers = (
    <>
      <CountedReader draws={draws} name="nobody" sessions={[]} />
      <CountedReader draws={draws} name="first chunk" sessions={ids.slice(0, 100)} />
      <CountedReader draws={draws} name="last chunk" sessions={["s-100"]} />
    </>
  );
  try {
    await view.show(
      <>
        {readers}
        {null}
      </>
    );
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([ids.slice(0, 100), ["s-100"]]);
    const before = new Map(draws);
    // The grown chunk's read stays out, so no answer to it draws a reader either.
    view.states.mockImplementationOnce(() => new Promise(() => {}));
    await view.show(
      <>
        {readers}
        <Reader name="late" sessions={["s-101"]} />
      </>
    );
    expect(view.states.mock.calls.at(-1)?.[0]).toEqual(["s-100", "s-101"]);
    expect(draws.get("nobody")).toBe(before.get("nobody"));
    expect(draws.get("first chunk")).toBe(before.get("first chunk"));
    expect(draws.get("last chunk")).toBe(before.get("last chunk"));
    // A later reader of that chunk's view reads the chunk as it stands now, not as it stood.
    expect(registryOf(view.client).page.chunksOf(namesValues({ sessions: ["s-100"] }))).toEqual([
      namesValues({ sessions: ["s-100", "s-101"] }),
    ]);
  } finally {
    view.end();
  }
});

/** The states reads a press of `names` sends on a client of its own: each chunk's query key, and
 *  the address the api client sends for it (`createApiClient` over a stubbed fetch). `held`: a
 *  route's hold keeps the page from cutting, so the press chunks its names outside the last cut. */
async function pressedChunks(names: RegistryNames, held: boolean) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const addresses: string[] = [];
  const sender = createApiClient(async (input) => {
    addresses.push(input.toString());
    return Response.json({ items: [], limit: 100, offset: 0, total: 0 });
  });
  const states = spyOn(api, "listAgentStates").mockImplementation((sessions, roles) =>
    sender.listAgentStates(sessions, roles)
  );
  const release = held ? registryOf(client).page.awaitHold() : undefined;
  try {
    await readAgentStates(client, names);
    const keys = client
      .getQueryCache()
      .findAll({ queryKey: ["agent-states"] })
      .map((query) => query.queryKey);
    return { addresses, keys };
  } finally {
    release?.();
    states.mockRestore();
    client.clear();
  }
}

test("one set of names, named in two orders, reads each chunk under one query key at one address, whether the page cut it or a press chunked it outside a held cut", async () => {
  const ids = Array.from({ length: 101 }, (_, index) => `s-${String(index).padStart(3, "0")}`);
  // Either way the first 100 sessions fill the first chunk, and s-100 and both roles the second.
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

test("a full-list reader mounts: the full list is polled, no chunk is, and every state reads from it; it unmounts: the chunks are polled again and the full list is not", async () => {
  let listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  try {
    await view.show(<Reader name="a" sessions={["s-1"]} />);
    expect(view.reads).toHaveLength(1);
    expect(text("a")).toBe("s-1:running:-");

    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <FullReader />
      </>
    );
    expect(view.fullReads).toHaveLength(1);
    expect(text("a")).toBe(`s-1:running:${NOW - 3 * 60_000}`);
    listed = [session("s-2")];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.fullReads).toHaveLength(2);
    expect(view.reads).toHaveLength(1);
    expect(text("a")).toBe("s-1:not-running:-");
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.fullReads).toHaveLength(4);
    expect(view.reads).toHaveLength(1);

    await view.show(<Reader name="a" sessions={["s-1"]} />);
    expect(view.reads).toHaveLength(2);
    expect(text("a")).toBe("s-1:not-running:-");
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(4);
    expect(view.fullReads).toHaveLength(4);
  } finally {
    view.end();
  }
});

test("text-only names resolve and refresh through scoped reads, release polling on unmount, and clear kept names on navigation", async () => {
  let listed = [session("s-1", { title: "Review bot" }), session("s-2", { title: "Planner" })];
  const view = page(() => listed);
  try {
    await view.show(<Citation name="cite" sessions={["s-1"]} />);
    expect(view.reads).toEqual([{ at: expect.any(Number), roles: [], sessions: ["s-1"] }]);
    expect(text("cite")).toBe("Review bot");
    listed = [session("s-1", { title: "Release bot" }), session("s-2", { title: "Planner" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1"]]);
    expect((view.reads[1]?.at ?? 0) - (view.reads[0]?.at ?? 0)).toBeGreaterThanOrEqual(
      AGENT_REGISTRY_POLL_MS
    );
    expect(text("cite")).toBe("Release bot");
    await view.show(null);
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(2);
    await view.show(<Citation name="other" sessions={["s-2"]} />);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1"], ["s-1", "s-2"]]);
    expect(text("other")).toBe("Planner");
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-2"]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a poll that changes only a session's machine label redraws its states reader", async () => {
  let listed = [session("s-1", { host: "example-pod-a", machine_label: "example-devpods" })];
  const view = page(() => listed);
  try {
    await view.show(<MachineReader name="machine" sessionId="s-1" />);
    expect(text("machine")).toBe("example-devpods");
    listed = [session("s-1", { host: "example-pod-a", machine_label: "example-labs" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(2);
    expect(text("machine")).toBe("example-labs");
  } finally {
    view.end();
  }
});

// A reader under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) names
// nothing and counts with no poll, so the page's reads name only what the readers outside it
// draw, and no route change waits for it. It draws what the client holds as it renders - a
// session another reader's read answered in its state, one no read answered as unknown and by no
// title - and follows no answer after. Once the hold ends it names, reads and polls as a mount
// does. While a full-list reader is open it draws the list as the client held it when it was
// drawn, through a change of the list and the full-list reader's close, until the hold ends. A
// page whose readers are all held sends no read: none at the poller's cadence, and none when the
// reader comes back to the browser tab.
test("a reader under a hold names nothing and follows no answer, and names, reads and polls as a mount does once the hold ends", async () => {
  let listed = [session("s-1"), session("s-2", { title: "Planner" }), session("s-3")];
  const view = page(() => listed);
  const near = <Reader name="near" sessions={["s-1"]} />;
  const far = (held: boolean) => (
    <ReferenceReadsHeld.Provider value={held}>
      <Reader name="far" sessions={["s-1", "s-2"]} />
      <Citation name="far-cite" sessions={["s-2"]} />
    </ReferenceReadsHeld.Provider>
  );
  try {
    await view.show(
      <>
        {near}
        <Reader name="gone" sessions={["s-3"]} />
      </>
    );
    await view.show(
      <>
        {near}
        {far(true)}
      </>
    );
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1", "s-3"]]);
    expect(text("far")).toBe("s-1:running:- s-2:unknown:-");
    expect(text("far-cite")).toBe(actorLabelText({ id: "s-2", kind: "session" }));

    listed = [session("s-2", { title: "Planner" }), session("s-3")];
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1", "s-3"], ["s-1"]]);
    expect(text("near")).toBe("s-1:not-running:-");
    expect(text("far")).toBe("s-1:running:- s-2:unknown:-");

    await view.show(
      <>
        {near}
        {far(false)}
      </>
    );
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([
      ["s-1", "s-3"],
      ["s-1"],
      ["s-1", "s-2"],
    ]);
    expect(text("far")).toBe("s-1:not-running:- s-2:running:-");
    expect(text("far-cite")).toBe("Planner");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    expect(view.fullReads).toEqual([]);

    // The full-list reader keeps its place between the others, so a show that closes it draws
    // neither of them again: the held reader is drawn again only by what it follows.
    const beside = (full: boolean, held: ReactNode) => (
      <>
        {near}
        {full ? <FullReader /> : null}
        {held}
      </>
    );
    const listedText = `s-1:running:${NOW - 3 * 60_000} s-2:running:${NOW - 3 * 60_000}`;
    listed = [session("s-1"), session("s-2", { title: "Release planner" }), session("s-3")];
    await view.show(beside(true, far(false)));
    expect(view.fullReads).toHaveLength(1);
    expect(text("far")).toBe(listedText);
    expect(text("far-cite")).toBe("Release planner");
    const heldFar = far(true);
    await view.show(beside(true, heldFar));
    listed = [session("s-2", { title: "Ship planner" }), session("s-3")];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.fullReads).toHaveLength(2);
    expect(text("near")).toBe("s-1:not-running:-");
    expect(text("far")).toBe(listedText);
    expect(text("far-cite")).toBe("Release planner");
    await view.show(beside(false, heldFar));
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    expect(text("far")).toBe(listedText);
    expect(text("far-cite")).toBe("Release planner");
    await view.show(beside(false, far(false)));
    expect(text("far")).toBe("s-1:not-running:- s-2:running:-");
    expect(text("far-cite")).toBe("Ship planner");

    const sent = view.reads.length;
    await view.show(far(true));
    expect(text("far")).toBe("s-1:not-running:- s-2:running:-");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(sent);
    setPageHidden(true);
    setPageHidden(false);
    await tick(0);
    expect(view.reads).toHaveLength(sent);
  } finally {
    view.end();
    restorePageVisibility();
  }
});

test("StrictMode text names use the full list while open, resume scoped polling after it closes, and release both mounts", async () => {
  let listed = [session("s-1", { title: "Review bot" })];
  const view = page(() => listed);
  const cited = (beside: ReactNode = null) => (
    <StrictMode>
      <Citation name="cite" sessions={["s-1"]} />
      {beside}
    </StrictMode>
  );
  try {
    await view.show(cited());
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(text("cite")).toBe("Review bot");

    await view.show(cited(<FullReader />));
    expect(view.fullReads).toHaveLength(1);
    listed = [session("s-1", { title: "Release bot" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.fullReads).toHaveLength(2);
    expect(view.reads).toHaveLength(1);
    expect(text("cite")).toBe("Release bot");

    await view.show(cited());
    expect(view.reads).toHaveLength(2);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(3);
    expect(text("cite")).toBe("Release bot");

    await view.show(null);
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(3);
    expect(view.fullReads).toHaveLength(2);
  } finally {
    view.end();
  }
});

test("cache-only text stays passive, and switching the same names between cache and live starts and stops polling", async () => {
  let listed = [session("s-1", { title: "Review bot" })];
  const view = page(() => listed);
  seedChunk(view.client, namesValues({ sessions: ["s-1"] }), [
    session("s-1", { title: "Stored review bot" }),
  ]);
  const drawing = (cache: boolean) => (
    <>
      <CachedNaming.Provider value={cache}>
        <Citation name="cite" sessions={["s-1"]} />
      </CachedNaming.Provider>
      <p data-testid="cached">
        <CachedAuthor actor={{ id: "s-1", kind: "session" }} />
      </p>
    </>
  );
  try {
    await view.show(drawing(true));
    expect(text("cite")).toBe("Stored review bot");
    expect(text("cached")).toBe("Stored review bot");
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toEqual([]);

    // No new name is pending: changing the naming mode alone must start the shared poller.
    await view.show(drawing(false));
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(text("cite")).toBe("Review bot");
    expect(text("cached")).toBe("Review bot");

    await view.show(drawing(true));
    listed = [session("s-1", { title: "Release bot" })];
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(1);
    expect(text("cached")).toBe("Review bot");

    await view.show(drawing(false));
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1"]]);
    expect(text("cite")).toBe("Release bot");
    expect(text("cached")).toBe("Release bot");
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("draft text drops its old session when replaced instead of keeping it in later scoped reads", async () => {
  const view = page(() => [session("s-1"), session("s-2"), session("s-3")]);
  try {
    await view.show(
      <DraftNaming.Provider value="s-1">
        <Citation key="first" name="draft" sessions={["s-1"]} />
      </DraftNaming.Provider>
    );
    expect(text("draft")).toBe("Title of s-1");
    await view.show(
      <DraftNaming.Provider value="s-2">
        <Citation key="second" name="draft" sessions={["s-2"]} />
      </DraftNaming.Provider>
    );
    expect(text("draft")).toBe("Title of s-2");
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-2"]]);
    await view.show(<Citation name="saved" sessions={["s-3"]} />);
    expect(text("saved")).toBe("Title of s-3");
    expect(view.reads.at(-1)?.sessions).toEqual(["s-3"]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a mounted citation replaces its session, then navigation polls only its current name", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Citation name="cite" sessions={["s-1"]} />);
    expect(text("cite")).toBe("Title of s-1");
    await view.show(<Citation name="cite" sessions={["s-2"]} />);
    expect(text("cite")).toBe("Title of s-2");
    await view.navigate("/issues/CORE-2");
    await tick(0);
    const before = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-2"]]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a mounted draft citation replaces its session without a key change", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  const draft = (sessions: readonly string[]) => (
    <DraftNaming.Provider value={JSON.stringify(sessions)}>
      <Citation name="draft" sessions={sessions} />
    </DraftNaming.Provider>
  );
  try {
    await view.show(draft(["s-1"]));
    expect(text("draft")).toBe("Title of s-1");
    await view.show(draft(["s-2"]));
    expect(text("draft")).toBe("Title of s-2");
    expect(view.reads.at(-1)?.sessions).toEqual(["s-2"]);
    const before = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-2"]]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a mounted draft releases just the removed names, and an empty draft stops polling", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  const draft = (sessions: readonly string[]) => (
    <DraftNaming.Provider value={JSON.stringify(sessions)}>
      <Citation name="draft" sessions={sessions} />
    </DraftNaming.Provider>
  );
  try {
    await view.show(draft(["s-1", "s-2"]));
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1", "s-2"]);
    await view.show(draft(["s-1"]));
    expect(text("draft")).toBe("Title of s-1");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1"]);
    await view.show(draft([]));
    expect(text("draft")).toBe("");
    const before = view.reads.length;
    await tick(2 * AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(before);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a filtered picker of 250 candidates leaves only the drawn states reader polling", async () => {
  const listed = Array.from({ length: 250 }, (_, index) => session(`s-${index + 1}`));
  const view = page(() => listed);
  function FilteredPicker(): ReactNode {
    const live = useAgentRows();
    const options = mentionOptions(live.agents, useCachedAgentText());
    return <p data-testid="pick">{options.find((option) => option.sessionId === "s-1")?.title}</p>;
  }
  try {
    await view.show(
      <>
        <Reader name="drawn" sessions={["s-1"]} />
        <FilteredPicker />
      </>
    );
    expect(text("pick")).toBe("Title of s-1");
    expect(view.fullReads).toHaveLength(1);
    await view.show(<Reader name="drawn" sessions={["s-1"]} />);
    const before = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(view.fullReads).toHaveLength(1);
  } finally {
    view.end();
  }
});

test("memoized draft text keeps its name through an unrelated render without recomputing", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  let computations = 0;
  function MemoCitation({ unrelated }: { readonly unrelated: number }): ReactNode {
    const agentText = useAgentText("s-1");
    const citation = useMemo(() => {
      computations++;
      return agentText.sessionText("s-1", undefined);
    }, [agentText]);
    return (
      <p data-testid="memo">
        {citation}:{unrelated}
      </p>
    );
  }
  const draft = (unrelated: number) => (
    <DraftNaming.Provider value="unchanged draft">
      <MemoCitation unrelated={unrelated} />
    </DraftNaming.Provider>
  );
  try {
    await view.show(draft(0));
    expect(text("memo")).toBe("Title of s-1:0");
    const beforeComputations = computations;
    await view.show(draft(1));
    expect(text("memo")).toBe("Title of s-1:1");
    expect(computations).toBe(beforeComputations);
    const before = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    await view.navigate("/issues/CORE-2");
    await tick(0);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1"]);
  } finally {
    view.end();
  }
});

test("a persistent text reader emptied in place releases its count and retains no name on the next route", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Citation name="cite" sessions={["s-1"]} />);
    expect(text("cite")).toBe("Title of s-1");
    await view.show(<Citation name="cite" sessions={[]} />);
    expect(text("cite")).toBe("");
    const before = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(before);
    await view.navigate("/issues/CORE-2");
    await tick(0);
    await view.show(
      <>
        <Citation name="cite" sessions={[]} />
        <Reader name="drawn" sessions={["s-2"]} />
      </>
    );
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-2"]);
  } finally {
    view.end();
  }
});

test("a draft naming generation does not rebuild memoized candidate labels", async () => {
  const view = page(() => [session("s-1")]);
  let computations = 0;
  function Options({ draft }: { readonly draft: string }): ReactNode {
    const live = useAgentRows();
    const { cached } = useAgentText(draft);
    const options = useMemo(() => {
      computations++;
      return mentionOptions(live.agents, cached);
    }, [cached, live.agents]);
    return <p data-testid="options">{options[0]?.title}</p>;
  }
  try {
    await view.show(<Options draft="" />);
    expect(text("options")).toBe("Title of s-1");
    const before = computations;
    await view.show(<Options draft="unrelated words" />);
    expect(computations).toBe(before);
    expect(text("options")).toBe("Title of s-1");
  } finally {
    view.end();
  }
});

test("a chunk's read fails: that chunk's states are unknown, and its failure is kept until it reads again", async () => {
  const listed = [session("s-1")];
  const view = page(() => listed);
  function Failure({ name = "failure" }: { readonly name?: string }): ReactNode {
    const registry = useAgentRegistry({ sessions: ["s-1"] });
    return (
      <p data-testid={name}>
        {registry.refilling ? "refilling" : registry.isError ? "unreachable" : "listed"}
      </p>
    );
  }
  try {
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Failure />
      </>
    );
    expect(text("a")).toBe("s-1:running:-");
    view.failWith(
      new ApiError(503, { code: "ENVOY_REFILLING", error: "The agent list is refilling." })
    );
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(text("a")).toBe("s-1:unknown:-");
    expect(text("failure")).toBe("refilling");
    const held = Promise.withResolvers<AgentStateRow[]>();
    view.states.mockImplementation(() => held.promise);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(text("a")).toBe("s-1:unknown:-");
    expect(text("failure")).toBe("refilling");
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Failure />
        <Reader name="late" sessions={["s-1"]} />
        <Failure name="late-failure" />
      </>
    );
    expect(text("late")).toBe("s-1:unknown:-");
    expect(text("late-failure")).toBe("refilling");
    await act(async () => {
      held.resolve(await statesOf(listed)(["s-1"], []));
    });
    await tick(0);
    expect(text("a")).toBe("s-1:running:-");
    expect(text("failure")).toBe("listed");
  } finally {
    view.end();
  }
});

// A failure answers for the read that failed, not for the sessions it named: a read the page sent
// before a newer one that answered the same session must not hide that answer when it fails late
// (a slow read, or one whose retry the page's growing set cancelled).
test("a chunk read that fails after a newer read answered its sessions leaves them in the newer answer's state", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  const held = Promise.withResolvers<AgentStateRow[]>();
  view.states.mockImplementationOnce(() => held.promise);
  try {
    await view.show(<Reader name="a" sessions={["s-1", "s-2"]} />);
    expect(view.states).toHaveBeenCalledTimes(1);
    // The page's set grows while the first read is out, so it cuts a new chunk and reads it.
    await view.show(
      <>
        <Reader name="a" sessions={["s-1", "s-2"]} />
        <Reader name="b" sessions={["s-3"]} />
      </>
    );
    expect(text("a")).toBe("s-1:running:- s-2:running:-");
    expect(text("b")).toBe("s-3:running:-");
    await act(async () => {
      held.reject(new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Listener unavailable." }));
    });
    await tick(0);
    expect(text("a")).toBe("s-1:running:- s-2:running:-");
    expect(text("b")).toBe("s-3:running:-");
  } finally {
    view.end();
  }
});

// An answer, like a failure, speaks for the read that was sent: a read the page sent before a
// newer one that answered the same sessions must not put back what it saw when it lands late.
test("a chunk read that answers after a newer read answered its sessions leaves them in the newer answer's state", async () => {
  const seen = NOW - 20 * 60_000;
  const before = [session("s-1"), session("s-2"), session("s-3")];
  let listed = before;
  const view = page(() => listed);
  const held = Promise.withResolvers<AgentStateRow[]>();
  view.states.mockImplementationOnce(() => held.promise);
  try {
    await view.show(<Reader name="a" sessions={["s-1", "s-2"]} />);
    expect(view.states).toHaveBeenCalledTimes(1);
    // The sessions stop answering while the first read is out, and the page's set grows, so it
    // cuts a new chunk whose read says so.
    listed = ["s-1", "s-2", "s-3"].map((id) =>
      session(id, { last_seen: seen, state: "unresponsive" })
    );
    await view.show(
      <>
        <Reader name="a" sessions={["s-1", "s-2"]} />
        <Reader name="b" sessions={["s-3"]} />
      </>
    );
    expect(text("a")).toBe(`s-1:unresponsive:${seen} s-2:unresponsive:${seen}`);
    expect(text("b")).toBe(`s-3:unresponsive:${seen}`);
    await act(async () => {
      held.resolve(await statesOf(before)(["s-1", "s-2"], []));
    });
    await tick(0);
    expect(text("a")).toBe(`s-1:unresponsive:${seen} s-2:unresponsive:${seen}`);
    expect(text("b")).toBe(`s-3:unresponsive:${seen}`);
  } finally {
    view.end();
  }
});

test("a live row's lastSeen is undefined from a chunk and the row's last_seen from the full list; an unresponsive row's is its last_seen from either", async () => {
  const seen = NOW - 20 * 60_000;
  const listed = [
    session("s-live"),
    session("s-stalled", { last_seen: seen, state: "unresponsive" }),
  ];
  const view = page(() => listed);
  try {
    await view.show(<Reader name="a" sessions={["s-live", "s-stalled"]} />);
    expect(text("a")).toBe(`s-live:running:- s-stalled:unresponsive:${seen}`);
    await view.show(
      <>
        <Reader name="a" sessions={["s-live", "s-stalled"]} />
        <FullReader />
      </>
    );
    expect(text("a")).toBe(`s-live:running:${NOW - 3 * 60_000} s-stalled:unresponsive:${seen}`);
  } finally {
    view.end();
  }
});

test("a press awaits unread parties, and leaves none of its names polling after the answer", async () => {
  const listed = [session("pressed", { roles: ["reviewer"] }), session("drawn")];
  const view = page(() => listed);
  const answer = Promise.withResolvers<AgentStateRow[]>();
  view.states.mockReturnValueOnce(answer.promise);
  try {
    let answered = false;
    const reading = readAgentStates(view.client, { roles: ["reviewer"], sessions: ["pressed"] });
    void reading.then(() => {
      answered = true;
    });
    await tick(0);
    expect(answered).toBe(false);
    expect(view.states).toHaveBeenCalledWith(["pressed"], ["reviewer"]);
    await act(async () => {
      answer.resolve(await statesOf(listed)(["pressed"], ["reviewer"]));
      expect((await reading).map((row) => row.session_id)).toEqual(["pressed"]);
    });
    await view.show(<Reader name="drawn" sessions={["drawn"]} />);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["drawn"], ["drawn"]]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a press reuses answered states and the open full list without another read", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader name="one" sessions={["s-1"]} />);
    expect((await readAgentStates(view.client, { sessions: ["s-1"] }))[0]?.session_id).toBe("s-1");
    expect(view.reads).toHaveLength(1);
    await view.show(<FullReader />);
    expect((await readAgentStates(view.client, { sessions: ["s-2"] }))[1]?.session_id).toBe("s-2");
    expect(view.fullReads).toHaveLength(1);
    expect(view.reads).toHaveLength(1);
  } finally {
    view.end();
  }
});

test("a press awaits the pending full list instead of starting a states read beside it", async () => {
  const listed = [session("s-1", { capabilities: ["aside"] })];
  const view = page(() => listed);
  const answer = Promise.withResolvers<Agent[]>();
  view.full.mockReturnValueOnce(answer.promise);
  try {
    await view.show(<FullReader />);
    let answered = false;
    const reading = readAgentStates(view.client, { sessions: ["s-1"] });
    void reading.then(() => {
      answered = true;
    });
    await tick(0);
    expect(answered).toBe(false);
    expect(view.full).toHaveBeenCalledTimes(1);
    expect(view.states).not.toHaveBeenCalled();
    await act(async () => {
      answer.resolve(listed);
      expect((await reading)[0]?.capabilities).toEqual(["aside"]);
    });
    expect(view.full).toHaveBeenCalledTimes(1);
    expect(view.states).not.toHaveBeenCalled();
  } finally {
    view.end();
  }
});

test("a press whose states read fails rejects instead of deciding from an empty list", async () => {
  const view = page(() => []);
  const failure = new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Listener unavailable." });
  view.failWith(failure);
  try {
    await act(async () => {
      await expect(readAgentStates(view.client, { roles: ["reviewer"] })).rejects.toBe(failure);
    });
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(1);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test.each(["new", "states", "full"] as const)(
  "offline, a press rejects through its %s source instead of leaving a paused read",
  async (source) => {
    const online = onlineManager.isOnline();
    const view = page(() => []);
    const failure = new NetworkError("/api/v1/agents", new TypeError("Failed to fetch"));
    view.failWith(failure);
    view.full.mockRejectedValue(failure);
    try {
      act(() => onlineManager.setOnline(false));
      if (source === "states") await view.show(<Reader name="one" sessions={["s-1"]} />);
      if (source === "full") await view.show(<FullReader />);
      let outcome: unknown = "pending";
      await act(async () => {
        void readAgentStates(view.client, { sessions: ["s-1"] }).then(
          (rows) => {
            outcome = rows;
          },
          (error: unknown) => {
            outcome = error;
          }
        );
      });
      await tick(0);
      expect(outcome).toBe(failure);
      expect(
        view.client
          .getQueryCache()
          .getAll()
          .some((query) => query.state.fetchStatus === "paused")
      ).toBe(false);
      if (source === "full") {
        expect(view.full).toHaveBeenCalled();
        expect(view.states).not.toHaveBeenCalled();
      } else {
        expect(view.states).toHaveBeenCalled();
        expect(view.full).not.toHaveBeenCalled();
      }
    } finally {
      view.end();
      onlineManager.setOnline(online);
    }
  }
);

// A page draws an agent's name wherever the agent wrote - two hundred of them under one long
// thread - and each name is a reader of its own session. A states read that moves one session's
// state draws that session's names again and no other name, since drawing every name at each
// answer holds the page at every poll.
test("a states read that changes one session's state draws that session's readers again and no other", async () => {
  let listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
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
    await tick(0);
    expect(drawn).toContain("s-2:running");
    drawn.length = 0;
    listed = [session("s-1"), session("s-2", { state: "unresponsive" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect([...new Set(drawn)]).toEqual(["s-2:unresponsive"]);
  } finally {
    view.end();
  }
});

// A card drawn again for its own reason draws every name in it again, hundreds on a long thread.
// The chunk reads' observers draw nothing themselves (`useStatesReads`): a poll that answers the
// same rows moves their queries without telling the readers, and a reader drawn again later is
// drawn that once, not a second time for the poll it was not told of.
test("a states reader drawn again after a poll that changed nothing is drawn once", async () => {
  const listed = [session("s-1")];
  const view = page(() => listed);
  let drawn = 0;
  function Name({ round }: { readonly round: number }): ReactNode {
    const registry = useAgentRegistry({ sessions: ["s-1"] });
    drawn += 1;
    return <span data-testid="name">{`${round}:${registry.state("s-1")}`}</span>;
  }
  try {
    await view.show(<Name round={0} />);
    await tick(0);
    expect(text("name")).toBe("0:running");
    const read = view.reads.length;
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.length, "the poll read the chunk again").toBe(read + 1);
    const before = drawn;
    await view.show(<Name round={1} />);
    await tick(0);
    expect(text("name")).toBe("1:running");
    expect(drawn - before).toBe(1);
  } finally {
    view.end();
  }
});

// Each card a long Conversation draws brings its agents' names into the page's set, which cuts
// the set's chunks again: every name already drawn reads its states from the same ledger entry as
// before, so the cut draws none of them again, only the reads move to the new chunk.
test("a name joining the page draws no reader of the names already in it", async () => {
  const listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  const drawn: string[] = [];
  const Name = memo(function Name({ id }: { readonly id: string }): ReactNode {
    const registry = useAgentRegistry({ sessions: [id] });
    drawn.push(`${id}:${registry.state(id)}`);
    return null;
  });
  try {
    await view.show(
      <>
        <Name id="s-1" />
        {null}
      </>
    );
    expect(drawn.at(-1)).toBe("s-1:running");
    drawn.length = 0;
    await view.show(
      <>
        <Name id="s-1" />
        <Name id="s-2" />
      </>
    );
    await tick(0);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1", "s-2"]]);
    expect(drawn.at(-1)).toBe("s-2:running");
    expect(drawn.filter((entry) => entry.startsWith("s-1"))).toEqual([]);
  } finally {
    view.end();
  }
});

// While a full-list reader is open, every state comes from the full list, so no page sends both
// reads (the module's own rule). A full-list reader drawn in the same commit as a new name counts
// itself as that commit lands, before the name's reader draws again: the name reads no chunk.
test("a new name drawn in the commit that opens the full list asks no states read", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Reader name="a" sessions={["s-1"]} />);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    await view.show(
      <>
        <Reader name="a" sessions={["s-1"]} />
        <Reader name="b" sessions={["s-2"]} />
        <FullReader />
      </>
    );
    await tick(0);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(view.fullReads.length).toBe(1);
  } finally {
    view.end();
  }
});

// Every body cites sessions by their titles (`useCachedAgentText`, `useAgentText`), and a page
// draws hundreds of bodies: a states read that moves only a state leaves every title as it was
// and draws none of them again, while one that renames a session draws them with its new title.
test("a titles reader is drawn again when a title changes, never when only a state does", async () => {
  let listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  const drawn: string[] = [];
  function Titles(): ReactNode {
    drawn.push(useCachedAgentText().sessionText("s-1", undefined));
    return null;
  }
  try {
    await view.show(
      <>
        <Reader name="names" sessions={["s-1", "s-2"]} />
        <Titles />
      </>
    );
    await tick(0);
    expect(drawn.at(-1)).toBe("Title of s-1");
    drawn.length = 0;
    listed = [session("s-1"), session("s-2", { state: "unresponsive" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(text("names")).toMatch(/^s-1:running:- s-2:unresponsive:/);
    expect(drawn).toEqual([]);
    listed = [session("s-1", { title: "Renamed" }), session("s-2", { state: "unresponsive" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(drawn).toEqual(["Renamed"]);
  } finally {
    view.end();
  }
});

// Every body on a page reads agent titles, each for the agents it cites. Renaming one agent, or the
// first states answer for an agent the page names now, draws again the bodies that cite that agent
// and no other, since every body drawn at once holds a long page while it draws.
test("a title change of one session draws again only the titles readers that look that session up", async () => {
  let listed = [session("s-1"), session("s-2")];
  const view = page(() => listed);
  const drawn: string[] = [];
  function Cites({ id }: { readonly id: string }): ReactNode {
    drawn.push(useCachedAgentText().sessionText(id, undefined));
    return null;
  }
  try {
    await view.show(
      <>
        <Reader name="names" sessions={["s-1", "s-2"]} />
        <Cites id="s-1" />
        <Cites id="s-2" />
      </>
    );
    await tick(0);
    expect(drawn).toContain("Title of s-2");
    drawn.length = 0;
    listed = [session("s-1"), session("s-2", { title: "Renamed" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect([...new Set(drawn)]).toEqual(["Renamed"]);
  } finally {
    view.end();
  }
});
