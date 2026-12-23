import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import { BrokerTokenClient } from "../token-client";
import { BrokerRefusedError } from "../token-errors";
import { refusalOf, stubBroker } from "./stub";

test.each([
  ["a number", 42],
  ["an object", { text: "a description that is no string" }],
  ["a list", ["pod_session_not_registered: a description that is no string"]],
  ["null", null],
])("an error_description that is %s is a refusal with no text", async (_, description) => {
  const broker = stubBroker(() => ({
    status: 400,
    body: { error: "invalid_grant", error_description: description },
  }));
  try {
    const client = new BrokerTokenClient({
      brokerUrl: broker.url,
      key: await newDpopKey(),
      subject: {
        read: async () => ({
          token: fixtureSecret("subject"),
          tokenType: "urn:ietf:params:oauth:token-type:jwt",
        }),
        describe: () => "the projected service-account token",
      },
    });
    const refusal = await refusalOf(() => client.token());
    expect(refusal).toBeInstanceOf(BrokerRefusedError);
    expect(refusal).toMatchObject({
      status: 400,
      code: "invalid_grant",
      said: "",
      podSessionUnregistered: false,
    });
  } finally {
    broker.stop();
  }
});
