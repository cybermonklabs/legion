import { afterEach, beforeAll, expect, type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import { plannerAgent, searchResponse } from "../../__tests__/search-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { AGENT_LIST_REFILLING, ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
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
import { artifactQueryOptions } from "../inbox/PaneDocument";
import { NoTooltips } from "../issue-page/NoTooltips";
import fixtures from "./__fixtures__/display-trees.json";
import { warmMarkdownRenderer } from "./markdown-engine";
import { RefPickerList } from "./RefPickerList";
import {
  applyInsertion,
  REF_PICKER_KIND_NAMES,
  REF_PICKER_KINDS,
  REF_PICKER_PARTS_WORDS,
  REF_PICKER_PARTY_WORDS,
  REF_PICKER_SEARCH_LIMIT,
  REF_PICKER_WORDS,
  type RefPickerInsertion,
  type RefPickerKind,
  type RefPickerRow,
} from "./ref-picker";
import {
  pickerTestKind,
  settleRefPickerSearch,
  refPickerFakeClockTest as test,
} from "./ref-picker-fixture";
import {
  agentArtifactQuery,
  agentArtifactsQuery,
  artifactTextQuery,
  referenceNodeQuery,
} from "./reference-target";
import { buildDispatchReference, nodeRouteFromHref } from "./routes";
import { COMMENT, formTree } from "./task-form-drawing-fixture";
import { type RefPicker, useRefPicker } from "./useRefPicker";

const now = Date.now();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
      dependencies: [],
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

function Host({
  extraRows,
  issueKey,
  onPicker,
  onRows,
}: {
  extraRows?: readonly RefPickerRow[];
  issueKey?: string;
  onPicker?: (picker: RefPicker) => void;
  onRows?: (rows: readonly RefPickerRow[]) => void;
}): ReactNode {
  const [draft, setDraft] = useState({ caret: 0, text: "" });
  const picker = useRefPicker({ caret: draft.caret, extraRows, issueKey, text: draft.text });
  onPicker?.(picker);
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

const answerSearch = async (query: string): Promise<SearchResponse> =>
  searchResponse(
    hitRows.filter((hit) => hit.snippet.toLowerCase().includes(query.toLowerCase())),
    { took_ms: 2 }
  );

function renderHost({
  agents = [planner, worker],
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  extraRows,
  noIssue = false,
  noTooltips = false,
  onPicker,
  onRows,
  searchAnswer = answerSearch,
}: {
  agents?: Agent[];
  client?: QueryClient;
  extraRows?: readonly RefPickerRow[];
  noIssue?: boolean;
  noTooltips?: boolean;
  onPicker?: (picker: RefPicker) => void;
  onRows?: (rows: readonly RefPickerRow[]) => void;
  searchAnswer?: typeof api.search;
} = {}): Pane {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue(agents);
  const getIssueCollaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    collaborators
  );
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "bob@example.com" }]);
  const getArchitecture = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(blocks);
  const listAgentArtifacts = spyOn(api, "listAgentArtifacts").mockResolvedValue([shot]);
  const search = spyOn(api, "search").mockImplementation(searchAnswer);
  const host = (
    <Host
      extraRows={extraRows}
      issueKey={noIssue ? undefined : "CORE-1"}
      onPicker={onPicker}
      onRows={onRows}
    />
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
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

function drawnRow(kind: RefPickerKind): HTMLElement {
  const list = screen.getByRole("listbox", { name: "References" });
  const option = list.querySelector<HTMLElement>(`[data-ref-kind="${kind}"]`);
  if (option === null) throw new Error(`no ${kind} row`);
  return option;
}

function drawnDetail(kind: RefPickerKind): string {
  return drawnRow(kind).querySelector("span span")?.nextElementSibling?.textContent ?? "";
}

async function field(): Promise<HTMLTextAreaElement> {
  return (await screen.findByLabelText("Comment")) as HTMLTextAreaElement;
}

test("the mention trigger reads parties only, including people outside the issue", async () => {
  const user = userOnFakeClock();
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

test("the picker offers a role a listed session holds, unresponsive or not, and the issue's stopped roles", async () => {
  const user = userOnFakeClock();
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

test("the picker offers a recorded role whose session is live and claims no role", async () => {
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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

test("a held picker result disappears when the earlier keyword read refuses", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const later = Promise.withResolvers<SearchResponse>();
  let earlierError: ApiError | undefined;
  const user = userOnFakeClock();
  const page = renderHost({
    client,
    searchAnswer: async (query, request) => {
      if (query !== "rela" || !request?.keywords_only) return later.promise;
      if (earlierError !== undefined) throw earlierError;
      return searchResponse(hitRows);
    },
  });
  const comment = await field();
  await user.click(comment);
  await user.keyboard("#rela");
  const held = () => screen.queryByRole("option", { name: /Relay drops a reply/ });
  await waitFor(() => expect(held()).toBeVisible());
  const request = page.search.mock.calls.find(
    ([query, options]) => query === "rela" && options?.keywords_only
  )?.[1];
  expect(request).toBeDefined();

  const confirmEarlierRead = (error: ApiError) =>
    act(async () => {
      earlierError = error;
      await expect(
        client.fetchQuery({
          queryFn: () => api.search("rela", request),
          queryKey: ["search", "rela", request],
          staleTime: 0,
        })
      ).rejects.toBe(error);
    });

  try {
    await user.keyboard("y");
    await waitFor(() =>
      expect(page.search.mock.calls.some(([query]) => query === "relay")).toBe(true)
    );
    expect(held()).toBeVisible();

    await confirmEarlierRead(new ApiError(503, { error: "no answer" }));
    expect(held()).toBeVisible();
    await confirmEarlierRead(new ApiError(403, { error: "refused" }));
    await waitFor(() => expect(held()).toBeNull());

    later.resolve(
      searchResponse([
        {
          href: "/issues/CORE-3",
          id: "CORE-3",
          kind: "issue",
          owner: { key: "CORE-3", kind: "issue", title: "An independent relay", status: "open" },
          rank: 0.1,
          snippet: "An independent relay",
        },
      ])
    );
    expect(await screen.findByRole("option", { name: /An independent relay/ })).toBeVisible();
    expect(held()).toBeNull();
  } finally {
    later.resolve(searchResponse([]));
  }
});

test("whole search keeps the keyword highlight on the same item when the order changes", async () => {
  const user = userOnFakeClock();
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

const notesDocumentHit: SearchResult = {
  artifact: { name: "notes.md", slug: "notes-md" },
  href: "/issues/CORE-2/artifacts/notes-md?q=notes",
  id: "document-1",
  kind: "document",
  owner: { key: "CORE-2", kind: "issue", status: "open", title: "Relay drops a reply" },
  rank: 0.08,
  snippet: "The <mark>notes</mark> say warm the cache",
};

const notesIssueHit: SearchResult = {
  href: "/issues/CORE-3",
  id: "CORE-3",
  kind: "issue",
  owner: { key: "CORE-3", kind: "issue", status: "open", title: "Notes" },
  rank: 0.1,
  snippet: "<mark>Notes</mark>",
};

test("a whole answer naming a document's block, as a present search's does within its window budget, keeps the document's row and highlight, and adds the block's own row", async () => {
  const user = userOnFakeClock();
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
  await waitFor(() =>
    expect(drawnRows()).toEqual([
      "Documents: notes.md",
      "Issues: Notes",
      "Document blocks: The notes say warm the cache",
    ])
  );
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
  const user = userOnFakeClock();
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
  await waitFor(() => expect(drawnRows()).toEqual(["Documents: notes.md", "Issues: Notes"]));
  expect(screen.getByRole("option", { selected: true })).toHaveTextContent("notes.md");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/artifact/notes-md"));
});

test("the matched part of a document-backed ask links to the part, not the document anchor", async () => {
  const user = userOnFakeClock();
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
    const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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

const BLOCK_HOLDERS = [
  ["document", "document-block"],
  ["ask", "ask-part"],
  ["comment", "comment-block"],
  ["message", "message-block"],
] as const satisfies readonly (readonly [RefPickerKind, RefPickerKind])[];

const BLOCK_KINDS: readonly RefPickerKind[] = BLOCK_HOLDERS.map(([, block]) => block);

interface DrawnIcon {
  readonly glyph: string;
  readonly kind: RefPickerKind;
  readonly label: string;
}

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

async function openBlocks(user: UserEvent, kind: RefPickerKind) {
  const option = drawnRow(kind);
  await user.click(
    within(option).getByRole("button", { name: REF_PICKER_PARTS_WORDS.blocks.control })
  );
}

const TREE_ROWS: readonly RefPickerRow[] = [
  {
    detail: "Requirement",
    id: "tree-row-rule",
    kind: "requirement",
    label: "Each reader reads its own lease",
    reference: "dispatch://requirement/lease-rule",
  },
  {
    detail: "Check",
    id: "tree-row-check",
    kind: "check",
    label: "A reader without a lease is refused",
    reference: "dispatch://check/lease-check",
  },
];

test("each row has its own kind's icon in the flat list", async () => {
  const user = userOnFakeClock();
  renderHost({ extraRows: TREE_ROWS, searchAnswer: async () => searchResponse(everyKindHits) });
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

  await user.clear(comment);
  await user.keyboard(`${BRACKETS}lease`);
  await waitFor(() =>
    expect(drawnRows()).toContain("Requirements: Each reader reads its own lease")
  );
  expect(drawnRows()).toContain("Checks: A reader without a lease is refused");
  seen.push(...drawnIcons());

  const worn = new Map<RefPickerKind, { glyphs: Set<string>; labels: Set<string> }>();
  for (const { glyph, kind, label } of seen) {
    const icons = worn.get(kind) ?? { glyphs: new Set<string>(), labels: new Set<string>() };
    icons.glyphs.add(glyph);
    icons.labels.add(label);
    worn.set(kind, icons);
  }
  expect([...worn.keys()].sort()).toEqual([...REF_PICKER_KINDS].sort());
  const glyphOf = new Map<RefPickerKind, string>();
  for (const [kind, icons] of worn) {
    expect([...icons.labels], `the label ${kind}'s icon carries`).toEqual([
      REF_PICKER_KIND_NAMES[kind],
    ]);
    const glyphs = [...icons.glyphs];
    expect(glyphs, `the glyphs ${kind}'s rows draw`).toHaveLength(1);
    expect(glyphs[0], `${kind}'s rows draw no glyph`).not.toBe("");
    glyphOf.set(kind, glyphs[0] ?? "");
  }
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
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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

    await user.keyboard("plann");
    expect(screen.getByRole("option", { selected: true })).toBe(first);
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]);
    expect(placed).not.toHaveBeenCalled();

    await user.keyboard("{ArrowDown}");
    const second = screen.getByRole("option", { selected: true });
    expect(second.id).not.toBe(first.id);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(second, { block: "nearest" });

    await user.keyboard("{ArrowUp}");
    expect(placed).toHaveBeenCalledTimes(2);
    expect(placed).toHaveBeenLastCalledWith(first, { block: "nearest" });
  } finally {
    placed.mockRestore();
  }
});

test("a kept active option scrolls again when a refreshed party list moves its position", async () => {
  const user = userOnFakeClock();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  try {
    const page = renderHost();
    const comment = await field();
    await user.click(comment);
    await user.keyboard("@");
    await waitFor(() => expect(drawnRows()).toHaveLength(6));
    await user.keyboard("{ArrowDown}");

    const active = screen.getByRole("option", { selected: true });
    expect(active).toHaveTextContent("Worker");
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    placed.mockClear();

    page.listAgents.mockResolvedValue([
      planner,
      worker,
      {
        ...worker,
        last_seen: planner.last_seen + 1_000,
        session_id: "observer-session",
        title: "Observer",
      },
    ]);
    await act(async () => {
      await page.client.refetchQueries({ queryKey: ["agents"] });
    });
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
  const user = userOnFakeClock();
  const placed = spyOn(readersPlace, "placeInView").mockImplementation(() => undefined);
  try {
    const page = renderHost({ noTooltips: true });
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
    page.listAgents.mockResolvedValue([{ ...planner, dir: directory }, worker]);
    await act(async () => {
      await page.client.refetchQueries({ queryKey: ["agents"] });
    });
    await waitFor(() => expect(before).toHaveTextContent(directory));
    expect(screen.getAllByRole("option")[0]).toBe(before);
    expect(screen.getByRole("option", { selected: true })).toBe(active);
    expect(screen.getAllByRole("option").indexOf(active)).toBe(1);
    expect(placed).toHaveBeenCalledTimes(1);
    expect(placed).toHaveBeenLastCalledWith(active, { block: "nearest" });

    placed.mockClear();
    await act(async () => {
      await page.client.refetchQueries({ queryKey: ["agents"] });
    });
    expect(placed).not.toHaveBeenCalled();

    page.listAgents.mockResolvedValue([
      { ...planner, dir: directory },
      { ...worker, dir: directory },
    ]);
    await act(async () => {
      await page.client.refetchQueries({ queryKey: ["agents"] });
    });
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
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@pl");
  await screen.findByRole("listbox", { name: "References" });

  await user.keyboard("{Escape}");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
  expect(comment.value).toBe("@pl");
  await user.keyboard("anner");
  expect(comment.value).toBe("@planner");
  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("a space typed before a row is taken closes the picker, leaving a heading a heading", async () => {
  const user = userOnFakeClock();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("#");
  await screen.findByRole("listbox", { name: "References" });

  await user.keyboard(" Heading");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
  expect(comment.value).toBe("# Heading");
});

test("a query typed on past a space keeps its first word's rows until its own answer comes", async () => {
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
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

test("a new trigger shows no row of the trigger before it while its own answer is out", async () => {
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
  renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("mail alice@example.com");

  expect(screen.queryByRole("listbox", { name: "References" })).not.toBeInTheDocument();
});

test("a node's row lists its blocks from its part_of backlinks, and a block pick is the bare address", async () => {
  const user = userOnFakeClock();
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
  expect(drawnDetail("comment-block")).toBe("CORE-2 comment block");

  await user.click(screen.getByRole("option", { name: /The first words/ }));
  await waitFor(() => expect(comment.value).toBe("dispatch://CORE-2/comment/comment-1#b-block-1"));
});

test("a refused block node leaves its parent and readable sibling in the picker", async () => {
  const user = userOnFakeClock();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let picker: RefPicker | undefined;
  const page = renderHost({ client, onPicker: (current) => (picker = current) });
  const [first] = blocks.edges ?? [];
  if (first === undefined) throw new Error("The block fixture needs an edge");
  const node = graphNode({ block_id: "block-1", id: "comment-1", kind: "block" });
  let refused = true;
  page.getReferences.mockImplementation(async (reference, options) => {
    if (reference === "dispatch://CORE-2/comment/comment-1#b-block-1" && options?.view === "node") {
      if (refused) throw new ApiError(404, { code: "NOT_FOUND", error: "block not found" });
      return { edges: [], node };
    }
    if (reference === "dispatch://CORE-2/comment/comment-1" && options?.kind === "part_of") {
      return {
        ...blocks,
        edges: [
          first,
          {
            ...first,
            excerpt: { text: "The readable sibling block" },
            node: graphNode({ block_id: "block-2", id: "comment-1", kind: "block" }),
          },
        ],
      };
    }
    throw new Error(`Unexpected reference read of ${reference}`);
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop one"));
  await user.click(screen.getByRole("button", { name: "Blocks" }));
  await screen.findByRole("option", { name: /The first words/ });
  const stalePicker = picker;
  const block = stalePicker?.rows.find(({ label }) => label === "The first words of the block");
  if (stalePicker === undefined || block === undefined) throw new Error("The block never drew");
  expect(stalePicker.take(block.id)?.text).toBe("dispatch://CORE-2/comment/comment-1#b-block-1");

  const read = referenceNodeQuery("dispatch://CORE-2/comment/comment-1#b-block-1");
  await act(async () => {
    await expect(client.fetchQuery(read)).rejects.toMatchObject({ status: 404 });
    expect(stalePicker.take(block.id)).toBeUndefined();
  });
  expect(screen.queryByRole("option", { name: /The first words/ })).toBeNull();
  expect(screen.getByRole("option", { name: /The readable sibling block/ })).toBeVisible();
  expect(screen.getByRole("option", { name: /I saw the relay drop one/ })).toBeVisible();

  await act(() =>
    client.refetchQueries({
      exact: true,
      queryKey: ["references", "to", "dispatch://CORE-2/comment/comment-1", "part_of"],
    })
  );
  expect(screen.queryByRole("option", { name: /The first words/ })).toBeNull();
  expect(screen.queryByTestId("ref-picker-no-parts")).toBeNull();

  refused = false;
  await act(() => client.fetchQuery(read));
  await user.click(await screen.findByRole("option", { name: /The first words/ }));
  expect(comment.value).toBe("dispatch://CORE-2/comment/comment-1#b-block-1");
});

test("an agent's row lists its conversation's documents, and a document pick is its address", async () => {
  const user = userOnFakeClock();
  const page = renderHost();

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await waitFor(() => expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner"]));
  expect(screen.getAllByRole("button", { name: "Documents" })).toHaveLength(1);
  expect(page.listAgentArtifacts).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "Documents" }));

  await waitFor(() => expect(page.listAgentArtifacts).toHaveBeenCalledWith("planner-session"));
  await waitFor(() =>
    expect(drawnRows()).toEqual(["Agents: Planner", "Roles: planner", "Documents: shot.png"])
  );
  expect(screen.getAllByRole("button", { name: "Documents" })).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Blocks" })).not.toBeInTheDocument();

  await user.click(screen.getByRole("option", { name: /^shot\.png/ }));
  await waitFor(() =>
    expect(comment.value).toBe("dispatch://agent/planner-session/artifact/shot-png")
  );
});

test("the picker keeps both metadata identities for a listed agent file", async () => {
  const user = userOnFakeClock();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let picker: RefPicker | undefined;
  const page = renderHost({ client, onPicker: (current) => (picker = current) });
  page.listAgentArtifacts.mockResolvedValue([
    shot,
    {
      ...shot,
      id: "artifact-runbook",
      name: "runbook.png",
      ref_key: "agent/planner-session/runbook-png",
      slug: "runbook-png",
    },
  ]);
  let addressAllowed = false;
  let idAllowed = true;
  answerRequests(
    http.get("/api/v1/agents/planner-session/artifacts/shot-png", () =>
      addressAllowed
        ? Response.json(shot)
        : Response.json(
            { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" },
            { status: 404 }
          )
    ),
    http.get("/api/v1/artifacts/artifact-shot", () =>
      idAllowed
        ? Response.json(shot)
        : Response.json(
            { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" },
            { status: 404 }
          )
    ),
    http.get("/api/v1/artifacts/artifact-shot/versions/2", () =>
      Response.json({ error: "version not found" }, { status: 404 })
    )
  );

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@plann");
  await user.click(await screen.findByRole("button", { name: "Documents" }));
  await screen.findByRole("option", { name: /^shot\.png/ });
  const stalePicker = picker;
  const row = stalePicker?.rows.find(({ label }) => label === "shot.png");
  if (stalePicker === undefined || row === undefined) throw new Error("The file never drew");
  expect(stalePicker.take(row.id)?.text).toBe("dispatch://agent/planner-session/artifact/shot-png");

  await act(async () => {
    await expect(client.fetchQuery(artifactTextQuery(shot.id, 2))).rejects.toMatchObject({
      status: 404,
    });
  });
  expect(screen.getByRole("option", { name: /^shot\.png/ })).toBeVisible();

  const byAddress = agentArtifactQuery("planner-session", "shot-png");
  await act(async () => {
    await expect(client.fetchQuery(byAddress)).rejects.toMatchObject({ status: 404 });
    expect(stalePicker.take(row.id)).toBeUndefined();
  });
  expect(screen.queryByRole("option", { name: /^shot\.png/ })).toBeNull();
  expect(screen.getByRole("option", { name: /^runbook\.png/ })).toBeVisible();

  await act(() => client.fetchQuery(agentArtifactsQuery("planner-session")));
  expect(screen.queryByRole("option", { name: /^shot\.png/ })).toBeNull();
  expect(screen.queryByTestId("ref-picker-no-parts")).toBeNull();

  const byId = artifactQueryOptions(shot.id);
  await act(() => client.fetchQuery(byId));
  expect(screen.queryByRole("option", { name: /^shot\.png/ })).toBeNull();

  addressAllowed = true;
  await act(() => client.fetchQuery(byAddress));
  expect(await screen.findByRole("option", { name: /^shot\.png/ })).toBeVisible();

  idAllowed = false;
  await act(async () => {
    await expect(client.fetchQuery(byId)).rejects.toMatchObject({ status: 404 });
    expect(stalePicker.take(row.id)).toBeUndefined();
  });
  expect(screen.queryByRole("option", { name: /^shot\.png/ })).toBeNull();
  await user.click(screen.getByRole("option", { name: /^runbook\.png/ }));
  expect(comment.value).toBe("dispatch://agent/planner-session/artifact/runbook-png");
});

test("ArrowRight on an agent's row lists its documents, and Enter takes one", async () => {
  const user = userOnFakeClock();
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

test("an agent whose conversation holds no file says so when its documents are opened", async () => {
  const user = userOnFakeClock();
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
  const user = userOnFakeClock();
  const page = renderHost({ noIssue: true });

  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");

  await waitFor(() => expect(drawnRows()).toContain("People: bob@example.com"));
  expect(page.getIssueCollaborators).not.toHaveBeenCalled();
  expect(page.listUsers).toHaveBeenCalledTimes(1);
});

test("the list says it is loading, that nothing matches, and that Dispatch is unreachable", async () => {
  const user = userOnFakeClock();
  const slow = Promise.withResolvers<SearchResponse>();
  const page = renderHost({ agents: [], searchAnswer: () => slow.promise });
  page.getIssueCollaborators.mockResolvedValue({ ...collaborators, agents: [], people: [] });
  page.getArchitecture.mockRejectedValue(new ApiError(404, { code: "SOURCE_NOT_FOUND" }));

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);

  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-loading").textContent).toBe(REF_PICKER_WORDS.loading)
  );

  slow.resolve(searchResponse([]));
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-empty").textContent).toBe(REF_PICKER_WORDS.empty)
  );

  page.search.mockRejectedValue(new Error("network error"));
  await user.keyboard("x");
  await waitFor(() =>
    expect(screen.getByTestId("ref-picker-unreachable").textContent).toBe(
      REF_PICKER_WORDS.unreachable
    )
  );
});

test("a picker holding only stopped roles does not say no agent matches", async () => {
  const user = userOnFakeClock();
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

test("the picker adds no stopped option while the live agents list failed", async () => {
  const user = userOnFakeClock();
  const page = renderHost();
  page.listAgents.mockRejectedValue(new Error("listener down"));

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

test("an agent list that failed is said by its own line alone, never as Dispatch unreachable", async () => {
  const user = userOnFakeClock();
  const page = renderHost();
  page.listAgents.mockRejectedValue(new Error("listener down"));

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

test("mention suggestions say the agent list is refilling instead of that no agent matches", async () => {
  const user = userOnFakeClock();
  const page = renderHost();
  const comment = await field();
  await user.click(comment);
  await user.keyboard("@");
  await waitFor(() => expect(drawnRows()).toContain("Agents: Planner"));
  page.listAgents.mockRejectedValue(
    new ApiError(503, { code: "ENVOY_REFILLING", error: "The agent list is refilling." })
  );
  await act(async () => {
    await page.client.refetchQueries({ queryKey: ["agents"] });
  });
  await waitFor(() =>
    expect(screen.getByTestId("agent-list-refilling").textContent).toBe(AGENT_LIST_REFILLING)
  );
  expect(drawnRows()).toContain("Agents: Planner");
  expect(screen.queryByTestId("ref-picker-empty")).not.toBeInTheDocument();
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

test("the mention picker draws each agent with its state and no link", async () => {
  const user = userOnFakeClock();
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

test("a session's row has its full id as its title and description, and a role's row has none", async () => {
  const user = userOnFakeClock();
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
    expect(option.querySelector(`[data-agent-name="${option.title}"]`)).not.toBeNull();
    expect(option).toHaveAccessibleDescription(option.title);
  }
  const role = within(list).getByRole("option", { name: /^planner/ });
  expect(role).not.toHaveAccessibleDescription();
  expect(role.hasAttribute("title")).toBe(false);
});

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

interface FixtureText {
  readonly name: string;
  readonly markdown: string;
  readonly snippet?: DisplayTree;
  readonly body_snippet?: DisplayTree;
}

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

function bodyHit(index: number, name: string): SearchResult {
  const { snippet, snippet_tree } = fixtureHit(name, "body_snippet");
  return commentHit(index, snippet, snippet_tree);
}

function hitRowId(kind: RefPickerKind, href: string): string {
  const route = nodeRouteFromHref(href);
  if (route === undefined) throw new Error(`${href} names no node`);
  return `ref-picker-${kind}-${buildDispatchReference(route)}`;
}

function commentRowId(index: number): string {
  return hitRowId("comment", `/issues/CORE-2/comments/comment-${index}`);
}

test("a hit's row reads its snippet as its plain words", async () => {
  const user = userOnFakeClock();
  const snippet = "I saw **the relay** drop [@Old](dispatch://agent/planner-session)";
  renderHost({
    searchAnswer: async () => searchResponse([commentHit(1, snippet, displayTree(snippet))]),
  });

  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}relay`);
  await waitFor(() => expect(drawnRows()).toContain("Comments: I saw the relay drop @Planner"));
});

test("a block's row reads its excerpt as its plain words", async () => {
  const user = userOnFakeClock();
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

test("a hit's row drawn as written is cut where no reference crosses the cut", async () => {
  const user = userOnFakeClock();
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

test("a comment or message hit's label drops Legion's footer, and a document hit keeps its name", async () => {
  const user = userOnFakeClock();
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

test("a comment hit whose snippet holds `<!--` in a code span keeps the words after it in its label", async () => {
  const user = userOnFakeClock();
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

test("a comment hit with a tree keeps inline raw HTML in its label", async () => {
  const user = userOnFakeClock();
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

test("a comment hit whose snippet holds a code span inside an HTML comment drops the whole comment", async () => {
  const user = userOnFakeClock();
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

test("a comment hit's label is the words of its body-mode tree: no comment the body drops, every `<!--` it keeps", async () => {
  const user = userOnFakeClock();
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

function formThenPlainComment(): DisplayTree {
  const form = formTree("task-form-checked-heading");
  const [paragraph] = formTree("inline-drawing-plain-paragraph").content as DisplayTree[];
  return { ...form, content: [...(form.content as DisplayTree[]), paragraph] };
}

test("an ask hit's row reads as nothing only the comments the server names as the task form's", async () => {
  const user = userOnFakeClock();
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

test("a block's row whose excerpt tree looks like the task form reads its comment as written", async () => {
  const user = userOnFakeClock();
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

test("the rows of the tree the writer is in stand before what search finds", async () => {
  const user = userOnFakeClock();
  const stuck: readonly RefPickerRow[] = [
    {
      detail: "Requirement",
      id: "tree-row-stuck-rule",
      kind: "requirement",
      label: "A stuck reader says so",
      reference: "dispatch://requirement/stuck-rule",
    },
    {
      detail: "Check",
      id: "tree-row-stuck-check",
      kind: "check",
      label: "A stuck reader is read as stuck",
      reference: "dispatch://check/stuck-check",
    },
  ];
  const hits: SearchResult[] = [
    {
      href: "/issues/CORE-2#comment-stuck",
      id: "comment-stuck",
      kind: "comment",
      owner: { key: "CORE-2", kind: "issue", status: "open", title: "A reader that is stuck" },
      rank: 0.9,
      snippet: "the reader was <mark>stuck</mark> behind the",
    },
    {
      href: "/issues/CORE-3",
      id: "issue-stuck",
      kind: "issue",
      owner: { key: "CORE-3", kind: "issue", status: "open", title: "Stuck" },
      rank: 0.8,
      snippet: "a <mark>stuck</mark> reader",
    },
  ];
  renderHost({ extraRows: stuck, searchAnswer: async () => searchResponse(hits) });
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}stuck`);
  await waitFor(() => expect(drawnRows()).toContain("Requirements: A stuck reader says so"));
  await waitFor(() => expect(drawnRows().length).toBeGreaterThan(2));
  expect(drawnRows().slice(0, 2)).toEqual([
    "Requirements: A stuck reader says so",
    "Checks: A stuck reader is read as stuck",
  ]);
});

test("of the tree's own rows the list draws as many as of the search results, ranked as they are, and more letters reach any row", async () => {
  const user = userOnFakeClock();
  const many: RefPickerRow[] = Array.from({ length: 8_000 }, (_, index) => ({
    detail: "Requirement",
    id: `tree-row-many-${index}`,
    kind: "requirement",
    label: `Requirement ${index} of the tree`,
    reference: `dispatch://requirement/many-${index}`,
  }));
  many.push({
    detail: "Requirement",
    id: "tree-row-named",
    kind: "requirement",
    label: "Requirement 12",
    reference: "dispatch://requirement/named",
  });
  renderHost({ extraRows: many, searchAnswer: async () => searchResponse([]) });
  const rules = () => drawnRows().filter((row) => row.startsWith("Requirements: "));
  const comment = await field();
  await user.click(comment);
  await user.keyboard(`${BRACKETS}R`);
  await waitFor(() => expect(rules().length).toBeGreaterThan(0));
  expect(rules()).toHaveLength(REF_PICKER_SEARCH_LIMIT);
  await user.keyboard("equirement 12");
  await waitFor(() => expect(rules()[0]).toBe("Requirements: Requirement 12"));
  expect(rules()).toHaveLength(REF_PICKER_SEARCH_LIMIT);
  await user.keyboard(" of");
  await waitFor(() => expect(rules()[0]).toBe("Requirements: Requirement 12 of the tree"));
  await user.keyboard("{Backspace>17}7999");
  await waitFor(() => expect(rules()).toEqual(["Requirements: Requirement 7999 of the tree"]));
});
