import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  READING_MATH_LINE,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type {
  Artifact,
  ArtifactText,
  CommentRead,
  DisplayTree,
  IssueReferenceSummary,
} from "../../api/types";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  agentArtifactQuery,
  artifactTextQuery,
  commentQuery,
  documentSummaryQuery,
  issueSummaryQuery,
} from "./reference-target";
import { Unfurl } from "./Unfurl";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-math",
      kind: "doc",
      latest_version: null,
      name: `Issue document ${READING_MATH_LINE}`,
      primary: true,
      slug: "math-notes",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "testing",
  title: `Issue ${READING_MATH_LINE}`,
};

const artifact: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-math",
  issue_key: null,
  kind: "doc",
  name: `Agent document ${READING_MATH_LINE}`,
  primary: false,
  project: "",
  ref_key: "agent/session-1/math-notes",
  session_id: "session-1",
  slug: "math-notes",
  versions: [],
};

function client(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function renderCard(queryClient: QueryClient, body: string) {
  return render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body={body} />
    </QueryClientProvider>
  );
}

function expectWords(card: HTMLElement, expected: string): void {
  const words = card.firstElementChild;
  expect(words?.tagName).toBe("SPAN");
  expect(words?.textContent).toBe(expected);
  expect(words?.querySelector("[data-math], [data-math-error]")).toBeNull();
}

test("reference-card-words: authored issue, spec and document names keep inline math as characters", async () => {
  for (const [body, expected] of [
    ["dispatch://CORE-1", `Issue ${READING_MATH_LINE}`],
    ["dispatch://CORE-1/spec", `Issue ${READING_MATH_LINE}`],
    ["dispatch://CORE-1/artifact/math-notes", `Issue document ${READING_MATH_LINE}`],
    ["dispatch://CORE/artifact/math-notes", `Project document ${READING_MATH_LINE}`],
    ["dispatch://agent/session-1/artifact/math-notes", `Agent document ${READING_MATH_LINE}`],
  ]) {
    const queryClient = client();
    queryClient.setQueryData(issueSummaryQuery("CORE-1").queryKey, summary);
    queryClient.setQueryData(documentSummaryQuery("CORE", "math-notes").queryKey, {
      id: "artifact-math",
      kind: "doc",
      latest_version: null,
      name: `Project document ${READING_MATH_LINE}`,
      project: "CORE",
      slug: "math-notes",
    });
    queryClient.setQueryData(agentArtifactQuery("session-1", "math-notes").queryKey, artifact);
    const emptyText: ArtifactText = {
      markdown: "",
      token: "sha256:empty-document",
      unsettled: true,
      version: null,
    };
    queryClient.setQueryData(artifactTextQuery("artifact-math", undefined).queryKey, emptyText);
    const view = renderCard(queryClient, body);
    try {
      const card = await within(view.container).findByRole("link");
      await waitFor(() => expectWords(card, expected));
    } finally {
      view.unmount();
      queryClient.clear();
    }
  }
});

test("reference-card-words: a record headline cuts its plain formula sources to 60 characters", async () => {
  const readings: { tree: DisplayTree; expected: string }[] = [
    {
      expected: "Compare x^2 first. \\frac{a}{b} \\begin{equation}x=y\\end{equat…",
      tree: READING_MATH_TREE,
    },
    {
      expected: "Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin{equation}x=…",
      tree: READING_MATH_TEXT_TREE,
    },
  ];
  for (const { expected, tree } of readings) {
    const read: CommentRead = {
      comment: {
        anchor: null,
        ask_id: null,
        author: { id: "alice", kind: "user" },
        body: READING_MATH_TEXT,
        body_tree: tree,
        created_at: "2026-09-10T00:00:00Z",
        edited_at: null,
        id: "comment-1",
        issue_key: "CORE-1",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
        turn: null,
        ...commentDeliveryFields(),
      },
      replies: [],
    };
    const queryClient = client();
    queryClient.setQueryData(commentQuery("comment-1").queryKey, read);
    const view = renderCard(queryClient, "dispatch://CORE-1/comment/comment-1");
    try {
      const card = await within(view.container).findByRole("link");
      await waitFor(() => expectWords(card, expected));
    } finally {
      view.unmount();
      queryClient.clear();
    }
  }
});

test("reference-card-words: a loading title keeps the raw reference until its authored math name arrives", async () => {
  const read = Promise.withResolvers<IssueReferenceSummary>();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockReturnValue(read.promise);
  const queryClient = client();
  const view = renderCard(queryClient, "dispatch://CORE-1");
  try {
    const card = await within(view.container).findByRole("link");
    expectWords(card, "dispatch://CORE-1");
    await act(async () => {
      read.resolve(summary);
      await read.promise;
    });
    await waitFor(() => expectWords(card, `Issue ${READING_MATH_LINE}`));
  } finally {
    view.unmount();
    queryClient.clear();
    getIssueSummary.mockRestore();
  }
});
