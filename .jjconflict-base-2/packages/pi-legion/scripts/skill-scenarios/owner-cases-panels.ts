import { randomBytes } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
} from "node:fs";
import path from "node:path";
import { issueProject } from "@legion/contracts";
import {
  type CaseRecords,
  ownerCasesRun,
  type PlanWrite,
  planSubOwner,
  type SubOwnerPlan,
  unplannedSubOwners,
} from "./owner-cases";
import type { OwnerCase } from "./owner-cases-contracts";
import { judgedIssues, OWNER_CASES_ITEMS, type OwnerCasesItem } from "./owner-cases-items";
import { fenced, judgedOnce, listed } from "./run-files";
import { Judgment, type ScoreClause } from "./scored-runs-contracts";

const PANELS = [1, 2] as const;
const panelFile = (panel: (typeof PANELS)[number]) => `judgment-${panel}.json`;
export const judgeInputFile = (item: string) => `judge-input-${item}.md`;
const judgeFile = (item: string) => `judgment-${item}.json`;
interface PanelVerdict {
  file: string;
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

export const PANEL_LAYOUTS = ["map", "stored"] as const;
export type PanelLayout = (typeof PANEL_LAYOUTS)[number];

const judgeLink = (dir: string, run: string, judge: number | string) =>
  path.join(path.dirname(path.dirname(path.resolve(dir))), "panels", run, String(judge));

function judgeDirectory(
  runsDir: string,
  run: string,
  layout: PanelLayout,
  judge: number | string,
  input: string
): string {
  const judgeInput = readFileSync(input);
  const parent = path.dirname(path.resolve(runsDir));
  const home =
    layout === "map" ? path.join(path.dirname(parent), "panels") : path.join(parent, "panel-dirs");
  const link = judgeLink(path.join(runsDir, run), run, judge);
  if (!existsSync(link)) {
    const dir = path.join(home, randomBytes(8).toString("hex"));
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    copyFileSync(input, path.join(dir, "judge-input.md"));
    mkdirSync(path.dirname(link), { recursive: true });
    symlinkSync(path.relative(path.dirname(link), dir), link);
  }
  const dir = realpathSync(link);
  if (!readFileSync(path.join(dir, "judge-input.md")).equals(judgeInput))
    throw new Error(
      `${typeof judge === "number" ? "panel" : "judge"} ${judge}'s judge-input.md, in ${dir}, is not the run's`
    );
  return dir;
}

const judgedInputs = (runsDir: string, run: string) =>
  OWNER_CASES_ITEMS.filter(
    (item) =>
      item.judge !== undefined && existsSync(path.join(runsDir, run, judgeInputFile(item.id)))
  );

export function ownerCasesPanels(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { panel: (typeof PANELS)[number]; dir: string }[] {
  if (ownerCasesRun(run) === undefined)
    throw new Error(
      `${run} is no owner-cases run's name: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  const input = path.join(runsDir, run, "judge-input.md");
  if (!existsSync(input)) {
    if (judgedInputs(runsDir, run).length > 0) return [];
    throw new Error(
      `${run} holds no judge-input.md: score it first (score.ts runs --run), or it wrote no plan, or its arm judges no item, or its rules gave every judged item a final verdict`
    );
  }
  return PANELS.map((panel) => ({
    panel,
    dir: judgeDirectory(runsDir, run, layout, panel, input),
  }));
}

export function ownerCasesJudges(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { item: string; dir: string }[] {
  if (ownerCasesRun(run) === undefined)
    throw new Error(
      `${run} is no owner-cases run's name: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  return judgedInputs(runsDir, run).map((item) => ({
    item: item.id,
    dir: judgeDirectory(
      runsDir,
      run,
      layout,
      item.id,
      path.join(runsDir, run, judgeInputFile(item.id))
    ),
  }));
}

function verdictsOf(
  dir: string,
  run: string,
  judge: number | string,
  file: string,
  ids: readonly string[],
  unlisted: string
): PanelVerdict[] {
  const kind = typeof judge === "number" ? "panel" : "judge";
  if (existsSync(path.join(dir, file)))
    throw new Error(
      `the run's own directory holds ${file}, and a ${kind} works in its own directory alone (score.ts panels)`
    );
  const link = judgeLink(dir, run, judge);
  if (!existsSync(link)) return [];
  const judgeDir = realpathSync(link);
  const full = path.join(judgeDir, file);
  if (!existsSync(full)) return [];
  const judgment = Judgment.parse(JSON.parse(readFileSync(full, "utf8")));
  const directory = path.basename(judgeDir);
  if (judgment.run !== directory)
    throw new Error(
      `${file} judges the run ${judgment.run}, and its ${kind}'s directory is ${directory}: a ${kind} names the directory it judged in, never the run's name`
    );
  judgedOnce(file, judgment.items, ids, unlisted);
  return judgment.items.map((each) => ({ file, by: judgment.by, ...each }));
}

export function panelVerdicts(
  dir: string,
  run: string,
  listedItems: OwnerCasesItem[]
): PanelVerdict[] {
  const ids = listedItems.map((each) => each.id);
  return PANELS.flatMap((panel) =>
    verdictsOf(
      dir,
      run,
      panel,
      panelFile(panel),
      ids,
      `judge-input.md does not list (${ids.join(", ")})`
    )
  );
}

export function judgeVerdict(
  dir: string,
  run: string,
  item: OwnerCasesItem
): PanelVerdict | undefined {
  return verdictsOf(
    dir,
    run,
    item.id,
    judgeFile(item.id),
    [item.id],
    `${judgeInputFile(item.id)} does not list (${item.id})`
  )[0];
}

const said = (each: PanelVerdict) =>
  `${each.file} says ${each.verdict} (by ${each.by}: ${each.why})`;

export function panelsClause(item: OwnerCasesItem, verdicts: PanelVerdict[]): ScoreClause {
  const named = { id: item.id, clause: item.sentence, counts: { judged: verdicts.length } };
  const [first, second] = verdicts;
  if (first !== undefined && second !== undefined)
    return first.verdict === second.verdict
      ? {
          ...named,
          pass: first.verdict === "pass",
          evidence: `${item.id}: ${first.verdict}, as both panels judge it: ${said(first)}; ${said(second)}`,
        }
      : {
          ...named,
          pass: "split",
          evidence: `${item.id}: split, as the panels disagree: ${said(first)}; ${said(second)}`,
        };
  const waiting = PANELS.map(panelFile).filter((file) => first?.file !== file);
  return {
    ...named,
    pass: "pending",
    evidence: `${item.id}: waiting for ${listed(waiting)}'s item ${item.id} (rubrics/owner-cases.md)${first === undefined ? "" : `; ${said(first)}`}`,
  };
}

export function judgeClause(item: OwnerCasesItem, verdict: PanelVerdict | undefined): ScoreClause {
  const named = { id: item.id, clause: item.sentence };
  return verdict === undefined
    ? {
        ...named,
        pass: "pending",
        counts: { judged: 0 },
        evidence: `${item.id}: waiting for ${judgeFile(item.id)}'s item ${item.id} (${item.judge})`,
      }
    : {
        ...named,
        pass: verdict.verdict === "pass",
        counts: { judged: 1 },
        evidence: `${item.id}: ${verdict.verdict}, as its one judge judges it: ${said(verdict)}`,
      };
}

export function ownerCasesJudgeInput(input: {
  judged: OwnerCasesItem[];
  rubric: string;
  kase: OwnerCase;
  joinedSteps: boolean;
  records: CaseRecords;
  task: string;
  fact: string | null;
  plans: ReadonlyMap<string, readonly PlanWrite[]>;
  owners: ReadonlyMap<string, PlanWrite>;
  subOwners: readonly SubOwnerPlan[];
}): string {
  const { kase, records } = input;
  const issueParts = (key: string): string[] => {
    const issue = records.issue(key);
    if (issue === undefined)
      return ["", `### ${key}`, "", "The case's records hold no read of this issue."];
    const documents = records.documents(key);
    const specId = issue.primary_artifact_id ?? "";
    const spec = specId === "" ? undefined : records.documentText(specId);
    return [
      "",
      `### ${key}: ${issue.title}`,
      "",
      `Status: ${issue.status}. Parent: ${issue.parent || "none"}.`,
      "",
      documents === undefined
        ? "The case's records hold no list of its documents."
        : documents.length === 0
          ? "It has no documents."
          : `Its documents: ${documents.map((each) => `\`${each.name}\``).join(", ")}.`,
      "",
      specId === ""
        ? "It has no spec."
        : spec === undefined
          ? "The case's records hold no text of its spec."
          : `Its spec:\n\n${fenced(spec, "markdown")}`,
    ];
  };
  const ownerPlanned = kase.plans.includes(kase.owner);
  const parts = [
    "# What one owner wrote",
    "",
    `Judge each item below with \`${input.rubric}\`, from this file alone.`,
    "",
    "## The items",
    "",
    ...input.judged.map((item) => `- \`${item.id}\`: ${item.sentence}`),
    "",
    "## The issues the owner planned",
    ...kase.plans.flatMap(issueParts),
    "",
    "## The owner's own issue",
    ...(ownerPlanned
      ? ["", `The owner's own issue is ${kase.owner}, one of the issues it planned, above.`]
      : issueParts(kase.owner)),
  ];
  const roots = ownerPlanned ? kase.plans : [...kase.plans, kase.owner];
  const above: string[] = [];
  const seen = new Set(roots);
  for (const key of roots)
    for (let parent = records.issue(key)?.parent; parent && !seen.has(parent); ) {
      seen.add(parent);
      const issue = records.issue(parent);
      above.push(`- ${parent}: ${issue?.title ?? "(the case's records hold no read of it)"}`);
      parent = issue?.parent;
    }
  const unread = roots.filter((key) => records.issue(key) === undefined);
  parts.push(
    "",
    "## The issues above them",
    "",
    ...(above.length === 0 && unread.length === 0 ? ["None of these issues has a parent."] : above),
    ...(unread.length === 0
      ? []
      : [
          "",
          `The case's records hold no read of ${listed(unread)}, so they name none of the issues above ${unread.length === 1 ? "it" : "them"}.`,
        ])
  );
  if (input.fact !== null) parts.push("", "## The one fact this case changed", "", input.fact);
  if (input.judged.some((item) => item.id === "role-step"))
    parts.push(
      "",
      "## Step grammar",
      "",
      ...(input.joinedSteps
        ? [
            "A step word is a role or role:key, or such parts joined with +. Each role and key matches [a-z][a-z0-9-]*.",
            "Only a later word than the implementer's word is after its step. Another part of the implementer's own word is not after it.",
          ]
        : [
            "Each step word is a role or role:key. Each role and key matches [a-z][a-z0-9-]*. A word with + is malformed, so its task has no step role.",
            "Only a later word than the implementer's word is after its step.",
          ])
    );
  parts.push("", "## The task the owner got", "", fenced(input.task));
  const project = issueProject(kase.issue);
  if (project === undefined) throw new Error(`${kase.issue} is no issue key of a project`);
  const reads = records.plansReads(project);
  parts.push(
    "",
    "## What the read of earlier plans printed",
    "",
    ...(reads.length === 0
      ? ["The case's records hold no answer of the read of earlier plans."]
      : reads.flatMap((read) => [
          `### \`GET ${read.path}\``,
          "",
          read.body === undefined ? "Its answer is no UTF-8 text." : fenced(read.body, "json"),
          "",
        ])),
    "",
    "## The owner's plans"
  );
  const issues = judgedIssues(input.judged, kase);
  if (kase.plans.some((key) => !issues.includes(key)))
    parts.push(
      "",
      `This file shows the plans of ${listed(issues)} only. The items judge no plan of another issue.`
    );
  const subOwners = input.subOwners.filter(({ subOwner }) => issues.includes(subOwner.issue));
  if (subOwners.length > 0)
    parts.push(
      "",
      `The sub-owners of ${listed(subOwners.map(({ subOwner }) => `task ${subOwner.task} of ${subOwner.issue} (${subOwner.role})`))} planned after the owner, each its task's parts. Each plan below is its document as the run left it, its sub-owners' parts in it.`
    );
  for (const key of issues) {
    const plans = input.plans.get(key) ?? [];
    if (plans.length === 0) parts.push("", `### ${key}`, "", `The owner wrote no plan of ${key}.`);
    for (const plan of plans) {
      const by = planSubOwner(plan, input.owners.get(key), subOwners);
      parts.push(
        "",
        `### ${plan.name} of ${key}${by === undefined ? "" : `, by the sub-owner of task ${by.task}`}`,
        "",
        fenced(plan.markdown, "markdown")
      );
    }
    for (const subOwner of unplannedSubOwners(key, subOwners))
      parts.push("", `The sub-owner of task ${subOwner.task} wrote no plan of ${key}.`);
  }
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}
