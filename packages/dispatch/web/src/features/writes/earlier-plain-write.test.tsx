import { afterEach, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { closePage, keptBeforeReload, reload } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds, type WriteRequest } from "../../api/client";

type EarlierRoute = (body: unknown, bounds: WriteBounds) => Promise<unknown>;

interface EarlierWrite {
  readonly label: string;
  readonly now: string;
  readonly request: WriteRequest;
  readonly subject?: string;
}

const EARLIER: EarlierWrite[] = [
  {
    label: "New issue “Name the port”",
    now: "/api/v2/issues",
    request: {
      body: { project: "CORE", title: "Name the port" },
      method: "POST",
      path: "/api/v1/issues",
    },
  },
  {
    label: "Rebuild of spec.md",
    now: "/api/v2/artifacts/artifact-1/rebuilds",
    request: { body: {}, method: "POST", path: "/api/v1/artifacts/artifact-1/rebuild" },
    subject: "artifact-1",
  },
  {
    label: "New version of spec.md",
    now: "/api/v2/artifacts/artifact-1/versions",
    request: {
      body: { summary: "Name the port" },
      method: "POST",
      path: "/api/v1/artifacts/artifact-1/versions",
    },
    subject: "artifact-1",
  },
];

afterEach(closePage);

async function reloaded({ label, now, request, subject }: EarlierWrite, answer: EarlierRoute) {
  const before = answerRoute<EarlierRoute>("POST", request.path).mockImplementation(
    () => new Promise(() => {})
  );
  const { key, kept } = await keptBeforeReload({ label, request, subject });
  before.mockClear();
  const after = answerRoute<EarlierRoute>("POST", now).mockImplementation(answer);
  reload(key, kept, 1_000);
  return { after, before, key };
}

test.each(EARLIER)(
  "$label that the earlier page kept, and that never arrived, is made once, at the new address",
  async (write) => {
    const made = Promise.withResolvers<unknown>();
    const { after, before, key } = await reloaded(write, () => made.promise);

    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    expect(after.mock.calls[0]).toEqual([write.request.body, expect.objectContaining({ key })]);
    await act(async () => made.resolve({}));

    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each(EARLIER)(
  "$label that arrived without its answer is not made again, and the page says that it may have been saved",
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
      expect(row.textContent).toContain(`Not confirmed: ${write.label} — it may have been saved.`)
    );
    expect(row.textContent).not.toContain("Not saved");
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);
