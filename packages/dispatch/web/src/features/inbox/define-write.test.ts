import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import { createElement } from "react";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { ApiError, api, NetworkError, RequestTimeoutError } from "../../api/client";
import type { Definition } from "../../api/types";
import { WriteBoundError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { plainWrite, Writes, writesOf } from "../writes/write-store";
import { DEFINE_BOUND_MS, DefineFailedError, runningDefine } from "./define-write";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0)) restore.mockRestore();
});

function signedIn(login = "alice") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

function definitionOf(words = "lease"): Definition {
  return {
    agent: { state: "none" },
    artifact_id: null,
    ask_id: "ask-1",
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning: "A timed claim on a shard.", words }],
    id: `definition-${words}`,
    inputs: null,
    person: "alice",
    version: null,
    words: [words],
  };
}

test("a pending Define reads its completion after the draft stream ends", async () => {
  const definition = { ...definitionOf(), state: "defined" as const };
  const pending = { ...definition, definitions: [], state: "defining" as const };
  const post = spyOn(api, "defineWords").mockResolvedValue(pending);
  const stream = spyOn(api, "readStream").mockResolvedValue(
    new Response(
      'event: draft\ndata: {"definitions":[{"words":"lease","meaning":"A timed"}]}\n\n' +
        "event: end\ndata: {}\n\n"
    )
  );
  const get = spyOn(api, "getDefinition").mockResolvedValue(definition);
  restores.push(post, stream, get);
  const completed = await runningDefine(signedIn(), { ask_id: "ask-1" }, "lease").definition;
  expect(completed).toBe(definition);
  expect(stream.mock.calls[0]?.[0]).toBe("/api/v2/definitions/definition-lease/stream");
  expect(get).toHaveBeenCalledTimes(1);
});

test("a silent draft stream cannot hide a definition another server finished", async () => {
  await onFakeClock(async () => {
    const done = { ...definitionOf(), state: "defined" as const };
    const post = spyOn(api, "defineWords").mockResolvedValue({
      ...done,
      definitions: [],
      state: "defining",
    });
    const stream = spyOn(api, "readStream").mockResolvedValue(new Response(new ReadableStream()));
    const get = spyOn(api, "getDefinition").mockResolvedValue(done);
    restores.push(post, stream, get);
    const client = signedIn();
    const result = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
      (error: unknown) => error
    );
    try {
      await settle();
      expect(stream).toHaveBeenCalledTimes(1);
      expect(get).not.toHaveBeenCalled();
      await tick(5_000);
      expect(get).toHaveBeenCalledTimes(1);
      expect(await result).toBe(done);
      expect(stream.mock.calls[0]?.[1].aborted).toBe(true);
    } finally {
      writesOf(client).signedOut("alice");
      await settle();
    }
  });
});

test("a Define stream silent for 15 seconds is given up and asked for again a second later", async () => {
  await onFakeClock(async () => {
    const pending = { ...definitionOf(), definitions: [], state: "defining" as const };
    const post = spyOn(api, "defineWords").mockResolvedValue(pending);
    const stream = spyOn(api, "readStream").mockImplementation(
      async () => new Response(new ReadableStream())
    );
    const get = spyOn(api, "getDefinition").mockResolvedValue(pending);
    restores.push(post, stream, get);
    const client = signedIn();
    const result = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
      (error: unknown) => error
    );
    try {
      await settle();
      await tick(14_500);
      expect(get).toHaveBeenCalled();
      expect(stream.mock.calls[0]?.[1].aborted).toBe(false);
      await tick(500);
      expect(stream.mock.calls[0]?.[1].aborted).toBe(true);
      expect(stream).toHaveBeenCalledTimes(1);
      await tick(1_000);
      expect(stream).toHaveBeenCalledTimes(2);
      expect(stream.mock.calls[1]?.[1].aborted).toBe(false);
    } finally {
      writesOf(client).signedOut("alice");
      expect(await result).toBeInstanceOf(DefineFailedError);
    }
  });
});

test("a transient final read retries without losing a later stream draft", async () => {
  await onFakeClock(async () => {
    const done = { ...definitionOf(), state: "defined" as const };
    const post = spyOn(api, "defineWords").mockResolvedValue({
      ...done,
      definitions: [],
      state: "defining",
    });
    let sender!: ReadableStreamDefaultController<Uint8Array>;
    const stream = spyOn(api, "readStream").mockResolvedValue(
      new Response(
        new ReadableStream({
          start(controller) {
            sender = controller;
          },
        })
      )
    );
    const get = spyOn(api, "getDefinition")
      .mockRejectedValueOnce(new RequestTimeoutError("/definitions/definition-lease", 100))
      .mockResolvedValueOnce(done);
    restores.push(post, stream, get);
    const client = signedIn();
    const run = runningDefine(client, { ask_id: "ask-1" }, "lease");
    const result = run.definition.catch((error: unknown) => error);
    try {
      await settle();
      await tick(5_000);
      expect(get).toHaveBeenCalledTimes(1);
      expect(stream.mock.calls[0]?.[1].aborted).toBe(false);
      sender.enqueue(
        new TextEncoder().encode(
          'event: draft\ndata: {"definitions":[{"words":"lease","meaning":"Still writing"}]}\n\n'
        )
      );
      await settle();
      expect(run.drafts.current()?.[0]?.meaning).toBe("Still writing");
      expect(get).toHaveBeenCalledTimes(1);
      await tick(1_000);
      expect(await result).toBe(done);
      expect(get).toHaveBeenCalledTimes(2);
      expect(stream.mock.calls[0]?.[1].aborted).toBe(true);
    } finally {
      writesOf(client).signedOut("alice");
      await settle();
    }
  });
});

test("a dropped Define stream clears the old draft before the recovered attempt writes", async () => {
  await onFakeClock(async () => {
    const done = { ...definitionOf(), state: "defined" as const };
    const pending = { ...done, definitions: [], state: "defining" as const };
    const post = spyOn(api, "defineWords").mockResolvedValue(pending);
    const first = Promise.withResolvers<ReadableStreamDefaultController<Uint8Array>>();
    const successor = Promise.withResolvers<ReadableStreamDefaultController<Uint8Array>>();
    const stream = spyOn(api, "readStream")
      .mockResolvedValueOnce(new Response(new ReadableStream({ start: first.resolve })))
      .mockResolvedValueOnce(new Response(new ReadableStream({ start: successor.resolve })));
    const saved = Promise.withResolvers<Definition>();
    const get = spyOn(api, "getDefinition")
      .mockResolvedValueOnce(pending)
      .mockReturnValue(saved.promise);
    restores.push(post, stream, get);
    const client = signedIn();
    const run = runningDefine(client, { ask_id: "ask-1" }, "lease");
    const result = run.definition.catch((error: unknown) => error);
    const draft = Promise.withResolvers<string>();
    const recovered = Promise.withResolvers<string>();
    const unsubscribe = run.drafts.subscribe(() => {
      const meaning = run.drafts.current()?.[0]?.meaning;
      if (meaning === "Old draft") draft.resolve(meaning);
      if (meaning === "Recovered draft") recovered.resolve(meaning);
    });
    try {
      await settle();
      expect(stream).toHaveBeenCalledTimes(1);
      const oldStream = await first.promise;
      const encoder = new TextEncoder();
      oldStream.enqueue(
        encoder.encode(
          'event: draft\ndata: {"definitions":[{"words":"lease","meaning":"Old draft"}]}\n\n'
        )
      );
      expect(await draft.promise).toBe("Old draft");
      oldStream.close();
      await settle();
      await tick(1_000);
      expect(stream).toHaveBeenCalledTimes(2);
      expect(run.drafts.current()).toBeUndefined();
      const newStream = await successor.promise;
      newStream.enqueue(
        encoder.encode(
          'event: draft\ndata: {"definitions":[{"words":"lease","meaning":"Recovered draft"}]}\n\n'
        )
      );
      expect(await recovered.promise).toBe("Recovered draft");
      saved.resolve(done);
      expect(await result).toBe(done);
    } finally {
      unsubscribe();
      writesOf(client).signedOut("alice");
      await settle();
    }
  });
});

test("an old server's state-less read does not end a known pending Define", async () => {
  await onFakeClock(async () => {
    const done = { ...definitionOf(), state: "defined" as const };
    const oldRead = { ...definitionOf(), definitions: [] };
    const post = spyOn(api, "defineWords").mockResolvedValue({ ...oldRead, state: "defining" });
    const stream = spyOn(api, "readStream").mockResolvedValue(new Response(new ReadableStream()));
    const get = spyOn(api, "getDefinition").mockResolvedValueOnce(oldRead).mockResolvedValue(done);
    restores.push(post, stream, get);
    const client = signedIn();
    const run = runningDefine(client, { ask_id: "ask-1" }, "lease");
    const result = run.definition.catch((error: unknown) => error);
    try {
      await settle();
      await tick(5_000);
      expect(get).toHaveBeenCalledTimes(1);
      expect(stream.mock.calls[0]?.[1].aborted).toBe(false);
      await tick(1_000);
      expect(await result).toBe(done);
    } finally {
      writesOf(client).signedOut("alice");
      await settle();
    }
  });
});

test("a second press of the same words in the same place joins the running Define", async () => {
  const answer = Promise.withResolvers<Definition>();
  const send = spyOn(api, "defineWords").mockReturnValue(answer.promise);
  restores.push(send);
  const client = signedIn();
  const first = runningDefine(client, { ask_id: "ask-1" }, "lease");
  const second = runningDefine(client, { ask_id: "ask-1" }, "lease");
  expect(send).toHaveBeenCalledTimes(1);
  const definition = definitionOf();
  answer.resolve(definition);
  expect(await first.definition).toBe(definition);
  expect(await second.definition).toBe(definition);
});

test("a running Define is not kept over a reload, and its row does not say that it is", async () => {
  const answer = Promise.withResolvers<Definition>();
  restores.push(spyOn(api, "defineWords").mockReturnValue(answer.promise));
  const client = signedIn();
  const run = runningDefine(client, { ask_id: "ask-1" }, "lease");
  expect(
    writesOf(client)
      .rows()
      .map(({ label, stored }) => ({ label, stored }))
  ).toEqual([{ label: "Definition of “lease”", stored: false }]);
  expect(Object.keys(sessionStorage).filter((name) => name.startsWith("dispatch.write:"))).toEqual(
    []
  );
  answer.resolve(definitionOf());
  await run.definition;
});

test("other words start their own Define while the first is running", async () => {
  const lease = Promise.withResolvers<Definition>();
  const shard = Promise.withResolvers<Definition>();
  const send = spyOn(api, "defineWords")
    .mockReturnValueOnce(lease.promise)
    .mockReturnValueOnce(shard.promise);
  restores.push(send);
  const client = signedIn();
  const first = runningDefine(client, { ask_id: "ask-1" }, "lease");
  const second = runningDefine(client, { ask_id: "ask-1" }, "shard");
  expect(send).toHaveBeenCalledTimes(2);
  const firstAnswer = definitionOf("lease");
  const secondAnswer = definitionOf("shard");
  lease.resolve(firstAnswer);
  shard.resolve(secondAnswer);
  expect(await first.definition).toBe(firstAnswer);
  expect(await second.definition).toBe(secondAnswer);
});

test("a press after the Define settles asks Dispatch anew under a new key", async () => {
  const send = spyOn(api, "defineWords").mockResolvedValue(definitionOf());
  restores.push(send);
  const client = signedIn();
  await runningDefine(client, { ask_id: "ask-1" }, "lease").definition;
  await runningDefine(client, { ask_id: "ask-1" }, "lease").definition;
  expect(send).toHaveBeenCalledTimes(2);
  expect(send.mock.calls[0]?.[1].key).not.toBe(send.mock.calls[1]?.[1].key);
});

test("a running Define belongs to its login, store, place and document version", async () => {
  const send = spyOn(api, "defineWords").mockImplementation(async () => definitionOf());
  restores.push(send);
  const client = signedIn();
  const requests = [
    runningDefine(client, { ask_id: "ask-1" }, "lease"),
    runningDefine(client, { ask_id: "ask-2" }, "lease"),
    runningDefine(client, { document: "doc-1", version: 1 }, "lease"),
    runningDefine(client, { document: "doc-1", version: 2 }, "lease"),
    runningDefine(client, { ask_id: "ask-1", version: 1 }, "lease"),
    runningDefine(signedIn(), { ask_id: "ask-1" }, "lease"),
  ];
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "bob" });
  requests.push(runningDefine(client, { ask_id: "ask-1" }, "lease"));
  await Promise.all(requests.map((request) => request.definition));
  expect(send).toHaveBeenCalledTimes(7);
  expect(send.mock.calls[6]?.[1].login).toBe("bob");
});

for (const status of [500, 503]) {
  test(`a Dispatch ${status} ends the Define with its reason after one request`, async () => {
    await onFakeClock(async () => {
      const reason = "Dispatch could not save the definition.";
      const send = spyOn(api, "defineWords").mockRejectedValue(
        new ApiError(status, { code: "INTERNAL", error: reason })
      );
      restores.push(send);
      const client = signedIn();
      const ended = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
        (error: unknown) => error
      );
      const error = await ended;
      expect(error).toBeInstanceOf(DefineFailedError);
      expect((error as Error).message).toBe(reason);
      expect(writesOf(client).rows()).toEqual([]);
      await tick(DEFINE_BOUND_MS + 30_000);
      expect(send).toHaveBeenCalledTimes(1);
    });
  });
}

for (const [failure, error] of [
  ["a network failure", new NetworkError("/api/v2/definitions", new TypeError("Failed to fetch"))],
  ["silence", new RequestTimeoutError("/api/v2/definitions", 15_000)],
  ["a 408", new ApiError(408, { error: "Request timed out" })],
  ["a 429", new ApiError(429, { error: "Try later" }, 1_000)],
  ["KEY_IN_FLIGHT", new ApiError(409, { code: "KEY_IN_FLIGHT", error: "Still running" }, 1_000)],
] as const) {
  test(`${failure} is resent under the Define's same key`, async () => {
    await onFakeClock(async () => {
      const answer = definitionOf();
      const send = spyOn(api, "defineWords").mockRejectedValueOnce(error).mockResolvedValue(answer);
      restores.push(send);
      const requested = runningDefine(signedIn(), { ask_id: "ask-1" }, "lease");
      await settle();
      await tick(1_000);
      expect(await requested.definition).toBe(answer);
      expect(send).toHaveBeenCalledTimes(2);
      const firstKey = send.mock.calls[0]?.[1].key;
      expect(firstKey).toBeTruthy();
      expect(send.mock.calls[1]?.[1].key).toBe(firstKey);
    });
  });
}

for (const landing of ["null", "KEY_COMMITTED"] as const) {
  test(`a ${landing} landing ends the Define with the lost-answer failure`, async () => {
    const send = spyOn(api, "defineWords");
    if (landing === "null") send.mockResolvedValue(null as never);
    else send.mockRejectedValue(new ApiError(409, { code: "KEY_COMMITTED", error: "Made" }));
    restores.push(send);
    const client = signedIn();
    const error = await runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
      (error: unknown) => error
    );
    expect(error).toBeInstanceOf(DefineFailedError);
    expect((error as Error).message).toBe("Dispatch made the definition but did not give it back.");
    expect(send).toHaveBeenCalledTimes(1);
    expect(writesOf(client).rows()).toEqual([]);
  });
}

test("a re-press shares the first Define's 145-second bound and ignores its late answer", async () => {
  await onFakeClock(async () => {
    const held = Promise.withResolvers<Definition>();
    const send = spyOn(api, "defineWords").mockReturnValue(held.promise);
    restores.push(send);
    const client = signedIn();
    const first = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
      (error: unknown) => error
    );
    await tick(35_000);
    const second = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
      (error: unknown) => error
    );
    await tick(110_000);
    const error = await first;
    expect(error).toBeInstanceOf(WriteBoundError);
    expect((error as Error).message).toBe("Dispatch did not answer within 145 seconds");
    expect(await second).toBe(error);
    expect(writesOf(client).rows()).toEqual([]);
    held.resolve(definitionOf());
    await tick(60_000);
    expect(send).toHaveBeenCalledTimes(1);
    expect(writesOf(client).rows()).toEqual([]);
  });
});

test("a running Define has no Pending changes row at 30 seconds", async () => {
  await onFakeClock(async () => {
    const held = Promise.withResolvers<Definition>();
    const send = spyOn(api, "defineWords").mockReturnValue(held.promise);
    restores.push(send);
    const client = signedIn();
    const view = render(
      createElement(QueryClientProvider, { client }, createElement(PendingWritesIndicator))
    );
    try {
      let defined: Promise<Definition> | undefined;
      act(() => {
        defined = runningDefine(client, { ask_id: "ask-1" }, "lease").definition;
      });
      await tick(30_000);
      expect(screen.queryByRole("region", { name: "Pending changes" })).toBeNull();
      expect(writesOf(client).rows()).toHaveLength(1);
      const other = Promise.withResolvers<unknown>();
      act(() => {
        void writesOf(client)
          .run({
            detail: null,
            kind: plainWrite,
            label: "Other change",
            method: "PATCH",
            presentation: "indicator",
            write: () => other.promise,
          })
          .catch(() => {});
      });
      await tick(30_000);
      const pending = screen.getByRole("region", { name: "Pending changes" });
      expect(pending.textContent).toContain("1 change");
      expect(pending.textContent).toContain("Other change");
      expect(pending.textContent).not.toContain("Definition");
      await act(async () => {
        held.resolve(definitionOf());
        await defined;
        other.resolve({});
        await settle();
      });
    } finally {
      view.unmount();
    }
  });
});

function keptWrites(): string[] {
  return Array.from(
    { length: sessionStorage.length },
    (_, at) => sessionStorage.key(at) ?? ""
  ).filter((key) => key.startsWith("dispatch.write:"));
}

test("a running Define is not stored, so a reload sends none again", async () => {
  const held = Promise.withResolvers<Definition>();
  const send = spyOn(api, "defineWords").mockImplementation((input, bounds) => {
    bounds.sent?.({ body: input, method: "POST", path: "/api/v2/definitions" });
    return held.promise;
  });
  const replay = spyOn(api, "send").mockResolvedValue(definitionOf() as never);
  restores.push(send, replay);
  const client = signedIn();
  const first = runningDefine(client, { ask_id: "ask-1" }, "lease");
  await settle();
  expect(send).toHaveBeenCalledTimes(1);
  expect(keptWrites()).toEqual([]);
  const reloaded = new Writes(client);
  reloaded.resume("alice");
  await settle();
  expect(send).toHaveBeenCalledTimes(1);
  expect(replay).not.toHaveBeenCalled();
  expect(reloaded.rows()).toEqual([]);
  held.resolve(definitionOf());
  await first.definition;
});

test("a Define that an older build kept is dropped at a reload, where another change it kept is sent", async () => {
  const send = spyOn(api, "send").mockResolvedValue(definitionOf() as never);
  restores.push(send);
  const keptByOlderBuild = (key: string, kind: string) =>
    sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        carried: "POST",
        detail: null,
        issue: null,
        key,
        keyed: true,
        kind,
        label: "Definition of “lease”",
        login: "alice",
        made: "saved",
        presentation: "quiet",
        pressedAt: Date.now(),
        request: {
          body: { ask_id: "ask-1", words: ["lease"] },
          method: "POST",
          path: "/api/v1/definitions",
        },
        sent: true,
        state: { status: "sending" },
        subject: JSON.stringify(["alice", { ask: "ask-1" }, null, "lease"]),
        target: null,
        version: 1,
      })
    );
  keptByOlderBuild("kept-define", "define");
  keptByOlderBuild("kept-plain", plainWrite.name);
  const reloaded = new Writes(signedIn());
  reloaded.resume("alice");
  await settle();
  expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual(["kept-plain"]);
  expect(sessionStorage.getItem("dispatch.write:kept-define")).toBeNull();
  expect(reloaded.rows()).toEqual([]);
});

test("sign-out drops the running Define and the next press starts anew", async () => {
  const held = Promise.withResolvers<Definition>();
  const next = Promise.withResolvers<Definition>();
  const send = spyOn(api, "defineWords")
    .mockReturnValueOnce(held.promise)
    .mockReturnValueOnce(next.promise);
  restores.push(send);
  const client = signedIn();
  const first = runningDefine(client, { ask_id: "ask-1" }, "lease").definition.catch(
    (error: unknown) => error
  );
  writesOf(client).signedOut("alice");
  const second = runningDefine(client, { ask_id: "ask-1" }, "lease");
  expect(await first).toBeInstanceOf(Error);
  const joined = runningDefine(client, { ask_id: "ask-1" }, "lease");
  expect(send).toHaveBeenCalledTimes(2);
  const definition = definitionOf();
  next.resolve(definition);
  expect(await second.definition).toBe(definition);
  expect(await joined.definition).toBe(definition);
  held.resolve(definition);
  await settle();
});

test("sign-out closes a Define stream even after the POST has settled", async () => {
  const completed = definitionOf();
  const post = spyOn(api, "defineWords")
    .mockResolvedValueOnce({ ...completed, definitions: [], state: "defining" })
    .mockResolvedValueOnce(completed);
  const opened = Promise.withResolvers<AbortSignal>();
  const stream = spyOn(api, "readStream").mockImplementation(async (_path, signal) => {
    opened.resolve(signal);
    return new Response(new ReadableStream());
  });
  restores.push(post, stream);
  const client = signedIn();
  const place = { ask_id: "ask-1" };
  const stopped = runningDefine(client, place, "lease").definition.catch((error: unknown) => error);
  const signal = await opened.promise;
  writesOf(client).signedOut("alice");
  expect(signal.aborted).toBe(true);
  expect(await stopped).toBeInstanceOf(DefineFailedError);
  expect(await runningDefine(client, place, "lease").definition).toBe(completed);
  expect(post).toHaveBeenCalledTimes(2);
});
