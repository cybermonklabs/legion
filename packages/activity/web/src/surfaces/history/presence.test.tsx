import { describe, expect, test } from "bun:test";
import type { IssueRecord } from "../../../../server/surfaces/history/dispatch";
import { assembleHistory } from "../../../../server/surfaces/history/history";
import { historySchema } from "../../../../shared/history";
import { registerDom } from "../../../test/dom";

const { fireEvent, render, within } = await registerDom(
  "http://activity.test/history?issue=DEMO-1"
);
// React DOM checks for a document when it loads, so the view loads after the registration.
const { HistoryView } = await import("./index");

const hour = 3_600_000;
const t0 = Date.UTC(2026, 0, 5);
const h = (hours: number) => t0 + hours * hour;
const iso = (hours: number) => new Date(h(hours)).toISOString();
const ref = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });

function issue(key: string, overrides: Partial<IssueRecord>): IssueRecord {
  return {
    key,
    title: `Title of ${key}`,
    parent: null,
    assignee: "avery.lee@example.test",
    status: "in_progress",
    createdAt: h(0),
    ref: ref(key),
    closes: [],
    statusChanges: [],
    asks: [],
    versions: [],
    approvals: [],
    comments: [],
    assignees: [],
    work: [],
    pulls: [],
    children: [],
    sessions: [],
    claims: [],
    ...overrides,
  };
}

/** Claimed DEMO-2 from hour 10 to 20, then DEMO-3 from hour 30 and never released it. */
const both = "019b0000-aaaa-7aaa-8aaa-00000000a001";
/** Wrote to DEMO-1 and DEMO-3 and claimed none of the issues. */
const none = "019b0000-bbbb-7bbb-8bbb-00000000b002";
/** Claimed DEMO-1 from hour 5 to 8. */
const root = "019b0000-cccc-7ccc-8ccc-00000000c003";

/**
 * DEMO-1 with DEMO-2 and DEMO-3 under it, all open, read at hour 100. With `promised`, a date for
 * the whole issue at hour 300 runs the axis on past now, so a bar that ran to the axis end would
 * not stop at now.
 */
function fixture({ sessions = true, promised = false } = {}) {
  const issues = new Map<string, IssueRecord>([
    [
      "DEMO-1",
      issue("DEMO-1", {
        children: ["DEMO-2", "DEMO-3"],
        ...(sessions && {
          sessions: [
            { id: root, times: [h(5)] },
            { id: none, times: [h(40)] },
          ],
          claims: [{ session: root, from: h(5), to: h(8), ref: ref("DEMO-1") }],
        }),
      }),
    ],
    [
      "DEMO-2",
      issue("DEMO-2", {
        parent: "DEMO-1",
        createdAt: h(5),
        ...(sessions && {
          sessions: [{ id: both, times: [h(10), h(12)] }],
          claims: [{ session: both, from: h(10), to: h(20), ref: ref("DEMO-2") }],
        }),
      }),
    ],
    [
      "DEMO-3",
      issue("DEMO-3", {
        parent: "DEMO-1",
        createdAt: h(25),
        ...(sessions && {
          sessions: [
            { id: both, times: [h(30), h(31), h(99)] },
            { id: none, times: [h(50)] },
          ],
          claims: [{ session: both, from: h(30), to: null, ref: ref("DEMO-3") }],
        }),
      }),
    ],
  ]);
  const history = assembleHistory({
    root: "DEMO-1",
    issues,
    pulls: new Map(),
    now: h(100),
    workHours: 2,
    ...(promised && {
      milestones: {
        asOf: iso(99),
        source: ref("milestones-file"),
        items: [],
        whole: [
          {
            milestone: "whole",
            saidAt: iso(60),
            promisedFor: iso(300),
            kind: "estimate",
            outcome: "open",
            lateHours: null,
            metAt: null,
            quote: "Done by hour 300.",
            ref: ref("promise-whole-300"),
          },
        ],
      },
    }),
  });
  // The page gets what the server sends, so the fixture must pass the same schema.
  return historySchema.parse(history);
}

const text = (element: Element | null) => (element?.textContent ?? "").replace(/\s+/g, " ").trim();

/** The chart, and for each issue row its key, its agent session parts and its claims. */
function chartOf(container: HTMLElement) {
  const chart = within(container).getByRole("figure", {
    name: "What each issue waited on over time",
  });
  const row = (key: string) => {
    const found = [...chart.querySelectorAll(".history-row")].find(
      (item) => text(item.querySelector(".history-key")) === key
    );
    if (!found) throw new Error(`The chart has no row for ${key}.`);
    return {
      presence: [...found.querySelectorAll<HTMLElement>(".history-presence")],
      claims: [...found.querySelectorAll<HTMLAnchorElement>(".history-claim")],
    };
  };
  return { chart, row };
}

describe("agent sessions on the issue history chart", () => {
  test("a session that claimed DEMO-2 then DEMO-3 is drawn on DEMO-2 only, with all its writes", () => {
    const { container } = render(<HistoryView history={fixture()} />);
    const { row } = chartOf(container);
    const demo2 = row("DEMO-2");
    expect(demo2.presence.map((part) => part.getAttribute("aria-label"))).toEqual([
      "DEMO-2: 1 agent session wrote, 5 Jan, 10:00 UTC to 5 Jan, 14:00 UTC",
      "DEMO-2: 1 agent session wrote, 6 Jan, 06:00 UTC to 6 Jan, 09:00 UTC",
      "DEMO-2: 1 agent session wrote, 9 Jan, 03:00 UTC to now",
    ]);
    expect(demo2.presence[0]?.getAttribute("title")).toBe(
      "1 agent session wrote, 5 Jan, 10:00 UTC to 5 Jan, 14:00 UTC"
    );
    // DEMO-3 shows the session's claim, not its writes.
    const demo3 = row("DEMO-3");
    expect(demo3.presence).toEqual([]);
    expect(demo3.claims.map((claim) => claim.getAttribute("href"))).toEqual([ref("DEMO-3").href]);

    // Its writes on DEMO-3 at hour 30 show on DEMO-2; the detail names the session and the claim
    // that held then, on DEMO-3, with its link.
    fireEvent.click(demo2.presence[1] as HTMLElement);
    const detail = container.querySelector(".history-detail") as HTMLElement;
    expect(
      [
        ...within(detail)
          .getByRole("list", { name: "Agent sessions in this time" })
          .querySelectorAll("li"),
      ].map(text)
    ).toEqual(["019b0000…a001"]);
    const claims = within(detail).getByRole("list", { name: "Claims that held in this time" });
    expect([...claims.querySelectorAll("li")].map(text)).toEqual([
      "019b0000…a001 held DEMO-3, 6 Jan, 06:00 UTC to now. DEMO-3",
    ]);
    expect(within(claims).getByRole("link", { name: "DEMO-3" }).getAttribute("href")).toBe(
      ref("DEMO-3").href
    );
  });

  test("sessions that claimed none of the issues are drawn on the root row and named not attributed", () => {
    const { container } = render(<HistoryView history={fixture()} />);
    const { row } = chartOf(container);
    const demo1 = row("DEMO-1");
    expect(demo1.presence.map((part) => part.getAttribute("aria-label"))).toEqual([
      "DEMO-1: 1 agent session wrote, 5 Jan, 05:00 UTC to 5 Jan, 07:00 UTC",
      "DEMO-1: 1 agent session wrote, 6 Jan, 16:00 UTC to 6 Jan, 18:00 UTC; 1 not attributed to an issue",
      "DEMO-1: 1 agent session wrote, 7 Jan, 02:00 UTC to 7 Jan, 04:00 UTC; 1 not attributed to an issue",
    ]);
    expect(
      demo1.presence.map((part) => part.classList.contains("history-presence-unattributed"))
    ).toEqual([false, true, true]);
    // The session wrote to DEMO-3 too, and shows nowhere but on DEMO-1.
    expect(row("DEMO-3").presence).toEqual([]);

    fireEvent.click(demo1.presence[1] as HTMLElement);
    const detail = container.querySelector(".history-detail") as HTMLElement;
    expect(
      [
        ...within(detail)
          .getByRole("list", { name: "Agent sessions in this time" })
          .querySelectorAll("li"),
      ].map(text)
    ).toEqual(["019b0000…b002: not attributed to an issue"]);
    expect(text(detail)).toContain("No claim held in this time.");
  });

  test("the rule line is on the page with the root key, and only when the records show agent sessions", () => {
    const rule =
      "An agent session's writes show on the row of the first issue it claimed, all of them; its claims show on the row of each issue it held. Sessions that claimed none of these issues show on DEMO-1 as not attributed.";
    const shown = render(<HistoryView history={fixture()} />);
    const legend = within(shown.container).getByRole("list", { name: /^What the colours mean/ });
    expect([...legend.querySelectorAll("li")].map(text)).toContain(rule);
    shown.unmount();

    const without = render(<HistoryView history={fixture({ sessions: false })} />);
    expect(text(without.container)).not.toContain("An agent session's writes");
    expect(without.container.querySelector(".history-track-sessions")).toBeNull();
  });

  test("with agent sessions the page names three lanes, the lower one for the sessions, and Not shown does not list them; without, two lanes", () => {
    const lanes = (container: HTMLElement) =>
      text(
        within(container)
          .getByRole("region", { name: "What the records show" })
          .querySelector("p.history-quiet")
      );
    const legend = (container: HTMLElement) =>
      [
        ...within(container)
          .getByRole("list", { name: /^What the colours mean/ })
          .querySelectorAll("li.history-quiet"),
      ].map(text);
    const shown = render(<HistoryView history={fixture()} />);
    expect(lanes(shown.container)).toContain(
      "Each bar below has three lanes at the same moments: the upper one shows what it waited on"
    );
    expect(lanes(shown.container)).toContain(
      "the middle one shows when work was recorded; the lower one shows when agent sessions wrote, each on the row of the first issue it claimed, and outlines each time a session held the issue."
    );
    expect(legend(shown.container)).toContain("Middle lane:");
    expect(
      legend(shown.container).some((line) => line.startsWith("Lower lane, agent sessions:"))
    ).toBe(true);
    expect(text(shown.container.querySelector(".history-unknowns"))).not.toContain(
      "Agent sessions"
    );
    shown.unmount();

    const without = render(<HistoryView history={fixture({ sessions: false })} />);
    expect(lanes(without.container)).toContain("Each bar below has two lanes");
    expect(lanes(without.container)).toContain("the lower one shows when work was recorded.");
    expect(legend(without.container)).toContain("Lower lane:");
  });

  test("bars stop at now for an open claim, also when the axis runs on past now", () => {
    const history = fixture({ promised: true });
    expect(history.milestones?.whole[0]?.promisedFor).toBe(iso(300));
    const { container } = render(<HistoryView history={history} />);
    const { row } = chartOf(container);
    const end = (element: HTMLElement | undefined) =>
      Number.parseFloat(element?.style.left ?? "") + Number.parseFloat(element?.style.width ?? "");
    // The axis runs from hour 0 to hour 300; now, hour 100, sits at a third of it.
    const open = within(container).getByRole("link", {
      name: "DEMO-3: Claimed by agent session 019b0000…a001, 6 Jan, 06:00 UTC to now, not released",
    });
    expect(row("DEMO-3").claims).toHaveLength(1);
    expect(row("DEMO-3").claims[0]).toBe(open as HTMLAnchorElement);
    expect(Number.parseFloat(open.style.left)).toBeCloseTo(10, 6);
    expect(end(open)).toBeCloseTo(100 / 3, 6);
    // A released claim ends at its release, and the last part of writes ends at now.
    expect(end(row("DEMO-2").claims[0])).toBeCloseTo((20 / 300) * 100, 6);
    expect(end(row("DEMO-2").presence.at(-1))).toBeCloseTo(100 / 3, 6);
  });
});
