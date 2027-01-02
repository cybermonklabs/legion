import { beforeAll, expect, spyOn, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useStatementExcerpts } from "./useStatementExcerpts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const REF = "dispatch://CORE-1/spec#b-p1";
const TASK = ":::plan_task{#p1}\nShip it on Friday.\n:::";
const CALLOUT = ':::callout{#p1 kind="note" title="Watch the relay"}\nShip it on Friday.\n:::';

test.each([
  ["a plan task", TASK, undefined, "Ship it on Friday.", false],
  ["a plan task with its body's tree", TASK, "Ship it on Friday.", "Ship it on Friday.", true],
  ["a callout", CALLOUT, undefined, "Ship it on Friday.", false],
  ["a callout with its body's tree", CALLOUT, "Ship it on Friday.", "Ship it on Friday.", true],
  ["a callout with its whole tree", CALLOUT, CALLOUT, "Ship it on Friday.", true],
  [
    "a callout whose title is not its first sentence",
    ':::callout{#p1 title="Extra words"}\nStart of the callout. See dispatch://RR-1.\n:::',
    "Start of the callout. See dispatch://RR-1.",
    "Start of the callout. See dispatch://RR-1.",
    true,
  ],
  [
    "a callout with a marked title and no body",
    ':::callout{#p1 title="Keep *markers* and [square]"}\n:::',
    undefined,
    "Keep \\*markers\\* and \\[square\\]",
    false,
  ],
  [
    "a plan task cut inside its opener, with its body's tree",
    `:::plan_task{#p1 serves="${"dispatch://CORE-1/spec#b-r1 ".repeat(20)}`,
    "Ship it on Friday.",
    "",
    true,
  ],
  [
    "a callout cut inside its title",
    ':::callout{#p1 title="Watch the re',
    undefined,
    "Watch the re",
    false,
  ],
  [
    "a plan task of more than 480 characters",
    `:::plan_task{#p1}\n${"x".repeat(450)} dispatch://CORE-1/spec and more\n:::`,
    undefined,
    "x".repeat(450),
    false,
  ],
] as const)(
  "a statement that is %s reads as the words a person wrote",
  async (_, name, body, words, kept) => {
    const text_tree = body === undefined ? undefined : displayTree(body);
    const targets = spyOn(api, "getReferenceTargets").mockResolvedValue({
      targets: [{ gone: false, kind: "block", name, ref: REF, text_tree }],
    });
    const shaped = {
      changed_since_tie: false,
      created_at: "2026-11-01T00:00:00Z",
      created_version: 1,
      from_block: "why",
      stale: false,
      to: graphNode({ block_id: "p1", id: "CORE-1/spec#p1", kind: "block", ref: REF }),
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const hook = renderHook(() => useStatementExcerpts([{ shaped: [shaped] }]), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    });
    try {
      await waitFor(() => expect(hook.result.current.statementOf(REF).text).toBe(words));
      expect(hook.result.current.statementOf(REF).text_tree).toBe(kept ? text_tree : undefined);
    } finally {
      hook.unmount();
      targets.mockRestore();
    }
  }
);

test("a statement cut inside its opener keeps a body tree that opens with literal colons", async () => {
  const intro = ":::plan_task{unfinished. See dispatch://RR-1.";
  const tree = displayTree(`\\${intro}`);
  const [paragraph] = (tree?.content ?? []) as DisplayTree[];
  expect(paragraph?.type).toBe("paragraph");
  expect(((paragraph?.content ?? []) as DisplayTree[])[0]?.text).toContain(
    ":::plan_task{unfinished."
  );
  const fullOpener = `:::plan_task{#p1 serves="${Array.from(
    { length: 50 },
    (_, n) => `dispatch://CORE-1/spec#b-r${n}`
  ).join(" ")}"}`;
  const name = fullOpener.slice(0, 480);
  const targets = spyOn(api, "getReferenceTargets").mockResolvedValue({
    targets: [{ gone: false, kind: "block", name, ref: REF, text_tree: tree }],
  });
  const shaped = {
    changed_since_tie: false,
    created_at: "",
    created_version: 1,
    from_block: "why",
    stale: false,
    to: graphNode({ block_id: "p1", id: "CORE-1/spec#p1", kind: "block", ref: REF }),
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(() => useStatementExcerpts([{ shaped: [shaped] }]), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    await waitFor(() => expect(hook.result.current.statementOf(REF).text_tree).toBe(tree));
    expect(hook.result.current.statementOf(REF).text).toBe("");
  } finally {
    hook.unmount();
    targets.mockRestore();
  }
});
