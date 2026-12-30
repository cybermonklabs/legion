import { afterEach, expect, test } from "bun:test";
import type { AgentStreamSubagent, AgentStreamSubagentsFrame } from "@legion/contracts";
import { cleanup, renderHook } from "@testing-library/react";

import { SEEN_SUBAGENTS_KEPT, useSeenSubagents } from "./subagent-opener";

afterEach(cleanup);

function listed(seq: number, subagents: AgentStreamSubagent[]): AgentStreamSubagentsFrame {
  return { kind: "subagents", seq, subagents, v: 1 };
}

function child(index: number, state: AgentStreamSubagent["state"] = "completed") {
  return { id: `c-${index}`, state, title: `Child ${index}` };
}

test("the view remembers the newest state it saw of each child up to its bound, and forgets them for another session", () => {
  const { rerender, result } = renderHook(
    ({ frame, session }: { frame: AgentStreamSubagentsFrame; session: string }) =>
      useSeenSubagents(session, frame),
    { initialProps: { frame: listed(1, [child(0, "running"), child(1)]), session: "s1" } }
  );
  rerender({ frame: listed(2, [child(0)]), session: "s1" });
  rerender({ frame: listed(3, []), session: "s1" });
  expect(result.current.get("c-0")?.state).toBe("completed");
  expect(result.current.get("c-1")?.state).toBe("completed");

  const many = Array.from({ length: SEEN_SUBAGENTS_KEPT }, (_, index) => child(index + 2));
  rerender({ frame: listed(4, many), session: "s1" });
  expect(result.current.size).toBe(SEEN_SUBAGENTS_KEPT);
  expect(result.current.has("c-0")).toBe(false);
  expect(result.current.has("c-1")).toBe(false);
  expect(result.current.has(`c-${SEEN_SUBAGENTS_KEPT + 1}`)).toBe(true);

  rerender({ frame: listed(5, [child(0)]), session: "s2" });
  expect([...result.current.keys()]).toEqual(["c-0"]);
});
