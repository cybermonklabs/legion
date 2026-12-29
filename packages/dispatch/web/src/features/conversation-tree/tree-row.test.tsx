import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { NoTooltips } from "../issue-page/NoTooltips";
import { assembleTree, rowIdOf } from "./assemble";
import { type RowHands, TreeRowItem } from "./TreeRow";
import { AGENT, IDS, treeNode } from "./tree-fixtures";

const HANDS: RowHands = {
  act: () => undefined,
  answer: () => undefined,
  draft: () => undefined,
  leave: () => undefined,
  stopAnswer: () => undefined,
};

function byLine(author: typeof AGENT, wrap: (node: ReactNode) => ReactNode): Promise<string> {
  const tree = assembleTree([
    treeNode({ author: [author], id: IDS.q1, kind: "ask", text: "Which order?" }),
  ]);
  const row = tree.rows.get(rowIdOf("ask", IDS.q1));
  if (row === undefined) throw new Error("the tree holds no question row");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      {wrap(
        <TreeRowItem
          answering={false}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          here={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={false}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={false}
          serves={[]}
          siblings={1}
          tabStop
        />
      )}
    </QueryClientProvider>
  );
  return waitFor(() => {
    const text = view.container.querySelector('[data-tree-field="by"]')?.textContent ?? "";
    expect(text).not.toBe("");
    return text;
  }).finally(() => view.unmount());
}

test("an agent is named by its session's title, and an agent with no title is called an agent, never by its id", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const page = (node: ReactNode) => <NoTooltips>{node}</NoTooltips>;
    const untitled = await byLine(AGENT, page);
    expect(untitled).toContain("An agent");
    expect(untitled).not.toContain("session:");
    const titled = await byLine({ ...AGENT, origin: { session_title: "Architect" } }, page);
    expect(titled).toContain("Architect");
    const bare = await byLine(AGENT, (node) => node);
    expect(bare).toContain("session:");
  } finally {
    agents.mockRestore();
    states.mockRestore();
    asks.mockRestore();
  }
});
