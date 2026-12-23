import { afterEach, expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS, JSON_REQUEST_MAX_BYTES, utf8Bytes } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { jump, onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { answerPriorityPatches, PRIORITY_TITLE_CHANGED } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { prioritiesQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { PatchPriorityInput, Priorities, Priority } from "../../api/types";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ofKind, type Write, writesOf } from "../writes/write-store";
import type { WriteAnswer } from "./field-arrival";
import {
  aheadOf,
  expectedText,
  pressedText,
  priorityTextWrite,
  settledText,
  type TextChain,
  usePriorityWrites,
} from "./priority-writes";

let fresh = 0;

function press(chain: TextChain | undefined, text: string, from: string, drawn = 0) {
  fresh += 1;
  const ahead = aheadOf(chain, from, drawn);
  const expected = expectedText(ahead, from);
  return { chain: pressedText(ahead, fresh, text, expected), expected, press: fresh };
}

test("a write pressed while one is out names the text of the one out, which the server holds by its turn", () => {
  const first = press(undefined, "One", "Old");
  const second = press(first.chain, "Two", "Old");
  expect(second.expected).toBe("One");
  expect(press(settledText(second.chain, first.press, 0), "Three", "Old").expected).toBe("Two");
});

test("once a write lands, the next names its text until a read answered since is drawn, and then the text the field took in from it", () => {
  const first = press(undefined, "One", "Old");
  const landed = settledText(first.chain, first.press, 1);
  expect(press(landed, "Two", "Old", 1).expected).toBe("One");
  expect(press(landed, "Two", "One", 2).expected).toBe("One");
  expect(press(landed, "Two", "Old", 2).expected).toBe("Old");
});

test("once an edit starts from another person's text, its write names that text", () => {
  const first = press(undefined, "One", "Old");
  const landed = settledText(first.chain, first.press, 1);
  expect(press(landed, "Two", "Written elsewhere", 1).expected).toBe("Written elsewhere");
});

test("an edit started from another person's text while a write is out names that text, and the next goes after it", () => {
  const first = press(undefined, "One", "Old");
  const over = press(first.chain, "Mine", "Written elsewhere");
  expect(over.expected).toBe("Written elsewhere");
  expect(press(over.chain, "Mine, again", "Written elsewhere").expected).toBe("Mine");
});

test("a write that ends any way but landing leaves the chain", () => {
  const first = press(undefined, "One", "Old");
  const ended = settledText(first.chain, first.press);
  expect(ended).toEqual([]);
  expect(press(ended, "Two", "Old").expected).toBe("Old");
  const second = press(first.chain, "Two", "Old");
  expect(press(settledText(second.chain, first.press), "Three", "Old").expected).toBe("Old");
});

const BODY: Priorities = {
  priorities: [],
  work_under_no_priority: { by_project: null, count: 0, issues: null },
  priority_work_parked: { by_priority: null, count: 0, issues: null },
};

const SAVED: Priority = {
  id: "p1",
  title: "One",
  description: "",
  owner: "",
  rank: "n",
  state: "live",
  made_at: "2026-11-10T09:00:00Z",
  made_by: { kind: "user", id: "alice" },
};

function showing(title: string): Priorities {
  const work = {
    by_status: null,
    claimed: 0,
    closed_last_7_days: 0,
    newest_event_at: null,
    open_asks: 0,
  };
  return { ...BODY, priorities: [{ ...SAVED, title, work }] };
}

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  localStorage.clear();
});

function pageWrites(shown: readonly string[] = [], Client: typeof QueryClient = QueryClient) {
  const whoami = { event_head: "0", kind: "user" as const, login: "alice" };
  const viewer = spyOn(api, "whoAmI").mockResolvedValue(whoami);
  const reads: { resolve: (body: Priorities) => void }[] = [];
  const listing = spyOn(api, "listPriorities").mockImplementation(() => {
    const read = Promise.withResolvers<Priorities>();
    reads.push(read);
    return read.promise;
  });
  const answers: { reject: (refusal: Error) => void; resolve: (saved: Priority) => void }[] = [];
  const patches = answerPriorityPatches().mockImplementation(() => {
    const answer = Promise.withResolvers<Priority>();
    answers.push(answer);
    return answer.promise;
  });
  const newClient = () => {
    const made = new Client({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    made.setQueryData(["whoami"], whoami);
    return made;
  };
  const client = newClient();
  const draw = (ids: readonly string[], on: QueryClient = client) =>
    renderHook(
      () => {
        useQuery(prioritiesQuery());
        return usePriorityWrites(ids);
      },
      {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client: on }, children),
      }
    );
  const hook = draw(shown);
  const others: { unmount: () => void }[] = [];
  let drawn = true;
  restores.push(() => {
    if (drawn) hook.unmount();
    for (const other of others) other.unmount();
    client.clear();
    for (const spy of [viewer, listing, patches]) spy.mockRestore();
  });
  const sent = () => patches.mock.calls.map(([, input]) => input);
  const answer = async (index: number, refused: boolean | ApiError) => {
    await waitFor(() => expect(answers.length).toBeGreaterThan(index));
    await act(async () => {
      if (refused === false) answers[index]?.resolve(SAVED);
      else
        answers[index]?.reject(
          refused === true
            ? new ApiError(409, { code: "PRIORITY_CHANGED", error: PRIORITY_TITLE_CHANGED.message })
            : refused
        );
      await settle();
    });
  };
  const drawAnother = (ids: readonly string[], on: QueryClient = client) => {
    const other = draw(ids, on);
    others.push(other);
    return other;
  };
  const reloaded = () => {
    const after = newClient();
    restores.push(() => after.clear());
    const store = writesOf(after);
    act(() => store.resume("alice"));
    return { after, store };
  };
  return {
    answer,
    client,
    kept: (held: string) => hook.result.current.kept("p1", "title", held),
    keep: (texts: readonly string[]) => act(() => hook.result.current.keep("p1", "title", texts)),
    drawAnother,
    readCount: () => reads.length,
    undraw: () => {
      drawn = false;
      hook.unmount();
    },
    stopLate: async (index: number) => {
      const writes = writesOf(client);
      await tick(SEND_DEADLINE_MS + 1_000);
      const late = writes.rows().find((row) => row.status === "late");
      expect(late?.status).toBe("late");
      act(() => {
        writes.stop(late?.id ?? 0);
      });
      await answer(index, UNAVAILABLE);
      const stopped = writes.rows().find((row) => row.id === late?.id);
      expect(stopped?.status).toBe("refused");
      return stopped;
    },
    read: async (index: number, title?: string) => {
      await waitFor(() => expect(reads.length).toBeGreaterThan(index));
      await act(async () => {
        reads[index]?.resolve(title === undefined ? BODY : showing(title));
        await settle();
      });
    },
    reload: () => reloaded().store,
    reloadShowing: (ids: readonly string[]) => {
      const { after, store } = reloaded();
      return { page: drawAnother(ids, after), store };
    },
    rename: (title: string, from: string, on = from, id = "p1"): Promise<WriteAnswer> => {
      let answered = Promise.resolve<WriteAnswer>("refused");
      act(() => {
        answered = hook.result.current.rename(id, title, from, on, "Rename the priority");
      });
      return answered;
    },
    describe: (description: string, from: string, on = from): Promise<WriteAnswer> => {
      let answered = Promise.resolve<WriteAnswer>("refused");
      act(() => {
        answered = hook.result.current.describe("p1", description, from, on, "Description");
      });
      return answered;
    },
    sentAt: async (index: number) => {
      await waitFor(() => expect(sent().length).toBeGreaterThan(index));
      return sent()[index];
    },
    sentCount: () => sent().length,
    keyAt: (index: number) => patches.mock.calls[index]?.[2].key,
  };
}

test("a write pressed over another person's text names it, and a write still out before it is no write it goes after", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0);
  void rename("One", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "One" });
  void rename("Mine", "Bob");
  await answer(0, true);
  expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "One"] }, title: "Mine" });
  void rename("Mine, again", "Bob");
  await answer(1, false);
  expect(await sentAt(2)).toEqual({ expected: { title: ["Mine", "Bob"] }, title: "Mine, again" });
});

test("a write that landed is named no more once a read answered after it: an edit started from a text before it then names that text", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0);
  void rename("One", "Old");
  await answer(0, false);
  await read(1);
  void rename("Two", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: "Old" }, title: "Two" });
});

test("a write pressed before the page read what landed goes after it, and that read leaves the write still out to go after", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  void rename("One", "Old");
  await answer(0, false);
  void rename("Two", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: ["One", "Old"] }, title: "Two" });
  await read(1, "One");
  void rename("Three", "One");
  await answer(1, false);
  expect(await sentAt(2)).toEqual({ expected: { title: ["Two", "One"] }, title: "Three" });
});

test("a write that landed while a read was out is named still once that read answers with the text before it", async () => {
  const { answer, read, rename, sentAt } = pageWrites([], DispatchQueryClient);
  await read(0, "Old");
  void rename("A", "Old");
  await answer(0, false);
  void rename("AB", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
  await answer(1, false);
  await read(1, "A");
  void rename("ABC", "A");
  expect(await sentAt(2)).toEqual({ expected: { title: ["AB", "A"] }, title: "ABC" });
});

test("a write that landed while the event feed's read was out is named once that read answers with the text before it", async () => {
  const { answer, client, read, rename, sentAt } = pageWrites([], DispatchQueryClient);
  await read(0, "Old");
  void rename("A", "Old");
  await sentAt(0);
  act(() => {
    void client.invalidateQueries({ queryKey: ["priorities"] });
  });
  await answer(0, false);
  await read(1, "Old");
  void rename("B", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "B" });
});

const inputRefused = () =>
  new ApiError(400, { code: "PRIORITY_INPUT", error: "the title is longer than a title may be" });

const writerRefused = () =>
  new ApiError(403, { code: "FORBIDDEN", error: "this credential may not write priorities" });

const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

const listRefused = () =>
  new ApiError(400, { code: "INVALID_JSON", error: "the body is not the JSON it should be" });

test("a write that landed: the next, pressed once the read shows it, names it", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  void rename("Mine", "Old");
  await answer(0, false);
  await read(1, "Mine");
  void rename("Mine, more", "Mine");
  expect(await sentAt(1)).toEqual({ expected: { title: "Mine" }, title: "Mine, more" });
});

test("a write another person's text refused: the next, pressed once the read shows theirs, names it", async () => {
  const { answer, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  void rename("Mine", "Old");
  await answer(0, true);
  await read(1, "Bob");
  void rename("Mine, again", "Bob");
  expect(await sentAt(1)).toEqual({ expected: { title: "Bob" }, title: "Mine, again" });
});

test.each([
  ["its body", inputRefused],
  ["its writer", writerRefused],
] as const)(
  "a write Dispatch refused for %s: the next names the text the field took in",
  async (_why, refusal) => {
    const { answer, read, rename, sentAt } = pageWrites();
    await read(0, "Old");
    void rename("Mine", "Old");
    await answer(0, refusal());
    await read(1, "Old");
    void rename("Mine, again", "Old");
    expect(await sentAt(1)).toEqual({ expected: { title: "Old" }, title: "Mine, again" });
  }
);

test("a write the reader stopped: the next names the text the field took in and the stopped write's", async () => {
  const { read, readCount, rename, sentAt, stopLate } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    void rename("Mine", "Old");
    await stopLate(0);
    void rename("Mine, more", "Old");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "Mine"] }, title: "Mine, more" });
  });
  expect(readCount()).toBe(1);
});

test("a write whose key Dispatch no longer holds: the next names the text the field took in and that write's", async () => {
  const { answer, client, read, readCount, rename, sentAt } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    void rename("Mine", "Old");
    await answer(0, UNAVAILABLE);
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    expect(writesOf(client).rows()).toMatchObject([
      { refusal: { name: "SendExpiredError" }, status: "refused" },
    ]);
    void rename("Mine, more", "Old");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "Mine"] }, title: "Mine, more" });
  });
  expect(readCount()).toBe(1);
});

test("a write refused after an attempt of it went unanswered: the next names the text the field took in and that write's", async () => {
  const { answer, read, readCount, rename, sentAt } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    void rename("Mine", "Old");
    await answer(0, UNAVAILABLE);
    await tick(FIRST_BACKOFF_MS);
    await answer(1, inputRefused());
    void rename("Mine, more", "Old");
    expect(await sentAt(2)).toEqual({ expected: { title: ["Old", "Mine"] }, title: "Mine, more" });
  });
  expect(readCount()).toBe(1);
});

test("a write after one stopped while out names both texts and lands; the stopped one is answered as of unknown end", async () => {
  const { answer, read, rename, sentAt, stopLate } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    const stopped = rename("Mine", "Old");
    await stopLate(0);
    expect(await stopped).toBe("unknown");
    const next = rename("Mine, more", "Old", "Mine");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "Mine"] }, title: "Mine, more" });
    await answer(1, false);
    expect(await next).toBe("landed");
  });
});

test("a write whose list an older build refuses is sent again naming its one text, and lands", async () => {
  const { answer, client, read, rename, sentAt, stopLate } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    void rename("Mine", "Old");
    await stopLate(0);
    const next = rename("Mine, more", "Old", "Mine");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "Mine"] }, title: "Mine, more" });
    await answer(1, listRefused());
    expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "Mine, more" });
    await answer(2, false);
    expect(await next).toBe("landed");
    const refusedAsList = writesOf(client)
      .rows()
      .filter((row) => row.status === "refused" && (row.refusal as ApiError).status === 400);
    expect(refusedAsList).toEqual([]);
  });
});

test("a write whose list an older build refuses after an attempt of it went unanswered is sent again naming its one text, and lands", async () => {
  const { answer, client, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  await onFakeClock(async () => {
    void rename("A", "Old");
    const next = rename("AB", "Old");
    expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
    await answer(0, false);
    expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
    await answer(1, UNAVAILABLE);
    await tick(FIRST_BACKOFF_MS);
    expect(await sentAt(2)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
    await answer(2, listRefused());
    expect(await sentAt(3)).toEqual({ expected: { title: "A" }, title: "AB" });
    await answer(3, false);
    expect(await next).toBe("landed");
    expect(writesOf(client).rows()).toEqual([]);
  });
});

test("a stopped list write whose shell Retry an older build refuses is sent again naming its one text under a new key, and lands", async () => {
  const { answer, client, keyAt, read, rename, sentAt, stopLate } = pageWrites();
  await read(0, "Old");
  const writes = writesOf(client);
  let key = "";
  await onFakeClock(async () => {
    void rename("A", "Old");
    void rename("AB", "Old");
    expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
    await answer(0, false);
    expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
    const stopped = await stopLate(1);
    key = stopped?.key ?? "";
    act(() => writes.retry(stopped?.id ?? 0));
    expect(await sentAt(2)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
    expect(keyAt(2)).toBe(key);
    await answer(2, listRefused());
    expect(await sentAt(3)).toEqual({ expected: { title: "A" }, title: "AB" });
    expect(keyAt(3)).not.toBe(key);
    await answer(3, false);
  });
  expect(writes.rows()).toEqual([]);
  expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
  expect(sessionStorage.getItem(`dispatch.write:${keyAt(3)}`)).toBeNull();
});

test("a list write stopped while out, whose attempt an older build refuses, ends stopped naming its one text, and its Retry sends that and lands", async () => {
  const { answer, client, keyAt, read, rename, sentAt, sentCount } = pageWrites();
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    const stopping = rename("AB", "Old");
    await answer(0, false);
    expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
    const key = keyAt(1);
    await tick(SEND_DEADLINE_MS + 1_000);
    const [late] = writes.rows();
    expect(late?.status).toBe("late");
    act(() => {
      writes.stop(late?.id ?? 0);
    });
    await answer(1, listRefused());
    await tick(60_000);
    expect(sentCount()).toBe(2);
    expect(await stopping).toBe("unknown");
    const [stopped] = writes.rows();
    expect(stopped).toMatchObject({
      detail: { expected: "A", text: "AB" },
      refusal: { name: "SendStoppedError" },
      status: "refused",
    });
    expect(stopped?.key).not.toBe(key);
    act(() => writes.retry(stopped?.id ?? 0));
    expect(await sentAt(2)).toEqual({ expected: { title: "A" }, title: "AB" });
    expect(keyAt(2)).toBe(stopped?.key);
    await answer(2, false);
  });
  expect(writes.rows()).toEqual([]);
});

test("a list write a reload takes up, which an older build refuses, is sent again naming its one text under a new key, and lands", async () => {
  const { answer, keyAt, read, reload, rename, sentAt, undraw } = pageWrites();
  await read(0, "Old");
  void rename("A", "Old");
  void rename("AB", "Old");
  await answer(0, false);
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
  const key = keyAt(1);
  undraw();
  const after = reload();
  expect(await sentAt(2)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
  expect(keyAt(2)).toBe(key);
  await answer(2, listRefused());
  expect(await sentAt(3)).toEqual({ expected: { title: "A" }, title: "AB" });
  const fallen = keyAt(3);
  expect(fallen).not.toBe(key);
  expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
  expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${fallen}`) ?? "null")).toMatchObject({
    detail: { expected: "A", text: "AB" },
    request: { body: { expected: { title: "A" }, title: "AB" } },
  });
  await answer(3, false);
  expect(after.rows()).toEqual([]);
  expect(sessionStorage.getItem(`dispatch.write:${fallen}`)).toBeNull();
});

test("overlapping writes whose lists an older build refuses are each sent again naming the text the server holds by its turn, in press order, and each lands", async () => {
  const { answer, client, read, rename, sentAt, sentCount } = pageWrites();
  await read(0, "Old");
  const first = rename("A", "Old");
  const second = rename("AB", "Old");
  const third = rename("ABC", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(0, false);
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
  await answer(1, listRefused());
  const fourth = rename("ABCD", "Old");
  expect(await sentAt(2)).toEqual({ expected: { title: "A" }, title: "AB" });
  await answer(2, false);
  expect(await sentAt(3)).toEqual({ expected: { title: ["AB", "Old", "A"] }, title: "ABC" });
  await answer(3, listRefused());
  expect(await sentAt(4)).toEqual({ expected: { title: "AB" }, title: "ABC" });
  await answer(4, false);
  expect(await sentAt(5)).toEqual({
    expected: { title: ["ABC", "Old", "A", "AB"] },
    title: "ABCD",
  });
  await answer(5, listRefused());
  expect(await sentAt(6)).toEqual({ expected: { title: "ABC" }, title: "ABCD" });
  await answer(6, false);
  expect([await first, await second, await third, await fourth]).toEqual([
    "landed",
    "landed",
    "landed",
    "landed",
  ]);
  expect(sentCount()).toBe(7);
  expect(writesOf(client).rows()).toEqual([]);
});

test("a write whose list an older build refuses after a newer build landed the write before it is sent again naming that write's text, and lands", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  const first = rename("A", "Old");
  const second = rename("AB", "Old");
  const third = rename("ABC", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(0, false);
  await read(1, "A");
  const fourth = rename("ABCD", "A");
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
  await answer(1, listRefused());
  expect(await sentAt(2)).toEqual({ expected: { title: "A" }, title: "AB" });
  await answer(2, false);
  expect(await sentAt(3)).toEqual({ expected: { title: ["AB", "Old", "A"] }, title: "ABC" });
  await answer(3, false);
  expect(await sentAt(4)).toEqual({ expected: { title: ["ABC", "A", "AB"] }, title: "ABCD" });
  await answer(4, listRefused());
  expect(await sentAt(5)).toEqual({ expected: { title: "ABC" }, title: "ABCD" });
  await answer(5, false);
  expect([await first, await second, await third, await fourth]).toEqual([
    "landed",
    "landed",
    "landed",
    "landed",
  ]);
});

const bodyBytes = (input: PatchPriorityInput | undefined) => utf8Bytes(JSON.stringify(input));

function lengths(input: PatchPriorityInput | undefined) {
  const over = input?.expected?.description;
  return {
    description: input?.description?.length,
    expected: Array.isArray(over) ? over.map((text) => text.length) : over?.length,
  };
}

const longText = (size: number) => "x".repeat(size);

test("a write of a long description names only those of its own texts its body holds within what Dispatch reads", async () => {
  const { answer, describe, read, sentAt } = pageWrites();
  await read(0, "Old");
  void describe(longText(400_000), "Old");
  void describe(longText(400_001), "Old");
  const third = describe(longText(400_002), "Old");
  await answer(0, false);
  expect(lengths(await sentAt(1))).toEqual({ description: 400_001, expected: [400_000, 3] });
  await answer(1, false);
  const sent = await sentAt(2);
  expect(bodyBytes(sent)).toBeLessThanOrEqual(JSON_REQUEST_MAX_BYTES);
  expect(lengths(sent)).toEqual({ description: 400_002, expected: [400_001, 3] });
  await answer(2, false);
  expect(await third).toBe("landed");
});

test("overlapping writes of a growing description against an older build: the one whose body holds none of its own texts names its one text as a list, and her last text lands", async () => {
  const { answer, describe, read, sentAt } = pageWrites();
  await read(0, "Old");
  const start = longText(340_000);
  const first = describe(longText(345_000), start);
  const second = describe(longText(350_000), start);
  const third = describe(longText(355_000), start);
  expect(lengths(await sentAt(0))).toEqual({ description: 345_000, expected: 340_000 });
  await answer(0, false);
  const sentSecond = await sentAt(1);
  expect(bodyBytes(sentSecond)).toBeLessThanOrEqual(JSON_REQUEST_MAX_BYTES);
  expect(lengths(sentSecond)).toEqual({ description: 350_000, expected: [345_000, 340_000] });
  await answer(1, listRefused());
  const fourth = describe(longText(360_000), start);
  expect(lengths(await sentAt(2))).toEqual({ description: 350_000, expected: 345_000 });
  await answer(2, false);
  const sentThird = await sentAt(3);
  expect(bodyBytes(sentThird)).toBeLessThanOrEqual(JSON_REQUEST_MAX_BYTES);
  expect(lengths(sentThird)).toEqual({ description: 355_000, expected: [350_000, 340_000] });
  await answer(3, listRefused());
  expect(lengths(await sentAt(4))).toEqual({ description: 355_000, expected: 350_000 });
  await answer(4, false);
  const sentFourth = await sentAt(5);
  expect(bodyBytes(sentFourth)).toBeLessThanOrEqual(JSON_REQUEST_MAX_BYTES);
  expect(lengths(sentFourth)).toEqual({ description: 360_000, expected: [355_000] });
  await answer(5, listRefused());
  expect(lengths(await sentAt(6))).toEqual({ description: 360_000, expected: 355_000 });
  await answer(6, false);
  expect([await first, await second, await third, await fourth]).toEqual([
    "landed",
    "landed",
    "landed",
    "landed",
  ]);
});

test("a write discarded before it went: the next names the write before it that landed", async () => {
  const { answer, client, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  void rename("A", "Old");
  void rename("B", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  const writes = writesOf(client);
  const [, waiting] = writes.rows();
  expect(waiting?.status).toBe("queued");
  act(() => {
    writes.discard(waiting?.id ?? 0);
  });
  await answer(0, false);
  void rename("C", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "C" });
});

test("a write stopped and then discarded: each of four renames after it names the text the server holds", async () => {
  const { answer, client, read, rename, sentAt, stopLate } = pageWrites();
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("Mine", "Old");
    const stopped = await stopLate(0);
    act(() => {
      writes.discard(stopped?.id ?? 0);
    });
    expect(writes.rows()).toEqual([]);
    let held = "Old";
    for (const [at, title] of ["One", "Two", "Three", "Four"].entries()) {
      void rename(title, held);
      expect(await sentAt(at + 1)).toEqual({ expected: { title: held }, title });
      await answer(at + 1, false);
      held = title;
      await read(at + 1, held);
    }
  });
});

test("A over Old, B over A, A landed and B refused: C, pressed once the read shows A, names A", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  void rename("A", "Old");
  void rename("B", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(0, false);
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "B" });
  await answer(1, inputRefused());
  await read(1, "A");
  await read(2, "A");
  void rename("C", "A");
  expect(await sentAt(2)).toEqual({ expected: { title: "A" }, title: "C" });
});

test("A over Old, B over A, A stopped late: B is refused 409 and kept beside the field, the shell's Retry lands A, and Use my text, pressed once the read shows A, names A and lands B", async () => {
  const { answer, client, keep, kept, read, readCount, rename, sentAt, stopLate } =
    pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    void rename("B", "Old", "A");
    expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
    const stopped = await stopLate(0);
    expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "B" });
    await answer(1, true);
    act(() => writes.retry(stopped?.id ?? 0));
    await answer(2, false);
  });
  for (let at = 1; at < readCount(); at += 1) await read(at, "A");
  await waitFor(() => expect(kept("A")).toEqual(["B"]));
  expect(writes.rows()).toMatchObject([
    { claimed: true, detail: { text: "B" }, refusal: { status: 409 }, status: "refused" },
  ]);
  keep([]);
  void rename("B", "A");
  expect(await sentAt(3)).toEqual({ expected: { title: "A" }, title: "B" });
  await answer(3, false);
  expect(writes.rows()).toEqual([]);
});

test("a stopped write that a newer landed write made on its text carries is let go: its Retry sends nothing", async () => {
  const { answer, client, read, rename, sentAt, sentCount, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    const stopped = await stopLate(0);
    expect(stopped?.detail).toEqual({
      attribute: "title",
      expected: "Old",
      id: "p1",
      made: { at: expect.any(Number), on: "Old" },
      text: "A",
    });
    void rename("B", "Old", "A");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
    await answer(1, false);
    expect(writes.rows()).toMatchObject([{ id: stopped?.id, status: "refused" }]);
    act(() => writes.retry(stopped?.id ?? 0));
    await turns();
  });
  expect(writes.rows()).toEqual([]);
  expect(sentCount()).toBe(2);
});

test("a stopped write that a newer landed write made on its text carries is kept no longer: a reload neither offers it nor sends it", async () => {
  const { answer, read, reload, rename, sentAt, sentCount, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  let key = "";
  await onFakeClock(async () => {
    void rename("A", "Old");
    key = (await stopLate(0))?.key ?? "";
    expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${key}`) ?? "null")).toMatchObject({
      detail: { expected: "Old", made: { on: "Old" }, text: "A" },
    });
    void rename("B", "Old", "A");
    await sentAt(1);
    await answer(1, false);
  });
  expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
  const after = reload();
  await turns();
  expect(after.rows()).toEqual([]);
  expect(sentCount()).toBe(2);
});

test("stopped writes each made on the one before are let go together once a write made on the last of them lands", async () => {
  const { answer, client, read, rename, sentAt, sentCount, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  const stopped: (Write | undefined)[] = [];
  await onFakeClock(async () => {
    void rename("A", "Old");
    stopped.push(await stopLate(0));
    void rename("B", "Old", "A");
    stopped.push(await stopLate(1));
    expect(stopped.map((write) => write?.detail)).toMatchObject([
      { made: { on: "Old" }, text: "A" },
      { made: { on: "A" }, text: "B" },
    ]);
    void rename("C", "Old", "B");
    expect(await sentAt(2)).toEqual({ expected: { title: ["Old", "A", "B"] }, title: "C" });
    await answer(2, false);
    expect(writes.rows().map((write): number | undefined => write.id)).toEqual(
      stopped.map((write) => write?.id)
    );
    for (const write of stopped) act(() => writes.retry(write?.id ?? 0));
    await turns();
  });
  expect(writes.rows()).toEqual([]);
  expect(sentCount()).toBe(3);
  for (const write of stopped) {
    expect(sessionStorage.getItem(`dispatch.write:${write?.key}`)).toBeNull();
  }
});

test("a stopped write made after one the reader retried, ahead of it after a reload, is not let go when that one lands", async () => {
  const { answer, client, read, reload, rename, sentAt, stopLate, undraw } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("OldY", "Old");
    void rename("Old", "Old", "OldY");
    expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "OldY" });
    const first = await stopLate(0);
    expect(await sentAt(1)).toEqual({ expected: { title: ["OldY", "Old"] }, title: "Old" });
    const last = await stopLate(1);
    act(() => writes.retry(first?.id ?? 0));
    expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "OldY" });
    undraw();
    const after = reload();
    expect(after.rows()).toMatchObject([
      { detail: { text: "Old" }, key: last?.key, status: "refused" },
      { detail: { text: "OldY" }, key: first?.key },
    ]);
    expect(await sentAt(3)).toEqual({ expected: { title: "Old" }, title: "OldY" });
    await answer(3, false);
    const [line] = after.rows();
    expect(after.rows()).toMatchObject([
      { detail: { text: "Old" }, key: last?.key, status: "refused" },
    ]);
    expect(sessionStorage.getItem(`dispatch.write:${last?.key}`)).not.toBeNull();
    act(() => after.retry(line?.id ?? 0));
    expect(await sentAt(4)).toEqual({ expected: { title: ["OldY", "Old"] }, title: "Old" });
    await answer(4, false);
    expect(after.rows()).toEqual([]);
  });
});

test("a stopped write retried after a newer one made on it, behind it after a reload, is let go when that one lands", async () => {
  const { answer, client, read, reload, rename, sentAt, sentCount, stopLate, undraw } =
    pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    const older = await stopLate(0);
    void rename("B", "Old", "A");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
    const newer = await stopLate(1);
    act(() => writes.retry(older?.id ?? 0));
    expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "A" });
    await stopLate(2);
    undraw();
    const after = reload();
    const [first, second] = after.rows();
    expect(after.rows()).toMatchObject([
      { detail: { text: "B" }, key: newer?.key, status: "refused" },
      { detail: { text: "A" }, key: older?.key, status: "refused" },
    ]);
    act(() => after.retry(first?.id ?? 0));
    expect(await sentAt(3)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
    await answer(3, false);
    expect(sessionStorage.getItem(`dispatch.write:${older?.key}`)).toBeNull();
    act(() => after.retry(second?.id ?? 0));
    await turns();
    expect(after.rows()).toEqual([]);
  });
  expect(sentCount()).toBe(4);
});

test.each([
  ["another person's text", true],
  ["its body", inputRefused],
] as const)(
  "a stopped write is let go through a write made on it that Dispatch refused for %s, once a write made on that one lands",
  async (_why, refusal) => {
    const { answer, client, read, rename, sentAt, sentCount, stopLate } = pageWrites();
    await read(0, "Old");
    const writes = writesOf(client);
    await onFakeClock(async () => {
      void rename("A", "Old");
      const stopped = await stopLate(0);
      void rename("AB", "Old", "A");
      expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "AB" });
      await answer(1, refusal === true ? true : refusal());
      void rename("ABC", "Old", "AB");
      expect(await sentAt(2)).toEqual({ expected: { title: ["Old", "A"] }, title: "ABC" });
      await answer(2, false);
      expect(writes.rows()).toMatchObject([
        { detail: { text: "A" }, status: "refused" },
        { detail: { text: "AB" }, status: "refused" },
      ]);
      expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).toBeNull();
      act(() => writes.retry(stopped?.id ?? 0));
      await turns();
    });
    expect(writes.rows()).toMatchObject([{ detail: { text: "AB" }, status: "refused" }]);
    expect(sentCount()).toBe(3);
  }
);

test("a stopped write is let go once a newer write of its very text lands", async () => {
  const { answer, client, read, rename, sentAt, sentCount, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("L", "Old");
    const stopped = await stopLate(0);
    act(() => {
      void client.invalidateQueries({ queryKey: ["priorities"] });
    });
    await read(1, "Bob");
    void rename("L", "Bob", "Old");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "L"] }, title: "L" });
    await answer(1, false);
    expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).toBeNull();
    act(() => writes.retry(stopped?.id ?? 0));
    await turns();
  });
  expect(writes.rows()).toEqual([]);
  expect(sentCount()).toBe(2);
});

test("a write made after a reload is made after every write the reload took up, whatever the clock says", async () => {
  const { read, reloadShowing, rename, sentAt, stopLate, undraw } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  let key = "";
  await onFakeClock(async () => {
    void rename("A", "Old");
    key = (await stopLate(0))?.key ?? "";
  });
  const name = `dispatch.write:${key}`;
  const kept = JSON.parse(sessionStorage.getItem(name) ?? "null");
  const ahead = Date.now() + 3_600_000;
  sessionStorage.setItem(
    name,
    JSON.stringify({
      ...kept,
      detail: { ...kept.detail, made: { ...kept.detail.made, at: ahead } },
    })
  );
  undraw();
  const { page, store } = reloadShowing(SHOWS_P1);
  act(() => {
    void page.result.current.rename("p1", "B", "Old", "Old", "Rename the priority");
  });
  expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
  const records = store.rows().map((write) => ofKind(write, priorityTextWrite)?.detail);
  expect(records).toMatchObject([{ made: { at: ahead }, text: "A" }, { text: "B" }]);
  expect(records[1]?.made?.at).toBeGreaterThan(ahead);
});

test("a stopped write that a newer landed write over another person's text does not supersede stays: its Retry is refused into the page's keeping", async () => {
  const { answer, client, kept, read, readCount, rename, sentAt, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    const stopped = await stopLate(0);
    act(() => {
      void client.invalidateQueries({ queryKey: ["priorities"] });
    });
    await read(1, "Bob");
    void rename("Bob, mine", "Bob");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "A"] }, title: "Bob, mine" });
    await answer(1, false);
    expect(writes.rows()).toMatchObject([{ id: stopped?.id, status: "refused" }]);
    act(() => writes.retry(stopped?.id ?? 0));
    await turns();
    expect(writes.rows()).toMatchObject([{ id: stopped?.id, status: "sending" }]);
    expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "A" });
    await answer(2, true);
  });
  for (let at = 2; at < readCount(); at += 1) await read(at, "Bob, mine");
  await waitFor(() => expect(kept("Bob, mine")).toEqual(["A"]));
  expect(writes.rows()).toMatchObject([
    { claimed: true, detail: { expected: "Old", text: "A" }, status: "refused" },
  ]);
});

test("a stopped write that a newer landed write over another person's text does not supersede is kept: a reload offers it, and its Retry sends it", async () => {
  const { answer, client, read, reload, rename, sentAt, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  let key = "";
  await onFakeClock(async () => {
    void rename("A", "Old");
    key = (await stopLate(0))?.key ?? "";
    act(() => {
      void client.invalidateQueries({ queryKey: ["priorities"] });
    });
    await read(1, "Bob");
    void rename("Bob, mine", "Bob");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "A"] }, title: "Bob, mine" });
    await answer(1, false);
  });
  expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${key}`) ?? "null")).toMatchObject({
    detail: { expected: "Old", text: "A" },
  });
  const after = reload();
  await turns();
  const [line] = after.rows();
  expect(after.rows()).toMatchObject([
    { detail: { expected: "Old", text: "A" }, status: "refused" },
  ]);
  act(() => after.retry(line?.id ?? 0));
  expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(2, true);
  expect(after.rows()).toMatchObject([
    { detail: { text: "A" }, refusal: { status: 409 }, status: "refused" },
  ]);
});

test("a stopped write that a newer landed write made in the field drawn again does not carry stays: its Retry is refused into the page's keeping", async () => {
  const { answer, client, drawAnother, read, readCount, rename, sentAt, stopLate, undraw } =
    pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  let stopped: Write | undefined;
  await onFakeClock(async () => {
    void rename("A", "Old");
    stopped = await stopLate(0);
  });
  undraw();
  const again = drawAnother(SHOWS_P1);
  act(() => {
    void again.result.current.rename("p1", "B", "Old", "Old", "Rename the priority");
  });
  expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
  await answer(1, false);
  expect(writes.rows()).toMatchObject([{ id: stopped?.id, status: "refused" }]);
  expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).not.toBeNull();
  act(() => writes.retry(stopped?.id ?? 0));
  expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(2, true);
  for (let at = 1; at < readCount(); at += 1) await read(at, "B");
  await waitFor(() => expect(again.result.current.kept("p1", "title", "B")).toEqual(["A"]));
  expect(writes.rows()).toMatchObject([
    { claimed: true, detail: { expected: "Old", text: "A" }, status: "refused" },
  ]);
});

test("a stopped write a reload takes up stays once a newer write made on the server's text lands: its Retry is refused into the page's keeping", async () => {
  const { answer, read, readCount, reloadShowing, rename, sentAt, stopLate, undraw } =
    pageWrites(SHOWS_P1);
  await read(0, "Old");
  let key = "";
  await onFakeClock(async () => {
    void rename("A", "Old");
    key = (await stopLate(0))?.key ?? "";
  });
  undraw();
  const { page, store } = reloadShowing(SHOWS_P1);
  const [line] = store.rows();
  expect(store.rows()).toMatchObject([
    { detail: { expected: "Old", made: { on: "Old" }, text: "A" }, status: "refused" },
  ]);
  await read(1, "Old");
  act(() => {
    void page.result.current.rename("p1", "B", "Old", "Old", "Rename the priority");
  });
  expect(await sentAt(1)).toEqual({ expected: { title: ["Old", "A"] }, title: "B" });
  await answer(1, false);
  expect(store.rows()).toMatchObject([{ id: line?.id, status: "refused" }]);
  expect(sessionStorage.getItem(`dispatch.write:${key}`)).not.toBeNull();
  act(() => store.retry(line?.id ?? 0));
  expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(2, true);
  for (let at = 2; at < readCount(); at += 1) await read(at, "B");
  await waitFor(() => expect(page.result.current.kept("p1", "title", "B")).toEqual(["A"]));
  expect(store.rows()).toMatchObject([
    { claimed: true, detail: { expected: "Old", text: "A" }, status: "refused" },
  ]);
});

test("a text a field kept on its own, with no record of what it was made on or when, neither carries a stopped write nor is carried by one", async () => {
  const { answer, client, keep, read, rename, sentAt, stopLate } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  const writes = writesOf(client);
  await onFakeClock(async () => {
    void rename("A", "Old");
    const stopped = await stopLate(0);
    act(() => {
      void client.invalidateQueries({ queryKey: ["priorities"] });
    });
    await read(1, "Bob");
    keep(["AB"]);
    expect(writes.rows().map((write) => ofKind(write, priorityTextWrite)?.detail)).toEqual([
      {
        attribute: "title",
        expected: "Old",
        id: "p1",
        made: { at: expect.any(Number), on: "Old" },
        text: "A",
      },
      { attribute: "title", expected: "Bob", id: "p1", text: "AB" },
    ]);
    void rename("AB", "Bob");
    expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "A"] }, title: "AB" });
    await answer(1, false);
    expect(writes.rows()).toMatchObject([
      { id: stopped?.id, status: "refused" },
      { detail: { text: "AB" }, sent: false, status: "refused" },
    ]);
    expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).not.toBeNull();
  });
});

test("a write from the text another person set back, once the read shows it, names that text", async () => {
  const { answer, read, rename, sentAt } = pageWrites();
  await read(0, "Old");
  void rename("A", "Old");
  void rename("B", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(0, false);
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "B" });
  await answer(1, true);
  await read(1, "Old");
  void rename("C", "Old");
  expect(await sentAt(2)).toEqual({ expected: { title: "Old" }, title: "C" });
});

test("a page drawn again while a write is out goes after it: an edit before a read shows its landing names its text", async () => {
  const { answer, drawAnother, read, rename, sentAt, undraw } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  void rename("A", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  undraw();
  const again = drawAnother(SHOWS_P1);
  await answer(0, false);
  act(() => {
    void again.result.current.rename("p1", "AB", "Old", "Old", "Rename the priority");
  });
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "AB" });
});

const SHOWS_P1: readonly string[] = ["p1"];

const turns = () =>
  act(async () => {
    await settle();
  });

test("a page showing a priority takes its refused title, offers it once a read started since has answered, and sends nothing before", async () => {
  const { answer, client, kept, read, readCount, rename, sentAt, sentCount } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "Mine" });
  await answer(0, true);
  await turns();
  expect(writesOf(client).rows()).toMatchObject([
    { claimed: true, detail: { text: "Mine" }, status: "refused" },
  ]);
  expect(readCount()).toBe(2);
  expect(kept("Old")).toEqual([]);
  expect(kept("Bob")).toEqual([]);
  void rename("Mine", "Old");
  await turns();
  expect(sentCount()).toBe(1);
  expect(readCount()).toBe(3);
  await read(1);
  expect(kept("Bob")).toEqual([]);
  await read(2);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
  expect(kept("Mine")).toEqual([]);
  void rename("Mine", "Bob");
  expect(await sentAt(1)).toEqual({ expected: { title: "Bob" }, title: "Mine" });
});

test("a refused title is offered once the read answers, though the text it went over is back on the server", async () => {
  const { answer, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  await answer(0, true);
  expect(kept("Old")).toEqual([]);
  await read(1);
  await waitFor(() => expect(kept("Old")).toEqual(["Mine"]));
  void rename("Mine", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: "Old" }, title: "Mine" });
});

test("a write from a field that has not taken in the title another person's change put there names the title the field holds, and is refused again into the page's keeping", async () => {
  const { answer, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  await answer(0, true);
  await read(1);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
  void rename("Mine, again", "Old");
  expect(await sentAt(1)).toEqual({ expected: { title: "Old" }, title: "Mine, again" });
  await answer(1, true);
  await read(2);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine, again", "Mine"]));
});

test("the texts of a refused chain wait for the last read their claims started, whatever the page reads", async () => {
  const { answer, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("A", "Old");
  void rename("B", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "A" });
  await answer(0, true);
  expect(await sentAt(1)).toEqual({ expected: { title: ["A", "Old"] }, title: "B" });
  await answer(1, true);
  expect(kept("Old")).toEqual([]);
  expect(kept("Bob")).toEqual([]);
  await read(1);
  expect(kept("Bob")).toEqual([]);
  await read(2);
  await waitFor(() => expect(kept("Bob")).toEqual(["B", "A"]));
});

test("a page not drawn takes no refusal, and one drawn later takes them from the line with one read", async () => {
  const { answer, client, drawAnother, read, readCount, rename, sentAt, undraw } =
    pageWrites(SHOWS_P1);
  const elsewhere = drawAnother(["p3"]);
  await read(0);
  void rename("Mine", "Old");
  void rename("Yours", "Old", "Old", "p2");
  await sentAt(1);
  undraw();
  await answer(0, true);
  await answer(1, true);
  await turns();
  const writes = writesOf(client);
  expect(writes.rows().map((row) => row.status)).toEqual(["refused", "refused"]);
  expect(elsewhere.result.current.kept("p1", "title", "Bob")).toEqual([]);
  expect(readCount()).toBe(1);
  const later = drawAnother(["p1", "p2"]);
  await waitFor(() =>
    expect(writes.rows().map((row) => row.status === "refused" && row.claimed)).toEqual([
      true,
      true,
    ])
  );
  await turns();
  expect(readCount()).toBe(2);
  expect(later.result.current.kept("p1", "title", "Bob")).toEqual([]);
  await read(1);
  await waitFor(() => expect(later.result.current.kept("p1", "title", "Bob")).toEqual(["Mine"]));
  expect(later.result.current.kept("p2", "title", "Bob")).toEqual(["Yours"]);
});

test("a page that goes hands its refused title back, one drawn later offers it again, and keeping theirs lets it go", async () => {
  const { answer, client, drawAnother, kept, read, rename, sentAt, undraw } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  await answer(0, true);
  await read(1);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
  const writes = writesOf(client);
  undraw();
  expect(writes.rows()).toMatchObject([{ claimed: false, status: "refused" }]);
  const later = drawAnother(SHOWS_P1);
  await waitFor(() => expect(writes.rows()).toMatchObject([{ claimed: true }]));
  expect(later.result.current.kept("p1", "title", "Bob")).toEqual([]);
  await read(2);
  await waitFor(() => expect(later.result.current.kept("p1", "title", "Bob")).toEqual(["Mine"]));
  act(() => later.result.current.keep("p1", "title", []));
  expect(writes.rows()).toEqual([]);
  expect(later.result.current.kept("p1", "title", "Bob")).toEqual([]);
});

test("a field's kept texts stay newest first, a refused write's text keeping its place among them", async () => {
  const { answer, client, keep, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  await answer(0, true);
  await read(1);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
  keep(["Typed", "Mine"]);
  expect(kept("Bob")).toEqual(["Typed", "Mine"]);
  expect(writesOf(client).rows()).toMatchObject([
    { claimed: true, detail: { text: "Mine" }, status: "refused" },
    { claimed: true, detail: { text: "Typed" }, sent: false, status: "refused" },
  ]);
});

test("a field's own kept texts are held in the store in the field's order, and a dropped one goes", async () => {
  const { client, keep, kept, read, sentCount } = pageWrites(SHOWS_P1);
  await read(0);
  const writes = writesOf(client);
  keep(["A"]);
  keep(["B", "A"]);
  expect(kept("Bob")).toEqual(["B", "A"]);
  keep(["A", "B"]);
  expect(kept("Bob")).toEqual(["A", "B"]);
  expect(writes.rows()).toMatchObject([
    { claimed: true, detail: { text: "B" }, sent: false, status: "refused" },
    { claimed: true, detail: { text: "A" }, sent: false, status: "refused" },
  ]);
  keep(["A"]);
  expect(writes.rows()).toMatchObject([{ detail: { text: "A" } }]);
  keep([]);
  expect(writes.rows()).toEqual([]);
  expect(sentCount()).toBe(0);
});

test("a held text a refused write carries too goes, and the refused write keeps it", async () => {
  const { answer, client, keep, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  keep(["Mine"]);
  const writes = writesOf(client);
  expect(writes.rows()).toMatchObject([
    { sent: true, status: "sending" },
    { claimed: true, detail: { text: "Mine" }, sent: false, status: "refused" },
  ]);
  await answer(0, true);
  await waitFor(() =>
    expect(writes.rows()).toMatchObject([
      { claimed: true, detail: { text: "Mine" }, sent: true, status: "refused" },
    ])
  );
  expect(kept("Bob")).toEqual([]);
  await read(1);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
});

test("a held text a refused write carries goes though no page takes the refusal, so the line names it once", async () => {
  const { answer, client, drawAnother, keep, read, rename, sentAt, undraw } = pageWrites(SHOWS_P1);
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  keep(["Mine"]);
  undraw();
  const writes = writesOf(client);
  expect(writes.rows()).toMatchObject([
    { sent: true, status: "sending" },
    { claimed: false, detail: { text: "Mine" }, sent: false, status: "refused" },
  ]);
  await answer(0, true);
  expect(writes.rows()).toMatchObject([
    { claimed: false, detail: { text: "Mine" }, sent: true, status: "refused" },
  ]);
  const later = drawAnother(SHOWS_P1);
  await read(1);
  await waitFor(() => expect(later.result.current.kept("p1", "title", "Bob")).toEqual(["Mine"]));
});

test("a held text a refused write carries goes though another page holds it", async () => {
  const { answer, client, drawAnother, kept, read, rename, sentAt } = pageWrites(SHOWS_P1);
  const other = drawAnother(SHOWS_P1);
  const otherKept = () => other.result.current.kept("p1", "title", "Bob");
  await read(0);
  void rename("Mine", "Old");
  await sentAt(0);
  act(() => other.result.current.keep("p1", "title", ["Mine"]));
  expect(otherKept()).toEqual(["Mine"]);
  const writes = writesOf(client);
  await answer(0, true);
  await waitFor(() =>
    expect(writes.rows()).toMatchObject([
      { claimed: true, detail: { text: "Mine" }, sent: true, status: "refused" },
    ])
  );
  expect(otherKept()).toEqual([]);
  await read(1);
  await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
  expect(otherKept()).toEqual([]);
});

test.each([
  ["the page that took the refusal", true],
  ["the page that kept the text", false],
] as const)(
  "a text a second page keeps after another took its refusal is on the line once both go, %s going first",
  async (_first, refusedFirst) => {
    const { answer, client, drawAnother, kept, read, rename, sentAt, undraw } =
      pageWrites(SHOWS_P1);
    const other = drawAnother(SHOWS_P1);
    await read(0);
    void rename("Mine", "Old");
    await sentAt(0);
    await answer(0, true);
    await read(1);
    await waitFor(() => expect(kept("Bob")).toEqual(["Mine"]));
    act(() => other.result.current.keep("p1", "title", ["Mine"]));
    expect(other.result.current.kept("p1", "title", "Bob")).toEqual(["Mine"]);
    const writes = writesOf(client);
    expect(writes.rows()).toMatchObject([
      { claimed: true, detail: { text: "Mine" }, sent: true, status: "refused" },
      { claimed: true, detail: { text: "Mine" }, sent: false, status: "refused" },
    ]);
    if (refusedFirst) undraw();
    other.unmount();
    if (!refusedFirst) undraw();
    expect(writes.rows()).toMatchObject([
      { claimed: false, detail: { text: "Mine" }, sent: true, status: "refused" },
    ]);
  }
);

test("a conflict refusal whose text a later write of the field carries is settled at once, and offered no second time", async () => {
  const { answer, client, keep, kept, read, readCount, rename, sentAt } = pageWrites(SHOWS_P1);
  await read(0, "Old");
  void rename("Mine", "Old");
  expect(await sentAt(0)).toEqual({ expected: { title: "Old" }, title: "Mine" });
  act(() => {
    void client.invalidateQueries({ queryKey: ["priorities"] });
  });
  await read(1, "Bob");
  keep(["Mine"]);
  expect(kept("Bob")).toEqual(["Mine"]);
  keep([]);
  void rename("Mine", "Bob");
  await answer(0, true);
  await turns();
  for (let at = 2; at < readCount(); at += 1) await read(at, "Bob");
  expect(kept("Bob")).toEqual([]);
  const writes = writesOf(client);
  expect(writes.rows()).toMatchObject([{ detail: { expected: "Bob", text: "Mine" } }]);
  expect(await sentAt(1)).toEqual({ expected: { title: ["Bob", "Mine"] }, title: "Mine" });
  await answer(1, false);
  expect(writes.rows()).toEqual([]);
});
