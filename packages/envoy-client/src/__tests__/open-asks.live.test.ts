import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { newDpopKey } from "@legion/cipher-client/dpop";
import {
  type AskWithTrees,
  DISPATCH_AS_OF_ABSENT_HEADER,
  type OpenAsksResponse,
  parseAsOfAbsent,
} from "@legion/contracts";
import type { AskV2 } from "@legion/contracts/dispatch-api-v2";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { Server } from "bun";
import {
  dispatchCliLive,
  type UploadedDocument,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import type { AskRead, OpenAsk, OpenAsks } from "../ask-reads";
import { bearerCredential, type RequestCredential } from "../bearer";
import { ReadCut } from "../dispatch-commands/as-of";
import { askSummary, formatOpenAsksSummary } from "../dispatch-commands/render-item";
import { DispatchClient } from "../dispatch-http";

const PERSON = "alice@example.com";
const ASKER = "session-open-asks-live";
const ACTOR = { kind: "session", id: ASKER } as const;
const MIXED = "ASKMIXED";
const MANY = "ASKMANY";
const CLOSED = "ASKCLOSED";
const TEST_MS = 120_000;
const CALLERS = ["a person", "an agent", "a daemon", "a reader bound to a past time"] as const;

type Caller = (typeof CALLERS)[number];

type OldOpenAsk = NonNullable<OpenAsksResponse["asks"]>[number] & OpenAsk;
type OldOpenAsks = Omit<OpenAsksResponse, "asks"> & { readonly asks: OldOpenAsk[] | null };

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("the asks of a real Dispatch by both addresses", () => {
  let stack: DispatchStack | undefined;
  let broker: Server<undefined> | undefined;
  let credentials: Readonly<Record<Caller, RequestCredential>> | undefined;
  let before = "";
  let missing = "";
  let issue = "";
  let document = "";
  const asks: string[] = [];

  const { asMachine, asPerson, createIssue, runAs } = dispatchCliLive({
    stack: () => stack,
    session: ASKER,
    person: PERSON,
    spec: "# Design\n\nThe design, as it stands.\n",
    directories,
  });

  function held<T>(value: T | undefined): T {
    if (value === undefined) throw new Error("the Dispatch stack did not start");
    return value;
  }

  const clientOf = (caller: Caller, fetchImpl: typeof fetch = fetch): DispatchClient =>
    new DispatchClient(held(stack).url, held(credentials)[caller], fetchImpl, {
      deadlineMs: TEST_MS,
    });

  async function oldRead<T>(caller: Caller, route: string, cut: ReadCut | undefined): Promise<T> {
    const url = new URL(route, held(stack).url);
    if (cut !== undefined) url.searchParams.set("as_of", cut.asOf);
    const headers = await held(credentials)[caller].headers("GET", url.href);
    const response = await fetch(url, { headers });
    const text = await response.text();
    if (!response.ok) throw new Error(`GET ${url.pathname}: ${response.status} ${text}`);
    cut?.absent(parseAsOfAbsent(response.headers.get(DISPATCH_AS_OF_ABSENT_HEADER)));
    return JSON.parse(text) as T;
  }

  const ask = async (route: string, question: string, members: object = {}): Promise<string> => {
    const { id } = await asMachine<AskV2>("POST", route, { question, actor: ACTOR, ...members });
    return id;
  };

  const answer = (id: string): Promise<unknown> =>
    asPerson("PUT", `/api/v2/asks/${id}/state`, {
      state: "answered",
      text: "Yes.",
      expected_edited_at: null,
    });

  async function startBroker(boundTo: () => string): Promise<RequestCredential> {
    const key = await newDpopKey();
    const { crv, kty, x, y } = key.publicJwk;
    const thumbprint = new Bun.CryptoHasher("sha256")
      .update(JSON.stringify({ crv, kty, x, y }))
      .digest("base64url");
    const accessToken = fixtureSecret("dsp");
    broker = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: async (request) => {
        const sent = new URLSearchParams(await request.text()).get("token");
        if (sent !== accessToken) return Response.json({ active: false });
        return Response.json({
          active: true,
          session: "session-open-asks-reader",
          person: PERSON,
          project_scope: "read-person",
          scope: "read person",
          as_of: boundTo(),
          exp: Math.floor(Date.now() / 1000) + 3_600,
          valid_for: 8,
          client_id: "dispatch-token-exchange",
          jkt: thumbprint,
        });
      },
    });
    return {
      scheme: "DPoP",
      headers: async (method, url) => ({
        Authorization: `DPoP ${accessToken}`,
        DPoP: await key.proof({ accessToken, method, url }),
      }),
      secret: () => accessToken,
    };
  }

  async function seed(): Promise<void> {
    await asPerson("POST", "/api/v2/projects", {
      key: MIXED,
      name: `${MIXED} project`,
      default_assignee: PERSON,
    });
    const parent = await createIssue(MIXED, "The P1 parent");
    await asPerson("PATCH", `/api/v2/issues/${parent.key}`, { priority: 1 });
    const child = await createIssue(MIXED, "Its child, with no priority", parent.key);
    const own = await createIssue(MIXED, "An issue of its own priority");
    await asPerson("PATCH", `/api/v2/issues/${own.key}`, { priority: 2 });
    const { artifact } = await asPerson<UploadedDocument>(
      "POST",
      `/api/v1/projects/${MIXED}/artifacts`,
      { name: "runbook.md", content: "# Runbook\n\nThe steps.\n" }
    );
    const options = [{ label: "Yes", description: "Ship it." }, { label: "No" }];
    const first = await ask(`/api/v2/issues/${own.key}/asks`, "The oldest, which one?", {
      options,
      urgency: "high",
    });
    const onDocument = await ask(`/api/v2/artifacts/${artifact.id}/asks`, "On the document?");
    const inherits = await ask(`/api/v2/issues/${child.key}/asks`, "Under the P1 parent?");
    const answered = await ask(`/api/v2/issues/${child.key}/asks`, "Already answered?", {
      options,
    });
    await answer(answered);
    await asMachine("POST", `/api/v1/artifacts/${own.primary_artifact_id}/approval-requests`, {
      summary: "The design is ready.",
      actor: ACTOR,
    });
    await asPerson("POST", `/api/v1/issues/${own.key}/comments`, {
      body: "Say more first.",
      ask_id: first,
    });
    const replies = `/api/v1/artifacts/${artifact.id}/comments`;
    await asPerson("POST", replies, { body: "On which step?", ask_id: onDocument });
    await asMachine("POST", replies, { body: "On step 2.", ask_id: onDocument, actor: ACTOR });
    asks.push(first, onDocument, inherits, answered);
    before = (await clientOf("a person").openAsksForProject(MIXED)).as_of;
    missing = `dispatch://${own.key}/ask/11111111-2222-4333-8444-555555555555`;
    issue = own.key;
    document = artifact.id;
    await asMachine("PATCH", `/api/v2/asks/${first}`, { question: "Reworded?", actor: ACTOR });
    await answer(inherits);
    await ask(`/api/v2/issues/${own.key}/asks`, "Opened after the past time?");
  }

  beforeAll(async () => {
    useRowGuard(600_000);
    const bound = await startBroker(() => before);
    const accountToken = join(directories.state, "account-token");
    writeFileSync(accountToken, "stand-in");
    stack = await startDispatchStack({
      work: directories.stack,
      env: {
        DISPATCH_AGENT_SECRETS_URL: `http://127.0.0.1:${held(broker).port}`,
        DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountToken,
      },
    });
    const { token } = await asPerson<{ readonly token: string }>(
      "POST",
      "/api/v2/me/agent-tokens",
      { name: "open-asks-live", scopes: ["person"] }
    );
    credentials = {
      "a person": {
        scheme: "Bearer",
        headers: () => ({ "X-Dispatch-User": PERSON }),
        secret: () => "",
      },
      "an agent": bearerCredential(token),
      "a daemon": bearerCredential(stack.token),
      "a reader bound to a past time": bound,
    };
    await seed();
  }, 600_000);

  afterAll(async () => {
    await stack?.stop();
    await broker?.stop(true);
  }, 60_000);

  const lastReplies = (rows: readonly Pick<OpenAsk, "last_reply">[]) =>
    rows.map(
      ({ last_reply: last }) =>
        last && { author: last.author, created_at: new Date(last.created_at).toISOString() }
    );

  const usedOfOwned = (
    ask: Pick<
      AskWithTrees | AskV2,
      | "anchor"
      | "answer"
      | "author"
      | "block_artifact"
      | "block_id"
      | "created_at"
      | "id"
      | "question"
      | "state"
    >
  ) => ({
    id: ask.id,
    state: ask.state,
    question: ask.question,
    author: ask.author,
    created_at: ask.created_at,
    anchor: ask.anchor,
    answer: ask.answer,
    block_id: ask.block_id,
    block_artifact: ask.block_artifact,
  });

  const withoutAges = (printed: string): string => printed.replace(/^- .*? · /gm, "- ");

  describe.each(
    CALLERS.flatMap((caller) =>
      (caller === "a reader bound to a past time" ? [true] : [false, true]).map(
        (past) => [caller, past ? "at a past time" : "at the present", past] as const
      )
    )
  )("%s, %s", (caller, _time, past) => {
    const cuts = () => (past ? [new ReadCut(before), new ReadCut(before)] : [undefined, undefined]);

    test.each([
      ["a project", `project=${MIXED}`, MIXED],
      ["a session", `author_session=${ASKER}`, undefined],
    ])(
      "reads the same open asks of %s, in the same order, printed the same",
      async (_of, filter, project) => {
        useRowGuard(TEST_MS);
        const [oldCut, newCut] = cuts();
        const client = clientOf(caller);

        const old = await oldRead<OldOpenAsks>(caller, `/api/v1/asks/open?${filter}`, oldCut);
        const read = await (project === undefined
          ? client.openAsks(ASKER, newCut)
          : client.openAsksForProject(project, newCut));

        const printed = (response: OpenAsks) =>
          formatOpenAsksSummary(response, "https://dispatch.example", {
            project,
            asOf: newCut?.asOf,
          });
        const oldAsks = old.asks ?? [];
        const oldOpen = { as_of: old.as_of, count: old.count, asks: oldAsks };
        expect(old.count).toBe(4);
        expect(read.count).toBe(4);
        if (past) expect(printed(read)).toBe(printed(oldOpen));
        expect(withoutAges(printed(read))).toBe(withoutAges(printed(oldOpen)));
        expect(newCut?.line()).toBe(oldCut?.line());
        const shared = oldAsks.map(
          ({
            human_replied: _replied,
            age_seconds: _age,
            owner: _owner,
            last_reply: _last,
            waiting_on_person: person,
            ...row
          }) => (person === "" ? row : { ...row, waiting_on_person: person })
        );
        expect(read.asks).toMatchObject(shared);
        expect(lastReplies(read.asks)).toEqual(lastReplies(oldAsks));
        const personSpokeLast = oldAsks.filter(
          ({ last_reply: last }) => last?.author.kind === "user"
        );
        expect(personSpokeLast.map((each) => each.human_replied)).toEqual([true]);
        expect(read.asks.map(({ owner }) => owner)).toMatchObject(
          oldAsks.map(({ owner }) => owner)
        );
      }
    );

    test.each(["all", "open", "answered"] as const)(
      "reads the same asks, %s, of an issue and of a document, in the same order",
      async (state) => {
        useRowGuard(TEST_MS);
        const client = clientOf(caller);
        for (const [route, list] of [
          [`issues/${issue}`, (read?: ReadCut) => client.listIssueAsks(issue, state, read)],
          [
            `artifacts/${document}`,
            (read?: ReadCut) => client.getArtifactAsks(document, state, read),
          ],
        ] as const) {
          const [oldCut, newCut] = cuts();

          const old = await oldRead<AskWithTrees[]>(
            caller,
            `/api/v1/${route}/asks?state=${state}`,
            oldCut
          );
          const read = await list(newCut);

          expect(old.length > 0).toBe(state !== "answered");
          expect(read.map(usedOfOwned)).toEqual(old.map(usedOfOwned));
          expect(newCut?.line()).toBe(oldCut?.line());
        }
      }
    );

    test("reads the same ask, with the same thread, printed the same", async () => {
      useRowGuard(TEST_MS);
      for (const id of asks) {
        const [oldCut, newCut] = cuts();

        const old = await oldRead<AskRead>(caller, `/api/v1/asks/${id}`, oldCut);
        const read = await clientOf(caller).getAsk(id, newCut);

        const { ask: oldAsk, ...oldThread } = old;
        const { ask: readAsk, ...readThread } = read;
        expect(readThread).toEqual(oldThread);
        expect(readAsk).toMatchObject(oldAsk);
        expect(askSummary(read, id, [], "none", "none", newCut?.asOf)).toBe(
          askSummary(old, id, [], "none", "none", oldCut?.asOf)
        );
        expect(newCut?.line()).toBe(oldCut?.line());
      }
    });
  });

  test("the command prints the open asks of the project and of its session, and the code of an ask that is not there", async () => {
    useRowGuard(TEST_MS);
    const read = await runAs(ASKER, "read", ["--ref", missing]);

    for (const [flags, filter, project] of [
      [["--project", MIXED], `project=${MIXED}`, MIXED],
      [[], `author_session=${ASKER}`, undefined],
    ] as const) {
      const open = await runAs(ASKER, "open-asks", [...flags]);
      const old = await oldRead<OldOpenAsks>("a daemon", `/api/v1/asks/open?${filter}`, undefined);
      const oldOpen = { as_of: old.as_of, count: old.count, asks: old.asks ?? [] };
      expect(open.code).toBe(0);
      expect(withoutAges(open.stdout.trimEnd())).toBe(
        withoutAges(formatOpenAsksSummary(oldOpen, held(stack).url, { project }))
      );
    }
    expect(read.code).toBe(1);
    expect(read.stdout + read.stderr).toContain("ASK_NOT_FOUND");
  });

  test("an open question on a closed issue is among the open asks of its issue, and not among those of its project", async () => {
    useRowGuard(TEST_MS);
    await asPerson("POST", "/api/v2/projects", { key: CLOSED, name: `${CLOSED} project` });
    const { key } = await createIssue(CLOSED, "Closed under its open question");
    const actor = { kind: "session", id: "session-closed-issue-live" };
    const open = await ask(`/api/v2/issues/${key}/asks`, "Still open?", { actor });
    await held(stack).readDatabase(
      (database) =>
        database`update issues set status = 'done', closed_at = now() where key = ${key}`
    );

    for (const caller of ["a person", "an agent", "a daemon"] as const) {
      const old = await oldRead<AskWithTrees[]>(
        caller,
        `/api/v1/issues/${key}/asks?state=open`,
        undefined
      );
      const ofIssue = await clientOf(caller).listIssueAsks(key, "open");
      const ofProject = await clientOf(caller).openAsksForProject(CLOSED);

      expect(old.map(({ id }) => id)).toEqual([open]);
      expect(ofIssue.map(({ id }) => id)).toEqual([open]);
      expect(ofProject.asks).toEqual([]);
    }
  });

  test("an ask that stays open comes out once when a dozen around the page's edge are answered between the pages", async () => {
    useRowGuard(TEST_MS);
    await asPerson("POST", "/api/v2/projects", { key: MANY, name: `${MANY} project` });
    const { key } = await createIssue(MANY, "Read every open ask");
    const actor = { kind: "session", id: "session-many-asks-live" };
    const made: string[] = [];
    for (let asked = 0; asked < 212; asked += 1) {
      made.push(await ask(`/api/v2/issues/${key}/asks`, `Question ${asked}?`, { actor }));
    }
    const offsets: (string | null)[] = [];
    let answered: Promise<unknown> | undefined;
    const answersBeforePageTwo = async (
      ...[input, init]: Parameters<typeof fetch>
    ): Promise<Response> => {
      const url = new URL(input instanceof Request ? input.url : input);
      offsets.push(url.searchParams.get("offset"));
      if (offsets.length === 2) {
        answered ??= Promise.all(made.slice(194, 206).map(answer));
        await answered;
      }
      return fetch(input, init);
    };
    const client = clientOf(
      "a daemon",
      Object.assign(answersBeforePageTwo, { preconnect: fetch.preconnect })
    );

    const { asks: open, count } = await client.openAsksForProject(MANY);

    expect(open.map(({ id }) => id)).toEqual([...made.slice(0, 194), ...made.slice(206)]);
    expect(count).toBe(200);
    expect(offsets).toEqual([null, "199", null, "199"]);
  }, 300_000);
});
