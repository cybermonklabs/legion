import { expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { api } from "../../api/client";
import { artifactBlocksQuery, issueAsksQuery, issueCoverageQuery } from "../../api/queries";
import type { ArtifactBlock, IssueDetails, MessageRead, ReferenceTarget } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import { buildDispatchReference } from "../refs/routes";
import { askRecord } from "./composer-fixture";
import {
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_SLUG,
} from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { TWO_THREADS, waitInAct } from "./outline-fixtures";
import * as outlineReads from "./outline-reads";
import { CONTROL_LABELS, PRESET_ORDER, type Preset, STATE_LINES } from "./page-words";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { blockNodeId } from "./statement-rules";
import { nodeRowSelectorOf } from "./tree-focus";
import { nodesInOrder } from "./tree-keys";
import type { SOURCE_LINES } from "./tree-read-state";
import { issueCommentsQuery } from "./useIssueTree";
import { check, VERIFICATION_SLUG } from "./verification-filter/verification-fixtures";
import { type ReadsAddress, VIEW_READS } from "./view-reads";
import { sentTreeReads, spyTreeReads } from "./view-reads-fixtures";

/**
 * The outline's reads (`useOutlineReads`) called from two places of one page: the body, and a
 * second caller beside it, which stands in for Details' agents-only turn - a later part's caller,
 * which reads them while an address names an item beside the outline. The reads and how they are
 * kept fresh are in one place, so each read is one request shared by its key, a caller mounted
 * again reads none of them again, and both callers hold one tree. Each view reads the tree in
 * the shapes its first draw needs (`view-reads.ts`), and waits on those reads alone.
 */

// The hook as its module defines it, read before the case's spy stands in for the module's
// export, which every import of it - this file's own included - reads from then on.
const useOutlineReadsItself = outlineReads.useOutlineReads;

/** What each caller's last render of the outline's reads gave it. */
interface Held {
  body?: outlineReads.OutlineReads;
  second?: outlineReads.OutlineReads;
}

/** The address of `preset`'s own view, with no words filter and no node named. */
function viewAddress(preset: Preset): ReadsAddress {
  return { filter: "", item: undefined, preset, target: undefined };
}

/** A caller of the outline's reads beside the body, standing in for a later part's, holding
 *  what they gave it. */
function SecondCaller({
  address,
  held,
  issue,
}: {
  address: ReadsAddress;
  held: Held;
  issue: IssueDetails;
}): ReactNode {
  held.second = useOutlineReadsItself(issue, address);
  return null;
}

/** The outline's reads as the body calls them, holding what they gave it in `held`. */
function bodyReads(held: Held): typeof useOutlineReadsItself {
  return function useBodyReads(issue, address) {
    const given = useOutlineReadsItself(issue, address);
    held.body = given;
    return given;
  };
}

/** The requests Conversation's first load sends for its tree, each once: the whole asks,
 *  comments and coverage, the results with their standing fields alone, and the messages its
 *  outline draws. */
const CONVERSATION_ONCE = [
  "asks",
  "comments",
  "coverage",
  "messages?outline=true",
  "results?results=standing",
];

test("the body and a second caller of the outline's reads send each read once and hold one tree", async () => {
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: issue.key, kind: "conversation" } as const;
  // The app's client's `staleTime` (`main.tsx`), which a read that sets none of its own takes.
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const reads = spyTreeReads({ comments: TWO_THREADS, decisions: decisionsRead([]) });
  // The reader and the names, answered so that neither reaches the network.
  const others = [
    spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
  ];
  const held: Held = {};
  const body = spyOn(outlineReads, "useOutlineReads").mockImplementation(bodyReads(held));
  const draw = (second: boolean) => (
    <MemoryRouter initialEntries={[`/issues/${issue.key}/conversation`]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <BodySlot issue={issue} route={route} />
        </ProvidersSlot>
        {second ? (
          <SecondCaller address={viewAddress("conversation")} held={held} issue={issue} />
        ) : null}
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const view = render(draw(true));
    await waitFor(() => {
      expect(held.body?.readsHeld, "the body's reads were never held").toBe(true);
      expect(held.second?.readsHeld, "the second caller's reads were never held").toBe(true);
    });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    // Each read of the tree once, under its key, whichever caller sent it. The box's writer the
    // page's providers mount reads lists of its own (`outline-writer.tsx`), which are no read of
    // the tree's.
    const tree = () => sentTreeReads(reads).filter((read) => CONVERSATION_ONCE.includes(read));
    expect(tree(), "a read of the outline was sent for each of its callers").toEqual(
      CONVERSATION_ONCE
    );
    expect(reads.decisions, "the decisions were read more than once").toHaveBeenCalledTimes(1);
    const { body: bodyGave, second: secondGave } = held;
    if (bodyGave === undefined || secondGave === undefined) {
      throw new Error("a caller drew no tree");
    }
    expect(
      nodesInOrder(bodyGave.root).map((node) => node.id),
      "the body's tree holds no turn of the comments' read"
    ).toEqual(expect.arrayContaining(TWO_THREADS.map((comment) => comment.id)));
    expect(secondGave.root, "the second caller holds another tree than the body's").toEqual(
      bodyGave.root
    );

    // The second caller mounted again more than 30 s after the reads answered reads none of
    // them again: it keeps them fresh by events, as the body does.
    view.rerender(draw(false));
    setSystemTime(Date.now() + 31_000);
    view.rerender(draw(true));
    // Long enough for a read the mount started to have been sent.
    await waitInAct(50);
    expect(
      tree(),
      "the second caller mounted again past 30 s read the outline's reads again"
    ).toEqual(CONVERSATION_ONCE);
  } finally {
    setSystemTime();
    body.mockRestore();
    reads.restore();
    for (const spy of others) spy.mockRestore();
  }
});

/** The outline's reads of `issue` at `address`, alone under what the app provides above the
 *  page, holding what they gave. */
function renderReads(
  issue: IssueDetails,
  client: QueryClient,
  held: Held,
  address: ReadsAddress = viewAddress("conversation")
) {
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <SecondCaller address={address} held={held} issue={issue} />
      </AppProviders>
    </MemoryRouter>
  );
}

// The page's first focus waits until every read the rows come from has answered, so it lands
// once where no read still out draws rows above it (`IssueTree`'s opening). A read that answers
// with a failure has answered too: waiting for a read to hold data, a failed one held the first
// focus back for ever. Each read the view sends counts, and so does each document's blocks read:
// the case leaves one of each out in turn, answers the other, and then fails the one left out.
test("the outline's reads are settled once each read and each document's blocks have answered, a failure among them", async () => {
  for (const last of ["messages", "blocks"] as const) {
    const issue = issueDetails();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const messages = Promise.withResolvers<never[]>();
    const blocks = Promise.withResolvers<never>();
    const reads = spyTreeReads({ comments: TWO_THREADS, decisions: decisionsRead([]) });
    reads.messages.mockReturnValue(messages.promise as never);
    const spies = [
      spyOn(api, "getArtifactBlocks").mockImplementation(
        (id: string) => (id === "artifact-spec" ? blocks.promise : Promise.resolve([])) as never
      ),
      spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
      spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    ];
    const held: Held = {};
    try {
      const view = renderReads(issue, client, held);
      await waitFor(() => expect(api.listIssueMessages).toHaveBeenCalled());
      // The read that is not the last answers.
      if (last === "messages") blocks.resolve([] as never);
      else messages.resolve([]);
      await waitInAct(20);
      expect(held.second?.readsSettled, `settled with the ${last} read still out`).toBe(false);
      // The last fails.
      if (last === "messages") messages.reject(new Error("the messages' read failed"));
      else blocks.reject(new Error("the spec's blocks read failed"));
      await waitFor(() =>
        expect(held.second?.readsSettled, `a failed ${last} read held the reads unsettled`).toBe(
          true
        )
      );
      expect(held.second?.readsHeld, `a failed ${last} read held its answer`).toBe(false);
      view.unmount();
    } finally {
      reads.restore();
      for (const spy of spies) spy.mockRestore();
    }
  }
});

/** The requests each view's first load sends for its tree, with the document the decisions
 *  stand in being the fixtures' spec
 *  (`issueDetails`), which holds the case's one decision. */
const VIEW_SENDS: Readonly<Record<Preset, readonly string[]>> = {
  conversation: CONVERSATION_ONCE,
  dashboard: [
    "asks?words=none",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  decisions: [
    "asks",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  plan: [
    "asks?words=none",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  spec: [
    "asks",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  threads: [
    "asks?words=none",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=standing&check_words=none",
  ],
  verification: [
    "asks?words=none",
    "comments?artifact=artifact-spec",
    "coverage?words=none",
    "results?results=drawn",
  ],
};

// Each view reads the tree in the shapes its first draw needs, and its reads are held and
// settled once those have answered: a read the view never sends - the messages anywhere but on
// Conversation - holds nothing back, so no count waits for ever on it. Dashboard and Threads
// draw no row of the tree and send no names read.
test("each view sends its own reads of the tree, and its reads are held once those have answered", async () => {
  for (const preset of PRESET_ORDER) {
    const issue = issueDetails();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    // One agent's decision, a `decision` block of the spec: the document whose comments hold a
    // Change of it, which each view but Conversation reads alone.
    const reads = spyTreeReads({ decisions: decisionsRead([decision("d1")]) });
    const spies = [
      spyOn(api, "getArtifactBlocks").mockResolvedValue([] as never),
      spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
    ];
    const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
    const held: Held = {};
    try {
      const view = renderReads(issue, client, held, viewAddress(preset));
      await waitFor(() => {
        expect(held.second?.readsHeld, `${preset}'s reads were never held`).toBe(true);
        expect(held.second?.readsSettled, `${preset}'s reads never settled`).toBe(true);
        expect(held.second?.namesHeld, `${preset}'s names were never held`).toBe(true);
      });
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(sentTreeReads(reads), `${preset} sent other reads of the tree`).toEqual([
        ...VIEW_SENDS[preset],
      ]);
      expect(
        names.mock.calls.length > 0,
        `${preset} sent ${names.mock.calls.length === 0 ? "no" : "a"} names read`
      ).toBe(preset !== "dashboard" && preset !== "threads");
      view.unmount();
    } finally {
      reads.restore();
      names.mockRestore();
      for (const spy of spies) spy.mockRestore();
    }
  }
});

/** One read the outline's rows come from, as a case of the two tests below fails it: the
 *  answer its source gives, the one row that answer draws (`row`, by its node id and the words
 *  it shows), the name the names read gives that row where its words come from there (`named`),
 *  the line and words its failure draws, and the key it is read under. */
interface SourceCase {
  readonly answer: unknown;
  readonly issue: IssueDetails;
  readonly line: string;
  readonly message: string;
  readonly named?: ReferenceTarget;
  readonly query: QueryKey;
  readonly row: { readonly id: string; readonly words: string };
  readonly source: keyof typeof SOURCE_LINES | "blocks";
}

/** Answers every source read in the shape Conversation reads it (`VIEW_READS.conversation`),
 *  the case's own with its row's answer and each other one empty but the comments; a case
 *  changes only the read whose visible failure it exercises. */
function stubSourceReads(entry: SourceCase) {
  function answer<T>(source: SourceCase["source"], empty: T): T {
    return entry.source === source ? (entry.answer as T) : empty;
  }
  const { named } = entry;
  return {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue(answer("asks", []) as never),
    blocks: spyOn(api, "getArtifactBlocks").mockResolvedValue(answer("blocks", []) as never),
    comments: spyOn(api, "listComments").mockResolvedValue(
      answer("comments", TWO_THREADS) as never
    ),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue(
      answer("coverage", { requirements: [] }) as never
    ),
    decisions: spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(
      answer("decisions", decisionsRead([])) as never
    ),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue(answer("messages", []) as never),
    names: spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
      const targets = named !== undefined && refs.includes(named.ref) ? [named] : [];
      return Promise.resolve({ targets }) as never;
    }),
    results: spyOn(api, "getNarrowedIssueResults").mockResolvedValue(
      answer("results", { checks: [] }) as never
    ),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

/** The real Conversation outline and a caller beside it, as with Contents or the view row. */
function renderBodyAndReads(issue: IssueDetails, client: QueryClient, held: Held) {
  const route = { key: issue.key, kind: "conversation" } as const;
  return render(
    <MemoryRouter initialEntries={[presetPath(issue.key, "conversation")]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <BodySlot issue={issue} route={route} />
        </ProvidersSlot>
        <SecondCaller address={viewAddress("conversation")} held={held} issue={issue} />
      </AppProviders>
    </MemoryRouter>
  );
}

/** The case's row, visible with its source's words. A folded or unfocused row draws its first
 *  line, not `data-node-words`, so the words are read from the whole row. */
function expectRow(container: HTMLElement, row: SourceCase["row"]): void {
  const drawn = container.querySelector<HTMLElement>(nodeRowSelectorOf(row.id));
  if (drawn === null) throw new Error(`the Conversation outline drew no row ${row.id}`);
  expect(drawn).toBeVisible();
  expect(drawn).toHaveTextContent(row.words);
}

/** A plan task block of a document, as the blocks read answers it: its words come from the
 *  names read, by its own address. */
const TASK_BLOCK: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "t-held",
  references: { asks: 0, comments: 0 },
  to: 1,
  token: "t-held",
  type: "plan_task",
};

/** A message thread a person began, which the outline draws as a turn. */
const HELD_MESSAGE: MessageRead = {
  message: {
    author: { id: "alice", kind: "user" },
    body: "The held message.",
    broadcast_id: null,
    created_at: "2026-11-05T02:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id: "message-held",
    in_reply_to: null,
    issue_key: issueDetails().key,
    reply_block: null,
    target: null,
  },
  replies: [],
};

/** Each source's own row, words and the key Conversation reads it under, including each role a
 *  document can play. */
function sourceCases(): readonly SourceCase[] {
  const issue = issueDetails();
  const key = issue.key;
  const conversation = VIEW_READS.conversation({ changeDocuments: [], key });
  const verification = artifact("artifact-verification", VERIFICATION_SLUG);
  return [
    {
      answer: coverageRead(["r-held"]),
      issue,
      line: "coverage",
      message: STATE_LINES.coverage_unreadable,
      query: issueCoverageQuery(key).queryKey,
      row: { id: blockNodeId(SPEC_SLUG, "r-held"), words: "The page draws r-held." },
      source: "coverage",
    },
    {
      answer: decisionsRead([decision("d-held")]),
      issue,
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      query: issueDecisionsOutlineQuery(key, true).queryKey,
      row: { id: blockNodeId(SPEC_SLUG, "d-held"), words: "The decision d-held." },
      source: "decisions",
    },
    {
      answer: {
        checks: [check({ block_id: "c-held" })],
        issue: key,
        verification_artifact_id: verification.id,
      },
      issue: {
        ...issue,
        artifacts: [...(issue.artifacts ?? []), verification],
        verification_artifact_id: verification.id,
      },
      line: "results",
      message: STATE_LINES.results_unreadable,
      query: conversation.results.queryKey,
      row: { id: blockNodeId(VERIFICATION_SLUG, "c-held"), words: "The page draws c-held." },
      source: "results",
    },
    {
      answer: [askRecord("ask-held")],
      issue,
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      query: issueAsksQuery(key).queryKey,
      row: { id: "ask-held", words: "Question ask-held?" },
      source: "asks",
    },
    {
      answer: TWO_THREADS,
      issue,
      line: "comments",
      message: STATE_LINES.comments_unreadable,
      query: issueCommentsQuery(key).queryKey,
      row: { id: "head-a", words: "The words of head-a." },
      source: "comments",
    },
    {
      answer: [HELD_MESSAGE],
      issue,
      line: "messages",
      message: STATE_LINES.messages_unreadable,
      query: conversation.messages.queryKey,
      row: { id: "message-held", words: "The held message." },
      source: "messages",
    },
    ...(["spec", "plan", "verification"] as const).map((role): SourceCase => {
      const id = `artifact-${role}`;
      const slug = role === "spec" ? SPEC_SLUG : `${role}-md`;
      const words = `The ${role} holds this task.`;
      return {
        answer: [TASK_BLOCK],
        issue: {
          ...issue,
          artifacts: [artifact(id, slug, role === "spec")],
          plan_artifact_id: role === "plan" ? id : "",
          primary_artifact_id: role === "spec" ? id : "",
          verification_artifact_id: role === "verification" ? id : "",
        },
        line: `blocks:${id}`,
        message: STATE_LINES[`${role}_unreadable`],
        named: {
          gone: false,
          kind: "block",
          name: words,
          ref: buildDispatchReference({
            block: { id: TASK_BLOCK.id },
            key,
            kind: "artifact",
            slug,
          }),
        },
        query: artifactBlocksQuery(id).queryKey,
        row: { id: blockNodeId(slug, TASK_BLOCK.id), words },
        source: "blocks",
      };
    }),
  ];
}

test("each missing source draws its own failure and Retry, keeps its alert while retrying, and announces only a new failure", async () => {
  const cases = sourceCases();
  for (const entry of cases) {
    // A held read beside the failed one, whose failed refresh must leave the failed read's line.
    const besideSource = entry.source === "results" ? "coverage" : "results";
    const beside = cases.find(({ source }) => source === besideSource);
    if (beside === undefined) throw new Error(`no ${besideSource} case to refresh`);
    const sources = stubSourceReads(entry);
    const source = sources[entry.source];
    source.mockRejectedValueOnce(new Error("the first read failed"));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const held: Held = {};
    const user = userEvent.setup();
    let view: RenderResult | undefined;
    try {
      const drawn = renderBodyAndReads(entry.issue, client, held);
      view = drawn;
      await waitFor(() => expect(held.second?.readsSettled).toBe(true));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(held.second?.readsHeld, entry.line).toBe(false);
      expect(
        drawn.container.querySelector(nodeRowSelectorOf(entry.row.id)),
        `${entry.line} drew a row it never read`
      ).toBeNull();
      const alert = drawn.getByRole("alert");
      expect(alert).toHaveTextContent(entry.message);
      const line = alert.closest<HTMLElement>("[data-failed-read]");
      if (line === null) throw new Error(`${entry.line} drew no failure line`);
      const retry = within(line).getByRole("button", { name: CONTROL_LABELS.retry });
      sources[beside.source].mockRejectedValueOnce(new Error("a held source's refresh failed"));
      await act(async () => {
        await client.refetchQueries({ exact: true, queryKey: beside.query });
      });
      expect(drawn.getByRole("alert")).toBe(alert);
      const sent = Object.fromEntries(
        Object.entries(sources).map(([name, read]) => [name, read.mock.calls.length])
      );
      const again = Promise.withResolvers<never>();
      source.mockReturnValueOnce(again.promise);
      await user.click(retry);
      await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
      expect(retry).not.toBeDisabled();
      expect(drawn.getByRole("alert")).toBe(alert);
      expect(held.second?.readsSettled).toBe(false);
      await act(async () => again.reject(new Error("the second read failed")));
      await waitFor(() => expect(drawn.getByRole("alert")).not.toBe(alert));
      expect(within(line).getByRole("button", { name: CONTROL_LABELS.retry })).toBe(retry);
      expect(held.second?.readsSettled).toBe(true);
      for (const [name, read] of Object.entries(sources)) {
        if (name !== entry.source && name !== "names") {
          expect(read.mock.calls.length, `${entry.line} retried ${name} too`).toBe(sent[name]);
        }
      }
      await user.click(retry);
      await waitFor(() => expect(held.second?.readsHeld).toBe(true));
      await waitFor(() => expect(drawn.queryByRole("alert")).toBeNull());
      await waitFor(() => expectRow(drawn.container, entry.row));
    } finally {
      view?.unmount();
      for (const read of Object.values(sources)) read.mockRestore();
    }
  }
});

test("a failed refresh of every held source keeps displayed content without a failure line", async () => {
  for (const entry of sourceCases()) {
    const sources = stubSourceReads(entry);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const held: Held = {};
    let view: RenderResult | undefined;
    try {
      const drawn = renderBodyAndReads(entry.issue, client, held);
      view = drawn;
      await waitFor(() => expect(held.second?.readsHeld && held.second.namesHeld).toBe(true));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await waitFor(() => expectRow(drawn.container, entry.row));
      expect(drawn.queryByRole("alert")).toBeNull();
      sources[entry.source].mockRejectedValueOnce(new Error("the refresh failed"));
      await act(async () => {
        await client.refetchQueries({ exact: true, queryKey: entry.query });
      });
      await waitFor(() => expect(client.getQueryState(entry.query)?.status).toBe("error"));
      expect(held.second?.readsHeld, entry.line).toBe(true);
      expect(held.second?.readsSettled, entry.line).toBe(true);
      expect(drawn.queryByRole("alert"), entry.line).toBeNull();
      expectRow(drawn.container, entry.row);
    } finally {
      view?.unmount();
      for (const read of Object.values(sources)) read.mockRestore();
    }
  }
});
