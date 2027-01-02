import { describe, expect, test } from "bun:test";
import { dispatchToolSpecs } from "@legion/contracts";
import { commandHelp, legacyCommandName, parseCommand } from "../dispatch-command";
import { NotUtf8Error } from "../dispatch-file-text";
import { commit, noFiles, result, resultArgs } from "./dispatch-command-test-run";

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

  test("every advertised text flag with a file alternative refuses a bare dash", () => {
    let commands = 0;
    let flags = 0;
    for (const spec of dispatchToolSpecs) {
      const command = legacyCommandName(spec.name);
      const rows = new Map(
        commandHelp(spec.name)
          .split("\n")
          .flatMap((line) => {
            const row = /^ {2}(--[a-z0-9-]+)(?: (<[^>]*>))?$/.exec(line);
            return row === null ? [] : [[String(row[1]), row[2] ?? ""] as const];
          })
      );
      let checked = 0;
      for (const [fileFlag, placeholder] of rows) {
        if (placeholder !== "<path>" || !fileFlag.endsWith("-file")) continue;
        const flag = fileFlag.slice(0, -"-file".length);
        const value = rows.get(flag);
        if (value === undefined || value === "<json>") continue;
        if (command === "artifact" && flag === "--path") continue;
        const parsed = parseCommand([...command.split(" "), flag, "-", "--dry-run"], noFiles);
        expect(parsed, `${command} ${flag}`).toMatchObject({
          kind: "refused",
          problems: expect.arrayContaining([bareDash(flag)]),
        });
        checked++;
      }
      if (checked > 0) commands++;
      flags += checked;
    }
    expect(commands).toBeGreaterThanOrEqual(28);
    expect(flags).toBeGreaterThanOrEqual(112);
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
