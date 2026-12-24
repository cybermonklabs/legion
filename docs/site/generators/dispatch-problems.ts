#!/usr/bin/env bun
// Writes dispatch/reference/problems.md from the problem types envoy-dispatch prints: one heading
// per code /api/v2 answers, the entry the `type` of a refusal under that code names.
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

// A type is in the server's answers and in no page the link validator reads, so a type that named
// another page or heading than its code's would build and send a reader nowhere. The heading's
// anchor is its code in lower case: Starlight's slugger lowers a code's letters and keeps its
// digits and underscores.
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
  const lines = [
    "Dispatch refuses a `/api/v2` call with a problem (RFC 9457), served as `application/problem+json`. Its `type` is the address of the code's entry on this page, its `status` is the HTTP status, its `title` is that status's text, and its `detail` equals its `error`. `ANSWER_NOT_KEPT` is the one code whose status changes from call to call, so its title is its own. After those members come the `code` and the `error` that every Dispatch refusal carries, and any other member the code adds. A client branches on `code` and shows `error` to a person.",
    "",
    "Some `/api/v2` refusals keep `{code, error}` under `application/json`: [What a route keeps](/legion/dispatch/reference/api/#what-a-route-keeps) names them.",
    "",
    "Each entry gives the code's status, its title and what it means: the code's doc comment in Dispatch's source, then the conditions the routes answer it for, as the routes declare them.",
    "",
  ];
  for (const { code, status, title, meaning } of problemTypes) {
    const answered = status === "*" ? "the status of the call it answers" : `\`${status}\``;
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
    "Every code Dispatch refuses a /api/v2 call with: its HTTP status, its title and what it means. A refusal's type names its code's entry here.",
  sources: ["packages/envoy/internal/dispatch/api/apicode"],
  body: render,
});
