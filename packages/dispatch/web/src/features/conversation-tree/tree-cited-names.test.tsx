import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import { type NearCards, NO_NEAR_CARDS } from "../../lib/near-cards";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { rowIdOf } from "./row-id";
import { type RowHands, TreeRowItem } from "./TreeRow";
import { KEY, nodeId, READER, treeNode } from "./tree-fixtures";
import { useTreeNames } from "./tree-names";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HANDS: RowHands = {
  act: () => undefined,
  closeMenu: () => undefined,
  draft: () => undefined,
  holdDatePicker: () => undefined,
  leave: () => undefined,
  menuAct: () => undefined,
  quote: () => undefined,
  stopAnswer: () => undefined,
};

const FAR: NearCards = {
  keep: () => {},
  near: () => false,
  released: () => false,
  show: () => {},
  subscribe: () => () => {},
  watches: true,
};

const ASK = nodeId(7);

const NODES: readonly ConversationNode[] = [
  treeNode({ author: [READER], id: ASK, kind: "ask", text: "Where does a write go first?" }),
  treeNode({
    id: nodeId(8),
    kind: "requirement",
    state: "proposed",
    text: `The log is read before the store, as dispatch://${KEY}/ask/${ASK} says.`,
  }),
];

function Names({ children }: { readonly children: ReactNode }): ReactNode {
  useTreeNames(KEY, NODES);
  return children;
}

function drawnStatement(near: NearCards) {
  const row = assembleTree(NODES).rows.get(rowIdOf("requirement", nodeId(8)));
  if (row === undefined) throw new Error("the tree holds no statement row");
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ReferenceNamesProvider>
        <Names>
          <NoTooltips>
            <TreeRowItem
              answering={false}
              asked={false}
              depth={0}
              draft=""
              editing={false}
              folded={false}
              hands={HANDS}
              here={undefined}
              issueKey={KEY}
              maySettle={false}
              mayWrite={false}
              menuItems={[]}
              menuOpen={false}
              near={near}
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
          </NoTooltips>
        </Names>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
}

const NAMED = `as ${KEY} · question by alice says.`;

test("a statement that cites a question of its tree names it at the first draw, far from the screen and near it, with the question's read held back", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const held = spyOn(api, "getAsk").mockReturnValue(new Promise(() => {}));
  try {
    const far = drawnStatement(FAR);
    try {
      expect(far.container.textContent).toContain(NAMED);
    } finally {
      far.unmount();
    }
    const near = drawnStatement(NO_NEAR_CARDS);
    try {
      await waitFor(() =>
        expect(near.container.querySelector("a")?.textContent).toBe(`${KEY} · question by alice`)
      );
      expect(near.container.textContent).toContain(NAMED);
    } finally {
      near.unmount();
    }
  } finally {
    asks.mockRestore();
    held.mockRestore();
  }
});
