import { expect, spyOn, test } from "bun:test";
import type { Comment } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import { comment, issue } from "../margin/margin-fixture";
import { commentQuery } from "../refs/reference-target";
import type { TreeNode } from "./issue-tree";
import type { NodeType } from "./page-words";
import { useAddressedTextThread } from "./text-comment-landing";

function node(id: string, type: NodeType, children: readonly TreeNode[] = []): TreeNode {
  return {
    alsoUnder: [],
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    question: false,
    replaced: false,
    text: id,
    transcluded: false,
    type,
    waiting: false,
  };
}

const tree = node(issue.key, "issue", [
  node("spec#b-r1", "requirement"),
  node("spec#b-r2", "requirement"),
]);

const root: Comment = {
  ...comment,
  id: "0b8f6a52-6c0e-4a3e-9d43-3d6f3a1f5c01",
  anchor: comment.anchor === null ? null : { ...comment.anchor, block_id: "p1" },
};
const reply: Comment = {
  ...comment,
  anchor: null,
  id: "0b8f6a52-6c0e-4a3e-9d43-3d6f3a1f5c02",
  reply_to: root.id,
};

function readUnder(requirement: string): Awaited<ReturnType<typeof api.getComment>> {
  return {
    comment: {
      ...root,
      anchor_block: {
        id: "p1",
        path: [{ id: requirement, index: 0, type: "requirement" }],
        type: "paragraph",
      },
    },
    replies: [],
  };
}

test("a text comment lands beside its paragraph's requirement as it stands, not as an earlier page read it", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(commentQuery(root.id).queryKey, readUnder("r1"));
  const getComment = spyOn(api, "getComment").mockResolvedValue(readUnder("r2"));
  const view = renderHook(
    () =>
      useAddressedTextThread(
        { id: reply.id, key: issue.key, kind: "comment" },
        issue,
        [root, reply],
        true,
        tree,
        undefined
      ),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
  const beside = () => view.result.current.landing?.reveal.at(-1)?.id;
  try {
    await waitFor(() => expect(view.result.current.pending).toBe(false));
    expect(beside()).toBe("spec#b-r2");

    getComment.mockResolvedValue(readUnder("r1"));
    void queryClient.invalidateQueries({ queryKey: commentQuery(root.id).queryKey });
    await waitFor(() => expect(beside()).toBe("spec#b-r1"));
  } finally {
    view.unmount();
    getComment.mockRestore();
  }
});
