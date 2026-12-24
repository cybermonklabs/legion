import { expect, spyOn, test } from "bun:test";
import { DISPATCH_EVENT_TYPES } from "@legion/contracts/dispatch-api-constants";

import { eventRefreshTargets } from "./event-refresh";
import * as pageReads from "./page-read-refresh";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

/** An event of `type` on CORE-1 whose payload names the issue, the viewer and one of its
 *  documents, and nothing else. */
function eventOf(type: string): DispatchEvent {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-12-17T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: true,
    payload: { artifact: { id: "artifact-1", slug: "spec" }, key: "CORE-1", login: "alice" },
    project: "CORE",
    seq: 1,
    type,
  };
  // Each type's payload is wider than these cases read; the refresh reads the envelope here.
  return event as unknown as DispatchEvent;
}

test("page-read targets join the targets of every event type, user_state.updated included", () => {
  const sentinel: RefreshTarget = { queryKey: ["page-read", "sentinel"] };
  const targets = spyOn(pageReads, "pageReadRefreshTargets").mockReturnValue([sentinel]);
  try {
    // A read mark made in another tab of the same person, as the feed delivers it: the event
    // names the project and no issue, and the owner rules end on it early.
    const readMark = {
      ...eventOf("user_state.updated"),
      issue_key: null,
      payload: {
        changed: ["last_read_seq"],
        login: "alice",
        state: { dismissed: [], last_read_seq: 9, pinned: false, seq: 2 },
      },
    } as unknown as DispatchEvent;
    expect(eventRefreshTargets(readMark, "alice")).toContainEqual(sentinel);

    const reached: string[] = [];
    const unread: string[] = [];
    for (const type of DISPATCH_EVENT_TYPES) {
      let found: RefreshTarget[];
      try {
        found = eventRefreshTargets(eventOf(type), "alice");
      } catch {
        // An owner rule that needs more of its payload than this envelope names refuses it; it
        // is read below as a type the case could not reach, never as a pass.
        unread.push(type);
        continue;
      }
      if (found.some((target) => target === sentinel)) reached.push(type);
    }
    expect(unread).toEqual([]);
    expect(reached).toEqual([...DISPATCH_EVENT_TYPES]);
    expect(targets).toHaveBeenCalledWith(readMark, "alice");
  } finally {
    targets.mockRestore();
  }
});
