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
  "a reply in a thread whose first post has the message form and mentions %s",
  (_name, mentions, targets) => {
    const root = { mentions, send_key_form: "message" } as const;
    expect(replyTargets(root)).toEqual(targets);
    expect(agentThreadOf(root, [])?.target).toBe(targets.length === 1 ? targets[0] : undefined);
  }
);

test.each([["comment"], [null], [undefined]] as const)(
  "a reply to a comment whose form is %s fills in every mention it has now",
  (form) => {
    const both = { mentions: [added("role:b"), written("session:a")], send_key_form: form };
    expect(replyTargets(both)).toEqual(["role:b", "session:a"]);
    expect(agentThreadOf(both, [])).toBeUndefined();
    const edited = { mentions: [added("session:a")], send_key_form: form };
    expect(agentThreadOf(edited, [])?.target).toBe("session:a");
  }
);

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
  };
  expect(agentThreadOf(root, [root])?.delivery).toBe("aside");
});
