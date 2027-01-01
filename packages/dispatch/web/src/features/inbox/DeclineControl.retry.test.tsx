import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask, AskRead, InboxRow } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { keptBeforeReload, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskDeclines } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { KEPT_ORDERS, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
import { ApiError, api, declineAskRequest, NetworkError } from "../../api/client";
import { useFocusAfterPress } from "../../components/press-focus";
import { declineSubject } from "../ask-body/decline-write";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { AskCard } from "./AskCard";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  rowIds,
  widenToReadingPane,
} from "./inbox-page-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const NOTE = "Not mine to say.";
const UNSURE = "Dispatch has not confirmed your decline: it may have been made.";
const STOPPED = stoppedWriteNote("your decline", "made", {
  method: "POST",
  stopped: new SendStoppedError(),
});
const CHANGED = `${UNSURE} Pressing Decline to answer again sends a new decline.`;

const asked = inboxIssue("ask-a", "CORE-1", "Which approach?");
const other = inboxIssue("ask-b", "CORE-2", "Which format?");
const declined: Ask = {
  ...asked,
  resolution: {
    actor: { id: "alice", kind: "user" },
    at: "2026-09-11T03:00:00Z",
    dispatch_words: "The person chose not to answer this question.",
    kind: "declined",
    reason: NOTE,
  },
  state: "resolved",
};

const lost = () => new NetworkError("/api/v1/asks/ask-a/decline", new TypeError("Failed to fetch"));

function threadOf(ask: Ask): AskRead {
  return {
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
  };
}

function PressRule(): ReactNode {
  useFocusAfterPress(useRef(null));
  return null;
}

type Place = "a card of its own" | "the Inbox";

const PLACES: Place[] = ["the Inbox", "a card of its own"];

interface Page {
  readonly client: QueryClient;
  readonly declines: ReturnType<typeof answerAskDeclines>;
  readonly leaveList: () => void;
  readonly place: () => HTMLElement;
  readonly user: UserEvent;
}

async function onPage(
  where: Place,
  body: (page: Page) => Promise<void>,
  given?: { readonly client: QueryClient; readonly declines: ReturnType<typeof answerAskDeclines> }
): Promise<void> {
  const width = widenToReadingPane();
  const declines = given?.declines ?? answerAskDeclines();
  const inInbox = where === "the Inbox";
  let listed: InboxRow[] = inInbox ? [asked, other] : [other];
  const leaveList = () => {
    listed = [other];
  };
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => listed),
    mockAskReads([asked, other]),
    mockIssueReads(),
  ];
  const client = given?.client ?? signedInClient();
  const { unmount } = renderInbox("/?item=ask-a", {
    beside: (
      <>
        <PressRule />
        <PendingWritesIndicator />
        {inInbox ? null : (
          <section data-testid="own-card">
            <AskCard
              ask={asked}
              getAskThread={async () => threadOf(asked)}
              initialThread={threadOf(asked)}
            />
          </section>
        )}
      </>
    ),
    client,
  });
  const placeId = inInbox ? "inbox-pane" : "own-card";
  const place = () => screen.getByTestId(placeId);
  try {
    await within(await screen.findByTestId(placeId)).findByRole("button", { name: "More actions" });
    await waitFor(() => expect(client.isFetching()).toBe(0));
    await onFakeClock(() => body({ client, declines, leaveList, place, user: userOnFakeClock() }));
  } finally {
    unmount();
    writesOf(client).clear();
    width();
    for (const mock of mocks) mock.mockRestore();
  }
}

async function openDecline({ place, user }: Page): Promise<HTMLElement> {
  await user.click(within(place()).getByRole("button", { name: "More actions" }));
  await user.click(screen.getByRole("menuitem", { name: "Decline to answer" }));
  await tick(0);
  return declineDialog();
}

const declineDialog = () => screen.getByRole("dialog", { name: "Decline to answer" });
const noteField = () => within(declineDialog()).getByLabelText("Note (optional)");
const said = (within_: HTMLElement) =>
  within(within_).getByRole("alert").querySelector("p")?.textContent;
const retryIn = (part: HTMLElement) =>
  within(part).queryByRole("button", { name: /^Retry(ing…)?$/ });
const pendingRow = () => within(screen.getByTestId("pending-writes")).getByRole("listitem");

async function sendDecline(page: Page): Promise<HTMLElement> {
  const dialog = await openDecline(page);
  await page.user.type(noteField(), NOTE);
  await page.user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
  await tick(0);
  expect(page.declines).toHaveBeenCalledTimes(1);
  return dialog;
}

async function keptDecline() {
  const declines = answerAskDeclines().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Decline of “Which approach?”",
    request: declineAskRequest(asked.id, { note: NOTE }),
    subject: declineSubject(asked.id),
  });
  declines.mockClear();
  return { ...reloadWith(key, kept), declines, key };
}

test.each(PLACES)(
  "in %s, the dialog of a stopped decline has a Retry that sends it once more under its key and keeps the focus",
  async (where) => {
    await onPage(where, async (page) => {
      const { client, declines, leaveList, user } = page;
      declines.mockImplementation(() => Promise.reject(lost()));
      const dialog = await sendDecline(page);
      await stopTheLateWrite(client);
      expect(said(dialog)).toBe(STOPPED);

      const answer = Promise.withResolvers<Ask>();
      declines.mockImplementation(() => answer.promise);
      const before = declines.mock.calls.length;
      await user.click(within(dialog).getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(declines).toHaveBeenCalledTimes(before + 1);
      expect(declines.mock.calls.at(-1)?.[1]).toEqual({ note: NOTE });
      expect(declines.mock.calls.at(-1)?.[2].key).toBe(declines.mock.calls[0]?.[2].key);
      expect(said(dialog)).toBe(STOPPED);
      expect(retryIn(dialog)).toHaveFocus();
      expect(retryIn(dialog)).toHaveAttribute("aria-disabled", "true");

      leaveList();
      await act(async () => answer.resolve(declined));
      await tick(1_000);
      expect(screen.queryByRole("dialog", { name: "Decline to answer" })).toBeNull();
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    });
  }
);

test.each(PLACES)(
  "in %s, a decline kept over a reload has a Retry beside the card that sends the same note under its key",
  async (where) => {
    const { client, declines, key } = await keptDecline();
    await onPage(
      where,
      async ({ leaveList, place, user }) => {
        expect(said(place())).toBe(STOPPED);
        const answer = Promise.withResolvers<Ask>();
        declines.mockImplementation(() => answer.promise);
        await user.click(within(place()).getByRole("button", { name: "Retry" }));
        await tick(0);
        expect(declines).toHaveBeenCalledTimes(1);
        expect(declines.mock.calls[0]?.[1]).toEqual({ note: NOTE });
        expect(declines.mock.calls[0]?.[2].key).toBe(key);
        expect(retryIn(place())).toHaveFocus();

        leaveList();
        await act(async () => answer.resolve(declined));
        await tick(1_000);
        expect(screen.queryByTestId("pending-writes")).toBeNull();
        expect(rowIds()).not.toContain("ask-a");
      },
      { client, declines }
    );
  }
);

test.each(PLACES.flatMap((where) => KEPT_ORDERS.map((order) => ({ ...order, where }))))(
  "in $where, a decline kept over a reload says what its row in Pending changes says, sent again by $order",
  async ({ steps, where }) => {
    const { client, declines } = await keptDecline();
    await onPage(
      where,
      ({ place }) =>
        walkKeptRefusals({ client, doubt: UNSURE, place, sent: declines, steps, toldAloud: false }),
      { client, declines }
    );
  }
);

test("a changed note takes the decline's Retry away, and Decline to answer sends it as a new write", async () => {
  const { client, declines, key } = await keptDecline();
  await onPage(
    "the Inbox",
    async (page) => {
      const dialog = await openDecline(page);
      expect(said(dialog)).toBe(STOPPED);
      expect(retryIn(dialog)).toBeInTheDocument();

      await page.user.type(noteField(), "!");
      expect(said(dialog)).toBe(CHANGED);
      expect(retryIn(dialog)).toBeNull();
      await page.user.type(noteField(), "{Backspace}");
      expect(retryIn(dialog)).toBeInTheDocument();

      await page.user.type(noteField(), " Ask Bob.");
      declines.mockResolvedValue(declined);
      page.leaveList();
      await page.user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
      await tick(1_000);
      expect(declines).toHaveBeenCalledTimes(1);
      expect(declines.mock.calls[0]?.[1]).toEqual({ note: `${NOTE} Ask Bob.` });
      expect(declines.mock.calls[0]?.[2].key).not.toBe(key);
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    },
    { client, declines }
  );
});

test("a decline that Dispatch refuses for good after a doubt says both, with no Retry in the dialog or in Pending changes", async () => {
  await onPage("the Inbox", async (page) => {
    const { declines, user } = page;
    declines.mockRejectedValueOnce(lost()).mockRejectedValueOnce(refusedBeforeKey());
    const dialog = await sendDecline(page);
    await tick(2_000);
    expect(declines).toHaveBeenCalledTimes(2);
    expect(said(dialog)).toStartWith(
      `${UNSURE} Dispatch's last answer: "This attempt was forbidden".`
    );

    declines.mockRejectedValueOnce(
      new ApiError(409, { code: "ASK_ANSWERED", error: "the question is closed" })
    );
    await user.click(within(dialog).getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(declines).toHaveBeenCalledTimes(3);
    const lastAnswer = `Dispatch's last answer: "the question is closed".`;
    expect(said(dialog)).toBe(`${UNSURE} ${lastAnswer}`);
    expect(retryIn(dialog)).toBeNull();
    expect(pendingRow().textContent).toContain(lastAnswer);
    expect(retryIn(pendingRow())).toBeNull();
    expect(within(pendingRow()).getByRole("button", { name: "Discard" })).toBeInTheDocument();
  });
});

test.each(PLACES.flatMap((where) => (["a key", "a click"] as const).map((by) => ({ by, where }))))(
  "in $where, a Retry in the decline's dialog by $by that Dispatch refuses for good gives the focus to a control of the dialog",
  async ({ by, where }) => {
    const stopFixup = emulateChromiumFocusFixup();
    try {
      await onPage(where, async (page) => {
        const { declines, user } = page;
        declines.mockRejectedValueOnce(
          new ApiError(403, { code: "FORBIDDEN", error: "not yours to decline" })
        );
        const dialog = await sendDecline(page);
        const retry = within(dialog).getByRole("button", { name: "Retry" });
        const answer = Promise.withResolvers<Ask>();
        declines.mockImplementation(() => answer.promise);
        if (by === "a key") {
          act(() => retry.focus());
          await user.keyboard("{Enter}");
        } else await user.click(retry);
        await tick(1_000);
        expect(retryIn(dialog)).toHaveFocus();

        await act(async () =>
          answer.reject(new ApiError(409, { code: "ASK_ANSWERED", error: "answered already" }))
        );
        await tick(1_000);
        expect(retryIn(declineDialog())).toBeNull();
        expect(declineDialog()).toContainElement(document.activeElement as HTMLElement);
      });
    } finally {
      stopFixup();
    }
  }
);
