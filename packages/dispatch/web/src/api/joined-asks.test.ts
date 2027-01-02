import { expect, test } from "bun:test";
import type { IssueAskRow } from "@legion/contracts";

import { anchoredAsk } from "../features/margin/margin-fixture";
import { joinedAsks } from "./joined-asks";

const at = (minute: number) => `2026-09-20T00:0${minute}:00Z`;

const row = (id: string, minute: number, change: Partial<IssueAskRow> = {}): IssueAskRow => ({
  ...anchoredAsk,
  created_at: at(minute),
  id,
  last_reply: null,
  ...change,
});

const answered = (id: string, minute: number): IssueAskRow =>
  row(id, minute, {
    answer: { at: at(9), selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  });

test("a question in both lists counts once, in its later state, whichever list has it", () => {
  const reworded = row("q2", 2, { edited_at: at(8), question: "In new words?" });
  const { asks } = joinedAsks(
    [answered("q1", 1), row("q2", 2), row("q4", 4)],
    [row("q1", 1), reworded, row("q3", 3)]
  );
  expect(asks).toEqual([answered("q1", 1), reworded, row("q3", 3), row("q4", 4)]);
});

test("either list shows alone, and the questions are final only with both", () => {
  const list = [row("q1", 1)];
  expect(joinedAsks(undefined, list)).toEqual({ asks: list, final: false });
  expect(joinedAsks(list, undefined)).toEqual({ asks: list, final: false });
  expect(joinedAsks(list, [])).toEqual({ asks: list, final: true });
});
