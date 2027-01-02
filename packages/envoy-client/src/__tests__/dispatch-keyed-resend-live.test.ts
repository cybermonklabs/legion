import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { testCall } from "@legion/test-fixtures/test-call";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
  useDispatchStackDirectory,
} from "../../test/dispatch-stack";
import type { RequestCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

const PERSON = "alice";
const SESSION = "session-keyed-resend-live";
const PROJECT = "KEYED";
const BODY = "The write whose first attempt the caller lookup refused.";

const SERVICE_TOKEN = [
  "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9",
  "eyJpc3MiOiJodHRwOi8vMTI3LjAuMC4xOjEiLCJzdWIiOiJsaXZlLXJvdyJ9",
  "c2lnbmF0dXJlLW5vdGhpbmctdmVyaWZpZXM",
].join(".");

interface Attempt {
  readonly key: string | null;
  readonly service: boolean;
  readonly status: number;
  readonly code: string | null;
}

async function refusalCode(response: Response): Promise<string | null> {
  try {
    const body = (await response.json()) as { code?: unknown };
    return typeof body.code === "string" ? body.code : null;
  } catch {
    return null;
  }
}

const stackDirectory = useDispatchStackDirectory();

describe.skipIf(!dispatchStackEnabled)(
  "a keyed write a real Dispatch refused because it could not resolve the caller",
  () => {
    let stack: DispatchStack | undefined;

    function server(): DispatchStack {
      const running = stack;
      if (running === undefined) throw new Error("the Dispatch stack did not start");
      return running;
    }

    async function asPerson<T>(method: string, route: string, body?: unknown): Promise<T> {
      const response = await fetch(`${server().url}${route}`, {
        method,
        headers: { "Content-Type": "application/json", "X-Dispatch-User": PERSON, ...testCall },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      const text = await response.text();
      if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text}`);
      return JSON.parse(text) as T;
    }

    async function commentBodies(issue: string): Promise<string[]> {
      const listed = await asPerson<{ body: string }[]>("GET", `/api/v1/issues/${issue}/comments`);
      return listed.map((comment) => comment.body);
    }

    async function issueOfItsOwn(title: string): Promise<string> {
      const issue = await asPerson<{ key: string }>("POST", "/api/v2/issues", {
        project: PROJECT,
        title,
        force: true,
      });
      return issue.key;
    }

    function clientPresenting(refusedFirst: boolean): { client: DispatchClient; made: Attempt[] } {
      const made: Attempt[] = [];
      let service = refusedFirst;
      const credential: RequestCredential = {
        scheme: "Bearer",
        headers: () => {
          const token = service ? SERVICE_TOKEN : server().token;
          service = false;
          return { Authorization: `Bearer ${token}` };
        },
        secret: () => server().token,
      };
      const recording = (async (input: URL | RequestInfo, init?: RequestInit) => {
        const response = await fetch(input, init);
        const headers = new Headers(init?.headers);
        made.push({
          key: headers.get("Idempotency-Key"),
          service: headers.get("Authorization") === `Bearer ${SERVICE_TOKEN}`,
          status: response.status,
          code: response.ok ? null : await refusalCode(response.clone()),
        });
        return response;
      }) as typeof fetch;
      return { client: new DispatchClient(server().url, credential, recording), made };
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({
        work: stackDirectory,
        env: {
          DISPATCH_OIDC_ISSUER: "http://127.0.0.1:1",
          DISPATCH_OIDC_AUDIENCE: "dispatch-keyed-resend-live",
        },
      });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: "Keyed resend" });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("case: the refused attempt stores nothing, and the resend under its key lands once", async () => {
      const issue = await issueOfItsOwn("The refused attempt");
      const { client, made } = clientPresenting(true);

      const written = await client.comment(issue, {
        body: BODY,
        actor: { kind: "session", id: SESSION },
      });

      const keys = new Set(made.map((attempt) => attempt.key));
      expect({
        statuses: made.map((attempt) => attempt.status),
        codes: made.map((attempt) => attempt.code),
        keyed: made.every((attempt) => attempt.key !== null),
        keys: keys.size,
        presented: made.map((attempt) => attempt.service),
        bodies: await commentBodies(issue),
        written: written.id !== undefined,
      }).toEqual({
        statuses: [503, 201],
        codes: ["OIDC_ISSUER_UNAVAILABLE", null],
        keyed: true,
        keys: 1,
        presented: [true, false],
        bodies: [BODY],
        written: true,
      });
    }, 120_000);

    test("control: the same write by two calls, each under a fresh key, lands twice", async () => {
      const issue = await issueOfItsOwn("Two calls, two keys");
      const { client, made } = clientPresenting(false);
      const actor = { kind: "session", id: SESSION } as const;

      await client.comment(issue, { body: BODY, actor });
      await client.comment(issue, { body: BODY, actor });

      expect({
        statuses: made.map((attempt) => attempt.status),
        keys: new Set(made.map((attempt) => attempt.key)).size,
        bodies: await commentBodies(issue),
      }).toEqual({ statuses: [201, 201], keys: 2, bodies: [BODY, BODY] });
    }, 120_000);
  }
);
