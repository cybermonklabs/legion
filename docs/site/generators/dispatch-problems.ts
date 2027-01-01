#!/usr/bin/env bun
import { repoPaths } from "../repo-paths.ts";
import { inline, writePage } from "./lib/markdown.ts";
import { readTable } from "./lib/reference.ts";

const fields = ["code", "status", "title", "type", "meaning"] as const;
type ProblemType = Record<(typeof fields)[number], string>;

const problemTypes = readTable(
  "envoy-dispatch",
  ["problem-types"],
  "items",
  fields
) as ProblemType[];

const page = `${repoPaths.docs_site}${repoPaths.docs_base}/dispatch/reference/problems/`;
const misnamed = problemTypes.flatMap(({ code, type }) => {
  const want = `${page}#${code.toLowerCase()}`;
  return type === want ? [] : [`${code} has type ${type}, want ${want}`];
});
if (misnamed.length > 0) {
  throw new Error(
    `envoy-dispatch problem-types names a type that is not its code's heading on this page:\n  ${misnamed.join("\n  ")}`
  );
}

function render(): string {
  const ofTheCall = problemTypes
    .filter(({ status }) => status === "*")
    .map(({ code }) => `\`${code}\``)
    .join(", ");
  const lines = [
    `Dispatch refuses a \`/api/v2\` call with a problem (RFC 9457), served as \`application/problem+json\`. Its \`type\` is the address of the code's entry on this page, its \`status\` is the HTTP status, its \`title\` is that status's text, and its \`detail\` equals its \`error\`. A code whose status changes from call to call (${ofTheCall}) has a title of its own. After those members come the \`code\` and the \`error\` that every Dispatch refusal carries, and any other member the code adds. A client branches on \`code\` and shows \`error\` to a person.`,
    "",
    "The calls under `/api/internal`, which are for Dispatch's own programs, answer these codes too. The entry of a code that no `/api/v2` route answers says so.",
    "",
    "Some `/api/v2` refusals keep `{code, error}` under `application/json`: [What a route keeps](/legion/dispatch/reference/api/#what-a-route-keeps) names them.",
    "",
    "Each entry gives the code's status, its title and what it means, then the conditions the routes answer it for, as the routes declare them.",
    "",
  ];
  for (const { code, status, title, meaning } of problemTypes) {
    const answered =
      status === "*" ? "the status of the answer that it stands for" : `\`${status}\``;
    lines.push(
      `## ${code}`,
      "",
      `- **Status:** ${answered}`,
      `- **Title:** ${inline(title)}`,
      "",
      inline(meaning),
      ""
    );
  }
  return lines.join("\n");
}

writePage({
  path: "dispatch/reference/problems.md",
  title: "Problem types",
  description:
    "Every code Dispatch refuses a /api/v2 call with, and those that only a call of its own programs answers: its HTTP status, its title and what it means. A refusal's type names its code's entry here.",
  sources: ["packages/envoy/internal/dispatch/api/apicode"],
  body: render,
});
