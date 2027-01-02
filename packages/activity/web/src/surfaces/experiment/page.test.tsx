import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import {
  type Experiment,
  type ExperimentList,
  experimentSchema,
  type MergeKind,
} from "../../../../server/surfaces/experiment/contract";
import {
  day,
  experimentModel,
  mergesRead,
  prepared,
  read as readExperimentItem,
} from "../../../../server/surfaces/experiment/read.fixture";
import { experimentSurface } from "../../../../server/surfaces/experiment/storage";
import { type Selection, withheldReason, withheldSessionsText } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { withBoxWidth } from "../../../test/layout";
import { scrollLine } from "../../table-scroll";
import {
  ago,
  callsNotRead,
  callsPartial,
  coverageDetail,
  fixture,
  gradesUnavailable,
  hour,
  mergesNotRead,
  reasons,
  recordMetricKeys,
  recordNoReading,
  recordRepository,
  recordRunId,
  recordRunName,
  repo,
  repositoryId,
  runKey,
  type SourceName,
  sha,
  sourceNames,
} from "./page.fixture";

const { fireEvent, render, waitFor, within } = await registerDom("http://activity.test/experiment");
// React DOM checks for a document when it loads, so the page loads after the DOM.
const { default: surface, ExperimentPage } = await import("./index");

interface SummaryFigure {
  value: string;
  text: string;
  lines: string[];
}

function page(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const figures = new Map<string, SummaryFigure>(
    [...root.querySelectorAll("section[aria-label='Summary'] dt")].map((dt) => [
      dt.textContent ?? "",
      {
        value: dt.nextElementSibling?.textContent ?? "",
        text: dt.parentElement?.textContent ?? "",
        lines: [...(dt.parentElement?.querySelectorAll("dd") ?? [])].map(
          (dd) => dd.textContent ?? ""
        ),
      },
    ])
  );
  const merges = root.querySelector("[aria-labelledby='experiment-delivered']");
  const shown = {
    figures,
    mergesText: merges
      ? [...merges.children].map((block) => block.textContent ?? "").join("\n")
      : null,
    mergesNotes: [...(merges?.querySelectorAll(":scope > p") ?? [])].map(
      (note) => note.textContent ?? ""
    ),
    dayCells: [...(merges?.querySelectorAll("tbody td") ?? [])].map((td) => td.textContent ?? ""),
    kindLabels: [...(merges?.querySelectorAll("details li") ?? [])].map(
      (row) => row.firstElementChild?.textContent ?? ""
    ),
    mergesBeforeGrades:
      merges !== null &&
      Boolean(
        merges.compareDocumentPosition(
          root.querySelector("[aria-labelledby='experiment-graded']") as Node
        ) & Node.DOCUMENT_POSITION_FOLLOWING
      ),
  };
  view.unmount();
  return shown;
}

function linesOf(element: Element) {
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  const lines: string[] = [];
  while (walker.nextNode()) lines.push(walker.currentNode.textContent ?? "");
  return lines.join("\n");
}

const feeds: Record<string, readonly SourceName[]> = {
  "figure Delivered proofs": ["merges"],
  "figure Agent work": ["sessions"],
  "figure Work per delivered proof": ["sessions", "merges"],
  "figure Model cost": ["calls"],
  "figure Cost per delivered proof": ["calls", "merges"],
  "roles Role": [],
  "roles Sessions": ["sessions"],
  "roles Work": ["sessions"],
  "roles Waiting": ["sessions"],
  "roles Time by state": ["sessions"],
  "roles Cost": ["calls"],
  "roles Most tool time": ["calls"],
  "section Tool time by kind of call": ["calls"],
  "section Merges by day": ["merges"],
  "section The experiment's own record": ["record"],
  "section Graded output": ["grades"],
  "section How these numbers are made": [],
};
const fedBy = (source: SourceName) =>
  Object.keys(feeds)
    .filter((part) => feeds[part]?.includes(source))
    .sort();

function besides(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const shown = new Map<string, string>();
  for (const figure of root.querySelectorAll("section[aria-label='Summary'] dl > div"))
    shown.set(`figure ${figure.querySelector("dt")?.textContent}`, linesOf(figure));
  for (const section of root.querySelectorAll("main > section")) {
    const name = section.querySelector("h3")?.textContent ?? section.getAttribute("aria-label");
    if (name !== "Summary" && section.getAttribute("aria-labelledby") !== "experiment-roles")
      shown.set(`section ${name}`, linesOf(section));
  }
  const rows = [...root.querySelectorAll("[aria-labelledby='experiment-roles'] thead tr")];
  const noteAt = rows
    .slice(0, -1)
    .flatMap((row) =>
      [...row.children].flatMap((cell) =>
        Array<string>(Number(cell.getAttribute("colspan") ?? 1)).fill(linesOf(cell))
      )
    );
  for (const [index, cell] of [...(rows.at(-1)?.children ?? [])].entries())
    shown.set(`roles ${cell.textContent}`, noteAt[index] ?? "");
  view.unmount();
  return shown;
}

test("the summary shows the delivered proofs, and the work and cost for each, from the read", () => {
  const { figures } = page(fixture());
  expect(figures.get("Delivered proofs")?.value).toBe("9");
  expect(figures.get("Work per delivered proof")?.value).toContain("2.5");
  expect(figures.get("Cost per delivered proof")?.value).toBe("$6");
  expect(
    figures.get("Model cost")?.lines.flatMap((line) => line.match(/\$[\d,.]+/g) ?? [])
  ).toEqual(["$54"]);
});

test("the summary uses singular session and merge labels for one of each", () => {
  const experiment = fixture();
  experiment.total.sessions = 1;
  experiment.delivered.merges = 1;
  experiment.delivered.proofs = 1;
  experiment.delivered.proofChanges = 0;
  const { figures } = page(experiment);
  expect(figures.get("Agent work")?.lines[1]?.split(";")[0]).toBe("1 session");
  expect(figures.get("Delivered proofs")?.lines[1]?.split(",")[0]).toBe("1 merge");
});

test("merges with unknown kinds leave every count they feed unknown, never zero", () => {
  const { figures, dayCells } = page(fixture({ kindsUnknown: true }));
  expect(figures.get("Delivered proofs")?.value).not.toMatch(/\d/);
  expect(figures.get("Work per delivered proof")?.value).not.toMatch(/\d/);
  expect(figures.get("Cost per delivered proof")?.text).not.toContain("$");
  expect(dayCells.filter((cell) => /\d/.test(cell))).toHaveLength(2);
});

test("merges not read for the whole window show no count, and the Merges panel says why", () => {
  for (const noRepository of [false, true]) {
    const { figures, mergesText } = page(fixture({ mergesUnknown: true, noRepository }));
    expect(figures.get("Delivered proofs")?.text).not.toMatch(/\d/);
    expect(figures.get("Work per delivered proof")?.value).not.toMatch(/\d/);
    expect(figures.get("Cost per delivered proof")?.text).not.toContain("$");
    expect(mergesText).toContain(mergesNotRead);
    expect(mergesText?.replaceAll(String(repositoryId), "")).not.toMatch(/\d/);
  }
});

test("the delivered proofs figure carries the merges' reason when the count is unknown", () => {
  const reason = "planted delivered reason";
  const experiment = fixture();
  const known = page(experiment).figures.get("Delivered proofs");
  experiment.delivered = {
    ...experiment.delivered,
    merges: 3,
    proofs: null,
    proofChanges: null,
    reason,
  };
  experiment.perProof = {
    proofs: null,
    workMs: null,
    workMsReason: reason,
    usd: null,
    usdReason: reason,
  };
  const unknown = page(experiment).figures.get("Delivered proofs");
  expect(unknown?.value).toBe("Unknown");
  expect(unknown?.lines.some((line) => line.includes(reason))).toBe(true);
  expect(known?.value).toBe("9");
  expect(known?.lines.some((line) => line.includes(reason))).toBe(false);
});

test("with no delivered proof, the work and cost for each are not called unknown", () => {
  const none = page(fixture({ noProofs: true })).figures;
  const unknown = page(fixture({ kindsUnknown: true })).figures;
  expect(none.get("Delivered proofs")?.value).toBe("0");
  const labels = ["Work per delivered proof", "Cost per delivered proof"];
  for (const label of labels) {
    expect(none.get(label)?.value).toBe("No delivered proof");
    expect(unknown.get(label)?.value).toBe("Unknown");
  }
});

test("an unknown figure for each proof says it is unknown, with its reason", () => {
  const experiment = fixture({ kindsUnknown: true });
  const { figures } = page(experiment);
  const figuresWithReasons: [string, string | null][] = [
    ["Work per delivered proof", experiment.perProof.workMsReason],
    ["Cost per delivered proof", experiment.perProof.usdReason],
  ];
  expect(
    figuresWithReasons.map(([label, reason]) =>
      figures
        .get(label)
        ?.lines.some((line) => /^Unknown\b/.test(line) && reason !== null && line.includes(reason))
    )
  ).toEqual([true, true]);
});

test("each source the merges were read from shows with its repository ID and run key, apart from the next source, whether the merges are unknown, known or zero", () => {
  const one = { repo: "acme/linux-proofs", repositoryId: 902216, runKey: "pt-launch-4" };
  const two = { repo: "acme/linux-exp-pine-two", repositoryId: 902215, runKey: "pt-launch-7" };
  const own = (text: string, source: typeof one) =>
    [String(source.repositoryId), source.runKey].map((part) => text.includes(part));
  const zero = fixture();
  zero.delivered = {
    ...zero.delivered,
    merges: 0,
    proofs: 0,
    proofChanges: 0,
    unknown: 0,
    days: [],
    pulls: [],
    commits: [],
  };
  const shown = [fixture({ mergesUnknown: true }), fixture(), zero].map((experiment) => {
    experiment.delivered.repositories = [one, two];
    const line =
      (page(experiment).mergesText ?? "")
        .split("\n")
        .find((text) => text.includes(one.repo) && text.includes(two.repo)) ?? "";
    const start = line.indexOf(two.repo);
    const first = line.slice(line.indexOf(one.repo), start);
    return {
      first: own(first, one),
      second: own(line.slice(start), two),
      apart: /\s/.test(first.slice(first.indexOf(one.runKey) + one.runKey.length)),
    };
  });
  expect(shown).toEqual(
    [0, 1, 2].map(() => ({ first: [true, true], second: [true, true], apart: true }))
  );
});

const standalone = (n: number) => new RegExp(`(?<![\\w.,:-])${n}(?![\\w.,:-])`);
const perProofLabels = ["Work per delivered proof", "Cost per delivered proof"] as const;

function proofCounts(figures: Map<string, SummaryFigure>, counts: number[]) {
  return perProofLabels.map((label) =>
    counts.filter((count) => standalone(count).test(figures.get(label)?.lines[1] ?? ""))
  );
}

test("with a merge in the window's first hour, both per-proof figures name and use the same divisor count", () => {
  const experiment = fixture({ perProof: { workMs: 3 * hour, usd: 8, proofs: 7 } });
  experiment.receipt.window = { from: "2026-12-21T09:00:00.000Z", to: "2026-12-22T09:00:00.000Z" };
  experiment.delivered.proofs = 7;
  experiment.delivered.pulls = experiment.delivered.pulls.map((pull, index) =>
    index === 0 ? { ...pull, mergedAt: "2026-12-21T09:05:00.000Z" } : pull
  );
  if (experiment.total.parts) experiment.total.parts.work = 21 * hour;
  if (experiment.cost) experiment.cost.usd = 56;
  const { figures } = page(experimentSchema.parse(experiment));
  expect(proofCounts(figures, [7, 9])).toEqual([[7], [7]]);
  expect(proofCounts(page(fixture()).figures, [7, 9])).toEqual([[9], [9]]);
  expect(perProofLabels.map((label) => figures.get(label)?.value)).toEqual(["3 h", "$8"]);
  expect([figures.get("Agent work")?.value, figures.get("Model cost")?.value]).toEqual([
    "21 h",
    "$56",
  ]);
});

test("unknown per-proof costs keep their planted reason and the common proof count", () => {
  const unread = "the calls archive is missing an import for fixture-host.example.invalid";
  const unpriced = "the window has unpriced calls (3 model calls with no price)";
  const uncosted = "the window has sessions with tool calls and no model call (2 sessions)";
  const causes = [callsNotRead, callsPartial, unread, unpriced, uncosted];
  const cases = [
    { experiment: fixture({ toolsState: "notRead" }), reason: callsNotRead },
    { experiment: fixture({ toolsState: "partial" }), reason: callsPartial },
    {
      experiment: fixture({ toolsState: "notRead", unreadHosts: ["fixture-host.example.invalid"] }),
      reason: unread,
    },
    { experiment: fixture({ perProof: { usd: null, usdReason: unpriced } }), reason: unpriced },
    { experiment: fixture({ perProof: { usd: null, usdReason: uncosted } }), reason: uncosted },
  ];
  for (const { experiment, reason } of cases) {
    const { figures } = page(experiment);
    const cost = figures.get("Cost per delivered proof");
    expect(cost?.value).toBe("Unknown");
    expect(causes.filter((cause) => cost?.text.includes(cause))).toEqual([reason]);
    expect(proofCounts(figures, [7, 9])).toEqual([[9], [9]]);
  }
  const { figures } = page(fixture({ mergesUnknown: true }));
  expect(proofCounts(figures, [0, 7, 9])).toEqual([[], []]);
  for (const label of perProofLabels) {
    expect(figures.get(label)?.value).toBe("Unknown");
    expect(figures.get(label)?.text).toContain(mergesNotRead);
  }
});

test("zero and unknown counts use the framework's words: a covered window with no merge shows 0, no delivered proof shows neither per-proof figure, and an unknown count reads unknown, not 0", () => {
  const zero = fixture({ noProofs: true });
  zero.delivered = {
    ...zero.delivered,
    merges: 0,
    proofs: 0,
    proofChanges: 0,
    unknown: 0,
    days: [],
    pulls: [],
  };
  const none = page(experimentSchema.parse(zero));
  const unknown = page(fixture({ mergesUnknown: true }));
  expect(none.figures.get("Delivered proofs")?.value).toBe("0");
  expect(none.figures.get("Delivered proofs")?.lines[1]).toMatch(standalone(0));
  expect(none.mergesText).toMatch(standalone(0));
  expect(unknown.figures.get("Delivered proofs")?.value).toBe("Unknown");
  expect(unknown.mergesText).toContain(mergesNotRead);
  expect(proofCounts(none.figures, [0, 9])).toEqual([[0], [0]]);
  for (const label of perProofLabels) {
    expect(none.figures.get(label)?.value).toBe("No delivered proof");
    expect(unknown.figures.get(label)?.value).toBe("Unknown");
  }
});

test("an answer that still carries a grade from an earlier saved read shows none of its figures, only that the scoped grades are unavailable and why", () => {
  const experiment = fixture();
  const saved = { functions: 7311, proofs: 7329, links: 7318, points: 7347 };
  experiment.graded = {
    repositories: [
      {
        repo: "acme/oak-three",
        before: null,
        grades: [
          {
            commit: "f0e1d2c3b4",
            pushedAt: "2026-12-22T10:00:00.000Z",
            gradedAt: "2026-12-22T11:00:00.000Z",
            ...saved,
            reason: null,
          },
        ],
        added: {
          functions: 7303,
          points: 7307,
          from: "2026-12-20T00:00:00.000Z",
          through: "2026-12-22T10:00:00.000Z",
          coversWindow: true,
        },
      },
    ],
    functionsAdded: 7303,
    pointsAdded: 7307,
    coversWindow: true,
    reason: gradesUnavailable,
  };
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  const section = view.container.querySelector("[aria-labelledby='experiment-graded']");
  const text = section?.textContent ?? "";
  const shown = {
    section: section !== null,
    figures: [...Object.values(saved), 7303, 7307].map(String).filter((n) => text.includes(n)),
    repository: text.includes("oak-three"),
    commit: text.includes("f0e1d2c3"),
    table: Boolean(section?.querySelector("table")),
    reason: text.includes(gradesUnavailable),
  };
  view.unmount();
  expect(shown).toEqual({
    section: true,
    figures: [],
    repository: false,
    commit: false,
    table: false,
    reason: true,
  });
});

test("the grade section shows the recorded counts and reasons from a scoped publication", () => {
  const experiment = fixture();
  const pushedAt = "2026-12-22T10:00:00.000Z";
  const gradedAt = "2026-12-22T11:00:00.000Z";
  const missing = "The fixture run is still awaiting a decision.";
  experiment.sources.grades = { observedAt: gradedAt, reason: null };
  experiment.graded = {
    scoped: true,
    coversWindow: true,
    functionsAdded: null,
    pointsAdded: null,
    reason: null,
    repositories: [
      {
        repo: "acme/oak-three",
        before: null,
        added: null,
        grades: [
          {
            commit: "f0e1d2c3b4",
            pushedAt,
            gradedAt,
            functions: 13,
            proofs: 27,
            links: 31,
            points: 43,
            reason: null,
          },
          {
            commit: "a1b2c3d4e5",
            pushedAt,
            gradedAt: null,
            functions: null,
            proofs: null,
            links: null,
            points: null,
            reason: missing,
          },
        ],
      },
    ],
  };
  const view = render(createElement(ExperimentPage, { experiment }));
  const section = view.container.querySelector("[aria-labelledby='experiment-graded']");
  const [known, unknown] = [...(section?.querySelectorAll("tbody tr") ?? [])].map((row) =>
    [...row.querySelectorAll("td")].map((cell) => cell.textContent?.trim())
  );
  view.unmount();
  expect(known?.slice(3, 7)).toEqual(["13", "27", "31", "43"]);
  expect(unknown?.slice(3)).toEqual(["Unknown", "Unknown", "Unknown", "Unknown", missing]);
});

const gradeRun = {
  repositoryId: String(repositoryId),
  repo,
  branch: "main",
  commit: "f0e1d2c3b4",
  releaseSlug: null,
  releaseCommit: null,
  runId: "grade-41",
  runAttempt: 2,
  pushedAt: "2026-12-22T10:00:00.000Z",
  gradedAt: "2026-12-22T11:00:00.000Z",
  loadedAt: "2026-12-22T11:30:00.000Z",
  state: "graded",
  decisionUrl: null,
  functions: 13,
  proofs: 5,
  links: 9,
  points: 3,
  totals: { functions: 83, proofs: 59, links: 97, points: 41 },
  reason: null,
} satisfies NonNullable<NonNullable<Experiment["graded"]["measures"]>[number]["runs"]>[number];

test("each grade measure shows all its runs in order, with tied retries and its own explanation", () => {
  const experiment = fixture();
  const baselineReason = "The fixture denied access to the prior listing.";
  const refreshReason = "The fixture failed to refresh the published grades.";
  const retry = { ...gradeRun, runAttempt: 3, functions: 17, proofs: 6, links: 12, points: 8 };
  const otherRun = { ...gradeRun, runId: "grade-43", functions: 19, points: 9 };
  const safetyRun = {
    ...gradeRun,
    runId: "grade-46",
    runAttempt: 1,
    functions: 37,
    proofs: 22,
    links: 29,
    points: 11,
  };
  const before = {
    ...gradeRun,
    runId: "grade-26",
    commit: "c3b2a1d0e9",
    pushedAt: "2026-12-19T10:00:00.000Z",
    gradedAt: "2026-12-19T11:00:00.000Z",
    loadedAt: "2026-12-19T11:30:00.000Z",
    functions: 7,
    points: 2,
  };
  const publishedAt = "2026-12-22T12:00:00.000Z";
  const coverage = [
    {
      coveredFrom: experiment.receipt.window.from,
      coveredUntil: experiment.receipt.window.to,
      listedAt: publishedAt,
      state: "complete",
      reason: null,
    },
  ];
  experiment.sources.grades = {
    observedAt: ago(2),
    publishedAt,
    reason: `${refreshReason} ${baselineReason}`,
    refreshReason,
  };
  const boot = {
    measure: "boot",
    coverage,
    before,
    runs: [gradeRun, retry, otherRun],
    added: {
      functions: otherRun.functions - before.functions,
      points: otherRun.points - before.points,
      from: before.pushedAt,
      through: otherRun.pushedAt,
      coversWindow: true,
    },
    reason: null,
  };
  const safety = {
    measure: "safety",
    coverage,
    before: null,
    runs: [safetyRun],
    added: null,
    reason: baselineReason,
  };
  experiment.graded = {
    scoped: true,
    functionsAdded: null,
    pointsAdded: null,
    coversWindow: false,
    repositories: [],
    reason: "Grades are available separately for each measure.",
    measures: [boot, safety],
  };
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  const section = within(view.container).getByRole("region", { name: "Graded output" });
  const bootTables = () =>
    within(section).getByRole("heading", { name: "boot" }).parentElement?.querySelectorAll("table");
  const initialBootRows = [...(bootTables()?.[1]?.querySelectorAll("tbody tr") ?? [])];
  const headers = [
    "Commit",
    "Pushed (UTC)",
    "Graded (UTC)",
    "Built functions",
    "Built proofs",
    "Built links",
    "Points",
    "Reason",
  ];
  const expectedRow = (run: typeof gradeRun) => [
    `${run.commit.slice(0, 8)}\nRun ${run.runId}, attempt ${run.runAttempt}`,
    "22 Dec, 10:00",
    "22 Dec, 11:00",
    ...[run.functions, run.proofs, run.links, run.points].map(String),
    "",
  ];
  for (const runs of [boot.runs, [...boot.runs].reverse()]) {
    experiment.graded.measures = [{ ...boot, runs }, safety];
    view.rerender(
      createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
    );
    expect(section.querySelectorAll("table")).toHaveLength(3);
    const tables = bootTables();
    expect(tables).toHaveLength(2);
    const baseline = tables?.[0];
    // The table sits in its scrolling box, inside the box's wrapper that follows the label.
    expect(baseline?.parentElement?.parentElement?.previousElementSibling?.textContent).toBe(
      "Baseline"
    );
    expect(baseline?.querySelector("tbody tr")?.textContent).toContain("Run grade-26, attempt 2");
    expect(baseline?.querySelector("tbody tr")?.textContent).toContain("19 Dec, 10:00");
    expect(baseline?.querySelector("tbody tr")?.children[3]?.textContent).toBe("7");
    expect(
      [...section.querySelectorAll("h4")].map((heading) => {
        const group = heading.parentElement;
        const table = [...(group?.querySelectorAll("table") ?? [])].at(-1);
        return {
          measure: heading.textContent,
          reasons: [...(group?.querySelectorAll(":scope > p") ?? [])].map(linesOf),
          repository: table?.querySelector("caption")?.textContent,
          headers: [...(table?.querySelectorAll("th") ?? [])].map(linesOf),
          rows: [...(table?.querySelectorAll("tbody tr") ?? [])].map((row) =>
            [...row.querySelectorAll("td")].map(linesOf)
          ),
        };
      })
    ).toEqual([
      {
        measure: boot.measure,
        reasons: ["Baseline"],
        repository: gradeRun.repo,
        headers,
        rows: runs.map(expectedRow),
      },
      {
        measure: safety.measure,
        reasons: [safety.reason],
        repository: safetyRun.repo,
        headers,
        rows: [expectedRow(safetyRun)],
      },
    ]);
    const renderedRows = tables?.[1]?.querySelectorAll("tbody tr");
    for (const [index, run] of runs.entries()) {
      expect(renderedRows?.[index]).toBe(initialBootRows[boot.runs.indexOf(run)]);
    }
    const sourceNotes = [...section.querySelectorAll(":scope > p")].map((note) => linesOf(note));
    expect(sourceNotes).toHaveLength(1);
    expect(sourceNotes[0]).toContain("22 Dec, 12:00 UTC");
    expect(sourceNotes[0]?.endsWith(refreshReason)).toBe(true);
    const text = view.container.textContent ?? "";
    expect([baselineReason, refreshReason].map((reason) => text.split(reason).length - 1)).toEqual([
      1, 1,
    ]);
  }
  view.unmount();
});

test("a sole grade measure supplies its own runs and distinguishes an unread window from an empty one", () => {
  const experiment = fixture();
  const coverageReason = "The fixture could not read the current listing.";
  const refreshReason = "The fixture could not refresh its grade source.";
  const { commit, pushedAt, gradedAt, functions, proofs, links, points } = gradeRun;
  experiment.sources.grades = {
    observedAt: ago(2),
    publishedAt: ago(3),
    reason: `${refreshReason} ${coverageReason}`,
    refreshReason,
  };
  experiment.graded = {
    ...experiment.graded,
    scoped: true,
    repositories: [
      {
        repo,
        before: null,
        added: null,
        grades: [{ commit, pushedAt, gradedAt, functions, proofs, links, points, reason: null }],
      },
    ],
    reason: `${refreshReason} ${coverageReason}`,
  };
  const measure = { measure: "boot", coverage: [], before: null, added: null };
  const cases = [
    { runs: [{ ...gradeRun, runId: "grade-52" }], reason: null, notes: [] },
    { runs: null, reason: coverageReason, notes: [coverageReason] },
    { runs: [], reason: null, notes: ["No graded runs were pushed in this window."] },
  ];
  for (const { runs, reason, notes } of cases) {
    experiment.graded.measures = [{ ...measure, runs, reason }];
    const view = render(
      createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
    );
    const section = within(view.container).getByRole("region", { name: "Graded output" });
    const group = within(section).getByRole("heading", { name: measure.measure }).parentElement;
    expect([...section.querySelectorAll(":scope > p")].map(linesOf)).toEqual([
      `Grades: ${refreshReason}`,
    ]);
    expect(section.querySelectorAll("tbody tr")).toHaveLength(runs?.length ?? 0);
    if (runs?.[0]) {
      expect(group?.textContent).toContain(`Run ${runs[0].runId}, attempt ${runs[0].runAttempt}`);
    }
    expect([...(group?.querySelectorAll(":scope > p") ?? [])].map(linesOf)).toEqual(notes);
    view.unmount();
  }
});

test("the grade section shows the server's reason once, also when the grade source repeats it", () => {
  const reasons = ["No scoped grade read yet", "the grades were not read: fixture batch 81 failed"];
  for (const reason of reasons) {
    const experiment = fixture();
    experiment.graded.reason = reason;
    experiment.sources.grades = { observedAt: null, reason };
    const view = render(createElement(ExperimentPage, { experiment }));
    const text = view.container.querySelector("[aria-labelledby='experiment-graded']")?.textContent;
    view.unmount();
    expect(reasons.map((other) => (text?.split(other).length ?? 1) - 1)).toEqual(
      reasons.map((other) => (other === reason ? 1 : 0))
    );
  }
});

test("each kind of merge has its own label, beside the grades", () => {
  const known = page(fixture());
  const unknown = page(fixture({ kindsUnknown: true }));
  expect(new Set([...known.kindLabels, unknown.kindLabels[0]]).size).toBe(4);
  expect(known.mergesBeforeGrades).toBe(true);
});

test('each merge shows its kind in the words of framework-md v13, "Which merges are delivered proofs?"', () => {
  const framework: [MergeKind, string][] = [
    ["proof", "adds a proof"],
    ["proofChange", "changes a proof"],
    ["other", "other"],
    ["unknown", "unknown"],
  ];
  const experiment = fixture({ kindsUnknown: true });
  experiment.delivered.pulls = framework.map(([kind], index) => ({
    repo,
    repositoryId,
    runKey,
    number: 41 + index,
    sha: sha(String(index + 1)),
    mergedAt: "2026-12-21T09:00:00.000Z",
    kind,
    changedPaths: null,
    changedPathsReason: "no_proof_paths",
  }));
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  const rows = [
    ...view.container.querySelectorAll("[aria-labelledby='experiment-delivered'] details li"),
  ];
  const labels = framework.map((_, index) =>
    rows
      .find((row) => row.querySelector("a")?.textContent?.endsWith(`#${41 + index}`))
      ?.firstElementChild?.textContent?.trim()
      .toLowerCase()
  );
  view.unmount();
  expect(framework.map(([kind], index) => ({ kind, label: labels[index] }))).toEqual(
    framework.map(([kind, words]) => ({ kind, label: words }))
  );
});

test("each merge row shows its short sha, and a merge whose facts give no single pull request number says so and links to no pull request", () => {
  const experiment = fixture();
  experiment.delivered.pulls = experiment.delivered.pulls.map((pull) =>
    pull.number === 42 ? { ...pull, number: null } : pull
  );
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  const rows = [
    ...view.container.querySelectorAll("[aria-labelledby='experiment-delivered'] details li"),
  ];
  const row = (digit: string) => rows.find((item) => item.textContent?.includes(digit.repeat(8)));
  const shown = {
    rows: rows.length,
    numbered: row("a")?.textContent ?? "",
    numberedLink: row("a")?.querySelector("a")?.getAttribute("href"),
    unnumbered: row("b")?.textContent ?? "",
    unnumberedLink: row("b")?.querySelector("a") ?? null,
  };
  view.unmount();
  expect(shown.rows).toBe(3);
  expect(shown.numbered).not.toContain("a".repeat(9));
  expect(shown.numberedLink).toBe(`https://github.com/${repo}/pull/41`);
  expect(shown.unnumbered).not.toContain("b".repeat(9));
  expect(shown.numbered).toMatch(standalone(41));
  expect(shown.unnumbered).toContain("bbbbbbbb");
  expect(shown.unnumbered).not.toMatch(standalone(41));
  expect(shown.unnumberedLink).toBeNull();
});

test('a direct push is listed under "Changes outside a pull request" with its repository, short sha, time, kind and files, and changes no count shown', () => {
  const experiment = fixture({
    commits: [
      {
        repo,
        repositoryId,
        runKey,
        sha: sha("c"),
        committedAt: "2026-12-22T08:30:00.000Z",
        kind: "proofChange",
        changedPaths: [
          { path: "Wren/Write/Proof.lean", reason: null },
          { path: "Wren/Write/Spec.lean", reason: null },
        ],
      },
    ],
  });
  const view = render(createElement(ExperimentPage, { experiment }));
  const merges = view.container.querySelector("[aria-labelledby='experiment-delivered']");
  const list = [...(merges?.querySelectorAll("h4") ?? [])].find(
    (heading) => heading.textContent === "Changes outside a pull request"
  )?.parentElement;
  const item = list?.querySelector("li");
  const shown = {
    item: item ? linesOf(item) : "",
    label: item?.firstElementChild?.textContent?.trim().toLowerCase(),
    merged: [...(merges?.querySelectorAll("details li") ?? [])].map((row) => row.textContent ?? ""),
  };
  view.unmount();
  for (const words of [
    repo,
    "cccccccc",
    "22 Dec, 08:30",
    "Wren/Write/Proof.lean",
    "Wren/Write/Spec.lean",
  ])
    expect(shown.item).toContain(words);
  expect(shown.label).toBe("changes a proof");
  expect(shown.merged).toHaveLength(3);
  expect(shown.merged.filter((row) => row.includes("cccccccc"))).toEqual([]);
  const { figures, dayCells } = page(experiment);
  const baseline = page(fixture());
  expect(figures.get("Delivered proofs")?.value).toBe(
    baseline.figures.get("Delivered proofs")?.value
  );
  expect(dayCells).toEqual(baseline.dayCells);
  expect(figures.get("Delivered proofs")?.lines[1]).toMatch(standalone(53));
  expect(proofCounts(figures, [7, 9])).toEqual([[9], [9]]);
});

test("each merge row and each direct push row shows its own repository ID and run key, also a run key that differs from the experiment ID", () => {
  const pine = {
    repo: "acme/linux-exp-pine-two",
    repositoryId: 902215,
    runKey: "pt-launch-7",
  };
  const experiment = fixture({
    commits: [
      {
        repo,
        repositoryId,
        runKey,
        sha: sha("c"),
        committedAt: "2026-12-22T08:30:00.000Z",
        kind: "proofChange",
        changedPaths: [{ path: "Wren/Write/Proof.lean", reason: null }],
      },
      {
        ...pine,
        sha: sha("e"),
        committedAt: "2026-12-23T08:30:00.000Z",
        kind: "proof",
        changedPaths: [{ path: "Pine/Look/Proof.lean", reason: null }],
      },
    ],
  });
  experiment.receipt.scope = { kind: "experiments", ids: ["wren-one", "pine-two"] };
  experiment.delivered.repositories = [...experiment.delivered.repositories, pine];
  experiment.delivered.pulls = experiment.delivered.pulls.map((pull) =>
    pull.number === 43 ? { ...pull, ...pine } : pull
  );
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  const rows = [
    ...view.container.querySelectorAll("[aria-labelledby='experiment-delivered'] li"),
  ].map((row) => row.textContent ?? "");
  view.unmount();
  const items = [...experiment.delivered.pulls, ...experiment.delivered.commits];
  const ids = [repositoryId, pine.repositoryId].map(String);
  const runKeys = [runKey, pine.runKey];
  expect(
    items.map((item) => {
      const short = item.sha.slice(0, 8);
      const text = (rows.find((row) => row.includes(short)) ?? "").replaceAll(item.repo, "");
      return {
        sha: short,
        ids: ids.filter((id) => text.includes(id)),
        runKeys: runKeys.filter((key) => text.includes(key)),
      };
    })
  ).toEqual(
    items.map((item) => ({
      sha: item.sha.slice(0, 8),
      ids: [String(item.repositoryId)],
      runKeys: [item.runKey],
    }))
  );
});

test("a direct push is listed without a date when its commit time is unknown", () => {
  const commit = {
    repo,
    repositoryId,
    runKey,
    sha: sha("c"),
    kind: "proofChange",
    changedPaths: [{ path: "Wren/Write/Proof.lean", reason: null }],
  } satisfies Omit<Experiment["delivered"]["commits"][number], "committedAt">;
  const row = (committedAt: string | null) => {
    const experiment = fixture({ commits: [{ ...commit, committedAt }] });
    const view = render(createElement(ExperimentPage, { experiment }));
    const item = [...view.container.querySelectorAll("#experiment-direct-pushes ~ ol li")].find(
      (item) => item.textContent?.includes("cccccccc")
    );
    const text = item ? linesOf(item) : null;
    view.unmount();
    return text;
  };
  expect(row("2026-12-22T08:30:00.000Z")).toContain("22 Dec, 08:30");
  const undated = row(null);
  expect(undated).not.toBeNull();
  expect(undated).not.toMatch(
    /\b\d{1,2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\b|\d{2}:\d{2}/
  );
});

test("each pull and direct push file shows only its own reason, after its path", () => {
  const pullReason = "fixture merge file marker 71";
  const pushReason = "fixture push file marker 83";
  const readFile = "Wren/Read/Spec.lean";
  const experiment = fixture({
    commits: [
      {
        repo,
        repositoryId,
        runKey,
        sha: sha("c"),
        committedAt: "2026-12-22T08:30:00.000Z",
        kind: "unknown",
        changedPaths: [
          { path: "Wren/Push/Proof.lean", reason: pushReason },
          { path: readFile, reason: null },
        ],
      },
    ],
  });
  const pull = experiment.delivered.pulls.find(({ number }) => number === 41);
  if (!pull) throw new Error("The fixture has no pull 41.");
  pull.changedPaths = [{ path: "Wren/Pull/Proof.lean", reason: pullReason }];
  const view = render(createElement(ExperimentPage, { experiment }));
  const merges = view.container.querySelector("[aria-labelledby='experiment-delivered']");
  const pullRow = [...(merges?.querySelectorAll("details li") ?? [])].find((row) =>
    row.textContent?.includes("aaaaaaaa")
  );
  const pushRow = merges?.querySelector("#experiment-direct-pushes ~ ol li");
  for (const [row, path, reason, other] of [
    [pullRow, "Wren/Pull/Proof.lean", pullReason, pushReason],
    [pushRow, "Wren/Push/Proof.lean", pushReason, pullReason],
  ] as const) {
    const text = row?.textContent ?? "";
    expect(text).toContain(path);
    expect(text.indexOf(reason)).toBeGreaterThan(text.indexOf(path));
    expect(text).not.toContain(other);
  }
  expect([...(pushRow?.querySelectorAll("span") ?? [])].map((node) => node.textContent)).toContain(
    readFile
  );
  view.unmount();
});

test("merge and direct push rows display their respective reasons for withheld paths", () => {
  const push = {
    repo,
    repositoryId,
    runKey,
    committedAt: "2026-12-22T08:30:00.000Z",
    kind: "unknown",
    changedPaths: null,
  } as const;
  const experiment = fixture({
    kindsUnknown: true,
    commits: [
      { ...push, sha: sha("c"), changedPathsReason: "saved" },
      { ...push, sha: sha("d"), changedPathsReason: "fit" },
    ],
  });
  const view = render(
    createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
  );
  try {
    const reasons = (selector: string) =>
      [...view.container.querySelectorAll(`${selector} [data-changed-paths-reason]`)].map(
        (element) => [
          element.getAttribute("data-changed-paths-reason"),
          Boolean(element.textContent?.trim()),
        ]
      );
    expect(reasons("[aria-labelledby='experiment-delivered'] details ol")).toEqual([
      ["comparison_unavailable", true],
      ["comparison_unavailable", true],
      ["comparison_unavailable", true],
    ]);
    expect(reasons("#experiment-direct-pushes ~ ol")).toEqual([
      ["saved", true],
      ["fit", true],
    ]);
  } finally {
    view.unmount();
  }
});

test("fresh sources show no age", () => {
  const shown = [...besides(fixture()).values()].join("\n");
  for (const name of sourceNames) expect(shown).not.toContain(reasons[name]);
});

test("each source's age shows beside exactly the figures it feeds, and a source never read shows its own reason", () => {
  for (const name of sourceNames)
    for (const state of [{ old: name }, { neverRead: name }]) {
      const shown = besides(fixture(state));
      const all = [...shown.values()].join("\n");
      expect({
        ...state,
        parts: [...shown.keys()].sort(),
        aged: [...shown]
          .filter(([, text]) => text.includes(reasons[name]))
          .map(([part]) => part)
          .sort(),
        others: sourceNames.filter((other) => other !== name && all.includes(reasons[other])),
      }).toEqual({ ...state, parts: Object.keys(feeds).sort(), aged: fedBy(name), others: [] });
    }
});

function unmeasuredNotices(unmeasured: number | null) {
  const covered = besides(fixture({ unmeasured: 0 }));
  return [...besides(fixture({ unmeasured }))]
    .flatMap(([part, text]) => {
      const original = (covered.get(part) ?? "").split("\n");
      const added = text.split("\n").filter((line) => line.trim() && !original.includes(line));
      return added.length === 0 ? [] : [{ part, added }];
    })
    .sort((left, right) => (left.part < right.part ? -1 : 1));
}

test("sessions whose work is not measured are counted beside exactly the figures the sessions source feeds", () => {
  const notices = unmeasuredNotices(7);
  expect(notices.map(({ part }) => part)).toEqual(fedBy("sessions"));
  for (const { added } of notices) expect(added).toEqual([expect.stringMatching(/\b7\b/)]);
  expect(page(fixture()).figures.get("Agent work")?.lines).toHaveLength(2);
});

test("sessions not measured that are unknown are named beside the same figures, with no count", () => {
  const notices = unmeasuredNotices(null);
  expect(notices.map(({ part }) => part)).toEqual(fedBy("sessions"));
  for (const { added } of notices) expect(added).toEqual([expect.stringMatching(/^\D+$/)]);
});

test("the page shows the coverage of the read", () => {
  const view = render(createElement(ExperimentPage, { experiment: fixture() }));
  const shown = view.container.textContent ?? "";
  view.unmount();
  expect(shown).toContain(coverageDetail);
});

test("tool time and model cost display the server's own calls-read reason for each null-cost state", () => {
  const host = "fixture-host.example.invalid";
  const hostReason = `the calls archive is missing an import for ${host}`;
  const bothHostsReason = "the calls archive is missing an import for box-1, box-2";
  const reasons = [callsNotRead, callsPartial, hostReason, bothHostsReason];
  const times = ["23 Dec, 03:00", "25 Dec, 18:00"];
  const costed = fixture();
  const coveredTools = roleRows(costed).tools;
  for (const bound of ["20 Dec, 00:00", "27 Dec, 00:00"]) expect(coveredTools).toContain(bound);
  const cases = [
    { experiment: fixture({ toolsState: "notRead" }), reason: callsNotRead, times: [] },
    { experiment: fixture({ toolsState: "partial" }), reason: callsPartial, times },
    {
      experiment: fixture({ toolsState: "notRead", unreadHosts: [host] }),
      reason: hostReason,
      times: [],
    },
    {
      experiment: fixture({ toolsState: "notRead", unreadHosts: ["box-1", "box-2"] }),
      reason: bothHostsReason,
      times: [],
    },
    { experiment: costed, reason: null, times: [] },
  ];
  for (const { experiment, reason, times: expectedTimes } of cases) {
    const model = page(experiment).figures.get("Model cost");
    const tools = roleRows(experiment).tools;
    expect(model?.value).toBe(reason === null ? "$54" : "Unknown");
    for (const text of [model?.text ?? "", tools]) {
      expect(reasons.filter((reason) => text.includes(reason))).toEqual(reason ? [reason] : []);
      expect(times.filter((time) => text.includes(time))).toEqual(expectedTimes);
    }
  }
});

function showSurface(
  selection: Selection,
  setSelection: (selection: Selection) => void = () => {}
) {
  return render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(surface.Component, {
        selection,
        setSelection,
        onWindowRead: () => {},
        queryParameters: new URLSearchParams(),
        setQueryParameters: () => {},
        ask: () => {},
      })
    )
  );
}

test("the page passes fixed bounds to both routes and uses the bounds from the item receipt", async () => {
  const fixed = { from: "2026-12-21T19:09:00.123Z", to: "2026-12-22T01:09:00.456Z" };
  const available = { from: "2026-12-21T19:19:00.123Z", to: "2026-12-22T01:09:00.456Z" };
  const answer = fixture();
  answer.receipt.window = available;
  const list: ExperimentList = {
    items: [listItem("wren-one", 4)],
    total: 1,
    limit: 50,
    offset: 0,
    window: available,
    total_unknown: null,
    sessions_partial: null,
  };
  const asked: URL[] = [];
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        const url = new URL(String(input), location.href);
        asked.push(url);
        return Response.json(url.pathname.endsWith("/list") ? list : answer);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    const experimentView = showSurface({
      scope: { kind: "experiments", ids: ["wren-one"] },
      window: fixed,
    });
    await waitFor(() =>
      expect(experimentView.container.querySelector("section[aria-label='Summary']")).not.toBeNull()
    );
    const summary =
      experimentView.container.querySelector("section[aria-label='Summary']")?.textContent ?? "";
    experimentView.unmount();
    const chooser = showSurface({ scope: { kind: "all" }, window: fixed });
    await waitFor(() => expect(chooser.container.querySelector("button")).not.toBeNull());
    chooser.unmount();
    const rolling = showSurface({
      scope: { kind: "experiments", ids: ["wren-one"] },
      window: { hours: 24 },
    });
    await waitFor(() => expect(asked).toHaveLength(3));
    rolling.unmount();
    expect(
      asked.map((url) => ({
        path: url.pathname,
        from: url.searchParams.get("from"),
        to: url.searchParams.get("to"),
        hours: url.searchParams.get("hours"),
      }))
    ).toEqual([
      { path: "/api/experiment", ...fixed, hours: null },
      { path: "/api/experiment/list", ...fixed, hours: null },
      { path: "/api/experiment", from: null, to: null, hours: "24" },
    ]);
    expect(summary).toContain("21 Dec, 19:19:00.123");
    expect(summary).toContain("22 Dec, 01:09:00.456");
  } finally {
    fetchSpy.mockRestore();
  }
});

test("the page loads an experiment for a fixed window inside one hour", async () => {
  const window = { from: "2026-12-21T19:09:00.001Z", to: "2026-12-21T19:09:00.003Z" };
  const answer = fixture();
  answer.receipt.window = window;
  const asked: URL[] = [];
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        asked.push(new URL(String(input), location.href));
        return Response.json(answer);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  try {
    const view = showSurface({ scope: { kind: "experiments", ids: ["wren-one"] }, window });
    await waitFor(() =>
      expect(within(view.container).queryByRole("region", { name: "Summary" })).not.toBeNull()
    );
    expect(
      asked.map(({ searchParams }) => [searchParams.get("from"), searchParams.get("to")])
    ).toEqual([["2026-12-21T19:09:00.001Z", "2026-12-21T19:09:00.003Z"]]);
    view.unmount();
  } finally {
    fetchSpy.mockRestore();
  }
});

test("a reason that ends its own sentence is not given a second full stop", () => {
  const coverage = "Merge coverage for this repository and period is not verified.";
  const experiment = fixture({ mergesUnknown: true });
  experiment.delivered.reason = coverage;
  experiment.perProof.workMsReason = coverage;
  experiment.perProof.usdReason = coverage;
  const { figures, mergesText } = page(experiment);
  const texts = [
    mergesText ?? "",
    figures.get("Work per delivered proof")?.text ?? "",
    figures.get("Cost per delivered proof")?.text ?? "",
  ];
  expect(texts.map((text) => [text.includes(coverage), text.includes("verified..")])).toEqual([
    [true, false],
    [true, false],
    [true, false],
  ]);
});

test("an unresolved commit leaves the delivered proofs unknown with its own reason", () => {
  const experiment = fixture();
  const reason = "1 commit whose pull request is not resolved touches a proof file, or may";
  const known = page(experiment);
  const kindsUnknown = page(fixture({ kindsUnknown: true }));
  experiment.delivered = {
    ...experiment.delivered,
    proofs: null,
    proofChanges: null,
    unknown: 0,
    reason,
    days: experiment.delivered.days.map((day) => ({ ...day, proofs: null, proofChanges: null })),
  };
  experiment.perProof = {
    proofs: null,
    workMs: null,
    workMsReason: reason,
    usd: null,
    usdReason: reason,
  };
  const { figures, mergesText, mergesNotes } = page(experiment);
  expect(figures.get("Delivered proofs")?.value).toBe("Unknown");
  expect(figures.get("Delivered proofs")?.lines.some((line) => line.includes(reason))).toBe(true);
  expect(mergesText).toContain(reason);
  const kindOnly = kindsUnknown.mergesNotes.filter((line) => !known.mergesNotes.includes(line));
  expect(kindOnly.length).toBeGreaterThan(0);
  expect(mergesNotes.filter((line) => kindOnly.includes(line))).toEqual([]);
});

test("each per-proof figure shows the reason its own field gives, beside that figure only", () => {
  const workReason = "no work of the window's sessions is recorded";
  const costReason = "the calls of host fixture-host.example.invalid were not read";
  const experiment = fixture();
  experiment.perProof = {
    workMs: null,
    workMsReason: workReason,
    usd: null,
    usdReason: costReason,
    proofs: 9,
  };
  const { figures } = page(experiment);
  const work = figures.get("Work per delivered proof")?.text ?? "";
  const cost = figures.get("Cost per delivered proof")?.text ?? "";
  expect({
    workOwn: work.includes(workReason),
    workOther: work.includes(costReason),
    costOwn: cost.includes(costReason),
    costOther: cost.includes(workReason),
  }).toEqual({ workOwn: true, workOther: false, costOwn: true, costOther: false });
});

function roleRows(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const table = view.container.querySelector("[aria-labelledby='experiment-roles'] table");
  for (const button of table?.querySelectorAll("tbody th button") ?? []) fireEvent.click(button);
  const headers = [...(table?.querySelectorAll("thead tr:last-child th") ?? [])].map(
    (th) => th.textContent ?? ""
  );
  const rows = [...(table?.querySelectorAll("tbody tr") ?? [])].map((row) => {
    const cells = [...row.children].flatMap((cell) =>
      Array<string>(Number(cell.getAttribute("colspan") ?? 1)).fill(linesOf(cell))
    );
    return {
      text: row.textContent ?? "",
      cell: Object.fromEntries(headers.map((header, index) => [header, cells[index] ?? ""])),
    };
  });
  const tools =
    view.container.querySelector("[aria-labelledby='experiment-tools']")?.textContent ?? "";
  view.unmount();
  return {
    role: (name: string) => rows.find((row) => row.cell.Role === name)?.cell ?? {},
    session: (id: string) => rows.find((row) => row.text.includes(id))?.cell ?? {},
    tools,
  };
}

function withSecondRole(experiment: Experiment) {
  const [prover] = experiment.roles;
  if (!prover) throw new Error("The fixture has no role.");
  const planner = {
    ...prover,
    role: "planner",
    parts: prover.parts && { ...prover.parts, work: 2 * hour },
    usd: 7,
    top: prover.top.map((session) => ({
      ...session,
      sessionId: "s-2",
      title: null,
      role: "planner",
      usd: 3,
    })),
  };
  prover.top = prover.top.map((session) => ({ ...session, title: null }));
  experiment.roles = [prover, planner];
  return prover;
}

const firstLine = (text = "") => text.split("\n")[0];

// Fails if a withheld session keeps its title or its issue on the page, or if a count that includes
// it (its role, the agent work figure, the other sessions on the hosts) does not say that it is
// withheld and why.
test("a withheld session shows neither its title nor its issue, and each count that includes it says it is withheld", () => {
  const experiment = fixture();
  const [prover] = experiment.roles;
  const session = prover?.top[0];
  if (!prover || !session || !experiment.others) throw new Error("Missing session fixture.");
  const withheld = { count: 1, reason: withheldReason } as const;
  prover.top = [{ ...session, title: null, issueKey: null, withheldSessions: withheld }];
  prover.withheldSessions = withheld;
  experiment.total.withheldSessions = withheld;
  experiment.others.withheldSessions = withheld;
  const view = render(createElement(ExperimentPage, { experiment }));
  const text = view.container.textContent ?? "";
  expect({
    title: text.includes("Prove wren_read"),
    issue: text.includes("FIXTURE-1") || text.includes("No issue"),
    withheldTitle: view.container.querySelectorAll("[data-withheld-title]").length,
    counts: text.split(withheldSessionsText(1)).length - 1,
    agentWork: page(experiment).figures.get("Agent work")?.text.includes(withheldSessionsText(1)),
  }).toEqual({ title: false, issue: false, withheldTitle: 1, counts: 3, agentWork: true });
});

test("sub-dollar costs retain their precision in the summary, roles, sessions and outside costs", () => {
  const experiment = fixture({ perProof: { usd: 0.2 } });
  const prover = withSecondRole(experiment);
  const session = prover.top[0];
  if (!experiment.cost || !experiment.others || !session) throw new Error("Missing cost fixture.");
  experiment.cost.usd = 0.4;
  prover.usd = 0.004;
  session.usd = 0;
  experiment.others.usd = 0.4;
  const shown = roleRows(experiment);
  const { figures } = page(experiment);
  expect(figures.get("Model cost")?.value).toBe("$0.40");
  expect(figures.get("Cost per delivered proof")?.value).toBe("$0.20");
  expect(shown.role("prover").Cost).toBe("<$0.01");
  expect(shown.session("s-1").Cost).toBe("$0");
  expect(shown.tools).toContain("$0.40");
  experiment.cost.usd = 17;
  experiment.perProof.usd = 6;
  const whole = page(experiment).figures;
  expect(whole.get("Model cost")?.value).toBe("$17");
  expect(whole.get("Cost per delivered proof")?.value).toBe("$6");
});

test("each unknown figure shows its own cause in the affected places", () => {
  const causes = {
    work: "fixture work cause 71",
    role: "Fixture role cause 73",
    session: "Fixture session cause 79",
    cost: "fixture cost cause 83",
    delivered: "fixture delivery cause 89",
  };
  const experiment = fixture();
  const prover = withSecondRole(experiment);
  const session = prover.top[0];
  if (!experiment.cost || !session) throw new Error("Missing figure fixture.");
  experiment.total.parts = null;
  experiment.total.workMsReason = causes.work;
  prover.parts = null;
  prover.states = null;
  prover.workMsReason = causes.role;
  session.workMs = null;
  session.workMsReason = causes.session;
  experiment.delivered.proofs = null;
  experiment.delivered.proofChanges = null;
  experiment.delivered.reason = causes.delivered;
  experiment.cost.usd = null;
  experiment.cost.usdReason = causes.cost;
  experiment.perProof = {
    proofs: null,
    workMs: null,
    workMsReason: causes.delivered,
    usd: null,
    usdReason: causes.delivered,
  };
  const shown = besides(experiment);
  const rows = roleRows(experiment);
  for (const [name, fields] of [
    ["prover", rows.role("prover")],
    ["planner", rows.role("planner")],
    ["s-1", rows.session("s-1")],
    ["s-2", rows.session("s-2")],
  ] as const) {
    for (const [field, text] of Object.entries(fields)) shown.set(`${name} ${field}`, text);
  }
  const expected = [
    [causes.work, ["figure Agent work"]],
    [causes.role, ["prover Time by state", "prover Waiting", "prover Work"]],
    [causes.session, ["s-1 Work"]],
    [causes.cost, ["figure Model cost"]],
    [
      causes.delivered,
      [
        "figure Cost per delivered proof",
        "figure Delivered proofs",
        "figure Work per delivered proof",
        "section Merges by day",
      ],
    ],
  ] as const;
  for (const [cause, places] of expected) {
    const actual = [...shown]
      .filter(([, text]) => text.includes(cause))
      .map(([name]) => name)
      .sort();
    expect(actual).toEqual([...places].sort());
  }
  for (const field of ["Work", "Waiting", "Time by state"]) {
    expect(firstLine(rows.role("prover")[field])).toBe("Unknown");
    expect(firstLine(rows.role("planner")[field])).not.toBe("Unknown");
  }
});

test("a confirmed cutoff appears beside each affected known work figure and no other figure", () => {
  const cutoff = "2026-12-26T20:00:00.000Z";
  const time = "26 Dec, 20:00";
  for (const through of [cutoff, null, undefined]) {
    const experiment = fixture();
    const prover = withSecondRole(experiment);
    const session = prover.top[0];
    if (!session) throw new Error("Missing measured session fixture.");
    if (through !== undefined) {
      experiment.total.workMeasuredThrough = through;
      prover.workMeasuredThrough = through;
      session.workMeasuredThrough = through;
    }
    const shown = besides(experiment);
    const rows = roleRows(experiment);
    for (const [name, fields] of [
      ["prover", rows.role("prover")],
      ["planner", rows.role("planner")],
      ["s-1", rows.session("s-1")],
      ["s-2", rows.session("s-2")],
    ] as const) {
      for (const [field, text] of Object.entries(fields)) shown.set(`${name} ${field}`, text);
    }
    const hasCutoff = [...shown]
      .filter(([, text]) => text.includes(time))
      .map(([name]) => name)
      .sort();
    expect(hasCutoff).toEqual(
      through
        ? [
            "figure Agent work",
            "figure Work per delivered proof",
            "prover Time by state",
            "prover Waiting",
            "prover Work",
            "s-1 Work",
          ]
        : []
    );
    expect(page(experiment).figures.get("Agent work")?.value).toBe("22.5 h");
    expect(firstLine(rows.role("planner").Work)).toBe("2 h");
    expect(firstLine(rows.session("s-1").Work)).toBe("1 h");
    if (through) {
      experiment.perProof.workMs = null;
      experiment.perProof.workMsReason = "fixture proof count not supplied";
      expect(page(experiment).figures.get("Work per delivered proof")?.text).not.toContain(time);
    }
  }
});

test("an actual item read keeps the missing calls host separate from the unknown merges reason", () => {
  using model = experimentModel();
  const host = "box-2";
  const mergeReason = "fixture merge coverage batch 97 was refused";
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("DELETE FROM experiment_read_hosts WHERE host = ?", [host]);
  mergesRead(model);
  model.db.run("UPDATE experiment_merge_coverage SET state = 'partial', reason = ?", [mergeReason]);
  const experiment = experimentSchema.parse(readExperimentItem(model));
  expect(experiment.cost).toBeNull();
  expect(experiment.delivered.proofs).toBeNull();
  if (experiment.tools.state !== "notRead") throw new Error("The fixture unexpectedly has calls.");
  expect(experiment.tools.reason).toContain(host);
  expect(experiment.perProof.usdReason).toContain(mergeReason);
  const { figures } = page(experiment);
  const modelCost = figures.get("Model cost");
  const perProof = figures.get("Cost per delivered proof");
  expect(modelCost?.value).toBe("Unknown");
  expect(modelCost?.text).toContain(experiment.tools.reason);
  expect(modelCost?.text).not.toContain(mergeReason);
  expect(perProof?.value).toBe("Unknown");
  expect(perProof?.text).toContain(mergeReason);
  expect(perProof?.text).not.toContain(host);
});

test("the model cost card and the cost per delivered proof card each show unknown with their own cause beside them, for missing records and for unpriced calls alike", () => {
  const cases = [
    {
      cost: {
        usd: null,
        usdReason: "fixture cause: member s-7 has no tool or model record",
        unpriced: 0,
        uncosted: 1,
      },
      perProof: "fixture cause: the window's cost is unknown, see member s-7",
    },
    {
      cost: {
        usd: null,
        usdReason: "fixture cause: 3 calls of the window carry no price",
        unpriced: 3,
        uncosted: 0,
      },
      perProof: "fixture cause: the window's cost is unknown, see its unpriced calls",
    },
  ];
  const shown = cases.map(({ cost, perProof }) => {
    const experiment = fixture({ perProof: { usd: null, usdReason: perProof } });
    experiment.cost = cost;
    const { figures } = page(experiment);
    const every = cases.flatMap((other) => [other.cost.usdReason, other.perProof]);
    const card = (label: string) => ({
      value: figures.get(label)?.value,
      reasons: every.filter((reason) => figures.get(label)?.text.includes(reason)),
      dollars: figures.get(label)?.text.includes("$"),
    });
    return { total: card("Model cost"), perProof: card("Cost per delivered proof") };
  });
  expect(shown).toEqual(
    cases.map(({ cost, perProof }) => ({
      total: { value: "Unknown", reasons: [cost.usdReason], dollars: false },
      perProof: { value: "Unknown", reasons: [perProof], dollars: false },
    }))
  );
});

test("an unknown role cost, session cost and outside cost each show unknown with their own cause in their own place, and known ones show their amount with no cause", () => {
  const causes = {
    role: "fixture cause: a prover session has calls and no model call",
    session: "fixture cause: session s-1 has calls with no price",
    others: "fixture cause: an outside session has calls with no price",
  };
  const experiment = fixture();
  const prover = withSecondRole(experiment);
  prover.usd = null;
  prover.usdReason = causes.role;
  prover.top = prover.top.map((session) => ({ ...session, usd: null, usdReason: causes.session }));
  if (experiment.others) {
    experiment.others.usd = null;
    experiment.others.usdReason = causes.others;
  }
  const shown = roleRows(experimentSchema.parse(experiment));
  const named = (text = "") =>
    Object.values(causes).filter((cause) => text.toLowerCase().includes(cause.toLowerCase()));
  const cell = (text = "") => ({ value: firstLine(text), causes: named(text) });
  expect({
    role: cell(shown.role("prover").Cost),
    session: cell(shown.session("s-1").Cost),
    others: { causes: named(shown.tools), dollars: shown.tools.includes("$") },
    knownRole: cell(shown.role("planner").Cost),
    knownSession: cell(shown.session("s-2").Cost),
    knownOthers: roleRows(fixture()).tools.includes("$6"),
  }).toEqual({
    role: { value: "Unknown", causes: [causes.role] },
    session: { value: "Unknown", causes: [causes.session] },
    others: { causes: [causes.others], dollars: false },
    knownRole: { value: "$7", causes: [] },
    knownSession: { value: "$3", causes: [] },
    knownOthers: true,
  });
});

test("unknown agent work, role work and session work each show unknown with their own cause at the value, and a known role beside them keeps its hours", () => {
  const causes = {
    total: "fixture cause: session s-3 is certified for 1 h of its 2 h in the window",
    perProof: "fixture cause: the work per proof waits for the window's work",
    role: "fixture cause: a prover session is certified for part of its time",
    session: "fixture cause: session s-1 is certified for part of its time",
  };
  const experiment = fixture({ perProof: { workMs: null, workMsReason: causes.perProof } });
  const prover = withSecondRole(experiment);
  experiment.total.parts = null;
  experiment.total.workMsReason = causes.total;
  prover.parts = null;
  prover.workMsReason = causes.role;
  prover.top = prover.top.map((session) => ({
    ...session,
    workMs: null,
    workMsReason: causes.session,
  }));
  const parsed = experimentSchema.parse(experiment);
  const { figures } = page(parsed);
  const shown = roleRows(parsed);
  const named = (text = "") =>
    Object.values(causes).filter((cause) => text.toLowerCase().includes(cause.toLowerCase()));
  expect({
    total: {
      value: figures.get("Agent work")?.value,
      causes: named(figures.get("Agent work")?.text),
    },
    perProof: named(figures.get("Work per delivered proof")?.text),
    role: { value: firstLine(shown.role("prover").Work), causes: named(shown.role("prover").Work) },
    session: {
      value: firstLine(shown.session("s-1").Work),
      causes: named(shown.session("s-1").Work),
    },
    knownRole: { value: shown.role("planner").Work, causes: named(shown.role("planner").Work) },
  }).toEqual({
    total: { value: "Unknown", causes: [causes.total] },
    perProof: [causes.perProof],
    role: { value: "Unknown", causes: [causes.role] },
    session: { value: "Unknown", causes: [causes.session] },
    knownRole: { value: "2 h", causes: [] },
  });
});

test("the role work cell names its unmeasured sessions without changing a covered role's work", () => {
  const experiment = fixture({ unmeasured: 2 });
  const prover = withSecondRole(experiment);
  const planner = experiment.roles[1];
  if (!planner?.parts) throw new Error("The planner fixture has no measured work.");
  planner.unmeasured = 0;
  planner.parts.work = 0;

  const shown = roleRows(experimentSchema.parse(experiment));
  const [work, note = ""] = (shown.role("prover").Work ?? "").split("\n");
  expect(work).toBe("22.5 h");
  expect(note).toMatch(/\b2\b/);
  prover.unmeasured = 3;
  const updated = roleRows(experimentSchema.parse(experiment));
  const [sameWork, changedNotice = ""] = (updated.role("prover").Work ?? "").split("\n");
  expect(sameWork).toBe(work);
  expect(changedNotice).toMatch(/\b3\b/);
  expect(changedNotice).not.toMatch(/\b2\b/);
  expect(shown.role("planner").Work).toBe("0 h");
  prover.unmeasured = null;
  const unknown = roleRows(experimentSchema.parse(experiment));
  const [keptWork, unknownNotice = ""] = (unknown.role("prover").Work ?? "").split("\n");
  expect(keptWork).toBe(work);
  expect(unknownNotice).toMatch(/^\D+$/);
  expect(unknown.role("planner").Work).toBe("0 h");
});

test("a known agent work with a cause shows the hours and the cause beside them, and does not call them unknown", () => {
  const cause = "fixture cause: 1 h of session s-3 is outside its certified time";
  const experiment = fixture();
  experiment.total.workMsReason = cause;
  const figure = page(experiment).figures.get("Agent work");
  expect({
    value: figure?.value,
    cause: figure?.text.toLowerCase().includes(cause.toLowerCase()),
    unknown: figure?.lines.some((line) => /^Unknown\b/.test(line)),
  }).toEqual({
    value: page(fixture()).figures.get("Agent work")?.value,
    cause: true,
    unknown: false,
  });
});

test("a merge publication read again without error keeps its known counts and shows its own age beside exactly the figures the merges feed", () => {
  const published = (publishedAt: string) => {
    const experiment = fixture();
    experiment.sources.merges = {
      observedAt: ago(1),
      version: "publication-7",
      publishedAt,
      reason: null,
    };
    return experimentSchema.parse(experiment);
  };
  const old = published(ago(190));
  const recent = besides(published(ago(2)));
  const shown = besides(old);
  const { figures } = page(old);
  expect({
    proofs: figures.get("Delivered proofs")?.value,
    merges: figures.get("Delivered proofs")?.lines.some((line) => standalone(53).test(line)),
    aged: [...shown.keys()].filter((part) => shown.get(part) !== recent.get(part)).sort(),
  }).toEqual({ proofs: "9", merges: true, aged: fedBy("merges") });
});

test("a merge publication with no publication time shows that its age is unknown, with its reason, beside exactly the figures the merges feed", () => {
  const reason = "fixture cause: the scope's two publications do not agree";
  const experiment = fixture();
  experiment.sources.merges = {
    observedAt: ago(1),
    version: "publication-7",
    publishedAt: null,
    reason,
  };
  const shown = besides(experimentSchema.parse(experiment));
  expect(
    [...shown]
      .flatMap(([part, text]) =>
        text
          .split("\n")
          .filter((line) => line.includes(reason))
          .map((line) => [part, /^Merges\b/.test(line) && !/\d{2}:\d{2}/.test(line)] as const)
      )
      .sort(([a], [b]) => a.localeCompare(b))
  ).toEqual(fedBy("merges").map((part) => [part, true] as const));
});

test("a merge scope of two recent publications shows the reason for its age once beside exactly the figures the merges feed, and one recent publication with no reason adds nothing", () => {
  const reason =
    "fixture cause: two publications serve this scope, and its age counts from the older";
  const merges = (publishedAt: string | null, cause: string | null) => {
    const experiment = fixture();
    experiment.sources.merges = {
      observedAt: ago(1),
      version: "publication-9",
      publishedAt,
      reason: cause,
    };
    return besides(experimentSchema.parse(experiment));
  };
  const plain = besides(fixture());
  const count = (shown: Map<string, string>) =>
    [...shown]
      .filter(([, text]) => text.includes(reason))
      .map(([part, text]) => [part, text.split(reason).length - 1] as const)
      .sort(([a], [b]) => a.localeCompare(b));
  const once = fedBy("merges").map((part) => [part, 1] as const);
  const single = merges(ago(4), null);
  expect({
    recent: count(merges(ago(4), reason)),
    old: count(merges(ago(190), reason)),
    unknownAge: count(merges(null, reason)),
    single: [...single.keys()].filter((part) => single.get(part) !== plain.get(part)),
    parts: [...single.keys()].sort(),
  }).toEqual({
    recent: once,
    old: once,
    unknownAge: once,
    single: [],
    parts: Object.keys(feeds).sort(),
  });
});

type ListItem = ExperimentList["items"][number];

const listItem = (
  experiment: string,
  sessions: number | null,
  sessionsUnknown: string | null = null
): ListItem => ({
  label: `experiment:${experiment}`,
  experiment,
  sessions,
  sessions_unknown: sessionsUnknown,
});

function serveList(answer: (url: URL) => Response) {
  const asked: URL[] = [];
  const spy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        const url = new URL(String(input), location.href);
        asked.push(url);
        return answer(url);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  return { asked, spy };
}

function listOf(items: ListItem[], window: { from: string; to: string }) {
  return (url: URL) => {
    const limit = Number(url.searchParams.get("limit") ?? 50);
    const offset = Number(url.searchParams.get("offset") ?? 0);
    return Response.json({
      items: items.slice(offset, offset + limit),
      total: items.length,
      limit,
      offset,
      window,
      total_unknown: null,
      sessions_partial: null,
    });
  };
}

const labelsOf = (root: Element) =>
  [...root.querySelectorAll("li button")].map((button) => button.textContent ?? "");

test("the chooser reaches every experiment of a list longer than one page, one page at a time, and chooses one from the last page", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const items = Array.from({ length: 120 }, (_, index) =>
    listItem(`exp-${String(index + 1).padStart(3, "0")}`, 300 - index)
  );
  const { asked, spy } = serveList(listOf(items, window));
  const chosen: Selection[] = [];
  try {
    const view = showSurface({ scope: { kind: "all" }, window }, (selection) => {
      chosen.push(selection);
    });
    const pages: string[][] = [];
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    pages.push(labelsOf(view.container));
    for (const length of [50, 20]) {
      fireEvent.click(within(view.container).getByRole("button", { name: /next/i }));
      await waitFor(() => expect(labelsOf(view.container)[0]).not.toBe(pages.at(-1)?.[0]));
      await waitFor(() => expect(labelsOf(view.container)).toHaveLength(length));
      pages.push(labelsOf(view.container));
    }
    const next = within(view.container).queryByRole("button", { name: /next/i });
    fireEvent.click(within(view.container).getByRole("button", { name: "exp-117" }));
    view.unmount();
    expect({
      pages: pages.map((labels) => labels.length),
      union: pages.flat().sort(),
      offsets: asked.map((url) => url.searchParams.get("offset")),
      limits: asked.every((url) => Number(url.searchParams.get("limit") ?? 50) <= 200),
      lastNext: next === null || next.hasAttribute("disabled"),
      chosen,
    }).toEqual({
      pages: [50, 50, 20],
      union: items.map((item) => item.experiment),
      offsets: ["0", "50", "100"],
      limits: true,
      lastNext: true,
      chosen: [{ scope: { kind: "experiments", ids: ["exp-117"] }, window }],
    });
  } finally {
    spy.mockRestore();
  }
});

test("paging after a rolling first page keeps the exact window that the first answer gives", async () => {
  const window = { from: "2026-12-26T09:09:00.123Z", to: "2026-12-27T09:09:00.123Z" };
  const items = Array.from({ length: 60 }, (_, index) =>
    listItem(`exp-${String(index + 1).padStart(3, "0")}`, 90 - index)
  );
  const { asked, spy } = serveList(listOf(items, window));
  try {
    const view = showSurface({ scope: { kind: "all" }, window: { hours: 24 } });
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    fireEvent.click(within(view.container).getByRole("button", { name: /next/i }));
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(10));
    fireEvent.click(within(view.container).getByRole("button", { name: /previous/i }));
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    const text = view.container.textContent ?? "";
    view.unmount();
    expect({
      asked: asked.map((url) => ({
        hours: url.searchParams.get("hours"),
        from: url.searchParams.get("from"),
        to: url.searchParams.get("to"),
        generation: url.searchParams.get("generation"),
        offset: url.searchParams.get("offset"),
      })),
      window: [text.includes("26 Dec, 09:09"), text.includes("27 Dec, 09:09")],
    }).toEqual({
      asked: [
        { hours: "24", from: null, to: null, offset: "0", generation: null },
        { hours: null, ...window, offset: "50", generation: null },
        { hours: null, ...window, offset: "0", generation: null },
      ],
      window: [true, true],
    });
  } finally {
    spy.mockRestore();
  }
});

test("the chooser reads the current list on the next page and opens the item with the displayed bounds", async () => {
  const window = { from: "2026-12-26T09:09:00.456Z", to: "2026-12-27T09:09:00.456Z" };
  const items = Array.from({ length: 51 }, (_, index) =>
    listItem(`exp-${String(index + 1).padStart(3, "0")}`, 90 - index)
  );
  const old = listOf(items, window);
  const latest = listOf([listItem("exp-new", 91), ...items], window);
  let published = false;
  const { asked, spy } = serveList((url) => (published ? latest : old)(url));
  const chosen: Selection[] = [];
  const view = showSurface({ scope: { kind: "all" }, window: { hours: 24 } }, (selection) => {
    chosen.push(selection);
  });
  try {
    await waitFor(() => expect(labelsOf(view.container)[0]).toBe("exp-001"));
    published = true;
    fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(labelsOf(view.container)).toEqual(["exp-050", "exp-051"]));
    fireEvent.click(within(view.container).getByRole("button", { name: "exp-051" }));
    expect(chosen).toEqual([{ scope: { kind: "experiments", ids: ["exp-051"] }, window }]);
    expect(
      asked.map(({ searchParams }) => ({
        hours: searchParams.get("hours"),
        from: searchParams.get("from"),
        to: searchParams.get("to"),
        offset: searchParams.get("offset"),
        generation: searchParams.get("generation"),
      }))
    ).toEqual([
      { hours: "24", from: null, to: null, offset: "0", generation: null },
      { hours: null, ...window, offset: "50", generation: null },
    ]);
  } finally {
    view.unmount();
    spy.mockRestore();
  }
});

test("an experiment whose session count is unknown shows its reason beside it", async () => {
  const reason = "fixture cause: the members of exp-alder were read in part";
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const { spy } = serveList(
    listOf([listItem("exp-alder", null, reason), listItem("exp-birch-launch", 1)], window)
  );
  try {
    const view = showSurface({ scope: { kind: "all" }, window });
    await waitFor(() => expect(view.container.querySelectorAll("li")).toHaveLength(2));
    const rows = [...view.container.querySelectorAll("li")].map((item) => item.textContent ?? "");
    expect(view.container.querySelectorAll("li span")[1]?.textContent).toBe("1 session");
    view.unmount();
    expect(
      rows.map((text) => ({
        reason: text.includes(reason),
        count: text.replace(reason, "").match(/\d+/)?.[0] ?? null,
      }))
    ).toEqual([
      { reason: true, count: null },
      { reason: false, count: "1" },
    ]);
  } finally {
    spy.mockRestore();
  }
});

test("a list page past the end of a list that shrank says how many the list holds now and keeps the way back", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  let items = Array.from({ length: 60 }, (_, index) =>
    listItem(`exp-${String(index + 1).padStart(3, "0")}`, 500 + index)
  );
  const { spy } = serveList((url) => listOf(items, window)(url));
  try {
    const view = showSurface({ scope: { kind: "all" }, window });
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    items = items.slice(0, 41);
    fireEvent.click(within(view.container).getByRole("button", { name: /next/i }));
    await waitFor(() => expect(view.container.textContent).toMatch(/\b41\b/));
    const shown = {
      labels: labelsOf(view.container),
      back: within(view.container)
        .getByRole("button", { name: /previous/i })
        .hasAttribute("disabled"),
    };
    view.unmount();
    expect(shown).toEqual({ labels: [], back: false });
  } finally {
    spy.mockRestore();
  }
});

test("a list refused at a bound shows the server's reason", async () => {
  const message = "fixture refusal: the window is longer than 168 hours";
  const { spy } = serveList(() =>
    Response.json({ error: { code: "INVALID_QUERY", message } }, { status: 400 })
  );
  try {
    const view = showSurface({
      scope: { kind: "all" },
      window: { from: "2026-12-01T00:00:00.000Z", to: "2026-12-09T00:00:00.000Z" },
    });
    await waitFor(() =>
      expect(within(view.container).getByRole("alert").textContent).toContain(message)
    );
    view.unmount();
  } finally {
    spy.mockRestore();
  }
});

function recordPanel(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const panel = view.container.querySelector("[aria-labelledby='experiment-record']");
  const headers = [...(panel?.querySelectorAll("thead th") ?? [])];
  const shown = {
    headers: headers.map((th) => th.textContent ?? ""),
    markup: headers.map((th) => th.innerHTML),
    rows: [...(panel?.querySelectorAll("tbody tr") ?? [])].map((tr) =>
      [...tr.children].map((cell) => cell.textContent ?? "")
    ),
    text: panel?.textContent ?? "",
  };
  view.unmount();
  return shown;
}

test("the record shows each reading as recorded, a 0 as 0 and a value it does not hold as absent", () => {
  const { headers, rows, text } = recordPanel(fixture());
  // The time and the step, then one column for each metric of the shared cases, in their order.
  expect(headers.slice(2)).toEqual(recordMetricKeys);
  expect(headers).toHaveLength(2 + recordMetricKeys.length);
  expect(rows).toEqual([
    ["21 Dec, 09:00:00.000", "11", "0", "12", "—", "—", "—", "—"],
    ["21 Dec, 12:00:00.000", "17", "—", "—", "—", "31", "—", "480"],
  ]);
  expect(text).toContain(recordRunName);
  expect(text).toContain(recordRunId);
  expect(text).toContain(recordRepository);
});

test("a metric's column header can break after each dot of its name, so a narrow table wraps it", () => {
  const { markup } = recordPanel(fixture());
  // Each shared case key, with a break opportunity right after each of its dots and nowhere else.
  expect(markup.slice(2)).toEqual(recordMetricKeys.map((key) => key.replaceAll(".", ".<wbr>")));
});

test("an unknown record that names its run shows its reason and the run, and no reading value", () => {
  const { rows, text } = recordPanel(fixture({ recordUnknown: true }));
  expect(rows).toEqual([]);
  expect(text).toContain(recordNoReading);
  expect(text).toContain(recordRunId);
  expect(text.replaceAll(recordRunId, "").replaceAll(recordRunName, "")).not.toMatch(/\d/);
});

test("a run that names no run, such as one not read yet, shows only its experiment and its reason", () => {
  const reason = "the fixture's record is not read yet";
  const experiment = fixture({ recordUnknown: true });
  const [run] = experiment.record.runs;
  if (!run) throw new Error("The fixture has no record run.");
  Object.assign(run, { runId: null, runName: null, repository: null, reason });
  const view = render(createElement(ExperimentPage, { experiment }));
  const section = view.container.querySelector(`section[aria-label='Record of ${run.experiment}']`);
  const lines = [...(section?.querySelectorAll("p") ?? [])].map((p) => p.textContent ?? "");
  const heading = section?.querySelector("h4")?.textContent;
  view.unmount();
  expect(heading).toBe(run.experiment);
  expect(lines).toEqual([expect.stringContaining(reason)]);
});

/** The lines, the number of reading rows, the table's box and the text of the first record run. */
function recordRun(experiment: Experiment) {
  const [run] = experiment.record.runs;
  if (!run) throw new Error("The fixture has no record run.");
  const view = render(createElement(ExperimentPage, { experiment }));
  const section = view.container.querySelector(`section[aria-label='Record of ${run.experiment}']`);
  const table = section?.querySelector("table");
  const shown = {
    lines: [...(section?.querySelectorAll("p") ?? [])].map((p) => p.textContent ?? ""),
    rows: section?.querySelectorAll("tbody tr").length ?? 0,
    columns: section?.querySelectorAll("thead th").length ?? 0,
    sectionClasses: section?.className.split(" ") ?? [],
    boxClasses: table?.parentElement?.className.split(" ") ?? [],
    text: section?.textContent ?? "",
  };
  view.unmount();
  return shown;
}

test("a run with readings whose window passes its last read says so above its readings, in its own reason", () => {
  const reason =
    "its record was last read at 2026-12-21T12:30:00.000Z, so the window after that read is not read yet";
  const complete = recordRun(fixture());
  expect(complete.lines.filter((line) => line.startsWith("Not complete"))).toEqual([]);

  const experiment = fixture();
  const [run] = experiment.record.runs;
  if (!run) throw new Error("The fixture has no record run.");
  run.reason = reason;
  const past = recordRun(experiment);
  expect(past.rows).toBeGreaterThan(0);
  expect(past.rows).toBe(complete.rows);
  expect(past.lines.filter((line) => line.startsWith("Not complete"))).toEqual([
    `Not complete: ${reason}.`,
  ]);
  expect(past.text.indexOf("Not complete")).toBeLessThan(past.text.indexOf("Time (UTC)"));
});

test("the record's table scrolls sideways in its own box, under a line that says so while it does not fit", () => {
  const narrow = withBoxWidth(390, () => recordRun(fixture()));
  expect(narrow.boxClasses).toContain("overflow-x-auto");
  // The run's heading and lines wrap with the page; only the table scrolls.
  expect(narrow.sectionClasses).not.toContain("overflow-x-auto");
  expect(narrow.columns).toBe(2 + recordMetricKeys.length);
  expect(narrow.lines.filter((line) => line.includes("scrolls sideways"))).toEqual([
    `The table scrolls sideways: it has ${narrow.columns} columns.`,
  ]);
  expect(narrow.text.indexOf("scrolls sideways")).toBeLessThan(narrow.text.indexOf("Time (UTC)"));
  const wide = withBoxWidth(4000, () => recordRun(fixture()));
  expect(wide.lines.filter((line) => line.includes("scrolls sideways"))).toEqual([]);
});

test("each table on the page scrolls sideways in its own box, under a line that gives its columns while it does not fit", () => {
  // The fixture with one scoped grade, so the page shows each of its kinds of table.
  const experiment = fixture();
  experiment.graded = {
    scoped: true,
    repositories: [
      {
        repo: "acme/oak-three",
        before: null,
        grades: [
          {
            commit: "f0e1d2c3b4",
            pushedAt: "2026-12-22T10:00:00.000Z",
            gradedAt: "2026-12-22T11:00:00.000Z",
            functions: 3,
            proofs: 2,
            links: 1,
            points: 4,
            reason: null,
          },
        ],
        added: null,
      },
    ],
    functionsAdded: null,
    pointsAdded: null,
    coversWindow: true,
    reason: null,
  };
  const parsed = experimentSchema.parse(experiment);
  const shownAt = (width: number) =>
    withBoxWidth(width, () => {
      const view = render(createElement(ExperimentPage, { experiment: parsed }));
      const tables = [...view.container.querySelectorAll("table")].map((table) => {
        const head = [...table.querySelectorAll("thead tr")].at(-1);
        const cells = [...(head?.querySelectorAll("th, td") ?? [])] as HTMLTableCellElement[];
        const box = table.parentElement;
        const name = box?.getAttribute("aria-label") ?? null;
        return {
          heading: cells[0]?.textContent ?? "",
          columns: cells.reduce((sum, cell) => sum + cell.colSpan, 0),
          boxClasses: box?.className.split(" ") ?? [],
          lineAbove: box?.previousElementSibling?.textContent ?? null,
          // A section is a region only when it has a name.
          region: [
            box?.getAttribute("role") ??
              (box?.tagName === "SECTION" && name !== null ? "region" : null),
            name,
            box?.getAttribute("tabindex") ?? null,
          ],
        };
      });
      const scrolling = view.container.querySelectorAll(".overflow-x-auto").length;
      const lines = [...view.container.querySelectorAll("p")].filter((p) =>
        p.textContent?.includes("scrolls sideways")
      ).length;
      view.unmount();
      return { tables, scrolling, lines };
    });
  const narrow = shownAt(390);
  // Roles, tools, merges by day, the record and the grades.
  expect(narrow.tables.map((table) => table.heading)).toEqual([
    "Role",
    "Kind of call",
    "Day (UTC)",
    "Time (UTC)",
    "Commit",
  ]);
  // While it scrolls, each box is a region named for its table that the keyboard reaches.
  const recorded = experiment.record.runs.find((run) => run.readings.length > 0)?.experiment;
  expect(narrow.tables.map((table) => table.region)).toEqual([
    ["region", "Agents' time by role", "0"],
    ["region", "Table of tool time by kind of call", "0"],
    ["region", "Table of merges by day", "0"],
    ["region", `Readings of ${recorded}`, "0"],
    ["region", "Graded output of acme/oak-three", "0"],
  ]);
  for (const table of narrow.tables) {
    expect(table.boxClasses).toContain("overflow-x-auto");
    expect(table.lineAbove).toBe(scrollLine(table.columns));
  }
  // Only the tables' own boxes scroll sideways; each has one line.
  expect(narrow.scrolling).toBe(narrow.tables.length);
  expect(narrow.lines).toBe(narrow.tables.length);
  const wide = shownAt(4000);
  expect(wide.lines).toBe(0);
  for (const table of wide.tables) expect(table.region).toEqual([null, null, null]);
});

test("each scrolling table's region has a name of its own, apart from every other region's and its section's, and each grade measure names its baseline and its graded runs", () => {
  const experiment = fixture();
  const before = { ...gradeRun, runId: "grade-26", commit: "c3b2a1d0e9", functions: 7 };
  const measure = (name: string, withBaseline: boolean) => ({
    measure: name,
    coverage: [],
    before: withBaseline ? before : null,
    runs: [{ ...gradeRun, runId: `grade-${name}` }],
    added: null,
    reason: null,
  });
  experiment.graded = {
    scoped: true,
    functionsAdded: null,
    pointsAdded: null,
    coversWindow: false,
    repositories: [],
    reason: null,
    measures: [measure("boot", true), measure("safety", true), measure("liveness", false)],
  };
  const parsed = experimentSchema.parse(experiment);
  const regions = withBoxWidth(390, () => {
    const view = render(createElement(ExperimentPage, { experiment: parsed }));
    const found = [...view.container.querySelectorAll("table")].map((table) => {
      const box = table.parentElement;
      const section = box?.parentElement?.closest("section");
      const labelledBy = section?.getAttribute("aria-labelledby");
      return {
        role: box?.getAttribute("role") ?? null,
        name: box?.getAttribute("aria-label") ?? null,
        section:
          section?.getAttribute("aria-label") ??
          (labelledBy ? view.container.querySelector(`#${labelledBy}`)?.textContent?.trim() : null),
        runs: [...table.querySelectorAll("tbody tr")].map(
          (row) => row.textContent?.match(/Run (grade-\w+)/)?.[1]
        ),
      };
    });
    view.unmount();
    return found;
  });
  // Roles, tools, merges by day, the record, and five grade measure tables.
  expect(regions).toHaveLength(9);
  for (const region of regions) {
    expect(region.role).toBe("region");
    expect(region.name?.trim()).toBeTruthy();
    expect(region.section?.trim()).toBeTruthy();
    expect(region.name?.toLowerCase()).not.toBe(region.section?.toLowerCase());
  }
  expect(new Set(regions.map((region) => region.name)).size).toBe(regions.length);
  // Each grade measure's table is named for its measure and for the runs it holds.
  expect(
    regions
      .filter((region) => region.section === "Graded output")
      .map(({ name, runs }) => [name, runs])
  ).toEqual([
    ["boot: baseline", ["grade-26"]],
    ["boot: graded runs", ["grade-boot"]],
    ["safety: baseline", ["grade-26"]],
    ["safety: graded runs", ["grade-safety"]],
    ["liveness: graded runs", ["grade-liveness"]],
  ]);
});

test("a record and a selected experiment that keeps none, under one name, each show as their own entry", () => {
  const experiment = fixture();
  const [run] = experiment.record.runs;
  if (!run) throw new Error("The fixture has no record run.");
  const reason = "the fixture's selected experiment keeps no record";
  const unresolved = { runId: null, runName: null, repository: null, readings: [], reason };
  experiment.record.runs = [run, { ...run, ...unresolved, version: null }];
  const errors = spyOn(console, "error").mockImplementation(() => {});
  try {
    const view = render(createElement(ExperimentPage, { experiment }));
    const sections = view.container.querySelectorAll(
      `section[aria-label='Record of ${run.experiment}']`
    );
    const texts = [...sections].map((section) => section.textContent ?? "");
    view.unmount();

    expect(texts).toHaveLength(2);
    expect(texts[0]).toContain(recordRunId);
    expect(texts[1]).toContain(reason);
    // React warns when two entries share a key, and may then drop or mix them on an update.
    expect(errors.mock.calls.flat().join("\n")).not.toMatch(/same key/);
  } finally {
    errors.mockRestore();
  }
});

test("the record's reason shows beside the record only, with the time of the kept read, also while that read is recent", () => {
  const reason = "the fixture's MLflow read was refused";
  const readAt = new Date(Date.now() - 3 * 60_000);
  const experiment = fixture();
  experiment.sources.record = {
    ...experiment.sources.record,
    observedAt: readAt.toISOString(),
    reason,
  };
  const shown = besides(experiment);
  const clock = [readAt.getUTCHours(), readAt.getUTCMinutes()]
    .map((part) => String(part).padStart(2, "0"))
    .join(":");
  expect([...shown].filter(([, text]) => text.includes(reason)).map(([part]) => part)).toEqual(
    fedBy("record")
  );
  const note = shown
    .get("section The experiment's own record")
    ?.split("\n")
    .find((line) => line.includes(reason));
  expect(note).toContain(clock);
});
