import {
  afterAll,
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  onTestFinished,
  setSystemTime,
  test,
} from "bun:test";
import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { pathToFileURL } from "node:url";
import type { ArtifactBlock } from "@legion/contracts";
import {
  CHECK_STATES_UNSETTLED,
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_BLOCK_UNITS,
  DISPATCH_READ_ONLY_TOKEN,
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
import { moveNoRouteWaits, withRetryWaits } from "../../test/retry-waits";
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
import { formatDispatchWarning } from "../dispatch-warning";
import { type DeviceOf, envoyConfigPath, readEnvoyConfig } from "../envoy-config";
import { shellQuote } from "../shell-quote";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

const makeDirectory = temporaryDirectories("dispatch-cli");

const TOKEN = fixtureSecret("dsp");

const CHILD_BUN = { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" } as const;

const PNG = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const NO_MENTION_PAGES =
  'relation takes members, links, linked_from; "mentions_in" is none of them';
const requests: Recorded[] = [];
let extraDashboardOrigin: string | undefined;
const userAgents: (string | null)[] = [];
let triage = false;
let replyLength = 1;
const LONG_THREAD = "11111111-1111-4111-8111-111111111111";
const human = { kind: "human", id: "h" };
const RESULT_DRY_RUN_LINE =
  "- Check k1 (before_merge): pass at 1111111111111111111111111111111111111111, recorded by implementer. … open-items v14 lists every row.";
const RESULT_BODY_NOTE =
  "The pull request body holds no result line: its one `Checks:` line names `dispatch results --issue DSP-1` and the head, and the role that owns the body writes it at its handoff.";

function blockCapRefusal(block: number, units: number): string {
  return (
    `body block ${block} (paragraph) is ${units - DISPATCH_BLOCK_UNITS} characters over the ` +
    `${DISPATCH_BLOCK_UNITS}-character block limit (${units}/${DISPATCH_BLOCK_UNITS})`
  );
}

const printedBlockCapRefusal = (block: number, units: number) =>
  `CAP_EXCEEDED: ${blockCapRefusal(block, units)}`;

function decisionBlockRefusal(block: number): string {
  return (
    `body block ${block} (ask) holds an ask block, which nobody can answer where it stands: ` +
    "ask the question in the issue's own document, as an ask block there, or open an ask " +
    "with `dispatch ask`; to show an ask block as an example, put it in a fenced code block"
  );
}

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

function paragraphsOf(length: number): string {
  let text = "";
  for (let line = 0; text.length < length; line += 1) {
    text += `${line}: the quick brown fox jumps over the lazy dog.\n\n`;
  }
  return text.slice(0, length);
}

const rows = `${Array.from(
  { length: 15 },
  (_, index) => `{"row_id": ${index}, "file_name": "wave_${index}.json", "note": "*kept*"}`
).join("\n")}\n`;

const storedSpecResults = [
  storedSpecResult(42, "fail", "linux", 2),
  storedSpecResult(41, "pass", "", 1),
];
const specResultQueries: string[] = [];
const searchQueries: string[] = [];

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
      { name: "skills", kind: "string[]", value: "[developing-ci]" },
      { name: "docs", kind: "string[]", value: '["README.md",\n"CONTRIBUTING.md"]' },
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

const beforeDueDatesIssue = {
  ...olderServerIssue,
  key: "DSP-6",
  title: "Read from a server older than due dates",
  repo: null,
  resolved_repo: null,
  advances: [],
  advances_revision: 0,
};

let blocksServer = { tableRows: true };
let eventLog = { last: 40, served: 40, queries: [] as string[] };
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
const retractions = new Map<string, { reason: string; actor: unknown; created_at: string }>();
const keptText = (markdown: string): Response =>
  Response.json({ markdown: markdown.endsWith("\n") ? markdown : `${markdown}\n` });
let roundTrip: (
  markdown: string,
  body: { readonly new_document?: unknown }
) => Response | Promise<Response> = keptText;
let issueArtifacts: readonly object[] = [];
let uploadRefusal: (() => Response) | undefined;
let settledBy: Record<string, unknown> | undefined;

const server = Bun.serve({
  port: 0,
  fetch: keyedLayer(async (request: Request) => {
    const { pathname, search, searchParams } = new URL(request.url);
    userAgents.push(request.headers.get("user-agent"));
    if (asksWhoami(pathname)) {
      return Response.json(
        extraDashboardOrigin === undefined
          ? WHOAMI_NO_CUT
          : { ...WHOAMI_NO_CUT, origins: [extraDashboardOrigin] }
      );
    }
    if (pathname === "/api/v2/issues/DSP-1/artifacts" && request.method === "POST") {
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
    if (pathname === "/api/v1/issues/DSP-1/artifacts" && request.method === "GET") {
      requests.push({ method: request.method, path: pathname, body: undefined });
      return Response.json(issueArtifacts);
    }
    const text = await request.text();
    const body = text === "" ? undefined : JSON.parse(text);
    if (searchParams.has("dry_run")) {
      return Response.json({
        id: body.comparison,
        ...(settledBy === undefined
          ? { outcome: "passed" }
          : { outcome: "refused", matches: [settledBy] }),
      });
    }
    requests.push({ method: request.method, path: pathname, body });
    if (pathname === ROUND_TRIP && request.method === "POST") {
      return roundTrip(body.markdown, body);
    }
    if (pathname === FILE_ROUND_TRIP && request.method === "POST") {
      return roundTrip(Buffer.from(body.file as string, "base64").toString("utf8"), body);
    }
    if (pathname === "/api/v2/issues/DSP-2" && request.method === "GET") {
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
        ...(searchParams.get("blocks") === "true" ? { blocks: listed } : {}),
      });
    }
    if (pathname === "/api/v2/issues/DSP-5" && request.method === "GET") {
      return Response.json(codeIssue);
    }
    if (pathname === "/api/v1/artifacts/doc-5/text") {
      return Response.json({ markdown: storedCode, version: 1, token: "sha256:code" });
    }
    if (pathname === "/api/v1/issues/DSP-5/comments") {
      return Response.json([]);
    }
    if (pathname === "/api/v2/issues/DSP-1/asks" && request.method === "POST") {
      return Response.json({
        id: "ask-a",
        issue_key: "DSP-1",
        question: body.question,
        urgency: "med",
        advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
      });
    }
    if (pathname === "/api/v2/issues/DSP-1/messages" && request.method === "POST") {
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
    if (pathname === "/api/v2/issues/DSP-1/results/dry-run" && request.method === "POST") {
      return Response.json({ line: RESULT_DRY_RUN_LINE });
    }
    if (pathname === "/api/v2/issues/DSP-1/results" && request.method === "POST") {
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
    if (pathname === "/api/v2/issues/DSP-3" && request.method === "GET") {
      return Response.json(olderServerIssue);
    }
    if (pathname === "/api/v2/issues/DSP-6" && request.method === "GET") {
      return Response.json(beforeDueDatesIssue);
    }
    if (pathname === "/api/v1/issues/DSP-3/events" || pathname === "/api/v1/issues/DSP-6/events") {
      return Response.json([]);
    }
    if (pathname === "/api/v2/issues/DSP-4" && request.method === "GET") {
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
    if (pathname === "/api/v2/references") {
      return Response.json({ node: { kind: "issue", id: "DSP-3" }, items: [], total: 0 });
    }
    if (pathname === "/api/v2/issues/DSP-1" && request.method === "GET") {
      return Response.json(issue);
    }
    if (pathname === "/api/v2/projects" && request.method === "POST") {
      if (body.key === "TAKEN") {
        return Response.json(
          { code: "PROJECT_EXISTS", error: "a project with this key already exists" },
          { status: 409 }
        );
      }
      return Response.json(
        { key: body.key, name: body.name, created_at: "2026-10-11T00:00:00Z" },
        { status: 201 }
      );
    }
    if (pathname === "/api/v2/projects" && request.method === "GET") {
      const items = [
        { key: "CORE", name: "Core", created_at: "2026-09-01T00:00:00Z" },
        { key: "SMOKE684", name: "Smoke", created_at: "2026-10-11T00:00:00Z" },
      ];
      return Response.json({ items, total: items.length, limit: 200, offset: 0 });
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
    const retracting = pathname.match(/^\/api\/v2\/results\/([^/]+)\/state$/)?.[1];
    if (retracting !== undefined && request.method === "PUT") {
      const { reason, actor } = body;
      const standing = retractions.get(retracting);
      if (standing !== undefined && standing.reason !== reason) {
        return Response.json(
          { code: "RESULT_RETRACTED", error: `result ${retracting} was retracted already.` },
          { status: 409 }
        );
      }
      const created_at = `2026-10-26T00:00:0${retractions.size + 1}Z`;
      const retracted = standing ?? { reason, actor, created_at };
      retractions.set(retracting, retracted);
      return Response.json(
        routeAnswer("PUT /api/v2/results/{id}/state", { id: retracting, retracted })
      );
    }
    if (pathname === "/api/v2/issues/DSP-1/handoffs" && request.method === "POST") {
      const { phase } = body;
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
    const phase = searchParams.get("phase");
    if (pathname === "/api/v2/issues/DSP-1/handoffs" && phase !== null) {
      expect(search).toBe(`?phase=${phase}&sort=-version&limit=1&include=body`);
      const items = handoffs.filter((handoff) => handoff.phase === phase).reverse();
      return Response.json({ items: items.slice(0, 1), total: items.length, limit: 1, offset: 0 });
    }
    if (pathname === "/api/v2/issues/DSP-1/handoffs") {
      const items = handoffs.map(({ body: _, ...summary }) => summary).reverse();
      return Response.json({ items, total: items.length, limit: 200, offset: 0 });
    }
    const byId = handoffs.find((handoff) => pathname === `/api/v2/handoffs/${handoff.id}`);
    if (byId !== undefined) return Response.json(byId);
    if (pathname === "/v1/interests/ses-1") return interests();
    if (pathname === "/api/v2/issues/DSP-4/references") {
      return Response.json({ code: "INVALID_QUERY", error: NO_MENTION_PAGES }, { status: 400 });
    }
    if (pathname.endsWith("/answers")) {
      return Response.json(
        { code: "NOT_FOUND", error: `no route for ${request.method} ${pathname}` },
        { status: 404 }
      );
    }
    if (pathname === "/api/v2/projects/ACME/spec-check-results" && request.method === "GET") {
      specResultQueries.push(search);
      return Response.json({
        items: storedSpecResults,
        total: storedSpecResults.length,
        limit: 200,
        offset: 0,
      });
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
  userAgents.length = 0;
  triage = false;
  blocksServer = { tableRows: true };
  eventLog = { last: 40, served: 40, queries: [] };
  handoffs.length = 0;
  retractions.clear();
  specResultQueries.length = 0;
  searchQueries.length = 0;
  interests = () => Response.json({ error: "unset" }, { status: 500 });
  roundTrip = keptText;
  issueArtifacts = [];
  uploadRefusal = undefined;
  settledBy = undefined;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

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
    Pick<
      DispatchCliIo,
      "fetchImpl" | "nearestAncestorNamed" | "dryRunDeadlineMs" | "readText" | "terminal"
    >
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

function nextProcess(sessionId: string): void {
  resetAdviceMemory();
  forgetShownPictures(sessionId);
}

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
      if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/messages") {
        keys.push(request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
        if (left-- > 0) throw new TypeError("fetch failed");
      }
      return fetch(request);
    },
    { judged: () => true }
  ) as typeof fetch;
  return { fetchImpl, keys, probes };
}

const LATE_TIMER_MS = 5;

function ledger(sessionId: string): { tool: string; error?: string }[] {
  const path = join(stateDir, "sessions", sessionId, "results.jsonl");
  return readFileSync(path, "utf-8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line));
}

const omp = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" };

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

interface RefusedBytes {
  readonly name: string;
  readonly bytes: Uint8Array;
  readonly stdout: (field: string) => string;
}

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
    } catch {}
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

const UPLOAD = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-"];
const NOTES = "# Notes\n\n* one\n";
const NOTES_JSON = `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content: NOTES }, null, 2)}\n`;
const NOTES_HELD = {
  id: "artifact-notes",
  issue_key: "DSP-1",
  name: "notes.md",
  slug: "notes-md",
  kind: "doc",
  created_by: { kind: "user", id: "alice" },
  versions: [{ number: 1, authors: [{ kind: "user", id: "alice" }] }],
};
const ROUND_TRIP = "/api/v2/markdown-round-trips";
const FILE_ROUND_TRIP = "/api/v2/markdown-file-round-trips";
const markdownBody = (markdown: string): { markdown: string; new_document: true } => ({
  markdown,
  new_document: true,
});
const fileBody = (bytes: string | Uint8Array): { file: string; new_document: true } => ({
  file: Buffer.from(bytes).toString("base64"),
  new_document: true,
});
const ASK_AFTER_OPTIONS =
  ':::ask{#a1 urgency="med" multiple="false" state="open"}\nWhich database?\n\n- Postgres\n- SQLite\n\nPick one by Friday.\n:::\n';
const ASK_AFTER_OPTIONS_REFUSED = {
  code: "INVALID_ASK_BLOCK",
  error:
    'ask block "a1", asking "Which database?", holds a paragraph after its options where its content rule, paragraph+ bullet_list?, allows one or more paragraphs and then at most one bullet list, last',
};
const BLOCK_HTML = "<details>x</details>";
const BLOCK_HTML_REFUSED = {
  code: "INVALID_MARKDOWN",
  error:
    "markdown is not a Proof document: outside Proof schema: block HTML is not accepted by Proof",
};

const PAST_DOCUMENT_LIMIT = `# Notes\n\n${"é".repeat(MARKDOWN_DOCUMENT_MAX_BYTES / 2)}\n`;
const DOCUMENT_TOO_LARGE =
  "CAP_EXCEEDED: a markdown document is at most 1 MiB; a larger file is stored as a binary artifact under another content type";
const notUtf8 = (field: string, byte: string, character: number): string =>
  `INVALID_UTF8: ${field} holds a byte that is not UTF-8 (${byte}) at character ${character}, which Dispatch cannot store\n`;
const nul = (field: string, character: number): string =>
  `NUL_CHARACTER: ${field} holds a NUL character (U+0000) at character ${character}, which Dispatch cannot store\n`;
const MANY_ITEMS = "- a\n".repeat(12_000);
const TOO_MANY_ELEMENTS = {
  code: "REQUEST_TOO_LARGE",
  error:
    "document too large to store: this write's markdown makes more than 65536 elements, passing that at line 9362; a block weighs 3 elements, the empty block an empty container is read as holding 3, a table cell 4, a hard line break 3, an image 3, a piece of inline HTML 2, an autolink 2, a footnote reference 2, an escape 1, and each piece of inline syntax, mark and line of text 1. Shorten the change, or split the document; an upload of data rather than prose can go up as a file of another content type",
};
const BLANK_PAST_ELEMENTS = "\u00a0\n\n".repeat(20_000);
const BLANK_TOO_MANY_ELEMENTS = {
  code: "REQUEST_TOO_LARGE",
  error: TOO_MANY_ELEMENTS.error.replace("line 9362", "line 32769"),
};
const UNREADABLE_RENDERING = "2. [^N]:\n       12. *\n       --\n";
const UNREADABLE_RENDERING_REFUSED = {
  code: "INVALID_MARKDOWN",
  error:
    "markdown is not a Proof document: the markdown the document would be stored as cannot be read back: outside Proof schema: an empty list item followed by a blank line inside another list item, where goldmark ends the outer item and the browser editor does not",
};
const textRefusal = (answer: { code: string; error: string }, status: number): Response =>
  Response.json(answer, { status, headers: { [TEXT_REFUSAL_HEADER]: "text" } });

const NO_ROUTE_HINT = "GET /api/v1 lists every route";

const routeAbsent = (answer: string): string =>
  `dispatch: warning: this Dispatch cannot check the text: POST ${ROUND_TRIP} failed with ${answer}. The call uploads the text unchecked.\n`;

const unasked = (why: string): string =>
  `dispatch: warning: the dry run could not ask Dispatch about the text: ${why}. The call refuses the upload until Dispatch answers.\n`;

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
  test.each([
    ["set", ["--name", "First evaluation"], { name: "First evaluation" }],
    ["done", [], { done: true }],
    ["reopen", [], { done: false }],
    ["due", ["--due-date", "2030-04-05"], { due_date: "2030-04-05" }],
    ["remove", [], null],
  ] as const)(
    "an older Dispatch server refuses milestone %s without claiming a write",
    async (action, options, fields) => {
      const path = "/api/v2/issues/DSP-1";
      const ordinary = leastAnswerFor("PATCH", path);
      if (ordinary === undefined) throw new Error("the ordinary issue PATCH answer is missing");
      const submitted: unknown[] = [];
      const fetchImpl: typeof fetch = Object.assign(
        async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = new Request(input, init);
          if (request.method !== "PATCH" || new URL(request.url).pathname !== path)
            return fetch(request);
          submitted.push(await request.json());
          const key = request.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
          expect(key).not.toBe("");
          return Response.json(
            { ...(ordinary.body as object), key: "DSP-1", title: "Native workspace" },
            { status: 200, headers: { [IDEMPOTENCY_KEY_HEADER]: key } }
          );
        },
        { preconnect: fetch.preconnect }
      );
      const result = await run(
        ["milestone", action, "--issue", "DSP-1", "--id", "first-eval", ...options],
        omp,
        "",
        { fetchImpl }
      );
      expect(result).toEqual({
        code: 1,
        stdout: "This Dispatch server does not support milestones yet, so nothing was saved.\n",
        stderr: "",
      });
      expect(submitted).toEqual([
        expect.objectContaining({ milestones: { "first-eval": fields } }),
      ]);
    }
  );

  test("an older Dispatch server refuses milestone list without printing the query choices", async () => {
    const fetched: string[] = [];
    const detail =
      "include takes blocks, comment_count, open_asks, children, progress, design_gates, reach, " +
      "referenced_by_count, legion, blocker_evidence, plan_needs, pull_request, approval_gate, " +
      'conversation_nodes, check_in, check_in_reminders; "milestones" is none of them';
    const fetchImpl: typeof fetch = Object.assign(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = new Request(input, init);
        const url = new URL(request.url);
        if (request.method !== "GET" || url.pathname !== "/api/v2/issues/DSP-1")
          return fetch(request);
        fetched.push(url.searchParams.get("include") ?? "");
        return Response.json(
          { code: "INVALID_QUERY", error: detail, detail, status: 400, title: "Bad Request" },
          { status: 400, headers: { "Content-Type": "application/problem+json" } }
        );
      },
      { preconnect: fetch.preconnect }
    );
    const result = await run(["milestone", "list", "--issue", "DSP-1"], omp, "", { fetchImpl });
    expect(result).toEqual({
      code: 1,
      stdout: "This Dispatch server does not support milestones yet, so nothing was saved.\n",
      stderr: "",
    });
    expect(fetched).toEqual(["milestones"]);
  });

  test.each([
    ["no", false],
    ["yes", true],
  ] as const)(
    "stderr reports the run wait once, after silence alone: %s",
    async (_alone, silent) => {
      jest.useFakeTimers();
      try {
        const keys: string[] = [];
        const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = new Request(input, init);
          if (request.method !== "POST" || !request.url.endsWith("/api/v2/issues/DSP-1/messages")) {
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
            : "/api/v1/issues/DSP-1/comments";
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
                : { id: "comment-1", issue_key: "DSP-1", body: "Completed." }
            );
          }
          if (collected) following.push(`${request.method} ${path}`);
          if (path === "/api/v2/issues/DSP-1" && request.method === "PATCH") {
            const body = await request.json();
            expect(body.status).toBe("done");
            expect(body.dry_run === true, "the preview comes before the reason").toBe(!collected);
            return Response.json(collected ? { ...issue, status: "done" } : { issue, changed: [] });
          }
          if (path === `/api/v1/artifacts/${artifactId}`) {
            return Response.json({
              id: artifactId,
              issue_key: null,
              project: "ACME",
              slug: "notes-md",
              name: "notes.md",
            });
          }
          if (path === "/api/v2/issues/DSP-1") return Response.json(issue);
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
            : "PATCH /api/v2/issues/DSP-1",
        ]);
      } finally {
        jest.useRealTimers();
      }
    }
  );

  test("refuses without DISPATCH_HOST, naming it, and sends nothing", async () => {
    const { code, stdout, stderr } = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect({ code, stdout }).toEqual({ code: 2, stdout: "" });
    expect(stderr).toContain("DISPATCH_HOST");
    expect(requests).toEqual([]);
  });

  test("Claude Code's own session id wins over an inherited DISPATCH_SESSION_ID", async () => {
    const { code } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      DISPATCH_HOST: "claude",
      DISPATCH_SESSION_ID: "a",
      CLAUDE_CODE_SESSION_ID: "b",
    });
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "b" } });
  });

  test("under Claude Code, claude-envoy's ENVOY_SESSION_ID override is the session, as on its claim", async () => {
    const { code } = await run(["message", "--issue", "DSP-1", "--body", "hello"], {
      DISPATCH_HOST: "claude",
      ENVOY_SESSION_ID: "qa-ses",
      CLAUDE_CODE_SESSION_ID: "native-ses",
    });
    expect(code).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "qa-ses" } });
    expect(ledger("qa-ses").map((line) => line.tool)).toEqual(["dispatch_message"]);
    expect(existsSync(join(stateDir, "sessions", "native-ses"))).toBe(false);

    requests.length = 0;
    const unset = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_HOST: "claude",
    });
    expect({ code: unset.code, stdout: unset.stdout }).toEqual({ code: 2, stdout: "" });
    expect(unset.stderr).toContain("ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID is not set");
    expect(requests).toEqual([]);
  });

  test("handoff-write records the body file's text as written, and handoff-read prints it back exactly", async () => {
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

  // If this test fails because it is brittle, delete it.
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

  test("handoff-write reports 503 CHECK_STATES_UNSETTLED without retrying into a later settle", async () => {
    const path = "/api/v2/issues/DSP-1/handoffs";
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
    const { code, stdout, stderr } = await run(["message", "--issue", "DSP-1", "--body", "x"], {
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "",
    });
    expect({ code, stdout }).toEqual({ code: 2, stdout: "" });
    expect(stderr).toContain("DISPATCH_SESSION_ID");
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test(
    "answers against a Dispatch without the route says its build is older than the answers route, exit 1",
    async () => {
      const { code, stdout } = await withRetryWaits(
        fetch,
        (fetchImpl) => run(["answers"], omp, "", { fetchImpl }),
        (waits) => moveNoRouteWaits(waits, () => requests.length)
      );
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("dispatch result --dry-run prints the result line Dispatch answers and records nothing", async () => {
    const observed = "DSP-1's open-items v14 lists every row.";
    const { code, stdout } = await run([...RESULT_ARGV, "--observed", observed, "--dry-run"], omp);
    expect(code, stdout).toBe(0);
    const args = { ...RESULT_ARGS, observed };
    expect(stdout).toBe(
      `${JSON.stringify(args, null, 2)}\n\nNothing was recorded: this is a dry run.\n\nResult line:\n${RESULT_DRY_RUN_LINE}\n\n${RESULT_BODY_NOTE}\n`
    );
    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual([
      "POST /api/v2/issues/DSP-1/results/dry-run",
    ]);
    const { issue: _, ...body } = args;
    expect(requests[0]?.body).toMatchObject(body);
    expect(requests[0]?.body).not.toHaveProperty("role");
    expect(existsSync(join(stateDir, "sessions", "ses-1", "results.jsonl"))).toBe(false);
  });

  // If this test fails because it is brittle, delete it.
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
      "dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on DSP-1. Record results without --role.\n";
    expect(await run(RESULT_ARGV, omp)).toEqual({ code: 0, stdout: recorded, stderr: "" });
    expect(await run([...RESULT_ARGV, "--role", "tester"], omp)).toEqual({
      code: 0,
      stdout: recorded,
      stderr: unsent,
    });
    const dry = await run([...RESULT_ARGV, "--role", "tester", "--dry-run"], omp);
    expect({ code: dry.code, stderr: dry.stderr }).toEqual({ code: 0, stderr: unsent });

    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual([
      "POST /api/v2/issues/DSP-1/results",
      "POST /api/v2/issues/DSP-1/results",
      "POST /api/v2/issues/DSP-1/results/dry-run",
    ]);
    const { issue: _, ...fields } = RESULT_ARGS;
    for (const request of requests) {
      expect(request.body, request.path).toMatchObject(fields);
      expect(request.body, request.path).not.toHaveProperty("role");
    }
  });

  // If this test fails because it is brittle, delete it.
  test("dispatch result --dry-run with Dispatch off is refused as the record is", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    const record = await run(RESULT_ARGV, off);
    const dry = await run([...RESULT_ARGV, "--dry-run"], off);
    expect({ code: record.code, stdout: record.stdout }).toEqual({ code: 2, stdout: "" });
    expect(record.stderr).toStartWith("dispatch: ");
    expect(dry).toEqual(record);
    expect(requests).toEqual([]);
  });

  test("dispatch result --retract sent again with the same reason prints the retraction that stands, exit 0", async () => {
    const retract = (reason: string) =>
      run(["result", "--retract", "res-2", "--reason", reason], omp);
    const first = await retract("The run was wrong.");
    expect(first).toEqual({
      code: 0,
      stdout:
        "Retracted result res-2. session ses-1 retracted it at 2026-10-26T00:00:01Z. The reason: The run was wrong.\n\nThe result stays readable, and it proves nothing from now on. Record a new result where the check still needs one.\n",
      stderr: "",
    });
    expect(await retract("The run was wrong.")).toEqual(first);
    const other = await retract("The run read another head.");
    expect(other.code).toBe(1);
    expect(other.stdout).toContain("RESULT_RETRACTED: result res-2 was retracted already.");
    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual(
      Array.from({ length: 3 }, () => "PUT /api/v2/results/res-2/state")
    );
    expect(requests[0]?.body).toMatchObject({
      state: "retracted",
      reason: "The run was wrong.",
      actor: { kind: "session", id: "ses-1" },
    });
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

  // If this test fails because it is brittle, delete it.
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
      `?commit=${SPEC_COMMIT}&limit=200&offset=0`,
      `?commit=${SPEC_COMMIT}&check=p-1&limit=200&offset=0`,
    ]);
  });

  test("dispatch results has no option --reads, and refuses it before any request", async () => {
    const refused = await run(
      ["results", "--project", "ACME", "--commit", SPEC_COMMIT, "--reads"],
      omp
    );
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain("--reads");
    expect(specResultQueries).toEqual([]);
    expect(requests).toEqual([]);
  });

  test.each(["claude", "codex"])("large project results stay whole on %s", async (host) => {
    const results = Array.from({ length: 205 }, (_, i) =>
      storedSpecResult(999 - i, "pass", "linux", 1)
    );
    const fetchImpl = (async (input, init) => {
      const url = new URL(new Request(input, init).url);
      if (url.pathname === "/api/v2/projects/ACME/spec-check-results") {
        expect(url.searchParams.get("commit")).toBe(SPEC_COMMIT);
        const limit = Number(url.searchParams.get("limit"));
        const offset = Number(url.searchParams.get("offset"));
        const items = results.slice(offset, offset + limit);
        return Response.json({ items, total: results.length, limit, offset });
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("artifact refuses --content-file under a name that is not Markdown, naming --path", async () => {
    const argv = ["artifact", "--issue", "DSP-1", "--name", "rows.jsonl", "--content-file", "-"];
    for (const call of [[...argv, "--dry-run"], argv]) {
      const { code, stdout } = await run(call, omp, '{"row_id": 1}\n{"row_id": 2}\n');
      expect(code, call.join(" ")).toBe(2);
      const [summary, diagnostic] = stdout.split("\n");
      expect(summary).toBe("dispatch artifact was not called: 1 problem");
      expect(diagnostic).toContain('"rows.jsonl" is not a Markdown name.');
      expect(diagnostic).toContain("--path");
    }
    expect(requests).toEqual([]);
  });

  test("artifact --path sends the file's bytes unchanged", async () => {
    writeFileSync(join(stateDir, "rows.jsonl"), rows);

    const { code, stdout } = await run(
      ["artifact", "--issue", "DSP-1", "--name", "rows.jsonl", "--path", "rows.jsonl"],
      omp
    );

    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Uploaded rows.jsonl as version 1");
    const uploaded = requests.filter(
      (request) => request.path.endsWith("/artifacts") && request.method === "POST"
    );
    expect(uploaded.map((request) => request.body)).toEqual([rows]);
  });

  test("a comment and a message of 40,000 characters in paragraphs are posted whole", async () => {
    const whole = paragraphsOf(40_000);

    for (const command of ["comment", "message"] as const) {
      const { code, stdout } = await run([command, "--issue", "DSP-1", "--body", whole], omp);
      expect(code, stdout).toBe(0);
    }

    const posted = requests.filter((request) => request.method === "POST");
    expect(posted.map((request) => request.path)).toEqual([
      "/api/v1/issues/DSP-1/comments",
      "/api/v2/issues/DSP-1/messages",
    ]);
    for (const request of posted) {
      expect(request.body, request.path).toMatchObject({ body: whole });
    }
  });

  // If this test fails because it is brittle, delete it.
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

  test("--dry-run of a link at an address the command is not configured with asks no whoami", async () => {
    const { code, stdout } = await run(
      ["read", "--ref", "https://b.example.test/issues/DSP-1", "--dry-run"],
      omp
    );
    expect(code, stdout).toBe(2);
    expect(stdout).toStartWith("dispatch read was not called:");
    expect(requests).toEqual([]);
  });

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

  // If this test fails because it is brittle, delete it.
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
    expect(requests.filter((request) => request.method === "POST")).toEqual([
      { method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) },
    ]);
  });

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

  // If this test fails because it is brittle, delete it.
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

  test("an upload's dry run passes a round trip refusal Dispatch does not mark, which the call reads as no answer", async () => {
    roundTrip = () =>
      Response.json(
        { code: "REQUEST_TOO_LARGE", error: "request body exceeds 6292480 bytes" },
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
      { method: "POST", path: "/api/v2/issues/DSP-1/artifacts", body: NOTES },
    ]);
  });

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

  // If this test fails because it is brittle, delete it.
  test("a file or stdin holding a byte that is not UTF-8 is refused with Dispatch's INVALID_UTF8 by the dry run as by the call, sending nothing, and UTF-8 reads as before", async () => {
    const file = join(stateDir, "text");
    const refused: { argv: string[]; file?: Buffer; stdin?: Buffer; stdout: string }[] = [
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

  // If this test fails because it is brittle, delete it.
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

  test("an upload's dry run naming content and a markdown --path file that is not there is refused by the argument check", async () => {
    const argv = ["artifact", "--issue", "DSP-1", "--name", "a.md", "--content", "# A"];
    const dry = await run([...argv, "--path", "gone.md", "--dry-run"], omp);
    expect(dry.code).toBe(2);
    expect(dry.stdout).toStartWith("dispatch artifact was not called: 1 problem\n");
    expect(dry.stdout.split("\n")[1]).toStartWith("- Use at most one of path and content.");
    expect(dry.stderr).toBe("");
    expect(requests).toEqual([]);
  });

  test("an upload's dry run of a markdown --path file that is a FIFO prints the arguments without reading it", async () => {
    execFileSync("mkfifo", [join(stateDir, "f.md")]);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "a.md", "--path", "f.md", "--dry-run"];
    const json = `${JSON.stringify({ issue: "DSP-1", name: "a.md", path: "f.md" }, null, 2)}\n`;
    const dry = await run(argv, omp);
    expect(dry).toEqual({ code: 0, stdout: json, stderr: "" });
    expect(requests).toEqual([]);
  });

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
      expect(requests, call.join(" ")).toEqual([
        { method: "POST", path: FILE_ROUND_TRIP, body: asked },
        { method: "POST", path: FILE_ROUND_TRIP, body: asked },
      ]);
    }
  });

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
          .filter(
            (request) =>
              request.method === "POST" && request.path === "/api/v2/issues/DSP-1/artifacts"
          )
          .map((request) => request.body),
        argv.join(" ")
      ).toEqual([upload]);
    }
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

  test("an upload's dry run leaves the round trip its reserve after a credential that answers only when its wait ends", async () => {
    jest.useFakeTimers();
    let trades = 0;
    let renewing = false;
    const broker = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async () => {
        trades += 1;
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
      jest.advanceTimersByTime(299);
      await turn();
      expect(requests).toHaveLength(1);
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
    const content = "# Notes\n\n- one";
    const dry = await run([...UPLOAD, "--dry-run"], omp, content);
    expect(dry).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(content) }]);
  });

  describe("inline upload attribute spelling", () => {
    const surface = 'surface="cli"';
    const tail = 'when="before_merge" negative_control="Run false."';
    const check = (attributes: string, id = "c") =>
      `:::check{#${id} ${attributes}}\nThe check.\n:::\n`;
    const uploadPath = "/api/v2/issues/DSP-1/artifacts";

    test.each([
      ["an escaped copy of the same command", "true && true", "true &amp;&amp; true"],
      ["escaped redirection signs", "echo <in >out", "echo &lt;in &gt;out"],
      ["another spelling of a literal reference", "echo &#38;amp;", "echo &amp;amp;"],
      ["named references in the same command", "echo &copy; &example;", "echo © &amp;example;"],
      [
        "names that only start like references",
        "echo &acy1; &pm1; &kjcyb",
        "echo &amp;acy1; &amp;pm1; &amp;kjcyb",
      ],
      ["references Go does not decode", "echo &nLt; &nGt;", "echo &amp;nLt; &amp;nGt;"],
      ["numeric references as Go reads them", "echo &#4294967334; &#5 x", "echo &amp; &amp;#5 x"],
    ])("accepts %s", async (_, givenRun, storedRun) => {
      const given = check(`${surface} run="${givenRun}" ${tail}`);
      const stored = check(`${surface} run="${storedRun}" ${tail}`);
      roundTrip = () => Response.json({ markdown: stored });

      const dry = await run([...UPLOAD, "--dry-run"], omp, given);
      expect(dry.code, dry.stdout).toBe(0);
      expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(given) }]);
      requests.length = 0;

      const result = await run(UPLOAD, omp, given);
      expect(result.code, result.stdout).toBe(0);
      expect(
        requests.filter((request) => request.method === "POST" && request.path === uploadPath)
      ).toMatchObject([{ body: { content: given } }]);
    });

    test.each([
      [
        "reordered attributes only",
        `# Verification\n\n${check(`${surface} ci_check="lint" ${tail}`, "c1")}`,
        `# Verification\n\n${check(`${surface} ${tail} ci_check="lint"`, "c1")}`,
        "check block c1 (line 3) in the order Dispatch stores: id, surface, when, negative_control, ci_check.",
      ],
      [
        "reordered attributes in one block and new escapes in another",
        `${check(`${tail} ${surface}`, "order")}\n${check(`${surface} run="true && true" ${tail}`, "escape")}`,
        `${check(`${surface} ${tail}`, "order")}\n${check(`${surface} run="true &amp;&amp; true" ${tail}`, "escape")}`,
        "check block order (line 1) in the order Dispatch stores: id, surface, when, negative_control.",
      ],
    ])("uploads Dispatch's whole text with %s", async (_, content, stored, notice) => {
      roundTrip = () => Response.json({ markdown: stored });

      const dry = await run([...UPLOAD, "--dry-run"], omp, content);
      expect(dry).toEqual({
        code: 0,
        stdout: `${JSON.stringify({ issue: "DSP-1", name: "notes.md", content }, null, 2)}\n`,
        stderr: "",
      });
      expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(content) }]);
      requests.length = 0;

      const result = await run(UPLOAD, omp, content);
      expect(result.code, result.stdout).toBe(0);
      expect(result.stdout).toContain(`This upload put the attributes of ${notice}`);
      expect(
        requests.filter((request) => request.method === "POST" && request.path === uploadPath)
      ).toMatchObject([{ body: { content: stored } }]);
    });

    test.each([
      [
        "a different command",
        `${surface} run="true && true" ${tail}`,
        `${surface} run="true &amp;&amp; false" ${tail}`,
        'line 1 holds the attribute run="true && true", which Dispatch stores as run="true &amp;&amp; false"',
      ],
      [
        "one fewer layer of escaping",
        `${surface} run="echo &amp;amp;" ${tail}`,
        `${surface} run="echo &amp;" ${tail}`,
        'line 1 holds the attribute run="echo &amp;amp;", which Dispatch stores as run="echo &amp;"',
      ],
      [
        "a change in letter case",
        `${surface} run="true && true" ${tail}`,
        `${surface} run="True &amp;&amp; true" ${tail}`,
        'line 1 holds the attribute run="true && true", which Dispatch stores as run="True &amp;&amp; true"',
      ],
      [
        "a reordered block with a changed command",
        `${surface} ${tail} run="true && true"`,
        `${surface} run="true &amp;&amp; false" ${tail}`,
        'line 1 holds the attribute run="true && true", which Dispatch stores as run="true &amp;&amp; false"',
      ],
      [
        "a space change beside an escaped value",
        `${surface} run="a&&b"  ${tail}`,
        `${surface} run="a&amp;&amp;b" ${tail}`,
        'line 1, with its attribute values written as Dispatch stores them, reads the space "  " at character 45',
      ],
      [
        "a space change beside reordered and escaped attributes",
        `run="a&&b" ${surface}  ${tail}`,
        `${surface} run="a&amp;&amp;b" ${tail}`,
        'line 1, with its attributes written and ordered as Dispatch stores them, reads the space "  " at character 45',
      ],
      [
        "a space change beside reordered attributes",
        `run="true" ${surface}  ${tail}`,
        `${surface} run="true" ${tail}`,
        'line 1, with its attributes put in the order Dispatch stores, reads the space "  " at character 37',
      ],
      [
        "a space change alone",
        `${surface}  run="true" ${tail}`,
        `${surface} run="true" ${tail}`,
        'line 1 reads the space "  " at character 26',
      ],
    ])("refuses %s", async (_, givenAttributes, storedAttributes, difference) => {
      const given = check(givenAttributes);
      roundTrip = () => Response.json({ markdown: check(storedAttributes) });

      const result = await run(UPLOAD, omp, given);
      expect(result.code, result.stdout).toBe(2);
      expect(result.stdout).toContain(
        `Dispatch stores this text under another spelling: ${difference}`
      );
      expect(requests.filter((request) => request.method === "POST")).toEqual([
        { method: "POST", path: ROUND_TRIP, body: markdownBody(given) },
      ]);
    });
  });

  test("an upload's dry run against a Dispatch with no round-trip route passes within its bound, saying the call uploads unchecked", async () => {
    roundTrip = () =>
      Response.json(
        { code: "NOT_FOUND", error: `no route for POST ${ROUND_TRIP}`, hint: NO_ROUTE_HINT },
        { status: 404 }
      );
    jest.useFakeTimers();
    try {
      const dry = await run([...UPLOAD, "--dry-run"], omp, NOTES);
      expect(dry).toEqual({
        code: 0,
        stdout: NOTES_JSON,
        stderr: routeAbsent(`NOT_FOUND: no route for POST ${ROUND_TRIP}; ${NO_ROUTE_HINT}`),
      });
    } finally {
      jest.useRealTimers();
    }
    expect(requests).toEqual([{ method: "POST", path: ROUND_TRIP, body: markdownBody(NOTES) }]);
  });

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
      { method: "POST", path: "/api/v2/issues/DSP-1/artifacts", body: NOTES },
    ]);
  });

  test("the call of a markdown --path file uploads it when the file round trip gives no answer about it", async () => {
    writeFileSync(join(stateDir, "notes.md"), NOTES);
    const argv = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--path", "notes.md"];
    for (const [status, answer] of [
      [405, { code: "METHOD_NOT_ALLOWED", error: "method not allowed" }],
      [413, { code: "REQUEST_TOO_LARGE", error: "request body exceeds 6292480 bytes" }],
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
        { method: "POST", path: "/api/v2/issues/DSP-1/artifacts", body: NOTES },
      ]);
    }
  });

  // If this test fails because it is brittle, delete it.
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
    jest.useFakeTimers();
    try {
      let dry: { code: number; stdout: string; stderr: string } | undefined;
      const answered = run([...UPLOAD, "--dry-run"], omp, NOTES, { dryRunDeadlineMs: 200 }).then(
        (result) => {
          dry = result;
        }
      );
      await turnsUntil("the round trip Dispatch holds", () => requests.length === 1);
      jest.advanceTimersByTime(199);
      await turn();
      expect(dry).toBeUndefined();
      jest.advanceTimersByTime(1);
      await turnsUntil("the dry run's answer at its 200 ms bound", () => dry !== undefined);
      await answered;
      expect(dry).toEqual({
        code: 0,
        stdout: NOTES_JSON,
        stderr: unasked("Dispatch gave no answer within 0.2 s"),
      });
    } finally {
      jest.useRealTimers();
      held.resolve(keptText(NOTES));
    }
  });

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

  test("an upload's dry run of a short blank text asks the round trip and passes", async () => {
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

  const askOnIssue = ["ask", "--issue", "DSP-1"];
  const twoChoices = "Which should we do?\n\n- Ship Friday\n- Wait until Monday";
  const postedAsks = () =>
    requests.filter(({ method, path }) => method === "POST" && path.endsWith("/asks"));

  test("ask sends a question that lists choices without --option", async () => {
    const argv = [...askOnIssue, "--question", twoChoices];
    const dry = await run([...argv, "--dry-run"], omp);
    expect(dry.code, dry.stdout).toBe(0);
    expect(JSON.parse(dry.stdout)).toEqual({ issue: "DSP-1", question: twoChoices });
    expect(postedAsks()).toEqual([]);

    const call = await run(argv, omp);
    expect(call.code, call.stdout).toBe(0);
    const posts = postedAsks();
    expect(posts).toHaveLength(1);
    expect(posts[0]?.body).toHaveProperty("question", twoChoices);
    expect(posts[0]?.body).not.toHaveProperty("options");
  });

  test("ask refuses an overlong question before looking up the dashboard origin", async () => {
    extraDashboardOrigin = "https://board.example.test";
    const argv = ["ask", "--ref", `${extraDashboardOrigin}/issues/DSP-1`, "--question"];
    const valid = await run([...argv, "When can the release ship?"], omp);
    expect(valid.code, valid.stdout).toBe(0);
    expect(postedAsks()).toHaveLength(1);
    expect(userAgents.length).toBeGreaterThan(1);
    userAgents.length = 0;

    const call = await run([...argv, "x".repeat(1001)], omp);
    expect(call.code, call.stdout).toBe(2);
    expect(call.stdout).toMatch(/^- .*1001 UTF-16 .*1000/m);
    expect(userAgents).toEqual([]);
  });

  test("ask sends the choices supplied by repeated --option flags", async () => {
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
    expect(dry).toEqual(call);
  });

  test("request-approval refuses a 1001-unit summary before sending a request", async () => {
    const argv = ["request-approval", "--issue", "DSP-1", "--summary"];
    const summary = `${"x".repeat(999)}😀`;
    const call = await run([...argv, summary], omp);
    expect(requests).toEqual([]);
    expect(call.code, call.stdout).toBe(2);
    expect(call.stdout).toMatch(
      /^- The summary is 1001 UTF-16 units\. Shorten it to 1000 or fewer\./m
    );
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

  test("a failed write is asked again under its key in a call of its own, and the state keeps nothing of the keyed layer", async () => {
    const message = ["message", "--issue", "DSP-1", "--body", "Deliverable landed."];
    const stalled = keyedDispatch(1);
    const { code, stdout } = await withRetryWaits(
      stalled.fetchImpl,
      (fetchImpl) => run(message, omp, "", { fetchImpl }),
      async (waits) => {
        const pause = DISPATCH_WRITE_RETRY.pausesMs[0] ?? 0;
        await turnsUntil(
          "the client waiting to ask the write again after its failed attempt",
          () => waits.ended() || (stalled.keys.length === 1 && waits.waiting(pause, pause))
        );
        jest.advanceTimersByTime(pause + LATE_TIMER_MS);
      }
    );
    expect(code, stdout).toBe(0);
    expect(stalled.keys).toHaveLength(2);
    expect(stalled.keys[1]).toBe(stalled.keys[0] ?? "");
    const state = JSON.parse(
      readFileSync(join(stateDir, "sessions", "ses-1", "state.json"), "utf-8")
    );
    expect(Object.keys(state).sort()).toEqual(["advice", "follows", "pictures"]);
  });

  test("a failed write is asked again under its key with no /healthz read, whatever an earlier call of the session saw", async () => {
    const origin = `http://127.0.0.1:${server.port}`;
    const file = join(stateDir, "sessions", "ses-1", "state.json");
    mkdirSync(join(stateDir, "sessions", "ses-1"), { recursive: true });
    const keyedLayer = { [origin]: new Date(Date.now() - 10 * 60_000).toISOString() };
    writeFileSync(file, JSON.stringify({ advice: [], pictures: [], follows: [], keyedLayer }));
    nextProcess("ses-1");
    const stalled = keyedDispatch(1);

    const { code } = await withRetryWaits(
      stalled.fetchImpl,
      (fetchImpl) =>
        run(["message", "--issue", "DSP-1", "--body", "Deliverable landed."], omp, "", {
          fetchImpl,
        }),
      async (waits) => {
        const pause = DISPATCH_WRITE_RETRY.pausesMs[0] ?? 0;
        await turnsUntil(
          "the client waiting to ask the write again after its failed attempt",
          () => waits.ended() || (stalled.keys.length === 1 && waits.waiting(pause, pause))
        );
        jest.advanceTimersByTime(pause + LATE_TIMER_MS);
      }
    );

    expect(code).toBe(0);
    expect(stalled.keys).toHaveLength(2);
    expect(stalled.keys[1]).toBe(stalled.keys[0] ?? "");
    expect(stalled.probes).toEqual([]);
    expect(JSON.parse(readFileSync(file, "utf-8"))).not.toHaveProperty("keyedLayer");
  });

  for (const { argv, route, other, shown } of [
    {
      argv: ["issue", "--project", "ACME", "--title", "This call's title", "--force"],
      route: "POST /api/v2/issues",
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

  describe("a control character in an answer of the server", () => {
    const sent = "One\u001b[2K\u0007\u009b31m\u007f\rtwo\tthree";
    const shown = "One\\u001b[2K\\u0007\\u009b31m\\u007f\\u000dtwo\tthree";
    const read = ["read", "--issue", "DSP-3"];
    const changing = (path: string, changed: Record<string, string>) =>
      (async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = new Request(input, init);
        const answer = await fetch(request);
        if (new URL(request.url).pathname !== path) return answer;
        return Response.json({ ...((await answer.json()) as object), ...changed });
      }) as typeof fetch;
    const answering = (changed: Record<string, string>) =>
      changing("/api/v2/issues/DSP-3", changed);

    test("is printed in a visible form", async () => {
      const { code, stdout, stderr } = await run(read, omp, "", {
        fetchImpl: answering({ title: sent }),
      });
      expect(code, stderr).toBe(0);
      expect(stdout).toContain(`Title: ${shown}\nKey: DSP-3\n`);
    });

    test("is printed in a visible form in a refusal and in a warning", async () => {
      const refused = await run(read, omp, "", {
        fetchImpl: (async () =>
          Response.json(
            { code: "INVALID_QUERY", error: sent },
            { status: 400 }
          )) as unknown as typeof fetch,
      });
      expect(refused.code).toBe(1);
      expect(refused.stdout).toContain(shown);
      const warned = await run(read, omp, "", { fetchImpl: answering({ key: sent }) });
      expect(warned.stderr).toContain(`so ${shown}'s repository is unknown`);
    });

    test("is visible in the file that holds an output too long to print", async () => {
      const { stdout } = await run(
        read,
        { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "ses-1" },
        "",
        { fetchImpl: answering({ title: `${sent}${"x".repeat(30_000)}` }) }
      );
      const file = /\/\S+\.md/.exec(stdout)?.[0] ?? "";
      expect(readFileSync(file, "utf8")).toContain(`Title: ${shown}xxx`);
    });

    describe("in a stored text", () => {
      const stored = `# A plan\r\n\n${sent}\n\tindented \u{1f469}\u200d\u{1f4bb}\n`;
      const document = ["doc-read", "--issue", "DSP-5", "--artifact", "spec"];
      const fetchImpl = changing("/api/v1/artifacts/doc-5/text", {
        markdown: stored,
        sha256: sent,
      });

      test("doc-read prints a document as stored, so it can be saved again unchanged", async () => {
        const { code, stdout } = await run(document, omp, "", { fetchImpl });
        expect(code, stdout).toBe(0);
        const read = stdout.slice(0, stdout.indexOf("\n\nDocument token:"));
        expect(stdout.slice(read.length)).toContain(`Content: sha256:${shown}`);
        expect(stdout.slice(read.length)).not.toMatch(/(?![\t\n])\p{Cc}/u);

        const saved = await run([...UPLOAD, "--force"], omp, read);
        expect(saved.code, saved.stdout).toBe(0);
        expect(
          requests.find(
            ({ method, path }) => method === "POST" && path === "/api/v2/issues/DSP-1/artifacts"
          )?.body
        ).toMatchObject({ content: stored });
      });

      test("doc-read shows the same character outside the stored text", async () => {
        const { stdout } = await run(document, omp, "", {
          fetchImpl: changing("/api/v1/artifacts/doc-5/text", {
            markdown: "\u007f",
            sha256: "\u007f",
          }),
        });
        expect(stdout).toStartWith("\u007f\n\n");
        expect(stdout).toContain("Content: sha256:\\u007f\n");
      });

      test("doc-read shows it on a terminal", async () => {
        const { stdout } = await run(document, omp, "", { fetchImpl, terminal: true });
        expect(stdout).toStartWith(`# A plan\r\n\n${shown}\n\tindented \u{1f469}\u200d\u{1f4bb}\n`);
      });

      test("doc-read prints an uploaded file as stored, with --as-of too, and shows it on a terminal", async () => {
        const file = "/api/v1/artifacts/doc-5/versions/1";
        const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = new Request(input, init);
          const { pathname } = new URL(request.url);
          if (pathname === file) {
            return new Response(stored, { headers: { "Content-Type": "text/plain" } });
          }
          const answer = await fetch(request);
          if (pathname !== "/api/v2/issues/DSP-5") return answer;
          const issue = (await answer.json()) as { artifacts: object[] };
          const artifacts = issue.artifacts.map((artifact) => ({
            ...artifact,
            name: sent,
            kind: "file",
            versions: [{ number: 1 }],
          }));
          return Response.json({ ...issue, artifacts });
        }) as typeof fetch;
        const { code, stdout } = await run(document, omp, "", { fetchImpl });
        expect(code, stdout).toBe(0);
        expect(stdout).toStartWith(`File ${shown}: text/plain, version 1`);
        expect(stdout).toEndWith(`\n\n${stored}`);
        expect((await run(document, omp, "", { fetchImpl, terminal: true })).stdout).toContain(
          `\n\n# A plan\r\n\n${shown}\n\tindented`
        );

        const at = "2026-12-01T00:00:00Z";
        const fetchAt = (async (input: RequestInfo | URL, init?: RequestInit) => {
          const answer = await fetchImpl(input, init);
          answer.headers.set(DISPATCH_AS_OF_HEADER, at);
          return answer;
        }) as typeof fetch;
        const past = await run([...document, "--as-of", at], omp, "", { fetchImpl: fetchAt });
        expect(past.stdout).toMatch(/^Left out at [^\n]+\nFile /u);
        expect(past.stdout).toContain(`\nFile ${shown}: text/plain, version 1`);
        expect(past.stdout).toEndWith(`\n\n${stored}`);
      });

      test("handoff-read prints a handoff as stored, and shows it on a terminal", async () => {
        const body = '{"note":"\u007f\u009b31m"}\n';
        await run(
          ["handoff-write", "DSP-1", "--phase", "implement", "--body-file", "-"],
          omp,
          body
        );
        const latest = ["handoff-read", "DSP-1", "--phase", "implement"];
        expect((await run(latest, omp)).stdout).toEndWith(`\n${body}`);
        expect((await run(latest, omp, "", { terminal: true })).stdout).toEndWith(
          '\n{"note":"\\u007f\\u009b31m"}\n'
        );
      });
    });

    test("leaves a JSON answer valid and its values the same", async () => {
      const dry = await run(["comment", "--issue", "DSP-3", "--body", sent, "--dry-run"], omp);
      expect(dry.stdout).not.toMatch(/(?!\n)\p{Cc}/u);
      expect(JSON.parse(dry.stdout)).toEqual({ issue: "DSP-3", body: sent });
    });
  });

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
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
        "GET /api/v2/issues/DSP-3",
      ]);
    }
  });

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

    // If this test fails because it is brittle, delete it.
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

  test("one issue read shows both current task waits and drops only the resolved one", async () => {
    const path = "/api/v2/issues/DSP-4/workflow";
    const first = {
      id: "20270101-0000-4000-8000-000000000001",
      task_key: "DSP-4/plan-md#prepare",
      attempt: "20270101-0000-4000-8000-000000000011",
      launch: 1,
      session: "shared-worker",
      waiting_on: "checks/prepare",
      shown_waiting_on: "checks/prepare, as shown",
      wake_at: "2027-01-01T04:00:00Z",
      declared_at: "2027-01-01T02:01:00Z",
      own_job: false,
      current: true,
    };
    const second = {
      id: "20270101-0000-4000-8000-000000000002",
      task_key: "DSP-4/plan-md#document",
      attempt: "20270101-0000-4000-8000-000000000012",
      launch: 2,
      session: "shared-worker",
      waiting_on: "checks/document",
      shown_waiting_on: "checks/document, as shown",
      wake_at: "2027-01-01T05:00:00Z",
      declared_at: "2027-01-01T02:02:00Z",
      own_job: true,
      current: true,
    };
    const stale = {
      ...second,
      id: "20270101-0000-4000-8000-000000000003",
      launch: 1,
      waiting_on: "checks/retired",
      shown_waiting_on: "checks/retired",
      current: false,
    };
    for (const resolved of [false, true]) {
      const taskWaits = [
        stale,
        resolved ? { ...first, current: false, ended_at: "2027-01-01T03:00:00Z" } : first,
        second,
      ];
      const snapshot = {
        issue: "DSP-4",
        people: {
          waits: taskWaits.map((task_wait) => ({
            id: task_wait.id,
            current: task_wait.current,
            task_wait,
          })),
        },
      };
      const fetchImpl = Object.assign(
        async (input: RequestInfo | URL, init?: RequestInit) =>
          new URL(input instanceof Request ? input.url : String(input)).pathname === path
            ? Response.json(snapshot)
            : fetch(input, init),
        { preconnect: fetch.preconnect }
      );
      const plain = await run(["read", "--issue", "DSP-4"], omp, "", { fetchImpl });
      expect(plain.code, plain.stdout).toBe(0);
      const lines = plain.stdout.split("\n");
      for (const wait of [first, second]) {
        const matching = lines.filter((line) => line.includes(wait.id));
        expect(matching).toHaveLength(resolved && wait === first ? 0 : 1);
        for (const line of matching) {
          const job = `own job: ${wait.own_job ? "yes" : "no"}`;
          for (const part of [
            wait.task_key,
            wait.attempt,
            `launch ${wait.launch}`,
            wait.session,
            wait.shown_waiting_on,
            wait.wake_at,
            wait.declared_at,
            job,
          ]) {
            expect(line).toContain(part);
          }
        }
      }
      expect(plain.stdout).not.toContain("checks/retired");
    }
  });

  test("an unavailable task wait read does not look like no waits", async () => {
    for (const status of [404, 503]) {
      const fetchImpl = Object.assign(
        async (input: RequestInfo | URL, init?: RequestInit) =>
          new URL(input instanceof Request ? input.url : String(input)).pathname ===
          "/api/v2/issues/DSP-4/workflow"
            ? Response.json(
                { code: status === 404 ? "NOT_FOUND" : "INTERNAL", error: "workflow read failed" },
                { status }
              )
            : fetch(input, init),
        { preconnect: fetch.preconnect }
      );
      const { code, stdout } = await run(["read", "--issue", "DSP-4"], omp, "", { fetchImpl });
      expect(code, stdout).toBe(0);
      const waitLine = stdout.split("\n").find((line) => line.startsWith("Task waits:"));
      expect(waitLine).toBe(
        status === 404
          ? "Task waits: unavailable"
          : "Task waits: unavailable: INTERNAL: workflow read failed"
      );
    }
  });

  test("one issue read distinguishes retained waits from an unavailable retained read", async () => {
    const retained = {
      id: "retained/17",
      task: "legacy-check",
      kind: "step",
      position: 2,
      attempt: 3,
      claim: "legion-dsp-dsp-4-tester",
      waitingOn: "test results",
      declaredAt: "2027-01-01T02:01:00Z",
      wakeAt: "2027-01-01T04:00:00Z",
    };
    const native = {
      id: "native-19",
      task_key: "DSP-4/plan-md#check",
      attempt: "native-attempt",
      launch: 4,
      session: "new-tester",
      waiting_on: "test results",
      declared_at: "2027-01-01T02:02:00Z",
      wake_at: "2027-01-01T05:00:00Z",
    };
    for (const retainedWaits of [[retained], [], undefined]) {
      const fetchImpl = Object.assign(
        async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = new URL(input instanceof Request ? input.url : String(input));
          if (url.pathname === "/api/v2/issues/DSP-4/workflow") {
            return Response.json({
              issue: "DSP-4",
              people: { waits: [{ current: true, task_wait: native }] },
            });
          }
          if (
            url.pathname === "/api/v2/issues/DSP-4" &&
            url.searchParams.get("include") === "legion"
          ) {
            return Response.json({
              legion: { configured: true, state: null, retained_waits: retainedWaits },
            });
          }
          return fetch(input, init);
        },
        { preconnect: fetch.preconnect }
      );
      const { code, stdout } = await run(["read", "--issue", "DSP-4"], omp, "", { fetchImpl });
      expect(code, stdout).toBe(0);
      expect(stdout).toContain("wait native-19");
      if (retainedWaits?.length) {
        const line = stdout.split("\n").find((entry) => entry.includes("wait retained/17"));
        for (const value of [
          "legacy-check",
          "step 2 attempt 3",
          "legion-dsp-dsp-4-tester",
          "test results",
          "2027-01-01T02:01:00Z",
          "2027-01-01T04:00:00Z",
        ]) {
          expect(line).toContain(value);
        }
      } else {
        expect(stdout).not.toContain("retained/17");
      }
      expect(stdout.includes("Retained waits: unavailable")).toBe(retainedWaits === undefined);
    }
  });

  describe("read --references", () => {
    test("a server that has no mention pages refuses the page in its own words, and the read exits 1", async () => {
      const { code, stdout } = await run(["read", "--issue", "DSP-4", "--references", "in"], omp);

      expect(code, stdout).toBe(1);
      expect(stdout).toContain(`INVALID_QUERY: ${NO_MENTION_PAGES}`);
      expect(stdout).not.toContain("Try again");
      expect(requests.map(({ method, path }) => `${method} ${path}`)).toEqual([
        "GET /api/v2/issues/DSP-4/references",
      ]);
    });

    test("a references flag outside an issue rest page, or a bad offset, is refused before any request", async () => {
      for (const flags of [
        ["--references", "in"],
        ["--ref", "dispatch://DSP-4", "--references", "in"],
        ["--issue", "DSP-4", "--references", "sideways"],
        ["--issue", "DSP-4", "--references", "in", "--offset", "-1"],
        ["--issue", "DSP-4", "--references", "in", "--offset", "1.5"],
        ["--issue", "DSP-4", "--offset", "5"],
        ["--issue", "DSP-4", "--references", "in", "--as-of", "2026-12-01T00:00:00Z"],
        ["--issue", "DSP-4", "--references", "in", "--artifact", "spec"],
      ]) {
        const { code, stdout } = await run(["read", ...flags], omp);

        expect(code, flags.join(" ")).toBe(2);
        expect(stdout, flags.join(" ")).not.toContain("unknown flag");
      }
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
    replyLength = 1;
    const short = await run(read, { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-long-1" });
    const textOf = (stdout: string): string => stdout.slice(0, stdout.indexOf("\n- picture: "));
    const overhead = textOf(short.stdout).length - 1;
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
    expect(claude.stdout.length).toBeLessThanOrEqual(limit + 1);
    const pictureLine = /\n(- picture: [^\n]*)/.exec(claude.stdout)?.[1];
    expect(pictureLine).toBeDefined();
    const marker = /\(the full result, (\d+) characters: (.+)\)$/m.exec(claude.stdout);
    const written = `${text}\n${pictureLine}`;
    expect(marker?.[1]).toBe(String(written.length));
    expect(readFileSync(marker?.[2] ?? "", "utf-8")).toBe(written);
  });

  test("a refused question shows the control characters of a long earlier answer and ends with the command to go on with", async () => {
    const limit = 25_000;
    settledBy = {
      ask: "4b1f0c52-7d0e-4c55-9d5e-0a4f5f0f7c11",
      issue_key: "DSP-2",
      href: "dispatch://DSP-2/ask/4b1f0c52-7d0e-4c55-9d5e-0a4f5f0f7c11",
      question: "May I push\u001b[2K it?",
      chosen: [],
      written: `\u001b[1AYes${"x".repeat(limit)}`,
      answered_at: "2026-10-22T09:12:00Z",
      answered_by: { user: "dana@example.com" },
      other_person: false,
    };
    const { code, stdout } = await run(["ask", "--issue", "DSP-1", "--question", "May I push?"], {
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "ses-long-5",
    });
    expect(code).toBe(1);
    expect(stdout.length).toBeLessThanOrEqual(limit + 1);
    expect(stdout).toContain("\n   Question: May I push\\x1b[2K it?\n   Answer: \\x1b[1AYesxxx");
    expect(stdout).not.toMatch(/(?![\t\n])\p{Cc}/u);
    expect(stdout).toMatch(
      /\n\(the full result, \d+ characters: .+\)\nIf an answer above settles your question, [\s\S]*\ncommand with --force --refusal [0-9a-f]{8}\n$/
    );
    expect(requests.map(({ path }) => path)).not.toContain("/api/v2/issues/DSP-1/asks");
  });

  test("a state write that fails after a cut result still leaves Claude Code's output under the limit", async () => {
    const limit = 25_000;
    const read = ["read", "--message", LONG_THREAD];
    replyLength = limit;
    const dir = join(stateDir, "sessions", "ses-long-4");
    mkdirSync(dir, { recursive: true });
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
    const { code, stdout, stderr } = await run(["message", "--issue", "DSP-1", "--body", "x"], omp);
    expect(code).toBe(2);
    expect(stdout).toBe("");
    expect(stderr).toStartWith("dispatch: ");
    expect(stderr).toContain(join(dir, "state.json"));
    expect(requests).toEqual([]);
  });

  test("a ledger the call cannot be recorded in still reports the call, which Dispatch took", async () => {
    mkdirSync(join(stateDir, "sessions", "ses-1", "results.jsonl"), { recursive: true });
    const { code, stdout } = await run(["message", "--issue", "DSP-1", "--body", "x"], omp);
    expect(code).toBe(0);
    expect(requests.map((request) => request.path)).toContain("/api/v2/issues/DSP-1/messages");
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

  test("doc-read prints the stored markdown, a blank line, then the document's token", async () => {
    const { code, stdout } = await run(["doc-read", "--issue", "DSP-5", "--artifact", "spec"], omp);

    expect(code, stdout).toBe(0);
    const trailer = stdout.indexOf("Document token:");
    expect(trailer, stdout).toBeGreaterThan(-1);
    expect(stdout.slice(0, trailer)).toBe(`${storedCode}\n\n`);
    expect(stdout.slice(trailer)).toBe("Document token: sha256:code\n");
  });

  describe("doc-read --blocks", () => {
    const listing = [
      'Blocks of spec.md, in document order, each indented under the block holding it: id, type, (token; anchored comments and asks), opening words, then typed-block attributes, where each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, "##[", or a control, format or line-separator character prints as one JSON string. A table lists its rows by the index delete_row takes and its cells by the row and the column delete_column takes.',
      "h-1 heading (sha256:h; 0 comments, 0 asks): # Café plan",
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
      '  docs: ["README.md","CONTRIBUTING.md"]',
      "  issue: dispatch://DSP-3",
      '  pull_request: "acme/widgets#41\\nowner: forged"',
      "k-1 check (sha256:k; 0 comments, 0 asks): :::check{#k-1} The page draws the asks. :::",
      '  run: "\\"x\\""',
      '  negative_control: "Draw them\\u000bunsorted."',
      '  ci_check: "##\\u005bgroup]legion"',
      '  program: "\\u001b[2Jcleared"',
      "t-1 table (sha256:t; 0 comments, 1 ask): | # | Line | | | --- | --- | --- | | 1 | Backfill | extra |",
    ];

    const reads = ["/api/v2/issues/DSP-2", "/api/v1/artifacts/doc-2/text"];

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

    // If this test fails because it is brittle, delete it.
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
      expect(requests.map((request) => request.path)).toEqual(["/api/v2/issues/DSP-2"]);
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
        path: "/api/v2/projects",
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

  // If this test fails because it is brittle, delete it.
  test("dispatch search refuses a project that is not a key in the server's wording, sending nothing", async () => {
    const { code, stdout } = await run(["search", "--query", "ok", "--project", "lower"], omp);
    expect(code).toBe(2);
    expect(stdout).toContain(`project is not a project key: ${PROJECT_KEY_RULE}`);
    expect(requests).toEqual([]);
  });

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
    expect(requests).toEqual([{ method: "GET", path: "/api/v2/projects", body: undefined }]);
  });

  test("dispatch doc-edit sends an insert's into as given, and its help names into", async () => {
    const op = {
      op: "insert",
      into: "block:a1",
      markdown: ":::reading{#r1}\nThe agent reads the answer as REST for every service.\n:::",
    };
    let sent: { ops?: unknown } | undefined;
    const fetchImpl = keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
      const request = new Request(input, init);
      const { pathname } = new URL(request.url);
      if (request.method === "POST" && pathname === "/api/v2/artifacts/doc-2/edits") {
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
      '\n        into (text): Use "block:<id>" to insert after the last child'
    );
    expect(help.stdout).toContain(
      '{"op":"insert","into":"block:a1","markdown":":::reading{#r1}\\nThe agent reads the answer as REST for every service.\\n:::"}'
    );
  });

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
      "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads (all but GET /api/v1/agents/{session_id}/stream/history, GET /api/v2/agents/{session_id}/stream/history) and the caller-introspection routes (GET /api/v2/me/invocations/{id}, GET /api/v2/openapi): nothing ran";
    const sent: { method: string; path: string; authorization: string }[] = [];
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
      "/api/v2/issues/DSP-1/messages",
    ]);
    expect(sent.map((one) => one.authorization)).toEqual(sent.map(() => `DPoP ${readToken}`));
  });
});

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
  const trades: string[] = [];
  const accessTokens: string[] = [];
  let dispatch: Bun.Server<undefined>;
  let broker: Bun.Server<undefined>;
  let session: Record<string, string | undefined>;
  beforeAll(() => {
    dispatch = Bun.serve({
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
    broker = Bun.serve({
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
    session = { ...omp, DISPATCH_URL: `http://127.0.0.1:${dispatch.port}` };
  });
  afterAll(() => {
    dispatch?.stop(true);
    broker?.stop(true);
  });
  beforeEach(() => {
    asked.length = 0;
    trades.length = 0;
    accessTokens.length = 0;
    forgetBrokerClients();
  });

  test("reads a route with the session's bearer and prints Dispatch's JSON", async () => {
    const { code, stdout } = await run(["api", "--path", "/api/v1/issues/DSP-1?events=0"], session);
    expect(code).toBe(0);
    expect(JSON.parse(stdout).claim.actor.id).toBe("ses-architect");
    expect(asked).toEqual([
      { method: "GET", path: "/api/v1/issues/DSP-1?events=0", authorization: `Bearer ${TOKEN}` },
    ]);
  });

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

  test("refuses a path that leaves /api/v1, naming it, exit 2, and sends nothing", async () => {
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

describe("the dispatch entry as its own process", () => {
  const entry = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

  async function spawnDispatch(
    argv: readonly string[],
    script = entry
  ): Promise<{ code: number; stdout: string; stderr: string }> {
    const child = Bun.spawn([process.execPath, script, ...argv], {
      cwd: stateDir,
      env: {
        ...CHILD_BUN,
        PATH: process.env["PATH"],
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

  // If this test fails because it is brittle, delete it.
  test("run from source, it names itself as no release in every request's User-Agent", async () => {
    const { code, stdout } = await spawnDispatch(["message", "--issue", "DSP-1", "--body", "hi"]);

    expect(code, stdout).toBe(0);
    expect(userAgents.length).toBeGreaterThan(0);
    expect(new Set(userAgents)).toEqual(new Set([DISPATCH_COMMAND_SOURCE_USER_AGENT]));
  });

  test("a host plugin's bundle names the plugin and its release in every request's User-Agent", async () => {
    const plugin = makeDirectory();
    writeFileSync(
      join(plugin, "package.json"),
      JSON.stringify({ name: "@example/host-plugin", version: "9.8.7" })
    );
    const build = Bun.spawnSync([
      "bash",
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
  const fromFile = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };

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
        path: "/api/v2/projects",
        body: undefined,
      }))
    );
  });

  function brokenConfigDirectory(): string {
    const dir = makeDirectory("broken");
    writeFileSync(join(dir, "envoy.json"), "{not json");
    return dir;
  }

  test("with DISPATCH_HOST set, reads the file ENVOY_CONFIG_FILE names, whatever the harness variables name", async () => {
    const handed = serverConfig(join(stateDir, "handed"));
    const nestedDefault = await run(["projects"], {
      ...fromFile,
      OMP_PROFILE: "other",
      PI_CODING_AGENT_DIR: brokenConfigDirectory(),
      ENVOY_CONFIG_FILE: handed,
    });
    expect(nestedDefault.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
    expect(nestedDefault.code).toBe(0);
    const namedClaude = await run(["projects"], {
      ...fromFile,
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "ses-1",
      CLAUDE_CONFIG_DIR: brokenConfigDirectory(),
      ENVOY_CONFIG_FILE: handed,
    });
    expect(namedClaude.stdout).toBe("CORE Core\nSMOKE684 Smoke\n");
  });

  // If this test fails because it is brittle, delete it.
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
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "ses-1" } });
  });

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
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "subagent-1" } });
  });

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
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "codex-thread-1" } });
  });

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
    const posted = requests.find((request) => request.path === "/api/v2/issues/DSP-1/messages");
    expect(posted?.body).toMatchObject({ actor: { id: "codex-thread-2" } });
  });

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
      .filter((request) => request.path === "/api/v2/issues/DSP-1/messages")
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
      .filter((request) => request.path === "/api/v2/issues/DSP-1/messages")
      .map((request) => (request.body as { actor: { id: string } }).actor.id);
    expect(actors).toEqual(["codex-thread-4", "ses-1"]);
  });

  test("DISPATCH_HOST=codex with no CODEX_THREAD_ID refuses naming it, sending nothing", async () => {
    const { code, stdout, stderr } = await run(["projects"], {
      ...fromFile,
      DISPATCH_HOST: "codex",
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect(stdout).toBe("");
    expect(stderr).toStartWith("dispatch: CODEX_THREAD_ID is not set");
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("with neither DISPATCH_HOST nor CLAUDE_CODE_CHILD_SESSION=1 it refuses naming DISPATCH_HOST, whatever else Claude Code left", async () => {
    const claude = join(stateDir, "claude");
    serverConfig(claude);
    for (const child of [{}, { CLAUDE_CODE_CHILD_SESSION: "0" }]) {
      const { code, stdout, stderr } = await run(["projects"], {
        DISPATCH_URL: undefined,
        DISPATCH_TOKEN: undefined,
        CLAUDE_CODE_SESSION_ID: "subagent-1",
        CLAUDE_CONFIG_DIR: claude,
        ...child,
      });
      expect(stdout).toBe("");
      expect(stderr).toStartWith("dispatch: DISPATCH_HOST is not set.");
      expect(stderr).toContain("From an agent's session, send the command as a bash call.");
      expect(stderr).toContain("set DISPATCH_SESSION_ID to the id of your own session");
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  test("a read refused for no host and no Dispatch leaves standard output empty, so a script takes no refusal for a document", async () => {
    for (const [argv, refusal] of [
      [["doc-read", "--issue", "DSP-1"], "dispatch: DISPATCH_HOST is not set."],
      [["results", "--issue", "DSP-1"], "dispatch: DISPATCH_HOST is not set."],
      [["read", "--issue", "DSP-1"], "dispatch read was not called: no Dispatch is set;"],
      [["search", "--query", "x"], "dispatch search was not called: no Dispatch is set;"],
      [["api", "--path", "/api/v1/projects"], "dispatch api was not called: no Dispatch is set;"],
    ] as const) {
      const { code, stdout, stderr } = await run(argv, {
        DISPATCH_URL: undefined,
        DISPATCH_TOKEN: undefined,
      });
      expect({ code, stdout }, argv[0]).toEqual({ code: 2, stdout: "" });
      expect(stderr, argv[0]).toStartWith(refusal);
    }
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a file location that cannot be worked out is refused naming it, exit 2, sending nothing", async () => {
    for (const [variables, refusal] of [
      [{ XDG_CONFIG_HOME: "rel" }, "XDG_CONFIG_HOME is rel"],
      [{ ENVOY_CONFIG_FILE: "envoy.json" }, "ENVOY_CONFIG_FILE is envoy.json"],
    ] as const) {
      const { code, stdout, stderr } = await run(["projects"], { ...fromFile, ...variables });
      expect(stdout).toBe("");
      expect(stderr).toBe(`dispatch: ${refusal}, which is not an absolute path\n`);
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a missing file prints the notice and exits 2, sending nothing", async () => {
    const { code, stdout, stderr } = await run(["projects"], fromFile);
    expect(stdout).toBe("");
    expect(stderr).toBe(
      `dispatch: no envoy.json at ${join(stateDir, ".config", "legion", "envoy.json")}: Dispatch is off\n`
    );
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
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

    const { code, stdout, stderr } = await run(["projects"], fromFile);

    expect(stdout).toBe("");
    expect(stderr).toBe(
      `dispatch: no envoy.json at ${join(stateDir, ".config", "legion", "envoy.json")}: Dispatch is off; ${old} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/\n`
    );
    expect(code).toBe(2);
    expect(existsSync(marker)).toBe(false);
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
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
      `dispatch: warning: ${old} is not read: mkdir -p ${shellQuote(join(stateDir, ".envoy"))} && mv ${shellQuote(old)} ${shellQuote(join(stateDir, ".envoy", "envoy.json"))}\nCORE Core\nSMOKE684 Smoke\n`
    );
    expect(code).toBe(0);
  });

  // If this test fails because it is brittle, delete it.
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

    const { code, stdout, stderr } = await run(["projects"], {
      ...fromFile,
      OMP_PROFILE: "work",
      PI_CODING_AGENT_DIR: profile,
    });

    const chosen = join(profile, "envoy.json");
    expect(stdout).toBe("");
    expect(stderr).toBe(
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
    const { code, stdout, stderr } = await run(["projects"], {
      ...fromFile,
      ENVOY_CONFIG_FILE: file,
    });
    expect(stdout).toBe("");
    expect(stderr).toBe(`dispatch: ${file} sets dispatch.enabled to false: Dispatch is off\n`);
    expect(code).toBe(2);
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a file that names no Dispatch server, and no DISPATCH_URL, names the file and exits 2, sending nothing", async () => {
    const dir = join(stateDir, "envoy-only");
    mkdirSync(dir, { recursive: true });
    const file = join(dir, "envoy.json");
    for (const contents of [
      { envoy: { enabled: true, natsUrls: ["nats://nats.internal.example:4222"] } },
      { dispatch: { token: fixtureSecret("file") } },
    ]) {
      writeFileSync(file, JSON.stringify(contents));
      const { code, stdout, stderr } = await run(["projects"], {
        ...fromFile,
        ENVOY_CONFIG_FILE: file,
      });
      expect(stdout).toBe("");
      expect(stderr).toBe(
        `dispatch: ${file} names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off\n`
      );
      expect(code).toBe(2);
    }
    expect(requests).toEqual([]);
  });

  test("DISPATCH_TOKEN_FILE with no DISPATCH_URL says the shell lost it, not that envoy.json is missing, and exits 2, sending nothing", async () => {
    const tokenFile = join(stateDir, "DISPATCH_TOKEN");
    writeFileSync(tokenFile, `${TOKEN}\n`);
    const chosen = join(stateDir, "profile", "envoy.json");
    for (const variables of [
      { DISPATCH_TOKEN_FILE: tokenFile },
      { DISPATCH_TOKEN_FILE: tokenFile, DISPATCH_URL: "" },
    ]) {
      const { code, stdout, stderr } = await run(["whoami"], {
        ...fromFile,
        ENVOY_CONFIG_FILE: chosen,
        ...variables,
      });
      expect(stdout).toBe("");
      expect(stderr).toBe(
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
  const LISTENER_TOKEN = fixtureSecret("envoy");
  const withListener = {
    ...omp,
    ENVOY_URL: `http://127.0.0.1:${server.port}`,
    ENVOY_TOKEN: LISTENER_TOKEN,
  };
  const message = ["message", "--issue", "DSP-1", "--body", "hello"];
  const listed = (topics: readonly string[]) => () =>
    Response.json({ session_id: "ses-1", machine_id: "m", dir: "/", topics });
  const recordingListener = (answer: () => Response) => {
    const heard: { path: string; authorization: string | null }[] = [];
    const listener = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch(request) {
        heard.push({
          path: new URL(request.url).pathname,
          authorization: request.headers.get("Authorization"),
        });
        return answer();
      },
    });
    onTestFinished(() => {
      listener.stop(true);
    });
    return { url: `http://127.0.0.1:${listener.port}`, heard };
  };

  test("a write names its issue only when the listener says none of the session's topics covers it", async () => {
    for (const [label, answer, noted] of [
      ["its own topic alone", listed(["notifications.agent.ses-1"]), true],
      [
        "the issue",
        listed(["notifications.agent.ses-1", "notifications.dispatch.issue.DSP.DSP-1.>"]),
        false,
      ],
      ["every Dispatch event", listed(["notifications.dispatch.>"]), false],
      ["no record", () => Response.json({ error: "not found" }, { status: 404 }), true],
      ["a listener error", () => Response.json({ error: "down" }, { status: 500 }), false],
    ] as const) {
      interests = answer;
      requests.length = 0;
      const { code, stdout } = await run(message, withListener);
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
    const { code, stdout } = await run(message, omp);
    expect(code).toBe(0);
    expect(stdout).not.toContain("not subscribed");
    expect(requests.some((request) => request.path.startsWith("/v1/interests/"))).toBe(false);
  });

  test("with no login for the listener, a write lands without the note and sends the listener nothing", async () => {
    const listener = recordingListener(listed([]));
    const { code, stdout } = await run(message, { ...omp, ENVOY_URL: listener.url });
    expect(listener.heard).toEqual([]);
    expect(code).toBe(0);
    expect(stdout).toStartWith("Posted message message-1");
    expect(stdout).not.toContain("not subscribed");
  });

  test("with a login that cannot be minted, a write lands without the note and sends the listener nothing", async () => {
    onTestFinished(forgetBrokerClients);
    const listener = recordingListener(listed([]));
    const { code, stdout } = await run(message, {
      ...omp,
      ENVOY_URL: listener.url,
      AGENT_SECRETS_URL: "http://broker.test",
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: join(stateDir, "absent"),
    });
    expect(listener.heard).toEqual([]);
    expect(code).toBe(0);
    expect(stdout).toStartWith("Posted message message-1");
    expect(stdout).not.toContain("not subscribed");
  });

  test("a listener that refuses the session's login leaves the write reported as written, without the note", async () => {
    for (const status of [401, 403]) {
      const listener = recordingListener(() =>
        Response.json({ error: "unauthorized" }, { status })
      );
      const { code, stdout } = await run(message, { ...withListener, ENVOY_URL: listener.url });
      expect([status, code, stdout]).toEqual([
        status,
        0,
        expect.stringMatching(/^Posted message message-1/),
      ]);
      expect(stdout).not.toContain("not subscribed");
      expect(listener.heard).toEqual([
        { path: "/v1/interests/ses-1", authorization: `Bearer ${LISTENER_TOKEN}` },
      ]);
    }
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
      expect([label, stdout.split(line).length - 1]).toEqual([label, named ? 2 : 0]);
      expect(requests.filter((request) => request.path === "/v1/interests/ses-1")).toHaveLength(1);
    }
  });

  test("a listener read that throws leaves the landed write reported as written", async () => {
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
    expect(requests.some((request) => request.path === "/api/v2/issues/DSP-1/messages")).toBe(true);
  });

  test("a write answered KEY_COMMITTED exits 0 with one line saying to read it back", async () => {
    const fetchImpl = keyedLayer(
      async (input: RequestInfo | URL, init?: RequestInit) =>
        String(input).endsWith("/api/v2/issues/DSP-1/messages")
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
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v2\/issues\/DSP-1\/messages was made, but its answer was lost on the way back \(KEY_COMMITTED\), so this command cannot print what it made: read it back with `dispatch read`, or with the matching list for something it created\.$/
      ),
    ]);
  });

  const answered = "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c";
  test.each([
    { argv: ["comment", "--reply-to", answered], read: "--comment" },
    { argv: ["comment", "--issue", "DSP-1", "--reply-to", answered], read: "--comment" },
    { argv: ["message", "--in-reply-to", answered], read: "--message" },
    { argv: ["message", "--issue", "DSP-1", "--in-reply-to", answered], read: "--message" },
  ])(
    "an answer that landed with its own answer lost exits 0 and names the read: $argv",
    async ({ argv, read }) => {
      const fetchImpl = keyedLayer(
        async (input: RequestInfo | URL, init?: RequestInit) => {
          const request = new Request(input, init);
          if (!/^\/api\/v[12]\//.test(new URL(request.url).pathname)) return fetch(request);
          return request.method === "GET"
            ? Response.json({
                comment: {
                  id: answered,
                  issue_key: null,
                  artifact_id: null,
                  author: { kind: "user", id: "alice" },
                  body: "Is the dashboard still down?",
                  reply_to: null,
                  deliveries: [],
                },
                message: { id: answered, issue_key: null, deliveries: [] },
                replies: [],
              })
            : Response.json(
                { code: "KEY_COMMITTED", error: "the write landed and its answer was lost" },
                { status: 409 }
              );
        },
        { judged: (response) => response.ok || response.status === 409 }
      ) as typeof fetch;

      const { code, stdout } = await run([...argv, "--body", "On it."], withListener, "", {
        fetchImpl,
      });

      expect(code).toBe(0);
      expect(stdout).toContain("(KEY_COMMITTED)");
      expect(stdout.trim()).toEndWith(
        `dispatch read ${read} ${answered} reads the conversation back.`
      );
      expect(ledger("ses-1").at(-1)).toMatchObject({
        details: { landed_without_answer: "KEY_COMMITTED" },
      });
    }
  );

  test("an answer to a definition that landed with its own answer lost exits 0 and names the same command", async () => {
    const fetchImpl = keyedLayer(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = new Request(input, init);
        if (!/^\/api\/v[12]\//.test(new URL(request.url).pathname)) return fetch(request);
        return request.method === "GET"
          ? Response.json({ code: "NOT_FOUND", error: "comment not found" }, { status: 404 })
          : Response.json(
              { code: "KEY_COMMITTED", error: "the write landed and its answer was lost" },
              { status: 409 }
            );
      },
      { judged: (response) => response.ok || response.status === 409 }
    ) as typeof fetch;

    const { code, stdout } = await run(
      ["comment", "--reply-to", answered, "--body", "It means a rule."],
      withListener,
      "",
      { fetchImpl }
    );

    expect(code).toBe(0);
    expect(stdout).toContain("(KEY_COMMITTED)");
    expect(stdout).toContain("run the same command with the same text again");
    expect(stdout).not.toContain("dispatch read");
    expect(ledger("ses-1").at(-1)).toMatchObject({
      details: { landed_without_answer: "KEY_COMMITTED" },
    });
  });

  test("an answer Dispatch kept no copy of is a landing for a write, and for a call that writes nothing a line to run it again", async () => {
    const notKept = (status: number) =>
      Response.json(
        { code: "ANSWER_NOT_KEPT", error: "Dispatch kept no copy of this answer" },
        { status, headers: { "Idempotency-Replayed": "?1" } }
      );
    const checkKeys: (string | null)[] = [];
    const fetchImpl = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = new Request(input, init);
      const { pathname } = new URL(request.url);
      if (request.method === "POST" && pathname === "/api/v2/issues") return notKept(201);
      if (request.method === "POST" && pathname === "/api/v2/projects/DSP/related-searches") {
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
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v2\/issues was made, but Dispatch gives no copy of its answer, which was too large to keep or holds a comment or a message that was deleted, or a document version name a delete replaced \(ANSWER_NOT_KEPT\), so this command cannot print what it made: read it back with `dispatch read`, or with the matching list for something it created\.$/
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
        /^POST http:\/\/127\.0\.0\.1:\d+\/api\/v2\/projects\/DSP\/related-searches\?include=other_projects wrote nothing, and Dispatch kept no copy of its answer \(ANSWER_NOT_KEPT\), so this command has no answer to print: run it again, which asks under a new key\.$/
      ),
    ]);
    expect(checkKeys).toHaveLength(2);
    expect(new Set(checkKeys).size).toBe(2);
  });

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
    const creating = (refuse: boolean) =>
      keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
        const { pathname } = new URL(String(input));
        if (pathname === "/api/v2/projects/DSP/architecture-sources") {
          return Response.json({ items: [], total: 0, limit: 200, offset: 0 });
        }
        if (pathname === "/api/v2/issues" && init?.method === "POST") {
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

describe("cliRefusals", () => {
  const fromFile = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
  const refusal = (stdout: string, command: string | null) => {
    const end = stdout.indexOf("\n");
    return [{ line: end === -1 ? stdout : stdout.slice(0, end), command }];
  };
  const lineBoundary = /\r\n|[\n\r\u2028\u2029]/;

  function devices(oldDirectory: string, across: boolean): DeviceOf {
    return async (directory) => {
      if (!existsSync(directory)) return undefined;
      return across && directory === oldDirectory ? 2 : 1;
    };
  }

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("each usage refusal is a refusal of no command (exit 2)", async () => {
    const off = join(stateDir, "off.json");
    writeFileSync(off, JSON.stringify({ dispatch: { enabled: false } }));
    const unknown = await run(["frobnicate"], omp);
    expect(unknown.code).toBe(2);
    expect(unknown.stdout).toStartWith("dispatch: ");
    expect(cliRefusals(unknown.stdout)).toEqual(refusal(unknown.stdout, null));
    const cases: [string, readonly string[], Record<string, string | undefined>][] = [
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
      const { code, stdout, stderr } = await run(argv, env);
      expect(code, name).toBe(2);
      expect(stdout, name).toBe("");
      expect(stderr, name).toStartWith("dispatch: ");
      expect(cliRefusals(stderr), name).toEqual(refusal(stderr, null));
    }
    expect(requests).toEqual([]);
  });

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
      const { code, stdout, stderr } = await run(["projects"], env);
      expect(code, name).toBe(2);
      expect(stdout, name).toBe("");
      expect(stderr, name).toContain(`; ${old} is not read: mkdir -p `);
      expect(cliRefusals(stderr), name).toEqual(refusal(stderr, null));
    }
    expect(requests).toEqual([]);
  });

  test("a host the command does not accept is refused by name, with the three it accepts", async () => {
    const { code, stdout, stderr } = await run(["projects"], {
      DISPATCH_HOST: "opencode",
      DISPATCH_SESSION_ID: "ses-1",
    });
    expect(code).toBe(2);
    expect(stdout).toBe("");
    expect(stderr).toBe('dispatch: DISPATCH_HOST is "opencode", not omp, claude or codex.\n');
    expect(requests).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a session state the CLI cannot read is a refusal (exit 2)", async () => {
    const corrupt = join(stateDir, "sessions", "ses-1");
    mkdirSync(corrupt, { recursive: true });
    writeFileSync(join(corrupt, "state.json"), "{not json");
    const unreadable = await run(["doc-read", "--issue", "DSP-1"], omp);
    expect(unreadable.code).toBe(2);
    expect(unreadable.stdout).toBe("");
    expect(cliRefusals(unreadable.stderr)).toEqual(refusal(unreadable.stderr, null));

    stateDir = makeDirectory();
    writeFileSync(join(stateDir, "sessions"), "a file where the directory goes");
    const unlisted = await run(["doc-read", "--issue", "DSP-1"], omp);
    expect(unlisted.code).toBe(2);
    expect(unlisted.stdout).toBe("");
    expect(unlisted.stderr).toStartWith("dispatch: ENOTDIR: ");
    expect(cliRefusals(unlisted.stderr)).toEqual(refusal(unlisted.stderr, null));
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

  test("a carriage return inside a warning starts no line of its own", () => {
    expect(formatDispatchWarning("a\rb\nc")).toBe("dispatch: warning: a\rb\ndispatch: warning: c");
  });

  // If this test fails because it is brittle, delete it.
  test("checkout warnings keep their category for every physical line boundary", async () => {
    for (const [name, separator] of [
      ["LF", "\n"],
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
      expect(refused.stdout, name).toBe("");
      expect(refused.stderr, name).toStartWith(warning);
      const genuine = refused.stderr.slice(warning.length);
      expect(genuine, name).toBe(`dispatch: no envoy.json at ${missing}: Dispatch is off\n`);
      for (const line of genuine.split(lineBoundary)) {
        expect(line, name).not.toStartWith("dispatch: warning: ");
      }
      expect(cliRefusals(refused.stderr), name).toEqual(refusal(genuine, null));
      expect(cliRefusals(`${genuine}${warning}`), name).toEqual(refusal(genuine, null));
      expect(requests, name).toEqual([
        { method: "GET", path: "/api/v2/projects", body: undefined },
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
        expect(stdout, name).toBe("");
        expect(stderr, name).toStartWith("dispatch: /");
        expect(stderr, name).toContain(phrase);
        expect(stderr, name).toEndWith(
          kind === "chosen-file missing-server"
            ? "names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off\n"
            : "sets dispatch.enabled to false: Dispatch is off\n"
        );
        expect(cliRefusals(stderr), name).toEqual(refusal(stderr, null));
      }
    }
    expect(requests).toEqual([]);
  });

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

  // If this test fails because it is brittle, delete it.
  test("each produced move notice preserves genuine refusals", async () => {
    const home = makeDirectory("space path");
    const cwd = join(home, "checkout");
    mkdirSync(cwd);
    const oldDirectory = join(home, ".config", "opencode");
    mkdirSync(oldDirectory, { recursive: true });
    writeFileSync(join(oldDirectory, "envoy.json"), "{}");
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

  // If this test fails because it is brittle, delete it.
  test("an early refusal is logged when the call knows its session, with no request", async () => {
    const cases: [string, readonly string[], Record<string, string | undefined>, string][] = [
      ["an unknown flag", ["message", "--issue", "X", "--isue", "Y"], omp, "dispatch_message"],
      ["an unknown command", ["frobnicate"], omp, "dispatch"],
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
      const { code, stdout, stderr } = await run(argv, env);
      expect(code, name).toBeGreaterThan(0);
      const logged = ledger("ses-1");
      expect(
        logged.map((line) => line.tool),
        name
      ).toEqual([tool]);
      expect(logged[0]?.error, name).toBe(`${stdout}${stderr}`.trimEnd());
      expect(cliRefusals(`${logged[0]?.error}\n`), name).toHaveLength(1);
    }
    expect(requests).toEqual([]);
  });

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

  test("keeps the last lines that a result names, and writes them to the full result too", () => {
    const written: string[] = [];
    const out = fitOutput(
      `${"x".repeat(200)}\nrun it again\nwith --force`,
      [],
      ["note"],
      120,
      (full) => {
        written.push(full);
        return "/state/out/full.md";
      },
      "run it again\nwith --force"
    );
    expect(out.length).toBeLessThanOrEqual(120);
    expect(out).toEndWith(
      "\n(the full result, 226 characters: /state/out/full.md)\nrun it again\nwith --force\nnote"
    );
    expect(written).toEqual([`${"x".repeat(200)}\nrun it again\nwith --force`]);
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
