import { afterEach, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { closePage, keptBeforeReload, reload } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import {
  ApiError,
  api,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import type { AgentCommentRow } from "../../api/read-shapes";
import type { CommentRead } from "../../api/types";

type Route = (...args: readonly unknown[]) => Promise<unknown>;

interface EarlierWrite {
  readonly label: string;
  readonly now: { readonly body?: unknown; readonly method?: WriteMethod; readonly path: string };
  readonly request: WriteRequest;
}

const TEXT = { body: "Is the rollout green?" };
const AGAIN = { delivery: "btw" };

const UNREADABLE: EarlierWrite[] = [
  {
    label: "Rebuild of spec.md",
    now: { path: "/api/v2/artifacts/a1/rebuilds" },
    request: { body: {}, method: "POST", path: "/api/v1/artifacts/a1/rebuild" },
  },
  {
    label: "New version of spec.md",
    now: { path: "/api/v2/artifacts/a1/versions" },
    request: { body: { summary: "x" }, method: "POST", path: "/api/v1/artifacts/a1/versions" },
  },
  {
    label: "Comment on CORE-1",
    now: { path: "/api/v2/issues/CORE-1/comments" },
    request: { body: TEXT, method: "POST", path: "/api/v1/issues/CORE-1/comments" },
  },
  {
    label: "Comment on spec.md",
    now: { path: "/api/v2/artifacts/a1/comments" },
    request: { body: TEXT, method: "POST", path: "/api/v1/artifacts/a1/comments" },
  },
  {
    label: "Message on CORE-1",
    now: { path: "/api/v2/issues/CORE-1/messages" },
    request: { body: TEXT, method: "POST", path: "/api/v1/issues/CORE-1/messages" },
  },
  {
    label: "Words of a comment",
    now: { path: "/api/v2/comments/c1" },
    request: { body: TEXT, method: "PATCH", path: "/api/v1/comments/c1" },
  },
  {
    label: "Delivery of a comment",
    now: { path: "/api/v2/comments/c1/deliveries" },
    request: { body: AGAIN, method: "POST", path: "/api/v1/comments/c1/deliveries" },
  },
  {
    label: "Delivery of a message",
    now: { path: "/api/v2/messages/m1/deliveries" },
    request: { body: AGAIN, method: "POST", path: "/api/v1/messages/m1/deliveries" },
  },
];

interface EarlierAct extends EarlierWrite {
  readonly after: CommentRead["comment"];
  readonly before: CommentRead["comment"];
}

const OPEN = { id: "c1", resolved: false, suggestion: null } as unknown as CommentRead["comment"];
const RESOLVED = { ...OPEN, resolved: true };
const suggestion = (accepted: boolean | null) =>
  ({ ...OPEN, suggestion: { accepted, replace_with: "New" } }) as CommentRead["comment"];

function actOf(
  act: string,
  state: string,
  before: CommentRead["comment"],
  after: CommentRead["comment"]
): EarlierAct {
  return {
    after,
    before,
    label: `Comment ${state}`,
    now: { body: { state }, method: "PUT", path: "/api/v2/comments/c1/state" },
    request: {
      ...(act === "reopen" ? {} : { body: {} }),
      method: "POST",
      path: `/api/v1/comments/c1/${act}`,
    },
  };
}

const ACTS: EarlierAct[] = [
  actOf("resolve", "resolved", OPEN, RESOLVED),
  actOf("reopen", "open", RESOLVED, OPEN),
  actOf("accept", "accepted", suggestion(null), suggestion(true)),
  actOf("reject", "rejected", suggestion(null), suggestion(false)),
];

const DIRECT: EarlierWrite = {
  label: "Message to Planner",
  now: { path: "/api/v2/agents/planner-session/messages" },
  request: { body: TEXT, method: "POST", path: "/api/v1/agents/planner-session/messages" },
};

const KEY_REUSED = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });

afterEach(closePage);

async function reloaded({ label, now, request }: EarlierWrite, answer: Route) {
  const { method } = request;
  const before = answerRoute<Route>(method, request.path).mockImplementation(
    () => new Promise(() => {})
  );
  const { key, kept } = await keptBeforeReload({ label, request, subject: "earlier" });
  before.mockClear();
  const after = answerRoute<Route>(now.method ?? method, now.path).mockImplementation(answer);
  reload(key, kept, 1_000);
  return { after, before, key };
}

async function keyTaken(write: EarlierWrite) {
  const answered = Promise.withResolvers<unknown>();
  const { after, before, key } = await reloaded(write, () => answered.promise);
  await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
  return {
    answer: () => act(async () => answered.reject(KEY_REUSED)),
    expectSentOnce: () => {
      expect(after).toHaveBeenCalledTimes(1);
      expect(before).not.toHaveBeenCalled();
    },
    key,
  };
}

async function expectNotConfirmed(label: string): Promise<void> {
  const row = await screen.findByRole("listitem");
  await waitFor(() =>
    expect(row.textContent).toContain(`Not confirmed: ${label} — it may have been saved.`)
  );
  expect(row.textContent).not.toContain("Not saved");
}

const gone = () => waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());

test.each([...UNREADABLE, ...ACTS, DIRECT])(
  "$request.method $request.path that an earlier page kept, and that never arrived, is made once, at its new address",
  async (write) => {
    const made = Promise.withResolvers<unknown>();
    const { after, before, key } = await reloaded(write, () => made.promise);

    await waitFor(() => expect(after).toHaveBeenCalledTimes(1));
    const [body, bounds] = after.mock.calls[0] ?? [];
    expect({ body, key: (bounds as WriteBounds | undefined)?.key }).toEqual({
      body: write.now.body ?? write.request.body,
      key,
    });
    await act(async () => made.resolve({}));

    await gone();
    expect(after).toHaveBeenCalledTimes(1);
    expect(before).not.toHaveBeenCalled();
  }
);

test.each(UNREADABLE)(
  "$request.method $request.path that arrived without its answer is not made again, and the page says that it may have been saved",
  async (write) => {
    const taken = await keyTaken(write);
    await taken.answer();
    await expectNotConfirmed(write.label);
    taken.expectSentOnce();
  }
);

test.each(ACTS)(
  "$request.path that arrived without its answer ends as done once the comment shows it, and says nothing",
  async (write) => {
    const read = spyOn(api, "getComment").mockResolvedValue({ comment: write.after, replies: [] });
    try {
      const taken = await keyTaken(write);
      await taken.answer();
      await gone();
      expect(read.mock.calls.map(([id]) => id)).toEqual(["c1"]);
      taken.expectSentOnce();
    } finally {
      read.mockRestore();
    }
  }
);

test.each(ACTS)(
  "$request.path whose key is taken says that it may have been saved where the comment does not show it, or cannot be read",
  async (write) => {
    const read = spyOn(api, "getComment");
    try {
      for (const answer of [
        () => Promise.resolve({ comment: write.before, replies: [] }),
        () => Promise.reject(new ApiError(503, { error: "down" })),
      ]) {
        read.mockImplementation(answer);
        const taken = await keyTaken(write);
        await taken.answer();
        await expectNotConfirmed(write.label);
        taken.expectSentOnce();
      }
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      read.mockRestore();
    }
  }
);

test("a direct text that arrived without its answer ends as sent once its session's conversation holds its key, and else says that it may have been saved", async () => {
  const conversation = (key: string) =>
    [
      { ...OPEN, replies: null, unread: false },
      { ...OPEN, id: "c2", replies: [{ ...OPEN, id: "c3", send_request_key: key }], unread: false },
    ] satisfies AgentCommentRow[];
  const read = spyOn(api, "listAgentComments").mockResolvedValue([]);
  try {
    const held = await keyTaken(DIRECT);
    read.mockResolvedValue(conversation(held.key));
    await held.answer();
    await gone();
    expect(read.mock.calls.map(([session]) => session)).toEqual(["planner-session"]);
    held.expectSentOnce();

    const unseen = await keyTaken(DIRECT);
    read.mockResolvedValue(conversation("another-key"));
    await unseen.answer();
    await expectNotConfirmed(DIRECT.label);
    unseen.expectSentOnce();
  } finally {
    read.mockRestore();
  }
});
