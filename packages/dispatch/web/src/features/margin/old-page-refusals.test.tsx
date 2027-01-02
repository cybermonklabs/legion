import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { CommentRead } from "@legion/contracts";
import { hashKey, type Query } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { changedLines, drawnIn, drawnOutside } from "../../__tests__/drawn-outside";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { trackQueryFetches } from "../../api/query-refresh";
import { SPEC_DOCUMENT } from "../issue-page/decisions-filter/decisions-fixtures";
import { TWO_THREADS } from "../issue-page/outline-fixtures";
import {
  ASKS_APPROVAL,
  PINNED,
  PLAN,
  REQUESTED_CHANGE,
  ROW_ANSWERS,
} from "../issue-page/whole-issue-fixture";
import { issueCommentThreadsQuery } from "../issue-threads/useIssueThreads";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { openWholePage } from "./whole-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ISSUE = ["issue", "CORE-1"] as const;

const ROWS_OF_TAB = {
  activity: [["events", "CORE-1"]],
  artifacts: [
    ["artifacts", "CORE-1"],
    [...ISSUE, "references"],
  ],
  children: [],
  collaborators: [[...ISSUE, "collaborators"]],
  conversation: [
    ["comments", "CORE-1", "threads", { view: "conversation" }],
    ["issue-messages", "CORE-1"],
    ["handoffs", "CORE-1"],
  ],
  decisions: [["decisions", "CORE-1"]],
  plan: [["artifact", PLAN.id, "blocks"]],
  spec: [],
  threads: [issueCommentThreadsQuery("CORE-1").queryKey, commentQuery("head-a").queryKey],
  verification: [[...ISSUE, "results", "standing", true]],
} satisfies Record<string, readonly (readonly unknown[])[]>;

const BESIDE_MARGIN = new Set(Object.keys(ROWS_OF_TAB).filter((tab) => tab !== "threads"));

const OWN_READS = new Set(
  [issueQuery("CORE-1"), userStateQuery()].map(({ queryKey }) => hashKey(queryKey))
);

const readAlone = (query: Query, queryFn: Query["options"]["queryFn"]) =>
  act(async () => {
    await query.fetch({ ...query.options, queryFn }).catch(() => undefined);
    await afterFrameAndTasks();
  });

function openTab(tab: string) {
  const page = openWholePage("the old issue page", {
    address: `/issues/CORE-1/${tab}${tab === "threads" ? "?threads=1" : ""}`,
    answers: () => [
      ...(Object.keys(ROW_ANSWERS) as (keyof typeof ROW_ANSWERS)[]).map((method) => {
        const read = spyOn(api, method) as unknown as Mock<(id: string) => Promise<unknown>>;
        return read.mockImplementation(async (id) => {
          const answer = ROW_ANSWERS[method]?.(id);
          if (answer === undefined) throw refusal();
          return answer;
        });
      }),
      spyOn(api, "getComment").mockImplementation(async (id) => {
        const comment = TWO_THREADS.find((each) => each.id === id);
        if (comment === undefined) throw refusal();
        return { comment, replies: [] } as unknown as CommentRead;
      }),
      spyOn(api, "getHandoff").mockRejectedValue(refusal()),
      spyOn(api, "getMessage").mockRejectedValue(refusal()),
      spyOn(api, "listCommentThreads").mockImplementation(async (_key, asked) =>
        asked?.artifact === undefined
          ? (ROW_ANSWERS.listCommentThreads?.("") as ReturnType<typeof commentThreadPage>)
          : commentThreadPage([REQUESTED_CHANGE])
      ),
      spyOn(api, "getMyState").mockResolvedValue(PINNED),
    ],
    of: ASKS_APPROVAL,
  });
  trackQueryFetches(page.client);
  return page;
}

// SLOW(>=2s): refuses each read of the whole page alone, and answers it again.
test.each(Object.keys(ROWS_OF_TAB) as (keyof typeof ROWS_OF_TAB)[])(
  "on the old page's %s, one refused read takes rows from the tab that it makes, comments from the margin and the count of subscribers, and nothing else",
  async (tab) => {
    const page = openTab(tab);
    try {
      const view = () => document.querySelector('[role="tabpanel"]:not([hidden])');
      const hidden = () => document.querySelectorAll('[role="tabpanel"][hidden]');
      const parts = {
        elsewhere: () => drawnOutside(view(), ...hidden()),
        view: () => drawnIn(view()),
      };
      if (BESIDE_MARGIN.has(tab)) await screen.findByText(REQUESTED_CHANGE.body);
      await waitFor(() => {
        expect(parts.view()).not.toEqual([]);
        expect(screen.queryByText(/^Loading/u)).toBeNull();
        expect(page.client.isFetching()).toBe(0);
      });
      if (tab === "spec") await page.syncDocuments();
      await act(afterFrameAndTasks);
      const drawn = { elsewhere: parts.elsewhere(), view: parts.view() };
      for (const words of ["Approve", "Request changes"]) expect(drawn.elsewhere).toContain(words);
      const reads = page.client.getQueryCache().findAll({
        predicate: ({ observers, options, queryHash, state }) =>
          !OWN_READS.has(queryHash) &&
          observers.length > 0 &&
          options.queryFn !== undefined &&
          state.data !== undefined,
      });
      const lost: Record<keyof typeof parts, string[]> = { elsewhere: [], view: [] };
      const left: Record<string, readonly string[]> = {};
      for (const read of reads) {
        const { queryFn } = read.options;
        await readAlone(read, () => Promise.reject(refusal()));
        for (const part of ["elsewhere", "view"] as const) {
          const gone = changedLines(drawn[part], parts[part]()).filter((line) =>
            line.startsWith("gone: ")
          );
          if (gone.length > 0) lost[part].push(read.queryHash);
        }
        await readAlone(read, () => Promise.reject(noAnswer()));
        await readAlone(read, queryFn);
        const changed = [
          ...changedLines(drawn.elsewhere, parts.elsewhere()),
          ...changedLines(drawn.view, parts.view()),
        ];
        if (changed.length > 0) left[read.queryHash] = changed;
      }
      for (const part of Object.values(lost)) part.sort();
      expect({ left, lost }).toEqual({
        left: {},
        lost: {
          elsewhere: [
            ...(BESIDE_MARGIN.has(tab)
              ? [["comments", "CORE-1", "margin", { artifact: SPEC_DOCUMENT.id }]]
              : []),
            ["subscribers", "CORE-1"],
          ].map(hashKey),
          view: ROWS_OF_TAB[tab].map(hashKey).sort(),
        },
      });
    } finally {
      page.restore();
    }
  }
);
