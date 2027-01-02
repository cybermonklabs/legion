import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { ApiError, NetworkError } from "../../api/client";
import { type NewIssueWrite, useFiling } from "./new-issue";

const CONTEXT = {
  block: "",
  blocks: [],
  issue: "",
  issues: [],
  path: "/projects/DEMO",
  project: "DEMO",
  selection: "",
  session: "",
};

const WRITE = {
  context: CONTEXT,
  login: "alice",
  mode: undefined,
  words: "the export drops the last row",
};

test("a filing whose answer was lost keeps its key through a later refusal, so the next Try again files no second issue", async () => {
  const keys: string[] = [];
  const answers: readonly (() => Promise<{ readonly id: string }>)[] = [
    () => Promise.reject(new NetworkError("/api/v2/going-runs", new TypeError("Failed to fetch"))),
    () => Promise.reject(new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" })),
    () => Promise.resolve({ id: "run-1" }),
  ];
  const file = (sent: NewIssueWrite) => {
    keys.push(sent.key);
    return (answers[keys.length - 1] ?? answers[2] ?? (() => Promise.resolve({ id: "run-1" })))();
  };
  const { result } = renderHook(() => useFiling(file));
  for (let press = 0; press < 3; press += 1) {
    await act(async () => {
      await result.current.send(WRITE)?.catch(() => undefined);
    });
  }
  expect(keys).toHaveLength(3);
  expect(keys[1], "a retry after the lost answer").toBe(keys[0]);
  expect(keys[2], "a retry after the refusal that followed the lost answer").toBe(keys[0]);
});
