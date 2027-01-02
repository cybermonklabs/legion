import { expect, test } from "bun:test";
import type { PageOfIssueRow } from "@legion/contracts/dispatch-api-v2";
import { screen, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ActivityPage } from "../activity-shell/ActivityPage";
import { NO_EXPERIMENT_SCOPE } from "../activity-shell/activity-address";
import { shiftWindow } from "./ExperimentPage";
import {
  gradeChange,
  measureNote,
  measureWords,
  sideNames,
  verdictLine,
} from "./experiment-compare";
import { bandsOf, lostParts, moneyOf } from "./experiment-figures";
import { CONTRACT_CASES, contractAnswer, contractCase, requestQuery } from "./experiment-fixture";
import { costLine, deliveredLine, lineText, summaryLine, timeLostLine } from "./experiment-lines";
import {
  CHANGE_OUTSIDE,
  changeWindow,
  readExperiment,
  readExperimentList,
} from "./experiment-read";

const WORDS_THAT_MUST_NOT_APPEAR = [
  "coverage",
  "unknown",
  "classifier",
  "calibrat",
  "false alarm",
  "false-alarm",
  "held-out",
];

const WINDOW = "from=2027-01-01T00%3A00%3A00.000Z&to=2027-01-01T04%3A00%3A00.000Z";

function allWords(): string[] {
  const words: string[] = [];
  for (const name of CONTRACT_CASES) {
    if (name === "list") continue;
    const answer = contractAnswer(name);
    for (const side of answer.sides) {
      words.push(
        lineText(summaryLine(side.numbers)),
        lineText(deliveredLine(side.numbers, answer.cut)),
        lineText(costLine(side.numbers)),
        lineText(timeLostLine(side.numbers))
      );
    }
    if (answer.comparison !== null) {
      const names = sideNames(answer.comparison);
      words.push(lineText(verdictLine(answer.comparison)));
      for (const measure of answer.comparison.measures) {
        words.push(measureWords(measure.measure), measureNote(measure, names));
      }
    }
  }
  return words;
}

test("no line of any contract answer uses a word the page must not show", () => {
  for (const words of allWords()) {
    const lower = words.toLowerCase();
    for (const banned of WORDS_THAT_MUST_NOT_APPEAR) expect(lower).not.toContain(banned);
  }
});

test("a missing figure shows reason words, never 0", () => {
  for (const name of ["no-store", "not-covered"] as const) {
    const answer = contractAnswer(name);
    const side = answer.sides[0];
    if (side === undefined) throw new Error(`${name} has no side`);
    const lines = [
      lineText(deliveredLine(side.numbers, answer.cut)),
      lineText(costLine(side.numbers)),
      lineText(timeLostLine(side.numbers)),
    ].join(" | ");
    expect(lines).not.toMatch(/(^|[^\d,.])0( |$)/);
    expect(lines).not.toContain("$0");
  }
  const noStore = contractAnswer("no-store").sides[0];
  if (noStore === undefined) throw new Error("no-store has no side");
  expect(lineText(costLine(noStore.numbers))).toBe(
    "agent hours: no event store · model cost: no event store"
  );
  const notCovered = contractAnswer("not-covered").sides[0];
  if (notCovered === undefined) throw new Error("not-covered has no side");
  expect(lineText(timeLostLine(notCovered.numbers))).toBe(
    "agent time: no session of this experiment in this window"
  );
});

test("the delivered line leads with the grader counts, each with its time and change", () => {
  const answer = contractAnswer("grades");
  const side = answer.sides[0];
  if (side === undefined) throw new Error("grades has no side");
  expect(lineText(deliveredLine(side.numbers, answer.cut))).toBe(
    "5 of 8 point theorems on 1 Jan 03:30, +2 since 31 Dec 22:00 · " +
      "at least 1,735 of 10,794 functions proved on 1 Jan 02:00, +535 since 31 Dec 22:00 (12 not measured) · " +
      "merges not known yet"
  );
  const none = contractAnswer("one-experiment").sides[0];
  if (none === undefined) throw new Error("one-experiment has no side");
  expect(lineText(deliveredLine(none.numbers, answer.cut))).toBe(
    "proofs: no grader data · merges not known yet"
  );
});

test("the cost line gives at least a lower bound, $ per proof only when a count rose, and the top role", () => {
  const graded = contractAnswer("grades").sides[0];
  const plain = contractAnswer("one-experiment").sides[0];
  const shortRead = contractAnswer("read-short").sides[0];
  if (graded === undefined || plain === undefined || shortRead === undefined)
    throw new Error("a side is missing");
  expect(lineText(costLine(graded.numbers))).toBe(
    "6.0 agent h · at least $9.90 (1 of 5 model calls has no price) · at least $4.95 per new point theorem · " +
      "at least $0.02 per newly proved function · implementer 50% of hours"
  );
  expect(lineText(costLine(plain.numbers))).not.toContain("per ");
  expect(lineText(costLine(shortRead.numbers))).toBe(
    "2.0 agent h · model cost: a model call has no price · architect 75% of hours"
  );
  expect(moneyOf(graded.numbers.cost, graded.numbers.hours)).toEqual({
    atLeast: true,
    unknown: graded.numbers.cost.usd_unknown ?? null,
    usd: 9.9,
  });
});

test("time lost names the biggest lost part, the top tool and the not-known share", () => {
  const side = contractAnswer("grades").sides[0];
  if (side === undefined) throw new Error("grades has no side");
  expect(lineText(timeLostLine(side.numbers))).toBe(
    "parked 1.8 h (29%) · waiting for a reply (agent or person) 11% · lean build: 0.5 h of tool calls · " +
      "3% work or wait not known"
  );
  expect(lostParts(bandsOf(side.numbers.states)).map((part) => part.band)).toEqual([
    "parked",
    "reply",
    "polling",
    "stalled",
    "interrupted",
  ]);
});

test("the sessions line splits named sessions and subagents only where the store can", () => {
  const two = contractAnswer("two-experiments");
  expect(two.sides.map((side) => lineText(summaryLine(side.numbers)))).toEqual([
    "3 agent sessions · not split into named sessions and subagents · active 1 Jan 00:00 to 1 Jan 03:30 · " +
      "peak 3 sessions in one hour · not all agents are counted",
    "2 agent sessions · 1 named, 1 subagent · active 1 Jan 00:00 to 1 Jan 03:30 · peak 2 sessions in one hour · " +
      "not all agents are counted",
  ]);
});

test("a comparison that verifies nothing says it can't tell yet, and why, in plain words", () => {
  const two = contractAnswer("two-experiments").comparison;
  const before = contractAnswer("before-after").comparison;
  if (two === null || before === null) throw new Error("a comparison is missing");
  expect(lineText(verdictLine(two))).toBe(
    "Can't tell yet which setup is better · no measure is yet tested against chance · " +
      "share of agent h waiting or polling needs 4,096 agent h each side, alpha-01 has 6.0"
  );
  expect(lineText(verdictLine(before))).toBe(
    "Can't tell yet whether the rate changed · no measure is yet tested against chance"
  );
  const waiting = two.measures.find((measure) => measure.measure === "part_share:waiting");
  if (waiting === undefined) throw new Error("no waiting measure");
  expect(measureNote(waiting, sideNames(two))).toBe(
    "needs 4,096 agent h each side, alpha-01 has 6.0"
  );
});

test("a before/after half counts the grader readings inside it", () => {
  const side = contractAnswer("grades").sides[0];
  if (side === undefined) throw new Error("grades has no side");
  const grades = side.numbers.grades;
  expect(
    gradeChange(grades, "2027-01-01T00:00:00Z", "2027-01-01T02:00:00Z", (g) => g.points)
  ).toEqual({
    change: 0,
    end: 4,
  });
  expect(
    gradeChange(grades, "2027-01-01T02:00:00Z", "2027-01-01T04:00:00Z", (g) => g.points)
  ).toEqual({
    change: 1,
    end: 5,
  });
  expect(
    gradeChange(grades, "2027-01-01T04:00:00Z", "2027-01-01T06:00:00Z", (g) => g.points)
  ).toEqual({
    change: null,
    end: 5,
  });
});

test("a change window is centred on the change time and keeps at least an hour each side", () => {
  const window = { from: "2027-01-01T00:00:00.000Z", to: "2027-01-01T04:00:00.000Z" };
  expect(changeWindow(window, "2027-01-01T02:00:00Z")).toEqual(window);
  expect(changeWindow(window, "2027-01-01T01:00:00Z")).toEqual({
    from: "2027-01-01T00:00:00.000Z",
    to: "2027-01-01T02:00:00.000Z",
  });
  expect(changeWindow(window, "2027-01-01T00:30:00Z")).toBeNull();
  const week = { from: "2026-12-20T00:00:00.000Z", to: "2027-01-01T00:00:00.000Z" };
  expect(changeWindow(week, "2026-12-26T00:00:00Z")).toEqual({
    from: "2026-12-22T12:00:00.000Z",
    to: "2026-12-29T12:00:00.000Z",
  });
});

test("the window control steps by the window length and returns to now at the end", () => {
  const window = { from: "2027-01-01T00:00:00.000Z", to: "2027-01-01T04:00:00.000Z" };
  const now = Date.parse("2027-01-02T00:00:00Z");
  expect(shiftWindow(window, -1, now)).toEqual({
    from: "2026-12-31T20:00:00.000Z",
    to: "2027-01-01T00:00:00.000Z",
  });
  expect(shiftWindow(window, 1, now)).toEqual({
    from: "2027-01-01T04:00:00.000Z",
    to: "2027-01-01T08:00:00.000Z",
  });
  expect(
    shiftWindow({ from: "2027-01-01T20:00:00.000Z", to: "2027-01-01T23:00:00.000Z" }, 1, now)
  ).toBeNull();
});

function answerExperiments(asked: URL[] = []): URL[] {
  const answers: Readonly<Record<string, PageOfIssueRow>> = {
    list: contractCase("list").answer,
    one: contractCase("grades").answer,
    two: contractCase("two-experiments").answer,
    change: contractCase("before-after").answer,
  };
  answerRequests(
    http.get("/api/v2/activity", ({ request }) => {
      const url = new URL(request.url);
      asked.push(url);
      if (!url.searchParams.has("include")) return Response.json(answers.list);
      if (url.searchParams.has("change_at")) return Response.json(answers.change);
      return Response.json(
        url.searchParams.getAll("label").length === 2 ? answers.two : answers.one
      );
    }),
    http.get("/api/v1/projects", () => Response.json([]))
  );
  return asked;
}

test("the experiment read asks for the labels, the numbers and a centred window", async () => {
  const asked = answerExperiments();
  const scope = {
    experiment: { change: "2027-01-01T02:00:00.000Z", id: "alpha-01", vs: "" },
    project: "EXP",
    root: "",
    window: { from: "2027-01-01T00:00:00.000Z", to: "2027-01-01T04:00:00.000Z" },
  };
  const answer = await readExperiment(scope);
  expect(answer.comparison?.form).toBe("before_after");
  const sent = asked.at(-1)?.searchParams;
  expect(sent?.get("by")).toBe("experiment");
  expect(sent?.getAll("label")).toEqual(["experiment:alpha-01"]);
  expect(sent?.getAll("include")).toEqual(["numbers"]);
  expect(sent?.get("change_at")).toBe("2027-01-01T02:00:00.000Z");
  expect(sent?.get("from")).toBe("2027-01-01T00:00:00.000Z");
  expect(sent?.get("to")).toBe("2027-01-01T04:00:00.000Z");
  await readExperiment({ ...scope, experiment: { change: "", id: "alpha-01", vs: "beta-01" } });
  expect(asked.at(-1)?.searchParams.getAll("label")).toEqual([
    "experiment:alpha-01",
    "experiment:beta-01",
  ]);
  await expect(
    readExperiment({
      ...scope,
      experiment: { change: "2027-01-01T00:10:00.000Z", id: "alpha-01", vs: "" },
    })
  ).rejects.toThrow(CHANGE_OUTSIDE);
  const list = await readExperimentList({ ...scope, experiment: NO_EXPERIMENT_SCOPE });
  expect(list.map((row) => row.id)).toEqual(
    contractCase("list").answer.items.flatMap((item) =>
      item.experiment ? [item.experiment.id] : []
    )
  );
  expect(requestQuery(contractCase("list")).get("by")).toBe("experiment");
});

function mount(address: string) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityPage />
    </MemoryRouter>
  );
}

test("one experiment answers delivered, cost and time lost, with a chart and the two pickers", async () => {
  answerExperiments();
  mount(`/activity?project=EXP&exp=alpha-01&${WINDOW}`);
  expect(await screen.findByRole("heading", { level: 1, name: "alpha-01" })).toBeTruthy();
  const delivered = await screen.findByRole("region", { name: "Delivered" });
  expect(delivered.textContent).toContain("5 of 8 point theorems");
  expect(within(delivered).getByRole("figure")).toBeTruthy();
  expect(screen.getByRole("region", { name: "Cost" }).textContent).toContain("at least $9.90");
  expect(screen.getByRole("region", { name: "Time lost" }).textContent).toContain(
    "overlaps the time above"
  );
  expect(screen.getByRole("region", { name: "Better setup" }).textContent).toContain(
    "no setup compared"
  );
  expect(screen.getByRole("region", { name: "Rate change" }).textContent).toContain(
    "no change compared"
  );
  const page = document.body.textContent?.toLowerCase() ?? "";
  for (const banned of WORDS_THAT_MUST_NOT_APPEAR) expect(page).not.toContain(banned);
});

test("two experiments lead with the verdict and show each side and the measures", async () => {
  answerExperiments();
  mount(`/activity?project=EXP&exp=alpha-01&vs=beta-01&${WINDOW}`);
  const verdict = await screen.findByRole("region", { name: "Better setup" });
  expect(verdict.textContent).toContain("Can't tell yet which setup is better");
  const measures = screen.getByRole("region", { name: "Measures" });
  expect(within(measures).getByRole("table").textContent).toContain(
    "needs 4,096 agent h each side, alpha-01 has 6.0"
  );
  expect(screen.getByRole("button", { name: "See beta-01 alone" })).toBeTruthy();
  const page = document.body.textContent?.toLowerCase() ?? "";
  for (const banned of WORDS_THAT_MUST_NOT_APPEAR) expect(page).not.toContain(banned);
});

test("before and after reads a window centred on the change and says whether the rate changed", async () => {
  const asked = answerExperiments();
  mount(`/activity?project=EXP&exp=alpha-01&change=2027-01-01T02%3A00%3A00.000Z&${WINDOW}`);
  const verdict = await screen.findByRole("region", { name: "Rate change" });
  expect(verdict.textContent).toContain("Can't tell yet whether the rate changed");
  const read = asked.find((url) => url.searchParams.has("change_at"));
  expect(read?.searchParams.get("from")).toBe("2027-01-01T00:00:00.000Z");
  expect(read?.searchParams.get("to")).toBe("2027-01-01T04:00:00.000Z");
  expect(screen.getByRole("region", { name: "Delivered" }).textContent).toContain("before");
});
