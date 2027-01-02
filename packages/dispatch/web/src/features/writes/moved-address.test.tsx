import { afterEach, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { closePage, keptBeforeReload, keptWriteOf, reload } from "../../__tests__/reloaded-write";
import { ApiError, api, type WriteMethod, type WriteRequest } from "../../api/client";
import { subscribeEndedRoute } from "../../api/event-compatibility";
import type { CommentRead } from "../../api/types";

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
    now: { path: "/api/v2/comments/m1/deliveries" },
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

interface Sent {
  readonly at: string;
  readonly body: unknown;
  readonly key: string | null;
}

type Answer = () => Promise<Response> | Response;

const made: Answer = () => Response.json({}, { status: 201 });
const ended: Answer = () =>
  Response.json({ code: "API_V1_ENDED", error: "Dispatch was updated." }, { status: 410 });
const keyTaken: Answer = () =>
  Response.json({ code: "KEY_REUSED", error: "the key names another write" }, { status: 422 });
const waiting: Answer = () => new Promise(() => {});

const gone = () => waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());

let served: { readonly mockRestore: () => void } | undefined;

afterEach(() => {
  closePage();
  served?.mockRestore();
});

async function keptAndLoaded(
  write: EarlierWrite,
  answers: { readonly earlier: Answer; readonly now: Answer },
  standing: Record<string, unknown> = {}
) {
  const { label, now, request } = write;
  const earlier = `${request.method} ${request.path}`;
  const next = `${now.method ?? request.method} ${now.path}`;
  const open: Record<string, Answer> = { [earlier]: waiting, [next]: waiting };
  const sent: Sent[] = [];
  served?.mockRestore();
  const answer = async (input: RequestInfo | URL, init?: RequestInit) => {
    const at = `${init?.method ?? "GET"} ${input}`;
    const answered = open[at];
    if (answered === undefined) return Response.json({ error: "unserved" }, { status: 503 });
    const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
    sent.push({ at, body, key: new Headers(init?.headers).get("Idempotency-Key") });
    return answered();
  };
  answer.preconnect = () => {};
  served = spyOn(globalThis, "fetch").mockImplementation(answer);
  const { key, kept } = await keptBeforeReload({ label, request, subject: "earlier" });
  expect(sent.splice(0)).toEqual([{ at: earlier, body: request.body, key }]);
  Object.assign(open, { [earlier]: answers.earlier, [next]: answers.now });
  reload(key, { ...kept, ...standing }, 1_000);
  return {
    key,
    sent,
    toEarlier: { at: earlier, body: request.body, key },
    toNew: { at: next, body: now.body ?? request.body, key },
  };
}

async function expectNotConfirmed(label: string): Promise<void> {
  const row = await screen.findByRole("listitem");
  await waitFor(() =>
    expect(row.textContent).toContain(`Not confirmed: ${label} — it may have been saved.`)
  );
  expect(row.textContent).not.toContain("Not saved");
}

const EVERY = [...UNREADABLE, ...ACTS];

test.each(EVERY)(
  "$request.method $request.path that went out is sent again to that address first, under its key, and ends with its answer",
  async (write) => {
    const { sent, toEarlier } = await keptAndLoaded(write, { earlier: made, now: keyTaken });
    await gone();
    expect(sent).toEqual([toEarlier]);
  }
);

test.each(EVERY)(
  "$request.method $request.path that went out goes on to its new address under the same key once the old one has ended, and asks nobody to reload the page",
  async (write) => {
    let notices = 0;
    const stop = subscribeEndedRoute(() => {
      notices += 1;
    });
    try {
      const { sent, toEarlier, toNew } = await keptAndLoaded(write, { earlier: ended, now: made });
      await gone();
      expect(sent).toEqual([toEarlier, toNew]);
      expect(notices).toBe(0);
    } finally {
      stop();
    }
  }
);

test("a write that never went out goes to its new address at once", async () => {
  const write = UNREADABLE[2] as EarlierWrite;
  const { sent, toNew } = await keptAndLoaded(
    write,
    { earlier: made, now: made },
    { carried: null, sent: false, state: { status: "queued" } }
  );
  await gone();
  expect(sent).toEqual([toNew]);
});

test("a write whose page is loaded again after the old address ended keeps its key and starts at the old address again", async () => {
  const write = ACTS[0] as EarlierAct;
  const { key, sent, toEarlier, toNew } = await keptAndLoaded(write, {
    earlier: ended,
    now: waiting,
  });
  await waitFor(() => expect(sent).toEqual([toEarlier, toNew]));
  reload(key, keptWriteOf(key), 1_000);
  await waitFor(() => expect(sent).toEqual([toEarlier, toNew, toEarlier, toNew]));
});

test("a Retry under a new key goes to the new address alone", async () => {
  const write = UNREADABLE[2] as EarlierWrite;
  const refused: Answer = () =>
    Response.json({ code: "FORBIDDEN", error: "not yours" }, { status: 403 });
  const { key, sent, toEarlier, toNew } = await keptAndLoaded(write, {
    earlier: ended,
    now: refused,
  });
  const retry = await screen.findByRole("button", { name: /^Retry/u });
  expect(sent).toEqual([toEarlier, toNew]);
  await act(async () => retry.click());
  await waitFor(() => expect(sent).toHaveLength(3));
  expect(sent[2]).toEqual({ ...toNew, key: expect.any(String) });
  expect(sent[2]?.key).not.toBe(key);
});

test.each(UNREADABLE)(
  "$request.method $request.path that arrived without its answer is not made again once the old address has ended, and the page says that it may have been saved",
  async (write) => {
    const { sent, toEarlier, toNew } = await keptAndLoaded(write, {
      earlier: ended,
      now: keyTaken,
    });
    await expectNotConfirmed(write.label);
    expect(sent).toEqual([toEarlier, toNew]);
  }
);

test.each(ACTS)(
  "$request.path that arrived without its answer ends as done once the comment shows it, and says nothing",
  async (write) => {
    const read = spyOn(api, "getComment").mockResolvedValue({ comment: write.after, replies: [] });
    try {
      const { sent, toEarlier, toNew } = await keptAndLoaded(write, {
        earlier: ended,
        now: keyTaken,
      });
      await gone();
      expect(read.mock.calls.map(([id]) => id)).toEqual(["c1"]);
      expect(sent).toEqual([toEarlier, toNew]);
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
        const { sent, toEarlier, toNew } = await keptAndLoaded(write, {
          earlier: ended,
          now: keyTaken,
        });
        await expectNotConfirmed(write.label);
        expect(sent).toEqual([toEarlier, toNew]);
      }
      expect(read).toHaveBeenCalledTimes(2);
    } finally {
      read.mockRestore();
    }
  }
);
