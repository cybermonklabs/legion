import { beforeAll, expect, spyOn, test } from "bun:test";
import type { AskRead, InboxRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { onFakeClock } from "../../__tests__/fake-clock";
import { FINAL_REFUSALS } from "../../__tests__/final-refusals";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { KEPT_ORDERS, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
import { ApiError, answerAskRequest, api } from "../../api/client";
import { resetFormRefusals } from "../doc/form-refusals";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { answerAskInput } from "./answer-ask";
import { answerDraftsSignedIn, reloadAnswerDrafts } from "./answer-drafts";
import { QUESTION_CHANGED } from "./answer-failure";
import { askCommentRequest } from "./ask-comment";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  selectedIds,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const UNSURE = "Dispatch has not confirmed your answer: it may have been saved.";
const REFUSED = `${UNSURE} Dispatch's last answer: "This attempt was forbidden".`;
const TEXT = "Ship it today.";

const asked: InboxRow = inboxIssue("ask-a", "CORE-1", "Which approach?");
const other: InboxRow = inboxIssue("ask-b", "CORE-2", "Which format?");
const thread: AskRead = {
  answers: [],
  ask: asked,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

const approval: InboxRow = inboxIssue("ask-a", "CORE-1", "Approve the plan?", {
  kind: "approval",
  options: [{ label: "Approve" }, { label: "Request changes" }],
});
const APPROVE = { ask: approval, selected: ["Approve"], text: "" };

async function withKeptAnswer(
  where: "a card of its own" | "the Inbox",
  body: (
    place: HTMLElement,
    answers: ReturnType<typeof answerAskAnswers>,
    client: QueryClient
  ) => Promise<void>,
  { ask, selected, text }: { ask: InboxRow; selected: string[]; text: string } = {
    ask: asked,
    selected: [],
    text: TEXT,
  }
): Promise<void> {
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  await withKeptWrite(
    where,
    {
      label: `Answer to “${ask.question}”`,
      request: answerAskRequest(ask.id, answerAskInput(ask, selected, text)),
      subject: `answer:${ask.id}`,
    },
    async (place, client) => {
      answers.mockImplementation(() => Promise.reject(refusedBeforeKey()));
      await body(place, answers, client);
    },
    ask
  );
}

async function withKeptWrite(
  where: "a card of its own" | "the Inbox",
  write: Parameters<typeof keptBeforeReload>[0],
  body: (place: HTMLElement, client: QueryClient) => Promise<void>,
  ask: InboxRow = asked
): Promise<void> {
  const { key, kept } = await keptBeforeReload(write);
  await onPage(where, reloadWith(key, kept).client, body, ask);
}

async function onPage(
  where: "a card of its own" | "the Inbox",
  client: QueryClient,
  body: (place: HTMLElement, client: QueryClient) => Promise<void>,
  ask: InboxRow
): Promise<void> {
  const inInbox = where === "the Inbox";
  const read = { ...thread, ask };
  const width = widenToReadingPane();
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(inInbox ? [ask, other] : []),
    mockAskReads([ask, other]),
    mockIssueReads(),
  ];
  const { unmount } = renderInbox(inInbox ? "/?item=ask-a" : "/", {
    beside: (
      <>
        <PendingWritesIndicator />
        {inInbox ? null : (
          <section data-testid="own-card">
            <AskCard ask={ask} getAskThread={async () => read} initialThread={read} />
          </section>
        )}
      </>
    ),
    client,
  });
  try {
    await body(await screen.findByTestId(inInbox ? "inbox-pane" : "own-card"), client);
  } finally {
    unmount();
    writesOf(client).clear();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
}

test.each(["the Inbox", "a card of its own"] as const)(
  "in %s, an answer kept over a reload whose Retry was refused before its key was read still says that it may have been saved",
  async (where) => {
    await withKeptAnswer(where, async (place) => {
      const user = userEvent.setup();
      await user.click(await within(place).findByRole("button", { name: "Retry" }));
      expect((await within(place).findByRole("alert")).textContent).toStartWith(REFUSED);
    });
  }
);

test.each([...KEPT_ORDERS])(
  "an answer kept over a reload says on a card of its own what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    await withKeptAnswer("a card of its own", async (place, answers, client) => {
      await within(place).findByRole("button", { name: "Retry" });
      await onFakeClock(() =>
        walkKeptRefusals({ client, doubt: UNSURE, place: () => place, sent: answers, steps })
      );
    });
  }
);

test.each([...KEPT_ORDERS])(
  "a question back kept over a reload says on a card of its own what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    const comments = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
    await withKeptWrite(
      "a card of its own",
      {
        label: "Question back on “Which approach?”",
        request: askCommentRequest(asked, "Ship what, exactly?"),
        subject: "clarification:ask-a",
      },
      async (place, client) => {
        await within(place).findByRole("button", { name: "Retry" });
        await onFakeClock(() =>
          walkKeptRefusals({
            client,
            doubt: "Dispatch has not confirmed your clarification: it may have been sent.",
            place: () => place,
            sent: comments,
            steps,
          })
        );
      }
    );
  }
);

test.each([...KEPT_ORDERS])(
  "an approval kept over a reload says on a question card of its own what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    await withKeptAnswer(
      "a card of its own",
      async (place, answers, client) => {
        await within(place).findByRole("button", { name: "Retry" });
        await onFakeClock(() =>
          walkKeptRefusals({ client, doubt: UNSURE, place: () => place, sent: answers, steps })
        );
      },
      APPROVE
    );
  }
);

test.each([...FINAL_REFUSALS])(
  "a kept answer that Dispatch refuses with $code has no Retry on the card and none in Pending changes",
  async ({ refusal }) => {
    await withKeptAnswer("the Inbox", async (place, answers) => {
      answers.mockImplementation(() => Promise.reject(refusal()));
      const user = userEvent.setup();
      await user.click(await within(place).findByRole("button", { name: "Retry" }));
      await within(place).findByRole("alert");
      expect(within(place).queryByRole("button", { name: "Retry" })).toBeNull();
      const row = within(screen.getByTestId("pending-writes")).getByRole("listitem");
      expect(within(row).queryByRole("button", { name: "Retry" })).toBeNull();
      expect(within(row).getByRole("button", { name: "Discard" })).toBeInTheDocument();
    });
  }
);

const listed = () => within(screen.getByTestId("pending-writes")).getByRole("listitem");
const NEXT_STEP = "To send these findings to the author, choose Answer.";
const FINDINGS = `${specFormRefusalBody.refusal}\n${NEXT_STEP}`;

function expectFindings(place: HTMLElement, unsure = false): void {
  expect(place.textContent).toContain(unsure ? `${UNSURE} ${FINDINGS}` : FINDINGS);
  if (!unsure) expect(place.textContent).not.toContain(UNSURE);
  expect(within(place).getByRole("radio", { name: "Request changes" })).toBeChecked();
  expect(within(place).getByLabelText("Reason (required)")).toHaveValue(
    specFormRefusalBody.changes_reason
  );
  expect(within(place).queryByRole("button", { name: "Retry" })).toBeNull();
  expect(within(listed()).queryByRole("button", { name: "Retry" })).toBeNull();
}

test.each([
  { first: undefined, last: "the card", when: "its one Retry from the card" },
  { first: undefined, last: "Pending changes", when: "its one Retry from Pending changes" },
  {
    first: "the card",
    last: "Pending changes",
    when: "a Retry from Pending changes after one from the card",
  },
  {
    first: "Pending changes",
    last: "Pending changes",
    when: "a second Retry from Pending changes",
  },
  {
    first: "Pending changes",
    last: "the card",
    when: "a Retry from the card after one from Pending changes",
  },
] as const)(
  "a kept Approve that Dispatch refuses for the form of The Spec at $when picks Request changes, puts the findings into the note, and keeps its row until Discard",
  async ({ first, last }) => {
    await withKeptAnswer(
      "the Inbox",
      async (place, answers) => {
        const user = userEvent.setup();
        await within(place).findByRole("button", { name: "Retry" });
        const retryFrom = async (from: "the card" | "Pending changes") => {
          const part = from === "the card" ? place : listed();
          await user.click(within(part).getByRole("button", { name: "Retry" }));
        };
        if (first !== undefined) {
          await retryFrom(first);
          await waitFor(() => expect(place.textContent).toContain(REFUSED));
        }
        answers.mockImplementation(() => Promise.reject(specFormRefusal()));
        await retryFrom(last);
        await waitFor(() => expect(place.textContent).toContain(FINDINGS));
        expectFindings(place, first !== undefined);

        await user.click(within(listed()).getByRole("button", { name: "Discard" }));
        await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
        expect(place.textContent).not.toContain(FINDINGS);
      },
      APPROVE
    );
  }
);

async function selectAsk(id: string): Promise<void> {
  await userEvent.setup().click(shortRow(id));
  await waitFor(() => expect(selectedIds()).toEqual([id]));
}

test("a kept Approve that Pending changes sends again while another question is selected gives its findings to the card once that is selected", async () => {
  await withKeptAnswer(
    "the Inbox",
    async (place, answers) => {
      await within(place).findByRole("button", { name: "Retry" });
      await selectAsk("ask-b");
      answers.mockImplementation(() => Promise.reject(specFormRefusal()));
      await userEvent.setup().click(within(listed()).getByRole("button", { name: "Retry" }));
      await waitFor(() =>
        expect(shortRow("ask-a").textContent).toContain(specFormRefusalBody.refusal.split("\n")[0])
      );
      await selectAsk("ask-a");
      const pane = screen.getByTestId("inbox-pane");
      await waitFor(() => expect(pane.textContent).toContain(FINDINGS));
      expectFindings(pane);
    },
    APPROVE
  );
});

test("a kept Approve refused for the form of The Spec says so again after a second reload, and nothing sends it again", async () => {
  let key = "";
  let kept: Record<string, unknown> = {};
  await withKeptAnswer(
    "the Inbox",
    async (place, answers, client) => {
      const retry = await within(place).findByRole("button", { name: "Retry" });
      answers.mockImplementation(() => Promise.reject(specFormRefusal()));
      await userEvent.setup().click(retry);
      await waitFor(() => expect(place.textContent).toContain(FINDINGS));
      key = writesOf(client).rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
    },
    APPROVE
  );
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
  const answers = answerAskAnswers();
  const sends = answers.mock.calls.length;
  const client = signedInClient();
  writesOf(client).resume("alice");
  await onPage(
    "the Inbox",
    client,
    async (place) => {
      await waitFor(() => expect(place.textContent).toContain(FINDINGS));
      expectFindings(place);
      expect(answers.mock.calls).toHaveLength(sends);
    },
    approval
  );
});

test("Answer pressed anew takes the place of a kept answer that Dispatch refused", async () => {
  await withKeptAnswer("the Inbox", async (place, answers, client) => {
    const user = userEvent.setup();
    const denied = "You may not answer this";
    answers.mockImplementation(() =>
      Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: denied }))
    );
    await user.click(await within(place).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(listed().textContent).toContain(denied));
    expect(writesOf(client).rows()).toMatchObject([{ status: "refused" }]);

    answers.mockImplementation(() => new Promise<never>(() => {}));
    await user.type(within(place).getByLabelText("Your answer"), " Then tell me.");
    await user.click(within(place).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(writesOf(client).rows()).toMatchObject([{ status: "sending" }]));
    expect(within(place).queryByRole("alert")).toBeNull();
  });
});

test("Discard in Pending changes ends the Inbox's words about a kept answer that was refused again", async () => {
  await withKeptAnswer("the Inbox", async (place) => {
    const user = userEvent.setup();
    await user.click(await within(place).findByRole("button", { name: "Retry" }));
    expect((await within(place).findByRole("alert")).textContent).toStartWith(REFUSED);

    const row = within(screen.getByTestId("pending-writes")).getByRole("listitem");
    expect(row.textContent).toContain(`Dispatch's last answer: "This attempt was forbidden".`);
    await user.click(within(row).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(within(place).queryByRole("alert")).toBeNull();
    expect(place.textContent).not.toContain(UNSURE);
  });
});

const OWN_NOTE = "Only section 2, please.";
const pane = () => screen.getByTestId("inbox-pane");
const REFUSED_ROW = "dispatch.write:";

async function leaveOwnAnswer(note: string, pick: "Approve" | "Request changes"): Promise<void> {
  const user = userEvent.setup();
  const reason = within(pane()).getByLabelText("Reason (required)");
  await user.clear(reason);
  await user.click(reason);
  await user.paste(note);
  await user.click(within(pane()).getByRole("radio", { name: pick }));
}

async function expectOwnAnswer(note: string, pick: "Approve" | "Request changes"): Promise<void> {
  await waitFor(() => expect(pane().textContent).toContain(specFormRefusalBody.refusal));
  expect(pane().textContent?.includes(NEXT_STEP)).toBe(pick === "Request changes");
  expect(within(pane()).getByRole("radio", { name: pick })).toBeChecked();
  const label = pick === "Approve" ? "Note (optional)" : "Reason (required)";
  expect(within(pane()).getByLabelText(label)).toHaveValue(note);
}

async function lookAway(): Promise<void> {
  await selectAsk("ask-b");
  await selectAsk("ask-a");
}

function storedRow(client: QueryClient): { readonly entry: string; readonly name: string } {
  const name = `${REFUSED_ROW}${writesOf(client).rows()[0]?.key}`;
  return { entry: window.sessionStorage.getItem(name) ?? "", name };
}

async function onReloadedPage(
  { entry, name }: ReturnType<typeof storedRow>,
  body: (place: HTMLElement, client: QueryClient) => Promise<void>,
  ask: InboxRow = approval
): Promise<ReturnType<typeof storedRow>> {
  window.sessionStorage.setItem(name, entry);
  resetFormRefusals();
  reloadAnswerDrafts();
  answerDraftsSignedIn("alice");
  const client = signedInClient();
  writesOf(client).resume("alice");
  let left = { entry, name };
  await onPage(
    "the Inbox",
    client,
    async (place) => {
      await body(place, client);
      left = storedRow(client);
    },
    ask
  );
  return left;
}

test.each([
  { note: OWN_NOTE, pages: [1], pick: "Approve", walk: "another question and back" },
  { note: OWN_NOTE, pages: [0, 0], pick: "Approve", walk: "a reload" },
  { note: OWN_NOTE, pages: [2, 1, 1], pick: "Approve", walk: "both, one after the other" },
  {
    note: `${OWN_NOTE}\n\n${specFormRefusalBody.changes_reason}`,
    pages: [1, 1],
    pick: "Request changes",
    walk: "both, with their words above the findings",
  },
] as const)(
  "the note and the choice that a person leaves after the findings stand as they left them: $walk",
  async ({ note, pages, pick }) => {
    answerDraftsSignedIn("alice");
    let left = { entry: "", name: "" };
    const lookAwayTimes = async (times: number) => {
      for (let time = 0; time < times; time++) {
        await lookAway();
        await expectOwnAnswer(note, pick);
      }
    };
    await withKeptAnswer(
      "the Inbox",
      async (place, answers, client) => {
        answers.mockImplementation(() => Promise.reject(specFormRefusal()));
        const retry = await within(place).findByRole("button", { name: "Retry" });
        await userEvent.setup().click(retry);
        await waitFor(() => expect(place.textContent).toContain(FINDINGS));
        expectFindings(place);
        await leaveOwnAnswer(note, pick);
        await lookAwayTimes(pages[0]);
        left = storedRow(client);
      },
      APPROVE
    );
    for (const times of pages.slice(1)) {
      left = await onReloadedPage(left, async () => {
        await expectOwnAnswer(note, pick);
        await lookAwayTimes(times);
      });
    }
  }
);

test("an Approve refused for the form of The Spec while another question is shown gives its findings once, after a reload", async () => {
  answerDraftsSignedIn("alice");
  const refused = Promise.withResolvers<never>();
  answerAskAnswers().mockImplementation(() => refused.promise);
  let left = { entry: "", name: "" };
  await onPage(
    "the Inbox",
    signedInClient(),
    async (place, client) => {
      const user = userEvent.setup();
      await user.click(await within(place).findByRole("radio", { name: "Approve" }));
      await user.click(within(place).getByRole("button", { name: "Answer" }));
      await waitFor(() => expect(writesOf(client).rows()).toHaveLength(1));
      await selectAsk("ask-b");
      await act(async () => refused.reject(specFormRefusal()));
      await waitFor(() => expect(writesOf(client).rows()).toMatchObject([{ status: "refused" }]));
      left = storedRow(client);
    },
    approval
  );
  left = await onReloadedPage(left, async (place) => {
    await waitFor(() => expect(place.textContent).toContain(FINDINGS));
    expectFindings(place);
    await leaveOwnAnswer(OWN_NOTE, "Approve");
  });
  await onReloadedPage(left, () => expectOwnAnswer(OWN_NOTE, "Approve"));
});

test("a choice that the reader takes back after a reload is not filled again from the kept answer", async () => {
  answerDraftsSignedIn("alice");
  const several = inboxIssue("ask-a", "CORE-1", "Which formats?", {
    multiple: true,
    options: [{ label: "Text" }, { label: "Table" }],
  });
  const box = () => within(pane()).findByRole("checkbox", { name: "Text" });
  let left = { entry: "", name: "" };
  await withKeptAnswer(
    "the Inbox",
    async (_place, _answers, client) => {
      expect(await box()).toBeChecked();
      await userEvent.setup().click(await box());
      expect(await box()).not.toBeChecked();
      await lookAway();
      expect(await box()).not.toBeChecked();
      left = storedRow(client);
    },
    { ask: several, selected: ["Text"], text: "" }
  );
  await onReloadedPage(
    left,
    async () => {
      expect(await box()).not.toBeChecked();
    },
    several
  );
});

test("a kept answer refused because the question changed reads the question again once, however often its card is drawn", async () => {
  await withKeptAnswer("the Inbox", async (place, answers, client) => {
    const reads = spyOn(client, "invalidateQueries");
    const readsAgain = () =>
      reads.mock.calls.filter(
        ([filters]) => JSON.stringify(filters?.queryKey) === '["ask-thread","ask-a"]'
      ).length;
    answers.mockImplementation(() =>
      Promise.reject(new ApiError(409, { code: "ASK_EDITED", error: "the question changed" }))
    );
    const changed = "was not saved, because the question changed";
    await userEvent.setup().click(await within(place).findByRole("button", { name: "Retry" }));
    await waitFor(() => expect(place.textContent).toContain(changed));
    expect(readsAgain()).toBe(1);
    await lookAway();
    await waitFor(() => expect(pane().textContent).toContain(changed));
    await lookAway();
    expect(readsAgain()).toBe(1);
  });
});

test.each([
  { answers: "the question on the card", asked_at: null, holds: true, waits: "waits" },
  {
    answers: "an older form of the question",
    asked_at: "2026-10-11T00:00:00Z",
    holds: false,
    waits: "does not wait",
  },
])(
  "Answer $waits for the changed question to be read again when Dispatch refuses a kept answer to $answers",
  async ({ asked_at, holds }) => {
    const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    await withKeptWrite(
      "the Inbox",
      {
        label: "Answer to “Which approach?”",
        request: answerAskRequest("ask-a", answerAskInput({ edited_at: asked_at }, [], TEXT)),
        subject: "answer:ask-a",
      },
      async (place) => {
        answers.mockImplementation(() =>
          Promise.reject(new ApiError(409, { code: "ASK_EDITED", error: "the question changed" }))
        );
        const retry = await within(place).findByRole("button", { name: "Retry" });
        const { promise: read, resolve: land } = Promise.withResolvers<void>();
        spyOn(api, "getInbox").mockImplementation(() => read.then(() => [asked, other]));
        spyOn(api, "getAsk").mockImplementation(() => read.then(() => thread));
        const answer = () => within(pane()).getByRole("button", { name: "Answer" });
        await userEvent.setup().click(retry);
        await waitFor(() => expect(place.textContent).toContain("because the question changed"));
        if (holds) expect(answer()).toHaveAccessibleDescription(QUESTION_CHANGED);
        else expect(answer()).not.toHaveAccessibleDescription(QUESTION_CHANGED);
        land();
        await waitFor(() => expect(answer()).not.toHaveAccessibleDescription(QUESTION_CHANGED));
      }
    );
  }
);

test("a new change of an answer leaves an older refused change, whose words stand nowhere else, in Pending changes", async () => {
  const given = { at: "2026-10-12T00:00:00Z", selected: [], text: "Ship it.", user: "alice" };
  const answered: InboxRow = { ...asked, answer: given, state: "answered" };
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  await withKeptWrite(
    "a card of its own",
    {
      label: "Answer to “Which approach?”",
      request: answerAskRequest("ask-a", answerAskInput(asked, [], "Ship it on Friday.", given)),
      subject: "answer:ask-a",
    },
    async (place, client) => {
      const user = userEvent.setup();
      answers.mockImplementation(() =>
        Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" }))
      );
      await user.click(within(listed()).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(listed().textContent).toContain("not now"));

      answers.mockImplementation(() => new Promise<never>(() => {}));
      await user.click(await within(place).findByRole("button", { name: "Change answer" }));
      const field = within(place).getByLabelText("Your answer");
      await user.clear(field);
      await user.type(field, "Ship it on Monday.");
      await user.click(within(place).getByRole("button", { name: "Save answer" }));
      await waitFor(() =>
        expect(
          writesOf(client)
            .rows()
            .map(({ status }) => status)
        ).toEqual(["refused", "sending"])
      );
    },
    answered
  );
});

test("findings about an older version, asked again from Pending changes, put nothing into the card", async () => {
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  await withKeptWrite(
    "the Inbox",
    {
      about: "artifact-1@2",
      label: "Answer to “Approve the plan?”",
      request: answerAskRequest("ask-a", answerAskInput(approval, ["Approve"], "")),
      subject: "answer:ask-a",
    },
    async (place) => {
      await within(place).findByRole("button", { name: "Retry" });
      answers.mockImplementation(() => Promise.reject(specFormRefusal()));
      await userEvent.setup().click(within(listed()).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(listed().textContent).toContain(specFormRefusalBody.refusal));
      expect(place.textContent).not.toContain(specFormRefusalBody.refusal);
      expect(within(place).getByRole("radio", { name: "Approve" })).toBeChecked();
      expect(within(place).getByLabelText("Note (optional)")).toHaveValue("");
    },
    approval
  );
});
