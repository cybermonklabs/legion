import { describe, expect, jest, test } from "bun:test";
import { mkdir, utimes, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { calculateJwkThumbprint, type JWK } from "jose";
import { serveMetadataIdentity } from "../../test/metadata-server";
import { writeRoleKey } from "../../test/role-key";
import {
  BROKER_URL_VAR,
  brokerTokenClient,
  ENROLL_WAIT_VAR,
  IDENTITY_VAR,
  KEY_DIR_VAR,
  MACHINE_AUDIENCE_VAR,
  MACHINE_TOKEN_FILE_VAR,
  POOL_ACCOUNT_VAR,
  POOL_AUDIENCE_VAR,
  ROLE_KEY_FILE,
} from "../environment";
import {
  ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR,
  ACTIONS_ID_TOKEN_REQUEST_URL_VAR,
} from "../github-actions-identity";
import { FORM_SESSION, SUBJECT_TOKEN_TYPE_GOOGLE } from "../wire";
import { accepted, refusalOf, stubBroker } from "./stub";

const makeDirectory = temporaryDirectories("box-key");

const PENDING_MARKER = "enrollment.pending";
const ENROLLMENT_FILE = "enrollment";

function box(brokerUrl: string, keyDir: string): Record<string, string> {
  return {
    [BROKER_URL_VAR]: brokerUrl,
    [IDENTITY_VAR]: "metadata",
    [MACHINE_AUDIENCE_VAR]: "https://broker.example/machines",
    [KEY_DIR_VAR]: keyDir,
    AGENT_SECRETS_SIGNIN_DIR: join(makeDirectory(), "signins"),
  };
}

async function provedKeys(trades: { proofHeader: Record<string, unknown> }[]): Promise<string[]> {
  return await Promise.all(
    trades.map(async (trade) => await calculateJwkThumbprint(trade.proofHeader.jwk as JWK))
  );
}

describe("an agent box's machine trade", () => {
  serveMetadataIdentity(fixtureSecret("machine"));

  test("proves the key its person's launcher enrolled, the key.pem in AGENT_SECRETS_KEY_DIR", async () => {
    const keyDir = makeDirectory();
    const enrolled = await writeRoleKey(keyDir);
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    try {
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

  test("while its launcher's enrollment.pending is fresh, waits for the key.pem and the enrollment the launcher writes", async () => {
    const keyDir = makeDirectory();
    await writeFile(join(keyDir, PENDING_MARKER), "", { mode: 0o600 });
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    jest.useFakeTimers();
    try {
      let outcome = "waiting";
      const making = brokerTokenClient(box(broker.url, keyDir), "box-session");
      making.then(
        () => {
          outcome = "made";
        },
        () => {
          outcome = "refused";
        }
      );
      const looked = (what: string) =>
        turnsUntil(what, () => outcome !== "waiting" || jest.getTimerCount() > 0, {
          state: () => outcome,
        });
      await looked("the factory to look at the directory and wait for its next look");
      expect(outcome).toBe("waiting");
      const enrolled = await writeRoleKey(keyDir);
      jest.advanceTimersToNextTimer();
      await looked("the factory to look again with key.pem there");
      expect(outcome).toBe("waiting");
      await writeFile(join(keyDir, ENROLLMENT_FILE), `${fixtureSecret("enroll")}\n`, {
        mode: 0o600,
      });
      jest.advanceTimersToNextTimer();
      await turnsUntil(
        "the factory to make its client once both files are there",
        () => outcome !== "waiting"
      );
      jest.useRealTimers();
      const made = await making;
      if (made === undefined) throw new Error("the factory made no client for a box");
      await made.client.token();
      made.client.close();
      expect(await provedKeys(broker.trades)).toEqual([enrolled]);
    } finally {
      jest.useRealTimers();
      broker.stop();
    }
  });

  test.each([
    ["no marker", false],
    ["a stale marker", true],
  ] as const)("makes its own key without waiting with %s", async (_, stale) => {
    const keyDir = makeDirectory();
    if (stale) {
      const marker = join(keyDir, PENDING_MARKER);
      const old = new Date(Date.now() - 161_000);
      await writeFile(marker, "", { mode: 0o600 });
      await utimes(marker, old, old);
    }
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    jest.useFakeTimers();
    try {
      let finished = false;
      const making = brokerTokenClient(
        { ...box(broker.url, keyDir), [ENROLL_WAIT_VAR]: "1h" },
        "box-session"
      ).finally(() => {
        finished = true;
      });
      void making.catch(() => undefined);
      await turnsUntil(
        "the factory completes or starts waiting",
        () => finished || jest.getTimerCount() > 0
      );
      expect(finished).toBe(true);
      expect(jest.getTimerCount()).toBe(0);
      const made = await making;
      if (made === undefined) throw new Error("the factory made no client for a box");
      made.client.close();
    } finally {
      jest.useRealTimers();
      broker.stop();
    }
  });

  test("a wait that runs out with enrollment.pending still fresh refuses the client, naming what is missing", async () => {
    const keyDir = makeDirectory();
    await writeFile(join(keyDir, PENDING_MARKER), "", { mode: 0o600 });
    await writeRoleKey(keyDir);
    const broker = stubBroker(() => ({ body: accepted("box-access-token", 600) }));
    jest.useFakeTimers();
    try {
      let finished = false;
      const started = Date.now();
      const checking = refusalOf(async () =>
        brokerTokenClient({ ...box(broker.url, keyDir), [ENROLL_WAIT_VAR]: "300ms" }, "box-session")
      ).finally(() => {
        finished = true;
      });
      const looked = () =>
        turnsUntil(
          "the enrollment check completes or schedules another look",
          () => finished || jest.getTimerCount() > 0
        );
      await looked();
      for (let poll = 0; poll < 10 && Date.now() - started < 300 && !finished; poll += 1) {
        jest.advanceTimersToNextTimer();
        await looked();
      }
      expect(Date.now() - started).toBe(300);
      expect(finished).toBe(true);
      const refusal = await checking;
      expect(refusal).toBeInstanceOf(Error);
      expect(refusal?.message).toBe(
        `wait for this role's agent-secrets key in the directory ${KEY_DIR_VAR} names: its launcher's ${PENDING_MARKER} is still there and no ${ENROLLMENT_FILE} within ${ENROLL_WAIT_VAR}; try again once the launcher has enrolled this box`
      );
      expect(refusal?.message).not.toContain(keyDir);
      expect(broker.trades).toHaveLength(0);

      const bad = await refusalOf(async () =>
        brokerTokenClient({ ...box(broker.url, keyDir), [ENROLL_WAIT_VAR]: "soon" }, "box-session")
      );
      expect(bad?.message).toBe(
        `${ENROLL_WAIT_VAR} is not a Go duration of zero or more, such as 20s`
      );
    } finally {
      jest.useRealTimers();
      broker.stop();
    }
  });

  test("another machine identity beside a key.pem proves a key of its own", async () => {
    const keyDir = makeDirectory();
    const enrolled = await writeRoleKey(keyDir);
    for (const env of [
      {
        [IDENTITY_VAR]: "pool",
        [MACHINE_TOKEN_FILE_VAR]: join(keyDir, "token"),
        [MACHINE_AUDIENCE_VAR]: "https://broker.example/machines",
        [POOL_AUDIENCE_VAR]: "//iam.example/pool",
        [POOL_ACCOUNT_VAR]: "pool@example.iam.example",
      },
      {
        [IDENTITY_VAR]: "github-actions",
        [ACTIONS_ID_TOKEN_REQUEST_URL_VAR]: "https://actions.example/token",
        [ACTIONS_ID_TOKEN_REQUEST_TOKEN_VAR]: fixtureSecret("actions"),
        [MACHINE_AUDIENCE_VAR]: "https://broker.example/machines",
      },
    ]) {
      const made = await brokerTokenClient(
        {
          [BROKER_URL_VAR]: "http://broker.test",
          [KEY_DIR_VAR]: keyDir,
          AGENT_SECRETS_SIGNIN_DIR: join(makeDirectory(), "signins"),
          ...env,
        },
        "box-session"
      );
      if (made === undefined)
        throw new Error(`the factory made no client for ${env[IDENTITY_VAR]}`);
      expect(await calculateJwkThumbprint(made.client.key.publicJwk)).not.toBe(enrolled);
      made.client.close();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a key.pem that cannot be read or parsed refuses the trade, naming AGENT_SECRETS_KEY_DIR and not the path", async () => {
    const pasted = "madeUpKeyDirToken0123456789abcdef";
    const root = makeDirectory();
    const notPem = join(root, `not-pem-${pasted}`);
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
        expect(refusal?.cause).toBeUndefined();
        expect(refusal?.message).not.toContain(root);
        for (let at = 0; at + 10 <= pasted.length; at += 1) {
          expect(refusal?.message).not.toContain(pasted.slice(at, at + 10));
        }
      }
      expect(broker.trades).toHaveLength(0);
    } finally {
      broker.stop();
    }
  });
});
