/*
 * The driver of check `c-api` (verification v38, dispatch://INFRA-9398): for the Experiment page it
 * reads every number the page's reader gives and the same number from the version 2 route, at one
 * cutoff, and it checks the rules of INFRA-2946 that the API design lists for each route.
 *
 * Run it against a server and the read model that server reads:
 *
 *   bun conformance/experiment-api.ts --base http://127.0.0.1:8788 --model <read model .sqlite> \
 *     --experiment <KEY>/experiment:<id> --from 2026-12-26T00:00:00Z --to 2026-12-27T00:00:00Z
 *
 * `--mutate <RFC 6901 pointer>` is the negative control: it changes that one value of the API's
 * answer before the comparison, so a run that passes with the change has a blind spot. The run
 * then exits non-zero whatever happens, and says which of the three it is: the comparison caught
 * the change, the member is not compared, or the change went through a compared member unseen.
 */

import { openReadModel, type ReadModel } from "../server/model";
import { type Experiment, experimentSchema } from "../server/surfaces/experiment/contract";
import { readExperiment } from "../server/surfaces/experiment/read";
import { withExperimentSelection } from "../server/surfaces/experiment/window";
import { experimentScopeOf } from "../shared/contract";
import { formatExperimentTime, utcNanos } from "../shared/experiment-window";
import { type Comparison, compare } from "./compare";
import { type Json, mutate, type Scalar } from "./pointer";
import {
  type Answer,
  checkRules,
  member,
  publishedOperation,
  type Read,
  type RuleCheck,
} from "./routes";
import { canonicalInstant, showValue } from "./values";

/**
 * Where the page's own numbers come from. The INFRA-2946 rule checks stay over HTTP: they are
 * about the HTTP surface, not about the numbers.
 */
export interface Oracle {
  /** What the report calls this reading. */
  name: string;
  read(): Promise<{ experiment: Experiment } | { fault: string }>;
}

export interface Options {
  base: URL;
  /** `<KEY>/experiment:<id>` for a project's label, or the ID of a top-level experiment. */
  experiment: string;
  from: string;
  to: string;
  caller?: string | null;
  mutate?: string | null;
  /** The page's numbers. */
  oracle: Oracle;
}

export interface Outcome {
  ok: boolean;
  report: string;
}

/**
 * The page's numbers from `readExperiment` in process, over the read model the server reads, with
 * the selection the page asked for: the scope its `experiment` value names and the exact window.
 * The version 2 routes map the same reader's answer, so a difference is the mapping's. The reader
 * is configured as the v2 item configures it: a label with its own `<KEY>`, and a bare ID with
 * `configured`, the server's `ACTIVITY_EXPERIMENT_PROJECT`.
 */
export function readerOracle(
  model: ReadModel,
  selection: { experiment: string; from: string; to: string },
  configured: string | undefined
): Oracle {
  const scope = experimentScopeOf([selection.experiment]);
  const project = scope.kind === "label" ? scope.project : configured;
  const name = `readExperiment in process, experiment ${selection.experiment}, project ${project ?? "none"}`;
  const [from, to] = [utcNanos(selection.from), utcNanos(selection.to)];
  if (typeof from === "string" || typeof to === "string")
    return {
      name,
      read: async () => ({
        fault: `the window is not two RFC 3339 times: ${typeof from === "string" ? from : to}`,
      }),
    };
  const window = { from: formatExperimentTime(from), to: formatExperimentTime(to) };
  return {
    name,
    read: async () => {
      let read: Experiment;
      try {
        read = withExperimentSelection(model, { scope, window }, (selected) =>
          readExperiment(model.db, selected, { project })
        );
      } catch (error) {
        return {
          fault: `the page's reader refuses: ${error instanceof Error ? error.message : String(error)}`,
        };
      }
      const parsed = experimentSchema.safeParse(read);
      return parsed.success
        ? { experiment: parsed.data }
        : {
            fault: `the page's reader does not keep its own contract: ${parsed.error.issues[0]?.message ?? "unknown"}`,
          };
    },
  };
}

/** The page's query value, and the version 2 route that answers the same experiment. */
export function routesOf(experiment: string): {
  item: string;
  collection: string | null;
  label: string | null;
} {
  const slash = experiment.indexOf("/");
  if (slash === -1)
    return { item: `/api/v2/activity/experiments/${experiment}`, collection: null, label: null };
  const project = experiment.slice(0, slash);
  const label = experiment.slice(slash + 1);
  return {
    item: `/api/v2/projects/${project}/activity/experiments/${encodeURIComponent(label)}`,
    collection: `/api/v2/projects/${project}/activity/experiments`,
    label,
  };
}

function reader(base: URL, caller: string | null | undefined): Read {
  return async (path, query) => {
    const url = new URL(path, base);
    url.search = query;
    const response = await fetch(url, {
      headers: {
        Accept: "application/json",
        ...(caller === null || caller === undefined ? {} : { "Tailscale-User-Login": caller }),
      },
    });
    const body = await response.text();
    let parsed: Json;
    try {
      parsed = JSON.parse(body) as Json;
    } catch {
      parsed = body;
    }
    return {
      status: response.status,
      contentType: response.headers.get("Content-Type") ?? "",
      body: parsed,
    };
  };
}

interface Cutoff {
  held: boolean;
  lines: string[];
}

/** The data set a page reading was taken from. */
const pageCutoff = (page: Experiment) => ({
  id: page.receipt.generation,
  publishedAt: page.receipt.publishedAt,
});

/**
 * One cutoff, from three readings. The answer's own cutoff decides: its receipt where it carries
 * one, else the publication time its `sources.sessions` carries, which the reader takes from the
 * same receipt. The page is read on both sides of the API read as the control that the read model
 * did not move under the run; without it, one publication between the two reads would read as a
 * difference between the page and the API.
 */
function cutoffOf(before: Experiment, api: Answer, after: Experiment): Cutoff {
  const lines: string[] = [];
  const [first, second] = [pageCutoff(before), pageCutoff(after)];
  if (first.id !== second.id || first.publishedAt !== second.publishedAt) {
    lines.push(
      `the data changed during the run: the page read ${first.id} (published ${first.publishedAt}) before the API read and ${second.id} (published ${second.publishedAt}) after it`
    );
    return { held: false, lines };
  }
  lines.push(
    `the page read ${first.id}, published ${first.publishedAt}, before and after the API read`
  );
  const receipt = member(api.body, "receipt");
  const answered =
    typeof member(receipt, "generation") === "string"
      ? {
          id: String(member(receipt, "generation")),
          publishedAt: String(member(receipt, "published_at") ?? ""),
        }
      : null;
  if (answered !== null) {
    if (answered.id !== first.id) {
      lines.push(
        `the API answers generation ${answered.id}, not the page's ${first.id}: the two answers are two data sets`
      );
      return { held: false, lines };
    }
    lines.push(`the API's own receipt names the same generation ${answered.id}`);
    return { held: true, lines };
  }
  const published = member(member(member(api.body, "sources"), "sessions"), "published_at");
  if (typeof published !== "string") {
    lines.push(
      "the API's answer names no cutoff of its own: it carries neither a receipt nor a session publication time, so the driver cannot tell its data set from the page's"
    );
    return { held: false, lines };
  }
  if (
    (canonicalInstant(published) ?? published) !==
    (canonicalInstant(first.publishedAt) ?? first.publishedAt)
  ) {
    lines.push(
      `the API's sessions were published at ${published} and the page's generation at ${first.publishedAt}: the two answers are two data sets`
    );
    return { held: false, lines };
  }
  lines.push(
    `the answer carries no receipt; its sources.sessions.published_at ${published} is the page's own publication time (server/surfaces/experiment/v2-reader.ts takes it from the same receipt)`
  );
  return { held: true, lines };
}

/**
 * Whether the comparison saw the one change. Only a member that differs with the change and not
 * without it counts: a difference the answer already had, such as a row order the two sides rank
 * by different rules, would otherwise read as catching any change at all.
 */
function mutationVerdict(
  comparison: Comparison,
  unchanged: Comparison,
  pointer: string,
  from: Scalar,
  to: Scalar
): string {
  const already = new Set(
    unchanged.members.filter((held) => held.verdict === "different").map((held) => held.member)
  );
  const fresh = comparison.members.filter(
    (held) => held.verdict === "different" && !already.has(held.member)
  );
  const caught = fresh.filter(
    (held) => held.pointer === pointer || pointer.startsWith(`${held.pointer}/`)
  );
  if (caught.length > 0)
    return `the mutation control works: ${showValue(from)} changed to ${showValue(to)} at ${pointer} and the comparison fails at ${caught.map((held) => held.member).join(", ")}`;
  if (comparison.keys.includes(pointer)) {
    const row = pointer.slice(0, pointer.lastIndexOf("/"));
    const unjoined = fresh.filter(
      (held) => held.pointer === "" || held.pointer.startsWith(`${row}/`)
    );
    return unjoined.length > 0
      ? `the mutation control works: ${showValue(from)} changed to ${showValue(to)} at ${pointer}, the key that joins the rows, and the comparison fails at ${unjoined.map((held) => held.member).join(", ")}`
      : `not compared: ${pointer} is read only as the key that joins the two sides' rows, and the change did not move a row`;
  }
  const covering = comparison.members.find(
    (held) =>
      held.pointer !== "" && (held.pointer === pointer || pointer.startsWith(`${held.pointer}/`))
  );
  if (covering === undefined) return `not compared: no rule of the driver reads ${pointer}`;
  if (covering.verdict === "not compared" || covering.verdict === "unknown")
    return `not compared: ${pointer} is part of ${covering.member}, which the driver does not compare (${covering.detail ?? ""})`;
  if (already.has(covering.member))
    return `not shown: ${pointer} is inside ${covering.member}, which differs without the change too, so the change cannot show there`;
  return `not compared: ${pointer} is inside ${covering.member}, which the driver compares as ${covering.kind}, and the change does not show there`;
}

const countOf = (comparison: Comparison, verdict: string) =>
  comparison.members.filter((member) => member.verdict === verdict).length;

function render(parts: {
  options: Options;
  item: string;
  oracle: string;
  cutoff: Cutoff;
  comparison: Comparison;
  rules: RuleCheck[];
  notes: string[];
  mutation: string | null;
  ok: boolean;
}): string {
  const { comparison, rules } = parts;
  const lines = [
    `Experiment API conformance (check c-api), ${parts.options.base.href}`,
    `experiment ${parts.options.experiment}, window ${parts.options.from} to ${parts.options.to}`,
    `page: ${parts.oracle}   API: GET ${parts.item}`,
    "a duration is the page's whole millisecond against the answer's exact decimal; a dollar amount is each side rounded to six places",
    "",
    "Cutoff",
    ...parts.cutoff.lines.map((line) => `  ${line}`),
    "",
    `Members: ${countOf(comparison, "same")} equal, ${countOf(comparison, "different")} different, ${countOf(comparison, "unknown")} unknown to the API, ${countOf(comparison, "not compared")} not compared, ${comparison.keys.length} read as a row key`,
  ];
  for (const member of comparison.members) {
    if (member.verdict === "same")
      lines.push(`  equal        ${member.member} = ${showValue(member.api ?? null)}`);
    else if (member.verdict === "different")
      lines.push(
        `  DIFFERENT    ${member.member}: ${member.detail ?? `the page shows ${showValue(member.page ?? null)}, the API answers ${showValue(member.api ?? null)}`}`
      );
    else if (member.verdict === "unknown")
      lines.push(`  UNKNOWN      ${member.member}: ${member.detail ?? ""}`);
    else lines.push(`  not compared ${member.member}: ${member.detail ?? ""}`);
  }
  if (comparison.unexplained.length > 0) {
    lines.push(
      "",
      `Members of the answer that no rule accounts for: ${comparison.unexplained.length}`
    );
    for (const pointer of comparison.unexplained) lines.push(`  UNEXPLAINED  ${pointer}`);
  }
  if (comparison.unread.length > 0) {
    lines.push("", `Numbers the page shows that no rule reads: ${comparison.unread.length}`);
    for (const shape of comparison.unread) lines.push(`  UNREAD       ${shape}`);
  }
  lines.push("", "Rules of INFRA-2946");
  for (const check of rules)
    lines.push(
      `  ${check.result === "pass" ? "pass" : check.result === "fail" ? "FAIL" : "UNKNOWN"}  ${check.rule} [${check.route}]: ${check.detail}`
    );
  if (parts.notes.length > 0) {
    lines.push("", "Notes");
    for (const note of parts.notes) lines.push(`  ${note}`);
  }
  if (parts.mutation !== null) lines.push("", "Mutation control", `  ${parts.mutation}`);
  lines.push("", parts.ok ? "Result: PASSED" : "Result: FAILED");
  return lines.join("\n");
}

/** Whether the document says the route reads the query key; a route refuses one it does not. */
function declares(document: Json, path: string, key: string): boolean {
  const parameters = member(publishedOperation(document, path), "parameters");
  return (
    Array.isArray(parameters) &&
    parameters.some((given) => member(given, "name") === key && member(given, "in") === "query")
  );
}

/**
 * The claim T5b's parity driver rests on: the page's own selection and the route's selection hold
 * the same sessions. It is a check of its own, not something the member comparison implies.
 */
function selectionCheck(experiment: string, item: string, comparison: Comparison): RuleCheck {
  const rule = `the page's experiment=${experiment} and the route hold the same sessions`;
  const faults = comparison.members.filter(
    (held) =>
      held.verdict === "different" &&
      (held.member === "total.sessions" ||
        held.member.startsWith("sessions[") ||
        /^roles\[[^\]]*\]\.top/.test(held.member))
  );
  const counted = comparison.members.find((held) => held.member === "total.sessions");
  return {
    rule,
    route: item,
    result: faults.length === 0 ? "pass" : "fail",
    detail:
      faults.length === 0
        ? `both hold ${showValue(counted?.api ?? null)} sessions and the same session rows`
        : faults
            .slice(0, 5)
            .map((held) => `${held.member}: ${held.detail ?? "the two sides differ"}`)
            .join("; "),
  };
}

export async function run(options: Options): Promise<Outcome> {
  const read = reader(options.base, options.caller);
  const { item, collection } = routesOf(options.experiment);
  const window = `from=${encodeURIComponent(options.from)}&to=${encodeURIComponent(options.to)}`;
  const { oracle } = options;
  const notes: string[] = [];

  const document = await read("/api/v2/openapi", "");
  const before = await oracle.read();
  const asked = declares(document.body, item, "include") ? `${window}&include=sessions` : window;
  const answer = await read(item, asked);
  const after = await oracle.read();
  if (asked === window)
    notes.push(
      `the document declares no include key for ${item}, so the run asked for the window alone`
    );

  const pageBefore = "experiment" in before ? before.experiment : null;
  const pageAfter = "experiment" in after ? after.experiment : null;
  const faults: string[] = [];
  if ("fault" in before) faults.push(before.fault);
  if ("fault" in after) faults.push(after.fault);
  for (const [what, got] of [
    ["the item route", answer],
    ["the /api/v2/openapi document", document],
  ] as const)
    if (got.status !== 200)
      faults.push(`${what} answers ${got.status}: ${JSON.stringify(got.body).slice(0, 300)}`);

  const cutoff =
    pageBefore === null || pageAfter === null
      ? { held: false, lines: ["the page's own numbers were not read, so there is no cutoff"] }
      : cutoffOf(pageBefore, answer, pageAfter);

  const head = [
    `Experiment API conformance (check c-api), ${options.base.href}`,
    `experiment ${options.experiment}, window ${options.from} to ${options.to}`,
    `page: ${oracle.name}   API: GET ${item}`,
  ];
  if (pageBefore === null || faults.length > 0 || !cutoff.held)
    return {
      ok: false,
      report: [
        ...head,
        "",
        "Cutoff",
        ...cutoff.lines.map((line) => `  ${line}`),
        ...(faults.length > 0 ? ["", "Reads", ...faults.map((fault) => `  FAILED ${fault}`)] : []),
        "",
        "The driver compared nothing: the two answers must come from one read of one data set.",
        "Result: FAILED",
      ].join("\n"),
    };

  const changed =
    options.mutate === null || options.mutate === undefined
      ? null
      : mutate(answer.body, options.mutate);
  const compared: Answer = changed === null ? answer : { ...answer, body: changed.document };
  const comparison = compare(compared.body, pageBefore);

  const rules = await checkRules(read, {
    collection,
    item,
    from: options.from,
    to: options.to,
    document: document.body,
    itemAnswer: compared,
  });
  if (collection === null)
    notes.push(
      "this run reads a top-level experiment; the design serves the collection under a project key, so the list's own rules and the paging rules are not checked here"
    );

  rules.push(selectionCheck(options.experiment, item, comparison));
  const mutation =
    changed === null
      ? null
      : mutationVerdict(
          comparison,
          compare(answer.body, pageBefore),
          options.mutate ?? "",
          changed.from,
          changed.to
        );
  const ok =
    changed === null &&
    comparison.members.every((member) => member.verdict !== "different") &&
    comparison.unexplained.length === 0 &&
    comparison.unread.length === 0 &&
    rules.every((check) => check.result === "pass");
  return {
    ok,
    report: render({
      options,
      item,
      oracle: oracle.name,
      cutoff,
      comparison,
      rules,
      notes,
      mutation,
      ok,
    }),
  };
}

const usage = `Read the Experiment page's numbers and the version 2 route's numbers at one cutoff and compare them.

  bun conformance/experiment-api.ts --base <url> --model <path> --experiment <value> --from <time> --to <time>

  --base <url>          the server, such as http://127.0.0.1:8788
  --model <path>        the read model (.sqlite) the server reads; the page's numbers are read from it
                        in process, with readExperiment
  --project <KEY>       the project of a bare ID's merge and grade facts, as the server's
                        ACTIVITY_EXPERIMENT_PROJECT names it; that variable by default. A label
                        reads its own <KEY>'s facts, as the version 2 item does
  --experiment <value>  <KEY>/experiment:<id> for a project's label, or <id> for a top-level experiment
  --from, --to          the window, RFC 3339, half-open, 7 days at most
  --caller <login>      the Tailscale-User-Login header an authenticated preview needs
  --mutate <pointer>    the negative control: change that one value (RFC 6901) of the API's answer
                        before the comparison. The run then fails, and says whether the comparison
                        caught the change or the member is not compared.

It exits 0 when every member the page shows equals the API's, every member of the answer is
compared or named as not compared, and each rule of INFRA-2946 that the API design lists holds.`;

export async function main(argv: readonly string[]): Promise<number> {
  const given: Record<string, string> = {};
  for (let at = 0; at < argv.length; at += 1) {
    const name = argv[at] ?? "";
    if (name === "--help" || name === "-h") {
      console.log(usage);
      return 0;
    }
    if (!name.startsWith("--")) {
      console.error(`Unknown argument ${name}.\n\n${usage}`);
      return 2;
    }
    const value = argv[at + 1];
    if (value === undefined) {
      console.error(`${name} needs a value.\n\n${usage}`);
      return 2;
    }
    given[name.slice(2)] = value;
    at += 1;
  }
  const missing = ["base", "model", "experiment", "from", "to"].filter(
    (name) => given[name] === undefined
  );
  if (missing.length > 0) {
    console.error(`Give ${missing.map((name) => `--${name}`).join(", ")}.\n\n${usage}`);
    return 2;
  }
  const selection = {
    experiment: given.experiment ?? "",
    from: given.from ?? "",
    to: given.to ?? "",
  };
  const model = openReadModel(given.model ?? "");
  let outcome: Outcome;
  try {
    outcome = await run({
      ...selection,
      base: new URL(given.base ?? ""),
      caller: given.caller ?? null,
      mutate: given.mutate ?? null,
      oracle: readerOracle(
        model,
        selection,
        given.project ?? (process.env.ACTIVITY_EXPERIMENT_PROJECT || undefined)
      ),
    });
  } finally {
    model.close();
  }
  console.log(outcome.report);
  return outcome.ok ? 0 : 1;
}

if (import.meta.main) process.exit(await main(Bun.argv.slice(2)));
