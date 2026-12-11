import { expect, test } from "bun:test";
import {
  QueryClient,
  QueryClientProvider,
  type UseMutateFunction,
  useMutation,
} from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense, startTransition, useState } from "react";

import { holdNotifications } from "../../__tests__/commits";
import { settle } from "../../__tests__/fake-clock";
import { useStableMutationOptions } from "./stable-mutation-options";

/** What a render throws to suspend: a load that never ends, so a render that throws it is never
 *  committed. */
const neverLoads = new Promise<never>(() => {});

/** The version a transition moves the page to; a holder drawn for it suspends after its hooks. */
const UNCOMMITTED = "uncommitted";

/** What a row reads of its holders: each render, and each run of a `mutationFn`, by the holder
 *  and the version of the page it was drawn for. */
interface Log {
  readonly rendered: string[];
  readonly ran: string[];
}

/** Where a row moves the page's version, inside a transition of its own. */
interface PageSwitch {
  show: (version: string) => void;
}

/** A page whose version starts as "committed", with its holders under one Suspense boundary. */
function Page({
  at,
  children,
}: {
  readonly at: PageSwitch;
  readonly children: (version: string) => ReactNode;
}): ReactNode {
  const [version, setVersion] = useState("committed");
  at.show = setVersion;
  return <Suspense fallback="loading">{children(version)}</Suspense>;
}

/** The options a holder writes inline on each render: a new object, a new `mutationKey` array
 *  and a `mutationFn` that records which holder ran it, for which version. */
function renameOptions(holder: string, version: string, log: Log) {
  return {
    mutationFn: async () => {
      log.ran.push(`${holder}: ${version}`);
    },
    mutationKey: ["rename"],
  };
}

/** A holder's button, drawn once its hooks have run; for `UNCOMMITTED` it suspends instead. */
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

/** A holder whose options go through `useStableMutationOptions`. */
function StableHolder({ log, version }: { readonly log: Log; readonly version: string }) {
  const mutation = useMutation(useStableMutationOptions(renameOptions("stable", version, log)));
  return pressOrSuspend("stable", version, log, mutation.mutate);
}

/** A holder that hands `useMutation` its options as written, the behaviour the stable options
 *  keep. */
function WrittenHolder({ log, version }: { readonly log: Log; readonly version: string }) {
  const mutation = useMutation(renameOptions("as written", version, log));
  return pressOrSuspend("as written", version, log, mutation.mutate);
}

// A render React throws away, here a transition's that suspends after the hooks, changes nothing
// the committed holder does: a press on the button the page shows runs the `mutationFn` of the
// render that drew it, as `useMutation` does with the options as written, which it takes only
// from a committed render (its `setOptions` effect). The run starts before React draws the holder
// again, as in a browser, where TanStack tells the holder of the press on its notify manager's
// timer (`holdNotifications`): told at once, as the preload has it, the press would draw the
// committed render again first, and that render would hand the trampoline its `mutationFn` anew.
test("a press runs the committed render's mutationFn, not that of a transition's render that suspended", async () => {
  const client = new QueryClient();
  const log: Log = { ran: [], rendered: [] };
  const page: PageSwitch = {
    show: () => {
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
    startTransition(() => page.show(UNCOMMITTED));
  });
  // The transition rendered the stable holder for its version and suspended, so the page still
  // shows the buttons it committed.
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
