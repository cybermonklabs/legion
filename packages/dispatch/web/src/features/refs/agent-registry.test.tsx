import { expect, spyOn, test } from "bun:test";
import type { Agent, AgentStateRow } from "@legion/contracts";
import { onlineManager, QueryClient } from "@tanstack/react-query";
import { act, screen } from "@testing-library/react";
import { type ReactNode, StrictMode, useLayoutEffect } from "react";
import { Route, Routes, useLocation } from "react-router-dom";
import { tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { NOW, page, session } from "../../__tests__/registry-page";
import { seedChunk, statesOf } from "../../__tests__/registry-states";
import { ApiError, api, createApiClient, NetworkError } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { CachedAuthor } from "../conversation/CachedAuthor";
import { capabilitiesForTarget } from "../conversation/delivery";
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

function ModesReader({
  name,
  sessionId,
}: {
  readonly name: string;
  readonly sessionId: string;
}): ReactNode {
  const { agents } = useAgentStates({ sessions: [sessionId] });
  const modes = capabilitiesForTarget(`session:${sessionId}`, agents) ?? ["-"];
  return <p data-testid={name}>{[...modes].sort().join(" ") || "none"}</p>;
}

function GenerationOf({
  onDrawn,
  source,
}: {
  readonly onDrawn: (generation: unknown) => void;
  readonly source: string;
}): ReactNode {
  const text = useAgentText(source);
  useLayoutEffect(() => {
    onDrawn(text.generation);
  });
  return <p data-testid="generation">{text.author({ id: source, kind: "session" })}</p>;
}

function RegistryOf({
  onDrawn,
  sessions,
}: {
  readonly onDrawn: (registry: unknown) => void;
  readonly sessions: readonly string[];
}): ReactNode {
  const registry = useAgentRegistry({ sessions });
  useLayoutEffect(() => {
    onDrawn(registry);
  });
  return <p data-testid="registry">{sessions.map((id) => registry.state(id)).join(" ")}</p>;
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

test("under StrictMode, the route change starts the set again once, from the names the page draws now", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed, { strict: true });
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
    const before = view.reads.length;
    await view.navigate("/issues/CORE-2");
    await tick(0);
    expect(text("c")).toBe("s-3:running:-");
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([
      ["s-1", "s-3"],
      ["s-1", "s-3"],
    ]);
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

async function openRecordAndGoBack(
  search: string,
  parent?: string | null
): Promise<{
  readonly closed: readonly string[] | undefined;
  readonly opened: readonly string[] | undefined;
  readonly otherIssue: readonly string[] | undefined;
  readonly redrawnOnClose: boolean;
  readonly redrawnOnOtherIssue: boolean;
}> {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  act(() => {
    for (const key of parent === undefined ? [] : ["CORE-1", "CORE-2"]) {
      view.client.setQueryData(issueQuery(key).queryKey, { closed_at: null, key, parent } as never);
    }
  });
  let drawn = 0;
  const countDrawn = () => {
    drawn += 1;
  };
  function CountedCitation(): ReactNode {
    const text = useAgentText("one source on every Threads address");
    useLayoutEffect(() => {
      countDrawn();
    });
    return <p data-testid="counted">{text.author({ id: "s-1", kind: "session" })}</p>;
  }
  try {
    await view.show(
      <>
        <CountedCitation />
        <Routes>
          <Route
            element={<Reader name="b" sessions={["s-2"]} />}
            path="/issues/CORE-1/threads/:record"
          />
          <Route element={<Reader name="c" sessions={["s-3"]} />} path="/issues/CORE-2/threads" />
        </Routes>
      </>
    );
    await view.navigate(`/issues/CORE-1/threads${search}`);
    await tick(0);
    expect(text("counted")).toBe("Title of s-1");
    const before = drawn;
    await view.navigate(`/issues/CORE-1/threads/0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5b${search}`);
    await tick(0);
    expect(text("b")).toBe("s-2:running:-");
    const opened = view.reads.at(-1)?.sessions;
    const openedReads = view.reads.length;
    await view.navigate(`/issues/CORE-1/threads${search}`);
    await tick(0);
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.length, "no poll ran after the record closed").toBeGreaterThan(openedReads);
    const closed = view.reads.at(-1)?.sessions;
    const redrawnOnClose = drawn > before;
    await view.navigate(`/issues/CORE-2/threads${search}`);
    await tick(0);
    expect(text("c")).toBe("s-3:running:-");
    return {
      closed,
      opened,
      otherIssue: view.reads.at(-1)?.sessions,
      redrawnOnClose,
      redrawnOnOtherIssue: drawn > before,
    };
  } finally {
    view.end();
  }
}

for (const [where, search, parent] of [
  ["an issue with no parent, whose tree the rule draws", "", null],
  ["a child issue behind ?threads=1", "?threads=1", "CORE-0"],
  ["an issue whose read has not answered", "", undefined],
] as const) {
  test(`in the Threads tab of ${where}, opening a thread's record and going back to the list keeps the set and draws no text reader again, while another issue's Threads tab starts the set again`, async () => {
    const seen = await openRecordAndGoBack(search, parent);
    expect(seen.opened, "the record's name did not join the set").toEqual(["s-1", "s-2"]);
    expect(seen.closed, "closing the record dropped its name").toEqual(["s-1", "s-2"]);
    expect(seen.redrawnOnClose, "a record's address drew the text reader again").toBe(false);
    expect(seen.redrawnOnOtherIssue, "another issue's Threads tab kept the set").toBe(true);
    expect(seen.otherIssue).toEqual(["s-1", "s-3"]);
  });
}

test("on a child issue with no Threads tab, a record's address under /threads is its own page: going back to the list starts the set again", async () => {
  const seen = await openRecordAndGoBack("", "CORE-0");
  expect(seen.opened).toEqual(["s-1", "s-2"]);
  expect(seen.closed, "the list kept the record's name").toEqual(["s-1"]);
  expect(seen.otherIssue).toEqual(["s-1", "s-3"]);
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

// If this test fails because it is brittle, delete it.
test("one set of names, named in two orders, reads each chunk under one query key at one address, whether the page cut it or a press chunked it outside a held cut", async () => {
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

test("a poll that changes only whether the listener knows a session by its record alone redraws its states reader", async () => {
  let listed = [session("s-1", { capabilities: [], state: "unresponsive" })];
  const view = page(() => listed);
  try {
    await view.show(<ModesReader name="modes" sessionId="s-1" />);
    expect(text("modes")).toBe("none");
    listed = [session("s-1", { capabilities: [], from_record: true, state: "unresponsive" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toHaveLength(2);
    expect(text("modes")).toBe("aside btw steer");
  } finally {
    view.end();
  }
});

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

test("a text drawn again from the same source keeps its naming generation, and a new source starts another", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  const seen: unknown[] = [];
  const drawn = (generation: unknown) => {
    seen.push(generation);
  };
  try {
    await view.show(<GenerationOf onDrawn={drawn} source="s-1" />);
    await view.show(<GenerationOf onDrawn={drawn} source="s-1" />);
    expect(text("generation")).toBe("Title of s-1");
    expect(seen.length, "the second drawing ran no layout effect").toBeGreaterThan(1);
    expect(new Set(seen).size, "an equal source started a new generation").toBe(1);
    await view.show(<GenerationOf onDrawn={drawn} source="s-2" />);
    expect(text("generation")).toBe("Title of s-2");
    expect(new Set(seen).size, "a new source kept the old generation").toBe(2);
  } finally {
    view.end();
  }
});

test("a reader drawn again with equal names keeps its registry and reads nothing, and a new name reads again", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  const seen: unknown[] = [];
  const drawn = (registry: unknown) => {
    seen.push(registry);
  };
  try {
    await view.show(<RegistryOf onDrawn={drawn} sessions={["s-1"]} />);
    expect(text("registry")).toBe("running");
    const settled = seen.at(-1);
    const drawings = seen.length;
    await view.show(<RegistryOf onDrawn={drawn} sessions={["s-1"]} />);
    expect(seen.length, "the second drawing ran no layout effect").toBeGreaterThan(drawings);
    expect(seen.at(-1), "equal names gave a new registry").toBe(settled);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    await view.show(<RegistryOf onDrawn={drawn} sessions={["s-1", "s-2"]} />);
    expect(text("registry")).toBe("running running");
    expect(seen.at(-1)).not.toBe(settled);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1", "s-2"]]);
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

test("a chunk read that fails after a newer read answered its sessions leaves them in the newer answer's state", async () => {
  const listed = [session("s-1"), session("s-2"), session("s-3")];
  const view = page(() => listed);
  const held = Promise.withResolvers<AgentStateRow[]>();
  view.states.mockImplementationOnce(() => held.promise);
  try {
    await view.show(<Reader name="a" sessions={["s-1", "s-2"]} />);
    expect(view.states).toHaveBeenCalledTimes(1);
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
