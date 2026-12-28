import { expect, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { keyIn, tokenIn } from "../src/file-token-credential";
import { FrontDoorClient, filesFrom, originFrom } from "./client";
import { frontDoorScope } from "./front-door-fixture";
import { testHost } from "./host-fixture";
import createFaultStorage from "./provider-fault-fullbuffer";

const fixture = frontDoorScope("store-proofs");

test("the HTTPS fixture admits a correctly bound proof and refuses wrong bindings, age, signature and replay", async () => {
  let admitted = 0;
  const door = fixture.serve(() => {
    admitted++;
    return Response.json({});
  });
  const env = door.environment();
  const files = filesFrom(env);
  const token = tokenIn(files.tokenFile);
  const client = new FrontDoorClient(originFrom(env), files, door.ca);
  const op = "read";
  const url = client.url(op);
  const key = await keyIn(files.keyFile);
  const stale = await keyIn(files.keyFile, () => Date.now() - 120_000);
  const other = await newDpopKey();
  const normal = { method: "POST", url, accessToken: token };
  const valid = await key.proof(normal);
  const damaged = valid.split(".");
  damaged[2] = `${damaged[2][0] === "A" ? "B" : "A"}${damaged[2].slice(1)}`;
  const send = (proof?: string) =>
    client.reply(op, "{}", {
      credential: {
        Authorization: `DPoP ${token}`,
        ...(proof ? { DPoP: proof } : {}),
      },
    });
  expect((await send()).code).toBe("PROOF_REQUIRED");
  for (const proof of [
    await key.proof({ ...normal, method: "GET" }),
    await key.proof({ ...normal, url: "https://wrong.example/v1/read" }),
    await key.proof({ ...normal, url: client.url("index") }),
    await key.proof({ ...normal, accessToken: "other" }),
    await key.proof({ method: normal.method, url }),
    await other.proof(normal),
    await stale.proof(normal),
    damaged.join("."),
  ])
    expect((await send(proof)).code).toBe("PROOF_INVALID");
  expect(admitted).toBe(0);
  expect((await send(valid)).status).toBe(200);
  expect((await send(valid)).code).toBe("PROOF_REPLAYED");
  expect(admitted).toBe(1);
});

test("the fault provider refuses production and local origins before reading credentials", async () => {
  for (const url of [
    "https://sessions.internal.example",
    "https://sessions.not-staging.example",
    "https://127.0.0.1:9",
  ]) {
    await expect(createFaultStorage(testHost({ OMP_SESSION_FRONT_DOOR_URL: url }))).rejects.toThrow(
      /requires the staging/
    );
  }
});
