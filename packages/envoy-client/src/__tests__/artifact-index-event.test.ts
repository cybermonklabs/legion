import { expect, test } from "bun:test";
import type { DispatchEvent, IssueDetails } from "@legion/contracts/dispatch-api";
import { logSummary } from "../dispatch-commands/render-issue";

// A CLI from before the event type was added can still list the event header, but it does not
// interpret the payload as a version, reply, or link to an item.
test("the CLI log ignores a future event's payload", () => {
  const event = {
    id: 44,
    seq: 3,
    type: "future.indexed",
    issue_key: "CORE-1",
    created_at: "2026-12-02T18:00:00Z",
    actor: { kind: "system", id: "document-settlement" },
    payload: { artifact_id: "not-a-version", references_changed: [{ kind: "issue", id: "OPS-2" }] },
  } as unknown as DispatchEvent;
  const rendered = logSummary({ key: "CORE-1" } as IssueDetails, [event]);
  expect(rendered).toContain("#3 future.indexed");
  expect(rendered).not.toContain("not-a-version");
  expect(rendered).not.toContain("OPS-2");
});
