import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { AskRead, DisplayTree } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { type IssueWithDocuments, linkedIssues } from "../../__tests__/linked-issues";
import { api } from "../../api/client";
import { Publisher } from "../issue-page/projection-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { PlainText, usePlainHeadline } from "./plain-text";
import { type PublishedReferences, ReferenceNamesProvider } from "./reference-names";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, FORMS, formTree, withoutFormComments } from "./task-form-drawing-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

function publication({
  names = new Map(),
  unnamed = [],
}: {
  names?: ReadonlyMap<string, string>;
  unnamed?: readonly string[];
}): PublishedReferences {
  return {
    ambiguous: new Set(),
    asked: new Set([...names.keys(), ...unnamed]),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map([...names].map(([reference, words]) => [reference, { words }])),
    statuses: new Map(),
    unnamed: new Set(unnamed),
  };
}

function page(client: QueryClient, published: PublishedReferences, children: ReactNode) {
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Publisher published={published} />
          {children}
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function client(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

const CORE_2: IssueWithDocuments = {
  documents: [],
  key: "CORE-2",
  status: "in_progress",
  title: "Drain the queue",
};

test("a plain line and a link name another issue's block the batch answered with no words alike, by one read", async () => {
  const block = "dispatch://CORE-2/spec#b-r1";
  const text = "Keep the queue drained.";
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "r1",
      document: "dispatch://CORE-2/spec",
      id: "CORE-2/spec#r1",
      issue_key: "CORE-2",
      kind: "block",
      project: "CORE",
      ref: block,
      text,
      text_tree: displayTree(text),
    },
  });
  spies.push(getReferences, spyOn(linkedIssues, "read").mockResolvedValue(CORE_2));
  const markdown = `See ${block} first`;
  const view = render(
    page(
      client(),
      publication({ unnamed: [block] }),
      <>
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
          {(line) => <span data-testid="line">{line ?? ""}</span>}
        </PlainText>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </>
    )
  );
  try {
    await within(view.container).findByRole("link", { name: text });
    await waitFor(() => expect(view.getByTestId("line").textContent).toBe(`See ${text} first`));
    expect(getReferences, "the line and the link read the block twice").toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

const LONG_ASK_ID = "6b3f2a10-4c5d-4e6f-8a9b-0c1d2e3f4a5b";
const LONG_ASK = `dispatch://CORE-1/ask/${LONG_ASK_ID}`;
const LONG_QUESTION =
  "Should the outline keep every folded branch closed after the reader reloads the page twice?";

test("an ask's citation reads the same from the page's batch, from its own read and in a link", async () => {
  const asker = { id: "planner", kind: "session" };
  const citation = "CORE-1 · question by session:planner…";
  spies.push(
    spyOn(api, "getAsk").mockResolvedValue({
      answers: [],
      ask: {
        anchor: null,
        answer: null,
        artifact_id: null,
        asked_of: null,
        asked_of_at: null,
        asked_of_by: null,
        author: asker,
        block_id: null,
        created_at: "2026-01-01T00:00:00Z",
        edited_at: null,
        id: LONG_ASK_ID,
        issue_key: "CORE-1",
        kind: "question",
        multiple: false,
        opened_event_id: 1,
        options: [],
        question: LONG_QUESTION,
        question_tree: displayTree(LONG_QUESTION),
        state: "open",
        urgency: "med",
      },
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    } as unknown as AskRead)
  );
  const markdown = `See ${LONG_ASK} now`;
  const tree = displayTree(LONG_QUESTION);
  if (tree === undefined) throw new Error("the engine read no question");
  const published: PublishedReferences = {
    ambiguous: new Set(),
    asked: new Set([LONG_ASK]),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map([[LONG_ASK, { cited: { author: asker }, taskComments: WHOLE_TEXT, tree }]]),
    statuses: new Map(),
    unnamed: new Set(),
  };
  const view = render(
    <QueryClientProvider client={client()}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Publisher published={published} />
          <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
            {(line) => <span data-testid="batch">{line ?? ""}</span>}
          </PlainText>
        </ReferenceNamesProvider>
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
          {(line) => <span data-testid="own">{line ?? ""}</span>}
        </PlainText>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    await within(view.container).findByRole("link", { name: citation });
    await waitFor(() => expect(view.getByTestId("own").textContent).toBe(`See ${citation} now`));
    expect(view.getByTestId("batch").textContent, "the batch's name").toBe(`See ${citation} now`);
  } finally {
    view.unmount();
  }
});

function FirstLine({ markdown }: { markdown: string }): ReactNode {
  const { reads, text } = usePlainHeadline(undefined, markdown, {
    firstLine: true,
    taskComments: WHOLE_TEXT,
  });
  return (
    <>
      {reads}
      <span data-testid="first">{text?.text ?? ""}</span>
    </>
  );
}

test("an ordered item that opens a list of its own reads its number before its first words", async () => {
  const markdown = "1. - a\n   - b\n2. c";
  const view = render(
    page(
      client(),
      publication({}),
      <>
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown}>
          {(line) => <span data-testid="whole">{line ?? ""}</span>}
        </PlainText>
        <FirstLine markdown={markdown} />
        <PlainText taskComments={WHOLE_TEXT} markdown={markdown} tree={displayTree(markdown)}>
          {(line) => <span data-testid="read">{line ?? ""}</span>}
        </PlainText>
      </>
    )
  );
  try {
    await waitFor(() => expect(view.getByTestId("whole").textContent).toBe("1. a b 2. c"));
    expect(view.getByTestId("first").textContent).toBe("1. a");
    expect(view.getByTestId("read").textContent).toBe("1. a b 2. c");
  } finally {
    view.unmount();
  }
});

async function plainLineOf(
  tree: DisplayTree,
  taskComments: TaskCommentScope = WHOLE_TEXT
): Promise<{ kept: boolean; line: string | null }> {
  const before = structuredClone(tree);
  const view = render(
    page(
      client(),
      publication({}),
      <PlainText markdown="" taskComments={taskComments} tree={tree}>
        {(line) => (line === undefined ? null : <output>{line}</output>)}
      </PlainText>
    )
  );
  try {
    const output = await waitFor(() => {
      const found = view.container.querySelector("output");
      expect(found).not.toBeNull();
      return found as HTMLOutputElement;
    });
    return { kept: Bun.deepEquals(tree, before, true), line: output.textContent };
  } finally {
    view.unmount();
  }
}

for (const { checked, name } of FORMS) {
  // If this test fails because it is brittle, delete it.
  test(`a plain line of ${name}, its task ${checked ? "checked" : "unchecked"}, reads the block after the comment and no comment`, async () => {
    const drawn = await plainLineOf(formTree(name));
    const reference = await plainLineOf(withoutFormComments(formTree(name)));
    expect(drawn.line).toBe(reference.line);
    expect(drawn.line).not.toContain("<!--");
    expect(drawn.line).toContain("CHARLIE");
    expect(drawn.kept, "the tree reads as it did before").toBe(true);

    const cut = await plainLineOf(formTree(name), EMPTY_CUT);
    expect(cut.line).toBe(`${COMMENT} ${reference.line}`);
    expect(cut.kept).toBe(true);
  });
}
