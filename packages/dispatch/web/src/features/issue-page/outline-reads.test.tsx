import { expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
import { decisionsRead, issueDetails } from "./decisions-filter/decisions-fixtures";
import { TWO_THREADS, waitInAct } from "./outline-fixtures";
import * as outlineReads from "./outline-reads";
import { PRESET_ORDER, type Preset } from "./page-words";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders } from "./slots/stage-fixtures";
import { nodesInOrder } from "./tree-keys";
import type { ReadsAddress } from "./view-reads";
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

/** The requests each view's first load sends for its tree (dispatch://INFRA-6679's "Who reads
 *  what on each view"), the document the decisions stand in being the fixtures' spec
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
    "coverage",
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
    "coverage",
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
