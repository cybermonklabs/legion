import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import {
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import type { Comment, IssueCoverage, IssueDecisions, ReferenceTarget } from "../../../api/types";
import * as viewport from "../../margin/margin-fixture";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { buildDispatchReference } from "../../refs/routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import {
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  KEY,
  type MadeDecision,
  SPEC_DOCUMENT,
  SPEC_SLUG,
  shaped,
  specRef,
} from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { buildIssueTree, type TreeNode } from "../issue-tree";
import { TWO_THREADS, waitInAct } from "../outline-fixtures";
import { FILTER_SIGNAL_WORDS, PRESET_NAMES, PRESET_ORDER, type Preset } from "../page-words";
import { type Filter, filterSignals } from "../presets";
import { commentNode, treeAnswer, treeNode } from "../tree-read/tree-fixtures";
import {
  outlineQuery,
  type TreeAnswer,
  type TreeAnswerNode,
  viewQuery,
} from "../tree-read/tree-read";
import { ViewReadProvider } from "../tree-read/view-read";
import { issueMessagesQuery } from "../useIssueTree";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, inDocument, stubReads } from "./stage-fixtures";
import { ViewRowSlot, viewRowSignals } from "./view-row";

/**
 * The view row's counts. Each is read off the issue's tree, which lacks the nodes of a read
 * still out or failed, so a count read before every read holds its answer is short - often a
 * `0` - and reads as the real one. The row draws no count, unit word or flag until then, and the
 * real counts once it holds them.
 */

/** A typed block of the spec at `position`, with `text` as its words, as the tree read answers
 *  it. */
function specBlock(id: string, supertag: string, position: number, text = ""): TreeAnswerNode {
  return treeNode(id, supertag, KEY, {
    document: { artifact_id: SPEC_DOCUMENT.id, position, slug: SPEC_SLUG },
    text,
  });
}

/** The spec's two `requirement` blocks: statements, which the Spec view counts. */
const STATEMENTS: readonly TreeAnswerNode[] = [
  specBlock("r1", "requirement", 0),
  specBlock("r2", "requirement", 1),
];

/** The address of the spec's step (`STEP_NODE`). The names read is not given it, as it is given
 *  no node's own address: it names the issue's own key, which the root's words write. */
const STEP = buildDispatchReference({
  block: { id: "t1" },
  key: KEY,
  kind: "artifact",
  slug: SPEC_SLUG,
});

/** The step's words, which hold the words filter's `lanterns`. */
const STEP_WORDS = "Hang the lanterns first.";

/** A step of the spec (`STEP`), which the Plan view counts: the tree read answers it with its
 *  words, as it answers every block's, and Plan's view read answers it as a node its query took
 *  (`role: "query"`), which is what that view counts. */
const STEP_NODE: TreeAnswerNode = {
  ...specBlock("t1", "plan_task", 2, STEP_WORDS),
  role: "query",
};

/** The tree read's answer for the fixtures' issue: the issue, `blocks` of the spec, and each of
 *  `comments` under the comment it replies to, else under the issue. The outline draws its rows
 *  from it, the spec's blocks and the turns alike. */
function treeOf(comments: readonly Comment[], blocks: readonly TreeAnswerNode[]): TreeAnswer {
  return treeAnswer([
    treeNode(KEY, "issue", null),
    ...blocks,
    ...comments.map((comment) => commentNode(comment)),
  ]);
}

/** The counts once every read has answered: two statements and no decisions, steps or checks.
 *  Conversation and Graph draw no count. */
const ANSWERED_COUNTS: Readonly<Record<Filter, string>> = {
  decisions: "0",
  plan: "0",
  spec: "2",
  verification: "0",
};

/** The row's text with each control's name alone, which is all it draws with no signals. */
const NAMES_ALONE = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]).join("");

/** Answers every read the row reaches: the tree's five reads, the issue's tree read, the reader
 *  and the names. A case changes the answer of the read it holds out or fails. */
function answerReads() {
  return {
    asks: spyOn(api, "listIssueAskThreads").mockResolvedValue([] as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
    tree: spyOn(api, "getIssueTree").mockResolvedValue(treeOf(TWO_THREADS, STATEMENTS)),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

/** The view row of the fixtures' issue at `path`, its own address unless given, under the page's
 *  providers, and under the view reads a load of Conversation sends with it, as the stage sends
 *  them (`ViewReadProvider`): Plan's among them, which holds the plan's tasks. Each case draws it
 *  at 1440 px (`DESKTOP_WIDTH`), from 1280 px up, where the row is the row of five. */
function renderViewRow(client: QueryClient, path = presetPath(KEY, "conversation")) {
  const issue = issueDetails();
  const route = { key: issue.key, kind: "issue" } as const;
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProvidersSlot issue={issue} route={route}>
            <ViewReadProvider issue={issue} preset="conversation">
              <ViewRowSlot issue={issue} route={route} />
            </ViewReadProvider>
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

// The outline read holds no plan task, so under Conversation the plan's tasks are Plan's view
// read's, which the load sends with the page. While it is out Plan's control draws no count,
// since the outline would count none of the tasks the plan holds, and no other control waits on
// it; once it answers, Plan counts the plan's tasks.
test("the view row's Plan control draws no count while Plan's view read is out, and the plan's tasks once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  const plan = Promise.withResolvers<TreeAnswer>();
  reads.tree.mockImplementation(async (_key, query) =>
    query?.view === "plan" ? plan.promise : treeOf(TWO_THREADS, STATEMENTS)
  );
  const view = renderViewRow(client);
  try {
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "the other filters did not draw their counts, or Plan drew one, with its view read out"
      ).toEqual({ decisions: "0", spec: "2", verification: "0" })
    );
    expect(
      client.isFetching({ queryKey: viewQuery(KEY, "plan").queryKey }),
      "Plan's view read is not out"
    ).toBe(1);

    await act(async () => plan.resolve(treeOf(TWO_THREADS, [...STATEMENTS, STEP_NODE])));
    await waitFor(() =>
      expect(
        drawnCounts(view.container),
        "Plan did not count the plan's task once its view read had answered"
      ).toEqual({ ...ANSWERED_COUNTS, plan: "1" })
    );
  } finally {
    view.unmount();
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

// Under a words filter a plan task's or a callout's words came from the names read alone, so
// until that read answered Plan matched none of the issue's steps and drew 0 as its count, which a
// names read that failed left for good. Under one the row draws no count, unit word or flag until
// the names are held, and the real counts once they are.
// The tree read now answers the step with its words; the names read is not given its address,
// and names the issue's own key, which the root's words write.
test("under a words filter the view row draws no count while the names read is out, and the real counts once it has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // The spec holds a step too.
  reads.tree.mockResolvedValue(treeOf(TWO_THREADS, [...STATEMENTS, STEP_NODE]));
  // The names read, held out until the case answers it with the step's words.
  const names = Promise.withResolvers<{ targets: ReferenceTarget[] }>();
  reads.names.mockReturnValue(names.promise as never);
  const view = renderViewRow(client, `${presetPath(KEY, "conversation")}?q=lanterns`);
  try {
    // The names are read once every other read of the tree has answered.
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

// The names read is read under the set of addresses the tree holds, so a read that brings a node
// whose words cite a new address reads the names again, of a new set. The names in hand stand
// while that read is out, as the last answer the names read gave, so under a words filter the
// row keeps drawing its counts meanwhile, and counts the node that read brought.
test("under a words filter the view row keeps drawing its counts while the names read of a new set of addresses is out", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  reads.tree.mockResolvedValue(treeOf(TWO_THREADS, [...STATEMENTS, STEP_NODE]));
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

// The names read is always made: the root's words write the issue's own key, which is an address
// it names. So under a words filter an issue with no block, comment or other node draws no count
// while that read is out, and its counts once it has answered.
test("under a words filter the view row of an issue that holds no node draws no count until the names read of its own key has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const reads = answerReads();
  // No document holds a block and nobody has commented: the tree is the issue alone.
  reads.tree.mockResolvedValue(treeOf([], []));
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

/** The Outline control the row draws below 1024 px: the one control of the row that opens a
 *  dialog, the Outline sheet (`contents-frame.tsx`). */
const OUTLINE_CONTROL = 'button[aria-haspopup="dialog"]';

/** The view row of the fixtures' issue at `preset`'s own address, under the page's providers,
 *  with the route the page reads from that address: the issue's in Conversation and the view's
 *  own in every other, where `renderViewRow` hands the row the issue's route at every address. */
function renderRowAt(client: QueryClient, preset: Preset) {
  const issue = issueDetails();
  const route =
    preset === "conversation"
      ? ({ key: issue.key, kind: "issue" } as const)
      : ({ key: issue.key, kind: preset } as const);
  return render(
    <MemoryRouter initialEntries={[presetPath(KEY, preset)]}>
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

// R13: below 1024 px the row draws the Outline control in Conversation, in each filter and in
// Graph, and it opens the Contents list as a sheet, which holds the list's entries and not the
// three sentences, since there the view draws them above its first row. From 1024 px up the pane
// stands beside each of those views and the row draws no Outline control.
test("below 1024 px the view row draws the Outline control in Conversation, each filter and Graph, and its sheet draws the Contents list", async () => {
  const user = userEvent.setup();
  for (const width of [viewport.PHONE_WIDTH, DESKTOP_WIDTH]) {
    const restoreMatchMedia = stubViewport(width);
    const reads = answerReads();
    try {
      for (const preset of PRESET_ORDER) {
        const where = `with ${PRESET_NAMES[preset]} on at ${width} px`;
        const client = newClient();
        const view = renderRowAt(client, preset);
        try {
          const control = view.container.querySelector<HTMLElement>(OUTLINE_CONTROL);
          if (width === DESKTOP_WIDTH) {
            expect(control, `the row draws the Outline control ${where}`).toBeNull();
            continue;
          }
          expect(control, `the row draws no Outline control ${where}`).not.toBeNull();
          await user.click(control as HTMLElement);
          const sheet = () => document.querySelector('[data-testid="issue-outline-sheet"]');
          await waitFor(() =>
            expect(
              sheet()?.querySelectorAll('[role="tree"] [data-contents-entry]').length,
              `the Outline sheet does not list the reader's two threads ${where}`
            ).toBe(2)
          );
          expect(
            sheet()?.querySelector('[data-testid="issue-three-things"]'),
            `the Outline sheet draws the three sentences ${where}`
          ).toBeNull();
        } finally {
          view.unmount();
          client.clear();
        }
      }
    } finally {
      restoreMatchMedia();
      for (const spy of Object.values(reads)) spy.mockRestore();
    }
  }
});

/** The issue's own node as a filter loaded cold with no outline read draws it: no node under it,
 *  and beside it the Spec view answer `spec` where one is held. */
function coldRoot(spec?: TreeAnswer): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id: KEY,
    question: false,
    replaced: false,
    text: KEY,
    transcluded: false,
    type: "issue",
    waiting: false,
    ...(spec === undefined ? {} : { views: { spec } }),
  };
}

// R4 and R13: Spec loaded cold below 1024 px sends its view read and no outline read, so the
// outline's reads never all hold; its count is its view answer's own statements, and it draws
// that count once the answer is held, as no other control draws one.
test("a filter loaded cold with no outline read draws its own count from its view answer, and no other control a count", () => {
  const spec = treeAnswer([
    treeNode(KEY, "issue", null),
    ...["r1", "r2"].map((id, position) =>
      treeNode(id, "requirement", KEY, {
        document: { artifact_id: SPEC_DOCUMENT.id, position, slug: SPEC_SLUG },
        role: "query",
      })
    ),
  ]);
  const cold = {
    decisionsRoot: coldRoot(),
    filter: "",
    namesHeld: true,
    readsHeld: false,
    viewer: "alice",
  } as const;
  expect(
    viewRowSignals({ ...cold, preset: "spec", root: coldRoot(spec) }),
    "Spec loaded cold does not count its view answer's statements"
  ).toEqual({
    decisions: undefined,
    plan: undefined,
    spec: { count: 2 },
    verification: undefined,
  });
  expect(
    viewRowSignals({ ...cold, preset: "spec", root: coldRoot() }),
    "Spec loaded cold draws a count before its view answer is held"
  ).toBeUndefined();
  expect(
    viewRowSignals({ ...cold, preset: "conversation", root: coldRoot(spec) }),
    "Conversation draws a count with the outline's reads out"
  ).toBeUndefined();
});

/** Two decisions of the spec as the decisions read answers them, each waiting for review and tied
 *  to the statement `s1`, which places both in the Decisions view's review list. */
const TIED: readonly MadeDecision[] = ["older", "newer"].map((block) =>
  decision(block, { links: [shaped(specRef("s1"))] })
);

/** The coverage read of the statement `s1` alone, which places a decision tied to it in the review
 *  list before the statement's page lands, as the header's count reads it (decision 579). */
const S1_COVERAGE: IssueCoverage = {
  gaps: [],
  has_plan: false,
  issue: KEY,
  requirements: [
    {
      block_id: "s1",
      checks: 0,
      gaps: [],
      plan_tasks: 0,
      ref: specRef("s1"),
      text: "The statement.",
    },
  ],
  spec_artifact_id: SPEC_DOCUMENT.id,
};

/** Conversation's first page of an issue that has converted: the reader's two threads, and a
 *  next page named (`cursor`), which holds the statement and both decisions (`TIED_PAGE`); no
 *  older comment page is left. */
const CONVERTED_FIRST: TreeAnswer = {
  ...treeOf(TWO_THREADS, []),
  comments_before: null,
  converted: true,
  cursor: "page-2",
};

/** Conversation's next page of that issue, its last: the statement `s1` and each decision of
 *  `TIED` as its own node, at its place in the spec. */
const TIED_PAGE: TreeAnswer = treeAnswer(
  [
    specBlock("s1", "requirement", 0, "The statement."),
    ...TIED.map((made, at) =>
      treeNode(made.block_id, "decision", KEY, {
        decision: made,
        ...inDocument(SPEC_DOCUMENT, at + 1),
        text: made.text,
      })
    ),
  ],
  [],
  { converted: true }
);

/** Answers every read the view row and the Decisions view reach (`stubReads`): the decisions read
 *  with `decisions`, the coverage with `S1_COVERAGE`, Conversation's read with `CONVERTED_FIRST`
 *  and its next page with `next`, and each view of it and each older comment page never. Hands
 *  back the spies to restore, and how many next pages were asked for. */
function answerConvertedReads(
  decisions: Promise<IssueDecisions>,
  next: Promise<TreeAnswer>
): { readonly nextPages: () => number; readonly stubs: readonly { mockRestore(): void }[] } {
  const stubs = stubReads();
  spyOn(api, "getIssueDecisions").mockReturnValue(decisions);
  spyOn(api, "getIssueCoverage").mockResolvedValue(S1_COVERAGE);
  const tree = spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
    if (query.view !== undefined || query.comments_before !== undefined) {
      return Promise.withResolvers<never>().promise;
    }
    return query.cursor === undefined ? CONVERTED_FIRST : next;
  });
  return {
    nextPages: () => tree.mock.calls.filter(([, query]) => query?.cursor !== undefined).length,
    stubs,
  };
}

/** The view row over the stage of the fixtures' issue at Decisions' own address, under the page's
 *  providers as the page draws them (`IssueOutlinePage.tsx`): the row's Decisions control and the
 *  Decisions view's list, drawn from one page's reads. */
function renderRowOverDecisions(client: QueryClient) {
  const issue = issueDetails();
  const route = { key: issue.key, kind: "decisions" } as const;
  return render(
    <MemoryRouter initialEntries={[presetPath(KEY, "decisions")]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <ViewRowSlot issue={issue} route={route} />
          <StageSlot issue={issue} route={route} />
        </ProvidersSlot>
      </AppProviders>
    </MemoryRouter>
  );
}

/** The count the Decisions control draws, its "+" included; undefined while it draws none. */
function decisionsCount(container: HTMLElement): string | undefined {
  return container.querySelector('[data-preset-count="decisions"]')?.textContent ?? undefined;
}

/** The node of each entry the Decisions view's list draws, in the order it draws them. */
function listedEntries(container: HTMLElement): string[] {
  return [...container.querySelectorAll<HTMLElement>("[data-decisions-body] [data-node-row]")].map(
    (row) => row.dataset.nodeId ?? ""
  );
}

/** Each count the Decisions control draws, from its first, each once until it changes, recorded
 *  until `disconnect`. */
function recordDecisionsCounts(container: HTMLElement): {
  readonly disconnect: () => void;
  readonly drawn: readonly string[];
} {
  const drawn: string[] = [];
  const watch = new MutationObserver(() => {
    const now = decisionsCount(container);
    if (now !== undefined && drawn.at(-1) !== now) drawn.push(now);
  });
  watch.observe(container, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  return { disconnect: () => watch.disconnect(), drawn };
}

// Decision 619 (5): on an issue that has converted, while Conversation's read names a next page,
// the Decisions view drafts each decision at once, and the outline leaves one whose node stands on
// that page to it. The Decisions control counts the tree the Decisions view draws: at its first
// drawing its count is the number of entries the list draws, both decisions among them, with no
// "+", since that tree holds every decision the decisions read lists and no page left can add an
// entry (`TreeNode.decisionsHeld`); and the count stays as it was when that page lands.
test("on a converted issue whose tree read holds back its next page, the Decisions control counts the entries the Decisions list draws, with no +, and keeps that count when the page lands", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const next = Promise.withResolvers<TreeAnswer>();
  const reads = answerConvertedReads(Promise.resolve(decisionsRead(TIED)), next.promise);
  const view = renderRowOverDecisions(client);
  const counts = recordDecisionsCounts(view.container);
  try {
    await waitFor(() => expect(reads.nextPages(), "the next page was not read").toBe(1));
    await waitFor(() =>
      expect(decisionsCount(view.container), "the Decisions control drew no count").toBeDefined()
    );
    const listed = listedEntries(view.container);
    expect([...listed].sort(), "the Decisions list does not draw both decisions").toEqual([
      decisionNode("newer").id,
      decisionNode("older").id,
    ]);
    expect(
      decisionsCount(view.container),
      "at its first drawing the Decisions control does not count the entries its list draws, with no +"
    ).toBe(String(listed.length));

    await act(async () => next.resolve(TIED_PAGE));
    await waitFor(() =>
      expect(
        client
          .getQueryData<TreeAnswer>(outlineQuery(KEY, "conversation").queryKey)
          ?.nodes?.some((node) => node.block_id === "s1"),
        "the next page was not merged"
      ).toBe(true)
    );
    await waitInAct(20);
    expect(listedEntries(view.container), "the list once the next page landed").toHaveLength(2);
    expect(
      decisionsCount(view.container),
      "the Decisions control's count once the next page landed"
    ).toBe("2");
    expect(counts.drawn, "the Decisions control drew another count once drawn").toEqual(["2"]);
  } finally {
    counts.disconnect();
    view.unmount();
    restoreMatchMedia();
    for (const stub of reads.stubs) stub.mockRestore();
  }
});

// The Decisions count names no "+" only once the tree the Decisions view draws holds every
// decision. While the decisions read has not answered, that tree holds none of its decisions and
// cannot be known to hold them all: the row draws no count, as it draws none while any read the
// tree is built from is out, and the signal that tree gives is the one the outline's gave, "+"
// included. Once that read answers, the next page still out, the count is the list's, with no "+".
test("while the decisions read has not answered, the Decisions control draws what it drew before, and its count with no + once that read has answered", async () => {
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const client = newClient();
  const decisions = Promise.withResolvers<IssueDecisions>();
  const reads = answerConvertedReads(decisions.promise, Promise.withResolvers<never>().promise);
  const view = renderRowOverDecisions(client);
  try {
    await waitFor(() =>
      expect(
        [
          outlineQuery(KEY, "conversation").queryKey,
          issueCoverageQuery(KEY).queryKey,
          issueResultsQuery(KEY).queryKey,
          issueAskThreadsQuery(KEY).queryKey,
          issueMessagesQuery(KEY).queryKey,
          whoAmIQuery().queryKey,
        ].every((key) => client.getQueryData(key) !== undefined),
        "a read the tree is built from, other than the decisions read, has not answered"
      ).toBe(true)
    );
    expect(
      client.isFetching({ queryKey: ["decisions", KEY] }),
      "the decisions read is not out"
    ).toBe(1);
    expect(drawnCounts(view.container), "the row drew a count with the decisions read out").toEqual(
      {}
    );
    // The signal of the tree the Decisions view draws before that read answers, beside the one
    // the outline's tree gave the Decisions control before this count read that view's tree.
    const unread = { issue: issueDetails(), tree: CONVERTED_FIRST };
    const outline = buildIssueTree(unread);
    expect(
      filterSignals(outline, "", buildIssueTree(unread, true)).decisions,
      "with the decisions read out, the Decisions signal is not the one the outline's tree gave"
    ).toEqual(filterSignals(outline, "").decisions);
    expect(filterSignals(outline, "").decisions).toEqual({ count: 0, more: true });

    await act(async () => decisions.resolve(decisionsRead(TIED)));
    await waitFor(() =>
      expect(
        decisionsCount(view.container),
        "once the decisions read answered, the Decisions control does not count both decisions with no +"
      ).toBe("2")
    );
    expect(listedEntries(view.container), "the list once the decisions read answered").toHaveLength(
      2
    );
    expect(reads.nextPages(), "the next page was not read").toBe(1);
  } finally {
    view.unmount();
    restoreMatchMedia();
    for (const stub of reads.stubs) stub.mockRestore();
  }
});
