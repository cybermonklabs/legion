import { describe, expect, test } from "bun:test";
import {
  DISPATCH_EVENT_BODY_MAX,
  dispatchToolSchema,
  dispatchToolSpecs,
  ISSUE_TITLE_MAX,
  zodSchemaApi,
} from "@legion/contracts";
import { z } from "zod";
import { commandFlags, commandLine } from "../dispatch-command";
import { formatZodIssues, ToolInputError } from "../tool-input-errors";

function specFor(name: string) {
  const spec = dispatchToolSpecs.find((candidate) => candidate.name === name);
  if (!spec) throw new Error(`missing ${name}`);
  return spec;
}

function problemsFor(name: string, args: unknown): string[] {
  const schema: z.ZodType = dispatchToolSchema(specFor(name), zodSchemaApi(z), { strict: true });
  const parsed = schema.safeParse(args, { reportInput: true });
  if (parsed.success) throw new Error("expected the call to be refused");
  return formatZodIssues(parsed.error.issues, schema, name);
}

describe("ToolInputError", () => {
  // If this test fails because it is brittle, delete it.
  test("counts the problems and lists each on its own line", () => {
    const error = new ToolInputError("dispatch_comment", ["--body is required (string)"]);
    expect(error.message).toBe(
      [
        "dispatch comment was not called: 1 problem",
        "- --body is required (string)",
        "- Allowed flags: --issue, --issue-file, --project, --project-file, --artifact, --artifact-file, --ref, --ref-file, --under, --under-file, --after, --after-file, --responds-to, --responds-to-file, --note, --no-note, --quote, --quote-file, --occurrence, --body, --body-file, --reply-to, --reply-to-file, --session, --session-file, --delivery, --delivery-file, --reply-to-ask, --reply-to-ask-file, --turn, --turn-file, --mention, --mention-role, --mention-person, --clear-mentions, --image, --help, --dry-run",
        "- Example: dispatch comment --issue DSP-1 --body 'Step 3 never stops retrying when the list is empty.'",
      ].join("\n")
    );
    expect(error.problems).toEqual(["--body is required (string)"]);

    const two = new ToolInputError("dispatch_ask", ["a", "b"]);
    expect(two.message.split("\n").slice(0, 3)).toEqual([
      "dispatch ask was not called: 2 problems",
      "- a",
      "- b",
    ]);
  });

  test("an Envoy tool's refusal keeps its JSON wording, with no flags or example", () => {
    expect(new ToolInputError("envoy_send", ["message is required (string)"]).message).toBe(
      ["envoy_send was not called: 1 problem", "- message is required (string)"].join("\n")
    );
  });

  // If this test fails because it is brittle, delete it.
  test("gives every Dispatch refusal the command's flags and an example that parses", () => {
    for (const spec of dispatchToolSpecs) {
      const schema = dispatchToolSchema(spec, zodSchemaApi(z), { strict: true });
      const error = new ToolInputError(spec.name, ["invalid input"]);

      expect(error.message, spec.name).toContain(
        `- Allowed flags: ${commandFlags(spec.name).join(", ")}`
      );
      expect(error.message, spec.name).toContain(
        `- Example: ${commandLine(spec.name, { ...spec.example })}`
      );
      expect(schema.safeParse(spec.example).success, spec.name).toBe(true);
    }
  });
});

describe("formatZodIssues", () => {
  // If this test fails because it is brittle, delete it.
  test("names each field by the flag that sets it, and an element by its position", () => {
    expect(
      problemsFor("dispatch_ask", {
        issue: "DSP-42",
        question: "q",
        options: [{ label: "a" }, {}],
        urgency: "now",
      })
    ).toEqual([
      "--option[1] label is required (string)",
      '--urgency must be one of low|med|high|blocking; got "now"',
    ]);
    expect(
      problemsFor("dispatch_doc_edit", {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: 3 }],
      })
    ).toEqual(["--ops-json[0] find must be a string, not 3"]);
  });

  // If this test fails because it is brittle, delete it.
  test("names a missing field, an unknown flag, and a bad enum value", () => {
    expect(
      problemsFor("dispatch_comment", { issue: "DSP-42", message: "x", urgency: "no" })
    ).toEqual(["--body is required (string)", "unknown flag --message", "unknown flag --urgency"]);
    expect(problemsFor("dispatch_resolve_ask", { ask: "a", kind: "no", reason: "r" })).toEqual([
      '--kind must be one of retracted|resolved; got "no"',
    ]);
    expect(problemsFor("dispatch_request_approval", { issue: "DSP-42" })).toEqual([
      "--summary is required (string)",
    ]);
  });

  test("names the object shape an array element must have, per element", () => {
    expect(
      problemsFor("dispatch_ask", { issue: "DSP-42", question: "q", options: ["a", "b"] })
    ).toEqual([
      "--option[0] must be an object {label, description?}, not a string",
      "--option[1] must be an object {label, description?}, not a string",
    ]);
  });

  test("names the operation's own keys for an unknown key inside a document edit op", () => {
    expect(
      problemsFor("dispatch_doc_edit", {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "old", replace: "new" }],
      })
    ).toEqual([
      'unknown field "replace" in --ops-json[0]; allowed: op, find, with, occurrence, markdown, ' +
        "after, before, into, block, index, type, attributes",
    ]);
  });

  test("names a field's own flag for a top-level field put inside a nested object", () => {
    expect(
      problemsFor("dispatch_doc_edit", {
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "old", with: "new", summary: "why" }],
      })
    ).toEqual(['unknown field "summary" in --ops-json[0]; name it with its own flag, --summary']);
  });

  test("passes a replace whose with is empty", () => {
    const schema = dispatchToolSchema(specFor("dispatch_doc_edit"), zodSchemaApi(z), {
      strict: true,
    });

    expect(
      schema.safeParse({
        issue: "DSP-42",
        artifact: "spec",
        ops: [{ op: "replace", find: "old", with: "" }],
      }).success
    ).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("carries the number to trim for an over-limit string and the item count for an array", () => {
    expect(
      problemsFor("dispatch_issue", { project: "DSP", title: "x".repeat(ISSUE_TITLE_MAX + 50) })
    ).toEqual([
      `--title is 50 characters over the ${ISSUE_TITLE_MAX}-character limit ` +
        `(${ISSUE_TITLE_MAX + 50}/${ISSUE_TITLE_MAX})`,
    ]);
    expect(
      problemsFor("dispatch_ask", {
        issue: "DSP-42",
        question: "Which way?",
        options: Array.from({ length: 9 }, (_, index) => ({ label: `o${index}` })),
      })
    ).toEqual(["--option has 9 items; the limit is 8"]);
  });

  test("a question longer than the server's bound passes the schema", () => {
    const schema = dispatchToolSchema(specFor("dispatch_ask"), zodSchemaApi(z), { strict: true });

    expect(
      schema.safeParse({
        issue: "DSP-42",
        question: "x".repeat(DISPATCH_EVENT_BODY_MAX + 1),
      }).success
    ).toBe(true);
  });

  // If this test fails because it is brittle, delete it.
  test("passes a cross-field refine message through verbatim and falls back to flag: message", () => {
    const artifact = specFor("dispatch_artifact");
    const schema = dispatchToolSchema(artifact, zodSchemaApi(z), { strict: true });
    for (const args of [
      { issue: "DSP-42", name: "n", path: "n.md", content: "# N\n" },
      { issue: "DSP-42", name: "rows.jsonl" },
    ]) {
      const parsed = schema.safeParse(args, { reportInput: true });
      expect(parsed.success).toBe(false);
      if (parsed.success) throw new Error("expected the artifact call to be refused");
      expect(parsed.error.issues).toHaveLength(1);
      expect(problemsFor(artifact.name, args)).toEqual(
        parsed.error.issues.map((issue) => issue.message)
      );
    }
    expect(problemsFor("dispatch_search", { query: "a" })).toEqual([
      "--query: Too small: expected string to have >=2 characters",
    ]);
    expect(problemsFor("dispatch_issue", { project: "P", title: "t", priority: 1.5 })).toEqual([
      "--priority must be an integer, not 1.5",
    ]);
    expect(problemsFor("dispatch_issue_update", { issue: "DSP-1", priority: 4 })).toEqual([
      "--priority Too big: expected number to be <=3",
    ]);
    expect(problemsFor("dispatch_issue_update", { issue: "DSP-1", priority: "P1" })).toEqual([
      "--priority must be a number, not a string",
    ]);
  });
});
