import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, useIsMutating } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense, startTransition, useState } from "react";

import { settle } from "../__tests__/fake-clock";
import { useAnyPendingMutation } from "./pending-writes";

/** What a render throws to suspend: a load that never ends, so a render that throws it is never
 *  committed. */
const neverLoads = new Promise<never>(() => {});

/** The key a transition moves the page to; a reader drawn for it suspends after its hook. */
const UNCOMMITTED = "uncommitted";

/** Where a row moves the page's key, inside a transition of its own. */
interface PageSwitch {
  show: (key: string) => void;
}

/** A page whose key starts as "committed", with its readers under one Suspense boundary. */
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

/** What a reader shows of whether a mutation of its key is pending, labelled with the hook that
 *  read it; for `UNCOMMITTED` it suspends instead, once its hook has run. */
function shownOrSuspend(hook: string, key: string, busy: boolean, rendered: string[]): ReactNode {
  rendered.push(`${hook}: ${key}`);
  if (key === UNCOMMITTED) throw neverLoads;
  return <output aria-label={hook}>{`${key}: ${busy}`}</output>;
}

/** A reader of pending writes through the index. */
function IndexedReader({ mutationKey, rendered }: { mutationKey: string; rendered: string[] }) {
  const busy = useAnyPendingMutation({ mutationKey: [mutationKey] });
  return shownOrSuspend("useAnyPendingMutation", mutationKey, busy, rendered);
}

/** TanStack's own reader of the same, the behaviour the index keeps. Each reader is a component
 *  of its own, so a change one of them hears draws only that one again. */
function NativeReader({ mutationKey, rendered }: { mutationKey: string; rendered: string[] }) {
  const busy = useIsMutating({ mutationKey: [mutationKey] }) > 0;
  return shownOrSuspend("useIsMutating", mutationKey, busy, rendered);
}

// A render React throws away, here a transition's that suspends after the hook, leaves the
// committed reader reading its own key: a mutation of that key that starts afterwards shows as
// pending, as it does through `useIsMutating`, which takes its filters only from a committed
// render (its options effect).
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
  // The transition rendered the indexed reader for its key and suspended, so the page still shows
  // what it committed.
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
