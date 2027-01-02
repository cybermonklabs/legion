import { afterEach, expect, test } from "bun:test";
import type { AskRewriteAnswer } from "@legion/contracts/dispatch-api-v2";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { closePage, keptBeforeReload, keptWriteOf, reload } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds, type WriteRequest } from "../../api/client";
import "../writes/kinds";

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

afterEach(closePage);

async function keptByTheEarlierPage() {
  const before = answerRoute<RewriteRoute>("POST", EARLIER_REQUEST.path).mockImplementation(never);
  const { key, kept } = await keptBeforeReload({ ...PRESS, request: EARLIER_REQUEST });
  before.mockClear();
  return { before, key, kept };
}

const now = () => answerRoute<RewriteRoute>("POST", "/api/v2/asks/*/instructed-rewrites");

test("a rewrite's instructions that the earlier page kept, and that never arrived, are sent once, as today's rewrite, under their key", async () => {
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

  const landed = Promise.withResolvers<AskRewriteAnswer>();
  after.mockImplementation(() => landed.promise);
  await userEvent.setup().click(within(again).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(after).toHaveBeenCalledTimes(2));
  const anew = after.mock.calls[1]?.[2].key ?? "";
  expect(anew).not.toBe(key);
  expect(after.mock.calls[1]?.[1]).toEqual({ instructions: INSTRUCTIONS });
  expect(keptWriteOf(anew).request).toEqual({
    body: { instructions: INSTRUCTIONS },
    method: "POST",
    path: "/api/v2/asks/ask-1/instructed-rewrites",
  });
  await act(async () => landed.resolve(STARTED));
  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  expect(after).toHaveBeenCalledTimes(2);
  expect(before).not.toHaveBeenCalled();
});

test("a rewrite that the earlier page kept and that Dispatch refuses under its key is shown as not saved", async () => {
  const { key, kept } = await keptByTheEarlierPage();
  now().mockImplementation(() =>
    Promise.reject(new ApiError(409, { code: "ASK_CLOSED", error: "the ask is closed" }))
  );

  reload(key, kept, 1_000);
  const row = await screen.findByRole("listitem");
  await waitFor(() => expect(row.textContent).toContain("the ask is closed"));
  expect(row.textContent).not.toContain("it may have been saved");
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
