import { expect, spyOn, test } from "bun:test";

import { listPage, namedRow } from "../__tests__/document-rows";
import { allArtifacts, nextPlace } from "./artifact-list";
import { ApiError, api } from "./client";

const rows = (count: number) =>
  Array.from({ length: count }, (_, index) =>
    namedRow({ id: `d${index + 1}`, name: `Notes ${index + 1}`, slug: `notes-${index + 1}` })
  );

test("every page of a list is read, each at the place that the page before it names", async () => {
  const held = rows(450);
  const list = spyOn(api, "listArtifacts").mockImplementation(async (query) =>
    listPage(held, query)
  );
  try {
    expect(await allArtifacts({ issue: "CORE-1" })).toEqual(held);
    expect(list.mock.calls).toEqual([
      [{ issue: "CORE-1", limit: 200 }],
      [{ issue: "CORE-1", limit: 200, page_token: "200" }],
      [{ issue: "CORE-1", limit: 200, page_token: "400" }],
    ]);
  } finally {
    list.mockRestore();
  }
});

test("a list with a refused page fails, and shows no part of itself as the whole", async () => {
  const list = spyOn(api, "listArtifacts").mockImplementation(async (query) => {
    if (query.page_token === undefined) return listPage(rows(201), query);
    throw new ApiError(403, { code: "FORBIDDEN", error: "refused" });
  });
  try {
    await expect(allArtifacts({ agent: "ses-1" })).rejects.toThrow("refused");
  } finally {
    list.mockRestore();
  }
});

test("the place of the next page is the token of its address as the server wrote it", () => {
  const token = "eyJhIjoiMjAyNi0wOS0xMFQwMDowMDowMFoifQ==+/";
  const next = `/api/v2/artifacts?project=CORE&page_token=${encodeURIComponent(token)}&limit=50`;
  expect(nextPlace({ next })).toBe(token);
  expect(nextPlace({ next: null })).toBeUndefined();
});
