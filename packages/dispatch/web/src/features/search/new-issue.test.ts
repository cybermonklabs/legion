import { afterEach, expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { ApiError, NetworkError } from "../../api/client";
import { resetFiling } from "../going/page/filing-store";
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
  place: { context: CONTEXT, scope: undefined },
  project: "DEMO",
  words: "the export drops the last row",
};

afterEach(() => {
  act(() => resetFiling());
});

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

test("a filing refused outright with no lost answer before it gives its key up, so words sent again are a new filing", async () => {
  const keys: string[] = [];
  const file = (sent: NewIssueWrite) => {
    keys.push(sent.key);
    return keys.length === 1
      ? Promise.reject(new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" }))
      : Promise.resolve({ id: "run-1" });
  };
  const { result } = renderHook(() => useFiling(file));
  for (let press = 0; press < 2; press += 1) {
    await act(async () => {
      await result.current.send(WRITE)?.catch(() => undefined);
    });
  }
  expect(keys).toHaveLength(2);
  expect(keys[1], "a send after the refusal").not.toBe(keys[0]);
});

test("after a lost answer, the same words sent from a wider scope send the first filing again under its key", async () => {
  const sent: NewIssueWrite[] = [];
  const file = (write: NewIssueWrite) => {
    sent.push(write);
    return sent.length === 1
      ? Promise.reject(new NetworkError("/api/v2/going-runs", new TypeError("Failed to fetch")))
      : Promise.resolve({ id: "run-1" });
  };
  const narrow = { ...WRITE, context: { ...CONTEXT, issue: "DEMO-7", path: "/issues/DEMO-7" } };
  const { result } = renderHook(() => useFiling(file));
  await act(async () => {
    await result.current.send(narrow)?.catch(() => undefined);
  });
  let started: Awaited<ReturnType<typeof result.current.send>>;
  await act(async () => {
    started = await result.current.send(WRITE);
  });
  expect(sent).toHaveLength(2);
  expect(sent[1]?.key, "the key of the second send").toBe(sent[0]?.key);
  expect(sent[1]?.context, "the scope of the second send").toEqual(narrow.context);
  expect(started?.write.context, "the scope the filing was made in").toEqual(narrow.context);
});

async function sentAgainWithMode(
  first: NewIssueWrite["mode"],
  now: NewIssueWrite["mode"]
): Promise<readonly NewIssueWrite[]> {
  const sent: NewIssueWrite[] = [];
  const file = (write: NewIssueWrite) => {
    sent.push(write);
    return sent.length === 1
      ? Promise.reject(new NetworkError("/api/v2/going-runs", new TypeError("Failed to fetch")))
      : Promise.resolve({ id: "run-1" });
  };
  const { result } = renderHook(() => useFiling(file));
  await act(async () => {
    await result.current.send({ ...WRITE, mode: first })?.catch(() => undefined);
  });
  await act(async () => {
    await result.current.send({ ...WRITE, mode: now });
  });
  return sent;
}

test("after a lost answer, a bar that now shows Ask sends the filing again with Ask under its key", async () => {
  const sent = await sentAgainWithMode("auto_review", "ask");
  expect(sent[1]?.key).toBe(sent[0]?.key);
  expect(sent[1]?.mode, "the mode sent again").toBe("ask");
});

test("after a lost answer, a bar that now shows a looser mode sends the filing again with the mode it was first sent with", async () => {
  expect((await sentAgainWithMode("ask", "auto_review"))[1]?.mode, "from Ask to Auto-review").toBe(
    "ask"
  );
  expect((await sentAgainWithMode(undefined, "auto_review"))[1]?.mode, "from the saved mode").toBe(
    undefined
  );
  expect((await sentAgainWithMode("auto_review", undefined))[1]?.mode, "to a mode not read").toBe(
    "auto_review"
  );
});
