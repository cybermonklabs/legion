import { afterAll, afterEach, expect, setSystemTime, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { forgetHeldSecrets } from "@legion/contracts/held-secrets";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { writeDeviceLoginFile } from "../../test/device-logins";
import { DeviceLoginIdentity } from "../device-login";
import { newDpopKey } from "../dpop";
import {
  IDENTITY_OIDC,
  IDENTITY_VAR,
  MACHINE_TOKEN_FILE_VAR,
  machineIdentity,
} from "../environment";
import { githubActionsIdentity } from "../github-actions-identity";
import { metadataIdentity } from "../metadata-identity";
import { projectedToken } from "../projected-token";
import type { SubjectToken, TokenSource } from "../source";
import { type BrokerToken, BrokerTokenClient } from "../token-client";
import { isFinalRefusal } from "../token-errors";
import {
  FORM_APPROVE,
  FORM_AS_OF,
  FORM_LAUNCHER_CREDENTIAL,
  FORM_LAUNCHER_CREDENTIAL_DECLINED,
  FORM_PATHS,
  FORM_REPLACES,
  FORM_SCOPE,
  TOKEN_PATH,
} from "../wire";

const makeDirectory = temporaryDirectories("broker-client");

const CORPUS_PATH = new URL(
  "../../../envoy/internal/cipherclient/testdata/wire.json",
  import.meta.url
);

const TOKEN_FIELD_NAMES = {
  accessToken: "access" + "_token",
  tokenType: "token_type",
  expiresAt: "expires_in",
  credentialId: "credential_id",
  credentialExpiresAt: "credential_expires_at",
  scope: "scope",
  approveRequest: "approve_request",
  path: "envoy_path",
  pathPlace: "envoy_path_place",
  pathProblem: "envoy_path_problem",
  listDiffers: "envoy_list_differs",
  authority: "authority",
} as const satisfies Record<keyof BrokerToken, string>;

interface CorpusToken {
  readonly kind: string;
  readonly token: string;
  readonly token_type: string;
}

interface CorpusExchange {
  readonly name: string;
  readonly subject: CorpusToken;
  readonly actor?: CorpusToken;
  readonly session: string;
  readonly projects?: readonly string[];
  readonly form: Record<string, string>;
  readonly proof: {
    readonly header: Record<string, unknown>;
    readonly claims: Record<string, unknown>;
  };
  readonly holder_proof?: true;
  readonly answer: { readonly status: number; readonly body: Record<string, unknown> };
  readonly expect: CorpusOutcome;
  readonly expect_typescript?: CorpusOutcome;
}

interface CorpusOutcome {
  readonly outcome: string;
  readonly permanent?: boolean;
  readonly token?: Record<string, unknown>;
  readonly error_contains?: string;
}

interface Corpus {
  readonly version: number;
  readonly endpoint: {
    readonly method: string;
    readonly path: string;
    readonly content_type: string;
  };
  readonly exchanges: readonly CorpusExchange[];
}

const corpus = (await Bun.file(CORPUS_PATH).json()) as Corpus;
if (corpus.exchanges.length === 0) throw new Error("the wire corpus names no exchange at all");

interface StubRequest {
  readonly method: string;
  readonly path: string;
  readonly contentType: string;
  readonly form: URLSearchParams;
  readonly proofHeader: Record<string, unknown>;
  readonly proofClaims: Record<string, unknown>;
  readonly holderProof: string;
}

const servers: { stop: () => void }[] = [];
afterAll(() => {
  for (const server of servers) server.stop();
});

function part(compact: string, at: number): Record<string, unknown> {
  const encoded = compact.split(".")[at];
  if (encoded === undefined) throw new Error(`the DPoP proof has no part ${at}`);
  return JSON.parse(Buffer.from(encoded, "base64url").toString("utf8")) as Record<string, unknown>;
}

function stubBroker(status: number, body: Record<string, unknown>) {
  const requests: StubRequest[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const proof = request.headers.get("DPoP") ?? "";
      requests.push({
        method: request.method,
        path: new URL(request.url).pathname,
        contentType: request.headers.get("content-type") ?? "",
        form: new URLSearchParams(await request.text()),
        proofHeader: proof === "" ? {} : part(proof, 0),
        proofClaims: proof === "" ? {} : part(proof, 1),
        holderProof: request.headers.get("DPoP-Holder") ?? "",
      });
      return Response.json(body, { status });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, requests };
}

function metadataSource(token: string): TokenSource {
  const audience = "example-machine-audience";
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const url = new URL(request.url);
      if (url.pathname !== "/computeMetadata/v1/instance/service-accounts/default/identity") {
        return new Response("not the identity path", { status: 404 });
      }
      if (request.headers.get("Metadata-Flavor") !== "Google") {
        return new Response("no Metadata-Flavor header", { status: 403 });
      }
      if (url.searchParams.get("format") !== "full") {
        return new Response("the identity must be asked for with format=full", { status: 400 });
      }
      if (url.searchParams.get("audience") !== audience) {
        return new Response("another audience", { status: 400 });
      }
      return new Response(token);
    },
  });
  servers.push(server);
  return metadataIdentity(audience, {
    GCE_METADATA_HOST: `127.0.0.1:${server.port}`,
  } as NodeJS.ProcessEnv);
}

function githubActionsSource(token: string): TokenSource {
  const audience = "https://cipher.example";
  const requestToken = fixtureSecret("actions");
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      if (request.headers.get("Authorization") !== `bearer ${requestToken}`) {
        return new Response("another request token", { status: 401 });
      }
      if (new URL(request.url).searchParams.get("audience") !== audience) {
        return new Response("another audience", { status: 400 });
      }
      return Response.json({ value: token });
    },
  });
  servers.push(server);
  return githubActionsIdentity({
    requestUrl: `http://127.0.0.1:${server.port}/idtoken`,
    requestToken,
    audience,
  });
}

async function corpusSource(spec: CorpusToken, brokerUrl: string): Promise<TokenSource> {
  switch (spec.kind) {
    case "kubernetes-projected-file": {
      const path = join(makeDirectory(), "token");
      await writeFile(path, `${spec.token}\n`, { mode: 0o600 });
      return projectedToken(path, "AGENT_SECRETS_MACHINE_TOKEN_FILE");
    }
    case "oidc-token-file": {
      const path = join(makeDirectory(), "token");
      await writeFile(path, `${spec.token}\n`, { mode: 0o600 });
      const source = machineIdentity({
        [IDENTITY_VAR]: IDENTITY_OIDC,
        [MACHINE_TOKEN_FILE_VAR]: path,
      });
      if (source === undefined) throw new Error(`${IDENTITY_VAR}=${IDENTITY_OIDC} built no source`);
      return source;
    }
    case "google-metadata":
      return metadataSource(spec.token);
    case "github-actions-run":
      return githubActionsSource(spec.token);
    case "person-device-sign-in":
      return {
        read: async (): Promise<SubjectToken> => ({
          token: spec.token,
          tokenType: spec.token_type,
        }),
        describe: () => "a person's sign-in",
      };
    case "machine-login-access-token": {
      const path = join(makeDirectory(), "device-login.json");
      await writeDeviceLoginFile(path, brokerUrl, {
        access_token: spec.token,
        access_expires_at: new Date(Date.now() + 600_000).toISOString(),
      });
      return new DeviceLoginIdentity({ path, brokerUrl });
    }
    default:
      throw new Error(
        `the corpus names the subject kind "${spec.kind}", which this suite does not know`
      );
  }
}

// biome-ignore-start lint/suspicious/noTemplateCurlyInString: the corpus writes each placeholder
function resolvePlaceholder(exchange: CorpusExchange, value: string): [string, boolean] {
  switch (value) {
    case "${subject_token}":
      return [exchange.subject.token, true];
    case "${actor_token}":
      return [exchange.actor?.token ?? "", true];
    case "${session}":
      return [exchange.session, true];
    case "${projects}":
      return [(exchange.projects ?? []).join(" "), true];
    default:
      return [value, false];
  }
}

function checkNames(what: string, want: readonly string[], got: readonly string[]): void {
  expect(
    [...got].sort(),
    `${what} must carry exactly what the corpus names: a field one client sends or reads must be in testdata/wire.json, or the other client is held to nothing about it`
  ).toEqual([...want].sort());
}

const SIGNED_AT = new Date("2026-03-04T05:06:07.890Z");

function checkProof(exchange: CorpusExchange, endpoint: string, request: StubRequest): void {
  checkNames(
    `${exchange.name}: the proof's header`,
    Object.keys(exchange.proof.header),
    Object.keys(request.proofHeader)
  );
  checkNames(
    `${exchange.name}: the proof's claims`,
    Object.keys(exchange.proof.claims),
    Object.keys(request.proofClaims)
  );
  for (const [name, want] of Object.entries(exchange.proof.header)) {
    if (name === "jwk") {
      const jwk = request.proofHeader.jwk as Record<string, unknown>;
      expect(
        Object.hasOwn(jwk, "d"),
        "the proof's embedded key carries a d member: the broker must receive the public half and nothing else"
      ).toBe(false);
      expect(jwk.kty).toBe("EC");
      expect(jwk.crv).toBe("P-256");
      expect(typeof jwk.x === "string" && jwk.x.length > 0).toBe(true);
      expect(typeof jwk.y === "string" && jwk.y.length > 0).toBe(true);
      continue;
    }
    expect(request.proofHeader[name]).toBe(want as never);
  }
  for (const [name, want] of Object.entries(exchange.proof.claims)) {
    const got = request.proofClaims[name];
    switch (want) {
      case "${jti}":
        expect(typeof got === "string" && got.length > 0).toBe(true);
        break;
      case "${iat}":
        expect(got).toBe(Math.floor(SIGNED_AT.getTime() / 1000));
        break;
      case "${token_endpoint}":
        expect(got).toBe(endpoint);
        break;
      default:
        expect(got).toBe(want as never);
    }
  }
}
// biome-ignore-end lint/suspicious/noTemplateCurlyInString: the corpus's placeholders end here.

function checkRequest(exchange: CorpusExchange, brokerUrl: string, request: StubRequest): void {
  expect(`${request.method} ${request.path}`).toBe(
    `${corpus.endpoint.method} ${corpus.endpoint.path}`
  );
  expect(request.contentType.split(";")[0]).toBe(corpus.endpoint.content_type);
  const names = [...new Set(request.form.keys())];
  for (const name of names) {
    expect(
      request.form.getAll(name).length,
      `the trade carries ${name} more than once, and the corpus names one value for each field`
    ).toBe(1);
  }
  checkNames(`${exchange.name}: the trade's form`, Object.keys(exchange.form), names);
  for (const [name, corpusValue] of Object.entries(exchange.form)) {
    const [want] = resolvePlaceholder(exchange, corpusValue);
    expect(request.form.get(name), `the trade's ${name}`).toBe(want);
  }
  checkProof(exchange, brokerUrl + TOKEN_PATH, request);
  if (exchange.holder_proof === true) {
    expect(request.holderProof.split(".")).toHaveLength(3);
    const proofHeader = part(request.holderProof, 0);
    const proofClaims = part(request.holderProof, 1);
    checkProof(exchange, brokerUrl + TOKEN_PATH, { ...request, proofHeader, proofClaims });
    expect(proofHeader.jwk).not.toEqual(request.proofHeader.jwk);
    expect(proofClaims.jti).not.toBe(request.proofClaims.jti);
  } else {
    expect(request.holderProof).toBe("");
  }
}

function tokenAsCorpus(token: BrokerToken): Record<string, unknown> {
  const read: Record<string, unknown> = {};
  for (const [field, value] of Object.entries(token)) {
    const name = TOKEN_FIELD_NAMES[field as keyof BrokerToken];
    if (name === undefined) {
      throw new Error(
        `BrokerToken has the field ${field}, which testdata/wire.json names nowhere: add it to the corpus, so the Go client is held to it too`
      );
    }
    if (name === "expires_in") {
      read[name] = Math.round(((value as Date).getTime() - Date.now()) / 1000);
    } else if (name === "credential_expires_at") {
      if (value === null) continue;
      read[name] = (value as Date).toISOString().replace(/\.\d{3}Z$/, "Z");
    } else if (
      ((name === "scope" ||
        name === "envoy_path" ||
        name === "envoy_path_problem" ||
        name === "envoy_list_differs") &&
        value === "") ||
      ((name === "authority" || name === "envoy_path_place") && value === null)
    ) {
    } else if (name === "approve_request") {
      const request = token.approveRequest;
      if (request === null) continue;
      read[name] = {
        state: request.state,
        ...(request.code === undefined ? {} : { code: request.code }),
        ...(request.expiresAt === undefined ? {} : { expires_at: request.expiresAt }),
        ...(request.verificationUri === undefined
          ? {}
          : { verification_uri: request.verificationUri }),
      };
    } else {
      read[name] = value;
    }
  }
  return read;
}

afterEach(() => setSystemTime());

test("the wire corpus holds this client", async () => {
  setSystemTime(SIGNED_AT);
  for (const exchange of corpus.exchanges) {
    forgetHeldSecrets();
    const broker = stubBroker(exchange.answer.status, exchange.answer.body);
    const caller = new AbortController();
    const subject = await corpusSource(exchange.subject, broker.url);
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: subject instanceof DeviceLoginIdentity ? await subject.key() : await newDpopKey(),
      ...(exchange.holder_proof === true ? { holderKey: await newDpopKey() } : {}),
      subject,
      ...(exchange.actor === undefined
        ? {}
        : { actor: await corpusSource(exchange.actor, broker.url) }),
      session: exchange.session,
      projects: exchange.projects,
      launcherCredential:
        exchange.form[FORM_LAUNCHER_CREDENTIAL] !== FORM_LAUNCHER_CREDENTIAL_DECLINED,
      scope: exchange.form[FORM_SCOPE],
      asOf: exchange.form[FORM_AS_OF],
      approveRequest: exchange.form[FORM_APPROVE] === "true",
      paths: exchange.form[FORM_PATHS]?.split(" "),
      replaces: exchange.form[FORM_REPLACES]?.split(" "),
      sleep: (_ms: number, signal?: AbortSignal) => {
        caller.abort();
        const { promise, resolve } = Promise.withResolvers<void>();
        signal?.addEventListener("abort", () => resolve(), { once: true });
        return promise;
      },
      log: () => {},
    });
    let token: BrokerToken | undefined;
    let refusal: unknown;
    try {
      token = await client.token(caller.signal);
    } catch (error) {
      refusal = error;
    } finally {
      client.close();
    }
    expect(broker.requests.length, `${exchange.name}: the client's trades`).toBe(1);
    checkRequest(exchange, broker.url, broker.requests[0] as StubRequest);
    const expected = exchange.expect_typescript ?? exchange.expect;
    if (expected.outcome === "accept") {
      expect(refusal, `${exchange.name}: ${refusal}`).toBeUndefined();
      const got = tokenAsCorpus(token as BrokerToken);
      const want = expected.token as Record<string, unknown>;
      checkNames(
        `${exchange.name}: the token the client took`,
        Object.keys(want),
        Object.keys(got)
      );
      for (const [name, value] of Object.entries(want)) {
        expect(got[name], `${exchange.name}: the client read ${name}`).toEqual(value);
      }
      continue;
    }
    expect(expected.outcome, `${exchange.name}: this suite knows accept and refuse`).toBe("refuse");
    expect(token, `${exchange.name}: a refused trade hands its caller no identity at all`).toBe(
      undefined
    );
    expect((refusal as Error).message).toContain(expected.error_contains as string);
    expect(
      isFinalRefusal(refusal),
      `${exchange.name}: only a refusal no later trade can cure stops a renewal loop, and an outage (a 408 or a 429) is not one`
    ).toBe(expected.permanent as boolean);
  }
});
