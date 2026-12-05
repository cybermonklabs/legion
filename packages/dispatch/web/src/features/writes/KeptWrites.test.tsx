import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ApiError } from "../../api/client";
import { KeptWrites } from "./KeptWrites";
import { plainWrite, type Writes, writesOf } from "./write-store";

/** A store whose person, alice, pressed a write for each of `labels` that Dispatch refused, and
 *  whose session then lapsed: the writes the sign-in page's kept list shows, each with Discard. */
async function refusedWhileSignedOut(labels: readonly string[]): Promise<{
  readonly client: QueryClient;
  readonly writes: Writes;
}> {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const writes = writesOf(client);
  for (const label of labels) {
    await writes
      .run({
        detail: null,
        kind: plainWrite,
        label,
        method: "PATCH",
        presentation: "indicator",
        write: () => Promise.reject(new ApiError(422, { code: "ISSUE_INPUT", error: "refused" })),
      })
      .catch((error: unknown) => error);
  }
  writes.signedIn(undefined);
  expect(writes.rows().map((row) => [row.label, row.status, row.login])).toEqual(
    labels.map((label) => [label, "refused", "alice"])
  );
  return { client, writes };
}

// Discarding the last row of the sign-in page's kept list removes the list from the page, so
// focus moves to the sign-in page's link instead of dropping to the page body.
test("Discard on the last row of the sign-in page's kept list moves focus to the sign-in link", async () => {
  const user = userEvent.setup();
  const { client } = await refusedWhileSignedOut(["CORE-1 set to done"]);
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <section>
          <a href="/auth/start">Sign in with Google</a>
          <KeptWrites />
        </section>
      </main>
    </QueryClientProvider>
  );
  try {
    const signIn = screen.getByRole("link", { name: "Sign in with Google" });
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const discard = within(kept).getByRole("button", { name: "Discard" });
    act(() => discard.focus());
    expect(discard).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();
    expect(
      signIn,
      "Discard on the last row left focus on the body instead of the sign-in link"
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// A Discard pressed with the pointer hands the focus on to no other control. Chromium focuses a
// button that the pointer presses and draws it no focus ring, so a hand-off would put the focus,
// unseen, on the next row's Discard, and the next Space or Enter would discard that write too.
// happy-dom matches `:focus-visible` on every focused element, so this row makes the pressed
// button answer as Chromium does after a pointer press.
test("Discard pressed with the pointer on the sign-in page's kept list moves no focus to the next Discard", async () => {
  const user = userEvent.setup();
  const { client, writes } = await refusedWhileSignedOut([
    "CORE-1 set to done",
    "CORE-2 set to todo",
  ]);
  const first = writes.rows().find((row) => row.label === "CORE-1 set to done")?.id;
  const view = render(
    <QueryClientProvider client={client}>
      <KeptWrites />
    </QueryClientProvider>
  );
  try {
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const row = kept.querySelector(`[data-kept-write="${first}"]`) as HTMLElement;
    const discard = within(row).getByRole("button", { name: "Discard" });
    const matches = discard.matches.bind(discard);
    spyOn(discard, "matches").mockImplementation(
      (selectors: string) => selectors !== ":focus-visible" && matches(selectors)
    );

    await user.click(discard);
    expect(kept.querySelector(`[data-kept-write="${first}"]`)).toBeNull();
    const next = within(kept).getByRole("button", { name: "Discard" });
    expect(
      next,
      "a Discard pressed with the pointer moved the focus to the next Discard"
    ).not.toHaveFocus();
  } finally {
    view.unmount();
  }
});
