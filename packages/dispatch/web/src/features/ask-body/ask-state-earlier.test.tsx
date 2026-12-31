import { afterEach, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptBeforeReload, keptWriteOf, reloadWith } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds, type WriteRequest } from "../../api/client";
import "../writes/kinds";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import type { Writes } from "../writes/write-store";

type StateRoute = (id: string, body: unknown, bounds: WriteBounds) => Promise<unknown>;

interface EarlierWrite {
  readonly label: string;
  readonly now: Record<string, unknown>;
  readonly request: WriteRequest;
  readonly subject: string;
}

const TEXT = "The second one.\nIts port is free.";

const answered = (body: Record<string, unknown>): EarlierWrite => ({
  label: "Answer to “Which port?”",
  now: { ...body, state: "answered" },
  request: { body, method: "POST", path: "/api/v1/asks/ask-1/answer" },
  subject: "answer:ask-1",
});

const declined = (body: Record<string, unknown>, now: Record<string, unknown>): EarlierWrite => ({
  label: "Decline of “Which port?”",
  now: { ...now, state: "declined" },
  request: { body, method: "POST", path: "/api/v1/asks/ask-1/decline" },
  subject: "decline:ask-1",
});

const WITH_TEXT: readonly (readonly [string, EarlierWrite])[] = [
  ["an answer", answered({ expected_edited_at: null, selected: ["8080"], text: TEXT })],
  [
    "a change of an answer",
    answered({
      expected_answer_at: "2026-12-31T04:00:00Z",
      expected_edited_at: "2026-12-31T03:00:00Z",
      selected: [],
      text: TEXT,
    }),
  ],
  ["a decline", declined({ note: TEXT }, { reason: TEXT })],
];

const WITHOUT_TEXT: readonly (readonly [string, EarlierWrite])[] = [
  ["an answer by its option", answered({ expected_edited_at: null, selected: ["8080"] })],
  ["a decline without a note", declined({}, {})],
];

const never = () => new Promise<never>(() => {});

const keyReused = () =>
  Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" }));

const lineOf = (row: HTMLElement) => row.querySelector("span")?.textContent;

const notConfirmed = ({ label }: EarlierWrite) =>
  `Not confirmed: ${label} — it may have been saved.`;

const TWICE = ` Dispatch's last answer: "the key names another write". With a Retry, it can be saved twice.`;

let page: { readonly unmount: () => void; readonly writes: Writes } | undefined;

function closePage(): void {
  page?.unmount();
  page?.writes.clear();
  page = undefined;
}

afterEach(closePage);

function reload(key: string, kept: Record<string, unknown>, pressedAgo?: number): void {
  closePage();
  const { client, writes } = reloadWith(key, kept, pressedAgo);
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  page = { unmount, writes };
}

async function keptByTheEarlierPage(write: EarlierWrite) {
  const before = answerRoute<StateRoute>("POST", write.request.path).mockImplementation(never);
  const { key, kept } = await keptBeforeReload(write);
  before.mockClear();
  return { before, key, kept };
}

const now = () => answerRoute<StateRoute>("PUT", "/api/v2/asks/*/state");

test.each([...WITH_TEXT, ...WITHOUT_TEXT])(
  "%s that the earlier page kept, and that never arrived, goes once to the new address under its key",
  async (_name, write) => {
    const { before, key, kept } = await keptByTheEarlierPage(write);
    const landed = Promise.withResolvers<unknown>();
    const after = now().mockImplementation(() => landed.promise);

    reload(key, kept, 1_000);
    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    const [id, body, bounds] = after.mock.calls[0] ?? [];
    expect({ body, id, key: bounds?.key }).toEqual({ body: write.now, id: "ask-1", key });
    expect(page?.writes.rows()[0]).toMatchObject({ keyed: true, subject: write.subject });
    expect(keptWriteOf(key), "kept as the build before this one reads it").toEqual({
      ...kept,
      carried: "PUT",
      pressedAt: expect.any(Number),
      request: {
        body: write.now,
        method: "PUT",
        path: "/api/v2/asks/ask-1/state",
      },
      unseen: "under-key",
    });
    await act(async () => landed.resolve({}));

    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each(WITH_TEXT)(
  "%s that arrived without its answer is not sent as a new one: the page says that it may have been saved and shows its text, also after a second reload",
  async (_name, write) => {
    const { before, key, kept } = await keptByTheEarlierPage(write);
    const after = now().mockImplementation(keyReused);

    reload(key, kept, 1_000);
    const row = await screen.findByRole("listitem");
    await waitFor(() => expect(lineOf(row)).toBe(`${notConfirmed(write)}${TWICE}`));
    expect(within(row).getByRole("note", { name: "Your text:" })).toHaveTextContent(TEXT, {
      normalizeWhitespace: false,
    });
    expect(after.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([key]);

    reload(key, keptWriteOf(key), 1_000);
    const again = await screen.findByRole("listitem");
    expect(lineOf(again)).toBe(`${notConfirmed(write)}${TWICE}`);
    expect(within(again).getByRole("note", { name: "Your text:" })).toBeVisible();
    expect(after).toHaveBeenCalledTimes(1);

    after.mockImplementation(async () => ({}));
    await userEvent.setup().click(within(again).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(2);
    expect(after.mock.calls[1]?.[2].key).not.toBe(key);
    expect(after.mock.calls[1]?.[1]).toEqual(write.now);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each(WITHOUT_TEXT)(
  "%s that arrived without its answer may have been saved too, and the page names no text of the reader's",
  async (_name, write) => {
    const { before, key, kept } = await keptByTheEarlierPage(write);
    const after = now().mockImplementation(keyReused);

    reload(key, kept, 1_000);
    const row = await screen.findByRole("listitem");
    await waitFor(() => expect(lineOf(row)).toBe(`${notConfirmed(write)}${TWICE}`));
    expect(within(row).queryByRole("note")).toBeNull();
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each([...WITH_TEXT, ...WITHOUT_TEXT])(
  "%s that the earlier page kept too long ago to resend may have been saved, and its Retry asks the new address under its key first",
  async (_name, write) => {
    const { before, key, kept } = await keptByTheEarlierPage(write);
    const after = now().mockImplementation(keyReused);

    reload(key, kept);
    const row = await screen.findByRole("listitem");
    expect(lineOf(row)).toStartWith(notConfirmed(write));
    expect(after).not.toHaveBeenCalled();

    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    expect(after.mock.calls[0]?.[2].key).toBe(key);
    const again = await screen.findByRole("listitem");
    await waitFor(() => expect(lineOf(again)).toBe(`${notConfirmed(write)}${TWICE}`));
    expect(before).not.toHaveBeenCalled();
  }
);

test("an answer that names no version of its question, which the new address refuses, stays as the earlier page kept it", async () => {
  const { before, key, kept } = await keptByTheEarlierPage(answered({ text: TEXT }));
  const after = now();

  reload(key, kept, 1_000);
  await waitFor(() => expect(before).toHaveBeenCalledTimes(1));
  expect(before.mock.calls[0]?.at(0)).toEqual({ text: TEXT });
  expect(after).not.toHaveBeenCalled();
});
