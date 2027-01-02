import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { eventRefreshTargets } from "./event-refresh";

function postEvent(type: string, onDocument: boolean): DispatchEvent {
  const event = {
    actor: { id: "alice", kind: "user" },
    artifact_id: onDocument ? "33333333-4444-4555-8666-777777777777" : null,
    created_at: "2026-11-23T00:00:00Z",
    id: 1,
    issue_key: onDocument ? null : "CORE-1",
    notify: true,
    payload: {
      id: "11111111-2222-4333-8444-555555555555",
      issue_key: onDocument ? null : "CORE-1",
    },
    project: "CORE",
    seq: 1,
    type,
  };
  return event as unknown as DispatchEvent;
}

function refreshesPersonPage(event: DispatchEvent): boolean {
  const key = ["people", "alice", "nodes"];
  return eventRefreshTargets(event, "bob").some((target) =>
    target.queryKey.every((part, index) => JSON.stringify(part) === JSON.stringify(key[index]))
  );
}

for (const type of ["message.edited", "message.deleted"]) {
  test(`a ${type} of a post on an issue reads every person's page again`, () => {
    expect(refreshesPersonPage(postEvent(type, false))).toBe(true);
  });
}

for (const type of ["comment.edited", "comment.deleted"]) {
  for (const onDocument of [false, true]) {
    test(`a ${type} of a comment on ${onDocument ? "a project document" : "an issue"} reads every person's page again`, () => {
      expect(refreshesPersonPage(postEvent(type, onDocument))).toBe(true);
    });
  }
}
