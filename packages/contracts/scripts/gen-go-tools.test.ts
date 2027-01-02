import { expect, test } from "bun:test";
import { dispatch_ask } from "../src/dispatch-tools/dispatch_ask";
import type { DispatchToolSpec } from "../src/dispatch-tools/shared";
import { renderDispatchTools } from "./gen-go-tools";

test("the Go tool has the nearest, the replaced and the end of a command only where its declaration sets them", () => {
  const file = "dispatch_tool_dispatch_ask_generated.go";
  const spec: DispatchToolSpec = {
    ...dispatch_ask(),
    nearest: { name: "dispatch_comment", why: 'a comment asks for no "answer"' },
    replaces: "dispatch_question",
    until: { ends: "no caller is left", deletedBy: "ABC-1" },
  };
  const plain = renderDispatchTools([dispatch_ask()])[file] ?? "";
  const stated = renderDispatchTools([spec])[file] ?? "";
  const parts = [
    'Nearest: &ToolNearest{Name: "dispatch_comment", Why: "a comment asks for no \\"answer\\""},\n',
    'Replaces: "dispatch_question",\n',
    'Until: &ToolEnd{Ends: "no caller is left", DeletedBy: "ABC-1"},\n',
  ];

  for (const part of parts) expect(stated).toContain(part);
  expect(parts.reduce((text, part) => text.replace(part, ""), stated)).toBe(plain);
});
