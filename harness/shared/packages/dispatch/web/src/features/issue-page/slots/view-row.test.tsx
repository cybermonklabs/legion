import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, useLocation } from "react-router-dom";

import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueQuery,
  issueResultsQuery,
  referenceTargetsQuery,
} from "../../../api/queries";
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
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
} from "../page-words";
import type { Filter } from "../presets";
import { ProvidersSlot } from "./providers";
import { ViewRowSlot } from "./view-row";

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

const STEP = buildDispatchReference({
  block: { id: "t1" },
  key: KEY,
  kind: "artifact",
  slug: SPEC_SLUG,
});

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

const ANSWERED_COUNTS: Readonly<Record<Filter, string>> = {
  decisions: "0",
  plan: "0",
  spec: "2",
  verification: "0",
};

const NAMES_ALONE = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]).join("");

function unreadReplies(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T00:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

function personThread(id: string): MyReplyRow {
  return replyRow(id, { root_author: { id: "bob", kind: "user" } });
}

const DAEMON_THREAD = replyRow("daemon-thread", {
  root_author: { id: `legion-daemon:${issueDetails().project}`, kind: "session" },
});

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
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    replies: spyOn(api, "listMyReplies").mockResolvedValue(unreadReplies([])),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

function renderViewRow(
  client: QueryClient,
  path = presetPath(KEY, "conversation"),
  contentsPaned = true
) {
  const issue = issueDetails();
  const route = { key: issue.key, kind: "conversation" } as const;
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProvidersSlot issue={issue} route={route}>
            <ViewRowSlot contentsPaned={contentsPaned} issue={issue} route={route} />
          </ProvidersSlot>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function drawnCounts(container: HTMLElement): Record<string, string> {
  return Object.fromEntries(
    [...container.querySelectorAll<HTMLElement>("[data-preset-count]")].map((count) => [
      count.dataset.presetCount ?? "",
      count.textContent ?? "",
    ])
  );
}

function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function AddressedViewRow(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const issue = useQuery(issueQuery(KEY)).data;
  if (route === undefined || issue === undefined) return null;
  return (
    <ProvidersSlot issue={issue} route={route}>
      <ViewRowSlot contentsPaned issue={issue} route={route} />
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

test("the Threads control carries its count in R1's words while a read of the tree is out, and none at 0 or while its read is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const reads = answerReads();
  const asks = Promise.withResolvers<never[]>();
  reads.asks.mockReturnValue(asks.promise as never);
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

test("the view row draws no count while the reader's login is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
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

test("under a words filter the view row draws no count while the names read is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    expect(client.isFetching(), "a read other than the names' is still out").toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the names read out").toEqual({});
    expect(
      view.getByRole("toolbar").textContent,
      "a control drew more than its name with the names read out"
    ).toBe(NAMES_ALONE);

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

test("under a words filter the view row keeps drawing its counts while the names read of a new set of addresses is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const cited = "dispatch://CORE-7";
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

test("under a words filter the view row draws Plan's count while the one more names read stands failed", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockImplementation(blocksWithStep);
  const cited = "dispatch://CORE-7";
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

test("under a words filter the view row of an issue that holds no node draws no count until the names read of its own key has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.blocks.mockResolvedValue([] as never);
  reads.comments.mockResolvedValue([] as never);
  const own = buildDispatchReference({ key: KEY, kind: "issue" });
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    await waitFor(() => expect(reads.names, "the names were never read").toHaveBeenCalled());
    expect(reads.names.mock.calls, "the names read named more than the issue's own key").toEqual([
      [[own]],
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

test("with no filter the view row draws the real counts while the names read is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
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

test("with the Contents column closed, Conversation draws one control beside Outline, and another view keeps the toolbar", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const reads = answerReads();
  const outline = { name: CONTROL_LABELS.outline };
  const conversation = renderViewRow(newClient(), presetPath(KEY, "conversation"), false);
  try {
    expect(conversation.getByRole("button", outline)).toBeInTheDocument();
    expect(conversation.queryByRole("toolbar")).toBeNull();
    expect(conversation.getByTestId("issue-presets")).toHaveTextContent(PRESET_NAMES.conversation);
    conversation.unmount();

    const spec = renderViewRow(newClient(), presetPath(KEY, "spec"), false);
    try {
      expect(spec.getByRole("toolbar")).toBeInTheDocument();
      expect(spec.queryByRole("button", outline)).toBeNull();
    } finally {
      spec.unmount();
    }
  } finally {
    conversation.unmount();
    restoreMatchMedia();
    for (const spy of Object.values(reads)) spy.mockRestore();
  }
});
