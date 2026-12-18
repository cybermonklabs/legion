import { expect, jest, spyOn, test } from "bun:test";
import { environmentManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { Fragment, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { seedChunk, statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import type { Actor, Agent, AgentStateRow } from "../../api/types";
import { liveDotBg, offlineDotBorder, unknownDotBorder } from "../../theme/shell-classes";
import {
  AgentName,
  AskResolutionLine,
  actorLabelText,
  askResolutionParts,
  UNNAMED_AGENT,
  useAgentText,
} from "./AgentName";
import {
  agentNode,
  FullListReader,
  LISTED_ID,
  listed,
  mark,
  newClient,
  renderWith,
} from "./agent-name-fixture";
import {
  AGENT_REGISTRY_POLL_MS,
  type AgentRegistry,
  AgentRegistryPoller,
  agentRegistryPollMs,
  namesValues,
  useAgentRegistry,
} from "./agent-registry";

function statesState(client: QueryClient) {
  return client.getQueryCache().find({ exact: false, queryKey: ["agent-states"] })?.state;
}

test("a session is named by its live title, else its stored title, else its short id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName
        actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "old title" } }}
      />
      <AgentName
        actor={{ id: "fedcba9876543210", kind: "session", origin: { session_title: "Stamped" } }}
      />
      <AgentName actor={{ id: "0123456789abcdef", kind: "session" }} />
      <AgentName sessionId="9999999999999999" storedTitle="Stored" />
      <AgentName sessionId="8888888888888888" storedTitle={undefined} />
    </>
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
    expect(agentNode(view.container, "fedcba9876543210").textContent).toBe("Stamped");
    expect(agentNode(view.container, "0123456789abcdef").textContent).toBe("session:01234567…");
    expect(agentNode(view.container, "9999999999999999").textContent).toBe("Stored");
    expect(agentNode(view.container, "8888888888888888").textContent).toBe("session:88888888…");
    // Many names on a page, one read of the registry.
    expect(agents).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a bare session id is named by its live title over the stored one", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(<AgentName sessionId={LISTED_ID} storedTitle="Stored" />);
  try {
    expect(await screen.findByRole("link", { name: "Planner" })).toBeDefined();
    expect(screen.queryByText("Stored")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

/** What a screen reader reads of `node`, in order: its text, an element with an `aria-label` as
 *  that name, and nothing marked `aria-hidden`. */
function spokenText(node: Node): string {
  if (node.nodeType === node.TEXT_NODE) return node.textContent ?? "";
  if (node.nodeType !== node.ELEMENT_NODE) return "";
  const element = node as Element;
  if (element.getAttribute("aria-hidden") === "true") return "";
  const label = element.getAttribute("aria-label");
  if (label !== null) return ` ${label} `;
  return Array.from(element.childNodes, spokenText).join("").replace(/\s+/g, " ").trim();
}

test("the owner and service attribution follow the name, outside its link, read once", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session", owner: "alice" }} />
      <AgentName
        actor={{
          id: "worker-session",
          kind: "session",
          origin: { session_title: "Implementer" },
          service: "system:serviceaccount:legion:legion-worker",
        }}
      />
    </>
  );
  try {
    // The link is named by the visible name; the attribution after it is text, so a screen
    // reader hears the byline as it reads, never the attribution twice.
    const owned = await screen.findByRole("link", { name: "Planner" });
    expect(owned.getAttribute("aria-label")).toBeNull();
    await waitFor(() =>
      expect(spokenText(agentNode(view.container, LISTED_ID))).toBe("Running Planner (for alice)")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner (for alice)");
    const service = screen.getByRole("link", { name: "Implementer" });
    expect(service.getAttribute("aria-label")).toBeNull();
    expect(spokenText(agentNode(view.container, "worker-session"))).toBe(
      "Not running Implementer (as legion/legion-worker)"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a name in the short form carries the full session id as its tooltip", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <AgentName actor={{ id: "0123456789abcdef", kind: "session" }} />
      <AgentName sessionId="01234567ffffffff" storedTitle={undefined} />
      <AgentName kind="static" sessionId="fedcba9876543210" storedTitle="Stored" />
    </>
  );
  try {
    await screen.findByRole("link", { name: "Planner" });
    expect(agentNode(view.container, LISTED_ID).getAttribute("title")).toBeNull();
    expect(agentNode(view.container, "fedcba9876543210").getAttribute("title")).toBeNull();
    // Two sessions minted in the same minute read alike; their tooltips tell them apart.
    for (const id of ["0123456789abcdef", "01234567ffffffff"]) {
      expect(agentNode(view.container, id).textContent).toBe("session:01234567…");
      expect(agentNode(view.container, id).getAttribute("title")).toBe(id);
    }
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a user or system actor is its id as plain text, with no link, state, or registry read", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const { client, view } = renderWith(
    <p>
      <AgentName actor={{ id: "alice", kind: "user" }} />
      {" / "}
      <AgentName actor={{ id: "architecture-importer", kind: "system" }} />
    </p>
  );
  try {
    await act(async () => {});
    expect(view.container.textContent).toBe("alice / architecture-importer");
    expect(view.container.querySelector("[data-agent-name]")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("img")).toBeNull();
    expect(agents).not.toHaveBeenCalled();
    expect(client.getQueryCache().findAll({ queryKey: ["agent-states"] })).toEqual([]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the control variant keeps the host control around a user or system actor's id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const control = (name: ReactNode) => (
    <button aria-expanded={false} type="button">
      {name}
    </button>
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id: "alice", kind: "user" }} control={control} kind="control" />
      <AgentName
        actor={{ id: "architecture-importer", kind: "system" }}
        className="host-class"
        control={control}
        kind="control"
      />
    </>
  );
  try {
    await act(async () => {});
    expect(screen.getByRole("button", { name: "alice" })).toBeDefined();
    const system = screen.getByRole("button", { name: "architecture-importer" });
    expect(system.parentElement?.className).toBe("host-class");
    expect(screen.queryByRole("link")).toBeNull();
    expect(view.container.querySelector("[data-agent-name]")).toBeNull();
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("before any registry read lands, the state is unknown, never not running", async () => {
  const agents = spyOn(api, "listAgentStates").mockReturnValue(
    new Promise<AgentStateRow[]>(() => {})
  );
  const { view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "Stamped" } }} />
  );
  try {
    await act(async () => {});
    expect(agents).toHaveBeenCalledTimes(1);
    const node = agentNode(view.container, LISTED_ID);
    expect(node.getAttribute("data-agent-state")).toBe("unknown");
    expect(
      within(node).getByRole("img", { name: "Running state unknown" }).getAttribute("title")
    ).toBe("Running state unknown");
    expect(node.textContent).toBe("Stamped");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a registry read that fails before any success leaves the state unknown", async () => {
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(new Error("down"));
  const { client, view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session", origin: { session_title: "Stamped" } }} />
  );
  try {
    await waitFor(() => expect(statesState(client)?.status).toBe("error"));
    expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("unknown");
    expect(mark(view.container, LISTED_ID).getAttribute("aria-label")).toBe(
      "Running state unknown"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("names that mount on a failed registry read cost one run of tries, not one each", async () => {
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "listener down" })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  // The tries of one read: the request and the two retries `queryRetry` allows a 503.
  const oneRun = 3;
  const name = (key: string) => <AgentName actor={{ id: "s-1", kind: "session" }} key={key} />;
  const { view } = renderWith(name("first"), client);
  try {
    await waitFor(() => expect(statesState(client)?.status).toBe("error"));
    expect(agents).toHaveBeenCalledTimes(oneRun);

    // A name that asks starts the read as it mounts, inside the render's own `act`, so the read
    // stands idle after names that ask nothing.
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {["first", "second", "third"].map(name)}
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(statesState(client)?.fetchStatus).toBe("idle");
    expect(agents).toHaveBeenCalledTimes(oneRun);
    expect(
      [...view.container.querySelectorAll("[data-agent-name]")].map((node) =>
        node.getAttribute("data-agent-state")
      )
    ).toEqual(["unknown", "unknown", "unknown"]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a listed session is running, an unlisted one not running, and a failed refresh unknown", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { client, view } = renderWith(
    <>
      <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      <AgentName actor={{ id: "gone-session-0000", kind: "session" }} />
    </>
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    const running = mark(view.container, LISTED_ID);
    expect(running.getAttribute("aria-label")).toBe("Running");
    expect(running.getAttribute("title")).toBe("Running");
    expect(running.className).toContain(liveDotBg);
    expect(running.className).not.toContain("border");

    const stopped = mark(view.container, "gone-session-0000");
    expect(agentNode(view.container, "gone-session-0000").getAttribute("data-agent-state")).toBe(
      "not-running"
    );
    expect(stopped.getAttribute("aria-label")).toBe("Not running");
    expect(stopped.className).toContain(offlineDotBorder);
    expect(stopped.className).toContain("border-solid");
    expect(stopped.className).not.toContain("bg-");

    // The next read fails: what the registry said before no longer holds, so neither session
    // reads as running or not running, and the cached title still names the agent.
    agents.mockRejectedValue(new Error("down"));
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    for (const id of [LISTED_ID, "gone-session-0000"]) {
      expect(agentNode(view.container, id).getAttribute("data-agent-state")).toBe("unknown");
      const unknown = mark(view.container, id);
      expect(unknown.getAttribute("aria-label")).toBe("Running state unknown");
      expect(unknown.className).toContain(unknownDotBorder);
      expect(unknown.className).toContain("border-dashed");
    }
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the name links to the session's live conversation, its id encoded", async () => {
  const id = "team/a b#1?";
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(id, "Odd one")])
  );
  const { view } = renderWith(
    <>
      <AgentName actor={{ id, kind: "session" }} />
      <p>
        Claimed by <AgentName actor={{ id, kind: "session" }} inline />
      </p>
    </>
  );
  try {
    const [standalone, inline] = await screen.findAllByRole("link", { name: "Odd one" });
    expect(standalone?.getAttribute("href")).toBe("/agents/team%2Fa%20b%231%3F/live");
    expect(standalone?.classList.contains("dispatch-inline-link")).toBe(false);
    expect(inline?.getAttribute("href")).toBe("/agents/team%2Fa%20b%231%3F/live");
    expect(inline?.classList.contains("dispatch-inline-link")).toBe(true);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the control variant keeps the host control and puts the live link beside it", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <AgentName
      actor={{ id: LISTED_ID, kind: "session", owner: "alice" }}
      control={(name) => (
        <button aria-expanded={false} type="button">
          {name}
        </button>
      )}
      kind="control"
    />
  );
  try {
    const live = await screen.findByRole("link", {
      name: "Open live conversation with Planner (for alice)",
    });
    const host = screen.getByRole("button", { name: "Planner" });
    expect(host.contains(live)).toBe(false);
    expect(live.parentElement).toBe(host.parentElement);
    expect(live.getAttribute("href")).toBe(`/agents/${LISTED_ID}/live`);
    expect(live.classList.contains("dispatch-inline-link")).toBe(false);
    expect(live.textContent?.trim()).not.toBe("");
    expect(screen.getAllByRole("link")).toHaveLength(1);
    expect(agentNode(view.container, LISTED_ID).textContent).toContain("Planner (for alice)");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("the static variant shows the name and state with no link", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <AgentName actor={{ id: LISTED_ID, kind: "session" }} kind="static" />
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    expect(agentNode(view.container, LISTED_ID).textContent).toBe("Planner");
    expect(screen.getByRole("img", { name: "Running" })).toBeDefined();
    expect(screen.queryByRole("link")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a resolution names its actor through the component", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const { view } = renderWith(
    <p>
      <AskResolutionLine
        resolution={{
          actor: { id: LISTED_ID, kind: "session" },
          at: "2026-10-01T00:00:00Z",
          kind: "retracted",
          reason: "done",
        }}
      />
    </p>
  );
  try {
    const link = await screen.findByRole("link", { name: "Planner" });
    expect(link.classList.contains("dispatch-inline-link")).toBe(true);
    expect(view.container.textContent).toBe("Retracted by Planner");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a withdrawal names the closer once, the Legion daemon by its whole id", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const withdrawn = (actor: Actor) =>
    ({
      actor,
      at: "2026-10-25T00:00:00Z",
      kind: "withdrawn",
      reason: "Withdrawn by the close of CORE-1.",
    }) as const;
  const { view } = renderWith(
    <>
      <p data-testid="user">
        <AskResolutionLine resolution={withdrawn({ id: "alice", kind: "user" })} />
      </p>
      <p data-testid="daemon">
        <AskResolutionLine resolution={withdrawn({ id: "legion-daemon:CORE", kind: "session" })} />
      </p>
    </>
  );
  try {
    expect(screen.getByTestId("user").textContent).toBe("Withdrawn when alice closed the issue");
    await waitFor(() =>
      expect(agentNode(view.container, "legion-daemon:CORE").getAttribute("data-agent-state")).toBe(
        "not-running"
      )
    );
    expect(screen.getByTestId("daemon").textContent).toBe(
      "Withdrawn when legion-daemon:CORE closed the issue"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

// The delete of an ask's document withdraws the ask apart from the close of its issue: its
// document's restore opens it, and the issue's reopen does not. Its line says why it is shut and
// names who deleted the document, once.
test("an ask its document's delete withdrew says so and names who deleted the document", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const resolution = {
    actor: { id: "alice", kind: "user" },
    at: "2026-11-30T10:00:00Z",
    kind: "document_deleted",
    reason: "Withdrawn by the delete of notes.md.",
  } as const;
  const { view } = renderWith(
    <p data-testid="line">
      <AskResolutionLine resolution={resolution} />
    </p>
  );
  try {
    expect(screen.getByTestId("line").textContent).toBe(
      "Withdrawn: its document was deleted by alice"
    );
    expect(askResolutionParts(resolution)).toEqual([
      "Withdrawn: its document was deleted by ",
      { actor: resolution.actor },
      "",
    ]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a resolution's description parts name who resolved it and leave the reason out", () => {
  // The reason is the resolver's own stored text: a builder adds it as a part the one reader
  // draws (`askResolvedParts`), never as words of the sentence.
  const actor: Actor = { id: LISTED_ID, kind: "session" };
  const at = "2026-10-25T00:00:00Z";
  expect(
    askResolutionParts({
      actor,
      at,
      kind: "withdrawn",
      reason: "Withdrawn by the close of CORE-1.",
    })
  ).toEqual(["Withdrawn when ", { actor }, " closed the issue"]);
  expect(askResolutionParts({ actor, at, kind: "retracted", reason: "Duplicate." })).toEqual([
    "Retracted by ",
    { actor },
    "",
  ]);
  expect(askResolutionParts({ actor, at, kind: "resolved", reason: "Done." })).toEqual([
    "Resolved by ",
    { actor },
    "",
  ]);
});

test("the text API names agents by the titles the client holds and fetches nothing", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const client = newClient();
  const emojiId = "fedcba0987654321";
  const flagId = "3456789abcdef012";
  const skinToneId = "456789abcdef0123";
  const emojiOnlyId = "56789abcdef01234";
  const accentId = "6789abcdef012345";
  seedChunk(
    client,
    namesValues({ sessions: [LISTED_ID, emojiId, flagId, skinToneId, emojiOnlyId, accentId] }),
    [
      listed(LISTED_ID, "Planner Bot"),
      listed(emojiId, "🚀 rocket planner"),
      listed(flagId, "🇫🇷 Paris ops"),
      listed(skinToneId, "👍🏽 Go team"),
      listed(emojiOnlyId, "🇫🇷 👍🏽"),
      // "école run" with its accent written as a combining mark after the "e".
      listed(accentId, "e\u0301cole run"),
    ]
  );
  const owned: Actor = { id: LISTED_ID, kind: "session", owner: "alice" };
  function Texts(): ReactNode {
    const text = useAgentText(owned, emojiId, flagId, skinToneId, emojiOnlyId, accentId);
    return (
      <ul>
        <li>{text.label(owned)}</li>
        <li>{text.initials(owned)}</li>
        <li>{text.initials({ id: emojiId, kind: "session" })}</li>
        <li>{text.initials({ id: flagId, kind: "session" })}</li>
        <li>{text.initials({ id: skinToneId, kind: "session" })}</li>
        <li>{text.initials({ id: emojiOnlyId, kind: "session" })}</li>
        <li>{text.initials({ id: accentId, kind: "session" })}</li>
        <li>{text.sessionText("0123456789abcdef", undefined)}</li>
        <li>{text.sessionText(LISTED_ID, "Stored")}</li>
      </ul>
    );
  }
  const { view } = renderWith(<Texts />, client);
  try {
    await act(async () => {});
    // By default an initial is the first grapheme of a word, as on `main`: an emoji, a flag, a
    // skin-toned emoji and a decomposed accent each stay whole (`agentInitials`).
    expect(screen.getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "Planner Bot (for alice)",
      "PB",
      "🚀R",
      "🇫🇷P",
      "👍🏽G",
      "🇫🇷👍🏽",
      "E\u0301R",
      "session:01234567…",
      "Planner Bot",
    ]);
    expect(agents).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

/** The initials `useAgentText` gives, with `options`, a session titled "🦉 ARCH: the ledger's
 *  cutover" and one titled "🦉🐝". Read by grapheme, neither draws the replacement character nor
 *  a lone surrogate, which a first UTF-16 unit of an emoji would (step 9's review, visual issue
 *  a #12). */
async function owlInitials(options?: { passOverEmoji?: boolean }): Promise<string[]> {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
  const client = newClient();
  const emojiOnly = "fedcba0987654321";
  seedChunk(client, namesValues({ sessions: [LISTED_ID, emojiOnly] }), [
    listed(LISTED_ID, "🦉 ARCH: the ledger's cutover"),
    listed(emojiOnly, "🦉🐝"),
  ]);
  function Initials(): ReactNode {
    const text = useAgentText(LISTED_ID, emojiOnly);
    return (
      <ul>
        <li>{text.initials({ id: LISTED_ID, kind: "session" }, options)}</li>
        <li>{text.initials({ id: emojiOnly, kind: "session" }, options)}</li>
      </ul>
    );
  }
  const { view } = renderWith(<Initials />, client);
  try {
    await act(async () => {});
    const drawn = screen.getAllByRole("listitem").map((item) => item.textContent ?? "");
    for (const initials of drawn) {
      expect(initials, `${initials} holds a broken glyph`).not.toMatch(/[\uFFFD\uD800-\uDFFF]/u);
    }
    return drawn;
  } finally {
    view.unmount();
    agents.mockRestore();
  }
}

test("by default an emoji at the head of a session's title is its first initial, whole, as on main", async () => {
  expect(await owlInitials()).toEqual(["🦉A", "🦉"]);
});

// A host that asks for it (`passOverEmoji`) names no initial by an emoji: the emoji is passed
// over where a word of letters follows it, and stands whole where the title is emoji alone.
test("passOverEmoji takes an avatar's initials from the words of letters after a leading emoji", async () => {
  expect(await owlInitials({ passOverEmoji: true })).toEqual(["AT", "🦉"]);
});

const UNTITLED_ID = "0123456789abcdef";

/** How a session nothing names is named, with the host's `unnamedAs` where given: as `author`,
 *  `label` and `actorLabelText` spell it, beside a titled session's `author`, and as `AgentName`
 *  draws it, with its tooltip. */
async function untitledNames(
  unnamedAs?: string
): Promise<{ drawn: string | null; texts: string[]; tooltip: string | null }> {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, "Planner")])
  );
  const untitled: Actor = { id: UNTITLED_ID, kind: "session" };
  const titled: Actor = { id: LISTED_ID, kind: "session" };
  function Texts(): ReactNode {
    const text = useAgentText(untitled, titled);
    return (
      <ul>
        <li>{text.author(untitled, unnamedAs)}</li>
        <li>{text.label(untitled, unnamedAs)}</li>
        <li>{actorLabelText(untitled, unnamedAs)}</li>
        <li>{text.author(titled, unnamedAs)}</li>
      </ul>
    );
  }
  const { view } = renderWith(
    <>
      <Texts />
      <AgentName actor={titled} />
      <AgentName actor={untitled} unnamedAs={unnamedAs} />
    </>
  );
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    const name = agentNode(view.container, UNTITLED_ID);
    return {
      drawn: name.textContent,
      texts: screen.getAllByRole("listitem").map((item) => item.textContent ?? ""),
      tooltip: name.getAttribute("title"),
    };
  } finally {
    view.unmount();
    agents.mockRestore();
  }
}

// Outside the new issue page a session nothing names keeps `main`'s short id, in text and in its
// drawn name, wherever its host gives no word for it.
test("by default a session nothing names is its short id in text and in its drawn name, as on main", async () => {
  expect(await untitledNames()).toEqual({
    drawn: "session:01234567…",
    texts: ["session:01234567…", "session:01234567…", "session:01234567…", "Planner"],
    tooltip: UNTITLED_ID,
  });
});

// A host that gives `unnamedAs` (`UNNAMED_AGENT`) names such a session by that word, in its text
// and its drawn name, whose tooltip keeps the whole id; a session with a title keeps its title.
test("unnamedAs names a session nothing names by the host's word in text and in its drawn name", async () => {
  expect(await untitledNames(UNNAMED_AGENT)).toEqual({
    drawn: "An agent",
    texts: ["An agent", "An agent", "An agent", "Planner"],
    tooltip: UNTITLED_ID,
  });
});

// The writer-name repair (plan v78; the triage's item 25): a session title that ends in an issue
// key, as a Legion role's claim names it, is drawn whole where its host wraps it, and the key is
// one run that never breaks (`SessionName.tsx`'s `splitKeyTail`), so a narrow byline wraps before
// the key and never draws "INFRA-" over "1196" or cuts the key with an ellipsis.
test("a 60-character session title that ends in an issue key is drawn whole, its key one run that never breaks", async () => {
  const title = "Legion architect on the ledger's cutover review · INFRA-1196";
  expect(title).toHaveLength(60);
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(LISTED_ID, title)])
  );
  const { view } = renderWith(<AgentName actor={{ id: LISTED_ID, kind: "session" }} inline />);
  try {
    await waitFor(() =>
      expect(agentNode(view.container, LISTED_ID).getAttribute("data-agent-state")).toBe("running")
    );
    const name = within(agentNode(view.container, LISTED_ID)).getByRole("link");
    expect(name.textContent).toBe(title);
    const key = name.querySelector("[data-name-key]");
    expect(key?.textContent).toBe(" · INFRA-1196");
    expect(key?.className.split(/\s+/u)).toContain("whitespace-nowrap");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("names mounted at staggered times plus a full-list reader fetch each read at most once per 15 s", async () => {
  // The test preload imports TanStack before it registers happy-dom, so TanStack takes the run
  // for a server and schedules no refetch interval at all; this test is about that interval.
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  const statesAt: number[] = [];
  const fullAt: number[] = [];
  const rows = [listed(LISTED_ID, "Planner"), listed("s-2", "Reviewer")];
  const answer = statesOf(rows);
  const states = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    statesAt.push(Date.now() - start);
    return answer(sessions, roles);
  });
  const full = spyOn(api, "listAgents").mockImplementation(async () => {
    fullAt.push(Date.now() - start);
    return rows;
  });
  const client = newClient();
  const mounts: Array<{ at: number; node: ReactNode }> = [
    {
      at: 0,
      node: (
        <Fragment key="a">
          <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
          <AgentName actor={{ id: "s-2", kind: "session" }} />
        </Fragment>
      ),
    },
    { at: 7_000, node: <AgentName actor={{ id: LISTED_ID, kind: "session" }} key="c" /> },
    { at: 12_000, node: <AgentName actor={{ id: "s-2", kind: "session" }} key="d" /> },
    { at: 26_000, node: <AgentName key="e" kind="static" sessionId={LISTED_ID} storedTitle="" /> },
    { at: 38_000, node: <AgentName key="f" sessionId="s-2" storedTitle={undefined} /> },
    { at: 41_000, node: <FullListReader key="g" /> },
  ];
  const tree = (count: number) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryPoller />
        {mounts.slice(0, count).map((mount) => mount.node)}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(0));
  try {
    let elapsed = 0;
    // The clock moves in steps (`tick`), so each poll's answer lands moments after it is asked,
    // as a browser's would, and the poller's next poll is counted from it.
    for (const [index, mount] of mounts.entries()) {
      await tick(mount.at - elapsed);
      elapsed = mount.at;
      view.rerender(tree(index + 1));
      await act(async () => {});
    }
    await tick(75_000 - elapsed);

    expect(statesAt.length).toBeGreaterThanOrEqual(3);
    expect(fullAt.length).toBeGreaterThanOrEqual(3);
    for (const reads of [statesAt, fullAt]) {
      for (let index = 1; index < reads.length; index += 1) {
        expect((reads[index] ?? 0) - (reads[index - 1] ?? 0)).toBeGreaterThanOrEqual(
          AGENT_REGISTRY_POLL_MS
        );
      }
    }
    expect(statesAt.every((at) => at < 41_000)).toBe(true);

    // With nothing showing an agent, the poller stops.
    view.rerender(tree(0));
    const before = statesAt.length + fullAt.length;
    await act(async () => {
      jest.advanceTimersByTime(60_000);
    });
    expect(statesAt.length + fullAt.length).toBe(before);
  } finally {
    view.unmount();
    jest.useRealTimers();
    environmentManager.setIsServer(() => wasServer);
    states.mockRestore();
    full.mockRestore();
  }
});

// The production cadence is 15 s, and the browser suite's seam (`__dispatchAgentRegistryPollMs`,
// set before the page loads) is what moves it: unset, or set to nothing a timer can hold, the
// poller keeps 15 s; set, it polls at that cadence, never closer.
test("the poller keeps its 15 s cadence unless the browser suite set one of its own", async () => {
  expect(AGENT_REGISTRY_POLL_MS).toBe(15_000);
  window.__dispatchAgentRegistryPollMs = undefined;
  expect(agentRegistryPollMs()).toBe(15_000);
  for (const unusable of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    window.__dispatchAgentRegistryPollMs = unusable;
    expect(agentRegistryPollMs()).toBe(15_000);
  }

  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const start = Date.now();
  jest.setSystemTime(start);
  window.__dispatchAgentRegistryPollMs = 1_000;
  const fetchedAt: number[] = [];
  const agents = spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
    fetchedAt.push(Date.now() - start);
    return statesOf([listed(LISTED_ID, "Planner")])(sessions, roles);
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={newClient()}>
        <AgentRegistryPoller />
        <AgentName actor={{ id: LISTED_ID, kind: "session" }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {});
    for (let second = 0; second < 10; second += 1) {
      await act(async () => {
        jest.advanceTimersByTime(1_000);
      });
    }
    // A first load and a poll each second after it, none closer than the cadence set.
    expect(fetchedAt.length).toBeGreaterThanOrEqual(10);
    for (let index = 1; index < fetchedAt.length; index += 1) {
      expect((fetchedAt[index] ?? 0) - (fetchedAt[index - 1] ?? 0)).toBeGreaterThanOrEqual(1_000);
    }
  } finally {
    view.unmount();
    window.__dispatchAgentRegistryPollMs = undefined;
    jest.useRealTimers();
    environmentManager.setIsServer(() => wasServer);
    agents.mockRestore();
  }
});

const REFILLING = new ApiError(503, {
  code: "ENVOY_REFILLING",
  error: "The agent list is refilling. Try again in a moment.",
});

const UNREACHABLE = new ApiError(503, { error: "Envoy listener unreachable" });

/** Plain label for one client's agent registry state. */
function registryLabel(registry: AgentRegistry): string {
  if (registry.refilling) return "refilling";
  if (registry.isError) return "unreachable";
  if (registry.known) return "listed";
  return "no answer yet";
}

function RegistryReading({ name }: { name: string }): ReactNode {
  const registry = useAgentRegistry({ sessions: [LISTED_ID] });
  return <p data-testid={name}>{registryLabel(registry)}</p>;
}

/** One `RegistryReading` per name, all on `client`. */
function readings(client: QueryClient, names: readonly string[]): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {names.map((name) => (
          <RegistryReading key={name} name={name} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// TanStack clears its own error during a later read. Retain the reason per client so one page's
// refilling failure cannot replace another page's unreachable failure.
test("the reason a failed agent list gave is its own client's", async () => {
  const listAgentStates = spyOn(api, "listAgentStates");
  const first = newClient();
  const second = newClient();
  try {
    listAgentStates.mockRejectedValue(UNREACHABLE);
    render(
      <MemoryRouter>
        <QueryClientProvider client={first}>
          <RegistryReading name="first" />
        </QueryClientProvider>
        <QueryClientProvider client={second}>
          <RegistryReading name="second" />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
    // The first client's own list then fails as a refilling one.
    listAgentStates.mockRejectedValue(REFILLING);
    await act(async () => {
      await first.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    // The second client reads again, and while that read is out its query holds no error of its
    // own: what it says is its own list's failure, which was never a refilling one.
    listAgentStates.mockReturnValue(new Promise(() => undefined));
    act(() => {
      void second.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
  } finally {
    listAgentStates.mockRestore();
    first.clear();
    second.clear();
  }
});

// Unobserved query entries can be collected after five minutes; a settled failure must outlive
// that timer. The preload makes TanStack act as a server, which collects nothing, so use browser
// mode and a fake clock here.
test("a list that has only failed as refilling still says so while a read is out five minutes on", async () => {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  jest.useFakeTimers();
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(REFILLING);
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await tick(1);
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    // A later read goes out and is not answered: the list's query holds no error of its own now.
    listAgentStates.mockReturnValue(new Promise<AgentStateRow[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await tick(1);
    expect(statesState(client)?.status).toBe("pending");
    expect(statesState(client)?.error).toBeNull();
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    // Five minutes and more pass with that read still out. The first view draws again and a
    // second mounts beside it: each names the list refilling, not the listener unreachable.
    await jump(5 * 60_000 + 1_000);
    view.rerender(readings(client, ["first", "second"]));
    await tick(1);
    expect(statesState(client)?.fetchStatus).toBe("fetching");
    expect(screen.getByTestId("first").textContent).toBe("refilling");
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    client.clear();
    realClock();
    environmentManager.setIsServer(() => wasServer);
    listAgentStates.mockRestore();
  }
});

// A read that succeeds ends the reason the failures before it gave: a later failure for another
// reason is said as that reason, by a view that draws while it stands and by one that mounts while
// a read after it is out.
test("once a read of the list succeeds, a later failure names its own reason, not refilling", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(REFILLING);
  const client = newClient();
  const view = render(readings(client, ["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("refilling"));
    listAgentStates.mockImplementation(statesOf([listed(LISTED_ID, "Planner")]));
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("listed"));
    listAgentStates.mockRejectedValue(UNREACHABLE);
    await act(async () => {
      await client.refetchQueries({ queryKey: ["agent-states"] });
    });
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    // A read after that failure goes out and is not answered, and a second view mounts meanwhile.
    listAgentStates.mockReturnValue(new Promise<AgentStateRow[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ queryKey: ["agent-states"] });
    });
    view.rerender(readings(client, ["first", "second"]));
    await waitFor(() => expect(screen.getByTestId("second").textContent).toBe("unreachable"));
    expect(statesState(client)?.fetchStatus).toBe("fetching");
    expect(screen.getByTestId("first").textContent).toBe("unreachable");
  } finally {
    view.unmount();
    client.clear();
    listAgentStates.mockRestore();
  }
});

test("a registry view that mounts while a read is out names the latest failure, which no registry view saw", async () => {
  const listAgents = spyOn(api, "listAgents").mockRejectedValue(UNREACHABLE);
  const client = newClient();
  const page = (views: readonly string[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryPoller />
        <FullListReader />
        {views.map((name) => (
          <RegistryReading key={name} name={name} />
        ))}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(["first"]));
  try {
    await waitFor(() => expect(screen.getByTestId("first").textContent).toBe("unreachable"));
    // The registry view goes, the poller and the session list stay, and the list fails again, as
    // refilling this time, with no registry view to see it.
    view.rerender(page([]));
    listAgents.mockRejectedValue(REFILLING);
    await act(async () => {
      await client.refetchQueries({ exact: true, queryKey: ["agents"] });
    });
    expect(client.getQueryState(["agents"])?.error).toBe(REFILLING);
    // A later read goes out and is not answered, and a registry view mounts meanwhile.
    listAgents.mockReturnValue(new Promise<Agent[]>(() => undefined));
    act(() => {
      void client.refetchQueries({ exact: true, queryKey: ["agents"] });
    });
    view.rerender(page(["second"]));
    await waitFor(() => expect(client.getQueryState(["agents"])?.fetchStatus).toBe("fetching"));
    expect(client.getQueryState(["agents"])?.error).toBeNull();
    expect(screen.getByTestId("second").textContent).toBe("refilling");
  } finally {
    view.unmount();
    client.clear();
    listAgents.mockRestore();
  }
});
