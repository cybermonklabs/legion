import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { Artifact, AskRead, InboxRow } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { currentRead } from "../../__tests__/kept-page";
import { keyMinted, reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { keptBeforeReload, signedInClient } from "../../__tests__/reloaded-write";
import { answerArtifactReviews, answerAskAnswers } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  answerAskRequest,
  api,
  createArtifactReviewRequest,
  NetworkError,
} from "../../api/client";
import { ApprovalChip } from "../doc/ApprovalChip";
import { reviewWrite } from "../doc/review-write";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { ApprovalRequestReview } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { answerAskInput } from "./answer-ask";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const BEFORE = "2026-10-11T00:00:00Z";
const NOW = "2026-10-12T00:00:00Z";
const OLDER = "artifact-1@3";
const document4 = { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 };

const approval: InboxRow = inboxIssue("ask-a", "CORE-1", "Approve the plan?", {
  approval: { ...document4, documents: [document4] },
  edited_at: NOW,
  kind: "approval",
  options: [{ label: "Approve" }, { label: "Request changes" }],
});
const other: InboxRow = inboxIssue("ask-b", "CORE-2", "Which format?");
const given = { at: NOW, selected: [], text: "Ship it on Tuesday.", user: "alice" };
const answered: InboxRow = {
  ...inboxIssue("ask-a", "CORE-1", "When does it ship?", { edited_at: NOW }),
  answer: given,
  state: "answered",
};
const artifact: Artifact = {
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  created_at: BEFORE,
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const readOf = (ask: InboxRow): AskRead => ({
  answers: [],
  ask,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
});

const lost = () => new NetworkError("/", new TypeError("lost"));
const never = () => new Promise<never>(() => {});
const refusal = (status: number, code: string) => () =>
  new ApiError(status, { code, error: `the older line was refused with ${code}` });
const OLDER_FINDINGS = "Dispatch refused this approval, because the older version breaks the form.";
const olderFindings = () =>
  new ApiError(409, {
    ...specFormRefusalBody,
    changes_reason: OLDER_FINDINGS,
    error: OLDER_FINDINGS,
    refusal: OLDER_FINDINGS,
  });

const ENDS = {
  ASK_ANSWER_CHANGED: refusal(409, "ASK_ANSWER_CHANGED"),
  ASK_APPROVAL_REVIEW: refusal(409, "ASK_APPROVAL_REVIEW"),
  ASK_EDITED: refusal(409, "ASK_EDITED"),
  FORBIDDEN: refusal(403, "FORBIDDEN"),
  NOT_ANSWERER: refusal(403, "NOT_ANSWERER"),
  SPEC_FORM: olderFindings,
  "a refusal before its key was read": refusedBeforeKey,
  "a stop": lost,
} as const;
type End = keyof typeof ENDS;

type Sent = Mock<(...args: never[]) => Promise<unknown>>;
type Line = Parameters<typeof keptBeforeReload>[0] & {
  readonly review?: { readonly reason?: string };
};

const approveBefore: Line = {
  about: OLDER,
  label: "Answer to “Approve the plan?”",
  request: answerAskRequest(
    "ask-a",
    answerAskInput({ ...approval, edited_at: BEFORE }, ["Approve"], "")
  ),
  subject: "answer:ask-a",
};
const changeBefore: Line = {
  label: "Answer to “When does it ship?”",
  request: answerAskRequest(
    "ask-a",
    answerAskInput({ edited_at: BEFORE }, [], "Ship it on Friday.", { ...given, at: BEFORE })
  ),
  subject: "answer:ask-a",
};
const reviewBefore: Line = {
  about: OLDER,
  label: "Approval on spec.md",
  request: createArtifactReviewRequest("artifact-1", { state: "approved", version: 3 }),
  review: {},
  subject: "review:artifact-1",
};
const reviewNow: Line = {
  ...reviewBefore,
  about: "artifact-1@4",
  request: createArtifactReviewRequest("artifact-1", { state: "approved", version: 4 }),
};
const REASON = "Section 2 names no owner.";
const changesNow: Line = {
  ...reviewNow,
  label: "Change request on spec.md",
  request: createArtifactReviewRequest("artifact-1", {
    reason: REASON,
    state: "changes_requested",
    version: 4,
  }),
  review: { reason: REASON },
};
const requestBefore: Line = { ...approveBefore, subject: "approval:ask-a" };

const answers = () => answerAskAnswers() as unknown as Sent;
const reviews = () => answerArtifactReviews() as unknown as Sent;
const pending = () => screen.getByTestId("pending-writes");
const place = () => screen.getByTestId("place");
const row = () => shortRow("ask-a");
const button = (part: HTMLElement, name: string) => within(part).getByRole("button", { name });
const press = async (part: HTMLElement, name: string) => {
  await userEvent.setup().click(button(part, name));
};

interface Place {
  readonly draw: (client: QueryClient) => { readonly unmount: () => void };
  readonly line: Line;
  readonly sent: () => Sent;
  readonly shows: () => HTMLElement;
}

const onItsOwn = (drawn: () => ReactNode) => (client: QueryClient) =>
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <div data-testid="place">{drawn()}</div>
      </QueryClientProvider>
    </MemoryRouter>
  );
const cardOf = (ask: InboxRow) => () => (
  <AskCard ask={ask} getAskThread={async () => readOf(ask)} initialThread={readOf(ask)} />
);

const requestCard = (ask: InboxRow, version: number) => () => (
  <AskCard
    approvalFoot={({ held, note }) => (
      <ApprovalRequestReview
        artifact={artifact}
        ask={ask}
        documents={[
          {
            artifact,
            document: { ...document4, version },
            read: currentRead,
            state: "awaiting",
            textRefused: false,
          },
        ]}
        held={held}
        note={note}
        onAnswered={() => undefined}
      />
    )}
    ask={ask}
    documents={null}
    getAskThread={async () => readOf(ask)}
    head={{
      issue: { status: "in_progress", title: "Ship it" },
      priority: { priority: null, priority_from: null, resolved_priority: null },
    }}
    headFrame={AskCardHeadFrame}
    initialThread={readOf(ask)}
  />
);

const PLACES = {
  "the card of a question": {
    draw: onItsOwn(cardOf(approval)),
    line: approveBefore,
    sent: answers,
    shows: place,
  },
  "the card of an answered question": {
    draw: onItsOwn(cardOf(answered)),
    line: changeBefore,
    sent: answers,
    shows: place,
  },
  "the chip beside a title": {
    draw: onItsOwn(() => (
      <ApprovalChip artifact={artifact} read={["artifact", artifact.id]} variant="header" />
    )),
    line: reviewBefore,
    sent: reviews,
    shows: place,
  },
  "the approval of several documents": {
    draw: onItsOwn(requestCard(approval, 4)),
    line: requestBefore,
    sent: answers,
    shows: place,
  },
  "the row in the Inbox": {
    draw: (client) => renderInbox("/?item=ask-b", { beside: <PendingWritesIndicator />, client }),
    line: approveBefore,
    sent: answers,
    shows: row,
  },
} as const satisfies Record<string, Place>;
type PlaceName = keyof typeof PLACES;

async function reloadedWith(
  lines: readonly Line[],
  pressedAgo = KEPT_SEND_RESUME_MS + 10_000
): Promise<QueryClient> {
  const kept: Record<string, unknown>[] = [];
  for (const line of lines) {
    const { kept: entry } = await keptBeforeReload(line);
    const { review } = line;
    kept.push(review === undefined ? entry : { ...entry, detail: review, kind: reviewWrite.name });
  }
  for (const [index, entry] of kept.entries()) {
    const pressedAt = Date.now() - pressedAgo + index;
    const key = keyMinted(pressedAt);
    window.sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...entry, key, pressedAt })
    );
  }
  const client = signedInClient();
  writesOf(client).resume("alice");
  return client;
}

async function onPlace(
  name: PlaceName,
  lines: readonly Line[],
  body: (sent: Sent, client: QueryClient, page: ReturnType<Place["draw"]>) => Promise<void>,
  pressedAgo?: number
): Promise<void> {
  const { draw, sent: answer } = PLACES[name];
  const width = widenToReadingPane();
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue([approval, other]),
    mockAskReads([name === "the card of an answered question" ? answered : approval, other]),
    mockIssueReads(),
  ];
  const sent = answer().mockImplementation(never);
  const client = await reloadedWith(lines, pressedAgo);
  const page = draw(client);
  try {
    if (lines.length > 0) await screen.findByTestId("pending-writes");
    await waitFor(() => expect(PLACES[name].shows()).toBeInTheDocument());
    await body(sent, client, page);
  } finally {
    page.unmount();
    writesOf(client).clear();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
}

function shown(part: HTMLElement): unknown {
  const copy = part.cloneNode(true) as HTMLElement;
  for (const button of copy.querySelectorAll("button")) {
    if (button.textContent === "Discard") button.parentElement?.remove();
  }
  return {
    checked: [...part.querySelectorAll<HTMLInputElement>("input")].map(({ checked }) => checked),
    fields: [...part.querySelectorAll("textarea")].map(({ value }) => value),
    says: copy.textContent,
  };
}

const linesOf = () => within(pending()).getAllByRole("listitem");

async function sendAgain(
  from: HTMLElement,
  end: End,
  sent: Sent,
  client: QueryClient
): Promise<void> {
  sent.mockImplementation(() => Promise.reject(ENDS[end]()));
  await onFakeClock(async () => {
    const calls = sent.mock.calls.length;
    await userOnFakeClock().click(button(from, "Retry"));
    if (end === "a stop") await stopTheLateWrite(client);
    else await tick(0);
    expect(sent.mock.calls.length).toBeGreaterThan(calls);
  });
}

async function typeOver(label: string, text: string): Promise<void> {
  const user = userEvent.setup();
  const field = within(place()).getByLabelText(label);
  await user.clear(field);
  await user.type(field, text);
}

const OWN_WORDS = "Only section 2, please.";

const ownWords = async () => {
  await userEvent.setup().click(within(place()).getByRole("radio", { name: "Request changes" }));
  await typeOver("Reason (required)", OWN_WORDS);
};
const openChange = async () => {
  await press(place(), "Change answer");
  await typeOver("Your answer", "Ship it on Monday.");
};
const findings = (name: string) => async (sent: Sent) => {
  sent.mockImplementation(() => Promise.reject(specFormRefusal()));
  await press(place(), name);
  await waitFor(() => expect(place().textContent).toContain(specFormRefusalBody.refusal));
};
const findingsOnCard = async (sent: Sent) => {
  await findings("Answer")(sent);
  await typeOver("Reason (required)", OWN_WORDS);
};
const asDrawn = async () => {};

const NOW_SHOWN: readonly {
  readonly at: PlaceName;
  readonly from: readonly ("Pending changes" | "itself")[];
  readonly now: string;
  readonly show: (sent: Sent) => Promise<void>;
}[] = [
  {
    at: "the card of a question",
    from: ["Pending changes", "itself"],
    now: "a note and a choice of the reader",
    show: ownWords,
  },
  {
    at: "the card of a question",
    from: ["Pending changes"],
    now: "the findings of this version, over a note of the reader",
    show: findingsOnCard,
  },
  {
    at: "the card of an answered question",
    from: ["Pending changes", "itself"],
    now: "an open change with a new text",
    show: openChange,
  },
  {
    at: "the chip beside a title",
    from: ["Pending changes"],
    now: "the findings of this version",
    show: findings("Approve"),
  },
  {
    at: "the approval of several documents",
    from: ["Pending changes"],
    now: "the findings of this version",
    show: findings("Approve"),
  },
  {
    at: "the row in the Inbox",
    from: ["Pending changes"],
    now: "no findings",
    show: asDrawn,
  },
];

const RETRIES = NOW_SHOWN.flatMap(({ at, from, now, show }) =>
  from.flatMap((where) =>
    (Object.keys(ENDS) as End[])
      .filter((end) =>
        end === "SPEC_FORM"
          ? at !== "the card of an answered question"
          : at !== "the row in the Inbox"
      )
      .map((end) => ({ at, end, now, show, where }))
  )
);

test.each(RETRIES)(
  "$at that shows $now stays as it is when a line about an older version is sent again from $where and ends with $end",
  async ({ at, end, show, where }) => {
    const { line, shows } = PLACES[at];
    await onPlace(at, [line], async (sent, client) => {
      await show(sent);
      const before = shown(shows());
      await sendAgain(where === "itself" ? shows() : pending(), end, sent, client);
      if (at === "the row in the Inbox") {
        expect(shows().textContent).not.toContain(OLDER_FINDINGS);
      } else {
        expect(shown(shows())).toEqual(before);
      }
      const said = end === "a stop" ? "it may have been" : ENDS[end]().message;
      expect(pending().textContent).toContain(said);
      if (where === "itself") {
        expect(within(shows()).getByRole("alert").textContent).toContain(
          end === "ASK_EDITED"
            ? "because the question changed"
            : end === "ASK_ANSWER_CHANGED"
              ? "The answer changed since you opened it"
              : end === "NOT_ANSWERER"
                ? "Only the person who answered can change this answer."
                : end === "ASK_APPROVAL_REVIEW"
                  ? "An approval is a review"
                  : said
        );
      }
    });
  }
);

test("the findings that the chip shows still open Request changes after an older version is sent again", async () => {
  await onPlace("the chip beside a title", [reviewBefore], async (sent, client) => {
    await findings("Approve")(sent);
    await sendAgain(pending(), "SPEC_FORM", sent, client);
    await press(place(), "Request changes");
    const box = within(screen.getByRole("dialog", { name: "Request changes" })).getByRole(
      "textbox"
    );
    expect(box).toHaveValue(specFormRefusalBody.changes_reason);
  });
});

const NEWER_WORDS = "the newer line was refused";
const newer = () => new ApiError(403, { code: "FORBIDDEN", error: NEWER_WORDS });
const LINED_UP = Object.keys(PLACES) as PlaceName[];

async function olderSentAfterNewer(at: PlaceName, sent: Sent, client: QueryClient): Promise<void> {
  const { shows } = PLACES[at];
  const [, last] = linesOf();
  sent.mockImplementation(() => Promise.reject(newer()));
  await press(last as HTMLElement, "Retry");
  await waitFor(() => expect(shows().textContent).toContain(NEWER_WORDS));
  const older = linesOf().find((line) => line.textContent?.includes(NEWER_WORDS) === false);
  await sendAgain(older as HTMLElement, "FORBIDDEN", sent, client);
}

function expectNewerSaid(at: PlaceName): void {
  const { shows } = PLACES[at];
  expect(pending().textContent).toContain("the older line was refused");
  expect(shows().textContent).toContain(NEWER_WORDS);
  expect(shows().textContent).not.toContain("the older line was refused");
}

test.each(LINED_UP)(
  "%s keeps the words about the newer of two lines when the older one is sent again from Pending changes",
  async (at) => {
    const { line } = PLACES[at];
    await onPlace(at, [line, line], async (sent, client) => {
      await olderSentAfterNewer(at, sent, client);
      expectNewerSaid(at);
    });
  }
);

test.each(LINED_UP)(
  "%s has the words about the newer of two lines also after the older one was sent again and the page was loaded again",
  async (at) => {
    const { draw, line, shows } = PLACES[at];
    await onPlace(at, [line, line], async (sent, client, page) => {
      await olderSentAfterNewer(at, sent, client);
      reloadKeepingWrites(() => {
        page.unmount();
        writesOf(client).clear();
      });
      const reloaded = signedInClient();
      writesOf(reloaded).resume("alice");
      const again = draw(reloaded);
      try {
        await screen.findByTestId("pending-writes");
        await waitFor(() => expect(shows().textContent).toMatch(/line was refused/));
        expectNewerSaid(at);
      } finally {
        again.unmount();
        writesOf(reloaded).clear();
      }
    });
  }
);

const moved = () => new ApiError(409, { code: "REVIEW_VERSION_MOVED", error: "read version 5" });
const lineWithout = (words: string) =>
  linesOf().find((line) => line.textContent?.includes(words) === false) as HTMLElement;
const KEYS_ENDED_MS = IDEMPOTENCY_KEY_TTL_MS + 60_000;

test("the chip keeps the refusal of the newer of two approvals and its Retry when the older one, sent again under a new key, meets a newer version", async () => {
  await onPlace(
    "the chip beside a title",
    [reviewBefore, reviewNow],
    async (sent) => {
      sent.mockImplementation(() => Promise.reject(newer()));
      await press(place(), "Retry");
      await waitFor(() => expect(place().textContent).toContain(NEWER_WORDS));

      sent.mockImplementation(() => Promise.reject(moved()));
      const older = () => lineWithout(NEWER_WORDS);
      await press(older(), "Retry");
      await waitFor(() => expect(older().textContent).toContain("read version 5"));
      expect(place().textContent).toContain(NEWER_WORDS);
      expect(place().textContent).not.toContain("version 5");
      expect(button(place(), "Retry")).toBeInTheDocument();
    },
    KEYS_ENDED_MS
  );
});

test("a change request that met a newer version stays with its reason when an older approval, sent again under a new key, lands", async () => {
  await onPlace(
    "the chip beside a title",
    [reviewBefore, changesNow],
    async (sent) => {
      const change = () => lineWithout("Approval on spec.md");
      sent.mockImplementation(() => Promise.reject(moved()));
      await press(change(), "Retry");
      await waitFor(() => expect(change().textContent).toContain("read version 5"));
      sent.mockImplementation(async () => ({}));
      await press(lineWithout(REASON), "Retry");
      await waitFor(() => expect(linesOf()).toHaveLength(1));
      expect(pending().textContent).toContain(REASON);
    },
    KEYS_ENDED_MS
  );
});

const approveNow: Line = {
  ...approveBefore,
  about: "artifact-1@4",
  request: answerAskRequest("ask-a", answerAskInput(approval, ["Approve"], "")),
};
const NEXT_STEP = "To send these findings to the author, choose Answer.";

test.each([
  { end: "SPEC_FORM", label: "Reason (required)", pick: "Request changes" },
  { end: "SPEC_FORM", label: "Note (optional)", pick: "Approve" },
  { end: "ASK_EDITED", label: "Reason (required)", pick: "Request changes" },
] as const)(
  "a line about the version on the card, refused with $end, is said there and leaves the reader's note and $pick",
  async ({ end, label, pick }) => {
    await onPlace("the card of a question", [approveNow], async (sent, client) => {
      await userEvent.setup().click(within(place()).getByRole("radio", { name: pick }));
      await typeOver(label, OWN_WORDS);
      await sendAgain(pending(), end, sent, client);
      const said = place().textContent ?? "";
      expect(said).toContain(end === "SPEC_FORM" ? OLDER_FINDINGS : "This question changed");
      expect(said.includes(NEXT_STEP)).toBe(end === "SPEC_FORM" && pick === "Request changes");
      expect(within(place()).getByRole("radio", { name: pick })).toBeChecked();
      expect(within(place()).getByLabelText(label)).toHaveValue(OWN_WORDS);
    });
  }
);

const newVersion: InboxRow = {
  ...approval,
  approval: {
    ...document4,
    documents: [{ ...document4, requested_version: 5, version: 5 }],
    requested_version: 5,
    version: 5,
  },
};

const PAGES = {
  "the approval of several documents": (moved) =>
    requestCard(moved ? newVersion : approval, moved ? 5 : 4)(),
  "the card of a question": (moved) => cardOf(moved ? newVersion : approval)(),
  "the chip beside a title": (moved) => (
    <ApprovalChip
      artifact={{
        ...artifact,
        approval: { carries_version: null, latest_version: moved ? 5 : 4, state: "awaiting" },
      }}
      read={["artifact", artifact.id]}
      variant="header"
    />
  ),
} as const satisfies Partial<Record<PlaceName, (moved: boolean) => ReactNode>>;

const OWN_ROWS = (Object.keys(PAGES) as (keyof typeof PAGES)[]).flatMap((at) => [
  { at, moves: true, press: "the first press" },
  { at, moves: true, press: "a Retry there" },
  { at, moves: false, press: "a Retry there" },
]);

test.each([
  ...OWN_ROWS,
  { at: "the chip beside a title", moves: true, press: "a Retry in Pending changes" },
  { at: "the chip beside a title", moves: false, press: "a Retry in Pending changes" },
] as const)(
  "findings on an Approve of this page are said on $at after $press, and with a newer version there ($moves) fill nothing and stand in Pending changes",
  async ({ at, moves, press: from }) => {
    const sent = PLACES[at].sent();
    const client = signedInClient();
    const drawn = (moved: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
          <div data-testid="place">{PAGES[at](moved)}</div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const page = render(drawn(false));
    try {
      await onFakeClock(async () => {
        const user = userOnFakeClock();
        const refused = Promise.withResolvers<never>();
        sent.mockImplementation(
          from === "the first press" ? () => refused.promise : () => Promise.reject(lost())
        );
        await tick(0);
        const card = at === "the card of a question";
        if (card) await user.click(within(place()).getByRole("radio", { name: "Approve" }));
        await user.click(button(place(), card ? "Answer" : "Approve"));
        if (from !== "the first press") await stopTheLateWrite(client);
        if (moves) page.rerender(drawn(true));
        await tick(0);

        if (from === "the first press") {
          await act(async () => refused.reject(specFormRefusal()));
        } else {
          sent.mockImplementation(() => Promise.reject(specFormRefusal()));
          await user.click(button(from === "a Retry there" ? place() : pending(), "Retry"));
        }
        await tick(0);
        const said = specFormRefusalBody.refusal;
        if (moves && from === "a Retry in Pending changes") {
          expect(place().textContent).not.toContain(said);
        } else {
          expect(within(place()).getByRole("alert").textContent).toContain(said);
        }
        if (moves) expect(pending().textContent).toContain(said);
        else expect(screen.queryByTestId("pending-writes")).toBeNull();
        if (card) {
          expect(
            within(place()).getByRole("radio", { name: moves ? "Approve" : "Request changes" })
          ).toBeChecked();
          expect(shown(place())).toMatchObject({
            fields: [moves ? "" : specFormRefusalBody.changes_reason],
          });
        }
      });
    } finally {
      page.unmount();
      writesOf(client).clear();
    }
  }
);

test("findings on an Approve of the Inbox whose document got a newer version stay on the card after a look at another question", async () => {
  const width = widenToReadingPane();
  const inbox = spyOn(api, "getInbox").mockResolvedValue([approval, other]);
  const asks = mockAskReads([approval, other]);
  const issues = mockIssueReads();
  const documents = spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact);
  const versions = spyOn(api, "getArtifactVersion").mockImplementation(async (_id, number) => ({
    authors: [],
    created_at: BEFORE,
    markdown: "The plan.\n",
    named: false,
    number,
    summary: null,
  }));
  const refused = Promise.withResolvers<never>();
  const sent = answers().mockImplementation(() => refused.promise);
  const client = signedInClient();
  const page = renderInbox("/?item=ask-a", { beside: <PendingWritesIndicator />, client });
  const pane = () => screen.getByTestId("inbox-pane");
  const user = userEvent.setup();
  try {
    await screen.findByTestId("inbox-pane");
    const approve = await within(pane()).findByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(approve);
    await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
    inbox.mockResolvedValue([newVersion, other]);
    asks.mockImplementation(async (id) => readOf(id === "ask-a" ? newVersion : other));
    await act(async () => void client.invalidateQueries());
    await act(async () => refused.reject(specFormRefusal()));
    const said = specFormRefusalBody.refusal;
    await waitFor(() => expect(pane().textContent).toContain(said));

    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(pane().textContent).toContain("Which format?"));
    expect(pane().textContent).not.toContain(said);
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(pane().textContent).toContain("Approve the plan?"));
    expect(pane().textContent).toContain(said);
    expect(button(pane(), "Approve")).toBeInTheDocument();
    expect(within(pane()).queryByRole("button", { name: "Send request for changes" })).toBeNull();
  } finally {
    page.unmount();
    writesOf(client).clear();
    width();
    for (const mock of [inbox, asks, issues, documents, versions]) mock.mockRestore();
  }
});
