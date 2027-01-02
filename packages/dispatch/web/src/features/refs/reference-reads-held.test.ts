import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { CommentRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import {
  type IssueWithDocuments,
  linkedIssues,
  seedLinkedIssue,
} from "../../__tests__/linked-issues";
import { ApiError, api } from "../../api/client";
import { comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { issueSummaryQuery } from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { commentQuery, useReferenceLabel, useReferenceTarget } from "./reference-target";
import type { DispatchReferenceRoute } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => restore());

const HELD_COMMENT = "2c3d4e5f-6a7b-4c8d-9e0f-a1b2c3d4e5f6";
const HELD_ROUTE = {
  id: HELD_COMMENT,
  key: "CORE-1",
  kind: "comment",
} as const satisfies DispatchReferenceRoute;

function heldCommentRead(): CommentRead {
  return {
    comment: { ...commentFixture, body: "Hold the deploy.", id: HELD_COMMENT },
    replies: [],
  };
}

function renderUnderHold(
  queryClient: QueryClient,
  held: boolean,
  route: DispatchReferenceRoute = HELD_ROUTE
) {
  const hold = { held };
  const hook = renderHook(
    () => {
      const target = useReferenceTarget(route, { text: false });
      return { label: useReferenceLabel(route, target, true), target };
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(
          QueryClientProvider,
          { client: queryClient },
          createElement(ReferenceReadsHeld.Provider, { value: hold.held }, children)
        ),
    }
  );
  return {
    hook,
    release: () => {
      hold.held = false;
      hook.rerender();
    },
  };
}

test("a reference that holds its reads asks nothing and reads as one whose read is out, then reads its target once the hold ends", async () => {
  const answer = Promise.withResolvers<CommentRead>();
  const getComment = spyOn(api, "getComment").mockReturnValue(answer.promise);
  restore = () => getComment.mockRestore();
  const client = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const out = renderUnderHold(client(), false);
  const held = renderUnderHold(client(), true);
  try {
    expect(getComment).toHaveBeenCalledTimes(1);
    expect(held.hook.result.current).toEqual(out.hook.result.current);
    expect(held.hook.result.current.label.text).toBe("CORE-1 · comment");
    expect(held.hook.result.current.target.missing).toBe(false);
    expect(held.hook.result.current.target.refused).toBe(false);

    act(() => held.release());
    expect(getComment).toHaveBeenCalledTimes(2);
    await act(async () => answer.resolve(heldCommentRead()));
    await waitFor(() => expect(held.hook.result.current.target.title).toBe("Hold the deploy."));
  } finally {
    out.hook.unmount();
    held.hook.unmount();
  }
});

test("a reference that holds its reads names a target another reference has read", async () => {
  const getComment = spyOn(api, "getComment").mockResolvedValue(heldCommentRead());
  restore = () => getComment.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(commentQuery(HELD_COMMENT).queryKey, heldCommentRead());
  const held = renderUnderHold(queryClient, true);
  try {
    await waitFor(() => expect(held.hook.result.current.target.title).toBe("Hold the deploy."));
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    held.hook.unmount();
  }
});

test("a reference that held its reads over a target Dispatch answered does not exist asks nothing when the hold ends", async () => {
  const getComment = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no comment" })
  );
  restore = () => getComment.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const first = renderUnderHold(queryClient, false);
  const mounted = [first.hook];
  try {
    await waitFor(() => expect(first.hook.result.current.target.missing).toBe(true));
    expect(getComment).toHaveBeenCalledTimes(1);

    const held = renderUnderHold(queryClient, true);
    mounted.push(held.hook);
    expect(held.hook.result.current.target.missing).toBe(true);
    act(() => held.release());
    expect(queryClient.getQueryState(commentQuery(HELD_COMMENT).queryKey)?.fetchStatus).toBe(
      "idle"
    );
    expect(getComment).toHaveBeenCalledTimes(1);
    expect(held.hook.result.current.target.missing).toBe(true);
  } finally {
    for (const hook of mounted) hook.unmount();
  }
});

const HELD_ISSUE_ROUTE = { key: "CORE-7", kind: "issue" } as const;
const HELD_ISSUE: IssueWithDocuments = {
  documents: [],
  key: "CORE-7",
  status: "in_progress",
  title: "Keep the deploy held",
};

test("an issue reference under hold asks nothing until release and then names its issue", async () => {
  const answer = Promise.withResolvers<IssueWithDocuments>();
  const getIssueSummary = spyOn(linkedIssues, "read").mockReturnValue(answer.promise);
  restore = () => getIssueSummary.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const held = renderUnderHold(queryClient, true, HELD_ISSUE_ROUTE);
  try {
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(held.hook.result.current.target.title).toBeUndefined();
    expect(held.hook.result.current.target.missing).toBe(false);
    expect(held.hook.result.current.target.refused).toBe(false);
    await act(async () => held.release());
    expect(getIssueSummary).toHaveBeenCalledTimes(1);
    expect(getIssueSummary).toHaveBeenCalledWith("CORE-7");
    await act(async () => answer.resolve(HELD_ISSUE));
    await waitFor(() => expect(held.hook.result.current.label.text).toBe("Keep the deploy held"));
    expect(held.hook.result.current.target.status).toBe("in_progress");
  } finally {
    held.hook.unmount();
    queryClient.clear();
  }
});

test("an issue reference under hold names a cached issue without asking again", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue(HELD_ISSUE);
  restore = () => getIssueSummary.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  seedLinkedIssue(queryClient, HELD_ISSUE);
  const held = renderUnderHold(queryClient, true, HELD_ISSUE_ROUTE);
  try {
    await waitFor(() => expect(held.hook.result.current.label.text).toBe("Keep the deploy held"));
    expect(held.hook.result.current.target.status).toBe("in_progress");
    expect(held.hook.result.current.target.missing).toBe(false);
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    held.hook.unmount();
    queryClient.clear();
  }
});

test("an issue reference held over a terminal missing answer stays missing without a release refetch", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-7" })
  );
  restore = () => getIssueSummary.mockRestore();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const first = renderUnderHold(queryClient, false, HELD_ISSUE_ROUTE);
  const mounted = [first.hook];
  try {
    await waitFor(() => expect(first.hook.result.current.target.missing).toBe(true));
    expect(getIssueSummary).toHaveBeenCalledTimes(1);
    const held = renderUnderHold(queryClient, true, HELD_ISSUE_ROUTE);
    mounted.push(held.hook);
    expect(held.hook.result.current.target.missing).toBe(true);
    act(() => held.release());
    expect(queryClient.getQueryState(issueSummaryQuery("CORE-7").queryKey)?.fetchStatus).toBe(
      "idle"
    );
    expect(held.hook.result.current.target.missing).toBe(true);
    expect(held.hook.result.current.target.title).toBeUndefined();
    expect(getIssueSummary).toHaveBeenCalledTimes(1);
  } finally {
    for (const hook of mounted) hook.unmount();
    queryClient.clear();
  }
});
