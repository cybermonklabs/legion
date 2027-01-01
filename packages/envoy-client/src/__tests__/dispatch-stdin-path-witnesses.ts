import {
  assertObservation,
  collision,
  configUsage,
  conflict,
  diagnostic,
  literal,
  type Observation,
  readFailure,
  refused,
  unexpected,
} from "./dispatch-stdin-path-diagnostics";
import { BAD_BYTES, HELD, parseWithFiles } from "./dispatch-stdin-path-sets";

const path = "/dev/stdin";
const fd = "/dev/fd/0";
const body = literal("--body", path, "--body-file");
const issue = literal("--issue", path, "--issue-file");
const query = literal("--query", path, "--query-file");
const unknown = diagnostic("unknown", ["--absent"]);

export function assertArgumentWitnesses(): void {
  const calls: [string[], Record<string, unknown>, string[]?, boolean?][] = [
    [["comment", "--body", " /dev/stdin was in Élan.\n"], { body: " /dev/stdin was in Élan.\n" }],
    [["comment", '--body="/dev/stdin"'], { body: '"/dev/stdin"' }],
    [["comment", "--body-file", path], { body: HELD }, [path]],
    [["ask", "--anchor-json-file", path], { anchor: { quote: " held " } }, [path]],
    [["ask", '--anchor-json="/dev/stdin"'], { anchor: path }],
    [["ask", "--anchor-json={}"], { anchor: {} }],
    [["ask", "--multiple"], { multiple: true }],
    [["ask", "--no-multiple"], { multiple: false }],
    [["ask", "--option=A: B"], { options: [{ label: "A", description: "B" }] }],
    [["ask", "--option", path], { options: [{ label: path }] }],
    [["issue", "--priority=1"], { priority: 1 }],
    [["issues", "--priority=none", "--priority=null"], { priority: [null, null] }],
    [["issue-update", "--clear-parent", "--clear-labels"], { parent: null, labels: [] }],
    [["comment", "--mention-role=x"], { mentions: ["role:x"] }],
    [["comment", "DSP-1"], { issue: "DSP-1" }],
    [["doc-read", "dispatch://DSP-1"], { ref: "dispatch://DSP-1" }],
    [["search", path, "held", "--dry-run"], { query: `${path} held` }, [], true],
    [["search", "-nosuch"], { query: "-nosuch" }],
    [["artifact", "--path", path], { path }],
    [["artifact", "--path-file", `/holds${path}`], { path }, [`/holds${path}`]],
    [["ask", "--image", path], { images: [path] }],
    [["ask", "--image", "-"], { images: ["-"] }],
    [["config", "list", "--project", path], { action: "list", project: path }],
    [["config", "set", "key", path], { action: "set", setting: "key", value: path }],
  ];
  for (const [argv, args, reads = [], dryRun = false] of calls) {
    const tool = `dispatch_${argv[0]?.replaceAll("-", "_")}`;
    assertObservation(argv, parseWithFiles(argv), {
      parsed: { kind: "call", tool, args, dryRun },
      reads,
    });
  }

  const refusals: readonly [readonly string[], Observation][] = [
    [["comment", "--body", path], refused("dispatch_comment", [body])],
    [["comment", "--body", path, "--issue", path], refused("dispatch_comment", [body, issue])],
    [["comment", "--absent", "x", "--body", path], refused("dispatch_comment", [unknown, body])],
    [["comment", "--body", path, "--absent=x"], refused("dispatch_comment", [body, unknown])],
    [["comment", "--body"], refused("dispatch_comment", [diagnostic("missing", ["--body"])])],
    [["comment", "--help=x"], refused("dispatch_comment", [diagnostic("noValue", ["--help"])])],
    [["ask", "--multiple=x"], refused("dispatch_ask", [diagnostic("noValue", ["--multiple"])])],
    [
      ["ask", "--anchor-json", path],
      refused("dispatch_ask", [diagnostic("json", ["--anchor-json"], "/")]),
    ],
    [
      ["issue", "--priority=x"],
      refused("dispatch_issue", [diagnostic("number", ["--priority"], "x")]),
    ],
    [
      ["comment", "--mention-role="],
      refused("dispatch_comment", [diagnostic("prefix", ["--mention-role"])]),
    ],
    [
      ["comment", "--mention-role=role:x"],
      refused("dispatch_comment", [
        diagnostic(
          "prefix",
          ["--mention-role", "--mention-role", "--mention-role", "--mention"],
          "role:x",
          "role:role:x",
          "x",
          "role:x"
        ),
      ]),
    ],
    [
      ["comment", "--issue= "],
      refused("dispatch_comment", [diagnostic("identifier", ["--issue"])]),
    ],
    [
      ["comment", "--issue=./"],
      refused("dispatch_comment", [diagnostic("identifier", ["--issue"], "./")]),
    ],
    [
      ["comment", "--issue=", "--body", path],
      refused("dispatch_comment", [body, diagnostic("identifier", ["--issue"])]),
    ],
    [["read", path], refused("dispatch_read", [unexpected(path)])],
    [
      ["comment", "--dry-run", "DSP-1"],
      refused("dispatch_comment", [diagnostic("stray", ["--issue", "--issue"], "DSP-1", "DSP-1")]),
    ],
    [["doc-read", "--issue", path], refused("dispatch_doc_read", [issue])],
    [["doc-read", "--absent", path], refused("dispatch_doc_read", [unknown])],
    [
      ["issue-update", "--blocked-by", "DSP-2"],
      refused("dispatch_issue_update", [
        diagnostic(
          "retired",
          ["--blocked-by", "--issue", "--blocked-by", "--issue", "--blocked-by"],
          "<KEY>",
          "<KEY>",
          "<KEY>",
          "<KEY>"
        ),
      ]),
    ],
    [
      ["issue-update", "--clear-blocked-by", "DSP-2"],
      refused("dispatch_issue_update", [
        diagnostic(
          "retired",
          ["--clear-blocked-by", "--issue", "--blocked-by", "--issue", "--blocked-by"],
          "<KEY>",
          "<KEY>",
          "<KEY>",
          "<KEY>"
        ),
        diagnostic("stray", ["--issue", "--issue"], "DSP-2", "DSP-2"),
      ]),
    ],
    [["config", "get", "-"], refused("dispatch_config", [literal("<setting>", "-", undefined)])],
    [["config", "--project", path], refused("dispatch_config", [configUsage])],
    [
      ["search", path, "-limit=1"],
      refused("dispatch_search", [
        query,
        diagnostic("stray", ["--limit", "--query"], "-limit=1", `${path} -limit=1`),
      ]),
    ],
    [["search", path, "-x"], refused("dispatch_search", [query, unexpected("-x")])],
    [
      ["search", path, "--query=other"],
      refused("dispatch_search", [query, conflict("", "--query", "query")]),
    ],
    [
      ["comment", "--body-file=/not-utf8", `--body=${path}`],
      refused("dispatch_comment", [conflict("--body-file", "--body", "body"), body], ["/not-utf8"]),
    ],
    [
      ["comment", `--body=${path}`, "--body-file=/not-utf8"],
      refused("dispatch_comment", [body, conflict("--body", "--body-file", "body")], ["/not-utf8"]),
    ],
    [
      ["comment", "--body-file=/fails", `--body=${path}`],
      refused("dispatch_comment", [readFailure("--body-file", "/fails"), body], ["/fails"]),
    ],
    [
      ["comment", "--body", "-", `--body=${path}`],
      refused("dispatch_comment", [
        literal("--body", "-", "--body-file"),
        conflict("--body", "--body", "body"),
      ]),
    ],
    [
      ["comment", "--body", path, `--body=${fd}`],
      refused("dispatch_comment", [body, conflict("--body", "--body", "body")]),
    ],
    [
      ["comment", `--issue-file=${path}`, `--body-file=${fd}`],
      refused("dispatch_comment", [collision(`--issue-file ${path}`, `--body-file ${fd}`)], [path]),
    ],
    [
      ["comment", `--body-file=${path}`, `--body-file=${fd}`],
      refused("dispatch_comment", [collision(`--body-file ${path}`, `--body-file ${fd}`)], [path]),
    ],
    [
      ["artifact", `--path=${path}`, "--content-file=-"],
      refused("dispatch_artifact", [collision(`--path ${path}`, "--content-file -")]),
    ],
    [
      ["artifact", `--path=${path}`, `--path-file=/holds${fd}`],
      refused("dispatch_artifact", [conflict("--path", "--path-file", "path")], [`/holds${fd}`]),
    ],
    [
      ["artifact", "--content-file=-", `--path-file=/holds${fd}`],
      refused(
        "dispatch_artifact",
        [collision("--content-file -", `--path-file /holds${fd}`, [undefined, fd])],
        ["-", `/holds${fd}`]
      ),
    ],
  ];
  for (const [argv, expected] of refusals) assertObservation(argv, parseWithFiles(argv), expected);

  const help = ["comment", "--help", "--body-file=/fails"];
  assertObservation(help, parseWithFiles(help), {
    parsed: { kind: "help", tool: "dispatch_comment" },
    reads: ["/fails"],
  });
  const invalid = ["comment", "--body-file=/not-utf8"];
  assertObservation(invalid, parseWithFiles(invalid), {
    parsed: { kind: "unstorable", tool: "dispatch_comment", field: "body", bytes: BAD_BYTES },
    reads: ["/not-utf8"],
  });
}
