/** The page the question-map scenario of the load test replays, captured in a real browser: issue
 *  A's Conversation over the page graph of e2e/question-map-fixture.ts, opened by a person who
 *  signed in through the production cookie sign-in, with every request the page sends from its
 *  navigation on, written as `trace.json` for `loadgen page-scenario-build`
 *  (packages/envoy/loadtest/capture-pages.sh runs it once for each build it compares).
 *
 *  It runs only where DISPATCH_E2E_PAGE_CAPTURE=1 selects it, under DISPATCH_E2E_SIGNIN=oidc and
 *  DISPATCH_E2E_PROCESSES=2 (e2e/harness-signin.ts), and reads, when its row starts:
 *  DISPATCH_E2E_PAGE_GRAPH, the path of `map-page-seed.json`, whose graph the seeded one must
 *  equal; DISPATCH_E2E_CAPTURE_ARM, `main` or `candidate`; DISPATCH_E2E_CAPTURE_COMMIT, the
 *  40-hex commit the server and its web app were built from; and DISPATCH_E2E_CAPTURE_OUT, the
 *  directory the trace is copied into. DISPATCH_E2E_QUESTION_MAP_SHAPE is `ci` or unset: the
 *  graph is written in the CI shape alone.
 *
 *  Request and socket times use Chromium's monotonic clock. The browser clock and HTTP cache
 *  must stay unchanged so the trace preserves the page's request timing and cached responses.
 *
 *  Beside the graph's ids, the trace's `ids` names the two actors a request may name: the
 *  signed-in login as `me`, and the session the seed writes as (`WRITER_SESSION`) as `writer`.
 *
 *  The trace holds no cookie, header, token or callback code: the recorder reads none of them,
 *  and the row fails, writing nothing, if a request of the page load carries the sign-in's `code`
 *  or `state`, which would mean the load signed in again.
 *
 *  @stack real The production cookie sign-in through the dev OIDC issuer on two processes, the
 *  server's settlement of the four block asks and its question-map answers to each text the page
 *  draws, which only the server gives.
 */
import { copyFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { baseUrl, e2eAgentToken } from "./api";
import {
  drawnHref,
  field,
  type MapRequest,
  recordMapRequests,
  seedQuestionPage,
  shownTexts,
} from "./question-map-fixture";
import { type BrowserContext, expect, type Page, test } from "./test";
import { expectQueriesSettled, LOAD_QUIET_MS, watchApiRequests } from "./traffic";

const SIGN_IN_NEXT = "/settings";

const MAP_PATH = "/api/v1/references/questions";

const WRITER_SESSION = "e2e-seed";

interface CaptureInputs {
  readonly arm: "main" | "candidate";
  readonly commit: string;
  readonly graph: string;
  readonly out: string;
}

function captureInputs(): CaptureInputs {
  const value = (name: string): string => {
    const given = process.env[name];
    if (given === undefined || given === "") {
      throw new Error(
        `${name} is not set. packages/envoy/loadtest/capture-pages.sh sets it for each build it ` +
          "captures; packages/envoy/loadtest/README.md says what each input is."
      );
    }
    return given;
  };
  const shape = process.env.DISPATCH_E2E_QUESTION_MAP_SHAPE;
  if (shape !== undefined && shape !== "" && shape !== "ci") {
    throw new Error(
      `DISPATCH_E2E_QUESTION_MAP_SHAPE is ${JSON.stringify(shape)}: the captured page graph is ` +
        "written in the ci shape alone, so set it to ci or leave it unset."
    );
  }
  const arm = value("DISPATCH_E2E_CAPTURE_ARM");
  if (arm !== "main" && arm !== "candidate") {
    throw new Error(
      `DISPATCH_E2E_CAPTURE_ARM must be main or candidate, not ${JSON.stringify(arm)}`
    );
  }
  const commit = value("DISPATCH_E2E_CAPTURE_COMMIT");
  if (!/^[0-9a-f]{40}$/.test(commit)) {
    throw new Error(
      `DISPATCH_E2E_CAPTURE_COMMIT must be a full 40-hex commit, not ${JSON.stringify(commit)}`
    );
  }
  return {
    arm,
    commit,
    graph: value("DISPATCH_E2E_PAGE_GRAPH"),
    out: value("DISPATCH_E2E_CAPTURE_OUT"),
  };
}

interface SignIn {
  readonly login: string;
  readonly carried: ReadonlySet<string>;
}

async function signInThroughIssuer(context: BrowserContext): Promise<SignIn> {
  const page = await context.newPage();
  const carried = new Set<string>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname !== "/auth/callback") return;
    for (const name of ["code", "state"]) {
      for (const value of url.searchParams.getAll(name)) carried.add(value);
    }
  });
  const callback = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/callback"
  );
  await page.goto(`/auth/start?next=${encodeURIComponent(SIGN_IN_NEXT)}`);
  const answered = await callback;
  const why = answered.status() === 302 ? "" : ` ${await answered.text()}`;
  expect(answered.status(), `/auth/callback answered ${answered.status()}${why}`).toBe(302);
  await expect(page).toHaveURL(new URL(SIGN_IN_NEXT, baseUrl).href);
  await page.close();
  const whoami = await context.request.get("/auth/whoami");
  expect(whoami.status(), "GET /auth/whoami after the sign-in").toBe(200);
  const body: unknown = await whoami.json();
  expect(field(body, "kind"), "the signed-in caller is a person").toBe("user");
  const login = field(body, "login");
  if (typeof login !== "string" || login === "") {
    throw new Error("GET /auth/whoami named no login after the sign-in");
  }
  expect(carried.size, "the callback carried the sign-in's code and state").toBeGreaterThan(0);
  return { carried, login };
}

interface SentRequest {
  readonly start: number;
  end: number | null;
  readonly method: string;
  readonly url: string;
  readonly resourceType: string;
  status: number | null;
  failure: string | null;
  fromCache: boolean;
}

interface OpenedSocket {
  readonly url: string;
  start: number | null;
}

function tracedUrl(url: URL): string {
  return url.host === new URL(baseUrl).host ? `${url.pathname}${url.search}` : url.href;
}

async function recordNetwork(page: Page) {
  const cdp = await page.context().newCDPSession(page);
  const requests: SentRequest[] = [];
  const sockets: OpenedSocket[] = [];
  const requestsById = new Map<string, SentRequest>();
  const socketsById = new Map<string, OpenedSocket>();
  cdp.on("Network.requestWillBeSent", (event) => {
    const previous = requestsById.get(event.requestId);
    if (previous !== undefined && event.redirectResponse !== undefined) {
      previous.status = event.redirectResponse.status;
      previous.end = event.timestamp;
      if (event.redirectResponse.fromDiskCache === true) previous.fromCache = true;
    }
    requestsById.delete(event.requestId);
    const url = new URL(event.request.url);
    if (url.protocol !== "http:" && url.protocol !== "https:") return;
    const sent: SentRequest = {
      end: null,
      failure: null,
      fromCache: false,
      method: event.request.method,
      resourceType: (event.type ?? "Other").toLowerCase(),
      start: event.timestamp,
      status: null,
      url: tracedUrl(url),
    };
    requests.push(sent);
    requestsById.set(event.requestId, sent);
  });
  cdp.on("Network.requestServedFromCache", (event) => {
    const sent = requestsById.get(event.requestId);
    if (sent !== undefined) sent.fromCache = true;
  });
  cdp.on("Network.responseReceived", (event) => {
    const sent = requestsById.get(event.requestId);
    if (sent === undefined) return;
    sent.status = event.response.status;
    if (event.response.fromDiskCache === true) sent.fromCache = true;
  });
  cdp.on("Network.loadingFinished", (event) => {
    const sent = requestsById.get(event.requestId);
    if (sent !== undefined) sent.end = event.timestamp;
  });
  cdp.on("Network.loadingFailed", (event) => {
    const sent = requestsById.get(event.requestId);
    if (sent === undefined) return;
    sent.end = event.timestamp;
    sent.failure = event.errorText;
  });
  cdp.on("Network.webSocketCreated", (event) => {
    const socket: OpenedSocket = { start: null, url: tracedUrl(new URL(event.url)) };
    sockets.push(socket);
    socketsById.set(event.requestId, socket);
  });
  cdp.on("Network.webSocketWillSendHandshakeRequest", (event) => {
    const socket = socketsById.get(event.requestId);
    if (socket !== undefined) socket.start = event.timestamp;
  });
  await cdp.send("Network.enable");
  return { requests, sockets, stop: () => cdp.detach() };
}

function msFrom(origin: number, at: number): number {
  return Math.round((at - origin) * 1_000_000) / 1_000;
}

function carriesSignIn(traced: string, signIn: SignIn): boolean {
  const url = new URL(traced, baseUrl);
  if (url.pathname === "/auth/start" || url.pathname === "/auth/callback") return true;
  const elsewhere = url.host !== new URL(baseUrl).host;
  return ["code", "state"].some((name) =>
    url.searchParams.getAll(name).some((value) => elsewhere || signIn.carried.has(value))
  );
}

// SLOW(>=2s): the real OIDC flow, question settlement and quiet window need a running stack.
test("captures the retained question page with production cookie membership", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const inputs = captureInputs();
  const fileGraph: unknown = JSON.parse(await readFile(inputs.graph, "utf8"));
  if (field(fileGraph, "schema") !== 1) {
    throw new Error(
      `${inputs.graph} is schema ${JSON.stringify(field(fileGraph, "schema"))}; this row reads 1`
    );
  }

  const context = await browser.newContext();
  try {
    const signIn = await signInThroughIssuer(context);
    const world = await seedQuestionPage(true, {
      api: { actor: { id: WRITER_SESSION, kind: "session" }, as: "agent", token: e2eAgentToken },
      defaultAssignee: signIn.login,
    });
    expect(world.graph, `the graph seeded is the graph of ${inputs.graph}`).toEqual(fileGraph);
    const synthetic = [
      world.graph.issue.id,
      ...world.graph.documents.flatMap((entry) => [entry.id, ...entry.blocks]),
      ...world.graph.writes.map((write) => write.id),
    ];
    expect(Object.keys(world.ids).sort(), "the seed names every object of the graph").toEqual(
      synthetic.sort()
    );
    const syntheticOf = new Map<string, string>();
    const named: [string, string][] = [
      ...Object.entries(world.ids),
      ["me", signIn.login],
      ["writer", WRITER_SESSION],
    ];
    for (const [name, real] of named) {
      expect(syntheticOf.get(real), `${real} names one object of the graph`).toBeUndefined();
      syntheticOf.set(real, name);
    }

    const page = await context.newPage();
    const network = await recordNetwork(page);
    const maps = recordMapRequests(page);
    const traffic = watchApiRequests(page);
    const path = `/issues/${world.a.key}/conversation`;
    await page.goto(path);
    await expectQueriesSettled(page, traffic, async () => {
      await shownTexts(page, world.texts);
      for (const text of world.texts) {
        await expect
          .poll(() => drawnHref(page, `${text.kind}:${text.id}`, text.reference), {
            message: `${text.kind} #${text.block} draws its settled ask link`,
          })
          .toBe(text.href);
      }
    });
    await expect
      .poll(() => traffic.quietFor(LOAD_QUIET_MS), {
        message: "the captured page never went quiet, so its load has no settled cost",
        intervals: [100],
        timeout: 30_000,
      })
      .toBe(true);
    await expect
      .poll(() => maps.filter((request) => !request.answered).length, {
        message: "a question-map request the page sent has no answer read",
      })
      .toBe(0);
    await network.stop();

    const navigation = network.requests.find(
      (request) => request.resourceType === "document" && request.url === path
    );
    if (navigation === undefined) throw new Error(`the page sent no document request for ${path}`);
    const origin = navigation.start;

    const answersOf = new Map<string, MapRequest[]>();
    for (const map of maps) {
      const key = `${map.kind} ${map.id}`;
      const queue = answersOf.get(key);
      if (queue === undefined) answersOf.set(key, [map]);
      else queue.push(map);
    }
    const requests = network.requests.map((sent, seq) => {
      const traced = {
        seq,
        start_ms: msFrom(origin, sent.start),
        end_ms: sent.end === null ? null : msFrom(origin, sent.end),
        method: sent.method,
        url: sent.url,
        resource_type: sent.resourceType,
        status: sent.status,
        failure: sent.failure,
        from_cache: sent.fromCache,
      };
      const url = new URL(sent.url, baseUrl);
      if (sent.method !== "GET" || url.pathname !== MAP_PATH) return traced;
      const key = `${url.searchParams.get("kind") ?? ""} ${url.searchParams.get("id") ?? ""}`;
      const answer = answersOf.get(key)?.shift();
      if (answer === undefined) {
        throw new Error(`request ${seq}, a question-map read, is missing from the page's record`);
      }
      return { ...traced, document: answer.document };
    });
    expect(
      [...answersOf.values()].flat().length,
      "every question-map read the page recorded is a request of the trace"
    ).toBe(0);
    const sockets = network.sockets.map((socket) => ({
      url: socket.url,
      start_ms: socket.start === null ? null : msFrom(origin, socket.start),
    }));
    const leaked = [
      ...requests.filter((request) => carriesSignIn(request.url, signIn)).map(({ seq }) => seq),
      ...sockets.filter((socket) => carriesSignIn(socket.url, signIn)).map(() => "socket"),
    ];
    expect(leaked, "requests of the page load that carry the sign-in").toEqual([]);

    const links = await Promise.all(
      world.texts.map(async (text) => ({
        source: syntheticOf.get(text.id) ?? text.id,
        block: text.block,
        drawn_href: await drawnHref(page, `${text.kind}:${text.id}`, text.reference),
        expected_href: text.href,
      }))
    );
    const trace = {
      schema: 1,
      arm: inputs.arm,
      commit: inputs.commit,
      page: path,
      ids: Object.fromEntries(syntheticOf),
      navigation_start_ms: 0,
      requests,
      sockets,
      links,
    };
    const written = test.info().outputPath("trace.json");
    await writeFile(written, `${JSON.stringify(trace, null, 2)}\n`);
    await mkdir(inputs.out, { recursive: true });
    await copyFile(written, join(inputs.out, "trace.json"));
    console.log(
      `question-map-capture ${JSON.stringify({
        arm: inputs.arm,
        map_reads: maps.length,
        requests: requests.length,
        sockets: sockets.length,
      })}`
    );
  } finally {
    await context.close();
  }
});
