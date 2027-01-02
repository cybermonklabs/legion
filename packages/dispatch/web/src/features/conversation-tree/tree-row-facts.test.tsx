import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { DETAILS_ATTRIBUTE } from "../issue-page/details-attribute";
import { FocusedNodeProvider, useFocusedNode } from "../issue-page/focused-node";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PAGE_FOOT_ATTRIBUTE } from "../refs/page-foot";
import ConversationTreeTab from "./ConversationTreeTab";
import { conversationPage, KEY, READ_MARK_ANSWERS, treeNode } from "./tree-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PERSON = { id: "alice@example.com", kind: "user" } as const;

const FIRST = "c-first";

const SECOND = "c-second";

function Facts() {
  const node = useFocusedNode();
  return (
    <output data-reference={node?.reference ?? ""} data-testid="facts" data-type={node?.type ?? ""}>
      {node?.id ?? ""}
    </output>
  );
}

async function withTree(body: (row: (id: string) => HTMLElement) => Promise<void>): Promise<void> {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([]))
  );
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: PERSON.id });
  const page = conversationPage([
    treeNode({ author: [PERSON], id: FIRST, kind: "comment", rank: "a0", text: "The first post." }),
    treeNode({
      author: [PERSON],
      id: SECOND,
      kind: "comment",
      rank: "a1",
      text: "The second post.",
    }),
  ]);
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return page;
  }) as never);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <FocusedNodeProvider>
            <ConversationTreeTab isClosed={false} issueKey={KEY} target={null} />
            <div {...{ [DETAILS_ATTRIBUTE]: "" }}>
              <Facts />
              <button type="button">In Details</button>
            </div>
            <div {...{ [PAGE_FOOT_ATTRIBUTE]: "" }}>
              <button type="button">At the foot</button>
            </div>
            <button type="button">Elsewhere</button>
          </FocusedNodeProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="comment/${id}"]`);
    if (found === null) throw new Error(`the tree draws no row of ${id}`);
    return found;
  };
  try {
    await waitFor(() => row(SECOND));
    await body(row);
  } finally {
    view.unmount();
    get.mockRestore();
  }
}

const facts = () => screen.getByTestId("facts");

const moveTo = (element: HTMLElement) => act(() => element.focus());

const button = (name: string) => screen.getByRole("button", { name });

test("a focused row's facts reach Details, follow the focus, stay while it is in Details, and go when it leaves for the page", async () => {
  await withTree(async (row) => {
    await moveTo(row(FIRST));
    await waitFor(() => expect(facts().textContent).toBe(FIRST));
    expect(facts().dataset.type).toBe("comment");
    expect(facts().dataset.reference).toBe(`dispatch://${KEY}/comment/${FIRST}`);
    await moveTo(row(SECOND));
    await waitFor(() => expect(facts().textContent).toBe(SECOND));
    await moveTo(button("In Details"));
    expect(facts().textContent).toBe(SECOND);
    await moveTo(row(FIRST));
    await waitFor(() => expect(facts().textContent).toBe(FIRST));
    await moveTo(button("Elsewhere"));
    await waitFor(() => expect(facts().textContent).toBe(""));
  });
});

test("the facts stay while the focus is at the page's foot and go when it leaves the foot", async () => {
  await withTree(async (row) => {
    await moveTo(row(FIRST));
    await waitFor(() => expect(facts().textContent).toBe(FIRST));
    await moveTo(button("At the foot"));
    expect(facts().textContent).toBe(FIRST);
    await moveTo(button("Elsewhere"));
    await waitFor(() => expect(facts().textContent).toBe(""));
  });
});
