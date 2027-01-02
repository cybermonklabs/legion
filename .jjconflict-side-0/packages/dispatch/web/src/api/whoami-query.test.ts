import { afterEach, expect, spyOn, test } from "bun:test";
import type { AuthenticatedUser } from "@legion/contracts";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { api } from "./client";
import { whoAmIQuery } from "./queries";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
});

test("a whoami answer that moves only the event head keeps the person its observers hold", async () => {
  const answers: AuthenticatedUser[] = [
    { event_head: "1", kind: "user", login: "alice" },
    { event_head: "2", kind: "user", login: "alice" },
    { event_head: "3", kind: "user", login: "bob" },
  ];
  restores.push(
    spyOn(api, "whoAmI").mockImplementation(async () => {
      const answer = answers.shift();
      if (answer === undefined) throw new Error("whoami was read once too often");
      return answer;
    })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  await client.fetchQuery(whoAmIQuery());
  const observer = new QueryObserver(client, whoAmIQuery());
  const stop = observer.subscribe(() => {});
  try {
    const held = observer.getCurrentResult().data;

    await observer.refetch();
    expect(client.getQueryData(whoAmIQuery().queryKey)?.event_head).toBe("2");
    expect(observer.getCurrentResult().data, "the person after a moved event head").toBe(held);
    expect(held).toEqual({ kind: "user", login: "alice" });

    await observer.refetch();
    expect(observer.getCurrentResult().data).toEqual({ kind: "user", login: "bob" });
  } finally {
    stop();
    client.clear();
  }
});
