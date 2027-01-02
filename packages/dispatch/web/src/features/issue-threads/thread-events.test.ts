import { expect, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";

import { writtenEntry } from "./thread-events";

function eventOf(type: string): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-08T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    payload: { id: "entry-1" },
    seq: 1,
    type,
  } as unknown as DispatchEvent;
}

test("only an event that writes an entry of a thread names one, and an event of an unknown type names none", () => {
  expect(writtenEntry(eventOf("comment.created"))).toBe("entry-1");
  expect(writtenEntry(eventOf("comment.edited"))).toBeUndefined();
  expect(writtenEntry(eventOf("future.event"))).toBeUndefined();
});
