import { expect, test } from "bun:test";
import {
  type Mutation,
  QueryClient,
  QueryClientProvider,
  useIsMutating,
} from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import {
  createRef,
  type ReactNode,
  type Ref,
  Suspense,
  startTransition,
  useImperativeHandle,
  useState,
} from "react";

import { BeforeEffects, stepBeforeEffects } from "../__tests__/before-effects";
import { settle } from "../__tests__/fake-clock";
import { useAnyPendingMutation, useKeyedMutationState } from "./pending-writes";

const neverLoads = new Promise<never>(() => {});

const UNCOMMITTED = "uncommitted";

interface PageSwitch {
  show: (key: string) => void;
}

function Page({
  at,
  children,
}: {
  readonly at: Ref<PageSwitch>;
  readonly children: (key: string) => ReactNode;
}): ReactNode {
  const [key, setKey] = useState("committed");
  useImperativeHandle(at, () => ({ show: setKey }), []);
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
  const page = createRef<PageSwitch>();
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
    startTransition(() => page.current?.show(UNCOMMITTED));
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

function PendingNames({ mutationKey, name }: { mutationKey: string; name: string }): ReactNode {
  const names = useKeyedMutationState({
    filters: {
      mutationKey: [mutationKey],
      predicate: (mutation: Mutation) => mutation.state.variables === name,
      status: "pending",
    },
    select: (mutation) => String(mutation.state.variables),
  });
  return <output aria-label="Pending names">{names.join(" ")}</output>;
}

function writes(client: QueryClient) {
  const answers: ReturnType<typeof Promise.withResolvers<void>>[] = [];
  const requests: Promise<unknown>[] = [];
  return {
    finish: () =>
      act(async () => {
        for (const answer of answers) answer.resolve();
        await Promise.all(requests);
      }),
    send: (mutationKey: string, name: string) =>
      act(async () => {
        const answer = Promise.withResolvers<void>();
        answers.push(answer);
        requests.push(
          client
            .getMutationCache()
            .build(client, { mutationFn: () => answer.promise, mutationKey: [mutationKey] })
            .execute(name)
        );
        await settle();
      }),
  };
}

const pendingNames = () => screen.getByRole("status", { name: "Pending names" }).textContent;

test("a reader hears a write under its key by the test it was given last, also where it was given that test after it began to listen", async () => {
  const client = new QueryClient();
  const sent = writes(client);
  const view = render(
    <QueryClientProvider client={client}>
      <PendingNames mutationKey="draft" name="first" />
    </QueryClientProvider>
  );
  try {
    await sent.send("draft", "second");
    expect(pendingNames()).toBe("");

    view.rerender(
      <QueryClientProvider client={client}>
        <PendingNames mutationKey="draft" name="second" />
      </QueryClientProvider>
    );
    await sent.send("draft", "third");

    expect(pendingNames()).toBe("second");
  } finally {
    await sent.finish();
    view.unmount();
  }
});

test("a reader given a new key shows the writes already pending under that key at once", async () => {
  const client = new QueryClient();
  const sent = writes(client);
  const { beforeEffects, step } = stepBeforeEffects();
  const firstDrawn: (string | null)[] = [];
  const view = render(
    <QueryClientProvider client={client}>
      <PendingNames mutationKey="first" name="draft" />
      <BeforeEffects step={step} />
    </QueryClientProvider>
  );
  try {
    await sent.send("second", "draft");
    expect(pendingNames()).toBe("");

    beforeEffects(() => firstDrawn.push(pendingNames()));
    view.rerender(
      <QueryClientProvider client={client}>
        <PendingNames mutationKey="second" name="draft" />
        <BeforeEffects step={step} />
      </QueryClientProvider>
    );

    expect(firstDrawn).toEqual(["draft"]);
    expect(pendingNames()).toBe("draft");
  } finally {
    await sent.finish();
    view.unmount();
  }
});
