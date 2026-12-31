import { afterEach, expect, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, api, type WriteBounds, type WriteRequest } from "../../api/client";
import type { AskRewriteAnswer } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import "../writes/kinds";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { type Writes, writesOf } from "../writes/write-store";
import { Body, openAsk } from "./ask-body-fixture";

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

const RUNNING: AskRewriteAnswer = {
  ...STARTED,
  rewrite: { ...STARTED.rewrite, instructions: "Make it formal." },
  started: false,
};

const never = () => new Promise<never>(() => {});

const keyReused = () =>
  Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" }));

let page:
  | { readonly client: QueryClient; readonly unmount: () => void; readonly writes: Writes }
  | undefined;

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
  page = { client, unmount, writes };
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

test("instructions that a reload sends again while another rewrite runs come back into the box of their question", async () => {
  const { key, kept } = await keptByTheEarlierPage();
  const answered = Promise.withResolvers<AskRewriteAnswer>();
  const after = now().mockImplementation(() => answered.promise);

  reload(key, kept, 1_000);
  await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
  await act(async () => answered.resolve(RUNNING));
  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());

  if (page === undefined) throw new Error("no page is open");
  const ask = { ...openAsk(), id: "ask-1", rewrite: RUNNING.rewrite };
  const { view } = renderCard(<Body ask={ask} />, page.client);
  try {
    const box = await within(view.container).findByRole("textbox", {
      name: "Rewrite with instructions",
    });
    expect(box).toHaveValue(INSTRUCTIONS);
    await userEvent.setup().clear(box);
    expect(box).toHaveValue("");
  } finally {
    view.unmount();
  }
});

test("a Rewrite without instructions that a reload interrupted goes once more under its key", async () => {
  const rewrite = answerRoute<RewriteRoute>("POST", "/api/v2/asks/*/rewrites").mockImplementation(
    never
  );
  const before = signedInClient();
  const { view } = renderCard(
    <Body
      ask={openAsk({ id: "ask-1" })}
      rewrite={(id, bounds, instructions) => api.rewriteAsk(id, bounds, instructions)}
    />,
    before
  );
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    const user = userEvent.setup();
    await user.click(within(view.container).getByRole("button", { name: "More actions" }));
    await user.click(screen.getByRole("menuitem", { name: "Rewrite" }));
    await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(1));
    key = writesOf(before).rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
  } finally {
    view.unmount();
    writesOf(before).clear();
  }
  const landed = Promise.withResolvers<AskRewriteAnswer>();
  rewrite.mockImplementation(() => landed.promise);

  reload(key, kept, 1_000);
  await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(2));
  expect(rewrite.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([key, key]);
  await act(async () => landed.resolve(STARTED));
  await waitFor(() => expect(page?.writes.rows()).toEqual([]));
  expect(rewrite).toHaveBeenCalledTimes(2);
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
