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

const { render, waitFor } = await registerDom("http://activity.test/experiment");
// React DOM checks for a document when it loads, so the page loads after the DOM.
const { default: surface, ExperimentPage } = await import("./index");

const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
} as const;
type SourceName = keyof typeof reasons;
const sourceNames = Object.keys(reasons) as SourceName[];
const hour = 3_600_000;
const mergesNotRead = "the merge facts were never read";
const coverageDetail = "the classifier has not read some sessions of box-1";
const repo = "acme/linux-exp-wren-one";
const repositoryId = 731104;
const runKey = "wren-one";

const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
const sha = (digit: string) => digit.repeat(40);
const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };

function fixture({
  old = null,
  neverRead = null,
  kindsUnknown = false,
  mergesUnknown = false,
  noRepository = false,
  noProofs = false,
  unmeasured = 0,
  perProof = null,
  toolsState = "costed",
  unreadHosts = [],
  unregisteredGrade = null,
  commits = [],
}: {
  old?: SourceName | null;
  neverRead?: SourceName | null;
  kindsUnknown?: boolean;
  mergesUnknown?: boolean;
  noRepository?: boolean;
  noProofs?: boolean;
  unmeasured?: number | null;
  perProof?: Partial<Experiment["perProof"]> | null;
  toolsState?: Experiment["tools"]["state"];
  unreadHosts?: string[];
  unregisteredGrade?: string | null;
  commits?: Experiment["delivered"]["commits"];
} = {}) {
  const proofs = noProofs ? 0 : 9;
  const countsKnown = !kindsUnknown && !mergesUnknown;
  const costed = toolsState === "costed";
  const kindsReason = "the store holds no changed files of these merges";
  const experiment: Experiment = {
    receipt: {
      scope: { kind: "experiments", ids: ["wren-one"] },
      window,
      label: "wren-one experiment",
      generation: "7",
      publishedAt: ago(2),
      dataThrough: ago(2),
      ageLimitSeconds: 600,
      coverage: [
        { source: "transcripts", host: "box-1", through: null, state: "complete", detail: null },
        {
          source: "intervals",
          host: "box-1",
          through: null,
          state: "partial",
          detail: coverageDetail,
        },
      ],
      refreshError: null,
    },
    graded: {
      repositories: [
        {
          repo,
          before: null,
          grades: [
            {
              commit: "a1b2c3d4e5",
              pushedAt: "2026-12-22T10:00:00.000Z",
              gradedAt: "2026-12-22T11:00:00.000Z",
              ...(unregisteredGrade === null
                ? { functions: 117, proofs: 120, links: 118, points: 9, reason: null }
                : {
                    functions: null,
                    proofs: null,
                    links: null,
                    points: null,
                    reason: unregisteredGrade,
                  }),
            },
          ],
          added: {
            functions: unregisteredGrade === null ? 4 : null,
            points: unregisteredGrade === null ? 1 : null,
            from: "2026-12-20T00:00:00.000Z",
            through: "2026-12-22T10:00:00.000Z",
            coversWindow: true,
          },
        },
      ],
      functionsAdded: unregisteredGrade === null ? 4 : null,
      pointsAdded: unregisteredGrade === null ? 1 : null,
      coversWindow: true,
      reason:
        unregisteredGrade === null ? null : `the registry does not vouch: ${unregisteredGrade}`,
    },
    delivered: mergesUnknown
      ? {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: noRepository ? [] : [{ repo, repositoryId, runKey }],
          merges: null,
          proofs: null,
          proofChanges: null,
          unknown: null,
          reason: mergesNotRead,
          days: [],
          pulls: [],
          commits: [],
        }
      : {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: [{ repo, repositoryId, runKey }],
          merges: 53,
          proofs: kindsUnknown ? null : proofs,
          proofChanges: kindsUnknown ? null : 4,
          unknown: kindsUnknown ? 53 : 0,
          reason: kindsUnknown ? kindsReason : null,
          days: [
            {
              day: "2026-12-21T00:00:00.000Z",
              merges: 5,
              proofs: kindsUnknown ? null : noProofs ? 0 : 2,
              proofChanges: kindsUnknown ? null : 1,
            },
          ],
          pulls: [
            {
              repo,
              repositoryId,
              runKey,
              number: 41,
              sha: sha("a"),
              mergedAt: "2026-12-21T09:00:00.000Z",
              kind: kindsUnknown ? "unknown" : noProofs ? "other" : "proof",
              changedPaths: kindsUnknown ? null : ["Wren/Read/Proof.lean"],
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 42,
              sha: sha("b"),
              mergedAt: "2026-12-21T12:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "proofChange",
              changedPaths: kindsUnknown ? null : ["Wren/Write/Proof.lean"],
            },
            {
              repo,
              repositoryId,
              runKey,
              number: 43,
              sha: sha("d"),
              mergedAt: "2026-12-21T15:00:00.000Z",
              kind: kindsUnknown ? "unknown" : "other",
              changedPaths: kindsUnknown ? null : ["flake.lock"],
            },
          ],
          commits,
        },
    roles: [
      {
        role: "prover",
        sessions: 4,
        parts: {
          work: 22.5 * hour,
          waiting: 1_800_000,
          stalled: 0,
          interrupted: 0,
          outsideClassifier: 0,
          residualGap: 0,
          unknown: 0,
        },
        states: { model: 3_600_000, tool_work: 3_600_000 },
        top: [
          {
            host: "box-1",
            sessionId: "s-1",
            role: "prover",
            issueKey: "LINUX-1",
            title: "Prove wren_read",
            workMs: 3_600_000,
            parts: null,
            usd: 12.5,
            tools: [{ class: "bash", ms: 600_000 }],
          },
        ],
        usd: 48,
        unmeasured,
      },
    ],
    total: {
      sessions: 4,
      parts: {
        work: 22.5 * hour,
        waiting: 1_800_000,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      unmeasured,
    },
    perProof: {
      ...(countsKnown
        ? noProofs
          ? {
              workMs: null,
              workMsReason: "no delivered proof in the window",
              usd: null,
              usdReason: "no delivered proof in the window",
              proofs: 0,
            }
          : {
              workMs: 2.5 * hour,
              workMsReason: null,
              usd: costed ? 6 : null,
              usdReason: costed
                ? null
                : toolsState === "partial"
                  ? "tool time and model cost are read only in part, from 23 Dec, 03:00 UTC to 25 Dec, 18:00 UTC"
                  : "tool time and model cost are not read yet for this window",
              proofs: 9,
            }
        : {
            workMs: null,
            workMsReason: mergesUnknown ? mergesNotRead : kindsReason,
            usd: null,
            usdReason: mergesUnknown ? mergesNotRead : kindsReason,
            proofs: null,
          }),
      ...perProof,
    },
    tools:
      toolsState === "costed"
        ? {
            state: "costed",
            classes: [{ class: "bash", ms: 600_000, calls: 120, byRole: { prover: 600_000 } }],
          }
        : toolsState === "partial"
          ? {
              state: "partial",
              from: "2026-12-23T03:00:00.000Z",
              through: "2026-12-25T18:00:00.000Z",
            }
          : { state: "notRead", hosts: unreadHosts },
    cost: costed ? { usd: 54, unpriced: 0, uncosted: 0 } : null,
    others: costed
      ? { hosts: ["box-1"], sessions: 2, usd: 6, tools: [{ class: "bash", ms: 60_000 }] }
      : null,
    sources: {
      sessions: { observedAt: ago(2), reason: reasons.sessions },
      calls: { observedAt: ago(2), reason: reasons.calls },
      merges: { observedAt: ago(2), reason: reasons.merges },
      grades: { observedAt: ago(2), reason: reasons.grades },
    },
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  };
  if (old) experiment.sources[old].observedAt = ago(190);
  if (neverRead) experiment.sources[neverRead].observedAt = null;
  return experimentSchema.parse(experiment);
}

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

test("while the merges are unknown and none is listed, the sources they were read from show with their repository ID and run key", () => {
  const { mergesText } = page(fixture({ mergesUnknown: true }));
  expect([repo, String(repositoryId), runKey].map((part) => mergesText?.includes(part))).toEqual([
    true,
    true,
    true,
  ]);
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
  const host = "legion-vlx";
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
        perProof: {
          usdReason: `tool time and model cost miss a host whose calls were not read: ${host}`,
        },
      }),
      words: ["a host whose calls were not read", host],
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

test("an unregistered grade holds its reason in its own row, and no cell of that row is blank", () => {
  const reason = "this grade's run is not admitted in this test";
  const view = render(
    createElement(ExperimentPage, { experiment: fixture({ unregisteredGrade: reason }) })
  );
  const section = view.container.querySelector("[aria-labelledby='experiment-graded']");
  const header = section?.querySelector("p.font-medium")?.textContent ?? "";
  const cells = [...(section?.querySelectorAll("tbody tr:first-child td") ?? [])].map(
    (td) => td.textContent ?? ""
  );
  view.unmount();
  expect(header).not.toMatch(/:\s*,/);
  expect(cells.filter((cell) => cell.includes(reason))).toHaveLength(1);
  expect(cells.filter((cell) => cell.trim() === "")).toEqual([]);
});

test("each grade shows its proof and link counts beside its function and point counts", () => {
  const view = render(createElement(ExperimentPage, { experiment: fixture() }));
  const section = view.container.querySelector("[aria-labelledby='experiment-graded']");
  const headers = [...(section?.querySelectorAll("thead th") ?? [])].map(
    (th) => th.textContent ?? ""
  );
  const cells = [...(section?.querySelectorAll("tbody tr:first-child td") ?? [])].map(
    (td) => td.textContent ?? ""
  );
  view.unmount();
  const under = (word: string) =>
    cells[headers.findIndex((header) => new RegExp(`^${word}s?$`, "i").test(header))];
  expect({
    proofs: under("proof"),
    links: under("link"),
    functions: under("function"),
    points: under("point"),
  }).toEqual({ proofs: "120", links: "118", functions: "117", points: "9" });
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

test("sessions whose work is not measured are counted beside exactly the figures the sessions source feeds", () => {
  const shown = besides(fixture({ unmeasured: 7 }));
  const named = [...shown]
    .filter(([, text]) => text.includes("not measured"))
    .map(([part]) => part)
    .sort();
  expect(named).toEqual(fedBy("sessions"));
  for (const part of named) expect(shown.get(part)).toMatch(/\b7\b/);
  expect(page(fixture()).figures.get("Agent work")?.lines).toHaveLength(2);
});

test("sessions not measured that are unknown are named beside the same figures, with no count", () => {
  const named = [...besides(fixture({ unmeasured: null }))]
    .filter(([, text]) => text.includes("not measured"))
    .map(([part]) => part)
    .sort();
  expect(named).toEqual(fedBy("sessions"));
  const lines = page(fixture({ unmeasured: null })).figures.get("Agent work")?.lines ?? [];
  expect(lines).toHaveLength(3);
  expect(lines[2]).not.toMatch(/\d/);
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

test("when the calls of a host of the window's sessions were not read, the model cost figure and the tool section name each such host, and do not say not read yet", () => {
  const cases = [
    { hosts: ["legion-vlx", "box-2"], words: "hosts whose calls were not read" },
    { hosts: ["legion-vlx"], words: "a host whose calls were not read" },
  ];
  const check = (text: string, hosts: string[], words: string) => ({
    named: hosts.filter((host) => text.includes(host)),
    words: text.includes(words),
    notReadYet: text.includes("not read yet"),
  });
  expect(
    cases.map(({ hosts, words }) => {
      const experiment = fixture({ toolsState: "notRead", unreadHosts: hosts });
      const view = render(createElement(ExperimentPage, { experiment }));
      const section =
        view.container.querySelector("[aria-labelledby='experiment-tools']")?.textContent ?? "";
      view.unmount();
      const figure = page(experiment).figures.get("Model cost")?.text ?? "";
      return {
        hosts,
        cost: experiment.cost,
        figure: check(figure, hosts, words),
        section: check(section, hosts, words),
      };
    })
  ).toEqual(
    cases.map(({ hosts }) => ({
      hosts,
      cost: null,
      figure: { named: hosts, words: true, notReadYet: false },
      section: { named: hosts, words: true, notReadYet: false },
    }))
  );
});

function showSurface(selection: Selection) {
  return render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(surface.Component, {
        selection,
        setSelection: () => {},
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
    receipt: { ...answer.receipt, scope: { kind: "all" } },
    experiments: [{ id: "wren-one", sessions: 4, repository: true }],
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
  const costReason = "the calls of host legion-vlx were not read";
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
