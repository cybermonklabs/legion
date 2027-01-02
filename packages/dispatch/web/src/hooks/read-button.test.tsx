import { describe, expect, jest, test } from "bun:test";
import { Button } from "@legion/design/ui";
import { notifyManager, onlineManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { realClock, tick } from "../__tests__/fake-clock";
import { userOnFakeClock } from "../__tests__/user";
import { ApiError, notOfferedYetError } from "../api/client";
import { oneTaskNotifications } from "../api/notify-scheduler";
import { type PageRead, usePageRead } from "../api/page-error";
import { DispatchQueryClient } from "../api/query-client";
import { ACTION_BOUND_MS, pressOfWrite, pressSaveOut } from "../components/focus-place";
import { heldPress } from "../components/held-press";
import { PageError } from "../components/PageError";
import { QueryError } from "../components/QueryError";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { type ButtonRead, readOut, useReadButton } from "./read-button";

const IDLE: ButtonRead = { fetchStatus: "idle" };
const OUT: ButtonRead = { fetchStatus: "fetching" };
const WAITS_FOR_THE_NETWORK: ButtonRead = { fetchStatus: "paused" };
const NO_ANSWER: ButtonRead = { error: new ApiError(503, { error: "busy" }), fetchStatus: "idle" };
const REFUSED: ButtonRead = { error: new ApiError(403, { error: "no" }), fetchStatus: "idle" };

type Step =
  | { readonly after: number }
  | { readonly gone: readonly ButtonRead[] }
  | { readonly reads: readonly ButtonRead[] };

interface Shown {
  readonly gone: boolean;
  readonly reads: readonly ButtonRead[];
}

interface ButtonPage {
  readonly button: HTMLElement;
  readonly sent: () => number;
  readonly show: (next: Shown) => Promise<void>;
  readonly user: ReturnType<typeof userOnFakeClock>;
}

async function focusOnPage(
  acts: (page: ButtonPage) => Promise<void>,
  {
    design = false,
    first = [IDLE],
    holds = false,
    landing = false,
  }: {
    design?: boolean;
    first?: readonly ButtonRead[];
    holds?: boolean;
    landing?: boolean;
  } = {}
): Promise<{ readonly focus: string; readonly sent: number }> {
  let show: (next: Shown) => void = () => undefined;
  let starts = 0;
  function More({ reads }: { readonly reads: readonly ButtonRead[] }): ReactNode {
    const more = useReadButton({
      ...(landing ? { landing: () => document.getElementById("named") } : {}),
      held: holds && reads.some(readOut),
      reads,
      start: () => {
        starts += 1;
        setTimeout(() => act(() => show({ gone: false, reads: reads.map(() => OUT) })));
      },
      words: { busy: "Loading…", idle: "Show more" },
    });
    return design ? (
      <Button {...more.props} pending={more.out}>
        {more.label}
      </Button>
    ) : (
      <button type="button" {...more.props}>
        {more.label}
      </button>
    );
  }
  function Place(): ReactNode {
    const [{ gone, reads }, setShown] = useState<Shown>({ gone: false, reads: first });
    show = setShown;
    return (
      <main tabIndex={-1}>
        <button id="named" type="button">
          Named
        </button>
        <button type="button">Row</button>
        {gone ? null : <More reads={reads} />}
      </main>
    );
  }
  jest.useFakeTimers();
  const stop = emulateChromiumFocusFixup();
  const view = render(<Place />);
  try {
    const button = screen.getByRole("button", { name: /^(Show more|Loading…)$/u });
    act(() => button.focus());
    await acts({
      button,
      sent: () => starts,
      show: async (next) => {
        act(() => show(next));
        await tick(300, 100);
      },
      user: userOnFakeClock(),
    });
    const { activeElement } = document;
    const focus =
      activeElement === document.body ? "the body" : (activeElement?.textContent ?? "nothing");
    return { focus, sent: starts };
  } finally {
    view.unmount();
    stop();
    realClock();
  }
}

async function focusAfter(
  steps: readonly Step[],
  options?: Parameters<typeof focusOnPage>[1]
): Promise<string> {
  const { focus } = await focusOnPage(async ({ button, sent, show, user }) => {
    await user.keyboard("{Enter}");
    await tick(10);
    expect(button).toHaveAccessibleName("Loading…");
    expect(button).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(sent(), "a held button started a second read").toBe(1);
    for (const step of steps) {
      if ("after" in step) await tick(step.after, 1_000);
      else if ("gone" in step) await show({ gone: true, reads: step.gone });
      else await show({ gone: false, reads: step.reads });
    }
  }, options);
  return focus;
}

test.each([
  ["a moment", 1_000, OUT],
  ["longer than a press lasts by itself", ACTION_BOUND_MS * 2, OUT],
  ["long, for the network", ACTION_BOUND_MS * 2, WAITS_FOR_THE_NETWORK],
])(
  "a read that is out for %s hands the focus on when its answer takes the button away",
  async (_for, ms, out) => {
    expect(await focusAfter([{ reads: [out] }, { after: ms }, { gone: [IDLE] }])).toBe("Row");
  }
);

const ANSWERED: Shown = { gone: true, reads: [IDLE] };
const LOST: Shown = { gone: false, reads: [NO_ANSWER] };
const READS: Shown = { gone: false, reads: [OUT] };

const leavesAndComesBack = async ({ user }: ButtonPage) => {
  await user.tab({ shift: true });
  await user.tab();
};

describe.each([
  ["a plain button", false],
  ["the design package's Button", true],
])("on %s", (_kind, design) => {
  test.each<{
    readonly acts: (page: ButtonPage) => Promise<void>;
    readonly first?: readonly ButtonRead[];
    readonly focus: string;
    readonly holds?: boolean;
    readonly landing?: boolean;
    readonly reader: string;
    readonly sent: number;
  }>([
    {
      acts: ({ user }) => user.keyboard("{Enter}"),
      first: [OUT],
      focus: "Row",
      reader: "presses it while it reads",
      sent: 0,
    },
    {
      acts: ({ button, user }) => user.click(button),
      first: [OUT],
      focus: "Row",
      reader: "clicks it while it reads",
      sent: 0,
    },
    {
      acts: async ({ user }) => {
        await user.keyboard("{Enter}");
        await tick(ACTION_BOUND_MS * 2, 1_000);
      },
      first: [WAITS_FOR_THE_NETWORK],
      focus: "Row",
      reader: "presses it while its read waits for the network",
      sent: 0,
    },
    {
      acts: ({ user }) => user.keyboard("{Enter}"),
      first: [OUT],
      focus: "Named",
      landing: true,
      reader: "presses it while it reads, where it names a landing",
      sent: 0,
    },
    {
      acts: async ({ user }) => {
        await user.keyboard("{Enter}");
        await user.tab({ shift: true });
        await user.tab({ shift: true });
      },
      first: [OUT],
      focus: "Named",
      reader: "presses it while it reads and then moves to another control",
      sent: 0,
    },
    {
      acts: async ({ show, user }) => {
        await user.keyboard("{Enter}");
        await show(LOST);
        await tick(5_000, 1_000);
        await show(READS);
      },
      first: [OUT],
      focus: "Row",
      reader: "presses it during a read with no answer, before the read that answers",
      sent: 0,
    },
    {
      acts: async () => undefined,
      first: [OUT],
      focus: "the body",
      reader: "never presses it",
      sent: 0,
    },
    {
      acts: async (page) => {
        await page.user.keyboard("{Enter}");
        await tick(10);
        await leavesAndComesBack(page);
        await page.user.keyboard("{Enter}");
      },
      focus: "Row",
      reader: "starts its read, tabs away and back, and presses it again",
      sent: 1,
    },
    {
      acts: async ({ button, user }) => {
        await user.keyboard("{Enter}");
        await tick(10);
        await user.pointer({ keys: "[MouseLeft]", target: screen.getByRole("main") });
        await user.click(button);
      },
      focus: "Row",
      reader: "starts its read, clicks beside it, and clicks it again",
      sent: 1,
    },
    {
      acts: async (page) => {
        await page.user.keyboard("{Enter}");
        await leavesAndComesBack(page);
        await page.user.keyboard("{Enter}");
      },
      first: [OUT],
      focus: "Row",
      reader: "presses it while it reads, tabs away and back, and presses it again",
      sent: 0,
    },
    {
      acts: async (page) => {
        await page.user.keyboard("{Enter}");
        await tick(10);
        await page.show(LOST);
        await leavesAndComesBack(page);
        await page.show(READS);
        await page.user.keyboard("{Enter}");
      },
      focus: "Row",
      reader: "gets no answer, tabs away and back, and presses it during the next read",
      sent: 1,
    },
    {
      acts: async ({ button, user }) => {
        await user.keyboard("{Enter}");
        await tick(10);
        await user.pointer({ keys: "[MouseLeft]", target: screen.getByRole("main") });
        await user.click(button);
      },
      focus: "Row",
      holds: true,
      reader: "starts its read, clicks beside it, and clicks it again while the part holds it too",
      sent: 1,
    },
    {
      acts: async ({ show, user }) => {
        await user.keyboard("{Enter}");
        await tick(10);
        await show(LOST);
        await tick(ACTION_BOUND_MS - 5_000, 1_000);
        await show(READS);
        await user.keyboard("{Enter}");
        await tick(10_000, 1_000);
      },
      focus: "Row",
      reader:
        "gets no answer, and presses it during a later read that ends after the first press's time",
      sent: 1,
    },
  ])(
    "once the answer takes the button away, a reader who $reader has the focus on $focus",
    async ({ acts, first = [IDLE], focus, holds = false, landing = false, sent }) => {
      const ends = await focusOnPage(
        async (page) => {
          await acts(page);
          await page.show(ANSWERED);
        },
        { design, first, holds, landing }
      );
      expect(ends).toEqual({ focus, sent });
    }
  );
});

test("of two reads, the one that ends first leaves the press to the other", async () => {
  const steps = [{ reads: [REFUSED, OUT] }, { after: 5_000 }, { gone: [REFUSED, IDLE] }];
  expect(await focusAfter(steps, { first: [NO_ANSWER, NO_ANSWER] })).toBe("Row");
});

test("a read that got no answer keeps the press for the next read's answer, and no longer than the bound", async () => {
  const later = [{ reads: [OUT] }, { after: 1_000 }, { gone: [IDLE] }];
  expect(await focusAfter([{ reads: [NO_ANSWER] }, { after: 20_000 }, ...later])).toBe("Row");
  expect(await focusAfter([{ reads: [NO_ANSWER] }, { after: ACTION_BOUND_MS }, ...later])).toBe(
    "the body"
  );
});

test("once a read has answered, what takes its button away later is not the reader's press", async () => {
  for (const answered of [IDLE, REFUSED]) {
    expect(await focusAfter([{ reads: [answered] }, { after: 1_000 }, { gone: [IDLE] }])).toBe(
      "the body"
    );
  }
});

test("a button that leaves with its component by its own press hands the focus to its landing", async () => {
  expect(await focusAfter([{ gone: [IDLE] }], { landing: true })).toBe("Named");
  expect(
    await focusAfter([{ reads: [IDLE] }, { after: 1_000 }, { gone: [IDLE] }], { landing: true }),
    "the landing took the focus of a removal that was not the reader's"
  ).toBe("the body");
});

type PageStep =
  | "another read of the page"
  | "no answer"
  | "online"
  | "offline"
  | "press"
  | "refused"
  | "the answer"
  | { readonly after: number };

function AgainButton({ page }: { readonly page: PageRead }): ReactNode {
  const again = useReadButton({
    landing: () => document.getElementById("named"),
    reads: [page],
    start: () => void page.refetch(),
    words: { busy: "Reading…", idle: "Again" },
  });
  return (
    <button type="button" {...again.props}>
      {again.label}
    </button>
  );
}

async function focusOfRetry(
  status: number,
  landing: boolean,
  steps: readonly PageStep[]
): Promise<string> {
  jest.useFakeTimers();
  const stop = emulateChromiumFocusFixup();
  notifyManager.setScheduler(oneTaskNotifications((run) => setTimeout(() => act(run))));
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let out = Promise.withResolvers<string>();
  const read = () => {
    out = Promise.withResolvers<string>();
    return out.promise;
  };
  function Page(): ReactNode {
    const query = useQuery({ queryFn: read, queryKey: ["page"] });
    const page = usePageRead(["page"], query);
    return (
      <main tabIndex={-1}>
        <button type="button">Tab</button>
        {page.replaced ? (
          landing ? (
            <AgainButton page={page} />
          ) : (
            <PageError message="Could not load." reads={[page]} />
          )
        ) : query.data === undefined ? null : (
          <>
            <button type="button">Row</button>
            <button id="named" type="button">
              Named
            </button>
          </>
        )}
      </main>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Page />
    </QueryClientProvider>
  );
  const taken: Record<Exclude<Extract<PageStep, string>, "press">, () => void> = {
    "another read of the page": () => void client.refetchQueries({ queryKey: ["page"] }),
    "no answer": () => out.reject(new ApiError(503, { error: "busy" })),
    offline: () => onlineManager.setOnline(false),
    online: () => onlineManager.setOnline(true),
    refused: () => out.reject(new ApiError(403, { error: "no" })),
    "the answer": () => out.resolve("text"),
  };
  const user = userOnFakeClock();
  try {
    await tick(10);
    await act(async () => out.reject(new ApiError(status, { error: "no" })));
    await tick(200, 50);
    act(() => screen.getByRole("button", { name: landing ? "Again" : "Retry" }).focus());
    for (const step of steps) {
      if (step === "press") await user.keyboard("{Enter}");
      else if (typeof step === "string") await act(async () => taken[step]());
      if (typeof step === "string") await tick(200, 50);
      else await tick(step.after, 1_000);
    }
    const { activeElement } = document;
    return activeElement === document.body ? "the body" : (activeElement?.textContent ?? "nothing");
  } finally {
    onlineManager.setOnline(true);
    view.unmount();
    client.clear();
    notifyManager.setScheduler((tell) => tell());
    stop();
    realClock();
  }
}

const PLACES: readonly (readonly [string, boolean, string, number[]])[] = [
  ["the button's own place", true, "Named", [403, 404, 503]],
  ["a control nearby", false, "Row", [500, 503]],
];

for (const [where, landing, name, endings] of PLACES) {
  test.each(endings)(
    `Retry of a page whose read had ended with %i hands the focus to ${where}, however long its read is out`,
    async (status) => {
      expect(await focusOfRetry(status, landing, ["press", { after: 2_000 }, "the answer"])).toBe(
        name
      );
      const waits = ["offline", "press", { after: 80_000 }, "online", "the answer"] as const;
      expect(await focusOfRetry(status, landing, waits)).toBe(name);
    }
  );

  test.each(endings)(
    `Retry of a page whose read had ended with %i, once it gets no answer, hands the focus to ${where} when the page's next read answers`,
    async (status) => {
      const steps = ["press", "no answer", { after: 20_000 }] as const;
      const next = ["another read of the page", "the answer"] as const;
      expect(await focusOfRetry(status, landing, [...steps, ...next])).toBe(name);
      const refusedBetween = ["another read of the page", "refused", { after: 10_000 }] as const;
      expect(await focusOfRetry(status, landing, [...steps, ...refusedBetween, ...next])).toBe(
        landing ? name : "Tab"
      );
    }
  );
}

test("the time after no answer counts once: a later read of the page neither renews it nor stops it, and a new press starts anew", async () => {
  const failsAgain = [{ after: 25_000 }, "another read of the page", "no answer"] as const;
  const answers = ["another read of the page", "the answer"] as const;
  expect(
    await focusOfRetry(503, true, [
      "press",
      "no answer",
      ...failsAgain,
      ...failsAgain,
      { after: 15_000 },
      ...answers,
    ])
  ).toBe("the body");
  expect(
    await focusOfRetry(503, true, [
      "press",
      "no answer",
      "offline",
      "another read of the page",
      { after: 65_000 },
      "online",
      "the answer",
    ])
  ).toBe("the body");
  expect(
    await focusOfRetry(503, true, [
      "press",
      "no answer",
      { after: 50_000 },
      "press",
      "no answer",
      { after: 50_000 },
      ...answers,
    ])
  ).toBe("Named");
});

interface Errors {
  readonly answer: (at: number) => Promise<void>;
  readonly noAnswer: (at: number) => Promise<void>;
  readonly readAgain: (at: number) => Promise<void>;
  readonly remove: (at: number) => void;
  readonly retries: readonly HTMLElement[];
  readonly user: ReturnType<typeof userOnFakeClock>;
}

async function focusAmongErrors(
  count: number,
  pressed: number,
  then: (errors: Errors) => Promise<void>,
  { drawn = "page", write }: { drawn?: "page" | "plain" | "stays"; write?: number } = {}
): Promise<string> {
  jest.useFakeTimers();
  const stop = emulateChromiumFocusFixup();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const places = Array.from({ length: count }, (_, at) => at);
  const answers = places.map(() => Promise.withResolvers<string>());
  const waits = (at: number) => answers[at] as ReturnType<typeof Promise.withResolvers<string>>;
  let down = true;
  let removePart: (at: number) => void = () => undefined;
  function Part({ at }: { readonly at: number }): ReactNode {
    const query = useQuery({
      queryFn: () => {
        if (down) return Promise.reject(new ApiError(503, { error: "busy" }));
        answers[at] = Promise.withResolvers<string>();
        return waits(at).promise;
      },
      queryKey: ["part", at],
    });
    const page = usePageRead(["part", at], query);
    const own = useReadButton({
      reads: at === write ? [] : [query],
      start: () => void query.refetch(),
      words: { busy: "Retrying…", idle: "Retry" },
    });
    if (drawn === "stays" || at === write) {
      if (query.data !== undefined) return <p>{query.data}</p>;
      return (
        <button type="button" {...own.props}>
          {own.label}
        </button>
      );
    }
    if (!page.replaced) return <p>{query.data}</p>;
    const message = `Could not load part ${at}.`;
    if (drawn === "page") return <PageError message={message} reads={[page]} />;
    return <QueryError message={message} onRetry={() => void query.refetch()} reads={[query]} />;
  }
  function Parts(): ReactNode {
    const [gone, setGone] = useState<readonly number[]>([]);
    removePart = (at) => setGone((before) => [...before, at]);
    return places.map((at) => (gone.includes(at) ? null : <Part at={at} key={at} />));
  }
  const view = render(
    <QueryClientProvider client={client}>
      <main tabIndex={-1}>
        <button type="button">Row</button>
        <Parts />
      </main>
    </QueryClientProvider>
  );
  const user = userOnFakeClock();
  const readAgain = (at: number) =>
    act(async () => void client.refetchQueries({ queryKey: ["part", at] }));
  try {
    await tick(200, 50);
    const retries = screen.getAllByRole("button", { name: "Retry" });
    down = false;
    onlineManager.setOnline(false);
    act(() => retries[pressed]?.focus());
    for (const at of places) if (at !== pressed) await readAgain(at);
    await user.keyboard("{Enter}");
    await tick(3_000, 1_000);
    await act(async () => onlineManager.setOnline(true));
    await then({
      answer: (at) => act(async () => waits(at).resolve("Loaded")),
      noAnswer: (at) =>
        act(async () => waits(at).reject(new ApiError(503, { error: "still busy" }))),
      readAgain,
      remove: (at) => act(() => removePart(at)),
      retries,
      user,
    });
    await tick(500, 100);
    const { activeElement } = document;
    const at = retries.findIndex((retry) => retry === activeElement);
    if (at >= 0) return `Retry ${at}`;
    if (activeElement === screen.getByRole("main")) return "the main area";
    return activeElement === document.body ? "the body" : (activeElement?.textContent ?? "nothing");
  } finally {
    onlineManager.setOnline(true);
    view.unmount();
    client.clear();
    stop();
    realClock();
  }
}

describe.each([0, 4, 20, 300, 10_000])("errors whose reads answer %i ms apart", (apart) => {
  test.each([
    ["two, the last pressed", [1, 0]],
    ["three, the last pressed", [2, 1, 0]],
    ["four, the last pressed", [3, 2, 1, 0]],
    ["four, the first pressed", [0, 1, 2, 3]],
    ["four, the third pressed", [2, 3, 0, 1]],
  ])("hand the focus from one Retry to the next, to a control that stays: %s", async (_, order) => {
    const end = await focusAmongErrors(order.length, order[0] ?? 0, async ({ answer }) => {
      for (const at of order) {
        await answer(at);
        if (apart > 0) await tick(apart, Math.min(apart, 1_000));
      }
    });
    expect(end).toBe("Row");
  });
});

test("a Retry that has the focus from the Retry beside it keeps it when its read gets no answer, and hands it on once a later read of the page answers", async () => {
  const fails = async ({ answer, noAnswer }: Errors) => {
    await answer(1);
    await tick(300, 100);
    await noAnswer(0);
  };
  expect(await focusAmongErrors(2, 1, fails)).toBe("Retry 0");
  const answersLater = async (errors: Errors) => {
    await fails(errors);
    await tick(20_000, 1_000);
    await errors.readAgain(0);
    await errors.answer(0);
  };
  expect(await focusAmongErrors(2, 1, answersLater)).toBe("Row");
});

test.each([
  ["whose reads are plain queries", "plain", 3],
  ["whose components stay drawn once the button has gone", "stays", 2],
  ["whose components stay drawn once the button has gone", "stays", 3],
] as const)(
  "errors %s hand the focus on from one Retry to the next too (%#)",
  async (_, drawn, count) => {
    const answerUpwards = async ({ answer }: Errors) => {
      for (let at = count - 1; at >= 0; at -= 1) {
        await answer(at);
        await tick(300, 100);
      }
    };
    expect(await focusAmongErrors(count, count - 1, answerUpwards, { drawn })).toBe("Row");
  }
);

test("the Retry of a write that has the focus from the Retry below it hands it on to nothing when somebody removes its item", async () => {
  const removed = async ({ answer, remove, retries }: Errors) => {
    await answer(1);
    await tick(300, 100);
    expect(retries[0]).toHaveFocus();
    remove(0);
  };
  expect(await focusAmongErrors(2, 1, removed, { write: 0 })).toBe("the body");
});

test.each([
  [
    "a draw above pushes it out of the window and the browser moves the scroll by itself",
    600,
    1_400,
    1_673,
    "Row",
  ],
  ["a draw above pushes it out of the window and the scroll stays", 600, 1_400, 891, "Row"],
  ["the reader scrolls it out of the window", 600, -182, 1_673, "the main area"],
])("a Retry whose neighbour above goes first, when %s", async (_when, top, next, scroll, name) => {
  const drawnAt = (retry: HTMLElement | undefined, y: number) => {
    if (retry !== undefined) retry.getBoundingClientRect = () => new DOMRect(0, y, 60, 20);
  };
  try {
    const end = await focusAmongErrors(2, 1, async ({ answer, retries }) => {
      window.scrollTo(0, 891);
      drawnAt(retries[1], top);
      await tick(50, 10);
      await answer(0);
      drawnAt(retries[1], next);
      window.scrollTo(0, scroll);
      await tick(32, 16);
      await answer(1);
    });
    expect(end).toBe(name);
  } finally {
    window.scrollTo(0, 0);
  }
});

test.each([
  [
    "a draw above pushes it out of the window and the browser moves the scroll",
    1_400,
    1_673,
    "Row",
  ],
  ["a draw above pushes it out of the window and the scroll stays", 1_400, 891, "Row"],
  ["the reader scrolls it out of the window", -182, 1_673, "the main area"],
])(
  "a Retry that has the focus from the one below it, when %s",
  async (_when, next, scroll, name) => {
    const drawnAt = (retry: HTMLElement | undefined, y: number) => {
      if (retry !== undefined) retry.getBoundingClientRect = () => new DOMRect(0, y, 60, 20);
    };
    try {
      const end = await focusAmongErrors(2, 1, async ({ answer, retries }) => {
        window.scrollTo(0, 891);
        drawnAt(retries[0], 600);
        await tick(50, 10);
        await answer(1);
        await tick(300, 100);
        expect(retries[0]).toHaveFocus();
        drawnAt(retries[0], next);
        window.scrollTo(0, scroll);
        await tick(32, 16);
        await answer(0);
      });
      expect(end).toBe(name);
    } finally {
      window.scrollTo(0, 0);
    }
  }
);

test("Enter on the busy Retry between two hops does not stop the chain", async () => {
  const presses = async ({ answer, user }: Errors) => {
    await answer(2);
    await tick(300, 100);
    await user.keyboard("{Enter}");
    await answer(1);
    await tick(300, 100);
    await answer(0);
  };
  expect(await focusAmongErrors(3, 2, presses)).toBe("Row");
});

test.each([
  ["refused", () => new ApiError(403, { error: "no" }), false],
  ["refused for now", notOfferedYetError, true],
] as const)(
  "a chain that begins with a save, whose reads two sections are %s, ends on a control that stays",
  async (_, refusal, offersRetry) => {
    jest.useFakeTimers();
    const stop = emulateChromiumFocusFixup();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const sections = ["one", "two"] as const;
    const answers = sections.map(() => Promise.withResolvers<string>());
    let mode: "answers" | "refuses" | "waits" = "answers";
    let saveAnswered: () => void = () => undefined;
    const read = (at: number) => {
      if (mode === "answers") return Promise.resolve("Loaded");
      if (mode === "refuses") return Promise.reject(refusal());
      return (answers[at] as ReturnType<typeof Promise.withResolvers<string>>).promise;
    };
    function Section({ at }: { readonly at: number }): ReactNode {
      const query = useQuery({ queryFn: () => read(at), queryKey: ["section", at] });
      const page = usePageRead(["section", at], query);
      if (page.replaced) return <PageError message={`Could not load ${at}.`} reads={[page]} />;
      if (at > 0) return <p>{query.data}</p>;
      const save = () => {
        const press = pressOfWrite();
        const end = pressSaveOut(press);
        saveAnswered = () => end(true);
      };
      return (
        <button type="button" {...heldPress(false, save)}>
          Save
        </button>
      );
    }
    const view = render(
      <QueryClientProvider client={client}>
        <main tabIndex={-1}>
          <button type="button">Row</button>
          <Section at={0} />
          <Section at={1} />
        </main>
      </QueryClientProvider>
    );
    try {
      await tick(200, 50);
      act(() => screen.getByRole("button", { name: "Save" }).focus());
      await userOnFakeClock().keyboard("{Enter}");
      mode = "refuses";
      act(() => saveAnswered());
      await act(async () => void client.invalidateQueries());
      await tick(200, 50);
      const [first, second] = screen.queryAllByRole("button", { name: "Retry" });
      const atError = offersRetry ? first : screen.getByRole("button", { name: "Row" });
      expect(document.activeElement).toBe(atError as HTMLElement);
      mode = "waits";
      await act(async () => void client.invalidateQueries());
      await tick(50, 10);
      await act(async () => answers[0]?.resolve("Loaded"));
      await tick(300, 50);
      expect(first?.isConnected ?? false).toBe(false);
      await act(async () => answers[1]?.resolve("Loaded"));
      await tick(500, 50);
      expect(second?.isConnected ?? false).toBe(false);
      expect(document.activeElement?.tagName).toBe("BUTTON");
    } finally {
      view.unmount();
      client.clear();
      stop();
      realClock();
    }
  }
);

test("a Retry that has the focus from the Retry beside it hands nothing on when its place is removed, when the reader has moved, also where they came back, or once the time after the press is over", async () => {
  const removed = async ({ answer, remove }: Errors) => {
    await answer(1);
    await tick(300, 100);
    remove(0);
  };
  expect(await focusAmongErrors(2, 1, removed)).toBe("the body");
  const moved = async ({ answer, user }: Errors) => {
    await answer(2);
    await tick(300, 100);
    await user.tab({ shift: true });
    await answer(1);
  };
  expect(await focusAmongErrors(3, 2, moved)).toBe("Retry 0");
  const back = async ({ answer, user }: Errors) => {
    await answer(1);
    await tick(300, 100);
    await user.tab({ shift: true });
    await user.tab();
    await answer(0);
  };
  expect(await focusAmongErrors(2, 1, back)).toBe("the body");
  const late = async ({ answer }: Errors) => {
    await answer(2);
    await tick(ACTION_BOUND_MS / 2, 1_000);
    await answer(1);
    await tick(ACTION_BOUND_MS / 2 + 1_000, 1_000);
    await answer(0);
  };
  expect(await focusAmongErrors(3, 2, late)).toBe("the body");
});
