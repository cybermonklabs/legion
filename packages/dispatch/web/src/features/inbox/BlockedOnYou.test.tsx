import { expect, spyOn, test } from "bun:test";

import type { CredentialPendingRow } from "../../api/types";
import { blockedOnYouText, needsYou } from "./BlockedOnYou";
import { issueAsk } from "./inbox-fixture";

function request(record_id: string, requested_at: string): CredentialPendingRow {
  return {
    dispatch_scopes: null,
    identifiers: ["DEMO_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id,
    requested_at,
    session: { enrollment: null, request: null },
  };
}

test("the control shows 1h when the oldest blocking ask opened ninety minutes ago", () => {
  const now = spyOn(Date, "now").mockReturnValue(Date.parse("2026-09-11T01:30:00Z"));
  const asks = [
    issueAsk({ id: "ask-newer", created_at: "2026-09-11T01:10:00Z" }),
    issueAsk({ id: "ask-oldest", created_at: "2026-09-11T00:00:00Z" }),
  ];
  try {
    expect(blockedOnYouText(needsYou(asks, [], "alice"))).toBe(
      "Blocked on you: 2 items, oldest 1h"
    );
  } finally {
    now.mockRestore();
  }
});

// The broker's `requested_at` reaches the SPA verbatim, and the count this rule gives also drives
// the shell's Inbox badges, outside every page's error boundary.
test("a request whose time cannot be read still counts, and the control's age comes from the rest", () => {
  const unreadable = request("record-1", "yesterday");
  const threeHoursAgo = request(
    "record-2",
    new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString()
  );

  expect(blockedOnYouText(needsYou([], [unreadable, threeHoursAgo], "alice"))).toBe(
    "Blocked on you: 2 items, oldest 3h"
  );
  expect(blockedOnYouText(needsYou([], [unreadable], "alice"))).toBe("Blocked on you: 1 item");
});

// INFRA-3921: an expired credential request stays listed until somebody dismisses it, but nobody
// can decide it any more, so nothing waits on the reader there: it is neither counted nor the
// oldest, even when it was asked long before everything else.
test("an expired credential request is neither counted nor the oldest", () => {
  const pending = {
    ...request("record-1", new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString()),
    state: "pending" as const,
  };
  const expired = {
    ...request("record-2", new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString()),
    expires_at: new Date(Date.now() - 24 * 60 * 60 * 1000).toISOString(),
    state: "expired" as const,
  };

  expect(blockedOnYouText(needsYou([], [pending, expired], "alice"))).toBe(
    "Blocked on you: 1 item, oldest 3h"
  );
  // The Inbox draws no Blocked on you control while this count is 0.
  expect(needsYou([], [expired], "alice").count).toBe(0);
});

// One meaning for every count of what waits on the reader: whose turn it is AND whose issue it
// is, whatever the list on screen is filtered to. A credential request is nobody's issue and
// anyone signed in may decide one, so it is counted whether or not the login has resolved.
test("the count is the reader's own questions, and no question before the login resolves", () => {
  // Each person an ask waits on is resolved as the server resolves it (`issueAsk`), so an
  // override that moves the issue's assignee moves that person with it.
  const asks = [
    issueAsk({ id: "ask-mine" }),
    issueAsk({ id: "ask-bob", issue: { assignee: "bob", key: "CORE-2", title: "Bob's" } }),
    issueAsk({ id: "ask-nobody", issue: { assignee: null, key: "CORE-3", title: "Nobody's" } }),
    // A document question belongs to no issue, so it is nobody's.
    issueAsk({ id: "ask-doc", issue: null, issue_key: null }),
    // Waiting on the agent, on the reader's own issue: not the reader's move.
    issueAsk({ id: "ask-agent", waiting_on: "agent" }),
  ];

  // No question is the reader's yet; the credential request waiting on them still counts.
  expect(needsYou(asks, [request("record-1", "yesterday")], undefined).count).toBe(1);
  expect(needsYou(asks, [], "alice").count).toBe(1);
});
