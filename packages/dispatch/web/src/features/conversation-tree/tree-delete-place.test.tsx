import { expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
import { conversationTreeKey } from "./conversation-tree-key";
import { askReadOf, KEY, sampleAsks, treeNode } from "./tree-fixtures";
import { openTree, withServer } from "./tree-row-edit-fixtures";

const MINE = "a-ask-mine";
const NEWER = "c-post-newer";

test("Ctrl+Z puts a deleted question back after the row that stands before it once its read comes back, not after the one that stood there when Delete was pressed", async () => {
  await withServer(async (server) => {
    let answerRead = () => {};
    const readOut = new Promise<void>((resolve) => {
      answerRead = resolve;
    });
    answerRequests(
      http.get("/api/v1/asks/:id", async ({ params }) => {
        await readOut;
        return Response.json(askReadOf(sampleAsks(server.nodes), String(params.id)));
      })
    );
    const tree = await openTree();
    const mine = tree.row(`ask/${MINE}`);
    act(() => mine.focus());
    await waitFor(() => expect(mine.getAttribute("aria-selected")).toBe("true"));
    await tree.user.keyboard("{Delete}");

    const at = server.nodes.findIndex((node) => node.id === MINE);
    const newer = treeNode({ id: NEWER, kind: "comment", text: "A post written meanwhile." });
    server.nodes = [...server.nodes.slice(0, at), newer, ...server.nodes.slice(at)];
    await act(() => tree.client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(tree.row(`comment/${NEWER}`)).toBeTruthy());
    act(() => answerRead());

    await waitFor(() =>
      expect(server.sent.map(({ request }) => request.path)).toContain(
        `/api/v1/asks/${MINE}/resolve`
      )
    );
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => {
      const again = server.sent.find(
        ({ request }) => request.method === "POST" && request.path === `/api/v2/issues/${KEY}/asks`
      );
      expect((again?.request.body as { readonly after?: string } | undefined)?.after).toBe(
        `dispatch://${KEY}/comment/${NEWER}`
      );
    });
  });
});
