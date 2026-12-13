import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";

import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { ApiError, api } from "../../api/client";
import type { Issue } from "../../api/types";
import { writesOf } from "../writes/write-store";
import { fileNewIssue } from "./new-issue";

// The bar files the words a person typed as an issue's title, which is one line of characters,
// so the label of the create holds them as written: an inline formula keeps its dollars. The
// create is refused once the label is read, so the filing ends with no write left out.
test("write-label: the palette's new-issue label holds the typed title as its characters, dollars included", async () => {
  const create = Promise.withResolvers<Issue>();
  const createIssue = spyOn(api, "createIssue").mockReturnValue(create.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const writes = writesOf(client);
  const filed = fileNewIssue(writes, {
    project: "CORE",
    settings: { label: "", session: "" },
    words: READING_MATH_LINE,
  }).catch((error: unknown) => error);
  try {
    await waitFor(() => expect(writes.rows()).toHaveLength(1));
    expect(writes.rows()[0]?.label).toBe(`New issue “${READING_MATH_LINE}”`);
  } finally {
    create.reject(new ApiError(409, { code: "PROJECT_LOCKED", error: "the project is held" }));
    await filed;
    writes.clear();
    client.clear();
    createIssue.mockRestore();
  }
});
