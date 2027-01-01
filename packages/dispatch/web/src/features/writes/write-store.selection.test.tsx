import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { useKeyedWrite } from "./useKeyedWrite";
import { useWriteSelection, writesOf } from "./write-store";

test("a selection reads a change of its writes by the select of its newest render", async () => {
  const client = signedInClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const pressing = renderHook(
    () =>
      useKeyedWrite({
        inline: true,
        label: () => "Save",
        method: "POST",
        subject: () => "save:one",
        write: () => answer.promise,
      }),
    { wrapper }
  );
  const reading = renderHook(
    ({ page }: { page: string }) =>
      useWriteSelection("saves", [{ subject: "save:one" }], (rows) => `${page}: ${rows.length}`),
    { initialProps: { page: "first" }, wrapper }
  );
  try {
    expect(reading.result.current).toBe("first: 0");
    reading.rerender({ page: "newest" });
    act(() => pressing.result.current.mutate());
    await waitFor(() => expect(reading.result.current).toBe("newest: 1"));
  } finally {
    await act(async () => answer.resolve({ id: "saved" }));
    pressing.unmount();
    reading.unmount();
    writesOf(client).clear();
  }
});
