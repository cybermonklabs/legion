import { describe, expect, test } from "bun:test";
import type { CommentThreadFollower, Subscriber } from "@legion/contracts";
import { type FakeDispatchFetch, fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { executeDispatchTool } from "../dispatch-execute";
import { messageFor } from "../errors";

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

const COMMENT = "3f0c8a52-6d1e-4b7a-9c2d-4e8f1a6b7c90";
const PREFIX = "3f0c8a52";

const THREAD_FOLLOWERS = `/api/v1/comments/${COMMENT}/followers`;
const ISSUE_SUBSCRIBERS = "/api/v2/issues/LEG-1/subscribers";

const writer: CommentThreadFollower = {
  session_id: "ses-writer",
  title: "Implement the retry",
  how: "writer",
};

const follower: CommentThreadFollower = { session_id: "ses-follower", title: "", how: "explicit" };

const specWriter: CommentThreadFollower = {
  session_id: "ses-spec",
  title: "Write the retry spec",
  how: "spec",
};

const subscriber: Subscriber = {
  session_id: "ses-subscriber",
  title: "Watch LEG-1 land",
  live: true,
  state: "live",
  last_seen: 1_765_000_000_000,
  topics: ["notifications.dispatch.issue.LEG.LEG-1.>"],
  removable: true,
};

const page = (items: readonly Subscriber[]) => ({
  items,
  total: items.length,
  limit: 200,
  offset: 0,
});

const commentRead = { comment: { id: COMMENT, issue_key: "LEG-1" }, replies: [] };

function runFollowers(
  dispatch: FakeDispatchFetch,
  args: Record<string, unknown>,
  env: Record<string, string> = {}
) {
  return executeDispatchTool({
    tool: "dispatch_followers",
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    env,
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: dispatch.fetchImpl,
    sleep: async () => {},
  });
}

function requests(dispatch: FakeDispatchFetch): string[] {
  return dispatch.calls.map((call) => `${call.method} ${call.url.pathname}`);
}

describe("dispatch followers --comment", () => {
  // If this test fails because it is brittle, delete it.
  test("prints each session the thread lists, then no longer the one that left", async () => {
    const routes: Record<string, unknown> = {
      [THREAD_FOLLOWERS]: { followers: [writer, follower] },
    };
    const dispatch = fakeDispatchFetch({ routes });

    const before = await runFollowers(dispatch, { comment: COMMENT });
    routes[THREAD_FOLLOWERS] = { followers: [writer] };
    const after = await runFollowers(dispatch, { comment: COMMENT });

    expect(requests(dispatch)).toEqual([`GET ${THREAD_FOLLOWERS}`, `GET ${THREAD_FOLLOWERS}`]);
    expect(before.text).toBe(
      [
        `Thread of comment ${COMMENT}: 2 followers`,
        "ses-writer writer Implement the retry",
        "ses-follower explicit -",
      ].join("\n")
    );
    expect(before.details).toEqual({ comment: COMMENT, followers: [writer, follower] });
    expect(after.text).toBe(
      [`Thread of comment ${COMMENT}: 1 followers`, "ses-writer writer Implement the retry"].join(
        "\n"
      )
    );
    expect(after.details).toEqual({ comment: COMMENT, followers: [writer] });
  });

  test("a thread nobody follows prints its summary line alone", async () => {
    const dispatch = fakeDispatchFetch({ routes: { [THREAD_FOLLOWERS]: { followers: [] } } });

    const result = await runFollowers(dispatch, { comment: COMMENT });

    expect(result.text).toBe(`Thread of comment ${COMMENT}: 0 followers`);
  });

  // If this test fails because it is brittle, delete it.
  test("a session the issue's spec credits prints spec as its how", async () => {
    const dispatch = fakeDispatchFetch({
      routes: { [THREAD_FOLLOWERS]: { followers: [writer, specWriter] } },
    });

    const result = await runFollowers(dispatch, { comment: COMMENT });

    expect(result.text).toBe(
      [
        `Thread of comment ${COMMENT}: 2 followers`,
        "ses-writer writer Implement the retry",
        "ses-spec spec Write the retry spec",
      ].join("\n")
    );
  });

  test("a comment Dispatch does not hold prints Dispatch's own refusal, which names the id", async () => {
    const dispatch = fakeDispatchFetch({
      handler: () =>
        Response.json(
          { code: "COMMENT_NOT_FOUND", error: `no comment has the id ${COMMENT}` },
          { status: 404 }
        ),
    });

    const error = await runFollowers(dispatch, { comment: COMMENT }).catch((e: unknown) => e);

    expect(requests(dispatch)).toEqual([`GET ${THREAD_FOLLOWERS}`]);
    expect(messageFor(error)).toBe(`COMMENT_NOT_FOUND: no comment has the id ${COMMENT}`);
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    ["a bare prefix", PREFIX, [`GET /api/v1/comments/${PREFIX}`]],
    [
      "a reference",
      `dispatch://LEG-1/comment/${PREFIX}`,
      ["GET /api/v1/issues/LEG-1/comments", `GET /api/v1/comments/${COMMENT}`],
    ],
  ] as const)(
    "names the thread by %s, and reads its followers under the whole id",
    async (_named, comment, reads) => {
      const dispatch = fakeDispatchFetch({
        routes: {
          [`/api/v1/comments/${PREFIX}`]: commentRead,
          [`/api/v1/comments/${COMMENT}`]: commentRead,
          "/api/v1/issues/LEG-1/comments": [commentRead.comment],
          [THREAD_FOLLOWERS]: { followers: [writer] },
        },
      });

      const result = await runFollowers(dispatch, { comment });

      expect(requests(dispatch)).toEqual([...reads, `GET ${THREAD_FOLLOWERS}`]);
      expect(result.text).toBe(
        [`Thread of comment ${COMMENT}: 1 followers`, "ses-writer writer Implement the retry"].join(
          "\n"
        )
      );
    }
  );

  test("LEGION_ISSUE does not turn a call by comment into a read of the issue", async () => {
    const dispatch = fakeDispatchFetch({
      routes: {
        [THREAD_FOLLOWERS]: { followers: [writer] },
        [ISSUE_SUBSCRIBERS]: page([subscriber]),
      },
    });

    const result = await runFollowers(dispatch, { comment: COMMENT }, { LEGION_ISSUE: "LEG-1" });

    expect(requests(dispatch)).toEqual([`GET ${THREAD_FOLLOWERS}`]);
    expect(result.text).toBe(
      [`Thread of comment ${COMMENT}: 1 followers`, "ses-writer writer Implement the retry"].join(
        "\n"
      )
    );
  });
});

describe("dispatch followers --issue", () => {
  // If this test fails because it is brittle, delete it.
  test("prints each subscriber Dispatch lists, then none once it is gone", async () => {
    const routes: Record<string, unknown> = { [ISSUE_SUBSCRIBERS]: page([subscriber]) };
    const dispatch = fakeDispatchFetch({ routes });

    const before = await runFollowers(dispatch, { issue: "LEG-1" });
    routes[ISSUE_SUBSCRIBERS] = page([]);
    const after = await runFollowers(dispatch, { issue: "LEG-1" });

    expect(requests(dispatch)).toEqual([`GET ${ISSUE_SUBSCRIBERS}`, `GET ${ISSUE_SUBSCRIBERS}`]);
    expect(before.text).toBe(
      ["LEG-1: 1 subscribers", "ses-subscriber live Watch LEG-1 land"].join("\n")
    );
    expect(before.details).toEqual({ issue: "LEG-1", subscribers: [subscriber] });
    expect(after.text).toBe("LEG-1: 0 subscribers");
    expect(after.details).toEqual({ issue: "LEG-1", subscribers: [] });
  });

  test("a subscriber the listener holds no record of prints - for its state and its title", async () => {
    const unregistered: Subscriber = {
      session_id: "ses-gone",
      title: "",
      live: false,
      last_seen: 1_764_000_000_000,
      topics: ["notifications.dispatch.>"],
      removable: false,
      via: "notifications.dispatch.>",
    };
    const dispatch = fakeDispatchFetch({ routes: { [ISSUE_SUBSCRIBERS]: page([unregistered]) } });

    const result = await runFollowers(dispatch, { issue: "LEG-1" });

    expect(result.text).toBe(["LEG-1: 1 subscribers", "ses-gone - -"].join("\n"));
  });

  test("marks a subscriber with an open request to end its subscription, and no other", async () => {
    const leaving: Subscriber = {
      ...subscriber,
      session_id: "ses-leaving",
      live: false,
      state: "stopped",
      last_seen: subscriber.last_seen - 60_000,
      unsubscribe_requested: true,
    };
    const dispatch = fakeDispatchFetch({
      routes: { [ISSUE_SUBSCRIBERS]: page([subscriber, leaving]) },
    });

    const result = await runFollowers(dispatch, { issue: "LEG-1" });

    expect(result.text).toBe(
      [
        "LEG-1: 2 subscribers",
        "ses-subscriber live Watch LEG-1 land",
        "ses-leaving stopped Watch LEG-1 land (unsubscribe requested)",
      ].join("\n")
    );
  });

  test.each([
    {
      followers: [subscriber],
      text: [
        "LEG-1: 1 or more subscribers",
        "ses-subscriber live Watch LEG-1 land",
        "An agent may be missing from this list: Envoy could not read what every agent follows.",
      ],
      where: "after the one subscriber it lists",
    },
    {
      followers: [],
      text: [
        "An agent may be missing from this list: Envoy could not read what every agent follows.",
      ],
      where: "alone where it lists none",
    },
  ])("says $where that an agent may be missing", async ({ followers, text }) => {
    const dispatch = fakeDispatchFetch({
      routes: { [ISSUE_SUBSCRIBERS]: { ...page(followers), incomplete: true } },
    });

    const result = await runFollowers(dispatch, { issue: "LEG-1" });

    expect(result.text).toBe(text.join("\n"));
    expect(result.details).toEqual({ incomplete: true, issue: "LEG-1", subscribers: followers });
  });

  test("an external reference prints the key Dispatch resolves it to", async () => {
    const dispatch = fakeDispatchFetch({
      routes: {
        "/api/v2/issues": { items: [{ key: "LEG-1" }], total: 1, limit: 50, offset: 0 },
        [ISSUE_SUBSCRIBERS]: page([subscriber]),
      },
    });

    const result = await runFollowers(dispatch, { issue: "acme/infra#12" });

    expect(dispatch.paths).toEqual([
      "/api/v2/issues?ref=acme%2Finfra%2312",
      `${ISSUE_SUBSCRIBERS}?limit=200&offset=0`,
    ]);
    expect(result.text).toBe(
      ["LEG-1: 1 subscribers", "ses-subscriber live Watch LEG-1 land"].join("\n")
    );
  });

  test("with neither argument, LEGION_ISSUE names the issue", async () => {
    const dispatch = fakeDispatchFetch({ routes: { [ISSUE_SUBSCRIBERS]: page([subscriber]) } });

    const result = await runFollowers(dispatch, {}, { LEGION_ISSUE: "LEG-1" });

    expect(requests(dispatch)).toEqual([`GET ${ISSUE_SUBSCRIBERS}`]);
    expect(result.text).toBe(
      ["LEG-1: 1 subscribers", "ses-subscriber live Watch LEG-1 land"].join("\n")
    );
  });
});

describe("dispatch followers refuses before any request", () => {
  test.each([
    [
      "both a comment and an issue",
      { comment: COMMENT, issue: "LEG-1" },
      "Name exactly one of comment and issue: comment for the sessions that follow a comment thread, issue for the sessions subscribed to an issue.",
    ],
    [
      "neither, where no LEGION_ISSUE names an issue",
      {},
      "issue is required; supply issue or set LEGION_ISSUE",
    ],
    [
      "a comment that is no comment reference",
      { comment: `dispatch://LEG-1/ask/${COMMENT}` },
      "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference",
    ],
  ] as const)("a call naming %s", async (_named, args, problem) => {
    const dispatch = fakeDispatchFetch({
      routes: {
        [THREAD_FOLLOWERS]: { followers: [writer] },
        [ISSUE_SUBSCRIBERS]: page([subscriber]),
      },
    });

    const refusal = runFollowers(dispatch, args);

    await expect(refusal).rejects.toThrow("dispatch followers was not called: 1 problem");
    await expect(refusal).rejects.toThrow(problem);
    expect(dispatch.calls).toEqual([]);
  });
});
