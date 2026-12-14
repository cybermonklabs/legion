import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { CommentRead } from "../../api/types";
import { comment as commentFixture } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { commentQuery, useReferenceLabel, useReferenceTarget } from "./reference-target";
import type { DispatchReferenceRoute } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};

afterEach(() => restore());

/** A comment of CORE-1 that the rows of a hold name by its address. */
const HELD_COMMENT = "2c3d4e5f-6a7b-4c8d-9e0f-a1b2c3d4e5f6";
const HELD_ROUTE = {
  id: HELD_COMMENT,
  key: "CORE-1",
  kind: "comment",
} as const satisfies DispatchReferenceRoute;

/** The read of `HELD_COMMENT` once it answers. */
function heldCommentRead(): CommentRead {
  return {
    comment: { ...commentFixture, body: "Hold the deploy.", id: HELD_COMMENT },
    replies: [],
  };
}

/** Renders what a link that writes `HELD_ROUTE` as its address draws from - its target and its
 *  words - over `queryClient`, holding its reads while `held` (`ReferenceReadsHeld`) until
 *  `release` ends the hold. */
function renderUnderHold(queryClient: QueryClient, held: boolean) {
  const hold = { held };
  const hook = renderHook(
    () => {
      const target = useReferenceTarget(HELD_ROUTE, { text: false });
      return { label: useReferenceLabel(HELD_ROUTE, target, true), target };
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

// A card far from the screen holds the reads of its references (`ReferenceReadsHeld`): such a
// reference asks nothing and is drawn from exactly what a reference whose read is out is drawn
// from - the key and the kind, never a missing target or a refused one - and asks its target as
// the hold ends.
test("a reference that holds its reads asks nothing and reads as one whose read is out, then reads its target once the hold ends", async () => {
  const answer = Promise.withResolvers<CommentRead>();
  const getComment = spyOn(api, "getComment").mockReturnValue(answer.promise);
  restore = () => getComment.mockRestore();
  const client = () => new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const out = renderUnderHold(client(), false);
  const held = renderUnderHold(client(), true);
  try {
    // The reference that holds nothing has asked; the one that holds has not.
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

// A reference that holds its reads still reads the cache: a target another reference has read is
// named at once, with no read of its own.
test("a reference that holds its reads names a target another reference has read", async () => {
  const getComment = spyOn(api, "getComment").mockResolvedValue(heldCommentRead());
  restore = () => getComment.mockRestore();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(commentQuery(HELD_COMMENT).queryKey, heldCommentRead());
  const held = renderUnderHold(queryClient, true);
  try {
    await waitFor(() => expect(held.hook.result.current.target.title).toBe("Hold the deploy."));
    expect(getComment).not.toHaveBeenCalled();
  } finally {
    held.hook.unmount();
  }
});

// The hold ends as a read made after mount starts (`useReferenceQuery`): its observer subscribes,
// held to `REFERENCE_READ`, so a target Dispatch has answered does not exist is not asked again.
// An observer held by `enabled: false` and enabled at the hold's end would ask it again.
test("a reference that held its reads over a target Dispatch answered does not exist asks nothing when the hold ends", async () => {
  const getComment = spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no comment" })
  );
  restore = () => getComment.mockRestore();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const first = renderUnderHold(queryClient, false);
  const mounted = [first.hook];
  try {
    await waitFor(() => expect(first.hook.result.current.target.missing).toBe(true));
    expect(getComment).toHaveBeenCalledTimes(1);

    const held = renderUnderHold(queryClient, true);
    mounted.push(held.hook);
    expect(held.hook.result.current.target.missing).toBe(true);
    // A read that asks starts as its observer subscribes, inside the render's own `act`, so the
    // read stands idle after one that asks nothing.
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
