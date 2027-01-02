import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { DispatchEvent, SearchResponse } from "@legion/contracts";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { until } from "@legion/test-fixtures/wait";
import {
  type CreatedIssue,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import { bearerCredential } from "../bearer";
import { DispatchClient, DispatchServiceError, type SearchOptions } from "../dispatch-http";

const PERSON = "alice";
const SESSION = "session-log-and-search-live";
const PROJECT = "LAMP";

const IN_V2_ALONE = ["eligible", "unmet_blockers"];

const asInV1 = (event: DispatchEvent): unknown =>
  event.type.startsWith("issue.")
    ? {
        ...event,
        payload: Object.fromEntries(
          Object.entries(event.payload as object).filter(([name]) => !IN_V2_ALONE.includes(name))
        ),
      }
    : event;

const asked: string[] = [];

const watchedFetch = ((url: RequestInfo | URL, init?: RequestInit) => {
  asked.push(new URL(String(url)).pathname);
  return fetch(url, init);
}) as typeof fetch;

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("event logs and searches read from a real Dispatch", () => {
  let stack: DispatchStack | undefined;
  let client: DispatchClient;
  let issue: CreatedIssue;
  let document: string;

  const { asPerson, asMachine, createIssue, runAs } = dispatchCliLive({
    stack: () => stack,
    session: SESSION,
    person: PERSON,
    spec: "# Spec\n\nThe keeper lights the astrolabe lamp at dusk.\n",
    directories,
  });

  async function cli(command: string, args: readonly string[]): Promise<string> {
    const { code, stdout, stderr } = await runAs(SESSION, command, args);
    if (code !== 0 || stderr !== "") {
      throw new Error(`dispatch ${command} ${args.join(" ")} exited ${code}: ${stderr}${stdout}`);
    }
    return stdout.trimEnd();
  }

  const comment = (body: string): Promise<unknown> =>
    asPerson("POST", `/api/v1/issues/${issue.key}/comments`, { body });

  beforeAll(async () => {
    useRowGuard(600_000);
    stack = await startDispatchStack({ work: directories.stack });
    client = new DispatchClient(stack.url, bearerCredential(stack.token), watchedFetch);
    await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: "Lamp project" });
    issue = await createIssue(PROJECT, "Light the astrolabe lamp");
    await createIssue(PROJECT, "Mend the astrolabe railing");
    for (let count = 1; count <= 6; count++)
      await comment(`The astrolabe lamp burned night ${count}.`);
    const uploaded = await asPerson<{ artifact: { id: string } }>(
      "POST",
      `/api/v1/projects/${PROJECT}/artifacts`,
      { name: "runbook.md", content: "# Runbook\n\nTrim the astrolabe wick.\n" }
    );
    document = uploaded.artifact.id;
    await asPerson("POST", `/api/v1/artifacts/${document}/comments`, { body: "Trim it twice." });
  }, 600_000);

  afterAll(async () => {
    await stack?.stop();
  }, 60_000);

  test("each page of a log holds the events that the v1 route answers, and whether an issue is eligible", async () => {
    asked.length = 0;
    for (const [path, read] of [
      [
        `issues/${issue.key}`,
        (after: number, limit: number) => client.getIssueEvents(issue.key, after, limit),
      ],
      [
        `artifacts/${document}`,
        (after: number, limit: number) => client.getArtifactEvents(document, after, limit),
      ],
    ] as const) {
      const v1 = (after: number, limit: number) =>
        asMachine<DispatchEvent[]>("GET", `/api/v1/${path}/events?after=${after}&limit=${limit}`);
      const whole = await v1(0, 200);
      const last = whole.at(-1)?.seq ?? 0;
      expect(whole.length, path).toBeGreaterThan(1);
      expect(whole.map(({ seq }) => seq)).toEqual(Array.from({ length: last }, (_, at) => at + 1));
      for (const [after, limit] of [
        [0, 200],
        [0, 1],
        [1, 3],
        [last - 1, 10],
        [last, 10],
      ] as const) {
        const events = await read(after, limit);
        expect<unknown>(events.map(asInV1), `${path} after ${after}`).toEqual(
          await v1(after, limit)
        );
      }
    }
    expect(new Set(asked)).toEqual(
      new Set([`/api/v2/issues/${issue.key}/events`, `/api/v2/artifacts/${document}/events`])
    );
  });

  test("each search answers what the v1 route answers, and each refusal says the same", async () => {
    asked.length = 0;
    const measured = { took_ms: 0, search_id: "", filters: {} };
    const addressOf = (query: string, options: SearchOptions): string => {
      const { kind = [], ...rest } = options;
      const asked = new URLSearchParams({ q: query });
      for (const [name, value] of Object.entries(rest)) asked.set(name, String(value));
      for (const named of kind) asked.append("kind", named);
      return `/api/v1/search/results?${asked}`;
    };
    await until(
      "every item that holds the word is found",
      async () => (await client.search("astrolabe")).total >= 9
    );
    for (const [query, options] of [
      ["astrolabe", {}],
      ["astrolabe", { project: PROJECT, limit: 3 }],
      ["astrolabe", { limit: 3, offset: 3 }],
      ["astrolabe", { offset: 40 }],
      ["astrolabe", { kind: ["issue", "document"] }],
      ["railing OR wick", {}],
      ['"astrolabe lamp" -night', { kind: ["comment"] }],
      [issue.key, {}],
      ["sextant", {}],
    ] as const satisfies readonly (readonly [string, SearchOptions])[]) {
      const found = await client.search(query, options);
      const v1 = await asMachine<SearchResponse>("GET", addressOf(query, options));
      expect<unknown>({ ...found, ...measured }, query).toEqual({ ...v1, ...measured });
    }
    expect(new Set(asked)).toEqual(new Set(["/api/v2/search-results"]));

    const refusalOf = (read: Promise<unknown>) =>
      read.then(
        () => "no refusal",
        (error: unknown) =>
          error instanceof DispatchServiceError
            ? { code: error.code, status: error.status, message: error.message }
            : error
      );
    for (const [query, options] of [
      ["x", {}],
      ["y".repeat(5_000), {}],
      ["astrolabe", { project: "lower" }],
    ] as const satisfies readonly (readonly [string, SearchOptions])[]) {
      const refused = await refusalOf(client.search(query, options));
      expect(refused).toMatchObject({ status: 400 });
      expect<unknown>(refused).toEqual(
        await refusalOf(client.readRoute(addressOf(query, options)))
      );
    }
  });

  test("the command reads the log and a search now and as they stood before a later comment", async () => {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const [clock] = await stack.readDatabase<[{ readonly now: Date }]>(
      (database) => database`select now() as now`
    );
    const now = clock.now.toISOString();
    await comment("The astrolabe lamp went out.");

    const present = await cli("read", ["--issue", issue.key, "--events", "3"]);
    const past = await cli("read", ["--issue", issue.key, "--events", "3", "--as-of", now]);
    expect(present).toContain("The astrolabe lamp went out.");
    expect(present).toContain("The astrolabe lamp burned night 6.");
    expect(past).not.toContain("The astrolabe lamp went out.");
    expect(past).toContain("The astrolabe lamp burned night 6.");

    const query = ["--query", "astrolabe lamp", "--kind", "comment"];
    expect(await cli("search", query)).toContain("went out.");
    const then = await runAs(SESSION, "search", [...query, "--as-of", now]);
    expect(`${then.stdout}${then.stderr}`).toMatch(/burned night 6|AS_OF_SEARCH_NOT_FILLED/);
    expect(then.stdout).not.toContain("went out.");
  });
});
