import { afterEach, beforeAll, expect, type Mock, spyOn } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamCommand, ArtifactWithTrees, GraphReferences } from "@legion/contracts";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
// biome-ignore lint/style/noRestrictedImports: the plain Enter goes the way the input method's Enters went (`pressInputMethodKey`), so only the composition mark differs
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { listedRows } from "../../__tests__/document-rows";
import { graphNode } from "../../__tests__/graph-fixture";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { plannerAgent, RELAY_OWNER, searchResponse } from "../../__tests__/search-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import * as listUnderField from "../refs/list-under-field";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { REF_PICKER_WORDS, type RefPickerKind } from "../refs/ref-picker";
import {
  pickerTestKind,
  settleRefPickerSearch,
  refPickerFakeClockTest as test,
} from "../refs/ref-picker-fixture";
import { AgentThread } from "./AgentThread";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const planner = plannerAgent({ capabilities: [] });

const COMMANDS: AgentStreamCommand[] = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
];

const hitRows: SearchResult[] = [
  {
    href: "/issues/CORE-2",
    id: "CORE-2",
    kind: "issue",
    owner: RELAY_OWNER,
    rank: 0.1,
    snippet: "The relay drops a reply",
  },
  {
    href: "/issues/CORE-2/messages/message-1",
    id: "message-1",
    kind: "message",
    owner: RELAY_OWNER,
    rank: 0.09,
    snippet: "I told the <mark>relay</mark> to retry",
  },
];

const messageBlocks: GraphReferences = {
  edges: [
    {
      created_at: "2026-11-01T00:00:00Z",
      direction: "in",
      excerpt: { text: "Retry the relay once" },
      kind: "part_of",
      node: graphNode({ block_id: "block-1", id: "message-1", kind: "block" }),
      source_seq: null,
    },
  ],
  node: graphNode({ id: "message-1", kind: "message" }),
};

const shot: ArtifactWithTrees = {
  created_at: "2026-11-01T00:00:00Z",
  created_by: { id: "alice@example.com", kind: "user" },
  id: "artifact-shot",
  issue_key: null,
  kind: "image",
  name: "shot.png",
  primary: false,
  project: "",
  ref_key: "agent/planner-session/shot-png",
  session_id: "planner-session",
  slug: "shot-png",
  versions: [],
};

interface Pane {
  readonly sent: string[];
  readonly search: Mock<typeof api.search>;
  readonly getReferences: Mock<typeof api.getReferences>;
  readonly listArtifacts: Mock<typeof api.listArtifacts>;
  readonly restore: () => void;
}

let pane: Pane | undefined;

afterEach(() => {
  cleanup();
  pane?.restore();
  pane = undefined;
});

function Harness({
  commands,
  onSend,
}: {
  commands?: AgentStreamCommand[];
  onSend: (body: string) => void;
}): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages: [],
    onNew: async (message) => {
      const [part] = message.content;
      onSend(part?.type === "text" ? part.text : "");
    },
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={commands}
        composer={runtime.thread.composer}
        contentIds={[]}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={[]}
        notice={undefined}
        onPickMode={() => {}}
        onPlace={() => {}}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={0}
        resetKey="session-1"
        sends={NO_SESSION_SENDS}
        sessionId="session-1"
      />
    </AssistantRuntimeProvider>
  );
}

function renderThread(
  commands?: AgentStreamCommand[],
  agents = Promise.resolve([planner])
): HTMLTextAreaElement {
  const listAgents = spyOn(api, "listAgents").mockReturnValue(agents);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
  const search = spyOn(api, "search").mockImplementation(async (query: string) =>
    searchResponse(
      hitRows.filter((hit) => hit.snippet.toLowerCase().includes(query.toLowerCase())),
      { took_ms: 2 }
    )
  );
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(messageBlocks);
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue(listedRows(shot));
  const sent: string[] = [];
  render(
    <MemoryRouter>
      <Harness commands={commands} onSend={(body) => sent.push(body)} />
    </MemoryRouter>
  );
  pane = {
    getReferences,
    listArtifacts,
    restore: () => {
      listArtifacts.mockRestore();
      getReferences.mockRestore();
      search.mockRestore();
      listUsers.mockRestore();
      listAgents.mockRestore();
    },
    search,
    sent,
  };
  return within(screen.getByTestId("agent-composer")).getByRole("textbox") as HTMLTextAreaElement;
}

async function type(user: UserEvent, input: HTMLTextAreaElement, value: string): Promise<void> {
  await user.click(input);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(value);
}

async function afterTheKey(): Promise<void> {
  await settleRefPickerSearch();
}

function drawnRows(): string[] {
  const list = screen.getByRole("listbox", { name: "References" });
  return within(list)
    .queryAllByRole("option")
    .map((option) => {
      const kind = option.getAttribute("data-ref-kind");
      const label = option.querySelector("span span")?.textContent ?? "";
      return kind === "date" ? label : `${pickerTestKind(kind as RefPickerKind)}: ${label}`;
    });
}

test("each of the three doors opens the picker over the live composer", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "@");
  await waitFor(() =>
    expect(drawnRows().sort()).toEqual([
      "Agents: Planner",
      "Date",
      "People: alice@example.com",
      "Roles: planner",
    ])
  );

  await type(user, input, "#relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));

  await type(user, input, "[[relay");
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Issues: Relay drops a reply",
      "Messages: I told the relay to retry",
    ])
  );
});

test("the highlighted row stays in the list's view when agents that come later move it", async () => {
  const user = userOnFakeClock();
  const agents = Promise.withResolvers<(typeof planner)[]>();
  const input = renderThread(undefined, agents.promise);
  await type(user, input, "@");
  await waitFor(() => expect(drawnRows()).toEqual(["People: alice@example.com", "Date"]));
  const chosen = screen.getByRole("option", { selected: true });
  const shown = spyOn(listUnderField, "showInList");
  try {
    agents.resolve([planner]);
    await waitFor(() => expect(drawnRows()[0]).toBe("Agents: Planner"));
    expect(screen.getByRole("option", { selected: true })).toBe(chosen);
    await waitFor(() => expect(shown).toHaveBeenCalledWith(chosen));
  } finally {
    shown.mockRestore();
  }
});

test("as the window changes its height, a list keeps the highlighted row in its view, and a list that the person scrolled by hand stays where it is", async () => {
  const user = userOnFakeClock();
  await type(user, renderThread(), "@");
  await waitFor(() => expect(drawnRows()).toContain("Agents: Planner"));
  const list = screen.getByRole("listbox", { name: "References" });
  const chosen = screen.getByRole("option", { selected: true });
  let foot = 208;
  const seen = () =>
    Math.max(0, Number.parseFloat(list.style.getPropertyValue("--available-height")));
  Object.defineProperty(list, "clientHeight", { get: seen });
  list.getBoundingClientRect = () => new DOMRect(0, foot - seen(), 300, seen());
  chosen.getBoundingClientRect = () =>
    new DOMRect(0, foot - seen() + 150 - list.scrollTop, 300, 40);
  const resizeTo = (next: number) => {
    foot = next;
    fireEvent(window, new Event("resize"));
    return { height: seen(), scrolled: list.scrollTop };
  };
  expect(resizeTo(208)).toEqual({ height: 200, scrolled: 0 });
  expect(resizeTo(108)).toEqual({ height: 100, scrolled: 90 });
  list.scrollTop = 0;
  expect(resizeTo(128)).toEqual({ height: 120, scrolled: 0 });
});

test("this box offers an issue's message as every box does, and asks the search for every kind", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "[[relay");
  await waitFor(() => expect(drawnRows()).toContain("Messages: I told the relay to retry"));
  await user.click(screen.getByRole("option", { name: /^I told the relay to retry/ }));
  await waitFor(() => expect(input.value).toBe("dispatch://CORE-2/message/message-1 "));
  expect(pane?.sent).toEqual([]);
});

test("a row's Blocks control lists its blocks, and a block pick is its address", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "[[relay");
  await waitFor(() => expect(drawnRows()).toContain("Messages: I told the relay to retry"));
  expect(screen.getAllByRole("button", { name: "Blocks" })).toHaveLength(1);

  await user.click(screen.getByRole("button", { name: "Blocks" }));

  await waitFor(() =>
    expect(pane?.getReferences).toHaveBeenCalledWith("dispatch://CORE-2/message/message-1", {
      kind: "part_of",
    })
  );
  await waitFor(() => expect(drawnRows()).toContain("Message blocks: Retry the relay once"));
  expect(input.value).toBe("[[relay");
  await user.click(screen.getByRole("option", { name: /^Retry the relay once/ }));
  await waitFor(() => expect(input.value).toBe("dispatch://CORE-2/message/message-1#b-block-1 "));
  expect(pane?.sent).toEqual([]);
});

const TASK = ':::plan_task{#block-1 serves="dispatch://CORE-2/spec#b-r1"}\nRetry the relay once';
const CALLOUT = ':::callout{#block-1 kind="note" title="Watch the relay"}\nRetry it once\n:::';

for (const [shape, text, tree, words] of [
  [
    "a plan task cut inside a long opener",
    `:::plan_task{#block-1 serves="${"CORE-2 ".repeat(90)}`,
    false,
    "block-1",
  ],
  ["a plan task", TASK, false, "Retry the relay once"],
  ["a plan task with its tree", TASK, true, "Retry the relay once"],
  ["a callout with a title", CALLOUT, false, "Watch the relay Retry it once"],
  ["a callout with a title and its tree", CALLOUT, true, "Watch the relay Retry it once"],
  [
    "a callout cut inside its title",
    ':::callout{#block-1 title="Watch the re',
    false,
    "Watch the re",
  ],
] as const) {
  test(`a block whose excerpt is ${shape} is listed by the words a person wrote or its id`, async () => {
    const user = userOnFakeClock();
    const input = renderThread();
    const excerpt = tree ? { text, text_tree: displayTree(text) } : { text };
    const edges = (messageBlocks.edges ?? []).map((edge) => ({ ...edge, excerpt }));
    pane?.getReferences.mockResolvedValue({ ...messageBlocks, edges });
    await type(user, input, "[[relay");
    await waitFor(() => expect(drawnRows()).toContain("Messages: I told the relay to retry"));
    await user.click(screen.getByRole("button", { name: "Blocks" }));
    await waitFor(() => expect(drawnRows()).toContain(`Message blocks: ${words}`));
    expect(drawnRows().join()).not.toContain(":::");
  });
}

test("ArrowRight opens the highlighted row's parts, and nothing on a row that holds none", async () => {
  const user = userOnFakeClock();
  const input = renderThread();
  const full = Promise.withResolvers<void>();
  pane?.search.mockImplementation(async (_query, request) => {
    if (request?.keywords_only) return searchResponse(hitRows);
    await full.promise;
    return searchResponse(
      hitRows.map((hit) =>
        hit.kind === "message" ? { ...hit, snippet: "The relay replied" } : hit
      )
    );
  });

  await type(user, input, "[[relay");
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Issues: Relay drops a reply",
      "Messages: I told the relay to retry",
    ])
  );
  await user.keyboard("{ArrowRight}");
  expect(pane?.getReferences).not.toHaveBeenCalled();

  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent(
      "I told the relay to retry"
    )
  );
  await user.keyboard("{ArrowRight}");
  await waitFor(() =>
    expect(pane?.getReferences).toHaveBeenCalledWith("dispatch://CORE-2/message/message-1", {
      kind: "part_of",
    })
  );
  await waitFor(() => expect(drawnRows()).toContain("Message blocks: Retry the relay once"));
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent(
      "I told the relay to retry"
    )
  );
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent("Retry the relay once")
  );
  full.resolve();
  await waitFor(() => expect(drawnRows()).toContain("Messages: The relay replied"));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("dispatch://CORE-2/message/message-1#b-block-1 "));
  expect(pane?.sent).toEqual([]);
});

test("ArrowRight in the middle of a composition opens no parts", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "[[relay");
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Issues: Relay drops a reply",
      "Messages: I told the relay to retry",
    ])
  );
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent(
      "I told the relay to retry"
    )
  );
  pressInputMethodKey(input, "ArrowRight", COMPOSING);
  await afterTheKey();
  expect(drawnRows().filter((row) => row.startsWith("Message blocks:"))).toEqual([]);
  expect(pane?.getReferences).not.toHaveBeenCalled();
});

test("an input method's Enter, marked composing or Safari's at keyCode 229, takes no row, where a plain Enter does", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "#relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
  pressInputMethodKey(input, "Enter", COMPOSING);
  pressInputMethodKey(input, "Enter", KEY_CODE_229);
  await afterTheKey();
  expect(input.value).toBe("#relay");
  expect(pane?.sent).toEqual([]);

  // The same Enter with no IME code is the list's: it takes the highlighted issue.
  fireEvent.keyDown(input, { key: "Enter" });
  await waitFor(() => expect(input.value).toBe("dispatch://CORE-2 "));
  expect(pane?.sent).toEqual([]);
});

test("an agent's row opens its conversation's documents, and a pick is the document's address", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  await user.click(screen.getByRole("button", { name: "Documents" }));

  await waitFor(() =>
    expect(pane?.listArtifacts).toHaveBeenCalledWith(
      { session: "planner-session" },
      { limit: 100, sort: "-created_at" }
    )
  );
  await waitFor(() =>
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner", "Documents: shot.png"])
  );
  await user.click(screen.getByRole("option", { name: /^shot\.png/ }));
  await waitFor(() =>
    expect(input.value).toBe("dispatch://agent/planner-session/artifact/shot-png ")
  );
});

test("a session's row has its full id as its title and description, and a role's row has none", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  const list = screen.getByRole("listbox", { name: "References" });
  const session = within(list).getByRole("option", { name: /^Planner/ });
  expect(session).toHaveAccessibleDescription("planner-session");
  expect(session.title).toBe("planner-session");
  const role = within(list).getByRole("option", { name: /^planner/ });
  expect(role).not.toHaveAccessibleDescription();
  expect(role.hasAttribute("title")).toBe(false);
});

test("ArrowLeft closes the parts ArrowRight opened, and leaves the caret where it was", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  await user.keyboard("{ArrowRight}");
  await waitFor(() =>
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner", "Documents: shot.png"])
  );

  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  expect(input.selectionStart).toBe("@plan".length);
});

test("an agent whose conversation holds no file says so when its documents are opened", async () => {
  const user = userOnFakeClock();
  const input = renderThread();
  pane?.listArtifacts.mockResolvedValue(listedRows());

  await type(user, input, "@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  await user.click(screen.getByRole("button", { name: "Documents" }));

  await waitFor(() =>
    expect(pane?.listArtifacts).toHaveBeenCalledWith(
      { session: "planner-session" },
      { limit: 100, sort: "-created_at" }
    )
  );
  expect(await screen.findByText("No documents.")).toBeInTheDocument();
  expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]);
});

test("the `/` door still lists the session's own commands", async () => {
  const user = userOnFakeClock();
  const input = renderThread(COMMANDS);

  await type(user, input, "/");
  await waitFor(() =>
    expect(
      within(screen.getByRole("listbox", { name: "Slash commands" }))
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["/compactCompact the session's context"])
  );
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("/compact "));
  expect(pane?.sent).toEqual([]);
});

test("Enter takes the highlighted row while the picker is open, and sends while it is closed", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "See #relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));

  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("See dispatch://CORE-2 "));
  expect(pane?.sent).toEqual([]);
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();

  await user.keyboard("{Enter}");
  await waitFor(() => expect(pane?.sent).toEqual(["See dispatch://CORE-2 "]));
});

function referenceList(): HTMLElement | null {
  return screen.queryByRole("listbox", { name: "References" });
}

// If this test fails because it is brittle, delete it.
test("Escape keeps the trigger shut while the reader types on, Enter sends, and a later trigger opens", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "see #relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(referenceList()).not.toBeInTheDocument());
  expect(input.value).toBe("see #relay");

  const asked = pane?.search.mock.calls.length;
  await user.keyboard(" is done");
  expect(referenceList()).not.toBeInTheDocument();
  await afterTheKey();
  expect(referenceList()).not.toBeInTheDocument();
  expect(pane?.search.mock.calls.length).toBe(asked);

  await user.keyboard(" and #relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
  await user.keyboard("{Escape}");
  await waitFor(() => expect(referenceList()).not.toBeInTheDocument());

  await user.keyboard("{Enter}");
  await waitFor(() => expect(pane?.sent).toEqual(["see #relay is done and #relay"]));
});

// If this test fails because it is brittle, delete it.
test("a trigger whose answer is empty stays shut while the reader types on", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "see #relay and");
  await screen.findByRole("listbox", { name: "References" });
  await waitFor(() =>
    expect(pane?.search.mock.calls.map(([query]) => query)).toContain("relay and")
  );
  await waitFor(() => expect(referenceList()).not.toBeInTheDocument());

  const asked = pane?.search.mock.calls.length;
  await user.keyboard(" on");
  expect(referenceList()).not.toBeInTheDocument();
  await afterTheKey();
  expect(referenceList()).not.toBeInTheDocument();
  expect(pane?.search.mock.calls.length).toBe(asked);
  expect(input.value).toBe("see #relay and on");

  await user.keyboard("{Enter}");
  await waitFor(() => expect(pane?.sent).toEqual(["see #relay and on"]));
});

test("Enter sends the draft while a later query still has no selectable answer", async () => {
  const user = userOnFakeClock();
  const input = renderThread();
  const later = Promise.withResolvers<void>();
  pane?.search.mockImplementation(async (query) => {
    if (query === "relay") return searchResponse(hitRows);
    await later.promise;
    return searchResponse([]);
  });
  try {
    await type(user, input, "#relay");
    await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
    await user.keyboard(" is broken{Enter}");
    await waitFor(() => expect(pane?.sent).toEqual(["#relay is broken"]));
  } finally {
    later.resolve();
  }
});

test("Tab keeps the focus in the box and the list says it is loading while a later query has no selectable answer", async () => {
  const user = userOnFakeClock();
  const input = renderThread();
  const later = Promise.withResolvers<void>();
  pane?.search.mockImplementation(async (query) => {
    if (query !== "relay") await later.promise;
    return searchResponse(hitRows);
  });
  try {
    await type(user, input, "#relay");
    await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
    await user.keyboard(" is broken");
    await waitFor(() =>
      expect(
        within(screen.getByRole("listbox", { name: "References" })).getByText(
          REF_PICKER_WORDS.loading
        )
      ).toBeInTheDocument()
    );
    expect(drawnRows()).toEqual([]);
    await user.keyboard("{Tab}");
    expect(input).toHaveFocus();
    expect(input.value).toBe("#relay is broken");
    expect(pane?.sent).toEqual([]);
  } finally {
    later.resolve();
  }
});

test("a picked agent is written as the mention that names it", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("[@Planner](dispatch://agent/planner-session) "));
  await user.keyboard("{Backspace}");
  await waitFor(() => expect(input.value).toBe("[@Planner](dispatch://agent/planner-session)"));
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("the caret inside a written mention opens no list, and Enter sends the message", async () => {
  const user = userOnFakeClock();
  const input = renderThread();
  const mention = "[@Planner](dispatch://agent/planner-session)";

  await type(user, input, mention);
  await user.keyboard("{ArrowLeft}".repeat(mention.length - "[@Plan".length));
  expect(input.selectionStart).toBe("[@Plan".length);
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();

  await user.keyboard("{Enter}");
  await waitFor(() => expect(pane?.sent).toEqual([mention]));
});

test("a door opens in a link's address, and an agent picked there is its bare address", async () => {
  const user = userOnFakeClock();
  const input = renderThread();

  await type(user, input, "[the plan](@plan");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(input.value).toBe("[the plan](dispatch://agent/planner-session "));
  expect(pane?.sent).toEqual([]);
});
