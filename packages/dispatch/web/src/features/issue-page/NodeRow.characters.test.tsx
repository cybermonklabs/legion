import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { READING_MATH_LINE } from "../../__tests__/reading-math";
import type { IssueChild } from "../../api/types";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { node } from "./decisions-filter/decisions-fixtures";
import { NodeRow } from "./NodeRow";

test("node-row-child-title: a child title keeps its math as written characters", () => {
  const child: IssueChild = {
    active_at: "2026-11-05T12:00:00Z",
    external_links: [],
    key: "CORE-2",
    needs: [],
    status: "backlog",
    subtree_done: 0,
    subtree_total: 0,
    title: READING_MATH_LINE,
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <NodeRow
            author={{ kind: "unknown", name: "Author unknown", reader: false }}
            body={false}
            context={false}
            focused={false}
            isClosed={false}
            level={1}
            node={node({ child, id: child.key, text: child.title, type: "child_issue" })}
            onFocus={() => {}}
            onPin={() => {}}
            onToggle={() => {}}
            ownAnswer={false}
            pinned={false}
            rowKey={child.key}
            tabStop={false}
          />
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const title = view.container.querySelector("[data-node-words] [data-author-text]");
    expect(title?.textContent).toBe(READING_MATH_LINE);
    expect(view.container.querySelector("[data-math]")).toBeNull();
  } finally {
    view.unmount();
  }
});
