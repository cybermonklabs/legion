import { expect, test } from "bun:test";
import type { CommentDelivery } from "../../api/types";
import { agentThreadOf, replyTargets } from "./composer-model";

const written = (target: string) => ({ target });
const added = (target: string) => ({ added_at: "2026-10-12T00:30:00Z", target });

test.each([
  ["one it was written with", [written("session:a")], ["session:a"]],
  ["one an edit added too", [added("role:b"), written("session:a")], ["session:a"]],
  ["an edit's alone", [added("session:a")], []],
  [
    "several it was written with",
    [written("session:a"), written("role:b")],
    ["session:a", "role:b"],
  ],
])(
  "a reply in the thread of a post that was a message and mentions %s",
  (_name, mentions, targets) => {
    const root = { mentions, moved: true };
    expect(replyTargets(root)).toEqual(targets);
    expect(agentThreadOf(root, [])?.target).toBe(targets.length === 1 ? targets[0] : undefined);
  }
);

// If this test fails because it is brittle, delete it.
test("a reply to a post in an old message's thread goes by the mentions that post was written with", () => {
  const post = { mentions: [added("role:b"), written("session:a")] };
  expect(replyTargets(post, { moved: true })).toEqual(["session:a"]);
  expect(replyTargets(post, {})).toEqual(["role:b", "session:a"]);
});

test("a reply under a comment that was no message has every mention it has now, and no party but in a direct conversation", () => {
  const both = { mentions: [added("role:b"), written("session:a")] };
  expect(replyTargets(both)).toEqual(["role:b", "session:a"]);
  const one = { mentions: [written("session:a")] };
  expect(agentThreadOf(one, [])).toBeUndefined();
  expect(agentThreadOf({ ...one, direct_session_id: null, moved: false }, [])).toBeUndefined();
  expect(agentThreadOf({ ...one, direct_session_id: "a" }, [])?.target).toBe("session:a");
});

function attempt(
  delivery: string,
  created_at: string,
  target: string,
  session_id: string | null = null
): CommentDelivery {
  return { created_at, delivery, session_id, target } as CommentDelivery;
}

// If this test fails because it is brittle, delete it.
test.each([
  ["the newest of the thread, whichever post made it", "session:a", "btw"],
  ["the newest that reached the role the thread is with", "role:b", "aside"],
  ["a Send where nothing went to it yet", "session:never", "steer"],
] as const)("a reply in an agent's thread goes in the mode of %s", (_name, target, delivery) => {
  const root = {
    deliveries: [
      attempt("steer", "2026-10-12T00:00:00Z", "session:a", "a"),
      attempt("aside", "2026-10-12T00:00:01Z", "role:b", "holder"),
    ],
    mentions: [written(target)],
    moved: true,
  };
  const replies = [
    { deliveries: [attempt("btw", "2026-10-12T00:02:00Z", "session:a", "a")] },
    { deliveries: [attempt("aside", "2026-10-12T00:01:00Z", "session:a", "a")] },
    { deliveries: [attempt("steer", "2026-10-12T00:03:00Z", "session:other", "other")] },
    { deliveries: null },
  ];
  expect(agentThreadOf(root, [root, ...replies])).toEqual({ delivery, target });
});

// If this test fails because it is brittle, delete it.
test("a role's attempt that reached the session is one between the two", () => {
  const root = {
    deliveries: [attempt("aside", "2026-10-12T00:00:00Z", "role:b", "a")],
    mentions: [written("session:a")],
    moved: true,
  };
  expect(agentThreadOf(root, [root])?.delivery).toBe("aside");
});
