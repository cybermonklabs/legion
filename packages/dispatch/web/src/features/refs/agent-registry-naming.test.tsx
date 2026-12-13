import { expect, test } from "bun:test";
import { screen } from "@testing-library/react";
import { type ReactNode, StrictMode, useMemo } from "react";
import { Route, Routes, useLocation } from "react-router-dom";
import { tick } from "../../__tests__/fake-clock";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { NOW, page, session } from "../../__tests__/registry-page";
import { seedChunk } from "../../__tests__/registry-states";
import { CachedAuthor } from "../conversation/CachedAuthor";
import { actorLabelText, useAgentText, useCachedAgentText } from "./AgentName";
import {
  CachedNaming,
  DraftNaming,
  namesValues,
  useAgentRegistry,
  useAgentRows,
} from "./agent-registry";
import { mentionOptions } from "./party-options";
import { ReferenceReadsHeld } from "./reference-reads-held";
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

const text = (name: string) => screen.getByTestId(name).textContent;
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
test("text-only names follow scoped views, release them on unmount, and clear kept names on navigation", async () => {
  let listed = [session("s-1", { title: "Review bot" }), session("s-2", { title: "Planner" })];
  const view = page(() => listed);
  try {
    await view.show(<Citation name="cite" sessions={["s-1"]} />);
    expect(view.reads).toEqual([{ at: expect.any(Number), roles: [], sessions: ["s-1"] }]);
    expect(text("cite")).toBe("Review bot");
    listed = [session("s-1", { title: "Release bot" }), session("s-2", { title: "Planner" })];
    await tick(15_000);
    await view.send();
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"], ["s-1"]]);
    expect((view.reads[1]?.at ?? 0) - (view.reads[0]?.at ?? 0)).toBeGreaterThanOrEqual(
      15_000
    );
    expect(text("cite")).toBe("Release bot");
    await view.show(null);
    await tick(30_000);
    await view.send();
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

// A reader under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) names
// nothing and counts with no poll, so the page's reads name only what the readers outside it
// draw, and no route change waits for it. It draws what the client holds as it renders - a
// session another reader's read answered in its state, one no read answered as unknown and by no
// title - and follows no answer after. Once the hold ends it names, reads and polls as a mount
// does. While a full-list reader is open it draws the list as the client held it when it was
// drawn, through a change of the list and the full-list reader's close, until the hold ends. A
// page whose readers are all held holds no view and asks no read, even when the
// reader comes back to the browser tab.
test("a held reader names nothing and follows no answer, then names and follows live views once its hold ends", async () => {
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
    await view.send();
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
    await view.send();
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
    await view.send();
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

test("StrictMode text names use the full view while open, resume scoped views after it closes, and release both mounts", async () => {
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
    await view.send();
    expect(view.fullReads).toHaveLength(2);
    expect(view.reads).toHaveLength(1);
    expect(text("cite")).toBe("Release bot");

    await view.show(cited());
    expect(view.reads).toHaveLength(2);
    await view.send();
    expect(view.reads).toHaveLength(3);
    expect(text("cite")).toBe("Release bot");

    await view.show(null);
    await tick(30_000);
    await view.send();
    expect(view.reads).toHaveLength(3);
    expect(view.fullReads).toHaveLength(2);
  } finally {
    view.end();
  }
});

test("cache-only text stays passive, and switching the same names between cache and live starts and stops their views", async () => {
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
    await tick(30_000);
    await view.send();
    expect(view.reads).toEqual([]);

    // No new name is pending: changing the naming mode alone must hold its view.
    await view.show(drawing(false));
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    expect(text("cite")).toBe("Review bot");
    expect(text("cached")).toBe("Review bot");

    await view.show(drawing(true));
    listed = [session("s-1", { title: "Release bot" })];
    await tick(30_000);
    await view.send();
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

test("a mounted citation replaces its session, then navigation subscribes only its current name", async () => {
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<Citation name="cite" sessions={["s-1"]} />);
    expect(text("cite")).toBe("Title of s-1");
    await view.show(<Citation name="cite" sessions={["s-2"]} />);
    expect(text("cite")).toBe("Title of s-2");
    await view.navigate("/issues/CORE-2");
    await tick(0);
    const before = view.reads.length;
    await view.send();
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
    await view.send();
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-2"]]);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a mounted draft releases just the removed names, and an empty draft releases its views", async () => {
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
    await view.send();
    expect(view.reads.at(-1)?.sessions).toEqual(["s-1"]);
    await view.show(draft([]));
    expect(text("draft")).toBe("");
    const before = view.reads.length;
    await tick(30_000);
    await view.send();
    expect(view.reads).toHaveLength(before);
    expect(view.fullReads).toEqual([]);
  } finally {
    view.end();
  }
});

test("a filtered picker of 250 candidates leaves only the drawn states reader's scoped view", async () => {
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
    await view.send();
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
    await view.send();
    expect(view.reads.slice(before).map(({ sessions }) => sessions)).toEqual([["s-1"]]);
    await view.navigate("/issues/CORE-2");
    await tick(0);
    await view.send();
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
    await view.send();
    expect(view.reads).toHaveLength(before);
    await view.navigate("/issues/CORE-2");
    await tick(0);
    await view.show(
      <>
        <Citation name="cite" sessions={[]} />
        <Reader name="drawn" sessions={["s-2"]} />
      </>
    );
    await view.send();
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

