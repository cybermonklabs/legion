import { expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { api } from "../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
} from "../../api/queries";
import type { ArtifactBlock, IssueDetails, MessageRead, ReferenceTarget } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
import { issueDecisionsQuery } from "../doc/spec-marks";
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
import { CONTROL_LABELS, STATE_LINES } from "./page-words";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { blockNodeId } from "./statement-rules";
import { nodeRowSelectorOf } from "./tree-focus";
import { nodesInOrder } from "./tree-keys";
import type { SOURCE_LINES } from "./tree-read-state";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";
import { check, VERIFICATION_SLUG } from "./verification-filter/verification-fixtures";

const useOutlineReadsItself = outlineReads.useOutlineReads;

interface Held {
  body?: outlineReads.OutlineReads;
  second?: outlineReads.OutlineReads;
}

function SecondCaller({ held, issue }: { held: Held; issue: IssueDetails }): ReactNode {
  held.second = useOutlineReadsItself(issue);
  return null;
}

function bodyReads(held: Held): typeof useOutlineReadsItself {
  return function useBodyReads(issue) {
    const given = useOutlineReadsItself(issue);
    held.body = given;
    return given;
  };
}

const SENT_ONCE = { asks: 1, comments: 1, coverage: 1, decisions: 1, messages: 1, results: 1 };

test("the body and a second caller of the outline's reads send each read once and hold one tree", async () => {
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: issue.key, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const reads = {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
    comments: spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
  };
  const sent = () =>
    Object.fromEntries(Object.entries(reads).map(([name, read]) => [name, read.mock.calls.length]));
  const others = [
    spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
  ];
  const held: Held = {};
  const body = spyOn(outlineReads, "useOutlineReads").mockImplementation(bodyReads(held));
  const draw = (second: boolean) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <BodySlot issue={issue} route={route} />
        </ProvidersSlot>
        {second ? <SecondCaller held={held} issue={issue} /> : null}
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
    expect(sent(), "a read of the outline was sent for each of its two callers").toEqual(SENT_ONCE);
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

    view.rerender(draw(false));
    setSystemTime(Date.now() + 31_000);
    view.rerender(draw(true));
    await waitInAct(50);
    expect(
      sent(),
      "the second caller mounted again past 30 s read the outline's reads again"
    ).toEqual(SENT_ONCE);
  } finally {
    setSystemTime();
    body.mockRestore();
    for (const spy of [...Object.values(reads), ...others]) spy.mockRestore();
  }
});

function renderReads(issue: IssueDetails, client: QueryClient, held: Held) {
  const route = { key: issue.key, kind: "issue" } as const;
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <SecondCaller held={held} issue={issue} />
        </ProvidersSlot>
      </AppProviders>
    </MemoryRouter>
  );
}

test("the outline's reads are settled once each read and each document's blocks have answered, a failure among them", async () => {
  for (const last of ["messages", "blocks"] as const) {
    const issue = issueDetails();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const messages = Promise.withResolvers<never[]>();
    const blocks = Promise.withResolvers<never>();
    const spies = [
      spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
      spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
      spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
      spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
      spyOn(api, "listIssueMessages").mockReturnValue(messages.promise as never),
      spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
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
      if (last === "messages") blocks.resolve([] as never);
      else messages.resolve([]);
      await waitInAct(20);
      expect(held.second?.readsSettled, `settled with the ${last} read still out`).toBe(false);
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
      for (const spy of spies) spy.mockRestore();
    }
  }
});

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
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(
      answer("decisions", decisionsRead([]))
    ),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue(answer("messages", []) as never),
    names: spyOn(api, "getReferenceTargets").mockImplementation((refs) => {
      const targets = named !== undefined && refs.includes(named.ref) ? [named] : [];
      return Promise.resolve({ targets }) as never;
    }),
    results: spyOn(api, "getIssueResults").mockResolvedValue(
      answer("results", { checks: [] }) as never
    ),
    who: spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
  };
}

function renderBodyAndReads(issue: IssueDetails, client: QueryClient, held: Held) {
  const route = { key: issue.key, kind: "conversation" } as const;
  return render(
    <MemoryRouter initialEntries={[presetPath(issue.key, "conversation")]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <BodySlot issue={issue} route={route} />
        </ProvidersSlot>
        <SecondCaller held={held} issue={issue} />
      </AppProviders>
    </MemoryRouter>
  );
}

function expectRow(container: HTMLElement, row: SourceCase["row"]): void {
  const drawn = container.querySelector<HTMLElement>(nodeRowSelectorOf(row.id));
  if (drawn === null) throw new Error(`the Conversation outline drew no row ${row.id}`);
  expect(drawn).toBeVisible();
  expect(drawn).toHaveTextContent(row.words);
}

const TASK_BLOCK: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "t-held",
  references: { asks: 0, comments: 0 },
  to: 1,
  token: "t-held",
  type: "plan_task",
};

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

function sourceCases(): readonly SourceCase[] {
  const issue = issueDetails();
  const key = issue.key;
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
      query: issueDecisionsQuery(key, true).queryKey,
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
      query: issueResultsQuery(key).queryKey,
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
      query: issueMessagesQuery(key).queryKey,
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
