import { afterEach, expect, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";

import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import {
  ApiError,
  answerAskRequest,
  declineAskRequest,
  retractAskRequest,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import "../writes/kinds";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import type { Writes } from "../writes/write-store";
import { useHeldDecline } from "./decline-write";

type StateRoute = (id: string, body: unknown, bounds: WriteBounds) => Promise<unknown>;

interface Press {
  readonly label: string;
  readonly request: WriteRequest;
  readonly subject: string;
}

const TEXT = "The second one.\nIts port is free.";

const answered = (request: WriteRequest): Press => ({
  label: "Answer to “Which port?”",
  request,
  subject: "answer:ask-1",
});

const declined = (request: WriteRequest): Press => ({
  label: "Decline of “Which port?”",
  request,
  subject: "decline:ask-1",
});

const never = () => new Promise<never>(() => {});

const refused = () =>
  Promise.reject(new ApiError(409, { code: "ASK_ANSWERED", error: "ask is already answered" }));

const now = () => answerRoute<StateRoute>("PUT", "/api/v2/asks/*/state");

let page: { readonly unmount: () => void; readonly writes: Writes } | undefined;

function closePage(): void {
  page?.unmount();
  page?.writes.clear();
  page = undefined;
}

afterEach(closePage);

function reload(key: string, kept: Record<string, unknown>): QueryClient {
  closePage();
  const { client, writes } = reloadWith(key, kept, 1_000);
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  page = { unmount, writes };
  return client;
}

test.each([
  [
    "an answer",
    answered(answerAskRequest("ask-1", { expected_edited_at: null, selected: [], text: TEXT })),
  ],
  ["a decline", declined(declineAskRequest("ask-1", { reason: TEXT }))],
])(
  "Pending changes gives back the text of %s that Dispatch refused, as it was written",
  async (_name, press) => {
    const after = now().mockImplementation(never);
    const { key, kept } = await keptBeforeReload(press);
    after.mockImplementation(refused);

    reload(key, kept);
    const row = await screen.findByRole("listitem");
    await waitFor(() =>
      expect(row).toHaveTextContent(`Not saved: ${press.label} — ask is already answered`)
    );
    expect(within(row).getByRole("note", { name: "Your text:" })).toHaveTextContent(TEXT, {
      normalizeWhitespace: false,
    });
  }
);

test.each([
  [
    "an answer by its option",
    answered(answerAskRequest("ask-1", { expected_edited_at: null, selected: ["8080"] })),
  ],
  ["a decline without a note", declined(declineAskRequest("ask-1", {}))],
  [
    "a question taken back, whose reason the page wrote",
    declined(retractAskRequest("ask-1", "Taken back.")),
  ],
])("Pending changes names no text of the reader's for %s", async (_name, press) => {
  const after = now().mockImplementation(never);
  const { key, kept } = await keptBeforeReload(press);
  after.mockImplementation(refused);

  reload(key, kept);
  const row = await screen.findByRole("listitem");
  await waitFor(() => expect(row).toHaveTextContent(/^Not saved: /));
  expect(within(row).queryByRole("note")).toBeNull();
});

const EARLIER_ANSWER = answered({
  body: { expected_edited_at: null, selected: [], text: TEXT },
  method: "POST",
  path: "/api/v1/asks/ask-1/answer",
});

const EARLIER_DECLINE = declined({
  body: { note: TEXT },
  method: "POST",
  path: "/api/v1/asks/ask-1/decline",
});

test.each([
  ["an answer", EARLIER_ANSWER],
  ["a decline", EARLIER_DECLINE],
])(
  "%s that the tab kept with its old address goes once to that address under its key",
  async (_name, press) => {
    const before = answerRoute<StateRoute>("POST", press.request.path).mockImplementation(never);
    const { key, kept } = await keptBeforeReload(press);
    before.mockClear();
    const landed = Promise.withResolvers<unknown>();
    before.mockImplementation(() => landed.promise);
    const after = now();

    reload(key, kept);
    await waitFor(() => expect(before).toHaveBeenCalledTimes(1));
    const [body, bounds] = (before.mock.calls[0] ?? []) as unknown as [unknown, WriteBounds];
    expect({ body, key: bounds.key }).toEqual({ body: press.request.body, key });
    await act(async () => landed.resolve({}));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(before).toHaveBeenCalledTimes(1);
    expect(after).not.toHaveBeenCalled();
  }
);

test("a decline that the tab kept with its old address, and that Dispatch refuses, gives its note back to the dialog", async () => {
  const before = answerRoute<StateRoute>("POST", EARLIER_DECLINE.request.path).mockImplementation(
    never
  );
  const { key, kept } = await keptBeforeReload(EARLIER_DECLINE);
  before.mockImplementation(refused);

  const client = reload(key, kept);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(() => useHeldDecline("ask-1"), { wrapper });
  try {
    await waitFor(() => expect(result.current?.note).toBe(TEXT));
  } finally {
    unmount();
  }
});
