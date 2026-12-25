import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { OfferedReference } from "@legion/proof-editor";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { Window as HappyDOMWindow } from "happy-dom";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import type { Agent, Ask, AskRead, GraphReferences, IssueReferenceSummary } from "../../api/types";
import { statusGlyphElement } from "../../components/list/status-glyph";
import { MarginAskCard } from "../margin/CommentsTab";
import { comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { fullBatches, PageReadTogether } from "../refs/reference-reads-together";
import { blockQuery } from "../refs/reference-target";
import { shortForm } from "../refs/routes";
import type { EditorHandle } from "./editor";
import { DocumentRuntime } from "./runtime";
import { VersionView } from "./VersionView";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(
    http.get("/api/v1/issues/:key/summary", ({ params }) =>
      Response.json({ code: "NOT_FOUND", error: `no issue ${String(params.key)}` }, { status: 404 })
    ),
    ...documentSurfaceHandlers()
  );
});

const TEXT = "See CORE-2 and #q2 and dispatch://CORE-1/artifact/design here.";

const AUTOLINK = "dispatch://CORE-1/artifact/design";

const ask: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "q2",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which way round?",
  state: "open",
  urgency: "med",
};

const askRead: AskRead = {
  answers: [],
  ask,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-1",
      kind: "doc",
      latest_version: 1,
      name: "spec.md",
      primary: true,
      slug: "spec",
    },
    {
      id: "artifact-2",
      kind: "doc",
      latest_version: 2,
      name: "design.md",
      primary: false,
      slug: "design",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "testing",
  title: "Ship the release",
};

const referenced: IssueReferenceSummary = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "in_progress",
  title: "Fix the thing",
};

function seededQueryClient(): QueryClient {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["issue-summary", "CORE-1"], summary);
  queryClient.setQueryData(["issue-summary", "CORE-2"], referenced);
  queryClient.setQueryData(["references", "questions", "artifact", artifact.id], {
    document: artifact.id,
    questions: [{ ask: ask.id, block_id: "q2", reference: `dispatch://CORE-1/ask/${ask.id}` }],
  });
  queryClient.setQueryData(["ask", "ask-1"], askRead);
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return queryClient;
}

function drawnTitles(
  references:
    | Record<"mentions" | "targets", ReadonlyMap<string, { title: string } | null>>
    | null
    | undefined,
  answers: "mentions" | "targets" = "targets"
): Record<string, string | null> {
  const drawn: Record<string, string | null> = {};
  for (const [words, target] of references?.[answers] ?? []) {
    drawn[words] = target?.title ?? null;
  }
  return drawn;
}

function plain(keys: readonly string[]): OfferedReference[] {
  return keys.map((key) => ({ key, mention: false }));
}

test("the live editor is told to draw a bare key's, a #id's and a bare reference's title", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");

    expect(references.scan(TEXT)).toEqual([
      { end: 10, key: "CORE-2", start: 4 },
      { end: 18, key: "#q2", start: 15 },
      { end: 56, key: "dispatch://CORE-1/artifact/design", start: 23 },
    ]);
    act(() => {
      references.onKeys(plain(["#q2", "CORE-2", "dispatch://CORE-1/artifact/design"]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "#q2": "Which way round?",
        "CORE-2": "CORE-2",
        "dispatch://CORE-1/artifact/design": "design.md",
      })
    );
    expect(editors[0]?.references?.targets.get("CORE-2")).toEqual({
      href: "dispatch://CORE-2",
      label: "CORE-2, In progress, Fix the thing",
      length: undefined,
      status: "in_progress",
      title: "CORE-2",
    });
    expect(editors[0]?.references?.statusMark).toBe(statusGlyphElement);
  } finally {
    view.unmount();
  }
});

test("an issue target carries its status and its name, its title the key, and follows a status change", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(
        plain(["CORE-2", "dispatch://CORE-1/plan", "dispatch://CORE-1/artifact/design"])
      );
    });

    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("dispatch://CORE-1/plan")).toEqual({
        href: "dispatch://CORE-1",
        label: "CORE-1, Testing, Ship the release",
        length: undefined,
        status: "testing",
        title: "CORE-1",
      })
    );
    expect(editors[0]?.references?.targets.get("dispatch://CORE-1/artifact/design")).toEqual({
      href: "dispatch://CORE-1/artifact/design",
      length: undefined,
      title: "design.md",
    });

    act(() => {
      queryClient.setQueryData(["issue-summary", "CORE-2"], { ...referenced, status: "done" });
    });
    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("CORE-2")).toEqual({
        href: "dispatch://CORE-2",
        label: "CORE-2, Done, Fix the thing",
        length: undefined,
        status: "done",
        title: "CORE-2",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a #id the author left a hyphen on draws its title over the id alone", async () => {
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(["#q2-"]));
    });

    await waitFor(() =>
      expect(editors[0]?.references?.targets.get("#q2-")).toEqual({
        href: "dispatch://CORE-1/ask/ask-1",
        length: 3,
        title: "Which way round?",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a key no issue holds and a #id no question declares are left as the author wrote them", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(["#q9", "CORE-404"]));
    });

    await tick(20);
    expect(drawnTitles(editors[0]?.references)).toEqual({ "#q9": null, "CORE-404": null });
  } finally {
    realClock();
    view.unmount();
  }
});

test("the live editor is told to draw the title for a link whose text is its own address", async () => {
  const queryClient = seededQueryClient();
  const { editors, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");

    expect(references.scan(AUTOLINK)).toEqual([{ end: AUTOLINK.length, key: AUTOLINK, start: 0 }]);
    act(() => {
      references.onKeys(plain([AUTOLINK]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({ [AUTOLINK]: "design.md" })
    );
  } finally {
    view.unmount();
  }
});

const SESSION = "01a1058e-f14f-7684-87eb-3dc885955551";

const renamed: Agent = {
  capabilities: [],
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner now",
};

const reviewing: Agent = {
  ...renamed,
  dir: "/workspaces/reviewer",
  roles: ["reviewer"],
  session_id: "01a1058e-f14f-7684-87eb-3dc885955552",
  title: "Reviewer",
};

function listening(agents: Agent[]): void {
  answerRequests(
    http.get("/api/v1/agents/states", async ({ request }) => {
      const query = new URL(request.url).searchParams;
      const items = await statesOf(agents)(query.getAll("id"), query.getAll("role"));
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    })
  );
}

test("the live editor draws a mention as @ and the party's current name, a person as their login and a role as its token", async () => {
  const queryClient = seededQueryClient();
  listening([renamed, reviewing]);
  queryClient.setQueryData(["users"], [{ login: "dana@example.test" }]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    expect(references.scan(`${window.location.origin}/agents/${SESSION}/live`)).toEqual([]);
    act(() => {
      references.onKeys([
        { key: address, mention: true },
        { key: "dispatch://CORE-2", mention: true },
        ...plain(["dispatch://person/dana@example.test", "dispatch://role/reviewer"]),
      ]);
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({
        [address]: "@Planner now",
        "dispatch://CORE-2": null,
      })
    );
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "dispatch://person/dana@example.test": "dana@example.test",
        "dispatch://role/reviewer": "reviewer",
      })
    );
    const targets = editors[0]?.references?.targets;
    expect(editors[0]?.references?.mentions.get(address)?.href).toBe(address);
    expect(targets?.get("dispatch://person/dana@example.test")?.href).toBeUndefined();
    expect(targets?.get("dispatch://role/reviewer")?.href).toBe("dispatch://role/reviewer");
  } finally {
    view.unmount();
  }
});

test("the host answers a mention the editor offers in the map the editor draws mentions from", async () => {
  const queryClient = seededQueryClient();
  listening([renamed]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys([
        { key: address, mention: false },
        { key: address, mention: true },
      ]);
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({ [address]: "@Planner now" })
    );
    expect(drawnTitles(editors[0]?.references)).toEqual({ [address]: "Planner now" });
  } finally {
    view.unmount();
  }
});

test("the live editor draws a mention of a known session with no title as @ and its short form", async () => {
  const queryClient = seededQueryClient();
  listening([{ ...renamed, title: "" }]);
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const address = `dispatch://agent/${SESSION}`;

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys([
        { key: address, mention: false },
        { key: address, mention: true },
      ]);
    });

    const short = shortForm({ kind: "agent-session", session: SESSION });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references, "mentions")).toEqual({ [address]: `@${short}` })
    );
    expect(drawnTitles(editors[0]?.references)).toEqual({ [address]: address });
  } finally {
    view.unmount();
  }
});

test("the live editor is told to draw a deleted comment as deleted and an edited message as edited", async () => {
  await warmMarkdownRenderer();
  const deleted = "5b0e2c41-7d3a-4f6e-8a1b-2c3d4e5f6a7b";
  const edited = "7d2a4e63-9f5c-4b8a-8c3d-4e5f6a7b8c9d";
  const queryClient = seededQueryClient();
  queryClient.setQueryData(["comment", deleted], {
    comment: {
      author: { id: "alice", kind: "user" },
      body: "",
      deleted_at: "2026-11-13T12:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      edited_at: null,
      id: deleted,
      issue_key: "CORE-1",
    },
    replies: [],
  });
  queryClient.setQueryData(["issue-message", "CORE-1", edited], {
    message: {
      author: { id: "alice", kind: "user" },
      body: "Shipped it, as corrected.",
      deleted_at: null,
      deleted_by: null,
      edited_at: "2026-11-13T12:00:00Z",
      id: edited,
      issue_key: "CORE-1",
    },
    replies: [],
  });
  const { editors, sync, view } = renderProofDocument({ queryClient });
  const comment = `dispatch://CORE-1/comment/${deleted}`;
  const message = `dispatch://CORE-1/message/${edited}`;

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain([comment, message]));
    });

    await waitFor(
      () =>
        expect(drawnTitles(editors[0]?.references)).toEqual({
          [comment]: "CORE-1 · comment by alice · Deleted by alice",
          [message]: "CORE-1 · message by alice · edited",
        }),
      { timeout: 2000 }
    );
  } finally {
    view.unmount();
  }
});

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return (
    <>
      <div data-testid="current-route">{location.pathname}</div>
      {}
      <div data-testid="current-location">
        {`${location.pathname}${location.search}${location.hash}`}
      </div>
    </>
  );
}

function renderVersion(
  markdown: string = TEXT,
  at = "/",
  {
    beside,
    fake = fakeDocumentRuntime(),
    queryClient = seededQueryClient(),
  }: {
    beside?: ReactNode;
    fake?: ReturnType<typeof fakeDocumentRuntime>;
    queryClient?: QueryClient;
  } = {}
) {
  queryClient.setQueryData(["artifact", "artifact-1", "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown,
    markdown_tree: displayTree(markdown),
    named: false,
    number: 1,
    summary: null,
  });
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <PageReadTogether page={at}>
            <CurrentRoute />
            <VersionView
              artifactId="artifact-1"
              asks={[]}
              createdAt="2026-09-09T00:00:00Z"
              definePlace={undefined}
              highlight={undefined}
              issueKey="CORE-1"
              keyScope="document"
              owner={undefined}
              version={1}
            />
            {beside}
          </PageReadTogether>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { ...fake, queryClient, view };
}

test("a past version is told to draw the same three titles over its own text", async () => {
  await warmMarkdownRenderer();
  const { editors, view } = renderVersion();

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    act(() => {
      references.onKeys(plain(references.scan(TEXT).map((candidate) => candidate.key)));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({
        "#q2": "Which way round?",
        "CORE-2": "CORE-2",
        "dispatch://CORE-1/artifact/design": "design.md",
      })
    );
  } finally {
    view.unmount();
  }
});

test("a past version is told to draw the title for a link whose text is its own address", async () => {
  await warmMarkdownRenderer();
  const { editors, view } = renderVersion(`See [${AUTOLINK}](${AUTOLINK}) here.`);

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    const references = editors[0]?.references;
    if (references === undefined || references === null) throw new Error("references missing");
    expect(references.scan(AUTOLINK)).toEqual([{ end: AUTOLINK.length, key: AUTOLINK, start: 0 }]);
    act(() => {
      references.onKeys(plain([AUTOLINK]));
    });

    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual({ [AUTOLINK]: "design.md" })
    );
  } finally {
    view.unmount();
  }
});

const LINKED_COMMENTS = [
  "1a2b3c4d-0000-4000-8000-000000000001",
  "1a2b3c4d-0000-4000-8000-000000000002",
  "1a2b3c4d-0000-4000-8000-000000000003",
];

function answerCommentReadsTogether() {
  return spyOn(api, "getReferenceReads").mockImplementation((reads) =>
    Promise.resolve({
      items: reads.map((read) => ({
        body: commentReadOf(read.slice(read.lastIndexOf("/") + 1)),
        read,
        status: 200,
      })),
      limit: reads.length,
      offset: 0,
      total: reads.length,
    } as never)
  );
}

test("a document's link titles read their records together, and a refresh of one does too", async () => {
  await warmMarkdownRenderer();
  const references = LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`);
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = answerCommentReadsTogether();
  const { editors, queryClient, view } = renderVersion(references.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(references));
    });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)).toEqual(
        Object.fromEntries(references.map((reference) => [reference, "CORE-1 · comment by alice"]))
      )
    );
    expect(getReferenceReads.mock.calls).toEqual([
      [LINKED_COMMENTS.map((id) => `/api/v1/comments/${id}`)],
    ]);
    expect(getComment).not.toHaveBeenCalled();

    await act(() => queryClient.invalidateQueries({ queryKey: ["comment", LINKED_COMMENTS[0]] }));
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(2));
    expect(getReferenceReads.mock.calls[1]).toEqual([[`/api/v1/comments/${LINKED_COMMENTS[0]}`]]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

test("a margin ask shares the document's reads and draws its question and options before its thread", async () => {
  const cardId = "9a8b7c6d-0000-4000-8000-000000000001";
  const optionId = "9a8b7c6d-0000-4000-8000-000000000002";
  const cardAsk: Ask = { ...ask, id: cardId, options: [{ label: "#q2" }] };
  const optionAsk: Ask = { ...ask, id: optionId, question: "Take the blue road?" };
  const replyTexts = ["First reply on the margin ask.", "Second reply on the margin ask."];
  const cardThread: AskRead = {
    ...askRead,
    ask: cardAsk,
    replies: replyTexts.map((body, index) => ({
      ...commentFixture,
      anchor: null,
      ask_id: cardId,
      body,
      id: `margin-reply-${index}`,
    })),
  };
  const map = {
    document: artifact.id,
    questions: [{ ask: optionId, block_id: "q2", reference: `dispatch://CORE-1/ask/${optionId}` }],
  };
  const queryClient = seededQueryClient();
  queryClient.removeQueries({
    exact: true,
    queryKey: ["references", "questions", "artifact", artifact.id],
  });
  const references = LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`);
  const base = fakeDocumentRuntime();
  const releaseBuild = base.holdBuilds();
  const fake: ReturnType<typeof fakeDocumentRuntime> = {
    ...base,
    runtime: {
      ...base.runtime,
      createEditor: async (...args): Promise<EditorHandle> => {
        const editor = await base.runtime.createEditor(...args);
        return {
          ...editor,
          setReferences(value) {
            editor.setReferences(value);
            value?.onKeys(plain(references));
          },
        };
      },
    },
  };
  const releaseReads = Promise.withResolvers<void>();
  const getAsk = spyOn(api, "getAsk");
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const blockText = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const getReferenceReads = spyOn(api, "getReferenceReads").mockImplementation(async (reads) => {
    await releaseReads.promise;
    return {
      items: reads.map((read) => ({
        body: read.startsWith("/api/v1/references/questions?")
          ? map
          : read === `/api/v1/asks/${cardId}`
            ? cardThread
            : read === `/api/v1/asks/${optionId}`
              ? { ...askRead, ask: optionAsk }
              : commentReadOf(read.slice(read.lastIndexOf("/") + 1)),
        read,
        status: 200,
      })),
      limit: reads.length,
      offset: 0,
      total: reads.length,
    } as never;
  });
  const { editors, view } = renderVersion(references.join(" and "), "/", {
    beside: (
      <MarginAskCard
        artifactSlug="spec"
        ask={cardAsk}
        owner={{ key: "CORE-1", kind: "issue" }}
        section="needs-you"
        selected={false}
      />
    ),
    fake,
    queryClient,
  });
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(["ask-thread", cardId])?.fetchStatus).toBe("fetching")
    );
    await act(async () => {
      await new Promise<void>((resolve) => setTimeout(resolve, 0));
    });
    expect(getReferenceReads).not.toHaveBeenCalled();
    await act(async () => releaseBuild());
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(1));
    const card = view.container.querySelector<HTMLElement>(`[data-margin-item="${cardId}"]`);
    if (card === null) throw new Error("the margin's open ask card was not drawn");
    expect(within(card).getByText(cardAsk.question)).toBeDefined();
    expect(card.textContent).toContain("#q2");
    expect(card.textContent).not.toContain(replyTexts[0]);
    const first = getReferenceReads.mock.calls[0]?.[0] ?? [];
    expect(first).toContain(`/api/v1/asks/${cardId}`);
    for (const id of LINKED_COMMENTS) expect(first).toContain(`/api/v1/comments/${id}`);
    expect(first.some((read) => read.startsWith("/api/v1/references/questions?"))).toBe(true);
    expect(getAsk).not.toHaveBeenCalled();

    await act(async () => releaseReads.resolve());
    await waitFor(() => {
      for (const text of replyTexts) expect(within(card).getByText(text)).toBeDefined();
      expect(queryClient.getQueryData<AskRead>(["ask-thread", cardId])).toEqual(cardThread);
      expect(queryClient.getQueryData<AskRead>(["ask", optionId])?.ask).toEqual(optionAsk);
      expect(drawnTitles(editors[0]?.references)).toEqual(
        Object.fromEntries(references.map((reference) => [reference, "CORE-1 · comment by alice"]))
      );
    });
    expect(getReferenceReads.mock.calls.flatMap(([reads]) => reads)).toContain(
      `/api/v1/asks/${optionId}`
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    releaseBuild();
    releaseReads.resolve();
    view.unmount();
    queryClient.clear();
    getReferenceReads.mockRestore();
    subscribers.mockRestore();
    blockText.mockRestore();
    getAsk.mockRestore();
  }
});

const SHORTENED = "dispatch://CORE-1/comment/5e6f7a8b";
const SHORTENED_WHOLE = "5e6f7a8b-0000-4000-8000-000000000009";

test("a shortened link's record is read with the page's records, however late its graph read answers", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const keys = [...LINKED_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`), SHORTENED];
  const graphRead = Promise.withResolvers<GraphReferences>();
  const ownGetReferences = api.getReferences.bind(api);
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference, options) =>
    reference === SHORTENED ? graphRead.promise : ownGetReferences(reference, options)
  );
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = answerCommentReadsTogether();
  const { editors, view } = renderVersion(keys.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(keys));
    });
    await waitFor(() =>
      expect(getReferences.mock.calls.some(([reference]) => reference === SHORTENED)).toBe(true)
    );
    await tick(60_000);
    expect(getReferenceReads).not.toHaveBeenCalled();

    await act(async () => {
      graphRead.resolve({
        edges: [],
        node: graphNode({
          id: SHORTENED_WHOLE,
          kind: "comment",
          ref: `dispatch://CORE-1/comment/${SHORTENED_WHOLE}`,
        }),
      });
    });
    await waitFor(() =>
      expect(drawnTitles(editors[0]?.references)[SHORTENED]).toBe("CORE-1 · comment by alice")
    );
    expect(getReferenceReads.mock.calls).toEqual([
      [[...LINKED_COMMENTS, SHORTENED_WHOLE].map((id) => `/api/v1/comments/${id}`)],
    ]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    realClock();
    view.unmount();
    getReferences.mockRestore();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

const DELETED_COMMENT = "9a8b7c6d-0000-4000-8000-000000000010";
const DELETED_BLOCK = `dispatch://CORE-1/comment/${DELETED_COMMENT}#b-b2`;

function commentReadOf(id: string) {
  const deleted = id === DELETED_COMMENT;
  return {
    comment: {
      author: { id: "alice", kind: "user" },
      body: deleted ? "" : "A remark.",
      deleted_at: deleted ? "2026-12-10T19:00:00Z" : null,
      deleted_by: deleted ? { id: "alice", kind: "user" } : null,
      edited_at: null,
      id,
      issue_key: "CORE-1",
    },
    replies: [],
  };
}

const MANY_COMMENTS = Array.from(
  { length: 200 },
  (_, index) => `${String(index).padStart(8, "0")}-0000-4000-8000-00000000abcd`
);

test("a gone block's post read joins the page's last request, however late the block read answers", async () => {
  jest.useFakeTimers();
  await warmMarkdownRenderer();
  const keys = [...MANY_COMMENTS.map((id) => `dispatch://CORE-1/comment/${id}`), DELETED_BLOCK];
  const blockRead = blockQuery(DELETED_BLOCK).meta?.referenceRead;
  if (typeof blockRead !== "string") throw new Error("a block's graph read names no single read");
  const commentReads = MANY_COMMENTS.map((id) => `/api/v1/comments/${id}`);
  const [first, last, ...beyond] = fullBatches([blockRead, ...commentReads], (read) => read);
  if (first === undefined || last === undefined || beyond.length > 0) {
    throw new Error("the document's reads should fill one request and leave a second");
  }
  const blockAnswer = Promise.withResolvers<unknown>();
  const member = (read: string) =>
    read === blockRead
      ? { body: { code: "NOT_FOUND", error: "block not found" }, read, status: 404 }
      : { body: commentReadOf(read.slice(read.lastIndexOf("/") + 1)), read, status: 200 };
  const answerOf = (reads: readonly string[]) => ({
    items: reads.map(member),
    limit: reads.length,
    offset: 0,
    total: reads.length,
  });
  const getComment = spyOn(api, "getComment");
  const getReferenceReads = spyOn(api, "getReferenceReads").mockImplementation(
    (reads) =>
      (reads.includes(blockRead)
        ? blockAnswer.promise.then(() => answerOf(reads))
        : Promise.resolve(answerOf(reads))) as never
  );
  const { editors, view } = renderVersion(keys.join(" and "));

  try {
    await waitFor(() => expect(editors[0]?.references).toBeDefined());
    act(() => {
      editors[0]?.references?.onKeys(plain(keys));
    });
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(1));
    await tick(60_000);
    expect(getReferenceReads.mock.calls).toEqual([[first]]);

    await act(async () => {
      blockAnswer.resolve(undefined);
    });
    await waitFor(() => expect(getReferenceReads).toHaveBeenCalledTimes(2));
    await tick(1_000);
    expect(getReferenceReads.mock.calls).toEqual([
      [first],
      [[...last, `/api/v1/comments/${DELETED_COMMENT}`]],
    ]);
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    realClock();
    view.unmount();
    getReferenceReads.mockRestore();
    getComment.mockRestore();
  }
});

test("a click on a reference in a past version opens what it names", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const { editors, view } = renderVersion();

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    act(() => {
      root.innerHTML =
        '<p><a class="dispatch-reference" role="link" aria-label="CORE-2, In progress, Fix the thing" data-dispatch-href="dispatch://CORE-2">CORE-2</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-route").textContent).toBe("/issues/CORE-2");
  } finally {
    view.unmount();
  }
});

test("a click on a person in a document opens nothing and keeps the reader's place", async () => {
  const user = userEvent.setup();
  const at = "/projects/CORE/documents/design?v=2#b-one";
  const { editors, view } = renderVersion(TEXT, at);

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    act(() => {
      root.innerHTML =
        '<p><a data-dispatch-href="dispatch://person/alice@example.com" href="">alice@example.com</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-location").textContent).toBe(at);
  } finally {
    view.unmount();
  }
});

/** The past version with `html` drawn in its editor, as the editor draws a linked picture: the
 *  schema's anchor around the picture, or around a Dispatch picture's wrapper. */
async function versionDrawing(html: string, options: Parameters<typeof renderVersion>[2] = {}) {
  const rendered = renderVersion(TEXT, "/", options);
  await waitFor(() => expect(rendered.editors).toHaveLength(1));
  const root = rendered.editors[0]?.root;
  if (root === undefined) throw new Error("editor root missing");
  act(() => {
    root.innerHTML = html;
  });
  const route = () => within(rendered.view.container).getByTestId("current-route").textContent;
  return { ...rendered, root, route };
}

/**
 * A click dispatched as the browser dispatches it after a press and a release on `target`, which
 * leaves the page's selection as the press made it; answers whether the page's handlers took it
 * (`defaultPrevented`). happy-dom follows a link as the click passes its anchor on the way up
 * (`HTMLAnchorElement.dispatchEvent`, `window.open(href, "_self")`), before a handler above the
 * anchor - React's, at the root - can take it, where a browser follows one only once the whole
 * dispatch is done. So the test window is put back where it was, or every later row would run
 * off the origin its answers are for.
 */
function click(target: Element, modifiers: MouseEventInit = {}): boolean {
  const event = new MouseEvent("click", {
    bubbles: true,
    button: 0,
    cancelable: true,
    ...modifiers,
  });
  const page = window.location.href;
  try {
    act(() => {
      target.dispatchEvent(event);
    });
  } finally {
    if (window.location.href !== page) {
      (window as unknown as HappyDOMWindow).happyDOM.setURL(page);
    }
  }
  return event.defaultPrevented;
}

/** Selects `node` whole, as ProseMirror's node selection of a picture leaves the page's selection. */
function selectWhole(node: Node): void {
  const range = document.createRange();
  range.selectNode(node);
  window.getSelection()?.removeAllRanges();
  window.getSelection()?.addRange(range);
}

const LINKED_PICTURES =
  '<p><a href="" data-dispatch-href="dispatch://CORE-2"><img alt="badge" src="https://example.com/b.png"></a> ' +
  '<a href="" data-dispatch-href="dispatch://CORE-2"><span data-dispatch-doc-picture="dispatch://CORE-1/artifact/shot-png@v1"><span>CORE-1 shot-png</span></span></a> ' +
  '<a href="https://u.com"><img alt="web" src="https://example.com/w.png"></a> ' +
  'See <a href="" data-dispatch-href="dispatch://CORE-2">the issue</a>.</p>';

test("a plain click on a picture inside a dispatch:// link opens it though the press selected the picture", async () => {
  for (const selector of ['img[alt="badge"]', "[data-dispatch-doc-picture] span"]) {
    const { root, route, view } = await versionDrawing(LINKED_PICTURES);
    try {
      const picture = root.querySelector(selector);
      if (picture === null) throw new Error(`no ${selector}`);
      selectWhole(picture.closest("a") ?? picture);
      expect(window.getSelection()?.isCollapsed).toBe(false);
      expect(click(picture), selector).toBe(true);
      await waitFor(() => expect(route(), selector).toBe("/issues/CORE-2"));
    } finally {
      window.getSelection()?.removeAllRanges();
      view.unmount();
    }
  }
});

test("a Ctrl or Cmd click on a picture inside a dispatch:// link opens the issue in a new tab and leaves the page where it is", async () => {
  const open = spyOn(window, "open").mockImplementation(() => null);
  const { root, route, view } = await versionDrawing(LINKED_PICTURES);
  try {
    const picture = root.querySelector('img[alt="badge"]');
    if (picture === null) throw new Error("no picture");
    for (const modifiers of [{ ctrlKey: true }, { metaKey: true }]) {
      expect(click(picture, modifiers)).toBe(true);
    }
    expect(open.mock.calls).toEqual([
      ["/issues/CORE-2", "_blank", "noopener,noreferrer"],
      ["/issues/CORE-2", "_blank", "noopener,noreferrer"],
    ]);
    expect(route()).toBe("/");
  } finally {
    open.mockRestore();
    view.unmount();
  }
});

test.each([
  ["a plain click", {}, false],
  ["a Ctrl click", { ctrlKey: true }, true],
  ["a Cmd click", { metaKey: true }, true],
] as const)(
  "%s on a linked picture resolves its pinned spec before opening it",
  async (_name, modifiers, newTab) => {
    const open = spyOn(window, "open").mockImplementation(() => null);
    const read = Promise.withResolvers<IssueReferenceSummary>();
    const queryClient = seededQueryClient();
    queryClient.removeQueries({ queryKey: ["issue-summary", "CORE-1"] });
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() => read.promise);
    const rendered = await versionDrawing(
      '<p><a href="" data-dispatch-href="dispatch://CORE-1/spec#b-p1@v3"><img alt="badge" src="https://example.com/b.png"></a></p>',
      { queryClient }
    );
    try {
      const picture = within(rendered.root).getByRole("img", { name: "badge" });
      expect(click(picture, modifiers)).toBe(true);
      expect(open).not.toHaveBeenCalled();
      expect(rendered.route()).toBe("/");
      await act(async () => {
        read.resolve({
          ...summary,
          documents: [
            {
              id: "artifact-1",
              kind: "doc",
              latest_version: 5,
              name: "core-1.md",
              primary: true,
              slug: "core-1-md",
            },
          ],
        });
      });
      if (newTab) {
        await waitFor(() =>
          expect(open.mock.calls).toEqual([
            ["/issues/CORE-1/artifacts/core-1-md?v=3", "_blank", "noopener,noreferrer"],
          ])
        );
        expect(rendered.route()).toBe("/");
      } else {
        await waitFor(() =>
          expect(within(rendered.view.container).getByTestId("current-location").textContent).toBe(
            "/issues/CORE-1/artifacts/core-1-md?v=3"
          )
        );
        expect(open).not.toHaveBeenCalled();
      }
    } finally {
      rendered.view.unmount();
      getIssueSummary.mockRestore();
      open.mockRestore();
    }
  }
);

test("a plain click on a picture inside a web link follows nothing: the page's link handler has it", async () => {
  const open = spyOn(window, "open").mockImplementation(() => null);
  const { root, route, view } = await versionDrawing(LINKED_PICTURES);
  try {
    const picture = root.querySelector('img[alt="web"]');
    if (picture === null) throw new Error("no picture");
    expect(click(picture)).toBe(true);
    expect(open).not.toHaveBeenCalled();
    expect(route()).toBe("/");
  } finally {
    open.mockRestore();
    view.unmount();
  }
});

test("a dispatch:// text link keeps its handling: a drag that ends on it and a modified click on it open nothing here", async () => {
  const open = spyOn(window, "open").mockImplementation(() => null);
  const { root, route, view } = await versionDrawing(LINKED_PICTURES);
  try {
    const words = root.querySelector(
      'a[data-dispatch-href="dispatch://CORE-2"]:not(:has(img, span))'
    );
    if (words === null) throw new Error("no text link");
    // A drag selection from the words before the link into its own words.
    const range = document.createRange();
    range.setStart(words.previousSibling ?? root, 1);
    range.setEnd(words.firstChild ?? words, 3);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    expect(click(words)).toBe(false);
    window.getSelection()?.removeAllRanges();
    for (const modifiers of [{ ctrlKey: true }, { metaKey: true }]) {
      expect(click(words, modifiers)).toBe(false);
    }
    expect(open).not.toHaveBeenCalled();
    expect(route()).toBe("/");
  } finally {
    window.getSelection()?.removeAllRanges();
    open.mockRestore();
    view.unmount();
  }
});
