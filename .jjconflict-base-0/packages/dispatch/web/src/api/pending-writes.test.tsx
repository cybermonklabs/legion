import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, useIsMutating } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense, startTransition, useState } from "react";

import { settle } from "../__tests__/fake-clock";
import { useAnyPendingMutation } from "./pending-writes";

const neverLoads = new Promise<never>(() => {});

const UNCOMMITTED = "uncommitted";

interface PageSwitch {
  show: (key: string) => void;
}

function Page({
  at,
  children,
}: {
  readonly at: PageSwitch;
  readonly children: (key: string) => ReactNode;
}): ReactNode {
  const [key, setKey] = useState("committed");
  at.show = setKey;
  return <Suspense fallback="loading">{children(key)}</Suspense>;
}

function shownOrSuspend(hook: string, key: string, busy: boolean, rendered: string[]): ReactNode {
  rendered.push(`${hook}: ${key}`);
  if (key === UNCOMMITTED) throw neverLoads;
  return <output aria-label={hook}>{`${key}: ${busy}`}</output>;
}

function IndexedReader({ mutationKey, rendered }: { mutationKey: string; rendered: string[] }) {
  const busy = useAnyPendingMutation({ mutationKey: [mutationKey] });
  return shownOrSuspend("useAnyPendingMutation", mutationKey, busy, rendered);
}

function NativeReader({ mutationKey, rendered }: { mutationKey: string; rendered: string[] }) {
  const busy = useIsMutating({ mutationKey: [mutationKey] }) > 0;
  return shownOrSuspend("useIsMutating", mutationKey, busy, rendered);
}

test("a reader goes on hearing its committed key while a transition's render for another key is suspended", async () => {
  const client = new QueryClient();
  const rendered: string[] = [];
  const page: PageSwitch = {
    show: () => {
      throw new Error("the page is not drawn");
    },
  };
  render(
    <QueryClientProvider client={client}>
      <Page at={page}>
        {(key) => (
          <>
            <IndexedReader mutationKey={key} rendered={rendered} />
            <NativeReader mutationKey={key} rendered={rendered} />
          </>
        )}
      </Page>
    </QueryClientProvider>
  );
  const shown = (hook: string) => screen.getByRole("status", { name: hook }).textContent;

  await act(async () => {
    startTransition(() => page.show(UNCOMMITTED));
  });
  expect(rendered).toContain(`useAnyPendingMutation: ${UNCOMMITTED}`);
  expect([shown("useAnyPendingMutation"), shown("useIsMutating")]).toEqual([
    "committed: false",
    "committed: false",
  ]);

  const answer = Promise.withResolvers<void>();
  let request: Promise<unknown> | undefined;
  try {
    await act(async () => {
      request = client
        .getMutationCache()
        .build(client, { mutationFn: () => answer.promise, mutationKey: ["committed"] })
        .execute(undefined);
      await settle();
    });
    expect(client.isMutating({ mutationKey: ["committed"] })).toBe(1);
    expect([shown("useAnyPendingMutation"), shown("useIsMutating")]).toEqual([
      "committed: true",
      "committed: true",
    ]);
  } finally {
    await act(async () => {
      answer.resolve();
      await request;
    });
  }
});
