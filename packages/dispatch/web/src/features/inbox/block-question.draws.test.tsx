import { expect, test } from "bun:test";
import { Buffer } from "node:buffer";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { useBlockQuestion } from "./block-question";

const ARTIFACT = "artifact-1";
const KEY = ["artifact", ARTIFACT, "text-with-blocks"];

function documentOf(first: string, second: string) {
  const blocks = [
    { id: "q1", question: first, option: "A" },
    { id: "q2", question: second, option: "B" },
  ];
  let markdown = "";
  const ranges: { from: number; id: string; to: number; type: string }[] = [];
  for (const block of blocks) {
    const text = `:::ask{#${block.id}}\n${block.question}\n\n- ${block.option}\n:::\n`;
    const from = Buffer.byteLength(markdown);
    markdown += text;
    ranges.push({ from, id: block.id, to: from + Buffer.byteLength(text.trimEnd()), type: "ask" });
    markdown += "\n";
  }
  return { blocks: ranges, markdown };
}

test("a block ask's question reader draws again only when its own block's question changes", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(KEY, documentOf("First question?", "Second question?"));
  let drawn = 0;
  function Question(): ReactNode {
    drawn += 1;
    return (
      <p>{useBlockQuestion({ block_artifact: { id: ARTIFACT }, block_id: "q1" }) ?? "none"}</p>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Question />
    </QueryClientProvider>
  );
  try {
    await screen.findByText("First question?");
    const settled = drawn;
    await act(async () => {
      client.setQueryData(KEY, documentOf("First question?", "Second question, edited?"));
    });
    expect(drawn, "another block's edit does not draw this question again").toBe(settled);
    await act(async () => {
      client.setQueryData(KEY, documentOf("First question, edited?", "Second question, edited?"));
    });
    expect(await screen.findByText("First question, edited?")).toBeTruthy();
  } finally {
    view.unmount();
    client.clear();
  }
});
