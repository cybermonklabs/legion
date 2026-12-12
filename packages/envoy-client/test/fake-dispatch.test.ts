// The v1 fake Dispatch (`fake-dispatch.ts`) answers each route of its table with the status and the
// schema the route's operation declares in the /api/v1 document, held there by the shared `answer`
// helper of `@legion/test-fixtures/contracts` (F-contracts-233 and F-contracts-234). A canned
// answer the document does not declare fails the call, naming the route and the member. A
// pathname no route names is still Dispatch's own no-route 404, and a handler's answer is still
// the handler's own, so a test may serve a malformed answer on purpose.
import { afterEach, describe, expect, test } from "bun:test";
import { type FakeDispatchServer, fakeDispatchFetch, startFakeDispatch } from "./fake-dispatch";
import { routeAnswer } from "./route-answers";

const BASE = "http://dispatch.test";
const HANDOFF_PATH = "/api/v1/issues/LEG-1/handoffs/plan";
const HANDOFF = routeAnswer("POST /api/v1/issues/{key}/handoffs/{phase}", {
  id: "handoff-1",
  issue_key: "LEG-1",
  phase: "plan",
  version: 2,
});

/** The status, the content type and the body text of `response`. */
async function served(response: Response) {
  return {
    status: response.status,
    contentType: response.headers.get("content-type"),
    body: await response.text(),
  };
}

const servers: FakeDispatchServer<unknown>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop();
});

describe("the fake Dispatch answers a route as its operation declares it", () => {
  test("a route whose operation declares only 201 answers 201, as a fetch and over HTTP", async () => {
    const options = { routes: { [HANDOFF_PATH]: HANDOFF } };
    const wanted = {
      status: 201,
      contentType: "application/json;charset=utf-8",
      body: JSON.stringify(HANDOFF),
    };
    const { fetchImpl } = fakeDispatchFetch(options);
    expect(await served(await fetchImpl(`${BASE}${HANDOFF_PATH}`, { method: "POST" }))).toEqual(
      wanted
    );
    const server = startFakeDispatch(options);
    servers.push(server);
    expect(await served(await fetch(`${server.url}${HANDOFF_PATH}`, { method: "POST" }))).toEqual(
      wanted
    );
  });

  test("a route whose operation declares only 204 answers 204 with no body, and refuses one", async () => {
    const path = "/api/v1/artifacts/artifact-1/_test/emptied-task";
    const { fetchImpl } = fakeDispatchFetch({ routes: { [path]: null } });
    expect(await served(await fetchImpl(`${BASE}${path}`, { method: "POST" }))).toEqual({
      status: 204,
      contentType: null,
      body: "",
    });
    const withBody = fakeDispatchFetch({ routes: { [path]: { read: true } } });
    await expect(withBody.fetchImpl(`${BASE}${path}`, { method: "POST" })).rejects.toThrow(
      `POST ${path} (POST /api/v1/artifacts/{id}/_test/emptied-task in the document) answers 204 with no content, and the answer has a body`
    );
  });

  test("a route whose operation declares 200 and 201 answers 200, held to its 200 answer", async () => {
    const path = "/api/v1/comments/comment-1/reply";
    // A delivery is an answer only the 200 declares: the reply route's 201 is the comment written.
    const delivery = routeAnswer(
      "POST /api/v1/comments/{id}/reply",
      { comment_id: "comment-1", target: "session", attempt: 1, delivery: "d-1", state: "sent" },
      200
    );
    const { fetchImpl } = fakeDispatchFetch({ routes: { [path]: delivery } });
    expect(await served(await fetchImpl(`${BASE}${path}`, { method: "POST" }))).toEqual({
      status: 200,
      contentType: "application/json;charset=utf-8",
      body: JSON.stringify(delivery),
    });
    const refused = fakeDispatchFetch({ routes: { [path]: { ...delivery, attempt: "first" } } });
    await expect(refused.fetchImpl(`${BASE}${path}`, { method: "POST" })).rejects.toThrow(
      "/attempt: must be integer"
    );
  });

  test("a route whose operation declares a non-JSON type answers with that type and the text's own bytes, as a fetch and over HTTP", async () => {
    const path = "/api/v1/going/requests/request-1/stream";
    const text = "event: end\ndata: {}\n\n";
    const options = { routes: { [path]: text } };
    const wanted = {
      status: 200,
      contentType: "text/event-stream",
      bytes: Buffer.from(text).toString("base64"),
    };
    const { fetchImpl } = fakeDispatchFetch(options);
    const server = startFakeDispatch(options);
    servers.push(server);
    const responses = [
      ["injected fetch", await fetchImpl(`${BASE}${path}`)],
      ["loopback HTTP", await fetch(`${server.url}${path}`)],
    ] as const;
    const actual = await Promise.all(
      responses.map(async ([mode, answer]) => {
        return {
          mode,
          status: answer.status,
          contentType: answer.headers.get("content-type"),
          bytes: Buffer.from(await answer.arrayBuffer()).toString("base64"),
        };
      })
    );
    expect(actual, `GET ${path}`).toEqual([
      { mode: "injected fetch", ...wanted },
      { mode: "loopback HTTP", ...wanted },
    ]);
    const refused = fakeDispatchFetch({ routes: { [path]: { event: "end" } } });
    await expect(refused.fetchImpl(`${BASE}${path}`)).rejects.toThrow(
      "text/event-stream: the answer is no text"
    );
  });

  test("a route whose operation declares JSON and other types answers a body as the first type that takes it", async () => {
    const path = "/api/v1/artifacts/artifact-1/versions/4";
    const version = routeAnswer("GET /api/v1/artifacts/{id}/versions/{number}", {
      number: 4,
      markdown: "# Spec\n",
    });
    const json = fakeDispatchFetch({ routes: { [path]: version } });
    expect(await served(await json.fetchImpl(`${BASE}${path}`))).toEqual({
      status: 200,
      contentType: "application/json;charset=utf-8",
      body: JSON.stringify(version),
    });
    // A text is no ArtifactVersionText, so application/json refuses it, and
    // application/octet-stream, the first of the other two types in order, takes it.
    const text = fakeDispatchFetch({ routes: { [path]: "# Spec\n" } });
    expect(await served(await text.fetchImpl(`${BASE}${path}`))).toEqual({
      status: 200,
      contentType: "application/octet-stream",
      body: "# Spec\n",
    });
  });

  test("a canned answer its route's schema refuses fails the call, naming the route and the member", async () => {
    const { author: _author, ...withoutAuthor } = HANDOFF as Record<string, unknown>;
    const { fetchImpl } = fakeDispatchFetch({
      routes: { [HANDOFF_PATH]: { ...withoutAuthor, version: "two" } },
    });
    const failure = fetchImpl(`${BASE}${HANDOFF_PATH}`, { method: "POST" });
    await expect(failure).rejects.toThrow(
      `the fake Dispatch's route ${HANDOFF_PATH} answers POST ${HANDOFF_PATH} with an answer the /api/v1 document does not declare`
    );
    await expect(failure).rejects.toThrow("the answer: must have required property 'author'");
    await expect(failure).rejects.toThrow("/version: must be integer");
  });

  test("a route of no operation the document declares fails the call, naming the method and the path", async () => {
    const unknown = fakeDispatchFetch({ routes: { "/api/v1/no-such-route": { ok: true } } });
    await expect(unknown.fetchImpl(`${BASE}/api/v1/no-such-route?limit=1`)).rejects.toThrow(
      "the document declares no operation GET /api/v1/no-such-route"
    );
    // The route's path is an operation's, but not for this method.
    const method = fakeDispatchFetch({ routes: { [HANDOFF_PATH]: HANDOFF } });
    await expect(method.fetchImpl(`${BASE}${HANDOFF_PATH}`, { method: "DELETE" })).rejects.toThrow(
      `the document declares no operation DELETE ${HANDOFF_PATH}`
    );
  });
});

describe("what the fake Dispatch answers without the route table", () => {
  test("a pathname no route names is Dispatch's own no-route 404", async () => {
    const { fetchImpl } = fakeDispatchFetch({ routes: { [HANDOFF_PATH]: HANDOFF } });
    expect(await served(await fetchImpl(`${BASE}/api/v1/issues/LEG-2`))).toEqual({
      status: 404,
      contentType: "application/json;charset=utf-8",
      body: JSON.stringify({ code: "NOT_FOUND", error: "/api/v1/issues/LEG-2" }),
    });
  });

  test("a handler's answer is its own, so a test may serve one no route declares", async () => {
    const page = "<html><body><h1>502 Bad Gateway</h1></body></html>";
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => new Response(page, { status: 502, headers: { "content-type": "text/html" } }),
      routes: { [HANDOFF_PATH]: HANDOFF },
    });
    expect(await served(await fetchImpl(`${BASE}${HANDOFF_PATH}`, { method: "POST" }))).toEqual({
      status: 502,
      contentType: "text/html",
      body: page,
    });
  });
});
