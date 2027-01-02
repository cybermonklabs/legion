import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { answerStillOut, useReferenceQuery } from "./reference-queries";

function drawCounter(queryKey: readonly string[], answer: () => Promise<{ title: string }>) {
  const drawn = { count: 0 };
  function Reader(): ReactNode {
    drawn.count += 1;
    const read = useReferenceQuery({ queryKey: [...queryKey], queryFn: answer });
    return <output>{answerStillOut(read) ? "waiting" : (read?.data?.title ?? "none")}</output>;
  }
  return { Reader, drawn };
}

test("a reference read's reader does not draw again when its answer is fetched again unchanged", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let answers = 0;
  const { Reader, drawn } = drawCounter(["reference-refetch", "same"], async () => {
    answers += 1;
    return { title: "Same title" };
  });
  const view = render(
    <QueryClientProvider client={client}>
      <Reader />
    </QueryClientProvider>
  );
  try {
    await screen.findByText("Same title");
    const settled = drawn.count;
    await act(() => client.refetchQueries({ queryKey: ["reference-refetch", "same"] }));
    expect(answers).toBe(2);
    expect(drawn.count, "the reader is not drawn again").toBe(settled);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a reference read's reader still waits on its first answer and draws the answer once it comes", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const held = Promise.withResolvers<{ title: string }>();
  const { Reader } = drawCounter(["reference-refetch", "first"], () => held.promise);
  const view = render(
    <QueryClientProvider client={client}>
      <Reader />
    </QueryClientProvider>
  );
  try {
    expect(await screen.findByText("waiting")).toBeTruthy();
    await act(async () => held.resolve({ title: "Arrived" }));
    expect(await screen.findByText("Arrived")).toBeTruthy();
  } finally {
    view.unmount();
    client.clear();
  }
});
