import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import {
  type Experiment,
  experimentSchema,
  type MergeKind,
} from "../../../../server/surfaces/experiment/contract";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import {
  ago,
  coverageDetail,
  fixture,
  gradesUnavailable,
  hour,
  mergesNotRead,
  reasons,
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

function page(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const figures = new Map(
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
    mergesHeading: merges?.querySelector("h3")?.textContent ?? null,
    mergesText: merges
      ? [...merges.children].map((block) => block.textContent ?? "").join("\n")
      : null,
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

test("the delivered proofs point to the panel that says why they are unknown", () => {
  for (const options of [{ kindsUnknown: true }, { mergesUnknown: true }]) {
    const { figures, mergesHeading } = page(fixture(options));
    expect(mergesHeading).not.toBeNull();
    expect(figures.get("Delivered proofs")?.text).toContain(mergesHeading ?? "");
  }
});

test("with no delivered proof, the work and cost for each are not called unknown", () => {
  const none = page(fixture({ noProofs: true })).figures;
  const unknown = page(fixture({ kindsUnknown: true })).figures;
  expect(none.get("Delivered proofs")?.value).toBe("0");
  const labels = ["Work per delivered proof", "Cost per delivered proof"];
  for (const label of labels) {
    expect(none.get(label)?.value).not.toMatch(/\d/);
    expect(none.get(label)?.value).not.toBe(unknown.get(label)?.value);
  }
  expect(
    labels.map((label) => {
      const text = none.get(label)?.text ?? "";
      return { label, shown: text.length > 0, unknown: /unknown/i.test(text) };
    })
  ).toEqual(labels.map((label) => ({ label, shown: true, unknown: false })));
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

const divisorOf = (text = "") =>
  text.match(/divided by the window's delivered proofs\W*(\w+)/i)?.[1];
const divided = "divided by the window's delivered proofs";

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
  expect(
    ["Work per delivered proof", "Cost per delivered proof"].map((label) => ({
      label,
      divisor: divisorOf(figures.get(label)?.text),
      value: figures.get(label)?.value,
    }))
  ).toEqual([
    { label: "Work per delivered proof", divisor: "7", value: "3 h" },
    { label: "Cost per delivered proof", divisor: "7", value: "$8" },
  ]);
  expect([figures.get("Agent work")?.value, figures.get("Model cost")?.value]).toEqual([
    "21 h",
    "$56",
  ]);
});

test("each per-proof figure names its total and divisor when it is unknown, and the cost figure names its cost state: not read yet, read only in part, a host whose calls were not read, unpriced calls, or sessions with tool calls and no model call; or the merges' reason", () => {
  const host = "fixture-host.example.invalid";
  const withCost = (cost: NonNullable<Experiment["cost"]>, usdReason: string) => {
    const experiment = fixture({ perProof: { usd: null, usdReason } });
    experiment.cost = cost;
    return experimentSchema.parse(experiment);
  };
  const states = [
    { experiment: fixture({ toolsState: "notRead" }), words: ["not read yet"] },
    {
      experiment: fixture({ toolsState: "partial" }),
      words: ["read only in part", "23 Dec, 03:00", "25 Dec, 18:00"],
    },
    {
      experiment: fixture({
        toolsState: "notRead",
        unreadHosts: [host],
        perProof: { usdReason: `the calls archive is missing an import for ${host}` },
      }),
      words: [`the calls archive is missing an import for ${host}`],
    },
    {
      experiment: withCost(
        { usd: null, unpriced: 3, uncosted: 0 },
        "the window has unpriced calls (3 model calls with no price)"
      ),
      words: ["unpriced calls", "3 model calls"],
    },
    {
      experiment: withCost(
        { usd: null, unpriced: 0, uncosted: 2 },
        "the window has sessions with tool calls and no model call (2 sessions)"
      ),
      words: ["sessions with tool calls and no model call", "2 sessions"],
    },
  ];
  expect(
    states.map(({ experiment, words }) => {
      const figure = page(experiment).figures.get("Cost per delivered proof");
      const text = figure?.text.toLowerCase() ?? "";
      return {
        value: figure?.value,
        total: text.includes("the window's model cost"),
        divided: text.includes(divided),
        divisor: divisorOf(text),
        words: words.filter((word) => text.includes(word.toLowerCase())),
      };
    })
  ).toEqual(
    states.map(({ words }) => ({
      value: "Unknown",
      total: true,
      divided: true,
      divisor: "9",
      words,
    }))
  );
  const { figures } = page(fixture({ mergesUnknown: true }));
  const totals = [
    ["Work per delivered proof", "the window's total agent work"],
    ["Cost per delivered proof", "the window's model cost"],
  ] as const;
  expect(
    totals.map(([label, total]) => {
      const text = figures.get(label)?.text ?? "";
      return {
        label,
        value: figures.get(label)?.value,
        total: text.toLowerCase().includes(total),
        divided: text.toLowerCase().includes(divided),
        divisor: divisorOf(text),
        reason: text.includes(mergesNotRead),
      };
    })
  ).toEqual(
    totals.map(([label]) => ({
      label,
      value: "Unknown",
      total: true,
      divided: true,
      divisor: "unknown",
      reason: true,
    }))
  );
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
  expect(none.figures.get("Delivered proofs")?.lines.join("\n")).toMatch(/\b0 merges\b/);
  expect(none.mergesText).toMatch(/\b0 merges\b/);
  expect(unknown.figures.get("Delivered proofs")?.value).toBe("Unknown");
  expect(unknown.mergesText).toMatch(/\bunknown\b/i);
  for (const label of ["Work per delivered proof", "Cost per delivered proof"]) {
    expect(none.figures.get(label)?.value.toLowerCase()).toBe("no delivered proof");
    expect(divisorOf(none.figures.get(label)?.text)).toBe("0");
    expect(unknown.figures.get(label)?.value.toLowerCase()).toBe("unknown");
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

test("with no repository graded, the grade section still shows and says no scoped grade read yet, with its reason once", () => {
  for (const reason of [
    "no scoped grade read yet",
    "the grades were not read: the store did not answer",
  ]) {
    const experiment = fixture();
    experiment.graded = {
      repositories: [],
      functionsAdded: null,
      pointsAdded: null,
      coversWindow: false,
      reason,
    };
    const view = render(
      createElement(ExperimentPage, { experiment: experimentSchema.parse(experiment) })
    );
    const text = (
      view.container.querySelector("[aria-labelledby='experiment-graded']")?.textContent ?? ""
    ).toLowerCase();
    view.unmount();
    expect({
      reason,
      phrase: text.split("no scoped grade read yet").length - 1,
      shown: text.includes(reason),
    }).toEqual({ reason, phrase: 1, shown: true });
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
  expect(shown.unnumbered).toMatch(/no single pull request number/i);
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
        changedPaths: ["Wren/Write/Proof.lean", "Wren/Write/Spec.lean"],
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
    list: list?.textContent ?? "",
    item: item ? linesOf(item) : "",
    label: item?.firstElementChild?.textContent?.trim().toLowerCase(),
    merged: [...(merges?.querySelectorAll("details li") ?? [])].map((row) => row.textContent ?? ""),
  };
  view.unmount();
  expect(shown.list).toContain("not a merge");
  expect(shown.list).toContain("in no count");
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
  expect({
    proofs: figures.get("Delivered proofs")?.value,
    merges: figures.get("Delivered proofs")?.lines[1]?.match(/\d+ merges/)?.[0],
    workDivisor: divisorOf(figures.get("Work per delivered proof")?.text),
    costDivisor: divisorOf(figures.get("Cost per delivered proof")?.text),
    days: dayCells,
  }).toEqual({
    proofs: "9",
    merges: "53 merges",
    workDivisor: "9",
    costDivisor: "9",
    days: ["21 Dec", "5", "2", "1"],
  });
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
        changedPaths: ["Wren/Write/Proof.lean"],
      },
      {
        ...pine,
        sha: sha("e"),
        committedAt: "2026-12-23T08:30:00.000Z",
        kind: "proof",
        changedPaths: ["Pine/Look/Proof.lean"],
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

test("a direct push with no single commit time is listed with its time unknown and shows no date", () => {
  const experiment = fixture({
    commits: [
      {
        repo,
        repositoryId,
        runKey,
        sha: sha("c"),
        committedAt: null,
        kind: "proofChange",
        changedPaths: ["Wren/Write/Proof.lean"],
      },
    ],
  });
  const view = render(createElement(ExperimentPage, { experiment }));
  const row = [
    ...view.container.querySelectorAll("[aria-labelledby='experiment-delivered'] li"),
  ].find((item) => item.textContent?.includes("cccccccc"));
  const text = row ? linesOf(row) : null;
  view.unmount();
  expect({
    listed: text !== null,
    date: /\b\d{1,2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\b|\d{2}:\d{2}/.test(
      text ?? ""
    ),
    timeUnknown: /\btime unknown\b/i.test(text ?? ""),
  }).toEqual({ listed: true, date: false, timeUnknown: true });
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

test("the tool section names the window as its period, and while the calls are read only in part it says so, from when to when", () => {
  const text = (toolsState: Experiment["tools"]["state"]) => {
    const view = render(createElement(ExperimentPage, { experiment: fixture({ toolsState }) }));
    const shown =
      view.container.querySelector("[aria-labelledby='experiment-tools']")?.textContent ?? "";
    view.unmount();
    return shown;
  };
  const costed = text("costed");
  expect(costed).toContain("20 Dec, 00:00");
  expect(costed).toContain("27 Dec, 00:00");
  const partial = text("partial");
  expect(
    ["read only in part", "23 Dec, 03:00", "25 Dec, 18:00"].filter((words) =>
      partial.includes(words)
    )
  ).toEqual(["read only in part", "23 Dec, 03:00", "25 Dec, 18:00"]);
  expect(text("notRead")).toContain("not read yet");
});

test("while the calls are read only in part, the model cost figure says so, from when to when, and while they are not read it says not read yet", () => {
  const text = (toolsState: Experiment["tools"]["state"]) =>
    page(fixture({ toolsState })).figures.get("Model cost")?.text ?? "";
  const partial = text("partial");
  expect({
    partial: ["read only in part", "23 Dec, 03:00", "25 Dec, 18:00"].filter((words) =>
      partial.includes(words)
    ),
    notRead: text("notRead").includes("not read yet"),
  }).toEqual({ partial: ["read only in part", "23 Dec, 03:00", "25 Dec, 18:00"], notRead: true });
});

test("unread hosts are identified beside unknown cost and tool time, with a reason distinct from no calls read", () => {
  const hosts = ["fixture-host.example.invalid", "box-2", "box-3"];
  const read = (unreadHosts: string[]) => {
    const experiment = fixture({ toolsState: "notRead", unreadHosts });
    const view = render(createElement(ExperimentPage, { experiment }));
    const section = view.container.querySelector("[aria-labelledby='experiment-tools']");
    const notice = [...(section?.children ?? [])].findLast(({ tagName }) => tagName === "P");
    expect(section?.querySelector("table")).toBeNull();
    view.unmount();
    const figure = page(experiment).figures.get("Model cost");
    expect(figure?.value).toBe("Unknown");
    return [figure?.lines[1] ?? "", notice?.textContent ?? ""];
  };
  const never = read([]);
  for (const detail of never) expect(detail).toMatch(/\S/);
  for (const count of [1, 2]) {
    const unread = hosts.slice(0, count);
    const details = read(unread);
    expect(details.map((text) => hosts.filter((host) => text.includes(host)))).toEqual([
      unread,
      unread,
    ]);
    for (const [index, detail] of details.entries()) {
      const reason = count === 1 ? detail.replace(` (${unread[0]})`, "") : detail;
      expect(reason.replace(/\.$/, "")).not.toBe(never[index]?.replace(/\.$/, ""));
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

test("the page asks for whole UTC hours: a fixed window 19:09 to 01:37 is asked as 19:00 to 01:00 for the experiment and the list, a rolling window as it is, and the page shows the bounds the receipt read", async () => {
  const floored = { from: "2026-12-21T19:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const fixed = { from: "2026-12-21T19:09:00.000Z", to: "2026-12-22T01:37:00.000Z" };
  const answer = fixture();
  answer.receipt.window = floored;
  const list = {
    items: [{ id: "wren-one", sessions: 4, sessionsReason: null }],
    total: 1,
    limit: 50,
    offset: 0,
    window: floored,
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
      { path: "/api/experiment", ...floored, hours: null },
      { path: "/api/experiment/list", ...floored, hours: null },
      { path: "/api/experiment", from: null, to: null, hours: "24" },
    ]);
    expect(summary).toContain("21 Dec, 19:00");
    expect(summary).toContain("22 Dec, 01:00");
    expect(summary).not.toContain("19:09");
  } finally {
    fetchSpy.mockRestore();
  }
});

test("a fixed window that holds no whole UTC hour sends no request and says so", async () => {
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => Response.json({}), { preconnect: globalThis.fetch.preconnect })
  );
  const scopes: Selection["scope"][] = [
    { kind: "experiments", ids: ["wren-one"] },
    { kind: "all" },
  ];
  try {
    for (const scope of scopes) {
      const view = showSurface({
        scope,
        window: { from: "2026-12-21T19:09:00.000Z", to: "2026-12-21T19:50:00.000Z" },
      });
      await Bun.sleep(50);
      const text = view.container.textContent ?? "";
      view.unmount();
      expect({ scope: scope.kind, text }).toEqual({
        scope: scope.kind,
        text: expect.stringContaining("no whole UTC hour"),
      });
    }
    expect(fetchSpy).not.toHaveBeenCalled();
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

test("an unresolved commit, with no merge of unknown kind, leaves the delivered proofs unknown without calling the merge kinds unknown", () => {
  const experiment = fixture();
  const reason = "1 commit whose pull request is not resolved touches a proof file, or may";
  experiment.delivered = {
    ...experiment.delivered,
    proofs: null,
    proofChanges: null,
    unknown: 0,
    reason,
    days: experiment.delivered.days.map((day) => ({ ...day, proofs: null, proofChanges: null })),
  };
  const { figures, mergesText } = page(experiment);
  const detail = figures.get("Delivered proofs")?.lines.join("\n") ?? "";
  expect({
    detail: detail.toLowerCase().includes("delivered proofs unknown"),
    reason: (mergesText ?? "").includes(reason),
    kinds: /kinds unknown/i.test(`${detail}\n${mergesText ?? ""}`),
  }).toEqual({ detail: true, reason: true, kinds: false });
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
    unknown: /unknown/i.test(figure?.text ?? ""),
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
    merges: figures.get("Delivered proofs")?.lines.some((line) => /\b53 merges\b/.test(line)),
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
          .map((line) => [part, /\bunknown\b/i.test(line)] as const)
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

type ListItem = { id: string; sessions: number | null; sessionsReason?: string | null };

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
    });
  };
}

const labelsOf = (root: Element) =>
  [...root.querySelectorAll("li button")].map((button) => button.textContent ?? "");

test("the chooser reaches every experiment of a list longer than one page, one page at a time, and chooses one from the last page", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const items = Array.from({ length: 120 }, (_, index) => ({
    id: `exp-${String(index + 1).padStart(3, "0")}`,
    sessions: 300 - index,
    sessionsReason: null,
  }));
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
      union: items.map((item) => item.id),
      offsets: ["0", "50", "100"],
      limits: true,
      lastNext: true,
      chosen: [{ scope: { kind: "experiments", ids: ["exp-117"] }, window }],
    });
  } finally {
    spy.mockRestore();
  }
});

test("pages after a rolling first page keep the window that the first answer gives, back to the first page too, and no request has a bound off the whole UTC hour", async () => {
  const window = { from: "2026-12-26T09:00:00.000Z", to: "2026-12-27T09:00:00.000Z" };
  const items = Array.from({ length: 60 }, (_, index) => ({
    id: `exp-${String(index + 1).padStart(3, "0")}`,
    sessions: 90 - index,
    sessionsReason: null,
  }));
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
    const bounds = asked.flatMap((url) =>
      ["from", "to"].flatMap((key) => url.searchParams.getAll(key))
    );
    expect({
      asked: asked.map((url) => ({
        hours: url.searchParams.get("hours"),
        from: url.searchParams.get("from"),
        to: url.searchParams.get("to"),
        offset: url.searchParams.get("offset"),
      })),
      offHour: bounds.filter((bound) => Date.parse(bound) % hour !== 0),
      window: [text.includes("26 Dec, 09:00"), text.includes("27 Dec, 09:00")],
    }).toEqual({
      asked: [
        { hours: "24", from: null, to: null, offset: "0" },
        { hours: null, ...window, offset: "50" },
        { hours: null, ...window, offset: "0" },
      ],
      offHour: [],
      window: [true, true],
    });
  } finally {
    spy.mockRestore();
  }
});

test("an experiment whose session count is unknown shows the reason beside it, never a count, and no experiment is said to lack a grade repository", async () => {
  const reason = "fixture cause: the members of exp-alder were read in part";
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  const { spy } = serveList(
    listOf(
      [
        { id: "exp-alder", sessions: null, sessionsReason: reason },
        { id: "exp-birch-launch", sessions: 4, sessionsReason: null },
      ],
      window
    )
  );
  try {
    const view = showSurface({ scope: { kind: "all" }, window });
    await waitFor(() => expect(view.container.querySelectorAll("li")).toHaveLength(2));
    const rows = [...view.container.querySelectorAll("li")].map((item) => item.textContent ?? "");
    view.unmount();
    expect(
      rows.map((text) => ({
        reason: text.includes(reason),
        count: text.replace(reason, "").match(/\d+/)?.[0] ?? null,
        repository: /repository/i.test(text),
      }))
    ).toEqual([
      { reason: true, count: null, repository: false },
      { reason: false, count: "4", repository: false },
    ]);
  } finally {
    spy.mockRestore();
  }
});

test("a list page past the end of a list that shrank says how many the list holds now and keeps the way back", async () => {
  const window = { from: "2026-12-21T01:00:00.000Z", to: "2026-12-22T01:00:00.000Z" };
  let items = Array.from({ length: 60 }, (_, index) => ({
    id: `exp-${String(index + 1).padStart(3, "0")}`,
    sessions: 500 + index,
    sessionsReason: null,
  }));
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
