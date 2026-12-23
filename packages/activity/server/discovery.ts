import { type AskDependencies, evidenceGuide, type Row, readonlySelect, sqlGuide } from "./ask";
import type { DiscoveryRun, DiscoveryStore, Episode } from "./discovery-store";
import answeredWait from "./sql/discovery/answered-wait.sql" with { type: "text" };
import checkGap from "./sql/discovery/check-gap.sql" with { type: "text" };
import estimatedCost from "./sql/discovery/estimated-cost.sql" with { type: "text" };
import reviewReceipts from "./sql/discovery/review-receipts.sql" with { type: "text" };
import unlinkedSession from "./sql/discovery/unlinked-session.sql" with { type: "text" };

type Check = { id: string; question: string; sql: string };
const perCheck = 5;
const issueRef = /^[A-Z][A-Z0-9]*-\d+(?:\/ask\/[\da-f-]{36})?$/;
const agentRef = /^agent\/[\da-f-]{36}$/;
const githubRef =
  /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/(?:pull\/\d+(?:#pullrequestreview-\d+)?|actions\/runs\/\d+(?:\/attempts\/\d+)?)$/;

function evidenceURL(ref: unknown, dispatch: URL): string | undefined {
  if (typeof ref !== "string") return;
  if (githubRef.test(ref)) return ref;
  if (issueRef.test(ref)) return new URL(`issues/${ref.replace("/ask/", "/asks/")}`, dispatch).href;
  if (agentRef.test(ref)) return new URL(`agents/${ref.slice(6)}/live`, dispatch).href;
}

function decode(row: Row, check: Check, from: string, to: string, dispatch: URL): Episode {
  const { episode_key, title, reason, occurred_at, evidence, other_evidence } = row;
  const first = evidenceURL(evidence, dispatch);
  const other = evidenceURL(other_evidence, dispatch);
  const when =
    typeof occurred_at === "string"
      ? Date.parse(
          /(?:Z|[+-]\d{2}:\d{2})$/.test(occurred_at)
            ? occurred_at
            : `${occurred_at.replace(" ", "T")}Z`
        )
      : NaN;
  if (
    typeof episode_key !== "string" ||
    !episode_key ||
    episode_key.length > 320 ||
    typeof title !== "string" ||
    typeof reason !== "string" ||
    !title.trim() ||
    !reason.trim() ||
    !first ||
    !Number.isFinite(when) ||
    when < Date.parse(from) ||
    when >= Date.parse(to)
  ) {
    throw new Error("An episode lacked a valid time, explanation or evidence link.");
  }
  return {
    key: `${check.id}:${episode_key}`,
    title: title.slice(0, 120),
    reason: reason.slice(0, 420),
    occurredAt: new Date(when).toISOString(),
    evidence: [
      { label: "Source record", url: first },
      ...(other && first !== other ? [{ label: "Related record", url: other }] : []),
    ],
  };
}

const fixedChecks: Check[] = [
  {
    id: "unlinked-session",
    question: "Which long transcript spans have no matching issue tie in recent records?",
    sql: unlinkedSession,
  },
  {
    id: "answered-wait",
    question: "Which answered asks still appear open in the wait view?",
    sql: answeredWait,
  },
  {
    id: "review-receipts",
    question: "Which pull requests received at least eight separate reviews?",
    sql: reviewReceipts,
  },
  {
    id: "estimated-cost",
    question: "Which sessions had a sharp increase in hourly estimated transcript cost?",
    sql: estimatedCost,
  },
  {
    id: "check-gap",
    question: "Where were two attempts of the same check more than an hour apart?",
    sql: checkGap,
  },
];

async function propose(deps: AskDependencies, from: string, to: string): Promise<Check[]> {
  const schema = await deps.schema();
  const answer = await deps.complete(
    `${evidenceGuide}\n${sqlGuide}\nPublic schema:\n${schema}`,
    `Propose exactly two focused exploratory reads for the time window [${from}, ${to}). Look for unusual, actionable activity, not diagnosed problems. Do not repeat reviews per PR, CI rerun gaps, asks answered vs waits, cost increases, or sessions without recent ties. JSON {"checks":[{"question":"…","sql":"…"}]}. SQL rows must have String episode_key (stable native ID), String title, String reason (one short recorded fact, with its source attribution when reported rather than measured), occurred_at (UTC time within the window), and String evidence (existing GitHub PR/review/run URL or Dispatch issue or ask path, derived from the row); optional String other_evidence. Return at most ${perCheck} rows. No raw transcript or review bodies.`
  );
  if (
    !answer ||
    typeof answer !== "object" ||
    !("checks" in answer) ||
    !Array.isArray(answer.checks) ||
    answer.checks.length !== 2
  )
    throw new Error("The model did not propose two checks.");
  return answer.checks.map((check: unknown) => {
    if (
      !check ||
      typeof check !== "object" ||
      !("question" in check) ||
      typeof check.question !== "string" ||
      !("sql" in check) ||
      typeof check.sql !== "string"
    )
      throw new Error("The model proposed a malformed check.");
    return {
      id: "explore",
      question: check.question.slice(0, 200),
      sql: readonlySelect(check.sql),
    };
  });
}

export async function discover(
  deps: AskDependencies,
  store: DiscoveryStore,
  dispatch: URL,
  end = new Date()
) {
  const to = end.toISOString();
  const from = new Date(end.getTime() - 24 * 60 * 60_000).toISOString();
  const run: DiscoveryRun = { from, to, added: 0, checks: [] };
  const scan = async (checks: Check[], parameters?: Record<string, string>) => {
    for (const check of checks) {
      try {
        const rows = await deps.query(
          `SELECT * FROM (\n${check.sql}\n) LIMIT ${perCheck}`,
          perCheck,
          undefined,
          parameters
        );
        const episodes: Episode[] = [];
        let badRows = 0;
        for (const row of rows) {
          try {
            episodes.push(decode(row, check, from, to, dispatch));
          } catch {
            badRows++;
          }
        }
        run.added += store.record(episodes);
        run.checks.push({
          question: check.question,
          hits: episodes.length,
          error: badRows ? `${badRows} returned rows lacked valid evidence.` : undefined,
        });
      } catch (error) {
        const detail = error instanceof Error ? error.message : "Unknown error";
        run.checks.push({ question: check.question, error: detail });
      }
    }
  };
  await scan(fixedChecks, {
    from: from.slice(0, -1).replace("T", " "),
    to: to.slice(0, -1).replace("T", " "),
  });
  try {
    await scan(await propose(deps, from, to));
  } catch (error) {
    run.checks.push({
      question: "Model-proposed checks",
      error: error instanceof Error ? error.message : "No proposals returned",
    });
  }
  store.recordRun(run);
  return run;
}
