// packages/cipher-client/src/__tests__/box-key.test.ts
//
// An agent box trades its machine's Google identity, and its person's launcher enrolled the box's
// key under the box's session name. The broker admits a machine's trade under that name only
// when it proves that key, so the box's client proves the key in its AGENT_SECRETS_KEY_DIR.

import { describe, expect, test } from "bun:test";
import { createPublicKey, generateKeyPairSync } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { calculateJwkThumbprint, type JWK } from "jose";
import { serveMetadataIdentity } from "../../test/metadata-server";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  IDENTITY_VAR,
  KEY_DIR_VAR,
  MACHINE_AUDIENCE_VAR,
  ROLE_KEY_FILE,
} from "../environment";
import { FORM_SESSION, SUBJECT_TOKEN_TYPE_GOOGLE } from "../wire";
import { accepted, refusalOf, stubBroker } from "./stub";

const makeDirectory = temporaryDirectories("box-key");

/** A box's environment: the machine's metadata identity, its key directory, and nobody signed in. */
function box(brokerUrl: string, keyDir: string): Record<string, string> {
  return {
    [BROKER_URL_VAR]: brokerUrl,
    [IDENTITY_VAR]: "metadata",
    [MACHINE_AUDIENCE_VAR]: "https://broker.example/machines",
    [KEY_DIR_VAR]: keyDir,
    AGENT_SECRETS_SIGNIN_DIR: join(makeDirectory(), "signins"),
  };
}

/** The thumbprint of the key each trade the stub saw was proved with, in order. */
async function provedKeys(trades: { proofHeader: Record<string, unknown> }[]): Promise<string[]> {
  return await Promise.all(
    trades.map(async (trade) => await calculateJwkThumbprint(trade.proofHeader.jwk as JWK))
  );
}

describe("an agent box's machine trade", () => {
  serveMetadataIdentity(fixtureSecret("machine"));

  test("proves the key its person's launcher enrolled, the key.pem in AGENT_SECRETS_KEY_DIR", async () => {
    const keyDir = makeDirectory();
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    const pem = privateKey.export({ format: "pem", type: "pkcs8" }).toString();
    await writeFile(join(keyDir, ROLE_KEY_FILE), pem, { mode: 0o600 });
    const { kty, crv, x, y } = createPublicKey(pem).export({ format: "jwk" });
    const enrolled = await calculateJwkThumbprint({ kty, crv, x, y } as JWK);
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    try {
      // Two clients, as two processes of the box make: each proves the one enrolled key.
      for (const _ of [1, 2]) {
        const made = await brokerTokenClient(box(broker.url, keyDir), "box-session");
        if (made === undefined) throw new Error("the factory made no client for a box");
        await made.client.token();
        made.client.close();
      }
      expect(broker.trades).toHaveLength(2);
      expect(await provedKeys(broker.trades)).toEqual([enrolled, enrolled]);
      expect(broker.trades[0]?.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_GOOGLE);
      expect(broker.trades[0]?.form.get(FORM_SESSION)).toBe("box-session");
    } finally {
      broker.stop();
    }
  });

  test("with no key.pem in AGENT_SECRETS_KEY_DIR proves a key of each client's own", async () => {
    // A box its launcher enrolled no key for: nothing to prove, and no refusal of the trade.
    const keyDir = makeDirectory();
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    try {
      for (const _ of [1, 2]) {
        const made = await brokerTokenClient(box(broker.url, keyDir), "box-session");
        if (made === undefined) throw new Error("the factory made no client for a box");
        await made.client.token();
        made.client.close();
      }
      const [first, second] = await provedKeys(broker.trades);
      expect(broker.trades).toHaveLength(2);
      expect(first).not.toBe(second);
    } finally {
      broker.stop();
    }
  });

  test("a key.pem that cannot be read or parsed refuses the trade, naming AGENT_SECRETS_KEY_DIR and not the path", async () => {
    const root = makeDirectory();
    const notPem = join(root, "not-pem");
    await mkdir(notPem);
    await writeFile(join(notPem, ROLE_KEY_FILE), `${fixtureSecret("notkey")}\n`, { mode: 0o600 });
    const notFile = join(root, "not-file");
    await mkdir(join(notFile, ROLE_KEY_FILE), { recursive: true });
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    try {
      for (const [dir, want] of [
        [
          notPem,
          `read this role's agent-secrets key in the directory ${KEY_DIR_VAR} names: it does not parse as a PKCS#8 PEM private key`,
        ],
        [
          notFile,
          `read this role's agent-secrets key in the directory ${KEY_DIR_VAR} names: EISDIR`,
        ],
      ] as const) {
        const refusal = await refusalOf(async () =>
          brokerTokenClient(box(broker.url, dir), "box-session")
        );
        expect(refusal).toBeInstanceOf(Error);
        expect(refusal?.message).toBe(want);
        expect(refusal?.message).not.toContain(root);
      }
      expect(broker.trades).toHaveLength(0);
    } finally {
      broker.stop();
    }
  });
});
