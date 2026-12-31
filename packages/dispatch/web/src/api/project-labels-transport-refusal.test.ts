import { expect, test } from "bun:test";

import { ApiError, createApiClient } from "./client";
import { queryRetry } from "./query-client";

const path = "/api/v2/projects/SEEN/labels";

function labelsRefusal(body: unknown, status: number) {
  const requests: string[] = [];
  const api = createApiClient(
    async (input) => {
      requests.push(new URL(input.toString(), "http://test").pathname);
      return Response.json(body, { status });
    },
    undefined,
    async () => {}
  );
  return { api, requests };
}

test("a malformed unauthorized label refusal retains its status without retry", async () => {
  const body = { code: "NO_IDENTITY", error: { toString: null } };
  const { api, requests } = labelsRefusal(body, 401);
  const error = await api.getProjectLabels("SEEN").catch((thrown: unknown) => thrown);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({ body, status: 401 });
  expect(queryRetry(0, error)).toBe(false);
  expect(requests).toEqual([path]);
});

test("an array cannot impersonate label route absence", async () => {
  const body = { code: "NO_ROUTE", error: [`no route for GET ${path}`] };
  const { api, requests } = labelsRefusal(body, 404);
  const error = await api.getProjectLabels("SEEN").catch((thrown: unknown) => thrown);
  expect(requests).toEqual([path]);
  expect(error).toBeInstanceOf(ApiError);
  expect(error).toMatchObject({ body, status: 404 });
});
