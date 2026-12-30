import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { answerAskRequest, api } from "../../api/client";
import type { AskRead, InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { answerAskInput } from "./answer-ask";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import { inboxIssue, mockIssueReads, renderInbox, widenToReadingPane } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const UNSURE = "Dispatch has not confirmed your answer: it may have been saved.";
const REFUSED = `${UNSURE} Dispatch's last answer: "This attempt was forbidden".`;
const TEXT = "Ship it today.";

const asked: InboxRow = inboxIssue("ask-a", "CORE-1", "Which approach?");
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

async function withKeptAnswer(
  where: "a card of its own" | "the Inbox",
  body: (place: HTMLElement) => Promise<void>
): Promise<void> {
  const answers = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Answer to “Which approach?”",
    request: answerAskRequest(asked.id, answerAskInput(asked, [], TEXT)),
    subject: `answer:${asked.id}`,
  });
  answers.mockImplementation(() => Promise.reject(refusedBeforeKey()));
  const { client } = reloadWith(key, kept);
  const inInbox = where === "the Inbox";
  const width = widenToReadingPane();
  const mocks = [
    spyOn(api, "getInbox").mockResolvedValue(inInbox ? [asked] : []),
    mockAskReads([asked]),
    mockIssueReads(),
  ];
  const { unmount } = renderInbox(inInbox ? "/?item=ask-a" : "/", {
    beside: (
      <>
        <PendingWritesIndicator />
        {inInbox ? null : (
          <section data-testid="own-card">
            <AskCard ask={asked} getAskThread={async () => thread} initialThread={thread} />
          </section>
        )}
      </>
    ),
    client,
  });
  try {
    await body(await screen.findByTestId(inInbox ? "inbox-pane" : "own-card"));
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
      expect((await within(place).findByRole("alert")).textContent).toBe(REFUSED);
    });
  }
);

test("Discard in Pending changes ends the Inbox's words about a kept answer that was refused again", async () => {
  await withKeptAnswer("the Inbox", async (place) => {
    const user = userEvent.setup();
    await user.click(await within(place).findByRole("button", { name: "Retry" }));
    expect((await within(place).findByRole("alert")).textContent).toBe(REFUSED);

    const row = within(screen.getByTestId("pending-writes")).getByRole("listitem");
    expect(row.textContent).toContain(`Dispatch's last answer: "This attempt was forbidden".`);
    await user.click(within(row).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(within(place).queryByRole("alert")).toBeNull();
    expect(place.textContent).not.toContain(UNSURE);
  });
});
