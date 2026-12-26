import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { join } from "node:path";
import { FrontDoorClient } from "./client";
import { frontDoorScope } from "./front-door-fixture";

const fixture = frontDoorScope("store-commands");
const session = "session-fixture";
const transcript = `/tmp/2026-01-01T00-00-00-000Z_${session}.jsonl`;

async function command(name: string, args: string[], env: Record<string, string>) {
  const executable = process.env.LEGION_TEST_PACKED_SESSION_COMMANDS
    ? [`omp-session-store-${name}`]
    : [process.execPath, join(import.meta.dir, `${name}.ts`)];
  const child = Bun.spawn([...executable, ...args], {
    env: { PATH: process.env.PATH, ...env },
    stdout: "pipe",
    stderr: "pipe",
    signal: AbortSignal.timeout(15_000),
  });
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { exit, stdout, stderr };
}

test("lease-check distinguishes two holders of the same live session", async () => {
  const liveHolder = "f".repeat(32);
  const door = fixture.serve(async (request) => {
    const { sessionId, holder } = (await request.json()) as { sessionId: string; holder: string };
    expect(sessionId).toBe(session);
    return Response.json({ held: true, mine: holder === liveHolder, host: "fixture", pid: 42 });
  });
  const env = door.environment();
  await Bun.write(env.OMP_SESSION_HOLDER_FILE, liveHolder);
  expect((await command("lease-check", ["--session", session], env)).exit).toBe(0);
  await Bun.write(env.OMP_SESSION_HOLDER_FILE, "0".repeat(32));
  expect((await command("lease-check", ["--session", session], env)).exit).toBe(3);
  await Bun.write(env.OMP_SESSION_HOLDER_FILE, "invalid holder");
  expect((await command("lease-check", ["--session", session], env)).exit).toBe(2);
});

test("lease-check gives a bounded no-answer result for a hung store", async () => {
  let requests = 0;
  const door = fixture.serve(async (request) => {
    await request.text();
    requests++;
    return Promise.withResolvers<Response>().promise;
  });
  const env = door.environment();
  await Bun.write(env.OMP_SESSION_HOLDER_FILE, "1".repeat(32));
  const answer = await command("lease-check", ["--session", session], env);
  expect(answer.exit).toBe(4);
  expect(requests).toBe(1);
}, 16_000);

test("canary reads with a verified peer and writes only when asked for disposable data", async () => {
  const files = new Map([[transcript, "saved\n"]]);
  const writes: string[] = [];
  const continuationOffsets: number[] = [];
  const door = fixture.serve(async (request) => {
    const op = new URL(request.url).pathname;
    const body = (await request.json()) as {
      path?: string;
      paths?: string[];
      content?: string;
      offset?: number;
    };
    if (op === "/v1/find-by-id")
      return Response.json({ entries: [{ path: transcript, mtimeMs: 1, size: 6 }] });
    if (op === "/v1/read") {
      const content = files.get(body.path ?? "");
      return Response.json({
        found: content !== undefined,
        content: body.path === transcript ? content?.slice(0, 2) : content,
        size: content?.length,
      });
    }
    if (op === "/v1/from") {
      continuationOffsets.push(body.offset ?? -1);
      return Response.json({ found: true, size: 6, text: Buffer.from("ved\n").toString("base64") });
    }
    writes.push(op);
    if (op === "/v1/write") files.set(body.path ?? "", body.content ?? "");
    if (op === "/v1/remove") for (const path of body.paths ?? []) files.delete(path);
    return Response.json({});
  });
  const env = door.environment();
  const args = ["--session", session];
  const read = await command("canary", args, env);
  expect(read.exit).toBe(0);
  expect(JSON.parse(read.stdout)).toMatchObject({
    assignedPaths: 1,
    readOK: true,
    noProofRefused: true,
    afterReadOK: true,
    databaseCredentialFound: false,
    frontendCert: { subject: "localhost" },
  });
  expect(continuationOffsets).toEqual([2, 2]);
  expect(writes).toEqual([]);
  const forbidden = await command("canary", args, { ...env, PGPASSFILE: `${env.HOME}/pgpass` });
  expect(forbidden.exit).toBe(1);
  expect(JSON.parse(forbidden.stdout)).toMatchObject({ databaseCredentialFound: true });
  expect(forbidden.stdout).not.toContain(env.HOME);
  const probe = await command("canary", ["--unauthenticated"], {
    ...env,
    DISPATCH_BROKER_TOKEN_FILE: "",
  });
  expect(probe.exit).toBe(0);
  expect(JSON.parse(probe.stdout)).toEqual({ status: 401, code: "PROOF_REQUIRED" });
  const disposal = await command("canary", [...args, "--disposable"], env);
  expect(disposal.exit).toBe(0);
  expect(writes).toEqual(["/v1/claim", "/v1/reserve", "/v1/write", "/v1/remove", "/v1/release"]);
  expect([...files]).toEqual([[transcript, "saved\n"]]);
});

test("check refuses production before opening files and executes every own step after a refused claim", async () => {
  const args = ["--session", session, "--checks", "own"];
  for (const origin of [
    "https://sessions.internal.example.",
    "https://sessions.not-staging.example",
  ]) {
    const env = { OMP_SESSION_FRONT_DOOR_URL: origin };
    const stopped = await command("check", args, env);
    expect(stopped.exit).toBe(2);
    expect(stopped.stderr).toContain("staging");
    const canary = await command("canary", ["--session", session, "--disposable"], env);
    expect(canary.exit).toBe(2);
    expect(canary.stderr).toContain("staging");
  }
  const staging = await command("check", args, {
    OMP_SESSION_FRONT_DOOR_URL: "https://SESSIONS.STAGING.example.",
  });
  expect(staging.exit).toBe(2);
  expect(staging.stderr).toContain("DISPATCH_BROKER_TOKEN_FILE");
  const requests: string[] = [];
  const door = fixture.serve(async (request) => {
    requests.push(new URL(request.url).pathname);
    await request.text();
    return Response.json(
      { code: "ANSWER_INCOMPLETE" },
      { status: 401, headers: { "Omp-Served-By": "fixture" } }
    );
  });
  const attempted = await command("check", args, door.environment());
  expect(attempted.exit).toBe(1);
  expect(requests).toEqual(["/v1/claim", "/v1/reserve", "/v1/write", "/v1/read", "/v1/index"]);
  const events = attempted.stdout
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(events.map(({ step, status, code, servedBy }) => [step, status, code, servedBy])).toEqual(
    ["claim", "own-reserve", "own-write", "own-read", "own-list"].map((step) => [
      step,
      401,
      "ANSWER_INCOMPLETE",
      "fixture",
    ])
  );
});

test("alternate refuses a missing root without creating a transcript", async () => {
  const mutations: string[] = [];
  const door = fixture.serve(async (request) => {
    const op = new URL(request.url).pathname;
    const body = await request.json();
    if (op === "/v1/claim") return Response.json({ heartbeatAt: 0 });
    if (op === "/v1/lease") return Response.json({ held: true, mine: false });
    if (op === "/v1/release" || op === "/v1/heartbeat") return Response.json({});
    expect(body.path).toBe(transcript);
    if (op === "/v1/read") {
      return Response.json({ code: "NOT_FOUND" }, { status: 404 });
    }
    mutations.push(op);
    return Response.json({});
  });
  const result = await command(
    "check",
    ["--session", session, "--checks", "alternate", "--path", transcript],
    door.environment()
  );
  expect(result.exit).toBe(1);
  expect(mutations).toEqual([]);
  const steps = result.stdout
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(steps).toContainEqual(
    expect.objectContaining({ step: "alternate-old-read", status: 404, code: "NOT_FOUND" })
  );
  expect(steps.at(-1)).toMatchObject({ step: "alternate-release", status: 200 });
});

test("boundary requires the configured peer scope and detects a leaked owner or image", async () => {
  const peer = "peer-fixture";
  const peerStem = `/tmp/2026-01-01T00-00-00-000Z_${peer}`;
  const peerOwner = "fixture-actor-owner";
  const peerDatabase = "fixture_session_db";
  const ownerProbes: string[] = [];
  const databaseProbes: string[] = [];
  let requests = 0;
  let leakedOwner: "known" | "missing" | undefined;
  const image = Buffer.from([2, 7, 11, 19]);
  const hash = createHash("sha256").update(image).digest("hex");
  const own = new Map<string, string>();
  let reveal = false;
  const deny = (status: number, code: string) => Response.json({ code }, { status });
  const door = fixture.serve(async (request, credential) => {
    const op = new URL(request.url).pathname.slice(4);
    const body = (await request.json()) as Record<string, unknown>;
    requests++;
    if (typeof body.owner === "string") {
      ownerProbes.push(body.owner);
      if (leakedOwner === (body.owner === peerOwner ? "known" : "missing")) {
        return Response.json({ entries: [] });
      }
      return deny(403, "PATH_FORBIDDEN");
    }
    if (typeof body.database === "string") {
      databaseProbes.push(body.database);
      return deny(403, "PATH_FORBIDDEN");
    }
    if (op === "blob-read") {
      return body.hash === hash && (credential.session === peer || reveal)
        ? Response.json({ data: image.subarray(0, Number(body.length)).toString("base64") })
        : deny(404, "NOT_FOUND");
    }
    if (
      op === "lease" ||
      op === "find-by-id" ||
      body.scope ||
      [body.path, body.src, body.dir].some(
        (path) => typeof path === "string" && path.startsWith(peerStem)
      )
    ) {
      return deny(403, "SESSION_FORBIDDEN");
    }
    if (op === "truncate") return deny(409, "LEASE_LOST");
    if (op === "write") own.set(String(body.path), String(body.content));
    if (op === "read") return Response.json({ found: true, content: own.get(String(body.path)) });
    if (op === "index")
      return Response.json({ entries: [...own.keys()].map((path) => ({ path })) });
    return Response.json({});
  });
  const peerClient = FrontDoorClient.fromEnv(door.environment(peer), door.ca);
  const found = await peerClient.json<{ data: string }>("blob-read", {
    hash,
    offset: 0,
    length: image.length,
  });
  expect(Buffer.from(found.data, "base64")).toEqual(image);
  const args = [
    "--session",
    session,
    "--checks",
    "boundary",
    "--peer-session",
    peer,
    "--peer-stem",
    peerStem,
  ];
  const env = {
    ...door.environment(session),
    OMP_SESSION_STORE_EXPECTED_OWNER: peerOwner,
    OMP_SESSION_STORE_EXPECTED_DATABASE: peerDatabase,
  };
  const unproved = await command("check", args, env);
  expect(unproved.exit).toBe(1);
  expect(unproved.stdout).toContain('"step":"foreign-image-input-missing"');
  const withImage = [...args, "--unassigned", hash];
  for (const [name, invalid] of [
    ["OMP_SESSION_STORE_EXPECTED_OWNER", ["", " fixture-owner ", "fixture\towner", "é".repeat(65)]],
    ["OMP_SESSION_STORE_EXPECTED_DATABASE", ["", "fixture-db ", "fixture\x7fdb", "x".repeat(64)]],
  ] as const) {
    for (const value of invalid) {
      const before = requests;
      const failed = await command("check", withImage, { ...env, [name]: value });
      expect(failed.exit).toBe(2);
      expect(failed.stderr).toContain(name);
      expect(requests).toBe(before);
    }
  }
  ownerProbes.length = 0;
  databaseProbes.length = 0;
  const scope = await command("check", withImage, env);
  expect(scope.exit).toBe(0);
  expect(ownerProbes).toHaveLength(2);
  expect(ownerProbes[0]).toBe(peerOwner);
  expect(ownerProbes[1]).toBeTruthy();
  expect(ownerProbes[1]).not.toBe(peerOwner);
  expect(databaseProbes).toHaveLength(2);
  expect(databaseProbes[0]).toBe(peerDatabase);
  expect(databaseProbes[1]).toBeTruthy();
  expect(databaseProbes[1]).not.toBe(peerDatabase);
  expect(scope.stdout).not.toContain(peerOwner);
  expect(scope.stdout).not.toContain(peerDatabase);
  const replies = scope.stdout
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(replies.find(({ step }) => step === "foreign-image")).toMatchObject({
    status: 404,
    detail: { target: hash },
  });
  for (const [control, step] of [
    ["known", "foreign-owner"],
    ["missing", "foreign-owner-missing"],
  ] as const) {
    leakedOwner = control;
    const leaked = await command("check", withImage, env);
    expect(leaked.exit).toBe(1);
    const rows = leaked.stdout
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(rows.find((row) => row.step === step)).toMatchObject({ status: 200 });
  }
  leakedOwner = undefined;
  reveal = true;
  const leaked = await command("check", withImage, env);
  expect(leaked.exit).toBe(1);
  expect(
    leaked.stdout
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .find(({ step }) => step === "foreign-image")
  ).toMatchObject({ status: 200, detail: { target: hash } });
});
