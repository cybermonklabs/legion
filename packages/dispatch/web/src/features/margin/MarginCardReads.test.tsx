import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import {
  inboxQuery,
  issueQuery,
  ownerAsksQuery,
  ownerCommentsQuery,
  ownerSubscribersQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { Ask, Comment } from "../../api/types";
import { getAskThread } from "../ask-body/ask-writes";
import { useAskThreadRead } from "../inbox/useAskThreadRead";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { textSourceOf } from "../refs/text-references";
import { MarginCardReads } from "./MarginCardReads";
import { MarginProvider } from "./margin-context";
import {
  anchoredAsk,
  comment,
  DESKTOP_WIDTH,
  issue,
  PHONE_WIDTH,
  stubViewport,
} from "./margin-fixture";

const ISSUE_PATH = buildIssuePath({ key: "CORE-1", kind: "issue" });

/** The new issue page's Details, as its shell hands it to the margin on a load: closed. */
const closedDetails: MarginDrawer = { open: false, setOpen: () => {}, setPage: () => {} };

/** An open ask on the issue's spec whose question cites another issue, which its card names. */
const openAsk: Ask = { ...anchoredAsk, question: "Should this ship, as dispatch://CORE-2 says?" };

/** A comment thread on the issue's spec whose root cites a third issue. */
const citingComment: Comment = { ...comment, body: "See dispatch://CORE-3." };

let restoreViewport = () => {};

afterEach(() => {
  restoreViewport();
  restoreViewport = () => {};
});

/** The ask's thread and each issue's summary, answered, so each read can be counted. */
function answerCardReads() {
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id: string) => ({
    answers: [],
    ask: { ...openAsk, id },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  }));
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key: string) => ({
    documents: [],
    key,
    project: "CORE",
    status: "open",
    title: `The issue ${key}`,
  }));
  return {
    getAsk,
    getIssueSummary,
    restore: () => {
      getAsk.mockRestore();
      getIssueSummary.mockRestore();
    },
  };
}

/** A client holding what a cold landing at the issue's page seeds: the reader, the Inbox, the
 *  issue, its asks, its comments and its subscribers. */
function landedClient(asks: readonly Ask[], comments: readonly Comment[]): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(issueQuery("CORE-1").queryKey, issue);
  client.setQueryData(ownerAsksQuery({ issue: "CORE-1" }).queryKey, [...asks]);
  client.setQueryData(ownerCommentsQuery({ issue: "CORE-1" }).queryKey, [...comments]);
  client.setQueryData(ownerSubscribersQuery({ issue: "CORE-1" }).queryKey, []);
  return client;
}

/** `children` on `path`, under what the shell draws the margin in, at `width`. */
function drawn(
  client: QueryClient,
  { drawer, path = ISSUE_PATH, width = DESKTOP_WIDTH }: Drawing,
  children: ReactNode
) {
  restoreViewport = stubViewport(width);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <MarginSlotProvider drawer={drawer}>
          <MarginProvider>{children}</MarginProvider>
        </MarginSlotProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

interface Drawing {
  readonly drawer?: MarginDrawer;
  readonly path?: string;
  readonly width?: number;
}

/** What a card reads its ask's thread with as it mounts (`useAskAnswerForm`). */
function ThreadReadOf({ ask }: { ask: Ask }): null {
  useAskThreadRead({ ask, getAskThread });
  return null;
}

// The margin's code arrives after the shell has drawn the page (`MarginColumn.tsx`), and its
// cards read what they show as they mount: an open ask's thread, and the names of what each
// card's words cite. Drawn in the margin's place while that code is on its way, the cards' reads
// go out with the page's own, each under the key the card reads it by, and a card mounted later
// finds each there and sends nothing more.
test.each([
  ["a desktop beside the spec", DESKTOP_WIDTH],
  ["a phone, whose sheet holds the cards under its bar", PHONE_WIDTH],
] as const)(
  "on %s, the cards' reads go out before the margin's code arrives",
  async (_where, width) => {
    const reads = answerCardReads();
    try {
      const client = landedClient([openAsk], [citingComment]);
      const view = drawn(client, { width }, <MarginCardReads />);
      await waitFor(() => expect(reads.getAsk).toHaveBeenCalledWith(openAsk.id));
      await waitFor(() =>
        expect(reads.getIssueSummary.mock.calls.map(([key]) => key).sort()).toEqual([
          "CORE-2",
          "CORE-3",
        ])
      );
      expect(client.getQueryData(["ask-thread", openAsk.id])).toBeDefined();

      // What the card reads as it mounts, under the same keys: answered already, so read once.
      view.rerender(
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={[ISSUE_PATH]}>
            <ThreadReadOf ask={openAsk} />
            <MarkdownBodyNames
              markdown={openAsk.question}
              source={textSourceOf("ask", openAsk.id, openAsk.issue_key)}
            />
          </MemoryRouter>
        </QueryClientProvider>
      );
      await act(async () => {});
      expect(reads.getAsk).toHaveBeenCalledTimes(1);
      expect(reads.getIssueSummary).toHaveBeenCalledTimes(2);
      view.unmount();
    } finally {
      reads.restore();
    }
  }
);

// Where the margin draws no card as it lands, nothing is read for one: a route with no margin, a
// margin collapsed to its rail, the new issue page's Details, whose cards that page's fill draws,
// and a thread the margin folds away with the resolved ones.
test("no read goes out where the margin draws no card", async () => {
  const resolved: Comment = { ...citingComment, resolved: true };
  for (const [where, asks, comments, drawing, collapsed] of [
    ["a route with no margin", [openAsk], [citingComment], { path: "/" }, false],
    ["a margin collapsed to its rail", [openAsk], [citingComment], {}, true],
    ["Details", [openAsk], [citingComment], { drawer: closedDetails }, false],
    ["a resolved thread", [], [resolved], {}, false],
  ] as const) {
    const reads = answerCardReads();
    try {
      const view = drawn(
        landedClient(asks, comments),
        drawing,
        <MarginCardReads collapsed={collapsed} />
      );
      await act(async () => {});
      expect(reads.getAsk, where).not.toHaveBeenCalled();
      expect(reads.getIssueSummary, where).not.toHaveBeenCalled();
      view.unmount();
    } finally {
      reads.restore();
      restoreViewport();
      restoreViewport = () => {};
    }
  }
});
