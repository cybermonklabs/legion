import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { useHttpFixture } from "../../test/http-fixture";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";
import { messageFor } from "../errors";
import { tradeFailureReason } from "../nats-credential";
import { createEnvoyClient } from "../transport";

const serve = useHttpFixture();

const secret = (prefix: string) => `${prefix}${randomBytes(24).toString("base64url")}`;
const echoes = (held: string) =>
  [
    ["whole", held],
    ["a run of it", held.slice(4, 18)],
  ] as const;

describe("a server that echoes what it was sent", () => {
  test.each(echoes(secret("dsp_")))(
    "Dispatch's refusal echoing the bearer (%s) prints none of it",
    async (part) => {
      const token = secret("dsp_");
      const shown = part === "whole" ? token : token.slice(4, 18);
      const fetchImpl = (async () =>
        Response.json(
          { error: `the bearer ${shown} is not one this Dispatch issued`, code: "UNAUTHENTICATED" },
          { status: 401 }
        )) as unknown as typeof fetch;
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential(token),
        fetchImpl,
        {
          retryNoRoute: false,
        }
      );
      const line = await client.getIssue("DSP-1").then(
        () => "",
        (error: unknown) => messageFor(error)
      );
      expect(line).toContain("<withheld>");
      expect(line).not.toContain(shown);
    }
  );

  test.each(echoes(secret("env_")))(
    "the listener's refusal echoing the bearer (%s) prints none of it",
    async (part) => {
      const token = secret("env_");
      const shown = part === "whole" ? token : token.slice(4, 18);
      const fetchImpl = (async () =>
        Response.json(
          { error: `no session holds ${shown}` },
          { status: 404 }
        )) as unknown as typeof fetch;
      const client = createEnvoyClient({
        baseUrl: "http://listener.test",
        fetch: fetchImpl,
        credential: bearerCredential(token),
        retry: false,
      });
      const line = await client.getInterest("ses_scrub").then(
        () => "",
        (error: unknown) => messageFor(error)
      );
      expect(line).toContain("<withheld>");
      expect(line).not.toContain(shown);
    }
  );

  test("a listener echoing the Basic header Bun built from the URL's user info prints none of it", async () => {
    const pw = `pw-${randomBytes(12).toString("hex")}`;
    const origin = new URL(
      serve({
        fetch: (request) =>
          new Response(`you sent ${request.headers.get("authorization") ?? "nothing"}`, {
            status: 401,
          }),
      })
    );
    const client = createEnvoyClient({
      baseUrl: `http://operator:${pw}@${origin.host}`,
      fetch: ((input: string | URL | Request, init?: RequestInit) =>
        fetch(input, init)) as unknown as Parameters<typeof createEnvoyClient>[0]["fetch"],
      retry: false,
    });
    const line = await client.getInterest("ses_scrub").then(
      () => "",
      (error: unknown) => messageFor(error)
    );
    const basic = btoa(`operator:${pw}`);
    expect(line).toContain("you sent Basic <withheld>");
    expect(line).not.toContain(basic.slice(0, 12));
    expect(line).not.toContain(pw);
  });

  test.each(echoes(secret("eyJ")))(
    "the broker's refusal echoing the subject token (%s) prints none of it",
    async (part) => {
      const subject = secret("eyJ");
      const shown = part === "whole" ? subject : subject.slice(4, 18);
      const brokerUrl = serve({
        fetch: () =>
          Response.json(
            {
              error: "invalid_request",
              error_description: `The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: the subject token was not minted for ${shown}, which is the audience this broker accepts from https://kubernetes.default.svc.`,
            },
            { status: 400 }
          ),
      });
      const client = new BrokerTokenClient({
        brokerUrl,
        key: await newDpopKey(),
        subject: {
          read: async () => ({
            token: subject,
            tokenType: "urn:ietf:params:oauth:token-type:jwt",
          }),
          describe: () => "probe",
        },
      });
      const failure = await client.token().then(
        () => undefined,
        (error: unknown) => error
      );
      for (const line of [tradeFailureReason(failure), messageFor(failure)]) {
        expect(line).toContain("the subject token was not minted for <withheld>");
        expect(line).not.toContain(shown);
      }
    }
  );
});
