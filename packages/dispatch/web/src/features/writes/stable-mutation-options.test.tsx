import { expect, test } from "bun:test";
import {
  QueryClient,
  QueryClientProvider,
  type UseMutateFunction,
  useMutation,
} from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import {
  type ReactNode,
  type Ref,
  Suspense,
  startTransition,
  useImperativeHandle,
  useLayoutEffect,
  useState,
} from "react";

import { holdNotifications } from "../../__tests__/commits";
import { settle } from "../../__tests__/fake-clock";
import { useStableMutationOptions } from "./stable-mutation-options";

const neverLoads = new Promise<never>(() => {});

const UNCOMMITTED = "uncommitted";

interface Log {
  readonly rendered: string[];
  readonly ran: string[];
}

type PageSwitch = (version: string) => void;

function Page({
  at,
  children,
}: {
  readonly at: Ref<PageSwitch>;
  readonly children: (version: string) => ReactNode;
}): ReactNode {
  const [version, setVersion] = useState("committed");
  useImperativeHandle(at, () => setVersion, []);
  return <Suspense fallback="loading">{children(version)}</Suspense>;
}

function renameOptions(holder: string, version: string, log: Log) {
  return {
    mutationFn: async () => {
      log.ran.push(`${holder}: ${version}`);
    },
    mutationKey: ["rename"],
  };
}

function pressOrSuspend(
  holder: string,
  version: string,
  log: Log,
  mutate: UseMutateFunction<void, Error, void>
): ReactNode {
  log.rendered.push(`${holder}: ${version}`);
  if (version === UNCOMMITTED) throw neverLoads;
  return (
    <button type="button" onClick={() => mutate()}>
      {holder}
    </button>
  );
}

function StableHolder({ log, version }: { readonly log: Log; readonly version: string }) {
  const mutation = useMutation(useStableMutationOptions(renameOptions("stable", version, log)));
  return pressOrSuspend("stable", version, log, mutation.mutate);
}

function WrittenHolder({ log, version }: { readonly log: Log; readonly version: string }) {
  const mutation = useMutation(renameOptions("as written", version, log));
  return pressOrSuspend("as written", version, log, mutation.mutate);
}

test("a press runs the committed render's mutationFn, not that of a transition's render that suspended", async () => {
  const client = new QueryClient();
  const log: Log = { ran: [], rendered: [] };
  const page = {
    current: (_version: string): void => {
      throw new Error("the page is not drawn");
    },
  };
  render(
    <QueryClientProvider client={client}>
      <Page at={page}>
        {(version) => (
          <>
            <StableHolder log={log} version={version} />
            <WrittenHolder log={log} version={version} />
          </>
        )}
      </Page>
    </QueryClientProvider>
  );

  await act(async () => {
    startTransition(() => page.current(UNCOMMITTED));
  });
  expect(log.rendered).toContain(`stable: ${UNCOMMITTED}`);
  expect(screen.getByRole("button", { name: "stable" })).toBeInTheDocument();

  const notifications = holdNotifications();
  try {
    for (const holder of ["stable", "as written"]) {
      await act(async () => {
        screen.getByRole("button", { name: holder }).click();
        await settle();
      });
    }
  } finally {
    notifications.tell();
  }
  expect(log.ran).toEqual(["stable: committed", "as written: committed"]);
});

test("a pending write completes with the callbacks of its original mutation key", async () => {
  const client = new QueryClient();
  const started = Promise.withResolvers<void>();
  const finish = Promise.withResolvers<void>();
  const completed = Promise.withResolvers<void>();
  const calls: string[] = [];

  function Write({ name }: { readonly name: string }) {
    const { mutate } = useMutation(
      useStableMutationOptions({
        mutationKey: [name],
        mutationFn: async () => {
          started.resolve();
          await finish.promise;
        },
        onSuccess: () => {
          calls.push(`${name}: success`);
        },
        onSettled: () => {
          calls.push(`${name}: settled`);
          completed.resolve();
        },
      })
    );
    return (
      <button type="button" onClick={() => mutate()}>
        Write
      </button>
    );
  }

  const page = (name: string) => (
    <QueryClientProvider client={client}>
      <Write name={name} />
    </QueryClientProvider>
  );
  const { rerender } = render(page("original"));
  await act(async () => {
    screen.getByRole("button", { name: "Write" }).click();
    await started.promise;
  });
  rerender(page("replacement"));
  await act(async () => {
    finish.resolve();
    await completed.promise;
  });
  expect(calls).toEqual(["original: success", "original: settled"]);
});

test("a write pressed in a layout effect of the first mount runs", async () => {
  const client = new QueryClient();
  const ran: string[] = [];

  function Write() {
    const [redrawn, setRedrawn] = useState(false);
    const { mutate } = useMutation(
      useStableMutationOptions({
        mutationFn: async () => {
          ran.push("write");
        },
        mutationKey: ["first mount"],
        onMutate: () => {
          ran.push("onMutate");
        },
      })
    );
    if (!redrawn) setRedrawn(true);
    useLayoutEffect(() => mutate(), [mutate]);
    return null;
  }

  await act(async () => {
    render(
      <QueryClientProvider client={client}>
        <Write />
      </QueryClientProvider>
    );
    await settle();
  });
  expect(ran).toEqual(["onMutate", "write"]);
});

test("a render that keeps the options' meaning keeps their object, a changed value makes a new one that keeps the equal values, and a press runs the newest committed callbacks", async () => {
  const client = new QueryClient();
  const seen: Record<string, unknown>[] = [];
  const ran: string[] = [];

  function Holder({ retry, version }: { readonly retry: number; readonly version: string }) {
    const options = useStableMutationOptions({
      meta: { shown: { as: "same" } },
      mutationFn: async () => {
        ran.push(version);
      },
      mutationKey: ["kept", { deep: true }],
      retry,
    });
    seen.push(options as unknown as Record<string, unknown>);
    const { mutate } = useMutation(options);
    return (
      <button type="button" onClick={() => mutate()}>
        Write
      </button>
    );
  }

  const page = (retry: number, version: string) => (
    <QueryClientProvider client={client}>
      <Holder retry={retry} version={version} />
    </QueryClientProvider>
  );
  const view = render(page(0, "first"));
  try {
    const first = seen.at(-1);
    view.rerender(page(0, "second"));
    expect(seen.at(-1)).toBe(first);
    view.rerender(page(1, "third"));
    const changed = seen.at(-1);
    expect(changed).not.toBe(first);
    expect(changed?.retry).toBe(1);
    expect(changed?.mutationKey).toBe(first?.mutationKey);
    expect(changed?.meta).toBe(first?.meta);
    expect(changed?.mutationFn).toBe(first?.mutationFn);
    await act(async () => {
      screen.getByRole("button", { name: "Write" }).click();
      await settle();
    });
    expect(ran).toEqual(["third"]);
  } finally {
    view.unmount();
  }
});

function RetryHolder({
  committed,
  version,
}: {
  readonly committed: unknown[];
  readonly version: string;
}) {
  const options = useStableMutationOptions({
    mutationFn: async () => {},
    mutationKey: ["retry"],
    retry: version === UNCOMMITTED ? 3 : 0,
  });
  useLayoutEffect(() => {
    committed.push(options);
  });
  if (version === UNCOMMITTED) throw neverLoads;
  return null;
}

test("a transition's render that suspended leaves the committed render's options in place", async () => {
  const committed: unknown[] = [];
  const page = {
    current: (_version: string): void => {
      throw new Error("the page is not drawn");
    },
  };
  const tree = () => (
    <Page at={page}>{(version) => <RetryHolder committed={committed} version={version} />}</Page>
  );
  const view = render(tree());
  try {
    await act(async () => {
      startTransition(() => page.current(UNCOMMITTED));
    });
    view.rerender(tree());
    await act(async () => {});
    expect(committed.length).toBeGreaterThan(1);
    expect(new Set(committed).size).toBe(1);
  } finally {
    view.unmount();
  }
});
