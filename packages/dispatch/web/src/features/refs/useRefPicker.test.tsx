import { afterEach, beforeAll, expect, type Mock, spyOn } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import {
  errorFrame,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { answerRegistry, serveRegistry } from "../../__tests__/registry-states";
import { plannerAgent, searchResponse } from "../../__tests__/search-fixture";
import { api } from "../../__tests__/shared-api";
import {
  AGENT_LIST_REFILLING,
  ApiError,
  createApiClient,
  type ReadAdmission,
} from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { issueCollaboratorsQuery, issueCoverageQuery, usersQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { readInBackground, watchReadGestures } from "../../api/read-purpose";
import type {
  Agent,
  ArchitectureTree,
  ArtifactWithTrees,
  DisplayTree,
  GraphReferences,
  IssueCollaborators,
  SearchResponse,
  SearchResult,
} from "../../api/types";
import * as readersPlace from "../doc/readers-place";
import { NoTooltips } from "../issue-page/NoTooltips";
import fixtures from "./__fixtures__/display-trees.json";
import { AgentRegistryViews, agentRowsQuery } from "./agent-registry";
import { warmMarkdownRenderer } from "./markdown-engine";
import { RefPickerList } from "./RefPickerList";
import {
  applyInsertion,
  REF_PICKER_KIND_NAMES,
  REF_PICKER_KINDS,
  REF_PICKER_PARTS_WORDS,
  REF_PICKER_PARTY_WORDS,
  REF_PICKER_WORDS,
  type RefPickerInsertion,
  type RefPickerKind,
  type RefPickerRow,
} from "./ref-picker";
import { pickerTestKind, settleRefPickerSearch, refPickerTest as test } from "./ref-picker-fixture";
import { architectureQuery } from "./reference-target";
import { buildDispatchReference, nodeRouteFromHref } from "./routes";
import { COMMENT, formTree } from "./task-form-drawing-fixture";
import { useRefPicker } from "./useRefPicker";

const now = Date.now();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** `[` opens a key descriptor in user-event's keyboard syntax, so each one is doubled to type
 *  the character: this is the `[[` door typed out. */
const BRACKETS = "[[[[";

const planner = plannerAgent({ capabilities: ["btw"] });

const worker: Agent = {
  ...planner,
  dir: "/workspaces/worker",
  last_seen: now - 1_000,
  roles: [],
  session_id: "worker-session",
  title: "Worker",
};

/** The issue's collaborators: a person, and a reviewer whose session has stopped, so that the
 *  reviewer role has no holder the registry lists. */
const collaborators: IssueCollaborators = {
  agents: [
    {
      kind: "session",
      last_at: "2026-11-01T00:00:00Z",
      legion: {
        replaced_at: null,
        replaced_by: null,
        role: "reviewer",
        role_token: "reviewer",
        started_at: "2026-11-01T00:00:00Z",
      },
      reasons: ["posted"],
      session_id: "reviewer-session",
      title: "Reviewer",
    },
  ],
  issue_key: "CORE-1",
  legion_registry: "ok",
  people: [{ kind: "user", last_at: null, login: "alice@example.com", reasons: ["assignee"] }],
};

const architecture = {
  components: [
    {
      depends_on: [],
      done: 0,
      external: false,
      id: "relay",
      issues: [],
      own_done: 0,
      own_total: 0,
      parent: null,
      paths: [],
      prose: "",
      source: "cybermonklabs/legion",
      title: "The relay",
      total: 0,
    },
  ],
  not_architectural: [],
  retired_links: [],
  sources: [],
  totals: {
    components_without_work: 1,
    issues_done: 0,
    issues_total: 0,
    not_architectural: 0,
    retired_links: 0,
    unassigned: 0,
  },
  unassigned: [],
} satisfies ArchitectureTree;

/** What the search answers for a query the fixture's words hold: an issue and a comment of it. */
const hitRows: SearchResult[] = [
  {
    href: "/issues/CORE-2",
    id: "CORE-2",
    kind: "issue",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.1,
    snippet: "The relay drops a reply",
  },
  {
    href: "/issues/CORE-2/comments/comment-1",
    id: "comment-1",
    kind: "comment",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.09,
    snippet: "I saw the <mark>relay</mark> drop one",
  },
];

const blocks: GraphReferences = {
  edges: [
    {
      created_at: "2026-11-01T00:00:00Z",
      direction: "in",
      excerpt: { text: "The first words of the block" },
      kind: "part_of",
      node: graphNode({ block_id: "block-1", id: "comment-1", kind: "block" }),
      source_seq: null,
    },
  ],
  node: graphNode({ id: "comment-1", kind: "comment" }),
};

/** The one file the planner's conversation holds, as `GET /api/v1/agents/{session_id}/artifacts`
 *  lists it. */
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
  client: QueryClient;
  getArchitecture: Mock<typeof api.getArchitecture>;
  getIssueCollaborators: Mock<typeof api.getIssueCollaborators>;
  getReferences: Mock<typeof api.getReferences>;
  listAgentArtifacts: Mock<typeof api.listAgentArtifacts>;
  listAgents: Mock<typeof api.listAgents>;
  listUsers: Mock<typeof api.listUsers>;
  restore: () => void;
  search: Mock<typeof api.search>;
  unmount: () => void;
}

let pane: Pane | undefined;

afterEach(() => {
  pane?.unmount();
  pane?.restore();
  pane = undefined;
});

/**
 * A plain `<textarea>` host for the picker: it owns the text and the caret, hands the picker
 * each key, and applies the insertion the picker answers with. The three real hosts do the same
 * with their own documents, which is what this interface is for. `onRows` is handed the rows the
 * picker answers on each render, for a row that reads what the list does not draw: a row's
 * `label`, where the list draws its tree's words in its place.
 */
function Host({
  issueKey,
  onRows,
}: {
  issueKey?: string;
  onRows?: (rows: readonly RefPickerRow[]) => void;
}): ReactNode {
  const [draft, setDraft] = useState({ caret: 0, text: "" });
  const picker = useRefPicker({ caret: draft.caret, issueKey, text: draft.text });
  onRows?.(picker.rows);
  const write = (insertion: RefPickerInsertion) => {
    const next = applyInsertion(draft.text, insertion);
    setDraft(next);
  };
  return (
    <>
      <textarea
        aria-label="Comment"
        onChange={(event) =>
          setDraft({ caret: event.target.selectionStart ?? 0, text: event.target.value })
        }
        onKeyDown={(event) => {
          const result = picker.pressKey(event.key);
          if (result.action === "ignored") return;
          event.preventDefault();
          if (result.action === "took") write(result.insertion);
        }}
        value={draft.text}
      />
      <RefPickerList onTake={write} picker={picker} />
    </>
  );
}

/** The search answers the fixture's hits for a query its words hold, as the route would. */
const answerSearch = async (query: string): Promise<SearchResponse> =>
  searchResponse(
    hitRows.filter((hit) => hit.snippet.toLowerCase().includes(query.toLowerCase())),
    { took_ms: 2 }
  );

function renderHost({
  agents = [planner, worker],
  noIssue = false,
  noTooltips = false,
  onRows,
  searchAnswer = answerSearch,
}: {
  agents?: Agent[];
  /** The box belongs to no issue: it offers everyone who has signed in. */
  noIssue?: boolean;
  /** The issue page draws directory details whole, so a refresh can change row heights. */
  noTooltips?: boolean;
  /** Handed the rows of every render of the host (`Host`). */
  onRows?: (rows: readonly RefPickerRow[]) => void;
  searchAnswer?: typeof api.search;
} = {}): Pane {
  const listAgents = answerRegistry(agents).listAgents;
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    collaborators
  );
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "bob@example.com" }]);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(blocks);
  const listAgentArtifacts = spyOn(api, "listAgentArtifacts").mockResolvedValue([shot]);
  const search = spyOn(api, "search").mockImplementation(searchAnswer);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const host = <Host issueKey={noIssue ? undefined : "CORE-1"} onRows={onRows} />;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        {noTooltips ? <NoTooltips>{host}</NoTooltips> : host}
      </QueryClientProvider>
    </MemoryRouter>
  );
  pane = {
    client,
    getArchitecture,
    getIssueCollaborators,
    getReferences,
    listAgentArtifacts,
    listAgents,
    listUsers,
    restore: () => {
      search.mockRestore();
      listAgentArtifacts.mockRestore();
      getReferences.mockRestore();
      getArchitecture.mockRestore();
      listUsers.mockRestore();
      getIssueCollaborators.mockRestore();
      listAgents.mockRestore();
    },
    search,
    unmount: view.unmount,
  };
  return pane;
}

function drawnRows(): string[] {
  const list = screen.getByRole("listbox", { name: "References" });
  return within(list)
    .queryAllByRole("option")
    .map((option) => {
      const kind = option.getAttribute("data-ref-kind") as RefPickerKind;
      return `${pickerTestKind(kind)}: ${option.querySelector("span span")?.textContent ?? ""}`;
    });
}

/** The one drawn row of `kind`. */
function drawnRow(kind: RefPickerKind): HTMLElement {
  const list = screen.getByRole("listbox", { name: "References" });
  const option = list.querySelector<HTMLElement>(`[data-ref-kind="${kind}"]`);
  if (option === null) throw new Error(`no ${kind} row`);
  return option;
}

/** The line a drawn row draws under its words (`RefRowDetail`): the element after the row's
 *  words, which `drawnRows` reads as the first `span` inside its text column. */
function drawnDetail(kind: RefPickerKind): string {
  return drawnRow(kind).querySelector("span span")?.nextElementSibling?.textContent ?? "";
}

async function field(): Promise<HTMLTextAreaElement> {
  return (await screen.findByLabelText("Comment")) as HTMLTextAreaElement;
}

test("the mention trigger reads parties only, including people outside the issue", async () => {
  const user = userEvent.setup();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await screen.findByRole("listbox", { name: "References" });
  await waitFor(() =>
    expect(drawnRows().sort()).toEqual([
      "Agents: Planner",
      "Agents: Worker",
      "People: alice@example.com",
      "People: bob@example.com",
      "Roles: planner",
      "Roles: reviewer",
    ])
  );
  expect(page.search).not.toHaveBeenCalled();
});

/** Fake live sockets whose Dispatch refuses every view of the roster, as a process of an older
 *  build does (`INVALID_FRAME`): the picker's view of every session then reads
 *  `GET /api/v1/agents` once in its place, through the client its read was started with, so that
 *  route read carries the read's purpose and a row can see who it went as. */
function refuseRosterViews(): FakeLiveSockets {
  return installFakeLiveSockets({
    opensAtOnce: true,
    heard: (socket, frame) => {
      if (frame.type === "subscribe" && frame.view.kind === "agents") {
        socket.receive(errorFrame(frame.sub, "INVALID_FRAME", "view kind agents is unknown"));
      }
    },
  });
}

// A typed key opens no scope of a person's read (`read-purpose.ts`), yet the picker a typed
// trigger opens is a person's search, whose rows wait on its lists. So the picker opens a scope
// itself as it starts reading them. The page's watch of presses is on here, and nothing is pressed:
// the field takes the focus, and the trigger and the letter after it are typed. The agents come
// from the live roster, which sends no request; its view is refused here, so the one request it
// makes, its route read, shows whose read it is.
test("a picker a typed trigger opens reads its lists as the person's", async () => {
  const sockets = refuseRosterViews();
  // Each read the picker sends, as `<purpose> <path>`, with no answer: the row reads only what
  // each named itself.
  const sent: string[] = [];
  const client = new DispatchQueryClient({
    api: createApiClient((input, init) => {
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
      const { promise, reject } = Promise.withResolvers<Response>();
      const signal = init?.signal;
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
    defaultOptions: { queries: { retry: false } },
  });
  const stopWatching = watchReadGestures(client, window);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Host issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const comment = await field();
    act(() => comment.focus());
    await userEvent.setup().keyboard(`${BRACKETS}r`);
    await waitFor(() => expect(sent).toHaveLength(4));
    expect([...sent].sort()).toEqual([
      "interactive /api/v1/agents",
      "interactive /api/v1/issues/CORE-1/collaborators",
      "interactive /api/v1/projects/CORE/architecture",
      "interactive /api/v1/users",
    ]);
  } finally {
    stopWatching();
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
    sockets.restore();
  }
});

/** Each list a picker reads, by the path it is read at, and a background read of it as another
 *  reader of the page starts one: the route read of the roster's view of every session that its
 *  refusal sends (`refuseRosterViews`), or another control's read of the people, the issue's
 *  collaborators or the project's components. */
const PICKER_LISTS = {
  agents: {
    path: "/api/v1/agents",
    start: (client: QueryClient) => client.prefetchQuery(agentRowsQuery()),
  },
  architecture: {
    path: "/api/v1/projects/CORE/architecture",
    start: (client: QueryClient) => client.prefetchQuery(architectureQuery("CORE")),
  },
  collaborators: {
    path: "/api/v1/issues/CORE-1/collaborators",
    start: (client: QueryClient) => client.prefetchQuery(issueCollaboratorsQuery("CORE-1")),
  },
  users: {
    path: "/api/v1/users",
    start: (client: QueryClient) => client.prefetchQuery(usersQuery()),
  },
} as const;

// A list the picker reads can have a background read already out as a typed trigger opens it,
// waiting for a start the budget never hands out. The trigger opens no scope of a person's read,
// and the picker's own observer of the list, there before the trigger enabled it, joins that read
// without promoting it. So the picker asks for each list it starts reading by its key: the read
// already out goes once, as the person's, beside the lists read fresh, and the page's own
// unrelated read still waits. The roster's views are refused in every row, so the agents are one
// of those requests: the route read another reader's refusal left out, or the picker's own.
for (const [list, trigger] of [
  ["agents", "@"],
  ["users", "@"],
  ["collaborators", "@"],
  ["architecture", `${BRACKETS}r`],
] as const) {
  test(`read ownership: a picker a typed trigger opens sends the ${list} read already out once, as the person's, while admission stays shut`, async () => {
    const sockets = refuseRosterViews();
    // Each read the picker sends, as `<purpose> <path>`, with no answer.
    const sent: string[] = [];
    let claims = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        claims += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        (input, init) => {
          sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
          const { promise, reject } = Promise.withResolvers<Response>();
          const signal = init?.signal;
          signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          return promise;
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <Host issueKey="CORE-1" />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const comment = await field();
      const asked = claims + 2;
      act(() => {
        readInBackground(client, () => {
          void client.prefetchQuery(issueCoverageQuery("CORE-2"));
          void PICKER_LISTS[list].start(client);
        });
      });
      await waitFor(() => expect(claims).toBe(asked));
      expect(sent).toEqual([]);

      act(() => comment.focus());
      await userEvent.setup().keyboard(trigger);
      const lists: readonly (keyof typeof PICKER_LISTS)[] =
        trigger === "@"
          ? ["agents", "collaborators", "users"]
          : ["agents", "architecture", "collaborators", "users"];
      const asPerson = lists.map((each) => `interactive ${PICKER_LISTS[each].path}`).sort();
      await waitFor(() =>
        expect([...sent].sort(), `the ${list} read already out was not sent`).toEqual(asPerson)
      );
      expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );
    } finally {
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
    }
  });
}

// The roles a picker offers are the known ones (`role-holders.ts`): a role a session the
// registry lists holds, live or unresponsive, and a role the issue's collaborators record whose
// session has stopped, which is offered as not running.
test("the picker offers a role a listed session holds, unresponsive or not, and the issue's stopped roles", async () => {
  const user = userEvent.setup();
  renderHost({ agents: [planner, { ...worker, roles: ["tester"], state: "unresponsive" }] });

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() =>
    expect(drawnRows().sort()).toEqual([
      "Agents: Planner",
      "Agents: Worker",
      "People: alice@example.com",
      "People: bob@example.com",
      "Roles: planner",
      "Roles: reviewer",
      "Roles: tester",
    ])
  );
});

// A role the issue's collaborators record is known while no session holds it, whatever the
// registry says of the session that last did: here that session is live and claims no role, so
// the role is offered as not running - the one rule the renderer links it by
// (`reference-naming.test.tsx`, "a role whose recorded session runs on without it").
test("the picker offers a recorded role whose session is live and claims no role", async () => {
  const user = userEvent.setup();
  const reviewer = {
    ...worker,
    last_seen: now - 2_000,
    roles: [],
    session_id: "reviewer-session",
    title: "Reviewer",
  };
  renderHost({ agents: [planner, worker, reviewer] });

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() =>
    expect(drawnRows().sort()).toEqual([
      "Agents: Planner",
      "Agents: Reviewer",
      "Agents: Worker",
      "People: alice@example.com",
      "People: bob@example.com",
      "Roles: planner",
      "Roles: reviewer",
    ])
  );
});

test("the issue picker shows keyword results without waiting for whole search", async () => {
  const user = userEvent.setup();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("#relay");

  const list = await screen.findByRole("listbox", { name: "References" });
  await within(list).findByRole("option", { name: /Relay drops a reply/i });
  expect(within(list).queryByRole("option", { name: /I saw the relay drop one/i })).toBeNull();
  expect(within(list).queryByRole("option", { name: /The relay/i })).toBeNull();
  expect(within(list).queryByRole("group")).toBeNull();
  expect(page.search.mock.calls[0]?.[1]).toMatchObject({
    kind: ["issue"],
    keywords_only: true,
    limit: 8,
  });
});

test("whole search keeps the keyword highlight on the same item when the order changes", async () => {
  const user = userEvent.setup();
  const page = renderHost({
    searchAnswer: async (_query, request) =>
      searchResponse(request?.keywords_only ? hitRows : [...hitRows].reverse()),
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}drops a`);

  const list = await screen.findByRole("listbox", { name: "References" });
  await waitFor(() =>
    expect(within(list).getAllByRole("option")[0]?.textContent).toContain("Relay drops a reply")
  );
  await waitFor(() =>
    expect(within(list).getAllByRole("option")[0]?.textContent).toContain(
      "I saw the relay drop one"
    )
  );
  expect(page.search.mock.calls.some((call) => !call[1]?.keywords_only)).toBe(true);
  expect(list.querySelector('[aria-selected="true"]')?.textContent).toContain(
    "Relay drops a reply"
  );
});

/** A document hit for `notes` as the keyword half answers it: the document alone, with no
 *  `block_id`. A search of the present finds a document by its words alone, and its whole answer
 *  names the block its nearest window covers (`block_id`, and the `#b-` fragment its `href`
 *  carries) only for a document among the first matches whose windows fit in the search's window
 *  budget; an earlier serving build can still answer a past-time document hit with the block of
 *  the window its meaning arm matched, so clients keep reading that response. */
const notesDocumentHit: SearchResult = {
  artifact: { name: "notes.md", slug: "notes-md" },
  href: "/issues/CORE-2/artifacts/notes-md?q=notes",
  id: "document-1",
  kind: "document",
  owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
  rank: 0.08,
  snippet: "The <mark>notes</mark> say warm the cache",
};

/** An issue whose title is the query, which the keyword half ranks above the document. */
const notesIssueHit: SearchResult = {
  href: "/issues/CORE-3",
  id: "CORE-3",
  kind: "issue",
  owner: { key: "CORE-3", kind: "issue", status: "open", title: "Notes" },
  rank: 0.1,
  snippet: "<mark>Notes</mark>",
};

test("a whole answer naming a document's block, as a present search's does within its window budget, keeps the document's row and highlight, and adds the block's own row", async () => {
  const user = userEvent.setup();
  const whole = Promise.withResolvers<void>();
  renderHost({
    searchAnswer: async (_query, request) => {
      if (request?.keywords_only) return searchResponse([notesIssueHit, notesDocumentHit]);
      await whole.promise;
      return searchResponse([
        { ...notesDocumentHit, block_id: "intro", href: `${notesDocumentHit.href}#b-intro` },
        notesIssueHit,
      ]);
    },
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}notes`);

  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Notes", "Documents: notes.md"]));
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent("notes.md")
  );

  whole.resolve();
  // The document is still the document - named, ranked and highlighted as it was - and the
  // block the meaning search matched is a row of its own kind beside it.
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Documents: notes.md",
      "Issues: Notes",
      "Document blocks: The notes say warm the cache",
    ])
  );
  // The block's line names the document that holds it, then where the block is.
  expect(drawnDetail("document-block")).toBe("notes.md · CORE-2 notes-md block");
  expect(screen.getByRole("option", { selected: true })).toHaveTextContent("notes.md");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/artifact/notes-md"));

  await user.clear(comment);
  await user.keyboard(`${BRACKETS}notes`);
  await waitFor(() =>
    expect(drawnRows()).toContain("Document blocks: The notes say warm the cache")
  );
  await user.click(screen.getByRole("option", { name: /The notes say warm the cache/ }));
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/artifact/notes-md#b-intro"));
});

test("a whole answer that names no document block, as a present search's does past its window budget, keeps the document's row and adds no block row", async () => {
  const user = userEvent.setup();
  const whole = Promise.withResolvers<void>();
  renderHost({
    searchAnswer: async (_query, request) => {
      if (request?.keywords_only) return searchResponse([notesIssueHit, notesDocumentHit]);
      await whole.promise;
      return searchResponse([notesDocumentHit, notesIssueHit]);
    },
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}notes`);

  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Notes", "Documents: notes.md"]));
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent("notes.md")
  );

  whole.resolve();
  // The whole answer's order is drawn, so the list is the whole answer's, and it holds the
  // document's row alone: no block row, since the hit names no block.
  await waitFor(() => expect(drawnRows()).toEqual(["Documents: notes.md", "Issues: Notes"]));
  expect(screen.getByRole("option", { selected: true })).toHaveTextContent("notes.md");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/artifact/notes-md"));
});

test("the matched part of a document-backed ask links to the part, not the document anchor", async () => {
  const user = userEvent.setup();
  const hit: SearchResult = {
    href: "/issues/CORE-2/artifacts/notes-md#b-question",
    id: "ask-1",
    kind: "ask",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 1,
    snippet: "Retry after the relay returns",
  };
  renderHost({
    searchAnswer: async (_query, request) =>
      searchResponse([request?.keywords_only ? hit : { ...hit, block_id: "answer" }]),
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}retry`);
  await waitFor(() => expect(drawnRows()).toContain("Ask parts: Retry after the relay returns"));
  // An ask is worded by the words that matched, which the part's own row already draws: the
  // part's line names the ask by its address alone, and never draws those words twice.
  expect(drawnDetail("ask-part")).toBe("CORE-2 ask block");
  await user.keyboard("{ArrowDown}{Enter}");
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/ask/ask-1#b-answer"));
});

for (const [code, message] of [
  [
    "SEARCH_BUSY",
    "every meaning-search slot was held, so the meaning half of this search never ran, and a search by keywords alone found nothing: its result is unknown, and this is not an empty result",
  ],
  [
    "SEARCH_TIMEOUT",
    "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound",
  ],
] as const) {
  test(`a whole search that returns ${code} reports the failure without hiding keyword results`, async () => {
    const user = userEvent.setup();
    renderHost({
      searchAnswer: async (_query, request) => {
        if (!request?.keywords_only) {
          throw new ApiError(503, { code, error: message });
        }
        return searchResponse(hitRows);
      },
    });
    const comment = await field();
    await user.click(comment);
    await user.keyboard("#relay");
    const list = await screen.findByRole("listbox", { name: "References" });
    await within(list).findByText(message);
    expect(within(list).getByRole("option", { name: /Relay drops a reply/ })).toBeInTheDocument();
  });
}

test("the graph trigger mixes indexed and local matches in one list", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);

  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Issues: Relay drops a reply",
      "Comments: I saw the relay drop one",
      "Components: The relay",
    ])
  );
  await user.clear(comment);
  await user.keyboard(`${BRACKETS}plan`);
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
});

/** A hit of each kind the search route ranks, each holding the word the query is: the issue and
 *  the comment of `hitRows`, and a document, an ask and a message of the same issue. */
const everyKindHits: SearchResult[] = [
  ...hitRows,
  {
    artifact: { name: "notes.md", slug: "notes-md" },
    href: "/issues/CORE-2/artifacts/notes-md",
    id: "document-1",
    kind: "document",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.08,
    snippet: "Notes on the <mark>relay</mark>",
  },
  {
    href: "/issues/CORE-2/asks/ask-1",
    id: "ask-1",
    kind: "ask",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.07,
    snippet: "Should the <mark>relay</mark> retry?",
  },
  {
    href: "/issues/CORE-2/messages/message-1",
    id: "message-1",
    kind: "message",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.06,
    snippet: "The <mark>relay</mark> is back",
  },
];

/** Each kind that holds blocks, and the kind its blocks are listed under. */
const BLOCK_HOLDERS = [
  ["document", "document-block"],
  ["ask", "ask-part"],
  ["comment", "comment-block"],
  ["message", "message-block"],
] as const satisfies readonly (readonly [RefPickerKind, RefPickerKind])[];

/** The four block kinds, which share one glyph by design, each under its own name
 *  (`kind-icons.tsx`): a block is a part of the node above it. */
const BLOCK_KINDS: readonly RefPickerKind[] = BLOCK_HOLDERS.map(([, block]) => block);

/** One drawn row: its kind (`data-ref-kind`), and the icon it wears - the label the icon carries
 *  for a reader who cannot see it (its `<title>`), and its glyph, written as the tag and the
 *  attributes of each shape it draws. */
interface DrawnIcon {
  readonly glyph: string;
  readonly kind: RefPickerKind;
  readonly label: string;
}

/** The icon each row of the open list wears, in the order the rows are drawn. A row with no icon
 *  reads as an empty label and an empty glyph. */
function drawnIcons(): DrawnIcon[] {
  const list = screen.getByRole("listbox", { name: "References" });
  return within(list)
    .getAllByRole("option")
    .map((option) => {
      const kind = option.getAttribute("data-ref-kind") as RefPickerKind;
      const icon = Array.from(option.children).find(
        (child) => child.tagName.toLowerCase() === "svg"
      );
      const parts = Array.from(icon?.children ?? []);
      const label = parts.find((part) => part.tagName.toLowerCase() === "title")?.textContent ?? "";
      const glyph = parts
        .filter((part) => part.tagName.toLowerCase() !== "title")
        .map((shape) => {
          const attributes = shape
            .getAttributeNames()
            .sort()
            .map((name) => `${name}=${shape.getAttribute(name)}`);
          return `${shape.tagName.toLowerCase()}(${attributes.join(" ")})`;
        })
        .join(" ");
      return { glyph, kind, label };
    });
}

/** Clicks the control that lists the blocks of a holder. */
async function openBlocks(user: UserEvent, kind: RefPickerKind) {
  const option = drawnRow(kind);
  await user.click(
    within(option).getByRole("button", { name: REF_PICKER_PARTS_WORDS.blocks.control })
  );
}

test("each row has its own kind's icon in the flat list", async () => {
  const user = userEvent.setup();
  renderHost({ searchAnswer: async () => searchResponse(everyKindHits) });
  const seen: DrawnIcon[] = [];

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");
  await waitFor(() => expect(drawnRows()).toContain("People: bob@example.com"));
  seen.push(...drawnIcons());

  await user.clear(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Issues: Relay drops a reply",
      "Comments: I saw the relay drop one",
      "Documents: notes.md",
      "Asks: Should the relay retry?",
      "Messages: The relay is back",
      "Components: The relay",
    ])
  );
  seen.push(...drawnIcons());
  for (const [holder, block] of BLOCK_HOLDERS) {
    await openBlocks(user, holder);
    await waitFor(() =>
      expect(drawnRows()).toContain(`${pickerTestKind(block)}: The first words of the block`)
    );
    seen.push(...drawnIcons());
  }

  const worn = new Map<RefPickerKind, { glyphs: Set<string>; labels: Set<string> }>();
  for (const { glyph, kind, label } of seen) {
    const icons = worn.get(kind) ?? { glyphs: new Set<string>(), labels: new Set<string>() };
    icons.glyphs.add(glyph);
    icons.labels.add(label);
    worn.set(kind, icons);
  }
  // Every kind the picker reaches was drawn.
  expect([...worn.keys()].sort()).toEqual([...REF_PICKER_KINDS].sort());
  const glyphOf = new Map<RefPickerKind, string>();
  for (const [kind, icons] of worn) {
    // Every row of a kind wears one icon, which carries that kind's own name.
    expect([...icons.labels], `the label ${kind}'s icon carries`).toEqual([
      REF_PICKER_KIND_NAMES[kind],
    ]);
    const glyphs = [...icons.glyphs];
    expect(glyphs, `the glyphs ${kind}'s rows draw`).toHaveLength(1);
    expect(glyphs[0], `${kind}'s rows draw no glyph`).not.toBe("");
    glyphOf.set(kind, glyphs[0] ?? "");
  }
  // And the glyph is the kind's own: no two kinds draw the same one, but the four block kinds.
  const shared = [...glyphOf].flatMap(([kind, glyph]) =>
    [...glyphOf]
      .filter(
        ([other, theirs]) =>
          other > kind &&
          theirs === glyph &&
          !(BLOCK_KINDS.includes(kind) && BLOCK_KINDS.includes(other))
      )
      .map(([other]) => `${kind} and ${other}`)
  );
  expect(shared, "kinds that draw one glyph").toEqual([]);
});

test("the picker filters as the reader types, moves with the arrows and takes the row on Enter", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");
  await screen.findByRole("listbox", { name: "References" });

  await waitFor(() => expect(drawnRows()).toHaveLength(6));

  await user.keyboard("worker");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Worker"]));

  await user.keyboard("{Backspace}".repeat("worker".length));
  await waitFor(() => expect(drawnRows()).toHaveLength(6));
  // The first row is highlighted until the reader moves; one step down takes the second.
  const options = screen.getAllByRole("option");
  expect(options[0]?.getAttribute("aria-selected")).toBe("true");
  await user.keyboard("{ArrowDown}");
  await waitFor(() =>
    expect(screen.getAllByRole("option")[1]?.getAttribute("aria-selected")).toBe("true")
  );
  await user.keyboard("{ArrowUp}{ArrowUp}");
  await waitFor(() =>
    expect(screen.getAllByRole("option")[5]?.getAttribute("aria-selected")).toBe("true")
  );

  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(comment.value).toBe("[@bob@example.com](dispatch://person/bob@example.com)")
  );
});

test("typing that keeps the active option's id and position does not scroll it again", async () => {
  const user = userEvent.setup();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  try {
    renderHost();
    const comment = await field();
    await user.click(comment);
    await user.keyboard("@");
    await waitFor(() => expect(drawnRows()).toHaveLength(6));

    const first = screen.getByRole("option", { selected: true });
    expect(placed).toHaveBeenLastCalledWith(first, { block: "nearest" });
    placed.mockClear();

    // Filtering redraws the list, but Planner remains the active option.
    await user.keyboard("plann");
    expect(screen.getByRole("option", { selected: true })).toBe(first);
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]);
    expect(placed).not.toHaveBeenCalled();

    await user.keyboard("{ArrowDown}");
    const second = screen.getByRole("option", { selected: true });
    expect(second.id).not.toBe(first.id);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(second, { block: "nearest" });

    // Returning to an earlier id is a new selection too.
    await user.keyboard("{ArrowUp}");
    expect(placed).toHaveBeenCalledTimes(2);
    expect(placed).toHaveBeenLastCalledWith(first, { block: "nearest" });
  } finally {
    placed.mockRestore();
  }
});

test("a kept active option scrolls again when a refreshed party list moves its position", async () => {
  const user = userEvent.setup();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  try {
    renderHost();
    const comment = await field();
    await user.click(comment);
    await user.keyboard("@");
    await waitFor(() => expect(drawnRows()).toHaveLength(6));
    await user.keyboard("{ArrowDown}");

    const active = screen.getByRole("option", { selected: true });
    expect(active).toHaveTextContent("Worker");
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    placed.mockClear();

    // A newly seen agent sorts ahead of both existing sessions; the selected session stays.
    await serveRegistry([
      planner,
      worker,
      {
        ...worker,
        last_seen: planner.last_seen + 1_000,
        session_id: "observer-session",
        title: "Observer",
      },
    ]).agents.send();
    await waitFor(() =>
      expect(drawnRows().slice(0, 3)).toEqual([
        "Agents: Observer",
        "Agents: Planner",
        "Agents: Worker",
      ])
    );

    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(screen.getAllByRole("option").indexOf(active)).toBe(2);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });
  } finally {
    placed.mockRestore();
  }
});

test("a kept active option scrolls when a preceding directory grows at the same id and index", async () => {
  const user = userEvent.setup();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  try {
    renderHost({ noTooltips: true });
    const comment = await field();
    await user.click(comment);
    await user.keyboard("@");
    await waitFor(() => expect(drawnRows()).toHaveLength(6));
    await user.keyboard("{ArrowDown}");
    const active = screen.getByRole("option", { selected: true });
    const before = screen.getAllByRole("option")[0];
    expect(active).toHaveTextContent("Worker");
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    expect(before).toHaveTextContent(planner.dir);
    expect(before?.querySelector("[title]")).toBeNull();
    placed.mockClear();

    const directory = "/workspaces/a-directory-with-wrapped-details/".repeat(20);
    await serveRegistry([{ ...planner, dir: directory }, worker]).agents.send();
    await waitFor(() => expect(before).toHaveTextContent(directory));
    expect(screen.getAllByRole("option")[0]).toBe(before);
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });

    // A new answer with the same prefix content needs no second placement. Dispatch sends a view
    // again only where a fact of it moved, so the answer moves one that no row draws: the
    // planner's count of open asks.
    placed.mockClear();
    await serveRegistry([{ ...planner, dir: directory, open_asks: 1 }, worker]).agents.send();
    expect(placed).not.toHaveBeenCalled();

    // The active row's own wrapped detail can grow without changing its place, too.
    await serveRegistry([
      { ...planner, dir: directory },
      { ...worker, dir: directory },
    ]).agents.send();
    await waitFor(() => expect(active).toHaveTextContent(directory));
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });
  } finally {
    placed.mockRestore();
  }
});

test("Tab takes the highlighted row, and a party is written as the mention naming the party", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));

  await user.keyboard("{Tab}");
  await waitFor(() => expect(comment.value).toBe("[@Planner](dispatch://agent/planner-session)"));
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("a pick keeps the text after the caret", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("see  and the rest");
  comment.setSelectionRange("see ".length, "see ".length);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));

  await user.keyboard("{Enter}");
  await waitFor(() =>
    expect(comment.value).toBe("see [@Planner](dispatch://agent/planner-session) and the rest")
  );
});

test("Escape closes the picker and leaves the character the reader typed", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@pl");
  await screen.findByRole("listbox", { name: "References" });

  await user.keyboard("{Escape}");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
  expect(comment.value).toBe("@pl");
  // It stays shut while the reader writes on after the character it left.
  await user.keyboard("anner");
  expect(comment.value).toBe("@planner");
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("a space typed before a row is taken closes the picker, leaving a heading a heading", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("#");
  await screen.findByRole("listbox", { name: "References" });

  await user.keyboard(" Heading");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
  expect(comment.value).toBe("# Heading");
});

// The rows an earlier answer drew stand in while a query typed on from it waits for its own
// answer, which is what keeps the list painted between the words of one trigger.
test("a query typed on past a space keeps its first word's rows until its own answer comes", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Issues: Relay drops a reply"));

  await user.keyboard(" drops");
  expect(drawnRows()).toContain("Issues: Relay drops a reply");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
});

test("Enter cannot insert a held first-word result over the rest of the sentence", async () => {
  const user = userEvent.setup();
  const later = Promise.withResolvers<void>();
  renderHost({
    searchAnswer: async (query) => {
      if (query === "relay") return searchResponse(hitRows);
      await later.promise;
      return searchResponse([]);
    },
  });
  try {
    const comment = await field();
    await user.click(comment);
    await user.keyboard("#relay");
    await waitFor(() => expect(drawnRows()).toContain("Issues: Relay drops a reply"));
    await user.keyboard(" is broken{Enter}");
    expect(comment.value).toContain("#relay is broken");
    expect(comment.value).not.toContain("dispatch://");
  } finally {
    later.resolve();
  }
});

test("Enter cannot take the old issue while a longer key is still in flight", async () => {
  const user = userEvent.setup();
  const later = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  renderHost({
    searchAnswer: async (query) => {
      if (query === "42") return searchResponse(hitRows);
      if (query === "4217") started.resolve();
      await later.promise;
      return searchResponse([]);
    },
  });
  try {
    const comment = await field();
    await user.click(comment);
    await user.keyboard("#42");
    await waitFor(() => expect(drawnRows()).toContain("Issues: Relay drops a reply"));
    await user.keyboard("17");
    await settleRefPickerSearch();
    await started.promise;
    await user.keyboard("{Enter}");
    expect(comment.value).toContain("#4217");
    expect(comment.value).not.toContain("dispatch://");
  } finally {
    later.resolve();
  }
});

test("a current local component can be picked while the server answer is held", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  renderHost({
    searchAnswer: async (query) => {
      if (query === "The") return searchResponse(hitRows);
      if (query === "The relay") started.resolve();
      await answer.promise;
      return searchResponse([]);
    },
  });
  try {
    const comment = await field();
    await user.click(comment);
    await user.keyboard(`${BRACKETS}The`);
    await waitFor(() => expect(drawnRows()).toContain("Issues: Relay drops a reply"));
    await user.keyboard(" relay");
    await settleRefPickerSearch();
    await started.promise;
    expect(drawnRows()).toContain("Components: The relay");
    await user.keyboard("{Enter}");
    expect(comment.value).toBe("dispatch://CORE/component/relay");
  } finally {
    answer.resolve();
  }
});

// An answer of the trigger the reader already picked from is no row of the next one: shown
// while the next query's answer is out, it would be what Tab takes.
test("a new trigger shows no row of the trigger before it while its own answer is out", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("#relay");
  await waitFor(() => expect(drawnRows()).toEqual(["Issues: Relay drops a reply"]));
  await user.keyboard("{Tab}");
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2"));

  comment.setSelectionRange(comment.value.length, comment.value.length);
  await user.keyboard(" and #ca");
  expect(screen.queryByRole("option", { name: /Relay drops a reply/ })).toBeNull();
  await user.keyboard("{Tab}");
  expect(comment.value).toBe("dispatch://CORE-2 and #ca");
});

test("a trigger that is not at a word boundary opens nothing", async () => {
  const user = userEvent.setup();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("mail alice@example.com");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("a node's row lists its blocks from its part_of backlinks, and a block pick is the bare address", async () => {
  const user = userEvent.setup();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop one"));

  await user.click(screen.getByRole("button", { name: "Blocks" }));

  await waitFor(() =>
    expect(page.getReferences).toHaveBeenCalledWith("dispatch://CORE-2/comment/comment-1", {
      kind: "part_of",
    })
  );
  await waitFor(() =>
    expect(drawnRows()).toContain("Comment blocks: The first words of the block")
  );
  // The comment is worded by the words its search matched, which change with the query: the
  // block's line names the comment by its address alone.
  expect(drawnDetail("comment-block")).toBe("CORE-2 comment block");

  await user.click(screen.getByRole("option", { name: /The first words/ }));
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/comment/comment-1#b-block-1"));
});

test("an agent's row lists its conversation's documents, and a document pick is its address", async () => {
  const user = userEvent.setup();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  // A role holds no documents of its own: only the session's row opens any.
  expect(screen.getAllByRole("button", { name: "Documents" })).toHaveLength(1);
  expect(page.listAgentArtifacts).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "Documents" }));

  await waitFor(() => expect(page.listAgentArtifacts).toHaveBeenCalledWith("planner-session"));
  await waitFor(() =>
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner", "Documents: shot.png"])
  );
  // A file holds no blocks, so its row opens nothing.
  expect(screen.getAllByRole("button", { name: "Documents" })).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Blocks" })).not.toBeInTheDocument();

  await user.click(screen.getByRole("option", { name: /^shot\.png/ }));
  await waitFor(() =>
    expect(comment.value).toBe("dispatch://agent/planner-session/artifact/shot-png")
  );
});

test("ArrowRight on an agent's row lists its documents, and Enter takes one", async () => {
  const user = userEvent.setup();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));

  await user.keyboard("{ArrowRight}");

  await waitFor(() => expect(page.listAgentArtifacts).toHaveBeenCalledWith("planner-session"));
  await waitFor(() =>
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner", "Documents: shot.png"])
  );
  await user.keyboard("{ArrowDown}{ArrowDown}{Enter}");
  await waitFor(() =>
    expect(comment.value).toBe("dispatch://agent/planner-session/artifact/shot-png")
  );
});

// An agent's row offers its documents before any read says whether it holds one, so an opened
// row that lists none says so, rather than reading as a control that did nothing. ArrowLeft
// closes the opened row, and the note with it.
test("an agent whose conversation holds no file says so when its documents are opened", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  page.listAgentArtifacts.mockResolvedValue([]);

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));

  await user.keyboard("{ArrowRight}");

  await waitFor(() => expect(page.listAgentArtifacts).toHaveBeenCalledWith("planner-session"));
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-no-parts").textContent).toBe(
      REF_PICKER_PARTS_WORDS.documents.none
    )
  );
  expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]);

  await user.keyboard("{ArrowLeft}");
  await waitFor(() => expect(screen.queryByTestId("ref-picker-no-parts")).not.toBeInTheDocument());
  expect(comment.value).toBe("@plann");
});

test("a box with no issue offers everyone who has signed in", async () => {
  const user = userEvent.setup();
  const page = renderHost({ noIssue: true });

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() => expect(drawnRows()).toContain("People: bob@example.com"));
  expect(page.getIssueCollaborators).not.toHaveBeenCalled();
  expect(page.listUsers).toHaveBeenCalledTimes(1);
});

test("the list says it is loading, that nothing matches, and that Dispatch is unreachable", async () => {
  const user = userEvent.setup();
  const slow = Promise.withResolvers<SearchResponse>();
  const page = renderHost({ agents: [], searchAnswer: () => slow.promise });
  page.getIssueCollaborators.mockResolvedValue({ ...collaborators, agents: [], people: [] });
  page.getArchitecture.mockRejectedValue(new ApiError(404, { code: "SOURCE_NOT_FOUND" }));

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);

  // Nothing of its own to list, and the search is still out: the list says it is loading.
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-loading").textContent).toBe(REF_PICKER_WORDS.loading)
  );

  slow.resolve(searchResponse([]));
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-empty").textContent).toBe(REF_PICKER_WORDS.empty)
  );

  // A read that failed is not an empty list: it says the read failed.
  page.search.mockRejectedValue(new Error("network error"));
  await user.keyboard("x");
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-unreachable").textContent).toBe(
      REF_PICKER_WORDS.unreachable
    )
  );
});

// The case the roles nobody runs are offered for: every agent of the issue has stopped, so the
// live list answers with no agent and the picker holds those roles alone, as not running. It must
// not say that nothing matches under the rows it is showing.
test("a picker holding only stopped roles does not say no agent matches", async () => {
  const user = userEvent.setup();
  const page = renderHost({ agents: [] });
  page.getIssueCollaborators.mockResolvedValue({ ...collaborators, people: [] });
  page.listUsers.mockResolvedValue([]);
  page.getArchitecture.mockRejectedValue(new ApiError(404, { code: "SOURCE_NOT_FOUND" }));

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() => expect(drawnRows()).toEqual(["Roles: reviewer"]));
  expect(screen.getByRole("option")).toHaveTextContent(
    "Reviewer · reviewer · not running, not told"
  );
  expect(screen.queryByTestId("ref-picker-empty")).not.toBeInTheDocument();
  expect(screen.queryByTestId("agent-list-unreachable")).not.toBeInTheDocument();
});

// A role is offered as not running only where a live list that answered names nobody holding
// it: a list whose read failed says nothing of who is absent. So while it has failed, the picker
// offers none of the roles the issue records, and says the list could not load where the agent
// and role rows would be.
test("the picker adds no stopped option while the live agents list failed", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  serveRegistry(new Error("listener down"));

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() =>
    expect(screen.getByTestId("agent-list-unreachable").textContent).toBe(
      REF_PICKER_PARTY_WORDS.unreachable
    )
  );
  expect(page.getIssueCollaborators).toHaveBeenCalledWith("CORE-1");
  await waitFor(() =>
    expect(drawnRows()).toEqual(["People: alice@example.com", "People: bob@example.com"])
  );
});

// The agent list is Envoy's, and its failure is said by its own line alone: with every Dispatch
// read answering, a query no row matches says neither that Dispatch is unreachable nor that
// nothing matches, since which agent and role rows match is not known, as the mention
// suggestions it replaced drew the listener's line alone. A Dispatch read that fails beside it
// still says so.
test("an agent list that failed is said by its own line alone, never as Dispatch unreachable", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  serveRegistry(new Error("listener down"));

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@nobody");

  expect(page.search).not.toHaveBeenCalled();
  await waitFor(() => expect(screen.queryAllByRole("option")).toHaveLength(0));
  await waitFor(() =>
    expect(screen.getByTestId("agent-list-unreachable").textContent).toBe(
      REF_PICKER_PARTY_WORDS.unreachable
    )
  );
  expect(screen.queryByTestId("ref-picker-unreachable")).not.toBeInTheDocument();
  expect(screen.queryByTestId("ref-picker-empty")).not.toBeInTheDocument();

  page.listUsers.mockRejectedValue(new Error("network error"));
  await act(async () => {
    await page.client.refetchQueries({ queryKey: ["users"] });
  });
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-unreachable").textContent).toBe(
      REF_PICKER_WORDS.unreachable
    )
  );
  expect(screen.getByTestId("agent-list-unreachable").textContent).toBe(
    REF_PICKER_PARTY_WORDS.unreachable
  );
});

// A refilling agent list keeps the rows an earlier read gave and never says that nothing
// matches: it says the list is refilling instead, where the agent and role rows are read from,
// under a query that matches no row as under none.
test("mention suggestions say the agent list is refilling instead of that no agent matches", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");
  await waitFor(() => expect(drawnRows()).toContain("Agents: Planner"));
  await serveRegistry(
    new ApiError(503, { code: "ENVOY_REFILLING", error: "The agent list is refilling." })
  ).agents.send();
  await waitFor(() =>
    expect(screen.getByTestId("agent-list-refilling").textContent).toBe(AGENT_LIST_REFILLING)
  );
  expect(drawnRows()).toContain("Agents: Planner");
  expect(screen.queryByTestId("ref-picker-empty")).not.toBeInTheDocument();
  // The row kept from the earlier read draws its agent's running state as unknown, never as not
  // running, while the list it would be judged by is refilling.
  const kept = screen.getByRole("option", { name: /^Planner/ });
  expect(
    kept.querySelector('[data-agent-name="planner-session"]')?.getAttribute("data-agent-state")
  ).toBe("unknown");

  await user.keyboard("nobody");
  expect(page.search).not.toHaveBeenCalled();
  await waitFor(() => expect(screen.queryAllByRole("option")).toHaveLength(0));
  expect(screen.getByTestId("agent-list-refilling")).toBeInTheDocument();
  expect(screen.queryByTestId("ref-picker-empty")).not.toBeInTheDocument();
});

// A row is an option inside a listbox, which owns only options, so the agent in it is drawn with
// its running state and no link: a session's row by its name, and a role's row by its holder.
test("the mention picker draws each agent with its state and no link", async () => {
  const user = userEvent.setup();
  renderHost();
  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  const list = screen.getByRole("listbox", { name: "References" });
  for (const option of within(list).getAllByRole("option")) {
    const agent = option.querySelector('[data-agent-name="planner-session"]');
    expect(agent?.textContent, option.textContent ?? "").toBe("Planner");
    await waitFor(() => expect(agent?.getAttribute("data-agent-state")).toBe("running"));
  }
  expect(list.querySelector("a")).toBeNull();
});

// A session's row is named by the session's name, which for a session with no title is the short
// form `session:<8>…` that two sessions may share, so the row carries the session's full id as
// its tooltip and accessible description. A role's row is named by its role, and carries none.
test("a session's row has its full id as its title and description, and a role's row has none", async () => {
  const user = userEvent.setup();
  const twins = ["twin-session-one", "twin-session-two"];
  renderHost({
    agents: twins.map((session_id, index) => ({
      ...worker,
      roles: index === 0 ? ["planner"] : [],
      session_id,
      title: "",
    })),
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");
  const list = await screen.findByRole("listbox", { name: "References" });
  const sessions = await within(list).findAllByRole("option", { name: /^session:twin-ses…/ });
  expect(sessions.map((option) => option.title).sort()).toEqual(twins);
  for (const option of sessions) {
    // The title is the id of the session the row draws.
    expect(option.querySelector(`[data-agent-name="${option.title}"]`)).not.toBeNull();
    expect(option).toHaveAccessibleDescription(option.title);
  }
  const role = within(list).getByRole("option", { name: /^planner/ });
  expect(role).not.toHaveAccessibleDescription();
  expect(role.hasAttribute("title")).toBe(false);
});

/** A comment's hit whose snippet is `snippet`, with the tree the server read it into where the
 *  test gives one, numbered so several can stand in one answer. */
function commentHit(index: number, snippet: string, snippetTree?: DisplayTree): SearchResult {
  return {
    href: `/issues/CORE-2/comments/comment-${index}`,
    id: `comment-${index}`,
    kind: "comment",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.1 - index / 100,
    snippet,
    ...(snippetTree === undefined ? {} : { snippet_tree: snippetTree }),
  };
}

/** A text of the display-tree fixture `pmdoc`'s `TestWebDisplayFixture` writes: its markdown,
 *  with the sentinels the search marks a match with, and the trees the server reads its snippet
 *  into, in the body mode for a comment's or a message's text. */
interface FixtureText {
  readonly name: string;
  readonly markdown: string;
  readonly snippet?: DisplayTree;
  readonly body_snippet?: DisplayTree;
}

/** The fixture text `name` as a search hit carries it: its snippet as the route writes one
 *  (`markSnippet`, api/search.go), HTML-escaped as Go's `html.EscapeString` escapes it and each
 *  sentinel a `<mark>` tag, and its tree read as `tree` names. */
function fixtureHit(
  name: string,
  tree: "snippet" | "body_snippet"
): Required<Pick<SearchResult, "snippet" | "snippet_tree">> {
  const text = (fixtures as FixtureText[]).find((each) => each.name === name);
  const read = text?.[tree];
  if (text === undefined || read === undefined) {
    throw new Error(`the display-tree fixture holds no ${tree} of ${name}`);
  }
  const snippet = text.markdown
    .replaceAll("&", "&amp;")
    .replaceAll("'", "&#39;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&#34;")
    .replaceAll("\uE000", "<mark>")
    .replaceAll("\uE001", "</mark>");
  return { snippet, snippet_tree: read };
}

/** A comment's hit on the fixture's body `name`, with the tree the server read it into in the
 *  body mode. */
function bodyHit(index: number, name: string): SearchResult {
  const { snippet, snippet_tree } = fixtureHit(name, "body_snippet");
  return commentHit(index, snippet, snippet_tree);
}

/** The id of the row a search hit at `href` of `kind` is drawn as: its kind and the address its
 *  row writes (`searchRows`, useRefPicker.ts). */
function hitRowId(kind: RefPickerKind, href: string): string {
  const route = nodeRouteFromHref(href);
  if (route === undefined) throw new Error(`${href} names no node`);
  return `ref-picker-${kind}-${buildDispatchReference(route)}`;
}

/** The id of the row of comment hit `index` (`commentHit`). */
function commentRowId(index: number): string {
  return hitRowId("comment", `/issues/CORE-2/comments/comment-${index}`);
}

// A row is an option the reader takes, which holds no link, so a hit worded with its record's
// own text draws that text's plain words from the tree the server read it into: its formatting
// gone, and a mention read as the party's current name rather than as its Markdown.
test("a hit's row reads its snippet as its plain words", async () => {
  const user = userEvent.setup();
  const snippet = "I saw **the relay** drop [@Old](dispatch://agent/planner-session)";
  renderHost({
    searchAnswer: async () => searchResponse([commentHit(1, snippet, displayTree(snippet))]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop @Planner"));
});

// The head of a block, which its node's `part_of` backlink carries with its tree, is drawn the
// same way.
test("a block's row reads its excerpt as its plain words", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  const text = "Ask *the planner*: [@Old](dispatch://agent/planner-session)";
  const [edge] = blocks.edges ?? [];
  if (edge === undefined) throw new Error("the fixture holds no block");
  page.getReferences.mockResolvedValue({
    ...blocks,
    edges: [{ ...edge, excerpt: { text, text_tree: displayTree(text) } }],
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop one"));
  await user.click(screen.getByRole("button", { name: "Blocks" }));
  await waitFor(() => expect(drawnRows()).toContain("Comment blocks: Ask the planner: @Planner"));
});

// A hit the server sent no tree for is drawn as its words written, cut to one line where no
// reference crosses the cut: a cut that would land in a mention's link, in an address or in a
// bare key moves back to its start, so the row never ends in half of one. A snippet that holds
// none is cut by length, as it always was.
test("a hit's row drawn as written is cut where no reference crosses the cut", async () => {
  const user = userEvent.setup();
  // 108 characters, so a reference written after them crosses the 120th.
  const lead = "relay ".repeat(18);
  const plain = "relay ".repeat(30).trim();
  renderHost({
    searchAnswer: async () =>
      searchResponse([
        commentHit(1, `${lead}[@Planner](dispatch://agent/planner-session) after`),
        commentHit(2, `${lead}dispatch://CORE-1/spec after`),
        commentHit(3, `${lead}CORE-1234567 after`),
        commentHit(4, plain),
      ]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  const head = `Comments: ${lead.trimEnd()}…`;
  await waitFor(() =>
    expect(drawnRows().filter((row) => row.startsWith("Comments:"))).toEqual([
      head,
      head,
      head,
      `Comments: ${plain.slice(0, 119)}…`,
    ])
  );
});

// A comment or message hit's label, which the row draws before the reader's engine answers, is
// the words of the tree the server read its snippet into as a body, so Legion's footer is no word
// of it; a hit with no tree drops the footer through proof-editor's own rule. A document hit
// keeps its name.
test("a comment or message hit's label drops Legion's footer, and a document hit keeps its name", async () => {
  const user = userEvent.setup();
  const labels = new Map<string, string>();
  const documentHit: SearchResult = {
    artifact: { name: "notes.md", slug: "notes-md" },
    href: "/issues/CORE-2/artifacts/notes-md",
    id: "document-1",
    kind: "document",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.08,
    ...fixtureHit("a-document-with-a-footer", "snippet"),
  };
  const messageHit: SearchResult = {
    href: "/issues/CORE-2/messages/message-1",
    id: "message-1",
    kind: "message",
    owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
    rank: 0.07,
    ...fixtureHit("body-a-message-with-a-footer", "body_snippet"),
  };
  renderHost({
    onRows: (rows) => {
      for (const row of rows) labels.set(row.id, row.label);
    },
    searchAnswer: async () =>
      searchResponse([
        bodyHit(1, "body-a-comment-with-a-footer"),
        commentHit(2, fixtureHit("body-a-comment-with-a-footer", "body_snippet").snippet),
        messageHit,
        documentHit,
      ]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() =>
    expect(
      drawnRows().filter(
        (row) =>
          row.startsWith("Comments:") || row.startsWith("Messages:") || row.startsWith("Documents:")
      )
    ).toEqual([
      "Comments: I saw the relay drop one",
      "Comments: I saw the relay drop one",
      "Messages: The relay is back",
      "Documents: notes.md",
    ])
  );
  expect(labels.get(commentRowId(1))).toBe("I saw the relay drop one");
  expect(labels.get(commentRowId(2))).toBe("I saw the relay drop one");
  expect(labels.get(hitRowId("message", messageHit.href))).toBe("The relay is back");
  expect(labels.get(hitRowId("document", documentHit.href))).toBe("notes.md");
});

// A `<!--` in a code span is the characters a body shows, so it opens no comment in a label
// either; a comment outside code still drops.
test("a comment hit whose snippet holds `<!--` in a code span keeps the words after it in its label", async () => {
  const user = userEvent.setup();
  const labels = new Map<string, string>();
  renderHost({
    onRows: (rows) => {
      for (const row of rows) labels.set(row.id, row.label);
    },
    searchAnswer: async () =>
      searchResponse([
        bodyHit(1, "body-an-opener-in-a-code-span"),
        bodyHit(2, "body-an-opener-in-a-code-span-and-a-footer"),
      ]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}comment`);
  await waitFor(() =>
    expect(drawnRows()).toContain("Comments: Write <!-- to open a comment and --> to close it")
  );
  expect(labels.get(commentRowId(1))).toBe("Write <!-- to open a comment and --> to close it");
  expect(labels.get(commentRowId(2))).toBe("Write <!-- to open a comment and --> to close it");
});

// Inline raw HTML other than a comment reads as its literal characters in a body, so a comment
// hit's label keeps it: the body-mode tree holds the tag as an `html` node's `attrs.value`.
test("a comment hit with a tree keeps inline raw HTML in its label", async () => {
  const user = userEvent.setup();
  const labels = new Map<string, string>();
  renderHost({
    onRows: (rows) => {
      for (const row of rows) labels.set(row.id, row.label);
    },
    searchAnswer: async () => searchResponse([bodyHit(1, "body-a-tag-in-a-sentence")]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}fallback`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: Fix <Suspense> fallback"));
  expect(labels.get(commentRowId(1))).toBe("Fix <Suspense> fallback");
});

// Whichever of a comment or a code span opens first wins: a code span written inside an HTML
// comment drops with the comment, and a backtick inside a dropped comment does not pair with one
// after it.
test("a comment hit whose snippet holds a code span inside an HTML comment drops the whole comment", async () => {
  const user = userEvent.setup();
  const labels = new Map<string, string>();
  renderHost({
    onRows: (rows) => {
      for (const row of rows) labels.set(row.id, row.label);
    },
    searchAnswer: async () =>
      searchResponse([
        bodyHit(1, "body-a-code-span-in-a-comment"),
        bodyHit(2, "body-a-backtick-in-a-comment"),
      ]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}xz`);
  await waitFor(() =>
    expect(drawnRows().filter((row) => row.startsWith("Comments:"))).toEqual([
      "Comments: x z",
      "Comments: x b <!-- c d",
    ])
  );
  expect(labels.get(commentRowId(1))).toBe("x z");
  expect(labels.get(commentRowId(2))).toBe("x b <!-- c d");
});

/** Each body of the display-tree fixture the table row below reads, and the label its hit gets:
 *  the words of the server's body-mode reading, every run of white space one space. */
const BODY_LABELS: readonly (readonly [string, string])[] = [
  ["body-a-comment-mid-line", "zq one two"],
  ["body-an-unclosed-comment", "zq unclosed <!-- gone to the end"],
  ["body-an-empty-comment", "zq shown"],
  ["body-an-empty-comment-with-a-dash", "zq shown"],
  ["body-a-comment-closed-by-a-bang", "zq a <!--b--!>c"],
  ["body-a-comment-in-a-fence", "zq fence <!-- kept -->"],
  ["body-a-comment-in-indented-code", "zq <!-- indented kept -->"],
  ["body-a-comment-in-a-code-span", "zq x <!-- span kept --> y"],
  ["body-a-tag", "zq <img src=x> kept"],
  ["body-comments-in-a-quote", "a b c"],
  ["body-comments-in-a-list-item", "a b para e"],
  ["body-an-opener-before-a-code-block", "Use <!-- to open a comment: <!-- note -->"],
  ["body-an-opener-in-a-code-block", "zq block <!-- words after"],
];

// An HTML comment goes from the label wherever the body mode drops it - in a line, in a quote, in
// a list item - and a `<!--` the body mode keeps as characters stays: in code, unclosed, or ended
// by `--!>`, which closes no comment inside a paragraph.
test("a comment hit's label is the words of its body-mode tree: no comment the body drops, every `<!--` it keeps", async () => {
  const user = userEvent.setup();
  const labels = new Map<string, string>();
  renderHost({
    onRows: (rows) => {
      for (const row of rows) labels.set(row.id, row.label);
    },
    searchAnswer: async () =>
      searchResponse(BODY_LABELS.map(([name], index) => bodyHit(index + 1, name))),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}zq`);
  await waitFor(() =>
    expect(
      Object.fromEntries(
        BODY_LABELS.map(([name], index) => [name, labels.get(commentRowId(index + 1))])
      )
    ).toEqual(Object.fromEntries(BODY_LABELS))
  );
});

/** A cut holding two `<!-- -->` nodes: the task form's task, whose comment is the first, then a
 *  paragraph holding one alone, with no task around it. */
function formThenPlainComment(): DisplayTree {
  const form = formTree("task-form-checked-heading");
  const [paragraph] = formTree("inline-drawing-plain-paragraph").content as DisplayTree[];
  return { ...form, content: [...(form.content as DisplayTree[]), paragraph] };
}

// A hit's snippet is a cut of its record's text, which can drop the task around a `<!-- -->` or
// the words after it, so the row draws it with a cut's scope: it reads as nothing exactly the
// comments the server judged on the whole text to be the task form's
// (`snippet_tree_task_comments`), and a hit that names none reads every comment as the picker
// always has, from a tree the row leaves as it was.
test("an ask hit's row reads as nothing only the comments the server names as the task form's", async () => {
  const user = userEvent.setup();
  const form = formTree("task-form-checked-heading");
  const twice = formThenPlainComment();
  const before = [structuredClone(form), structuredClone(twice)];
  const hits = [
    { snippet_tree: form, snippet_tree_task_comments: [0] },
    { snippet_tree: form },
    { snippet_tree: twice, snippet_tree_task_comments: [0] },
  ].map(
    (shape, index): SearchResult => ({
      ...shape,
      href: `/issues/CORE-2/asks/ask-${index + 1}`,
      id: `ask-${index + 1}`,
      kind: "ask",
      owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
      rank: 0.1 - index / 100,
      snippet: "- [x] <!-- -->\n  # Heading CHARLIE relay",
    })
  );
  renderHost({ searchAnswer: async () => searchResponse(hits) });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => {
    const words = hits.map(
      (hit) =>
        document.getElementById(hitRowId("ask", hit.href))?.querySelector("span span")?.textContent
    );
    expect(words).toEqual([
      "Heading CHARLIE",
      `${COMMENT} Heading CHARLIE`,
      `Heading CHARLIE ${COMMENT}`,
    ]);
  });
  expect([form, twice], "each hit's tree reads as it did before").toEqual(before);
});

// A block's excerpt is a cut of its record's text whose tree the server reads with the task
// form's comment already left out where it can tell, so the row draws it with the empty cut
// (`EMPTY_CUT`): a tree that looks like the task form reads its comment as written,
// from a tree the row leaves as it was.
test("a block's row whose excerpt tree looks like the task form reads its comment as written", async () => {
  const user = userEvent.setup();
  const page = renderHost();
  const tree = formTree("task-form-unchecked-quote");
  const before = structuredClone(tree);
  const [edge] = blocks.edges ?? [];
  if (edge === undefined) throw new Error("the fixture holds no block");
  page.getReferences.mockResolvedValue({
    ...blocks,
    edges: [{ ...edge, excerpt: { text: "- [ ] <!-- -->\n  > quoted CHARLIE", text_tree: tree } }],
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop one"));
  await user.click(screen.getByRole("button", { name: "Blocks" }));
  await waitFor(() => expect(drawnRows()).toContain(`Comment blocks: ${COMMENT} quoted CHARLIE`));
  expect(tree, "the excerpt's tree reads as it did before").toEqual(before);
});
