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
import { notOfferedYetError } from "../api/client";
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
        given = false;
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
      const error = screen.queryByText("Could not load this page.");
      const handsOn = pressed !== undefined || given || (error !== null && saved);
      if (stays ? after !== before : landed !== handsOn) {
        return `seed ${seed}: ${taken.join(", ")}: ${before?.textContent} ${stays ? "stays" : "goes"}, ${JSON.stringify({ given, pressed, saved })}, and the focus is on ${focused()}`;
      }
      if (!stays) given = landed && error?.parentElement?.contains(after) === true;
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
  await end(1, (read) => read.reject(notOfferedYetError()));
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

const PLACES: Record<string, readonly [string, (error: ReactNode) => ReactNode]> = {
  "the error's own link": [
    "Back to inbox",
    (error) => (
      <main aria-label="Main content">
        <section aria-label="Tokens">
          <button type="button">New token</button>
          {error}
          <a data-error-link="" href="/">
            Back to inbox
          </a>
        </section>
      </main>
    ),
  ],
  "the nearest control before it in its own part": [
    "New token",
    (error) => (
      <main aria-label="Main content">
        <button type="button">Pin</button>
        <section aria-label="Tokens">
          <button type="button">Help</button>
          <button type="button">New token</button>
          <input aria-label="Name" />
          <input aria-label="Expires" type="checkbox" />
          <button data-acts-at-once="" type="button">
            Delete
          </button>
          {error}
          <button type="button">Show more</button>
        </section>
      </main>
    ),
  ],
  "its own part, where no control stands before it": [
    "Tokens",
    (error) => (
      <main aria-label="Main content">
        <button type="button">Pin</button>
        <section aria-label="Tokens">
          <input aria-label="Name" />
          {error}
          <button type="button">Show more</button>
        </section>
      </main>
    ),
  ],
  "the nearest control before it in the main part": [
    "Pin",
    (error) => (
      <main aria-label="Main content">
        <button type="button">Pin</button>
        {error}
      </main>
    ),
  ],
  "the main part, and never the sidebar": [
    "Main content",
    (error) => (
      <>
        <nav>
          <a href="/agents">Agents</a>
        </nav>
        <main aria-label="Main content">{error}</main>
      </>
    ),
  ],
};

function PlacedPage({
  place,
  read,
}: {
  readonly place: (drawn: ReactNode, replaced: boolean) => ReactNode;
  readonly read: () => Promise<string>;
}): ReactNode {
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
  return place(
    page.replaced ? (
      <PageError message="Could not load this page." reads={[page]} />
    ) : (
      <button {...heldPress(save.isPending, () => save.mutate())} type="button">
        Save
      </button>
    ),
    page.replaced
  );
}

test.each(
  Object.entries(PLACES).flatMap(([where, [name, place]]) =>
    (["Save", "Retry"] as const).map((press) => [press, where, name, place] as const)
  )
)(
  "once the read after %s is refused, the error draws no Retry and the focus goes to %s",
  async (press, _where, name, place) => {
    jest.useFakeTimers();
    const stopFixup = emulateChromiumFocusFixup();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const reads: ReturnType<typeof Promise.withResolvers<string>>[] = [];
    const read = (): Promise<string> => {
      const out = Promise.withResolvers<string>();
      reads.push(out);
      return out.promise;
    };
    const end = async (how: (out: (typeof reads)[number] | undefined) => void) => {
      await act(async () => how(reads.at(-1)));
      await tick(300, 100);
    };
    const view = render(
      <QueryClientProvider client={client}>
        <PlacedPage place={place} read={read} />
      </QueryClientProvider>
    );
    const scrolled: unknown[] = [];
    const stopWatching = watchScrolls(() => scrolled.push("scrolled"));
    try {
      await tick(0);
      await end((out) => (press === "Retry" ? out?.reject(noAnswer()) : out?.resolve("Loaded")));
      act(() => screen.getByRole("button", { name: press }).focus());
      await userOnFakeClock().keyboard("{Enter}");
      await tick(300, 100);
      expect(reads).toHaveLength(2);
      await end((out) => out?.reject(refusal()));
      expect(screen.getByRole("alert")).toHaveTextContent("Could not load this page.");
      expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
      const { activeElement: landing } = document;
      expect(landing?.getAttribute("aria-label") ?? landing?.textContent).toBe(name);
      expect(scrolled).toEqual([]);
    } finally {
      stopWatching();
      disarm();
      endPressOnLeaving();
      endSavesOfPage();
      view.unmount();
      client.clear();
      stopFixup();
      realClock();
    }
  }
);

const COMES_BACK: readonly (readonly [string, string, string, (replaced: boolean) => ReactNode])[] =
  [
    [
      "its own part",
      "Tokens",
      "goes on when the page comes back with that part drawn anew",
      () => null,
    ],
    [
      "a control before it",
      "Item",
      "goes to nothing that acts at once when the page comes back with such a control in its place",
      (replaced) =>
        replaced ? (
          <button type="button">Item</button>
        ) : (
          <button data-acts-at-once="" type="button">
            Agree
          </button>
        ),
    ],
    [
      "a control before it",
      "Item",
      "moves to nothing when another person's act takes that control away",
      () => <button type="button">Item</button>,
    ],
  ];

test.each(
  COMES_BACK.flatMap(([where, landing, then, before]) =>
    (["Save", "Retry"] as const).map((press) => [press, where, then, landing, before] as const)
  )
)(
  "the focus that the error of a refused read after %s gave to %s %s",
  async (press, _where, then, landing, before) => {
    jest.useFakeTimers();
    const stopFixup = emulateChromiumFocusFixup();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const reads: ReturnType<typeof Promise.withResolvers<string>>[] = [];
    const end = async (how: (out: (typeof reads)[number] | undefined) => void) => {
      await act(async () => how(reads.at(-1)));
      await tick(300, 100);
    };
    const page = (taken: boolean) => (
      <QueryClientProvider client={client}>
        <PlacedPage
          place={(drawn, replaced) => (
            <main aria-label="Main content">
              <button type="button">Pin</button>
              <section aria-label="Tokens" key={String(replaced)}>
                {taken ? null : before(replaced)}
                {drawn}
              </section>
            </main>
          )}
          read={() => {
            const out = Promise.withResolvers<string>();
            reads.push(out);
            return out.promise;
          }}
        />
      </QueryClientProvider>
    );
    const view = render(page(false));
    try {
      await tick(0);
      await end((out) => (press === "Retry" ? out?.reject(noAnswer()) : out?.resolve("Loaded")));
      act(() => screen.getByRole("button", { name: press }).focus());
      await userOnFakeClock().keyboard("{Enter}");
      await tick(300, 100);
      await end((out) => out?.reject(refusal()));
      const { activeElement: landed } = document;
      expect(landed?.getAttribute("aria-label") ?? landed?.textContent).toBe(landing);
      if (then.startsWith("moves to nothing")) {
        view.rerender(page(true));
        await tick(300, 100);
        expect(screen.getByRole("alert")).toBeVisible();
        expect(focused()).toBe("the body");
        return;
      }
      await act(async () => void client.invalidateQueries({ queryKey: KEY }));
      await tick(300, 100);
      await end((out) => out?.resolve("Loaded again"));
      expect(screen.getByRole("button", { name: "Save" })).toBeVisible();
      expect(landed).not.toBeInTheDocument();
      expect(focused()).toBe("Pin");
    } finally {
      disarm();
      endPressOnLeaving();
      endSavesOfPage();
      view.unmount();
      client.clear();
      stopFixup();
      realClock();
    }
  }
);

test("a refused page offers Retry again once a later read gets no answer, with its words and its place kept and the focus where it was, until a later read is refused", async () => {
  jest.useFakeTimers();
  const stopFixup = emulateChromiumFocusFixup();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let read = () => Promise.resolve("Loaded");
  const view = render(
    <QueryClientProvider client={client}>
      <Page read={() => read()} />
    </QueryClientProvider>
  );
  const readAgain = async (next: () => Promise<string>) => {
    read = next;
    await act(async () => void client.refetchQueries({ queryKey: KEY }));
    await tick(300, 100);
  };
  const retry = () => screen.queryByRole("button", { name: "Retry" });
  try {
    await tick(300, 100);
    act(() => screen.getByRole("button", { name: "Pin" }).focus());
    await readAgain(() => Promise.reject(refusal()));
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Could not load this page.");
    expect(retry()).toBeNull();

    for (const again of [1, 2]) {
      await readAgain(() => Promise.reject(noAnswer()));
      expect(screen.getByRole("alert"), `no answer ${again}`).toBe(alert);
      expect(alert).toHaveTextContent("Could not load this page.");
      expect(retry()).toBeVisible();
      expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
      expect(focused()).toBe("Pin");

      await readAgain(() => Promise.reject(refusal()));
      expect(retry()).toBeNull();
      expect(focused()).toBe("Pin");
    }
    await readAgain(() => Promise.resolve("Loaded again"));
    expect(screen.getByRole("button", { name: "Save" })).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(focused()).toBe("Pin");
  } finally {
    disarm();
    endPressOnLeaving();
    endSavesOfPage();
    view.unmount();
    client.clear();
    stopFixup();
    realClock();
  }
});
