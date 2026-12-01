import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Agent, CommentRead } from "../../api/types";
import { useReferenceNames } from "./plain-text";
import { POST_MARK_WORDS } from "./post-marks";
import { ReferenceNamesProvider } from "./reference-names";
import { useReferenceLabel } from "./reference-target";
import { parseNodeReference } from "./routes";

/**
 * Today's page reads a reference's own name as it did before the new issue page's owner of a
 * view existed (R6): with no owner above it, an own name read (`plain-text.tsx`'s `OwnNameRead`,
 * mounted by `useReferenceNames`) and the label rule it reads through (`reference-target.ts`'s
 * `useReferenceLabel`) name the agent who deleted a comment by the registry's title for its
 * session, and read the registry once for it - the one read of `useAgentText` - as at the base.
 * Both are read through today's public hooks alone, so the same case runs where the label reads
 * through the owner's agent text (`owner-agent-text.ts`) and where it reads `useAgentText` itself.
 */

/** The session that deleted the comment, as the registry lists it. */
const SESSION = "7c0f3a52-5d0e-4b8e-9a51-2f4d6c8e1b90";
const AGENTS = [{ roles: [], session_id: SESSION, title: "Planner" }] as unknown as Agent[];

/** The deleted comment the reference names. */
const COMMENT = "5f0c2a9e-7d41-4b8a-9c3e-2e6d1b7a4c90";
const ADDRESS = `dispatch://CORE-1/comment/${COMMENT}`;
const DELETED_AT = "2026-11-13T12:00:00Z";

/** What the comment's own read answers: the comment, deleted by the session. */
const DELETED_COMMENT = {
  comment: {
    author: { id: SESSION, kind: "session" },
    body: "",
    deleted_at: DELETED_AT,
    deleted_by: { id: SESSION, kind: "session" },
    edited_at: null,
    id: COMMENT,
    issue_key: "CORE-1",
  },
  replies: [],
} as unknown as CommentRead;

/** The words a deleted comment's link and line read as, the registry naming its deleter. */
const DELETED_LINE = `${POST_MARK_WORDS.deleted_by} Planner`;

/** One of TanStack Query's stores, as `Subscribable` makes it. */
interface Store {
  readonly listeners: ReadonlySet<() => void>;
  subscribe(listener: () => void): () => void;
}

/** The base class of TanStack Query's stores, whose `subscribe` every store binds to itself as
 *  it is made: wrapped before a case makes its client, every store the case makes is counted. */
const SUBSCRIBABLE = Object.getPrototypeOf(QueryObserver.prototype) as Store;

/** Counts, from now until `restore`, the live subscriptions of a query observer of the agent
 *  registry (`["agents"]`). */
function watchRegistry(): { readonly now: () => number; readonly restore: () => void } {
  const subscribe = SUBSCRIBABLE.subscribe;
  const subscribed: { readonly listener: () => void; readonly store: Store }[] = [];
  const spy = spyOn(SUBSCRIBABLE, "subscribe").mockImplementation(function (
    this: Store,
    listener: () => void
  ) {
    subscribed.push({ listener, store: this });
    return subscribe.call(this, listener);
  });
  return {
    now: () =>
      subscribed.filter(
        ({ listener, store }) =>
          store.listeners.has(listener) &&
          store instanceof QueryObserver &&
          store.getCurrentQuery().queryKey[0] === "agents"
      ).length,
    restore: () => spy.mockRestore(),
  };
}

let restores: (() => void)[] = [];
afterEach(() => {
  cleanup();
  for (const restore of restores) restore();
  restores = [];
});

/** Draws `children` as today's pages draw them: a query client holding the registry, the names
 *  store with nothing published, and no owner of a view above. */
function drawn(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["agents"], AGENTS);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

/** A line naming `ADDRESS` by its own read (`useReferenceNames`), as today's plain-text
 *  projection mounts it: the name its read answers, and the read itself, which draws nothing. */
function OwnName(): ReactNode {
  const { names, reads } = useReferenceNames([ADDRESS], undefined);
  return (
    <>
      {reads}
      <output data-name="">{names.get(ADDRESS)?.name ?? ""}</output>
    </>
  );
}

// R6: an own name read with no owner above names a deleted comment's deleter by the registry's
// title, as the base does, and holds the one read of the registry the label makes.
test("an own name read with no owner above names the deleter as at the base, by one registry read", async () => {
  const registry = watchRegistry();
  restores.push(registry.restore);
  const read = spyOn(api, "getComment").mockResolvedValue(DELETED_COMMENT);
  restores.push(() => read.mockRestore());
  const summary = spyOn(api, "getIssueSummary").mockReturnValue(new Promise(() => {}));
  restores.push(() => summary.mockRestore());
  const view = drawn(<OwnName />);
  await waitFor(() =>
    expect(view.container.querySelector("[data-name]")?.textContent).toBe(DELETED_LINE)
  );
  expect(read).toHaveBeenCalledWith(COMMENT);
  expect(registry.now(), "the registry reads the own name read holds").toBe(1);
});

/** The label of `ADDRESS` for a target its deleter deleted, read by the one label rule. */
function Label(): ReactNode {
  const route = parseNodeReference(ADDRESS);
  const { deleted, text } = useReferenceLabel(route, {
    deleted: { at: DELETED_AT, by: { id: SESSION, kind: "session" } },
    edited: null,
    title: "",
  });
  return (
    <output data-deleted={deleted ? "" : undefined} data-label="">
      {text ?? ""}
    </output>
  );
}

// R6: the label rule itself, with no owner above, writes the deleted line naming the deleter by
// the registry's title, and reads the registry once (`useAgentText`), as at the base.
test("a reference's label with no owner above names the deleter as at the base, by one registry read", () => {
  const registry = watchRegistry();
  restores.push(registry.restore);
  const view = drawn(<Label />);
  const label = view.container.querySelector("[data-label]");
  expect(label?.textContent).toBe(DELETED_LINE);
  expect(label?.hasAttribute("data-deleted")).toBe(true);
  expect(registry.now(), "the registry reads the label holds").toBe(1);
});
