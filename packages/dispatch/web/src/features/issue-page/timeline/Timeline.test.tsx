import { afterEach, beforeEach, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, onFakeClock } from "../../../__tests__/fake-clock";
import { api } from "../../../api/client";
import { issueTimelineQuery } from "../../../api/queries";
import type { IssueTimeline } from "../../../api/types";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../shell/keymap";
import { treeEnterKey } from "../useTreeKeymap";
import { Timeline, type TimelineProps } from "./Timeline";
import {
  hoursFromNow,
  pullRequest,
  TIMELINE_KEY,
  TIMELINE_NOW,
  timelineDocument,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";
import { TIMELINE_WORDS } from "./timeline-words";

const HOUR = 3_600_000;
const MINUTE = 60_000;

beforeEach(() => {
  setSystemTime(TIMELINE_NOW);
});

afterEach(() => {
  setSystemTime();
});

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function renderTimeline(
  read: IssueTimeline | undefined,
  props: Omit<TimelineProps, "issueKey"> = {}
): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (read !== undefined) client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, read);
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          <Timeline issueKey={TIMELINE_KEY} {...props} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function day(at: number): string {
  return new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short" }).format(at);
}

function rowOf(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
  if (row === null) throw new Error(`the timeline draws no row for ${key}`);
  return row;
}

function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-timeline-task") ?? null;
}

const WORKED = timelineRead([
  timelineTask("a", {
    done_at: hoursFromNow(-20),
    estimate_minutes: 180,
    runs: [
      timelineRun("implement", -30, -26),
      timelineRun("test", -26, -25, { result: "failed" }),
      timelineRun("implement", -25, -22, { attempt: 2 }),
      timelineRun("test", -22, -21, { attempt: 2 }),
    ],
  }),
  timelineTask("b", {
    estimate_minutes: 600,
    needs: ["a"],
    runs: [timelineRun("review", -5, -4, { result: "failed" }), timelineRun("implement", -3, null)],
  }),
  timelineTask("c", { estimate_minutes: 120, needs: ["b"] }),
  timelineTask("d", { estimate_minutes: null }),
  timelineTask("e", { needs: ["d"] }),
  timelineTask("x", {
    estimate_minutes: null,
    in_plan: false,
    label: "Other work",
    runs: [timelineRun("merge", -2, null)],
  }),
]);

test("each row says its state, its hours against its estimate, its agents and when it is expected by", () => {
  const view = renderTimeline(WORKED);
  try {
    const keys = ["a", "b", "c", "d", "e", "x"];
    expect(
      keys.map((key) => rowOf(view, key).querySelector(".sr-only")?.textContent ?? null)
    ).toEqual([
      "Done: ",
      "Under way: ",
      "Not started: ",
      "Not started: ",
      "Not started: ",
      "Under way: ",
    ]);
    expect(
      keys.map(
        (key) => rowOf(view, key).querySelector("[data-timeline-hours]")?.textContent ?? null
      )
    ).toEqual([
      "9h of 3h expected",
      "4h of 10h expected",
      "2h expected",
      TIMELINE_WORDS.no_estimate,
      "1h expected",
      `2h · ${TIMELINE_WORDS.not_in_plan}`,
    ]);
    expect(
      ["a", "b"].map((key) =>
        rowOf(view, key)
          .querySelector("[data-timeline-hours] b")
          ?.classList.contains("text-page-failed")
      )
    ).toEqual([true, false]);
    const says = (key: string) => rowOf(view, key).textContent ?? "";
    expect(says("a")).toContain(`${day(TIMELINE_NOW - 20 * HOUR)} · 4 agents`);
    expect(says("b")).toContain(`by ${day(TIMELINE_NOW + 6 * HOUR)} · 2 agents`);
    expect(says("c")).toContain(`by ${day(TIMELINE_NOW + 8 * HOUR)}`);
    expect(says("x")).toContain("1 agent");
    for (const key of ["d", "e", "x"]) expect(says(key)).not.toContain("by ");
    expect(["c", "d", "e", "x"].map((key) => says(key).includes(TIMELINE_WORDS.no_date))).toEqual([
      false,
      false,
      true,
      false,
    ]);
    expect(
      keys.map((key) =>
        [...rowOf(view, key).querySelectorAll('[role="img"][aria-label^="Still expected"]')].map(
          (mark) => mark.getAttribute("aria-label")
        )
      )
    ).toEqual([[], ["Still expected, 6h"], ["Still expected, 2h"], [], [], []]);
    expect(
      rowOf(view, "x")
        .querySelector('[role="img"][aria-label^="Merge"]')
        ?.getAttribute("aria-label")
    ).toBe("Merge 2h, running");
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toContain(
      "Agents2 now, up to"
    );
  } finally {
    view.unmount();
  }
});

test("a sent back sign is orange on a task still open and grey on a finished one", () => {
  const view = renderTimeline(WORKED);
  try {
    expect(
      ["a", "b"].map((key) => {
        const sign = rowOf(view, key).querySelector("[data-timeline-sign]");
        return [
          sign?.textContent,
          sign?.classList.contains("text-page-waiting-text"),
          sign?.classList.contains("text-page-muted"),
        ];
      })
    ).toEqual([
      ["sent back 1×", false, true],
      ["sent back 1×", true, false],
    ]);
    expect(rowOf(view, "c").querySelector("[data-timeline-sign]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pull request mark is a link named by its number, title and state, and a document mark links to the document", () => {
  const view = renderTimeline(
    timelineRead([], {
      outputs: [
        pullRequest(7, { first_review_at: hoursFromNow(-1) }),
        pullRequest(8, { draft: true }),
        pullRequest(10, { awaits_first_review: false }),
        pullRequest(11),
        pullRequest(9, { merged_at: hoursFromNow(-1), state: "merged" }),
        timelineDocument("spec-md", -3),
      ],
    })
  );
  try {
    expect(view.container.querySelectorAll("[data-timeline-task]")).toHaveLength(0);
    expect(
      [...view.container.querySelectorAll("[data-timeline-key] li")].map(
        (entry) => entry.textContent
      )
    ).toEqual([
      TIMELINE_WORDS.pr_waits_key,
      TIMELINE_WORDS.pr_open_key,
      TIMELINE_WORDS.merged_key,
      TIMELINE_WORDS.document_key,
    ]);
    const outputs = view.container.querySelector("[data-timeline-outputs]");
    expect(outputs?.textContent).toContain(TIMELINE_WORDS.outputs);
    expect(
      [...(outputs?.querySelectorAll("a") ?? [])].map((link) => [
        link.getAttribute("aria-label"),
        link.getAttribute("href"),
      ])
    ).toEqual([
      ["#7 Change 7, reviewed", "https://github.com/example/repo/pull/7"],
      ["#8 Change 8, draft", "https://github.com/example/repo/pull/8"],
      ["#10 Change 10, open", "https://github.com/example/repo/pull/10"],
      ["#11 Change 11, waits for a first review", "https://github.com/example/repo/pull/11"],
      [`#9 Change 9, merged ${day(TIMELINE_NOW - HOUR)}`, "https://github.com/example/repo/pull/9"],
      [
        `Document spec-md, ${day(TIMELINE_NOW - 3 * HOUR)}`,
        `/issues/${TIMELINE_KEY}/artifacts/spec-md`,
      ],
    ]);
  } finally {
    view.unmount();
  }
});

test("the first zoom is 4 days for work that began earlier, All draws the rest, and a Changed span fades the rows with nothing new", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("old", {
        done_at: hoursFromNow(-190),
        runs: [timelineRun("implement", -200, -190)],
      }),
      timelineTask("new", { runs: [timelineRun("implement", -2, null)] }),
    ])
  );
  try {
    const pressed = (name: string) =>
      view.getByRole("button", { name }).getAttribute("aria-pressed");
    const oldRun = () => rowOf(view, "old").querySelector('[role="img"][aria-label^="Implement"]');
    expect(pressed(TIMELINE_WORDS.zooms.four_days)).toBe("true");
    expect(oldRun()).toBeNull();
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }));
    expect(oldRun()?.getAttribute("aria-label")).toBe("Implement 10h, passed");

    const faded = () =>
      ["old", "new"].map((key) => rowOf(view, key).classList.contains("opacity-40"));
    expect(faded()).toEqual([false, false]);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.day }));
    expect(faded()).toEqual([true, false]);
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.off }));
    expect(faded()).toEqual([false, false]);
  } finally {
    view.unmount();
  }
});

test("work that began within 4 days opens on All, and the due date draws its flag", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -2, null)] })], {
      due_date: "2026-11-26",
    })
  );
  try {
    expect(
      view.getByRole("button", { name: TIMELINE_WORDS.zooms.all }).getAttribute("aria-pressed")
    ).toBe("true");
    expect(view.container.querySelector("[data-timeline-due]")?.textContent).toBe("Due 26 Nov");
  } finally {
    view.unmount();
  }
});

test("an open issue with no due date draws no due flag", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -2, null)] })])
  );
  try {
    expect(view.container.querySelector("[data-timeline-due]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-now]")?.textContent).toBe(
      TIMELINE_WORDS.now
    );
  } finally {
    view.unmount();
  }
});

const CLOSED = timelineRead(
  [
    timelineTask("a", {
      done_at: hoursFromNow(-60),
      runs: [timelineRun("implement", -70, -62), timelineRun("test", -62, -61)],
    }),
    timelineTask("b", {
      estimate_minutes: 600,
      needs: ["a"],
      runs: [
        timelineRun("review", -55, -54, { result: "failed" }),
        timelineRun("implement", -53, null),
      ],
    }),
    timelineTask("c", { estimate_minutes: 120, needs: ["b"] }),
    timelineTask("d", { estimate_minutes: null }),
    timelineTask("e", { needs: ["d"] }),
    timelineTask("old", {
      done_at: hoursFromNow(-100),
      runs: [timelineRun("implement", -110, -100)],
    }),
    timelineTask("x", {
      estimate_minutes: null,
      in_plan: false,
      runs: [timelineRun("merge", -50, null)],
    }),
  ],
  { closed_at: hoursFromNow(-48), due_date: "2026-11-26" }
);

test("a closed issue's timeline ends at its closing, forecasts nothing, keeps its open tasks open, and stays put as the clock moves", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(CLOSED);
  let drawn: string | undefined;
  try {
    drawn = view.container.querySelector("[data-timeline]")?.innerHTML;
    const closing = view.container.querySelector<HTMLElement>("[data-timeline-now]");
    expect(closing?.textContent).toBe(TIMELINE_WORDS.closed);
    expect(Number.parseFloat(closing?.style.left ?? "")).toBeCloseTo(100 / 1.03, 6);
    expect(view.container.querySelector("[data-timeline-due]")).toBeNull();
    const keys = ["a", "b", "c", "d", "e", "old", "x"];
    expect(keys.map((key) => rowOf(view, key).querySelector(".sr-only")?.textContent)).toEqual([
      "Done: ",
      "Under way: ",
      "Not started: ",
      "Not started: ",
      "Not started: ",
      "Done: ",
      "Under way: ",
    ]);
    const says = (key: string) => rowOf(view, key).textContent ?? "";
    for (const key of keys) {
      expect(says(key)).not.toContain("by ");
      expect(says(key)).not.toContain(TIMELINE_WORDS.no_date);
    }
    expect(view.container.querySelector('[aria-label^="Still expected"]')).toBeNull();
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
      TIMELINE_WORDS.still_expected_key
    );
    const sign = rowOf(view, "b").querySelector("[data-timeline-sign]");
    expect([sign?.textContent, sign?.classList.contains("text-page-muted")]).toEqual([
      "sent back 1×",
      true,
    ]);
    expect(
      ["b", "x"].flatMap((key) =>
        [...rowOf(view, key).querySelectorAll('[role="img"][aria-label]')].map((mark) =>
          mark.getAttribute("aria-label")
        )
      )
    ).toEqual([
      "No step running",
      "Review 1h, sent back",
      "Implement 5h",
      "No step running",
      "Merge 2h",
    ]);
    expect(rowOf(view, "b").querySelector("[data-timeline-hours]")?.textContent).toBe(
      "6h of 10h expected"
    );
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${TIMELINE_WORDS.agents}${TIMELINE_WORDS.agents_most(2)}`
    );

    const faded = () => keys.filter((key) => rowOf(view, key).classList.contains("opacity-40"));
    await user.click(view.getByRole("button", { name: TIMELINE_WORDS.since.day }));
    expect(faded()).toEqual(["c", "d", "e", "old"]);
  } finally {
    view.unmount();
  }
  setSystemTime(TIMELINE_NOW + 30 * HOUR);
  const later = renderTimeline({ ...CLOSED, as_of: hoursFromNow(30) });
  try {
    expect(later.container.querySelector("[data-timeline]")?.innerHTML).toBe(drawn);
  } finally {
    later.unmount();
  }
});

test("Tab enters the rows at their one tab stop, j, k, Home and End move between rows, and f reaches a row's link", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([
      timelineTask("t1"),
      timelineTask("t2", {
        outputs: [pullRequest(4)],
        runs: [timelineRun("implement", -2, null)],
      }),
      timelineTask("t3"),
    ])
  );
  try {
    const stops = () =>
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-timeline-task")
      );
    expect(stops()).toEqual(["t1"]);
    const link = rowOf(view, "t2").querySelector<HTMLElement>("a[href]");
    expect(link?.tabIndex).toBe(-1);
    await user.tab();
    expect(focusedRow()).toBe("t1");
    await user.keyboard("j");
    expect([focusedRow(), ...stops()]).toEqual(["t2", "t2"]);
    await user.keyboard("f");
    expect(document.activeElement).toBe(link);
    await user.keyboard("{End}");
    expect(focusedRow()).toBe("t3");
    await user.keyboard("k");
    expect(focusedRow()).toBe("t2");
    await user.keyboard("{Home}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("k");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    expect(stops()).toEqual(["t1"]);
  } finally {
    view.unmount();
  }
});

test("the links of the work not tied to a task follow the rows in the tab order, and a row's own links do not", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { outputs: [pullRequest(4)] })], {
      outputs: [timelineDocument("spec-md", -3), pullRequest(5)],
    })
  );
  try {
    const links = [
      ...view.container.querySelectorAll<HTMLElement>("[data-timeline-outputs] a[href]"),
    ];
    expect(links.map((link) => link.getAttribute("aria-label"))).toEqual([
      `Document spec-md, ${day(TIMELINE_NOW - 3 * HOUR)}`,
      "#5 Change 5, waits for a first review",
    ]);
    act(() => rowOf(view, "t1").focus());
    await user.tab();
    expect(document.activeElement).toBe(links[0]);
    await user.tab();
    expect(document.activeElement).toBe(links[1]);
    await user.tab({ shift: true });
    await user.tab({ shift: true });
    expect(focusedRow()).toBe("t1");
  } finally {
    view.unmount();
  }
});

test("a row the caller lands on is handed to it, and a row that is not drawn is not", () => {
  const landed = mock((_row: HTMLElement, _key: string) => {});
  const read = timelineRead([timelineTask("t1"), timelineTask("t2")]);
  const view = renderTimeline(read, { land: "t2", onLand: landed });
  try {
    expect(landed.mock.calls).toEqual([[rowOf(view, "t2"), "t2"]]);
  } finally {
    view.unmount();
  }
  landed.mockClear();
  const hidden = renderTimeline(read, { land: "t2", onLand: landed, only: new Set(["t1"]) });
  try {
    expect(hidden.container.querySelectorAll("[data-timeline-task]")).toHaveLength(1);
    expect(landed).not.toHaveBeenCalled();
  } finally {
    hidden.unmount();
  }
});

test("a refused read says so with a Retry that reads the timeline again", async () => {
  const read = spyOn(api, "getIssueTimeline").mockRejectedValue(new Error("refused"));
  const view = renderTimeline(undefined);
  try {
    await waitFor(() => expect(view.container.textContent).toContain(TIMELINE_WORDS.unreadable));
    read.mockResolvedValue(timelineRead([timelineTask("t1")]));
    await act(async () => view.getByRole("button", { name: "Retry" }).click());
    await waitFor(() => expect(rowOf(view, "t1")).toBeTruthy());
    expect(read).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the now line, a running run, its hours and what is still expected move when a minute passes", async () => {
  await onFakeClock(async () => {
    setSystemTime(TIMELINE_NOW);
    const view = renderTimeline(
      timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -0.5, null)] })])
    );
    try {
      const row = rowOf(view, "t1");
      const says = () => [
        row.querySelector('[role="img"][aria-label^="Implement"]')?.getAttribute("aria-label"),
        row.querySelector("[data-timeline-hours]")?.textContent,
        row.querySelector('[aria-label^="Still expected"]')?.getAttribute("aria-label"),
      ];
      const nowPlace = () =>
        Number.parseFloat(
          view.container.querySelector<HTMLElement>("[data-timeline-now]")?.style.left ?? ""
        );
      expect(says()).toEqual([
        "Implement 30m, running",
        "30m of 1h expected",
        "Still expected, 30m",
      ]);
      const before = nowPlace();
      await jump(MINUTE);
      expect(says()).toEqual([
        "Implement 31m, running",
        "31m of 1h expected",
        "Still expected, 29m",
      ]);
      expect(nowPlace()).toBeGreaterThan(before);
    } finally {
      view.unmount();
    }
  });
});

test("the timeline's now is never before the read's own time, so a run begun before the read keeps its length", () => {
  setSystemTime(TIMELINE_NOW - 10 * MINUTE);
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -5 / 60, null)] })])
  );
  try {
    const row = rowOf(view, "t1");
    expect([
      row.querySelector('[role="img"][aria-label^="Implement"]')?.getAttribute("aria-label"),
      row.querySelector("[data-timeline-hours]")?.textContent,
    ]).toEqual(["Implement 5m, running", "5m of 1h expected"]);
  } finally {
    view.unmount();
  }
});

test("the timeline registers its one tab stop and the outline's keys under the outline's ids", () => {
  const view = renderTimeline(timelineRead([timelineTask("t1")]));
  try {
    const enter = treeEnterKey({ entry: { armed: true }, moveTo: () => {}, rows: () => [] }).id;
    const issueKeys = appKeymap.describe().filter((binding) => binding.scope === "issue");
    const keysOf = (id: string) =>
      issueKeys.filter((binding) => binding.id === id).map((binding) => [...binding.keys]);
    expect(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, keysOf(id)])
    ).toEqual([
      [enter, [["Tab", "Shift+Tab"]]],
      ["tree-next", [["j", "ArrowDown"]]],
      ["tree-previous", [["k", "ArrowUp"]]],
      ["tree-first", [["Home"]]],
      ["tree-last", [["End"]]],
      ["tree-link", [["f"]]],
      ["tree-edit", [["Enter"]]],
      ["tree-leave", [["Escape"]]],
    ]);
  } finally {
    view.unmount();
  }
});

test("Escape on a row's link gives the focus back to its row, and Escape on the row leaves the timeline", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { outputs: [pullRequest(4)] }), timelineTask("t2")])
  );
  try {
    act(() => rowOf(view, "t1").focus());
    await user.keyboard("f");
    expect(document.activeElement).toBe(rowOf(view, "t1").querySelector("a[href]"));
    await user.keyboard("{Escape}");
    expect(focusedRow()).toBe("t1");
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a started task with no estimate says no estimate, not that it waits for its need's estimate", () => {
  const view = renderTimeline(
    timelineRead([
      timelineTask("y", { estimate_minutes: null }),
      timelineTask("x", {
        estimate_minutes: null,
        needs: ["y"],
        runs: [timelineRun("implement", -1, null)],
      }),
    ])
  );
  try {
    const row = rowOf(view, "x");
    expect(row.querySelector("[data-timeline-hours]")?.textContent).toBe(
      `1h · ${TIMELINE_WORDS.no_estimate}`
    );
    expect(row.textContent).not.toContain(TIMELINE_WORDS.no_date);
    expect(row.textContent).not.toContain("by ");
  } finally {
    view.unmount();
  }
});

test("a run with no length is drawn at the narrowest width", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", 0.05, null)] })])
  );
  try {
    const bar = rowOf(view, "t1").querySelector<HTMLElement>(
      '[role="img"][aria-label^="Implement"]'
    );
    expect([bar?.getAttribute("aria-label"), bar?.style.width, bar?.style.minWidth]).toEqual([
      "Implement 0m, running",
      "0%",
      "3px",
    ]);
  } finally {
    view.unmount();
  }
});
