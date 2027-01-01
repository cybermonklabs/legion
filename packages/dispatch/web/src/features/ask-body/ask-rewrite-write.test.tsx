import { afterEach, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptBeforeReload, keptWriteOf, reloadWith } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds, type WriteRequest } from "../../api/client";
import type { AskRewriteAnswer } from "../../api/types";
import "../writes/kinds";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import type { Writes } from "../writes/write-store";

type RewriteRoute = (
  id: string,
  body: { readonly instructions: string },
  bounds: WriteBounds
) => Promise<AskRewriteAnswer>;

const INSTRUCTIONS = "Say it in one sentence.\nName the port.";

const PRESS = {
  label: "Rewrite of “Which port?”",
  subject: "rewrite:ask-1",
} as const;

const EARLIER_REQUEST: WriteRequest = {
  body: { instructions: INSTRUCTIONS },
  method: "POST",
  path: "/api/v1/asks/ask-1/instructed-rewrites",
};

const STARTED: AskRewriteAnswer = {
  ask_id: "ask-1",
  rewrite: {
    at: "2026-12-31T05:00:00Z",
    by: "person",
    instructions: INSTRUCTIONS,
    original: { body: "Which port?" },
    state: "rewriting",
  },
  started: true,
};

const never = () => new Promise<never>(() => {});

const keyReused = () =>
  Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" }));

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

async function keptByTheEarlierPage() {
  const before = answerRoute<RewriteRoute>("POST", EARLIER_REQUEST.path).mockImplementation(never);
  const { key, kept } = await keptBeforeReload({ ...PRESS, request: EARLIER_REQUEST });
  before.mockClear();
  return { before, key, kept };
}

const now = () => answerRoute<RewriteRoute>("POST", "/api/v2/asks/*/instructed-rewrites");

test("a rewrite's instructions that the earlier page kept, and that never arrived, go once to the new address under their key", async () => {
  const { before, key, kept } = await keptByTheEarlierPage();
  const landed = Promise.withResolvers<AskRewriteAnswer>();
  const after = now().mockImplementation(() => landed.promise);

  reload(key, kept, 1_000);
  await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
  const [id, body, bounds] = after.mock.calls[0] ?? [];
  expect({ body, id, key: bounds?.key }).toEqual({
    body: { instructions: INSTRUCTIONS },
    id: "ask-1",
    key,
  });
  await act(async () => landed.resolve(STARTED));

  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  expect(after).toHaveBeenCalledTimes(1);
  expect(before).not.toHaveBeenCalled();
});

test("a rewrite's instructions that arrived without their answer are not sent as new ones: the page says that they may have been saved and shows them, also after a second reload", async () => {
  const { before, key, kept } = await keptByTheEarlierPage();
  const after = now().mockImplementation(keyReused);

  reload(key, kept, 1_000);
  const row = await screen.findByRole("listitem");
  await waitFor(() =>
    expect(row.textContent).toContain(`Not confirmed: ${PRESS.label} — it may have been saved.`)
  );
  expect(within(row).getByRole("note", { name: "Your text:" })).toHaveTextContent(INSTRUCTIONS, {
    normalizeWhitespace: false,
  });
  expect(after.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([key]);

  reload(key, keptWriteOf(key), 1_000);
  const again = await screen.findByRole("listitem");
  expect(again.textContent).toContain(`Not confirmed: ${PRESS.label} — it may have been saved.`);
  expect(within(again).getByRole("note", { name: "Your text:" })).toBeVisible();
  expect(after).toHaveBeenCalledTimes(1);

  after.mockImplementation(async () => STARTED);
  await userEvent.setup().click(within(again).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  expect(after).toHaveBeenCalledTimes(2);
  expect(after.mock.calls[1]?.[2].key).not.toBe(key);
  expect(after.mock.calls[1]?.[1]).toEqual({ instructions: INSTRUCTIONS });
  expect(before).not.toHaveBeenCalled();
});

test("the Retry of a rewrite that the earlier page kept too long ago to resend asks the new address under its key first", async () => {
  const { before, key, kept } = await keptByTheEarlierPage();
  const after = now().mockImplementation(keyReused);

  reload(key, kept);
  const row = await screen.findByRole("listitem");
  expect(row.textContent).toContain(`Not confirmed: ${PRESS.label} — it may have been saved.`);
  expect(within(row).getByRole("note", { name: "Your text:" })).toBeVisible();
  expect(after).not.toHaveBeenCalled();

  await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
  expect(after.mock.calls[0]?.[2].key).toBe(key);
  expect(before).not.toHaveBeenCalled();
});

test("a rewrite that the page kept at its replaced address goes there once, under its key", async () => {
  const request = { ...EARLIER_REQUEST, path: "/api/v2/asks/ask-1/instructed-rewrites" };
  const sent = now().mockImplementation(never);
  const { key, kept } = await keptBeforeReload({ ...PRESS, request });
  sent.mockClear();
  const final = answerRoute<RewriteRoute>("PUT", "/api/v2/asks/*/rewrite");
  const landed = Promise.withResolvers<AskRewriteAnswer>();
  sent.mockImplementation(() => landed.promise);

  reload(key, { ...kept, detail: INSTRUCTIONS, kind: "ask-rewrite" }, 1_000);
  await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
  expect(sent.mock.calls[0]?.[1]).toEqual({ instructions: INSTRUCTIONS });
  expect(sent.mock.calls[0]?.[2].key).toBe(key);
  await act(async () => landed.resolve(STARTED));

  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  expect(sent).toHaveBeenCalledTimes(1);
  expect(final).not.toHaveBeenCalled();
});
