import { expect, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { BrokerTokenClient } from "@legion/cipher-client/token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "@legion/cipher-client/wire";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { brokerStandIns } from "../__tests__/broker-stand-ins";
import { tokenPathRequest } from "./transport-path";

const { servers } = brokerStandIns("transport-path-request");

test("the request builder reaches the broker's exact path and replacement fields", async () => {
  const forms: URLSearchParams[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      forms.push(new URLSearchParams(await request.text()));
      return Response.json({
        access_token: fixtureSecret("access"),
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 900,
        credential_id: "cred-1",
        envoy_path: "legacy",
      });
    },
  });
  servers.push(server);
  const client = new BrokerTokenClient({
    brokerUrl: `http://127.0.0.1:${server.port}`,
    key: await newDpopKey(),
    session: "ses_current",
    subject: {
      read: async () => ({
        token: fixtureSecret("subject"),
        tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
      }),
      describe: () => "the test pod's identity",
    },
    ...tokenPathRequest({
      capabilities: {
        host: "claude",
        durableRecords: true,
        confirmsDurableWrites: true,
        removalRequestsAndReports: true,
        library: { roleMail: true, sessionMailR7ToR11: true },
        listenerSocket: false,
        codexTakeBackApproved: false,
      },
      firstConnectionStands: false,
      replaced: [
        { session: "ses_newest" },
        { session: "ses_answered", answer: { answer: "taken" } },
        ...Array.from({ length: 17 }, (_, i) => ({ session: `ses_${17 - i}` })),
      ],
    }),
    log: () => {},
  });
  try {
    await client.token();
    client.drop();
    await client.token();
    client.admitted();
    client.drop();
    const token = await client.token();
    expect(forms.map((form) => form.getAll("envoy_paths"))).toEqual([
      ["legacy native"],
      ["legacy native"],
      ["legacy native"],
    ]);
    const replacements =
      "ses_newest ses_17 ses_16 ses_15 ses_14 ses_13 ses_12 ses_11 " +
      "ses_10 ses_9 ses_8 ses_7 ses_6 ses_5 ses_4 ses_3";
    expect(forms.map((form) => form.getAll("envoy_replaces"))).toEqual([
      [replacements],
      [replacements],
      [],
    ]);
    expect([token.path, token.pathProblem, token.authority]).toEqual(["legacy", "", null]);
  } finally {
    client.close();
  }
});
