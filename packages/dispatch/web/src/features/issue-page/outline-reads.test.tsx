import { expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
} from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { artifact, decisionsRead, issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { TWO_THREADS, waitInAct } from "./outline-fixtures";
import * as outlineReads from "./outline-reads";
import { CONTROL_LABELS, STATE_LINES } from "./page-words";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders } from "./slots/stage-fixtures";
import { nodesInOrder } from "./tree-keys";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

/**
 * The outline's reads (`useOutlineReads`) called from two places of one page: the body, and a
 * second caller beside it, which stands in for Details' agents-only turn - a later part's caller,
 * which reads them while an address names an item beside the outline. The reads and how they are
 * kept fresh are in one place, so each read is one request shared by its key, a caller mounted
 * again reads none of them again, and both callers hold one tree.
 */

// The hook as its module defines it, read before the case's spy stands in for the module's
// export, which every import of it - this file's own included - reads from then on.
const useOutlineReadsItself = outlineReads.useOutlineReads;

/** What each caller's last render of the outline's reads gave it. */
interface Held {
  body?: outlineReads.OutlineReads;
  second?: outlineReads.OutlineReads;
}

/** A caller of the outline's reads beside the body, standing in for a later part's, holding
 *  what they gave it. */
function SecondCaller({ held, issue }: { held: Held; issue: IssueDetails }): ReactNode {
  held.second = useOutlineReadsItself(issue);
  return null;
}

/** The outline's reads as the body calls them, holding what they gave it in `held`. */
function bodyReads(held: Held): typeof useOutlineReadsItself {
  return function useBodyReads(issue) {
    const given = useOutlineReadsItself(issue);
    held.body = given;
    return given;
  };
}

/** Each of the outline's six reads, sent once. */
const SENT_ONCE = { asks: 1, comments: 1, coverage: 1, decisions: 1, messages: 1, results: 1 };

test("the body and a second caller of the outline's reads send each read once and hold one tree", async () => {
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const route = { key: issue.key, kind: "issue" } as const;
  // The app's client's `staleTime` (`main.tsx`), which a read that sets none of its own takes.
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
  // The reader and the names, answered so that neither reaches the network.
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

    // The second caller mounted again more than 30 s after the reads answered reads none of
    // them again: it keeps them fresh by events, as the body does.
    view.rerender(draw(false));
    setSystemTime(Date.now() + 31_000);
    view.rerender(draw(true));
    // Long enough for a read the mount started to have been sent.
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

/** The outline's reads of `issue`, alone under the page's providers, holding what they gave. */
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

// The page's first focus waits until every read the rows come from has answered, so it lands
// once where no read still out draws rows above it (`IssueTree`'s opening). A read that answers
// with a failure has answered too: waiting for a read to hold data, a failed one held the first
// focus back for ever. Each of the six reads counts, and so does each document's blocks read:
// the case leaves one of each out in turn, answers the other, and then fails the one left out.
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
      for (const spy of spies) spy.mockRestore();
    }
  }
});

/** Answers every source read; a case changes only the read whose visible failure it exercises. */
function stubSourceReads() {
  return {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([] as never),
    blocks: spyOn(api, "getArtifactBlocks").mockResolvedValue([] as never),
    comments: spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue({ requirements: [] } as never),
    decisions: spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue([] as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
    results: spyOn(api, "getIssueResults").mockResolvedValue({ checks: [] } as never),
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
        <SecondCaller held={held} issue={issue} />
      </AppProviders>
    </MemoryRouter>
  );
}

/** Each thread head is visible over its folded reply. An unfocused folded head draws a first
 *  line, not `data-node-words`; the same short sentence is visible in either focus state. */
function expectCommentWords(container: HTMLElement): void {
  for (const comment of TWO_THREADS.filter(({ reply_to }) => reply_to === null)) {
    const row = container.querySelector<HTMLElement>(
      `[data-node-row][data-node-id="${comment.id}"]`
    );
    if (row === null) throw new Error(`the Conversation outline lost the row of ${comment.id}`);
    expect(within(row).getByText(comment.body, { exact: true })).toBeVisible();
  }
}

/** Each source's own words and refresh key, including each role a document can play. */
function sourceCases() {
  const issue = issueDetails();
  const key = issue.key;
  return [
    {
      issue,
      line: "coverage",
      message: STATE_LINES.coverage_unreadable,
      query: issueCoverageQuery(key).queryKey,
      source: "coverage",
    },
    {
      issue,
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      query: issueDecisionsQuery(key, true).queryKey,
      source: "decisions",
    },
    {
      issue,
      line: "results",
      message: STATE_LINES.results_unreadable,
      query: issueResultsQuery(key).queryKey,
      source: "results",
    },
    {
      issue,
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      query: issueAsksQuery(key).queryKey,
      source: "asks",
    },
    {
      issue,
      line: "comments",
      message: STATE_LINES.comments_unreadable,
      query: issueCommentsQuery(key).queryKey,
      source: "comments",
    },
    {
      issue,
      line: "messages",
      message: STATE_LINES.messages_unreadable,
      query: issueMessagesQuery(key).queryKey,
      source: "messages",
    },
    ...(["spec", "plan", "verification"] as const).map((role) => {
      const id = `artifact-${role}`;
      return {
        issue: {
          ...issue,
          artifacts: [artifact(id, role === "spec" ? "spec" : `${role}-md`, role === "spec")],
          plan_artifact_id: role === "plan" ? id : "",
          primary_artifact_id: role === "spec" ? id : "",
          verification_artifact_id: role === "verification" ? id : "",
        },
        line: `blocks:${id}`,
        message: STATE_LINES[`${role}_unreadable`],
        query: artifactBlocksQuery(id).queryKey,
        source: "blocks" as const,
      };
    }),
  ] as const;
}

test("each missing source draws its own failure and Retry, keeps its alert while retrying, and announces only a new failure", async () => {
  for (const entry of sourceCases()) {
    const sources = stubSourceReads();
    const source = sources[entry.source];
    source.mockRejectedValueOnce(new Error("the first read failed"));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const held: Held = {};
    const view = renderBodyAndReads(entry.issue, client, held);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(held.second?.readsSettled).toBe(true));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(held.second?.readsHeld, entry.line).toBe(false);
      const alert = view.getByRole("alert");
      expect(alert).toHaveTextContent(entry.message);
      const line = alert.closest<HTMLElement>("[data-failed-read]");
      if (line === null) throw new Error(`${entry.line} drew no failure line`);
      const retry = within(line).getByRole("button", { name: CONTROL_LABELS.retry });
      const other = entry.source === "results" ? "coverage" : "results";
      const otherKey =
        other === "results"
          ? issueResultsQuery(entry.issue.key).queryKey
          : issueCoverageQuery(entry.issue.key).queryKey;
      sources[other].mockRejectedValueOnce(new Error("a held source's refresh failed"));
      await act(async () => {
        await client.refetchQueries({ exact: true, queryKey: otherKey });
      });
      expect(view.getByRole("alert")).toBe(alert);
      const sent = Object.fromEntries(
        Object.entries(sources).map(([name, read]) => [name, read.mock.calls.length])
      );
      const again = Promise.withResolvers<never>();
      source.mockReturnValueOnce(again.promise);
      await user.click(retry);
      await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
      expect(retry).not.toBeDisabled();
      expect(view.getByRole("alert")).toBe(alert);
      expect(held.second?.readsSettled).toBe(false);
      await act(async () => again.reject(new Error("the second read failed")));
      await waitFor(() => expect(view.getByRole("alert")).not.toBe(alert));
      expect(within(line).getByRole("button", { name: CONTROL_LABELS.retry })).toBe(retry);
      expect(held.second?.readsSettled).toBe(true);
      for (const [name, read] of Object.entries(sources)) {
        if (name !== entry.source && name !== "names") {
          expect(read.mock.calls.length, `${entry.line} retried ${name} too`).toBe(sent[name]);
        }
      }
      await user.click(retry);
      await waitFor(() => expect(held.second?.readsHeld).toBe(true));
      await waitFor(() => expect(view.queryByRole("alert")).toBeNull());
      await waitFor(() => expectCommentWords(view.container));
    } finally {
      view.unmount();
      for (const read of Object.values(sources)) read.mockRestore();
    }
  }
});

test("a failed refresh of every held source keeps displayed content without a failure line", async () => {
  for (const entry of sourceCases()) {
    const sources = stubSourceReads();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const held: Held = {};
    const view = renderBodyAndReads(entry.issue, client, held);
    try {
      await waitFor(() => expect(held.second?.readsHeld && held.second.namesHeld).toBe(true));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await waitFor(() => expectCommentWords(view.container));
      expect(view.queryByRole("alert")).toBeNull();
      sources[entry.source].mockRejectedValueOnce(new Error("the refresh failed"));
      await act(async () => {
        await client.refetchQueries({ exact: true, queryKey: entry.query });
      });
      await waitFor(() => expect(client.getQueryState(entry.query)?.status).toBe("error"));
      expect(held.second?.readsHeld, entry.line).toBe(true);
      expect(held.second?.readsSettled, entry.line).toBe(true);
      expect(view.queryByRole("alert"), entry.line).toBeNull();
      expectCommentWords(view.container);
    } finally {
      view.unmount();
      for (const read of Object.values(sources)) read.mockRestore();
    }
  }
});
