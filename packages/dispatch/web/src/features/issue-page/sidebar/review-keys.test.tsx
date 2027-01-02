import { expect, spyOn, test } from "bun:test";
import { type QueryClient, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { answerArtifactReviews } from "../../../__tests__/send-answers";
import { api } from "../../../api/client";
import { issueQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { ArtifactReview, Ask, IssueDetails } from "../../../api/types";
import { appKeymap, useKeymapScope } from "../../../hooks/keymap";
import { useDetailsFocusKeeper } from "../../margin/details-focus-keeper";
import { issue as marginIssue, specArtifact } from "../../margin/margin-fixture";
import { emptyDetailsReads } from "../details-reads-fixture";
import {
  DETAILS_ATTRIBUTE,
  FilledMarginSlot,
  type MarginDrawer,
  MarginSlotProvider,
  useMarginSlotFill,
} from "../margin-slot";
import { PROPERTY_GROUP_NAMES } from "../page-structure";
import { DetailsSlot } from "../slots/details";
import { AppProviders } from "../slots/stage-fixtures";
import { IssueWritesProvider } from "../useIssueHeaderWrites";

const KEY = marginIssue.key;

const approvalRequest: Ask = {
  anchor: null,
  answer: null,
  artifact_id: specArtifact.id,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-10T00:00:00Z",
  edited_at: null,
  id: "ask-approval",
  issue_key: KEY,
  kind: "approval",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Approve the spec?",
  state: "open",
  urgency: "med",
  waiting_on: "human",
  waiting_on_person: "alice",
};

const requested: IssueDetails = {
  ...marginIssue,
  artifacts: [
    {
      ...specArtifact,
      approval: { carries_version: null, latest_version: 2, state: "stale", version: 1 },
    },
  ],
  open_asks: [{ ...approvalRequest, last_reply: null }],
  status: "todo",
};

const approved: IssueDetails = {
  ...requested,
  artifacts: [
    {
      ...specArtifact,
      approval: { carries_version: null, latest_version: 2, state: "approved", version: 2 },
    },
  ],
  open_asks: [],
};

const approval: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: specArtifact.id,
  ask_id: approvalRequest.id,
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: null,
  state: "approved",
  version: 2,
};

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

const KEY_IDS = ["approve", "request-changes"] as const;

function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

function DetailsHost(): ReactNode {
  const box = useRef<HTMLElement>(null);
  useDetailsFocusKeeper(box, true);
  return (
    <aside aria-label="Details" ref={box} {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <FilledMarginSlot fill={useMarginSlotFill()}>{null}</FilledMarginSlot>
    </aside>
  );
}

function Drawer(): ReactNode {
  const details = useQuery(issueQuery(KEY)).data;
  return (
    <MarginSlotProvider drawer={OPEN_DRAWER} drawsSlot>
      <button type="button">Elsewhere</button>
      {details === undefined ? null : (
        <IssueWritesProvider issue={details}>
          <DetailsSlot issue={details} route={{ key: KEY, kind: "issue" }} />
        </IssueWritesProvider>
      )}
      <DetailsHost />
    </MarginSlotProvider>
  );
}

interface DrawnReview {
  readonly answerApproved: () => void;
  readonly client: QueryClient;
  readonly createArtifactReview: ReturnType<typeof answerArtifactReviews>;
  readonly dispose: () => void;
}

function drawReview(
  review: (answer: () => void) => Promise<ArtifactReview>,
  first: IssueDetails = requested
): DrawnReview {
  let read = first;
  const answerApproved = () => {
    read = approved;
  };
  const reads = emptyDetailsReads();
  reads.pinReads.asks.mockImplementation(async (_key, state) =>
    state === "open" ? (read.open_asks ?? []) : []
  );
  const getIssue = spyOn(api, "getIssue").mockImplementation(async () => read);
  const createArtifactReview = answerArtifactReviews().mockImplementation(() =>
    review(answerApproved)
  );
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <AppProviders client={client}>
        <IssueScope />
        <Drawer />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    answerApproved,
    client,
    createArtifactReview,
    dispose: () => {
      view.unmount();
      createArtifactReview.mockRestore();
      getIssue.mockRestore();
      reads.restore();
    },
  };
}

function reviewGroup(): HTMLElement {
  const group = document.getElementById("issue-property-group-review");
  if (group === null) throw new Error("Details draws no Review group");
  return group;
}

async function reviewControls(): Promise<{
  readonly approve: HTMLElement;
  readonly pill: HTMLElement;
  readonly requestChanges: HTMLElement;
}> {
  const review = await screen.findByTestId("issue-review");
  const approve = await within(review).findByRole("button", { name: "Approve v2" });
  const requestChanges = within(review).getByRole("button", { name: "Request changes" });
  const pill = review.querySelector<HTMLElement>(`[data-approval-artifact="${specArtifact.id}"]`);
  if (pill === null) throw new Error("the Review group draws no approval pill");
  return { approve, pill, requestChanges };
}

function reviewKeys(): Record<string, boolean | undefined> {
  const described = appKeymap.describe();
  return Object.fromEntries(
    KEY_IDS.map((id) => [
      id,
      described.find((key) => key.scope === "issue" && key.id === id)?.enabled,
    ])
  );
}

function pillHasFocus(): boolean {
  const active = document.activeElement;
  return (
    active instanceof HTMLElement &&
    reviewGroup().contains(active) &&
    active.getAttribute("data-approval-artifact") === specArtifact.id
  );
}

test.each(["approval pill", "Approve", "Request changes"] as const)(
  "with the focus on the Review group's %s, Shift+R presses Request changes and a presses Approve, and neither is on while that approval's write is out",
  async (start) => {
    const user = userEvent.setup();
    const answered = Promise.withResolvers<ArtifactReview>();
    const drawn = drawReview(() => answered.promise);
    try {
      const { approve, pill, requestChanges } = await reviewControls();
      const focused = {
        Approve: approve,
        "Request changes": requestChanges,
        "approval pill": pill,
      }[start];
      act(() => focused.focus());
      expect(reviewKeys(), `a and Shift+R are not on at the ${start}`).toEqual({
        approve: true,
        "request-changes": true,
      });

      await user.keyboard("{Shift>}R{/Shift}");
      const dialog = await screen.findByRole("dialog", { name: "Request changes" });
      expect(drawn.createArtifactReview).not.toHaveBeenCalled();
      await user.keyboard("{Escape}");
      await waitFor(() => expect(dialog).not.toBeInTheDocument());
      act(() => focused.focus());

      await user.keyboard("a");
      await waitFor(() => expect(drawn.createArtifactReview).toHaveBeenCalledTimes(1));
      expect(drawn.createArtifactReview).toHaveBeenCalledWith(
        specArtifact.id,
        { state: "approved" },
        keyedAttempt
      );
      await waitFor(() => expect(approve).toHaveAttribute("aria-disabled", "true"));
      expect(requestChanges).toHaveAttribute("aria-disabled", "true");
      expect(reviewKeys(), "a and Shift+R are on while the approval's write is out").toEqual({
        approve: false,
        "request-changes": false,
      });
      await user.keyboard("a");
      await user.keyboard("{Shift>}R{/Shift}");
      expect(drawn.createArtifactReview).toHaveBeenCalledTimes(1);
      expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument();
    } finally {
      answered.reject(new Error("the connection dropped"));
      drawn.dispose();
    }
  }
);

test("with the focus off the Review group's approval pill and its actions, a and Shift+R are offered but off, and press nothing", async () => {
  const user = userEvent.setup();
  const drawn = drawReview(() => new Promise(() => undefined));
  try {
    await reviewControls();
    const places: readonly (readonly [string, HTMLElement])[] = [
      ["a control outside Details", screen.getByRole("button", { name: "Elsewhere" })],
      [
        "the Review group's heading",
        within(reviewGroup()).getByRole("button", { name: PROPERTY_GROUP_NAMES.review }),
      ],
      [
        "the People group's heading",
        screen.getByRole("button", { name: PROPERTY_GROUP_NAMES.people }),
      ],
    ];
    for (const [place, control] of places) {
      act(() => control.focus());
      expect(control, `${place} did not take the focus`).toHaveFocus();
      expect(reviewKeys(), `on ${place}, a and Shift+R are not both offered and off`).toEqual({
        approve: false,
        "request-changes": false,
      });
      await user.keyboard("a");
      await user.keyboard("{Shift>}R{/Shift}");
      expect(
        screen.queryByRole("dialog", { name: "Request changes" }),
        `Shift+R on ${place} opened Request changes`
      ).not.toBeInTheDocument();
      expect(drawn.createArtifactReview, `a on ${place} sent a review`).not.toHaveBeenCalled();
    }
  } finally {
    drawn.dispose();
  }
});

test("after a presses Approve and the approval lands, Approve goes and the focus lands on the approval pill", async () => {
  const user = userEvent.setup();
  const drawn = drawReview(async (answerApproved) => {
    answerApproved();
    return approval;
  });
  try {
    const { approve } = await reviewControls();
    act(() => approve.focus());
    await user.keyboard("a");
    await waitFor(() => expect(drawn.createArtifactReview).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(approve).not.toBeInTheDocument());
    await waitFor(() => expect(pillHasFocus(), "the focus is not on the approval pill").toBe(true));
  } finally {
    drawn.dispose();
  }
});

test("an approval made elsewhere takes Approve away under the focus, which lands on the approval pill", async () => {
  const drawn = drawReview(() => new Promise(() => undefined));
  try {
    const { approve } = await reviewControls();
    act(() => approve.focus());
    drawn.answerApproved();
    act(() => {
      drawn.client.setQueryData(issueQuery(KEY).queryKey, approved);
      drawn.client.setQueryData(["asks", KEY, "open"], []);
    });
    await waitFor(() => expect(approve).not.toBeInTheDocument());
    await waitFor(() => expect(pillHasFocus(), "the focus is not on the approval pill").toBe(true));
    expect(drawn.createArtifactReview).not.toHaveBeenCalled();
  } finally {
    drawn.dispose();
  }
});

test.each<[string, Pick<IssueDetails, "open_asks">]>([
  ["no request", { open_asks: [] }],
  [
    "a request of another person",
    { open_asks: [{ ...approvalRequest, last_reply: null, waiting_on_person: "bob" }] },
  ],
])("with %s, the Review group keeps Approve and Request changes on the spec", async (_, asks) => {
  const drawn = drawReview(() => new Promise<ArtifactReview>(() => {}), {
    ...requested,
    ...asks,
  });
  try {
    const review = await screen.findByTestId("issue-review");
    await within(review).findByRole("button", { name: /^Approve\b/ });
    expect(
      within(review).getAllByRole("button", { name: /^Request changes\b/ }),
      "the Review group draws no Request changes"
    ).toHaveLength(1);
  } finally {
    drawn.dispose();
  }
});
