import { describe, expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import { commandFlags, commandHelp, commandName, parseCommand } from "../dispatch-command";
import { noFiles } from "./dispatch-command-test-run";

describe("the dispatch command surface", () => {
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
  test("every command that takes --issue accepts a bare key before its flags", () => {
    const commands = dispatchToolSpecs
      .map((spec) => spec.name)
      .filter((tool) => commandFlags(tool).includes("--issue"))
      .map(commandName);
    expect(commands).toContain("comment");
    for (const command of commands) {
      const prefix = command === "milestone" ? ["milestone", "list"] : command.split(" ");
      const bare = parseCommand([...prefix, "ACME-12", "--dry-run"], noFiles);
      expect(bare.kind, command).toBe("call");
      expect(bare).toEqual(parseCommand([...prefix, "--issue", "ACME-12", "--dry-run"], noFiles));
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

  test("the words before search's first flag are its --query", () => {
    for (const [words, query] of [
      [["broker", "token"], "broker token"],
      [["broker token"], "broker token"],
      [["ACME-12"], "ACME-12"],
      [["broker", "-draft", "a=b"], "broker -draft a=b"],
    ] as const) {
      for (const flags of [[], ["--project", "ACME", "--limit", "5"]]) {
        const parsed = parseCommand(["search", ...words, ...flags], noFiles);
        expect(parsed, words.join(" ")).toMatchObject({ kind: "call", args: { query } });
        expect(parsed).toEqual(parseCommand(["search", "--query", query, ...flags], noFiles));
      }
    }
  });

  test("search refuses words together with --query or --query-file", () => {
    const files = { readText: () => "token" };
    for (const [flag, ...rest] of [
      ["--query", "token"],
      ["--query-file", "q.txt"],
    ] as const) {
      expect(parseCommand(["search", "broker", flag, ...rest], files)).toEqual({
        kind: "refused",
        tool: "dispatch_search",
        problems: [`the words before the first flag and ${flag} both set query`],
      });
    }
  });

  test("search's help shows the words alone and the --query form", () => {
    expect(commandHelp("dispatch_search")).toStartWith(
      "Usage: dispatch search <words> [flags]\n       dispatch search --query <text> [flags]\n\n"
    );
  });

  test("search refuses a word that follows a flag, and a short flag", () => {
    for (const [argv, refused] of [
      [["search", "broker", "--project", "ACME", "token"], "token"],
      [["search", "broker", "-h"], "-h"],
      [["search", "broker", "-"], "-"],
    ] as const) {
      expect(parseCommand(argv, noFiles)).toEqual({
        kind: "refused",
        tool: "dispatch_search",
        problems: [`unexpected argument ${refused}: every value follows its flag`],
      });
    }
  });

  test("search refuses a flag's name after one dash, and names the flag and the exclusion", () => {
    for (const [refused, flag] of [
      ["-kind", "--kind"],
      ["-project", "--project"],
      ["-limit=5", "--limit"],
    ] as const) {
      expect(parseCommand(["search", "alpha", "broker", refused], noFiles)).toEqual({
        kind: "refused",
        tool: "dispatch_search",
        problems: [
          `unexpected argument ${refused}: write ${flag} for the flag, or --query 'alpha broker ${refused}' to exclude the word`,
        ],
      });
    }
    expect(parseCommand(["search", "--query", "alpha broker -project"], noFiles)).toMatchObject({
      kind: "call",
      args: { query: "alpha broker -project" },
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

  test("an identifier with a control character is refused, and one with white space at its end is not", () => {
    for (const [argv, flag, shown, noun] of [
      [["read", "--issue", "ACME-1\nmore"], "--issue", "ACME-1\\nmore", "issue"],
      [["results", "--issue", "ACME-1", "--at", "abc\nmore"], "--at", "abc\\nmore", "commit"],
      [["issues", "--project", "\nmore"], "--project", "\\nmore", "project"],
      [["resolve-comment", "--comment", "c1\r\nmore"], "--comment", "c1\\r\\nmore", "comment"],
      [["send-to-agent", "--session", "s\u0007", "--body", "Hi."], "--session", "s\\a", "session"],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [
          `${flag} is "${shown}", which holds a control character, so the call names no ${noun}`,
        ],
      });
    }
    const file = { readText: () => "ACME-1\n" };
    expect(parseCommand(["read", "--issue-file", "issue.txt"], file)).toMatchObject({
      kind: "call",
      args: { issue: "ACME-1\n" },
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

  test("read and doc-read take a bare reference as their first argument", () => {
    for (const command of ["read", "doc-read"]) {
      for (const ref of [
        "dispatch://ACME/artifact/plan",
        "https://dispatch.example/issues/ACME-1",
        "http://dispatch.example/issues/ACME-1",
        "HTTPS://dispatch.example/issues/ACME-1",
      ]) {
        const bare = parseCommand([command, ref, "--dry-run"], noFiles);
        expect(bare, `${command} ${ref}`).toMatchObject({ kind: "call", args: { ref } });
        expect(bare).toEqual(parseCommand([command, "--ref", ref, "--dry-run"], noFiles));
      }
      expect(commandHelp(`dispatch_${command.replace("-", "_")}`)).toMatch(
        new RegExp(`^Usage: dispatch ${command} <[^>]*reference> \\[flags\\]\n`)
      );
    }
  });

  test("a bare reference is refused after the first argument, beside --ref, and by a command other than read and doc-read", () => {
    const every = "every value follows its flag";
    for (const [argv, problem] of [
      [
        ["read", "--events", "3", "dispatch://ACME-1"],
        "unexpected argument dispatch://ACME-1: a bare reference is the --ref only as the first argument; otherwise write --ref dispatch://ACME-1",
      ],
      [
        ["read", "dispatch://ACME-1", "--ref", "dispatch://ACME-2"],
        "the reference dispatch://ACME-1 and --ref both set ref",
      ],
      [
        ["doc-read", "--ref", "dispatch://ACME-1", "dispatch://ACME-2"],
        "unexpected argument dispatch://ACME-2: --ref is already dispatch://ACME-1",
      ],
      [
        ["comment", "dispatch://ACME-1", "--issue", "ACME-1", "--body", "hi"],
        `unexpected argument dispatch://ACME-1: ${every}`,
      ],
    ] as const) {
      expect(parseCommand(argv, noFiles), argv.join(" ")).toMatchObject({
        kind: "refused",
        problems: [problem],
      });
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
