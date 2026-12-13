import { expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the press case reads what the press drew and sent in the press's own task, before any answer resolves, which user-event's awaited click lets pass
import { act, fireEvent, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { commentDeliveryFields } from "../../../__tests__/comment-fixture";
import { api } from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import {
  artifactBlocksQuery,
  issueAsksWithoutWordsQuery,
  issueQuery,
  issueResultsViewQuery,
} from "../../../api/queries";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../../api/query-refresh";
import type {
  ArtifactBlock,
  Comment,
  DispatchEvent,
  IssueAskRow,
  IssueCoverage,
  MyRepliesResponse,
  MyReplyRow,
  ReferenceTarget,
} from "../../../api/types";
import { dashboardRepliesQuery, useWaitingItems } from "../../dashboard/useWaitingItems";
import { decision, KEY } from "../../decision-card/decision-fixture";
import { issueAsk } from "../../inbox/inbox-fixture";
import { MarginProvider } from "../../margin/margin-context";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import { buildDispatchReference } from "../../refs/routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { replyRow } from "../../threads/replies-fixture";
import { IssueContentsPane } from "../contents-frame";
import {
  artifact,
  decisionsRead,
  entryOf,
  issueDetails,
  READER_ACTOR,
  SPEC_DOCUMENT,
  SPEC_SLUG,
  shaped,
  specRef,
} from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import * as issueTree from "../issue-tree";
import { TWO_THREADS } from "../outline-fixtures";
import { FILTER_SIGNAL_WORDS, PRESET_NAMES, PRESET_ORDER, type Preset } from "../page-words";
import type { Filter } from "../presets";
import { FollowingReaderActsProvider } from "../reader-acts";
import { useIssueKeymap } from "../useIssueKeymap";
import { briefIssue, sentTreeReads, spyTreeReads } from "../view-reads-fixtures";
import { FootSlot } from "./foot";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { ViewRowSlot } from "./view-row";

// The tree builder as its module defines it, read before a case's spy stands in for the
// module's export, which every import of it reads from then on.
const sharedIssueTreeItself = issueTree.sharedIssueTree;

/**
 * The view row's counts. Each is read off the issue's tree, which lacks the nodes of a read
 * still out or failed, so a count read before every read holds its answer is short - often a
 * `0` - and reads as the real one. The row draws no count, unit word or flag until then, and the
 * real counts once it holds them.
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

/** The row's text with each control's name alone, which is all it draws with no signals. */
const NAMES_ALONE = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]).join("");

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

/** Answers every read the row reaches: the tree's reads in each shape a view reads them in
 *  (`spyTreeReads`), the documents' blocks, the reader, the names, and the reader's unread
 *  threads, with no thread. A case changes the answer of the read it holds out or fails. */
function answerReads() {
  const { restore: _restore, ...tree } = spyTreeReads({
    comments: TWO_THREADS,
    decisions: decisionsRead([]),
  });
  return {
    ...tree,
    blocks: spyOn(api, "getArtifactBlocks").mockImplementation(
      (id: string) =>
        Promise.resolve(
          id === "artifact-spec" ? [requirementBlock("r1"), requirementBlock("r2")] : []
        ) as never
    ),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    headMarks: spyOn(api, "getIssueEventMarks").mockResolvedValue([]),
    replies: spyOn(api, "listMyReplies").mockResolvedValue(unreadReplies([])),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

/** The view row of the fixtures' issue at `path`, the address of `preset`'s own view unless
 *  given, under the page's providers. Each case draws it at 1440 px (`DESKTOP_WIDTH`), from
 *  1280 px up, where the row draws the controls as toggles. */
function renderViewRow(client: QueryClient, path?: string, preset: Preset = "conversation") {
  const issue = issueDetails();
  const route = { key: issue.key, kind: preset } as const;
  return render(
    <MemoryRouter initialEntries={[path ?? presetPath(KEY, preset)]}>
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

/** The row with the page's live route and cached issue, rather than a fixed slot fixture. */
function AddressedViewRow(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const issue = useQuery(issueQuery(KEY)).data;
  if (route === undefined || issue === undefined) return null;
  return (
    <ProvidersSlot issue={issue} route={route}>
      <ViewRowSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
}

test("view counts follow changed words and cached blocks after switching presets", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const user = userEvent.setup();
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  reads.names.mockResolvedValue({
    targets: [{ gone: false, kind: "block", name: "Hang the lanterns first.", ref: STEP }],
  });
  client.setQueryData(issueQuery(KEY).queryKey, issueDetails());
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "plan")]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AddressedViewRow />
          <Link to={`${presetPath(KEY, "spec")}?q=lanterns`}>Lanterns</Link>
          <Link to={`${presetPath(KEY, "spec")}?q=unmatched`}>Unmatched</Link>
          <Link to={presetPath(KEY, "spec")}>Clear words</Link>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        ...ANSWERED_COUNTS,
        plan: "1",
      })
    );
    await user.click(view.getByRole("button", { name: PRESET_NAMES.spec }));
    expect(view.getByRole("button", { name: PRESET_NAMES.spec })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await user.click(view.getByRole("link", { name: "Lanterns" }));
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        decisions: "0",
        plan: "1",
        spec: "0",
        verification: "0",
      })
    );
    await user.click(view.getByRole("link", { name: "Unmatched" }));
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        decisions: "0",
        plan: "0",
        spec: "0",
        verification: "0",
      })
    );
    await user.click(view.getByRole("link", { name: "Clear words" }));
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        ...ANSWERED_COUNTS,
        plan: "1",
      })
    );
    act(() => {
      client.setQueryData(artifactBlocksQuery("artifact-spec").queryKey, [
        requirementBlock("r1"),
        requirementBlock("r2"),
        requirementBlock("r3"),
        { ...requirementBlock("t1"), type: "plan_task" },
      ]);
    });
    await waitFor(() =>
      expect(drawnCounts(view.container)).toEqual({
        ...ANSWERED_COUNTS,
        plan: "1",
        spec: "3",
      })
    );

    await user.click(view.getByRole("button", { name: PRESET_NAMES.plan }));
    expect(view.getByRole("button", { name: PRESET_NAMES.plan })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await user.keyboard("tp");
    expect(view.getByRole("button", { name: PRESET_NAMES.conversation })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

test("the view row draws no count, unit word or flag while a read of the tree is out, and the real counts once every read has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The asks' read, held out until the case answers it.
  const asks = Promise.withResolvers<never[]>();
  reads.asks.mockReturnValue(asks.promise as never);
  const view = renderViewRow(client);
  try {
    await waitFor(() =>
      expect(client.isFetching(), "a read other than the asks' is still out").toBe(1)
    );
    expect(client.isFetching({ queryKey: ["asks", KEY] }), "the asks' read is not out").toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the asks' read out").toEqual({});
    expect(
      view.container.querySelector("[data-preset-flag]"),
      "the row drew a flag with the asks' read out"
    ).toBeNull();
    expect(
      view.getByRole("toolbar").textContent,
      "a control drew more than its name with the asks' read out"
    ).toBe(NAMES_ALONE);

    await act(async () => asks.resolve([]));
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw the real counts once every read had answered"
      ).toEqual(ANSWERED_COUNTS)
    );
    expect(
      view.getByRole("toolbar").textContent,
      "the Plan control drew no unit word once every read had answered"
    ).toContain(FILTER_SIGNAL_WORDS.steps);
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

// dispatch://INFRA-5704/spec#b-r-control (R1): the Threads control carries the number of the rows
// of Waiting on me in the words "N with new replies to you", and draws no count where that
// number is 0 or its read has not answered, even once every other control draws its count. The
// number is read off no tree, so the control carries it while a read of the tree is out, when no
// other control draws a count.
test("the Threads control carries its count in R1's words while a read of the tree is out, and none at 0 or while its read is out", async () => {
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
    try {
      await waitFor(() => expect(reads.asks, "the asks' read did not go out").toHaveBeenCalled());
      await waitFor(() =>
        expect(
          drawnCounts(counted.container),
          "the Threads control drew no count of 3 with the asks' read out"
        ).toEqual({ threads: "3" })
      );
      expect(
        counted.getByRole("button", { name: PRESET_NAMES.threads }),
        "the Threads control is not described by its count in R1's words"
      ).toHaveAccessibleDescription(`3 ${FILTER_SIGNAL_WORDS.new_replies}`);
      await act(async () => asks.resolve([]));
      await waitFor(() =>
        expect(
          drawnCounts(counted.container),
          "the row did not draw the Threads count beside the others once every read had answered"
        ).toEqual({ ...ANSWERED_COUNTS, threads: "3" })
      );
    } finally {
      counted.unmount();
    }
    // At 0 the replies read has answered before the row is drawn, its one thread the daemon's;
    // with no number that read is out for the rest of the case.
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
          `the Threads control drew its words with the count ${count}`
        ).not.toContain(FILTER_SIGNAL_WORDS.new_replies);
      } finally {
        view.unmount();
      }
    }
  } finally {
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

test("the view row draws no count while a read of the tree stands failed", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The results as Conversation reads them, with their standing fields alone (`VIEW_READS`).
  reads.narrowedResults.mockRejectedValue(new Error("the results' read failed"));
  const view = renderViewRow(client);
  try {
    await waitFor(() =>
      expect(
        client.getQueryState(issueResultsViewQuery(KEY, { results: "standing" }).queryKey)?.status,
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
    expect(
      view.getByRole("toolbar").textContent,
      "a control drew more than its name with the reader's login out"
    ).toBe(NAMES_ALONE);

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
// the names are held, and the real counts once they are. A words filter names every node of the
// tree on every view, so on Spec, which draws no step and names none
// without one, the step's words are read all the same, and Plan counts it as Conversation does.
test("under a words filter the view row draws no count while the names read is out, and the real counts once it has answered", async () => {
  for (const preset of ["conversation", "spec"] as const) {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    // The spec holds a step too.
    reads.blocks.mockImplementation(blocksWithStep);
    // The names read, held out until the case answers it with the step's words.
    const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
    reads.names.mockReturnValue(names.promise as never);
    const view = renderViewRow(client, `${presetPath(KEY, preset)}?q=lanterns`, preset);
    try {
      // The names are read once every other read of the tree has answered.
      await waitFor(() =>
        expect(reads.names, `the names were never read on ${preset}`).toHaveBeenCalled()
      );
      expect(client.isFetching(), `a read other than the names' is still out on ${preset}`).toBe(1);
      expect(
        reads.names.mock.calls.some(([refs]) => refs.includes(STEP)),
        `the names read on ${preset} did not ask for the step's address`
      ).toBe(true);
      expect(
        drawnCounts(view.container),
        `the row drew a count with the names read out on ${preset}`
      ).toEqual({});
      expect(
        view.getByRole("toolbar").textContent,
        `a control drew more than its name with the names read out on ${preset}`
      ).toBe(NAMES_ALONE);

      await act(async () =>
        names.resolve({
          targets: [{ gone: false, kind: "block", name: "Hang the lanterns first.", ref: STEP }],
        })
      );
      await waitFor(() =>
        expect(
          drawnCounts(view.container).plan,
          `Plan did not count the step its words match once the names read had answered on ${preset}`
        ).toBe("1")
      );
    } finally {
      view.unmount();
      restoreMatchMedia();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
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

// A step's words come from the names read, and what they cite is named in that same read, under
// cited=include, so a step whose words match `?q=` and cite an address nothing else names is
// counted once that one read has answered, and no second names read is sent for the address.
test("under a words filter the view row draws Plan's count from the one names read, which names what the step's words cite too", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const cited = "dispatch://CORE-7";
  // The names read names the step, whose words cite an issue nothing else names, and under
  // cited=include that issue too, marked cited.
  reads.names.mockImplementation(
    async (_refs: readonly string[], options?: { readonly cited?: "include" }) =>
      ({
        targets: [
          {
            gone: false,
            kind: "block",
            name: `Hang the lanterns first, as ${cited} asks.`,
            ref: STEP,
          },
          ...(options?.cited === "include"
            ? [{ cited: true, gone: false, kind: "issue", name: "The cited issue", ref: cited }]
            : []),
        ],
      }) as never
  );
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() =>
      expect(
        drawnCounts(view.container).plan,
        "Plan did not count the step its words match once the names read answered"
      ).toBe("1")
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    // The tree's names read, the one that names the step, is read once and under cited=include.
    expect(
      reads.names.mock.calls.filter(([refs]) => refs.includes(STEP)),
      "the step's names were not read once, under cited=include"
    ).toEqual([[expect.arrayContaining([STEP]), { cited: "include" }]]);
    expect(
      reads.names.mock.calls.some(([refs]) => refs.includes(cited)),
      "a names read was sent for the issue the step's words cite"
    ).toBe(false);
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
      [[own], { cited: "include" }],
    ]);
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the names read out").toEqual({});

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

// With no filter on a count reads no words, so nothing waits on the names: the row draws the real
// counts while the names read is still out.
test("with no filter the view row draws the real counts while the names read is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The names read, held out for the whole case.
  reads.names.mockReturnValue(Promise.withResolvers<never>().promise);
  const view = renderViewRow(client);
  try {
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the row did not draw the real counts with no filter on and the names read out"
      ).toEqual(ANSWERED_COUNTS)
    );
    expect(
      client.isFetching({ queryKey: ["reference-targets"] }),
      "the names read is not out"
    ).toBe(1);
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

/** The reads of the tree each view's row sends on its first load.
 *  The fixtures' issue holds no decision (`ANSWERED_COUNTS`), so no
 *  document holds a Change, and no view but Conversation reads any comments
 *  (`changeDocumentIds`). */
const VIEW_ROW_SENDS: Readonly<Record<Preset, readonly string[]>> = {
  conversation: [
    "asks",
    "comments",
    "coverage",
    "messages?outline=true",
    "results?results=standing",
  ],
  dashboard: [
    "asks?words=none",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  decisions: ["asks", "coverage?words=none", "results?results=standing&check_words=none"],
  plan: ["asks?words=none", "coverage?words=none", "results?results=standing&check_words=none"],
  spec: ["asks", "coverage?words=none", "results?results=standing&check_words=none"],
  threads: ["asks?words=none", "coverage?words=none", "results?results=standing&check_words=none"],
  verification: ["asks?words=none", "coverage?words=none", "results?results=drawn"],
};

// Each view's row counts over the tree as that view reads it, so it sends the view's reads of
// the tree and no other - the asks and the coverage without their words where the view draws
// none, the comments of the documents the decisions stand in, and no messages but on
// Conversation - and draws the same counts on every view, each count read off the same nodes.
// The box's writer the page's providers mount sends no read beside them: it observes the view's
// own (`outline-writer.tsx`).
test("the view row of each view sends that view's reads of the tree, and draws the same counts", async () => {
  for (const preset of PRESET_ORDER) {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    const view = renderViewRow(client, undefined, preset);
    try {
      await waitFor(() =>
        expect(
          drawnCounts(view.container),
          `the row did not draw the real counts on ${preset}`
        ).toEqual(ANSWERED_COUNTS)
      );
      await waitFor(() => expect(client.isFetching(), `a read is still out on ${preset}`).toBe(0));
      const expected = VIEW_ROW_SENDS[preset];
      expect(sentTreeReads(reads), `the row on ${preset} sent other reads of the tree`).toEqual([
        ...expected,
      ]);
      expect(
        reads.names.mock.calls.length > 0,
        `the row on ${preset} sent ${reads.names.mock.calls.length === 0 ? "no" : "a"} names read`
      ).toBe(preset !== "dashboard" && preset !== "threads");
    } finally {
      view.unmount();
      restoreMatchMedia();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
});

// Plan reads the asks without their words for its counts, but a words filter matches on
// each node's words: under one Plan reads the asks whole, so a closed question whose words alone
// hold the filter's word is counted by Decisions as it was before the cut.
test("under a words filter on Plan the Decisions count holds a closed question its words match", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.asks.mockResolvedValue([
    {
      answer: { at: "2026-11-06T00:00:00Z", selected: [], text: "Yes.", user: "alice" },
      artifact_id: null,
      author: { id: "session-architect", kind: "session" },
      block_id: null,
      created_at: "2026-11-05T02:00:00Z",
      id: "ask-lanterns",
      issue_key: KEY,
      kind: "question",
      multiple: false,
      options: [],
      question: "Shall we hang the lanterns before the gate?",
      state: "answered",
    },
  ] as never);
  const view = renderViewRow(client, `${presetPath(KEY, "plan")}?q=lanterns`, "plan");
  try {
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "Decisions did not count the closed question its words match under the filter on Plan"
      ).toEqual({ decisions: "1", plan: "0", spec: "0", verification: "0" })
    );
    expect(reads.asks, "Plan read no whole asks under the words filter").toHaveBeenCalled();
    expect(
      reads.asksWithoutWords,
      "Plan read the asks without their words under the words filter"
    ).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

/** The view row of the fixtures' issue under the page's providers, each slot given the route the
 *  address parses as, as the page hands it (`IssueOutlinePage.tsx`), so a press that moves the
 *  address moves the view the row reads and draws on. */
function RoutedRow(): ReactNode {
  const issue = issueDetails();
  const route = parseIssuePath(useLocation().pathname) ?? { key: issue.key, kind: "issue" };
  return (
    <ProvidersSlot issue={issue} route={route}>
      <ViewRowSlot issue={issue} route={route} />
    </ProvidersSlot>
  );
}

/** What a press from Plan on each view sends: each read of
 *  that view's first load that Plan's does not hold. */
const PRESS_FROM_PLAN: readonly (readonly [Preset, readonly string[]])[] = [
  ["spec", ["asks"]],
  ["verification", ["results?results=drawn"]],
  ["decisions", ["asks"]],
  [
    "conversation",
    ["asks", "comments", "coverage", "messages?outline=true", "results?results=standing"],
  ],
];

/** The entries of `after` that `before` does not hold, each counted. */
function sentSince(before: readonly string[], after: readonly string[]): string[] {
  const left = [...before];
  return after.filter((read) => {
    const at = left.indexOf(read);
    if (at === -1) return true;
    left.splice(at, 1);
    return false;
  });
}

// The act table's press on a view from one holding narrowed reads: the press sends, from its own
// handler, each read the view's first load sends that the cache does not hold, its control is
// current and busy at once, and the busy mark goes once those reads answer; the reads sent once
// are sent no second time, and a press back to the view once they answered reads nothing again.
test("a press from Plan on Spec, Verification, Decisions or Conversation sends that view's reads at the press, its control busy until they answer, and pressed again reads nothing", async () => {
  for (const [to, sent] of PRESS_FROM_PLAN) {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    const view = render(
      <MemoryRouter initialEntries={[presetPath(KEY, "plan")]}>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <RoutedRow />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const control = (preset: Preset) =>
      view.getByRole("button", { name: PRESET_NAMES[preset] }) as HTMLButtonElement;
    try {
      await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const before = sentTreeReads(reads);
      // fireEvent, not user-event: the row checks what the press sent before any read answers,
      // and an awaited user-event click lets the stubbed answers through first.
      fireEvent.click(control(to));
      expect(control(to).getAttribute("aria-pressed"), `${to} is not current at its press`).toBe(
        "true"
      );
      expect(control(to).getAttribute("aria-busy"), `${to} draws no busy mark at its press`).toBe(
        "true"
      );
      expect(
        sentSince(before, sentTreeReads(reads)),
        `the press on ${to} did not send its reads at once`
      ).toEqual([...sent]);
      await waitFor(() => expect(control(to).getAttribute("aria-busy")).toBeNull());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(
        sentSince(before, sentTreeReads(reads)),
        `the view ${to} read again what its press had sent`
      ).toEqual([...sent]);
      const answered = sentTreeReads(reads);
      // fireEvent, not user-event: the two presses must land before the cache's redraw, so the
      // row reads what the second press sends against a cache the first press left.
      fireEvent.click(control("plan"));
      fireEvent.click(control(to));
      await waitFor(() => expect(control(to).getAttribute("aria-pressed")).toBe("true"));
      expect(
        control(to).getAttribute("aria-busy"),
        `${to} drawn from the cache is busy`
      ).toBeNull();
      await act(async () => Bun.sleep(10));
      expect(
        sentSince(answered, sentTreeReads(reads)),
        `${to} pressed again read what the cache held`
      ).toEqual([]);
    } finally {
      view.unmount();
      restoreMatchMedia();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
});

/** Counts the commits it is drawn in: its layout effect runs once after each, the one a press's
 *  own render makes among them. */
function Commits({ count }: { readonly count: { value: number } }): null {
  useLayoutEffect(() => {
    count.value += 1;
  });
  return null;
}

/** The presses whose own render the case reads, each from where it starts: from Plan on Spec,
 *  with the Contents pane drawn on neither side; from Plan on Conversation, the pane drawn with
 *  the press; and from a comment's own address on Conversation, the pane drawn on both sides, a
 *  press that finds every read answered. The pressed control is busy in that render where its
 *  reads are out, and not where the cache holds them all. */
const PRESS_RENDERS: readonly {
  readonly busy: string | null;
  readonly from: string;
  readonly to: Preset;
}[] = [
  { busy: "true", from: presetPath(KEY, "plan"), to: "spec" },
  { busy: "true", from: presetPath(KEY, "plan"), to: "conversation" },
  {
    busy: null,
    from: buildIssuePath({ id: "head-a", key: KEY, kind: "comment" }),
    to: "conversation",
  },
];

// The act table's press on a view draws its control current and busy within 200 ms of the press,
// so the press's own render builds no tree: the view row, the Contents pane and the foot keep
// drawing from the tree of the address they drew before, and build the new address's only in a
// render React makes after the press's own (`useDeferredValue`); a pane the press draws builds
// its tree in that later render too. The busy mark is read off the pressed view's reads alone
// (`useReadsSettled`). Each build of a tree from the press on records how many commits came
// after the press before it: one in the press's own render comes before that render's commit.
test("a press draws its control current and busy in a render that builds no tree: the view row's, the Contents pane's and the foot's trees are built after it", async () => {
  for (const { busy, from, to } of PRESS_RENDERS) {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    // The reader's state, which the read mark at Conversation's end reads (`IssueReadMark`).
    const state = spyOn(api, "getMyState").mockResolvedValue({});
    // One issue for the whole case, as the page's read holds one: a new one on every render
    // would build the tree again on every render.
    const issue = issueDetails();
    const commits = { value: 0 };
    function Page(): ReactNode {
      const route = parseIssuePath(useLocation().pathname) ?? { key: issue.key, kind: "issue" };
      return (
        <ProvidersSlot issue={issue} route={route}>
          <Commits count={commits} />
          <ViewRowSlot issue={issue} route={route} />
          <IssueContentsPane issue={issue} route={route} />
          <FootSlot issue={issue} route={route} />
        </ProvidersSlot>
      );
    }
    const view = render(
      <MemoryRouter initialEntries={[from]}>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <Page />
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const control = () => view.getByRole("button", { name: PRESET_NAMES[to] });
    const builds = spyOn(issueTree, "sharedIssueTree");
    try {
      await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const pressedAt = commits.value;
      const commitsBefore: number[] = [];
      builds.mockImplementation((treeReads) => {
        commitsBefore.push(commits.value - pressedAt);
        return sharedIssueTreeItself(treeReads);
      });
      // fireEvent, not user-event: the case reads what the press drew before any read answers,
      // and an awaited user-event click lets the stubbed answers through first.
      fireEvent.click(control());
      const pressed = control();
      expect(pressed.getAttribute("aria-pressed"), `${to} not current, from ${from}`).toBe("true");
      expect(pressed.getAttribute("aria-busy"), `${to}'s busy mark, from ${from}`).toBe(busy);
      expect(commitsBefore.length, `no tree built after it, from ${from}`).toBeGreaterThan(0);
      expect(commitsBefore, `a tree built in the press's render, from ${from}`).not.toContain(0);
      await waitFor(() => expect(control().getAttribute("aria-busy")).toBeNull());
      await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
      await waitFor(() => expect(client.isFetching()).toBe(0));
    } finally {
      builds.mockRestore();
      view.unmount();
      client.clear();
      restoreMatchMedia();
      state.mockRestore();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
});

test("a pressed view stops being busy when its first read fails, keeps unknown signals, and recovers through Retry", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  const first = Promise.withResolvers<never[]>();
  reads.asks.mockReturnValue(first.promise as never);
  function Page(): ReactNode {
    const issue = issueDetails();
    const route = parseIssuePath(useLocation().pathname) ?? { key: issue.key, kind: "plan" };
    return (
      <ProvidersSlot issue={issue} route={route}>
        <ViewRowSlot issue={issue} route={route} />
        <StageSlot issue={issue} route={route} />
      </ProvidersSlot>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "plan")]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <FollowingReaderActsProvider>
            <Page />
          </FollowingReaderActsProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
    // fireEvent keeps the busy assertion synchronous, before the outstanding read answers.
    fireEvent.click(view.getByRole("button", { name: PRESET_NAMES.spec }));
    const spec = view.getByRole("button", { name: PRESET_NAMES.spec });
    expect(spec).toHaveAttribute("aria-busy", "true");
    await act(async () => first.reject(new Error("asks unavailable")));
    const retry = await view.findByRole("button", { name: "Retry" });
    await waitFor(() => expect(spec).not.toHaveAttribute("aria-busy"));
    expect(drawnCounts(view.container)).toEqual({});
    const again = Promise.withResolvers<never[]>();
    reads.asks.mockReturnValue(again.promise as never);
    // fireEvent checks the retry's busy state without waiting for its outstanding read.
    fireEvent.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    expect(drawnCounts(view.container)).toEqual({});
    await act(async () => again.resolve([]));
    await waitFor(() => expect(drawnCounts(view.container)).toEqual(ANSWERED_COUNTS));
    expect(view.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(spec).not.toHaveAttribute("aria-busy");
  } finally {
    view.unmount();
    client.clear();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});

test("t c from Dashboard at 390 px leaves the pending outline's opening on its waiting question once whole asks answer", async () => {
  const previousMatchMedia = window.matchMedia;
  const restoreMatchMedia = stubViewport(390);
  const viewportMatchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    query.startsWith("not all and ")
      ? ({
          ...viewportMatchMedia(query.slice("not all and ".length)),
          matches: !viewportMatchMedia(query.slice("not all and ".length)).matches,
          media: query,
        } as MediaQueryList)
      : viewportMatchMedia(query)) as typeof window.matchMedia;
  const client = newClient();
  const reads = answerReads();
  const asks = Promise.withResolvers<IssueAskRow[]>();
  reads.asks.mockReturnValue(asks.promise as never);
  client.setQueryData(issueAsksWithoutWordsQuery(KEY).queryKey, []);
  const issue = { ...issueDetails(), assignee: "alice" };
  function Page(): ReactNode {
    useIssueKeymap(KEY);
    const route = parseIssuePath(useLocation().pathname) ?? { key: KEY, kind: "issue" };
    return (
      <ProvidersSlot issue={issue} route={route}>
        <ViewRowSlot issue={issue} route={route} />
        {route.kind === "conversation" ? <StageSlot issue={issue} route={route} /> : null}
      </ProvidersSlot>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "dashboard")]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <FollowingReaderActsProvider>
            <Page />
          </FollowingReaderActsProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await view.findByRole("button", { name: /Dashboard/ });
    await userEvent.setup().keyboard("tc");
    const tree = await view.findByRole("tree", { name: "Issue tree" });
    await waitFor(() => expect(tree).toHaveFocus());
    expect(view.container.querySelector('[data-node-id="spec#b-r1"]')).not.toHaveFocus();
    await act(async () =>
      asks.resolve([
        issueAsk({
          author: { id: "bob", kind: "user" },
          id: "waiting-question",
          issue_key: KEY,
        }),
      ])
    );
    await waitFor(() =>
      expect(view.container.querySelector('[data-node-id="waiting-question"]')).toHaveFocus()
    );
  } finally {
    view.unmount();
    for (const read of Object.values(reads)) read.mockRestore();
    client.clear();
    window.matchMedia = previousMatchMedia;
    restoreMatchMedia();
  }
});

/** A second document of the issue a decision stands in, beside the spec. */
const NOTES = artifact("artifact-notes", "notes-md");

/** The issue with its spec and `NOTES`, a decision in each, both waiting for review. */
function twoDocumentIssue() {
  const issue = { ...issueDetails(), artifacts: [SPEC_DOCUMENT, NOTES] };
  const first = decision("d1", { links: [shaped(specRef("r1"))] });
  const second = decision("d2", {
    links: [shaped(specRef("r1"))],
    ref: `dispatch://${KEY}/artifact/${NOTES.slug}#b-d2`,
  });
  const decisions = {
    ...decisionsRead([]),
    entries: [entryOf(first), entryOf(second, NOTES)],
  };
  const coverage: IssueCoverage = {
    gaps: [],
    has_plan: false,
    issue: KEY,
    requirements: [
      { block_id: "r1", checks: 0, gaps: [], plan_tasks: 0, ref: specRef("r1"), text: "One." },
    ],
    spec_artifact_id: SPEC_DOCUMENT.id,
  };
  // The reader's Change of the second decision, anchored to its words in `NOTES`.
  const change: Comment = {
    ...commentDeliveryFields(),
    anchor: {
      artifact_id: NOTES.id,
      block_id: null,
      mark_id: "mark-d2",
      orphaned: false,
      quote: "The decision d2.",
      version: 1,
    },
    ask_id: null,
    author: READER_ACTOR,
    body: "Say which preset.",
    created_at: "2026-11-11T00:00:00Z",
    edited_at: null,
    id: "change-d2",
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  return { change, coverage, decisions, issue };
}

/** The header's count of what waits on the reader (`IssuePropertiesRow.tsx`), by its decisions. */
function HeaderDecisions(): ReactNode {
  const waiting = useWaitingItems(KEY, "brief").items;
  return (
    <output data-testid="header-decisions">
      {waiting.filter((item) => item.kind === "decision").length}
    </output>
  );
}

/** How many decisions the Decisions control flags for review, or `none`. */
function flaggedForReview(container: HTMLElement): string {
  return (
    container.querySelector('[data-preset-flag="to_review"] [data-author-text]')?.textContent ??
    "none"
  );
}

// main's decisions stand in more than one document: the Decisions view's tree reads them as one
// answer made of each document's own read, which the header's count observes by document. A
// Change written in the second document reaches both - by the write's own invalidations
// (`DecisionActions.tsx`'s `ChangeComposer`: the issue's comments and that document's, exactly),
// and by the comment's event through the page's scheduler, whichever read the cache made first
// and whether or not the header is drawn - each document read once more and the whole comments
// never.
test.each([
  ["the write's invalidations", "header"],
  ["the comment's event", "header"],
  ["the comment's event", "no header"],
] as const)(
  "a Change in the second decisions document keeps the Decisions flag and the header's count current after %s with %s",
  async (through, header) => {
    const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
    const client = newClient();
    const reads = answerReads();
    const { change, coverage, decisions, issue } = twoDocumentIssue();
    let notes: Comment[] = [];
    reads.decisions.mockResolvedValue(decisions as never);
    reads.coverage.mockResolvedValue(coverage as never);
    reads.coverageWithoutWords.mockResolvedValue(coverage as never);
    reads.comments.mockImplementation((async (_key: string, document?: string) =>
      document === NOTES.id ? notes : []) as never);
    const brief = spyOn(api, "getIssueBrief").mockResolvedValue(briefIssue(issue) as never);
    const route = { key: KEY, kind: "decisions" } as const;
    const view = render(
      <MemoryRouter initialEntries={[presetPath(KEY, "decisions")]}>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <ProvidersSlot issue={issue} route={route}>
              <ViewRowSlot issue={issue} route={route} />
              {header === "header" ? <HeaderDecisions /> : null}
            </ProvidersSlot>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const documentReads = () =>
      reads.comments.mock.calls.map(([, document]) => String(document)).sort();
    try {
      await waitFor(() => expect(flaggedForReview(view.container)).toBe("2"));
      if (header === "header") {
        await waitFor(() => expect(view.getByTestId("header-decisions")).toHaveTextContent("2"));
      }
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(documentReads(), "each document's comments were not read once").toEqual([
        NOTES.id,
        SPEC_DOCUMENT.id,
      ]);

      notes = [change];
      setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
      await act(async () => {
        if (through === "the write's invalidations") {
          void client.invalidateQueries({ exact: true, queryKey: ["comments", KEY] });
          void client.invalidateQueries({
            exact: true,
            queryKey: ["comments", KEY, { artifact: NOTES.id }],
          });
        } else {
          const event = { ...feedOf(change), type: "comment.created" } as DispatchEvent;
          refreshQueries(client, eventRefreshTargets(event, "alice"));
        }
      });
      await waitFor(() => expect(flaggedForReview(view.container)).toBe("1"));
      if (header === "header") {
        await waitFor(() => expect(view.getByTestId("header-decisions")).toHaveTextContent("1"));
      }
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(drawnCounts(view.container).decisions, "the Decisions count moved").toBe("2");
      const after = documentReads();
      expect(after.filter((document) => document === NOTES.id).length).toBe(2);
      expect(after.length, "a document's comments were read more than once more").toBeLessThan(5);
      expect(after, "the issue's whole comments were read").not.toContain("undefined");
    } finally {
      view.unmount();
      client.clear();
      setSystemTime();
      restoreMatchMedia();
      brief.mockRestore();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
);

/** `comment` as its event of the feed carries it, on the issue. */
function feedOf(comment: Comment): Omit<DispatchEvent, "type"> {
  return {
    actor: READER_ACTOR,
    created_at: comment.created_at,
    id: 9,
    issue_key: KEY,
    notify: true,
    payload: { ...comment, artifact_name: NOTES.name },
    project: "CORE",
    seq: 9,
  } as unknown as Omit<DispatchEvent, "type">;
}
