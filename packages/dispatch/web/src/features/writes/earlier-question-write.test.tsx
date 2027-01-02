import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { closePage, keptBeforeReload, keptWriteOf, reload } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds, type WriteRequest } from "../../api/client";
import { SECOND_CHANGE_NOTE } from "./write-words";

type AskRoute = (body: unknown, bounds: WriteBounds) => Promise<unknown>;

interface EarlierWrite {
  readonly name: string;
  readonly now: WriteRequest;
  readonly request: WriteRequest;
  readonly subject: string;
}

const TEXT = "The second one. Its port is free.";

const EARLIER: readonly EarlierWrite[] = [
  {
    name: "an answer",
    now: {
      body: { expected_edited_at: null, selected: ["8080"], state: "answered", text: TEXT },
      method: "PUT",
      path: "/api/v2/asks/ask-1/state",
    },
    request: {
      body: { expected_edited_at: null, selected: ["8080"], text: TEXT },
      method: "POST",
      path: "/api/v1/asks/ask-1/answer",
    },
    subject: "answer:ask-1",
  },
];

afterEach(closePage);

async function reloaded({ name, now, request, subject }: EarlierWrite, answer: AskRoute) {
  const before = answerRoute<AskRoute>(request.method, request.path).mockImplementation(
    () => new Promise(() => {})
  );
  const { key, kept } = await keptBeforeReload({ label: name, request, subject });
  before.mockClear();
  const after = answerRoute<AskRoute>(now.method, now.path).mockImplementation(answer);
  reload(key, kept, 1_000);
  return { after, before, key };
}

test.each([...EARLIER])(
  "$name that the earlier page kept, and that never arrived, is made once, at the new address and under its key",
  async (write) => {
    const made = Promise.withResolvers<unknown>();
    const { after, before, key } = await reloaded(write, () => made.promise);

    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    const [body, bounds] = after.mock.calls[0] ?? [];
    expect({ body, key: bounds?.key }).toEqual({
      body: write.now.body,
      key,
    });
    expect(keptWriteOf(key)).toMatchObject({ request: write.now, subject: write.subject });
    await act(async () => made.resolve({}));

    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each([...EARLIER])(
  "$name that arrived without its answer is not made again, and the page says that it may have been saved",
  async (write) => {
    const answered = Promise.withResolvers<unknown>();
    const { after, before } = await reloaded(write, () => answered.promise);

    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    await act(async () =>
      answered.reject(
        new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" })
      )
    );

    const row = await screen.findByRole("listitem");
    await waitFor(() =>
      expect(row.textContent).toContain(`Not confirmed: ${write.name} — it may have been saved.`)
    );
    expect(row.textContent).toContain(SECOND_CHANGE_NOTE);
    expect(within(row).getByRole("button", { name: "Retry" })).toBeVisible();
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each([...EARLIER])(
  "$name that its old address refused as ended is offered again, and its Retry goes to the new address",
  async (write) => {
    const { name: label, now, request, subject } = write;
    answerRoute<AskRoute>(request.method, request.path).mockReturnValue(new Promise(() => {}));
    const { key, kept } = await keptBeforeReload({ label, request, subject });
    const after = answerRoute<AskRoute>(now.method, now.path).mockResolvedValue({});
    const refusal = {
      code: "API_V1_ENDED",
      kind: "api",
      message: "Dispatch was updated.",
      status: 410,
    };
    reload(key, { ...kept, state: { refusal, status: "refused" } });

    const row = await screen.findByRole("listitem");
    expect(row.textContent).toContain(`Not saved: ${label} — Dispatch was updated.`);
    expect(after).not.toHaveBeenCalled();
    await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after.mock.calls.map(([body]) => body)).toEqual([now.body]);
  }
);
