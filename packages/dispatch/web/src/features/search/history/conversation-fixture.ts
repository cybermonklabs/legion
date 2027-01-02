import type { GoingConversation } from "@legion/contracts/dispatch-api-v2";

export function conversation(shape: Partial<GoingConversation> = {}): GoingConversation {
  return {
    at: "2026-12-29T09:00:00Z",
    context: { block: "", issue: "DEMO-15", path: "/issues/DEMO-15", project: "DEMO" },
    id: "run-1",
    kept_until: "2027-01-05T09:00:00Z",
    latest: "run-1",
    latest_context: { block: "", issue: "DEMO-15", path: "/issues/DEMO-15", project: "DEMO" },
    latest_title: "Summarise this week's reviews in BET",
    level: "deep",
    mode: "ask",
    offers: [],
    plan: null,
    state: "working",
    stop_reason: null,
    title: "Summarise this week's reviews in BET",
    turn_count: 1,
    ...shape,
  };
}
