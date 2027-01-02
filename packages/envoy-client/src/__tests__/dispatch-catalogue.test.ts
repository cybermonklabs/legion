import { describe, expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import {
  CATALOGUE_SCHEMA,
  catalogueCommands,
  catalogueMigration,
  commandPath,
  pathAt,
  toolCommands,
} from "../dispatch-catalogue";
import catalogue from "../dispatch-catalogue.json" with { type: "json" };
import { commandLine, commandName } from "../dispatch-command";

const OLD_FORM_TOOLS = [
  "dispatch_message",
  "dispatch_edit_message",
  "dispatch_delete_message",
  "dispatch_send_to_agent",
];

const NO_COMMAND_TOOLS = ["dispatch_spec_source"];

describe("the dispatch catalogue copy", () => {
  test("is the legion-cli-catalogue/v1 document of dispatch", () => {
    expect(catalogue.schema).toBe(CATALOGUE_SCHEMA);
    expect(catalogue.program).toBe("dispatch");
    for (const command of catalogueCommands()) {
      expect(command.path.length, JSON.stringify(command)).toBeGreaterThan(0);
      for (const argument of command.arguments) {
        expect(argument.name, commandPath(command)).toMatch(/^[A-Z][A-Z_]*$/);
      }
    }
  });

  test("gives every tool a command, except the tools whose form stays and spec-source", () => {
    const missing: string[] = dispatchToolSpecs
      .map((spec): string => spec.name)
      .filter((tool) => toolCommands(tool).length === 0);
    expect(missing.sort()).toEqual(
      [
        ...NO_COMMAND_TOOLS,
        "dispatch_delete_message",
        "dispatch_edit_message",
        "dispatch_message",
      ].sort()
    );
  });

  test("holds a command for each new form of the migration table", () => {
    const unknown: string[] = [];
    for (const row of catalogueMigration()) {
      for (const form of row.new) {
        const words = form.split(" ").slice(1);
        if (pathAt(words) === undefined) unknown.push(form);
      }
    }
    expect(unknown).toEqual([]);
  });
});

describe("commandName", () => {
  test("names the catalogue path of the tool's first command", () => {
    expect(commandName("dispatch_comment")).toBe("comment create");
    expect(commandName("dispatch_issue_update")).toBe("issue update");
    expect(commandName("dispatch_issue_blocker_add")).toBe("issue update");
    expect(commandName("dispatch_issue")).toBe("issue create");
    expect(commandName("dispatch_config")).toBe("setting list");
    expect(commandName("dispatch_whoami")).toBe("auth view");
    expect(commandName("dispatch_doc_edit")).toBe("artifact edit");
    expect(commandName("dispatch_read")).toBe("read");
  });

  test("keeps today's name for the four message tools and for a tool with no command", () => {
    expect(commandName("dispatch_message")).toBe("message");
    expect(commandName("dispatch_edit_message")).toBe("edit-message");
    expect(commandName("dispatch_delete_message")).toBe("delete-message");
    expect(commandName("dispatch_send_to_agent")).toBe("send-to-agent");
    expect(commandName("dispatch_spec_source")).toBe("spec-source");
  });
});

describe("commandLine", () => {
  const cases: [string, Record<string, unknown>, string][] = [
    ["dispatch_comment", { reply_to: "c-1" }, "dispatch comment reply c-1"],
    ["dispatch_comment", { reply_to_ask: "a-1" }, "dispatch ask reply a-1"],
    [
      "dispatch_comment",
      { issue: "DSP-1", body: "Started." },
      "dispatch comment create --issue DSP-1 --body Started.",
    ],
    [
      "dispatch_comment",
      { issue: "DSP-1", artifact: "notes", body: "x" },
      "dispatch comment create --artifact DSP-1/artifact/notes --body x",
    ],
    ["dispatch_read", { issue: "DSP-1" }, "dispatch read DSP-1"],
    ["dispatch_read", { comment: "c-1" }, "dispatch read c-1"],
    ["dispatch_read", { message: "m-1" }, "dispatch read m-1"],
    [
      "dispatch_read",
      { issue: "DSP-1", artifact: "notes", version: 3 },
      "dispatch read DSP-1/artifact/notes@v3",
    ],
    [
      "dispatch_read",
      { issue: "DSP-1", references: "before", offset: 5 },
      "dispatch read DSP-1 --references before --offset 5",
    ],
    ["dispatch_doc_read", { issue: "DSP-1" }, "dispatch read DSP-1/spec"],
    [
      "dispatch_handoff_read",
      { issue: "DSP-1", phase: "plan" },
      "dispatch read DSP-1/handoff/plan",
    ],
    ["dispatch_unfollow", { ask: "a-1" }, "dispatch ask unfollow a-1"],
    ["dispatch_unfollow", { comment: "c-1" }, "dispatch comment unfollow c-1"],
    ["dispatch_follow", { comment: "c-1" }, "dispatch comment follow c-1"],
    [
      "dispatch_issue_update",
      { issue: "DSP-1", status: "in_progress" },
      "dispatch issue update DSP-1 --status in_progress",
    ],
    [
      "dispatch_issue_blocker_add",
      { issue: "DSP-1", blocked_by: ["DSP-2", "DSP-3"] },
      "dispatch issue update DSP-1 --needs DSP-2 --needs DSP-3",
    ],
    [
      "dispatch_issue_blocker_remove",
      { issue: "DSP-1", blocked_by: ["DSP-2"] },
      "dispatch issue update DSP-1 --remove-needs DSP-2",
    ],
    [
      "dispatch_config",
      { action: "set", setting: "legion-daemon", value: "x", project: "CORE" },
      "dispatch setting set legion-daemon x --project CORE",
    ],
    ["dispatch_config", { action: "list" }, "dispatch setting list"],
    ["dispatch_next_issue", { project: "DSP" }, "dispatch issue list --project DSP --ready"],
    ["dispatch_claim", { issue: "DSP-1" }, "dispatch issue claim DSP-1"],
    ["dispatch_claim", { issue: "DSP-1", release: true }, "dispatch issue release DSP-1"],
    [
      "dispatch_results",
      { issue: "DSP-1", brief: false },
      "dispatch result list --issue DSP-1 --brief=false",
    ],
    ["dispatch_whoami", {}, "dispatch auth view"],
    ["dispatch_issue", { external: "acme/app#7" }, "dispatch issue create --external 'acme/app#7'"],
    ["dispatch_message", { issue: "DSP-1", body: "x" }, "dispatch message --issue DSP-1 --body x"],
    [
      "dispatch_send_to_agent",
      { session: "s-1", delivery: "aside", body: "x" },
      "dispatch send-to-agent --session s-1 --body x --delivery aside",
    ],
  ];
  for (const [tool, args, line] of cases) {
    test(`${tool} ${JSON.stringify(args)} is ${line}`, () => {
      expect(commandLine(tool, args)).toBe(line);
    });
  }

  test("every spec's example names a catalogue path of its tool, or today's form where it stays", () => {
    for (const spec of dispatchToolSpecs) {
      const words = commandLine(spec.name, spec.example as Record<string, unknown>).split(" ");
      expect(words[0]).toBe("dispatch");
      const paths = toolCommands(spec.name).map(commandPath);
      if (OLD_FORM_TOOLS.includes(spec.name) || paths.length === 0) {
        expect(words.slice(1).join(" "), spec.name).toStartWith(commandName(spec.name));
        continue;
      }
      const found = pathAt(words.slice(1));
      expect(
        found === undefined ? undefined : words.slice(1, 1 + found.words).join(" "),
        spec.name
      ).toBeOneOf(paths);
    }
  });
});
