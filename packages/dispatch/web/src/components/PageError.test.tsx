import { expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery, useQueryClient } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { noAnswer, refusal } from "../__tests__/kept-page";
import { watchScrolls } from "../__tests__/scroll-box";
import { seeded } from "../__tests__/seeded";
import { userOnFakeClock } from "../__tests__/user";
import { usePageRead } from "../api/page-error";
import { DispatchQueryClient } from "../api/query-client";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { ACTION_BOUND_MS, endPressOnLeaving, endSavesOfPage } from "./focus-place";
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
    <main aria-label="Main content">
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
  let pressed: string | undefined;
  let saved = false;
  let given = false;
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
        pressed = step.startsWith("presses") ? step : undefined;
        saved ||= pressed === "presses Save";
        if (pressed !== undefined) await user.keyboard("{Enter}");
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
      const landed = after !== document.body;
      const replaced = screen.queryByRole("button", { name: /^Retry/ });
      const handsOn = pressed !== undefined || (replaced !== null ? saved : given);
      if (stays ? after !== before : landed !== handsOn) {
        return `seed ${seed}: ${taken.join(", ")}: ${before?.textContent} ${stays ? "stays" : "goes"}, ${JSON.stringify({ given, pressed, saved })}, and the focus is on ${focused()}`;
      }
      if (!stays) given = landed && after === replaced;
      const answered = step === "the read answers" || step === "the read is refused";
      if (answered && out === undefined) pressed = undefined;
    }
    return undefined;
  } finally {
    disarm();
    endPressOnLeaving();
    endSavesOfPage();
    view.unmount();
    client.clear();
  }
}

async function errorAfterSave() {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const reads: ReturnType<typeof Promise.withResolvers<string>>[] = [];
  const view = render(
    <QueryClientProvider client={client}>
      <Page
        read={() => {
          const read = Promise.withResolvers<string>();
          reads.push(read);
          return read.promise;
        }}
      />
    </QueryClientProvider>
  );
  const user = userOnFakeClock();
  const end = async (at: number, how: (read: (typeof reads)[number]) => void) => {
    const read = reads[at];
    if (read === undefined) throw new Error(`the page made ${reads.length} reads`);
    await act(async () => how(read));
    await tick(300, 100);
  };
  await tick(0);
  await end(0, (read) => read.resolve("Loaded"));
  act(() => screen.getByRole("button", { name: "Save" }).focus());
  await user.keyboard("{Enter}");
  await tick(300, 100);
  await end(1, (read) => read.reject(refusal()));
  expect(focused()).toBe("Retry");
  await act(async () => void client.invalidateQueries({ queryKey: KEY }));
  await tick(300, 100);
  expect(focused()).toBe("Retrying…");
  return {
    end,
    reads,
    restore: () => {
      disarm();
      view.unmount();
      client.clear();
    },
    user,
  };
}

type AfterSave = Awaited<ReturnType<typeof errorAfterSave>>;

const BEFORE_THE_ANSWER: Record<string, readonly [string, (page: AfterSave) => Promise<void>]> = {
  "does nothing": ["Pin", async () => undefined],
  "presses the Retry that the read holds": ["Pin", ({ user }) => user.keyboard("{Enter}")],
  "tabs away": ["Pin", ({ user }) => user.tab({ shift: true })],
  "presses beside every control": [
    "the body",
    ({ user }) => user.pointer({ keys: "[MouseLeft]", target: screen.getByRole("main") }),
  ],
  "goes to another page": ["the body", async () => window.history.pushState(null, "", "/another")],
  "waits longer than the save's press can last": ["the body", () => tick(ACTION_BOUND_MS, 1_000)],
};

test.each(Object.entries(BEFORE_THE_ANSWER))(
  "an error that took the focus after a save gives it back once a later read answers, unless the reader left it: one who %s",
  async (_how, [expected, before]) => {
    jest.useFakeTimers();
    const stopFixup = emulateChromiumFocusFixup();
    const address = window.location.href;
    const page = await errorAfterSave();
    try {
      await before(page);
      await tick(300, 100);
      expect(page.reads.length).toBe(3);
      await page.end(2, (read) => read.resolve("Loaded again"));
      expect(focused()).toBe(expected);
    } finally {
      window.history.replaceState(null, "", address);
      page.restore();
      stopFixup();
      realClock();
    }
  }
);

test("an error whose button the reader has scrolled away from gives the focus back to its region, not to a button out of sight, and scrolls nothing", async () => {
  jest.useFakeTimers();
  const stopFixup = emulateChromiumFocusFixup();
  const page = await errorAfterSave();
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.tagName === "BUTTON"
      ? new DOMRect(0, -900, 100, 40)
      : new DOMRect(0, 0, window.innerWidth, window.innerHeight);
  });
  let scrolled = false;
  const stopWatching = watchScrolls(() => {
    scrolled = true;
  });
  try {
    await page.end(2, (read) => read.resolve("Loaded again"));
    const main = screen.getByRole("main", { name: "Main content" });
    expect(main).toHaveFocus();
    await page.user.keyboard("{Enter} ");
    expect(page.reads).toHaveLength(3);
    expect(main).toHaveFocus();
    await page.user.tab();
    expect(screen.getByRole("button", { name: "Pin" })).toHaveFocus();
    expect(scrolled).toBe(false);
  } finally {
    stopWatching();
    box.mockRestore();
    page.restore();
    stopFixup();
    realClock();
  }
});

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

test("Retry that gets no answer keeps the press for the read that the page starts by itself", async () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let read = async (): Promise<string> => {
    throw noAnswer();
  };
  const stop = emulateChromiumFocusFixup();
  const view = render(
    <QueryClientProvider client={client}>
      <Page read={() => read()} />
    </QueryClientProvider>
  );
  try {
    const user = userOnFakeClock();
    await tick(300, 100);
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await tick(300, 100);
    expect(focused()).toBe("Retry");

    read = async () => "Loaded";
    await tick(20_000, 1_000);
    await act(async () => void client.refetchQueries({ queryKey: KEY }));
    await tick(300, 100);
    expect(retry.isConnected).toBe(false);
    expect(focused()).toBe("Pin");
  } finally {
    disarm();
    view.unmount();
    stop();
    client.clear();
    realClock();
  }
});
