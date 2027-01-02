import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { DisplayTree, GraphEdge, GraphReferences } from "@legion/contracts";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode, graphNodeFields, referencedByPageAt } from "../../__tests__/graph-fixture";
import { pressHeld, pressWithoutConnection } from "../../__tests__/held-press";
import { seedLinkedIssue } from "../../__tests__/linked-issues";
import { answerQuestionOf, NAMED_ASK, NAMED_QUESTION } from "../../__tests__/question-answers";
import { ApiError, api } from "../../api/client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { LIST_MORE_WORDS } from "../issue-page/details-leaves";
import type { BlockItemKind } from "./block-reference";
import { IssueReferencedBy } from "./IssueReferencedBy";
import { warmMarkdownRenderer } from "./markdown-engine";
import { ReferencedBy } from "./ReferencedBy";
import { type ReferencedByPage, referencedByWindow } from "./referenced-by-pages";
import type { ItemReference } from "./routes";
import { COMMENT, formTree } from "./task-form-drawing-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const createdAt = "2026-10-20T10:00:00Z";

function blockEdge(
  document: string,
  issueKey: string,
  blockId: string,
  encoded: string,
  text: string
) {
  return {
    created_at: createdAt,
    direction: "in",
    excerpt: { block_id: blockId, text },
    kind: "mentions",
    node: {
      ...graphNodeFields(),
      block_id: blockId,
      document,
      id: `${document.slice("dispatch://".length)}#${blockId}`,
      issue_key: issueKey,
      kind: "block",
      project: issueKey.split("-")[0],
      ref: `${document}#b-${encoded}`,
    },
    source_seq: 7,
  } satisfies GraphEdge;
}

function renderPanel(read: GraphReferences, reference = "dispatch://CORE-1") {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(read);
  const getReferencedByPage = spyOn(api, "getReferencedByPage").mockResolvedValue(
    referencedByPageAt(read.node, read.edges ?? [])
  );
  const getReferencedByCount = spyOn(api, "getReferencedByCount").mockResolvedValue({
    count: read.edges?.length ?? 0,
  });
  restorePages = () => {
    getReferencedByPage.mockRestore();
    getReferencedByCount.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  seedLinkedIssue(client, {
    documents: [],
    key: "CORE-1",
    status: "in_progress",
    title: "Fix the thing",
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {read.node.kind === "issue" ? (
          <IssueReferencedBy reference={reference} />
        ) : (
          <ReferencedBy reference={reference as ItemReference} />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, getReferencedByPage, getReferences, view };
}

function excerptRows(source: Element): (string | null | undefined)[][] {
  return [...source.querySelectorAll(":scope > ul > li")].map((row) => [
    row.querySelector("p")?.textContent?.replace(/\s+/g, " "),
    row.querySelector("a")?.getAttribute("href"),
  ]);
}

const CORE_1_DRAWN = '[aria-label="CORE-1, In progress, Fix the thing"]';

let restore: (() => void) | undefined;
let restorePages: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
  restorePages?.();
  restorePages = undefined;
});

test("Retry keeps the focus while the references are read again", async () => {
  const unavailable = new Error("References unavailable.");
  const answer = Promise.withResolvers<ReferencedByPage>();
  const getReferencedByPage = spyOn(api, "getReferencedByPage")
    .mockRejectedValueOnce(unavailable)
    .mockImplementation(() => answer.promise);
  const getReferencedByCount = spyOn(api, "getReferencedByCount").mockResolvedValue({ count: 0 });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <IssueReferencedBy reference="dispatch://CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    await pressHeld(userEvent.setup(), retry, {
      name: "Retry",
      sent: () => getReferencedByPage.mock.calls.length - 1,
    });
  } finally {
    await act(async () => answer.reject(unavailable));
    view.unmount();
    client.clear();
    getReferencedByPage.mockRestore();
    getReferencedByCount.mockRestore();
  }
});

const RETRIED_LISTS = [
  ["a document's list", <ReferencedBy key="list" reference="dispatch://CORE/plan" />],
  ["today's header", <IssueReferencedBy key="list" reference="dispatch://CORE-1" />],
  [
    "the new page's Details",
    <IssueReferencedBy
      key="list"
      pages={{ window: referencedByWindow(), words: LIST_MORE_WORDS }}
      reference="dispatch://CORE-1"
    />,
  ],
] as const;

for (const [name, list] of RETRIED_LISTS) {
  test.each([
    ["pressed once", 1],
    ["pressed twice", 2],
    ["pressed while its read already waits", 1],
  ] as const)(
    `${name}: Retry, %s without a connection, hands the focus on once the references were read`,
    async (pressed, presses) => {
      const unavailable = new Error("References unavailable.");
      const reads = [
        spyOn(api, "getReferences")
          .mockRejectedValueOnce(unavailable)
          .mockResolvedValue({ edges: [], node: graphNodeFields() } as unknown as GraphReferences),
        spyOn(api, "getReferencedByPage")
          .mockRejectedValueOnce(unavailable)
          .mockResolvedValue(referencedByPageAt(graphNode({ id: "CORE-1", kind: "issue" }), [])),
      ];
      const getReferencedByCount = spyOn(api, "getReferencedByCount").mockResolvedValue({
        count: 0,
      });
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const online = onlineManager.isOnline();
      const stopFocusFixup = emulateChromiumFocusFixup();
      const view = render(
        <main>
          <button type="button">Back</button>
          <MemoryRouter>
            <QueryClientProvider client={client}>{list}</QueryClientProvider>
          </MemoryRouter>
        </main>
      );
      try {
        const retry = await screen.findByRole("button", { name: "Retry" });
        if (pressed === "pressed while its read already waits") {
          act(() => {
            onlineManager.setOnline(false);
            void client.refetchQueries({ predicate: ({ state }) => state.status === "error" });
          });
          expect(client.getQueryCache().findAll({ fetchStatus: "paused" })).toHaveLength(1);
        }
        await pressWithoutConnection(userEvent.setup(), retry, "Retry", presses);
        await act(async () => onlineManager.setOnline(online));
        await screen.findByText("Nothing references this yet.");
        expect(reads.map((read) => read.mock.calls.length).filter((calls) => calls > 0)).toEqual([
          2,
        ]);
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
      } finally {
        onlineManager.setOnline(online);
        disarm();
        view.unmount();
        stopFocusFixup();
        client.clear();
        for (const read of [...reads, getReferencedByCount]) read.mockRestore();
      }
    }
  );
}

test("Retry says it is busy while the references are read again", async () => {
  const unavailable = new Error("References unavailable.");
  const answer = Promise.withResolvers<ReferencedByPage>();
  const getReferencedByPage = spyOn(api, "getReferencedByPage")
    .mockRejectedValueOnce(unavailable)
    .mockImplementation(() => answer.promise);
  const getReferencedByCount = spyOn(api, "getReferencedByCount").mockResolvedValue({ count: 0 });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <IssueReferencedBy reference="dispatch://CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const retry = await screen.findByRole("button", { name: "Retry" });
    await userEvent.setup().click(retry);
    await waitFor(() => expect(getReferencedByPage).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    const said = [
      retry.textContent,
      retry.getAttribute("aria-label"),
      retry.getAttribute("aria-description"),
    ].join(" ");
    expect(said).toContain("…");
  } finally {
    await act(async () => answer.reject(unavailable));
    view.unmount();
    client.clear();
    getReferencedByPage.mockRestore();
    getReferencedByCount.mockRestore();
  }
});

test("an answers edge is labelled Answer", async () => {
  const { getReferences, view } = renderPanel({
    edges: [
      {
        created_at: createdAt,
        direction: "in",
        kind: "answers",
        node: {
          ...graphNodeFields(),
          id: "11111111-1111-4111-8111-111111111111",
          issue_key: "OPS-1",
          kind: "comment",
          project: "OPS",
          ref: "dispatch://OPS-1/comment/11111111-1111-4111-8111-111111111111",
        },
        source_seq: null,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };
  const panel = await screen.findByRole("region", { name: "Referenced by" });
  expect(await within(panel).findByRole("link", { name: "Answer · OPS-1" })).toBeDefined();
});

test("two blocks of one document version citing the node are two rows under that document, each linked to its block", async () => {
  const notes = "dispatch://OPS-1/artifact/notes-md";
  const consoleError = spyOn(console, "error");
  const { getReferences, view } = renderPanel({
    edges: [
      blockEdge(notes, "OPS-1", "ship_it", "ship%5Fit", "Ship it as dispatch://CORE-1 says."),
      blockEdge(notes, "OPS-1", "p2", "p2", "And hold the rest for dispatch://CORE-1."),
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    consoleError.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByRole("link", { name: "Artifact · OPS-1" });
  expect(within(panel).getByRole("heading").textContent).toBe("Referenced by");
  const sources = panel.querySelectorAll(":scope > ul > li");
  expect(sources).toHaveLength(1);
  const source = within(sources[0] as HTMLElement);
  expect(source.getByRole("link", { name: "Artifact · OPS-1" })).toHaveAttribute(
    "href",
    "/issues/OPS-1/artifacts/notes-md"
  );
  expect(sources[0]?.querySelectorAll(":scope > ul > li")).toHaveLength(2);
  await waitFor(() =>
    expect(excerptRows(sources[0] as HTMLElement)).toEqual([
      ["Ship it as CORE-1 says.", "/issues/OPS-1/artifacts/notes-md#b-ship%5Fit"],
      ["And hold the rest for CORE-1.", "/issues/OPS-1/artifacts/notes-md#b-p2"],
    ])
  );
  expect(sources[0]?.querySelectorAll(`${CORE_1_DRAWN} svg[data-status-glyph]`)).toHaveLength(2);
  expect(consoleError.mock.calls.some((call) => String(call[0]).includes("same key"))).toBeFalse();
});

test("a source of one citing node links to where its mention is: a block at the block, a document at its excerpt's block", async () => {
  const { getReferences, view } = renderPanel({
    edges: [
      blockEdge("dispatch://OPS-1/spec", "OPS-1", "ship_it", "ship%5Fit", "Ship it."),
      {
        created_at: createdAt,
        direction: "in",
        excerpt: { block_id: "hold_it", text: "Hold it." },
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          id: "CORE/handbook-md",
          kind: "artifact",
          project: "CORE",
          ref: "dispatch://CORE/artifact/handbook-md",
        },
        source_seq: 8,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByText("Hold it.");
  expect(within(panel).getByRole("link", { name: "Artifact · OPS-1" })).toHaveAttribute(
    "href",
    "/issues/OPS-1/spec#b-ship%5Fit"
  );
  expect(within(panel).getByRole("link", { name: "Artifact · CORE" })).toHaveAttribute(
    "href",
    "/projects/CORE/documents/handbook-md#b-hold%5Fit"
  );
  expect(within(panel).getAllByRole("link")).toHaveLength(2);
});

test("one source citing two blocks of the shown document is two rows, each linked to its block and keeping its own state across a refetch", async () => {
  const user = userEvent.setup();
  const spec = "dispatch://CORE-1/spec";
  const citing = (blockId: string) =>
    ({
      block: {
        ...graphNodeFields(),
        block_id: blockId,
        document: spec,
        id: `CORE-1/spec#${blockId}`,
        issue_key: "CORE-1",
        kind: "block",
        project: "CORE",
        ref: `${spec}#b-${blockId}`,
      },
      created_at: createdAt,
      direction: "in",
      excerpt: { text: `Both of these hold: ${"the plan stands as written. ".repeat(12)}` },
      kind: "mentions",
      node: {
        ...graphNodeFields(),
        id: "c1",
        issue_key: "OPS-1",
        kind: "comment",
        project: "OPS",
        ref: "dispatch://OPS-1/comment/c1",
      },
      source_seq: 9,
    }) satisfies GraphEdge;
  const node = {
    ...graphNodeFields(),
    id: "CORE-1/spec",
    issue_key: "CORE-1",
    kind: "artifact",
    ref: spec,
  } as const;
  const consoleError = spyOn(console, "error");
  const { client, getReferences, view } = renderPanel(
    { edges: [citing("a"), citing("b")], node },
    spec
  );
  restore = () => {
    getReferences.mockRestore();
    consoleError.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByRole("link", { name: "Comment · OPS-1" });
  const rows = () =>
    [...panel.querySelectorAll<HTMLElement>(":scope > ul > li > ul > li")].map((row) => [
      within(row)
        .getByRole("link", { name: /^block / })
        .getAttribute("href"),
      within(row).getByRole("button").getAttribute("aria-expanded"),
    ]);
  expect(rows()).toEqual([
    ["/issues/CORE-1/spec#b-a", "false"],
    ["/issues/CORE-1/spec#b-b", "false"],
  ]);

  const showMore = within(panel).getAllByRole("button", { name: "Show more" });
  await user.click(showMore[1] as HTMLElement);
  expect(rows()).toEqual([
    ["/issues/CORE-1/spec#b-a", "false"],
    ["/issues/CORE-1/spec#b-b", "true"],
  ]);

  getReferences.mockResolvedValue({ edges: [citing("b")], node });
  await act(() => client.refetchQueries());
  expect(rows()).toEqual([["/issues/CORE-1/spec#b-b", "true"]]);
  expect(consoleError.mock.calls.some((call) => String(call[0]).includes("same key"))).toBeFalse();
});

function itemBlockEdge(kind: BlockItemKind, id: string, blockId: string, text: string) {
  const item = `dispatch://OPS-1/${kind}/${id}`;
  return {
    created_at: createdAt,
    direction: "in",
    excerpt: { block_id: blockId, text },
    kind: "mentions",
    node: {
      ...graphNodeFields(),
      block_id: blockId,
      id: `${kind}/${id}#${blockId}`,
      issue_key: "OPS-1",
      kind: "block",
      parent: { id, kind, ref: item },
      project: "OPS",
      ref: `${item}#b-${blockId}`,
    },
    source_seq: 10,
  } satisfies GraphEdge;
}

test("blocks of one comment citing the node are rows under that comment, labelled and linked as it, each row at its block", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const message = "33333333-3333-4333-8333-333333333333";
  const { getReferences, view } = renderPanel({
    edges: [
      itemBlockEdge("comment", comment, "b1", "Alpha cites dispatch://CORE-1."),
      itemBlockEdge("comment", comment, "b2", "Beta cites it too."),
      itemBlockEdge("message", message, "b1", "The message cites dispatch://CORE-1."),
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByText("Beta cites it too.");
  const sources = panel.querySelectorAll<HTMLElement>(":scope > ul > li");
  expect(sources).toHaveLength(2);
  const commentSource = within(sources[0] as HTMLElement);
  expect(commentSource.getByRole("link", { name: "Comment · OPS-1" })).toHaveAttribute(
    "href",
    `/issues/OPS-1/comments/${comment}`
  );
  await waitFor(() =>
    expect(excerptRows(sources[0] as HTMLElement)).toEqual([
      ["Alpha cites CORE-1.", `/issues/OPS-1/comments/${comment}#b-b1`],
      ["Beta cites it too.", `/issues/OPS-1/comments/${comment}#b-b2`],
    ])
  );
  const messageSource = within(sources[1] as HTMLElement);
  expect(messageSource.getByRole("link", { name: "Message · OPS-1" })).toHaveAttribute(
    "href",
    `/issues/OPS-1/messages/${message}#b-b1`
  );
  await waitFor(() =>
    expect(sources[1]?.querySelector("p")?.textContent?.replace(/\s+/g, " ")).toBe(
      "The message cites CORE-1."
    )
  );
  expect(sources[1]?.querySelector(CORE_1_DRAWN)).not.toBeNull();
});

test("a row of a deleted citing post reads as deleted, an edited one says so, and a standing one neither", async () => {
  const postEdge = (
    kind: "comment" | "message",
    id: string,
    marks: Partial<GraphEdge["node"]>,
    excerpt?: string
  ): GraphEdge => ({
    created_at: createdAt,
    direction: "in",
    ...(excerpt === undefined ? {} : { excerpt: { text: excerpt } }),
    kind: "mentions",
    node: {
      ...graphNodeFields(),
      id,
      issue_key: "OPS-1",
      kind,
      project: "OPS",
      ref: `dispatch://OPS-1/${kind}/${id}`,
      ...marks,
    },
    source_seq: 11,
  });
  const { getReferences, view } = renderPanel({
    edges: [
      postEdge("comment", "11111111-1111-4111-8111-111111111111", {
        deleted_at: "2026-10-20T11:00:00Z",
        deleted_by: { id: "alice", kind: "user" },
        edited_at: "2026-10-20T10:00:00Z",
      }),
      postEdge(
        "message",
        "33333333-3333-4333-8333-333333333333",
        { edited_at: "2026-10-20T10:30:00Z" },
        "The message cites dispatch://CORE-1."
      ),
      postEdge("comment", "44444444-4444-4444-8444-444444444444", {}, "A comment cites it."),
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByText("A comment cites it.");
  const sources = [...panel.querySelectorAll<HTMLElement>(":scope > ul > li")];
  expect(sources).toHaveLength(3);
  const [deleted, edited, standing] = sources as [HTMLElement, HTMLElement, HTMLElement];
  expect(deleted.querySelector("[data-post-deleted]")?.textContent).toContain("Deleted by alice");
  expect(deleted.textContent).not.toContain("edited");
  expect(edited.textContent).toContain("· edited");
  expect(edited.querySelector("[data-post-deleted]")).toBeNull();
  expect(standing.textContent).not.toContain("edited");
  expect(standing.querySelector("[data-post-deleted]")).toBeNull();
});

test("parts of one ask citing the node are rows under that ask, named as the ask rather than as an artifact", async () => {
  const ask = "22222222-2222-4222-8222-222222222222";
  const { getReferences, view } = renderPanel({
    edges: [
      itemBlockEdge("ask", ask, "b1", "Ship it once dispatch://CORE-1 lands?"),
      itemBlockEdge("ask", ask, "b3", "Hold — dispatch://CORE-1 is not ready."),
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByRole("link", { name: "Ask · OPS-1" });
  const sources = panel.querySelectorAll<HTMLElement>(":scope > ul > li");
  expect(sources).toHaveLength(1);
  expect(within(panel).getByRole("link", { name: "Ask · OPS-1" })).toHaveAttribute(
    "href",
    `/issues/OPS-1/asks/${ask}`
  );
  expect(within(panel).queryByRole("link", { name: /^Artifact/ })).not.toBeInTheDocument();
  await waitFor(() =>
    expect(excerptRows(sources[0] as HTMLElement)).toEqual([
      ["Ship it once CORE-1 lands?", `/issues/OPS-1/asks/${ask}#b-b1`],
      ["Hold — CORE-1 is not ready.", `/issues/OPS-1/asks/${ask}#b-b3`],
    ])
  );
});

test("a block of a project document's comment links to its comment, with no fragment", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const item = `dispatch://CORE/artifact/handbook-md/comment/${comment}`;
  const { getReferences, view } = renderPanel({
    edges: [
      {
        created_at: createdAt,
        direction: "in",
        excerpt: { block_id: "b2", text: "Beta cites dispatch://CORE-1." },
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          block_id: "b2",
          id: `comment/${comment}#b2`,
          kind: "block",
          parent: { id: comment, kind: "comment", ref: item },
          project: "CORE",
          ref: `${item}#b-b2`,
        },
        source_seq: 10,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await waitFor(() =>
    expect(panel.querySelector("li li p")?.textContent?.replace(/\s+/g, " ")).toBe(
      "Beta cites CORE-1."
    )
  );
  expect(panel.querySelector(`li li p ${CORE_1_DRAWN}`)).not.toBeNull();
  expect(within(panel).getByRole("link", { name: "Comment · CORE" })).toHaveAttribute(
    "href",
    `/projects/CORE/documents/handbook-md?comment=${comment}`
  );
});

async function blockExcerptPanel(text: string, tree = false) {
  const edge = blockEdge("dispatch://CORE-2/artifact/spec-md", "CORE-2", "b1", "b1", text);
  const excerpt = tree ? { ...edge.excerpt, text_tree: displayTree(text) } : edge.excerpt;
  const { getReferences, view } = renderPanel({
    edges: [{ ...edge, excerpt }],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };
  return screen.findByRole("region", { name: "Referenced by" });
}

test.each([
  ["the cut left empty", ""],
  ["the cut left inside its opening line", `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`],
])("a block whose excerpt %s is linked to its block and draws no excerpt", async (_, text) => {
  const panel = await blockExcerptPanel(text);
  const row = await waitFor(() => {
    const found = panel.querySelector("li li");
    expect(found).not.toBeNull();
    return found as HTMLElement;
  });
  expect(row.querySelector("p")).toBeNull();
  expect(row.querySelector("[data-markdown-preview], .dispatch-markdown")).toBeNull();
});

const TASK = ':::plan_task{#b1 serves="dispatch://CORE-2/spec#b-r1"}\nRetry the relay once';
const CALLOUT = ':::callout{#b1 kind="note" title="Watch the relay"}\nRetry the relay once\n:::';
const LONG = `:::callout{#b1-${"x".repeat(300)} title="Watch the relay"}\nRetry the relay once\n:::`;

test.each([
  ["a plan task", TASK, false],
  ["a callout with a title", CALLOUT, false],
  ["a callout with a title, with its tree", CALLOUT, true],
  ["a callout with a long id, with its tree", LONG, true],
  ["a callout cut inside its title", ':::callout{#b1 title="Watch the relay', false],
] as const)(
  "a block whose excerpt is %s draws the words a person wrote",
  async (name, text, tree) => {
    const panel = await blockExcerptPanel(text, tree);
    const words = name.startsWith("a callout") ? "Watch the relay" : "Retry the relay once";
    await waitFor(() => expect(within(panel).getByText(words, { exact: false })).toBeTruthy());
    if (!name.endsWith("inside its title")) expect(panel.textContent).toContain("Retry the relay");
    expect(panel.textContent).not.toContain(":::");
    const more = within(panel).queryAllByRole("button", { name: "Show more" });
    expect(more).toHaveLength(text === LONG ? 1 : 0);
  }
);

test("a citing comment's excerpt is rendered, and a citing issue's title is shown as written", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const written = "See [the plan](https://example.test/plan) **first**";
  const { getReferences, view } = renderPanel({
    edges: [
      {
        created_at: createdAt,
        direction: "in",
        excerpt: { text: written },
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          id: comment,
          issue_key: "OPS-1",
          kind: "comment",
          project: "OPS",
          ref: `dispatch://OPS-1/comment/${comment}`,
        },
        source_seq: 11,
      },
      {
        created_at: createdAt,
        direction: "in",
        excerpt: { text: written },
        kind: "blocked_by",
        node: {
          ...graphNodeFields(),
          id: "OPS-2",
          issue_key: "OPS-2",
          kind: "issue",
          project: "OPS",
          ref: "dispatch://OPS-2",
        },
        source_seq: 12,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  const sources = panel.querySelectorAll<HTMLElement>(":scope > ul > li");
  expect(sources).toHaveLength(2);
  const fromComment = within(sources[0] as HTMLElement);
  expect(await fromComment.findByRole("link", { name: "the plan" })).toHaveAttribute(
    "href",
    "https://example.test/plan"
  );
  expect(fromComment.getByText("first", { selector: "strong" })).toBeDefined();
  expect(within(sources[1] as HTMLElement).getByText(written)).toBeDefined();
});

const COMMENT_ID = "11111111-1111-4111-8111-111111111111";

function literalEdge(text: string, block: boolean, tree: boolean): GraphEdge {
  const excerpt = {
    ...(block ? { block_id: "b1" } : {}),
    text,
    ...(tree ? { text_tree: displayTree(text) } : {}),
  };
  if (block) return { ...itemBlockEdge("comment", COMMENT_ID, "b1", text), excerpt };
  return {
    created_at: createdAt,
    direction: "in",
    excerpt,
    kind: "mentions",
    node: {
      ...graphNodeFields(),
      id: COMMENT_ID,
      issue_key: "OPS-1",
      kind: "comment",
      project: "OPS",
      ref: `dispatch://OPS-1/comment/${COMMENT_ID}`,
    },
    source_seq: 11,
  };
}

const LITERALS = [
  ":::literal-probe remains visible. See dispatch://CORE-1.",
  ':::plan_task{#t1 serves="x"} is what the Plan tab drew. See dispatch://CORE-1.',
];

test.each(
  LITERALS.flatMap((text) =>
    [true, false].flatMap((block) => [true, false].map((tree) => ({ block, text, tree })))
  )
)(
  "a citing comment that opens with colons draws its words and link: $text, as a block $block, with a tree $tree",
  async ({ block, text, tree }) => {
    await warmMarkdownRenderer();
    const { getReferences, view } = renderPanel({
      edges: [literalEdge(text, block, tree)],
      node: {
        ...graphNodeFields(),
        id: "CORE-1",
        issue_key: "CORE-1",
        kind: "issue",
        ref: "dispatch://CORE-1",
      },
    });
    restore = () => {
      getReferences.mockRestore();
      view.unmount();
    };

    const panel = await screen.findByRole("region", { name: "Referenced by" });
    const words = text.slice(0, text.indexOf(" See"));
    await waitFor(() => expect(panel.textContent).toContain(words));
    expect(
      within(panel)
        .getAllByRole("link")
        .map((link) => link.getAttribute("href"))
    ).toContain("/issues/CORE-1");
  }
);

test.each([":::plan_task{#t1}", ":::plan_task{#t1} example"])(
  "a related issue's title that opens with colons is drawn as written: %s",
  async (title) => {
    const { getReferences, view } = renderPanel({
      edges: [
        {
          created_at: createdAt,
          direction: "in",
          excerpt: { text: title },
          kind: "blocked_by",
          node: {
            ...graphNodeFields(),
            id: "OPS-2",
            issue_key: "OPS-2",
            kind: "issue",
            project: "OPS",
            ref: "dispatch://OPS-2",
          },
          source_seq: 12,
        },
      ],
      node: {
        ...graphNodeFields(),
        id: "CORE-1",
        issue_key: "CORE-1",
        kind: "issue",
        ref: "dispatch://CORE-1",
      },
    });
    restore = () => {
      getReferences.mockRestore();
      view.unmount();
    };
    const panel = await screen.findByRole("region", { name: "Referenced by" });
    expect(await within(panel).findByText(title)).toBeDefined();
  }
);

test("a check whose long opener is drawn from its tree is clamped with Show more", async () => {
  await warmMarkdownRenderer();
  const serves = Array.from({ length: 11 }, (_, n) => `dispatch://CORE-2/spec#b-r${n}`).join(" ");
  const text = `:::check{#b1 serves="${serves}" surface="browser" run="a" when="before_merge" negative_control="c"}\nRetry the relay once.\n:::`;
  const edge = blockEdge("dispatch://CORE-2/artifact/spec-md", "CORE-2", "b1", "b1", text);
  const tree = displayTree(text);
  expect((tree?.content as DisplayTree[] | undefined)?.[0]?.type).toBe("check");
  const { getReferences, view } = renderPanel({
    edges: [{ ...edge, excerpt: { ...edge.excerpt, text, text_tree: tree } }],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };
  const panel = await screen.findByRole("region", { name: "Referenced by" });
  expect(await within(panel).findByRole("button", { name: "Show more" })).toBeDefined();
});

test("a document block's excerpt is drawn from its tree and reads a #id against its document", async () => {
  await warmMarkdownRenderer();
  const answers = answerQuestionOf("artifact", "plan-artifact");
  const { getReferences, view } = renderPanel({
    edges: [
      {
        created_at: createdAt,
        direction: "in",
        excerpt: {
          block_id: "b1",
          text: "Decide #q2 now.",
          text_tree: displayTree("Decide #q2 later."),
        },
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          block_id: "b1",
          document: "dispatch://CORE-2/artifact/plan-md",
          id: "CORE-2/plan-md#b1",
          issue_key: "CORE-2",
          kind: "block",
          parent: {
            id: "plan-artifact",
            kind: "artifact",
            ref: "dispatch://CORE-2/artifact/plan-md",
          },
          project: "CORE",
          ref: "dispatch://CORE-2/artifact/plan-md#b-b1",
        },
        source_seq: 13,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    answers.restore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await waitFor(() =>
    expect(panel.querySelector(`[data-dispatch-ref="${NAMED_ASK}"]`)?.textContent).toBe(
      NAMED_QUESTION
    )
  );
  expect(panel.textContent).toContain(`Decide ${NAMED_QUESTION} later.`);
});

test("a serves edge reads as served by and a needs edge as needed by", async () => {
  const plan = "dispatch://CORE-1/artifact/plan-md";
  const verification = "dispatch://CORE-1/artifact/verification-md";
  const { getReferences, view } = renderPanel(
    {
      edges: [
        { ...blockEdge(verification, "CORE-1", "c1", "c1", "Run the suite."), kind: "serves" },
        { ...blockEdge(plan, "CORE-1", "t1", "t1", "Write the panel."), kind: "needs" },
      ],
      node: {
        ...graphNodeFields(),
        block_id: "r1",
        document: "dispatch://CORE-1/spec",
        id: "CORE-1/spec#r1",
        issue_key: "CORE-1",
        kind: "block",
        ref: "dispatch://CORE-1/spec#b-r1",
      },
    },
    "dispatch://CORE-1/spec#b-r1"
  );
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByText("Run the suite.");
  expect(within(panel).getByRole("link", { name: "served by · CORE-1" })).toBeTruthy();
  expect(within(panel).getByRole("link", { name: "needed by · CORE-1" })).toBeTruthy();
});

test("a link reads the same under either of its names, told apart by what it comes from", async () => {
  const from = (kind: "artifact" | "component" | "issue", id: string) => ({
    created_at: "2026-11-30T00:00:00Z",
    direction: "in" as const,
    node: { ...graphNodeFields(), id, kind, project: "CORE" },
    source_seq: null,
  });
  const names = {
    "Attached document": ["attached_to", "part_of", "artifact"],
    "Blocked issue": ["blocked_by", "needs", "issue"],
    "Child issue": ["child_of", "part_of", "issue"],
    Component: ["depends_on", "needs", "component"],
  } as const;
  const { getReferences, view } = renderPanel(
    {
      edges: Object.entries(names).flatMap(([label, [old, stays, kind]]) =>
        [old, stays].map((name) => ({ ...from(kind, `${label} by ${name}`), kind: name }))
      ),
      node: { ...graphNodeFields(), id: "CORE-1", issue_key: "CORE-1", kind: "issue" },
    },
    "dispatch://CORE-1"
  );
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  for (const label of Object.keys(names)) {
    expect(await within(panel).findAllByText(`${label} · CORE`), label).toHaveLength(2);
  }
});

test("Retry keeps the focus while the read it sent is out, and a press then sends nothing", async () => {
  const read: GraphReferences = {
    edges: [],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  };
  const { client, getReferencedByPage, getReferences, view } = renderPanel(read);
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
    client.clear();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await within(panel).findByText("Nothing references this yet.");
  getReferencedByPage.mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "The read failed." })
  );
  await act(() => client.refetchQueries());
  const retry = await within(panel).findByRole("button", { name: "Retry" });
  const held = Promise.withResolvers<ReferencedByPage>();
  getReferencedByPage.mockImplementationOnce(() => held.promise);
  const before = getReferencedByPage.mock.calls.length;
  await pressHeld(userEvent.setup(), retry, {
    name: "Retry",
    sent: () => getReferencedByPage.mock.calls.length - before,
  });

  await act(async () => held.resolve(referencedByPageAt(read.node, [])));
  await waitFor(() =>
    expect(within(panel).queryByText("Referenced by unavailable.")).not.toBeInTheDocument()
  );
});

test("a graph excerpt whose tree holds a task-shaped comment draws it as the server sent it", async () => {
  await warmMarkdownRenderer();
  const tree = formTree("task-form-checked-heading");
  const before = structuredClone(tree);
  const { getReferences, view } = renderPanel({
    edges: [
      {
        created_at: createdAt,
        direction: "in",
        excerpt: { block_id: "b1", text: "- [x] <!-- -->\n  # Heading CHARLIE", text_tree: tree },
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          block_id: "b1",
          document: "dispatch://CORE-2/artifact/plan-md",
          id: "CORE-2/plan-md#b1",
          issue_key: "CORE-2",
          kind: "block",
          parent: {
            id: "plan-artifact",
            kind: "artifact",
            ref: "dispatch://CORE-2/artifact/plan-md",
          },
          project: "CORE",
          ref: "dispatch://CORE-2/artifact/plan-md#b-b1",
        },
        source_seq: 13,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  restore = () => {
    getReferences.mockRestore();
    view.unmount();
  };

  const panel = await screen.findByRole("region", { name: "Referenced by" });
  await waitFor(() => expect(panel.textContent).toContain("Heading CHARLIE"));
  expect(panel.textContent).toContain(COMMENT);
  expect(panel.querySelector('li[data-item-type="task"] input[type="checkbox"]')).not.toBeNull();
  expect(tree, "the excerpt's tree reads as it did before").toEqual(before);
});
