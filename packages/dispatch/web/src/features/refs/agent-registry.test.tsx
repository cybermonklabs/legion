import { expect, jest, spyOn, test } from "bun:test";
import {
  environmentManager,
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, StrictMode, useMemo } from "react";
import {
  MemoryRouter,
  type NavigateFunction,
  Route,
  Routes,
  useLocation,
  useNavigate,
} from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { seedChunk, statesOf } from "../../__tests__/registry-states";
import { ApiError, api, NetworkError } from "../../api/client";
import type { Agent, AgentStateRow } from "../../api/types";
import { CachedAuthor } from "../conversation/CachedAuthor";
import { type LineNames, referenceStandIns, useIssueNames } from "../issue-page/one-line";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import { useAgentText, useCachedAgentText } from "./AgentName";
import {
  AGENT_REGISTRY_POLL_MS,
  AgentRegistryPoller,
  CachedNaming,
  DraftNaming,
  namesValues,
  readAgentStates,
  useAgentRegistry,
  useAgentRows,
} from "./agent-registry";
import { mentionOptions } from "./party-options";
import { ReferenceNamesProvider } from "./reference-names";
import { roleHolders } from "./role-holders";

// The preload imports TanStack before happy-dom, so TanStack defaults to server mode and schedules
// no poll. These rows need browser mode and a fake clock to exercise the poller's interval.

const NOW = Date.parse("2026-12-06T12:00:00Z");

function session(sessionId: string, overrides: Partial<Agent> = {}): Agent {
  return {
    capabilities: ["steer"],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: NOW - 3 * 60_000,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title: `Title of ${sessionId}`,
    ...overrides,
  };
}

interface StatesRead {
  readonly at: number;
  readonly roles: readonly string[];
  readonly sessions: readonly string[];
}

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

let navigateTo: NavigateFunction | undefined;
function Navigator(): ReactNode {
  navigateTo = useNavigate();
  return null;
}

function page(listed: () => readonly Agent[]) {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  jest.setSystemTime(NOW);
  const reads: StatesRead[] = [];
  let failure: Error | undefined;
  const answer = statesOf(listed);
  const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    reads.push({ at: Date.now() - NOW, roles: [...roles], sessions: [...sessions] });
    if (failure !== undefined) throw failure;
    return answer(sessions, roles);
  });
  const fullReads: number[] = [];
  const full = spyOn(api, "listAgents").mockImplementation(async () => {
    fullReads.push(Date.now() - NOW);
    return [...listed()];
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (children: ReactNode) => (
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={client}>
        <Navigator />
        <AgentRegistryPoller />
        {children}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(null));
  return {
    client,
    failWith(error: Error | undefined) {
      failure = error;
    },
    full,
    fullReads,
    reads,
    states,
    async show(children: ReactNode) {
      view.rerender(tree(children));
      await tick(0);
    },
    end() {
      view.unmount();
      realClock();
      environmentManager.setIsServer(() => wasServer);
      states.mockRestore();
      full.mockRestore();
      client.clear();
      navigateTo = undefined;
    },
  };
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

test("a second reader names another id: the chunk's request names both, the first id first, and the old request is polled no more", async () => {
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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

/** A comment of the issue `CORE-1` the session `s-1` wrote. */
const CITED = "dispatch://CORE-1/comment/c-1";

/** `CITED` as the page's batched read publishes it, by its author (`ReferenceNameReading.cited`). */
const CITED_BY_S1 = publishedNames(new Map([[CITED, ""]]), {
  cited: new Map([[CITED, { author: { id: "s-1", kind: "session" } }]]),
});

/** `children` under the page's names store, with `CITED_BY_S1` published. */
function CitedPage({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <ReferenceNamesProvider>
      <Publisher published={CITED_BY_S1} />
      {children}
    </ReferenceNamesProvider>
  );
}

test("the route changes inside the issue page: a line kept on the page's names names its cited author again, so the next poll reads that session and its rename reaches the line", async () => {
  let listed = [session("s-1", { title: "Reviewer" })];
  const view = page(() => listed);
  // A line drawn once for the page's names and kept while they stand, as the Contents pane keeps
  // its rows (`IssueContents.tsx`), so only a new `LineNames` calls `author` again.
  function KeptLine({ lineNames }: { readonly lineNames: LineNames }): ReactNode {
    const line = useMemo(() => {
      const references = referenceStandIns(lineNames);
      return references.named(references.standIn(`See ${CITED}.`));
    }, [lineNames]);
    return <p data-testid="line">{line}</p>;
  }
  function IssueLines(): ReactNode {
    return <KeptLine lineNames={useIssueNames("CORE-1")} />;
  }
  try {
    await view.show(
      <CitedPage>
        <IssueLines />
      </CitedPage>
    );
    expect(text("line")).toBe("See CORE-1 · comment by Reviewer.");
    await act(async () => {
      await navigateTo?.("/issues/CORE-1/asks/a-1");
    });
    await tick(0);
    const before = view.reads.length;
    listed = [session("s-1", { title: "Release bot" })];
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(text("line")).toBe("See CORE-1 · comment by Release bot.");
  } finally {
    view.end();
  }
});

test("the page's names read where no line is drawn, as a closed reference list reads them, name no cited author for the states read, before or after a route change", async () => {
  const view = page(() => [session("s-1")]);
  function ClosedList(): ReactNode {
    useIssueNames("CORE-1");
    return null;
  }
  try {
    await view.show(
      <CitedPage>
        <ClosedList />
      </CitedPage>
    );
    await act(async () => {
      await navigateTo?.("/issues/CORE-1/asks/a-1");
    });
    await tick(AGENT_REGISTRY_POLL_MS);
    expect(view.reads).toEqual([]);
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
    await tick(0);
    expect(view.reads.at(-1)?.sessions).toEqual(["s-2"]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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
    await act(async () => {
      await navigateTo?.("/issues/CORE-2");
    });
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
