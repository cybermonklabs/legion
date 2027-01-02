import { describe, expect, test } from "bun:test";
import {
  type DispatchToolSpec,
  dispatchToolSchema,
  dispatchToolSpecs,
  ISSUE_KEY_PATTERN,
  zodSchemaApi,
} from "@legion/contracts";
import { z } from "zod";
import { shellWords } from "../../test/shell-words";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  type CommandOutsideTheSpecs,
  commandFlags,
  commandHelp,
  commandLine,
  commandName,
  commandsHelp,
  flagName,
  parseCommand,
  toolForCommand,
} from "../dispatch-command";
import { firstSentence } from "../dispatch-command-help";
import { hostlessTools } from "../dispatch-commands/table";
import { noFiles, run } from "./dispatch-command-test-run";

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

  test("milestone set help names the task flags accepted by the CLI", () => {
    const help = commandHelp("dispatch_milestone");
    expect(help).toContain("While Legion holds the plan, only its architect can change milestones");
    const usage = help.split("\n").find((line) => line.includes("dispatch milestone set"));
    expect(usage).toContain("[--task TASK ... | --clear-tasks]");
    expect(commandFlags("dispatch_milestone")).toContain("--task");
    expect(commandFlags("dispatch_milestone")).toContain("--clear-tasks");
    expect(help).toContain("The list replaces the previous tasks.");
  });

  test("milestone set takes ordered issue keys, waits and an expected delivery time", () => {
    const target = ["milestone", "set", "--issue", "ACME-12", "--id", "first-eval"];
    const argv = [
      ...target,
      "--issue-member",
      "OPEN-9",
      "--issue-member",
      "ACME-14",
      "--wait-for-milestone",
      "prototype",
      "--wait-for-milestone",
      "OPEN-9/review",
      "--wait-for-issue",
      "OPEN-8",
      "--wait-for-ask",
      "86529d41-f4dd-4981-8498-758675c04298",
      "--wait-for-ask",
      "850c7871-66ed-45c4-bcc5-798c07db6891",
      "--expected-at",
      "2030-04-05T12:00:00Z",
    ];
    const parsed = parseCommand(argv, noFiles);
    expect(parsed).toMatchObject({
      kind: "call",
      tool: "dispatch_milestone",
      args: {
        action: "set",
        issue: "ACME-12",
        id: "first-eval",
        issues: ["OPEN-9", "ACME-14"],
        wait_for_milestones: ["prototype", "OPEN-9/review"],
        wait_for_issues: ["OPEN-8"],
        wait_for_asks: [
          "86529d41-f4dd-4981-8498-758675c04298",
          "850c7871-66ed-45c4-bcc5-798c07db6891",
        ],
        expected_at: "2030-04-05T12:00:00Z",
      },
    });
    expect(
      parseCommand([...target, "--clear-issues", "--clear-waits", "--clear-expected"], noFiles)
    ).toMatchObject({
      kind: "call",
      args: { issues: [], clear_waits: true, clear_expected: true },
    });
  });

  test("milestone list reports fulfilled, missing and omitted milestone waits", async () => {
    const base = {
      id: "publish",
      name: "Publish the evaluation",
      order: 0,
      tasks: [],
      missing_tasks: [],
      done_at: null,
      due_date: null,
    };
    const previous = run("dispatch_milestone", { action: "list", issue: "ACME-12" }, () =>
      Response.json({ milestones: [{ ...base, waits_for: { milestones: ["draft"], issues: [] } }] })
    );
    expect((await previous.result).text).toContain("waits for milestones draft");
    const modern = run("dispatch_milestone", { action: "list", issue: "ACME-12" }, () =>
      Response.json({
        milestones: [
          {
            ...base,
            expected_at: "2030-04-04T12:00:00Z",
            waits_until: "2030-04-05T12:00:00Z",
            waits_for: {
              milestones: ["draft", "SHIP-1/review", "SHIP-2/test", "SHIP-3/approve"],
              milestone_details: [
                { ref: "draft", name: "Write the draft" },
                { ref: "SHIP-1/review", name: "Review", done_at: "2030-04-03T12:00:00Z" },
                { ref: "SHIP-2/test", missing: true },
                { ref: "SHIP-3/approve", name: "Approve", issue_closed_at: "2030-04-03T12:00:00Z" },
              ],
              omitted_milestones: 1,
              issues: [],
            },
          },
        ],
      })
    );
    const { text } = await modern.result;
    expect(text).toContain("waits for milestones draft (Write the draft)");
    expect(text).toContain("SHIP-1/review (Review, done)");
    expect(text).toContain("SHIP-2/test (removed)");
    expect(text).toContain("SHIP-3/approve (Approve, issue closed)");
    expect(text).toContain("1 waiting milestone omitted");
    expect(text).toContain("expected delivery 2030-04-04T12:00:00Z");
    expect(text).toContain("waits until 2030-04-05T12:00:00Z");
  });

  test("milestone status takes a blocked reason and an explicit clear flag", async () => {
    const target = ["milestone", "set", "--issue", "ACME-12", "--id", "first-eval"];
    expect(
      parseCommand(
        [...target, "--status", "blocked", "--status-note", "Waiting for review"],
        noFiles
      )
    ).toMatchObject({
      kind: "call",
      args: { status: "blocked", status_note: "Waiting for review" },
    });
    expect(parseCommand([...target, "--clear-status"], noFiles)).toMatchObject({
      kind: "call",
      args: { status: null },
    });
    for (const invalid of ["done", "null"]) {
      const parsed = parseCommand([...target, "--status", invalid], noFiles);
      if (parsed.kind !== "call") throw new Error(`the CLI did not parse --status ${invalid}`);
      const { result, requests } = run(parsed.tool, parsed.args, () => {
        throw new Error("invalid status reached Dispatch");
      });
      await expect(result).rejects.toThrow("status");
      expect(requests).toEqual([]);
    }
  });

  test("a split milestone name names the extra word and shows how to quote it", () => {
    const target = ["milestone", "set", "--issue", "ACME-12", "--id", "first-eval", "--name"];
    expect(parseCommand([...target, "First", "evaluation"], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_milestone",
      problems: ["unexpected argument 'evaluation': put a value with spaces in quotes"],
    });
    expect(parseCommand([...target, "First evaluation"], noFiles)).toMatchObject({
      kind: "call",
      args: { action: "set", name: "First evaluation" },
    });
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
  test("dispatch --help lists every command with its whole statement, and an unknown command's refusal names each", () => {
    const outside = COMMANDS_OUTSIDE_THE_SPECS.map(({ name, sentence }) => [name, sentence]);
    const declared = dispatchToolSpecs.map(({ name, description }) => [
      commandName(name),
      description.split(/(?<=[.!?])\s/)[0],
    ]);
    const rows = commandsHelp(hostlessTools)
      .split("\n")
      .flatMap((line) => {
        const row = /^ {2}([a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*) {2,}(\S.*)$/.exec(line);
        return row === null ? [] : [row.slice(1)];
      });
    expect(rows).toEqual([...declared, ...outside]);
    for (const { name, sentence, help } of COMMANDS_OUTSIDE_THE_SPECS)
      expect(help().split("\n\n")[1], name).toStartWith(sentence);
    const refused = parseCommand(["isue"], noFiles);
    if (refused.kind !== "refused") throw new Error(`isue was not refused: ${refused.kind}`);
    expect(refused.problems.join("\n")).toContain(
      `the commands are: ${rows.map(([name]) => name).join(", ")}`
    );
  });

  test("each command without a declaration does a job that no other command does, but the one that it replaces", () => {
    type Stated = Pick<CommandOutsideTheSpecs, "name" | "sentence" | "replaces">;
    const declared = dispatchToolSpecs.map(
      ({ name, description }): Stated => ({ name: commandName(name), sentence: description })
    );
    const sharedJobs = (outside: readonly Stated[], specs: readonly Stated[]): string[] => {
      const jobs = [...specs, ...outside].map(({ name, sentence, replaces }) => ({
        name,
        replaces,
        job: firstSentence(sentence)
          .trim()
          .replace(/[.!?]+$/, "")
          .split(/\s+/)
          .join(" ")
          .toLowerCase(),
      }));
      return jobs.slice(specs.length).flatMap(({ name, job, replaces }, at) =>
        jobs
          .slice(0, specs.length + at)
          .filter(
            (other) => other.job === job && other.name !== replaces && other.replaces !== name
          )
          .map((other) => `${name} and ${other.name} do the same job: ${job}`)
      );
    };
    expect(sharedJobs(COMMANDS_OUTSIDE_THE_SPECS, declared)).toEqual([]);

    const pin = { name: "pin", sentence: "Pin a thread. It sends nothing." };
    const again = { name: "login", sentence: "Pin  a thread" };
    const shared = ["login and pin do the same job: pin a thread"];
    expect(sharedJobs([again], [pin])).toEqual(shared);
    expect(sharedJobs([pin, again], [])).toEqual(shared);

    const taking = { ...again, replaces: "pin" };
    expect(sharedJobs([taking], [pin])).toEqual([]);
    expect(sharedJobs([pin, taking], [])).toEqual([]);
    expect(sharedJobs([taking, pin], [])).toEqual([]);
    const third = { name: "proxy", sentence: "Pin a thread!" };
    expect(sharedJobs([taking, third], [pin])).toEqual([
      "proxy and pin do the same job: pin a thread",
      "proxy and login do the same job: pin a thread",
    ]);
  });

  test("a new command without a declaration names the nearest one, or the one that it replaces, which has an end", () => {
    const beforeTheRule = [
      "proxy",
      "login",
      "envoy-credential",
      "agent",
      "task start",
      "declare-wait",
      "report",
      "plan register",
      "task take",
      "issue close",
    ];
    const neverGrows =
      "The list beforeTheRule of this test never grows: if this is the new path of a command in it, write the path there in place of the old one.";
    type Entry = Omit<CommandOutsideTheSpecs, "sentence" | "help">;
    const nearestForm = '`nearest: { name: "<command>", why: "<why>" }`';
    const untilForm = '`until: { ends: "<end>", deletedBy: "<issue>" }`';
    const refusals = (
      { name, nearest, replaces, until }: Entry,
      commands: ReadonlyMap<string, Pick<Entry, "until">>
    ) => {
      const problems: string[] = [];
      if (!beforeTheRule.includes(name) && nearest === undefined && replaces === undefined)
        problems.push(
          `${name} is a new command: in its entry of COMMANDS_OUTSIDE_THE_SPECS, name the nearest command that exists and why that one cannot do it, ${nearestForm}, or the one that it replaces, \`replaces: "<command>"\`. Write <command> as \`dispatch --help\` prints it. ${neverGrows}`
        );
      if (nearest?.why.trim() === "")
        problems.push(`${name} does not say why ${nearest.name} cannot do it: ${nearestForm}`);
      if (
        until !== undefined &&
        (until.ends.trim() === "" || !ISSUE_KEY_PATTERN.test(until.deletedBy))
      )
        problems.push(
          `${name} is temporary: say what ends it and which issue deletes it, ${untilForm}`
        );
      for (const named of [nearest?.name, replaces])
        if (named === name) problems.push(`${name} names itself: name another command`);
        else if (named !== undefined && !commands.has(named))
          problems.push(
            `${name} names ${named}, and there is no such command: name one as \`dispatch --help\` prints it`
          );
        else if (named !== undefined && named === replaces && !commands.get(named)?.until)
          problems.push(`${name} replaces ${named}, which has no end: give ${named} ${untilForm}`);
      return problems;
    };
    const commands = new Map<string, Pick<Entry, "until">>([
      ...dispatchToolSpecs.map((spec: DispatchToolSpec) => [commandName(spec.name), spec] as const),
      ...COMMANDS_OUTSIDE_THE_SPECS.map((command) => [command.name, command] as const),
    ]);
    expect(COMMANDS_OUTSIDE_THE_SPECS.flatMap((command) => refusals(command, commands))).toEqual(
      []
    );

    const why = "it only reads";
    const until = { ends: "no session calls it", deletedBy: "ACME-1" };
    const stand = new Map<string, Pick<Entry, "until">>([
      ["login", {}],
      ["read", {}],
      ["follow", { until }],
      ["agent", { until }],
    ]);
    const cases: [Omit<Entry, "name">, string[]][] = [
      [{}, ["pin is a new command: in its entry"]],
      [{ until }, ["pin is a new command: in its entry"]],
      [{ nearest: { name: "login", why: " " } }, ["does not say why login cannot do it"]],
      [{ nearest: { name: "logon", why } }, ["names logon, and there is no such command"]],
      [{ nearest: { name: "pin", why } }, ["pin names itself"]],
      [{ replaces: "dispatch_read" }, ["names dispatch_read, and there is no such command"]],
      [{ replaces: "login" }, ["replaces login, which has no end: give login"]],
      [{ replaces: "read" }, ["replaces read, which has no end: give read"]],
      [{ replaces: "agent", until: { ...until, ends: " " } }, ["pin is temporary"]],
      [{ replaces: "agent", until: { ...until, deletedBy: "soon" } }, ["pin is temporary"]],
      [{ nearest: { name: "login", why } }, []],
      [{ nearest: { name: "read", why }, until }, []],
      [{ replaces: "agent" }, []],
      [{ replaces: "follow" }, []],
    ];
    for (const [parts, expected] of cases)
      expect(refusals({ name: "pin", ...parts }, stand), JSON.stringify(parts)).toEqual(
        expected.map((refusal) => expect.stringContaining(refusal))
      );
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

  function commandWithClearFlag(tool: string): string {
    return commandLine(tool, tool === "dispatch_milestone" ? { action: "set" } : {});
  }

  // If this test fails because it is brittle, delete it.
  test("each clear flag sends a value its field's schema takes, and a field that takes neither null nor an empty list has none", () => {
    const kept: string[] = [];
    const dropped: string[] = [];
    const specs: readonly DispatchToolSpec[] = dispatchToolSpecs;
    for (const spec of specs) {
      const fields = spec.arguments(zodSchemaApi(z)) as unknown as Record<string, z.ZodType>;
      const words = shellWords(commandWithClearFlag(spec.name)).slice(1);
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
        const prefix = commandWithClearFlag(spec.name);
        const cleared = parseCommand([...shellWords(prefix).slice(1), flag], noFiles);
        if (cleared.kind !== "call") throw new Error(`${named} was not a call: ${cleared.kind}`);
        const line = commandLine(spec.name, cleared.args);
        expect(line, named).toBe(`${prefix} ${flag}`);
        expect(parseCommand(shellWords(line).slice(1), noFiles), named).toEqual(cleared);
        checked.push(named);
      }
    }
    expect(checked).toEqual(
      expect.arrayContaining([
        "dispatch_issue_update --clear-priority",
        "dispatch_issue_update --clear-labels",
        "dispatch_ask --clear-options",
        "dispatch_milestone --clear-tasks",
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
});
