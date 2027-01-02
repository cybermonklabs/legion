import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import { createHandler } from "../../../../server/http";
import { proveMembership } from "../../../../server/membership-coverage.fixture";
import type { Model } from "../../../../server/model";
import type { SurfaceDependencies } from "../../../../server/surface-modules";
import { routes } from "../../../../server/surfaces/experiment/index";
import {
  day,
  experimentModel,
  provedExperimentModel,
} from "../../../../server/surfaces/experiment/read.fixture";
import type { Scope, Selection } from "../../../../shared/contract";
import {
  experimentCollectionSchema,
  experimentItemSchema,
} from "../../../../shared/experiment-api";
import { registerDom } from "../../../test/dom";
import { withBoxWidth } from "../../../test/layout";
import { subscribeWarming, warmingNotice } from "../../api";
import { scrollLine } from "../../table-scroll";
import { comparisonPath } from "./compare";
import { type ExperimentItem, experimentItemQuery } from "./item-query";
import {
  ago,
  window as answerWindow,
  countFell,
  experimentId,
  fixture,
  hour,
  label,
  mergesNotRead,
  noneAdded,
  project,
  proofsUnknown,
  reasons,
  recordMetricKeys,
  recordNewest,
  recordNoReading,
  recordNotSent,
  recordPastRead,
  recordRepository,
  recordRunId,
  recordRunName,
  repo,
  type SourceName,
  session,
  sourceNames,
  split,
} from "./page.fixture";

const { act, fireEvent, render, waitFor, within } = await registerDom(
  "http://activity.test/experiment"
);
// React DOM checks for a document when it loads, so the page loads after the DOM.
const { ExperimentPanels, ExperimentPage } = await import("./panels");
const { ExperimentList } = await import("./scope-choice");

/** Renders an answer only once the schema the server enforces accepts it. */
const show = (experiment: ExperimentItem) =>
  render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { enabled: false } } }) },
      createElement(ExperimentPage, { experiment: experimentItemSchema.parse(experiment) })
    )
  );

function linesOf(element: Element) {
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  const lines: string[] = [];
  while (walker.nextNode()) lines.push(walker.currentNode.textContent ?? "");
  return lines.join("\n");
}

interface SummaryFigure {
  value: string;
  text: string;
  lines: string[];
}

function page(experiment: ExperimentItem) {
  const view = show(experiment);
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
  const merges = root.querySelector("[aria-labelledby='experiment-merged-pulls']");
  const shown = {
    figures,
    mergesText: merges ? linesOf(merges) : "",
    mergesNotes: [...(merges?.querySelectorAll(":scope > p") ?? [])].map(linesOf),
    dayCells: [...(merges?.querySelectorAll("tbody td") ?? [])].map((td) => td.textContent ?? ""),
  };
  view.unmount();
  return shown;
}

const feeds: Record<string, readonly SourceName[]> = {
  "figure Point theorems added": [],
  "figure Work per point theorem": ["sessions"],
  "figure Cost per point theorem": ["calls"],
  "figure Agent work": ["sessions"],
  "figure Proved functions added": [],
  "figure Work per proved function": ["sessions"],
  "figure Cost per proved function": ["calls"],
  "figure Model cost": ["calls"],
  "roles Role": [],
  "roles Sessions": ["sessions"],
  "roles Work": ["sessions"],
  "roles Waiting": ["sessions"],
  "roles Time by state": ["sessions"],
  "roles Cost": ["calls"],
  "roles Most tool time": ["calls"],
  "section Tool time by kind of call": ["calls"],
  "section Merged pull requests": ["merges"],
  "section Graded output": ["grades"],
  "section How these numbers are made": [],
};
const fedBy = (source: SourceName) =>
  Object.keys(feeds)
    .filter((part) => feeds[part]?.includes(source))
    .sort();

/** The text beside each figure, each panel, and each column of the roles table. */
function besides(experiment: ExperimentItem) {
  const view = show(experiment);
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

/** Each shown row of the roles table, opened, as its cells by column heading. */
function roleRows(experiment: ExperimentItem) {
  const view = show(experiment);
  const table = view.container.querySelector("[aria-labelledby='experiment-roles'] table");
  for (const button of table?.querySelectorAll("tbody th button") ?? []) fireEvent.click(button);
  const headers = [...(table?.querySelectorAll("thead tr:last-child th") ?? [])].map(
    (cell) => cell.textContent ?? ""
  );
  const rows = [...(table?.querySelectorAll("tbody tr") ?? [])]
    .filter((row) => !row.hasAttribute("hidden") && !row.querySelector("td[colspan='7']"))
    .map((row) => {
      const cells: Record<string, string> = {};
      let column = 0;
      for (const cell of row.children) {
        cells[headers[column] ?? ""] = linesOf(cell);
        column += Number(cell.getAttribute("colspan") ?? 1);
      }
      return cells;
    });
  view.unmount();
  return rows;
}

const standalone = (n: number) => new RegExp(`(?<![\\w.,:-])${n}(?![\\w.,:-])`);

test("the summary shows the grader's counts, the agent work and the cost, and the work and cost per count, from the answer", () => {
  const { figures } = page(fixture());
  expect(Object.fromEntries([...figures].map(([name, { value }]) => [name, value]))).toEqual({
    "Point theorems added": "+9",
    "Work per point theorem": "2.5 h",
    "Cost per point theorem": "$6",
    "Agent work": "22.5 h",
    "Proved functions added": "+45",
    "Work per proved function": "0.5 h",
    "Cost per proved function": "$1",
    "Model cost": "$54",
  });
  expect(figures.get("Agent work")?.lines[1]).toBe("4 sessions; 0.5 h waiting");
  expect(figures.get("Point theorems added")?.lines[1]).toBe("From 3 to 12 of 41");
  expect(figures.get("Proved functions added")?.lines[1]).toBe(
    "From 100 to 145 of 480; 5 of them linked, 20 not judged"
  );
  expect(figures.get("Work per point theorem")?.lines[1]).toBe(
    "The window's total agent work divided by the point theorems added in the window (+9)"
  );
});

test("the summary uses a singular session label, and the merged pull requests panel a singular merge label, for one of each", () => {
  const experiment = fixture();
  experiment.total.sessions = 1;
  experiment.merged_pulls = { ...experiment.merged_pulls, merges: 1, days: [] };
  const { figures, mergesText } = page(experiment);
  expect(figures.get("Agent work")?.lines[1]).toBe("1 session; 0.5 h waiting");
  expect(mergesText.replaceAll("\n", "")).toContain("1 merge in the window.");
});

test("grader counts the answer does not hold leave each count and each figure per count unknown, never zero, each beside its reason", () => {
  const counts = [
    "Point theorems added",
    "Work per point theorem",
    "Cost per point theorem",
    "Proved functions added",
    "Work per proved function",
    "Cost per proved function",
  ];
  const { figures, dayCells, mergesText } = page(fixture({ proofs: "unknown" }));
  for (const name of counts) {
    expect([name, figures.get(name)?.value]).toEqual([name, "Unknown"]);
    expect([name, figures.get(name)?.text.includes(proofsUnknown)]).toEqual([name, true]);
    expect([name, figures.get(name)?.text]).not.toEqual([
      name,
      expect.stringMatching(standalone(0)),
    ]);
  }
  expect(figures.get("Proved functions added")?.lines[1]).toBe("No graded reading in the window");
  // Its control: the merges, which are not grader counts, keep their count.
  expect(dayCells).toEqual(["21 Dec", "5"]);
  expect(mergesText).not.toContain(proofsUnknown);
});

test("merges not read show no count, the merged pull requests panel says why, and no figure of the summary changes", () => {
  const { figures, mergesText, dayCells } = page(fixture({ mergesUnknown: true }));
  const known = page(fixture()).figures;
  expect([...figures].map(([name, { value }]) => [name, value])).toEqual(
    [...known].map(([name, { value }]) => [name, value])
  );
  expect([...figures].filter(([, { text }]) => text.includes(mergesNotRead))).toEqual([]);
  expect(mergesText).toContain(`Merges unknown: ${mergesNotRead}.`);
  expect(dayCells).toEqual([]);
  expect(mergesText).not.toMatch(standalone(0));
});

test("a count that added none or fell shows its change, and the work and cost per count say so with the server's reason, not as unknown", () => {
  const none = page(fixture({ proofs: "none" })).figures;
  const fell = page(fixture({ proofs: "fell" })).figures;
  expect([
    none.get("Point theorems added")?.value,
    none.get("Proved functions added")?.value,
    fell.get("Point theorems added")?.value,
    fell.get("Point theorems added")?.lines[1],
  ]).toEqual(["0", "0", "-2", "From 12 to 10 of 41"]);
  for (const [figures, value, reason, name] of [
    [none, "None added", noneAdded, "point theorem"],
    [none, "None added", noneAdded, "proved function"],
    [fell, "Count fell", countFell, "point theorem"],
  ] as const)
    for (const figure of [`Work per ${name}`, `Cost per ${name}`]) {
      expect([figure, figures.get(figure)?.value]).toEqual([figure, value]);
      expect(figures.get(figure)?.lines).toContain(`${reason}.`);
      expect(figures.get(figure)?.text).not.toContain("Unknown");
    }
});

test("each figure per count shows the reason its own member gives, beside that figure only", () => {
  const workReason = "fixture cause: no work of the window's sessions is recorded";
  const costReason = "fixture cause: the calls of host box-9 were not read";
  const experiment = fixture();
  experiment.total.parts.work = null;
  experiment.total.parts_unknown.push({ part: "work", reason: workReason });
  experiment.cost.usd = null;
  experiment.cost.usd_unknown = costReason;
  for (const kind of ["points", "functions"] as const)
    experiment.per_proof[kind] = {
      work_ms: null,
      work_ms_reason: workReason,
      usd: null,
      usd_reason: costReason,
      added: experiment.proofs[kind].added,
    };
  const { figures } = page(experiment);
  for (const name of ["point theorem", "proved function"]) {
    const work = figures.get(`Work per ${name}`)?.text ?? "";
    const cost = figures.get(`Cost per ${name}`)?.text ?? "";
    expect({
      name,
      workOwn: work.includes(workReason),
      workOther: work.includes(costReason),
      costOwn: cost.includes(costReason),
      costOther: cost.includes(workReason),
    }).toEqual({ name, workOwn: true, workOther: false, costOwn: true, costOther: false });
  }
  expect(figures.get("Cost per point theorem")?.lines[1]).toContain(
    "point theorems added in the window (+9)"
  );
  expect(figures.get("Cost per proved function")?.lines[1]).toContain(
    "proved functions added in the window (+45)"
  );
});

test("a reason beside a known count is shown as the server words it, and does not call the count unknown", () => {
  const reason = "fixture cause: two publications serve this scope, read at 01:00 and 02:00";
  const pastRead =
    "fixture cause: the record was last read at 13:00, so a later grade is not counted";
  const experiment = fixture();
  experiment.merged_pulls.reason = reason;
  experiment.proofs.points.reason = pastRead;
  experiment.per_proof.points.work_ms_reason = pastRead;
  experiment.per_proof.points.usd_reason = pastRead;
  const { figures, mergesNotes } = page(experiment);
  expect(figures.get("Point theorems added")?.value).toBe("+9");
  expect(figures.get("Point theorems added")?.lines).toContain(`${pastRead}.`);
  expect(figures.get("Point theorems added")?.text).not.toContain("Unknown");
  expect(mergesNotes).toContain(`${reason}.`);
  expect(mergesNotes.join("\n")).not.toContain("unknown");
});

test("a reason that ends its own sentence is not given a second full stop", () => {
  const coverage = "Merge coverage for this repository and period is not verified.";
  const experiment = fixture({ mergesUnknown: true, proofs: "unknown" });
  experiment.merged_pulls.reason = coverage;
  experiment.proofs.points.reason = coverage;
  experiment.per_proof.points.work_ms_reason = coverage;
  experiment.per_proof.points.usd_reason = coverage;
  const { figures, mergesText } = page(experiment);
  const texts = [
    mergesText,
    figures.get("Point theorems added")?.text ?? "",
    figures.get("Work per point theorem")?.text ?? "",
    figures.get("Cost per point theorem")?.text ?? "",
  ];
  expect(texts.map((text) => [text.includes(coverage), text.includes("verified..")])).toEqual([
    [true, false],
    [true, false],
    [true, false],
    [true, false],
  ]);
});

test("every null member the page shows says why beside it, in the server's words, never as a blank or a zero", () => {
  const cause = (n: number) => `fixture cause ${n}: its read was refused`;
  const experiment = fixture();
  const { total, roles, cost, others } = experiment;
  const [role] = roles;
  const [top] = role?.top ?? [];
  if (!role || !top) throw new Error("The fixture has no role with a session.");
  Object.assign(total, {
    sessions: null,
    sessions_unknown: cause(1),
    hours: null,
    hours_unknown: cause(1),
    unmeasured: null,
    ...split({ stalled: 0, interrupted: 0, outside_classifier: 0, residual_gap: 0, unknown: 0 }),
  });
  total.parts_unknown = total.parts_unknown.map((entry) =>
    entry.part === "work"
      ? { ...entry, reason: cause(2) }
      : entry.part === "waiting"
        ? { ...entry, reason: cause(3) }
        : entry
  );
  Object.assign(cost, {
    usd: null,
    usd_unknown: cause(4),
    model_calls: null,
    unpriced: null,
    uncosted: null,
    calls_unknown: cause(4),
  });
  experiment.proofs.points = {
    start: null,
    end: null,
    added: null,
    from: null,
    through: null,
    covers_window: null,
    total: null,
    reason: cause(5),
  };
  experiment.per_proof = {
    points: {
      work_ms: null,
      work_ms_reason: cause(2),
      usd: null,
      usd_reason: cause(4),
      added: null,
    },
    functions: {
      work_ms: null,
      work_ms_reason: cause(2),
      usd: null,
      usd_reason: cause(4),
      added: 45,
    },
  };
  experiment.merged_pulls = {
    ...experiment.merged_pulls,
    merges: null,
    reason: cause(17),
    days: [],
    pulls: [],
  };
  Object.assign(role, {
    sessions: null,
    sessions_unknown: { reason: "uncertain_tie", detail: cause(6) },
    unmeasured: null,
    usd: null,
    usd_unknown: cause(7),
    ...split({ stalled: 0, interrupted: 0, outside_classifier: 0, residual_gap: 0, unknown: 0 }),
  });
  role.parts_unknown = role.parts_unknown.map((entry) =>
    entry.part === "work"
      ? { ...entry, reason: cause(8) }
      : entry.part === "waiting"
        ? { ...entry, reason: cause(9) }
        : entry
  );
  Object.assign(top, { usd: null, usd_unknown: cause(10), ...split({ waiting: 0 }, cause(11)) });
  Object.assign(others, {
    sessions: null,
    sessions_unknown: cause(12),
    usd: null,
    usd_unknown: cause(13),
  });
  experiment.sources.merges = {
    observed_at: ago(2),
    version: "merge-publication-8",
    published_at: null,
    reason: cause(14),
  };
  experiment.grades = {
    reason: null,
    measures: [
      {
        measure: "boot",
        coverage: [],
        before: null,
        runs: [{ ...gradeRun, points: null, reason: cause(15) }],
        added: null,
        reason: cause(16),
      },
    ],
  };
  const { figures, dayCells, mergesText } = page(experiment);
  const figure = (name: string) => ({
    value: figures.get(name)?.value,
    notes: figures.get(name)?.lines.slice(2),
  });
  expect(figure("Agent work")).toEqual({
    value: "Unknown",
    notes: [
      expect.stringContaining("Sessions as of"),
      `Sessions unknown, and how many are not measured: ${cause(1)}.`,
      `Unknown: ${cause(2)}.`,
      `Waiting unknown: ${cause(3)}.`,
    ],
  });
  expect(figures.get("Agent work")?.lines[1]).toBe("Sessions unknown; waiting unknown");
  expect(figure("Model cost")).toEqual({
    value: "Unknown",
    notes: [expect.stringContaining("Tool and model calls as of"), `Unknown: ${cause(4)}.`],
  });
  expect(figure("Work per point theorem").notes).toContain(`Unknown: ${cause(2)}.`);
  expect(figure("Cost per point theorem").notes).toContain(`Unknown: ${cause(4)}.`);
  expect(figure("Work per proved function").notes).toContain(`Unknown: ${cause(2)}.`);
  expect(figure("Cost per proved function").notes).toContain(`Unknown: ${cause(4)}.`);
  expect(figure("Point theorems added")).toEqual({
    value: "Unknown",
    notes: [expect.stringContaining(recordNotSent), `Unknown: ${cause(5)}.`],
  });
  expect(mergesText).toContain(`Merges, age unknown: ${cause(14)}.`);
  expect(mergesText).toContain(`Merges unknown: ${cause(17)}.`);
  expect(dayCells).toEqual([]);
  const [roleRow, sessionRow] = roleRows(experiment);
  expect(roleRow).toMatchObject({
    Sessions: `Unknown\nUnknown: ${cause(6)}.`,
    Work: `Unknown\nUnknown: ${cause(8)}.\nUnknown how many sessions are not measured: ${cause(6)}.`,
    Waiting: `Unknown\nUnknown: ${cause(9)}.`,
    "Time by state": `Unknown\nWork unknown: ${cause(8)}.\nWaiting unknown: ${cause(9)}.`,
    Cost: `Unknown\nUnknown: ${cause(7)}.`,
  });
  expect(sessionRow).toMatchObject({
    Work: `Unknown\nUnknown: ${cause(11)}.`,
    Cost: `Unknown\nUnknown: ${cause(10)}.`,
  });
  const view = show(experiment);
  const tools = view.container.querySelector("[aria-labelledby='experiment-tools']");
  const graded = view.container.querySelector("[aria-labelledby='experiment-graded']");
  const gradeCells = [...(graded?.querySelectorAll("tbody td") ?? [])].map(linesOf);
  const shown = { tools: linesOf(tools as Element), graded: linesOf(graded as Element) };
  view.unmount();
  expect(shown.tools).toContain(`Their count is unknown: ${cause(12)}.`);
  expect(shown.tools).toContain(`Their cost is unknown: ${cause(13)}.`);
  expect(shown.tools).toContain("how many unknown");
  expect(gradeCells.slice(-2)).toEqual(["Unknown", cause(15)]);
  expect(shown.graded).toContain(`${cause(16)}.`);
});

test("the model cost card and the cost per point theorem card each show unknown with their own cause beside them, for missing records and for unpriced calls alike", () => {
  const cases = [
    {
      cost: { usd: null, usd_unknown: "fixture cause: member s-7 has no tool or model record" },
      counts: { unpriced: 0, uncosted: 1 },
      perProof: "fixture cause: the window's cost is unknown, see member s-7",
    },
    {
      cost: { usd: null, usd_unknown: "fixture cause: 3 calls of the window carry no price" },
      counts: { unpriced: 3, uncosted: 0 },
      perProof: "fixture cause: the window's cost is unknown, see its unpriced calls",
    },
  ];
  const every = cases.flatMap(({ cost, perProof }) => [cost.usd_unknown, perProof]);
  const shown = cases.map(({ cost, counts, perProof }) => {
    const experiment = fixture();
    Object.assign(experiment.cost, cost, counts);
    for (const kind of ["points", "functions"] as const)
      Object.assign(experiment.per_proof[kind], { usd: null, usd_reason: perProof });
    const { figures } = page(experiment);
    const card = (name: string) => ({
      value: figures.get(name)?.value,
      reasons: every.filter((reason) => figures.get(name)?.text.includes(reason)),
      dollars: figures.get(name)?.text.includes("$"),
    });
    return {
      total: card("Model cost"),
      perProof: card("Cost per point theorem"),
      perFunction: card("Cost per proved function"),
    };
  });
  expect(shown).toEqual(
    cases.map(({ cost, perProof }) => ({
      total: { value: "Unknown", reasons: [cost.usd_unknown], dollars: false },
      perProof: { value: "Unknown", reasons: [perProof], dollars: false },
      perFunction: { value: "Unknown", reasons: [perProof], dollars: false },
    }))
  );
});

test("unknown agent work, role work and session work each show unknown with their own cause at the value, and a known role beside them keeps its hours", () => {
  const causes = {
    total: "fixture cause: session s-3 is certified for 1 h of its 2 h in the window",
    perProof: "fixture cause: the work per point theorem waits for the window's work",
    role: "fixture cause: a prover session is certified for part of its time",
    session: "fixture cause: session s-1 is certified for part of its time",
  };
  const noWork = { stalled: 0, interrupted: 0, outside_classifier: 0, residual_gap: 0, unknown: 0 };
  const experiment = fixture();
  const [prover] = experiment.roles;
  if (!prover) throw new Error("The fixture has no role.");
  experiment.roles.push({
    ...prover,
    role: "planner",
    ...split({ ...noWork, work: 2 * hour, waiting: 0 }),
    top: [],
  });
  Object.assign(experiment.total, split({ ...noWork, waiting: 1_800_000 }, causes.total));
  for (const kind of ["points", "functions"] as const)
    Object.assign(experiment.per_proof[kind], { work_ms: null, work_ms_reason: causes.perProof });
  Object.assign(prover, split({ ...noWork, waiting: 1_800_000 }, causes.role));
  prover.top = prover.top.map((row) => ({
    ...row,
    ...split({ ...noWork, waiting: 600_000 }, causes.session),
  }));
  const { figures } = page(experiment);
  const rows = roleRows(experiment);
  const named = (text = "") => Object.values(causes).filter((cause) => text.includes(cause));
  const work = (name: string) => {
    const cell = rows.find(({ Role }) => Role === name || Role?.endsWith(`\n${name}`))?.Work;
    return { value: cell?.split("\n")[0], causes: named(cell) };
  };
  expect({
    total: {
      value: figures.get("Agent work")?.value,
      causes: named(figures.get("Agent work")?.text),
    },
    perProof: named(figures.get("Work per point theorem")?.text),
    perFunction: named(figures.get("Work per proved function")?.text),
    role: work("prover"),
    session: work("s-1"),
    knownRole: work("planner"),
  }).toEqual({
    total: { value: "Unknown", causes: [causes.total] },
    perProof: [causes.perProof],
    perFunction: [causes.perProof],
    role: { value: "Unknown", causes: [causes.role] },
    session: { value: "Unknown", causes: [causes.session] },
    knownRole: { value: "2 h", causes: [] },
  });
});

test("a known part of the time split shows its hours with what it may include, and is not called unknown", () => {
  const cause = "fixture cause: may include refused model calls (lost intervals: not read)";
  const experiment = fixture();
  experiment.total.parts_may_include = [{ part: "work", reason: cause }];
  const { figures } = page(experiment);
  expect(figures.get("Agent work")?.value).toBe("22.5 h");
  expect(figures.get("Agent work")?.lines).toContain(`${cause}.`);
  expect(figures.get("Agent work")?.text).not.toContain("Unknown");
});

test("sessions whose work is not measured are counted beside exactly the figures the sessions feed", () => {
  const covered = besides(fixture({ unmeasured: 0 }));
  const added = (experiment: ExperimentItem) =>
    [...besides(experiment)]
      .flatMap(([part, text]) => {
        const lines = text.split("\n").filter((line) => !covered.get(part)?.includes(line));
        return lines.length === 0 ? [] : [{ part, lines }];
      })
      .sort((a, b) => (a.part < b.part ? -1 : 1));
  const seven = added(fixture({ unmeasured: 7 }));
  expect(seven.map(({ part }) => part)).toEqual(fedBy("sessions"));
  for (const { lines } of seven) expect(lines).toEqual([expect.stringMatching(/\b7\b/)]);
  const reason = "fixture cause: the membership read of box-2 was refused";
  const unknown = fixture();
  Object.assign(unknown.total, {
    sessions: null,
    sessions_unknown: reason,
    hours: null,
    hours_unknown: reason,
    unmeasured: null,
  });
  const notices = added(unknown).filter(({ part }) => part !== "figure Agent work");
  expect(notices.map(({ part }) => part)).toEqual(
    fedBy("sessions").filter((part) => part !== "figure Agent work")
  );
  for (const { lines } of notices) expect(lines).toEqual([expect.stringContaining(reason)]);
});

test("each source's age shows beside exactly the figures it feeds, from its publication, and a source never read shows its own reason", () => {
  for (const name of sourceNames)
    for (const state of [{ old: name }, { neverRead: name }]) {
      const shown = besides(fixture(state));
      const parts = [...shown]
        .filter(([, text]) => text.includes(reasons[name]))
        .map(([part]) => part)
        .sort();
      expect([name, state, parts]).toEqual([name, state, fedBy(name)]);
      if ("old" in state)
        for (const part of fedBy(name)) expect(shown.get(part)).toMatch(/\b18[56] min old\b/);
    }
});

test("a source whose publication time is null shows that its age is unknown, with its reason, and no age of its read", () => {
  const reason = "fixture cause: the scope's two publications do not agree";
  const experiment = fixture();
  experiment.sources.merges = {
    observed_at: ago(1),
    version: "merge-publication-9",
    published_at: null,
    reason,
  };
  const shown = besides(experiment);
  for (const part of fedBy("merges")) {
    expect([part, shown.get(part)?.includes(`Merges, age unknown: ${reason}.`)]).toEqual([
      part,
      true,
    ]);
    expect(shown.get(part)).not.toMatch(/Merges as of/);
  }
});

test("the grade panel shows the server's reason once, also when the grade source repeats it", () => {
  const reason = "the grades were not read: fixture batch 81 failed";
  const experiment = fixture();
  experiment.grades.reason = reason;
  experiment.sources.grades = { observed_at: null, version: null, published_at: null, reason };
  const view = show(experiment);
  const text = linesOf(
    view.container.querySelector("[aria-labelledby='experiment-graded']") as Element
  );
  view.unmount();
  expect(text.split(reason)).toHaveLength(2);
  expect(text).toContain("Grades not read.");
});

test("the grade panel shows the grade read's own reason beside a different reason of the grade source, each once", () => {
  const reason = "the selected repository has no grade configuration";
  const sourceReason = "fixture cause: the grade replica's status is not known";
  const experiment = fixture();
  experiment.grades.reason = reason;
  experiment.sources.grades = { ...experiment.sources.grades, reason: sourceReason };
  const view = show(experiment);
  const text = linesOf(
    view.container.querySelector("[aria-labelledby='experiment-graded']") as Element
  );
  view.unmount();
  expect([reason, sourceReason].map((each) => text.split(each).length - 1)).toEqual([1, 1]);
});

const gradeRun = {
  repository_id: 731104,
  repo,
  branch: "main",
  commit: "f0e1d2c3b4",
  release_slug: null,
  release_commit: null,
  run_id: 41,
  run_attempt: 2,
  pushed_at: "2026-12-22T10:00:00.000Z",
  graded_at: "2026-12-22T11:00:00.000Z",
  loaded_at: "2026-12-22T11:30:00.000Z",
  state: "graded",
  reason: null,
  decision_url: null,
  build_functions: 13,
  build_proofs: 5,
  build_links: 9,
  points: 3,
  totals: { points: 41, functions: 83, proofs: 59, links: 97 },
};

test("each grade measure shows its runs in order with its own explanation, and tells an unread window from an empty one", () => {
  const unread = "fixture cause: the listing of the window was refused";
  const missing = "fixture cause: the baseline listing was refused";
  const experiment = fixture();
  const retry = { ...gradeRun, run_attempt: 3, build_functions: 17, points: 8 };
  const unknownRun = {
    ...gradeRun,
    run_id: 43,
    commit: null,
    graded_at: null,
    build_proofs: null,
    reason: "fixture cause: the build evidence is not ok",
  };
  experiment.grades = {
    reason: null,
    measures: [
      {
        measure: "boot",
        coverage: [],
        before: null,
        runs: [gradeRun, retry, unknownRun],
        added: null,
        reason: missing,
      },
      { measure: "safety", coverage: [], before: null, runs: null, added: null, reason: unread },
      {
        measure: "links",
        coverage: [],
        before: null,
        runs: [],
        added: null,
        reason: "fixture cause: no graded run in the window",
      },
    ],
  };
  const view = show(experiment);
  const section = within(view.container).getByRole("region", { name: "Graded output" });
  const measures = [...section.querySelectorAll("h4")].map((heading) => {
    const group = heading.parentElement;
    return {
      measure: heading.textContent,
      notes: [...(group?.querySelectorAll(":scope > p") ?? [])].map(linesOf),
      caption: group?.querySelector("caption")?.textContent ?? null,
      rows: [...(group?.querySelectorAll("tbody tr") ?? [])].map((row) =>
        [...row.querySelectorAll("td")].map(linesOf)
      ),
    };
  });
  view.unmount();
  expect(measures).toEqual([
    {
      measure: "boot",
      notes: [`${missing}.`],
      caption: repo,
      rows: [
        ["f0e1d2c3\nRun 41, attempt 2", "22 Dec, 10:00", "22 Dec, 11:00", "13", "5", "9", "3", ""],
        ["f0e1d2c3\nRun 41, attempt 3", "22 Dec, 10:00", "22 Dec, 11:00", "17", "5", "9", "8", ""],
        [
          "Not given\nRun 43, attempt 2",
          "22 Dec, 10:00",
          "Not given",
          "13",
          "Unknown",
          "9",
          "3",
          "fixture cause: the build evidence is not ok",
        ],
      ],
    },
    { measure: "safety", notes: [`${unread}.`], caption: null, rows: [] },
    {
      measure: "links",
      notes: ["fixture cause: no graded run in the window."],
      caption: null,
      rows: [],
    },
  ]);
});

test("the merged pull requests panel says that a merge is not a proof, and no figure, heading or column calls a merge a proof", () => {
  const view = show(fixture());
  const root = view.container;
  const panel = root.querySelector("[aria-labelledby='experiment-merged-pulls']");
  const summary = root.querySelector("section[aria-label='Summary']");
  const shown = {
    heading: panel?.querySelector("h3")?.textContent,
    proofLines: linesOf(panel as Element)
      .split("\n")
      .filter((line) => /proof/i.test(line)),
    columns: [...(panel?.querySelectorAll("th") ?? [])].map((th) => th.textContent),
    summaryMerges: /merge/i.test(linesOf(summary as Element)),
    pageDeliveredProofs: /delivered proofs?\b(?! are the grader)/i.test(linesOf(root)),
  };
  view.unmount();
  expect(shown).toEqual({
    heading: "Merged pull requests",
    proofLines: ["A merge is not a proof: the delivered proofs are the grader's counts above."],
    columns: ["Day (UTC)", "Merges"],
    summaryMerges: false,
    pageDeliveredProofs: false,
  });
});

test("each merge row shows its short sha and time, and a merge whose facts give no single pull request number says so and links nowhere", () => {
  const experiment = fixture();
  experiment.merged_pulls.pulls = experiment.merged_pulls.pulls.map((pull) =>
    pull.number === 42 ? { ...pull, number: null } : pull
  );
  const view = show(experiment);
  const rows = [
    ...view.container.querySelectorAll("[aria-labelledby='experiment-merged-pulls'] details li"),
  ].map((row) => ({
    text: row.textContent ?? "",
    links: [...row.querySelectorAll("a")].map((link) => link.getAttribute("href")),
  }));
  view.unmount();
  expect(rows.map(({ links }) => links)).toEqual([
    [`https://github.com/${repo}/pull/41`],
    [],
    [`https://github.com/${repo}/pull/43`],
  ]);
  expect(rows[0]?.text).toContain("aaaaaaaa");
  expect(rows[0]?.text).toContain("21 Dec, 09:00 UTC");
  expect(rows[1]?.text).toContain(`${repo}: the merge facts give no single pull request number`);
});

test("the merges panel names each repository the merges were read from", () => {
  const experiment = fixture();
  experiment.merged_pulls.repositories = [repo, "fixture-org/linux-proofs"];
  expect(page(experiment).mergesNotes).toContain(`Read from ${repo}; fixture-org/linux-proofs.`);
});

test("the role drill-down opens the Timeline for this experiment over the read's window", () => {
  const experiment = fixture();
  experiment.experiment = "wren-one";
  experiment.window = { from: "2026-12-20T10:35:00.123Z", to: "2026-12-22T11:50:00.456Z" };
  const view = show(experiment);
  try {
    for (const button of view.container.querySelectorAll("tbody th button"))
      fireEvent.click(button);
    const destinations = view
      .getAllByRole("link")
      .map((link) => new URL(link.getAttribute("href") ?? "", location.href))
      .filter(({ pathname }) => pathname === "/timeline");
    expect(destinations.length).toBeGreaterThan(0);
    for (const { searchParams } of destinations) {
      expect(searchParams.getAll("experiment")).toEqual(["wren-one"]);
      expect(searchParams.has("root")).toBe(false);
      expect(searchParams.get("from")).toBe("2026-12-20T10:35:00.123Z");
      expect(searchParams.get("to")).toBe("2026-12-22T11:50:00.456Z");
    }
  } finally {
    view.unmount();
  }
});

test("the roles table shows each role's sessions, work, waiting and cost, and each top session's work, cost and tool time", () => {
  const experiment = fixture();
  const [prover] = experiment.roles;
  if (!prover) throw new Error("The fixture has no role.");
  prover.top = [
    session("s-1", hour, 0.2),
    { ...session("s-2", 0.5 * hour, 0.004), issue_key: null },
  ];
  prover.top[0]?.tools.push(
    { class: "lake", ms: 1_200_000, work_ms: null, starts: 3 },
    { class: "git", ms: 30_000, work_ms: null, starts: 9 },
    { class: "curl", ms: 6_000, work_ms: null, starts: 1 }
  );
  const rows = roleRows(experiment);
  expect(rows).toEqual([
    {
      Role: "prover",
      Sessions: "4",
      Work: "22.5 h",
      Waiting: "0.5 h",
      "Time by state": "",
      Cost: "$48",
      "Most tool time": "",
    },
    {
      Role: "WREN-1\ns-1",
      Work: "1 h",
      Waiting: "",
      Cost: "$0.20",
      "Most tool time": "lake 0.3 h, bash 0.2 h, git <0.1 h",
    },
    {
      Role: "No issue\ns-2",
      Work: "0.5 h",
      Waiting: "",
      Cost: "<$0.01",
      "Most tool time": "bash 0.2 h",
    },
  ]);
});

test("sub-dollar costs retain their precision in the summary, roles, sessions and outside costs", () => {
  const experiment = fixture();
  const [prover] = experiment.roles;
  const top = prover?.top[0];
  if (!prover || !top) throw new Error("The fixture has no role with a session.");
  experiment.cost.usd = 0.4;
  experiment.per_proof.points.usd = 0.2;
  prover.usd = 0.004;
  top.usd = 0;
  experiment.others.usd = 0.4;
  const rows = roleRows(experiment);
  const { figures } = page(experiment);
  const view = show(experiment);
  const tools = linesOf(
    view.container.querySelector("[aria-labelledby='experiment-tools']") as Element
  );
  view.unmount();
  expect(figures.get("Model cost")?.value).toBe("$0.40");
  expect(figures.get("Cost per point theorem")?.value).toBe("$0.20");
  expect(rows.find(({ Role }) => Role === "prover")?.Cost).toBe("<$0.01");
  expect(rows.find(({ Role }) => Role?.endsWith("\ns-1"))?.Cost).toBe("$0");
  expect(tools).toContain("cost $0.40 in the window");
  experiment.cost.usd = 17;
  experiment.per_proof.points.usd = 6;
  const whole = page(experiment).figures;
  expect(whole.get("Model cost")?.value).toBe("$17");
  expect(whole.get("Cost per point theorem")?.value).toBe("$6");
});

test("a role's time bar names each unknown part with its reason, once for a reason the parts share", () => {
  const reason = "fixture cause: the classified rows of box-3 were refused";
  const experiment = fixture();
  const [prover] = experiment.roles;
  if (!prover) throw new Error("The fixture has no role.");
  Object.assign(prover, split({}, reason));
  prover.top = [];
  const [row] = roleRows(experiment);
  expect(row?.["Time by state"]).toBe(
    `Unknown\nWork, Waiting, Stalled, Interrupted, Outside its records, Gaps, Unknown unknown: ${reason}.`
  );
});

test("the tool table lists each class's hours and started calls, each role's own time from the role's list, and sums the classes past twelve", () => {
  const experiment = fixture();
  const classes = Array.from({ length: 14 }, (_, index) => ({
    class: `tool-${String(index).padStart(2, "0")}`,
    ms: (20 - index) * 360_000,
    work_ms: null,
    starts: index + 1,
  }));
  experiment.total.tools = classes.toReversed();
  const [prover] = experiment.roles;
  if (!prover) throw new Error("The fixture has no role.");
  prover.tools = classes.slice(0, 2);
  const planner = {
    ...prover,
    role: "planner",
    top: [],
    tools: [classes[0] ?? classes[1]].flatMap((tool) => (tool ? [tool] : [])),
    tools_unknown: "fixture cause: the calls of planner session p-1 were not read",
  };
  experiment.roles.push(planner);
  const view = show(experiment);
  const section = view.container.querySelector("[aria-labelledby='experiment-tools']") as Element;
  const rows = [...section.querySelectorAll("tbody tr")].map((row) =>
    [...row.querySelectorAll("td")].map((cell) => cell.textContent)
  );
  const text = linesOf(section);
  view.unmount();
  expect(rows.slice(0, 2)).toEqual([
    ["tool-00", "2 h", "1", "2 h", "2 h"],
    ["tool-01", "1.9 h", "2", "1.9 h", "Unknown"],
  ]);
  expect(rows[2]).toEqual(["tool-02", "1.8 h", "3", "0 h", "Unknown"]);
  expect(rows.at(-1)).toEqual(["2 other kinds", "1.5 h", "27", "0 h", "Unknown"]);
  expect(rows).toHaveLength(13);
  expect(text).toContain(
    "The planner column misses some calls: fixture cause: the calls of planner session p-1 were not read."
  );
});

test("a tool list that misses some calls shows its reason beside the known hours, and an empty one shows unknown with it", () => {
  const reason = "fixture cause: the calls archive is missing an import for box-4";
  const shown = (tools: ExperimentItem["total"]["tools"]) => {
    const experiment = fixture();
    experiment.total.tools = tools;
    experiment.total.tools_unknown = reason;
    const view = show(experiment);
    const section = view.container.querySelector("[aria-labelledby='experiment-tools']");
    const text = section ? linesOf(section) : "";
    const table = section?.querySelector("table") !== null;
    view.unmount();
    return { text, table };
  };
  const partial = shown(fixture().total.tools);
  expect(partial.table).toBe(true);
  expect(partial.text).toContain(`${reason}.`);
  expect(partial.text).not.toContain(`Unknown: ${reason}`);
  const none = shown([]);
  expect(none.table).toBe(false);
  expect(none.text).toContain(`Unknown: ${reason}.`);
});

test("a top session's and the other sessions' tool lists that miss some calls each show their own reason beside their known tool time", () => {
  const causes = {
    session: "fixture cause: the calls of session s-1 after the cut are not read",
    others: "fixture cause: the calls of box-1 after the cut are not read",
  };
  const experiment = fixture();
  const top = experiment.roles[0]?.top[0];
  if (!top) throw new Error("The fixture has no top session.");
  top.tools_unknown = causes.session;
  experiment.others.tools_unknown = causes.others;
  const sessionTools = roleRows(experiment).find(({ Role }) => Role?.endsWith("\ns-1"))?.[
    "Most tool time"
  ];
  const view = show(experiment);
  const tools =
    view.container.querySelector("[aria-labelledby='experiment-tools']")?.textContent ?? "";
  view.unmount();
  expect(sessionTools).toContain("bash 0.2 h");
  expect(sessionTools).toContain(`${causes.session}.`);
  expect(sessionTools).not.toContain(causes.others);
  expect(tools).toContain("Their most tool time: bash <0.1 h.");
  expect(tools).toContain(`${causes.others}.`);
  expect(tools).not.toContain(causes.session);
});

test("the sessions of the project's other issues show their hosts, count, cost and most tool time", () => {
  const view = show(fixture());
  const section = view.container.querySelector("[aria-labelledby='experiment-tools']");
  const text = section?.textContent ?? "";
  view.unmount();
  expect(text).toContain("2 other sessions on box-1 cost $6 in the window");
  expect(text).toContain("Their most tool time: bash <0.1 h.");
});

test("the notes of the answer are listed under how these numbers are made", () => {
  const shown = besides(fixture());
  expect(shown.get("section How these numbers are made")).toBe(
    "The grades of this experiment are unknown: its grader did not run."
  );
});

type Served = { asked: URL[]; compared: URL[]; [Symbol.dispose](): void };

/**
 * Answers every fetch of the page with `answer`, and keeps each address it asked. The comparison
 * panel asks for its own comparison as the page loads; those addresses are kept apart in
 * `compared`, and `compare.test.tsx` holds what the panel asks for and shows.
 */
function serve(answer: (url: URL) => Response | Promise<Response>): Served {
  const asked: URL[] = [];
  const compared: URL[] = [];
  const spy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        const url = new URL(String(input), location.href);
        if (url.pathname === comparisonPath) {
          compared.push(url);
          return problem(400, "BAD_REQUEST", "fixture: no comparison in this test");
        }
        asked.push(url);
        return answer(url);
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  return { asked, compared, [Symbol.dispose]: () => spy.mockRestore() };
}

const problem = (status: number, code: string, detail: string, retryAfter?: string) =>
  Response.json(
    { type: "about:blank", title: "Refused", status, detail, code, error: detail },
    {
      status,
      headers: {
        "Content-Type": "application/problem+json",
        ...(retryAfter === undefined ? {} : { "Retry-After": retryAfter }),
      },
    }
  );

function showSurface(
  selection: Selection,
  setSelection: (selection: Selection) => void = () => {},
  onWindowRead: (read: { window: { from: string; to: string } }) => void = () => {}
) {
  return render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(ExperimentPanels, {
        selection,
        setSelection,
        onWindowRead,
        queryParameters: new URLSearchParams(),
        setQueryParameters: () => {},
        ask: () => {},
      })
    )
  );
}

function showChooser(
  project: string,
  listWindow: Selection["window"],
  choose: (scope: Scope) => void = () => {}
) {
  return render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(ExperimentList, { project, listWindow, choose })
    )
  );
}

const asking = (url: URL) => ({ path: url.pathname, query: [...url.searchParams] });
const summaryOf = (root: Element) => root.querySelector("section[aria-label='Summary']");

test("an experiment ID is read from the v2 item route with the exact window, and the window the answer admits goes to the shell, not into the panels again", async () => {
  const asked = { from: "2026-12-21T19:09:00.123Z", to: "2026-12-22T01:09:00.456Z" };
  const admitted = { from: "2026-12-21T19:19:00.123456789Z", to: "2026-12-22T01:09:00.456Z" };
  // The fixture's grader counts end before the admitted window, so this answer sends them unknown.
  const answer = { ...fixture({ proofs: "unknown" }), window: admitted };
  using served = serve(() => Response.json(answer));
  const read: { from: string; to: string }[] = [];
  const view = showSurface(
    { scope: { kind: "experiments", ids: [experimentId] }, window: asked },
    undefined,
    ({ window }) => read.push(window)
  );
  await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
  const summary = summaryOf(view.container)?.textContent ?? "";
  view.unmount();
  expect(served.asked.map(asking)).toEqual([
    {
      path: "/api/v2/activity/experiments/wren-one",
      query: [
        ["from", "2026-12-21T19:09:00.123Z"],
        ["to", "2026-12-22T01:09:00.456Z"],
      ],
    },
  ]);
  expect(summary).not.toContain("19:19");
  expect(read).toEqual([admitted]);
});

// Fails if the drill-down sends the Timeline a scope it cannot read, such as a label scope.
test("the role drill-down of a label scope opens the Timeline by the experiment ID over the shell's window", async () => {
  using served = serve(() => Response.json(fixture()));
  const view = showSurface({ scope: { kind: "label", project, label }, window: { hours: 168 } });
  await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/projects/WREN/activity/experiments/experiment%3Awren-one",
  ]);
  for (const button of view.container.querySelectorAll("tbody th button")) fireEvent.click(button);
  const destinations = [...view.container.querySelectorAll("a")]
    .map((link) => new URL(link.getAttribute("href") ?? "", location.href))
    .filter(({ pathname }) => pathname === "/timeline");
  view.unmount();
  expect(destinations.length).toBeGreaterThan(0);
  for (const { searchParams } of destinations) {
    expect([...searchParams].sort()).toEqual([
      ["experiment", experimentId],
      ["hours", "168"],
    ]);
  }
});

const labelRef = `${project}/${label}`;
const shorter = { from: "2026-12-21T00:00:00.000Z", to: answerWindow.to };

test.each([
  {
    change: "another experiment",
    next: {
      scope: { kind: "experiments", ids: ["wren-two"] },
      window: answerWindow,
    } satisfies Selection,
    answer: () => ({ ...fixture(), experiment: "wren-two", label: null }),
    asked: {
      experiment: "wren-two",
      from: answerWindow.from,
      to: answerWindow.to,
      compare_from: "2026-12-13T00:00:00.000Z",
      compare_to: answerWindow.from,
    },
  },
  {
    change: "another window",
    next: { scope: { kind: "label", project, label }, window: shorter } satisfies Selection,
    answer: () => ({ ...fixture(), window: shorter }),
    asked: {
      experiment: labelRef,
      from: shorter.from,
      to: shorter.to,
      compare_from: "2026-12-15T00:00:00.000Z",
      compare_to: shorter.from,
    },
  },
])(
  "the comparison starts over for $change when the new answer is cached",
  async ({ next, answer, asked }) => {
    using served = serve(() => Response.json(fixture()));
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(experimentItemQuery(next).queryKey, experimentItemSchema.parse(answer()));
    const panels = (selection: Selection) =>
      createElement(
        QueryClientProvider,
        { client },
        createElement(ExperimentPanels, {
          selection,
          setSelection: () => {},
          onWindowRead: () => {},
          queryParameters: new URLSearchParams(),
          setQueryParameters: () => {},
          ask: () => {},
        })
      );
    const view = render(panels({ scope: { kind: "label", project, label }, window: answerWindow }));
    const page = within(view.container);
    await waitFor(() => expect(served.compared).toHaveLength(1));
    fireEvent.change(page.getByLabelText(/Compared experiment/), {
      target: { value: "WREN/experiment:wren-nine" },
    });
    fireEvent.click(page.getByRole("button", { name: "Compare" }));
    await waitFor(() => expect(served.compared).toHaveLength(2));
    view.rerender(panels(next));
    try {
      await waitFor(() =>
        expect(Object.fromEntries(served.compared.at(-1)?.searchParams ?? [])).toEqual(asked)
      );
      expect(page.getByLabelText<HTMLInputElement>(/Compared experiment/).value).toBe("");
      expect(served.asked.map(({ pathname }) => pathname)).toEqual([
        "/api/v2/projects/WREN/activity/experiments/experiment%3Awren-one",
      ]);
    } finally {
      view.unmount();
    }
  }
);

test("a project's label is read from the v2 label route, and a rolling window is sent as exact bounds ending at the clock", async () => {
  const clock = spyOn(Date, "now").mockReturnValue(Date.parse("2026-12-27T09:09:00.123Z"));
  try {
    using served = serve(() => Response.json(fixture()));
    const view = showSurface({ scope: { kind: "label", project, label }, window: { hours: 24 } });
    await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
    view.unmount();
    expect(served.asked.map(asking)).toEqual([
      {
        path: "/api/v2/projects/WREN/activity/experiments/experiment%3Awren-one",
        query: [
          ["from", "2026-12-26T09:09:00.123Z"],
          ["to", "2026-12-27T09:09:00.123Z"],
        ],
      },
    ]);
  } finally {
    clock.mockRestore();
  }
});

test("a v2 read refused with 503 WARMING waits the time the server names, shows the server's words meanwhile, then shows the answer", async () => {
  const detail = "fixture cause: the service is reading its data set into memory";
  using served = serve(() =>
    served.asked.length === 1 ? problem(503, "WARMING", detail, "1") : Response.json(fixture())
  );
  const notices: (string | null)[] = [];
  const stop = subscribeWarming(() => notices.push(warmingNotice()));
  try {
    const view = showSurface({ scope: { kind: "label", project, label }, window: { hours: 24 } });
    await waitFor(() => expect(summaryOf(view.container)).not.toBeNull(), { timeout: 4_000 });
    view.unmount();
  } finally {
    stop();
  }
  expect(served.asked).toHaveLength(2);
  expect(notices).toEqual([detail, null]);
});

test("an experiment with no membership row answers 404, and the page shows the server's words and no figure", async () => {
  const detail = "No session of the data set has the experiment wren-none.";
  using served = serve(() => problem(404, "NOT_FOUND", detail));
  const view = showSurface({
    scope: { kind: "experiments", ids: ["wren-none"] },
    window: { hours: 24 },
  });
  await waitFor(() =>
    expect(within(view.container).getByRole("alert").textContent).toContain(detail)
  );
  const summary = summaryOf(view.container);
  view.unmount();
  expect(summary).toBeNull();
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/activity/experiments/wren-none",
  ]);
});

test("a scope that selects no experiment shows and reads nothing, and a set of experiments offers each one alone", async () => {
  using served = serve(() => Response.json(fixture()));
  const chosen: Selection[] = [];
  const window = { from: "2026-12-21T00:00:00.000Z", to: "2026-12-22T00:00:00.000Z" };
  const all = showSurface({ scope: { kind: "all" }, window });
  const allText = all.container.textContent ?? "";
  all.unmount();
  const set = showSurface(
    { scope: { kind: "experiments", ids: ["wren-one", "wren-two"] }, window },
    (next) => chosen.push(next)
  );
  for (const button of set.container.querySelectorAll("li button")) fireEvent.click(button);
  set.unmount();
  // React runs the surface's effects, and so any read it starts, before act returns: a scope
  // that reads one experiment is already in `asked` here.
  await act(async () => {});
  expect(served.asked).toEqual([]);
  expect(allText).toBe("");
  expect(chosen).toEqual([
    { scope: { kind: "experiments", ids: ["wren-one"] }, window },
    { scope: { kind: "experiments", ids: ["wren-two"] }, window },
  ]);
});

type CollectionItem = { label: string; sessions: number | null; sessions_unknown: string | null };

const items = (length: number) =>
  Array.from({ length }, (_, index) => ({
    label: `experiment:wren-${String(index + 1).padStart(3, "0")}`,
    sessions: 300 - index,
    sessions_unknown: null,
  }));

/** The collection answer of `list` at each page the page asks for, as the schema accepts it. */
function collection(
  list: () => CollectionItem[],
  window: { from: string; to: string },
  totalUnknown: {
    reason: "unverified_candidate" | "membership_refused";
    detail: string;
  } | null = null
) {
  return (url: URL) => {
    const limit = Number(url.searchParams.get("limit"));
    const offset = Number(url.searchParams.get("offset"));
    const rows = list();
    return Response.json(
      experimentCollectionSchema.parse({
        items: rows.slice(offset, offset + limit).map((item) => ({
          ...item,
          experiment: item.label.slice("experiment:".length),
        })),
        total: totalUnknown === null ? rows.length : null,
        total_unknown: totalUnknown,
        limit,
        offset,
        window,
      })
    );
  };
}

const labelsOf = (root: Element) =>
  [...root.querySelectorAll("li button")].map((button) => button.textContent ?? "");

test("the chooser reads a project's v2 collection, reaches every label one page at a time, and opens one as the project's label", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const list = items(120);
  using served = serve(collection(() => list, window));
  const chosen: Scope[] = [];
  const view = showChooser(project, window, (scope) => chosen.push(scope));
  const pages: string[][] = [];
  await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
  pages.push(labelsOf(view.container));
  for (const length of [50, 20]) {
    fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(labelsOf(view.container)[0]).not.toBe(pages.at(-1)?.[0]));
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(length));
    pages.push(labelsOf(view.container));
  }
  const next = within(view.container).getByRole("button", { name: "Next" });
  const range = next.previousElementSibling?.textContent;
  fireEvent.click(within(view.container).getByRole("button", { name: "experiment:wren-117" }));
  view.unmount();
  expect({
    pages: pages.map((labels) => labels.length),
    union: pages.flat(),
    asked: served.asked.map(asking),
    lastNext: next.hasAttribute("disabled"),
    range,
    chosen,
  }).toEqual({
    pages: [50, 50, 20],
    union: list.map((item) => item.label),
    asked: ["0", "50", "100"].map((offset) => ({
      path: "/api/v2/projects/WREN/activity/experiments",
      query: [
        ["from", window.from],
        ["to", window.to],
        ["limit", "50"],
        ["offset", offset],
      ],
    })),
    lastNext: true,
    range: "101–120 of 120",
    chosen: [{ kind: "label", project, label: "experiment:wren-117" }],
  });
});

test("paging after a rolling first page keeps the exact window that the first answer gives", async () => {
  const window = { from: "2026-12-26T09:09:00.123Z", to: "2026-12-27T09:09:00.123Z" };
  const clock = spyOn(Date, "now").mockReturnValue(Date.parse("2026-12-27T09:10:00.000Z"));
  try {
    using served = serve(collection(() => items(60), window));
    const view = showChooser(project, { hours: 24 });
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(10));
    fireEvent.click(within(view.container).getByRole("button", { name: "Previous" }));
    await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
    const text = view.container.textContent ?? "";
    view.unmount();
    expect(
      served.asked.map(({ searchParams }) => [
        searchParams.get("from"),
        searchParams.get("to"),
        searchParams.get("offset"),
      ])
    ).toEqual([
      ["2026-12-26T09:10:00.000Z", "2026-12-27T09:10:00.000Z", "0"],
      [window.from, window.to, "50"],
      [window.from, window.to, "0"],
    ]);
    expect(text).toContain("26 Dec, 09:09:00.123 to 27 Dec, 09:09:00.123 UTC");
  } finally {
    clock.mockRestore();
  }
});

test("a list whose total is unknown shows the server's detail and no count, and pages on while a page is full", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const detail = "experiment:wren-pending is linked to the project and not verified.";
  using served = serve(
    collection(() => items(60), window, { reason: "unverified_candidate", detail })
  );
  const view = showChooser(project, window);
  await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
  const range = () =>
    within(view.container).getByRole("button", { name: "Next" }).previousElementSibling
      ?.textContent;
  const first = { text: view.container.textContent ?? "", range: range() };
  fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
  await waitFor(() => expect(labelsOf(view.container)).toHaveLength(10));
  const last = {
    range: range(),
    next: within(view.container).getByRole("button", { name: "Next" }).hasAttribute("disabled"),
  };
  view.unmount();
  expect(first.text).toContain(`How many experiments the list holds is unknown: ${detail}`);
  expect(first.text).not.toMatch(standalone(0));
  expect(first.text).not.toMatch(standalone(60));
  expect({ first: first.range, last }).toEqual({
    first: "1–50",
    last: { range: "51–60", next: true },
  });
  expect(served.asked.map(({ searchParams }) => searchParams.get("offset"))).toEqual(["0", "50"]);
});

test("a list that the membership read refused shows the server's detail, not an empty list", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const detail = "fixture cause: the membership replica refused the read";
  using served = serve(collection(() => [], window, { reason: "membership_refused", detail }));
  const view = showChooser(project, window);
  await waitFor(() => expect(view.container.textContent).toContain(detail));
  const text = view.container.textContent ?? "";
  view.unmount();
  expect(text).toContain("This page lists no experiment.");
  expect(text).not.toContain("No experiment has sessions");
  expect(text).not.toMatch(standalone(0));
  expect(served.asked).toHaveLength(1);
});

test("a label whose session count is unknown shows its reason beside it, and a known count shows no reason", async () => {
  const reason = "fixture cause: the members of wren-alder were read in part";
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  using served = serve(
    collection(
      () => [
        { label: "experiment:wren-alder", sessions: null, sessions_unknown: reason },
        { label: "experiment:wren-birch", sessions: 1, sessions_unknown: null },
      ],
      window
    )
  );
  const view = showChooser(project, window);
  await waitFor(() => expect(view.container.querySelectorAll("li")).toHaveLength(2));
  const rows = [...view.container.querySelectorAll("li")].map(linesOf);
  view.unmount();
  expect(rows).toEqual([
    `experiment:wren-alder\nSessions unknown: ${reason}.`,
    "experiment:wren-birch\n1 session",
  ]);
  expect(served.asked).toHaveLength(1);
});

test("a list page past the end of a list that shrank says how many the list holds now and keeps the way back", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  let list = items(60);
  using served = serve(collection(() => list, window));
  const view = showChooser(project, window);
  await waitFor(() => expect(labelsOf(view.container)).toHaveLength(50));
  list = list.slice(0, 41);
  fireEvent.click(within(view.container).getByRole("button", { name: "Next" }));
  await waitFor(() => expect(view.container.textContent).toMatch(/\b41\b/));
  const shown = {
    labels: labelsOf(view.container),
    back: within(view.container).getByRole("button", { name: "Previous" }).hasAttribute("disabled"),
  };
  view.unmount();
  expect(shown).toEqual({ labels: [], back: false });
  expect(served.asked).toHaveLength(2);
});

test("a list refused at a bound shows the server's words", async () => {
  const detail = "to must be at most 7 days after from: the window is 7 days or less";
  using served = serve(() => problem(400, "INVALID_QUERY", detail));
  const view = showChooser(project, {
    from: "2026-12-01T00:00:00.000Z",
    to: "2026-12-09T00:00:00.000Z",
  });
  await waitFor(() =>
    expect(within(view.container).getByRole("alert").textContent).toContain(detail)
  );
  view.unmount();
  expect(served.asked).toHaveLength(1);
});

const caller = { "Tailscale-User-Login": "operator@example.com" };

/** The page's reads answered by the server's own routes over `model`. */
function serveModel(model: Model) {
  const handle = createHandler(routes({ model } as unknown as SurfaceDependencies));
  return serve((url) => handle(new Request(url, { headers: caller })));
}

/** The experiment ID with the most sessions in the server's fixture model, as its rows name it. */
function launched(model: Model) {
  const most = model.db
    .query<{ id: string }, []>(
      `SELECT experiment_id AS id FROM experiment_memberships WHERE instr(experiment_id, '/') = 0
       GROUP BY experiment_id ORDER BY count(*) DESC, experiment_id LIMIT 1`
    )
    .get();
  if (most === null) throw new Error("The fixture model launches no experiment.");
  return most.id;
}

const iso = (ms: number) => new Date(ms).toISOString();

test("the page shows each summary figure of the server's own v2 answer, and each unknown one with the server's reason, also for a window the server does not cover", async () => {
  using model = provedExperimentModel();
  const id = launched(model);
  using served = serveModel(model);
  /** Each summary figure as the page shows it beside the number and reason the answer sends. */
  const compared = async (window: { from: string; to: string }) => {
    const answer = experimentItemSchema.parse(
      await (
        await fetch(`/api/v2/activity/experiments/${id}?${new URLSearchParams(window)}`)
      ).json()
    );
    const view = showSurface({ scope: { kind: "experiments", ids: [id] }, window });
    await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
    const figures = new Map(
      [...(summaryOf(view.container)?.querySelectorAll("dt") ?? [])].map((dt) => [
        dt.textContent ?? "",
        {
          value: dt.nextElementSibling?.textContent,
          detail: dt.nextElementSibling?.nextElementSibling?.textContent ?? "",
          text: dt.parentElement?.textContent ?? "",
        },
      ])
    );
    view.unmount();
    const workReason = answer.total.parts_unknown.find(({ part }) => part === "work")?.reason;
    const { sessions } = answer.total;
    return {
      sessions,
      sessionsShown:
        sessions === null
          ? (figures.get("Agent work")?.text.includes(answer.total.sessions_unknown ?? "–") ??
            false)
          : (figures.get("Agent work")?.detail.startsWith(`${sessions} sessions;`) ?? false),
      figures: [
        ["Agent work", answer.total.parts.work, workReason],
        ["Model cost", answer.cost.usd, answer.cost.usd_unknown],
        ...(["points", "functions"] as const).flatMap((kind) => {
          const name = kind === "points" ? "point theorem" : "proved function";
          const per = answer.per_proof[kind];
          return [
            [`Work per ${name}`, per.work_ms, per.work_ms_reason],
            [`Cost per ${name}`, per.usd, per.usd_reason],
            [
              kind === "points" ? "Point theorems added" : "Proved functions added",
              answer.proofs[kind].added,
              answer.proofs[kind].reason,
            ],
          ];
        }),
      ].map(([name, value, reason]) => {
        const shown = figures.get(String(name));
        return {
          name,
          known: value !== null,
          unknownShown: shown?.value === "Unknown",
          reasonShown: value === null && typeof reason === "string" && shown?.text.includes(reason),
        };
      }),
    };
  };
  const covered = await compared({ from: iso(day.from), to: iso(day.to) });
  const outside = await compared({
    from: "2026-12-28T00:00:00.000Z",
    to: "2026-12-29T00:00:00.000Z",
  });
  expect(covered.sessions).toBeGreaterThan(1);
  expect(covered.sessionsShown).toBe(true);
  for (const figure of covered.figures)
    expect(figure).toEqual({ ...figure, unknownShown: !figure.known, reasonShown: !figure.known });
  expect(outside.sessions).toBeNull();
  expect(outside.sessionsShown).toBe(true);
  for (const figure of outside.figures)
    expect(figure).toEqual({
      name: figure.name,
      known: false,
      unknownShown: true,
      reasonShown: true,
    });
  expect(new Set(served.asked.map(({ pathname }) => pathname))).toEqual(
    new Set([`/api/v2/activity/experiments/${id}`])
  );
});

test("the server's own collection for a window it does not cover shows its detail and no count", async () => {
  using model = experimentModel();
  model.db.run(
    "INSERT INTO issues (issue_key, project, title, status) VALUES ('WREN-1', 'WREN', 'An issue', 'todo')"
  );
  using served = serveModel(model);
  const outside = { from: "2026-12-28T00:00:00.000Z", to: "2026-12-29T00:00:00.000Z" };
  const answer = experimentCollectionSchema.parse(
    await (
      await fetch(`/api/v2/projects/WREN/activity/experiments?${new URLSearchParams(outside)}`)
    ).json()
  );
  expect(answer.total_unknown?.reason).toBe("window_not_covered");
  const view = showChooser(project, outside);
  await waitFor(() =>
    expect(view.container.textContent).toContain(answer.total_unknown?.detail ?? "–")
  );
  const text = view.container.textContent ?? "";
  view.unmount();
  expect(text).not.toMatch(standalone(0));
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/projects/WREN/activity/experiments",
    "/api/v2/projects/WREN/activity/experiments",
  ]);
});

test("the server's own 404 for an experiment with no membership row reaches the page in the server's words", async () => {
  using model = experimentModel();
  using served = serveModel(model);
  const window = { from: iso(day.from), to: iso(day.to) };
  const view = showSurface({ scope: { kind: "experiments", ids: ["wren-none"] }, window });
  await waitFor(() =>
    expect(within(view.container).getByRole("alert").textContent).toContain(
      "No session of the data set has the experiment wren-none."
    )
  );
  view.unmount();
  expect(served.asked).toHaveLength(1);
});

/** The text a reader sees in `root`: none of a hidden element, nor of one for screen readers alone. */
function seen(root: Element) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const lines: string[] = [];
  while (walker.nextNode())
    if (!walker.currentNode.parentElement?.closest(".sr-only, [hidden]"))
      lines.push(walker.currentNode.textContent ?? "");
  return lines.join("\n");
}

const notProved =
  "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out";
const theDay = { from: iso(day.from), to: iso(day.to) };

/** The server's fixture model with the project ACME, which has one issue. */
function acmeModel() {
  const model = experimentModel();
  model.db.run(
    "INSERT INTO issues (issue_key, project, title, status) VALUES ('ACME-1', 'ACME', 'An issue', 'todo')"
  );
  return model;
}

/**
 * ACME labels no experiment, and the one session of exp-c, launched on box-1, ended an hour
 * before the day: the day holds no session of exp-c, nor of any experiment of ACME.
 */
function emptyDay() {
  const model = acmeModel();
  const ended = [day.from - 2 * hour, day.from - hour];
  model.db.run(
    `INSERT INTO experiment_memberships VALUES ('exp-c', 'box-1', 'earlier', NULL, 'prover', ?, ?, '["experiment_path"]')`,
    ended
  );
  model.db.run("INSERT INTO session_spans VALUES ('box-1', 'earlier', ?, ?)", ended);
  return model;
}

/**
 * ACME labels each experiment the model launches, on the same sessions, through a tie of ACME-1:
 * forest-exp-a has four sessions in the day and exp-b one.
 */
function labelledDay() {
  const model = acmeModel();
  model.db.run(
    `INSERT INTO experiment_memberships
       (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'ACME/experiment:' || experiment_id, host, session_id, title, role, started_at,
       ended_at, '["issue_label"]'
     FROM experiment_memberships WHERE instr(experiment_id, '/') = 0`
  );
  model.db.run(
    `INSERT INTO experiment_label_ties
     SELECT experiment_id, 'ACME-1', host, session_id, role, started_at, ended_at
     FROM experiment_memberships WHERE evidence = '["issue_label"]'`
  );
  model.db.run("UPDATE generation SET experiment_label_ties_generation_id = id");
  return model;
}

/** The day's item page of `scope`: its sessions figure, the figure's notes and the whole page. */
async function itemShown(scope: Selection["scope"]) {
  const view = showSurface({ scope, window: theDay });
  await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
  const work = [...(summaryOf(view.container)?.querySelectorAll("dt") ?? [])].find(
    (dt) => dt.textContent === "Agent work"
  );
  const sessions = work?.nextElementSibling?.nextElementSibling;
  const shown = {
    sessions: sessions ? seen(sessions) : "",
    figure: work?.parentElement ? seen(work.parentElement) : "",
    page: seen(view.container),
  };
  view.unmount();
  return shown;
}

/** The day's chooser of ACME: its rows and the whole page. */
async function chooserShown() {
  const view = showChooser("ACME", theDay);
  await waitFor(() =>
    expect(view.container.querySelector("[aria-labelledby='experiment-choose']")).not.toBeNull()
  );
  const shown = {
    rows: [...view.container.querySelectorAll("li")].map(seen),
    page: seen(view.container),
  };
  view.unmount();
  return shown;
}

const counted = /\d sessions?\b/;
// A reason of the server may count the sessions it is about, so only a zero count is refused.
const none = /(?<![\w.,:-])0 sessions\b/;

test("while membership is not proved, an experiment with no session in the day shows its sessions unknown with the server's reason, and the chooser no count and no empty list", async () => {
  using model = emptyDay();
  using served = serveModel(model);
  const item = await itemShown({ kind: "experiments", ids: ["exp-c"] });
  const chooser = await chooserShown();
  expect(item.sessions).toBe("Sessions unknown; waiting unknown");
  expect(item.figure).toContain(`Sessions unknown, and how many are not measured: ${notProved}.`);
  expect(item.page).not.toMatch(none);
  expect(chooser.page).toContain(`How many experiments the list holds is unknown: ${notProved}.`);
  expect(chooser.page).toContain("This page lists no experiment.");
  expect(chooser.page).not.toContain("No experiment has sessions in this window");
  expect(chooser.page).not.toMatch(standalone(0));
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/activity/experiments/exp-c",
    "/api/v2/projects/ACME/activity/experiments",
  ]);
});

test("while membership is not proved, an experiment with sessions in the day shows its sessions unknown with the server's reason, and the chooser each label with no count", async () => {
  using model = labelledDay();
  using served = serveModel(model);
  const item = await itemShown({
    kind: "label",
    project: "ACME",
    label: "experiment:forest-exp-a",
  });
  const chooser = await chooserShown();
  expect(item.sessions).toBe("Sessions unknown; waiting unknown");
  expect(item.figure).toContain(`Sessions unknown, and how many are not measured: ${notProved}.`);
  expect(item.page).not.toMatch(none);
  expect(chooser.rows).toEqual([
    `experiment:exp-b\nSessions unknown: ${notProved}.`,
    `experiment:forest-exp-a\nSessions unknown: ${notProved}.`,
  ]);
  expect(chooser.page).toContain(`How many experiments the list holds is unknown: ${notProved}.`);
  expect(chooser.page).not.toMatch(counted);
  expect(chooser.page).not.toMatch(/\bof \d/);
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/projects/ACME/activity/experiments/experiment%3Aforest-exp-a",
    "/api/v2/projects/ACME/activity/experiments",
  ]);
});

test("membership proved, an experiment with no session in the day shows 0 sessions, and the chooser that no experiment has sessions in this window", async () => {
  using model = emptyDay();
  proveMembership(model);
  using served = serveModel(model);
  const answer = experimentItemSchema.parse(
    await (await fetch(`/api/v2/activity/experiments/exp-c?${new URLSearchParams(theDay)}`)).json()
  );
  const item = await itemShown({ kind: "experiments", ids: ["exp-c"] });
  const chooser = await chooserShown();
  const { sessions, sessions_unknown, unmeasured, hours, hours_unknown } = answer.total;
  // The page shows no hours of the total, so the answer is where they are not called unknown.
  expect({ sessions, sessions_unknown, unmeasured, hours, hours_unknown }).toEqual({
    sessions: 0,
    sessions_unknown: null,
    unmeasured: 0,
    hours: 0,
    hours_unknown: null,
  });
  expect(item.sessions).toBe("0 sessions; waiting unknown");
  expect(item.figure).not.toContain("Sessions unknown");
  expect(item.page).not.toContain(notProved);
  expect(chooser.page).toContain("No experiment has sessions in this window.");
  expect(chooser.page).not.toContain(notProved);
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/activity/experiments/exp-c",
    "/api/v2/activity/experiments/exp-c",
    "/api/v2/projects/ACME/activity/experiments",
  ]);
});

test("membership proved, a label with no tie in the day shows 0 sessions in its chooser row", async () => {
  using model = labelledDay();
  // ACME-1 labels exp-c on one session, whose tie ended an hour before the day.
  const ended = [day.from - 2 * hour, day.from - hour];
  model.db.run(
    "INSERT INTO experiment_label_ties VALUES ('ACME/experiment:exp-c', 'ACME-1', 'box-1', 'earlier', 'prover', ?, ?)",
    ended
  );
  model.db.run(
    `INSERT INTO experiment_memberships VALUES ('ACME/experiment:exp-c', 'box-1', 'earlier', NULL, 'prover', ?, ?, '["issue_label"]')`,
    ended
  );
  model.db.run("INSERT INTO session_spans VALUES ('box-1', 'earlier', ?, ?)", ended);
  proveMembership(model);
  using served = serveModel(model);
  const chooser = await chooserShown();
  expect(chooser.rows).toEqual([
    "experiment:forest-exp-a\n4 sessions",
    "experiment:exp-b\n1 session",
    "experiment:exp-c\n0 sessions",
  ]);
  expect(chooser.page).not.toContain("Sessions unknown");
  expect(served.asked).toHaveLength(1);
});

test("the record panel of the server's own v2 answer shows the record's one run, unknown with its own reason while no record is stored", async () => {
  using model = provedExperimentModel();
  const id = launched(model);
  using served = serveModel(model);
  const window = { from: iso(day.from), to: iso(day.to) };
  const answer = experimentItemSchema.parse(
    await (await fetch(`/api/v2/activity/experiments/${id}?${new URLSearchParams(window)}`)).json()
  );
  const view = showSurface({ scope: { kind: "experiments", ids: [id] }, window });
  await waitFor(() => expect(summaryOf(view.container)).not.toBeNull());
  const panel = view.container.querySelector("[aria-labelledby='experiment-record']");
  const shown = {
    heading: panel?.querySelector("h3")?.textContent ?? null,
    lines: [...(panel?.querySelectorAll("p") ?? [])].map((p) => p.textContent ?? ""),
    runs: panel?.querySelectorAll("section").length ?? null,
    tables: panel?.querySelectorAll("table").length ?? null,
  };
  view.unmount();
  const reason = answer.sources.record.reason;
  const record = answer.record;
  expect({
    readings: record?.readings,
    record: typeof record?.reason,
    source: typeof reason,
  }).toEqual({ readings: [], record: "string", source: "string" });
  expect(shown).toEqual({
    heading: "The experiment's own record",
    lines: [
      expect.stringContaining(`: ${reason}`),
      expect.stringContaining("writes this record"),
      `Unknown: ${record?.reason}.`,
    ],
    runs: 1,
    tables: 0,
  });
  expect(new Set(served.asked.map(({ pathname }) => pathname))).toEqual(
    new Set([`/api/v2/activity/experiments/${id}`])
  );
});

/** The record panel's headers, their markup, its reading rows, its lines and its text. */
function recordPanel(experiment: ExperimentItem) {
  const view = show(experiment);
  const panel = view.container.querySelector("[aria-labelledby='experiment-record']");
  const headers = [...(panel?.querySelectorAll("thead th") ?? [])];
  const shown = {
    headers: headers.map((th) => th.textContent ?? ""),
    markup: headers.map((th) => th.innerHTML),
    rows: [...(panel?.querySelectorAll("tbody tr") ?? [])].map((tr) =>
      [...tr.children].map((cell) => cell.textContent ?? "")
    ),
    runs: panel?.querySelectorAll("section").length ?? 0,
    lines: [...(panel?.querySelectorAll("p") ?? [])].map((p) => p.textContent ?? ""),
    text: panel?.textContent ?? "",
  };
  view.unmount();
  return shown;
}

test("while the answer sends no record, the record panel shows the record source's reason and no run", () => {
  const { runs, rows, lines } = recordPanel(fixture());
  expect({ runs, rows, first: lines[0] }).toEqual({
    runs: 0,
    rows: [],
    first: `The experiment's own record, age unknown: ${recordNotSent}.`,
  });
});

test("the record shows each reading as recorded, a 0 as 0 and a value it does not hold as absent", () => {
  const { headers, rows, text } = recordPanel(fixture({ record: "readings" }));
  // The time and the step, then one column for each metric of the shared cases, in their order.
  expect(headers.slice(2)).toEqual(recordMetricKeys);
  expect(headers).toHaveLength(2 + recordMetricKeys.length);
  // Neither reading holds the grader's function verdicts, so their five columns are absent.
  const noVerdicts = ["—", "—", "—", "—", "—"];
  expect(rows).toEqual([
    ["21 Dec, 09:00:00.000", "11", "0", "12", "—", "—", "—", "—", ...noVerdicts],
    ["21 Dec, 12:00:00.000", "17", "—", "—", "—", "31", "—", "480", ...noVerdicts],
  ]);
  expect(text).toContain(recordRunName);
  expect(text).toContain(recordRunId);
  expect(text).toContain(recordRepository);
});

test("a metric's column header can break after each dot of its name, so a narrow table wraps it", () => {
  const { markup } = recordPanel(fixture({ record: "readings" }));
  // Each shared case key, with a break opportunity right after each of its dots and nowhere else.
  expect(markup.slice(2)).toEqual(recordMetricKeys.map((key) => key.replaceAll(".", ".<wbr>")));
});

test("an unknown record that names its run shows its reason and the run, and no reading value", () => {
  const { rows, text } = recordPanel(fixture({ record: "unknown" }));
  expect(rows).toEqual([]);
  expect(text).toContain(recordNoReading);
  expect(text).toContain(recordRunId);
  expect(text.replaceAll(recordRunId, "").replaceAll(recordRunName, "")).not.toMatch(/\d/);
});

test("a record that names no run, such as one not read yet, shows only its experiment and its reason", () => {
  const reason = "the fixture's record is not read yet";
  const experiment = fixture({ record: "unknown" });
  if (experiment.record === null) throw new Error("The fixture sends no record.");
  Object.assign(experiment.record, { run_id: null, run_name: null, repository: null, reason });
  const view = show(experiment);
  const section = view.container.querySelector(
    `section[aria-label='Record of ${experiment.experiment}']`
  );
  const lines = [...(section?.querySelectorAll("p") ?? [])].map((p) => p.textContent ?? "");
  const heading = section?.querySelector("h4")?.textContent;
  view.unmount();
  expect(heading).toBe(experiment.experiment);
  expect(lines).toEqual([expect.stringContaining(reason)]);
});

/** The lines, the number of reading rows and columns, and the boxes of the record's run. */
function recordRun(experiment: ExperimentItem) {
  const view = show(experiment);
  const section = view.container.querySelector(
    `section[aria-label='Record of ${experiment.experiment}']`
  );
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
  const complete = recordRun(fixture({ record: "readings" }));
  expect(complete.lines.filter((line) => line.startsWith("Not complete"))).toEqual([]);
  const past = recordRun(fixture({ record: "partial" }));
  expect(past.rows).toBeGreaterThan(0);
  expect(past.rows).toBe(complete.rows);
  expect(past.lines.filter((line) => line.startsWith("Not complete"))).toEqual([
    `Not complete: ${recordPastRead}.`,
  ]);
  expect(past.text.indexOf("Not complete")).toBeLessThan(past.text.indexOf("Time (UTC)"));
  // With no reading, the record's reason says why alone, and nothing says "Not complete".
  const unknown = recordRun(fixture({ record: "unknown" }));
  expect(unknown.lines.filter((line) => line.startsWith("Not complete"))).toEqual([]);
  expect(unknown.lines).toContain(`Unknown: ${recordNoReading}.`);
});

test("the record's table scrolls sideways in its own box, under a line that says so while it does not fit", () => {
  const narrow = withBoxWidth(390, () => recordRun(fixture({ record: "readings" })));
  expect(narrow.boxClasses).toContain("overflow-x-auto");
  // The run's heading and lines wrap with the page; only the table scrolls.
  expect(narrow.sectionClasses).not.toContain("overflow-x-auto");
  expect(narrow.columns).toBe(2 + recordMetricKeys.length);
  expect(narrow.lines.filter((line) => line.includes("scrolls sideways"))).toEqual([
    `The table scrolls sideways: it has ${narrow.columns} columns.`,
  ]);
  expect(narrow.text.indexOf("scrolls sideways")).toBeLessThan(narrow.text.indexOf("Time (UTC)"));
  const wide = withBoxWidth(4000, () => recordRun(fixture({ record: "readings" })));
  expect(wide.lines.filter((line) => line.includes("scrolls sideways"))).toEqual([]);
});

/** A grade measure with one graded run, named for the measure, and no baseline. */
const measureWithRun = (measure: string) => ({
  measure,
  coverage: [],
  before: null,
  runs: [{ ...gradeRun, run_id: measure.length }],
  added: null,
  reason: "fixture cause: the baseline listing was refused",
});

test("each table on the page scrolls sideways in its own box, under a line that gives its columns while it does not fit", () => {
  // The fixture with a record and one graded run, so the page shows each of its kinds of table.
  const experiment = fixture({ record: "readings" });
  experiment.grades = { reason: null, measures: [measureWithRun("boot")] };
  const parsed = experimentItemSchema.parse(experiment);
  const shownAt = (width: number) =>
    withBoxWidth(width, () => {
      const view = show(parsed);
      const tables = [...view.container.querySelectorAll("table")].map((table) => {
        const head = [...table.querySelectorAll("thead tr")].at(-1);
        const cells = [...(head?.querySelectorAll("th, td") ?? [])] as HTMLTableCellElement[];
        const box = table.parentElement;
        return {
          heading: cells[0]?.textContent ?? "",
          columns: cells.reduce((sum, cell) => sum + cell.colSpan, 0),
          boxClasses: box?.className.split(" ") ?? [],
          lineAbove: box?.previousElementSibling?.textContent ?? null,
          region: [
            box?.getAttribute("role") ?? null,
            box?.getAttribute("aria-label") ?? null,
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
  // While it scrolls, each box is a region named for its table that the keyboard reaches. The
  // merges table's two columns fit the narrow box, so it does not scroll.
  expect(narrow.tables.map((table) => table.region)).toEqual([
    ["region", "Agents' time by role", "0"],
    ["region", "Table of tool time by kind of call", "0"],
    [null, null, null],
    ["region", `Readings of ${experiment.experiment}`, "0"],
    ["region", "boot: graded runs", "0"],
  ]);
  const scrolled = narrow.tables.filter((table) => table.region[0] !== null);
  for (const table of narrow.tables) expect(table.boxClasses).toContain("overflow-x-auto");
  for (const table of scrolled) expect(table.lineAbove).toBe(scrollLine(table.columns));
  // Only the tables' own boxes can scroll sideways; each that does has one line.
  expect(narrow.scrolling).toBe(narrow.tables.length);
  expect(narrow.lines).toBe(scrolled.length);
  const wide = shownAt(4000);
  expect(wide.lines).toBe(0);
  for (const table of wide.tables) expect(table.region).toEqual([null, null, null]);
});

test("each scrolling table's region has a name of its own, apart from every other region's and its section's, and each grade measure names its baseline and its graded runs", () => {
  const experiment = fixture({ record: "readings" });
  const withBaseline = (measure: string) => ({
    ...measureWithRun(measure),
    before: { ...gradeRun, run_id: 26, pushed_at: "2026-12-19T10:00:00.000Z" },
    reason: "fixture cause: the change is not counted",
  });
  experiment.grades = {
    reason: null,
    measures: [withBaseline("boot"), withBaseline("safety"), measureWithRun("liveness")],
  };
  const parsed = experimentItemSchema.parse(experiment);
  const regions = withBoxWidth(390, () => {
    const view = show(parsed);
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
          (row) => row.textContent?.match(/Run (\d+)/)?.[1]
        ),
      };
    });
    view.unmount();
    return found;
  });
  // The merges table's two columns fit the narrow box, so it is no region.
  const merges = regions.filter((region) => region.section === "Merged pull requests");
  expect(merges.map(({ role, name }) => [role, name])).toEqual([[null, null]]);
  regions.splice(regions.indexOf(merges[0] as (typeof regions)[number]), 1);
  // Roles, tools, the record, two grade baselines and three graded run tables.
  expect(regions).toHaveLength(8);
  for (const region of regions) {
    expect(region.role).toBe("region");
    expect(region.name?.trim()).toBeTruthy();
    expect(region.section?.trim()).toBeTruthy();
    expect(region.name?.toLowerCase()).not.toBe(region.section?.toLowerCase());
  }
  expect(new Set(regions.map((region) => region.name)).size).toBe(regions.length);
  // Each grade measure's tables are named for its measure: its baseline holds the run before the
  // window, and its graded runs the measure's own run.
  expect(
    regions
      .filter((region) => region.section === "Graded output")
      .map(({ name, runs }) => [name, runs])
  ).toEqual([
    ["boot: baseline", ["26"]],
    ["boot: graded runs", ["4"]],
    ["safety: baseline", ["26"]],
    ["safety: graded runs", ["6"]],
    ["liveness: graded runs", ["8"]],
  ]);
  // The word Baseline stands above each baseline table, apart from the graded runs.
  const view = show(parsed);
  const boot = within(view.container).getByRole("heading", { name: "boot" }).parentElement;
  const lines = boot ? linesOf(boot).split("\n") : [];
  view.unmount();
  expect(lines.indexOf("Baseline")).toBeGreaterThan(-1);
  expect(lines.indexOf("Baseline")).toBeLessThan(lines.indexOf("Run 26, attempt 2"));
  expect(lines.indexOf("Run 26, attempt 2")).toBeLessThan(lines.indexOf("Run 4, attempt 2"));
});

test("the record source's reason shows beside the record and the grader's counts it feeds only, with the time of its publication, also while it is recent", () => {
  const reason = "the fixture's MLflow read was refused";
  const experiment = fixture({ record: "readings" });
  experiment.sources.record = { ...experiment.sources.record, reason };
  const shown = besides(experiment);
  expect([...shown].filter(([, text]) => text.includes(reason)).map(([part]) => part)).toEqual([
    "figure Point theorems added",
    "figure Work per point theorem",
    "figure Cost per point theorem",
    "figure Proved functions added",
    "figure Work per proved function",
    "figure Cost per proved function",
    "section The experiment's own record",
  ]);
  const note = shown
    .get("section The experiment's own record")
    ?.split("\n")
    .find((line) => line.includes(reason));
  expect(note).toContain(`as of ${recordNewest.slice(8, 10)} Dec, ${recordNewest.slice(11, 16)}`);
});
