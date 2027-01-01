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

interface Instructions {
  readonly instructions: string;
}

type RewriteRoute = (
  id: string,
  body: Instructions | undefined,
  bounds: WriteBounds
) => Promise<AskRewriteAnswer>;

const INSTRUCTIONS = "Say it in one sentence.\nName the port.";

const PRESS = {
  label: "Rewrite of “Which port?”",
  subject: "rewrite:ask-1",
} as const;

interface EarlierPress {
  readonly body?: Instructions;
  readonly keptAs: Readonly<Record<string, unknown>>;
  readonly path: string;
}

const EARLIER_PRESSES: readonly EarlierPress[] = [
  {
    body: { instructions: INSTRUCTIONS },
    keptAs: { detail: null, kind: "write" },
    path: "/api/v1/asks/ask-1/instructed-rewrites",
  },
  { keptAs: { detail: null, kind: "write" }, path: "/api/v1/asks/ask-1/rewrites" },
  {
    body: { instructions: INSTRUCTIONS },
    keptAs: { detail: INSTRUCTIONS, kind: "ask-rewrite" },
    path: "/api/v2/asks/ask-1/instructed-rewrites",
  },
  { keptAs: { detail: null, kind: "ask-rewrite" }, path: "/api/v2/asks/ask-1/rewrites" },
];

const STARTED: AskRewriteAnswer = {
  ask_id: "ask-1",
  rewrite: {
    at: "2026-12-31T05:00:00Z",
    by: "person",
    original: { body: "Which port?" },
    state: "rewriting",
  },
  started: true,
};

const NOT_CONFIRMED = `Not confirmed: ${PRESS.label} — it may have been saved.`;

const CLOSED = "only an open question is rewritten";
const NOT_SAVED = `Not saved: ${PRESS.label} — ${CLOSED}`;

const never = () => new Promise<never>(() => {});

const keyReused = () =>
  Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" }));

const closed = () => Promise.reject(new ApiError(409, { code: "ASK_NOT_OPEN", error: CLOSED }));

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

async function keptByTheEarlierPage({ keptAs, ...sent }: EarlierPress) {
  const request: WriteRequest = { ...sent, method: "POST" };
  const before = answerRoute<RewriteRoute>("POST", request.path).mockImplementation(never);
  const { key, kept } = await keptBeforeReload({ ...PRESS, request });
  before.mockClear();
  return { before, key, kept: { ...kept, ...keptAs } };
}

const now = () => answerRoute<RewriteRoute>("PUT", "/api/v2/asks/*/rewrite");

function expectWords({ body }: EarlierPress, row: HTMLElement): void {
  const words = within(row).queryByRole("note", { name: "Your text:" });
  if (body === undefined) expect(words).toBeNull();
  else expect(words).toHaveTextContent(INSTRUCTIONS, { normalizeWhitespace: false });
}

for (const press of EARLIER_PRESSES) {
  test(`${press.path}: a rewrite that an earlier page sent, and that never arrived, goes once to the final address under its key`, async () => {
    const { before, key, kept } = await keptByTheEarlierPage(press);
    const landed = Promise.withResolvers<AskRewriteAnswer>();
    const after = now().mockImplementation(() => landed.promise);

    reload(key, kept, 1_000);
    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    const [id, body, bounds] = after.mock.calls[0] ?? [];
    expect({ body, id, key: bounds?.key }).toEqual({ body: press.body, id: "ask-1", key });
    await act(async () => landed.resolve(STARTED));

    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  });

  test(`${press.path}: a rewrite that an earlier page kept and never sent goes once to the final address under its key, and a refusal says that it is not saved`, async () => {
    const { before, key, kept } = await keptByTheEarlierPage(press);
    const after = now().mockImplementation(closed);

    reload(key, { ...kept, carried: null, sent: false, state: { status: "queued" } }, 1_000);
    const row = await screen.findByRole("listitem");
    await waitFor(() => expect(row.textContent).toContain(NOT_SAVED));
    expectWords(press, row);
    expect(after).toHaveBeenCalledTimes(1);
    const [id, body, bounds] = after.mock.calls[0] ?? [];
    expect({ body, id, key: bounds?.key }).toEqual({ body: press.body, id: "ask-1", key });
    expect(before).not.toHaveBeenCalled();
  });

  test(`${press.path}: a rewrite that arrived without its answer is not sent as a new one: the page says that it may have been saved, also after a second reload`, async () => {
    const { before, key, kept } = await keptByTheEarlierPage(press);
    const after = now().mockImplementation(keyReused);

    reload(key, kept, 1_000);
    const row = await screen.findByRole("listitem");
    await waitFor(() => expect(row.textContent).toContain(NOT_CONFIRMED));
    expectWords(press, row);
    expect(after.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([key]);

    reload(key, keptWriteOf(key), 1_000);
    const again = await screen.findByRole("listitem");
    expect(again.textContent).toContain(NOT_CONFIRMED);
    expectWords(press, again);
    expect(after).toHaveBeenCalledTimes(1);

    after.mockImplementation(async () => STARTED);
    await userEvent.setup().click(within(again).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(2);
    expect(after.mock.calls[1]?.[2].key).not.toBe(key);
    expect(after.mock.calls[1]?.[1]).toEqual(press.body);
    expect(before).not.toHaveBeenCalled();
  });

  test(`${press.path}: the Retry of a rewrite that an earlier page sent too long ago to resend asks the final address under its key first`, async () => {
    const { before, key, kept } = await keptByTheEarlierPage(press);
    const after = now().mockImplementation(keyReused);

    reload(key, kept);
    const row = await screen.findByRole("listitem");
    expect(row.textContent).toContain(NOT_CONFIRMED);
    expectWords(press, row);
    expect(after).not.toHaveBeenCalled();

    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    expect(after.mock.calls[0]?.[2].key).toBe(key);
    expect(before).not.toHaveBeenCalled();
  });

  test(`${press.path}: a rewrite that Dispatch refused there stays not saved, and its Retry is a new write at the final address`, async () => {
    const { before, key, kept } = await keptByTheEarlierPage(press);
    const after = now().mockImplementation(async () => STARTED);
    const refusal = { code: "ASK_NOT_OPEN", kind: "api", message: CLOSED, status: 409 };

    reload(key, { ...kept, state: { refusal, status: "refused" } }, 1_000);
    const row = await screen.findByRole("listitem");
    expect(row.textContent).toContain(NOT_SAVED);
    expectWords(press, row);
    expect(after).not.toHaveBeenCalled();

    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(1);
    expect(after.mock.calls[0]?.[1]).toEqual(press.body);
    expect(after.mock.calls[0]?.[2].key).not.toBe(key);
    expect(before).not.toHaveBeenCalled();
  });
}

test("a rewrite that the page kept at the final address stays its own: a refusal of its second send is the verdict", async () => {
  const after = now().mockImplementation(never);
  const { key, kept } = await keptBeforeReload({
    ...PRESS,
    request: {
      body: { instructions: INSTRUCTIONS },
      method: "PUT",
      path: "/api/v2/asks/ask-1/rewrite",
    },
  });
  after.mockClear();
  after.mockImplementation(closed);

  reload(key, { ...kept, detail: INSTRUCTIONS, kind: "ask-rewrite" }, 1_000);
  const row = await screen.findByRole("listitem");
  await waitFor(() => expect(row.textContent).toContain(NOT_SAVED));
  expect(after.mock.calls.map(([, , bounds]) => bounds.key)).toEqual([key]);
});
