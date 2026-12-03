import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import { issueResultsQuery, referenceTargetsQuery } from "../../../api/queries";
import type {
  ArtifactBlock,
  MyRepliesResponse,
  MyReplyRow,
  ReferenceTarget,
} from "../../../api/types";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import { decision, KEY } from "../../decision-card/decision-fixture";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { parseIssuePath } from "../../refs/page-routes";
import { buildDispatchReference } from "../../refs/routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { replyRow } from "../../threads/replies-fixture";
import { decisionsRead, issueDetails, SPEC_SLUG } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { TWO_THREADS } from "../outline-fixtures";
import { FILTER_SIGNAL_WORDS, PRESET_NAMES, PRESET_ORDER, type Preset } from "../page-words";
import type { Filter } from "../presets";
import { ProvidersSlot } from "./providers";
import { ViewRowSlot } from "./view-row";

/**
 * The view row's counts. Each is read off the issue's tree, which lacks the nodes of a read
 * still out or failed, so a count read before every read holds its answer is short - often a
 * `0` - and reads as the real one. Each control draws its name and its count and nothing more
 * (root R2, version 194). Under Conversation and the filters the row draws its line and no
 * control until every read has answered or failed, then every control in one frame; under
 * Dashboard and Threads it draws its controls with their names alone at once, and every count
 * in one frame once the reads have answered or failed (design part 5).
 */

/** A `requirement` block of the spec, as the blocks read answers it: a statement, which the Spec
 *  view counts. */
function requirementBlock(id: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "requirement",
  };
}

/** The address of the step `blocksWithStep` gives the spec, which the names read names it by. */
const STEP = buildDispatchReference({
  block: { id: "t1" },
  key: KEY,
  kind: "artifact",
  slug: SPEC_SLUG,
});

/** The blocks read's answer for the document `id`: the spec's two statements and a step (`STEP`),
 *  which the Plan view counts and whose words come from the names read alone; none for any other
 *  document. */
function blocksWithStep(id: string): never {
  return Promise.resolve(
    id === "artifact-spec"
      ? [
          requirementBlock("r1"),
          requirementBlock("r2"),
          { ...requirementBlock("t1"), type: "plan_task" },
        ]
      : []
  ) as never;
}

/** The counts once every read has answered: two statements and no decisions, steps or checks.
 *  Conversation draws no count, and nor does Dashboard: what waits on the reader is counted in
 *  the header. Threads draws none: no unread thread of the reader's waits on them
 *  (`answerReads`). */
const ANSWERED_COUNTS: Readonly<Record<Filter, string>> = {
  decisions: "0",
  plan: "0",
  spec: "2",
  verification: "0",
};

/** The row's text with each control's name alone, which is all it draws where a count is not
 *  read: under Dashboard or Threads before the reads answer, and beside a read that failed. */
const NAMES_ALONE = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]).join("");

/** The row's text with `counts` beside the names of the controls they are for, and nothing more:
 *  a control draws its name and its count, whatever words its view adds to the count. */
function withCounts(counts: Partial<Record<Preset, string>>): string {
  return PRESET_ORDER.map((preset) => `${PRESET_NAMES[preset]}${counts[preset] ?? ""}`).join("");
}

/** That the row draws its line and no control at all, the Outline control, Filter and Keys
 *  included, and no words. */
function expectHeld(view: RenderResult, why: string): void {
  expect(
    view.container.querySelector("[data-filter-row]"),
    `${why}: no line stands`
  ).not.toBeNull();
  expect(view.queryAllByRole("button"), `${why}: the row draws a control`).toEqual([]);
  expect(view.container.textContent, `${why}: the row draws words`).toBe("");
}

/** The text of the row's controls each time it changes once it draws any, which says whether the
 *  controls came in one frame: a state with a control and not every count is a second frame. */
function watchControls(container: HTMLElement): { seen: string[]; stop: () => void } {
  const seen: string[] = [];
  const observer = new MutationObserver(() => {
    const text = container.querySelector('[role="toolbar"]')?.textContent;
    if (text !== undefined && text !== seen.at(-1)) seen.push(text);
  });
  observer.observe(container, { characterData: true, childList: true, subtree: true });
  return { seen, stop: () => observer.disconnect() };
}

/** The replies read's answer (`dashboardRepliesQuery`): the reader's unread threads of the issue,
 *  `rows`, which the Threads control counts by Waiting on me's rule. */
function unreadReplies(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T00:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

/** The reader's unread thread `id`, which a person began, so it waits on the reader (R6). */
function personThread(id: string): MyReplyRow {
  return replyRow(id, { root_author: { id: "bob", kind: "user" } });
}

/** The reader's unread thread that the Legion daemon of the issue's project began, which Waiting
 *  on me leaves out (`isDaemon`), so the Threads control does not count it. */
const DAEMON_THREAD = replyRow("daemon-thread", {
  root_author: { id: `legion-daemon:${issueDetails().project}`, kind: "session" },
});

/** Answers every read the row reaches: the tree's six reads, the documents' blocks, the reader,
 *  the names, and the reader's unread threads, with no thread. A case changes the answer of the
 *  read it holds out or fails. */
function answerReads() {
  return {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
    blocks: spyOn(api, "getArtifactBlocks").mockImplementation(
      (id: string) =>
        Promise.resolve(
          id === "artifact-spec" ? [requirementBlock("r1"), requirementBlock("r2")] : []
        ) as never
    ),
    comments: spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      open_questions: [],
    } as never),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    replies: spyOn(api, "listMyReplies").mockResolvedValue(unreadReplies([])),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

/** The view row of the fixtures' issue at `path`, its own address unless given, under the page's
 *  providers. Each case draws it at 1440 px (`DESKTOP_WIDTH`), from 1280 px up, where the row
 *  draws the controls as toggles. */
function renderViewRow(client: QueryClient, path = presetPath(KEY, "conversation")): RenderResult {
  const issue = issueDetails();
  const route = parseIssuePath(path.split("?")[0] ?? "");
  if (route === undefined) throw new Error(`${path} names no route`);
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProvidersSlot issue={issue} route={route}>
            <ViewRowSlot issue={issue} route={route} />
          </ProvidersSlot>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Each count the row draws, by the view it is drawn for (its `data-preset-count`). */
function drawnCounts(container: HTMLElement): Record<string, string> {
  return Object.fromEntries(
    [...container.querySelectorAll<HTMLElement>("[data-preset-count]")].map((count) => [
      count.dataset.presetCount ?? "",
      count.textContent ?? "",
    ])
  );
}

/** A client as the page's tests take one: no read tried again, and none read again by its age. */
function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

test("the view row draws its line and no control while a read of the tree is out, and every control with its count in one frame once every read has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The asks' read, held out until the case answers it.
  const asks = Promise.withResolvers<never[]>();
  reads.asks.mockReturnValue(asks.promise as never);
  const view = renderViewRow(client);
  const drawn = watchControls(view.container);
  try {
    await waitFor(() =>
      expect(client.isFetching(), "a read other than the asks' is still out").toBe(1)
    );
    expect(client.isFetching({ queryKey: ["asks", KEY] }), "the asks' read is not out").toBe(1);
    expectHeld(view, "with the asks' read out");

    await act(async () => asks.resolve([]));
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw the real counts once every read had answered"
      ).toEqual(ANSWERED_COUNTS)
    );
    expect(
      view.getByRole("toolbar").textContent,
      "a control drew more than its name and its count once every read had answered"
    ).toBe(withCounts(ANSWERED_COUNTS));
    expect(drawn.seen, "the controls came in more than one frame").toEqual([
      withCounts(ANSWERED_COUNTS),
    ]);
  } finally {
    drawn.stop();
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// dispatch://INFRA-5704/spec#b-r-control (R1) and root R2, version 194: the Threads control draws
// the number of the rows of Waiting on me and nothing more - the words "with new replies to you"
// stand in Threads' header line (`threads/ThreadsView.tsx`) - and draws no count where that
// number is 0 or its read has not answered, even once every other control draws its count. Under
// Conversation the row waits for the tree's reads, so it draws the Threads count with the others
// where its read has answered, and a read of it that answers later gives the last control its
// count when it does.
test("the Threads control draws its count alone with the others in the frame the row draws, and none at 0 or while its read is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const reads = answerReads();
  // The asks' read, held out until the case answers it.
  const asks = Promise.withResolvers<never[]>();
  reads.asks.mockReturnValue(asks.promise as never);
  // Three of the reader's unread threads wait on them; the one the Legion daemon began does not.
  reads.replies.mockResolvedValue(
    unreadReplies([personThread("a"), personThread("b"), DAEMON_THREAD, personThread("c")])
  );
  try {
    const counted = renderViewRow(newClient());
    const drawn = watchControls(counted.container);
    try {
      await waitFor(() => expect(reads.asks, "the asks' read did not go out").toHaveBeenCalled());
      await waitFor(() =>
        expect(reads.replies, "the replies' read did not go out").toHaveBeenCalled()
      );
      expectHeld(counted, "with the asks' read out, though Threads' count is known");
      await act(async () => asks.resolve([]));
      await waitFor(() =>
        expect(
          drawnCounts(counted.container),
          "the row did not draw the Threads count beside the others once every read had answered"
        ).toEqual({ ...ANSWERED_COUNTS, threads: "3" })
      );
      expect(
        counted.getByRole("button", { name: PRESET_NAMES.threads }),
        "the Threads control is not described by its count alone"
      ).toHaveAccessibleDescription("3");
      expect(
        counted.getByRole("toolbar").textContent,
        "the Threads control drew more than its name and its count"
      ).toBe(withCounts({ ...ANSWERED_COUNTS, threads: "3" }));
      expect(
        counted.getByRole("toolbar").textContent,
        "the Threads control drew its view's words"
      ).not.toContain(FILTER_SIGNAL_WORDS.new_replies);
      expect(drawn.seen, "the controls came in more than one frame").toHaveLength(1);
    } finally {
      drawn.stop();
      counted.unmount();
    }
    // At 0 the replies read has answered before the row is drawn, its one thread the daemon's;
    // with no number that read is out for the rest of the case, which the row under
    // Conversation does not wait for.
    const uncounted = [
      { answer: unreadReplies([DAEMON_THREAD]), count: 0, status: "success" },
      { answer: undefined, count: undefined, status: "pending" },
    ] as const;
    for (const { answer, count, status } of uncounted) {
      const client = newClient();
      if (answer === undefined) {
        reads.replies.mockReturnValue(Promise.withResolvers<never>().promise);
      } else {
        client.setQueryData(dashboardRepliesQuery(KEY).queryKey, answer);
      }
      const view = renderViewRow(client);
      try {
        await waitFor(() =>
          expect(
            drawnCounts(view.container),
            `the row did not draw the other counts, and only them, with the Threads count ${count}`
          ).toEqual(ANSWERED_COUNTS)
        );
        expect(
          client.getQueryState(dashboardRepliesQuery(KEY).queryKey)?.status,
          `the replies read is not ${status} with the Threads count ${count}`
        ).toBe(status);
        expect(
          view.getByRole("toolbar").textContent,
          `the Threads control drew more than its name with the count ${count}`
        ).toBe(withCounts(ANSWERED_COUNTS));
      } finally {
        view.unmount();
      }
    }
  } finally {
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// Under Dashboard and Threads the reader may leave at once, so the row draws its controls at the
// first paint with their names alone, and every count - the four filters' and Threads' - comes
// in one frame once the tree's reads and the waiting read have answered or failed (design part
// 5).
test.each(["dashboard", "threads"] as const)(
  "under %s the controls stand with their names alone, and every count comes in one frame once the tree's reads and the waiting read have answered",
  async (view) => {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    // The asks' read and the replies' read, held out until the case answers them; the reader's
    // unread threads then number two.
    const asks = Promise.withResolvers<never[]>();
    reads.asks.mockReturnValue(asks.promise as never);
    const replies = Promise.withResolvers<MyRepliesResponse>();
    reads.replies.mockReturnValue(replies.promise);
    const row = renderViewRow(client, presetPath(KEY, view));
    const drawn = watchControls(row.container);
    try {
      expect(
        row.getByRole("toolbar").textContent,
        "a control drew more than its name at the first paint"
      ).toBe(NAMES_ALONE);
      await waitFor(() =>
        expect(client.isFetching(), "a read other than the asks' and the replies' is out").toBe(2)
      );
      await act(async () => replies.resolve(unreadReplies([personThread("a"), personThread("b")])));
      await waitFor(() =>
        expect(
          client.isFetching({ queryKey: dashboardRepliesQuery(KEY).queryKey }),
          "the replies' read is still out"
        ).toBe(0)
      );
      expect(
        row.getByRole("toolbar").textContent,
        "a control drew a count with the asks' read still out"
      ).toBe(NAMES_ALONE);

      await act(async () => asks.resolve([]));
      const counts = { ...ANSWERED_COUNTS, threads: "2" };
      await waitFor(() =>
        expect(
          row.getByRole("toolbar").textContent,
          "the row did not draw every count once every read had answered"
        ).toBe(withCounts(counts))
      );
      // The row went from its names alone to every count with no state between.
      expect(drawn.seen, "the counts came in more than one frame").toEqual([withCounts(counts)]);
      expect(drawnCounts(row.container)).toEqual(counts);
    } finally {
      drawn.stop();
      row.unmount();
      restoreMatchMedia();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
);

test("the view row draws no count while a read of the tree stands failed", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.results.mockRejectedValue(new Error("the results' read failed"));
  const view = renderViewRow(client);
  try {
    await waitFor(() =>
      expect(
        client.getQueryState(issueResultsQuery(KEY).queryKey)?.status,
        "the results' read did not fail"
      ).toBe("error")
    );
    await waitFor(() => expect(client.isFetching(), "a read is still out").toBe(0));
    expect(
      drawnCounts(view.container),
      "the row drew a count with the results' read failed"
    ).toEqual({});
    expect(
      view.getByRole("toolbar").textContent,
      "a control drew more than its name with the results' read failed"
    ).toBe(NAMES_ALONE);
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// Decisions' flag counts decisions marked `waiting`, which the tree does not mark until the
// reader's login has answered. The tree's other reads holding their answers is not enough.
test("the view row draws no count while the reader's login is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The reader's login, held out until the case answers it.
  const who = Promise.withResolvers<never>();
  reads.who.mockReturnValue(who.promise as never);
  const view = renderViewRow(client);
  try {
    await waitFor(() =>
      expect(client.isFetching(), "a read other than the login's is still out").toBe(1)
    );
    expect(client.isFetching({ queryKey: ["whoami"] }), "the login's read is not out").toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the reader's login out").toEqual(
      {}
    );
    expectHeld(view, "with the reader's login out");

    await act(async () => who.resolve({ kind: "user", login: "alice" } as never));
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw the real counts once the reader's login had answered"
      ).toEqual(ANSWERED_COUNTS)
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// Under a words filter a plan task's or a callout's words come from the names read alone, so
// until that read answered Plan matched none of the issue's steps and drew 0 as its count, which a
// names read that failed left for good. Under one the row draws no count, unit word or flag until
// the names are held, and the real counts once they are.
test("under a words filter the view row draws no count while the names read is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The spec holds a step too.
  reads.blocks.mockImplementation(blocksWithStep);
  // The names read, held out until the case answers it with the step's words.
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    // The names are read once every other read of the tree has answered.
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the names read out").toEqual({});
    expectHeld(view, "with the names read out");

    await act(async () =>
      names.resolve({
        targets: [{ gone: false, kind: "block", name: "Hang the lanterns first.", ref: STEP }],
      })
    );
    await waitFor(() =>
      expect(
        drawnCounts(view.container).plan,
        "Plan did not count the step its words match once the names read had answered"
      ).toBe("1")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// The names read is read under the set of addresses the tree holds, so a read that brings a node
// whose words cite a new address reads the names again, of a new set. The names in hand stand
// while that read is out, as the last answer the names read gave, so under a words filter the
// row keeps drawing its counts meanwhile, and counts the node that read brought.
test("under a words filter the view row keeps drawing its counts while the names read of a new set of addresses is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const cited = "dispatch://CORE-7";
  // The names read of the first set answers with the step's words; the one of a set that holds
  // the address a new decision cites is held out for the rest of the case.
  const held = Promise.withResolvers<never>();
  reads.names.mockImplementation((refs: readonly string[]) =>
    refs.includes(cited)
      ? held.promise
      : (Promise.resolve({
          targets: [{ gone: false, kind: "block", name: "Hang the lanterns first.", ref: STEP }],
        }) as never)
  );
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw its counts once the names read of the first set had answered"
      ).toEqual({ decisions: "0", plan: "1", spec: "0", verification: "0" })
    );

    // The decisions are read again, and answer a decision too, whose words hold the filter's
    // word and cite an issue no other node names: Decisions counts it.
    reads.decisions.mockResolvedValue(
      decisionsRead([decision("d1", { text: `Hang the lanterns as ${cited} asks.` })])
    );
    await act(async () => client.invalidateQueries({ queryKey: ["decisions", KEY] }));
    await waitFor(() =>
      expect(
        reads.names.mock.calls.some(([refs]) => refs.includes(cited)),
        "the names were never read for the set that holds the new decision's address"
      ).toBe(true)
    );
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expect(
      drawnCounts(view.container),
      "the row did not draw its counts with the names read of the new set out"
    ).toEqual({ decisions: "1", plan: "1", spec: "0", verification: "0" });
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// The one more names read names only what a block's words cite, and gives no node its words, so
// a step's words are held once the first names read has answered. A step whose words matched
// `?q=` and cited an address nothing else names left the row drawing no count until the one more
// read, of that address, answered, and none for good while it stood failed.
test("under a words filter the view row draws Plan's count while the one more names read stands failed", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const cited = "dispatch://CORE-7";
  // The first names read names the step, whose words cite an issue nothing else names; the one
  // more read, of that issue alone, fails.
  reads.names.mockImplementation(async (refs: readonly string[]) => {
    if (!refs.includes(STEP)) throw new Error("the one more names read failed");
    return {
      targets: [
        {
          gone: false,
          kind: "block",
          name: `Hang the lanterns first, as ${cited} asks.`,
          ref: STEP,
        },
      ],
    } as never;
  });
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() =>
      expect(
        client.getQueryState(referenceTargetsQuery([cited]).queryKey)?.status,
        "the one more names read, of the issue the step's words cite, did not fail"
      ).toBe("error")
    );
    await waitFor(() =>
      expect(
        drawnCounts(view.container).plan,
        "Plan did not count the step its words match with the one more names read failed"
      ).toBe("1")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// The names read is always made: the root's words write the issue's own key, which is an address
// it names. So under a words filter an issue with no block, comment or other node draws no count
// while that read is out, and its counts once it has answered.
test("under a words filter the view row of an issue that holds no node draws no count until the names read of its own key has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // No document holds a block and nobody has commented: the tree is the issue alone.
  reads.blocks.mockResolvedValue([] as never);
  reads.comments.mockResolvedValue([] as never);
  const own = buildDispatchReference({ key: KEY, kind: "issue" });
  // The names read, held out until the case answers it with the issue's own name.
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    expect(reads.names.mock.calls, "the names read named more than the issue's own key").toEqual([
      [[own]],
    ]);
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expectHeld(view, "with the names read out");

    await act(async () =>
      names.resolve({
        targets: [{ gone: false, kind: "issue", name: issueDetails().title, ref: own }],
      })
    );
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw its counts once the names read of the issue's own key had answered"
      ).toEqual({ decisions: "0", plan: "0", spec: "0", verification: "0" })
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// With no filter on a count reads no words, but the row draws in the page's first frame, which
// waits for the names under every filter (`slots/first-frame.tsx`): the names answering builds
// every row of the view again, and In short's sentences come with them. So the row draws no
// control while the names read is out, and its real counts once it has answered.
test("with no filter the view row draws no control while the names read is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The names read, held out until the case answers it.
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client);
  try {
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expectHeld(view, "with no filter on and the names read out");
    expect(
      client.isFetching({ queryKey: ["reference-targets"] }),
      "the names read is not out"
    ).toBe(1);

    await act(async () => names.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw the real counts with no filter on once the names read had answered"
      ).toEqual(ANSWERED_COUNTS)
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});
