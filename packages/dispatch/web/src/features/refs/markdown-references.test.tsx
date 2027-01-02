import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { GraphReferences, IssueReferenceSummary, ReferenceQuestions } from "@legion/contracts";
import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts/dispatch-text-references";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode } from "../../__tests__/graph-fixture";
import { stubKnownSessions } from "../../__tests__/known-sessions-stub";
import { api } from "../../api/client";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import { readTextReferences, type TextSource } from "./text-references";

const origin = "https://dispatch.test";

const source = {
  authorKind: undefined,
  document: undefined,
  id: "message-1",
  issue: "CORE-1",
  kind: "message",
} as const satisfies TextSource;

const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  pageBefore = window.location.href;
});

afterEach(() => {
  testWindow.happyDOM.setURL(pageBefore);
});

function summaryOf(key: string): IssueReferenceSummary {
  return {
    documents: [],
    key,
    project: key.slice(0, key.lastIndexOf("-")),
    status: "in_progress",
    title: `Title of ${key}`,
  };
}

const stillOut = () => new Promise<never>(() => {});

function spyTitleReads(): () => void {
  const spies: { mockRestore: () => void }[] = [
    spyOn(api, "getAgentArtifact").mockImplementation(stillOut),
    spyOn(api, "listAgentStates").mockImplementation(stillOut),
    stubKnownSessions(stillOut),
    spyOn(api, "listUsers").mockImplementation(stillOut),
    spyOn(api, "getAsk").mockImplementation(stillOut),
    spyOn(api, "getComment").mockImplementation(stillOut),
    spyOn(api, "getMessage").mockImplementation(stillOut),
    spyOn(api, "getProjectArtifact").mockImplementation(stillOut),
    spyOn(api, "getProjectDocumentSummary").mockImplementation(stillOut),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

function questionsOf(questions: Readonly<Record<string, string>>): ReferenceQuestions {
  return {
    document: "spec-1",
    questions: Object.entries(questions).map(([block, reference]) => ({
      ask: reference.slice(reference.lastIndexOf("/") + 1),
      block_id: block,
      reference,
    })),
  };
}

function prefixAnswer(
  reference: string,
  items: Readonly<Record<string, string>>
): GraphReferences | undefined {
  const matches = Object.entries(items).filter(([, whole]) =>
    whole.toLowerCase().startsWith(reference.toLowerCase())
  );
  const found = matches.length === 1 ? matches[0] : undefined;
  if (found === undefined) {
    return undefined;
  }
  const [id, whole] = found;
  const block = whole.includes("#b-");
  return {
    edges: [],
    node: block
      ? graphNode({ block_id: id, id: "spec-1", kind: "block", ref: whole })
      : graphNode({ id, kind: "ask", ref: whole }),
  };
}

function cacheOf(row: (typeof DISPATCH_TEXT_REFERENCES)[number], server: string): QueryClient {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const key of row.issues ?? []) {
    queryClient.setQueryData(["issue-summary", key], summaryOf(key));
  }
  const components = new Map<string, Set<string>>();
  for (const match of row.body.matchAll(
    /dispatch:\/\/([A-Z][A-Z0-9]*)\/component\/([a-z0-9-]+)/gu
  )) {
    const [, project = "", id = ""] = match;
    components.set(project, (components.get(project) ?? new Set()).add(id));
  }
  for (const [project, ids] of components) {
    queryClient.setQueryData(["architecture", project], {
      components: [...ids].map((id) => ({ id, prose: "", title: `Component ${id}` })),
    });
  }
  if (row.questions !== undefined) {
    queryClient.setQueryData(
      ["references", "questions", source.kind, source.id],
      questionsOf(row.questions)
    );
  }
  const reading = readTextReferences(row.body, { origins: [server] }, { wholeText: true });
  for (const reference of reading.needs.prefixes) {
    const answer = prefixAnswer(reference, row.items ?? {});
    if (answer !== undefined) {
      queryClient.setQueryData(["references", "to", reference, "node"], answer);
    }
  }
  return queryClient;
}

function withQueries(queryClient: QueryClient, children: ReactNode): ReactNode {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

function linked(element: HTMLElement): string[] {
  return [...element.querySelectorAll("[data-dispatch-ref],[data-dispatch-picture]")].map(
    (anchor) =>
      anchor.getAttribute("data-dispatch-ref") ?? anchor.getAttribute("data-dispatch-picture") ?? ""
  );
}

test.each(
  DISPATCH_TEXT_REFERENCES.map(
    (row) => [row.body, row.origin ?? origin, row, [...(row.links ?? row.refs)]] as const
  )
)("%s links, rendered against %s, its row's links", async (body, server, row, links) => {
  testWindow.happyDOM.setURL(`${server}/issues/CORE-1`);
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(stillOut);
  const getReferences = spyOn(api, "getReferences").mockImplementation(stillOut);
  const restoreTitleReads = spyTitleReads();
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(stillOut);
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(
    questionsOf(row.questions ?? {})
  );
  const bodyView = render(
    withQueries(
      cacheOf(row, server),
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={body} source={source} wholeText />
    )
  );
  const previewView = render(
    withQueries(
      cacheOf(row, server),
      <MarkdownPreview
        taskComments={WHOLE_TEXT}
        lines={3}
        markdown={body}
        source={source}
        wholeText
      />
    )
  );

  try {
    await waitFor(() => expect(linked(bodyView.container)).toEqual([...links]));
    await waitFor(() => expect(linked(previewView.container)).toEqual([...links]));
  } finally {
    bodyView.unmount();
    previewView.unmount();
    getIssueSummary.mockRestore();
    getReferences.mockRestore();
    getReferenceQuestions.mockRestore();
    getArchitecture.mockRestore();
    restoreTitleReads();
  }
});
