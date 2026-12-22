import {
  afterAll,
  afterEach,
  beforeEach,
  describe,
  expect,
  jest,
  setSystemTime,
  test,
} from "bun:test";
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { pathToFileURL } from "node:url";
import type { ArtifactBlock, DispatchToolSpec } from "@legion/contracts";
import {
  CHECK_STATES_UNSETTLED,
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_BLOCK_UNITS,
  DISPATCH_READ_ONLY_TOKEN,
  dispatchToolSpecs,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_REPLAYED_HEADER,
  MARKDOWN_DOCUMENT_MAX_BYTES,
  PROJECT_KEY_RULE,
  TEXT_REFUSAL_HEADER,
} from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { TEST_MAIN_GUARD_MS } from "../../test/command-guards";
import { hang, keyedLayer, keyInFlight } from "../../test/keyed-layer";
import { leastAnswerFor, routeAnswer } from "../../test/route-answers";
import { SPEC_COMMIT, storedSpecResult } from "../../test/spec-check-result";
import { forgetBrokerClients } from "../broker-credential";
import {
  cliRefusals,
  DISPATCH_COMMAND_SOURCE_USER_AGENT,
  type DispatchCliIo,
  dispatchCommandUserAgent,
  fitOutput,
  runDispatchCli,
} from "../dispatch-cli";
import { DRY_RUN_HELP } from "../dispatch-command";
import { hostedDispatch } from "../dispatch-commands/host-session";
import { dispatchSettings } from "../dispatch-config";
import { resetAdviceMemory } from "../dispatch-execute";
import { readFileText } from "../dispatch-file-text";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  stillRunningText,
} from "../dispatch-http";
import { forgetShownPictures } from "../dispatch-picture-tools";
import { type DeviceOf, envoyConfigPath, readEnvoyConfig } from "../envoy-config";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const makeDirectory = temporaryDirectories("dispatch-cli");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/**
 * What each child `bun` a row starts is given beside its own environment: no transpiler cache.
 * Its HOME is the row's folder (`makeDirectory`), where Bun keeps that cache, about 155 files,
 * and the fixture's afterEach removes the folder. With the cache off the removal reads only what
 * the command itself wrote, not 155 more files on a loaded machine.
 */
const CHILD_BUN = { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" } as const;

const PNG = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const requests: Recorded[] = [];
let extraDashboardOrigin: string | undefined;
let whoamiRequests = 0;
/** Each request's `User-Agent`, in the order the requests came. */
const userAgents: (string | null)[] = [];
let triage = false;
/** The length of the reply body the long message thread carries. */
let replyLength = 1;
const LONG_THREAD = "11111111-1111-4111-8111-111111111111";
const human = { kind: "human", id: "h" };
/** The line the fake Dispatch answers a result's dry run with. */
const RESULT_DRY_RUN_LINE =
  "- Check k1 (before_merge): pass at 1111111111111111111111111111111111111111, recorded by implementer. … open-items v14 lists every row.";
/** What a record of a check of DSP-1, and its dry run, print after the line: where the pull request
 *  body names the results instead. */
const RESULT_BODY_NOTE =
  "The pull request body holds no result line: its one `Checks:` line names `dispatch results --issue DSP-1` and the head, and the role that owns the body writes it at its handoff.";

/** How the Dispatch server refuses a body whose block `block`, a paragraph, is `units` UTF-16
 *  units long, past the bound it holds each block to, worded as `itemblocks.CapExceeded` words
 *  it. The fake server below answers it, and the command prints it as it came. */
function blockCapRefusal(block: number, units: number): string {
  return (
    `body block ${block} (paragraph) is ${units - DISPATCH_BLOCK_UNITS} characters over the ` +
    `${DISPATCH_BLOCK_UNITS}-character block limit (${units}/${DISPATCH_BLOCK_UNITS})`
  );
}

/** The same refusal as the command prints it: a refusal Dispatch gives a code is printed with
 *  that code ahead of its words, so the person reads which refusal it is. */
const printedBlockCapRefusal = (block: number, units: number) =>
  `CAP_EXCEEDED: ${blockCapRefusal(block, units)}`;

/** How the Dispatch server refuses a body whose block `block` is an ask block, worded as
 *  `itemblocks.DecisionBlock` words it: the card such a block draws is one nobody can answer
 *  where it stands, so the body is refused however short it is. */
function decisionBlockRefusal(block: number): string {
  return (
    `body block ${block} (ask) holds an ask block, which nobody can answer where it stands: ` +
    "ask the question in the issue's own document, as an ask block there, or open an ask " +
    "with `dispatch ask`; to show an ask block as an example, put it in a fenced code block"
  );
}

/** The server's refusal of `body`: an ask block in it (400 DECISION_BLOCK_IN_BODY), else a
 *  paragraph over the bound Dispatch holds each block to (400 CAP_EXCEEDED), else undefined.
 *  Dispatch bounds a body block by block and never as a whole, so a body of any length in
 *  paragraphs posts and one long paragraph does not. */
function bodyRefusal(body: string): { code: string; error: string } | undefined {
  for (const [index, block] of body.split(/\n[ \t]*\n/).entries()) {
    if (block.startsWith(":::ask")) {
      return { code: "DECISION_BLOCK_IN_BODY", error: decisionBlockRefusal(index + 1) };
    }
    if (block.length > DISPATCH_BLOCK_UNITS) {
      return { code: "CAP_EXCEEDED", error: blockCapRefusal(index + 1, block.length) };
    }
  }
  return undefined;
}

/** A body of exactly `length` UTF-16 units made of paragraphs, each short enough for the bound
 *  Dispatch holds one block to, so the body passes that bound however long the whole text is.
 *  The line number opens every line, so the text changes along its whole span and a body cut
 *  anywhere fails the equality, not only one of another length. */
function paragraphsOf(length: number): string {
  let text = "";
  for (let line = 0; text.length < length; line += 1) {
    text += `${line}: the quick brown fox jumps over the lazy dog.\n\n`;
  }
  return text.slice(0, length);
}

/** Fifteen JSON records, one per line, as a records upload holds them: the text `dispatch
 *  artifact --path` must send unchanged, and the text `--content-file` refuses to store as a
 *  Markdown document, which would join the lines into one paragraph. */
const rows = `${Array.from(
  { length: 15 },
  (_, index) => `{"row_id": ${index}, "file_name": "wave_${index}.json", "note": "*kept*"}`
).join("\n")}\n`;

/** What ACME's read of SPEC_COMMIT answers, newest first, and the query of each such read. */
const storedSpecResults = [
  storedSpecResult(42, "fail", "linux", 2),
  storedSpecResult(41, "pass", "", 1),
];
/** The reads Dispatch recorded of ACME's CI-results runs at SPEC_COMMIT, newest first, as the
 *  read answers them beside the results: a refusal whose words hold a line break and a `##[`,
 *  which print by the rule of a runner's log, and the recorded read that wrote the two results. */
const storedRunReads = [
  {
    repository: "example-org/example-repo",
    run_id: "4243",
    attempt: 1,
    workflow_path: ".github/workflows/ci-results-push.yaml",
    event: "push",
    outcome: "refused",
    reason_code: "CALLER_NOT_THE_SHAPE",
    reason: "ci-results-push.yaml holds 2 jobs,\nand the caller holds one: ##[error]",
    results: 0,
    read_at: "2026-11-16T10:05:00Z",
  },
  {
    repository: "example-org/example-repo",
    run_id: "4242",
    attempt: 2,
    workflow_path: ".github/workflows/ci-results.yaml",
    event: "push",
    outcome: "recorded",
    reason_code: "",
    reason: "",
    results: 2,
    read_at: "2026-11-16T10:00:00.5Z",
  },
];
/** The run_reads the stand-in answers beside storedSpecResults, omitted when undefined to
 *  exercise a Dispatch server that does not answer run_reads. */
let specRunReads: unknown[] | undefined = storedRunReads;
const specResultQueries: string[] = [];
/** The query of each search the stand-in was asked. */
const searchQueries: string[] = [];

/** The Envoy listener's answer for session ses-1's subscriptions. */
let interests: () => Response = () => Response.json({ error: "unset" }, { status: 500 });

const issue = {
  key: "DSP-1",
  title: "Native workspace",
  status: "in_progress",
  labels: [],
  route: null,
  parent: null,
  external_links: [],
  artifacts: [],
  advances: [],
  advances_revision: 0,
};

/** DSP-2's spec, whose blocks `dispatch doc-read --blocks` lists. "é" is two bytes in UTF-8, so
 *  every block after the heading starts at a byte offset past its index in the string. */
const intro = `${"x".repeat(59)}😀 then more words past the cut.`;
const spec = [
  "# Café plan",
  "",
  intro,
  "",
  "- First item",
  "- Second item",
  "",
  ":::plan_task{#reuse}",
  "Track the existing work.",
  ":::",
  "",
  ":::check{#k-1}",
  "The page draws the asks.",
  ":::",
  "",
  "| # | Line | |",
  "| --- | --- | --- |",
  "| 1 | Backfill | extra |",
  "",
].join("\n");

/** Where `text` first stands in `spec`, in UTF-8 bytes, as Dispatch's /blocks route reports it. */
function byteRange(text: string): { from: number; to: number } {
  const at = spec.indexOf(text);
  if (at < 0) throw new Error(`the spec holds no ${JSON.stringify(text)}`);
  const from = Buffer.byteLength(spec.slice(0, at));
  return { from, to: from + Buffer.byteLength(text) };
}

const unanchored = { comments: 0, asks: 0 };
const specBlocks: ArtifactBlock[] = [
  {
    id: "h-1",
    type: "heading",
    ...byteRange("# Café plan"),
    token: "sha256:h",
    references: unanchored,
  },
  {
    id: "p-1",
    type: "paragraph",
    ...byteRange(intro),
    token: "sha256:p",
    references: { comments: 1, asks: 0 },
  },
  {
    id: "l-1",
    type: "bullet_list",
    ...byteRange("- First item\n- Second item"),
    token: "sha256:l",
    references: unanchored,
  },
  {
    id: "i-1",
    type: "list_item",
    ...byteRange("- First item"),
    token: "sha256:i1",
    references: unanchored,
  },
  {
    id: "ip-1",
    type: "paragraph",
    ...byteRange("First item"),
    token: "sha256:ip1",
    references: unanchored,
  },
  {
    id: "i-2",
    type: "list_item",
    ...byteRange("- Second item"),
    token: "sha256:i2",
    references: unanchored,
  },
  {
    id: "reuse",
    type: "plan_task",
    ...byteRange(":::plan_task{#reuse}\nTrack the existing work.\n:::"),
    token: "sha256:reuse",
    references: unanchored,
    attributes: [
      { name: "attests", kind: "block[]", value: "dispatch://DSP-2/artifact/spec-md#b-build" },
      { name: "owner", kind: "string", value: "alice" },
      { name: "size", kind: "minutes", value: 45 },
      // A list that does not read as JSON, which no Dispatch server sends.
      { name: "skills", kind: "string[]", value: "[developing-ci]" },
      { name: "docs", kind: "string[]", value: '["README.md",\n"docs/testing.md"]' },
      { name: "issue", kind: "issue", value: "dispatch://DSP-3" },
      { name: "pull_request", kind: "string", value: "acme/widgets#41\nowner: forged" },
    ],
  },
  {
    id: "k-1",
    type: "check",
    ...byteRange(":::check{#k-1}\nThe page draws the asks.\n:::"),
    token: "sha256:k",
    references: unanchored,
    attributes: [
      { name: "run", kind: "string", value: '"x"' },
      { name: "negative_control", kind: "string", value: "Draw them\vunsorted." },
      { name: "ci_check", kind: "string", value: "##[group]legion" },
      { name: "program", kind: "string", value: "\u001b[2Jcleared" },
    ],
  },
  {
    id: "t-1",
    type: "table",
    ...byteRange("| # | Line | |\n| --- | --- | --- |\n| 1 | Backfill | extra |"),
    token: "sha256:t",
    references: { comments: 0, asks: 1 },
    table: {
      rows: [
        {
          id: "r-0",
          index: 0,
          cells: [
            { id: "c-0-0", row: 0, column: 0, header: "#", text: "#" },
            { id: "c-0-1", row: 0, column: 1, header: "Line", text: "Line" },
            { id: "c-0-2", row: 0, column: 2, header: "", text: "" },
          ],
        },
        {
          id: "",
          index: 1,
          cells: [
            { id: "c-1-0", row: 1, column: 0, header: "#", text: "1" },
            { id: "", row: 1, column: 1, header: "Line", text: "Backfill" },
            { id: "c-1-2", row: 1, column: 2, header: "", text: "extra" },
          ],
        },
      ],
    },
  },
];

const blocksIssue = {
  ...issue,
  key: "DSP-2",
  primary_artifact_id: "doc-2",
  open_asks: [],
  artifacts: [
    { id: "doc-2", slug: "spec", name: "spec.md", kind: "doc", primary: true, versions: [] },
    {
      id: "pic-2",
      slug: "chart-png",
      name: "chart.png",
      kind: "image",
      primary: false,
      versions: [{ number: 1, mime: "image/png", size: PNG.length }],
    },
  ],
};

/** DSP-5's spec as Dispatch stores it: every code block fenced, holding the whitespace-only
 *  lines its engine keeps in it, so the text `dispatch doc-read` prints is text whose line ends
 *  matter. `packages/envoy/internal/dispatch/pmdoc/writer_spelling_test.go` holds the writer to
 *  this spelling; here it is the bytes the command must print as they came. */
const storedCode =
  "> - ```\n>   code\n>   \n>   note\n>   ```\n\nBetween.\n\n- a\n\n  ```\n      x\n    \n  ```\n- b\n\nAfter.\n\n```\n      y\n    \n   \n```\n\nEnd.\n";

const codeIssue = {
  ...issue,
  key: "DSP-5",
  title: "Indented code whitespace lines",
  primary_artifact_id: "doc-5",
  open_asks: [],
  artifacts: [
    { id: "doc-5", slug: "spec", name: "spec.md", kind: "doc", primary: true, versions: [] },
  ],
};

/** DSP-3 as a Dispatch server from before the repository fields, before priorities and before due
 *  dates answers it: no repo, resolved_repo, advances, advances_revision or due_date at all. */
const olderServerIssue = {
  key: "DSP-3",
  title: "Read from an older server",
  status: "todo",
  priority: null,
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  route: null,
  open_asks: [],
  last_seq: 0,
  external_links: [],
  labels: [],
};

/** DSP-6 as a Dispatch server from before due dates, and after the repository fields and
 *  priorities, answers it: every field DSP-3 lacks but due_date. */
const beforeDueDatesIssue = {
  ...olderServerIssue,
  key: "DSP-6",
  title: "Read from a server older than due dates",
  repo: null,
  resolved_repo: null,
  advances: [],
  advances_revision: 0,
};

/** How the DSP-2 routes answer: a Dispatch older than the table listing omits `table`. */
let blocksServer = { tableRows: true };
/** DSP-4's event log: the issue reads `last_seq` `last`, and the events route serves seq 1 to
 *  `served` (past `last` once events were written after the issue was read), each a message, by
 *  `after` and `limit` as Dispatch pages them. `queries` records each events request's query. */
let eventLog = { last: 40, served: 40, queries: [] as string[] };
/** DSP-1's handoffs as the handoff routes store them, oldest first: each write the next version
 *  of its phase, written by the actor it names, its body kept as the text sent; step_session is
 *  the session of the step a handoff the issue's Legion daemon wrote reports. */
const handoffs: {
  id: string;
  issue_key: string;
  phase: string;
  version: number;
  author: unknown;
  created_at: string;
  body: string;
  step_session?: string;
}[] = [];
/** The store ends every document with a line feed, so a text without one comes back with one. */
const keptText = (markdown: string): Response =>
  Response.json({ markdown: markdown.endsWith("\n") ? markdown : `${markdown}\n` });
/** How the two round trips answer the text they are sent - the markdown inline, a file's bytes as
 *  text - and the body that carried it: as the store keeps it, unless a test sets another answer. */
let roundTrip: (
  markdown: string,
  body: { readonly new_document?: unknown }
) => Response | Promise<Response> = keptText;
/** What DSP-1 holds, which an upload reads to refuse a name that exists: no document, unless a
 *  test sets another answer. */
let issueArtifacts: readonly object[] = [];
/** How an upload to DSP-1 is refused, or undefined for an upload stored as version 1: as Dispatch
 *  refuses it, where a test sets a refusal. */
let uploadRefusal: (() => Response) | undefined;

// Behind Dispatch's keyed layer: each 2xx to a write names the write's key back.
const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname, search, searchParams } = new URL(request.url);
    userAgents.push(request.headers.get("user-agent"));
    if (asksWhoami(pathname)) {
      whoamiRequests++;
      return Response.json(
        extraDashboardOrigin === undefined
          ? WHOAMI_NO_CUT
          : { ...WHOAMI_NO_CUT, origins: [extraDashboardOrigin] }
      );
    }
    // An upload is multipart where it carries a file and JSON where it carries inline content,
    // as the route takes both: a file's part is recorded as the text it carried, since the
    // recorder below parses every body as JSON and would throw on those bytes.
    if (pathname === "/api/v1/issues/DSP-1/artifacts" && request.method === "POST") {
      const sent = request.headers.get("content-type")?.startsWith("multipart/")
        ? (await request.formData()).get("file")
        : await request.json();
      requests.push({
        method: request.method,
        path: pathname,
        body: sent instanceof Blob ? await sent.text() : sent,
      });
      if (uploadRefusal !== undefined) return uploadRefusal();
      return Response.json({
        artifact: {
          id: "artifact-1",
          issue_key: "DSP-1",
          name: "rows.jsonl",
          slug: "rows-jsonl",
          kind: "file",
          primary: false,
        },
        version: { number: 1 },
      });
    }
    // What the issue holds, which an upload reads to refuse a name that exists: DSP-1 holds no
    // document here unless a test says it does (`issueArtifacts`), so every other upload below
    // writes a first version. It is recorded with the rest.
    if (pathname === "/api/v1/issues/DSP-1/artifacts" && request.method === "GET") {
      requests.push({ method: request.method, path: pathname, body: undefined });
      return Response.json(issueArtifacts);
    }
    const text = await request.text();
    const body = text === "" ? undefined : JSON.parse(text);
    requests.push({ method: request.method, path: pathname, body });
    // Inline text travels as `markdown` to its round trip, a file's bytes as base64 in `file` to
    // the file round trip.
    if (pathname === ROUND_TRIP && request.method === "POST") {
      return roundTrip(body.markdown, body);
    }
    if (pathname === FILE_ROUND_TRIP && request.method === "POST") {
      return roundTrip(Buffer.from(body.file as string, "base64").toString("utf8"), body);
    }
    if (pathname === "/api/v1/issues/DSP-2" && request.method === "GET") {
      return Response.json(blocksIssue);
    }
    if (pathname === "/api/v1/artifacts/doc-2/text") {
      const listed = blocksServer.tableRows
        ? specBlocks
        : specBlocks.map(({ table: _, ...block }) => block);
      return Response.json({
        markdown: spec,
        version: 3,
        token: "sha256:doc",
        // The blocks come from the same answer as the markdown they index, as Dispatch serves
        // them: `?blocks=true` is the one read `doc-read --blocks` makes.
        ...(searchParams.get("blocks") === "true" ? { blocks: listed } : {}),
      });
    }
    if (pathname === "/api/v1/issues/DSP-5" && request.method === "GET") {
      return Response.json(codeIssue);
    }
    if (pathname === "/api/v1/artifacts/doc-5/text") {
      return Response.json({ markdown: storedCode, version: 1, token: "sha256:code" });
    }
    if (pathname === "/api/v1/issues/DSP-5/comments") {
      return Response.json([]);
    }
    if (pathname === "/api/v1/issues/DSP-1/asks" && request.method === "POST") {
      return Response.json({
        id: "ask-a",
        issue_key: "DSP-1",
        question: body.question,
        urgency: "med",
        advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
      });
    }
    if (pathname === "/api/v1/issues/DSP-1/messages" && request.method === "POST") {
      const refusal = bodyRefusal(body.body as string);
      if (refusal !== undefined) return Response.json(refusal, { status: 400 });
      return Response.json({
        id: "message-1",
        issue_key: "DSP-1",
        advice: {
          issue_status: triage ? "triage" : "in_progress",
          session_writes_since_human: 0,
          your_open_asks: [],
        },
      });
    }
    if (pathname === "/api/v1/issues/DSP-1/results/dry-run" && request.method === "POST") {
      return Response.json({ line: RESULT_DRY_RUN_LINE });
    }
    if (pathname === "/api/v1/issues/DSP-1/results" && request.method === "POST") {
      return Response.json(
        {
          line: RESULT_DRY_RUN_LINE,
          result: {
            id: "res-1",
            verdict: body.verdict,
            role: "implementer",
            session: "ses-1",
            check_block_id: body.check,
            check_issue_key: "DSP-1",
            commit_sha: body.commit,
          },
        },
        { status: 201 }
      );
    }
    if (pathname === "/api/v1/issues/DSP-1/comments" && request.method === "POST") {
      const refusal = bodyRefusal(body.body as string);
      if (refusal !== undefined) return Response.json(refusal, { status: 400 });
      return Response.json({
        id: "comment-1",
        issue_key: "DSP-1",
        advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
      });
    }
    if (pathname === "/api/v1/issues/DSP-3" && request.method === "GET") {
      return Response.json(olderServerIssue);
    }
    if (pathname === "/api/v1/issues/DSP-6" && request.method === "GET") {
      return Response.json(beforeDueDatesIssue);
    }
    if (pathname === "/api/v1/issues/DSP-3/events" || pathname === "/api/v1/issues/DSP-6/events") {
      return Response.json([]);
    }
    if (pathname === "/api/v1/issues/DSP-4" && request.method === "GET") {
      return Response.json({
        ...olderServerIssue,
        key: "DSP-4",
        title: "A long history",
        last_seq: eventLog.last,
        repo: null,
        resolved_repo: null,
      });
    }
    if (pathname === "/api/v1/issues/DSP-4/events") {
      eventLog.queries.push(search);
      const after = Number(searchParams.get("after"));
      const through = Math.min(after + Number(searchParams.get("limit")), eventLog.served);
      const seqs = Array.from(
        { length: Math.max(0, through - after) },
        (_, index) => after + index + 1
      );
      return Response.json(
        seqs.map((seq) => ({
          id: `event-${seq}`,
          issue_key: "DSP-4",
          seq,
          type: "message.created",
          actor: human,
          payload: { body: `Event ${seq}` },
          created_at: "2026-10-25T00:00:00Z",
        }))
      );
    }
    if (
      pathname === "/api/v1/issues/DSP-3/references" ||
      pathname === "/api/v1/issues/DSP-4/references" ||
      pathname === "/api/v1/issues/DSP-6/references" ||
      pathname === "/api/v1/references"
    ) {
      return Response.json({ node: { kind: "issue", id: "DSP-3" }, edges: [], members: [] });
    }
    if (pathname === "/api/v1/issues/DSP-1" && request.method === "GET") {
      return Response.json(issue);
    }
    if (pathname === "/api/v1/projects" && request.method === "POST") {
      if (body.key === "TAKEN") {
        return Response.json(
          { code: "PROJECT_EXISTS", error: "a project with this key already exists" },
          { status: 409 }
        );
      }
      return Response.json(
        { key: body.key, name: body.name, open_asks: 0, created_at: "2026-10-11T00:00:00Z" },
        { status: 201 }
      );
    }
    if (pathname === "/api/v1/projects" && request.method === "GET") {
      return Response.json([
        { key: "CORE", name: "Core", open_asks: 0, created_at: "2026-09-01T00:00:00Z" },
        { key: "SMOKE684", name: "Smoke", open_asks: 0, created_at: "2026-10-11T00:00:00Z" },
      ]);
    }
    if (pathname === "/api/v1/agents/ses-pic/artifacts/shot-png") {
      return Response.json({
        id: "pic-1",
        issue_key: null,
        project: "",
        session_id: "ses-pic",
        slug: "shot-png",
        name: "shot.png",
        kind: "image",
        versions: [{ number: 1, mime: "image/png", size: PNG.length }],
      });
    }
    if (pathname === "/api/v1/artifacts/pic-1/versions/1") {
      return new Response(PNG, { headers: { "Content-Type": "image/png" } });
    }
    if (pathname === `/api/v1/messages/${LONG_THREAD}`) {
      return Response.json({
        message: {
          id: LONG_THREAD,
          issue_key: null,
          author: human,
          body: "![shot.png](dispatch://agent/ses-pic/artifact/shot-png@v1)",
          target: null,
          in_reply_to: null,
          deliveries: [],
          created_at: "2026-10-08T00:00:00Z",
        },
        replies: [
          {
            id: "22222222-2222-4222-8222-222222222222",
            issue_key: null,
            author: human,
            body: "x".repeat(replyLength),
            target: null,
            in_reply_to: LONG_THREAD,
            deliveries: [],
            created_at: "2026-10-08T00:01:00Z",
          },
        ],
      });
    }
    const handoffWrite = pathname.match(/^\/api\/v1\/issues\/DSP-1\/handoffs\/([a-z-]+)$/);
    if (handoffWrite !== null && request.method === "POST") {
      const phase = handoffWrite[1] ?? "";
      const record = {
        id: `00000000-0000-4000-8000-00000000000${handoffs.length + 1}`,
        issue_key: "DSP-1",
        phase,
        version: handoffs.filter((handoff) => handoff.phase === phase).length + 1,
        author: body.actor,
        created_at: `2026-10-26T00:00:0${handoffs.length + 1}Z`,
        body: body.body,
      };
      handoffs.push(record);
      const { body: _, ...summary } = record;
      return Response.json(summary, { status: 201 });
    }
    const handoffLatest = pathname.match(/^\/api\/v1\/issues\/DSP-1\/handoffs\/([a-z-]+)\/latest$/);
    if (handoffLatest !== null) {
      const latest = handoffs.filter((handoff) => handoff.phase === handoffLatest[1]).at(-1);
      return latest === undefined
        ? Response.json(
            { code: "HANDOFF_NOT_FOUND", error: `issue DSP-1 has no ${handoffLatest[1]} handoff` },
            { status: 404 }
          )
        : Response.json(latest);
    }
    if (pathname === "/api/v1/issues/DSP-1/handoffs") {
      return Response.json(handoffs.map(({ body: _, ...summary }) => summary).reverse());
    }
    const byId = handoffs.find((handoff) => pathname === `/api/v1/handoffs/${handoff.id}`);
    if (byId !== undefined) return Response.json(byId);
    if (pathname === "/v1/interests/ses-1") return interests();
    // A Dispatch build older than the answers route, which it therefore lacks.
    if (pathname.endsWith("/answers")) {
      return Response.json(
        { code: "NOT_FOUND", error: `no route for ${request.method} ${pathname}` },
        { status: 404 }
      );
    }
    if (pathname === "/api/v1/projects/ACME/results" && request.method === "GET") {
      specResultQueries.push(search);
      return Response.json({ results: storedSpecResults, run_reads: specRunReads });
    }
    if (pathname === "/api/v1/search" && request.method === "GET") {
      searchQueries.push(search);
      return Response.json(routeAnswer("GET /api/v1/search", {}, 200));
    }
    return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
  }),
});

afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  extraDashboardOrigin = undefined;
  whoamiRequests = 0;
  userAgents.length = 0;
  triage = false;
  blocksServer = { tableRows: true };
  eventLog = { last: 40, served: 40, queries: [] };
  handoffs.length = 0;
  specResultQueries.length = 0;
  specRunReads = storedRunReads;
  searchQueries.length = 0;
  interests = () => Response.json({ error: "unset" }, { status: 500 });
  roundTrip = keptText;
  issueArtifacts = [];
  uploadRefusal = undefined;
  stateDir = makeDirectory();
  // Each run is its own process in production: nothing the library remembers carries over.
  resetAdviceMemory();
});

// A system time a row moved, a row its guard ended included, skews no row after it.
afterEach(() => {
  setSystemTime();
});

function environment(
  extra: Record<string, string | undefined>
): Record<string, string | undefined> {
  return {
    HOME: stateDir,
    DISPATCH_URL: `http://127.0.0.1:${server.port}`,
    DISPATCH_TOKEN: TOKEN,
    DISPATCH_STATE_DIR: stateDir,
    ...extra,
  };
}

async function run(
  argv: readonly string[],
  extra: Record<string, string | undefined>,
  stdin = "",
  seams: Partial<
    Pick<DispatchCliIo, "fetchImpl" | "nearestAncestorNamed" | "dryRunDeadlineMs" | "readText">
  > = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(argv, environment(extra), {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: (path) => (path === "-" ? stdin : readFileSync(path, "utf-8")),
    cwd: stateDir,
    ...seams,
  });
  return { code, stdout, stderr };
}

/** A fresh process for the same session: the in-memory memories are gone, the state dir stays. */
function nextProcess(sessionId: string): void {
  resetAdviceMemory();
  forgetShownPictures(sessionId);
}

/**
 * The test server behind Dispatch's keyed layer, which judged every answer to a write and names
 * its `Idempotency-Key` back on each: the first `failing` message posts fail in transport before
 * they reach it. A `/healthz` read is recorded in `probes` and never answers within any bound, as
 * under the load that stalls a write.
 */
function keyedDispatch(failing: number): {
  readonly fetchImpl: typeof fetch;
  readonly keys: string[];
  readonly probes: string[];
} {
  const keys: string[] = [];
  const probes: string[] = [];
  let left = failing;
  const fetchImpl = keyedLayer(
    async (input: string | URL | Request, init?: RequestInit) => {
      const request = new Request(input, init);
      const { pathname } = new URL(request.url);
      if (pathname === "/healthz") {
        probes.push(pathname);
        throw new DOMException("The operation timed out.", "TimeoutError");
      }
      if (request.method === "POST" && pathname === "/api/v1/issues/DSP-1/messages") {
        keys.push(request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
        if (left-- > 0) throw new TypeError("fetch failed");
      }
      return fetch(request);
    },
    { judged: () => true }
  ) as typeof fetch;
  return { fetchImpl, keys, probes };
}

function ledger(sessionId: string): { tool: string; error?: string }[] {
  const path = join(stateDir, "sessions", sessionId, "results.jsonl");
  return readFileSync(path, "utf-8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line));
}

const omp = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" };

/** Runs `argv` as a dry run and then as a call, each reading files and stdin's bytes `stdin` as the
 *  `dispatch` entry reads them (`readFileText`), and expects the dry run to exit 1 printing
 *  `stdout` alone, the call to answer as the dry run did, and neither to send anything. `name`
 *  heads each failure's label. Each runs in `env`, Dispatch on unless a test turns it off. */
async function refusedAlike(
  argv: readonly string[],
  stdin: Uint8Array,
  stdout: string,
  name: string,
  env: Record<string, string | undefined> = omp
): Promise<void> {
  const reader = { readText: (path: string) => readFileText(path, () => stdin) };
  const named = `${name}: ${argv.join(" ")}`;
  requests.length = 0;
  const dry = await run([...argv, "--dry-run"], env, "", reader);
  expect(dry, named).toEqual({ code: 1, stdout, stderr: "" });
  const call = await run(argv, env, "", reader);
  expect(call, named).toEqual(dry);
  expect(requests, named).toEqual([]);
}

/** Writes `body` to `file`, and runs `dispatch comment --body-file` reading it from `file` and then
 *  from stdin, each as the `dispatch` entry reads them (`readFileText`): expects the dry run to
 *  print the arguments with `body` as read and send nothing, and the call to post `body` as read. */
async function commentPostedAsRead(file: string, body: string): Promise<void> {
  writeFileSync(file, body);
  for (const [path, stdin] of [
    [file, Buffer.of()],
    ["-", Buffer.from(body)],
  ] as const) {
    const argv = ["comment", "--issue", "DSP-1", "--body-file", path];
    const reader = { readText: (read: string) => readFileText(read, () => stdin) };
    requests.length = 0;
    const dry = await run([...argv, "--dry-run"], omp, "", reader);
    expect(dry, path).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", body }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests, path).toEqual([]);
    const call = await run(argv, omp, "", reader);
    expect(call.code, call.stdout).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/comments");
    expect(posted?.body, path).toMatchObject({ body });
  }
}

/** Bytes an upload refuses, named by `name`, and the refusal printed for them under `field`. */
interface RefusedBytes {
  readonly name: string;
  readonly bytes: Uint8Array;
  readonly stdout: (field: string) => string;
}

/** For each row, expects `dispatch artifact` to refuse its bytes alike (`refusedAlike`) in `env`,
 *  read from `--content-file <file>` and from stdin under `content`, given inline as `--content`
 *  under `content` where the bytes are UTF-8, and from a markdown `--path` file under `file`. The
 *  inline text is an in-process caller's: argv carries no U+0000 on any kernel, and no argument
 *  past MAX_ARG_STRLEN, 32 pages, which is 128 KiB on 4 KiB pages, so with such pages no text past
 *  1 MiB, but a caller of `runDispatchCli` can hand it either, whatever the page size. */
async function uploadRefusedEveryWay(
  rows: readonly RefusedBytes[],
  env: Record<string, string | undefined> = omp
): Promise<void> {
  const file = join(stateDir, "text");
  const upload = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];
  const utf8 = new TextDecoder("utf-8", { fatal: true });
  for (const row of rows) {
    writeFileSync(file, row.bytes);
    writeFileSync(join(stateDir, "x.md"), row.bytes);
    const inline = row.stdout("content");
    await refusedAlike([...upload, "--content-file", file], Buffer.of(), inline, row.name, env);
    await refusedAlike(UPLOAD, row.bytes, inline, row.name, env);
    let text: string | undefined;
    try {
      text = utf8.decode(row.bytes);
    } catch {
      // Bytes that are not UTF-8 are no text, so no caller can give them inline.
    }
    if (text !== undefined) {
      await refusedAlike([...upload, "--content", text], Buffer.of(), inline, row.name, env);
    }
    await refusedAlike(
      [...upload, "--path", "x.md"],
      Buffer.of(),
      row.stdout("file"),
      row.name,
      env
    );
  }
}

/** An inline upload, its text read from stdin, and the route its stored-text check asks. */
const UPLOAD = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-"];
const NOTES = "# Notes\n\n* one\n";
const NOTES_JSON = `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content: NOTES }, null, 2)}\n`;
/** The notes.md DSP-1 holds in a test that sets it (`issueArtifacts`), which an upload under that
 *  name without --force is refused for. */
const NOTES_HELD = {
  id: "artifact-notes",
  issue_key: "DSP-1",
  name: "notes.md",
  slug: "notes-md",
  kind: "doc",
  created_by: { kind: "user", id: "alice" },
  versions: [{ number: 1, authors: [{ kind: "user", id: "alice" }] }],
};
const ROUND_TRIP = "/api/v1/markdown/round-trip";
const FILE_ROUND_TRIP = "/api/v1/markdown/file-round-trip";
/** The round trip's body for inline text a call without --force uploads: the text in `markdown`,
 *  asking for a new document's refusals (`new_document`), since that call makes a new document. */
const markdownBody = (markdown: string): { markdown: string; new_document: true } => ({
  markdown,
  new_document: true,
});
/** The file round trip's body for a `--path` file's bytes: base64 in `file`, asking for a new
 *  document's refusals as `markdownBody` does. */
const fileBody = (bytes: string | Uint8Array): { file: string; new_document: true } => ({
  file: Buffer.from(bytes).toString("base64"),
  new_document: true,
});
/** An ask block holding a paragraph after its options, which its content rule refuses, and
 *  Dispatch's refusal of it, its upload's and its round trip's alike. */
const ASK_AFTER_OPTIONS =
  ':::ask{#a1 urgency="med" multiple="false" state="open"}\nWhich database?\n\n- Postgres\n- SQLite\n\nPick one by Friday.\n:::\n';
const ASK_AFTER_OPTIONS_REFUSED = {
  code: "INVALID_ASK_BLOCK",
  error:
    'ask block "a1", asking "Which database?", holds a paragraph after its options where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last',
};
/** Block HTML, which the parser refuses, and Dispatch's refusal of it. */
const BLOCK_HTML = "<details>x</details>";
const BLOCK_HTML_REFUSED = {
  code: "INVALID_MARKDOWN",
  error:
    "markdown is not a Proof document: outside Proof schema: block HTML is not accepted by Proof",
};

/** A text past the bytes one document holds, counted in UTF-8 as Dispatch counts them: each "é"
 *  is one UTF-16 unit and two bytes, so the text's length is under the limit and its bytes are
 *  past it. */
const PAST_DOCUMENT_LIMIT = `# Notes\n\n${"é".repeat(MARKDOWN_DOCUMENT_MAX_BYTES / 2)}\n`;
/** The refusal of such a text, in Dispatch's own words, as the call and its dry run print it. */
const DOCUMENT_TOO_LARGE =
  "CAP_EXCEEDED: a markdown document is at most 1 MiB; a larger file is stored as a binary artifact under another content type";
/** Dispatch's refusals of a byte that is not UTF-8 and of a NUL in `field`, at `character`, as the
 *  call and its dry run print them. */
const notUtf8 = (field: string, byte: string, character: number): string =>
  `INVALID_UTF8: ${field} holds a byte that is not UTF-8 (${byte}) at character ${character}, which Dispatch cannot store\n`;
const nul = (field: string, character: number): string =>
  `NUL_CHARACTER: ${field} holds a NUL character (U+0000) at character ${character}, which Dispatch cannot store\n`;
/** 12,000 list items, 48 KB: more elements than one document may hold. */
const MANY_ITEMS = "- a\n".repeat(12_000);
/** Dispatch's 413 for those items, its upload's and its round trip's alike, in the words the
 *  server's parse gives it (markdown_round_trip_test.go measures the two equal). */
const TOO_MANY_ELEMENTS = {
  code: "CAP_EXCEEDED",
  error:
    "document too large to store: this write's markdown makes more than 65536 elements, passing that at line 9362; a block weighs 3 elements, the empty block an empty container is read as holding 3, a table cell 4, a hard line break 3, an image 3, a piece of inline HTML 2, an autolink 2, a footnote reference 2, an escape 1, and each piece of inline syntax, mark and line of text 1. Shorten the change, or split the document; an upload of data rather than prose can go up as a file of another content type",
};
/** 20,000 paragraphs of a no-break space, which Go's strings.TrimSpace empties, so the text is
 *  blank, and which make more elements than one document may hold. */
const BLANK_PAST_ELEMENTS = "\u00a0\n\n".repeat(20_000);
/** Dispatch's 413 for those paragraphs, in the words markdown_round_trip_test.go measured. */
const BLANK_TOO_MANY_ELEMENTS = {
  code: "CAP_EXCEEDED",
  error: TOO_MANY_ELEMENTS.error.replace("line 9362", "line 32769"),
};
/** Markdown whose rendering no reader reads back, and Dispatch's refusal of it, its upload's and
 *  its round trip's alike, in the words markdown_round_trip_test.go measured. */
const UNREADABLE_RENDERING = "2. [^N]:\n       12. *\n       --\n";
const UNREADABLE_RENDERING_REFUSED = {
  code: "INVALID_MARKDOWN",
  error:
    "markdown is not a Proof document: the markdown the document would be stored as cannot be read back: outside Proof schema: an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not",
};
/** The round trip's refusal of a text, as Dispatch answers it: `answer` at `status`, marked as a
 *  refusal of the text (TEXT_REFUSAL_HEADER, which Dispatch values `text`). */
const textRefusal = (answer: { code: string; error: string }, status: number): Response =>
  Response.json(answer, { status, headers: { [TEXT_REFUSAL_HEADER]: "text" } });

/** The `hint` Dispatch's answer to a path no route serves carries (routes/router.go's
 *  staticHandler), which the CLI prints after the message (`messageFor`). */
const NO_ROUTE_HINT = "GET /api/v1 lists every route";

/** The stderr line of an upload's dry run against a Dispatch with no round-trip route. */
const routeAbsent = (answer: string): string =>
  `dispatch: warning: this Dispatch cannot check the text: POST ${ROUND_TRIP} failed with ${answer}. The call uploads the text unchecked.\n`;

/** The stderr line of an upload's dry run whose round trip could not run, for `why`. */
const unasked = (why: string): string =>
  `dispatch: warning: the dry run could not ask Dispatch about the text: ${why}. The call refuses the upload until Dispatch answers.\n`;

/** A `dispatch result` record of check k1 of DSP-1, its arguments as the command parses them. */
const RESULT_ARGS = {
  issue: "DSP-1",
  check: "k1",
  verdict: "pass",
  commit: "1111111111111111111111111111111111111111",
};
const RESULT_ARGV = [
  "result",
  ...Object.entries(RESULT_ARGS).flatMap(([field, value]) => [`--${field}`, value]),
];

describe("the dispatch CLI", () => {
  // A write Dispatch is, or may be, still running waits past the command's usual minute, so the
  // command says so once, under the write's key, so its caller does not stop it as a hang.
  test.each([false, true])(
    "stderr reports the run wait once, after silence alone: %s",
    async (silent) => {
      jest.useFakeTimers();
      try {
        const keys: string[] = [];
        const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = new Request(input, init);
          if (request.method !== "POST" || !request.url.endsWith("/api/v1/issues/DSP-1/messages")) {
            return fetch(request);
          }
          keys.push(request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
          if (keys.length !== 1) return fetch(request);
          if (!silent) return keyInFlight();
          jest.advanceTimersByTime(DISPATCH_WRITE_RETRY.silenceMs);
          return hang(init?.signal);
        }) as typeof fetch;
        let stderr = "";
        const code = await runDispatchCli(
          ["message", "--issue", "DSP-1", "--body", "Deliverable landed."],
          environment(omp),
          {
            stdout: () => undefined,
            stderr: (text) => {
              stderr += text;
              queueMicrotask(() => jest.advanceTimersByTime(DISPATCH_WRITE_RETRY.pausesMs[0] ?? 0));
            },
            readText: (path) => readFileSync(path, "utf8"),
            cwd: stateDir,
            fetchImpl,
          }
        );

        expect(code, stderr).toBe(0);
        expect(keys.length).toBeGreaterThan(1);
        expect(new Set(keys)).toEqual(new Set([keys[0] as string]));
        const notices = stderr.split("\n").filter((line) => line !== "");
        expect(notices).toHaveLength(1);
        const notice = notices[0] ?? "";
        expect(notice).toContain(keys[0] as string);
        expect(notice).toContain(stillRunningText(!silent));
        // The most it waits: longer than the usual minute, and no longer than Dispatch's run window
        // and the last answer's silence bound.
        const [, minutes = "0", seconds = "0"] =
          /up to (?:(\d+) min)? ?(?:(\d+) s)?/.exec(notice) ?? [];
        const mostMs = (Number(minutes) * 60 + Number(seconds)) * 1_000;
        expect(mostMs).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
        expect(mostMs).toBeLessThanOrEqual(
          DISPATCH_WRITE_RETRY.runWithinMs + DISPATCH_WRITE_RETRY.silenceMs
        );
      } finally {
        jest.useRealTimers();
      }
    }
  );

  // The stored answer is not the end of either command: resolving a document comment reads its
  // owner next, and closing an issue posts the reason before it writes the issue's status.
  test.each(["resolve-comment", "issue-update"] as const)(
    "%s completes its remaining requests after collecting a write past the default minute",
    async (command) => {
      jest.useFakeTimers();
      try {
        const commentId = "55555555-5555-4555-8555-555555555555";
        const artifactId = "66666666-6666-4666-8666-666666666666";
        const slowPath =
          command === "resolve-comment"
            ? `/api/v1/comments/${commentId}/resolve`
            : "/api/v1/issues/DSP-1/messages";
        const keys: string[] = [];
        const following: string[] = [];
        let firstWriteAt: number | undefined;
        let collected = false;
        const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
          init?.signal?.throwIfAborted();
          const request = new Request(input, init);
          const path = new URL(request.url).pathname;
          if (request.method === "POST" && path === slowPath) {
            firstWriteAt ??= performance.now();
            keys.push(request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
            if (performance.now() - firstWriteAt < 70_000) return keyInFlight();
            collected = true;
            return Response.json(
              command === "resolve-comment"
                ? { id: commentId, issue_key: null, artifact_id: artifactId }
                : { id: "message-1", issue_key: "DSP-1", body: "Completed." }
            );
          }
          if (collected) following.push(`${request.method} ${path}`);
          if (path === `/api/v1/artifacts/${artifactId}`) {
            return Response.json({
              id: artifactId,
              issue_key: null,
              project: "ACME",
              slug: "notes-md",
              name: "notes.md",
            });
          }
          if (path === "/api/v1/issues/DSP-1") {
            return Response.json({
              ...issue,
              ...(request.method === "PATCH" ? { status: "done" } : {}),
            });
          }
          throw new Error(`unexpected ${request.method} ${path}`);
        }) as typeof fetch;
        const argv =
          command === "resolve-comment"
            ? ["resolve-comment", "--comment", commentId]
            : ["issue-update", "--issue", "DSP-1", "--status", "done", "--reason", "Completed."];
        let result: { code: number; stdout: string; stderr: string } | undefined;
        const running = run(argv, omp, "", { fetchImpl }).then((answer) => {
          result = answer;
        });
        await turnsUntil(
          `${command} to finish after the stored answer`,
          () => result !== undefined,
          {
            each: () => {
              if (firstWriteAt !== undefined && !collected) jest.advanceTimersByTime(1_000);
            },
          }
        );
        await running;

        expect(result?.code, JSON.stringify(result)).toBe(0);
        expect(collected).toBe(true);
        expect(new Set(keys)).toEqual(new Set([keys[0] as string]));
        expect(following).toEqual([
          command === "resolve-comment"
            ? `GET /api/v1/artifacts/${artifactId}`
            : "PATCH /api/v1/issues/DSP-1",
        ]);
      } finally {
        jest.useRealTimers();
      }
    }
  );

  test("refuses without DISPATCH_HOST, naming it, and sends nothing", async () => {
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect(code).toBe(2);
    expect(stdout).toContain("DISPATCH_HOST");
    expect(requests).toEqual([]);
  });

  test("Claude Code's own session id wins over an inherited DISPATCH_SESSION_ID", async () => {
    const { code } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      DISPATCH_HOST: "claude",
      DISPATCH_SESSION_ID: "a",
      CLAUDE_CODE_SESSION_ID: "b",
    });
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "b" } });
  });

  test("under Claude Code, claude-envoy's ENVOY_SESSION_ID override is the session, as on its claim", async () => {
    const { code } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      DISPATCH_HOST: "claude",
      ENVOY_SESSION_ID: "qa-ses",
      CLAUDE_CODE_SESSION_ID: "native-ses",
    });
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "qa-ses" } });
    expect(ledger("qa-ses").map((line) => line.tool)).toEqual(["dispatch_message"]);
    expect(existsSync(join(stateDir, "sessions", "native-ses"))).toBe(false);

    requests.length = 0;
    const unset = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_HOST: "claude",
    });
    expect(unset.code).toBe(2);
    expect(unset.stdout).toContain("ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID is not set");
    expect(requests).toEqual([]);
  });

  test("handoff-write records the body file's text as written, and handoff-read prints it back exactly", async () => {
    // Spacing, key order and a trailing newline a re-serialization would lose.
    const text = `{ "schemaVersion": 1,\n  "b": [2, 1], "a": "é\\u0041" }\n`;
    const file = join(stateDir, "DSP-1-implement.json");
    writeFileSync(file, text);
    const first = await run(
      ["handoff-write", "DSP-1", "--phase", "implement", "--body-file", file],
      omp
    );
    expect(first).toMatchObject({ code: 0, stderr: "" });
    expect(first.stdout).toBe(
      "Recorded the implement handoff of DSP-1, version 1 (id 00000000-0000-4000-8000-000000000001)\n"
    );
    const second = await run(
      ["handoff-write", "DSP-1", "--phase", "implement", "--body-file", "-"],
      omp,
      '{"round":2}'
    );
    expect(second.stdout).toContain("version 2 (id 00000000-0000-4000-8000-000000000002)");
    const posted = requests.find((request) => request.method === "POST");
    expect(posted?.body).toMatchObject({ actor: { kind: "session", id: "ses-1" }, body: text });

    const latest = await run(["handoff-read", "DSP-1", "--phase", "implement"], omp);
    expect(latest.code).toBe(0);
    expect(latest.stdout).toBe(
      'DSP-1 implement handoff, version 2 (id 00000000-0000-4000-8000-000000000002), written by session ses-1 at 2026-10-26T00:00:02Z\n{"round":2}\n'
    );
    const versionOne = await run(
      ["handoff-read", "DSP-1", "--phase", "implement", "--version", "1"],
      omp
    );
    expect(versionOne.code).toBe(0);
    const [line, ...rest] = versionOne.stdout.split("\n");
    expect(line).toBe(
      "DSP-1 implement handoff, version 1 (id 00000000-0000-4000-8000-000000000001), written by session ses-1 at 2026-10-26T00:00:01Z"
    );
    expect(rest.join("\n")).toBe(text);

    const missing = await run(
      ["handoff-read", "DSP-1", "--phase", "implement", "--version", "3"],
      omp
    );
    expect(missing.code).toBe(1);
    expect(missing.stdout).toContain(
      "HANDOFF_NOT_FOUND: issue DSP-1 has no implement handoff version 3; its newest implement handoff is version 2"
    );
  });

  test("handoff-read names the step's session after the daemon that wrote the handoff for it", async () => {
    handoffs.push({
      author: { id: "legion-daemon:DSP", kind: "session", proven: true },
      body: '{"head":"abc"}',
      created_at: "2026-10-26T00:00:01Z",
      id: "00000000-0000-4000-8000-000000000001",
      issue_key: "DSP-1",
      phase: "test",
      step_session: "ses-tester",
      version: 1,
    });
    const read = await run(["handoff-read", "DSP-1", "--phase", "test"], omp);
    expect(read.code).toBe(0);
    expect(read.stdout).toBe(
      'DSP-1 test handoff, version 1 (id 00000000-0000-4000-8000-000000000001), written by session legion-daemon:DSP for session ses-tester at 2026-10-26T00:00:01Z\n{"head":"abc"}\n'
    );
  });

  test("handoff-write refuses a body that is not one JSON object, dry run included, sending nothing", async () => {
    for (const argv of [
      ["handoff-write", "DSP-1", "--phase", "plan", "--body-file", "-"],
      ["handoff-write", "DSP-1", "--phase", "plan", "--body-file", "-", "--dry-run"],
    ]) {
      const { code, stdout } = await run(argv, omp, "[1, 2]\n");
      expect(code).toBe(2);
      expect(stdout.split("\n")[0]).toBe("dispatch handoff-write was not called: 1 problem");
      expect(stdout).toContain("body is not one JSON object");
    }
    expect(requests).toEqual([]);
  });

  // A test handoff whose wait for the check states runs out is answered 503
  // CHECK_STATES_UNSETTLED, which Dispatch keeps under the call's key. Here the first attempt hears
  // nothing past the client's silence cut (20 s, on Bun's fake clock), the poll under its key finds
  // that run still in flight, and the next poll gets the refusal the run stored: the command prints
  // it and exits 1, starting no attempt that a later settle could let through, and nothing is
  // recorded. A second command mints its own key and records version 1.
  test("handoff-write reports 503 CHECK_STATES_UNSETTLED without retrying into a later settle", async () => {
    const path = "/api/v1/issues/DSP-1/handoffs/test";
    const argv = ["handoff-write", "DSP-1", "--phase", "test", "--body-file", "-"];
    const keys: string[] = [];
    const inFlight = {
      code: IDEMPOTENCY_KEY_IN_FLIGHT,
      error: "an earlier request with this key is still running",
    };
    const unsettled = {
      code: CHECK_STATES_UNSETTLED,
      error:
        "the check states the results of DSP-1 changed are not all published 30s after this handoff began, so nothing was recorded: write the handoff again",
    };
    // Each attempt of the test handoff is answered in turn under the key it carries: the first
    // never, so the client cuts it off; then the run still in flight; then the refusal the run
    // stored. Any other request goes to the stand-in Dispatch.
    const scripted = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      if (request.method !== "POST" || new URL(request.url).pathname !== path) {
        return fetch(request);
      }
      const key = request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
      keys.push(key);
      switch (keys.length) {
        case 1: {
          const { promise, reject } = Promise.withResolvers<Response>();
          const signal = init?.signal;
          if (signal?.aborted) reject(signal.reason);
          else signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          return await promise;
        }
        case 2:
          return Response.json(inFlight, {
            status: 409,
            headers: { [IDEMPOTENCY_KEY_HEADER]: key, "Retry-After": "1" },
          });
        case 3:
          return Response.json(unsettled, {
            status: 503,
            headers: { [IDEMPOTENCY_KEY_HEADER]: key, [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
          });
        default:
          // A retry after the stored refusal would now succeed and persist in the real
          // stand-in's handoff store. The empty-store assertion must detect that mistake too.
          return fetch(request);
      }
    }) as typeof fetch;

    jest.useFakeTimers();
    let ended: { code: number; stdout: string; stderr: string } | undefined;
    try {
      const call = run(argv, omp, '{"tested":"H1"}', { fetchImpl: scripted }).then((result) => {
        ended = result;
      });
      await turnsUntil("the first attempt to go out", () => keys.length === 1, {
        each: () => jest.advanceTimersByTime(1),
      });
      jest.advanceTimersByTime(DISPATCH_WRITE_RETRY.silenceMs);
      await turnsUntil("the command to end", () => ended !== undefined, {
        each: () => jest.advanceTimersByTime(100),
      });
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(1);
    expect(ended?.stdout).toContain(`${CHECK_STATES_UNSETTLED}: `);
    expect({ attempts: keys.length, keys: new Set(keys).size }).toEqual({ attempts: 3, keys: 1 });
    expect(handoffs).toEqual([]);

    const fresh: string[] = [];
    const counted = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      if (request.method === "POST" && new URL(request.url).pathname === path) {
        fresh.push(request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
      }
      return fetch(request);
    }) as typeof fetch;
    const again = await run(argv, omp, '{"tested":"H1"}', { fetchImpl: counted });
    expect(again).toEqual({
      code: 0,
      stdout:
        "Recorded the test handoff of DSP-1, version 1 (id 00000000-0000-4000-8000-000000000001)\n",
      stderr: "",
    });
    expect(fresh).toHaveLength(1);
    expect(fresh[0]).not.toBe(keys[0]);
    expect(handoffs).toHaveLength(1);
  });

  test("an empty session id counts as unset", async () => {
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "",
    });
    expect(code).toBe(2);
    expect(stdout).toContain("DISPATCH_SESSION_ID");
    expect(requests).toEqual([]);
  });

  // The CLI asks a route no build answered three more times, 1, 2 and 4 s apart (jittered), before
  // it says so: the test waits those seconds, past Bun's 5000 ms default, so the row takes
  // test:main's guard of its own and a bare `bun test` of this file holds it too.
  test(
    "answers against a Dispatch without the route says its build is older than the answers route, exit 1",
    async () => {
      const { code, stdout } = await run(["answers"], omp);
      expect(code).toBe(1);
      expect(stdout).toBe(
        `This Dispatch (http://127.0.0.1:${server.port}) has no answers route yet: its build is older than the answers route.\n`
      );
      expect(requests.map((request) => request.path)).toEqual(
        Array(4).fill("/api/v1/agents/ses-1/answers")
      );
    },
    TEST_MAIN_GUARD_MS
  );

  test("an unknown flag is refused in command syntax, with an example", async () => {
    const { code, stdout } = await run(["message", "--issue", "X", "--isue", "Y"], omp);
    expect(code).toBe(2);
    expect(stdout.split("\n")[0]).toBe("dispatch message was not called: 1 problem");
    expect(stdout).toContain("- Example: dispatch message");
    expect(requests).toEqual([]);
  });

  // An empty key or id is refused before any request, naming the flag: sent, an empty `--issue`
  // would ask `PATCH /api/v1/issues/`, which no route serves; an empty `--retract` or `--comment`
  // would ask `POST /api/v1/results//retract` or `POST /api/v1/comments//resolve`, which Dispatch's
  // router answers with a redirect to the cleaned path.
  test("an empty --issue, --retract or --comment is refused before any request, naming the flag", async () => {
    for (const [argv, command, flag, noun] of [
      [
        ["issue-update", "--issue", "", "--status", "in_progress"],
        "issue-update",
        "--issue",
        "issue",
      ],
      [["result", "--retract", "", "--reason", "Wrong commit."], "result", "--retract", "result"],
      [["resolve-comment", "--comment", ""], "resolve-comment", "--comment", "comment"],
    ] as const) {
      const { code, stdout } = await run(argv, omp);
      expect({ code, lines: stdout.split("\n").slice(0, 2) }, flag).toEqual({
        code: 2,
        lines: [
          `dispatch ${command} was not called: 1 problem`,
          `- ${flag} is empty, so the call names no ${noun}: a variable that gives it may be empty or unset`,
        ],
      });
    }
    expect(requests).toEqual([]);
  });

  // `--run -` would send the one character "-" where the caller meant stdin, so a text flag's bare
  // `-` is a usage error before any request, dry run included. When nothing else is wrong, the
  // refusal names the `-file` twin of each such flag and lists no flags.
  test("a bare - given to text flags is refused, one line per flag, listing no flags", async () => {
    const argv = [
      "result",
      "--issue",
      "DSP-1",
      "--check",
      "k1",
      "--verdict",
      "pass",
      "--commit",
      "1111111111111111111111111111111111111111",
      "--run",
      "-",
      "--observed",
      "-",
      "--negative-control",
      "-",
    ];
    const refusal = [
      "dispatch result was not called: 3 problems",
      '- --run - sends the one character "-". --run-file <path> reads --run from a file, and --run-file - reads it from stdin. One flag of a call may read stdin.',
      '- --observed - sends the one character "-". --observed-file <path> reads --observed from a file, and --observed-file - reads it from stdin. One flag of a call may read stdin.',
      '- --negative-control - sends the one character "-". --negative-control-file <path> reads --negative-control from a file, and --negative-control-file - reads it from stdin. One flag of a call may read stdin.',
      "- Example: dispatch result --issue DSP-1 --check k1 --verdict pass --commit 1111111111111111111111111111111111111111 --negative-control 'Removed the guard and the test failed.'",
      "",
    ].join("\n");
    for (const call of [argv, [...argv, "--dry-run"]]) {
      expect(await run(call, omp), call.join(" ")).toEqual({
        code: 2,
        stdout: refusal,
        stderr: "",
      });
    }
    expect(requests).toEqual([]);

    expect(await run(["issue", "--project", "DSP", "--title", "-"], omp)).toEqual({
      code: 2,
      stdout: [
        "dispatch issue was not called: 1 problem",
        '- --title - sends the one character "-". --title-file <path> reads --title from a file, and --title-file - reads it from stdin. One flag of a call may read stdin.',
        "- Example: dispatch issue --project DSP --title 'Native workspace'",
        "",
      ].join("\n"),
      stderr: "",
    });
    expect(requests).toEqual([]);
  });

  test("a bare - beside an unknown flag is refused with both, listing the flags", async () => {
    const { code, stdout } = await run(
      ["issue", "--project", "DSP", "--title", "-", "--titel", "x"],
      omp
    );
    expect(code).toBe(2);
    const lines = stdout.split("\n");
    expect(lines.slice(0, 3)).toEqual([
      "dispatch issue was not called: 2 problems",
      '- --title - sends the one character "-". --title-file <path> reads --title from a file, and --title-file - reads it from stdin. One flag of a call may read stdin.',
      "- unknown flag --titel",
    ]);
    expect(lines[3]).toStartWith("- Allowed flags: --project, ");
    expect(lines[4]).toStartWith("- Example: dispatch issue ");
    expect(requests).toEqual([]);
  });

  // `skill://using-dispatch` says "Exit 2 is a usage error" and exit 1 any other failure, so a call
  // Dispatch never saw because an argument is missing exits 2: a script reading the code alone
  // tells it from a write Dispatch refused (a near copy), which exits 1.
  test("a command missing a required argument is a usage error, exit 2", async () => {
    const { code, stdout } = await run(["issue", "--project", "DSP"], omp);
    expect(code).toBe(2);
    expect(stdout.split("\n")[0]).toBe("dispatch issue was not called: 1 problem");
    expect(stdout).toContain("title");
    expect(requests).toEqual([]);
  });

  test("--dry-run prints the arguments and sends nothing", async () => {
    const { code, stdout } = await run(
      ["message", "--dry-run", "--issue", "DSP-1", "--body-file", "-"],
      omp,
      "line one\nline two\n"
    );
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({ issue: "DSP-1", body: "line one\nline two\n" });
    expect(requests).toEqual([]);
  });

  // --reason is the close's note: a reopen (or any update but a close) that carries one is
  // refused by the argument check, in a dry run as in the call, naming that rule, before any
  // request, so no stray note is ever posted.
  test("--reason without --status done is refused by the argument check, dry run included", async () => {
    const argv = ["issue-update", "--issue", "DSP-1", "--status", "in_progress", "--reason", "x"];
    const rule =
      "- reason goes only with status done: it is the note posted on the issue as it closes, and status in_progress closes nothing. Drop reason, or set status done to close the issue.";
    for (const call of [[...argv, "--dry-run"], argv]) {
      const { code, stdout } = await run(call, omp);
      expect(code, call.join(" ")).toBe(2);
      expect(stdout.split("\n").slice(0, 2)).toEqual([
        "dispatch issue-update was not called: 1 problem",
        rule,
      ]);
    }
    expect(requests).toEqual([]);
  });

  // A record's dry run asks Dispatch, on a path of its own, for the result line the record would
  // print, and prints it after the arguments: the line is Dispatch's to write, so the CLI prints
  // the one Dispatch answered and builds none. Then it says where the pull request body names the
  // results, as the record does. Nothing is recorded, and this session's ledger keeps no entry, as
  // for every dry run that passed.
  test("dispatch result --dry-run prints the result line Dispatch answers and records nothing", async () => {
    const observed = "DSP-1's open-items v14 lists every row.";
    const { code, stdout } = await run([...RESULT_ARGV, "--observed", observed, "--dry-run"], omp);
    expect(code, stdout).toBe(0);
    const args = { ...RESULT_ARGS, observed };
    expect(stdout).toBe(
      `${JSON.stringify(args, null, 2)}\n\nNothing was recorded: this is a dry run.\n\nResult line:\n${RESULT_DRY_RUN_LINE}\n\n${RESULT_BODY_NOTE}\n`
    );
    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual([
      "POST /api/v1/issues/DSP-1/results/dry-run",
    ]);
    const { issue: _, ...body } = args;
    expect(requests[0]?.body).toMatchObject(body);
    expect(requests[0]?.body).not.toHaveProperty("role");
    expect(existsSync(join(stateDir, "sessions", "ses-1", "results.jsonl"))).toBe(false);
  });

  // The command sends no role: Dispatch records the role that the session holds on the issue.
  // It takes --role for one release, because the role prompts and skills that sessions already
  // run tell them to pass it, and it warns on stderr that it did not send it.
  test("dispatch result records with no --role, and sends no role where the call names one", async () => {
    const recorded = [
      "Recorded pass for check k1 of DSP-1 at 1111111111111111111111111111111111111111, as implementer. Result res-1.",
      "",
      "Result line:",
      RESULT_DRY_RUN_LINE,
      "",
      RESULT_BODY_NOTE,
      "",
    ].join("\n");
    const unsent =
      "dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on DSP-1. Record results without --role: a later release refuses it.\n";
    expect(await run(RESULT_ARGV, omp)).toEqual({ code: 0, stdout: recorded, stderr: "" });
    expect(await run([...RESULT_ARGV, "--role", "tester"], omp)).toEqual({
      code: 0,
      stdout: recorded,
      stderr: unsent,
    });
    const dry = await run([...RESULT_ARGV, "--role", "tester", "--dry-run"], omp);
    expect({ code: dry.code, stderr: dry.stderr }).toEqual({ code: 0, stderr: unsent });

    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual([
      "POST /api/v1/issues/DSP-1/results",
      "POST /api/v1/issues/DSP-1/results",
      "POST /api/v1/issues/DSP-1/results/dry-run",
    ]);
    const { issue: _, ...fields } = RESULT_ARGS;
    for (const request of requests) {
      expect(request.body, request.path).toMatchObject(fields);
      expect(request.body, request.path).not.toHaveProperty("role");
    }
  });

  // The dry run needs Dispatch as the record does, so with Dispatch off it is refused in the
  // record's own words and exit code, and sends nothing.
  test("dispatch result --dry-run with Dispatch off is refused as the record is", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    const record = await run(RESULT_ARGV, off);
    const dry = await run([...RESULT_ARGV, "--dry-run"], off);
    expect(record.code).toBe(2);
    expect(record.stdout).toStartWith("dispatch: ");
    expect(dry).toEqual(record);
    expect(requests).toEqual([]);
  });

  test("dispatch result --retract --dry-run prints the arguments and sends nothing", async () => {
    const { code, stdout } = await run(
      ["result", "--retract", "res-2", "--reason", "The run was wrong.", "--dry-run"],
      omp
    );
    expect(code, stdout).toBe(0);
    expect(JSON.parse(stdout)).toEqual({ retract: "res-2", reason: "The run was wrong." });
    expect(requests).toEqual([]);
  });

  test("dispatch results --project lists each stored result of the commit, one line each, newest first", async () => {
    const listed = await run(["results", "--project", "ACME", "--commit", SPEC_COMMIT], omp);
    expect(listed.code, listed.stdout).toBe(0);
    expect(listed.stdout).toBe(
      [
        `Results of ACME at ${SPEC_COMMIT}, newest first:`,
        `- #42 p-1: fail. Job go-checks, leg linux, run 4242 attempt 2, commit ${SPEC_COMMIT}.`,
        `- #41 p-1: pass. Job go-checks, no leg, run 4242 attempt 1, commit ${SPEC_COMMIT}.`,
        "",
      ].join("\n")
    );

    const rows = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--check", "p-1", "--json"],
      omp
    );
    expect(rows.code, rows.stdout).toBe(0);
    expect(JSON.parse(rows.stdout)).toEqual(storedSpecResults);
    expect(specResultQueries).toEqual([
      `?commit=${SPEC_COMMIT}`,
      `?commit=${SPEC_COMMIT}&check=p-1`,
    ]);
  });

  test("dispatch results --project --reads lists each recorded read of the commit, or says none", async () => {
    const listed = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads"],
      omp
    );
    expect(listed.code, listed.stdout).toBe(0);
    expect(listed.stdout).toBe(
      [
        `Reads of CI-results runs of ACME at ${SPEC_COMMIT}, newest first:`,
        "- run 4243 attempt 1, .github/workflows/ci-results-push.yaml on push: refused, CALLER_NOT_THE_SHAPE: ci-results-push.yaml holds 2 jobs,\\nand the caller holds one: ##\\x5berror]. Read at 2026-11-16T10:05:00Z.",
        "- run 4242 attempt 2, .github/workflows/ci-results.yaml on push: recorded, 2 results. Read at 2026-11-16T10:00:00.5Z.",
        "",
      ].join("\n")
    );

    const rows = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads", "--json"],
      omp
    );
    expect(rows.code, rows.stdout).toBe(0);
    expect(rows.stdout).not.toContain("##[");
    expect(JSON.parse(rows.stdout)).toEqual(storedRunReads);

    specRunReads = [];
    const emptyText = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads"],
      omp
    );
    expect(emptyText.code, emptyText.stdout).toBe(0);
    expect(emptyText.stdout).toBe(
      `No read of a CI-results run of ACME at ${SPEC_COMMIT} is recorded.\n`
    );
    const emptyJson = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads", "--json"],
      omp
    );
    expect(emptyJson.code, emptyJson.stdout).toBe(0);
    expect(JSON.parse(emptyJson.stdout)).toEqual([]);

    specRunReads = undefined;
    const missingNotice = `Dispatch answered no record of its reads of CI-results runs of ACME at ${SPEC_COMMIT}.\n`;
    for (const argv of [
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads"],
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads", "--json"],
    ]) {
      const missing = await run(argv, omp);
      expect(missing.code, missing.stdout).toBe(0);
      expect(missing.stdout).toBe(missingNotice);
    }

    expect(specResultQueries).toEqual(Array(6).fill(`?commit=${SPEC_COMMIT}`));
  });

  test("dispatch results refuses --reads without --commit or with --check or --issue before any request", async () => {
    const withoutCommit = await run(["results", "--project", "ACME", "--reads"], omp);
    expect(withoutCommit.code, withoutCommit.stdout).toBe(2);
    expect(withoutCommit.stdout).toContain(
      "With project, the read needs commit, the commit (40 lowercase hex characters, or 64 for a SHA-256 repository) whose results, or with reads whose CI-results run reads, it prints."
    );
    const withCheck = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads", "--check", "p-1"],
      omp
    );
    expect(withCheck.code, withCheck.stdout).toBe(2);
    expect(withCheck.stdout).toContain("--reads");
    expect(withCheck.stdout).toContain("--check");

    const withIssue = await run(["results", "--issue", "DSP-1", "--reads"], omp);
    expect(withIssue.code, withIssue.stdout).toBe(2);
    expect(withIssue.stdout).toContain("reads");

    expect(specResultQueries).toEqual([]);
    expect(requests).toEqual([]);
  });

  test.each(["claude", "codex"])("large project results stay whole on %s", async (host) => {
    const results = Array.from({ length: 65 }, (_, i) =>
      storedSpecResult(99 - i, "pass", "linux", 1)
    );
    const fetchImpl = (async (input, init) => {
      const url = new URL(new Request(input, init).url);
      if (url.pathname === "/api/v1/projects/ACME/results") {
        expect(url.searchParams.get("commit")).toBe(SPEC_COMMIT);
        return Response.json({ results, run_reads: storedRunReads });
      }
      return fetch(input, init);
    }) as typeof fetch;
    const result = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--json"],
      {
        DISPATCH_HOST: host,
        ENVOY_SESSION_ID: host === "claude" ? "ses-1" : undefined,
        CODEX_THREAD_ID: host === "codex" ? "ses-1" : undefined,
      },
      "",
      { fetchImpl }
    );
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual(results);
  });

  // No length check stands between the body and Dispatch: the whole text is posted, and what the
  // person reads is the server's refusal, printed as it came.
  test("a body with a block over the server's bound is posted and refused in the server's words", async () => {
    const body = "x".repeat(DISPATCH_BLOCK_UNITS + 1);

    const { code, stdout } = await run(
      ["comment", "--issue", "DSP-1", "--body-file", "-"],
      omp,
      body
    );

    expect(code).toBe(1);
    expect(stdout.trim()).toBe(printedBlockCapRefusal(1, DISPATCH_BLOCK_UNITS + 1));
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/comments");
    expect(posted?.body).toMatchObject({ body });
  });

  test("a dry run of the same body prints the arguments and posts nothing", async () => {
    const body = "x".repeat(DISPATCH_BLOCK_UNITS + 1);

    const { code, stdout } = await run(
      ["comment", "--dry-run", "--issue", "DSP-1", "--body-file", "-"],
      omp,
      body
    );

    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual({ issue: "DSP-1", body });
    expect(requests).toEqual([]);
  });

  // --content and --content-file store their text as a Markdown document, and a create with
  // neither makes an empty one, so under a .jsonl name the call is refused before any request,
  // dry run included, naming --path.
  test("artifact refuses --content-file under a name that is not Markdown, naming --path", async () => {
    const argv = ["artifact", "--issue", "DSP-1", "--name", "rows.jsonl", "--content-file", "-"];
    for (const call of [[...argv, "--dry-run"], argv]) {
      const { code, stdout } = await run(call, omp, '{"row_id": 1}\n{"row_id": 2}\n');
      expect(code, call.join(" ")).toBe(2);
      expect(stdout.split("\n").slice(0, 2)).toEqual([
        "dispatch artifact was not called: 1 problem",
        `- a document holds Markdown, which rewrites other text (a JSONL file's lines come back joined into one paragraph), and "rows.jsonl" is not a Markdown name. Upload the file under the same name with path (--path <file>), which stores the file as its bytes, unchanged, under a name whose extension is not .md or .markdown, whatever the path, and under a name with no extension when the path, as the command resolves it, does not end in .md or .markdown (a name whose extension is .md or .markdown makes the upload Markdown whatever its path; a name's trailing extensions of the digits 0 to 9 alone do not count, so rows.jsonl.1 reads as .jsonl and Plan v1.2 as no extension); a document takes a name whose extension is .md or .markdown, or one with no extension.`,
      ]);
    }
    expect(requests).toEqual([]);
  });

  // --path is what the refusal above names, so it must do what the refusal promises: the file's
  // bytes go to Dispatch as they are, the fifteen lines of a JSONL file among them.
  test("artifact --path sends the file's bytes unchanged", async () => {
    writeFileSync(join(stateDir, "rows.jsonl"), rows);

    const { code, stdout } = await run(
      ["artifact", "--issue", "DSP-1", "--name", "rows.jsonl", "--path", "rows.jsonl"],
      omp
    );

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Uploaded rows.jsonl as version 1");
    // The upload itself, past the read of what the issue holds that runs before it.
    const uploaded = requests.filter(
      (request) => request.path.endsWith("/artifacts") && request.method === "POST"
    );
    expect(uploaded.map((request) => request.body)).toEqual([rows]);
  });

  // `dispatch comment` and `dispatch message` carry no length of their own. A body of
  // 40,000 characters in paragraphs posts whole, because Dispatch bounds a body block by block,
  // and the command sends the text it was handed, not a cut of it.
  test("a comment and a message of 40,000 characters in paragraphs are posted whole", async () => {
    const whole = paragraphsOf(40_000);

    for (const command of ["comment", "message"] as const) {
      const { code, stdout } = await run([command, "--issue", "DSP-1", "--body", whole], omp);
      expect(code, stdout).toBe(0);
    }

    const posted = requests.filter((request) => request.method === "POST");
    expect(posted.map((request) => request.path)).toEqual([
      "/api/v1/issues/DSP-1/comments",
      "/api/v1/issues/DSP-1/messages",
    ]);
    for (const request of posted) {
      expect(request.body, request.path).toMatchObject({ body: whole });
    }
  });

  // A dry run runs the call's own pre-send check, so a call it refuses is refused alike, before
  // any request: the owner resolved from LEGION_ISSUE or left missing, a ref naming another
  // owner, a picture file that is not there.
  test("--dry-run refuses exactly what the call refuses before sending", async () => {
    const cases: { argv: string[]; env?: Record<string, string> }[] = [
      { argv: ["issue-update", "--status", "done"], env: { LEGION_ISSUE: "DSP-1" } },
      { argv: ["issue-update", "--status", "done"] },
      { argv: ["comment", "--issue", "DSP-2", "--ref", "dispatch://DSP-1", "--body", "x"] },
      { argv: ["message", "--issue", "DSP-1", "--body", "x", "--image", "missing.png"] },
    ];
    for (const { argv, env } of cases) {
      const call = await run(argv, { ...omp, ...env });
      const dry = await run([...argv, "--dry-run"], { ...omp, ...env });
      expect(call.code, argv.join(" ")).toBe(2);
      expect(call.stdout, argv.join(" ")).toStartWith("dispatch ");
      expect(dry, argv.join(" ")).toEqual(call);
    }
    expect(requests).toEqual([]);
  });

  // What the call fills before its check (the issue from LEGION_ISSUE, the document a ref names,
  // a dashboard URL on this server as its dispatch:// form) passes a dry run too, which prints
  // the caller's own arguments.
  test("--dry-run passes what the call resolves, printing the caller's arguments", async () => {
    const dashboard = `http://127.0.0.1:${server.port}/issues/DSP-1/spec`;
    const cases: { argv: string[]; env?: Record<string, string>; args: object }[] = [
      { argv: ["message", "--body", "hi"], env: { LEGION_ISSUE: "DSP-1" }, args: { body: "hi" } },
      ...["dispatch://DSP-1/spec", dashboard].map((ref) => ({
        argv: ["comment", "--ref", ref, "--quote", "old", "--body", "why"],
        args: { ref, quote: "old", body: "why" },
      })),
    ];
    for (const { argv, env, args } of cases) {
      const { code, stdout } = await run([...argv, "--dry-run"], { ...omp, ...env });
      expect(code, `${argv.join(" ")}\n${stdout}`).toBe(0);
      expect(JSON.parse(stdout)).toEqual(args);
    }
    expect(requests).toEqual([]);
  });

  // The call reads a link at another address of its server against the origins
  // the server names (`GET /api/v1/whoami`), but a dry run asks Dispatch nothing, that read
  // included: it reads the link against the configured address alone, and refuses it as the
  // call refuses a link at another server.
  test("--dry-run of a link at an address the command is not configured with asks no whoami", async () => {
    const { code, stdout } = await run(
      ["read", "--ref", "https://b.example.test/issues/DSP-1", "--dry-run"],
      omp
    );
    expect(code, stdout).toBe(2);
    expect(stdout).toStartWith("dispatch read was not called:");
    expect(requests).toEqual([]);
  });

  // A dry run of a command with no dry-run step reads nothing from Dispatch, so it checks and
  // prints with Dispatch off too, and prints the JSON alone.
  test("--dry-run checks and prints with Dispatch off", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    const passed = await run(["message", "--issue", "DSP-1", "--body", "hi", "--dry-run"], off);
    expect(passed.code).toBe(0);
    expect(JSON.parse(passed.stdout)).toEqual({ issue: "DSP-1", body: "hi" });
    const refused = await run(
      ["issue-update", "--issue", "DSP-1", "--status", "in_progress", "--reason", "x", "--dry-run"],
      off
    );
    expect(refused.code).toBe(2);
    expect(refused.stdout).toStartWith(
      "dispatch issue-update was not called: 1 problem\n- reason goes only with status done"
    );
    expect(requests).toEqual([]);
  });

  // An upload's dry run asks Dispatch how it would store its inline text, as the
  // call does, and is refused for the text's spelling exactly as the call is: the same exit, the
  // same refusal on the same stream. It stores nothing.
  test("an upload's dry run refuses a text Dispatch would respell, exactly as the call does", async () => {
    roundTrip = (markdown) => Response.json({ markdown: markdown.replace("* one", "- one") });
    const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES);
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) }]);
    requests.length = 0;

    const call = await run(UPLOAD, omp, NOTES);
    expect(call.code).toBe(2);
    expect(call.stdout).toStartWith(
      'dispatch artifact was not called: 1 problem\n- Dispatch stores this text under another spelling: line 3 reads the word "*" at character 1, where Dispatch stores the word "-".'
    );
    expect(dry).toEqual(call);
    // The call refused it before its upload, as the dry run did.
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
    ]);
  });

  // A text past the bytes one document holds (PAST_DOCUMENT_LIMIT). The call refuses it in
  // Dispatch's own words before it sends anything, the read of whether the issue holds the name
  // included, and its dry run alike: the same exit, the same stdout, and the same line in this
  // session's ledger.
  test("an upload's dry run refuses a text past the document limit in UTF-8 bytes as the call does, sending nothing", async () => {
    expect(PAST_DOCUMENT_LIMIT.length).toBeLessThan(MARKDOWN_DOCUMENT_MAX_BYTES);
    expect(Buffer.byteLength(PAST_DOCUMENT_LIMIT, "utf8")).toBeGreaterThan(
      MARKDOWN_DOCUMENT_MAX_BYTES
    );

    const dry = await run([...UPLOAD, "--dry-run"], omp, PAST_DOCUMENT_LIMIT);
    expect(requests).toEqual([]);
    const call = await run(UPLOAD, omp, PAST_DOCUMENT_LIMIT);
    expect(call).toEqual({ code: 1, stdout: `${DOCUMENT_TOO_LARGE}\n`, stderr: "" });
    expect(dry).toEqual(call);
    expect(requests).toEqual([]);
    expect(ledger("ses-1").map(({ tool, error }) => ({ tool, error }))).toEqual([
      { tool: "dispatch_artifact", error: DOCUMENT_TOO_LARGE },
      { tool: "dispatch_artifact", error: DOCUMENT_TOO_LARGE },
    ]);
  });

  // Dispatch refuses an upload past the document limit whatever name it carries, so the call
  // refuses such a text for its size before it reads whether the issue holds the name, and
  // answers it under a held name as its dry run, which reads no held name, does: the same exit and
  // the same stdout, and neither sends anything. A text within the limit under that name is
  // refused for the name, which shows the issue holds it.
  test("an upload past the document limit under a name the issue holds is refused for its size, by the call as by its dry run", async () => {
    issueArtifacts = [NOTES_HELD];
    const named = await run(UPLOAD, omp, NOTES);
    expect(named.code).toBe(2);
    expect(named.stdout).toStartWith(
      "dispatch artifact was not called: 1 problem\n- issue DSP-1 already holds notes.md"
    );
    requests.length = 0;

    const dry = await run([...UPLOAD, "--dry-run"], omp, PAST_DOCUMENT_LIMIT);
    expect(requests).toEqual([]);
    const call = await run(UPLOAD, omp, PAST_DOCUMENT_LIMIT);
    expect(call).toEqual({ code: 1, stdout: `${DOCUMENT_TOO_LARGE}\n`, stderr: "" });
    expect(dry).toEqual(call);
    expect(requests).toEqual([]);
  });

  // A text whose round trip Dispatch marks as its refusal of the text (TEXT_REFUSAL_HEADER): here
  // its refusal of markdown whose rendering no reader reads back, which its upload answers too.
  // The call refuses the text with Dispatch's own refusal, printed as it prints the upload's
  // (`INVALID_MARKDOWN: <message>`), under a name that keeps the bytes too, asking once, and its dry
  // run alike, with the same exit and the same stdout. Neither uploads.
  test("an upload's dry run refuses a text whose round trip Dispatch marks as refused as the call does", async () => {
    roundTrip = () => textRefusal(UNREADABLE_RENDERING_REFUSED, 400);
    for (const name of ["notes.md", "notes"]) {
      const argv = ["artifact", "--issue", "DSP-1", "--name", name, "--content-file", "-"];
      requests.length = 0;
      const dry = await run([...argv, "--dry-run"], omp, UNREADABLE_RENDERING);
      expect(requests, name).toEqual([
        { method: "POST", path: ROUND_TRIP, body: markdownBody(UNREADABLE_RENDERING) },
      ]);
      requests.length = 0;
      const call = await run(argv, omp, UNREADABLE_RENDERING);
      expect(call, name).toEqual({
        code: 1,
        stdout: `${UNREADABLE_RENDERING_REFUSED.code}: ${UNREADABLE_RENDERING_REFUSED.error}\n`,
        stderr: "",
      });
      expect(dry, name).toEqual(call);
      expect(
        requests.filter((request) => request.method === "POST"),
        name
      ).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(UNREADABLE_RENDERING) }]);
    }
  });

  // An answer the round trip does not mark says nothing of the text, whatever its status: here the
  // route's own 413 for a body past its bound, which no text within the document's bytes reaches.
  // The call refuses the upload until Dispatch answers, as for any failure of the check, and its
  // dry run passes, saying so on stderr.
  test("an upload's dry run passes a round trip refusal Dispatch does not mark, which the call reads as no answer", async () => {
    roundTrip = () =>
      Response.json(
        { code: "CAP_EXCEEDED", error: "request body exceeds 6292480 bytes" },
        { status: 413 }
      );
    const failure = `POST ${ROUND_TRIP} failed with CAP_EXCEEDED: request body exceeds 6292480 bytes`;
    const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES);
    expect(dry).toEqual({ code: 0, stdout: NOTES_JSON, stderr: unasked(failure) });
    const call = await run(UPLOAD, omp, NOTES);
    expect(call).toEqual({
      code: 1,
      stdout: `Dispatch could not say how it would store this text, so nothing was uploaded: ${failure}. Send the upload again once that call is answered.\n`,
      stderr: "",
    });
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
      { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
    ]);
  });

  // A markdown file sent with --path is stored as a document, so Dispatch refuses one past the
  // bytes one document holds with the same CAP_EXCEEDED as inline text (verified on a local
  // stack: the call exits 1 with DOCUMENT_TOO_LARGE). Its dry run refuses it with the call's code
  // and message, as for any text the call refuses for its size, and uploads nothing.
  test("an upload's dry run refuses a markdown --path file past the document limit with the call's code and message", async () => {
    writeFileSync(join(stateDir, "big.md"), PAST_DOCUMENT_LIMIT);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "big.md"];

    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry).toEqual({ code: 1, stdout: `${DOCUMENT_TOO_LARGE}\n`, stderr: "" });
    expect(requests.filter((request) => request.method === "POST")).toEqual([]);
  });

  // The same file under a name the issue holds: the call refuses it for its size before it reads
  // whether the issue holds the name, as it refuses inline text, so it sends no request at all,
  // and its dry run, which reads no held name, answers it alike.
  test("a markdown --path file past the document limit under a name the issue holds is refused for its size by the call and its dry run, the call sending nothing", async () => {
    issueArtifacts = [NOTES_HELD];
    writeFileSync(join(stateDir, "big.md"), PAST_DOCUMENT_LIMIT);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "big.md"];

    const call = await run(argv, omp);
    expect(call).toEqual({ code: 1, stdout: `${DOCUMENT_TOO_LARGE}\n`, stderr: "" });
    expect(requests).toEqual([]);
    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry).toEqual(call);
    expect(requests).toEqual([]);
  });

  // 12,000 list items, 48 KB, make more elements than one document may hold.
  // Dispatch's upload refuses them 413 CAP_EXCEEDED, and so does its round trip, in the upload's
  // own words (markdownRoundTrip in packages/envoy/internal/dispatch/api), which this fake
  // answers. The call refuses the inline text with that refusal before its upload, and its dry run
  // alike: the same exit and the same stdout.
  test("an upload's dry run refuses inline text past the element limit with Dispatch's refusal, as the call does, and neither uploads", async () => {
    roundTrip = () => textRefusal(TOO_MANY_ELEMENTS, 413);
    const dry = await run([...UPLOAD, "--dry-run"], omp, MANY_ITEMS);
    const call = await run(UPLOAD, omp, MANY_ITEMS);
    expect(call).toEqual({
      code: 1,
      stdout: `CAP_EXCEEDED: ${TOO_MANY_ELEMENTS.error}\n`,
      stderr: "",
    });
    expect(dry).toEqual(call);
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(MANY_ITEMS) },
      { method: "POST", path: ROUND_TRIP, body: markdownBody(MANY_ITEMS) },
    ]);
  });

  // The same items in a markdown file sent with --path: Dispatch stores it as a document and
  // refuses its upload with that refusal, and its file round trip alike, in the upload's own words
  // (markdown_round_trip_test.go measures the upload's refusal and the round trip's equal). The dry
  // run and the call each ask the round trip about the file's bytes and refuse it with that
  // refusal, the same stdout and exit 1, before anything is uploaded: this fake's upload would
  // take the file, and neither reaches it.
  test("an upload's dry run refuses a markdown --path file past the element limit with Dispatch's refusal, as the call does, and neither uploads", async () => {
    roundTrip = () => textRefusal(TOO_MANY_ELEMENTS, 413);
    writeFileSync(join(stateDir, "items.md"), MANY_ITEMS);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "items.md"];

    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry).toEqual({
      code: 1,
      stdout: `CAP_EXCEEDED: ${TOO_MANY_ELEMENTS.error}\n`,
      stderr: "",
    });
    expect(requests).toEqual([
      { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(MANY_ITEMS) },
    ]);
    requests.length = 0;
    const call = await run(argv, omp);
    expect(call).toEqual(dry);
    expect(requests).toEqual([
      { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(MANY_ITEMS) },
    ]);
  });

  // A markdown file is stored as the store spells it, with no refusal for its spelling: the dry
  // run and the call ask the round trip only for a refusal, so a file the store would respell
  // passes the dry run, and the call uploads its bytes.
  test("an upload's dry run of a markdown --path file Dispatch would respell passes, as the call stores it", async () => {
    roundTrip = (markdown) => Response.json({ markdown: markdown.replace("* one", "- one") });
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "notes.md"];

    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", path: "notes.md" }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests).toEqual([{ method: "POST", path: FILE_ROUND_TRIP, body: fileBody(NOTES) }]);
    requests.length = 0;
    const call = await run(argv, omp);
    expect(call.code, call.stdout).toBe(0);
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(NOTES) },
      { method: "POST", path: "/api/v1/issues/DSP-1/artifacts", body: NOTES },
    ]);
  });

  // Dispatch's round trip refuses, in its upload's own status, code and
  // words, every text that upload refuses for the text alone (markdown_round_trip_test.go measures
  // the two equal, and these are the words it measured). A markdown --path file holding one that
  // the command does not refuse itself - its size, a U+0000 and a byte that is not UTF-8, which it
  // refuses before it asks (below) - is refused by the dry run and by the call alike, each from the
  // file round trip it sends the file's bytes to, with the same stdout and exit 1. The call
  // refuses it before it reads whether the issue holds the name and before its upload, which this
  // fake would take: it sends nothing else.
  for (const refusal of [
    {
      holding: "an ask block that breaks its content rule",
      bytes: Buffer.from(ASK_AFTER_OPTIONS),
      ...ASK_AFTER_OPTIONS_REFUSED,
    },
    {
      holding: "markdown the parser refuses",
      bytes: Buffer.from(BLOCK_HTML),
      ...BLOCK_HTML_REFUSED,
    },
  ]) {
    test(`a markdown --path file holding ${refusal.holding} is refused by the call as by its dry run, and neither uploads`, async () => {
      const answer = { code: refusal.code, error: refusal.error };
      roundTrip = () => textRefusal(answer, 400);
      writeFileSync(join(stateDir, "refused.md"), refusal.bytes);
      const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "refused.md"];

      const dry = await run([...argv, "--dry-run"], omp);
      expect(dry).toEqual({ code: 1, stdout: `${refusal.code}: ${refusal.error}\n`, stderr: "" });
      expect(requests).toEqual([
        { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(refusal.bytes) },
      ]);
      requests.length = 0;
      const call = await run(argv, omp);
      expect(call).toEqual(dry);
      expect(requests).toEqual([
        { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(refusal.bytes) },
      ]);
    });
  }

  // The command reads every file and stdin a flag names as bytes
  // (`readFileText`, the `dispatch` entry's reader, run here with stdin's bytes handed to it), and
  // refuses bytes that are not UTF-8, which a lenient read stored as U+FFFD, with Dispatch's own
  // refusal of such a byte (`unstorableText`'s INVALID_UTF8): the field the flag sets, the first
  // such byte, and the character it stands at, counted from 1 in UTF-16 units. A U+0000 before
  // that byte is refused first, and an upload's text past the bytes one document holds before
  // either (the next test). The dry run and the call refuse it alike, for any command: exit 1, the
  // same stdout, and nothing sent. A byte order mark and multi-byte UTF-8 read as before, the mark
  // kept as U+FEFF.
  test("a file or stdin holding a byte that is not UTF-8 is refused with Dispatch's INVALID_UTF8 by the dry run as by the call, sending nothing, and UTF-8 reads as before", async () => {
    const file = join(stateDir, "text");
    const refused: { argv: string[]; file?: Buffer; stdin?: Buffer; stdout: string }[] = [
      // A byte order mark, a two-byte and a four-byte character, and a space before the byte: one,
      // one, two and one UTF-16 units.
      {
        argv: UPLOAD,
        stdin: Buffer.concat([Buffer.from("\uFEFFé😀 "), Buffer.from([0xff])]),
        stdout: notUtf8("content", "0xFF", 6),
      },
      {
        argv: ["comment", "--issue", "DSP-1", "--body-file", file],
        file: Buffer.concat([Buffer.from("Looks good.\n"), Buffer.from([0xff])]),
        stdout: notUtf8("body", "0xFF", 13),
      },
      // A sequence cut short is refused at the byte that opens it, as Go's utf8.DecodeRune reads it.
      {
        argv: ["message", "--issue", "DSP-1", "--body-file", "-"],
        stdin: Buffer.concat([Buffer.from("ab"), Buffer.from([0xe2, 0x82]), Buffer.from("c")]),
        stdout: notUtf8("body", "0xE2", 3),
      },
    ];
    for (const row of refused) {
      if (row.file !== undefined) writeFileSync(file, row.file);
      await refusedAlike(row.argv, row.stdin ?? Buffer.of(), row.stdout, "not UTF-8");
    }

    await commentPostedAsRead(file, "\uFEFFCafé 😀 naïve\n");
  });

  /** UTF-8 holding U+0000, and a text holding a byte that is not UTF-8, each refused at character
   *  11: two rows of packages/envoy/internal/dispatch/api/testdata/text-refusals.json. */
  const utf8WithNulRow: RefusedBytes = {
    name: "UTF-8 holding U+0000",
    bytes: Buffer.from("# Notes\n\nA\u0000B\n"),
    stdout: (field) => nul(field, 11),
  };
  const notUtf8Row: RefusedBytes = {
    name: "a file holding a byte that is not UTF-8",
    bytes: Buffer.concat([Buffer.from("# Notes\n\nA"), Buffer.from([0xff]), Buffer.from("B\n")]),
    stdout: (field) => notUtf8(field, "0xFF", 11),
  };

  // For the same bytes, `dispatch artifact --content-file <file>`,
  // `--content-file -` (stdin), `--content <text>` where the bytes are UTF-8, and a markdown
  // `--path` file get the same refusal, in the order the `--path` file's upload refuses it
  // (`documentBytesRefusal`): the size first, then the first U+0000 or byte that is not UTF-8,
  // whichever comes first in the bytes, whether or not the bytes are UTF-8. Dispatch's words name
  // the field the upload names: `content` for inline text, `file` for a `--path` file. The dry run
  // and the call print the same stdout and exit 1, and neither sends anything: no round trip is
  // asked. Inline text holding U+0000, which only an in-process caller can give, is checked as a
  // text read is: this fake's round trip keeps the text, so a dry run that left it to the round
  // trip would pass it. The first three texts are the rows of
  // packages/envoy/internal/dispatch/api/testdata/text-refusals.json whose `command` is
  // ["inline"], and the fourth its row of UTF-8 holding U+0000. Any other command's field is no
  // document: a comment's body is refused at its first U+0000 or byte that is not UTF-8 only for
  // bytes that are not UTF-8, and its UTF-8 holding U+0000 the command does not refuse. The dry run
  // passes it, and the call sends it to Dispatch as read, which answers it.
  test("an upload's bytes from --content-file, stdin, inline --content or a markdown --path file are refused alike, the size first, then the first U+0000 or byte that is not UTF-8, by the dry run as by the call, sending nothing", async () => {
    const nulFirst = Buffer.from([0x41, 0x00, 0x42, 0xff]);
    await uploadRefusedEveryWay([
      {
        name: "a file holding U+0000 before a byte that is not UTF-8",
        bytes: nulFirst,
        stdout: (field) => nul(field, 2),
      },
      {
        name: "a file past the bytes one document holds holding a byte that is not UTF-8",
        bytes: Buffer.concat([
          Buffer.from("# Notes\n\nA"),
          Buffer.from([0xff]),
          Buffer.alloc(MARKDOWN_DOCUMENT_MAX_BYTES, "word "),
        ]),
        stdout: () => `${DOCUMENT_TOO_LARGE}\n`,
      },
      notUtf8Row,
      utf8WithNulRow,
    ]);

    const file = join(stateDir, "text");
    writeFileSync(file, nulFirst);
    const comment = ["comment", "--issue", "DSP-1", "--body-file", file];
    await refusedAlike(comment, Buffer.of(), nul("body", 2), "a comment");
    await commentPostedAsRead(file, "Looks good.\u0000\n");
  });

  // With Dispatch off (no Dispatch in the environment and no envoy.json), the dry
  // run and the call refuse the same bytes from `--content-file <file>`, `--content-file -`
  // (stdin), `--content <text>` where the bytes are UTF-8, and a markdown `--path` file alike, as
  // they do with Dispatch on: UTF-8 holding U+0000, a text of UTF-8 past the bytes one document
  // holds, and bytes that are not UTF-8, each with exit 1 and the same stdout but for the field,
  // nothing on stderr, and no request. Each is refused once the flags are read, before anything
  // that needs Dispatch, so no client is built and the call is never refused for Dispatch being
  // off; a file these checks pass is (the test of the dry run's warning with Dispatch off). The
  // inline text is an in-process caller's, and is refused alike too: its call does not exit 2 for
  // Dispatch being off, and its dry run refuses the U+0000 rather than passing it with a warning.
  test("with Dispatch off an upload's bytes from --content-file, stdin, inline --content or a markdown --path file are refused alike by the dry run and the call", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    await uploadRefusedEveryWay(
      [
        utf8WithNulRow,
        {
          name: "a text past the bytes one document holds",
          bytes: Buffer.from(PAST_DOCUMENT_LIMIT),
          stdout: () => `${DOCUMENT_TOO_LARGE}\n`,
        },
        notUtf8Row,
      ],
      off
    );
  });

  // A markdown --path file the command cannot read is no refusal of its text, so the check made
  // once the flags are read leaves it to the argument check: a dry run naming both a path and
  // content is refused for that, with exit 2, and sends nothing.
  test("an upload's dry run naming content and a markdown --path file that is not there is refused by the argument check", async () => {
    const argv = ["artifact", "--issue", "DSP-1", "--name", "a.md", "--content", "# A"];
    const dry = await run([...argv, "--path", "gone.md", "--dry-run"], omp);
    expect(dry.code).toBe(2);
    expect(dry.stdout).toStartWith(
      "dispatch artifact was not called: 1 problem\n- Give at most one of path and content."
    );
    expect(dry.stderr).toBe("");
    expect(requests).toEqual([]);
  });

  // A markdown --path file that is neither a regular file nor a directory is not read, as a file
  // Dispatch stores as its bytes is not: a FIFO stats with size 0, and a read of one that no
  // process writes waits forever. The dry run prints the arguments, writes nothing on stderr and
  // sends no request: the dry run's step asks no file round trip about a file it holds no bytes
  // of. A read that waits fails the test by its timeout.
  test("an upload's dry run of a markdown --path file that is a FIFO prints the arguments without reading it", async () => {
    execFileSync("mkfifo", [join(stateDir, "f.md")]);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "a.md", "--path", "f.md", "--dry-run"];
    const json = `${JSON.stringify({ issue: "DSP-1", name: "a.md", path: "f.md" }, null, 2)}\n`;
    const dry = await run(argv, omp);
    expect(dry).toEqual({ code: 0, stdout: json, stderr: "" });
    expect(requests).toEqual([]);
  });

  // The call of a markdown --path file asks the file round trip about the bytes it
  // would send, with and without --force, as its dry run does, and throws Dispatch's refusal
  // before it uploads. This fake's upload refuses the file in other words, which neither prints.
  test("the call of a markdown --path file whose file round trip Dispatch refuses prints that refusal as its dry run does, and uploads nothing", async () => {
    roundTrip = () => textRefusal(BLOCK_HTML_REFUSED, 400);
    uploadRefusal = () =>
      Response.json(
        { code: "INVALID_MARKDOWN", error: "the upload's own words, which the call never reaches" },
        { status: 400 }
      );
    writeFileSync(join(stateDir, "refused.md"), BLOCK_HTML);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "refused.md"];
    for (const [call, asked] of [
      [argv, fileBody(BLOCK_HTML)],
      [[...argv, "--force"], { file: Buffer.from(BLOCK_HTML).toString("base64") }],
    ] as const) {
      requests.length = 0;
      const dry = await run([...call, "--dry-run"], omp);
      const called = await run(call, omp);
      expect(called, call.join(" ")).toEqual({
        code: 1,
        stdout: `${BLOCK_HTML_REFUSED.code}: ${BLOCK_HTML_REFUSED.error}\n`,
        stderr: "",
      });
      expect(dry, call.join(" ")).toEqual(called);
      // The dry run's round trip, then the call's, which is all the call sends: no read of the
      // held name, and no upload.
      expect(requests, call.join(" ")).toEqual([
        { method: "POST", path: FILE_ROUND_TRIP, body: asked },
        { method: "POST", path: FILE_ROUND_TRIP, body: asked },
      ]);
    }
  });

  // Without --force the call reads whether the issue holds the name, and it reads it
  // only after its check of the text, the check its dry run makes. So a text that check refuses,
  // inline or in a markdown --path file, under a name the issue holds, gets the text's refusal
  // from the call, which reads no held name for it, as from its dry run, which reads none at all:
  // the same stdout and exit. A text the check passes is still refused for the name by the call,
  // read after the check, and passed by the dry run, which cannot know the name.
  test("a text refused for the text alone under a name the issue holds gets the text's refusal from the call, as from its dry run, not the name's", async () => {
    issueArtifacts = [NOTES_HELD];
    writeFileSync(join(stateDir, "refused.md"), BLOCK_HTML);
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const owner = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];
    const refusedText = () => textRefusal(BLOCK_HTML_REFUSED, 400);
    const textRefused = `${BLOCK_HTML_REFUSED.code}: ${BLOCK_HTML_REFUSED.error}\n`;
    const cases: {
      argv: string[];
      stdin: string;
      answer: typeof roundTrip;
      asked: { path: string; body: unknown };
      code: number;
      refusal: string;
    }[] = [
      {
        argv: [...owner, "--content-file", "-"],
        stdin: BLOCK_HTML,
        answer: refusedText,
        asked: { path: ROUND_TRIP, body: markdownBody(BLOCK_HTML) },
        code: 1,
        refusal: textRefused,
      },
      {
        argv: [...owner, "--path", "refused.md"],
        stdin: "",
        answer: refusedText,
        asked: { path: FILE_ROUND_TRIP, body: fileBody(BLOCK_HTML) },
        code: 1,
        refusal: textRefused,
      },
      // Refused for its spelling, which exits 2 as the name's refusal does, in other words.
      {
        argv: [...owner, "--content-file", "-"],
        stdin: NOTES,
        answer: (markdown) => Response.json({ markdown: markdown.replace("* one", "- one") }),
        asked: { path: ROUND_TRIP, body: markdownBody(NOTES) },
        code: 2,
        refusal:
          'dispatch artifact was not called: 1 problem\n- Dispatch stores this text under another spelling: line 3 reads the word "*" at character 1, where Dispatch stores the word "-".',
      },
    ];
    for (const { argv, stdin, answer, asked, code, refusal } of cases) {
      roundTrip = answer;
      requests.length = 0;
      const call = await run(argv, omp, stdin);
      expect({ code: call.code, stderr: call.stderr }, argv.join(" ")).toEqual({
        code,
        stderr: "",
      });
      expect(call.stdout, argv.join(" ")).toStartWith(refusal);
      expect(call.stdout, argv.join(" ")).not.toContain("already holds");
      expect(requests, argv.join(" ")).toEqual([{ method: "POST", ...asked }]);
      expect(await run([...argv, "--dry-run"], omp, stdin), argv.join(" ")).toEqual(call);
    }

    roundTrip = keptText;
    for (const [argv, stdin, asked] of [
      [[...owner, "--content-file", "-"], NOTES, ROUND_TRIP],
      [[...owner, "--path", "notes.md"], "", FILE_ROUND_TRIP],
    ] as const) {
      requests.length = 0;
      const call = await run(argv, omp, stdin);
      expect(call.code, argv.join(" ")).toBe(2);
      expect(call.stdout, argv.join(" ")).toStartWith(
        "dispatch artifact was not called: 1 problem\n- issue DSP-1 already holds notes.md"
      );
      expect(
        requests.map((request) => `${request.method} ${request.path}`),
        argv.join(" ")
      ).toEqual([`POST ${asked}`, "GET /api/v1/issues/DSP-1/artifacts"]);
      expect((await run([...argv, "--dry-run"], omp, stdin)).code, argv.join(" ")).toBe(0);
    }
  });

  // The same ask block and markdown sent inline: the call asks the round trip before it uploads,
  // and is refused there as its dry run is, with the same stdout and exit 1; neither uploads.
  for (const refusal of [
    {
      holding: "an ask block that breaks its content rule",
      text: ASK_AFTER_OPTIONS,
      ...ASK_AFTER_OPTIONS_REFUSED,
    },
    { holding: "markdown the parser refuses", text: BLOCK_HTML, ...BLOCK_HTML_REFUSED },
  ]) {
    test(`inline text holding ${refusal.holding} is refused by the dry run as by the call`, async () => {
      roundTrip = () => textRefusal({ code: refusal.code, error: refusal.error }, 400);
      const dry = await run([...UPLOAD, "--dry-run"], omp, refusal.text);
      const call = await run(UPLOAD, omp, refusal.text);
      expect(call).toEqual({ code: 1, stdout: `${refusal.code}: ${refusal.error}\n`, stderr: "" });
      expect(dry).toEqual(call);
      expect(requests.filter((request) => request.method === "POST")).toEqual([
        { method: "POST", path: ROUND_TRIP, body: markdownBody(refusal.text) },
        { method: "POST", path: ROUND_TRIP, body: markdownBody(refusal.text) },
      ]);
    });
  }

  // Under --force the upload may replace a document the owner holds, and
  // a replacement is judged against the document it replaces, by looser rules than a new
  // document's seed: an ask the write leaves unchanged is not held to its content rule. So under
  // --force the round trip asks for none of a new document's refusals (no `new_document`), and
  // Dispatch answers the text as the most permissive replacement takes it, with the rendering that
  // replacement stores, as it answers every client that does not ask: the call checks that
  // spelling and uploads the text, and the dry run passes with no warning, inline and for a --path
  // file alike. This fake refuses the text only where the request asks.
  test("under --force the round trip asks for no new document's refusals: the call uploads and the dry run passes", async () => {
    roundTrip = (markdown, body) =>
      body.new_document === true ? textRefusal(ASK_AFTER_OPTIONS_REFUSED, 400) : keptText(markdown);
    writeFileSync(join(stateDir, "asks.md"), ASK_AFTER_OPTIONS);
    const owner = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--force"];
    for (const [argv, stdin, args, asked, upload] of [
      [
        [...owner, "--content-file", "-"],
        ASK_AFTER_OPTIONS,
        { issue: "DSP-1", name: "notes.md", force: true, content: ASK_AFTER_OPTIONS },
        { path: ROUND_TRIP, body: { markdown: ASK_AFTER_OPTIONS } },
        expect.objectContaining({ content: ASK_AFTER_OPTIONS }),
      ],
      [
        [...owner, "--path", "asks.md"],
        "",
        { issue: "DSP-1", name: "notes.md", force: true, path: "asks.md" },
        {
          path: FILE_ROUND_TRIP,
          body: { file: Buffer.from(ASK_AFTER_OPTIONS).toString("base64") },
        },
        ASK_AFTER_OPTIONS,
      ],
    ] as const) {
      requests.length = 0;
      const dry = await run([...argv, "--dry-run"], omp, stdin);
      expect({ code: dry.code, stderr: dry.stderr }, argv.join(" ")).toEqual({
        code: 0,
        stderr: "",
      });
      expect(JSON.parse(dry.stdout), argv.join(" ")).toEqual(args);
      expect(requests, argv.join(" ")).toEqual([{ method: "POST", ...asked }]);
      requests.length = 0;
      const call = await run(argv, omp, stdin);
      expect(call.code, `${argv.join(" ")}\n${call.stdout}`).toBe(0);
      expect(
        requests
          .filter((request) => request.path === "/api/v1/issues/DSP-1/artifacts")
          .map((request) => request.body),
        argv.join(" ")
      ).toEqual([upload]);
    }
    // Without --force the call makes a new document, so the same text is refused by the dry run
    // and by the call alike, from a round trip that asks for a new document's refusals.
    requests.length = 0;
    const dry = await run([...UPLOAD, "--dry-run"], omp, ASK_AFTER_OPTIONS);
    const call = await run(UPLOAD, omp, ASK_AFTER_OPTIONS);
    expect(call).toEqual({
      code: 1,
      stdout: `${ASK_AFTER_OPTIONS_REFUSED.code}: ${ASK_AFTER_OPTIONS_REFUSED.error}\n`,
      stderr: "",
    });
    expect(dry).toEqual(call);
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(ASK_AFTER_OPTIONS) },
      { method: "POST", path: ROUND_TRIP, body: markdownBody(ASK_AFTER_OPTIONS) },
    ]);
  });

  // A refusal every upload makes before its write, a NUL character here, holds under --force too:
  // the dry run and the call each refuse it once the flags are read, before they ask anything,
  // inline text read from stdin and a --path file alike, with the same stdout and exit 1, naming
  // the field each upload names (`content`, `file`). This fake's round trip keeps the text and its
  // upload stores what it is sent, so a call that reached either would pass.
  test("under --force an upload's refusal is still the call's: the dry run and the call refuse a NUL alike", async () => {
    const text = "# Notes\n\nA\u0000B\n";
    writeFileSync(join(stateDir, "nul.md"), text);
    const owner = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--force"];
    for (const [argv, stdin, field] of [
      [[...owner, "--content-file", "-"], text, "content"],
      [[...owner, "--path", "nul.md"], "", "file"],
    ] as const) {
      requests.length = 0;
      const dry = await run([...argv, "--dry-run"], omp, stdin);
      expect(dry, argv.join(" ")).toEqual({ code: 1, stdout: nul(field, 11), stderr: "" });
      expect(await run(argv, omp, stdin), argv.join(" ")).toEqual(dry);
      expect(requests, argv.join(" ")).toEqual([]);
    }
  });

  // The dry run's client stops at the dry run's deadline and takes the same budget as its own
  // deadline, so a credential is given that budget less the request's reserve
  // (`credentialDeadline`): of 600 ms, it waits 300. A broker credential whose renewal the broker
  // holds answers with the live token in hand once its wait ends, and the round trip still has its
  // reserve to be sent and answered. A client stopped by the dry run's deadline alone, with the
  // client's own minute as its budget, gives the credential the whole 600 ms, and the round trip
  // then goes out on a deadline already spent. The row runs on Bun's fake clock, which the dry
  // run's deadline and the credential's share of it keep time by, while the broker and Dispatch
  // answer over real sockets: the clock stands at the share until Dispatch has answered, so how
  // long a loaded machine takes over the round trip spends none of the reserve.
  test("an upload's dry run leaves the round trip its reserve after a credential that answers only when its wait ends", async () => {
    jest.useFakeTimers();
    let trades = 0;
    // The broker has the renewal: from then on only the credential's share of the deadline is left.
    let renewing = false;
    const broker = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async () => {
        trades += 1;
        // The first trade's token is good for 200 s, so the client renews it at its half life
        // (`renewalAt`): the test moves the clock past that before the second dry run, while the
        // token is still live; the broker holds each renewal.
        if (trades > 1) {
          renewing = true;
          return await new Promise<Response>(() => {});
        }
        return Response.json({
          access_token: fixtureSecret("live"),
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 200,
        });
      },
    });
    const projected = join(stateDir, "projected-token");
    writeFileSync(projected, `${fixtureSecret("proj")}\n`);
    const pod = {
      ...omp,
      DISPATCH_TOKEN: undefined,
      AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
    };
    const passed = { code: 0, stdout: NOTES_JSON, stderr: "" };
    try {
      // The first dry run trades for the token the second one holds; moving the clock 150 s on
      // puts the second dry run past the token's half-life renewal while it is still live.
      expect(await run([...UPLOAD, "--dry-run"], pod, NOTES)).toEqual(passed);
      setSystemTime(new Date(Date.now() + 150_000));
      const second = run([...UPLOAD, "--dry-run"], pod, NOTES, { dryRunDeadlineMs: 600 });
      let answered = false;
      second.then(
        () => {
          answered = true;
        },
        () => {
          answered = true;
        }
      );
      await turnsUntil("the renewal the broker holds", () => renewing);
      // A millisecond short of the credential's share, 300 ms of the dry run's 600, the second
      // round trip has not gone.
      jest.advanceTimersByTime(299);
      await turn();
      expect(requests).toHaveLength(1);
      // At the share the round trip goes with the live token, and the clock stands there until
      // Dispatch answers: a credential given the whole 600 ms sends nothing while it stands, which
      // the wait names.
      jest.advanceTimersByTime(1);
      await turnsUntil(
        "the second dry run's answer, at the credential's share of 600 ms",
        () => answered
      );
      expect(await second).toEqual(passed);
      expect(trades).toBe(2);
      expect(requests).toEqual([
        { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
        { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
      ]);
    } finally {
      jest.useRealTimers();
      setSystemTime();
      forgetBrokerClients();
      broker.stop(true);
    }
  });

  test("an upload's dry run passes a text Dispatch keeps, printing the arguments alone", async () => {
    // The store adds the final line feed this text lacks, which is no other spelling.
    const content = "# Notes\n\n- one";
    const dry = await run([...UPLOAD, "--dry-run"], omp, content);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(content) }]);
  });

  // A typed block whose attributes differ from what Dispatch stores only in their order is no
  // other spelling: the call uploads the text as Dispatch stores it (storedUpload) and names the
  // block, so its dry run, which refuses only what the call refuses, passes it.
  test("an upload's dry run passes a text whose block attributes Dispatch stores in another order, as the call uploads it", async () => {
    const document = (attributes: string) =>
      `# Verification\n\n:::check{#c1 ${attributes}}\nThe block is stored in Dispatch's order.\n:::\n`;
    const content = document(
      'surface="cli" ci_check="lint" when="before_merge" negative_control="no"'
    );
    const stored = document(
      'surface="cli" when="before_merge" negative_control="no" ci_check="lint"'
    );
    roundTrip = () => Response.json({ markdown: stored });
    const dry = await run([...UPLOAD, "--dry-run"], omp, content);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content }, null, 2)}\n`,
      stderr: "",
    });
    requests.length = 0;
    const call = await run(UPLOAD, omp, content);
    expect(call.code, call.stdout).toBe(0);
    expect(call.stdout).toContain(
      "in the order Dispatch stores: id, surface, when, negative_control, ci_check."
    );
    expect(
      requests
        .filter(
          (request) =>
            request.method === "POST" && request.path === "/api/v1/issues/DSP-1/artifacts"
        )
        .map((request) => request.body)
    ).toEqual([expect.objectContaining({ content: stored })]);
  });

  // A Dispatch older than the round trip answers no route for it, as the server answers every path
  // no route serves, with its hint (routes/router.go's staticHandler), and the call then uploads
  // the text unchecked. The dry run asks the route once, with no waits before asking again, so
  // that answer reaches it well inside its 5 s bound, and its warning carries Dispatch's hint.
  test("an upload's dry run against a Dispatch with no round-trip route passes within its bound, saying the call uploads unchecked", async () => {
    roundTrip = () =>
      Response.json(
        { code: "NOT_FOUND", error: `no route for POST ${ROUND_TRIP}`, hint: NO_ROUTE_HINT },
        { status: 404 }
      );
    const started = performance.now();
    const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES);
    expect(performance.now() - started).toBeLessThan(5_000);
    expect(dry).toEqual({
      code: 0,
      stdout: NOTES_JSON,
      stderr: routeAbsent(`NOT_FOUND: no route for POST ${ROUND_TRIP}; ${NO_ROUTE_HINT}`),
    });
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) }]);
  });

  // A Dispatch that has the inline round trip and not the file one - main's server, and the old
  // pods of a rolling deploy - answers the file's check 404, as its own JSON with its hint. The
  // dry run of a markdown --path file then passes, saying this Dispatch cannot check the file and
  // that the call asks once more. The call asks the same route as its dry run asks it - once, with
  // no wait before asking a route again - and uploads the file once that route is absent too: one
  // file round trip, then the upload, inside the dry run's 5 s bound.
  test("a markdown --path file's dry run against a Dispatch with no file round trip passes, saying it cannot check the file, and the call asks once and uploads", async () => {
    roundTrip = (markdown, body) =>
      "file" in body
        ? Response.json(
            {
              code: "NOT_FOUND",
              error: `no route for POST ${FILE_ROUND_TRIP}`,
              hint: NO_ROUTE_HINT,
            },
            { status: 404 }
          )
        : keptText(markdown);
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "notes.md"];
    const asked = { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(NOTES) };

    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", path: "notes.md" }, null, 2)}\n`,
      stderr: `dispatch: warning: this Dispatch cannot check the file: POST ${FILE_ROUND_TRIP} failed with NOT_FOUND: no route for POST ${FILE_ROUND_TRIP}; ${NO_ROUTE_HINT}. The call asks once more, and uploads the file unchecked if it gets no answer either.\n`,
    });
    expect(requests).toEqual([asked]);
    requests.length = 0;
    const started = performance.now();
    const call = await run(argv, omp);
    expect(performance.now() - started).toBeLessThan(5_000);
    expect(call.code, call.stdout).toBe(0);
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      asked,
      { method: "POST", path: "/api/v1/issues/DSP-1/artifacts", body: NOTES },
    ]);
  });

  // Every other answer of the file round trip that is not a refusal Dispatch marks says nothing
  // of the file, and the call uploads it, leaving its refusal to the upload: a Dispatch without
  // the route answering 405, the route's own 413 for a body past its bound, which carries no mark,
  // and a 503, which the call does not ask again, as its dry run does not, since the file goes up
  // whatever the round trip failed with.
  test("the call of a markdown --path file uploads it when the file round trip gives no answer about it", async () => {
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "notes.md"];
    for (const [status, answer] of [
      [405, { code: "METHOD_NOT_ALLOWED", error: "method not allowed" }],
      [413, { code: "CAP_EXCEEDED", error: "request body exceeds 6292480 bytes" }],
      [503, { code: "UNAVAILABLE", error: "the database is restarting" }],
    ] as const) {
      roundTrip = () => Response.json(answer, { status });
      requests.length = 0;
      const call = await run(argv, omp);
      expect(call.code, `${status}: ${call.stdout}`).toBe(0);
      expect(
        requests.filter((request) => request.method === "POST"),
        String(status)
      ).toEqual([
        { method: "POST", path: FILE_ROUND_TRIP, body: fileBody(NOTES) },
        { method: "POST", path: "/api/v1/issues/DSP-1/artifacts", body: NOTES },
      ]);
    }
  });

  // A dry run whose round trip cannot run passes and says why on stderr. The JSON stays alone on
  // stdout.
  test("an upload's dry run passes when the round trip fails, naming the failure on stderr", async () => {
    const cases = [
      {
        status: 405,
        answer: { code: "METHOD_NOT_ALLOWED", error: "method not allowed" },
        stderr: routeAbsent("METHOD_NOT_ALLOWED: method not allowed"),
      },
      {
        status: 500,
        answer: { code: "INTERNAL", error: "the document service is down" },
        stderr: unasked(`POST ${ROUND_TRIP} failed with INTERNAL: the document service is down`),
      },
    ];
    for (const { status, answer, stderr } of cases) {
      roundTrip = () => Response.json(answer, { status });
      const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES);
      expect(dry, String(status)).toEqual({ code: 0, stdout: NOTES_JSON, stderr });
    }
  });

  test("an upload's dry run passes when Dispatch gives no answer within its bound, saying so", async () => {
    const held = Promise.withResolvers<Response>();
    roundTrip = () => held.promise;
    try {
      const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES, { dryRunDeadlineMs: 200 });
      expect(dry).toEqual({
        code: 0,
        stdout: NOTES_JSON,
        stderr: unasked("Dispatch gave no answer within 0.2 s"),
      });
    } finally {
      held.resolve(keptText(NOTES));
    }
  });

  // With Dispatch off the call is refused with the Dispatch-off message, exit 2, whatever it
  // uploads - text, blank text, a Markdown file - and its dry run passes, saying so, and sends
  // nothing.
  test("an upload's dry run with Dispatch off says the call is refused for the same reason, and sends nothing", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const owner = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];
    for (const [argv, stdin, subject] of [
      [[...owner, "--content-file", "-"], NOTES, "the text"],
      [[...owner, "--content-file", "-"], " \n\t", "the text"],
      [[...owner, "--path", "notes.md"], "", "the file"],
    ] as const) {
      const call = await run(argv, off, stdin);
      expect(call.code, argv.join(" ")).toBe(2);
      const why = call.stdout.replace(/^dispatch: /, "").trimEnd();
      const dry = await run([...argv, "--dry-run"], off, stdin);
      expect(dry.code, argv.join(" ")).toBe(0);
      expect(dry.stderr, argv.join(" ")).toStartWith(
        `dispatch: warning: the dry run could not ask Dispatch about ${subject}: ${why}`
      );
      expect(dry.stderr, argv.join(" ")).toEndWith(" The call is refused for the same reason.\n");
    }
    expect(requests).toEqual([]);
  });

  // The call asks the round trip nothing for the empty string, and its dry run alike. A file
  // Dispatch stores as its bytes, one whose path is not Markdown, is no document, so its dry run
  // asks nothing about it (a Markdown file's asks for a refusal alone, above).
  test("an upload's dry run of a file stored as bytes, of empty text and of a name alone asks Dispatch nothing", async () => {
    writeFileSync(join(stateDir, "rows.jsonl"), rows);
    const owner = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];
    const cases: { argv: string[]; args: object }[] = [
      {
        argv: ["artifact", "--issue", "DSP-1", "--name", "rows.jsonl", "--path", "rows.jsonl"],
        args: { issue: "DSP-1", name: "rows.jsonl", path: "rows.jsonl" },
      },
      {
        argv: [...owner, "--content", ""],
        args: { issue: "DSP-1", name: "notes.md", content: "" },
      },
      { argv: owner, args: { issue: "DSP-1", name: "notes.md" } },
    ];
    for (const { argv, args } of cases) {
      const dry = await run([...argv, "--dry-run"], omp);
      expect(dry, argv.join(" ")).toEqual({
        code: 0,
        stdout: `${JSON.stringify(args, null, 2)}\n`,
        stderr: "",
      });
    }
    expect(requests).toEqual([]);
  });

  // Any other blank text (Go's strings.TrimSpace empties it) is asked, for a refusal alone, never
  // for its spelling: the round trip answers "" for it, which is no spelling the call refuses, so a
  // short blank text passes the dry run, as the call uploads it.
  test("an upload's dry run of a short blank text asks the round trip and passes", async () => {
    // The round trip answers the empty markdown for blank text it does not refuse.
    roundTrip = () => Response.json({ markdown: "" });
    const blank = " \n\t";
    const dry = await run([...UPLOAD, "--dry-run"], omp, blank);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content: blank }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(blank) }]);
  });

  // Blank text the upload refuses: 20,000 paragraphs of a no-break space, which Go's
  // strings.TrimSpace empties and which make more elements than one document may hold. Dispatch's
  // round trip refuses them with the upload's 413, marked as a refusal of the text, and the call
  // and its dry run each refuse them with it, with the same stdout and exit 1. Neither uploads.
  test("an upload's dry run refuses blank text past the element limit with Dispatch's refusal, as the call does", async () => {
    roundTrip = () => textRefusal(BLANK_TOO_MANY_ELEMENTS, 413);
    const dry = await run([...UPLOAD, "--dry-run"], omp, BLANK_PAST_ELEMENTS);
    const call = await run(UPLOAD, omp, BLANK_PAST_ELEMENTS);
    expect(call).toEqual({
      code: 1,
      stdout: `CAP_EXCEEDED: ${BLANK_TOO_MANY_ELEMENTS.error}\n`,
      stderr: "",
    });
    expect(dry).toEqual(call);
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(BLANK_PAST_ELEMENTS) },
      { method: "POST", path: ROUND_TRIP, body: markdownBody(BLANK_PAST_ELEMENTS) },
    ]);
  });

  test("artifact's help prints its spec's own dry-run sentence, and another command's the shared one", async () => {
    const specs = new Map<string, DispatchToolSpec>(dispatchToolSpecs.map((s) => [s.name, s]));
    const artifactDryRun = specs.get("dispatch_artifact")?.dryRunHelp;
    expect(typeof artifactDryRun).toBe("string");
    expect(artifactDryRun).not.toBe(DRY_RUN_HELP);
    expect(specs.get("dispatch_message")?.dryRunHelp).toBeUndefined();
    const artifact = await run(["artifact", "--help"], omp);
    expect(artifact.stdout).toContain(`  --dry-run\n      ${artifactDryRun}\n`);
    const message = await run(["message", "--help"], omp);
    expect(message.stdout).toContain(`  --dry-run\n      ${DRY_RUN_HELP}\n`);
  });

  const askOnIssue = ["ask", "--issue", "DSP-1"];
  const shipChoices = "- Ship Friday\n- Wait until Monday";
  const twoChoices = `Which should we do?\n\n${shipChoices}`;
  const optionProblem =
    /^- The question offers choices without selectable options\. Give each choice its own --option\.$/m;
  const postedAsks = () =>
    requests.filter(({ method, path }) => method === "POST" && path.endsWith("/asks"));

  test.each([
    ["two bullets", twoChoices, "inline", []],
    ...[
      "Your options:",
      "The options:",
      "Two ways to finish:",
      "Two options:",
      "Here are the options:",
      "Please choose one:",
      "Options for the release:",
      "Choices for Monday:",
      "Alternatives to consider:",
    ].map((lead) => [lead, `${lead}\n${shipChoices}`, "inline", []] as const),
    [
      "inline options after please choose",
      "Please choose one: ship Friday or wait until Monday.",
      "inline",
      [],
    ],
    [
      "inline options with a qualified heading",
      "Options for the release: ship Friday or wait until Monday.",
      "inline",
      [],
    ],
    [
      "two bullets after a recommendation",
      "Which site should host the guide? I recommend the intranet.\n\n- Intranet: Staff access.\n- Partner portal: Partner access.",
      "inline",
      [],
    ],
    [
      "two bullets after a separate recommendation",
      "Which should we do?\n\nI recommend Friday.\n\n- Ship Friday\n- Wait until Monday",
      "inline",
      [],
    ],
    [
      "two bullets after a multi-sentence recommendation",
      "Which should we do? I recommend Friday. The team is ready.\n\n- Ship Friday\n- Wait until Monday",
      "inline",
      [],
    ],
    [
      "two bullets after a separate multi-sentence recommendation",
      "Which should we do?\n\nRecommendation: Friday. The team is ready.\n\n- Ship Friday\n- Wait until Monday",
      "inline",
      [],
    ],
    ["numbered choices", "Pick a release date:\n1. Friday\n2. Monday", "inline", []],
    ["wrapped alternatives", "**Should we ship Friday,\nor wait until Monday?**", "file", []],
    ["inline alternatives", "Should we ship Friday or wait until Monday?", "inline", []],
    [
      "alternatives after a leading condition",
      "If the review slips, should we ship Friday or wait until Monday?",
      "inline",
      [],
    ],
    [
      "alternatives after a name",
      "Alex, should we ship Friday or wait until Monday?",
      "inline",
      [],
    ],
    [
      "alternatives after a decision label",
      "**Decision:** Should we ship Friday or wait until Monday?",
      "inline",
      [],
    ],
    [
      "alternatives after a choice question's colon",
      "Which should we do: ship Friday or wait until Monday?",
      "inline",
      [],
    ],
    [
      "whether introducing two actions",
      "Should we decide whether to ship Friday or wait until Monday?",
      "inline",
      [],
    ],
    [
      "a choice after a condition",
      "Should we ship Friday if staging passes, or wait until Monday?",
      "inline",
      [],
    ],
    [
      "a choice after alternative triggers",
      "Should we ship Friday if staging or production passes, or wait until Monday?",
      "inline",
      [],
    ],
    ["emphasized alternatives", "Should we ship **Friday** or **Monday**?", "inline", []],
    ["inline code alternatives", "Should we use `deploy` or `stage`?", "inline", []],
    ["alternatives in quotes", "Should we use “deploy” or “stage”?", "inline", []],
    ["issue number alternatives", "Should we start with #12 or #13?", "inline", []],
    ["a quoted decision prompt", "“Should we ship Friday or wait until Monday?”", "inline", []],
    ["bare alternatives", "Ship Friday, or wait until Monday?", "inline", []],
    [
      "prose list",
      "Two ways to finish: ship Friday, or wait until Monday. Which one?",
      "inline",
      [],
    ],
    ["explicit labels", "Which date? (A) Ship Friday; (B) Wait until Monday.", "stdin", []],
    ["lettered choices", "Which option?\nA: Ship Friday\nB: Wait", "inline", []],
    ["empty options", twoChoices, "inline", ["--options-json", "[]"]],
  ] as const)(
    "ask preflight refuses %s without selectable options",
    async (_, text, source, flags) => {
      const file = join(stateDir, "ask.txt");
      if (source === "file") writeFileSync(file, text);
      const question =
        source === "inline"
          ? ["--question", text]
          : ["--question-file", source === "stdin" ? "-" : file];
      const argv = [...askOnIssue, ...question, ...flags];
      const stdin = source === "stdin" ? text : "";
      const call = await run(argv, omp, stdin);
      const dry = await run([...argv, "--dry-run"], omp, stdin);

      expect(postedAsks()).toEqual([]);
      expect(call.code, call.stdout).toBe(2);
      expect(call.stdout).toMatch(optionProblem);
      expect(dry).toEqual(call);
    }
  );

  test("ask preflight leaves an unrelated artifact refusal alone", async () => {
    const argv = [...askOnIssue, "--artifact", "spec", "--question", "Which section needs work?"];
    const call = await run(argv, omp);
    expect(call.code).toBe(2);
    expect(call.stdout).toContain("would be dropped");
    expect(call.stdout).toContain("--option");
    expect(call.stdout).not.toMatch(optionProblem);
    expect(postedAsks()).toEqual([]);
  });

  test("ask preflight refuses before looking up an unconfigured dashboard origin", async () => {
    extraDashboardOrigin = "https://board.example.test";
    const argv = ["ask", "--ref", `${extraDashboardOrigin}/issues/DSP-1`, "--question"];
    const valid = await run([...argv, "When can the release ship?"], omp);
    expect(valid.code, valid.stdout).toBe(0);
    expect(whoamiRequests).toBe(1);
    expect(postedAsks()).toHaveLength(1);
    requests.length = 0;
    whoamiRequests = 0;
    userAgents.length = 0;

    const call = await run([...argv, twoChoices], omp);
    const dry = await run([...argv, twoChoices, "--dry-run"], omp);
    expect(userAgents).toEqual([]);
    expect(call.code, call.stdout).toBe(2);
    expect(call.stdout).toMatch(optionProblem);
    expect(dry).toEqual(call);
  });

  test.each([
    "When can the release ship?",
    "The build is green.\n- Staging passed\n- The queue is empty\n\nWhat should we measure next?",
    "Could you review the release?\n- The build is green.\n- The queue is empty.",
    "Should I rotate the token?",
    "Should I rotate the token or not?",
    "Do you want me to restart the worker if staging or production fails?",
    "If staging or production fails, should I restart the worker?",
    "Do you want me to check whether staging or production is slower?",
    "Should I check whether the token needs rotation or has already expired?",
    "What did the release check find?\n\nYour notes:\n- Staging passed\n- Production was not tested",
    "What changed?\n\nOptions parsing changed:\n- Blank values now fail\n- Duplicate flags now fail",
    "Which port is listening?\n- The staging probe passed.\n- Production was not tested.",
    "Which version is running?\n- Staging: v1\n- Production: v2",
    "What changed?\nA: v1\nB: v2",
    "What does this example assert?\n\n```text\n(A) Ship Friday\n(B) Wait until Monday\n```",
    "What does this excerpt say?\n\n> Option A: Ship Friday.\n> Option B: Wait until Monday.",
    "Which should we do? We discussed the rollout last week.\n- Staging is green.\n- Production is idle.",
    "Which should we do? I recommend Friday. What is the current state?\n- Staging is green.\n- Production is idle.",
    "What does this example mean?\n\n*'Should we ship Friday or wait until Monday?'*",
    "What does this example mean?\n\n“Should we ship Friday or wait until Monday?”",
    "Can you check whether the token needs rotation or has already expired?",
  ])("ask preflight accepts genuine free-text question %j", async (question) => {
    const argv = [...askOnIssue, "--question", question];
    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry.code, dry.stdout).toBe(0);
    expect(JSON.parse(dry.stdout)).toEqual({ issue: "DSP-1", question });
    expect(postedAsks()).toEqual([]);
    const call = await run(argv, omp);
    expect(call.code, call.stdout).toBe(0);
    expect(postedAsks()).toEqual([
      expect.objectContaining({ body: expect.objectContaining({ question }) }),
    ]);
  });

  test("ask preflight sends the offered choices when repeated --option supplies them", async () => {
    const argv = [
      ...askOnIssue,
      "--question",
      twoChoices,
      "--option",
      "Ship Friday: No review",
      "--option",
      "Wait until Monday: Review first",
    ];
    const options = [
      { label: "Ship Friday", description: "No review" },
      { label: "Wait until Monday", description: "Review first" },
    ];
    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry.code, dry.stdout).toBe(0);
    expect(JSON.parse(dry.stdout)).toEqual({ issue: "DSP-1", question: twoChoices, options });
    expect(postedAsks()).toEqual([]);
    const call = await run(argv, omp);
    expect(call.code, call.stdout).toBe(0);
    expect(postedAsks()).toEqual([
      expect.objectContaining({ body: expect.objectContaining({ question: twoChoices, options }) }),
    ]);
  });

  test("ask preflight measures UTF-16 units of the submitted question alone", async () => {
    const exact = `${"x".repeat(985)}😀What changed?`;
    const ref = "dispatch://DSP-1/spec";
    const args = [...askOnIssue, "--ref", ref, "--option", `Review: ${"a".repeat(1001)}`];
    const atLimit = await run([...args, "--question", exact], omp);
    expect(atLimit.code, atLimit.stdout).toBe(0);
    expect(postedAsks()).toEqual([
      expect.objectContaining({
        body: expect.objectContaining({ question: `${exact}\n\nRef: ${ref}` }),
      }),
    ]);
    requests.length = 0;

    const argv = [...askOnIssue, "--question-file", "-"];
    const call = await run(argv, omp, `x${exact}`);
    const dry = await run([...argv, "--dry-run"], omp, `x${exact}`);
    expect(postedAsks()).toEqual([]);
    expect(call.code, call.stdout).toBe(2);
    expect(call.stdout).toMatch(/^- .*1001 UTF-16 .*1000/m);
    expect(call.stdout).not.toMatch(optionProblem);
    expect(dry).toEqual(call);
  });

  test("the follow notice is printed once per ask across processes", async () => {
    const ask = ["ask", "--issue", "DSP-1", "--question", "Which way?", "--option", "A"];
    const first = await run(ask, omp);
    nextProcess("ses-1");
    const second = await run(ask, omp);
    expect(first.code).toBe(0);
    expect(second.code).toBe(0);
    expect(first.stdout).toContain("Following ask ask-a");
    expect(second.stdout).not.toContain("Following ask ask-a");
  });

  test("the triage line is printed once per issue across processes", async () => {
    triage = true;
    const message = ["message", "--issue", "DSP-1", "--body", "Deliverable landed."];
    const first = await run(message, omp);
    nextProcess("ses-1");
    const second = await run(message, omp);
    expect(first.stdout).toContain("DSP-1 is still in triage");
    expect(second.stdout).not.toContain("is still in triage");
  });

  // Every `dispatch` command is a process of its own, and its write whose attempt fails is asked
  // again under its key on its own: Dispatch's keyed layer answers the repeat from the key, so the
  // call needs nothing an earlier call saw, and the session's state keeps nothing of the layer.
  test("a failed write is asked again under its key in a call of its own, and the state keeps nothing of the keyed layer", async () => {
    const message = ["message", "--issue", "DSP-1", "--body", "Deliverable landed."];
    const stalled = keyedDispatch(1);
    const { code, stdout } = await run(message, omp, "", { fetchImpl: stalled.fetchImpl });
    expect(code, stdout).toBe(0);
    expect(stalled.keys).toHaveLength(2);
    expect(stalled.keys[1]).toBe(stalled.keys[0] ?? "");
    const state = JSON.parse(
      readFileSync(join(stateDir, "sessions", "ses-1", "state.json"), "utf-8")
    );
    expect(Object.keys(state).sort()).toEqual(["advice", "follows", "pictures"]);
  });

  // Every `dispatch` command is a process of its own and carries nothing of Dispatch's keyed layer
  // from an earlier call. Every Dispatch that carries `b1c42d1d7d` runs that layer, so a later
  // call's write whose attempt fails is asked again under its key with no /healthz read, which the
  // load that stalled the write can keep from answering in time. The state.json here is one an
  // earlier release wrote, whose `keyedLayer` remembered a sighting of the layer too old for that
  // release to trust: it is not read, and the call's save writes no such member back.
  test("a failed write is asked again under its key with no /healthz read, whatever an earlier call of the session saw", async () => {
    const origin = `http://127.0.0.1:${server.port}`;
    const file = join(stateDir, "sessions", "ses-1", "state.json");
    mkdirSync(join(stateDir, "sessions", "ses-1"), { recursive: true });
    const keyedLayer = { [origin]: new Date(Date.now() - 10 * 60_000).toISOString() };
    writeFileSync(file, JSON.stringify({ advice: [], pictures: [], follows: [], keyedLayer }));
    nextProcess("ses-1");
    const stalled = keyedDispatch(1);

    const { code } = await run(
      ["message", "--issue", "DSP-1", "--body", "Deliverable landed."],
      omp,
      "",
      { fetchImpl: stalled.fetchImpl }
    );

    expect(code).toBe(0);
    expect(stalled.keys).toHaveLength(2);
    expect(stalled.keys[1]).toBe(stalled.keys[0] ?? "");
    expect(stalled.probes).toEqual([]);
    expect(JSON.parse(readFileSync(file, "utf-8"))).not.toHaveProperty("keyedLayer");
  });

  // A cache or a front that answers a write by its URL with another call's stored answer gives a
  // 2xx that names no key back, and Dispatch's keyed layer names the key back on every answer it
  // gives a keyed write: such a 2xx is never the call's answer, whatever it holds, so the command
  // says the write may or may not have taken effect, and exits 1. It never prints such an answer
  // as this call's write ("Created ACME-7: Another call's title", "Posted comment <another call's
  // id>", exit 0). The stand-in stores nothing of this call: it answers each route with its least
  // declared answer, and the write with another call's, naming no key back.
  for (const { argv, route, other, shown } of [
    {
      argv: ["issue", "--project", "ACME", "--title", "This call's title", "--force"],
      route: "POST /api/v1/issues",
      other: { key: "ACME-7", project: "ACME", title: "Another call's title" },
      shown: "Another call's title",
    },
    {
      argv: ["comment", "--issue", "DSP-1", "--body", "This call's body"],
      route: "POST /api/v1/issues/DSP-1/comments",
      other: {
        id: "0bbbbbbb-0000-4000-8000-000000000007",
        issue_key: "DSP-1",
        body: "Another call's body",
      },
      shown: "0bbbbbbb-0000-4000-8000-000000000007",
    },
  ]) {
    test(`dispatch ${argv[0]} prints another call's stored answer, naming no key back, as no answer of its own`, async () => {
      const writes: string[] = [];
      const cache = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(request) {
          await request.arrayBuffer();
          const { pathname } = new URL(request.url);
          const asked = `${request.method} ${pathname}`;
          let answer: { status: number; body: unknown } | undefined;
          try {
            answer = leastAnswerFor(request.method, pathname);
          } catch {
            answer = { status: 200, body: [] };
          }
          if (answer === undefined) {
            return Response.json(
              { code: "NOT_FOUND", error: `no route for ${asked}` },
              { status: 404 }
            );
          }
          if (asked !== route) return Response.json(answer.body, { status: answer.status });
          writes.push(asked);
          return Response.json(
            { ...(answer.body as Record<string, unknown>), ...other },
            { status: answer.status }
          );
        },
      });
      try {
        const { code, stdout, stderr } = await run(argv, {
          ...omp,
          DISPATCH_URL: `http://127.0.0.1:${cache.port}`,
        });
        const out = `${stdout}${stderr}`;
        expect({
          asked: writes.length > 0,
          code,
          printsTheOtherCall: out.includes(shown),
          unknown: out.includes("may or may not"),
        }).toEqual({ asked: true, code: 1, printsTheOtherCall: false, unknown: true });
      } finally {
        cache.stop(true);
      }
    }, 30_000);
  }

  test("a read from a Dispatch server older than the repository fields answers, warning on stderr", async () => {
    const { code, stdout, stderr } = await run(["read", "--issue", "DSP-3"], omp);
    expect(code).toBe(0);
    expect(stdout).toContain(
      "Repository: unknown (this Dispatch server predates repository fields; upgrade it)\n"
    );
    expect(stderr).toContain(
      "dispatch: warning: Dispatch issue is missing resolved_repo: this Dispatch server predates repository fields, so DSP-3's repository is unknown; upgrade the server\n"
    );
  });

  // The plugin and the server ship separately, so a plugin that reads priorities meets a server
  // that answers none: its issue read prints the issue with its priorities unknown, never none,
  // and warns, as it does for the repository fields.
  test("a read from a Dispatch server older than priorities answers, warning on stderr", async () => {
    const { code, stdout, stderr } = await run(["read", "--issue", "DSP-3"], omp);
    expect(code, stderr).toBe(0);
    expect(stdout).toContain("Title: Read from an older server\nKey: DSP-3\n");
    expect(stdout).toContain(
      "Advances: unknown (this Dispatch server predates priorities; upgrade it)\n"
    );
    expect(stderr).toBe(
      [
        "dispatch: warning: Dispatch issue is missing resolved_repo: this Dispatch server predates repository fields, so DSP-3's repository is unknown; upgrade the server",
        "dispatch: warning: Dispatch issue is missing advances: this Dispatch server predates priorities, so the priorities DSP-3 advances are unknown; upgrade the server",
        "dispatch: warning: Dispatch issue is missing due_date: this Dispatch server predates due dates, so DSP-3's due date is unknown; upgrade the server",
        "",
      ].join("\n")
    );
  });

  // A Dispatch server deployed before due dates answers every other field: its issue read prints
  // the due date unknown, never none, and warns of that field alone.
  test("a read from a Dispatch server older than due dates answers, warning on stderr", async () => {
    const { code, stdout, stderr } = await run(["read", "--issue", "DSP-6"], omp);
    expect(code, stderr).toBe(0);
    expect(stdout).toContain(
      "\nRepository: none\nDue date: unknown (this Dispatch server predates due dates; upgrade it)\n"
    );
    expect(stderr).toBe(
      "dispatch: warning: Dispatch issue is missing due_date: this Dispatch server predates due dates, so DSP-6's due date is unknown; upgrade the server\n"
    );
  });

  // A server from before priorities refuses a write naming `advances`, so the update says so from
  // its read and sends nothing: not the set, not the rest of the update, not the closing reason.
  test("an advances write to a Dispatch server older than priorities sends nothing", async () => {
    for (const named of [[], ["--advances-revision", "7"]]) {
      requests.length = 0;
      const argv = [
        "issue-update",
        "--issue",
        "DSP-3",
        "--advance",
        "ship-the-daemon",
        "--status",
        "done",
        "--reason",
        "Shipped.",
        ...named,
      ];
      const { code, stdout } = await run(argv, omp);
      expect(code, stdout).toBe(1);
      expect(stdout).toContain(
        "Dispatch read DSP-3 without its advances: this Dispatch server predates priorities, so nothing was sent; upgrade the server"
      );
      expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
        "GET /api/v1/issues/DSP-3",
      ]);
    }
  });

  // An issue read lists the issue's last 10 events unless it is asked for more: --events N lists
  // the last N and --all-events every one, read 200 at a time, the most one events request returns.
  describe("read --events and --all-events", () => {
    const listed = (stdout: string) => stdout.split("\n").filter((line) => /^- #\d+ /.test(line));

    test("--events 25 on an issue whose last_seq is 40 asks for the events after 15 through 40 and prints 25", async () => {
      const { code, stdout } = await run(["read", "--issue", "DSP-4", "--events", "25"], omp);
      expect(code, stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=15&limit=25"]);
      const events = listed(stdout);
      expect(events).toHaveLength(25);
      expect(events[0]).toStartWith("- #16 message.created · human h · ");
      expect(events.at(-1)).toStartWith("- #40 message.created · human h · ");
    });

    test("without either flag the read lists the last 10, as before", async () => {
      const { code, stdout } = await run(["read", "--issue", "DSP-4"], omp);
      expect(code, stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=30&limit=10"]);
      expect(listed(stdout).map((line) => line.split(" ")[1])).toEqual(
        Array.from({ length: 10 }, (_, index) => `#${31 + index}`)
      );
    });

    test("--all-events and an --events count over one page read every page up to last_seq", async () => {
      eventLog = { last: 450, served: 450, queries: [] };
      const all = await run(["read", "--issue", "DSP-4", "--all-events"], omp);
      expect(all.code, all.stdout).toBe(0);
      expect(eventLog.queries).toEqual([
        "?after=0&limit=200",
        "?after=200&limit=200",
        "?after=400&limit=50",
      ]);
      expect(listed(all.stdout).map((line) => line.split(" ")[1])).toEqual(
        Array.from({ length: 450 }, (_, index) => `#${index + 1}`)
      );

      eventLog.queries.length = 0;
      const last = await run(["read", "--issue", "DSP-4", "--events", "250"], omp);
      expect(last.code, last.stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=200&limit=200", "?after=400&limit=50"]);
      const events = listed(last.stdout);
      expect(events).toHaveLength(250);
      expect(events[0]).toStartWith("- #201 ");
      expect(events.at(-1)).toStartWith("- #450 ");
    });

    test("an --events count past the issue's history lists every event through the captured last_seq", async () => {
      const { code, stdout } = await run(["read", "--issue", "DSP-4", "--events", "500"], omp);
      expect(code, stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=0&limit=40"]);
      expect(listed(stdout)).toHaveLength(40);
    });

    test("events written after the issue was read are left to the next read", async () => {
      eventLog.served = 45;
      const last = await run(["read", "--issue", "DSP-4", "--events", "25"], omp);
      expect(last.code, last.stdout).toBe(0);
      expect(listed(last.stdout).at(-1)).toStartWith("- #40 ");
      const all = await run(["read", "--issue", "DSP-4", "--all-events"], omp);
      expect(all.code, all.stdout).toBe(0);
      expect(listed(all.stdout)).toHaveLength(40);
      expect(listed(all.stdout).at(-1)).toStartWith("- #40 ");
      const oversized = await run(["read", "--issue", "DSP-4", "--events", "500"], omp);
      expect(oversized.code, oversized.stdout).toBe(0);
      expect(eventLog.queries).toEqual([
        "?after=15&limit=25",
        "?after=0&limit=40",
        "?after=0&limit=40",
      ]);
      expect(listed(oversized.stdout)).toHaveLength(40);
      expect(listed(oversized.stdout).at(-1)).toStartWith("- #40 ");
    });

    test("--all-events on an issue with no events sends no events request", async () => {
      eventLog = { last: 0, served: 0, queries: [] };
      const { code, stdout } = await run(["read", "--issue", "DSP-4", "--all-events"], omp);
      expect(code, stdout).toBe(0);
      expect(eventLog.queries).toEqual([]);
      expect(stdout).toContain("\nEvents:\n- none\n");
    });

    test("--no-all-events beside --events keeps the count", async () => {
      const argv = ["read", "--issue", "DSP-4", "--events", "25", "--no-all-events"];
      const { code, stdout } = await run(argv, omp);
      expect(code, stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=15&limit=25"]);
    });

    test("the issue's ref and its log read the same count", async () => {
      for (const argv of [
        ["--ref", "dispatch://DSP-4", "--events", "25"],
        ["--ref", "dispatch://DSP-4/log", "--events", "25"],
      ]) {
        eventLog.queries.length = 0;
        const { code, stdout } = await run(["read", ...argv], omp);
        expect(code, stdout).toBe(0);
        expect(eventLog.queries, argv.join(" ")).toEqual(["?after=15&limit=25"]);
        expect(listed(stdout), argv.join(" ")).toHaveLength(25);
      }
      eventLog.queries.length = 0;
      const log = await run(["read", "--ref", "dispatch://DSP-4/log", "--all-events"], omp);
      expect(log.code, log.stdout).toBe(0);
      expect(eventLog.queries).toEqual(["?after=0&limit=40"]);
      expect(listed(log.stdout)).toHaveLength(40);
    });

    test("--help names both flags", async () => {
      const { code, stdout } = await run(["read", "--help"], omp);
      expect(code).toBe(0);
      expect(stdout).toContain("\n  --events <n>\n");
      expect(stdout).toContain("\n  --all-events\n");
    });

    // A read that lists no events would drop the count without a word, so it is refused before any
    // request, naming what the read prints instead.
    test("two counts, a count that is not a positive integer, or one the read would drop is refused before any request", async () => {
      const id = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";
      const dropped = (flag: string, read: string) =>
        `${flag} lists an issue's events, which dispatch read prints only for an issue or its dispatch://KEY/log, not for ${read}: drop ${flag}`;
      const cases: [string[], string][] = [
        [
          ["--issue", "DSP-4", "--events", "5", "--all-events"],
          "--events and --all-events both say how many events the read lists: name one, --events N for the last N or --all-events for every one",
        ],
        [["--issue", "DSP-4", "--events", "0"], "--events: Too small: expected number to be >=1"],
        [["--issue", "DSP-4", "--events", "2.5"], "--events must be an integer, not 2.5"],
        [["--message", id, "--events", "5"], dropped("--events", "a message's conversation")],
        [
          ["--issue", "DSP-4", "--artifact", "spec", "--all-events"],
          dropped("--all-events", "a document summary"),
        ],
        [
          ["--project", "CORE", "--artifact", "runbook", "--events", "5"],
          dropped("--events", "a document summary"),
        ],
        [
          ["--ref", "dispatch://DSP-4/spec", "--events", "5"],
          dropped("--events", "a document summary"),
        ],
        [
          ["--ref", "dispatch://CORE/artifact/runbook", "--all-events"],
          dropped("--all-events", "a document summary"),
        ],
        [
          ["--ref", "dispatch://DSP-4/children", "--events", "5"],
          dropped("--events", "the issue's children"),
        ],
        [
          ["--ref", "dispatch://DSP-4/comments", "--events", "5"],
          dropped("--events", "the issue's comments"),
        ],
        [["--ref", `dispatch://DSP-4/ask/${id}`, "--events", "5"], dropped("--events", "an ask")],
        [
          ["--ref", `dispatch://CORE/artifact/runbook/ask/${id}`, "--events", "5"],
          dropped("--events", "an ask"),
        ],
        [
          ["--ref", `dispatch://CORE/artifact/runbook/comment/${id}`, "--all-events"],
          dropped("--all-events", "a comment"),
        ],
        [
          ["--ref", `dispatch://DSP-4/comment/${id}`, "--all-events"],
          dropped("--all-events", "a comment"),
        ],
        [
          ["--ref", `dispatch://DSP-4/message/${id}`, "--events", "5"],
          dropped("--events", "a message's conversation"),
        ],
      ];
      for (const [flags, problem] of cases) {
        const { code, stdout } = await run(["read", ...flags], omp);
        expect(code, flags.join(" ")).toBe(2);
        expect(stdout, flags.join(" ")).toContain(`\n- ${problem}\n`);
      }
      expect(requests).toEqual([]);
    });

    // The log lists events, so beside an --artifact the log ref cannot use, only the artifact is
    // refused: dropping it, as the refusal says, reads the log with the count.
    test("an --artifact beside dispatch://KEY/log is refused alone, keeping the count", async () => {
      const { code, stdout } = await run(
        ["read", "--ref", "dispatch://DSP-4/log", "--artifact", "spec", "--events", "5"],
        omp
      );
      expect(code).toBe(2);
      expect(stdout).toContain("drop --artifact to read the ref");
      expect(stdout).not.toContain("drop --events");
      expect(requests).toEqual([]);
    });
  });

  test("a picture is written to a file the agent opens", async () => {
    const { code, stdout } = await run(
      ["doc-read", "--ref", "dispatch://agent/ses-pic/artifact/shot-png@v1"],
      { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-2" }
    );
    expect(code).toBe(0);
    const line = stdout.split("\n").find((candidate) => candidate.startsWith("- picture: "));
    const path = line?.slice("- picture: ".length).split(" (")[0] ?? "";
    expect(existsSync(path)).toBe(true);
    expect(readFileSync(path).subarray(0, 4).toString("hex")).toBe("89504e47");
  });

  test("every spec command that reaches Dispatch appends one ledger line naming its tool", async () => {
    await run(["message", "--issue", "DSP-1", "--body", "Deliverable landed."], omp);
    await run(["read", "--message", "missing"], omp);
    expect(ledger("ses-1").map((entry) => entry.tool)).toEqual([
      "dispatch_message",
      "dispatch_read",
    ]);
    expect(ledger("ses-1")[1]?.error).toBeDefined();
  });

  test("Claude Code's whole output stays under its read-back limit, picture lines kept, and names the full result", async () => {
    const limit = 25_000;
    const read = ["read", "--message", LONG_THREAD];
    // The result's text without the reply body, measured on a host that never shortens output.
    replyLength = 1;
    const short = await run(read, { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-long-1" });
    const textOf = (stdout: string): string => stdout.slice(0, stdout.indexOf("\n- picture: "));
    const overhead = textOf(short.stdout).length - 1;
    // The text alone is 10 characters under the limit; the picture line carries the output past it.
    replyLength = limit - overhead - 10;
    const full = await run(read, { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-long-2" });
    const text = textOf(full.stdout);
    expect(text.length).toBe(limit - 10);
    expect(full.stdout.length).toBeGreaterThan(limit);

    const claude = await run(read, {
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "ses-long-3",
    });
    expect(claude.code).toBe(0);
    // print() ends the output with one newline.
    expect(claude.stdout.length).toBeLessThanOrEqual(limit + 1);
    const pictureLine = /\n(- picture: [^\n]*)/.exec(claude.stdout)?.[1];
    expect(pictureLine).toBeDefined();
    // The file holds the whole result, its picture lines included. Its path is under the test's
    // temporary directory, which may hold a space, so it runs to the line's closing parenthesis.
    const marker = /\(the full result, (\d+) characters: (.+)\)$/m.exec(claude.stdout);
    const written = `${text}\n${pictureLine}`;
    expect(marker?.[1]).toBe(String(written.length));
    expect(readFileSync(marker?.[2] ?? "", "utf-8")).toBe(written);
  });

  test("a state write that fails after a cut result still leaves Claude Code's output under the limit", async () => {
    const limit = 25_000;
    const read = ["read", "--message", LONG_THREAD];
    replyLength = limit;
    const dir = join(stateDir, "sessions", "ses-long-4");
    mkdirSync(dir, { recursive: true });
    // The ledger cannot be written, so the CLI adds its own diagnostic line after the result.
    mkdirSync(join(dir, "results.jsonl"));
    const claude = await run(read, {
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "ses-long-4",
    });
    expect(claude.code).toBe(0);
    expect(claude.stdout).toContain("dispatch: Dispatch took the call, but this session's state");
    expect(claude.stdout).toContain("(the full result, ");
    expect(claude.stdout.length).toBeLessThanOrEqual(limit + 1);
  });
  test("a corrupted state.json is refused with exit 2, naming the file, and sends nothing", async () => {
    const dir = join(stateDir, "sessions", "ses-1");
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "state.json"), "{not json");
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "x"], omp);
    expect(code).toBe(2);
    expect(stdout).toStartWith("dispatch: ");
    expect(stdout).toContain(join(dir, "state.json"));
    expect(requests).toEqual([]);
  });

  test("a ledger the call cannot be recorded in still reports the call, which Dispatch took", async () => {
    mkdirSync(join(stateDir, "sessions", "ses-1", "results.jsonl"), { recursive: true });
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "x"], omp);
    expect(code).toBe(0);
    expect(requests.map((request) => request.path)).toContain("/api/v1/issues/DSP-1/messages");
    expect(stdout).toContain("message-1");
    expect(stdout).toContain("dispatch: Dispatch took the call, but this session's state");
  });

  test("a picture that cannot be saved still prints the result text, naming the failure", async () => {
    const dir = join(stateDir, "sessions", "ses-2");
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "pictures"), "a file where the directory goes");
    const { code, stdout } = await run(
      ["doc-read", "--ref", "dispatch://agent/ses-pic/artifact/shot-png@v1"],
      { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-2" }
    );
    expect(code).toBe(0);
    expect(stdout).toContain("Picture shot.png");
    expect(stdout).not.toContain("- picture: ");
    expect(stdout).toContain("dispatch: Dispatch took the call, but this session's state");
  });

  // What an agent reads of a document is the markdown Dispatch stored, byte for byte, with the
  // trailer after a blank line and nothing of the command's own between them: a document whose
  // code blocks hold whitespace-only lines is text whose line ends matter, and a trailer run
  // onto its last line would read as part of it.
  test("doc-read prints the stored markdown, a blank line, then the document's token", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-5", "--artifact", "spec"], omp);

    expect(code, stdout).toBe(0);
    const trailer = stdout.indexOf("Document token:");
    expect(trailer, stdout).toBeGreaterThan(-1);
    // The stored markdown, its own line ending, then the blank line before the trailer.
    expect(stdout.slice(0, trailer)).toBe(`${storedCode}\n\n`);
    expect(stdout.slice(trailer)).toBe("Document token: sha256:code\n");
  });

  describe("doc-read --blocks", () => {
    const listing = [
      'Blocks of spec.md, in document order, each indented under the block holding it: id, type, (token; anchored comments and asks), opening words, then typed-block attributes, where each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, "##[", or a control, format or line-separator character prints as one JSON string. A table lists its rows by the index delete_row takes and its cells by the row and the column delete_column takes.',
      "h-1 heading (sha256:h; 0 comments, 0 asks): # Café plan",
      // The 60th character is an emoji, two UTF-16 units: a cut by code unit would split it.
      `p-1 paragraph (sha256:p; 1 comment, 0 asks): ${"x".repeat(59)}😀…`,
      "l-1 bullet_list (sha256:l; 0 comments, 0 asks): - First item - Second item",
      "  i-1 list_item (sha256:i1; 0 comments, 0 asks): - First item",
      "    ip-1 paragraph (sha256:ip1; 0 comments, 0 asks): First item",
      "  i-2 list_item (sha256:i2; 0 comments, 0 asks): - Second item",
      "reuse plan_task (sha256:reuse; 0 comments, 0 asks): :::plan_task{#reuse} Track the existing work. :::",
      "  attests: dispatch://DSP-2/artifact/spec-md#b-build",
      "  owner: alice",
      "  size: 45",
      '  skills: "[developing-ci]"',
      '  docs: ["README.md","docs/testing.md"]',
      "  issue: dispatch://DSP-3",
      '  pull_request: "acme/widgets#41\\nowner: forged"',
      "k-1 check (sha256:k; 0 comments, 0 asks): :::check{#k-1} The page draws the asks. :::",
      '  run: "\\"x\\""',
      '  negative_control: "Draw them\\u000bunsorted."',
      '  ci_check: "##\\u005bgroup]legion"',
      '  program: "\\u001b[2Jcleared"',
      "t-1 table (sha256:t; 0 comments, 1 ask): | # | Line | | | --- | --- | --- | | 1 | Backfill | extra |",
    ];

    // One read: the text route carries the blocks, so no intervening write can split the listing.
    // The recorder keeps each request's path without its query.
    const reads = ["/api/v1/issues/DSP-2", "/api/v1/artifacts/doc-2/text"];

    test("lists block ids, tokens, anchors, opening words, one-line attributes and table entries", async () => {
      const { code, stdout } = await run(["doc-read", "--issue", "DSP-2", "--blocks"], omp);
      expect(code).toBe(0);
      expect(stdout).toBe(
        [
          ...listing,
          "  row 0, id r-0",
          '    row 0 column 0, id c-0-0, under "#": #',
          '    row 0 column 1, id c-0-1, under "Line": Line',
          "    row 0 column 2, id c-0-2: (empty)",
          "  row 1, no id yet",
          '    row 1 column 0, id c-1-0, under "#": 1',
          '    row 1 column 1, no id yet, under "Line": Backfill',
          "    row 1 column 2, id c-1-2: extra",
          "",
          "Document token: sha256:doc",
          "Document version: 3",
          "",
        ].join("\n")
      );
      expect(requests.map((request) => request.path)).toEqual(reads);
    });

    test("says the Dispatch lists no rows when its table entry carries none, and reads no markdown for them", async () => {
      blocksServer.tableRows = false;
      const { code, stdout } = await run(["doc-read", "--issue", "DSP-2", "--blocks"], omp);
      expect(code).toBe(0);
      expect(stdout).toBe(
        [
          ...listing,
          "  This Dispatch does not report table rows yet, so no row or column index is listed.",
          "",
          "Document token: sha256:doc",
          "Document version: 3",
          "",
        ].join("\n")
      );
      expect(requests.map((request) => request.path)).toEqual(reads);
    });

    test("refuses an uploaded picture, naming it, and reads none of its bytes", async () => {
      const { code, stdout } = await run(
        ["doc-read", "--issue", "DSP-2", "--artifact", "chart.png", "--blocks"],
        omp
      );
      expect(code).toBe(1);
      expect(stdout).toBe(
        "chart.png is an uploaded image, not a document, so it has no blocks. Read it with dispatch doc-read without --blocks.\n"
      );
      expect(requests.map((request) => request.path)).toEqual(["/api/v1/issues/DSP-2"]);
    });

    test("refuses a conversation's upload, naming it, as it refuses an issue's", async () => {
      const { code, stdout } = await run(
        ["doc-read", "--ref", "dispatch://agent/ses-pic/artifact/shot-png@v1", "--blocks"],
        omp
      );
      expect(code).toBe(1);
      expect(stdout).toBe(
        "shot.png is an uploaded image, not a document, so it has no blocks. Read it with dispatch doc-read without --blocks.\n"
      );
      expect(requests.map((request) => request.path)).toEqual([
        "/api/v1/agents/ses-pic/artifacts/shot-png",
      ]);
    });

    test("refuses a version, since only the live document's blocks are what an edit addresses", async () => {
      const { code, stdout } = await run(
        ["doc-read", "--issue", "DSP-2", "--blocks", "--version", "2"],
        omp
      );
      expect(code).toBe(2);
      expect(stdout).toContain(
        "- blocks lists the live document, the one dispatch doc-edit changes; name no version"
      );
      expect(requests).toEqual([]);
    });
  });

  // Sent, a replace with no with would be read as an empty one and delete the text its find
  // matches; one whose new text stands under markdown would do the same. Both exit 2 before
  // anything is sent, naming the operation and the field.
  describe("doc-edit replace", () => {
    test("refuses a replace with no with before it sends anything", async () => {
      const { code, stdout } = await run(
        [
          "doc-edit",
          "--issue",
          "DSP-2",
          "--ops-json",
          JSON.stringify([{ op: "replace", find: "old" }]),
        ],
        omp
      );
      expect(code).toBe(2);
      expect(stdout).toContain(
        'ops[0] is a replace with no with, which would delete the text find matches: write the new text in with, or with "" to delete it on purpose.'
      );
      expect(requests).toEqual([]);
    });

    test("refuses a replace carrying a field replace does not take, naming it", async () => {
      const ops = [
        { op: "replace", find: "old", with: "new" },
        { op: "replace", find: "old", markdown: "new" },
      ];
      const { code, stdout } = await run(
        ["doc-edit", "--issue", "DSP-2", "--ops-json", JSON.stringify(ops)],
        omp
      );
      expect(code).toBe(2);
      expect(stdout).toContain(
        "ops[1] is a replace carrying markdown, which replace does not take: it takes find, with and occurrence, and its new text goes in with."
      );
      expect(stdout).toContain("ops[1] is a replace with no with");
      expect(stdout).not.toContain("ops[0]");
      expect(requests).toEqual([]);
    });
  });

  test("dispatch project prints the created project, and a taken key exits 1 naming PROJECT_EXISTS", async () => {
    const created = await run(["project", "--key", "SMOKE684", "--name", "Smoke"], omp);
    expect(created.code).toBe(0);
    expect(created.stdout).toContain("Created project SMOKE684 (Smoke)");
    expect(requests).toEqual([
      {
        method: "POST",
        path: "/api/v1/projects",
        body: expect.objectContaining({
          key: "SMOKE684",
          name: "Smoke",
          actor: expect.objectContaining({ kind: "session", id: "ses-1" }),
        }),
      },
    ]);

    const taken = await run(["project", "--key", "TAKEN", "--name", "Smoke"], omp);
    expect(taken.code).toBe(1);
    expect(taken.stdout).toContain("PROJECT_EXISTS: a project with this key already exists");
  });

  test("dispatch search refuses a project that is not a key in the server's wording, sending nothing", async () => {
    const { code, stdout } = await run(["search", "--query", "ok", "--project", "lower"], omp);
    expect(code).toBe(2);
    expect(stdout).toContain(`project is not a project key: ${PROJECT_KEY_RULE}`);
    expect(requests).toEqual([]);
  });

  // Sent, an empty `--project` of a search would search every project. An empty variable of a step
  // is how one is written, so it is refused before any request, naming the flag; leaving the flag
  // out searches every project on purpose.
  test("dispatch search refuses an empty --project, naming the flag, and searches every project without one", async () => {
    const empty = await run(["search", "--query", "broker token", "--project", ""], omp);
    expect({ code: empty.code, lines: empty.stdout.split("\n").slice(0, 2) }).toEqual({
      code: 2,
      lines: [
        "dispatch search was not called: 1 problem",
        "- --project is empty, so the call names no project: a variable that gives it may be empty or unset",
      ],
    });
    expect(requests).toEqual([]);
    const every = await run(["search", "--query", "broker token"], omp);
    expect({ code: every.code, searched: searchQueries }).toEqual({
      code: 0,
      searched: ["?q=broker+token"],
    });
  });

  test("dispatch projects prints each project's key and name, keys first", async () => {
    const { code, stdout } = await run(["projects"], omp);
    expect(code).toBe(0);
    expect(stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
    expect(requests).toEqual([{ method: "GET", path: "/api/v1/projects", body: undefined }]);
  });

  // An insert's into, the block its markdown goes inside, reaches Dispatch as the caller wrote it,
  // and `doc-edit --help` names the key with its spelling and a reading inserted into an ask.
  test("dispatch doc-edit sends an insert's into as given, and its help names into", async () => {
    const op = {
      op: "insert",
      into: "block:a1",
      markdown: ":::reading{#r1}\nThe agent reads the answer as REST for every service.\n:::",
    };
    let sent: { ops?: unknown } | undefined;
    // Behind Dispatch's keyed layer: the edit's answer names its request's key back, as Dispatch's does.
    const fetchImpl = keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
      const request = new Request(input, init);
      const { pathname } = new URL(request.url);
      if (request.method === "POST" && pathname === "/api/v1/artifacts/doc-2/edits") {
        sent = await request.json();
        return Response.json({ applied: 1, version: { number: 4 }, token: "sha256:read" });
      }
      return fetch(request);
    }) as typeof fetch;
    const { code, stdout } = await run(
      ["doc-edit", "--issue", "DSP-2", "--ops-json", JSON.stringify([op])],
      omp,
      "",
      { fetchImpl }
    );
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Applied 1 ops (version 4)");
    expect(sent?.ops).toEqual([op]);

    const help = await run(["doc-edit", "--help"], omp);
    expect(help.code).toBe(0);
    expect(help.stdout).toContain(
      '\n        into (text): Insert inside this block, after its last child: "block:<id>" is the one form it takes.'
    );
    expect(help.stdout).toContain(
      '{"op":"insert","into":"block:a1","markdown":":::reading{#r1}\\nThe agent reads the answer as REST for every service.\\n:::"}'
    );
  });

  // Dispatch refuses a read-only token's write with READ_ONLY_TOKEN before anything runs. The
  // command prints that refusal as a line of its own, its code first and then Dispatch's message,
  // and exits 1, as for every write Dispatch refused. The credential is the read trade
  // DISPATCH_TOKEN_BROKER_READ asks for, over the DISPATCH_TOKEN the shell also holds.
  test("a write command under a read-only token prints Dispatch's READ_ONLY_TOKEN refusal and exits 1", async () => {
    const readToken = fixtureSecret("read");
    const trades: URLSearchParams[] = [];
    const broker = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        trades.push(new URLSearchParams(await request.text()));
        return Response.json({
          access_token: readToken,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
          expires_in: 600,
          scope: "read",
        });
      },
    });
    const projected = join(stateDir, "projected-token");
    writeFileSync(projected, `${fixtureSecret("proj")}\n`);
    const refusal =
      "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads: nothing ran";
    const sent: { method: string; path: string; authorization: string }[] = [];
    // The stand-in Dispatch: the test server answers every read, and every write is refused as
    // Dispatch refuses a read-only token's.
    const fetchImpl = (async (input: string | URL | Request, init?: RequestInit) => {
      const request = new Request(input, init);
      sent.push({
        method: request.method,
        path: new URL(request.url).pathname,
        authorization: request.headers.get("Authorization") ?? "",
      });
      if (request.method === "GET") return await fetch(request);
      return Response.json({ code: DISPATCH_READ_ONLY_TOKEN, error: refusal }, { status: 403 });
    }) as typeof fetch;
    let ran: { code: number; stdout: string };
    try {
      ran = await run(
        ["message", "--issue", "DSP-1", "--body", "hello"],
        {
          ...omp,
          DISPATCH_TOKEN_BROKER_READ: "1",
          AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
          AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
          AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
        },
        "",
        { fetchImpl }
      );
    } finally {
      forgetBrokerClients();
      broker.stop(true);
    }

    expect(ran.stdout.split("\n")).toContain(`${DISPATCH_READ_ONLY_TOKEN}: ${refusal}`);
    expect(ran.code).toBe(1);
    expect(trades.map((form) => form.get("scope"))).toEqual(["read"]);
    expect(sent.filter((one) => one.method !== "GET").map((one) => one.path)).toEqual([
      "/api/v1/issues/DSP-1/messages",
    ]);
    // Every request presented the read-only token, never the bearer the shell holds.
    expect(sent.map((one) => one.authorization)).toEqual(sent.map(() => `DPoP ${readToken}`));
  });
});

// `dispatch api`: one request of a route under /api/v1 (a GET here; its writes, its answers and
// the rest of its refusals are in dispatch-api.test.ts), with the session's own credential,
// Dispatch's JSON answer printed as `jq` reads it. Its own Dispatch records the Authorization each
// request carried, which the server above does not, and a broker of its own answers a pod's trade.
describe("dispatch api", () => {
  interface Asked {
    readonly method: string;
    readonly path: string;
    readonly authorization: string;
  }
  const asked: Asked[] = [];
  const issueAnswer = {
    key: "DSP-1",
    claim: { actor: { kind: "session", id: "ses-architect" }, at: "2026-11-18T05:00:00Z" },
  };
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const { pathname, search, searchParams } = new URL(request.url);
      asked.push({
        method: request.method,
        path: `${pathname}${search}`,
        authorization: request.headers.get("Authorization") ?? "",
      });
      if (pathname === "/api/v1/issues/DSP-1") {
        const answer = Response.json(issueAnswer);
        // A read at a cut names the cut and each field it left out, as Dispatch's read of an
        // issue at a cut does.
        if (searchParams.has("as_of")) {
          answer.headers.set(DISPATCH_AS_OF_HEADER, "2026-11-10T00:00:00.000000Z");
          answer.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, "/route_status,/design_gates");
        }
        return answer;
      }
      return Response.json(
        { code: "NOT_FOUND", error: `issue ${pathname.split("/")[4]} not found` },
        { status: 404 }
      );
    },
  });
  /** The session each trade asked the broker to write under, as its `session` form field. */
  const trades: string[] = [];
  /** The access token the broker answered each trade with, in the order of `trades`. */
  const accessTokens: string[] = [];
  const broker = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      trades.push(new URLSearchParams(await request.text()).get("session") ?? "no session");
      const accessToken = fixtureSecret("access");
      accessTokens.push(accessToken);
      return Response.json({
        access_token: accessToken,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        credential_id: "cred-1",
      });
    },
  });
  afterAll(() => {
    dispatch.stop(true);
    broker.stop(true);
  });
  beforeEach(() => {
    asked.length = 0;
    trades.length = 0;
    accessTokens.length = 0;
    forgetBrokerClients();
  });
  const session = { ...omp, DISPATCH_URL: `http://127.0.0.1:${dispatch.port}` };

  test("reads a route with the session's bearer and prints Dispatch's JSON", async () => {
    const { code, stdout } = await run(["api", "--path", "/api/v1/issues/DSP-1?events=0"], session);
    expect(code).toBe(0);
    expect(JSON.parse(stdout).claim.actor.id).toBe("ses-architect");
    expect(asked).toEqual([
      { method: "GET", path: "/api/v1/issues/DSP-1?events=0", authorization: `Bearer ${TOKEN}` },
    ]);
  });

  // An answer at a cut leaves fields out, and the JSON alone does not tell a field left out from
  // a field that does not exist. The command writes the Left out line that every read at a cut
  // prints to stderr, so stdout stays the JSON that jq reads.
  test("at a cut, prints the JSON alone and the Left out line on stderr", async () => {
    const { code, stdout, stderr } = await run(
      ["api", "--path", "/api/v1/issues/DSP-1?as_of=2026-11-10T00:00:00Z"],
      session
    );
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual(issueAnswer);
    expect(stderr).toBe(
      "Left out at 2026-11-10T00:00:00.000000Z: the route's state now, the design gates\n"
    );
  });

  test("an answer that names no cut adds no Left out line", async () => {
    const { code, stdout, stderr } = await run(["api", "--path", "/api/v1/issues/DSP-1"], session);
    expect(code).toBe(0);
    expect(JSON.parse(stdout)).toEqual(issueAnswer);
    expect(stderr).not.toContain("Left out at");
  });

  test("under DISPATCH_TOKEN_BROKER=1, reads a route with a broker token traded for this session", async () => {
    const projected = join(stateDir, "projected-token");
    writeFileSync(projected, "projected.service.account.token\n");
    // A pod launched under the setting: the bearer the environment still holds is never read.
    const { code, stdout } = await run(["api", "--path", "/api/v1/issues/DSP-1"], {
      ...session,
      DISPATCH_TOKEN_BROKER: "1",
      AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
    });
    expect(code).toBe(0);
    expect(JSON.parse(stdout).key).toBe("DSP-1");
    expect(trades).toEqual(["ses-1"]);
    expect(asked).toEqual([
      {
        method: "GET",
        path: "/api/v1/issues/DSP-1",
        authorization: `DPoP ${accessTokens[0]}`,
      },
    ]);
  });

  // Two paths dispatch-api.test.ts's refusals hold no row of: an encoded dot segment in mixed
  // case, and a backslash after /api/v1.
  test("refuses a path outside /api/v1, naming it, exit 2, and sends nothing", async () => {
    const outside = ["/api/v1/%2E%2e/healthz", "/api/v1/issues\\..\\..\\healthz"];
    for (const path of outside) {
      const { code, stdout } = await run(["api", "--path", path], session);
      expect(code, path).toBe(2);
      expect(stdout, path).toStartWith("dispatch api was not called: 1 problem\n");
      expect(stdout, path).toContain(`path ${JSON.stringify(path)} `);
    }
    expect(asked).toEqual([]);
  });
});

// Two refusals an agent meets as the exit status of a command and the words on its own stdout,
// which a call inside this process cannot make: the command is its own process in production,
// and `packages/dispatch/e2e/dispatch-cli.ts:6-8` spawns this same entry for that reason. The
// child's environment is written rather than inherited, as that module writes it:
// `DISPATCH_TOKEN_FILE` wins over `DISPATCH_TOKEN` in this command, and a Legion pane exports
// one, so an inherited environment would send another Dispatch's token - or point the command at
// another Dispatch entirely. `HOME` and `DISPATCH_STATE_DIR` are the row's own temporary
// directory, so the command reads no developer's `envoy.json`.
describe("the dispatch entry as its own process", () => {
  const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

  /** The entry (the source's `bin/dispatch.ts`, or a bundle of it) run as the shell runs it, under
   *  the same Bun as this test. */
  async function spawnDispatch(
    argv: readonly string[],
    script = entry
  ): Promise<{ code: number; stdout: string; stderr: string }> {
    const child = Bun.spawn([process.execPath, script, ...argv], {
      cwd: stateDir,
      env: {
        ...CHILD_BUN,
        PATH: process.env.PATH,
        HOME: stateDir,
        DISPATCH_STATE_DIR: stateDir,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-1",
        DISPATCH_URL: `http://127.0.0.1:${server.port}`,
        DISPATCH_TOKEN: TOKEN,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [stdout, stderr, code] = await settled(
      `the dispatch entry's exit and output for ${argv[0]}`,
      Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
    );
    return { code, stdout, stderr };
  }

  // Exit 2, not 1: an argument this CLI refuses before it calls Dispatch is a usage error, and 1
  // is any other failure, a write Dispatch refused among them (`skill://using-dispatch`, "Exit 2 is a
  // usage error").
  //
  // The row runs the entry as a child process, and bun's unwritten 5,000 ms per-test default is a
  // limit on that work rather than on a hang. Measured in a 2-CPU pod: 0.37 s idle; under 16 busy
  // loops (8 x nproc), 3.98 s at most over 23 whole-suite runs and 2.98 s with this file alone,
  // past half that default. A child that never exits fails the wait for it by name.
  test("exits 2 on a .jsonl name under --content-file, naming --path, and sends nothing", async () => {
    writeFileSync(join(stateDir, "rows.jsonl"), rows);

    const { code, stdout, stderr } = await spawnDispatch([
      "artifact",
      "--issue",
      "DSP-1",
      "--name",
      "rows.jsonl",
      "--content-file",
      "rows.jsonl",
    ]);

    expect({ code, stderr }, stdout).toEqual({ code: 2, stderr: "" });
    expect(stdout).toContain('"rows.jsonl" is not a Markdown name');
    expect(stdout).toContain("--path <file>");
    expect(requests).toEqual([]);
  });

  // The row's folder is the child's HOME, and the fixture's afterEach removes it: what the child
  // leaves there is all that removal reads.
  test("leaves no Bun cache in the row's folder, which is its HOME", async () => {
    const { code } = await spawnDispatch(["projects"]);
    expect({ code, cache: existsSync(join(stateDir, ".bun")) }).toEqual({ code: 0, cache: false });
  });

  // The row runs the entry as a child process twice over, once per command, and bun's unwritten
  // 5,000 ms per-test default is a limit on that work rather than on a hang: in a 2-CPU pod it
  // costs 0.70 s idle and 6.81 s at most over 23 whole-suite runs under 16 busy loops (8 x nproc).
  // A child that never exits fails the wait for it by name.
  test("exits nonzero on the server's block-cap refusal, printing it and nothing of its own", async () => {
    const refusal = printedBlockCapRefusal(1, DISPATCH_BLOCK_UNITS + 1);
    const body = "x".repeat(DISPATCH_BLOCK_UNITS + 1);

    for (const command of ["comment", "message"] as const) {
      const { code, stdout, stderr } = await spawnDispatch([
        command,
        "--issue",
        "DSP-1",
        "--body",
        body,
      ]);
      expect(code, `${command}: ${stdout}${stderr}`).not.toBe(0);
      expect(stdout.trim(), command).toBe(refusal);
    }
  });

  // A body holding an ask block is refused whatever its length (400 DECISION_BLOCK_IN_BODY), and
  // what the writer reads is the whole of the server's message, which says where the question
  // belongs. The refusal opens with the server's code, because `skill://using-dispatch` has every
  // agent branch on the code, and the server's message follows it unchanged. It runs the entry
  // twice over too, as the row above does.
  test("exits nonzero on the server's decision-block refusal, printing its code and its whole message", async () => {
    const refusal = `DECISION_BLOCK_IN_BODY: ${decisionBlockRefusal(2)}`;
    const body = 'The mirror is behind.\n\n:::ask{urgency="med"}\nWhich region first?\n:::';

    for (const command of ["comment", "message"] as const) {
      const { code, stdout, stderr } = await spawnDispatch([
        command,
        "--issue",
        "DSP-1",
        "--body",
        body,
      ]);
      expect(code, `${command}: ${stdout}${stderr}`).not.toBe(0);
      expect(stdout.trim(), command).toBe(refusal);
      expect(stdout, command).toContain(decisionBlockRefusal(2));
    }
  });

  test("run from source, it names itself as no release in every request's User-Agent", async () => {
    const { code, stdout } = await spawnDispatch(["message", "--issue", "DSP-1", "--body", "hi"]);

    expect(code, stdout).toBe(0);
    expect(userAgents.length).toBeGreaterThan(0);
    expect(new Set(userAgents)).toEqual(new Set([DISPATCH_COMMAND_SOURCE_USER_AGENT]));
  });

  // The bundle a host plugin ships, built as pi-envoy builds it (build-dispatch-cli.sh; claude-envoy
  // builds its own with Bun.build in its scripts/build.ts), under a manifest of its own: the name it
  // sends is the plugin's beside the bundle, never envoy-client's, which it was built from.
  // A record's dry run (`dispatch result --dry-run`) runs through a call of its own, so it is
  // checked beside the record's.
  test("a host plugin's bundle names the plugin and its release in every request's User-Agent", async () => {
    const plugin = makeDirectory();
    writeFileSync(
      join(plugin, "package.json"),
      JSON.stringify({ name: "@example/host-plugin", version: "9.8.7" })
    );
    const build = Bun.spawnSync([
      join(import.meta.dir, "..", "..", "scripts", "build-dispatch-cli.sh"),
      join(plugin, "dist"),
    ]);
    expect(build.exitCode, build.stderr.toString()).toBe(0);
    const bundle = join(plugin, "dist", "dispatch.js");

    for (const argv of [
      ["message", "--issue", "DSP-1", "--body", "hi"],
      [...RESULT_ARGV, "--dry-run"],
    ]) {
      userAgents.length = 0;
      const { code, stdout } = await spawnDispatch(argv, bundle);

      expect(code, `${argv[0]}: ${stdout}`).toBe(0);
      expect(userAgents.length, argv[0]).toBeGreaterThan(0);
      expect(new Set(userAgents), argv.join(" ")).toEqual(
        new Set(["dispatch/9.8.7 (@example/host-plugin)"])
      );
    }
  });
});

describe("dispatchCommandUserAgent", () => {
  test("a bundle whose manifest gives no name and version a header can carry names no release", () => {
    const bundle = (manifest: string | undefined): string => {
      const plugin = makeDirectory();
      if (manifest !== undefined) writeFileSync(join(plugin, "package.json"), manifest);
      return dispatchCommandUserAgent(pathToFileURL(join(plugin, "dist", "dispatch.js")).href);
    };

    expect(bundle(JSON.stringify({ name: "@example/host-plugin", version: "1.2.3" }))).toBe(
      "dispatch/1.2.3 (@example/host-plugin)"
    );
    for (const manifest of [
      undefined,
      "not json",
      JSON.stringify({ name: "@example/host-plugin" }),
      JSON.stringify({ name: "@example/host-plugin", version: "1.2.3\r\nX-Injected: 1" }),
      JSON.stringify({ name: "", version: "1.2.3" }),
    ]) {
      expect(bundle(manifest), String(manifest)).toBe(DISPATCH_COMMAND_SOURCE_USER_AGENT);
    }
  });
});

describe("the dispatch CLI's envoy.json", () => {
  /** No Dispatch in the environment: the command reads it from a file. */
  const fromFile = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };

  /** Writes an envoy.json naming the test server into `dir`, returning its path. */
  function serverConfig(dir: string): string {
    mkdirSync(dir, { recursive: true });
    const file = join(dir, "envoy.json");
    writeFileSync(
      file,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: `http://127.0.0.1:${server.port}`,
          token: TOKEN,
        },
      })
    );
    return file;
  }

  test("a checkout's askNudge section adds no CLI output or cliRefusals", async () => {
    const file = serverConfig(join(stateDir, "profile"));
    const checkout = join(stateDir, ".envoy", "envoy.json");
    mkdirSync(join(stateDir, ".envoy"), { recursive: true });
    for (const askNudge of [{ enabled: false }, { on: false }]) {
      writeFileSync(checkout, JSON.stringify({ askNudge }));
      for (const host of [
        omp,
        { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "ses-1" },
        { DISPATCH_HOST: "codex", CODEX_THREAD_ID: "ses-1" },
      ]) {
        const result = await run(["projects"], { ...fromFile, ...host, ENVOY_CONFIG_FILE: file });
        expect(result).toEqual({ code: 0, stdout: "CORE Core\nSMOKE684 Smoke\n", stderr: "" });
        expect(cliRefusals(`${result.stderr}${result.stdout}`)).toEqual([]);
      }
    }
    expect(requests).toEqual(
      Array.from({ length: 6 }, () => ({
        method: "GET",
        path: "/api/v1/projects",
        body: undefined,
      }))
    );
  });

  /** A directory whose envoy.json is not JSON, so a command that reads it exits 2. */
  function brokenConfigDirectory(): string {
    const dir = makeDirectory("broken");
    writeFileSync(join(dir, "envoy.json"), "{not json");
    return dir;
  }

  // Each plugin sets DISPATCH_HOST and ENVOY_CONFIG_FILE together in its session's shell: that pair
  // is the session's own hand-off, read over whatever harness variables the shell also inherited.
  test("with DISPATCH_HOST set, reads the file ENVOY_CONFIG_FILE names, whatever the harness variables name", async () => {
    const handed = serverConfig(join(stateDir, "handed"));
    // An omp session on the default profile started from a named profile's shell: omp leaves the
    // parent's OMP_PROFILE and PI_CODING_AGENT_DIR in its shell, and its plugin read the neutral file.
    const nestedDefault = await run(["projects"], {
      ...fromFile,
      OMP_PROFILE: "other",
      PI_CODING_AGENT_DIR: brokenConfigDirectory(),
      ENVOY_CONFIG_FILE: handed,
    });
    expect(nestedDefault.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
    expect(nestedDefault.code).toBe(0);
    // A named Claude Code profile whose shell's rc file exported another CLAUDE_CONFIG_DIR over
    // the profile's: the hook handed the profile's file.
    const namedClaude = await run(["projects"], {
      ...fromFile,
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "ses-1",
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
      ENVOY_CONFIG_FILE: handed,
    });
    expect(namedClaude.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
  });

  test("with DISPATCH_HOST set and no ENVOY_CONFIG_FILE, each host takes its own harness's directory and no other's, else the neutral file", async () => {
    const claude = { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "ses-1" };
    const profile = join(stateDir, "profile");
    serverConfig(profile);
    const ompRun = await run(["projects"], {
      ...fromFile,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: profile,
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
    });
    expect(ompRun.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");

    const claudeDirectory = join(stateDir, "claude-own");
    serverConfig(claudeDirectory);
    const claudeRun = await run(["projects"], {
      ...fromFile,
      ...claude,
      CLAUDE_CONFIG_DIR: claudeDirectory,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: brokenConfigDirectory(),
    });
    expect(claudeRun.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
    // An empty ENVOY_CONFIG_FILE is no hand-off: the host's own rule, not an inherited profile's.
    const emptyHanded = await run(["projects"], {
      ...fromFile,
      ...claude,
      CLAUDE_CONFIG_DIR: claudeDirectory,
      ENVOY_CONFIG_FILE: "",
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: brokenConfigDirectory(),
    });
    expect(emptyHanded.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");

    serverConfig(join(stateDir, ".config", "legion"));
    const neutral = await run(["projects"], {
      ...fromFile,
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
    });
    expect(neutral.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
  });

  // An omp session started from a Claude Code Bash inherits CLAUDE_CODE_CHILD_SESSION=1, and its
  // plugin sets DISPATCH_HOST=omp: the command acts as the omp session on omp's file.
  test("DISPATCH_HOST wins over CLAUDE_CODE_CHILD_SESSION=1", async () => {
    const profile = join(stateDir, "profile");
    serverConfig(profile);
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      ...fromFile,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: profile,
      CLAUDE_CODE_CHILD_SESSION: "1",
      CLAUDE_CODE_SESSION_ID: "claude-ses",
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
    });
    expect(stdout).not.toStartWith("dispatch: ");
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "ses-1" } });
  });

  // Claude Code sets CLAUDE_CODE_CHILD_SESSION=1 in every Bash it runs, and a subagent's Bash can
  // get none of what the bridge's SessionStart hook writes: no DISPATCH_HOST, and whatever
  // ENVOY_CONFIG_FILE an outer omp session exported.
  test("a Claude Code shell with no DISPATCH_HOST is host claude, reading CLAUDE_CONFIG_DIR's file ahead of an inherited ENVOY_CONFIG_FILE", async () => {
    const claude = join(stateDir, "claude");
    serverConfig(claude);
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      DISPATCH_URL: undefined,
      DISPATCH_TOKEN: undefined,
      CLAUDE_CODE_CHILD_SESSION: "1",
      CLAUDE_CODE_SESSION_ID: "subagent-1",
      CLAUDE_CONFIG_DIR: claude,
      ENVOY_CONFIG_FILE: join(brokenConfigDirectory(), "envoy.json"),
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: brokenConfigDirectory(),
    });
    expect(stdout).not.toStartWith("dispatch: ");
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "subagent-1" } });
  });

  // Codex sets CODEX_THREAD_ID in every shell command it runs and lets no plugin export a variable
  // into those shells, so a Codex shell with no DISPATCH_HOST is host codex, acting as that thread.
  test("a Codex shell with no DISPATCH_HOST is host codex, acting as CODEX_THREAD_ID", async () => {
    serverConfig(join(stateDir, ".config", "legion"));
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      ...fromFile,
      DISPATCH_HOST: undefined,
      DISPATCH_SESSION_ID: undefined,
      CODEX_THREAD_ID: "codex-thread-1",
    });
    expect(stdout).not.toStartWith("dispatch: ");
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "codex-thread-1" } });
  });

  // A Codex session started from a Claude Code Bash inherits DISPATCH_HOST=claude,
  // CLAUDE_CODE_CHILD_SESSION=1 and the Claude session's id; the Codex plugin's shim sets
  // DISPATCH_HOST=codex, so the command acts as the Codex thread and never as the Claude session.
  test("DISPATCH_HOST=codex acts as CODEX_THREAD_ID over an inherited Claude Code session, reading no CODEX_HOME file", async () => {
    serverConfig(join(stateDir, ".config", "legion"));
    const codexHome = brokenConfigDirectory();
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      ...fromFile,
      DISPATCH_HOST: "codex",
      DISPATCH_SESSION_ID: undefined,
      CLAUDE_CODE_CHILD_SESSION: "1",
      CLAUDE_CODE_SESSION_ID: "claude-ses",
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
      CODEX_HOME: codexHome,
      CODEX_THREAD_ID: "codex-thread-2",
    });
    expect(stdout).not.toStartWith("dispatch: ");
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "codex-thread-2" } });
  });

  // A Codex session started from a Claude Code shell inherits that shell's DISPATCH_HOST=claude,
  // CLAUDE_CODE_CHILD_SESSION=1 and Claude session id, and a Claude Code session started from a
  // Codex shell inherits CODEX_THREAD_ID: the nearer of the two processes decides.
  test("a shell carrying both hosts' variables acts as the nearer of codex and claude", async () => {
    serverConfig(join(stateDir, ".config", "legion"));
    const both = {
      ...fromFile,
      DISPATCH_HOST: "claude",
      DISPATCH_SESSION_ID: undefined,
      CLAUDE_CODE_CHILD_SESSION: "1",
      CLAUDE_CODE_SESSION_ID: "claude-ses",
      CODEX_THREAD_ID: "codex-thread-3",
    };
    const argv = ["message", "--issue", "DSP-1", "--body", "hello"];
    const underCodex = await run(argv, both, "", { nearestAncestorNamed: () => "codex" });
    expect(underCodex.code).toBe(0);
    const underClaude = await run(argv, both, "", { nearestAncestorNamed: () => "claude" });
    expect(underClaude.code).toBe(0);
    const unknown = await run(argv, both, "", { nearestAncestorNamed: () => undefined });
    expect(unknown.code).toBe(0);
    const actors = requests
      .filter((request) => request.path === "/api/v1/issues/DSP-1/messages")
      .map((request) => (request.body as { actor: { id: string } }).actor.id);
    expect(actors).toEqual(["codex-thread-3", "claude-ses", "claude-ses"]);
  });

  test("a Codex shell started from an Oh My Pi shell acts as the nearer of codex and omp", async () => {
    serverConfig(join(stateDir, ".config", "legion"));
    const both = { ...fromFile, CODEX_THREAD_ID: "codex-thread-4" };
    const argv = ["message", "--issue", "DSP-1", "--body", "hello"];
    expect((await run(argv, both, "", { nearestAncestorNamed: () => "codex" })).code).toBe(0);
    expect((await run(argv, both, "", { nearestAncestorNamed: () => "omp" })).code).toBe(0);
    const actors = requests
      .filter((request) => request.path === "/api/v1/issues/DSP-1/messages")
      .map((request) => (request.body as { actor: { id: string } }).actor.id);
    expect(actors).toEqual(["codex-thread-4", "ses-1"]);
  });

  test("DISPATCH_HOST=codex with no CODEX_THREAD_ID refuses naming it, sending nothing", async () => {
    const { code, stdout } = await run(["projects"], {
      ...fromFile,
      DISPATCH_HOST: "codex",
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect(stdout).toStartWith("dispatch: CODEX_THREAD_ID is not set");
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("with neither DISPATCH_HOST nor CLAUDE_CODE_CHILD_SESSION=1 it refuses naming DISPATCH_HOST, whatever else Claude Code left", async () => {
    const claude = join(stateDir, "claude");
    serverConfig(claude);
    for (const child of [{}, { CLAUDE_CODE_CHILD_SESSION: "0" }]) {
      const { code, stdout } = await run(["projects"], {
        DISPATCH_URL: undefined,
        DISPATCH_TOKEN: undefined,
        CLAUDE_CODE_SESSION_ID: "subagent-1",
        CLAUDE_CONFIG_DIR: claude,
        ...child,
      });
      expect(stdout).toStartWith("dispatch: DISPATCH_HOST is not set.");
      // An agent in a Python cell reads this first.
      expect(stdout).toContain("From an agent's session, send the command as a bash call.");
      expect(stdout).toContain("set DISPATCH_SESSION_ID to the id of your own session");
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  test("a file location that cannot be worked out is refused naming it, exit 2, sending nothing", async () => {
    for (const [variables, refusal] of [
      [{ XDG_CONFIG_HOME: "rel" }, "XDG_CONFIG_HOME is rel"],
      [{ ENVOY_CONFIG_FILE: "envoy.json" }, "ENVOY_CONFIG_FILE is envoy.json"],
    ] as const) {
      const { code, stdout } = await run(["projects"], { ...fromFile, ...variables });
      expect(stdout).toBe(`dispatch: ${refusal}, which is not an absolute path\n`);
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  test("a missing file prints the notice and exits 2, sending nothing", async () => {
    const { code, stdout } = await run(["projects"], fromFile);
    expect(stdout).toBe(
      `dispatch: no envoy.json at ${join(stateDir, ".config", "legion", "envoy.json")}: Dispatch is off\n`
    );
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("a missing neutral file beside the OpenCode-era file names the move and exits 2, running and sending nothing", async () => {
    const marker = join(stateDir, "old-token-ran");
    const old = join(stateDir, ".config", "opencode", "envoy.json");
    mkdirSync(join(stateDir, ".config", "opencode"), { recursive: true });
    writeFileSync(
      old,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: `http://127.0.0.1:${server.port}`,
          token: `!touch ${shellQuote(marker)}; echo old-token`,
        },
      })
    );

    const { code, stdout } = await run(["projects"], fromFile);

    expect(stdout).toBe(
      `dispatch: no envoy.json at ${join(stateDir, ".config", "legion", "envoy.json")}: Dispatch is off; ${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/\n`
    );
    expect(code).toBe(2);
    expect(existsSync(marker)).toBe(false);
    expect(requests).toEqual([]);
  });

  test("a checkout's .opencode/envoy.json is named on every spec command's call, and its server is never used", async () => {
    serverConfig(join(stateDir, ".config", "legion"));
    const old = join(stateDir, ".opencode", "envoy.json");
    mkdirSync(join(stateDir, ".opencode"), { recursive: true });
    writeFileSync(
      old,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: "http://127.0.0.1:1", token: fixtureSecret("file") },
      })
    );

    const { code, stdout } = await run(["projects"], fromFile);

    expect(stdout).toBe(
      `dispatch: warning: ${old} is not read: mkdir -p ${join(stateDir, ".envoy")} && mv ${old} ${join(stateDir, ".envoy", "envoy.json")}\nCORE Core\nSMOKE684 Smoke\n`
    );
    expect(code).toBe(0);
  });

  test("a profile's missing file tells dispatch where the old file belongs without running its token", async () => {
    const profile = join(stateDir, "profile");
    mkdirSync(profile);
    const marker = join(stateDir, "old-token-ran");
    const old = join(stateDir, ".config", "opencode", "envoy.json");
    mkdirSync(join(stateDir, ".config", "opencode"), { recursive: true });
    writeFileSync(
      old,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: `http://127.0.0.1:${server.port}`,
          token: `!touch ${shellQuote(marker)}; echo old-token`,
        },
      })
    );

    const { code, stdout } = await run(["projects"], {
      ...fromFile,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: profile,
    });

    const chosen = join(profile, "envoy.json");
    expect(stdout).toBe(
      `dispatch: no envoy.json at ${chosen}: Dispatch is off; ${old} is not read for this profile; copy or link it to ${chosen}, or write that file\n`
    );
    expect(code).toBe(2);
    expect(existsSync(marker)).toBe(false);
    expect(requests).toEqual([]);
  });

  test("a file that turns Dispatch off says so and exits 2, sending nothing", async () => {
    const dir = join(stateDir, "off");
    mkdirSync(dir, { recursive: true });
    const file = join(dir, "envoy.json");
    writeFileSync(file, JSON.stringify({ dispatch: { enabled: false } }));
    const { code, stdout } = await run(["projects"], { ...fromFile, ENVOY_CONFIG_FILE: file });
    expect(stdout).toBe(`dispatch: ${file} sets dispatch.enabled to false: Dispatch is off\n`);
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("a file that names no Dispatch server, and no DISPATCH_URL, names the file and exits 2, sending nothing", async () => {
    const dir = join(stateDir, "envoy-only");
    mkdirSync(dir, { recursive: true });
    const file = join(dir, "envoy.json");
    for (const contents of [
      { envoy: { enabled: true, natsUrls: ["nats://nats.internal.example:4222"] } },
      { dispatch: { token: fixtureSecret("file") } },
    ]) {
      writeFileSync(file, JSON.stringify(contents));
      const { code, stdout } = await run(["projects"], { ...fromFile, ENVOY_CONFIG_FILE: file });
      expect(stdout).toBe(
        `dispatch: ${file} names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off\n`
      );
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  // A Legion pod has no envoy.json: its Dispatch is DISPATCH_URL with DISPATCH_TOKEN_FILE, which
  // the session's one long-lived shell keeps until a command unsets or empties DISPATCH_URL.
  test("DISPATCH_TOKEN_FILE with no DISPATCH_URL says the shell lost it, not that envoy.json is missing, and exits 2, sending nothing", async () => {
    const tokenFile = join(stateDir, "DISPATCH_TOKEN");
    writeFileSync(tokenFile, `${TOKEN}\n`);
    const chosen = join(stateDir, "profile", "envoy.json");
    for (const variables of [
      { DISPATCH_TOKEN_FILE: tokenFile },
      { DISPATCH_TOKEN_FILE: tokenFile, DISPATCH_URL: "" },
    ]) {
      const { code, stdout } = await run(["whoami"], {
        ...fromFile,
        ENVOY_CONFIG_FILE: chosen,
        ...variables,
      });
      expect(stdout).toBe(
        "dispatch: DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is for\n"
      );
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });
});

describe("the dispatch CLI's subscription note", () => {
  const note =
    "(not subscribed to DSP-1; envoy_subscribe notifications.dispatch.issue.DSP.DSP-1.> for every event on it)";
  const withListener = { ...omp, ENVOY_URL: `http://127.0.0.1:${server.port}` };
  const post = () => run(["message", "--issue", "DSP-1", "--body", "hello"], withListener);
  const listed = (topics: readonly string[]) => () =>
    Response.json({ session_id: "ses-1", machine_id: "m", dir: "/", topics });

  test("a write names its issue only when the listener says none of the session's topics covers it", async () => {
    for (const [label, answer, noted] of [
      ["its own topic alone", listed(["notifications.agent.ses-1"]), true],
      [
        "the issue",
        listed(["notifications.agent.ses-1", "notifications.dispatch.issue.DSP.DSP-1.>"]),
        false,
      ],
      ["every Dispatch event", listed(["notifications.dispatch.>"]), false],
      // The listener holds no record of the session: it is subscribed to nothing.
      ["no record", () => Response.json({ error: "not found" }, { status: 404 }), true],
      // The listener cannot answer: the write says nothing about subscriptions.
      ["a listener error", () => Response.json({ error: "down" }, { status: 500 }), false],
    ] as const) {
      interests = answer;
      requests.length = 0;
      const { code, stdout } = await post();
      expect(code).toBe(0);
      expect([label, stdout.includes(note), stdout.includes("not subscribed")]).toEqual([
        label,
        noted,
        noted,
      ]);
      expect(requests.some((request) => request.path === "/v1/interests/ses-1")).toBe(true);
    }
  });

  test("with Envoy off, a write says nothing about subscriptions and asks no listener", async () => {
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "hello"], omp);
    expect(code).toBe(0);
    expect(stdout).not.toContain("not subscribed");
    expect(requests.some((request) => request.path.startsWith("/v1/interests/"))).toBe(false);
  });

  test("an ask names the subscribe line, in its result and its follow notice, only when no subscription covers the issue, reading the listener once", async () => {
    const ask = ["ask", "--issue", "DSP-1", "--question", "Which way?", "--option", "A"];
    const line =
      "For every event on DSP-1: envoy_subscribe notifications.dispatch.issue.DSP.DSP-1.>";
    for (const [label, answer, named] of [
      ["its own topic alone", listed(["notifications.agent.ses-1"]), true],
      ["the issue", listed(["notifications.dispatch.issue.DSP.DSP-1.>"]), false],
      ["a listener error", () => Response.json({ error: "down" }, { status: 500 }), false],
    ] as const) {
      interests = answer;
      requests.length = 0;
      stateDir = makeDirectory();
      nextProcess("ses-1");
      const { code, stdout } = await run(ask, withListener);
      expect(code).toBe(0);
      expect(stdout).toContain("Following ask ask-a");
      // Both the result's line and the notice's, or neither.
      expect([label, stdout.split(line).length - 1]).toEqual([label, named ? 2 : 0]);
      // One read, shared by the result and the notice, and no retry after a 5xx.
      expect(requests.filter((request) => request.path === "/v1/interests/ses-1")).toHaveLength(1);
    }
  });

  test("a listener read that throws leaves the landed write reported as written", async () => {
    // The listener's fetch throws a value no transport wraps: the read is the only thing it breaks.
    const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).includes("/v1/interests/")) throw "listener exploded";
      return fetch(input, init);
    }) as typeof fetch;
    let stdout = "";
    const code = await runDispatchCli(
      ["message", "--issue", "DSP-1", "--body", "hello"],
      environment(withListener),
      {
        stdout: (text) => {
          stdout += text;
        },
        stderr: () => {},
        readText: () => "",
        cwd: stateDir,
        fetchImpl,
      }
    );
    expect(code).toBe(0);
    expect(stdout).toStartWith("Posted message message-1");
    expect(stdout).not.toContain("not subscribed");
    expect(requests.some((request) => request.path === "/api/v1/issues/DSP-1/messages")).toBe(true);
  });

  // A write that landed before its answer was lost (409 KEY_COMMITTED, naming its key back as the
  // keyed layer does) is done: the call succeeds, and its one line says the write was made and to
  // read it back, since there is nothing to print.
  test("a write answered KEY_COMMITTED exits 0 with one line saying to read it back", async () => {
    const fetchImpl = keyedLayer(
      async (input: RequestInfo | URL, init?: RequestInit) =>
        String(input).endsWith("/api/v1/issues/DSP-1/messages")
          ? Response.json(
              { code: "KEY_COMMITTED", error: "the write landed and its answer was lost" },
              { status: 409 }
            )
          : fetch(input, init),
      { judged: (response) => response.ok || response.status === 409 }
    ) as typeof fetch;
    let stdout = "";
    const code = await runDispatchCli(
      ["message", "--issue", "DSP-1", "--body", "hello"],
      environment(withListener),
      {
        stdout: (text) => {
          stdout += text;
        },
        stderr: () => {},
        readText: () => "",
        cwd: stateDir,
        fetchImpl,
      }
    );

    expect(code).toBe(0);
    expect(stdout.trim().split("\n")).toEqual([
      expect.stringMatching(
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v1\/issues\/DSP-1\/messages was made, but its answer was lost on the way back \(KEY_COMMITTED\), so this command cannot print what it made: read it back with `dispatch read`, or with the matching list for something it created\.$/
      ),
    ]);
  });

  // A replayed 2xx reading ANSWER_NOT_KEPT says Dispatch gives no copy of the first answer. The
  // issue create wrote, so it is the create's landing, which exits 0 and says to read it back; the
  // related-item check wrote nothing, so the command asks it under a second key, and when that is
  // answered the same way it exits 1 saying the call wrote nothing and to run it again.
  test("an answer Dispatch kept no copy of is a landing for a write, and for a call that writes nothing a line to run it again", async () => {
    const notKept = (status: number) =>
      Response.json(
        { code: "ANSWER_NOT_KEPT", error: "Dispatch kept no copy of this answer" },
        { status, headers: { "Idempotency-Replayed": "?1" } }
      );
    const checkKeys: (string | null)[] = [];
    // Behind Dispatch's keyed layer: each replay names its request's key back, as Dispatch's do.
    const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      const { pathname } = new URL(request.url);
      if (request.method === "POST" && pathname === "/api/v1/issues") return notKept(201);
      if (request.method === "POST" && pathname === "/api/v1/projects/DSP/related") {
        checkKeys.push(request.headers.get(IDEMPOTENCY_KEY_HEADER));
        return notKept(200);
      }
      return fetch(request);
    }) as typeof fetch;

    const created = await run(
      ["issue", "--project", "DSP", "--title", "Retry webhook deliveries"],
      withListener,
      "",
      { fetchImpl }
    );
    expect(created.code).toBe(0);
    expect(created.stdout.trim().split("\n")).toEqual([
      expect.stringMatching(
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v1\/issues was made, but Dispatch gives no copy of its answer, which was too large to keep or holds a comment or a message that was deleted, or a document version name a delete replaced \(ANSWER_NOT_KEPT\), so this command cannot print what it made: read it back with `dispatch read`, or with the matching list for something it created\.$/
      ),
    ]);

    const checked = await run(
      ["related", "--project", "DSP", "--title", "Retry webhook deliveries"],
      withListener,
      "",
      { fetchImpl }
    );
    expect(checked.code).toBe(1);
    expect(checked.stdout.trim().split("\n")).toEqual([
      expect.stringMatching(
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v1\/projects\/DSP\/related wrote nothing, and Dispatch kept no copy of its answer \(ANSWER_NOT_KEPT\), so this command has no answer to print: run it again, which asks under a new key\.$/
      ),
    ]);
    expect(checkKeys).toHaveLength(2);
    expect(new Set(checkKeys).size).toBe(2);
  });

  // `skill://using-dispatch` promises exit 1 for a refusal, and a create the near-copy gate stops made
  // nothing: a caller that reads the status must not be told an issue was filed.
  test("a create the near-copy gate refuses exits 1, and a create it lets through exits 0", async () => {
    const candidates = [
      {
        key: "DSP-9",
        title: "Nightly export retries for ever",
        status: "in_progress",
        snippet: "<mark>Nightly</mark> export",
        shared_terms: 4,
        href: "/issues/DSP-9",
      },
    ];
    // Behind Dispatch's keyed layer: the create's 201 names the write's key back.
    const creating = (refuse: boolean) =>
      keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
        const { pathname } = new URL(String(input));
        if (pathname === "/api/v1/projects/DSP/architecture-sources") {
          return Response.json({ sources: [] });
        }
        if (pathname === "/api/v1/issues" && init?.method === "POST") {
          return refuse
            ? Response.json(
                { code: "POSSIBLE_DUPLICATE", error: "possible duplicate of DSP-9", candidates },
                { status: 409 }
              )
            : Response.json(
                {
                  key: "DSP-10",
                  title: "Nightly export retries for ever",
                  project: "DSP",
                  components: { mode: "inherit", ids: [], unknown: [], reason: null },
                },
                { status: 201 }
              );
        }
        return fetch(input, init);
      }) as typeof fetch;
    const create = ["issue", "--project", "DSP", "--title", "Nightly export retries for ever"];

    const refused = await run(create, omp, "", { fetchImpl: creating(true) });
    expect(refused.code).toBe(1);
    expect(refused.stdout).toContain(
      'Not created: "Nightly export retries for ever" is a near copy of an open issue.'
    );
    expect(refused.stdout).toContain("DSP-9 [in_progress] Nightly export retries for ever");

    const made = await run(create, omp, "", { fetchImpl: creating(false) });
    expect(made.code).toBe(0);
    expect(made.stdout).toContain("Created DSP-10");
  });

  test("a read asks no listener", async () => {
    interests = listed([]);
    const { code } = await run(["projects"], withListener);
    expect(code).toBe(0);
    expect(requests.some((request) => request.path.startsWith("/v1/interests/"))).toBe(false);
  });
});

// A reader of a transcript, the skill-scenario scorer among them, finds a refusal the CLI printed
// even when a pipe hid its exit, and reads the CLI's other `dispatch: ` lines as no refusal.
describe("cliRefusals", () => {
  const fromFile = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
  /** The one refusal `stdout` holds: its first line, and the command it names. */
  const refusal = (stdout: string, command: string | null) => {
    const end = stdout.indexOf("\n");
    return [{ line: end === -1 ? stdout : stdout.slice(0, end), command }];
  };
  /** Where a printed warning's physical line ends: CRLF, or one of LF, CR, U+2028 and U+2029. */
  const lineBoundary = /\r\n|[\n\r\u2028\u2029]/;

  /** readEnvoyConfig's deviceOf for the notice tests: each directory that exists is on device 1,
   *  and `oldDirectory` on device 2 when `across` is set, so its notice is the cross-filesystem
   *  one. */
  function devices(oldDirectory: string, across: boolean): DeviceOf {
    return async (directory) => {
      if (!existsSync(directory)) return undefined;
      return across && directory === oldDirectory ? 2 : 1;
    };
  }

  test("an argument check's refusal names its command, in the call and in its dry run (exit 2)", async () => {
    for (const argv of [
      ["message", "--issue", "DSP-1", "--isue", "X"],
      ["issue-update", "--status", "done"],
      ["issue-update", "--status", "done", "--dry-run"],
    ]) {
      const { code, stdout } = await run(argv, omp);
      expect(code, argv.join(" ")).toBe(2);
      expect(cliRefusals(stdout), argv.join(" ")).toEqual(refusal(stdout, argv[0] ?? ""));
    }
    expect(requests).toEqual([]);
  });

  test("each usage refusal is a refusal of no command (exit 2)", async () => {
    const off = join(stateDir, "off.json");
    writeFileSync(off, JSON.stringify({ dispatch: { enabled: false } }));
    const cases: [string, readonly string[], Record<string, string | undefined>][] = [
      ["unknown command", ["frobnicate"], omp],
      ["no host", ["projects"], { DISPATCH_SESSION_ID: "ses-1" }],
      ["another host", ["projects"], { DISPATCH_HOST: "vim", DISPATCH_SESSION_ID: "ses-1" }],
      ["no omp session", ["projects"], { DISPATCH_HOST: "omp" }],
      ["no Claude Code session", ["projects"], { DISPATCH_HOST: "claude" }],
      ["a session id of two segments", ["projects"], { ...omp, DISPATCH_SESSION_ID: "a/b" }],
      ["a relative ENVOY_CONFIG_FILE", ["projects"], { ...fromFile, ENVOY_CONFIG_FILE: "e.json" }],
      ["a relative XDG_CONFIG_HOME", ["projects"], { ...fromFile, XDG_CONFIG_HOME: "rel" }],
      ["no envoy.json", ["projects"], fromFile],
      ["a file that turns Dispatch off", ["projects"], { ...fromFile, ENVOY_CONFIG_FILE: off }],
      ["DISPATCH_URL with no token", ["projects"], { ...omp, DISPATCH_TOKEN: undefined }],
    ];
    for (const [name, argv, env] of cases) {
      const { code, stdout } = await run(argv, env);
      expect(code, name).toBe(2);
      expect(stdout, name).toStartWith("dispatch: ");
      expect(cliRefusals(stdout), name).toEqual(refusal(stdout, null));
    }
    expect(requests).toEqual([]);
  });

  // A usage refusal can end with the OpenCode-era user file's notice, `<file> is not read: mkdir -p
  // …`, after its own reason: it is still one refusal, for a missing chosen file and for
  // DISPATCH_TOKEN_FILE set with no DISPATCH_URL alike.
  test("a usage refusal that ends with the OpenCode-era file's notice is still a refusal (exit 2)", async () => {
    const old = join(stateDir, ".config", "opencode", "envoy.json");
    mkdirSync(join(stateDir, ".config", "opencode"), { recursive: true });
    writeFileSync(old, JSON.stringify({ dispatch: { enabled: true } }));
    const tokenFile = join(stateDir, "token");
    writeFileSync(tokenFile, "t\n");
    const cases: [string, Record<string, string | undefined>][] = [
      ["no envoy.json", fromFile],
      ["DISPATCH_TOKEN_FILE with no DISPATCH_URL", { ...fromFile, DISPATCH_TOKEN_FILE: tokenFile }],
    ];
    for (const [name, env] of cases) {
      const { code, stdout } = await run(["projects"], env);
      expect(code, name).toBe(2);
      expect(stdout, name).toContain(`; ${old} is not read: mkdir -p `);
      expect(cliRefusals(stdout), name).toEqual(refusal(stdout, null));
    }
    expect(requests).toEqual([]);
  });

  // The whole line is pinned, not its `dispatch: ` prefix: `opencode` was an accepted host until
  // it was removed, so the refusal naming it, and naming omp, claude and codex as the ones accepted, is the
  // user-visible behaviour that removal produces. A prefix-only assertion passes again the moment
  // the host comes back, or the message stops naming the hosts it accepts.
  test("a host the command does not accept is refused by name, with the three it accepts", async () => {
    const { code, stdout } = await run(["projects"], {
      DISPATCH_HOST: "opencode",
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect(code).toBe(2);
    expect(stdout).toBe('dispatch: DISPATCH_HOST is "opencode", not omp, claude or codex.\n');
    expect(requests).toEqual([]);
  });

  test("a session state the CLI cannot read is a refusal (exit 2)", async () => {
    const corrupt = join(stateDir, "sessions", "ses-1");
    mkdirSync(corrupt, { recursive: true });
    writeFileSync(join(corrupt, "state.json"), "{not json");
    const unreadable = await run(["projects"], omp);
    expect(unreadable.code).toBe(2);
    expect(cliRefusals(unreadable.stdout)).toEqual(refusal(unreadable.stdout, null));

    stateDir = makeDirectory();
    writeFileSync(join(stateDir, "sessions"), "a file where the directory goes");
    const unlisted = await run(["projects"], omp);
    expect(unlisted.code).toBe(2);
    expect(unlisted.stdout).toStartWith("dispatch: ENOTDIR: ");
    expect(cliRefusals(unlisted.stdout)).toEqual(refusal(unlisted.stdout, null));
    expect(requests).toEqual([]);
  });

  test("a warning, the note that the state was not written, and a moved file's notice refuse nothing", async () => {
    const warned = await run(["read", "--issue", "DSP-3"], omp);
    expect(warned.code).toBe(0);
    expect(warned.stderr).toStartWith("dispatch: warning: ");
    expect(cliRefusals(`${warned.stderr}${warned.stdout}`)).toEqual([]);

    stateDir = makeDirectory();
    mkdirSync(join(stateDir, "sessions", "ses-1", "results.jsonl"), { recursive: true });
    const unrecorded = await run(["message", "--issue", "DSP-1", "--body", "x"], omp);
    expect(unrecorded.code).toBe(0);
    expect(unrecorded.stdout).toContain("\ndispatch: Dispatch took the call, but this session's");
    expect(cliRefusals(unrecorded.stdout)).toEqual([]);

    stateDir = makeDirectory();
    mkdirSync(join(stateDir, ".config", "legion"), { recursive: true });
    writeFileSync(
      join(stateDir, ".config", "legion", "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${server.port}`, token: "t" },
      })
    );
    mkdirSync(join(stateDir, ".opencode"), { recursive: true });
    writeFileSync(join(stateDir, ".opencode", "envoy.json"), "{}");
    const moved = await run(["projects"], fromFile);
    expect(moved.code).toBe(0);
    expect(moved.stdout).toStartWith("dispatch: ");
    expect(cliRefusals(moved.stdout)).toEqual([]);
  });

  test("checkout warnings keep their category for every physical line boundary", async () => {
    for (const [name, separator] of [
      ["LF", "\n"],
      ["CR", "\r"],
      ["CRLF", "\r\n"],
      ["U+2028", "\u2028"],
      ["U+2029", "\u2029"],
    ] as const) {
      const root = makeDirectory();
      const home = join(root, "home");
      const chosen = join(home, ".config", "legion", "envoy.json");
      mkdirSync(dirname(chosen), { recursive: true });
      writeFileSync(
        chosen,
        JSON.stringify({
          dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${server.port}`, token: TOKEN },
        })
      );
      stateDir = join(
        root,
        `a${separator}dispatch: refused${separator}dispatch projects was not called: 1 problem`
      );
      const old = join(stateDir, ".opencode", "envoy.json");
      mkdirSync(dirname(old), { recursive: true });
      writeFileSync(old, "{}");
      const config = await readEnvoyConfig(chosen, { HOME: home }, { cwd: stateDir });
      if (config.kind !== "read") throw new Error(config.error);
      expect(config.warnings, name).toHaveLength(1);

      requests.length = 0;
      const moved = await run(["projects"], { ...fromFile, HOME: home });
      expect(moved.code, name).toBe(0);
      expect(moved.stderr, name).toBe("");
      const projects = "CORE Core\nSMOKE684 Smoke\n";
      expect(moved.stdout, name).toEndWith(projects);
      const warning = moved.stdout.slice(0, -projects.length);
      expect(warning, name).toEndWith("\n");
      const physicalLines = warning.slice(0, -1).split(lineBoundary);
      expect(physicalLines.length, name).toBeGreaterThan(1);
      for (const line of physicalLines) {
        expect(line, name).toStartWith("dispatch: warning: ");
      }
      expect(warning, name).toContain(`${separator}dispatch: warning: dispatch: refused`);
      expect(warning, name).toContain(
        `${separator}dispatch: warning: dispatch projects was not called: 1 problem`
      );
      const restored = warning
        .slice(0, -1)
        .replace(new RegExp(`(^|${lineBoundary.source})dispatch: warning: `, "g"), "$1");
      expect(config.warnings, name).toEqual([restored]);
      expect(cliRefusals(moved.stdout), name).toEqual([]);
      for (const line of moved.stdout.split("\n")) {
        expect(cliRefusals(line), `${name}: ${JSON.stringify(line)}`).toEqual([]);
      }

      const missing = join(home, "missing.json");
      const refused = await run(["projects"], {
        ...fromFile,
        HOME: home,
        ENVOY_CONFIG_FILE: missing,
      });
      expect(refused.code, name).toBe(2);
      expect(refused.stderr, name).toBe("");
      expect(refused.stdout, name).toStartWith(warning);
      const genuine = refused.stdout.slice(warning.length);
      expect(genuine, name).toBe(`dispatch: no envoy.json at ${missing}: Dispatch is off\n`);
      for (const line of genuine.split(lineBoundary)) {
        expect(line, name).not.toStartWith("dispatch: warning: ");
      }
      expect(cliRefusals(refused.stdout), name).toEqual(refusal(genuine, null));
      expect(cliRefusals(`${genuine}${warning}`), name).toEqual(refusal(genuine, null));
      expect(requests, name).toEqual([
        { method: "GET", path: "/api/v1/projects", body: undefined },
      ]);
    }
  });

  test("remote-checking dry runs categorize checkout warnings without categorizing refusals", async () => {
    const chosen = join(stateDir, ".config", "legion", "envoy.json");
    mkdirSync(dirname(chosen), { recursive: true });
    writeFileSync(
      chosen,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${server.port}`, token: TOKEN },
      })
    );
    const old = join(stateDir, ".opencode", "envoy.json");
    mkdirSync(dirname(old), { recursive: true });
    writeFileSync(old, "{}");
    const argv = [
      "artifact",
      "--issue",
      "DSP-1",
      "--name",
      "notes.md",
      "--content",
      "ok",
      "--dry-run",
    ];
    const passed = await run(argv, fromFile);
    expect(passed.code, `${passed.stdout}${passed.stderr}`).toBe(0);
    expect(passed.stderr).toStartWith(`dispatch: warning: ${old} is not read: mkdir -p `);
    expect(passed.stdout).toBe(
      `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content: "ok" }, null, 2)}\n`
    );
    expect(JSON.parse(passed.stdout)).toEqual({ issue: "DSP-1", name: "notes.md", content: "ok" });
    expect(cliRefusals(passed.stderr)).toEqual([]);
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody("ok") }]);

    requests.length = 0;
    roundTrip = (markdown) => Response.json({ markdown: markdown.replace("ok", "changed") });
    const refused = await run(argv, fromFile);
    expect(refused.code).toBe(2);
    expect(refused.stderr).toBe(passed.stderr);
    expect(refused.stdout).toStartWith(
      "dispatch artifact was not called: 1 problem\n- Dispatch stores this text under another spelling:"
    );
    for (const line of refused.stdout.split("\n")) {
      expect(line).not.toStartWith("dispatch: warning: ");
    }
    expect(cliRefusals(`${refused.stderr}${refused.stdout}`)).toEqual(
      refusal(refused.stdout, "artifact")
    );
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody("ok") }]);

    requests.length = 0;
    const off = await run(argv, { ...fromFile, HOME: makeDirectory("empty-home") });
    expect(off.code).toBe(0);
    expect(off.stdout).toBe(passed.stdout);
    expect(off.stderr).toStartWith(
      `${passed.stderr}dispatch: warning: the dry run could not ask Dispatch about the text: `
    );
    expect(off.stderr).toEndWith(" The call is refused for the same reason.\n");
    expect(cliRefusals(off.stderr)).toEqual([]);
    expect(requests).toEqual([]);
  });

  test("path-led refusals whose directory holds legacy notice wording remain refusals", async () => {
    for (const phrase of [
      "a is not read: mkdir -p b",
      "a is not read, and is on another filesystem than b",
    ]) {
      for (const [kind, contents] of [
        ["chosen-file disabled", { dispatch: { enabled: false } }],
        [
          "checkout disabled",
          {
            dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${server.port}`, token: TOKEN },
          },
        ],
        // enabled: true selects the default server; a token alone leaves the address missing.
        ["chosen-file missing-server", { dispatch: { token: TOKEN } }],
      ] as const) {
        const name = `${kind}, ${phrase}`;
        const home = makeDirectory();
        stateDir = join(home, phrase, kind);
        mkdirSync(stateDir, { recursive: true });
        const chosen =
          kind === "checkout disabled"
            ? join(home, ".config", "legion", "envoy.json")
            : join(stateDir, "envoy.json");
        mkdirSync(dirname(chosen), { recursive: true });
        writeFileSync(chosen, JSON.stringify(contents));
        if (kind === "checkout disabled") {
          const checkout = join(stateDir, ".envoy", "envoy.json");
          mkdirSync(dirname(checkout), { recursive: true });
          writeFileSync(checkout, JSON.stringify({ dispatch: { enabled: false } }));
        }
        const { code, stdout, stderr } = await run(["projects"], {
          ...fromFile,
          HOME: home,
          ENVOY_CONFIG_FILE: chosen,
        });
        expect(code, name).toBe(2);
        expect(stderr, name).toBe("");
        expect(stdout, name).toStartWith("dispatch: /");
        expect(stdout, name).toContain(phrase);
        expect(stdout, name).toEndWith(
          kind === "chosen-file missing-server"
            ? "names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off\n"
            : "sets dispatch.enabled to false: Dispatch is off\n"
        );
        expect(cliRefusals(stdout), name).toEqual(refusal(stdout, null));
      }
    }
    expect(requests).toEqual([]);
  });

  // Older checkout notices on one line may name a space or a quote and still read as no refusal,
  // and a path may hold the other form's words before its own form's. The refusal after them is
  // the command's for a chosen file in that checkout that turns Dispatch off, which starts with
  // the same path. Each name runs as a case of its own, so a name with no space tests the
  // cross-filesystem notice's comma apart from the space.
  test.each([
    "x y",
    "sq'x",
    "q?x",
    "a b/it's here",
    "a is not read, and is on another filesystem than b",
    "a is not read: mkdir -p b",
  ])("legacy checkout notices on one line preserve a following refusal: %s", async (name) => {
    const cwd = join(makeDirectory(), name);
    const oldDirectory = join(cwd, ".opencode");
    mkdirSync(oldDirectory, { recursive: true });
    writeFileSync(join(oldDirectory, "envoy.json"), "{}");
    const notices: string[] = [];
    for (const otherFilesystem of [false, true]) {
      const config = await readEnvoyConfig(
        join(cwd, "chosen.json"),
        { HOME: cwd },
        { cwd, deviceOf: devices(oldDirectory, otherFilesystem) }
      );
      if (config.kind !== "read") throw new Error(config.error);
      expect(config.warnings).toHaveLength(1);
      notices.push(...config.warnings.map((warning) => `dispatch: ${warning}`));
    }
    const [notice, across] = notices;
    expect(across).not.toBe(notice);
    expect(cliRefusals(`${notice}\n${across}\n`)).toEqual([]);
    const file = join(cwd, "envoy.json");
    writeFileSync(file, JSON.stringify({ dispatch: { enabled: false } }));
    const off = await hostedDispatch(
      { path: file, error: null },
      { HOME: cwd },
      { cwd, session: "ses-1" }
    );
    if (!("problem" in off)) throw new Error(`${file} left Dispatch on`);
    expect(off.problem).toStartWith(`dispatch: ${file} `);
    expect(cliRefusals(`${notice}\n${off.problem}\n`)).toEqual([
      { line: off.problem, command: null },
    ]);
  });

  test("each produced move notice preserves genuine refusals", async () => {
    const home = makeDirectory("space path");
    const cwd = join(home, "checkout");
    mkdirSync(cwd);
    const oldDirectory = join(home, ".config", "opencode");
    mkdirSync(oldDirectory, { recursive: true });
    writeFileSync(join(oldDirectory, "envoy.json"), "{}");
    // DISPATCH_TOKEN_FILE's notice says only that the variable is set, and a Dispatch that
    // nothing addresses is off before any token is read, so no file is written at this path.
    const tokenFile = join(home, "token");
    const cases = [
      ["normal", { HOME: home }, false],
      ["cross-filesystem", { HOME: home }, true],
      ["profile", { HOME: home, CLAUDE_CONFIG_DIR: join(home, "profile") }, false],
      ["XDG", { HOME: home, XDG_CONFIG_HOME: join(home, "relocated-config") }, false],
    ] as const;
    for (const [form, env, across] of cases) {
      const marker = {
        normal: " is not read: mkdir -p ",
        "cross-filesystem": " is not read, and is on another filesystem than ",
        profile: " is not read for this profile;",
        XDG: " is not read under XDG_CONFIG_HOME=",
      }[form];
      const opening = `${join(oldDirectory, "envoy.json")}${marker}`;
      const chosen = envoyConfigPath(form === "profile" ? "claude" : "command", env);
      const config = await readEnvoyConfig(chosen, env, {
        cwd,
        deviceOf: devices(oldDirectory, across),
      });
      if (config.kind !== "read") throw new Error(config.error);
      if (config.missing === null) throw new Error(`${form}: the chosen file is not missing`);
      expect(config.missing.oldUserFileNotice, form).toBeString();
      expect(config.missing.oldUserFileNotice, form).toStartWith(opening);
      for (const [kind, settingsEnv, opening] of [
        ["missing config", env, "no envoy.json at "],
        [
          "DISPATCH_TOKEN_FILE",
          { ...env, DISPATCH_TOKEN_FILE: tokenFile },
          "DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not",
        ],
      ] as const) {
        // Resolved as the dispatch command resolves Dispatch (hostedDispatch), which refuses the
        // call with `dispatch: ` and this notice.
        const label = `${form}, ${kind}`;
        const settings = await dispatchSettings(settingsEnv, config, { tokenFiles: true });
        expect(settings.enabled, label).toBe(false);
        if (settings.enabled) throw new Error(`${label}: Dispatch is on`);
        expect(settings.notice, label).not.toBeNull();
        if (settings.notice === null) throw new Error(`${label}: ${settings.error}`);
        expect(settings.notice, label).toStartWith(opening);
        expect(settings.notice, label).toEndWith(`; ${config.missing.oldUserFileNotice}`);
        const stdout = `dispatch: ${settings.notice}\n`;
        expect(cliRefusals(stdout), label).toEqual(refusal(stdout, null));
      }

      const label = `${form}, dangling link`;
      mkdirSync(dirname(chosen), { recursive: true });
      symlinkSync(join(home, "missing-target"), chosen);
      try {
        const danglingConfig = await readEnvoyConfig(chosen, env, {
          cwd,
          deviceOf: devices(oldDirectory, across),
        });
        if (danglingConfig.kind !== "read") throw new Error(danglingConfig.error);
        if (danglingConfig.missing === null) {
          throw new Error(`${label}: the chosen file is not missing`);
        }
        expect(danglingConfig.missing.link, label).not.toBeNull();
        expect(danglingConfig.missing.oldUserFileNotice, label).toStartWith(opening);
        const settings = await dispatchSettings(env, danglingConfig, { tokenFiles: true });
        expect(settings.enabled, label).toBe(false);
        if (settings.enabled) throw new Error(`${label}: Dispatch is on`);
        expect(settings.notice, label).not.toBeNull();
        if (settings.notice === null) throw new Error(`${label}: ${settings.error}`);
        expect(settings.notice, label).toStartWith("no envoy.json at ");
        expect(settings.notice, label).toContain("(a link to ");
        expect(settings.notice, label).toEndWith(`; ${danglingConfig.missing.oldUserFileNotice}`);
        const stdout = `dispatch: ${settings.notice}\n`;
        expect(cliRefusals(stdout), label).toEqual(refusal(stdout, null));
      } finally {
        rmSync(chosen);
      }
    }
  });

  // A refusal the CLI prints before it reaches Dispatch, but `dispatch proxy`'s or
  // `dispatch login`'s, is logged too, whenever the call knows its session: a reader of the ledger
  // (pi-envoy's run-end check, the skill-scenario rig) sees a call whose output a pipe, `$(…)` or
  // another program swallowed. The host and the command need not be known for the session to be:
  // a Python `subprocess.run(["dispatch", …])` inherits the session id without `DISPATCH_HOST`.
  test("an early refusal is logged when the call knows its session, with no request", async () => {
    const cases: [string, readonly string[], Record<string, string | undefined>, string][] = [
      ["an unknown flag", ["message", "--issue", "X", "--isue", "Y"], omp, "dispatch_message"],
      ["an unknown command", ["frobnicate"], omp, "dispatch"],
      // The CLI checks the command's name before its flags, so a help call of an unknown command
      // is refused, and a dry run with a bad argument is refused before it is a dry run. The
      // skill-scenario scorer matches each ledger line to its command on this.
      ["an unknown command's help", ["frobnicate", "--help"], omp, "dispatch"],
      [
        "a dry run's bad argument",
        ["message", "--issue", "X", "--isue", "Y", "--dry-run"],
        omp,
        "dispatch_message",
      ],
      ["no host", ["projects"], { DISPATCH_SESSION_ID: "ses-1" }, "dispatch_projects"],
      [
        "another host",
        ["projects"],
        { DISPATCH_HOST: "vim", DISPATCH_SESSION_ID: "ses-1" },
        "dispatch_projects",
      ],
      [
        "Dispatch turned off",
        ["projects"],
        { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined },
        "dispatch_projects",
      ],
    ];
    for (const [name, argv, env, tool] of cases) {
      stateDir = makeDirectory();
      const { code, stdout } = await run(argv, env);
      expect(code, name).toBeGreaterThan(0);
      const logged = ledger("ses-1");
      expect(
        logged.map((line) => line.tool),
        name
      ).toEqual([tool]);
      expect(logged[0]?.error, name).toBe(stdout.trimEnd());
      expect(cliRefusals(`${logged[0]?.error}\n`), name).toHaveLength(1);
    }
    expect(requests).toEqual([]);
  });

  // Catches: a crash, or an empty ledger file, when no session id is set at all, and a help or dry
  // run logged as a refusal.
  test("a call with no session logs nothing, and help and a dry run log no refusal", async () => {
    const { code } = await run(["projects"], { DISPATCH_HOST: "omp" });
    expect(code).toBe(2);
    expect(existsSync(join(stateDir, "sessions"))).toBe(false);

    stateDir = makeDirectory();
    await run(["doc-edit", "--help"], omp);
    await run(["message", "--issue", "DSP-1", "--body", "hi", "--dry-run"], omp);
    expect(existsSync(join(stateDir, "sessions", "ses-1", "results.jsonl"))).toBe(false);
  });

  test("help, a dry run's arguments, and a refusal quoted inside a line refuse nothing", async () => {
    const help = await run(["doc-edit", "--help"], omp);
    const dry = await run(["message", "--issue", "DSP-1", "--body", "hi", "--dry-run"], omp);
    for (const { code, stdout } of [help, dry]) {
      expect(code).toBe(0);
      expect(cliRefusals(stdout)).toEqual([]);
    }
    expect(cliRefusals("It said: dispatch message was not called: 1 problem")).toEqual([]);
  });
});

describe("fitOutput", () => {
  const write = (text: string): string => `/state/out/${text.length}.md`;

  test("leaves an output under the limit as it is", () => {
    expect(fitOutput("text", ["- picture: a"], ["note"], 100, write)).toBe(
      "text\n- picture: a\nnote"
    );
  });

  test("cuts the result text first, keeping every line after it and naming the full result", () => {
    const out = fitOutput("x".repeat(200), ["- picture: a"], ["follow notice", "note"], 120, write);
    expect(out.length).toBeLessThanOrEqual(120);
    expect(out).toContain("(the full result, 213 characters: /state/out/213.md)");
    expect(out).toEndWith("\n- picture: a\nfollow notice\nnote");
  });

  test("when the picture lines and notice alone pass the limit, drops picture lines and names them", () => {
    const pictures = Array.from(
      { length: 10 },
      (_, index) => `- picture: /p/${index} (${"y".repeat(30)})`
    );
    const out = fitOutput("x".repeat(50), pictures, ["follow notice", "note"], 200, write);
    expect(out.length).toBeLessThanOrEqual(200);
    expect(out).toEndWith("\nfollow notice\nnote");
    expect(out).toMatch(/\n\(\d+ more picture lines? left out: see the full result\)\n/);
    expect(out).toContain("(the full result, ");
  });

  test("when the kept lines alone pass the limit, the output is cut to it and names the file first", () => {
    const out = fitOutput("x".repeat(50), ["- picture: a"], ["n".repeat(500)], 200, write);
    expect(out.length).toBe(200);
    expect(out).toStartWith("(the full result, 63 characters: /state/out/63.md)");
  });

  test("an unbounded limit returns every line as given", () => {
    expect(fitOutput("text", ["- picture: a"], ["note"], Number.POSITIVE_INFINITY, write)).toBe(
      "text\n- picture: a\nnote"
    );
  });
});
