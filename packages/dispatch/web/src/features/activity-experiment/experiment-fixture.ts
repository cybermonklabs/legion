import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { PageOfIssueRow } from "@legion/contracts/dispatch-api-v2";

import { type ExperimentAnswer, experimentAnswerOf } from "./experiment-read";

export const CONTRACT_CASES = [
  "before-after",
  "grades",
  "list",
  "no-store",
  "no-store-compared",
  "not-covered",
  "one-experiment",
  "read-short",
  "two-experiments",
] as const;

export type ContractName = (typeof CONTRACT_CASES)[number];

export interface ContractCase {
  readonly answer: PageOfIssueRow;
  readonly request: string;
}

export function contractPath(name: ContractName): string {
  return fileURLToPath(
    new URL(
      `../../../../../envoy/internal/dispatch/activityexperiment/testdata/contract/${name}.json`,
      import.meta.url
    )
  );
}

export function contractCase(name: ContractName): ContractCase {
  return JSON.parse(readFileSync(contractPath(name), "utf8"));
}

export function requestQuery(contract: ContractCase): URLSearchParams {
  const target = contract.request.replace(/^GET /, "");
  return new URL(target, "http://dispatch.test").searchParams;
}

export function contractAnswer(name: ContractName): ExperimentAnswer {
  const contract = contractCase(name);
  const query = requestQuery(contract);
  const from = query.get("from") ?? contract.answer.window.from;
  const to = query.get("to") ?? contract.answer.window.to;
  return experimentAnswerOf(contract.answer, query.getAll("label"), { from, to });
}
