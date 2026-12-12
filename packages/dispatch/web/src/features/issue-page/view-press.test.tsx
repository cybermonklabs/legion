import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { frameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { artifactBlocksQuery, issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { ArtifactBlock, IssueAskRow, IssueDetails } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import { issueAsk } from "../inbox/inbox-fixture";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import {
  decisionsRead,
  entryOf,
  issueDetails,
  personDecision,
  SPEC_DOCUMENT,
} from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import * as issueTree from "./issue-tree";
import { readComment, waitInAct } from "./outline-fixtures";
import { useOutlineReads } from "./outline-reads";
import { useAskOutline, useFocusBranch } from "./outline-request";
import { PRESET_NAMES, type Preset } from "./page-words";
import { FollowingReaderActsProvider } from "./reader-acts";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";
import { issueCommentsQuery } from "./useIssueTree";
import { type ReadsAddress, useViewPress } from "./view-reads";
import { sentTreeReads, spyTreeReads, viewOf } from "./view-reads-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
  for (const to of ["conversation", "decisions"] as const) {
    for (const state of [
      "empty",
      "question",
      "answered",
      "folded",
      "opening",
      "nonhuman",
    ] as const) {
      test(`${to} prefetches owner replies only for a person's mounted thread mark (${state}, ${width}px)`, async () => {
        const restoreViewport = stubViewport(width);
        const reading = state === "folded" || state === "opening";
        const issue = reading
          ? issueDetails()
          : { ...issueDetails(), artifacts: [], primary_artifact_id: "" };
        const answered = state !== "empty" && state !== "question";
        const ask: issueTree.TreeAsk = {
          ...issueAsk({
            created_at: "2026-11-05T02:00:00Z",
            issue_key: issue.key,
            kind: "question",
            state: answered ? "answered" : "open",
          }),
          answer: answered
            ? { at: "2026-11-10T12:00:00Z", selected: [], text: "Keep it.", user: "alice" }
            : null,
        };
        const reads = spyTreeReads({
          asks: state === "empty" ? [] : [ask],
          comments: state === "folded" ? [readComment("preceding-comment", 1)] : [],
        });
        const marks = spyOn(api, "getIssueEventMarks").mockResolvedValue([]);
        // The press reads the names of the view's drawn rows too, once its reads have answered.
        const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
        const replies = spyOn(api, "listMyReplies").mockResolvedValue({
          as_of: "2026-11-10T12:00:00Z",
          limit: 200,
          offset: 0,
          rows: [],
          total: 0,
        });
        const client = new QueryClient({
          defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
        });
        client.setQueryData(["whoami"], {
          kind: state === "nonhuman" ? "session" : "user",
          login: "alice",
        });
        // The answer is the thread's newest write. Its agent reading makes the ask a
        // folded branch, but is not itself a reply or a thread mark.
        client.setQueryData(issueDecisionsOutlineQuery(issue.key, true).queryKey, {
          entries: reading
            ? [
                {
                  ...entryOf(personDecision(ask.id)),
                  readings: [
                    {
                      artifact_id: SPEC_DOCUMENT.id,
                      authored_by: ask.author,
                      block_id: "agent-reading",
                      node: { id: `${SPEC_DOCUMENT.ref_key}#agent-reading`, kind: "block" },
                      text: "The agent's reading.",
                    },
                  ],
                },
              ]
            : [],
        });
        if (reading) {
          client.setQueryData(artifactBlocksQuery(SPEC_DOCUMENT.id).queryKey, [
            {
              attributes: [],
              from: 0,
              id: "agent-reading",
              references: { asks: 0, comments: 0 },
              to: 1,
              token: "agent-reading",
              type: "reading",
            },
          ]);
        }
        const hook = renderHook(() => useViewPress(issue), {
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        });
        try {
          await act(async () => {
            hook.result.current(to);
            expect(marks.mock.calls).toEqual(
              to === "conversation" ? [[issue.key, { limit: 1, order: "desc" }]] : []
            );
          });
          await waitFor(() => expect(client.isFetching()).toBe(0));
          expect(replies.mock.calls).toEqual(
            state === "answered" ||
              state === "opening" ||
              (state === "folded" && to === "decisions")
              ? [[{ issue: issue.key, limit: 200 }]]
              : []
          );
        } finally {
          hook.unmount();
          client.clear();
          reads.restore();
          marks.mockRestore();
          names.mockRestore();
          replies.mockRestore();
          restoreViewport();
        }
      });
    }
  }
}

for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
  for (const marked of ["inside", "outside"] as const) {
    test(`a Conversation press keeps Focus branch and reads replies only for marks inside it (${marked}, ${width}px)`, async () => {
      const restoreViewport = stubViewport(width);
      const issue = { ...issueDetails(), artifacts: [], primary_artifact_id: "" };
      const quiet = readComment("retained-branch", 1);
      const ask: IssueAskRow = {
        ...issueAsk({ issue_key: issue.key, kind: "question", state: "answered" }),
        answer: {
          at: "2026-11-10T12:00:00Z",
          selected: [],
          text: "Keep it.",
          user: "alice",
        },
      };
      const reads = spyTreeReads({ comments: [quiet] });
      const marks = spyOn(api, "getIssueEventMarks").mockResolvedValue([]);
      const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
      const replies = spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-11-10T12:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      client.setQueryData(["whoami"], { kind: "user", login: "alice" });

      function FocusBranch(): ReactNode {
        const [on, setOn] = useFocusBranch();
        const request = useAskOutline();
        return (
          <button
            aria-pressed={on}
            onClick={() => {
              setOn(true);
              request(quiet.id, true);
            }}
            type="button"
          >
            Focus retained branch
          </button>
        );
      }

      function Page(): ReactNode {
        const route = parseIssuePath(useLocation().pathname) ?? { key: issue.key, kind: "issue" };
        return (
          <ProvidersSlot issue={issue} route={route}>
            <FocusBranch />
            <ViewRowSlot issue={issue} route={route} />
            {route.kind === "conversation" ? <StageSlot issue={issue} route={route} /> : null}
          </ProvidersSlot>
        );
      }

      const view = render(
        <MemoryRouter initialEntries={[presetPath(issue.key, "conversation")]}>
          <QueryClientProvider client={client}>
            <KeymapProvider>
              <FollowingReaderActsProvider>
                <Page />
              </FollowingReaderActsProvider>
            </KeymapProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      const user = userEvent.setup();
      const chooseView = async (preset: Preset): Promise<void> => {
        if (width === PHONE_WIDTH) {
          await user.click(view.getByRole("button", { name: /^(Conversation|Plan)\b/ }));
          const choice = view.getByRole("radio", {
            name: new RegExp(`^${PRESET_NAMES[preset]}\\b`),
          });
          await user.click(choice.closest("label") ?? choice);
        } else {
          await user.click(view.getByRole("button", { name: PRESET_NAMES[preset] }));
        }
      };
      try {
        await view.findByText(quiet.body);
        await waitFor(() => expect(client.isFetching()).toBe(0));
        await user.click(view.getByRole("button", { name: "Focus retained branch" }));
        await waitFor(() =>
          expect(view.container.querySelector(`[data-crumb="${issue.key}"]`)).not.toBeNull()
        );
        await chooseView("plan");
        await waitFor(() => expect(view.queryByRole("tree", { name: "Issue tree" })).toBeNull());
        // New conversation content arrives while another view is drawn. Focus branch stays
        // on the comment selected before the view press, not on the new marked thread.
        act(() => {
          if (marked === "inside") {
            client.setQueryData(issueCommentsQuery(issue.key).queryKey, [
              quiet,
              readComment("inside-reply", 2, quiet.id),
            ]);
          } else {
            client.setQueryData(issueAsksQuery(issue.key).queryKey, [ask]);
          }
        });
        await chooseView("conversation");
        await view.findByRole("tree", { name: "Issue tree" });
        await waitFor(() => expect(client.isFetching()).toBe(0));
        expect(view.getByRole("button", { name: "Focus retained branch" })).toHaveAttribute(
          "aria-pressed",
          "true"
        );
        expect(view.container.querySelector(`[data-crumb="${issue.key}"]`)).not.toBeNull();
        expect(view.queryByText(ask.question)).toBeNull();
        if (marked === "inside") {
          expect(view.getByText("The words of inside-reply.")).toBeInTheDocument();
          expect(view.container.querySelector(`[data-thread-read="${quiet.id}"]`)).not.toBeNull();
        } else {
          expect(view.container.querySelector("[data-thread-read]")).toBeNull();
        }
        expect(
          replies.mock.calls.filter(
            ([options]) => options?.issue === issue.key && options.limit === 200
          )
        ).toEqual(marked === "inside" ? [[{ issue: issue.key, limit: 200 }]] : []);
      } finally {
        view.unmount();
        client.clear();
        reads.restore();
        marks.mockRestore();
        names.mockRestore();
        replies.mockRestore();
        restoreViewport();
      }
    });
  }
}

/** The spec's blocks the names cases read: a requirement, which Spec draws, and a plan task,
 *  which Plan draws, so the two views ask the names of different sets of addresses. */
const NAMED_BLOCKS: ArtifactBlock[] = [
  {
    attributes: [],
    from: 0,
    id: "r1",
    references: { asks: 0, comments: 0 },
    to: 1,
    token: "r1",
    type: "requirement",
  },
  {
    attributes: [],
    from: 1,
    id: "t1",
    references: { asks: 0, comments: 0 },
    to: 2,
    token: "t1",
    type: "plan_task",
  },
];

/** A client as the names cases take one, no read tried again and none read again by its age,
 *  holding what the page's first load read before a press where `loaded`: the reader, no
 *  decision, and the spec's blocks (`NAMED_BLOCKS`). */
function pressClient(issue: IssueDetails, loaded: boolean): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (loaded) {
    client.setQueryData(["whoami"], { kind: "user", login: "alice" });
    client.setQueryData(issueDecisionsOutlineQuery(issue.key, true).queryKey, { entries: [] });
    client.setQueryData(artifactBlocksQuery(SPEC_DOCUMENT.id).queryKey, NAMED_BLOCKS);
  }
  return client;
}

/** The press of a view as the view row's handler makes it (`useViewPress`), over `client`, with
 *  no tree drawn: a read sent while only this is drawn is the press's own. */
function renderPress(client: QueryClient, issue: IssueDetails) {
  return renderHook(() => useViewPress(issue), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

/** The tree of `preset`'s own address, which a press goes to, as the view it turns on mounts it
 *  (`useOutlineReads`), over `client` and under what the app provides above the page. */
function mountTree(client: QueryClient, issue: IssueDetails, preset: Preset) {
  const address: ReadsAddress = { filter: "", item: undefined, preset, target: undefined };
  return renderHook(() => useOutlineReads(issue, address), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <AppProviders client={client}>{children}</AppProviders>
      </MemoryRouter>
    ),
  });
}

// The act table's press on a view: the names read the view's tree asks for once every read it
// waits on has answered is a read that needs the press's answers, so it goes out from the press
// itself as those answers land, before the view is drawn, and under the key the tree then reads
// it by, so the tree that mounts sends none.
for (const to of ["spec", "conversation"] as const) {
  test(`a press of ${to} sends its tree's names read once its reads answer, under the key the tree it turns on reads`, async () => {
    const issue = issueDetails();
    const client = pressClient(issue, true);
    const reads = spyTreeReads();
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const marks = spyOn(api, "getIssueEventMarks").mockResolvedValue([]);
    const press = renderPress(client, issue);
    const drawn: (() => void)[] = [press.unmount];
    try {
      await act(async () => press.result.current(to));
      await waitFor(() =>
        expect(names, `the press of ${to} sent no names read`).toHaveBeenCalledTimes(1)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const asked = names.mock.calls[0]?.[0];
      expect(asked, `the press of ${to} asked no name of the issue's own key`).toContain(
        buildDispatchReference({ key: issue.key, kind: "issue" })
      );
      const tree = mountTree(client, issue, to);
      drawn.push(tree.unmount);
      await waitFor(() =>
        expect(tree.result.current.namesHeld, `the ${to} tree never held its names`).toBe(true)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(
        names.mock.calls,
        `the ${to} tree read its names again: the press asked for another set or another option`
      ).toEqual([[asked, { cited: "include" }]]);
    } finally {
      for (const unmount of drawn) unmount();
      client.clear();
      reads.restore();
      names.mockRestore();
      marks.mockRestore();
    }
  });
}

// A press a newer press replaced before its reads answered sends no read their answers would
// call for: only the newer press's names are read. Spec's set is not Plan's, which Spec's own
// tree, mounted after, shows by reading its names itself.
test("a press that a newer press replaced before its reads answered sends no names read", async () => {
  const issue = issueDetails();
  const client = pressClient(issue, true);
  const reads = spyTreeReads();
  // Spec's whole asks, held out until Plan's press has read its names.
  const asks = Promise.withResolvers<IssueAskRow[]>();
  reads.asks.mockReturnValue(asks.promise as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const press = renderPress(client, issue);
  const drawn: (() => void)[] = [press.unmount];
  try {
    await act(async () => press.result.current("spec"));
    await act(async () => press.result.current("plan"));
    await waitFor(() => expect(names, "Plan's press read no names").toHaveBeenCalledTimes(1));
    const planNames = names.mock.calls[0]?.[0];
    await act(async () => asks.resolve([]));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await waitInAct(20);
    expect(names.mock.calls, "the replaced press read its names").toEqual([
      [planNames, { cited: "include" }],
    ]);
    const tree = mountTree(client, issue, "spec");
    drawn.push(tree.unmount);
    await waitFor(() => expect(tree.result.current.namesHeld).toBe(true));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(names, "Spec's tree read no names of its own").toHaveBeenCalledTimes(2);
    expect(names.mock.calls[1]?.[0], "Spec's tree named Plan's set").not.toEqual(planNames);
  } finally {
    for (const unmount of drawn) unmount();
    client.clear();
    reads.restore();
    names.mockRestore();
  }
});

// The first load's reads the tree waits on before it asks for its names - the decisions, the
// reader and the documents' blocks - can still be out at a press. The press waits for them as the
// tree does, sends the read their answers call for (the comments of the document the decisions
// name, which Spec reads), and reads the names once every one of them has answered, under the
// key the tree then reads.
test("a press while the first load's reads are out reads its names once those have answered, after the comments the decisions name", async () => {
  const issue = issueDetails();
  const client = pressClient(issue, false);
  const reads = spyTreeReads();
  const decisions = Promise.withResolvers<never>();
  reads.decisions.mockReturnValue(decisions.promise);
  const blocks = Promise.withResolvers<never>();
  const blocksRead = spyOn(api, "getArtifactBlocks").mockReturnValue(blocks.promise);
  const who = Promise.withResolvers<never>();
  const whoRead = spyOn(api, "whoAmI").mockReturnValue(who.promise);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  // The first load's reads of the decisions, the spec's blocks and the reader, out as the press
  // comes.
  void client.prefetchQuery({ ...issueDecisionsOutlineQuery(issue.key, true), ...EVENT_FRESH });
  void client.prefetchQuery({ ...artifactBlocksQuery(SPEC_DOCUMENT.id), ...EVENT_FRESH });
  void client.prefetchQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const press = renderPress(client, issue);
  const drawn: (() => void)[] = [press.unmount];
  try {
    await act(async () => press.result.current("spec"));
    await waitInAct(20);
    expect(sentTreeReads(reads), "the press did not send Spec's reads").toEqual([
      "asks",
      "coverage?words=none",
      "results?results=standing&check_words=none",
    ]);
    expect(names, "the names were read with the first load's reads out").not.toHaveBeenCalled();
    await act(async () => decisions.resolve(decisionsRead([decision("d1")]) as never));
    // The decisions name the spec as the document a Change of the decision is anchored in, whose
    // comments Spec reads: the press sends that read once they answer.
    await waitFor(() =>
      expect(
        sentTreeReads(reads),
        "the press did not read the comments the decisions name"
      ).toContain("comments?artifact=artifact-spec")
    );
    await act(async () => who.resolve({ kind: "user", login: "alice" } as never));
    await waitInAct(20);
    expect(names, "the names were read with the spec's blocks out").not.toHaveBeenCalled();
    await act(async () => blocks.resolve(NAMED_BLOCKS as never));
    await waitFor(() =>
      expect(names, "the press read no names once its reads answered").toHaveBeenCalledTimes(1)
    );
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const asked = names.mock.calls[0]?.[0];
    const tree = mountTree(client, issue, "spec");
    drawn.push(tree.unmount);
    await waitFor(() => expect(tree.result.current.namesHeld).toBe(true));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(
      names.mock.calls,
      "Spec's tree read its names again: the press asked for another set"
    ).toEqual([[asked, { cited: "include" }]]);
    expect(sentTreeReads(reads), "Spec's tree read again what the press had read").toEqual([
      "asks",
      "comments?artifact=artifact-spec",
      "coverage?words=none",
      "results?results=standing&check_words=none",
    ]);
    expect(reads.decisions, "the decisions were read twice").toHaveBeenCalledTimes(1);
    expect(blocksRead, "the spec's blocks were read twice").toHaveBeenCalledTimes(1);
    expect(whoRead, "the reader was read twice").toHaveBeenCalledTimes(1);
  } finally {
    for (const unmount of drawn) unmount();
    client.clear();
    reads.restore();
    blocksRead.mockRestore();
    whoRead.mockRestore();
    names.mockRestore();
  }
});

// A press that finds every read its view's tree waits on answered builds that tree once the
// components have had their turn with the press (`afterComponents`), not in the press's own task,
// where it would hold back the paint of the press's acknowledgment. Nothing is built and no names
// read sent while that task runs; a frame and a task later the names read the cache lacks goes out
// once, before the view is drawn, under the key the view's tree then reads.
test("a press whose reads the cache holds builds no tree in its own task, and reads its names a frame later", async () => {
  const issue = issueDetails();
  const client = pressClient(issue, true);
  const reads = spyTreeReads();
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  // Spec's own reads, answered before the press, as a view drawn earlier leaves them.
  const spec = viewOf(issue.key, "spec");
  await client.prefetchQuery({ ...spec.asks, ...EVENT_FRESH });
  await client.prefetchQuery({ ...spec.coverage, ...EVENT_FRESH });
  await client.prefetchQuery({ ...spec.results, ...EVENT_FRESH });
  const press = renderPress(client, issue);
  const drawn: (() => void)[] = [press.unmount];
  const builds = spyOn(issueTree, "sharedIssueTree");
  try {
    act(() => press.result.current("spec"));
    // The rest of the press's task: every job it queued, each run before the next task.
    for (const _ of Array.from({ length: 50 })) await Promise.resolve();
    expect(builds, "a tree was built in the press's own task").not.toHaveBeenCalled();
    expect(names, "the names were read in the press's own task").not.toHaveBeenCalled();
    await frameAndTasks();
    await waitFor(() => expect(names, "no names read after a frame").toHaveBeenCalledTimes(1));
    expect(builds, "no tree was built after a frame").toHaveBeenCalled();
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const asked = names.mock.calls[0]?.[0];
    const tree = mountTree(client, issue, "spec");
    drawn.push(tree.unmount);
    await waitFor(() => expect(tree.result.current.namesHeld).toBe(true));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(
      names.mock.calls,
      "Spec's tree read its names again: the press asked for another set"
    ).toEqual([[asked, { cited: "include" }]]);
    expect(sentTreeReads(reads), "the press read again what the cache held").toEqual([
      "asks",
      "coverage?words=none",
      "results?results=standing&check_words=none",
    ]);
  } finally {
    builds.mockRestore();
    for (const unmount of drawn) unmount();
    client.clear();
    reads.restore();
    names.mockRestore();
  }
});
