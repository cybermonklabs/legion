import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { noAnswer, refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { useHeaderAncestors } from "./header-ancestors";

test("the path above an issue keeps its titles while the parent's next read gets no answer, and gives the parent's up at a refusal until a read answers", async () => {
  const ofKey = async (key: string) => ({
    ...issueDetails(),
    key,
    parent: key === "CORE-2" ? "CORE-3" : null,
    title: `Title of ${key}`,
  });
  const getIssue = spyOn(api, "getIssue").mockImplementation(ofKey);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 1 } } });
  const wrapper = ({ children }: { readonly children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(() => useHeaderAncestors("CORE-1", "CORE-2"), { wrapper });
  const path = [
    { key: "CORE-3", title: "Title of CORE-3" },
    { key: "CORE-2", title: "Title of CORE-2" },
  ];
  const readAgain = () => act(() => client.invalidateQueries());
  try {
    await waitFor(() => expect(result.current).toEqual(path));

    getIssue.mockClear().mockRejectedValue(noAnswer());
    await readAgain();
    expect(getIssue).toHaveBeenCalled();
    expect(result.current).toEqual(path);

    getIssue.mockRejectedValue(refusal());
    await readAgain();
    expect(result.current).toEqual([{ key: "CORE-2", title: undefined }]);

    getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(result.current).toEqual([{ key: "CORE-2", title: undefined }]);

    getIssue.mockImplementation(ofKey);
    await readAgain();
    expect(result.current).toEqual(path);
  } finally {
    unmount();
    client.clear();
    getIssue.mockRestore();
  }
});
