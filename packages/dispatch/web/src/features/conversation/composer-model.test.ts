import { expect, test } from "bun:test";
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
    expect(agentThreadOf(root)?.target).toBe(targets.length === 1 ? targets[0] : undefined);
  }
);

test.each([["comment"], [null], [undefined]] as const)(
  "a reply to a comment whose form is %s fills in every mention it has now",
  (form) => {
    const both = { mentions: [added("role:b"), written("session:a")], send_key_form: form };
    expect(replyTargets(both)).toEqual(["role:b", "session:a"]);
    expect(agentThreadOf(both)).toBeUndefined();
    const edited = { mentions: [added("session:a")], send_key_form: form };
    expect(agentThreadOf(edited)?.target).toBe("session:a");
  }
);
