import type { IssueCheckIn } from "../api/client";

export function issueCheckIn(thread_id: string): IssueCheckIn {
  return {
    id: "check-in-1",
    interval_hours: 4,
    mark: { kind: "", since: null },
    next_due_at: "2027-01-01T16:00:00.123456Z",
    now: "2027-01-01T12:00:00.000000Z",
    owner: "alice",
    prompt: "What is ready to ship?",
    session_id: "planner",
    session_title: "Release bot",
    state: "active",
    thread_id,
  };
}
