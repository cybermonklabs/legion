import { expect, test } from "bun:test";
import { askResultSchema } from "./ask";
import type { Selection } from "./contract";
import { encodeTimelineLink, type TimelineSessionTarget } from "./timeline-link";

const window = { from: "2025-02-13T11:41:00.000Z", to: "2025-02-14T11:41:00.000Z" };
const selection: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };
const target: TimelineSessionTarget = {
  group: "DEMO-1",
  role: "tester",
  host: "host-a",
  session: "session-1",
};

function answerWith(href: string, linked: TimelineSessionTarget) {
  return {
    kind: "exploratory",
    text: "Fixture.",
    receipt: {
      ...selection,
      label: "DEMO-1",
      generation: "generation-1",
      publishedAt: window.to,
      coverage: [
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
      ],
      refreshError: null,
    },
    focus: null,
    queries: [],
    links: [{ kind: "session", label: "DEMO-1 · session-1", href, target: linked }],
  };
}

// Fails if a session link may name one session in its target and open another with its href
// (review T1).
test("a session link's target must be the session its Timeline href opens", () => {
  for (const tab of [undefined, "summary"] as const)
    expect(
      askResultSchema.safeParse(answerWith(encodeTimelineLink(selection, target, tab), target))
        .success
    ).toBe(true);
  for (const other of [
    { ...target, host: "host-b" },
    { ...target, session: "session-2" },
    { ...target, group: "DEMO-2" },
    { ...target, role: null },
  ])
    expect(
      askResultSchema.safeParse(answerWith(encodeTimelineLink(selection, other), target)).success
    ).toBe(false);
  const noSession = `/timeline?${new URLSearchParams({ ...window, root: "DEMO-1", group: "DEMO-1" })}`;
  expect(askResultSchema.safeParse(answerWith(noSession, target)).success).toBe(false);
});
