import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { activityRetry, api } from "./api";

test("retries a failed initial request and reads the recovered service", async () => {
  const transport = spyOn(globalThis, "fetch")
    .mockRejectedValueOnce(new TypeError("Failed to fetch"))
    .mockResolvedValueOnce(Response.json({ nodes: [{ key: "DEMO-1" }] }));
  const query = new QueryClient();
  try {
    const result = await query.fetchQuery<{ nodes: { key: string }[] }>({
      queryKey: ["tree"],
      queryFn: () => api("/api/tree"),
      retry: activityRetry,
      retryDelay: 1,
    });
    expect(result.nodes[0]?.key).toBe("DEMO-1");
    expect(transport).toHaveBeenCalledTimes(2);
  } finally {
    transport.mockRestore();
    query.clear();
  }
});

test("keeps a missing issue actionable without retrying it", async () => {
  const transport = spyOn(globalThis, "fetch").mockResolvedValueOnce(
    Response.json({ error: "No issue record found for DEMO-2." }, { status: 404 })
  );
  const query = new QueryClient();
  try {
    await expect(
      query.fetchQuery({
        queryKey: ["tree", "DEMO-2"],
        queryFn: () => api("/api/tree?root=DEMO-2"),
        retry: activityRetry,
        retryDelay: 1,
      })
    ).rejects.toThrow("No issue record found for DEMO-2.");
    expect(transport).toHaveBeenCalledTimes(1);
  } finally {
    transport.mockRestore();
    query.clear();
  }
});
