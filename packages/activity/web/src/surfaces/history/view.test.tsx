import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { IssueRecord } from "../../../../server/surfaces/history/dispatch";
import { type PullRecord, parsePull } from "../../../../server/surfaces/history/github";
import { assembleHistory } from "../../../../server/surfaces/history/history";
import { type History, historyStates, markKinds } from "../../../../shared/history";
import { registerDom } from "../../../test/dom";
import { promiseWords } from "./causes";
import {
  doneByWords,
  lengthWords,
  stateMeaning,
  stateWord,
  timeLabel,
  unreadPullWords,
  waitingWords,
} from "./present";

const { fireEvent, render, within } = await registerDom("http://activity.test/history?issue=EX-1");
// React DOM checks for a document when it loads, so the view loads after the registration.
const { HistoryView } = await import("./index");

const hour = 3_600_000;
const t0 = Date.UTC(2026, 0, 5);
const h = (hours: number) => t0 + hours * hour;
const iso = (hours: number) => new Date(h(hours)).toISOString();
const ref = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });

const merged = "example-org/example-repo#7";
const unmerged = "example-org/example-repo#8";
const unread = "example-org/example-repo#9";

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

function pull(id: string, title: string, overrides: Record<string, unknown>): PullRecord {
  return parsePull(id, {
    number: Number(id.split("#")[1]),
    title,
    url: `https://github.com/${id.replace("#", "/pull/")}`,
    state: "OPEN",
    isDraft: false,
    createdAt: iso(0),
    mergedAt: null,
    closedAt: null,
    commits: { totalCount: 0, nodes: [] },
    timelineItems: { pageInfo: { hasNextPage: false }, nodes: [] },
    ...overrides,
  });
}

/**
 * EX-1 with a question to its owner and three spec versions, one approved; under it EX-2, done,
 * with a merged pull request that ran CI for 20 minutes and was approved, and EX-3, with a pull
 * request closed without merge and one GitHub did not return. The question opens when the pull
 * request is approved, so the tree as a whole never waits to merge: a state with no time.
 */
function fixture({
  closedAt = null,
  tree = true,
  notes = {},
}: {
  closedAt?: number | null;
  tree?: boolean;
  notes?: { causes?: History["causes"]; milestones?: History["milestones"] };
} = {}) {
  const issues = new Map<string, IssueRecord>([
    [
      "EX-1",
      issue("EX-1", {
        title: "Import the parser records",
        children: tree ? ["EX-2", "EX-3"] : [],
        closes: closedAt === null ? [] : [{ at: closedAt, closed: true }],
        versions: [0, 10, 30].map((at, index) => ({
          doc: "spec" as const,
          number: index + 1,
          at: h(at),
          ref: ref(`EX-1-spec-v${index + 1}`),
        })),
        approvals: [
          {
            doc: "spec",
            version: 2,
            at: h(12),
            by: "avery.lee@example.test",
            outcome: "approved",
            ref: ref("EX-1-approval"),
          },
        ],
        asks: [
          {
            id: "ask-1",
            kind: "question",
            question: "Which parser should the import use?",
            askedOf: null,
            openedAt: h(45),
            closedAt: h(80),
            end: "answered",
            endedBy: "avery.lee@example.test",
            ref: ref("EX-1-ask"),
          },
        ],
      }),
    ],
    [
      "EX-2",
      issue("EX-2", {
        parent: "EX-1",
        title: "Parse the records",
        createdAt: h(20),
        status: "done",
        closes: [{ at: h(60), closed: true }],
        pulls: [{ id: merged, linkedAt: h(20), links: [{ from: h(20), to: null }] }],
      }),
    ],
    [
      "EX-3",
      issue("EX-3", {
        parent: "EX-1",
        title: "Try another parser",
        createdAt: h(30),
        pulls: [
          { id: unmerged, linkedAt: h(30), links: [{ from: h(30), to: null }] },
          { id: unread, linkedAt: h(65), links: [{ from: h(65), to: null }] },
        ],
      }),
    ],
  ]);
  const pulls = new Map<string, PullRecord>([
    [
      merged,
      pull(merged, "EX-2: parse the import records", {
        createdAt: iso(21),
        isDraft: false,
        state: "MERGED",
        mergedAt: iso(55),
        closedAt: iso(55),
        commits: {
          totalCount: 1,
          nodes: [
            {
              commit: {
                oid: "push-1",
                committedDate: iso(22),
                checkSuites: {
                  nodes: [
                    {
                      createdAt: iso(22),
                      updatedAt: new Date(h(22) + 20 * 60_000).toISOString(),
                      status: "COMPLETED",
                      conclusion: "SUCCESS",
                      app: { slug: "github-actions" },
                    },
                  ],
                },
              },
            },
          ],
        },
        timelineItems: {
          pageInfo: { hasNextPage: false },
          nodes: [
            { __typename: "ReadyForReviewEvent", createdAt: iso(25) },
            {
              __typename: "PullRequestReview",
              submittedAt: iso(45),
              state: "APPROVED",
              author: { login: "example-reviewer" },
            },
          ],
        },
      }),
    ],
    [
      unmerged,
      pull(unmerged, "Try a second parser", {
        createdAt: iso(31),
        isDraft: true,
        state: "CLOSED",
        closedAt: iso(70),
      }),
    ],
    [unread, parsePull(unread, null, "GitHub gave no answer: connection reset")],
  ]);
  return assembleHistory({ root: "EX-1", issues, pulls, now: h(100), workHours: 2, ...notes });
}

const link = (label: string) => ({ label, href: `https://dispatch.example.test/${label}` });
const promised = (milestone: string, said: number, due: number, outcome: string) => ({
  milestone,
  saidAt: iso(said),
  promisedFor: iso(due),
  kind: "estimate",
  outcome,
  lateHours: outcome === "late" ? 10 : null,
  metAt: null,
  quote: `Done by hour ${due}.`,
  ref: link(`promise-${milestone}-${due}`),
});
/** A milestone history: two periods of one cause and one of another, and two milestones. */
const notesFixture = {
  causes: {
    asOf: iso(99),
    source: link("history-file"),
    lead: "Changes waited on each other, then the release failed.",
    sentence:
      "2.5 days past the first date given for the whole issue: 1.7 on merging, 0.8 on releasing it.",
    firstDue: iso(40),
    firstDueBasis: "Worked out by the session that checked the plan.",
    firstDueRef: link("first-date"),
    overdueHours: 60,
    periods: [
      {
        cause: "merge",
        title: "Merging the changes",
        from: iso(40),
        to: iso(70),
        hours: 30,
        text: "Branches changed the same part.",
        refs: [link("merge-status")],
      },
      {
        cause: "release",
        title: "Releasing it",
        from: iso(70),
        to: iso(80),
        hours: 10,
        text: "The install failed.",
        refs: [link("release-fail")],
      },
      {
        cause: "merge",
        title: "Merging again",
        from: iso(80),
        to: iso(100),
        hours: 20,
        text: "More branches.",
        refs: [],
      },
    ],
  },
  milestones: {
    asOf: iso(98),
    source: link("milestones-file"),
    items: [
      {
        id: "m1",
        name: "Parser merged",
        status: "done",
        startedAt: iso(0),
        doneAt: iso(60),
        ref: link("m1-done"),
        promises: [promised("m1", 5, 30, "late")],
      },
      {
        id: "m2",
        name: "Parser in use",
        status: "now",
        startedAt: iso(50),
        doneAt: null,
        ref: null,
        promises: [],
      },
    ],
    whole: [promised("whole", 2, 40, "late"), promised("whole", 60, 300, "open")],
  },
};

const lines = (elements: Iterable<Element>) =>
  [...elements].map((element) => (element.textContent ?? "").replace(/\s+/g, " ").trim());

describe("HistoryView", () => {
  test("each summary line shows, in order, and the first line has no standalone 0", () => {
    const history = fixture();
    expect(history.summary).toHaveLength(4);
    expect(
      history.summary.filter((line) =>
        line.startsWith(
          "The longest a pull request of it stood still while open, with no push and no review:"
        )
      )
    ).toHaveLength(1);
    const { container } = render(<HistoryView history={history} />);
    const summary = within(container).getByRole("region", { name: "What the records show" });
    const shown = lines(summary.querySelectorAll("p"));
    expect(shown.slice(0, history.summary.length)).toEqual(history.summary);
    expect(shown[0]).not.toMatch(/\b0\b/);
  });

  test("the tree note shows when there are issues under the issue, and only then", () => {
    const tree = render(<HistoryView history={fixture()} />);
    const note = within(tree.container)
      .getByRole("region", { name: "What the records show" })
      .querySelector("p.history-quiet");
    expect(note?.textContent).toStartWith("EX-1 has 2 issues under it.");
    tree.unmount();

    const alone = fixture({ tree: false });
    expect(alone.rows).toHaveLength(1);
    const single = render(<HistoryView history={alone} />);
    const summary = within(single.container).getByRole("region", { name: "What the records show" });
    expect(lines(summary.querySelectorAll("p:not(.history-quiet):not(.history-limits)"))).toEqual(
      alone.summary
    );
    expect(summary.textContent).not.toContain("under it");
    expect(summary.querySelector("p.history-quiet")?.textContent).toContain("two lanes");
  });

  test("each longest-waits line shows the subject, the key only when the subject lacks it, the time words, how it ended and a link to the record", () => {
    const history = fixture();
    const { container } = render(<HistoryView history={history} />);
    const items = within(container)
      .getByRole("region", { name: "The longest waits" })
      .querySelectorAll("li");
    expect(items).toHaveLength(history.waits.length);
    // Both kinds of subject are in the fixture: one names its issue's key and one does not.
    expect(history.waits.some((item) => item.subject.includes(item.key))).toBe(true);
    expect(history.waits.some((item) => !item.subject.includes(item.key))).toBe(true);
    for (const [index, item] of history.waits.entries()) {
      const line = items[index] as HTMLLIElement;
      const text = lines([line])[0] as string;
      expect(text).toContain(item.subject);
      expect(text.includes(`(${item.key})`)).toBe(!item.subject.includes(item.key));
      expect(text).toStartWith(`${lengthWords(item.ms)} ${waitingWords(item.state, item.who)}:`);
      expect(text.includes(`Ended: ${item.ended}.`)).toBe(item.ended !== null);
      expect(text).toContain(
        `${timeLabel(item.from)} to ${item.open ? "now" : timeLabel(item.to)}.`
      );
      const link = within(line).getByRole("link", { name: item.ref.label });
      expect(link.getAttribute("href")).toBe(item.ref.href);
    }
  });

  test("the legend names each wait the upper lane shows with no total, since one wait at a time hides the others, and the lower lane with its totals", () => {
    const history = fixture();
    const shown = new Set(
      [history.all, ...history.rows].flatMap((row) => row.spans.map((span) => span.state))
    );
    const totals = new Map<string, number>();
    for (const span of history.all.work)
      totals.set(
        span.state,
        (totals.get(span.state) ?? 0) + Date.parse(span.to) - Date.parse(span.from)
      );
    const waits = historyStates.filter((state) => state !== "work" && state !== "idle");
    const drawn = waits.filter((state) => shown.has(state));
    const work = (["work", "idle"] as const).filter((state) => (totals.get(state) ?? 0) > 0);
    expect(drawn).toContain("person");
    expect(drawn.length).toBeLessThan(waits.length);
    expect(work.length).toBeGreaterThan(0);

    const { container } = render(<HistoryView history={history} />);
    const legend = within(container).getByRole("list", { name: /^What the colours mean/ });
    const entries = lines(legend.querySelectorAll(":scope > li[title]"));
    expect(entries).toEqual([
      ...drawn.map((state) => stateWord(state)),
      ...work.map((state) => `${stateWord(state)} ${lengthWords(totals.get(state) ?? 0)}`),
    ]);
    for (const state of waits.filter((item) => !shown.has(item)))
      expect(legend.textContent).not.toContain(stateWord(state));
  });

  test("an open question is never called a wait on a person, on the page or in the detail", () => {
    const history = fixture();
    const { container } = render(<HistoryView history={history} />);
    const span = history.all.spans.find((item) => item.state === "person");
    if (!span) throw new Error("The fixture has no open question on the whole row.");
    fireEvent.click(
      within(container).getByRole("button", {
        name: `${history.all.key}: ${stateWord("person")}, ${lengthWords(Date.parse(span.to) - Date.parse(span.from))} from ${timeLabel(span.from)}`,
      })
    );
    expect(container.textContent).toContain("Question open");
    expect(container.textContent).not.toMatch(/waits? on (Avery|a person)|waiting on/i);
  });

  test("the page says what the records cannot tell, and shows the agents' hours from their measurement or why they were not read", () => {
    const history = fixture();
    const unread = render(<HistoryView history={history} />);
    const summary = within(unread.container).getByRole("region", {
      name: "What the records show",
    });
    expect(summary.querySelector("p.history-limits")?.textContent?.replace(/\s+/g, " ")).toBe(
      "These records cannot tell whether an open question or pull request alone held the work up. A pull request's waits count from when the issue first named it; where its records do not show when, they are not counted, and Not shown names it. Checks running is the time GitHub's checks ran on a pull request's latest push, up to the next push. For a push whose checks were open for over an hour in all, from when each was queued to when it ended, it is the time the checks themselves ran; for a shorter push, that whole time. Where the checks of a long push could not be read, the wait says it may include idle time; for a push with more groups of checks than GitHub returned, it shows as not known. After a check failed, the time until the next push shows as waiting for a fix, unless a re-run passed. A push that a later force push replaced is not read, as GitHub lists only the pushes on the branch now: its checks are not counted, and the waits around it may start or end at another push."
    );
    expect(summary.textContent).not.toMatch(/suite|\bCI\b/);
    expect(unread.container.querySelector(".history-hours")?.textContent).toStartWith(
      "Agent working hours: Not read: "
    );
    unread.unmount();
    const hours = {
      line: "Agents worked on this issue, and more in sessions that also worked on other issues.",
      unit: "One agent-hour is one agent working for one hour.",
      asOf: iso(99),
      source: link("agent-hours"),
    };
    const read = render(<HistoryView history={{ ...history, hours }} />);
    const section = within(read.container).getByRole("region", { name: "Agent working hours" });
    expect(lines(section.querySelectorAll("p"))).toEqual([
      hours.line,
      `${hours.unit} From agent-hours, measured ${timeLabel(iso(99))}.`,
    ]);
    expect(within(section).getByRole("link", { name: "agent-hours" }).getAttribute("href")).toBe(
      link("agent-hours").href
    );
  });

  test("the lane note names every wait of the upper lane in its order, a draft last", () => {
    const { container } = render(<HistoryView history={fixture()} />);
    const note = within(container)
      .getByRole("region", { name: "What the records show" })
      .querySelector("p.history-quiet")
      ?.textContent?.replace(/\s+/g, " ");
    expect(note).toContain(
      "the first that held in this order: an open question, not known, the merge queue, approved and not merged, review, checks running, a failed check waiting for a fix, a draft; the lower one"
    );
  });

  test("every state has its own colour", () => {
    const css = readFileSync(new URL("./history.css", import.meta.url), "utf8");
    const missing = historyStates.filter(
      (state) => !new RegExp(`^\\.history-state-${state} \\{`, "m").test(css)
    );
    expect(missing).toEqual([]);
  });

  test("a part of the upper lane lists every wait of its time, also those the lane does not show, with how each ended", () => {
    const history = fixture();
    const now = Date.parse(history.readAt);
    const all = history.rows.flatMap((row) => row.waits.map((wait) => ({ ...wait, key: row.key })));
    const overlaps = (wait: (typeof all)[number], span: { from: string; to: string }) =>
      Date.parse(wait.from) < Date.parse(span.to) &&
      (wait.to === null ? now : Date.parse(wait.to)) > Date.parse(span.from);
    const span = history.all.spans.find((item) =>
      all.some((wait) => wait.state !== item.state && overlaps(wait, item))
    );
    if (!span) throw new Error("The fixture has no span that hides another wait.");
    const expected = all.filter((wait) => overlaps(wait, span));
    const hidden = expected.filter((wait) => wait.state !== span.state);
    expect(hidden.length).toBeGreaterThan(0);

    const { container } = render(<HistoryView history={history} />);
    fireEvent.click(
      within(container).getByRole("button", {
        name: `${history.all.key}: ${stateWord(span.state)}, ${lengthWords(Date.parse(span.to) - Date.parse(span.from))} from ${timeLabel(span.from)}`,
      })
    );
    const listed = lines(
      within(container)
        .getByRole("list", { name: "Every wait in this time" })
        .querySelectorAll("li")
    );
    expect(listed).toHaveLength(expected.length);
    for (const wait of expected)
      expect(
        listed.some(
          (text) =>
            text.startsWith(`${stateWord(wait.state)}: ${wait.what}`) &&
            text.includes(wait.subject) &&
            text.includes(`Ended: ${wait.ended}.`) === (wait.ended !== null)
        )
      ).toBe(true);
  });

  test("Not shown lists each unknown with its reason", () => {
    const history = fixture();
    expect(history.unknowns.map((item) => item.what)).toEqual([
      "Agent working hours",
      `Pull request ${unread}`,
    ]);
    const { container } = render(<HistoryView history={history} />);
    const section = within(container).getByRole("region", { name: "Not shown" });
    const shown = lines(section.querySelectorAll("li"));
    expect(shown).toEqual(history.unknowns.map((item) => `${item.what}: ${item.reason}`));
    expect(shown[0]).toStartWith("Agent working hours: Not read: ");
    expect(shown[1]).toContain("connection reset");
  });

  test("a link GitHub says is not a pull request is not called unread", () => {
    const what = "Pull request example-org/example-repo#9";
    const reason =
      "GitHub says it is not a pull request (Could not resolve to a PullRequest); it adds no time to the bars.";
    const { container } = render(
      <HistoryView history={{ ...fixture(), unknowns: [{ what, reason }] }} />
    );
    const section = within(container).getByRole("region", { name: "Not shown" });
    expect(lines(section.querySelectorAll("li"))).toEqual([`${what}: ${reason}`]);
    expect(section.textContent).not.toMatch(/not read/i);
  });

  test("an older answer says that a newer read runs, or that the last read failed and why", () => {
    const header = (history: History) => {
      const view = render(<HistoryView history={history} />);
      const text = view.container.querySelector("header p")?.textContent ?? "";
      view.unmount();
      return text.replace(/\s+/g, " ");
    };
    const history = fixture();
    expect(history.refresh).toBeNull();
    expect(header(history)).not.toMatch(/newer read|failed/);
    expect(
      header({
        ...history,
        refresh: { startedAt: iso(101), failedAt: iso(99), error: "GitHub gave no answer" },
      })
    ).toContain(
      `Records read ${timeLabel(history.readAt)}. A newer read started ${timeLabel(iso(101))}; reload the page in a few minutes. The last read, ${timeLabel(iso(99))}, failed: GitHub gave no answer.`
    );
  });

  test("the row toggle is a button with an svg whose aria-expanded flips and shows or hides the rows under it", () => {
    const { container } = render(<HistoryView history={fixture()} />);
    const chart = within(container).getByRole("figure", {
      name: "What each issue waited on over time",
    });
    const rowKeys = () =>
      [...chart.querySelectorAll(".history-row .history-key")].map((link) => link.textContent);
    const toggle = within(chart).getByRole("button", { name: /issues under EX-1$/ });
    expect(toggle.querySelector("svg")).not.toBeNull();
    expect(toggle.textContent).not.toMatch(/[▸▾]/);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(rowKeys()).toEqual(["EX-1", "EX-3", "EX-2"]);

    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(rowKeys()).toEqual(["EX-1"]);

    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(rowKeys()).toEqual(["EX-1", "EX-3", "EX-2"]);
  });

  test("the now line shows for an open issue and not for a closed one", () => {
    const open = render(<HistoryView history={fixture()} />);
    expect(open.container.querySelector(".history-chart .history-now")).not.toBeNull();
    open.unmount();

    const closedHistory = fixture({ closedAt: h(90) });
    expect(closedHistory.issue.closedAt).toBe(iso(90));
    const closed = render(<HistoryView history={closedHistory} />);
    expect(closed.container.querySelector(".history-chart")).not.toBeNull();
    expect(closed.container.querySelector(".history-chart .history-now")).toBeNull();
  });

  test("the milestone history leads the page: its lead, the causes, each period with its links, and the first date with who gave it", () => {
    const history = fixture({ notes: notesFixture });
    const { container } = render(<HistoryView history={history} />);
    const causes = within(container).getByRole("region", { name: "Why it is late" });
    const paragraphs = lines(causes.querySelectorAll(":scope > p"));
    expect(paragraphs[0]).toBe(notesFixture.causes.lead);
    expect(paragraphs[1]).toBe(notesFixture.causes.sentence);
    expect(paragraphs[2]).toContain(
      `First date for the whole issue: ${timeLabel(iso(40))} (the record). Worked out by the session that checked the plan.`
    );
    expect(paragraphs[2]).toContain(`From the milestone history, read ${timeLabel(iso(99))}`);
    expect(paragraphs[2]).toContain("other work and waits ran beside it");
    expect(within(causes).getByRole("link", { name: "the record" }).getAttribute("href")).toBe(
      link("first-date").href
    );
    const periods = lines(causes.querySelectorAll("ol > li"));
    expect(periods).toHaveLength(3);
    expect(periods[0]).toStartWith("1.3 days, 6 Jan to 7 Jan: Merging the changes.");
    expect(within(causes).getByRole("link", { name: "release-fail" }).getAttribute("href")).toBe(
      link("release-fail").href
    );
    // The causes come before the rest of the summary.
    const order = [...container.querySelectorAll("section")].map((section) =>
      section.getAttribute("aria-label")
    );
    expect(order.indexOf("Why it is late")).toBeLessThan(order.indexOf("What the records show"));
  });

  test("without a milestone history the page says it was not read, with the reason", () => {
    const history = fixture();
    expect(history.causes).toBeNull();
    const { container } = render(
      <HistoryView
        history={{
          ...history,
          unknowns: [
            ...history.unknowns,
            { what: "Why it is late (milestone history)", reason: "Not set up." },
          ],
        }}
      />
    );
    expect(container.textContent).toContain(
      "Why it is late: the milestone history was not read. Not set up."
    );
    expect(container.querySelector(".history-milestone")).toBeNull();
  });

  test("a milestone is red only after the first date promised for it; a promised date still to come is drawn on the axis past now, and bars stop at now", () => {
    const history = fixture({ notes: notesFixture });
    const { container } = render(<HistoryView history={history} />);
    const chart = within(container).getByRole("figure", {
      name: "What each issue waited on over time",
    });
    const late = [...chart.querySelectorAll(".history-milestone-late")].map((item) =>
      item.getAttribute("aria-label")
    );
    // m1: promised for hour 30, done at 60, so red from 30 to 60; m2 has no date; the whole issue is red after hour 40.
    expect(late).toEqual([
      "The whole issue, after the first date promised for it",
      `Parser merged: done ${timeLabel(iso(60))}, after the first date promised for it`,
    ]);
    // The axis runs to the whole issue's open date at hour 300: hour 30 sits at 10%.
    const m1 = chart.querySelector(
      '[aria-label^="Parser merged"].history-milestone-late'
    ) as HTMLElement;
    expect([m1.style.left, m1.style.width]).toEqual(["10%", "10%"]);
    const promises = [...chart.querySelectorAll(".history-promise")].map((item) =>
      item.getAttribute("aria-label")
    );
    expect(promises).toHaveLength(3);
    const future = chart.querySelector(
      `.history-promise[aria-label*="${timeLabel(iso(300))}"]`
    ) as HTMLElement;
    expect(future.style.left).toBe("100%");
    // A milestone not done and the whole issue end at now, hour 100: a third of the axis.
    for (const label of ["Parser in use: not done", "The whole issue, after"]) {
      const bar = chart.querySelector(`.history-milestone[aria-label^="${label}"]`) as HTMLElement;
      expect(Number.parseFloat(bar.style.left) + Number.parseFloat(bar.style.width)).toBeCloseTo(
        100 / 3,
        6
      );
    }
    fireEvent.click(chart.querySelector(".history-period") as HTMLElement);
    expect(container.querySelector(".history-detail")?.textContent).toContain(
      "Branches changed the same part."
    );
  });

  test("clicking the work lane shows the first and the last event that mark the span", () => {
    const history = fixture();
    const row = history.rows.find((item) => item.work.some((span) => span.state === "work"));
    const span = row?.work.find((item) => item.state === "work");
    expect(span?.causes.map((cause) => cause.what)).toEqual(["First event", "Last event"]);
    const { container } = render(<HistoryView history={history} />);
    const button = container.querySelector(
      `.history-span-work.history-state-work[aria-label^="${row?.key}:"]`
    ) as HTMLElement;
    fireEvent.click(button);
    const detail = container.querySelector(".history-detail") as HTMLElement;
    for (const cause of span?.causes ?? [])
      expect(within(detail).getAllByRole("link", { name: cause.ref.label }).length).toBeGreaterThan(
        0
      );
  });

  test("each line of a detail has its own key, also when two lines share a link and a time", () => {
    const history = fixture();
    const span = history.rows.flatMap((row) => row.work).find((item) => item.state === "work");
    const [first, last] = span?.causes ?? [];
    expect(first?.ref.href).toBe(last?.ref.href);
    expect(first?.from).toBe(last?.from);
    const errors: string[] = [];
    const original = console.error;
    console.error = (...args: unknown[]) => errors.push(args.map(String).join(" "));
    try {
      const { container } = render(<HistoryView history={history} />);
      for (const button of container.querySelectorAll<HTMLElement>(
        ".history-chart button[aria-label]"
      ))
        fireEvent.click(button);
    } finally {
      console.error = original;
    }
    expect(errors.filter((text) => text.includes("same key"))).toEqual([]);
  });
});

describe("HistoryView: red team fixes", () => {
  test("a milestone with no start of its own on record draws no bar and says so", () => {
    const history = fixture({
      notes: {
        ...notesFixture,
        milestones: {
          ...notesFixture.milestones,
          items: notesFixture.milestones.items.map((item) =>
            item.id === "m2" ? { ...item, startedAt: null } : item
          ),
        },
      },
    });
    const { container } = render(<HistoryView history={history} />);
    const chart = within(container).getByRole("figure", {
      name: "What each issue waited on over time",
    });
    expect(chart.querySelector('.history-milestone[aria-label^="Parser in use"]')).toBeNull();
    expect(chart.textContent).toContain("start not recorded");
    expect(chart.querySelector('.history-milestone[aria-label^="Parser merged"]')).not.toBeNull();
  });

  test("the legend names a wait that shows only on an issue's row, not on the whole tree's", () => {
    const history = fixture({ notes: notesFixture });
    const onAll = new Set(history.all.spans.map((span) => span.state));
    const missing = (["queue", "failed", "draft", "ci", "approved", "review"] as const).find(
      (state) => !onAll.has(state)
    );
    if (!missing) throw new Error("The fixture's whole row shows every wait.");
    const row = history.rows[0];
    const span = row?.spans[0];
    if (!row || !span) throw new Error("The fixture has no row span.");
    row.spans = [...row.spans, { ...span, state: missing }];
    const { container } = render(<HistoryView history={history} />);
    const legend = within(container).getByRole("list", { name: /What the colours mean/ });
    expect(legend.textContent).toContain(stateWord(missing));
    expect(legend.textContent).toContain("passed, not kept");
  });

  test("every kind of mark and of promised date the chart draws has its key and word in the legend", () => {
    const history = fixture({ notes: notesFixture });
    const row = history.rows[0];
    if (!row) throw new Error("The fixture has no rows.");
    row.marks = markKinds.map((kind) => ({ kind, at: iso(10), label: kind, ref: ref(kind) }));
    const milestones = history.milestones;
    if (!milestones) throw new Error("The fixture has no milestones.");
    milestones.whole = ["met", "late", "dropped", "open", "unknown"].map((outcome, index) =>
      promised("whole", 1, 10 + index, outcome)
    );
    const { container } = render(<HistoryView history={history} />);
    const legend = within(container).getByRole("list", { name: /What the colours mean/ });
    const keys = new Set(
      [...legend.querySelectorAll("span")].flatMap((item) => [...item.classList])
    );
    const drawn = [...container.querySelectorAll(".history-mark")].map(
      (item) => [...item.classList].find((name) => name !== "history-mark") as string
    );
    expect(new Set(drawn).size).toBe(markKinds.length - 1);
    expect(drawn.filter((name) => !keys.has(name))).toEqual([]);
    // A promised date with its own look has its own key; the rest share the plain one.
    const looks = [...container.querySelectorAll(".history-promise")].map(
      (item) => [...item.classList].find((name) => name !== "history-promise") as string
    );
    const css = readFileSync(new URL("./history.css", import.meta.url), "utf8");
    for (const look of looks)
      expect(
        new RegExp(`^\\.${look} \\{`, "m").test(css)
          ? keys.has(look)
          : keys.has("history-promise-plain")
      ).toBe(true);
    expect(lines(legend.querySelectorAll("li")).join(" ")).toContain(
      "Marks: spec or plan version approved changes asked status changed merged closed without merge comment by a person"
    );
    expect(lines(legend.querySelectorAll("li")).join(" ")).toContain(
      "Promised dates: kept passed, not kept dropped not due yet or not known"
    );
  });

  test("Scope and the waits say when linked pull requests were not read and why, never a bare 0", () => {
    const history = fixture();
    const unread = history.facts.find((fact) => fact.id === "pullsUnread")?.value ?? 0;
    expect(unread).toBeGreaterThan(0);
    const why = unreadPullWords(history);
    expect(why).toBe(
      "GitHub did not return example-org/example-repo#9: GitHub gave no answer: connection reset"
    );
    const { container } = render(<HistoryView history={history} />);
    const caption = [...container.querySelectorAll("figcaption")].find((item) =>
      item.textContent?.startsWith("Pull requests closed without merge")
    );
    expect(caption?.textContent).toBe(
      `Pull requests closed without merge: 1 of the 2 read; ${unread} not read (${why})`
    );
    expect(
      container
        .querySelector('[aria-label^="Pull requests closed without merge over time"]')
        ?.getAttribute("aria-label")
    ).toBe(`Pull requests closed without merge over time: 1 of the 2 read; ${unread} not read`);
    const empty = render(<HistoryView history={{ ...history, waits: [] }} />);
    expect(empty.container.textContent).toContain(
      `No waits are recorded in what was read: ${unread} linked pull ${unread === 1 ? "request was" : "requests were"} not read, so their waits are not known (${why}).`
    );
  });

  test("the reason for pull requests not read names at most three, then how many more, else points to Not shown", () => {
    const unknown = (id: string) => ({
      what: `Pull request ${id}`,
      reason: `GitHub did not return it (HTTP 502 for ${id}); its time shows as not known.`,
    });
    const unknowns = ["a/b#1", "a/b#2", "a/b#3", "a/b#4", "a/b#5"].map(unknown);
    expect(unreadPullWords({ unknowns: unknowns.slice(0, 1) })).toBe(
      "GitHub did not return a/b#1: HTTP 502 for a/b#1"
    );
    expect(unreadPullWords({ unknowns })).toBe(
      "GitHub did not return a/b#1: HTTP 502 for a/b#1; GitHub did not return a/b#2: HTTP 502 for a/b#2; GitHub did not return a/b#3: HTTP 502 for a/b#3; 2 more under Not shown"
    );
    // A pull request whose link time is not known, or a link that is not a pull request, is not one.
    expect(
      unreadPullWords({
        unknowns: [
          { what: "Pull request a/b#6 on EX-1", reason: "The issue's records do not show when." },
          {
            what: "Pull request a/b#7",
            reason: "GitHub says it is not a pull request (x); it adds no time to the bars.",
          },
        ],
      })
    ).toBe("see Not shown");
    // A link that names no pull request GitHub can be asked for was not read: it is named, with why.
    expect(
      unreadPullWords({
        unknowns: [
          {
            what: "Pull request a/b c#8",
            reason: "Not read: the link does not name a pull request GitHub can be asked for.",
          },
        ],
      })
    ).toBe("a/b c#8 was not read: the link does not name a pull request GitHub can be asked for");
  });

  test("the causes link names its record, and a done milestone names the kind of record that marks it done", () => {
    const history = fixture({
      notes: {
        ...notesFixture,
        milestones: {
          ...notesFixture.milestones,
          items: notesFixture.milestones.items.map((item) =>
            item.id === "m1"
              ? {
                  ...item,
                  ref: {
                    label: "m1-done",
                    href: "https://dispatch.example.test/issues/EX-1/comments/c-1",
                  },
                }
              : item
          ),
        },
      },
    });
    const { container } = render(<HistoryView history={history} />);
    const causes = within(container).getByRole("region", { name: "Why it is late" });
    expect(
      within(causes)
        .getByRole("link", { name: notesFixture.causes.source.label })
        .getAttribute("href")
    ).toBe(notesFixture.causes.source.href);
    const chart = within(container).getByRole("figure", {
      name: "What each issue waited on over time",
    });
    fireEvent.click(chart.querySelector('[aria-label^="Parser merged"]') as HTMLElement);
    expect(container.querySelector(".history-detail")?.textContent).toContain(
      `Parser merged: started ${timeLabel(iso(0))}, done ${timeLabel(iso(60))} (marked done by a comment on EX-1).`
    );
    expect(container.querySelector(".history-detail")?.textContent).not.toContain("a merge");
  });

  test("the kind of record that marks a milestone done comes from its link", () => {
    expect(
      [
        "https://github.com/example-org/app/pull/12",
        "https://github.com/example-org/app/releases/tag/app-v3.1.0",
        "https://github.com/example-org/app/releases/tag/v1.2%2Bbuild",
        "https://dispatch.example.test/issues/EX-1/comments/c-1",
        "https://dispatch.example.test/issues/EX-1/asks/a-1",
        "https://dispatch.example.test/issues/EX-2/artifacts/notes-json",
        "https://dispatch.example.test/issues/EX-3",
        "https://example.test/elsewhere",
      ].map(doneByWords)
    ).toEqual([
      "pull request example-org/app#12",
      "release app-v3.1.0",
      "release v1.2+build",
      "a comment on EX-1",
      "a question or approval request on EX-1",
      "a document on EX-2",
      "the issue EX-3",
      "the linked record",
    ]);
  });

  test("a checks wait the server timed from queued to last end says it may include idle time in the longest waits; one from check runs and other waits do not", () => {
    const history = fixture();
    const [first] = history.waits;
    if (!first) throw new Error("The fixture has no longest waits.");
    const hour = 3_600_000;
    const waits = [
      {
        ...first,
        state: "ci" as const,
        what: "Checks ran (may include idle time)",
        ms: 1 * hour,
        ref: ref("ci-span"),
      },
      { ...first, state: "ci" as const, what: "Checks ran", ms: 9 * hour, ref: ref("ci-runs") },
      { ...first, state: "review" as const, ms: 9 * hour, ref: ref("review-long") },
    ];
    const { container } = render(<HistoryView history={{ ...history, waits }} />);
    const items = lines(
      within(container).getByRole("region", { name: "The longest waits" }).querySelectorAll("li")
    );
    expect(items.map((text) => text.includes("(may include idle time):"))).toEqual([
      true,
      false,
      false,
    ]);
    expect(items[0]).toStartWith(
      `${lengthWords(1 * hour)} ${waitingWords("ci", first.who)} (may include idle time):`
    );
  });

  test("the words for checks are plain: checks running, and a failed check waiting for a fix", () => {
    expect([
      stateWord("ci"),
      waitingWords("ci", null),
      stateWord("failed"),
      waitingWords("failed", null),
    ]).toEqual([
      "Checks running",
      "checks running",
      "Check failed, waiting for a fix",
      "check failed, waiting for a fix",
    ]);
  });

  test("a promised date the milestone history calls open says it passed once the page's read is past it, never not due yet", () => {
    const readAt = iso(100);
    expect(promiseWords(promised("whole", 2, 90, "open"), readAt)).toBe(
      `for ${timeLabel(iso(90))}, passed; not known whether it was kept`
    );
    expect(promiseWords(promised("whole", 2, 300, "open"), readAt)).toBe(
      `for ${timeLabel(iso(300))}, not due yet`
    );
    const history = fixture({
      notes: {
        ...notesFixture,
        milestones: { ...notesFixture.milestones, whole: [promised("whole", 2, 90, "open")] },
      },
    });
    const { container } = render(<HistoryView history={history} />);
    expect(container.querySelector(".history-promise-open")?.getAttribute("aria-label")).toBe(
      `The whole issue: promised for ${timeLabel(iso(90))}, passed; not known whether it was kept`
    );
  });

  test("a time with no work recorded says no write that the page reads was recorded, not that nobody wrote", () => {
    expect(stateMeaning("idle", 2)).toBe(
      "No write that this page reads was recorded on the issue or its pull requests for 2 hours or more."
    );
  });
});
