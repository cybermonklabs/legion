import { afterEach, beforeAll, beforeEach, expect, setSystemTime, test } from "bun:test";
import type { IssueTimeline } from "@legion/contracts/dispatch-api-v2";
import { contrastRatio } from "@legion/design/checks/contrast";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { useKeymapScope } from "../../../hooks/keymap";
import { PAGE_COLORS } from "../../../theme/classes";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildAgentLivePath } from "../../refs/page-routes";
import { Timeline, type TimelineProps } from "./Timeline";
import { OUTSIDE_LOOK } from "./TimelineRows";
import {
  childIssue,
  hoursFromNow,
  outsideWrite,
  pullRequest,
  TIMELINE_KEY,
  TIMELINE_NOW,
  timelineDocument,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";
import { OUTSIDE_WORDS } from "./timeline-outside";
import { TIMELINE_WORDS } from "./timeline-words";

const HOUR = 3_600_000;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
  read: IssueTimeline,
  props: Omit<TimelineProps, "issueKey"> = {}
): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(issueTimelineQuery(TIMELINE_KEY).queryKey, read);
  client.setQueryData(issueMilestonesQuery(TIMELINE_KEY).queryKey, []);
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
  return new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(at);
}

function when(hours: number): string {
  const at = TIMELINE_NOW + hours * HOUR;
  const clock = new Intl.DateTimeFormat("en-GB", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
  });
  return `${day(at)} ${clock.format(at)}`;
}

function rowOf(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
  if (row === null) throw new Error(`the timeline draws no row for ${key}`);
  return row;
}

function rows(view: RenderResult): readonly (string | null)[] {
  return [...view.container.querySelectorAll("[data-timeline-task]")].map((row) =>
    row.getAttribute("data-timeline-task")
  );
}

function bars(row: HTMLElement): readonly (string | null)[] {
  return [...row.querySelectorAll("[data-timeline-run]")].map((bar) =>
    bar.getAttribute("aria-label")
  );
}

const ONLY_OUTSIDE = timelineRead([], {
  outside_writes: [
    outsideWrite("s-a", -6, -5, 3, "Fix the parser"),
    outsideWrite("s-b", -1.5, -1.25, 1, "Write the guide"),
    outsideWrite("s-a", -2, -1, 2, "Fix the parser"),
  ],
});

test("an issue whose only work is by agents outside Legion draws its timeline: a row for each agent with its spans, and the agents counted", () => {
  const view = renderTimeline(ONLY_OUTSIDE);
  try {
    expect(rows(view)).toEqual(["+outside s-a", "+outside s-b"]);
    const link = rowOf(view, "+outside s-a").querySelector<HTMLAnchorElement>(
      "[data-timeline-name] a[href]"
    );
    expect([link?.textContent, link?.getAttribute("href"), link?.tabIndex]).toEqual([
      "Fix the parser",
      buildAgentLivePath({ left: "s-a", right: null }),
      -1,
    ]);
    expect(bars(rowOf(view, "+outside s-a"))).toEqual([
      OUTSIDE_WORDS.span(3, when(-6), when(-5)),
      OUTSIDE_WORDS.span(2, when(-2), when(-1)),
    ]);
    expect(OUTSIDE_WORDS.span(1, when(-1), when(-1))).toBe(`1 write, ${when(-1)}`);
    expect(OUTSIDE_WORDS.span(2, when(-2), when(-1))).toBe(`2 writes, ${when(-2)} to ${when(-1)}`);
    expect(rowOf(view, "+outside s-b").querySelector("[data-timeline-facts]")?.textContent).toBe(
      OUTSIDE_WORDS.facts(1, 1)
    );
    expect(rowOf(view, "+outside s-a").querySelector("[data-timeline-facts]")?.textContent).toBe(
      "Outside Legion · 5 writes in 2 spans"
    );
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${OUTSIDE_WORDS.agents}${TIMELINE_WORDS.agents_most(2)}`
    );
    expect(
      view.container
        .querySelector('[role="img"][aria-label^="Agents:"]')
        ?.getAttribute("aria-label"),
      "with no run the strip's name gives no hours"
    ).toBe("Agents: up to 2 at once. The grey part is the writes of agents outside Legion.");
    expect(view.container.querySelector("[data-timeline-key]")?.textContent).toContain(
      OUTSIDE_WORDS.key
    );
    expect(view.container.querySelector("[data-timeline-counts]")).toBeNull();
    expect(view.container.querySelector("[data-timeline-finish]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a Legion run and an agent outside Legion at the same time count two, and only the run counts as working now", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -3, null)] })], {
      outside_writes: [outsideWrite("s-a", -2, -1, 2, "Fix the parser")],
    })
  );
  try {
    expect(rows(view)).toEqual(["t1", "+outside s-a"]);
    expect(view.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${OUTSIDE_WORDS.agents}${TIMELINE_WORDS.agents_now(1, 2)}`
    );
    const strip = view.container.querySelector('[role="img"][aria-label^="Agents:"]');
    expect(strip?.getAttribute("aria-label")).toBe(
      "Agents: up to 2 at once, 1 now, 3h of Legion's running time in all. The grey part is the writes of agents outside Legion."
    );
    expect(OUTSIDE_WORDS.strip(3, undefined, "2h", true)).toBe(
      "Agents: at least 3 at once, at least 2h of Legion's running time in all. The grey part is the writes of agents outside Legion."
    );
  } finally {
    view.unmount();
  }
  const legion = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -3, null)] })])
  );
  try {
    expect(legion.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${TIMELINE_WORDS.agents}${TIMELINE_WORDS.agents_now(1, 1)}`
    );
    expect(legion.container.querySelector("[data-timeline-key]")?.textContent).not.toContain(
      OUTSIDE_WORDS.key
    );
  } finally {
    legion.unmount();
  }
});

test("the time shown reaches back to the earliest writes the strip counts, the folded ones and the children's too", () => {
  const view = renderTimeline(
    timelineRead([], {
      child_issues: [childIssue("CORE-2", "todo")],
      folded_outside_writes: ["older-first", "older-second"].map((session) => ({
        from: hoursFromNow(-100),
        session_id: session,
        to: hoursFromNow(-99),
      })),
    })
  );
  try {
    const strip = view.container.querySelector('[role="img"][aria-label^="Agents:"]');
    expect(strip?.getAttribute("aria-label")).toStartWith("Agents: up to 2 at once.");
    expect(strip?.querySelectorAll("i").length).toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
  const child = renderTimeline(
    timelineRead([], {
      child_issues: [
        childIssue("CORE-2", "todo", {
          outside_writes: [outsideWrite("child-writer", -100, -99, 3)],
        }),
      ],
    })
  );
  try {
    const strip = child.container.querySelector('[role="img"][aria-label^="Agents:"]');
    expect(strip?.querySelectorAll("i").length).toBeGreaterThan(0);
  } finally {
    child.unmount();
  }
});

test("an agent's details list its spans, the newest three and the rest behind the page's fold, each with what the issue got in that span", async () => {
  const user = userEvent.setup();
  const spec = timelineDocument("spec-md", -9.5);
  const change = pullRequest(7, { opened_at: hoursFromNow(-3.5) });
  const view = renderTimeline(
    timelineRead([], {
      outputs: [spec, change, timelineDocument("later-md", -0.5)],
      outside_writes: [-10, -8, -6, -4, -2].map((from) =>
        outsideWrite("s-a", from, from + 1, 2, "Fix the parser")
      ),
    })
  );
  try {
    const row = rowOf(view, "+outside s-a");
    expect(bars(row)).toHaveLength(5);
    act(() => row.focus());
    await user.keyboard("{Enter}");
    const detail = row.querySelector<HTMLElement>("[data-timeline-detail][data-timeline-open]");
    expect(
      detail?.querySelector("[data-timeline-spans]")?.previousElementSibling?.textContent
    ).toBe(OUTSIDE_WORDS.spans_all);
    const lines = () =>
      [...(detail?.querySelectorAll("[data-timeline-spans] > li") ?? [])].map(
        (line) => line.textContent
      );
    expect(lines()).toEqual([
      OUTSIDE_WORDS.more_spans(2),
      OUTSIDE_WORDS.span(2, when(-6), when(-5)),
      `${OUTSIDE_WORDS.span(2, when(-4), when(-3))}${OUTSIDE_WORDS.in_span}#7 Change 7, waits for a first review`,
      OUTSIDE_WORDS.span(2, when(-2), when(-1)),
    ]);
    const more = detail?.querySelector<HTMLButtonElement>("[data-timeline-spans] button");
    if (more === null || more === undefined) throw new Error("no fold for the earlier spans");
    await user.click(more);
    expect(lines()[1]).toBe(
      `${OUTSIDE_WORDS.span(2, when(-10), when(-9))}${OUTSIDE_WORDS.in_span}Document spec-md, ${day(TIMELINE_NOW - 9.5 * HOUR)}`
    );
    const links = [...(detail?.querySelectorAll<HTMLAnchorElement>("a[href]") ?? [])].map(
      (link) => [link.textContent, link.getAttribute("href"), link.tabIndex]
    );
    expect(links).toEqual([
      [
        `Document spec-md, ${day(TIMELINE_NOW - 9.5 * HOUR)}`,
        `/issues/${TIMELINE_KEY}/artifacts/spec-md`,
        -1,
      ],
      ["#7 Change 7, waits for a first review", change.url, -1],
    ]);
  } finally {
    view.unmount();
  }
});

test("the finish, Late and the tasks' counts do not come from the outside spans", () => {
  const tasks = [timelineTask("t1", { estimate_minutes: 120 })];
  const extra = { due_date: hoursFromNow(1).slice(0, 10) };
  const plain = renderTimeline(timelineRead(tasks, extra));
  const words = (view: RenderResult) =>
    ["[data-timeline-finish]", "[data-timeline-counts]"].map(
      (mark) => view.container.querySelector(mark)?.textContent
    );
  let before: (string | undefined)[] = [];
  try {
    before = words(plain);
  } finally {
    plain.unmount();
  }
  expect(before[0]).toStartWith("Expected to finish about");
  expect(before[1]).toBe(TIMELINE_WORDS.counts(0, 0, 1));
  const withOutside = renderTimeline(
    timelineRead(tasks, {
      ...extra,
      outside_writes: [outsideWrite("s-a", -30, 20, 40, "Fix the parser")],
    })
  );
  try {
    expect(words(withOutside)).toEqual(before);
    expect(rowOf(withOutside, "+outside s-a").querySelector("[data-plan-bar]")).toBeNull();
  } finally {
    withOutside.unmount();
  }
});

test("outside spans the read left out or could not read are said in the counts and make the count of agents an at least one", () => {
  const omitted = renderTimeline(
    timelineRead([], {
      omitted_outside_writes: 12,
      outside_writes: [outsideWrite("s-a", -2, -1, 2, "Fix the parser")],
    })
  );
  try {
    expect(omitted.container.querySelector("[data-timeline-counts]")?.textContent).toBe(
      OUTSIDE_WORDS.left_out(12)
    );
    expect(omitted.container.querySelector("[data-timeline-agents]")?.textContent).toBe(
      `${OUTSIDE_WORDS.agents}${TIMELINE_WORDS.agents_most(1, true)}`
    );
  } finally {
    omitted.unmount();
  }
  const unread = renderTimeline(timelineRead([], { outside_writes: null }));
  try {
    expect(unread.container.textContent).toContain(OUTSIDE_WORDS.unread);
  } finally {
    unread.unmount();
  }
  const quiet = renderTimeline(timelineRead([]));
  try {
    expect(quiet.container.textContent).toBe("");
  } finally {
    quiet.unmount();
  }
});

test("the Plan view's chosen tasks draw no outside agents", () => {
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { in_plan: true })], {
      outside_writes: [outsideWrite("s-a", -2, -1, 2, "Fix the parser")],
    }),
    { only: new Set(["t1"]) }
  );
  try {
    expect(rows(view)).toEqual(["t1"]);
  } finally {
    view.unmount();
  }
});

test("each row whose details open says whether they are open, the outside agent's and a task's alike, and the outputs row says nothing", async () => {
  const user = userEvent.setup();
  const view = renderTimeline(
    timelineRead([timelineTask("t1", { runs: [timelineRun("implement", -3, -2)] })], {
      outputs: [timelineDocument("notes-md", -1)],
      outside_writes: [outsideWrite("s-a", -2, -1, 2, "Fix the parser")],
    })
  );
  try {
    const expanded = () =>
      ["t1", "+outside s-a"].map((key) => rowOf(view, key).getAttribute("aria-expanded"));
    expect(expanded()).toEqual(["false", "false"]);
    expect(rowOf(view, "+outside s-a").hasAttribute("data-timeline-outside")).toBe(true);
    expect(rowOf(view, "t1").hasAttribute("data-timeline-outside")).toBe(false);
    act(() => rowOf(view, "+outside s-a").focus());
    await user.keyboard("{Enter}");
    expect(rowOf(view, "+outside s-a").querySelector("[data-timeline-open]")).not.toBeNull();
    expect(expanded()).toEqual(["false", "true"]);
    act(() => rowOf(view, "t1").focus());
    await user.keyboard("{Enter}");
    expect(expanded()).toEqual(["true", "false"]);
    const outputsRow = view.container.querySelector("[data-timeline-outputs]");
    expect(outputsRow?.hasAttribute("aria-expanded")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("the outside agents' bars and their part of the strip stand out at 3:1 on the page in both themes", () => {
  const view = renderTimeline(ONLY_OUTSIDE);
  try {
    const drawn = [
      ...view.container.querySelectorAll<HTMLElement>("[data-timeline-run], [data-timeline] i"),
    ].filter((mark) => mark.className.includes("bg-page-muted"));
    expect(drawn.length).toBeGreaterThan(3);
    expect(OUTSIDE_LOOK).toContain("bg-page-muted");
    const paper = PAGE_COLORS["page-paper"];
    const muted = PAGE_COLORS["page-muted"];
    for (const theme of ["light", "dark"] as const) {
      expect(contrastRatio(muted[theme].oklch, paper[theme].oklch)).toBeGreaterThanOrEqual(3);
    }
  } finally {
    view.unmount();
  }
});
