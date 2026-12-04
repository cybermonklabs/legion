import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { readdirSync } from "node:fs";
import { useQuery } from "@tanstack/react-query";
import { cleanup, screen } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { createElement, type ReactElement } from "react";

import {
  AnswerNotKeptError,
  ApiError,
  api,
  createApiClient,
  NetworkError,
  RequestTimeoutError,
  UnreadableAnswerError,
} from "../api/client";
import {
  capturedAnswer,
  capturedAnswerRows,
  capturedDirectories,
  capturedPath,
  capturedProblems,
  checkedCapture,
  readCapturedFile,
} from "./captured-answers";
import { checkAnswer, documentHolds, GITHUB_PROXY_ROUTE, problemLine } from "./contract";
import { artifact, uploadedArtifact } from "./fake-answers/artifacts";
import { whoami } from "./fake-answers/auth";
import { pullRequest } from "./fake-answers/github";
import { createdIssue, issue, patchedIssue } from "./fake-answers/issues";
import { reportedStepRun } from "./fake-answers/steps";
import { apiV1Ended } from "./fake-answers/v1-issues";
import { onFakeClock, settle } from "./fake-clock";
import {
  checkHeldAnswer,
  defaultAnswers,
  failTransport,
  type HeldAnswer,
  heldAnswerOf,
  received,
  routesNoDocumentHolds,
  serve,
  serveBody,
  serveDynamic,
  serveError,
  serveGitHub,
  serveHeld,
  serveHeldBody,
  serveHeldGitHub,
  serveReplay,
  serveRouterRefusal,
  serveStream,
  serveV1,
  takeRecordedProblems,
} from "./fake-server";
import { renderWithQueries } from "./query-provider";
import { runningPage } from "./running-page";

// The fake server (`fake-server.ts`) is every unit test's Dispatch: each answer it sends is held to
// its route's contract as it is sent. A row here that plants an answer outside the contract takes
// the problem it planted (`takeRecordedProblems`), which the preload would otherwise fail it with.

afterEach(cleanup);

/** What `pending` settled with: its value, or what it rejected with. */
function outcome(pending: Promise<unknown>): Promise<unknown> {
  return pending.then(
    (value) => value,
    (error: unknown) => error
  );
}

/** Every answer the `fake-answers/` modules export, a builder by its default value, each named by
 *  its module and export; and each export that is neither a builder nor a named answer, which no
 *  check could read. */
async function fakeAnswerExports(): Promise<{
  answers: { answer: HeldAnswer; where: string }[];
  unreadable: string[];
}> {
  const directory = new URL("./fake-answers/", import.meta.url);
  const answers: { answer: HeldAnswer; where: string }[] = [];
  const unreadable: string[] = [];
  for (const file of readdirSync(directory)
    .filter((name) => name.endsWith(".ts"))
    .sort()) {
    // The module list is the directory's own, read at run time, so each module is loaded by name.
    const module = (await import(new URL(file, directory).href)) as Record<string, unknown>;
    for (const [name, value] of Object.entries(module)) {
      const where = `fake-answers/${file} ${name}`;
      const answer = heldAnswerOf(value);
      if (answer === undefined) unreadable.push(where);
      else answers.push({ answer, where });
    }
  }
  return { answers, unreadable };
}

/** Every answer the fake server holds: its default answers and every `fake-answers/` export. */
async function everyHeldAnswer(): Promise<{
  answers: { answer: HeldAnswer; where: string }[];
  unreadable: string[];
}> {
  const exported = await fakeAnswerExports();
  return {
    answers: [
      ...defaultAnswers.map((answer) => ({
        answer,
        where: `default answer ${answer.method.toUpperCase()} ${answer.route}`,
      })),
      ...exported.answers,
    ],
    unreadable: exported.unreadable,
  };
}

/** A count as the summary prints it: none is no measure, so it prints as `UNKNOWN`. */
function counted(count: number): string {
  return count === 0 ? "UNKNOWN" : String(count);
}

test("every answer the fake server holds matches its route's contract", async () => {
  const { answers, unreadable } = await everyHeldAnswer();
  expect(
    unreadable,
    "exports of fake-answers/ that are neither a builder nor a named answer"
  ).toEqual([]);
  const checked = { github: 0, v1: 0, v2: 0 };
  const problems: string[] = [];
  for (const { answer, where } of answers) {
    const { against, problems: found } = checkHeldAnswer(answer);
    if (against === "/api/v2") checked.v2 += 1;
    if (against === "/api/v1") checked.v1 += 1;
    if (against === "proxy-contract.json") checked.github += 1;
    problems.push(...found.map((problem) => `${where}: ${problemLine(problem)}`));
  }
  console.log(
    `fake server: checked ${counted(checked.v2 + checked.v1)} answers against the OpenAPI ` +
      `documents (${counted(checked.v2)} /api/v2, ${counted(checked.v1)} /api/v1)`
  );
  console.log(
    `fake server: checked ${counted(checked.github)} GitHub proxy answers against proxy-contract.json`
  );
  expect(problems).toEqual([]);
  expect(checked.v2, "answers checked against the /api/v2 document").toBeGreaterThan(0);
  expect(checked.v1, "answers checked against the /api/v1 document").toBeGreaterThan(0);
  expect(checked.github, "answers checked against proxy-contract.json").toBeGreaterThan(0);
});

test("the routes no document holds are a list that only shrinks", async () => {
  for (const { method, reason, route } of routesNoDocumentHolds) {
    console.log(`fake server: no document holds ${method.toUpperCase()} ${route}: ${reason}`);
  }
  const listed = new Set(routesNoDocumentHolds.map(({ method, route }) => `${method} ${route}`));
  const { answers } = await everyHeldAnswer();
  const unlisted = answers
    .filter(
      ({ answer }) =>
        answer.route !== GITHUB_PROXY_ROUTE &&
        !documentHolds(answer.method, answer.route) &&
        !listed.has(`${answer.method} ${answer.route}`)
    )
    .map(({ answer, where }) => `${where}: ${answer.method.toUpperCase()} ${answer.route}`);
  expect(unlisted, "handler routes no document holds and the list does not name").toEqual([]);
  const heldNow = routesNoDocumentHolds
    .filter(({ method, route }) => documentHolds(method, route))
    .map(({ method, route }) => `${method.toUpperCase()} ${route}`);
  expect(heldNow, "listed routes a document now holds, which leave the list").toEqual([]);

  // A test that serves such a route fails, naming it.
  serve("get", "/auth/nowhere" as never, { ok: true } as never);
  expect(takeRecordedProblems()).toEqual([
    "GET /auth/nowhere 200 /: no document holds this route, and routesNoDocumentHolds does not name it",
  ]);
});

/** The name in the captured answers' table of each JSON file under `path`, at any depth: the
 *  directory's name, then the file's path there. */
function jsonFilesUnder(directory: string, path: string): string[] {
  return readdirSync(new URL(`../${path}`, import.meta.url), { recursive: true })
    .map(String)
    .filter((name) => name.endsWith(".json"))
    .map((name) => `${directory}/${name}`)
    .sort();
}

test("every captured answer under web/src is read through its route's schema", async () => {
  const rows = Object.entries(capturedAnswerRows);
  const directories = Object.entries(capturedDirectories);
  const builders = new Map(
    (await fakeAnswerExports()).answers.map(({ answer, where }) => [where, answer])
  );
  const failures = rows
    .filter(([file]) => !directories.some(([directory]) => file.startsWith(`${directory}/`)))
    .map(([file]) => `${file}: its row names no directory of captured answers`);
  const total = { files: 0, read: 0, replaced: 0 };
  const lines: string[] = [];
  const empty: string[] = [];
  for (const [directory, path] of directories) {
    const files = jsonFilesUnder(directory, path);
    const counts = { files: files.length, read: 0, replaced: 0 };
    for (const file of files) {
      if (capturedAnswerRows[file] === undefined) {
        failures.push(`${capturedPath(file)}: no row of captured-answers.ts names it`);
      }
    }
    for (const [file, row] of rows.filter(([file]) => file.startsWith(`${directory}/`))) {
      const where = capturedPath(file);
      if ("builder" in row) {
        // The builder's default value is read through its route's schema in place of the file.
        counts.replaced += 1;
        if (files.includes(file)) failures.push(`${where}: a builder replaced it, yet it is there`);
        const held = builders.get(row.builder);
        if (held === undefined) {
          failures.push(
            `${where}: its row names ${row.builder}, which fake-answers/ does not hold`
          );
        } else {
          const found = checkHeldAnswer(held).problems;
          failures.push(...found.map((problem) => `${where}'s builder: ${problemLine(problem)}`));
        }
      } else if (!files.includes(file)) {
        failures.push(`${where}: its row names a file that is gone`);
      } else {
        const found = capturedProblems(row, readCapturedFile(file));
        if (found.length === 0) counts.read += 1;
        failures.push(...found.map((problem) => `${where}: ${problemLine(problem)}`));
      }
    }
    if (counts.files === 0) empty.push(path);
    total.files += counts.files;
    total.read += counts.read;
    total.replaced += counts.replaced;
    lines.push(
      `captured answers in ${path}: ${counts.read} read through their routes' schemas, ` +
        `${counts.replaced} replaced by typed builders, ${counted(counts.files)} JSON files`
    );
  }
  console.log(
    `captured answers: ${total.read} read through their routes' schemas, ${total.replaced} ` +
      `replaced by typed builders, ${counted(total.files)} JSON files`
  );
  for (const line of lines) console.log(line);
  expect(failures).toEqual([]);
  expect(empty, "directories of captured answers that hold no JSON file").toEqual([]);
});

test("a changed field type fails and names the route and the field", () => {
  const me = defaultAnswers.find(({ method, route }) => method === "get" && route === "/api/v2/me");
  expect(me).toBeDefined();
  if (me === undefined) return;
  expect(checkAnswer({ ...me, headers: {} })).toEqual([]);
  const changed = { ...me, body: { ...(me.body as object), scopes: "person approve p0" } };
  expect(checkAnswer({ ...changed, headers: {} }).map(problemLine)).toEqual([
    "GET /api/v2/me 200 /scopes: must be array,null",
  ]);

  // A captured answer: a member of its route's answer, read through that member's schema.
  const planning = "dashboard/legion-issue/planning.json";
  const captured = capturedAnswer(planning);
  expect(() => checkedCapture(planning, { ...captured, runs_revision: "0" })).toThrow(
    `${capturedPath(planning)} is not what its route answers:\n` +
      "GET /api/v2/issues/{key} 200 /runs_revision: must be integer"
  );

  // A member builder's default value, read through the member's schema.
  const run = heldAnswerOf(reportedStepRun);
  expect(run).toBeDefined();
  if (run === undefined) return;
  expect(checkHeldAnswer(run).problems).toEqual([]);
  const changedRun = { ...run, body: { ...reportedStepRun(), step: "2" } };
  expect(checkHeldAnswer(changedRun).problems.map(problemLine)).toEqual([
    "GET /api/v2/issues/{key}/step-tasks 200 /step: must be integer",
  ]);
});

test("an answer a test serves outside its schema fails that test, and the page gets a 500", async () => {
  serve("get", "/api/v2/issues/{key}", { ...issue(), title: 5 } as never);
  const read = await outcome(api.getIssueSummary("CORE-1"));
  expect(read).toBeInstanceOf(ApiError);
  expect(read).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual(["GET /api/v2/issues/{key} 200 /title: must be string"]);
});

/** `body` as the text of JSON in three pieces, cut at its quarter and its half. */
function inPieces(body: unknown): [string, string, string] {
  const text = JSON.stringify(body);
  const quarter = Math.floor(text.length / 4);
  const half = Math.floor(text.length / 2);
  return [text.slice(0, quarter), text.slice(quarter, half), text.slice(half)];
}

// The client's deadline is on Dispatch's silence, not on the download (`__tests__/client.test.ts`):
// headers that arrive in time start a body that may take as long as the line needs.
test("a JSON answer in chunks that keep arriving is read whole at its end", async () => {
  await onFakeClock(async () => {
    const answer = issue({ title: "Slow line" });
    const [first, second, third] = inPieces(answer);
    const stream = serveStream("get", "/api/v2/issues/{key}");
    const read = outcome(api.getIssueSummary("CORE-1"));
    await settle();
    expect(received({ route: "/api/v2/issues/{key}" })).toHaveLength(1);
    jest.advanceTimersByTime(29_000);
    stream.head();
    stream.write(first);
    await settle();
    // Past the 30 s the request started, but each chunk starts the wait for the next again.
    jest.advanceTimersByTime(20_000);
    stream.write(second);
    await settle();
    jest.advanceTimersByTime(20_000);
    stream.write(third);
    stream.end();
    expect(await read).toEqual(answer);
  });
});

test("a JSON answer whose chunks stop past the deadline times the read out", async () => {
  await onFakeClock(async () => {
    const [first] = inPieces(issue());
    const stream = serveStream("get", "/api/v2/issues/{key}");
    const read = outcome(api.getIssueSummary("CORE-1"));
    await settle();
    stream.head();
    stream.write(first);
    await settle();
    jest.advanceTimersByTime(30_000);
    expect(await read).toBeInstanceOf(RequestTimeoutError);
  });
});

test("a JSON answer in chunks whose whole has a wrong field type is recorded at its end", async () => {
  const stream = serveStream("get", "/api/v2/issues/{key}");
  const read = outcome(api.getIssueSummary("CORE-1"));
  const [first, second, third] = inPieces({ ...issue(), title: 5 });
  stream.head();
  stream.write(first);
  stream.write(second);
  stream.write(third);
  stream.end();
  // The 200 went out with the head, so the page reads the body; the problem fails the row.
  expect(await read).toMatchObject({ title: 5 });
  expect(takeRecordedProblems()).toEqual(["GET /api/v2/issues/{key} 200 /title: must be string"]);
});

/** A page of one document's title: what it reads, `GET /api/v2/artifacts/{id}`, while it is out,
 *  and what it could not read. */
function DocumentTitle({ id }: { id: string }): ReactElement {
  const read = useQuery({ queryFn: () => api.getArtifact(id), queryKey: ["artifact", id] });
  if (read.isError) return createElement("p", null, "The document could not be read");
  if (read.data === undefined) return createElement("p", null, "Reading the document");
  return createElement("h1", null, read.data.name);
}

test("a held request is seen before its answer, and its answer is checked when released", async () => {
  const held = serveHeld("get", "/api/v2/artifacts/{id}");
  renderWithQueries(createElement(DocumentTitle, { id: "artifact-1" }));
  const request = await held.arrived();
  expect(request).toMatchObject({ method: "GET", path: "/api/v2/artifacts/artifact-1" });
  expect(received({ route: "/api/v2/artifacts/{id}" })).toEqual([request]);
  expect(screen.getByText("Reading the document")).toBeInTheDocument();
  held.release(artifact({ name: "spec.md" }));
  expect(await screen.findByRole("heading", { name: "spec.md" })).toBeInTheDocument();
  cleanup();

  const wrong = serveHeld("get", "/api/v2/artifacts/{id}");
  renderWithQueries(createElement(DocumentTitle, { id: "artifact-2" }));
  await wrong.arrived();
  wrong.release({ ...artifact(), name: 5 } as never);
  expect(await screen.findByText("The document could not be read")).toBeInTheDocument();
  expect(takeRecordedProblems()).toEqual(["GET /api/v2/artifacts/{id} 200 /name: must be string"]);
});

test("a refusal's Retry-After reaches the client as the wait it asks for", async () => {
  serveError(
    "post",
    "/api/v2/issues",
    409,
    { code: "KEY_IN_FLIGHT", error: "running" },
    { headers: { "Retry-After": "2" } }
  );
  const refused = await outcome(api.createIssue({ project: "CORE", title: "x" }, { key: "k-1" }));
  expect(refused).toBeInstanceOf(ApiError);
  expect(refused).toMatchObject({ code: "KEY_IN_FLIGHT", retryAfterMs: 2_000, status: 409 });
});

// A whole-list read at an instant (`readWhole` in `api/whole-list.ts`) sends the instant the first
// answer names in `Dispatch-As-Of` with every later page, and reads the whole list again at the
// present when a later page names in `Dispatch-As-Of-Absent` a member its views draw.
test("a whole-list read takes Dispatch-As-Of and Dispatch-As-Of-Absent from its answers", async () => {
  const instant = "2026-12-01T09:00:00.000000Z";
  const rows = [artifact({ id: "artifact-1" }), artifact({ id: "artifact-2", name: "notes.md" })];
  // Each answer names its instant; a later page names the drawn member the cut cannot give.
  serve(
    "get",
    "/api/v2/issues/{key}/artifacts",
    ({ query }) =>
      query.offset === undefined
        ? { items: [rows[0]], limit: 1, offset: 0, total: 2 }
        : { items: [rows[1]], limit: 1, offset: 1, total: 2 },
    {
      headers: {
        "Dispatch-As-Of": instant,
        "Dispatch-As-Of-Absent": "/items/0/approval/documents",
      },
    }
  );
  expect(await api.listArtifacts("CORE-1")).toEqual(rows);
  expect(received({ route: "/api/v2/issues/{key}/artifacts" }).map(({ query }) => query)).toEqual([
    {},
    { as_of: instant, offset: "1" },
    {},
    { offset: "1" },
  ]);
});

test("a Dispatch-As-Of that is not the declared type fails naming the route and the header", async () => {
  serve(
    "get",
    "/api/v2/issues/{key}/artifacts",
    { items: [], limit: 50, offset: 0, total: 0 },
    { headers: { "Dispatch-As-Of": "yesterday" } }
  );
  expect(await outcome(api.listArtifacts("CORE-1"))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual([
    'GET /api/v2/issues/{key}/artifacts 200 header Dispatch-As-Of: must match format "date-time"',
  ]);
});

/** A sleep that returns at once and records each wait it was asked for. */
function recordedSleep(): { sleep: (ms: number) => Promise<void>; waits: number[] } {
  const waits: number[] = [];
  return {
    sleep: async (ms) => {
      waits.push(ms);
    },
    waits,
  };
}

// While a release rolls out, the older process answers a route only the newer serves with the
// router's `404 NO_ROUTE`, and the page sends the same request again (`api/client.test.ts`).
test("a router's NO_ROUTE and then the route's 201 land the POST once, after two sends", async () => {
  serve("post", "/api/v2/issues", createdIssue({ key: "CORE-7" }));
  serveRouterRefusal("post", "/api/v2/issues", "NO_ROUTE", { once: true });
  // The page's own transport, with the no-route wait recorded rather than slept.
  const wait = recordedSleep();
  const client = createApiClient(undefined, undefined, wait.sleep);
  const input = { project: "CORE", title: "Ship the widgets" };
  expect(await client.createIssue(input, { key: "write-1" })).toMatchObject({ key: "CORE-7" });
  expect(wait.waits).toHaveLength(1);
  expect(
    received({ method: "post", route: "/api/v2/issues" }).map(({ body, idempotencyKey }) => ({
      body,
      idempotencyKey,
    }))
  ).toEqual([
    { body: input, idempotencyKey: "write-1" },
    { body: input, idempotencyKey: "write-1" },
  ]);
});

test("a router refusal is checked against the document's global codes", async () => {
  serveRouterRefusal("post", "/api/v2/issues", "NO_SUCH_GUARD", { once: true });
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, { key: "k-2" }))
  ).toMatchObject({ status: 500 });
  serveRouterRefusal("post", "/api/v2/issues", "HOST_MISMATCH", { once: true, status: 403 });
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, { key: "k-3" }))
  ).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual([
    "POST /api/v2/issues 500 /code: components.x-refusal-codes lists no NO_SUCH_GUARD",
    "POST /api/v2/issues 403 /code: components.x-refusal-codes lists HOST_MISMATCH at 421, not 403",
  ]);
});

test("a replayed refusal at the success status is checked as a refusal", async () => {
  serveReplay("post", "/api/v2/issues", 201, {
    code: "ANSWER_NOT_KEPT",
    error: "answer too large",
  });
  const landed = await outcome(api.createIssue({ project: "CORE", title: "x" }, { key: "k-4" }));
  expect(landed).toBeInstanceOf(AnswerNotKeptError);
  expect(landed).toMatchObject({ code: "ANSWER_NOT_KEPT", status: 201 });

  serveReplay("post", "/api/v2/issues", 201, { code: "NOT_FOUND", error: "answer too large" });
  expect(
    await outcome(api.createIssue({ project: "CORE", title: "x" }, { key: "k-5" }))
  ).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual([
    'POST /api/v2/issues 201 /code: the operation\'s x-refusal-codes maps NOT_FOUND to 404, not "*"',
  ]);
});

test("an ordinary 201 is checked against its own schema", async () => {
  serve("post", "/api/v2/issues", createdIssue({ key: "CORE-8" }));
  const input = { project: "CORE", title: "Ship the widgets" };
  expect(await api.createIssue(input, { key: "k-6" })).toMatchObject({ key: "CORE-8" });

  serve("post", "/api/v2/issues", { ...createdIssue(), title: 5 } as never);
  expect(await outcome(api.createIssue(input, { key: "k-7" }))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual(["POST /api/v2/issues 201 /title: must be string"]);
});

test("a file download is served in its own media type", async () => {
  const png = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
  serveBody("get", "/api/v2/artifacts/{id}/versions/{number}", {
    body: png,
    contentType: "image/png",
  });
  expect(await api.getArtifactVersion("artifact-1", 3)).toMatchObject({
    mime: "image/png",
    version: 3,
  });

  serveBody("get", "/api/v2/artifacts/{id}/versions/{number}", {
    body: "# Notes\n",
    contentType: "text/markdown",
  });
  const markdown = await api.getArtifactVersion("artifact-1", 4);
  expect(markdown).toMatchObject({ mime: "text/markdown", version: 4 });
  expect("blob" in markdown ? await markdown.blob.text() : undefined).toBe("# Notes\n");

  serveBody("get", "/api/v2/artifacts/{id}", {
    body: "<html><body>a proxy's page</body></html>",
    contentType: "text/html",
  });
  expect(await outcome(api.getArtifact("artifact-1"))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual([
    "GET /api/v2/artifacts/{id} 200 header Content-Type: the operation declares no text/html at 200",
  ]);
});

test("the server records what it received: the route, the body, the key, the query and headers", async () => {
  serve("patch", "/api/v2/issues/{key}", patchedIssue({ title: "Guarded title" }));
  await api.patchIssue("CORE-1", { title: "Guarded title" }, { key: "write-1" });
  serve("get", "/api/v2/artifacts/{id}", artifact({ blocks: [] }));
  const script = runningPage("/assets/index-current.js");
  try {
    await api.getArtifactBlocks("artifact-1");
  } finally {
    script.remove();
  }
  expect(received({ method: "patch" })).toEqual([
    expect.objectContaining({
      body: { title: "Guarded title" },
      idempotencyKey: "write-1",
      method: "PATCH",
      params: { key: "CORE-1" },
      path: "/api/v2/issues/CORE-1",
      route: "/api/v2/issues/{key}",
    }),
  ]);
  const [read] = received({ route: "/api/v2/artifacts/{id}" });
  expect(read).toMatchObject({
    headers: { "dispatch-web-build": "/assets/index-current.js" },
    method: "GET",
    params: { id: "artifact-1" },
    query: { include: "blocks" },
  });
  expect(read?.idempotencyKey).toBeUndefined();
  expect(read?.body).toBeUndefined();
});

test("the server reads a multipart upload's fields and its file", async () => {
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const file = new File(["# Notes\n\nSecond version.\n"], "notes.md", { type: "text/markdown" });
  const precondition = { document: "sha256:the-version-this-upload-replaces" };
  await api.uploadArtifact(
    { issue: "CORE-1" },
    { file, name: "notes.md", precondition },
    { key: "upload-1" }
  );
  expect(received({ route: "/api/v2/issues/{key}/artifacts" })).toEqual([
    expect.objectContaining({
      body: {
        file: { name: "notes.md", size: file.size, type: "text/markdown" },
        name: "notes.md",
        precondition: JSON.stringify(precondition),
      },
      idempotencyKey: "upload-1",
      method: "POST",
    }),
  ]);
});

test("a /api/v1 answer is checked against the /api/v1 document", async () => {
  const kept = {
    body: { status: "done" },
    method: "PATCH",
    path: "/api/v1/issues/CORE-1",
  } as const;
  serveV1("patch", "/api/v1/issues/{key}", apiV1Ended.body, { status: apiV1Ended.status });
  expect(await outcome(api.send(kept, { key: "kept-1" }))).toMatchObject({
    code: "API_V1_ENDED",
    status: 410,
  });

  serveV1("patch", "/api/v1/issues/{key}", { code: 410, error: "ended" } as never, {
    status: 410,
  });
  expect(await outcome(api.send(kept, { key: "kept-2" }))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual(["PATCH /api/v1/issues/{key} 410 /code: must be string"]);
});

test("a GitHub proxy answer is checked against proxy-contract.json", async () => {
  serveGitHub("repos/acme/dispatch/pulls/8", pullRequest({ title: "Ship it" }));
  const answer = await api.githubRest("repos/acme/dispatch/pulls/8");
  expect(await answer.json()).toMatchObject({ state: "open", title: "Ship it" });

  serveGitHub("repos/acme/dispatch/contents/README.md", pullRequest());
  expect(await outcome(api.githubRest("repos/acme/dispatch/contents/README.md"))).toMatchObject({
    status: 500,
  });
  expect(takeRecordedProblems()).toEqual([
    "GET /api/github/rest/repos/acme/dispatch/contents/README.md 200 /: the GitHub proxy forwards no such path",
  ]);
  expect(received({ route: GITHUB_PROXY_ROUTE }).map(({ params }) => params)).toEqual([
    { path: "repos/acme/dispatch/pulls/8" },
    { path: "repos/acme/dispatch/contents/README.md" },
  ]);
});

// What the client does with no Dispatch answer (`__tests__/client.test.ts`): a fetch that fails, a
// proxy's page, and a body Dispatch never sends at that status - an `ANSWER_NOT_KEPT` at 201
// without the replay header, which the client reads as the resource itself.
test("a transport fault is no Dispatch answer, and is neither checked nor refused", async () => {
  const input = { project: "CORE", title: "x" };
  failTransport("post", "/api/v2/issues", "failed fetch", { once: true });
  expect(await outcome(api.createIssue(input, { key: "k-9" }))).toBeInstanceOf(NetworkError);
  failTransport(
    "post",
    "/api/v2/issues",
    { status: 200, text: "<html>502</html>" },
    { once: true }
  );
  expect(await outcome(api.createIssue(input, { key: "k-10" }))).toBeInstanceOf(
    UnreadableAnswerError
  );
  const notKept = { code: "ANSWER_NOT_KEPT", error: "answer too large" };
  failTransport("post", "/api/v2/issues", { json: notKept, status: 201 }, { once: true });
  expect(await api.createIssue(input, { key: "k-11" })).toEqual(notKept as never);
  expect(takeRecordedProblems()).toEqual([]);
  expect(received({ route: "/api/v2/issues" })).toHaveLength(3);
});

test("a serve whose answer has a wrong field type does not compile", async () => {
  // @ts-expect-error `title` is a string in the document, so a number is refused at the call
  serve("post", "/api/v2/issues", { ...createdIssue(), title: 5 });
  const input = { project: "CORE", title: "Five" };
  expect(await outcome(api.createIssue(input, { key: "k-8" }))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual(["POST /api/v2/issues 201 /title: must be string"]);
});

test("serveDynamic answers per request with its own status and headers, and checks every answer", async () => {
  let calls = 0;
  serveDynamic("get", "/api/v2/issues/{key}", ({ params }) => {
    calls += 1;
    return calls === 1
      ? { body: { code: "ISSUE_NOT_FOUND", error: `${params.key} missing` }, status: 404 }
      : { body: issue({ key: params.key, title: "Found on retry" }) };
  });
  expect(await outcome(api.getIssueSummary("CORE-9"))).toMatchObject({
    code: "ISSUE_NOT_FOUND",
    status: 404,
  });
  expect(await api.getIssueSummary("CORE-9")).toMatchObject({
    key: "CORE-9",
    title: "Found on retry",
  });

  serveDynamic("get", "/api/v2/issues/{key}", () => ({
    body: { ...issue(), title: 5 } as never,
  }));
  expect(await outcome(api.getIssueSummary("CORE-9"))).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual(["GET /api/v2/issues/{key} 200 /title: must be string"]);
});

test("serveHeldBody holds a non-JSON download until released and checks its media type", async () => {
  const held = serveHeldBody("get", "/api/v2/artifacts/{id}/versions/{number}");
  const download = api.getArtifactVersion("artifact-1", 3);
  const request = await held.arrived();
  expect(request).toMatchObject({
    method: "GET",
    path: "/api/v2/artifacts/artifact-1/versions/3",
  });
  held.release({
    body: new Uint8Array([137, 80, 78, 71]),
    contentType: "image/png",
  });
  expect(await download).toMatchObject({ mime: "image/png", version: 3 });

  const wrong = serveHeldBody("get", "/api/v2/artifacts/{id}");
  const failed = outcome(api.getArtifact("artifact-1"));
  await wrong.arrived();
  wrong.release({ body: "<html>bad</html>", contentType: "text/html" });
  expect(await failed).toMatchObject({ status: 500 });
  expect(takeRecordedProblems()).toEqual([
    "GET /api/v2/artifacts/{id} 200 header Content-Type: the operation declares no text/html at 200",
  ]);
});

test("serveHeldGitHub holds a GitHub proxy read until released and checks it against proxy-contract.json", async () => {
  const held = serveHeldGitHub("repos/acme/dispatch/pulls/8");
  const read = api.githubRest("repos/acme/dispatch/pulls/8");
  const request = await held.arrived();
  expect(request).toMatchObject({
    method: "GET",
    params: { path: "repos/acme/dispatch/pulls/8" },
    route: GITHUB_PROXY_ROUTE,
  });
  held.release(pullRequest({ title: "Held PR" }));
  expect(await (await read).json()).toMatchObject({ state: "open", title: "Held PR" });
});

test("failTransport can drop a response body and fault a GitHub proxy read", async () => {
  const input = { project: "CORE", title: "x" };
  failTransport(
    "post",
    "/api/v2/issues",
    { bodyError: new TypeError("network error"), status: 201 },
    { once: true }
  );
  expect(await outcome(api.createIssue(input, { key: "k-drop" }))).toBeInstanceOf(NetworkError);

  failTransport("get", GITHUB_PROXY_ROUTE, "failed fetch", { once: true });
  expect(await outcome(api.githubRest("owner/repo"))).toBeInstanceOf(NetworkError);
  expect(takeRecordedProblems()).toEqual([]);
});
test("serveRouterRefusal carries a given error message and checks it as ErrorBody", async () => {
  serveRouterRefusal("get", "/auth/whoami", "NOT_FOUND", {
    error: "no route for GET /auth/whoami",
    once: true,
  });
  serve("get", "/auth/whoami", whoami());
  const wait = recordedSleep();
  const client = createApiClient(undefined, undefined, wait.sleep);
  expect(await client.whoAmI()).toEqual(whoami());
  expect(wait.waits).toHaveLength(1);
  expect(received({ route: "/auth/whoami" })).toHaveLength(2);
  expect(takeRecordedProblems()).toEqual([]);
});

test("the server answers relative requests when the page moves to another origin", async () => {
  const testWindow = window as unknown as HappyDOMWindow;
  const before = window.location.href;
  testWindow.happyDOM.setURL("https://served.example.test/issues/CORE-1");
  try {
    serve("get", "/auth/whoami", whoami({ login: "bob" }));
    expect(await api.whoAmI()).toMatchObject({ login: "bob" });
    expect(received({ route: "/auth/whoami" })).toHaveLength(1);
  } finally {
    testWindow.happyDOM.setURL(before);
  }
});

test("a test cannot replace fetch or XMLHttpRequest", () => {
  const fetchBefore = globalThis.fetch;
  const xhrBefore = globalThis.XMLHttpRequest;
  expect(() => {
    globalThis.fetch = (() => Promise.reject(new Error("replaced"))) as unknown as typeof fetch;
  }).toThrow();
  expect(() => spyOn(globalThis, "fetch")).toThrow();
  expect(() => {
    globalThis.XMLHttpRequest = class {} as unknown as typeof XMLHttpRequest;
  }).toThrow();
  expect(() => spyOn(globalThis, "XMLHttpRequest")).toThrow();
  expect(globalThis.fetch).toBe(fetchBefore);
  expect(globalThis.XMLHttpRequest).toBe(xhrBefore);
});
