import { expect, jest, test } from "bun:test";
import { QueryClientProvider, useQuery, useQueryClient } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { noAnswer, refusal } from "../__tests__/kept-page";
import { seeded } from "../__tests__/seeded";
import { userOnFakeClock } from "../__tests__/user";
import { usePageRead } from "../api/page-error";
import { DispatchQueryClient } from "../api/query-client";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { heldPress } from "./held-press";
import { PageError } from "./PageError";
import { RefreshFailed } from "./RefreshFailed";

const KEY = ["page"];

function Page({ read }: { readonly read: () => Promise<string> }): ReactNode {
  const client = useQueryClient();
  const query = useQuery({ queryFn: read, queryKey: KEY });
  const page = usePageRead(KEY, query);
  const save = useKeyedWrite({
    inline: true,
    label: () => "Save",
    method: "POST",
    onSuccess: () => void client.invalidateQueries({ queryKey: KEY }),
    write: async () => ({ id: "saved" }),
  });
  return (
    <main>
      <button type="button">Pin</button>
      {page.replaced ? <PageError message="Could not load this page." reads={[page]} /> : null}
      {page.replaced || query.data === undefined ? null : (
        <>
          <RefreshFailed reads={[page]} what="this page" />
          <button {...heldPress(save.isPending, () => save.mutate())} type="button">
            Save
          </button>
        </>
      )}
    </main>
  );
}

const STEPS = [
  "presses Save",
  "presses Retry",
  "rests on Save",
  "rests on Retry",
  "a live event reads",
  "the read answers",
  "the read gets no answer",
  "the read is refused",
] as const;

function focused(): string {
  const { activeElement } = document;
  if (activeElement === null || activeElement === document.body) return "the body";
  return activeElement.textContent ?? "";
}

async function wrongAfter(seed: number): Promise<string | undefined> {
  const { pick } = seeded(seed);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let out: ReturnType<typeof Promise.withResolvers<string>> | undefined;
  const read = () => {
    out = Promise.withResolvers<string>();
    return out.promise;
  };
  const view = render(
    <QueryClientProvider client={client}>
      <Page read={read} />
    </QueryClientProvider>
  );
  const user = userOnFakeClock();
  const taken: string[] = [];
  const end = async (how: (read: ReturnType<typeof Promise.withResolvers<string>>) => void) => {
    const ending = out;
    out = undefined;
    await act(async () => {
      if (ending !== undefined) how(ending);
    });
    await tick(300, 100);
  };
  let pressed = false;
  try {
    await tick(0);
    await end((first) => first.resolve("Loaded"));
    for (let count = 0; count < 10; count += 1) {
      const step = pick(STEPS);
      const before = document.activeElement;
      if (step.startsWith("presses") || step.startsWith("rests")) {
        const control = screen.queryByRole("button", { name: step.split(" ").at(-1) ?? "" });
        if (control === null || control.getAttribute("aria-disabled") === "true") continue;
        await user.pointer({ keys: "[MouseLeft]", target: screen.getByRole("main") });
        act(() => control.focus());
        pressed = step.startsWith("presses");
        if (pressed) await user.keyboard("{Enter}");
        await tick(300, 100);
        taken.push(step);
        if (document.activeElement === control) continue;
        return `seed ${seed}: ${taken.join(", ")}: the focus is on ${focused()}`;
      }
      if (step === "a live event reads") {
        await act(async () => void client.invalidateQueries({ queryKey: KEY }));
        await tick(300, 100);
      } else if (out === undefined) continue;
      else if (step === "the read answers") await end((own) => own.resolve(`Loaded ${count}`));
      else if (step === "the read gets no answer") await end((own) => own.reject(noAnswer()));
      else await end((own) => own.reject(refusal()));
      taken.push(step);
      const after = document.activeElement;
      const stays = before?.isConnected === true;
      const right = stays ? after === before : pressed === (after !== document.body);
      if (!right) {
        return `seed ${seed}: ${taken.join(", ")}: ${before?.textContent} ${stays ? "stays" : "goes"}, ${pressed ? "pressed" : "not pressed"}, and the focus is on ${focused()}`;
      }
      const answered = step === "the read answers" || step === "the read is refused";
      if (answered && out === undefined) pressed = false;
    }
    return undefined;
  } finally {
    disarm();
    view.unmount();
    client.clear();
  }
}

test("the focus goes to a control that stays where the reader's own press took its control away, and nowhere else, in any order of the reads of a page", async () => {
  jest.useFakeTimers();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const wrong: string[] = [];
    for (let seed = 1; seed <= 60; seed += 1) {
      const found = await wrongAfter(seed);
      if (found !== undefined) wrong.push(found);
    }
    expect(wrong).toEqual([]);
  } finally {
    stopFixup();
    realClock();
  }
});
