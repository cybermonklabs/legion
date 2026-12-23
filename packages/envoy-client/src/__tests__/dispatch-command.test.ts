import { describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type DispatchToolSpec,
  dispatchToolSchema,
  dispatchToolSpecs,
  zodSchemaApi,
} from "@legion/contracts";
import { z } from "zod";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlags,
  commandHelp,
  commandLine,
  commandName,
  commandsHelp,
  flagName,
  parseCommand,
  toolForCommand,
} from "../dispatch-command";
import { hostlessTools } from "../dispatch-commands/table";
import { executeDispatchTool } from "../dispatch-execute";
import { NotUtf8Error } from "../dispatch-file-text";
import {
  architectureSource,
  issueBody,
  projectBody,
  specSourceBody,
} from "./dispatch-command-surface-responses";

const noFiles = {
  readText: (path: string): string => {
    throw new Error(`unexpected read ${path}`);
  },
};

function shellWords(line: string): string[] {
  const words: string[] = [];
  let current = "";
  let quoted = false;
  let inWord = false;
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quoted) {
      if (c === "'") quoted = false;
      else current += c;
    } else if (c === "'") {
      quoted = true;
      inWord = true;
    } else if (c === "\\" && line[i + 1] === "'") {
      current += "'";
      i++;
    } else if (c === " ") {
      if (inWord) words.push(current);
      current = "";
      inWord = false;
    } else {
      current += c;
      inWord = true;
    }
  }
  if (inWord) words.push(current);
  return words;
}

interface SchemaNode {
  readonly description?: string;
  readonly items?: SchemaNode;
  readonly properties?: Readonly<Record<string, SchemaNode>>;
}

function flagSection(help: string, flag: string): string {
  const line = `\n  ${flag}`;
  const at = Math.max(help.indexOf(`${line} `), help.indexOf(`${line}\n`));
  if (at === -1) return "";
  const end = help.indexOf("\n  --", at + 1);
  return help.slice(at, end === -1 ? undefined : end);
}

describe("the dispatch command surface", () => {
  // If this test fails because it is brittle, delete it.
  test("every spec's example survives commandLine then parseCommand unchanged", () => {
    for (const spec of dispatchToolSpecs) {
      const argv = shellWords(commandLine(spec.name, spec.example as Record<string, unknown>));
      expect(argv[0]).toBe("dispatch");
      const parsed = parseCommand(argv.slice(1), noFiles);
      expect(parsed).toEqual({ kind: "call", tool: spec.name, args: spec.example, dryRun: false });
    }
  });

  test("formats a config write as the positional call that parses back to it", () => {
    const args = {
      action: "set",
      setting: "legion-daemon",
      value: "https://daemon.internal.example",
      project: "CORE",
    };
    const command = commandLine("dispatch_config", args);
    expect(command).toBe(
      "dispatch config set legion-daemon https://daemon.internal.example --project CORE"
    );
    expect(parseCommand(shellWords(command).slice(1), noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_config",
      args,
      dryRun: false,
    });
  });

  test("config accepts only action-first positional syntax", () => {
    for (const argv of [
      ["config", "--project", "CORE", "set", "legion-daemon", "https://daemon.internal.example"],
      [
        "config",
        "--action",
        "set",
        "--setting",
        "legion-daemon",
        "--value",
        "https://daemon.internal.example",
        "--project",
        "CORE",
      ],
      ["config", "set", "--project", "CORE", "legion-daemon", "https://daemon.internal.example"],
    ]) {
      const parsed = parseCommand(argv, noFiles);
      expect(parsed.kind).toBe("refused");
      if (parsed.kind === "refused")
        expect(parsed.problems.join(" ")).toContain(
          "dispatch config set <setting> <value> --project KEY"
        );
    }
  });

  test("a bare config value explains the accepted positional form", () => {
    const result = parseCommand(
      ["config", "set", "legion-daemon", "-", "--project", "CORE"],
      noFiles
    );
    expect(result.kind).toBe("refused");
    if (result.kind === "refused") {
      expect(result.problems.join(" ")).toContain("<value>");
      expect(result.problems.join(" ")).not.toContain("--value-file");
      expect(result.problems.join(" ")).not.toContain("--value ");
    }
  });

  test("config help and error metadata name only accepted flags", () => {
    expect([...commandFlags("dispatch_config")].sort()).toEqual([
      "--dry-run",
      "--help",
      "--project",
    ]);
    const help = commandHelp("dispatch_config");
    expect(help).toContain("<action>");
    expect(help).toContain("<setting>");
    expect(help).toContain("<value>");
    expect(help).not.toContain("--value-file");
    expect(help).not.toContain("--project-file");
  });

  // If this test fails because it is brittle, delete it.
  test("names map both ways for all tools, and no two flags of one command collide", () => {
    for (const spec of dispatchToolSpecs) {
      expect(toolForCommand(commandName(spec.name))).toBe(spec.name);
      const flags = commandFlags(spec.name);
      expect(new Set(flags).size).toBe(flags.length);
    }
    expect(commandName("dispatch_issue_update")).toBe("issue-update");
    expect(commandName("dispatch_issue_blocker_add")).toBe("issue blocker add");
    expect(commandName("dispatch_issue_blocker_remove")).toBe("issue blocker remove");
    expect(flagName("reply_to_ask")).toBe("reply-to-ask");
  });

  // If this test fails because it is brittle, delete it.
  test("every JSON flag's help lists each key its object or list item takes, with the key's description", () => {
    let checked = 0;
    for (const spec of dispatchToolSpecs) {
      const help = commandHelp(spec.name);
      const schema = z.toJSONSchema(dispatchToolSchema(spec, zodSchemaApi(z))) as SchemaNode;
      for (const [field, node] of Object.entries(schema.properties ?? {})) {
        const keys = node.properties ?? node.items?.properties;
        if (keys === undefined) continue;
        const flag = `--${flagName(field)}-json`;
        const section = flagSection(help, flag);
        expect(section, `${spec.name} ${field}`).toStartWith(`\n  ${flag} `);
        for (const [key, { description }] of Object.entries(keys)) {
          const told = `${spec.name} ${field}.${key}`;
          const line = `\n        ${key} (`;
          expect(section, told).toContain(line);
          checked++;
          if (description === undefined) continue;
          const at = section.indexOf(line);
          const said = section.indexOf(`): ${description.replaceAll("\n", "\n      ")}`, at);
          expect(said, `${told} has no description after it`).toBeGreaterThan(at);
          expect(
            section.slice(at + 1, said),
            `${told}'s description is not on its own line`
          ).not.toContain("\n");
        }
      }
    }
    expect(checked).toBeGreaterThan(20);
  });

  test("doc-edit --help lists each key an operation takes, with its type and its values", () => {
    const help = commandHelp("dispatch_doc_edit");
    expect(help).toContain("\n  --ops-json <json>\n");
    expect(help).toContain(
      [
        "Required.",
        "      Each item's keys:",
        "        op (required; replace|delete|insert|retype|move|delete_row|delete_column)",
      ].join("\n")
    );
    expect(help).toContain("\n        index (integer)");
    expect(help).toContain("\n        type (text)");
    expect(help).toContain("\n        attributes (any JSON)");
    expect(help).toContain("\n      Its keys:\n        document (text)");
    expect(help).toContain("\n        blocks (list of objects)");
    expect(help).toContain("\n          Each item's keys:\n            id (required; text)");
    expect(help).toContain("\n            token (required; text)");
  });

  test("dispatch project takes its key and name as one flag each", () => {
    expect(commandName("dispatch_project")).toBe("project");
    expect(commandFlags("dispatch_project")).toEqual(expect.arrayContaining(["--key", "--name"]));
    expect(parseCommand(["project", "--key", "SMOKE684", "--name", "Smoke"], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_project",
      args: { key: "SMOKE684", name: "Smoke" },
      dryRun: false,
    });
  });

  test.each(["on", "off"])("retired project-update %s is refused", (value) => {
    expect(
      parseCommand(["project-update", "--project", "CORE", "--proven-sessions", value], noFiles)
    ).toMatchObject({ kind: "refused" });
  });

  test("retired source writes are refused before sending a request", async () => {
    for (const tool of ["dispatch_architecture_source", "dispatch_spec_source"]) {
      for (const action of ["add", "remove"]) {
        const { result, requests } = run(
          tool,
          {
            action,
            project: "CORE",
            repo: "acme/infra",
            ...(action === "add" ? { branch: "main" } : {}),
          },
          () => Response.json({})
        );
        await expect(result).rejects.toThrow();
        expect(requests).toEqual([]);
      }
    }
  });

  test("dispatch issue-update --labels-add, repeated, is the call's labels_add", () => {
    expect(commandFlags("dispatch_issue_update")).toEqual(
      expect.arrayContaining(["--label", "--labels-add"])
    );
    expect(
      parseCommand(
        [
          "issue-update",
          "--issue",
          "ACME-10",
          "--labels-add",
          "accessibility",
          "--labels-add",
          "api",
        ],
        noFiles
      )
    ).toEqual({
      kind: "call",
      tool: "dispatch_issue_update",
      args: { issue: "ACME-10", labels_add: ["accessibility", "api"] },
      dryRun: false,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("clearing, booleans, repeats, options and stdin", () => {
    const stdin = { readText: (path: string) => (path === "-" ? "line one\nline two\n" : "") };
    expect(
      parseCommand(["issue-update", "--issue", "LEGION-2", "--clear-priority"], noFiles)
    ).toMatchObject({ kind: "call", args: { issue: "LEGION-2", priority: null } });
    expect(parseCommand(["claim", "--issue", "LEGION-2", "--release"], noFiles)).toMatchObject({
      args: { issue: "LEGION-2", release: true },
    });
    expect(
      parseCommand(
        ["issue", "--project", "LEGION", "--title", "T", "--label", "a", "--label", "b"],
        noFiles
      )
    ).toMatchObject({ args: { labels: ["a", "b"] } });
    expect(
      parseCommand(
        [
          "ask",
          "--issue",
          "LEGION-2",
          "--question",
          "Q?",
          "--option",
          "Ship: costs a day",
          "--option",
          "Wait",
        ],
        noFiles
      )
    ).toMatchObject({
      args: { options: [{ label: "Ship", description: "costs a day" }, { label: "Wait" }] },
    });
    expect(
      parseCommand(["message", "--issue", "LEGION-2", "--body-file", "-"], stdin)
    ).toMatchObject({ args: { body: "line one\nline two\n" } });
  });

  test("a number-or-null list flag takes null and none as null and refuses other words", () => {
    for (const value of ["none", "null"]) {
      expect(
        parseCommand(
          ["issues", "--project", "ACME", "--priority", "0", "--priority", value],
          noFiles
        )
      ).toMatchObject({ args: { priority: [0, null] } });
    }
    for (const value of ["nul", "NULL", "Null", "None"]) {
      expect(parseCommand(["issues", "--project", "ACME", "--priority", value], noFiles)).toEqual({
        kind: "refused",
        tool: "dispatch_issues",
        problems: [`--priority must be a number, not "${value}"`],
      });
    }
  });

  test("a single-value flag given twice is named twice whether or not its first value parsed", () => {
    expect(
      parseCommand(
        ["issue-update", "--issue", "LEGION-2", "--priority", "bad", "--priority", "3"],
        noFiles
      )
    ).toEqual({
      kind: "refused",
      tool: "dispatch_issue_update",
      problems: ['--priority must be a number, not "bad"', "--priority is given twice"],
    });
    expect(
      parseCommand(
        ["issue-update", "--issue", "LEGION-2", "--priority", "1", "--priority", "2"],
        noFiles
      )
    ).toEqual({
      kind: "refused",
      tool: "dispatch_issue_update",
      problems: ["--priority is given twice"],
    });
  });

  test("an option label holding the separator survives commandLine then parseCommand", () => {
    const args = {
      issue: "LEGION-2",
      question: "Q?",
      options: [
        { label: "b: with colon", description: "x" },
        { label: "Plain", description: "costs: a day" },
        { label: "c: no description" },
      ],
    };
    const argv = shellWords(commandLine("dispatch_ask", args));
    expect(parseCommand(argv.slice(1), noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_ask",
      args,
      dryRun: false,
    });
    expect(
      commandLine("dispatch_ask", {
        issue: "LEGION-2",
        question: "Q?",
        options: [{ label: "Ship", description: "a: b" }],
      })
    ).toContain("--option 'Ship: a: b'");
  });

  test("an unknown flag and a missing value are refused together, naming the flags", () => {
    const parsed = parseCommand(["message", "--isue", "LEGION-2", "--body"], noFiles);
    expect(parsed.kind).toBe("refused");
    if (parsed.kind !== "refused") return;
    expect(parsed.problems.join("\n")).toContain("--isue");
    expect(parsed.problems.join("\n")).toContain("--body needs a value");
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch --help lists every command as a row, and an unknown command's refusal names each", () => {
    const outside = COMMANDS_OUTSIDE_THE_SPECS.map(({ name }) => name);
    expect(outside).toEqual(["proxy", "login", "envoy-credential", "project-update"]);
    const names = [...dispatchToolSpecs.map((spec) => commandName(spec.name)), ...outside];
    const rows = commandsHelp(hostlessTools)
      .split("\n")
      .flatMap(
        (line) => /^ {2}([a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*) {2,}\S/.exec(line)?.[1] ?? []
      );
    expect(rows).toEqual(names);
    for (const { name, sentence, help } of COMMANDS_OUTSIDE_THE_SPECS) {
      expect(commandsHelp(hostlessTools)).toContain(`  ${sentence}\n`);
      expect(help().split("\n\n")[1], name).toStartWith(sentence);
    }
    const refused = parseCommand(["isue"], noFiles);
    if (refused.kind !== "refused") throw new Error(`isue was not refused: ${refused.kind}`);
    expect(refused.problems.join("\n")).toContain(`the commands are: ${names.join(", ")}`);
  });

  test("issue blocker add and issue blocker remove are commands of three words, and issue with any other words is the create", () => {
    const keys = ["--issue", "ACME-1", "--blocked-by", "ACME-2", "--blocked-by", "ACME-3"];
    for (const tool of ["dispatch_issue_blocker_add", "dispatch_issue_blocker_remove"]) {
      expect(parseCommand([...commandName(tool).split(" "), ...keys], noFiles)).toEqual({
        kind: "call",
        tool,
        args: { issue: "ACME-1", blocked_by: ["ACME-2", "ACME-3"] },
        dryRun: false,
      });
      expect(commandHelp(tool)).toStartWith(`Usage: dispatch ${commandName(tool)} [flags]\n`);
      expect(commandLine(tool, { issue: "ACME-1", blocked_by: ["ACME-2"] })).toBe(
        `dispatch ${commandName(tool)} --issue ACME-1 --blocked-by ACME-2`
      );
    }
    expect(parseCommand(["issue", "--project", "ACME", "--title", "Blocker"], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_issue",
      args: { project: "ACME", title: "Blocker" },
      dryRun: false,
    });
    expect(parseCommand(["issue", "blocker", "move", "--issue", "ACME-1"], noFiles)).toMatchObject({
      kind: "refused",
      tool: "dispatch_issue",
    });
    expect(parseCommand(["issue blocker add", "--issue", "ACME-1"], noFiles)).toMatchObject({
      kind: "refused",
    });
  });

  test("issue-update refuses each blocked-by flag it took, naming the two commands that replaced it", () => {
    for (const argv of [
      ["--blocked-by", "ACME-2"],
      ["--blocked-by=ACME-2"],
      ["--clear-blocked-by"],
    ]) {
      const parsed = parseCommand(["issue-update", "--issue", "ACME-1", ...argv], noFiles);
      if (parsed.kind !== "refused") throw new Error(`${argv.join(" ")} was not refused`);
      expect(parsed.problems, argv.join(" ")).toHaveLength(1);
      expect(parsed.problems[0], argv.join(" ")).toContain("dispatch issue blocker add");
      expect(parsed.problems[0], argv.join(" ")).toContain("dispatch issue blocker remove");
    }
  });

  // If this test fails because it is brittle, delete it.
  test("each clear flag sends a value its field's schema takes, and a field that takes neither null nor an empty list has none", () => {
    const kept: string[] = [];
    const dropped: string[] = [];
    const specs: readonly DispatchToolSpec[] = dispatchToolSpecs;
    for (const spec of specs) {
      const fields = spec.arguments(zodSchemaApi(z)) as unknown as Record<string, z.ZodType>;
      const words = commandName(spec.name).split(" ");
      const flags = commandFlags(spec.name);
      for (const [field, schema] of Object.entries(fields)) {
        const flag = `--clear-${flagName(field)}`;
        const named = `${spec.name} ${flag}`;
        if (!schema.safeParse(null).success && !schema.safeParse([]).success) {
          expect(flags, named).not.toContain(flag);
          dropped.push(named);
        } else if (flags.includes(flag)) {
          const parsed = parseCommand([...words, flag], noFiles);
          if (parsed.kind !== "call") throw new Error(`${named} was not a call: ${parsed.kind}`);
          expect(schema.safeParse(parsed.args[field]).success, named).toBe(true);
          kept.push(named);
        }
      }
    }
    expect(dropped).toEqual(
      expect.arrayContaining([
        "dispatch_issue_blocker_add --clear-blocked-by",
        "dispatch_issue_blocker_remove --clear-blocked-by",
        "dispatch_message --clear-images",
        "dispatch_issues --clear-priority",
        "dispatch_search --clear-kind",
        "dispatch_lens --clear-findings",
      ])
    );
    expect(kept).toEqual(
      expect.arrayContaining([
        "dispatch_issue_update --clear-priority",
        "dispatch_issue_update --clear-parent",
        "dispatch_issue_update --clear-labels",
        "dispatch_issue_update --clear-external-links",
        "dispatch_comment --clear-mentions",
        "dispatch_ask --clear-options",
        "dispatch_answer --clear-options",
      ])
    );
  });

  // If this test fails because it is brittle, delete it.
  test("every clear flag's value survives commandLine then parseCommand unchanged", () => {
    const checked: string[] = [];
    const specs: readonly DispatchToolSpec[] = dispatchToolSpecs;
    for (const spec of specs) {
      const fields = spec.arguments(zodSchemaApi(z));
      const flags = commandFlags(spec.name);
      for (const field of Object.keys(fields)) {
        const flag = `--clear-${flagName(field)}`;
        if (!flags.includes(flag)) continue;
        const named = `${spec.name} ${flag}`;
        const cleared = parseCommand([...commandName(spec.name).split(" "), flag], noFiles);
        if (cleared.kind !== "call") throw new Error(`${named} was not a call: ${cleared.kind}`);
        const line = commandLine(spec.name, cleared.args);
        expect(line, named).toBe(`dispatch ${commandName(spec.name)} ${flag}`);
        expect(parseCommand(shellWords(line).slice(1), noFiles), named).toEqual(cleared);
        checked.push(named);
      }
    }
    expect(checked).toEqual(
      expect.arrayContaining([
        "dispatch_issue_update --clear-priority",
        "dispatch_issue_update --clear-labels",
        "dispatch_ask --clear-options",
      ])
    );
  });

  test("commandLine throws for an empty blocker list that no flag sends", () => {
    expect(() =>
      commandLine("dispatch_issue_blocker_add", { issue: "ACME-1", blocked_by: [] })
    ).toThrow("No flag of dispatch issue blocker add sends field blocked_by as [].");
  });

  test("issue blocker add and remove refuse --clear-blocked-by as a flag they do not take", () => {
    for (const tool of ["dispatch_issue_blocker_add", "dispatch_issue_blocker_remove"]) {
      const argv = [...commandName(tool).split(" "), "--issue", "ACME-1", "--clear-blocked-by"];
      expect(parseCommand(argv, noFiles)).toEqual({
        kind: "refused",
        tool,
        problems: ["unknown flag --clear-blocked-by"],
      });
      expect(commandHelp(tool)).not.toContain("--clear-");
    }
  });

  test("a bare issue key first is the --issue of a command that takes --issue", () => {
    expect(parseCommand(["read", "ACME-12"], noFiles)).toEqual(
      parseCommand(["read", "--issue", "ACME-12"], noFiles)
    );
    expect(parseCommand(["read", "ACME-12"], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_read",
      args: { issue: "ACME-12" },
      dryRun: false,
    });
    expect(parseCommand(["message", "ACME-12", "--body", "hi"], noFiles)).toMatchObject({
      kind: "call",
      args: { issue: "ACME-12", body: "hi" },
    });
  });

  // If this test fails because it is brittle, delete it.
  test("every command that takes --issue takes a bare key as its first argument", () => {
    const commands = dispatchToolSpecs
      .map((spec) => spec.name)
      .filter((tool) => commandFlags(tool).includes("--issue"))
      .map(commandName);
    expect(commands).toContain("comment");
    for (const command of commands) {
      const bare = parseCommand([...command.split(" "), "ACME-12", "--dry-run"], noFiles);
      expect(bare).toEqual(
        parseCommand([...command.split(" "), "--issue", "ACME-12", "--dry-run"], noFiles)
      );
      expect(JSON.stringify(bare)).not.toContain("unexpected argument");
    }
  });

  test("a key-shaped word after the first argument is refused, not taken as --issue", () => {
    expect(parseCommand(["message", "--body", "hi", "SHA-256"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_message",
      problems: [
        "unexpected argument SHA-256: a bare issue key is the --issue only as the first argument; otherwise write --issue SHA-256",
      ],
    });
  });

  test("a lowercase issue key is refused", () => {
    expect(parseCommand(["read", "acme-12"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: ["unexpected argument acme-12: every value follows its flag"],
    });
  });

  test("a bare issue key is refused by a command without --issue", () => {
    expect(parseCommand(["search", "--query", "q", "ACME-12"], noFiles)).toMatchObject({
      kind: "refused",
      tool: "dispatch_search",
    });
  });

  test("a bare issue key is refused when --issue is also given", () => {
    expect(parseCommand(["read", "--issue", "ACME-1", "ACME-12"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: ["unexpected argument ACME-12: --issue is already ACME-1"],
    });
    const issueFile = {
      readText: (path: string): string => {
        if (path === "issue.txt") return "ACME-1";
        throw new Error(`unexpected read ${path}`);
      },
    };
    expect(parseCommand(["read", "--issue-file", "issue.txt", "ACME-12"], issueFile)).toEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: ["unexpected argument ACME-12: --issue-file already set --issue to ACME-1"],
    });
    expect(parseCommand(["read", "ACME-12", "--issue", "ACME-1"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: ["the issue key ACME-12 and --issue both set issue"],
    });
  });

  test("an empty --issue, --project or --check is refused, naming the flag that gave it", () => {
    const emptyFile = {
      readText: (path: string): string => {
        if (path === "empty.txt") return "";
        throw new Error(`unexpected read ${path}`);
      },
    };
    for (const [argv, problem] of [
      [
        ["issue-update", "--issue", "", "--status", "in_progress"],
        "--issue is empty, so the call names no issue: a variable that gives it may be empty or unset",
      ],
      [
        ["issue-update", "--issue=", "--status", "in_progress"],
        "--issue is empty, so the call names no issue: a variable that gives it may be empty or unset",
      ],
      [
        ["read", "--issue-file", "empty.txt"],
        "--issue-file is empty, so the call names no issue: a variable that gives it may be empty or unset",
      ],
      [
        ["issues", "--project", ""],
        "--project is empty, so the call names no project: a variable that gives it may be empty or unset",
      ],
      [
        [
          "result",
          "--project",
          "ACME",
          "--check",
          "",
          "--verdict",
          "pass",
          "--commit",
          "a".repeat(40),
        ],
        "--check is empty, so the call names no check: a variable that gives it may be empty or unset",
      ],
    ] as const) {
      expect(parseCommand(argv, emptyFile), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [problem],
      });
    }
  });

  test("an empty --commit, --at, --retract, --comment or issue list --parent is refused, naming the flag", () => {
    const unset = (flag: string, noun: string) =>
      `${flag} is empty, so the call names no ${noun}: a variable that gives it may be empty or unset`;
    for (const [argv, problem] of [
      [
        ["result", "--project", "ACME", "--check", "probe", "--verdict", "pass", "--commit", ""],
        unset("--commit", "commit"),
      ],
      [["results", "--project", "ACME", "--commit", ""], unset("--commit", "commit")],
      [["results", "--issue", "ACME-1", "--at", ""], unset("--at", "commit")],
      [["issues", "--project", "ACME", "--parent", ""], unset("--parent", "parent")],
      [["result", "--retract", "", "--reason", "Wrong commit."], unset("--retract", "result")],
      [["resolve-comment", "--comment", ""], unset("--comment", "comment")],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [problem],
      });
    }
    expect(parseCommand(["issue-update", "--issue", "ACME-1", "--parent", ""], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_issue_update",
      args: { issue: "ACME-1", parent: "" },
      dryRun: false,
    });
  });

  test("a value of only white space, or . or .., is refused, naming the flag", () => {
    const blank = (flag: string, noun: string) =>
      `${flag} is only white space, so the call names no ${noun}`;
    const dots = (flag: string, value: string, noun: string) =>
      `${flag} is "${value}", only dots and slashes, so the call names no ${noun}`;
    for (const [argv, problem] of [
      [["issues", "--project", " "], blank("--project", "project")],
      [["issues", "--project", "ACME", "--parent", "\t"], blank("--parent", "parent")],
      [["open-asks", "--project", " "], blank("--project", "project")],
      [["results", "--issue", "ACME-1", "--at", " "], blank("--at", "commit")],
      [["issue-update", "--issue", "  ", "--status", "in_progress"], blank("--issue", "issue")],
      [["read", "--issue", ".."], dots("--issue", "..", "issue")],
      [["read", "--issue", " . "], dots("--issue", ".", "issue")],
      [
        ["result", "--retract", "..", "--reason", "Wrong commit."],
        dots("--retract", "..", "result"),
      ],
      [["resolve-comment", "--comment", "."], dots("--comment", ".", "comment")],
      [
        ["send-to-agent", "--session", "..", "--body", "Hello."],
        dots("--session", "..", "session"),
      ],
      [
        ["send-to-agent", "--session", "", "--body", "Hello."],
        "--session is empty, so the call names no session: a variable that gives it may be empty or unset",
      ],
      [
        ["architecture-sync", "--project", "..", "--repo", "acme/infra"],
        dots("--project", "..", "project"),
      ],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [problem],
      });
    }
    expect(parseCommand(["results", "--issue", "ACME-1", "--at", "."], noFiles)).toMatchObject({
      kind: "call",
    });
  });

  test("an item of a list value that names nothing is refused, naming the flag", () => {
    for (const argv of [
      ["priorities", "--project", " "],
      ["priorities", "--project", "ACME", "--project", "\t"],
    ]) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: ["--project is only white space, so the call names no project"],
      });
    }
    expect(parseCommand(["priorities", "--project", "ACME"], noFiles)).toMatchObject({
      kind: "call",
      args: { project: ["ACME"] },
    });
  });

  test("a value of only dots and slashes is refused with one reason, wherever the command sends it", () => {
    const dots = (flag: string, value: string, noun: string) =>
      `${flag} is "${value}", only dots and slashes, so the call names no ${noun}`;
    for (const [argv, problem] of [
      [["read", "--issue", "./"], dots("--issue", "./", "issue")],
      [["read", "--issue", "../"], dots("--issue", "../", "issue")],
      [["read", "--issue", ".//"], dots("--issue", ".//", "issue")],
      [["resolve-comment", "--comment", "/"], dots("--comment", "/", "comment")],
      [
        ["send-to-agent", "--session", "...", "--body", "Hello."],
        dots("--session", "...", "session"),
      ],
      [["doc-read", "--project", "ACME", "--artifact", "./"], dots("--artifact", "./", "document")],
      [["issue", "--project", "./", "--title", "A title"], dots("--project", "./", "project")],
      [["search", "--project", "./", "--query", "ship it"], dots("--project", "./", "project")],
      [["issues", "--project", "./"], dots("--project", "./", "project")],
      [["open-asks", "--project", "./"], dots("--project", "./", "project")],
      [["priorities", "--project", "ACME", "--project", "./"], dots("--project", "./", "project")],
      [
        ["plan-approve", "--issue", "DSP-1", "--artifact", "./"],
        dots("--artifact", "./", "document"),
      ],
      [["doc-read", "--issue", "DSP-1", "--artifact", "./"], dots("--artifact", "./", "document")],
      [["read", "--issue", "DSP-1", "--artifact", "./"], dots("--artifact", "./", "document")],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [problem],
      });
    }
  });

  test("an empty --artifact is refused in each command that takes a project's document, naming the flag", () => {
    const unset =
      "--artifact is empty, so the call names no document: a variable that gives it may be empty or unset";
    for (const argv of [
      ["ask", "--project", "ACME", "--artifact", "", "--question", "Ship it?"],
      ["comment", "--project", "ACME", "--artifact", "", "--body", "Looks good."],
      [
        "suggest",
        "--project",
        "ACME",
        "--artifact",
        "",
        "--quote",
        "old wording",
        "--replace-with",
        "new wording",
      ],
      ["doc-edit", "--project", "ACME", "--artifact", "", "--ops-json", "[]"],
      ["doc-read", "--project", "ACME", "--artifact", ""],
      ["request-approval", "--project", "ACME", "--artifact", "", "--summary", "A live sync."],
      ["read", "--project", "ACME", "--artifact", ""],
    ]) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [unset],
      });
    }
  });

  test("a value of Go's white space alone, U+0085 among it, is refused, naming the flag", () => {
    for (const [argv, flag, noun] of [
      [["issues", "--project", "\u0085"], "--project", "project"],
      [["issues", "--project", "ACME", "--parent", "\u0085"], "--parent", "parent"],
      [["read", "--issue", " \u0085\u3000"], "--issue", "issue"],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [`${flag} is only white space, so the call names no ${noun}`],
      });
    }
  });

  test("an empty --parent of dispatch issue is refused, naming the flag", () => {
    expect(
      parseCommand(["issue", "--project", "ACME", "--title", "A title", "--parent", ""], noFiles)
    ).toMatchObject({
      kind: "refused",
      problems: [
        "--parent is empty, so the call names no parent: a variable that gives it may be empty or unset",
      ],
    });
  });

  test("an empty --commit of dispatch result --issue, or --commit= of --project, is refused, naming the flag", () => {
    const commit = "a".repeat(40);
    for (const argv of [
      ["result", "--issue", "DSP-1", "--check", "c1", "--verdict", "pass", "--commit", ""],
      ["result", "--project", "ACME", "--check", "p-1", "--verdict", "pass", "--commit="],
    ]) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [
          "--commit is empty, so the call names no commit: a variable that gives it may be empty or unset",
        ],
      });
    }
    for (const argv of [
      ["result", "--issue", "DSP-1", "--check", "c1", "--verdict", "pass", "--commit", commit],
      ["results", "--project", "ACME", "--commit", commit],
    ]) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({ kind: "call" });
    }
  });

  test("a second bare issue key is refused", () => {
    expect(parseCommand(["read", "ACME-12", "ACME-13"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: [
        "unexpected argument ACME-13: a bare issue key is the --issue only as the first argument; otherwise write --issue ACME-13",
      ],
    });
  });

  test("a bare value that is not an issue key is refused", () => {
    expect(parseCommand(["read", "hello"], noFiles)).toMatchObject({
      problems: ["unexpected argument hello: every value follows its flag"],
    });
  });

  test("handoff-write reads its body from a file or stdin unchanged, and handoff-read takes a version", () => {
    const body = '{"schemaVersion":1,\n  "phase": "implement"}\n';
    const files = { readText: (path: string) => (path === "-" || path === "h.json" ? body : "") };
    for (const source of ["h.json", "-"]) {
      expect(
        parseCommand(
          ["handoff-write", "DSP-1", "--phase", "implement", "--body-file", source],
          files
        )
      ).toEqual({
        kind: "call",
        tool: "dispatch_handoff_write",
        args: { issue: "DSP-1", phase: "implement", body },
        dryRun: false,
      });
    }
    expect(
      parseCommand(["handoff-read", "DSP-1", "--phase", "plan", "--version", "2"], noFiles)
    ).toEqual({
      kind: "call",
      tool: "dispatch_handoff_read",
      args: { issue: "DSP-1", phase: "plan", version: 2 },
      dryRun: false,
    });
  });
});

const commit = "1111111111111111111111111111111111111111";
const result = (...rest: string[]): string[] => [
  "result",
  "--issue",
  "DSP-1",
  "--check",
  "k1",
  "--verdict",
  "pass",
  "--commit",
  commit,
  ...rest,
];
const resultArgs = {
  issue: "DSP-1",
  check: "k1",
  verdict: "pass",
  commit,
};

describe("a bare - given to a text flag", () => {
  const bareDash = (flag: string): string =>
    `${flag} - sends the one character "-". ${flag}-file <path> reads ${flag} from a file, and ${flag}-file - reads it from stdin. One flag of a call may read stdin.`;

  // If this test fails because it is brittle, delete it.
  test("is refused once per flag, in command-line order, listing no flags", () => {
    expect(
      parseCommand(result("--run", "-", "--observed", "-", "--negative-control", "-"), noFiles)
    ).toEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--run"), bareDash("--observed"), bareDash("--negative-control")],
      aboutAFlag: false,
    });
  });

  test("--run=- reads as --run -", () => {
    expect(parseCommand(result("--run=-"), noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--run")],
      aboutAFlag: false,
    });
    expect(parseCommand(result("--run=-"), noFiles)).toEqual(
      parseCommand(result("--run", "-"), noFiles)
    );
  });

  test("an enum flag is a text flag", () => {
    expect(
      parseCommand(
        ["result", "--issue", "DSP-1", "--check", "k1", "--verdict", "-", "--commit", commit],
        noFiles
      )
    ).toEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--verdict")],
      aboutAFlag: false,
    });
  });

  test("dispatch artifact --path - names a local file and passes", () => {
    expect(
      parseCommand(["artifact", "--issue", "DSP-1", "--name", "a.txt", "--path", "-"], noFiles)
    ).toEqual({
      kind: "call",
      tool: "dispatch_artifact",
      args: { issue: "DSP-1", name: "a.txt", path: "-" },
      dryRun: false,
    });
  });

  test("a list flag sends it, and a number or JSON flag refuses it as before, listing the flags", () => {
    expect(
      parseCommand(["issue", "--project", "DSP", "--title", "T", "--label", "-"], noFiles)
    ).toEqual({
      kind: "call",
      tool: "dispatch_issue",
      args: { project: "DSP", title: "T", labels: ["-"] },
      dryRun: false,
    });
    expect(
      parseCommand(["issue-update", "--issue", "DSP-1", "--priority", "-"], noFiles)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_issue_update",
      problems: ['--priority must be a number, not "-"'],
    });
    expect(
      parseCommand(["doc-edit", "--issue", "DSP-1", "--ops-json", "-"], noFiles)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_doc_edit",
      problems: [expect.stringMatching(/^--ops-json is not JSON: ./)],
    });
  });

  test("a - that --<field>-file read from a file or stdin passes", () => {
    const dashes = {
      readText: (path: string): string => {
        if (path === "f" || path === "-") return "-";
        throw new Error(`unexpected read ${path}`);
      },
    };
    expect(parseCommand(result("--run-file", "f", "--observed-file", "-"), dashes)).toEqual({
      kind: "call",
      tool: "dispatch_result",
      args: { ...resultArgs, run: "-", observed: "-" },
      dryRun: false,
    });
  });

  test("a longer value that starts with -, or holds - or | among other characters, passes as given", () => {
    expect(
      parseCommand(
        result(
          "--run",
          "-run 'A|B'",
          "--observed=--- PASS: X",
          "--negative-control",
          "go test -run 'A|B' | tee out"
        ),
        noFiles
      )
    ).toEqual({
      kind: "call",
      tool: "dispatch_result",
      args: {
        ...resultArgs,
        run: "-run 'A|B'",
        observed: "--- PASS: X",
        negative_control: "go test -run 'A|B' | tee out",
      },
      dryRun: false,
    });
  });

  // If this test fails because it is brittle, delete it.
  test("beside any other problem, the refusal keeps both, in command-line order, and lists the flags", () => {
    const file = {
      readText: (path: string): string => {
        if (path === "f") return "x";
        throw new Error(`unexpected read ${path}`);
      },
    };
    expect(parseCommand(result("--run", "-", "--run", "-"), noFiles)).toStrictEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--run"), "--run is given twice"],
    });
    expect(parseCommand(result("--run", "-", "--run-file", "f"), file)).toStrictEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--run"), "--run and --run-file both set run"],
    });
    expect(parseCommand(["read", "--issue", "-", "ACME-12"], noFiles)).toStrictEqual({
      kind: "refused",
      tool: "dispatch_read",
      problems: [bareDash("--issue"), "unexpected argument ACME-12: --issue is already -"],
    });
    expect(parseCommand(result("--run", "-", "--runn", "x"), noFiles)).toStrictEqual({
      kind: "refused",
      tool: "dispatch_result",
      problems: [bareDash("--run"), "unknown flag --runn"],
    });
  });
});

describe("stdin read by two flags", () => {
  const stdinPaths = ["-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"];
  const recordingReads = (): { readonly reads: string[]; readonly io: typeof noFiles } => {
    const reads: string[] = [];
    const io = {
      readText: (path: string): string => {
        reads.push(path);
        if (stdinPaths.includes(path)) return "x";
        if (path === "f") return "file text";
        throw new Error(`unexpected read ${path}`);
      },
    };
    return { reads, io };
  };

  test("are refused, naming both flags and paths in command-line order, and the second is not read", () => {
    for (const path of stdinPaths) {
      const after = recordingReads();
      expect(
        parseCommand(result("--run-file", "-", "--observed-file", path), after.io),
        path
      ).toStrictEqual({
        kind: "refused",
        tool: "dispatch_result",
        problems: [`--run-file - and --observed-file ${path} both read stdin; only one flag can`],
      });
      expect(after.reads, path).toEqual(["-"]);

      const before = recordingReads();
      expect(
        parseCommand(result("--observed-file", path, "--run-file", "-"), before.io),
        path
      ).toStrictEqual({
        kind: "refused",
        tool: "dispatch_result",
        problems: [`--observed-file ${path} and --run-file - both read stdin; only one flag can`],
      });
      expect(before.reads, path).toEqual([path]);
    }
  });

  test("one flag reads stdin by any path that names it, as before", () => {
    for (const path of stdinPaths) {
      const { reads, io } = recordingReads();
      expect(parseCommand(result("--run-file", path, "--observed-file", "f"), io), path).toEqual({
        kind: "call",
        tool: "dispatch_result",
        args: { ...resultArgs, run: "x", observed: "file text" },
        dryRun: false,
      });
      expect(reads, path).toEqual([path, "f"]);
    }
  });

  const upload = (...rest: string[]): string[] => [
    "artifact",
    "--issue",
    "DSP-1",
    "--name",
    "a.txt",
    ...rest,
  ];

  test("an upload's --path that names stdin is a reader beside a -file flag", () => {
    for (const path of stdinPaths.filter((stdinPath) => stdinPath !== "-")) {
      expect(
        parseCommand(upload("--path", path, "--summary-file", "-"), recordingReads().io),
        path
      ).toStrictEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [`--path ${path} and --summary-file - both read stdin; only one flag can`],
      });
      expect(
        parseCommand(upload("--summary-file", "-", "--path", path), recordingReads().io),
        path
      ).toStrictEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [`--summary-file - and --path ${path} both read stdin; only one flag can`],
      });
      expect(parseCommand(upload("--path", path), noFiles), path).toEqual({
        kind: "call",
        tool: "dispatch_artifact",
        args: { issue: "DSP-1", name: "a.txt", path },
        dryRun: false,
      });
    }
    expect(parseCommand(upload("--path", "-", "--summary-file", "-"), recordingReads().io)).toEqual(
      {
        kind: "call",
        tool: "dispatch_artifact",
        args: { issue: "DSP-1", name: "a.txt", path: "-", summary: "x" },
        dryRun: false,
      }
    );
  });

  test("an upload's --path-file whose text names stdin is a reader too", () => {
    for (const path of stdinPaths.filter((stdinPath) => stdinPath !== "-")) {
      const pathInFile = {
        readText: (read: string): string => {
          if (read === "p") return path;
          if (stdinPaths.includes(read)) return "x";
          throw new Error(`unexpected read ${read}`);
        },
      };
      expect(
        parseCommand(upload("--path-file", "p", "--summary-file", "-"), pathInFile),
        path
      ).toEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [
          expect.stringMatching(
            /^--path-file .+ and --summary-file - both read stdin; only one flag can$/
          ),
        ],
      });
      expect(
        parseCommand(upload("--summary-file", "-", "--path-file", "p"), pathInFile),
        path
      ).toEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [
          expect.stringMatching(
            /^--summary-file - and --path-file .+ both read stdin; only one flag can$/
          ),
        ],
      });
      expect(parseCommand(upload("--path-file", "p"), pathInFile), path).toEqual({
        kind: "call",
        tool: "dispatch_artifact",
        args: { issue: "DSP-1", name: "a.txt", path },
        dryRun: false,
      });

      const pathOnStdin = {
        readText: (read: string): string => {
          if (read === "-") return path;
          throw new Error(`unexpected read ${read}`);
        },
      };
      expect(parseCommand(upload("--path-file", "-"), pathOnStdin), path).toEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [
          expect.stringMatching(
            /^--path-file .+ and --path-file .+ both read stdin; only one flag can$/
          ),
        ],
      });
    }
    const dashInFile = {
      readText: (read: string): string => {
        if (read === "p") return "-";
        if (read === "-") return "x";
        throw new Error(`unexpected read ${read}`);
      },
    };
    expect(parseCommand(upload("--path-file", "p", "--summary-file", "-"), dashInFile)).toEqual({
      kind: "call",
      tool: "dispatch_artifact",
      args: { issue: "DSP-1", name: "a.txt", path: "-", summary: "x" },
      dryRun: false,
    });
  });

  test("a refusal of an upload's --path-file names the file and the path it holds", () => {
    const pathInFile = {
      readText: (read: string): string => {
        if (read === "p") return "/dev/stdin";
        if (read === "-") return "x";
        throw new Error(`unexpected read ${read}`);
      },
    };
    expect(
      parseCommand(upload("--path-file", "p", "--summary-file", "-"), pathInFile)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_artifact",
      problems: [
        "--path-file p (which holds /dev/stdin) and --summary-file - both read stdin; only one flag can",
      ],
    });
    expect(
      parseCommand(upload("--summary-file", "-", "--path-file", "p"), pathInFile)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_artifact",
      problems: [
        "--summary-file - and --path-file p (which holds /dev/stdin) both read stdin; only one flag can",
      ],
    });
    const pathOnStdin = {
      readText: (read: string): string => {
        if (read === "-") return "/dev/stdin";
        throw new Error(`unexpected read ${read}`);
      },
    };
    expect(parseCommand(upload("--path-file", "-"), pathOnStdin)).toStrictEqual({
      kind: "refused",
      tool: "dispatch_artifact",
      problems: [
        "--path-file - and --path-file - (which holds /dev/stdin) both read stdin; only one flag can",
      ],
    });
    for (const path of stdinPaths.filter((stdinPath) => stdinPath !== "-")) {
      const samePathOnStdin = {
        readText: (read: string): string => {
          if (read === path) return path;
          throw new Error(`unexpected read ${read}`);
        },
      };
      expect(parseCommand(upload("--path-file", path), samePathOnStdin), path).toStrictEqual({
        kind: "refused",
        tool: "dispatch_artifact",
        problems: [
          `--path-file ${path} and --path-file ${path} (which holds ${path}) both read stdin; only one flag can`,
        ],
      });
    }
  });

  test("an --image that names stdin is a reader beside another one, on ask, comment and message", () => {
    const post = (command: string, ...rest: string[]): string[] => [
      command,
      "--issue",
      "DSP-1",
      ...rest,
    ];
    const twoReaders = (tool: string, first: string, second: string) => ({
      kind: "refused" as const,
      tool,
      problems: [`${first} and ${second} both read stdin; only one flag can`],
    });
    for (const path of stdinPaths.filter((stdinPath) => stdinPath !== "-")) {
      const after = recordingReads();
      expect(
        parseCommand(post("comment", "--body-file", "-", "--image", path), after.io),
        path
      ).toStrictEqual(twoReaders("dispatch_comment", "--body-file -", `--image ${path}`));
      expect(after.reads, path).toEqual(["-"]);

      const before = recordingReads();
      expect(
        parseCommand(post("comment", "--image", path, "--body-file", "-"), before.io),
        path
      ).toStrictEqual(twoReaders("dispatch_comment", `--image ${path}`, "--body-file -"));
      expect(before.reads, path).toEqual([]);
    }
    const textFileFlags = [
      { command: "ask", flag: "--question-file" },
      { command: "comment", flag: "--body-file" },
      { command: "message", flag: "--body-file" },
    ];
    for (const { command, flag } of textFileFlags) {
      expect(
        parseCommand(post(command, flag, "-", "--image", "/dev/stdin"), recordingReads().io),
        command
      ).toStrictEqual(twoReaders(`dispatch_${command}`, `${flag} -`, "--image /dev/stdin"));
    }
    expect(
      parseCommand(
        post("comment", "--body", "x", "--image", "/dev/stdin", "--image", "/dev/fd/0"),
        noFiles
      )
    ).toStrictEqual(twoReaders("dispatch_comment", "--image /dev/stdin", "--image /dev/fd/0"));

    expect(parseCommand(post("comment", "--body", "x", "--image", "/dev/stdin"), noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "x", images: ["/dev/stdin"] },
      dryRun: false,
    });
    const { reads, io } = recordingReads();
    expect(parseCommand(post("comment", "--body-file", "-", "--image", "-"), io)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "x", images: ["-"] },
      dryRun: false,
    });
    expect(reads).toEqual(["-"]);
  });
});

describe("a file flag whose bytes are not UTF-8", () => {
  const bytes = Uint8Array.of(0x41, 0xff);
  const notUtf8 = {
    readText: (path: string): string => {
      if (path === "bad") throw new NotUtf8Error(bytes);
      throw new Error(`unexpected read ${path}`);
    },
  };

  test("is refused for the bytes, naming the field the flag sets, unless the argv is refused for a field given twice, in either order", () => {
    expect(
      parseCommand(["comment", "--issue", "DSP-1", "--body-file", "bad"], notUtf8)
    ).toStrictEqual({ kind: "unstorable", tool: "dispatch_comment", field: "body", bytes });
    expect(
      parseCommand(["comment", "--issue", "DSP-1", "--body-file", "bad", "--body", "x"], notUtf8)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: ["--body-file and --body both set body"],
    });
    expect(
      parseCommand(["comment", "--issue", "DSP-1", "--body", "x", "--body-file", "bad"], notUtf8)
    ).toStrictEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: ["--body and --body-file both set body"],
    });
  });
});

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

function run(
  tool: string,
  args: Record<string, unknown>,
  answer: NonNullable<Parameters<typeof fakeDispatchFetch>[0]>["handler"],
  env: Record<string, string> | null = {}
) {
  const dispatch = fakeDispatchFetch({ handler: answer });
  const result = executeDispatchTool({
    tool,
    args,
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    ...(env === null ? {} : { env }),
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: keyedLayer(dispatch.fetchImpl) as typeof fetch,
  });
  return { result, requests: dispatch.calls };
}

test("dispatch engine snapshot reads the project's state and watermark as JSON", async () => {
  const parsed = parseCommand(["engine", "snapshot", "--project", "CORE"], noFiles);
  expect(parsed).toEqual({
    kind: "call",
    tool: "dispatch_engine_snapshot",
    dryRun: false,
    args: { project: "CORE" },
  });
  const snapshot = { project: "CORE", watermark: 17, issues: [{ issue_key: "CORE-1" }] };
  const { result, requests } = run("dispatch_engine_snapshot", { project: "CORE" }, () =>
    Response.json(snapshot)
  );
  expect(JSON.parse((await result).text)).toEqual(snapshot);
  expect(requests.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`)).toEqual([
    "GET /api/v2/engine/snapshot?project=CORE",
  ]);
});

test.each([
  {
    name: "uses its start epoch rather than the replacement's epoch",
    env: { LEGION_AUTHORITY_EPOCH: "1" },
    epoch: 1,
  },
  { name: "sends a null epoch when no environment was provided", env: null, epoch: null },
])("work close $name", async ({ env, epoch }) => {
  const { result, requests } = run(
    "dispatch_work_close",
    { issue: "CORE-1", result: "verified" },
    ({ method, url, body }) => {
      if (method === "POST") {
        const requested = JSON.parse(body);
        return Response.json(
          {
            request_id: requested.request_id,
            request_kind: "work_decision",
            answer: "refused",
            reason: "authority_stale",
            current_revision: 21,
            result: null,
          },
          { status: 409 }
        );
      }
      return Response.json(
        url.pathname.endsWith("work-record")
          ? { run_epoch: 1, mode_epoch: 1, authority_epoch: 2, record_revision: 1 }
          : { key: "CORE-1", last_seq: 21 }
      );
    },
    env
  );
  expect((await result).refused).toBe(true);
  const sent = requests.find((request) => request.method === "POST");
  expect(JSON.parse(sent?.body ?? "{}").authority_epoch).toBe(epoch);
});

test("work delivery-set uses its start epoch and returns the stale refusal", async () => {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-delivery-set-"));
  try {
    const file = join(dir, "delivery.json");
    const input = {
      authority_epoch: 2,
      request_id: "b816223b-fc63-405c-a880-45d5eb453efc",
      delivers: "Report readers",
    };
    writeFileSync(file, JSON.stringify(input));
    const { result, requests } = run(
      "dispatch_work_delivery_set",
      { issue: "CORE-1", file },
      ({ body }) =>
        JSON.parse(body).authority_epoch === 1
          ? Response.json(
              {
                request_id: input.request_id,
                request_kind: "delivery_set",
                answer: "refused",
                reason: "authority_stale",
                current_revision: 21,
                result: null,
              },
              { status: 409 }
            )
          : Response.json({
              request_id: input.request_id,
              request_kind: "delivery_set",
              answer: "committed",
              reason: null,
              current_revision: 21,
              result: {},
            }),
      { LEGION_AUTHORITY_EPOCH: "1" }
    );
    expect(JSON.parse((await result).text).reason).toBe("authority_stale");
    expect(requests).toHaveLength(1);
    expect(requests[0]?.method).toBe("PUT");
    expect(JSON.parse(requests[0]?.body ?? "{}")).toEqual({ ...input, authority_epoch: 1 });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("issue JSON read prints the recorded mode and epochs without reading the event log", async () => {
  const issue = { ...issueBody("CORE-1"), mode: "a2", mode_epoch: 2, run_epoch: 3 };
  const { result, requests } = run(
    "dispatch_read",
    { issue: issue.key, json: true },
    () => Response.json(issue)
  );

  expect(JSON.parse((await result).text)).toEqual(issue);
  expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
    "GET /api/v1/whoami",
    "GET /api/v1/issues/CORE-1",
  ]);
});

test("work close retries the exact request after Dispatch commits but loses the answer", async () => {
  const state = mkdtempSync(join(tmpdir(), "dispatch-close-"));
  const work = "/api/v2/issues/CORE-1/work-record";
  let revision = 4;
  let firstBody: string | undefined;
  const dispatch = fakeDispatchFetch({
    handler: (call) => {
      switch (`${call.method} ${call.url.pathname}`) {
        case `GET ${work}`:
          return Response.json({
            run_epoch: 1,
            mode_epoch: 1,
            authority_epoch: 1,
            record_revision: revision,
          });
        case "GET /api/v1/issues/CORE-1":
          return Response.json({ ...issueBody("CORE-1"), last_seq: revision });
        case `POST ${work}/decisions`: {
          if (firstBody === undefined) {
            firstBody = call.body;
            revision++;
            return Response.json({ error: "Bad gateway" }, { status: 502 });
          }
          expect(call.body).toBe(firstBody);
          const { request_id } = JSON.parse(call.body);
          return Response.json({ request_id, answer: "accepted", current_revision: revision });
        }
        default:
          throw new Error(`unexpected ${call.method} ${call.url.pathname}`);
      }
    },
  });
  const invoke = (args: Record<string, unknown>) =>
    executeDispatchTool({
      tool: "dispatch_work_close",
      args,
      cwd: "/workspace",
      host: "omp",
      sessionId: "session-1",
      config,
      env: { DISPATCH_STATE_DIR: state },
      fetchImpl: dispatch.fetchImpl,
    });
  const args = { issue: "CORE-1", result: "verified" };
  try {
    const error: unknown = await invoke(args).catch((err: unknown) => err);
    expect(firstBody).toBeDefined();
    const id = JSON.parse(firstBody ?? "{}").request_id as string;
    expect(String(error)).toContain(`--request-id ${id}`);
    expect((await invoke({ ...args, request_id: id })).text).toContain(id);
    expect(dispatch.calls.map((call) => call.method)).toEqual(["GET", "GET", "POST", "POST"]);
  } finally {
    rmSync(state, { recursive: true });
  }
});

describe("proven sessions in config and project listings", () => {
  test("set sends PUT with the acting session", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "set", setting: "proven-sessions", value: "true", project: "CORE" },
      () => Response.json(projectBody(true))
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "PUT /api/v1/projects/CORE/proven-sessions",
    ]);
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toEqual(projectBody(true));
  });

  test("unset sends DELETE with the acting session in the query", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", setting: "proven-sessions", project: "CORE" },
      () => Response.json(projectBody(false))
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`)).toEqual(
      ["DELETE /api/v1/projects/CORE/proven-sessions?session=session-1"]
    );
    expect(JSON.parse(answered.text)).toEqual(projectBody(false));
  });

  // If this test fails because it is brittle, delete it.
  test("a refusal prints the server's code before its message", async () => {
    for (const [action, value, code, message] of [
      ["unset", undefined, "OAUTH_SCOPE_REQUIRED", "this route needs the person scope"],
      ["set", "true", "PROJECT_SCOPE", "this token is scoped to project OPS"],
    ] as const) {
      const { result } = run(
        "dispatch_config",
        {
          action,
          setting: "proven-sessions",
          project: "CORE",
          ...(value === undefined ? {} : { value }),
        },
        () => Response.json({ code, error: message }, { status: 403 })
      );
      await expect(result, action).rejects.toThrow(`${code}: ${message}`);
    }
  });

  test("dispatch projects prints proven sessions on only for a project whose row has it", async () => {
    const { result } = run("dispatch_projects", {}, () =>
      Response.json([projectBody(true), { ...projectBody(false), key: "OPS", name: "Ops" }])
    );

    const answered = await result;

    expect(answered.text).toBe("CORE Core proven sessions on\nOPS Ops");
    expect(answered.details).toEqual({
      projects: [
        { key: "CORE", name: "Core" },
        { key: "OPS", name: "Ops" },
      ],
    });
  });
});

describe("spec source listing and config removal", () => {
  test("list of a project that names none sends GET and says so", async () => {
    const { result, requests } = run(
      "dispatch_spec_source",
      { action: "list", project: "CORE" },
      () => Response.json([])
    );

    const answered = await result;

    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "GET /api/v1/projects/CORE/spec-sources",
    ]);
    expect(answered.text).toBe("CORE names no spec source.");
    expect(answered.details).toEqual({ project: "CORE", sources: [] });
  });

  test("list prints each source as repo@branch, in the order Dispatch answered", async () => {
    const { result } = run("dispatch_spec_source", { action: "list", project: "CORE" }, () =>
      Response.json([
        specSourceBody("CORE", "acme/app", "release"),
        specSourceBody("CORE", "acme/lib", "main"),
      ])
    );

    const answered = await result;

    expect(answered.text).toBe("Spec sources of CORE:\n- acme/app@release\n- acme/lib@main");
    expect(answered.details).toEqual({
      project: "CORE",
      sources: [
        { repo: "acme/app", branch: "release", enabled: true },
        { repo: "acme/lib", branch: "main", enabled: true },
      ],
    });
  });

  test("config removal sends the acting session and preserves the 204", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", project: "CORE", setting: "spec-sources/acme/app" },
      () => new Response(null, { status: 204 })
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`)).toEqual(
      ["DELETE /api/v1/projects/CORE/spec-sources/acme/app?session=session-1"]
    );
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toBeNull();
    expect(answered.details).toEqual({ setting: "spec-sources/acme/app", value: null });
  });
});

describe("architecture source listing and config writes", () => {
  test("config set sends the source branch with the acting session", async () => {
    const source = architectureSource({ last_sync_at: null, last_commit: null, components: 0 });
    const { result, requests } = run(
      "dispatch_config",
      { action: "set", project: "CORE", setting: "architecture-sources/acme/infra", value: "main" },
      () => Response.json(source)
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "PUT /api/v1/projects/CORE/architecture-sources/acme/infra",
    ]);
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      branch: "main",
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toEqual(source);
  });

  test("list of a project that has none sends GET and says so", async () => {
    const { result, requests } = run(
      "dispatch_architecture_source",
      { action: "list", project: "CORE" },
      () => Response.json([])
    );

    const answered = await result;

    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "GET /api/v1/projects/CORE/architecture-sources",
    ]);
    expect(answered.text).toBe("CORE has no architecture source.");
    expect(answered.details).toEqual({ project: "CORE", sources: [] });
  });

  // If this test fails because it is brittle, delete it.
  test("list prints each source's commit, components and last error, in the order Dispatch answered", async () => {
    const { result } = run(
      "dispatch_architecture_source",
      { action: "list", project: "CORE" },
      () =>
        Response.json([
          architectureSource(),
          architectureSource({
            repo: "acme/app",
            branch: "release",
            last_commit: "c0ffee",
            last_error: "api.md: duplicate component id",
            components: 1,
          }),
          architectureSource({
            repo: "acme/new",
            last_sync_at: null,
            last_commit: null,
            components: 0,
          }),
        ])
    );

    const answered = await result;

    expect(answered.text).toBe(
      [
        "Architecture sources of CORE:",
        "- acme/infra@main: commit abc1234, 3 components",
        "- acme/app@release: commit c0ffee, 1 component, last error: api.md: duplicate component id",
        "- acme/new@main: no commit imported, 0 components",
      ].join("\n")
    );
    expect(answered.details).toEqual({
      project: "CORE",
      sources: [
        { repo: "acme/infra", branch: "main", commit: "abc1234", error: null, components: 3 },
        {
          repo: "acme/app",
          branch: "release",
          commit: "c0ffee",
          error: "api.md: duplicate component id",
          components: 1,
        },
        { repo: "acme/new", branch: "main", commit: null, error: null, components: 0 },
      ],
    });
  });

  test("config unset sends DELETE with the acting session", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", project: "CORE", setting: "architecture-sources/acme/infra" },
      () => new Response(null, { status: 204 })
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "DELETE /api/v1/projects/CORE/architecture-sources/acme/infra",
    ]);
    const sent = JSON.parse(requests[0]?.body ?? "") as Record<string, unknown>;
    expect(Object.keys(sent)).toEqual(["actor"]);
    expect(sent.actor).toMatchObject({ kind: "session", id: "session-1" });
    expect(JSON.parse(answered.text)).toBeNull();
    expect(answered.details).toEqual({ setting: "architecture-sources/acme/infra", value: null });
  });

  test("invalid config source paths and values are refused before any request", async () => {
    for (const [args, message] of [
      [
        { action: "set", project: "CORE", setting: "architecture-sources/acme", value: "main" },
        "Use architecture-sources/owner/name to name a source.",
      ],
      [
        { action: "unset", project: "CORE", setting: "architecture-sources/acme" },
        "Use architecture-sources/owner/name to name a source.",
      ],
      [
        { action: "set", project: "CORE", setting: "architecture-sources/acme/infra", value: " " },
        "A source branch must not be blank.",
      ],
    ] as const) {
      const { result, requests } = run("dispatch_config", args, () =>
        Response.json(architectureSource())
      );
      await expect(result, JSON.stringify(args)).rejects.toThrow(message);
      expect(requests, JSON.stringify(args)).toEqual([]);
    }
  });

  test("a refusal of add or remove keeps the server's code and status, and prints the code before its message", async () => {
    for (const [args, status, code, error] of [
      [
        {
          action: "set",
          project: "CORE",
          setting: "architecture-sources/acme/infra",
          value: "main",
        },
        409,
        "SOURCE_ACCESS",
        "the GitHub App cannot read acme/infra",
      ],
      [
        { action: "unset", project: "CORE", setting: "architecture-sources/acme/infra" },
        404,
        "SOURCE_NOT_FOUND",
        "no architecture source acme/infra configured for CORE",
      ],
    ] as const) {
      const { result } = run("dispatch_config", args, () =>
        Response.json({ code, error }, { status })
      );

      await expect(result, code).rejects.toMatchObject({
        code,
        status,
        message: `${code}: ${error}`,
      });
    }
  });
});
